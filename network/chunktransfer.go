// Author: Rabindra Neupane
package network

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	maxConcurrentTransfersPerPeer  = 4
	defaultTransferStagingTTL      = time.Hour
	defaultTransferCleanupInterval = time.Minute
)

// Rabindra Neupane
// incomingTransfer tracks one isolated receiver-side transfer until it expires
// or finishes. Conflict and keep-local results are saved for safe retries.
type incomingTransfer struct {
	mu           sync.RWMutex
	senderKey    string
	metadata     FileMetadata
	root         string
	reusedChunks []bool
	completed    bool
	conflictFile string
	keepLocal    bool
	expires      time.Time
}

// Rabindra Neupane
// transferReceiver stores active transfers and uses one lock to prevent chunk
// writes from racing with final verification and reconstruction.
type transferReceiver struct {
	mutex            sync.Mutex
	projectRoot      string
	reconstruct      func(FileMetadata, string) error
	transferAccepted func()
	registry         *DeviceRegistry
	chunkIndex       *ChunkFileIndex
	transfers        map[string]*incomingTransfer
	stagingTTL       time.Duration
	cleanupInterval  time.Duration
}

// Rabindra Neupane
// newTransferReceiver creates the shared state used by all transfer endpoints.
func newTransferReceiver(root string, reconstruct func(FileMetadata, string) error, transferAccepted func(), registry *DeviceRegistry, chunkIndex *ChunkFileIndex) *transferReceiver {
	return &transferReceiver{
		projectRoot:      root,
		reconstruct:      reconstruct,
		transferAccepted: transferAccepted,
		registry:         registry,
		chunkIndex:       chunkIndex,
		transfers:        make(map[string]*incomingTransfer),
		stagingTTL:       defaultTransferStagingTTL,
		cleanupInterval:  defaultTransferCleanupInterval,
	}
}

// Rabindra Neupane
// NewTransferHandlerWithContext sets up the mTLS transfer routes and runs background staging cleanup.
func NewTransferHandlerWithContext(cleanupContext context.Context, root string, reconstruct func(FileMetadata, string) error, transferAccepted func(), registry *DeviceRegistry, chunkIndex *ChunkFileIndex) http.Handler {
	receiver := newTransferReceiver(root, reconstruct, transferAccepted, registry, chunkIndex)
	if cleanupContext != nil {
		go receiver.cleanupLoop(cleanupContext)
	}
	transferRoutes := http.NewServeMux()
	transferRoutes.HandleFunc("/transfer/start", receiver.start)
	transferRoutes.HandleFunc("/transfer/chunk", receiver.chunk)
	transferRoutes.HandleFunc("/transfer/complete", receiver.complete)
	return transferRoutes
}

// cleanupLoop periodically clears expired or abandoned staging folders.
func (receiver *transferReceiver) cleanupLoop(cleanupContext context.Context) {
	cleanupInterval := receiver.cleanupInterval
	if cleanupInterval <= 0 {
		cleanupInterval = defaultTransferCleanupInterval
	}
	cleanupTicker := time.NewTicker(cleanupInterval)
	defer cleanupTicker.Stop()
	for {
		select {
		case <-cleanupContext.Done():
			return
		case <-cleanupTicker.C:
			receiver.cleanupExpiredAndStaleStaging()
		}
	}
}

// cleanupExpiredAndStaleStaging deletes expired in-memory transfers and leftover staging folders.
func (receiver *transferReceiver) cleanupExpiredAndStaleStaging() {
	currentTime := time.Now()
	stagingTTL := receiver.stagingTTL
	if stagingTTL <= 0 {
		stagingTTL = defaultTransferStagingTTL
	}

	receiver.mutex.Lock()
	activeRoots := make(map[string]bool)
	for transferID, transfer := range receiver.transfers {
		if currentTime.After(transfer.expires) {
			os.RemoveAll(transfer.root)
			delete(receiver.transfers, transferID)
			continue
		}
		if transfer.root != "" {
			activeRoots[filepath.Clean(transfer.root)] = true
		}
	}
	receiver.mutex.Unlock()

	stagingParent := filepath.Join(receiver.projectRoot, "File Chunks", ".transfers")
	folderEntries, folderReadError := os.ReadDir(stagingParent)
	if folderReadError != nil {
		return
	}
	for _, entry := range folderEntries {
		if !entry.IsDir() {
			continue
		}
		candidateFolder := filepath.Clean(filepath.Join(stagingParent, entry.Name()))
		if activeRoots[candidateFolder] {
			continue
		}
		entryInfo, infoReadError := entry.Info()
		if infoReadError == nil && currentTime.Sub(entryInfo.ModTime()) > stagingTTL {
			_ = os.RemoveAll(candidateFolder)
		}
	}
}

// Rabindra Neupane
// start validates the proposed file, creates an isolated staging folder, and
// returns only the chunk indexes that cannot be reused from verified storage.
func (receiver *transferReceiver) start(responseWriter http.ResponseWriter, request *http.Request) {
	// Validate that transfer creation uses POST.
	if request.Method != http.MethodPost {
		responseWriter.Header().Set("Allow", "POST")
		http.Error(responseWriter, "Only POST requests are allowed", 405)
		return
	}
	certificateDeviceID, authenticationError := authenticatePeerMTLS(receiver.registry, request, "")
	if authenticationError != nil {
		http.Error(responseWriter, authenticationError.Error(), http.StatusUnauthorized)
		return
	}

	// Read one strict metadata object from the request.
	var metadata FileMetadata
	if metadataReadingError := readTransferJSON(responseWriter, request, &metadata); metadataReadingError != nil {
		http.Error(responseWriter, "Invalid transfer metadata", 400)
		return
	}
	// Validate file identity, sizes, versions, and hashes before creating files.
	if metadataValidationError := validateFileMetadata(metadata); metadataValidationError != nil {
		http.Error(responseWriter, metadataValidationError.Error(), 400)
		return
	}
	if metadata.DeviceID != certificateDeviceID {
		http.Error(responseWriter, "Sender device identity does not match authenticated mTLS certificate", http.StatusUnauthorized)
		return
	}
	// Check the chunk size before any receiver allocation.
	if metadata.ChunkSize > maxTransferChunkSize {
		http.Error(responseWriter, "Chunk size exceeds 16 MiB transfer limit", 400)
		return
	}

	// Lock active transfer state while cleaning expired entries and checking per-peer limits.
	receiver.mutex.Lock()
	defer receiver.mutex.Unlock()
	currentTime := time.Now()
	activeForSender := 0
	for transferID, transfer := range receiver.transfers {
		if currentTime.After(transfer.expires) {
			os.RemoveAll(transfer.root)
			delete(receiver.transfers, transferID)
			continue
		}
		if transfer.senderKey == certificateDeviceID && !transfer.completed {
			activeForSender++
		}
	}
	// Enforce per-peer concurrency cap so one peer cannot starve other devices.
	if activeForSender >= maxConcurrentTransfersPerPeer {
		http.Error(responseWriter, "Too many concurrent transfers for this peer", http.StatusTooManyRequests)
		return
	}
	// Check the global active-transfer limit before creating more state.
	if len(receiver.transfers) >= 64 {
		http.Error(responseWriter, "Too many active transfers", 503)
		return
	}
	// Create a random transfer ID that cannot be guessed from a file name.
	var token [16]byte
	if _, transferIDGenerationError := rand.Read(token[:]); transferIDGenerationError != nil {
		http.Error(responseWriter, "Cannot create transfer ID", 500)
		return
	}
	// Create the shared parent used for isolated incoming transfers.
	transferID := hex.EncodeToString(token[:])
	staging := filepath.Join(receiver.projectRoot, "File Chunks", ".transfers")
	// Create the parent folder when this is the first transfer.
	if stagingDirectoryCreationError := os.MkdirAll(staging, 0755); stagingDirectoryCreationError != nil {
		http.Error(responseWriter, "Cannot create transfer storage", 500)
		return
	}
	// Create a unique staging folder with the sanitized file name first for readability.
	stagingName := strings.NewReplacer("/", "_", "\\", "_", "*", "_").Replace(metadata.FileName)
	root, transferDirectoryCreationError := os.MkdirTemp(staging, stagingName+"-incoming-")
	// Check that the isolated transfer folder was created.
	if transferDirectoryCreationError != nil {
		http.Error(responseWriter, "Cannot create transfer folder", 500)
		return
	}
	// Create the file-specific chunk folder inside this transfer (including any subfolders).
	folder := filepath.Join(root, filepath.FromSlash(metadata.FileName))
	// Check that the chunk folder is ready before staging data.
	if chunkDirectoryCreationError := os.MkdirAll(folder, 0755); chunkDirectoryCreationError != nil {
		http.Error(responseWriter, "Cannot create chunk folder", 500)
		return
	}
	// Collect prior staging directories for this file so interrupted transfers can resume verified chunks.
	previousStagingFolders := findPriorStagingFolders(staging, stagingName+"-incoming-", root)

	// Create the list of chunks that the sender must upload.
	needed := make([]int, 0)
	reusedChunks := make([]bool, len(metadata.ChunkHashes))
	// Verify each cached chunk before deciding whether it can be reused.
	for index := range metadata.ChunkHashes {
		name := fmt.Sprintf("chunk_%d.chunk", index)
		// Read cached bytes only when their size and hash match this file version.
		_, storedChunkReadingError := readVerifiedChunk(filepath.Join(receiver.projectRoot, "File Chunks", metadata.FileName, name), metadata, index)
		// Check older staging folders in case an earlier interrupted transfer already saved this chunk.
		if os.IsNotExist(storedChunkReadingError) ||
			errors.Is(storedChunkReadingError, ErrReceivedChunkIntegrity) {
			if resumedData, resumed := readResumedStagedChunk(previousStagingFolders, metadata, index); resumed {
				stagedPath := filepath.Join(folder, name)
				if stagedWriteError := os.WriteFile(stagedPath, resumedData, 0644); stagedWriteError == nil {
					continue
				}
			}
			needed = append(needed, index)
			continue
		}
		// Stop when cached chunk storage fails for another reason.
		if storedChunkReadingError != nil {
			http.Error(responseWriter, "Cannot read cached chunk", 500)
			return
		}
		// Remember verified cached data without copying it during transfer startup.
		reusedChunks[index] = true
	}
	// Save the active transfer and reply with only the missing chunk indexes.
	stagingTTL := receiver.stagingTTL
	if stagingTTL <= 0 {
		stagingTTL = defaultTransferStagingTTL
	}
	receiver.transfers[transferID] = &incomingTransfer{senderKey: certificateDeviceID, metadata: metadata, root: root, reusedChunks: reusedChunks, expires: time.Now().Add(stagingTTL)}
	writeTransferJSON(responseWriter, TransferPlan{TransferID: transferID, NeededChunks: needed})
}

// Nisham Karki
// readVerifiedChunk reads a stored or staged chunk and verifies it before
// FileSync is allowed to reuse the bytes.
func readVerifiedChunk(
	path string,
	metadata FileMetadata,
	index int,
) ([]byte, error) {

	// Determine the valid size for this chunk using the transfer metadata.
	expectedSize, expectedSizeError :=
		expectedReceivedChunkSize(metadata, index)

	if expectedSizeError != nil {
		return nil, expectedSizeError
	}

	// Open the chunk selected for verification.
	file, chunkFileOpeningError := os.Open(path)
	if chunkFileOpeningError != nil {
		return nil, chunkFileOpeningError
	}

	defer file.Close()

	// Read one extra byte so an oversized chunk cannot be silently accepted.
	chunkData, chunkFileReadingError :=
		io.ReadAll(
			io.LimitReader(
				file,
				expectedSize+1,
			),
		)

	if chunkFileReadingError != nil {
		return nil, chunkFileReadingError
	}

	// Nisham Karki:
	// Recalculate SHA-256 from the actual stored bytes and check metadata,
	// chunk index, expected size and content hash.
	if integrityVerificationError :=
		ValidateReceivedChunkIntegrity(
			metadata,
			index,
			chunkData,
		); integrityVerificationError != nil {

		return nil, integrityVerificationError
	}

	return chunkData, nil
}

// Nisham Karki / Rabindra Neupane
// chunk receives one chunk from another FileSync device.
//
// Rabindra's networking layer owns the HTTP transfer and temporary staging.
// Nisham's integrity layer verifies the received bytes before they are
// allowed to be written into that staging area.
func (receiver *transferReceiver) chunk(
	responseWriter http.ResponseWriter,
	request *http.Request,
) {

	// Only POST requests can upload chunk data.
	if request.Method != http.MethodPost {
		responseWriter.Header().Set("Allow", "POST")
		http.Error(
			responseWriter,
			"Only POST requests are allowed",
			http.StatusMethodNotAllowed,
		)
		return
	}

	// Rabindra Neupane:
	// Confirm that the sending peer has a valid mTLS identity.
	certificateDeviceID, authenticationError :=
		authenticatePeerMTLS(
			receiver.registry,
			request,
			"",
		)

	if authenticationError != nil {
		http.Error(
			responseWriter,
			authenticationError.Error(),
			http.StatusUnauthorized,
		)
		return
	}

	// Look up the active transfer.
	receiver.mutex.Lock()

	transfer := receiver.transfers[request.URL.Query().Get("transferId")]

	receiver.mutex.Unlock()

	if transfer == nil {
		http.Error(
			responseWriter,
			"Unknown or expired transfer",
			http.StatusNotFound,
		)
		return
	}

	// Allow parallel reads/uploads while preventing completion from
	// running at the same time.
	transfer.mu.RLock()
	defer transfer.mu.RUnlock()

	// Make sure this transfer belongs to the authenticated sender.
	if transfer.senderKey != certificateDeviceID {
		http.Error(
			responseWriter,
			"Transfer belongs to a different peer",
			http.StatusUnauthorized,
		)
		return
	}

	// Reject expired transfers.
	if time.Now().After(transfer.expires) {
		http.Error(
			responseWriter,
			"Unknown or expired transfer",
			http.StatusNotFound,
		)
		return
	}

	// Do not allow more chunk uploads after completion.
	if transfer.completed {
		http.Error(
			responseWriter,
			"Transfer already completed",
			http.StatusConflict,
		)
		return
	}

	// Read the requested chunk index.
	index, chunkIndexParsingError :=
		strconv.Atoi(
			request.URL.Query().Get("chunkIndex"),
		)

	if chunkIndexParsingError != nil ||
		index < 0 ||
		index >= len(transfer.metadata.ChunkHashes) {

		http.Error(
			responseWriter,
			"Invalid chunk index",
			http.StatusBadRequest,
		)
		return
	}

	// Nisham Karki:
	// Determine exactly how many bytes this chunk is supposed to contain.
	expectedSize, expectedSizeError :=
		expectedReceivedChunkSize(
			transfer.metadata,
			index,
		)

	if expectedSizeError != nil {
		http.Error(
			responseWriter,
			expectedSizeError.Error(),
			http.StatusBadRequest,
		)
		return
	}

	// Limit the upload before loading it into memory.
	request.Body =
		http.MaxBytesReader(
			responseWriter,
			request.Body,
			expectedSize+1,
		)

	chunkData, chunkBodyReadingError :=
		io.ReadAll(request.Body)

	if chunkBodyReadingError != nil {
		http.Error(
			responseWriter,
			"Cannot read received chunk",
			http.StatusBadRequest,
		)
		return
	}

	// ============================================================
	// NISHAM KARKI — RECEIVED-CHUNK INTEGRITY VERIFICATION
	// ============================================================
	//
	// Nothing is written to disk before this succeeds.
	//
	// ValidateReceivedChunkIntegrity checks:
	//     - transfer metadata
	//     - chunk index
	//     - expected byte size
	//     - independently calculated SHA-256
	//     - expected SHA-256 from metadata
	//
	// A corrupted or incomplete chunk therefore never enters the
	// valid staging set.
	integrityVerificationError :=
		ValidateReceivedChunkIntegrity(
			transfer.metadata,
			index,
			chunkData,
		)

	if integrityVerificationError != nil {

		// Give the synchronization layer a machine-readable reason.
		var integrityError *ReceivedChunkIntegrityError

		if errors.As(
			integrityVerificationError,
			&integrityError,
		) {
			responseWriter.Header().Set(
				"X-FileSync-Integrity-Code",
				string(integrityError.Code),
			)
		}

		fmt.Printf(
			"Integrity verification rejected chunk %d of %s: %v\n",
			index,
			transfer.metadata.FileName,
			integrityVerificationError,
		)

		http.Error(
			responseWriter,
			integrityVerificationError.Error(),
			http.StatusConflict,
		)

		return
	}

	// Only verified bytes reach the temporary transfer folder.
	path :=
		filepath.Join(
			transfer.root,
			filepath.FromSlash(transfer.metadata.FileName),
			fmt.Sprintf(
				"chunk_%d.chunk",
				index,
			),
		)

	if chunkWritingError :=
		os.WriteFile(
			path,
			chunkData,
			0644,
		); chunkWritingError != nil {

		http.Error(
			responseWriter,
			"Cannot save verified chunk",
			http.StatusInternalServerError,
		)

		return
	}

	fmt.Printf(
		"Integrity verified: %s chunk %d accepted (%d bytes)\n",
		transfer.metadata.FileName,
		index,
		len(chunkData),
	)

	responseWriter.WriteHeader(http.StatusOK)
}

// Rabindra Neupane
// complete verifies every staged chunk, reconstructs and applies the file, then
// caches chunks only when the application accepts the completed transfer.
func (receiver *transferReceiver) complete(responseWriter http.ResponseWriter, httpRequest *http.Request) {
	// Validate that completion uses POST.
	if httpRequest.Method != http.MethodPost {
		responseWriter.Header().Set("Allow", "POST")
		http.Error(responseWriter, "Only POST requests are allowed", 405)
		return
	}
	certificateDeviceID, authenticationError := authenticatePeerMTLS(receiver.registry, httpRequest, "")
	if authenticationError != nil {
		http.Error(responseWriter, authenticationError.Error(), http.StatusUnauthorized)
		return
	}
	// Read the transfer ID from one strict JSON object.
	var completionRequest struct {
		TransferID string `json:"transferId"`
	}
	// Decode the transfer ID and reject malformed completion data.
	if completionRequestReadingError := readTransferJSON(responseWriter, httpRequest, &completionRequest); completionRequestReadingError != nil {
		http.Error(responseWriter, "Invalid completion request", 400)
		return
	}
	// Look up the transfer briefly, then take its write lock until completion finishes.
	receiver.mutex.Lock()
	transfer := receiver.transfers[completionRequest.TransferID]
	receiver.mutex.Unlock()
	if transfer == nil {
		http.Error(responseWriter, "Unknown or expired transfer", 404)
		return
	}
	transfer.mu.Lock()
	defer transfer.mu.Unlock()
	if transfer.senderKey != certificateDeviceID {
		http.Error(responseWriter, "Transfer belongs to a different peer", http.StatusUnauthorized)
		return
	}
	if time.Now().After(transfer.expires) {
		http.Error(responseWriter, "Unknown or expired transfer", 404)
		return
	}
	// Return the saved result when a completion request is retried.
	if transfer.completed {
		writeTransferJSON(responseWriter, TransferCompletion{TransferID: completionRequest.TransferID, Completed: transfer.conflictFile == "" && !transfer.keepLocal, ConflictFile: transfer.conflictFile, KeepLocal: transfer.keepLocal, FileHash: transfer.metadata.FileHash})
		return
	}
	// Materialize only the cached chunks selected during transfer planning.
	for index, reusedChunk := range transfer.reusedChunks {
		if !reusedChunk {
			continue
		}
		chunkName := fmt.Sprintf("chunk_%d.chunk", index)
		cachedChunkPath := filepath.Join(receiver.projectRoot, "File Chunks", transfer.metadata.FileName, chunkName)
		chunkData, cachedChunkReadingError := readVerifiedChunk(cachedChunkPath, transfer.metadata, index)
		if cachedChunkReadingError != nil {
			reportTransferFailure(responseWriter, completionRequest.TransferID, transfer.metadata.FileName, fmt.Sprintf("Read cached chunk %d", index), cachedChunkReadingError, 409)
			return
		}
		stagedChunkPath := filepath.Join(transfer.root, transfer.metadata.FileName, chunkName)
		if stagedChunkWritingError := os.WriteFile(stagedChunkPath, chunkData, 0644); stagedChunkWritingError != nil {
			reportTransferFailure(responseWriter, completionRequest.TransferID, transfer.metadata.FileName, fmt.Sprintf("Stage cached chunk %d", index), stagedChunkWritingError, 500)
			return
		}
	}
	// Verify every staged chunk again before reconstruction, falling back to peer retrieval if needed.
	for index := range transfer.metadata.ChunkHashes {
		chunkPath := filepath.Join(transfer.root, transfer.metadata.FileName, fmt.Sprintf("chunk_%d.chunk", index))
		if _, chunkVerificationError := readVerifiedChunk(chunkPath, transfer.metadata, index); chunkVerificationError != nil {
			if receiver.registry != nil &&
				receiver.registry.Status().Registered {

				peerChunkData, _, peerRetrievalError :=
					receiver.registry.RetrieveChunk(
						httpRequest.Context(),
						transfer.metadata.ChunkHashes[index],
					)

				if peerRetrievalError == nil {

					// Nisham Karki:
					// Verify recovered peer bytes before they enter this transfer's
					// staging folder.
					peerIntegrityError :=
						ValidateReceivedChunkIntegrity(
							transfer.metadata,
							index,
							peerChunkData,
						)

					if peerIntegrityError == nil {

						stagedWriteError :=
							os.WriteFile(
								chunkPath,
								peerChunkData,
								0644,
							)

						if stagedWriteError == nil {
							fmt.Printf(
								"Recovered and integrity-verified chunk %d for %s from another peer\n",
								index,
								transfer.metadata.FileName,
							)

							continue
						}
					}
				}
			}
			reportTransferFailure(responseWriter, completionRequest.TransferID, transfer.metadata.FileName, fmt.Sprintf("Verify chunk %d", index), chunkVerificationError, 409)
			return
		}
	}
	// Reconstruction implementation: Nisham Karki.
	// Check that the application supplied its reconstruction callback.
	if receiver.reconstruct == nil {
		http.Error(responseWriter, "Reconstruction unavailable", 500)
		return
	}
	// Reconstruct and apply the fully verified incoming version.
	if reconstructionError := receiver.reconstruct(transfer.metadata, transfer.root); reconstructionError != nil {
		// Check whether the receiver intentionally kept a newer local version.
		var keepLocalError *KeepLocalError
		if errors.As(reconstructionError, &keepLocalError) {
			transfer.completed, transfer.keepLocal = true, true
			os.RemoveAll(transfer.root)
			writeTransferJSON(responseWriter, TransferCompletion{TransferID: completionRequest.TransferID, KeepLocal: true})
			return
		}
		// Check whether both devices changed the file and a copy was preserved.
		var conflictError *SyncConflictError
		if errors.As(reconstructionError, &conflictError) {
			transfer.completed = true
			transfer.conflictFile = conflictError.ConflictFile
			os.RemoveAll(transfer.root)
			writeTransferJSON(responseWriter, TransferCompletion{TransferID: completionRequest.TransferID, ConflictFile: conflictError.ConflictFile})
			return
		}
		// Respond with the failing application stage for all other errors.
		reportTransferFailure(responseWriter, completionRequest.TransferID, transfer.metadata.FileName, "Apply verified file", reconstructionError, 500)
		return
	}
	// Save verified chunks for reuse only after the file was accepted and index them.
	if verifiedChunkCachingError := cacheVerifiedTransfer(receiver.projectRoot, transfer.root, transfer.metadata, receiver.chunkIndex); verifiedChunkCachingError != nil {
		reportTransferFailure(responseWriter, completionRequest.TransferID, transfer.metadata.FileName, "Cache verified chunks", verifiedChunkCachingError, 500)
		return
	}
	// Clean up completed staging folder and any prior interrupted staging folders for this file.
	cleanupFileStagingFolders(filepath.Join(receiver.projectRoot, "File Chunks", ".transfers"), strings.ReplaceAll(transfer.metadata.FileName, "*", "_")+"-incoming-")
	// Report the accepted cache after every chunk is safely available to peers.
	if receiver.transferAccepted != nil {
		go receiver.transferAccepted()
	}
	// Save the successful result so a lost acknowledgement can be retried safely.
	transfer.completed = true
	// Respond with the verified complete-file hash.
	writeTransferJSON(responseWriter, TransferCompletion{TransferID: completionRequest.TransferID, Completed: true, FileHash: transfer.metadata.FileHash})
}

// findPriorStagingFolders returns older staging directories for the same file so transfers can resume cleanly.
func findPriorStagingFolders(stagingRoot, prefix, currentRoot string) []string {
	folderEntries, directoryReadError := os.ReadDir(stagingRoot)
	if directoryReadError != nil {
		return nil
	}
	var matchingFolders []string
	for _, entry := range folderEntries {
		if !entry.IsDir() || !strings.HasPrefix(entry.Name(), prefix) {
			continue
		}
		candidateFolder := filepath.Join(stagingRoot, entry.Name())
		if filepath.Clean(candidateFolder) != filepath.Clean(currentRoot) {
			matchingFolders = append(matchingFolders, candidateFolder)
		}
	}
	return matchingFolders
}

func readResumedStagedChunk(priorFolders []string, metadata FileMetadata, chunkIndex int) ([]byte, bool) {
	chunkName := fmt.Sprintf("chunk_%d.chunk", chunkIndex)
	for _, folderPath := range priorFolders {
		chunkPath := filepath.Join(folderPath, metadata.FileName, chunkName)
		if chunkData, verifyError := readVerifiedChunk(chunkPath, metadata, chunkIndex); verifyError == nil {
			return chunkData, true
		}
	}
	return nil, false
}

func cleanupFileStagingFolders(stagingRoot, prefix string) {
	folderEntries, directoryReadError := os.ReadDir(stagingRoot)
	if directoryReadError != nil {
		return
	}
	for _, entry := range folderEntries {
		if entry.IsDir() && strings.HasPrefix(entry.Name(), prefix) {
			_ = os.RemoveAll(filepath.Join(stagingRoot, entry.Name()))
		}
	}
}
