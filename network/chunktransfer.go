// Author: Rabindra Neupane
//
// The chunk protocol negotiates which blocks the receiver already holds, stages incoming blocks,
// and finalizes a transfer after validation. Chunk retrieval also serves verified cached bytes to
// peers.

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
	// Cap how many unfinished transfers a single authenticated peer can hold.
	maxConcurrentTransfersPerPeer = 4

	// Staged transfers expire if they are not completed within this period.
	defaultTransferStagingTTL = time.Hour

	// Background cleanup periodically removes expired transfer staging folders.
	defaultTransferCleanupInterval = time.Minute
)

// incomingTransfer maintains one receiver-side staged transfer.
//
// Each session stores the authenticated sender, file metadata, reused chunks,
// uploaded chunks, final conflict state, and expiration time. The session
// mutex also prevents completion and incoming uploads from modifying the same
// transfer state at the same time.
type incomingTransfer struct {
	transferStateMutex     sync.RWMutex
	authenticatedSenderKey string
	incomingFileMetadata   FileMetadata
	transferStagingRoot    string
	reusedChunkCount       []bool
	receivedChunkMutex     sync.Mutex
	receivedChunkCount     map[int]int
	isTransferComplete     bool
	savedConflictFile      string
	keptLocalRevision      bool
	transferExpiryTime     time.Time
}

// transferReceiver manages all currently staged chunk transfers received
// through the HTTP transfer endpoints.
type transferReceiver struct {
	activeTransferMutex        sync.Mutex
	receiverProjectRoot        string
	applyReconstructedTransfer func(FileMetadata, string, ReceivedTransferStats) error
	onTransferAccepted         func()
	receiverDeviceRegistry     *DeviceRegistry
	cachedChunkFileIndex       *ChunkFileIndex
	activeTransferSessions     map[string]*incomingTransfer
	transferStagingTTL         time.Duration
	stagingCleanupInterval     time.Duration
}

// newTransferReceiver initializes the receiver state used by the transfer HTTP handlers and applies
// the default staging/cleanup intervals.
func newTransferReceiver(
	activeStorageRoot string,
	applyReconstructedTransfer func(FileMetadata, string, ReceivedTransferStats) error,
	onTransferAccepted func(),
	localDeviceRegistry *DeviceRegistry,
	requestedChunkIndex *ChunkFileIndex,
) *transferReceiver {
	return &transferReceiver{
		receiverProjectRoot:        activeStorageRoot,
		applyReconstructedTransfer: applyReconstructedTransfer,
		onTransferAccepted:         onTransferAccepted,
		receiverDeviceRegistry:     localDeviceRegistry,
		cachedChunkFileIndex:       requestedChunkIndex,
		activeTransferSessions:     make(map[string]*incomingTransfer),
		transferStagingTTL:         defaultTransferStagingTTL,
		stagingCleanupInterval:     defaultTransferCleanupInterval,
	}
}

// NewTransferHandlerWithContext installs the three endpoints used by FileSync's incremental
// transfer protocol and starts staging cleanup.
//
// /transfer/start    negotiates which chunks are needed.
// /transfer/chunk    receives one verified chunk.
// /transfer/complete verifies and applies the completed staged transfer.
func NewTransferHandlerWithContext(
	operationRequestContext context.Context,
	activeStorageRoot string,
	applyReconstructedTransfer func(FileMetadata, string, ReceivedTransferStats) error,
	onTransferAccepted func(),
	localDeviceRegistry *DeviceRegistry,
	requestedChunkIndex *ChunkFileIndex,
) http.Handler {
	incomingTransferReceiver := newTransferReceiver(
		activeStorageRoot,
		applyReconstructedTransfer,
		onTransferAccepted,
		localDeviceRegistry,
		requestedChunkIndex,
	)

	// Cleanup follows the supplied context so it stops with the network service.
	if operationRequestContext != nil {
		go incomingTransferReceiver.runTransferCleanupLoop(operationRequestContext)
	}

	// Give the chunk protocol its own route table for the stages of a transfer.
	httpRouteMultiplexer := http.NewServeMux()
	httpRouteMultiplexer.HandleFunc("/transfer/start", incomingTransferReceiver.startStagedChunkTransfer)
	httpRouteMultiplexer.HandleFunc("/transfer/chunk", incomingTransferReceiver.receiveTransferChunk)
	httpRouteMultiplexer.HandleFunc("/transfer/complete", incomingTransferReceiver.completeStagedChunkTransfer)

	return httpRouteMultiplexer
}

// runTransferCleanupLoop periodically removes expired receiver sessions and stale
// staging directories until the parent network context is cancelled.
func (incomingTransferReceiver *transferReceiver) runTransferCleanupLoop(operationRequestContext context.Context) {
	cleanupTickerInterval := incomingTransferReceiver.stagingCleanupInterval
	if cleanupTickerInterval <= 0 {
		cleanupTickerInterval = defaultTransferCleanupInterval
	}

	maintenanceTimerTick := time.NewTicker(cleanupTickerInterval)
	defer maintenanceTimerTick.Stop()

	for {
		select {
		// Exit this wait when the context is canceled or reaches its deadline.
		case <-operationRequestContext.Done():
			return

		case <-maintenanceTimerTick.C:
			incomingTransferReceiver.cleanupExpiredAndStaleStaging()
		}
	}
}

// cleanupExpiredAndStaleStaging clears expired in-memory transfers and old
// staging folders abandoned by expired or ended transfers.
func (incomingTransferReceiver *transferReceiver) cleanupExpiredAndStaleStaging() {
	currentReferenceTime := time.Now()

	transferSessionTTL := incomingTransferReceiver.transferStagingTTL
	if transferSessionTTL <= 0 {
		transferSessionTTL = defaultTransferStagingTTL
	}

	/*
		First clean the active transfer map and collect the staging directories
		that still belong to valid sessions. Those directories must not be
		removed by the filesystem cleanup below.
	*/
	incomingTransferReceiver.activeTransferMutex.Lock()

	activeStagingDirectories := make(map[string]bool)

	for activeSessionID, activeTransferSession := range incomingTransferReceiver.activeTransferSessions {
		if currentReferenceTime.After(activeTransferSession.transferExpiryTime) {
			os.RemoveAll(activeTransferSession.transferStagingRoot)
			delete(incomingTransferReceiver.activeTransferSessions, activeSessionID)
			continue
		}

		if activeTransferSession.transferStagingRoot != "" {
			activeStagingDirectories[filepath.Clean(activeTransferSession.transferStagingRoot)] = true
		}
	}

	incomingTransferReceiver.activeTransferMutex.Unlock()

	/*
		Then scan the staging directory for abandoned folders left by previous
		sessions or interrupted runs. Only directories older than the TTL and
		not referenced by a current transfer are removed.
	*/
	baseStagingDirectory := filepath.Join(
		incomingTransferReceiver.receiverProjectRoot,
		"File Chunks",
		".transfers",
	)

	currentDirectoryEntries, directoryReadError := os.ReadDir(baseStagingDirectory)
	if directoryReadError != nil {
		return
	}

	for _, currentDirectoryEntry := range currentDirectoryEntries {
		if !currentDirectoryEntry.IsDir() {
			continue
		}

		targetDirectoryPath := filepath.Clean(
			filepath.Join(baseStagingDirectory, currentDirectoryEntry.Name()),
		)

		if activeStagingDirectories[targetDirectoryPath] {
			continue
		}

		if currentFileDetails, fileStatusError := currentDirectoryEntry.Info(); fileStatusError == nil &&
			currentReferenceTime.Sub(currentFileDetails.ModTime()) > transferSessionTTL {
			_ = os.RemoveAll(targetDirectoryPath)
		}
	}
}

// startStagedChunkTransfer begins a new incoming incremental transfer.
//
// The sender is authenticated through mTLS, metadata is validated, reusable
// local chunks are detected, and the sender receives a TransferPlan listing
// only the chunk indexes that still need to be transmitted.
func (incomingTransferReceiver *transferReceiver) startStagedChunkTransfer(
	httpResponseWriter http.ResponseWriter,
	incomingHTTPRequest *http.Request,
) {
	if incomingHTTPRequest.Method != http.MethodPost {
		httpResponseWriter.Header().Set("Allow", "POST")
		http.Error(
			httpResponseWriter,
			"Only POST requests are allowed",
			http.StatusMethodNotAllowed,
		)
		return
	}

	/*
		Authenticate the sending peer using its mTLS certificate before trusting
		any transfer metadata supplied in the request body.
	*/
	authenticatedPeerID, peerAuthenticationError := authenticatePeerMTLS(
		incomingTransferReceiver.receiverDeviceRegistry,
		incomingHTTPRequest,
		"",
	)

	if peerAuthenticationError != nil {
		http.Error(
			httpResponseWriter,
			peerAuthenticationError.Error(),
			http.StatusUnauthorized,
		)
		return
	}

	var proposedFileMetadata FileMetadata

	if currentOperationError := readTransferJSON(httpResponseWriter, incomingHTTPRequest, &proposedFileMetadata); currentOperationError != nil {
		http.Error(
			httpResponseWriter,
			"Invalid transfer metadata",
			http.StatusBadRequest,
		)
		return
	}

	if currentOperationError := validateFileMetadata(proposedFileMetadata); currentOperationError != nil {
		http.Error(
			httpResponseWriter,
			currentOperationError.Error(),
			http.StatusBadRequest,
		)
		return
	}

	// The metadata sender ID must match the identity authenticated by mTLS.
	if proposedFileMetadata.RequestingDeviceID != authenticatedPeerID {
		http.Error(
			httpResponseWriter,
			"Sender device identity does not match authenticated mTLS certificate",
			http.StatusUnauthorized,
		)
		return
	}

	if proposedFileMetadata.FixedChunkSize > maxTransferChunkSize {
		http.Error(
			httpResponseWriter,
			"Chunk size exceeds 16 MiB transfer limit",
			http.StatusBadRequest,
		)
		return
	}

	/*
		Transfer creation is protected by the receiver mutex because this block
		removes expired sessions, checks concurrency limits, and adds the new
		session to the shared transfer map.
	*/
	incomingTransferReceiver.activeTransferMutex.Lock()
	defer incomingTransferReceiver.activeTransferMutex.Unlock()

	currentReferenceTime := time.Now()
	hasActivePeerCertificate := 0

	for matchingSessionID, activeTransferSession := range incomingTransferReceiver.activeTransferSessions {
		if currentReferenceTime.After(activeTransferSession.transferExpiryTime) {
			os.RemoveAll(activeTransferSession.transferStagingRoot)
			delete(incomingTransferReceiver.activeTransferSessions, matchingSessionID)
			continue
		}

		if activeTransferSession.authenticatedSenderKey == authenticatedPeerID && !activeTransferSession.isTransferComplete {
			hasActivePeerCertificate++
		}
	}

	if hasActivePeerCertificate >= maxConcurrentTransfersPerPeer {
		http.Error(
			httpResponseWriter,
			"Too many concurrent transfers for this peer",
			http.StatusTooManyRequests,
		)
		return
	}

	// Limit the total number of sessions staged by this receiver.
	if len(incomingTransferReceiver.activeTransferSessions) >= 64 {
		http.Error(
			httpResponseWriter,
			"Too many active transfers",
			http.StatusServiceUnavailable,
		)
		return
	}

	// Prepare a random transfer identifier instead of using predictable IDs.
	var uniqueRequestNonce [16]byte
	if _, inputReadError := rand.Read(uniqueRequestNonce[:]); inputReadError != nil {
		http.Error(
			httpResponseWriter,
			"Cannot create transfer ID",
			http.StatusInternalServerError,
		)
		return
	}

	activeTransferID := hex.EncodeToString(uniqueRequestNonce[:])

	/*
		Set up an isolated temporary staging directory. Chunks remain here until the transfer is
		complete and verified, preventing incomplete incoming data from being installed directly
		into the active workspace.
	*/
	baseStagingDirectory := filepath.Join(
		incomingTransferReceiver.receiverProjectRoot,
		"File Chunks",
		".transfers",
	)

	if directoryCreationError := os.MkdirAll(baseStagingDirectory, 0755); directoryCreationError != nil {
		http.Error(
			httpResponseWriter,
			"Cannot create transfer storage",
			http.StatusInternalServerError,
		)
		return
	}

	allowedPathPrefix := strings.NewReplacer(
		"/", "_",
		"\\", "_",
		"*", "_",
	).Replace(proposedFileMetadata.RelativeFileName)

	transferStagingRoot, currentOperationError := os.MkdirTemp(
		baseStagingDirectory,
		allowedPathPrefix+"-incoming-",
	)

	if currentOperationError != nil {
		http.Error(
			httpResponseWriter,
			"Cannot create transfer folder",
			http.StatusInternalServerError,
		)
		return
	}

	transferStagingDirectory := filepath.Join(
		transferStagingRoot,
		filepath.FromSlash(proposedFileMetadata.RelativeFileName),
	)

	if directoryCreationError := os.MkdirAll(transferStagingDirectory, 0755); directoryCreationError != nil {
		http.Error(
			httpResponseWriter,
			"Cannot create chunk folder",
			http.StatusInternalServerError,
		)
		return
	}

	/*
		Compare the expected chunk hashes against the receiver's existing cache.
		Valid cached chunks are marked for reuse. Missing or corrupt chunks can
		first be recovered from an older interrupted staging folder before the
		sender is asked to upload them again.
	*/
	previousStagingDirectories := findPriorStagingFolders(
		baseStagingDirectory,
		allowedPathPrefix+"-incoming-",
		transferStagingRoot,
	)

	missingChunkIndexes := make([]int, 0)
	wasChunkReused := make([]bool, len(proposedFileMetadata.OrderedChunkDigests))

	for currentChunkIndex := range proposedFileMetadata.OrderedChunkDigests {
		cachedChunkFileName := fmt.Sprintf(
			"chunk_%d.chunk",
			currentChunkIndex,
		)

		cachedChunkPath := filepath.Join(
			incomingTransferReceiver.receiverProjectRoot,
			"File Chunks",
			proposedFileMetadata.RelativeFileName,
			cachedChunkFileName,
		)

		_, inputReadError := readVerifiedChunk(
			cachedChunkPath,
			proposedFileMetadata,
			currentChunkIndex,
		)

		switch {
		case os.IsNotExist(inputReadError) ||
			inputReadError == errChunkMismatch ||
			errors.Is(inputReadError, ErrReceivedChunkIntegrity):

			// Resume a valid chunk from a previous incomplete transfer if possible.
			if wasTransferResumed, wasOperationSuccessful := readResumedStagedChunk(
				previousStagingDirectories,
				proposedFileMetadata,
				currentChunkIndex,
			); wasOperationSuccessful {
				if os.WriteFile(
					filepath.Join(transferStagingDirectory, cachedChunkFileName),
					wasTransferResumed,
					0644,
				) == nil {
					continue
				}
			}

			missingChunkIndexes = append(missingChunkIndexes, currentChunkIndex)

		case inputReadError != nil:
			http.Error(
				httpResponseWriter,
				"Cannot read cached chunk",
				http.StatusInternalServerError,
			)
			return

		default:
			wasChunkReused[currentChunkIndex] = true
		}
	}

	transferSessionTTL := incomingTransferReceiver.transferStagingTTL
	if transferSessionTTL <= 0 {
		transferSessionTTL = defaultTransferStagingTTL
	}

	// Record the negotiated session before returning its requested chunk indexes.
	incomingTransferReceiver.activeTransferSessions[activeTransferID] = &incomingTransfer{
		authenticatedSenderKey: authenticatedPeerID,
		incomingFileMetadata:   proposedFileMetadata,
		transferStagingRoot:    transferStagingRoot,
		reusedChunkCount:       wasChunkReused,
		receivedChunkCount:     make(map[int]int),
		transferExpiryTime:     time.Now().Add(transferSessionTTL),
	}

	writeTransferJSON(
		httpResponseWriter,
		TransferPlan{
			StagedTransferID:    activeTransferID,
			MissingChunkIndexes: missingChunkIndexes,
		},
	)
}

// errChunkMismatch determines a locally cached chunk whose size or content does not match the
// transfer metadata.
var errChunkMismatch = fmt.Errorf(
	"chunk size or hash mismatch",
)

// readVerifiedChunk reads a chunk from disk and verifies it against the expected size and
// SHA-based integrity metadata before returning its bytes.
func readVerifiedChunk(
	currentFilePath string,
	proposedFileMetadata FileMetadata,
	currentChunkIndex int,
) ([]byte, error) {
	openedInputFile, inputOpenError := os.Open(currentFilePath)
	if inputOpenError != nil {
		return nil, inputOpenError
	}

	defer openedInputFile.Close()

	/*
		Normal chunks use the configured chunk size. The final chunk may be
		shorter because it contains only the remaining bytes of the file.
	*/
	expectedPayloadSize := proposedFileMetadata.FixedChunkSize

	if currentChunkIndex == len(proposedFileMetadata.OrderedChunkDigests)-1 {
		expectedPayloadSize =
			proposedFileMetadata.FileContentSize -
				int64(currentChunkIndex)*proposedFileMetadata.FixedChunkSize
	}

	if expectedPayloadSize > maxTransferChunkSize {
		return nil, fmt.Errorf(
			"chunk size exceeds transfer limit",
		)
	}

	/*
		Load at most one byte beyond the expected size. This lets integrity
		validation detect an oversized chunk without loading unlimited data.
	*/
	chunkReadBuffer, inputOpenError := io.ReadAll(
		io.LimitReader(openedInputFile, expectedPayloadSize+1),
	)

	if inputOpenError != nil {
		return nil, inputOpenError
	}

	if currentOperationError := ValidateReceivedChunkIntegrity(
		proposedFileMetadata,
		currentChunkIndex,
		chunkReadBuffer,
	); currentOperationError != nil {
		return nil, currentOperationError
	}

	return chunkReadBuffer, nil
}

// receiveTransferChunk receives one chunk belonging to an existing transfer session.
//
// The peer identity, transfer ID, chunk index, payload size, and integrity are
// all checked before the chunk is written into the staging directory.
func (incomingTransferReceiver *transferReceiver) receiveTransferChunk(
	httpResponseWriter http.ResponseWriter,
	incomingHTTPRequest *http.Request,
) {
	if incomingHTTPRequest.Method != http.MethodPost {
		httpResponseWriter.Header().Set("Allow", "POST")
		http.Error(
			httpResponseWriter,
			"Only POST requests are allowed",
			http.StatusMethodNotAllowed,
		)
		return
	}

	authenticatedPeerID, peerAuthenticationError := authenticatePeerMTLS(
		incomingTransferReceiver.receiverDeviceRegistry,
		incomingHTTPRequest,
		"",
	)

	if peerAuthenticationError != nil {
		http.Error(
			httpResponseWriter,
			peerAuthenticationError.Error(),
			http.StatusUnauthorized,
		)
		return
	}

	// Locate the transfer without holding the receiver-wide mutex afterward.
	incomingTransferReceiver.activeTransferMutex.Lock()
	activeTransferSession :=
		incomingTransferReceiver.activeTransferSessions[incomingHTTPRequest.URL.Query().Get("transferId")]
	incomingTransferReceiver.activeTransferMutex.Unlock()

	if activeTransferSession == nil {
		http.Error(
			httpResponseWriter,
			"Unknown or expired transfer",
			http.StatusNotFound,
		)
		return
	}

	/*
		Hold the session read lock so finalization cannot modify or discard
		transfer state while this chunk upload is being validated and stored.
	*/
	activeTransferSession.transferStateMutex.RLock()
	defer activeTransferSession.transferStateMutex.RUnlock()

	// Bind the transfer session to the authenticated device that opened it before accepting
	// further work.
	if activeTransferSession.authenticatedSenderKey != authenticatedPeerID {
		http.Error(
			httpResponseWriter,
			"Transfer belongs to a different peer",
			http.StatusUnauthorized,
		)
		return
	}

	if time.Now().After(activeTransferSession.transferExpiryTime) {
		http.Error(
			httpResponseWriter,
			"Unknown or expired transfer",
			http.StatusNotFound,
		)
		return
	}

	if activeTransferSession.isTransferComplete {
		http.Error(
			httpResponseWriter,
			"Transfer already completed",
			http.StatusConflict,
		)
		return
	}

	// The chunk index must refer to one of the hashes declared at transfer start.
	currentChunkIndex, integerParsingError := strconv.Atoi(
		incomingHTTPRequest.URL.Query().Get("chunkIndex"),
	)

	if integerParsingError != nil ||
		currentChunkIndex < 0 ||
		currentChunkIndex >= len(activeTransferSession.incomingFileMetadata.OrderedChunkDigests) {
		http.Error(
			httpResponseWriter,
			"Invalid chunk index",
			http.StatusBadRequest,
		)
		return
	}

	expectedPayloadSize := activeTransferSession.incomingFileMetadata.FixedChunkSize

	if currentChunkIndex == len(activeTransferSession.incomingFileMetadata.OrderedChunkDigests)-1 {
		expectedPayloadSize =
			activeTransferSession.incomingFileMetadata.FileContentSize -
				int64(currentChunkIndex)*activeTransferSession.incomingFileMetadata.FixedChunkSize
	}

	if expectedPayloadSize > maxTransferChunkSize {
		http.Error(
			httpResponseWriter,
			"Chunk exceeds transfer limit",
			http.StatusBadRequest,
		)
		return
	}

	/*
		Cap the HTTP body before reading it so a peer cannot send an arbitrarily large payload
		for a small expected chunk.
	*/
	incomingHTTPRequest.Body = http.MaxBytesReader(
		httpResponseWriter,
		incomingHTTPRequest.Body,
		expectedPayloadSize+1,
	)

	requestPayloadBytes, integerParsingError := io.ReadAll(incomingHTTPRequest.Body)
	if integerParsingError != nil {
		http.Error(
			httpResponseWriter,
			"Cannot read chunk",
			http.StatusBadRequest,
		)
		return
	}

	// Refuse the chunk unless its expected size and hash both match.
	if currentOperationError := ValidateReceivedChunkIntegrity(
		activeTransferSession.incomingFileMetadata,
		currentChunkIndex,
		requestPayloadBytes,
	); currentOperationError != nil {
		http.Error(
			httpResponseWriter,
			"Chunk size or hash mismatch",
			http.StatusBadRequest,
		)
		return
	}

	destinationFilePath := filepath.Join(
		activeTransferSession.transferStagingRoot,
		activeTransferSession.incomingFileMetadata.RelativeFileName,
		fmt.Sprintf("chunk_%d.chunk", currentChunkIndex),
	)

	if fileWriteError := os.WriteFile(
		destinationFilePath,
		requestPayloadBytes,
		0644,
	); fileWriteError != nil {
		http.Error(
			httpResponseWriter,
			"Cannot save chunk",
			http.StatusInternalServerError,
		)
		return
	}

	// Tally each verified chunk once even when the sender retries an upload.
	activeTransferSession.receivedChunkMutex.Lock()
	activeTransferSession.receivedChunkCount[currentChunkIndex] = len(requestPayloadBytes)
	activeTransferSession.receivedChunkMutex.Unlock()

	httpResponseWriter.WriteHeader(http.StatusOK)
}

// completeStagedChunkTransfer finalizes a staged transfer.
//
// It verifies/materializes every required chunk, passes the complete staged
// file to reconstruction, handles conflict outcomes, caches accepted chunks,
// and returns a TransferCompletion result to the sender.
func (incomingTransferReceiver *transferReceiver) completeStagedChunkTransfer(
	httpResponseWriter http.ResponseWriter,
	incomingHTTPRequest *http.Request,
) {
	if incomingHTTPRequest.Method != http.MethodPost {
		httpResponseWriter.Header().Set("Allow", "POST")
		http.Error(
			httpResponseWriter,
			"Only POST requests are allowed",
			http.StatusMethodNotAllowed,
		)
		return
	}

	authenticatedPeerID, peerAuthenticationError := authenticatePeerMTLS(
		incomingTransferReceiver.receiverDeviceRegistry,
		incomingHTTPRequest,
		"",
	)

	if peerAuthenticationError != nil {
		http.Error(
			httpResponseWriter,
			peerAuthenticationError.Error(),
			http.StatusUnauthorized,
		)
		return
	}

	var outgoingHTTPRequest struct {
		CompletedTransferID string `json:"transferId"`
	}

	if currentOperationError := readTransferJSON(
		httpResponseWriter,
		incomingHTTPRequest,
		&outgoingHTTPRequest,
	); currentOperationError != nil {
		http.Error(
			httpResponseWriter,
			"Invalid completion request",
			http.StatusBadRequest,
		)
		return
	}

	incomingTransferReceiver.activeTransferMutex.Lock()
	activeTransferSession := incomingTransferReceiver.activeTransferSessions[outgoingHTTPRequest.CompletedTransferID]
	incomingTransferReceiver.activeTransferMutex.Unlock()

	if activeTransferSession == nil {
		http.Error(
			httpResponseWriter,
			"Unknown or expired transfer",
			http.StatusNotFound,
		)
		return
	}

	/*
		Completion takes the exclusive session lock so no additional chunk
		uploads can modify the staged transfer while it is being verified and
		applied.
	*/
	activeTransferSession.transferStateMutex.Lock()
	defer activeTransferSession.transferStateMutex.Unlock()

	// Bind the transfer session to the authenticated device that opened it before accepting
	// further work.
	if activeTransferSession.authenticatedSenderKey != authenticatedPeerID {
		http.Error(
			httpResponseWriter,
			"Transfer belongs to a different peer",
			http.StatusUnauthorized,
		)
		return
	}

	if time.Now().After(activeTransferSession.transferExpiryTime) {
		http.Error(
			httpResponseWriter,
			"Unknown or expired transfer",
			http.StatusNotFound,
		)
		return
	}

	/*
		Repeated completion requests can reuse the saved result. If the sender receives an
		uncertain response, return the already recorded final outcome instead
		of reconstructing the file again.
	*/
	if activeTransferSession.isTransferComplete {
		writeTransferJSON(
			httpResponseWriter,
			TransferCompletion{
				CompletedTransferID: outgoingHTTPRequest.CompletedTransferID,
				IsTransferComplete: activeTransferSession.savedConflictFile == "" &&
					!activeTransferSession.keptLocalRevision,
				SavedConflictFile:  activeTransferSession.savedConflictFile,
				KeptLocalRevision:  activeTransferSession.keptLocalRevision,
				VerifiedFileDigest: activeTransferSession.incomingFileMetadata.WholeFileDigest,
			},
		)

		return
	}

	/*
		Bring reusable cached chunks into the staging directory and then verify each chunk
		before reconstruction is allowed to begin.
	*/
	if !incomingTransferReceiver.materializeAndVerifyStaging(
		httpResponseWriter,
		incomingHTTPRequest,
		outgoingHTTPRequest.CompletedTransferID,
		activeTransferSession,
	) {
		return
	}

	// The reconstruction logic in this transfer flow was implemented by Nisham Karki.
	if incomingTransferReceiver.applyReconstructedTransfer == nil {
		http.Error(
			httpResponseWriter,
			"Reconstruction unavailable",
			http.StatusInternalServerError,
		)
		return
	}

	// Tally network data while the session lock keeps uploads out.
	receivedTransferStats := ReceivedTransferStats{
		ReceivedChunkCount: len(activeTransferSession.receivedChunkCount),
	}

	for _, receivedChunkSize := range activeTransferSession.receivedChunkCount {
		receivedTransferStats.ReceivedPayloadBytes += int64(receivedChunkSize)
	}

	/*
		The reconstruction/apply callback can produce three broad outcomes:
		success, keep the existing local copy, or create a conflict record.
		Expected conflict decisions are returned to the sender as normal transfer
		results rather than generic server failures.
	*/
	if transferApplyError := incomingTransferReceiver.applyReconstructedTransfer(
		activeTransferSession.incomingFileMetadata,
		activeTransferSession.transferStagingRoot,
		receivedTransferStats,
	); transferApplyError != nil {
		var keepLocalTransferError *KeepLocalError
		var reportedSyncConflict *SyncConflictError

		switch {
		case errors.As(transferApplyError, &keepLocalTransferError):
			activeTransferSession.isTransferComplete = true
			activeTransferSession.keptLocalRevision = true

			os.RemoveAll(activeTransferSession.transferStagingRoot)

			writeTransferJSON(
				httpResponseWriter,
				TransferCompletion{
					CompletedTransferID: outgoingHTTPRequest.CompletedTransferID,
					KeptLocalRevision:   true,
				},
			)

		case errors.As(transferApplyError, &reportedSyncConflict):
			activeTransferSession.isTransferComplete = true
			activeTransferSession.savedConflictFile =
				reportedSyncConflict.SavedConflictFile

			os.RemoveAll(activeTransferSession.transferStagingRoot)

			writeTransferJSON(
				httpResponseWriter,
				TransferCompletion{
					CompletedTransferID: outgoingHTTPRequest.CompletedTransferID,
					SavedConflictFile: reportedSyncConflict.
						SavedConflictFile,
				},
			)

		default:
			reportTransferFailure(
				httpResponseWriter,
				outgoingHTTPRequest.CompletedTransferID,
				activeTransferSession.incomingFileMetadata.RelativeFileName,
				"Apply verified file",
				transferApplyError,
				http.StatusInternalServerError,
			)
		}

		return
	}

	/*
		Only after reconstruction succeeds are the verified staged chunks copied
		into FileSync's normal chunk cache for later reuse.
	*/
	if currentOperationError := cacheVerifiedTransfer(
		incomingTransferReceiver.receiverProjectRoot,
		activeTransferSession.transferStagingRoot,
		activeTransferSession.incomingFileMetadata,
		incomingTransferReceiver.cachedChunkFileIndex,
	); currentOperationError != nil {
		reportTransferFailure(
			httpResponseWriter,
			outgoingHTTPRequest.CompletedTransferID,
			activeTransferSession.incomingFileMetadata.RelativeFileName,
			"Cache verified chunks",
			currentOperationError,
			http.StatusInternalServerError,
		)
		return
	}

	// Remove old staging folders belonging to this file after successful apply.
	cleanupFileStagingFolders(
		filepath.Join(
			incomingTransferReceiver.receiverProjectRoot,
			"File Chunks",
			".transfers",
		),
		strings.ReplaceAll(
			activeTransferSession.incomingFileMetadata.RelativeFileName,
			"*",
			"_",
		)+"-incoming-",
	)

	// Notify the application that a remote transfer was accepted.
	if incomingTransferReceiver.onTransferAccepted != nil {
		go incomingTransferReceiver.onTransferAccepted()
	}

	activeTransferSession.isTransferComplete = true

	writeTransferJSON(
		httpResponseWriter,
		TransferCompletion{
			CompletedTransferID: outgoingHTTPRequest.CompletedTransferID,
			IsTransferComplete:  true,
			VerifiedFileDigest:  activeTransferSession.incomingFileMetadata.WholeFileDigest,
		},
	)
}

// materializeAndVerifyStaging prepares the staging folder for reconstruction.
//
// Valid chunks that were reused from the local cache are copied into staging,
// then every expected staged chunk is independently verified. If one is
// unavailable locally, FileSync may attempt retrieval from another registered
// peer using the expected chunk hash.
func (incomingTransferReceiver *transferReceiver) materializeAndVerifyStaging(
	httpResponseWriter http.ResponseWriter,
	incomingHTTPRequest *http.Request,
	activeTransferID string,
	activeTransferSession *incomingTransfer,
) bool {

	/*
		Duplicate locally reusable chunks into the transfer's isolated staging area. They are
		re-read through readVerifiedChunk so reuse never bypasses integrity validation.
	*/
	for currentChunkIndex, wasChunkReused := range activeTransferSession.reusedChunkCount {
		if !wasChunkReused {
			continue
		}

		cachedChunkFileName := fmt.Sprintf(
			"chunk_%d.chunk",
			currentChunkIndex,
		)

		cachedChunkPath := filepath.Join(
			incomingTransferReceiver.receiverProjectRoot,
			"File Chunks",
			activeTransferSession.incomingFileMetadata.RelativeFileName,
			cachedChunkFileName,
		)

		requestPayloadBytes, currentOperationError := readVerifiedChunk(
			cachedChunkPath,
			activeTransferSession.incomingFileMetadata,
			currentChunkIndex,
		)

		if currentOperationError != nil {
			reportTransferFailure(
				httpResponseWriter,
				activeTransferID,
				activeTransferSession.incomingFileMetadata.RelativeFileName,
				fmt.Sprintf(
					"Read cached chunk %d",
					currentChunkIndex,
				),
				currentOperationError,
				http.StatusConflict,
			)

			return false
		}

		stagedFilePath := filepath.Join(
			activeTransferSession.transferStagingRoot,
			activeTransferSession.incomingFileMetadata.RelativeFileName,
			cachedChunkFileName,
		)

		if fileWriteError := os.WriteFile(
			stagedFilePath,
			requestPayloadBytes,
			0644,
		); fileWriteError != nil {
			reportTransferFailure(
				httpResponseWriter,
				activeTransferID,
				activeTransferSession.incomingFileMetadata.RelativeFileName,
				fmt.Sprintf(
					"Stage cached chunk %d",
					currentChunkIndex,
				),
				fileWriteError,
				http.StatusInternalServerError,
			)

			return false
		}
	}

	/*
		Verify every expected chunk in the staging directory. If a chunk is
		missing or invalid, ask the device registry for another peer that can
		provide the expected hash, then verify that fetched copy again.
	*/
	for currentChunkIndex, expectedChunkHash := range activeTransferSession.incomingFileMetadata.OrderedChunkDigests {

		cachedChunkFilePath := filepath.Join(
			activeTransferSession.transferStagingRoot,
			activeTransferSession.incomingFileMetadata.RelativeFileName,
			fmt.Sprintf(
				"chunk_%d.chunk",
				currentChunkIndex,
			),
		)

		if _, currentOperationError := readVerifiedChunk(
			cachedChunkFilePath,
			activeTransferSession.incomingFileMetadata,
			currentChunkIndex,
		); currentOperationError != nil {

			if incomingTransferReceiver.receiverDeviceRegistry != nil &&
				incomingTransferReceiver.receiverDeviceRegistry.GetDeviceRegistrationState().IsDeviceRegistered {

				if receivedPeerBytes, _, peerRequestError :=
					incomingTransferReceiver.receiverDeviceRegistry.RetrieveCachedPeerChunk(
						incomingHTTPRequest.Context(),
						expectedChunkHash,
					); peerRequestError == nil {

					if os.WriteFile(
						cachedChunkFilePath,
						receivedPeerBytes,
						0644,
					) == nil {

						if _, fileRecheckError :=
							readVerifiedChunk(
								cachedChunkFilePath,
								activeTransferSession.incomingFileMetadata,
								currentChunkIndex,
							); fileRecheckError == nil {

							// Tally a verified peer fetch as network data for this chunk.
							activeTransferSession.receivedChunkCount[currentChunkIndex] =
								len(receivedPeerBytes)

							continue
						}
					}
				}
			}

			reportTransferFailure(
				httpResponseWriter,
				activeTransferID,
				activeTransferSession.incomingFileMetadata.RelativeFileName,
				fmt.Sprintf(
					"Verify chunk %d",
					currentChunkIndex,
				),
				currentOperationError,
				http.StatusConflict,
			)

			return false
		}
	}

	return true
}

// findPriorStagingFolders returns older staging directories for the same file, excluding the
// directory belonging to the newly created transfer session.
func findPriorStagingFolders(
	localStagingRoot string,
	expectedPathPrefix string,
	activeStorageRoot string,
) []string {
	currentDirectoryEntries, directoryReadError := os.ReadDir(localStagingRoot)
	if directoryReadError != nil {
		return nil
	}

	var matchingStagingDirectories []string

	for _, currentDirectoryEntry := range currentDirectoryEntries {
		if !currentDirectoryEntry.IsDir() ||
			!strings.HasPrefix(
				currentDirectoryEntry.Name(),
				expectedPathPrefix,
			) {
			continue
		}

		candidateOutputPath := filepath.Join(
			localStagingRoot,
			currentDirectoryEntry.Name(),
		)

		if filepath.Clean(candidateOutputPath) !=
			filepath.Clean(activeStorageRoot) {
			matchingStagingDirectories = append(
				matchingStagingDirectories,
				candidateOutputPath,
			)
		}
	}

	return matchingStagingDirectories
}

// readResumedStagedChunk scans previous staging folders for the requested
// chunk and returns it only when it still passes current integrity validation.
func readResumedStagedChunk(
	previousStagingDirectories []string,
	proposedFileMetadata FileMetadata,
	currentChunkIndex int,
) ([]byte, bool) {
	cachedChunkFileName := fmt.Sprintf(
		"chunk_%d.chunk",
		currentChunkIndex,
	)

	for _, currentDirectoryPath := range previousStagingDirectories {
		candidateChunkPath := filepath.Join(
			currentDirectoryPath,
			proposedFileMetadata.RelativeFileName,
			cachedChunkFileName,
		)

		if candidateChunkBytes, currentOperationError :=
			readVerifiedChunk(
				candidateChunkPath,
				proposedFileMetadata,
				currentChunkIndex,
			); currentOperationError == nil {
			return candidateChunkBytes, true
		}
	}

	return nil, false
}

// cleanupFileStagingFolders removes all temporary incoming staging directories
// whose names match the supplied file-specific prefix.
func cleanupFileStagingFolders(
	localStagingRoot string,
	expectedPathPrefix string,
) {
	currentDirectoryEntries, directoryReadError := os.ReadDir(localStagingRoot)
	if directoryReadError != nil {
		return
	}

	for _, currentDirectoryEntry := range currentDirectoryEntries {
		if currentDirectoryEntry.IsDir() &&
			strings.HasPrefix(
				currentDirectoryEntry.Name(),
				expectedPathPrefix,
			) {
			_ = os.RemoveAll(
				filepath.Join(
					localStagingRoot,
					currentDirectoryEntry.Name(),
				),
			)
		}
	}
}
