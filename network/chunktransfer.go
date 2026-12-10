// Author: Rabindra Neupane

// An incremental upload has a staging directory and a session keyed by transfer ID.
// Completion verifies the reconstructed bytes before the receiver applies the revision.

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
	// Limit how many unfinished transfers a single authenticated peer can hold.
	maxPerPeer = 4

	// Staged transfers expire if they are not completed within this period.
	defaultStagingTtl = time.Hour

	// Background cleanup periodically removes expired transfer staging folders.
	defaultCleanupInterval = time.Minute
)

// incomingChunkTransfer tracks one receiver-side staged transfer.
//
// Each session stores the authenticated sender, file metadata, reused chunks,
// uploaded chunks, final conflict state, and expiration time. The session
// mutex also prevents completion and incoming uploads from modifying the same
// transfer state at the same time.
type incomingChunkTransfer struct {
	transferStateMutex   sync.RWMutex
	transferSenderKey    string
	transferFileMetadata FileMetadata
	stagedRootText       string
	reusedChunkCount     []bool
	receivedChunkMutex   sync.Mutex
	receivedChunkSet     map[int]int
	stagedCompletedFlag  bool
	stagedConflictFile   string
	stagedKeepLocal      bool
	stagedExpiresValue   time.Time
}

// stagedTransferReceiver manages all currently staged chunk transfers received
// through the HTTP transfer endpoints.
type stagedTransferReceiver struct {
	sharedStateMutex        sync.Mutex
	stagedProjectRoot       string
	stagedReconstructValue  func(FileMetadata, string, ReceivedTransferStats) error
	onTransferAccepted      func()
	activeDeviceRegistry    *DeviceRegistry
	cachedChunkIndex        *ChunkFileIndex
	activeIncomingTransfers map[string]*incomingChunkTransfer
	stagingExpiryDuration   time.Duration
	stagingCleanupInterval  time.Duration
}

// newTransferReceiver creates the receiver state used by the transfer HTTP
// handlers and applies the default staging/cleanup intervals.
func newTransferReceiver(
	transferReceiverRoot string,
	transferReceiverReconstruct func(FileMetadata, string, ReceivedTransferStats) error,
	stagedTransferAccepted func(),
	transferReceiverRegistry *DeviceRegistry,
	stagedChunkIndex *ChunkFileIndex,
) *stagedTransferReceiver {
	return &stagedTransferReceiver{
		stagedProjectRoot:       transferReceiverRoot,
		stagedReconstructValue:  transferReceiverReconstruct,
		onTransferAccepted:      stagedTransferAccepted,
		activeDeviceRegistry:    transferReceiverRegistry,
		cachedChunkIndex:        stagedChunkIndex,
		activeIncomingTransfers: make(map[string]*incomingChunkTransfer),
		stagingExpiryDuration:   defaultStagingTtl,
		stagingCleanupInterval:  defaultCleanupInterval,
	}
}

// NewTransferHandlerWithContext registers the three endpoints used by
// FileSync's incremental transfer protocol and starts staging cleanup.
//
// /transfer/start    negotiates which chunks are needed.
// /transfer/chunk    receives one verified chunk.
// /transfer/complete verifies and applies the completed staged transfer.
func NewTransferHandlerWithContext(
	activeRequestContext context.Context,
	withContextRoot string,
	withContextReconstruct func(FileMetadata, string, ReceivedTransferStats) error,
	stagedTransferAccepted func(),
	withContextRegistry *DeviceRegistry,
	stagedChunkIndex *ChunkFileIndex,
) http.Handler {
	transferReceiverRx := newTransferReceiver(
		withContextRoot,
		withContextReconstruct,
		stagedTransferAccepted,
		withContextRegistry,
		stagedChunkIndex,
	)

	// Cleanup follows the supplied context so it stops with the network service.
	if activeRequestContext != nil {
		go transferReceiverRx.runStagingCleanup(activeRequestContext)
	}

	serveMuxMux := http.NewServeMux()
	serveMuxMux.HandleFunc("/transfer/start", transferReceiverRx.startIncomingTransfer)
	serveMuxMux.HandleFunc("/transfer/chunk", transferReceiverRx.receiveTransferChunk)
	serveMuxMux.HandleFunc("/transfer/complete", transferReceiverRx.commitIncomingTransfer)

	return serveMuxMux
}

// runStagingCleanup periodically removes expired receiver sessions and stale
// staging directories until the parent network context is cancelled.
func (stagingCleanupRx *stagedTransferReceiver) runStagingCleanup(activeRequestContext context.Context) {
	cleanupIntervalInterval := stagingCleanupRx.stagingCleanupInterval
	if cleanupIntervalInterval <= 0 {
		cleanupIntervalInterval = defaultCleanupInterval
	}

	newTickerTick := time.NewTicker(cleanupIntervalInterval)
	defer newTickerTick.Stop()

	for {
		select {
		case <-activeRequestContext.Done():
			return

		case <-newTickerTick.C:
			stagingCleanupRx.removeExpiredStaging()
		}
	}
}

// removeExpiredStaging removes expired in-memory transfers and old
// staging directories that are no longer associated with an active session.
func (expiredStagingRx *stagedTransferReceiver) removeExpiredStaging() {
	expiredStagingNow := time.Now()

	expiryDurationTtl := expiredStagingRx.stagingExpiryDuration
	if expiryDurationTtl <= 0 {
		expiryDurationTtl = defaultStagingTtl
	}

	/*
		First clean the active transfer map and collect the staging directories
		that still belong to valid sessions. Those directories must not be
		removed by the filesystem cleanup below.
	*/
	expiredStagingRx.sharedStateMutex.Lock()

	stagedInUse := make(map[string]bool)

	for currentRecordID, rangeValueSession := range expiredStagingRx.activeIncomingTransfers {
		if expiredStagingNow.After(rangeValueSession.stagedExpiresValue) {
			os.RemoveAll(rangeValueSession.stagedRootText)
			delete(expiredStagingRx.activeIncomingTransfers, currentRecordID)
			continue
		}

		if rangeValueSession.stagedRootText != "" {
			stagedInUse[filepath.Clean(rangeValueSession.stagedRootText)] = true
		}
	}

	expiredStagingRx.sharedStateMutex.Unlock()

	/*
		Then scan the staging directory for abandoned folders left by previous
		sessions or interrupted runs. Only directories older than the TTL and
		not referenced by a current transfer are removed.
	*/
	stagedStagingBase := filepath.Join(
		expiredStagingRx.stagedProjectRoot,
		"File Chunks",
		".transfers",
	)

	readDirEntries, readDirError := os.ReadDir(stagedStagingBase)
	if readDirError != nil {
		return
	}

	for _, currentListEntry := range readDirEntries {
		if !currentListEntry.IsDir() {
			continue
		}

		stagedDirPath := filepath.Clean(
			filepath.Join(stagedStagingBase, currentListEntry.Name()),
		)

		if stagedInUse[stagedDirPath] {
			continue
		}

		if expiredStagingInfo, operationInfoError := currentListEntry.Info(); operationInfoError == nil &&
			expiredStagingNow.Sub(expiredStagingInfo.ModTime()) > expiryDurationTtl {
			_ = os.RemoveAll(stagedDirPath)
		}
	}
}

// startIncomingTransfer begins a new incoming incremental transfer.
//
// The sender is authenticated through mTLS, metadata is validated, reusable
// local chunks are detected, and the sender receives a TransferPlan listing
// only the chunk indexes that still need to be transmitted.
func (incomingTransferRx *stagedTransferReceiver) startIncomingTransfer(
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
	stagedPeerID, authenticatePeerError := authenticatePeerMTLS(
		incomingTransferRx.activeDeviceRegistry,
		incomingHTTPRequest,
		"",
	)

	if authenticatePeerError != nil {
		http.Error(
			httpResponseWriter,
			authenticatePeerError.Error(),
			http.StatusUnauthorized,
		)
		return
	}

	var incomingTransferMeta FileMetadata

	if readTransferError := readTransferJSON(httpResponseWriter, incomingHTTPRequest, &incomingTransferMeta); readTransferError != nil {
		http.Error(
			httpResponseWriter,
			"Invalid transfer metadata",
			http.StatusBadRequest,
		)
		return
	}

	if validateFileError := validateFileMetadata(incomingTransferMeta); validateFileError != nil {
		http.Error(
			httpResponseWriter,
			validateFileError.Error(),
			http.StatusBadRequest,
		)
		return
	}

	// The metadata sender ID must match the identity authenticated by mTLS.
	if incomingTransferMeta.DeviceID != stagedPeerID {
		http.Error(
			httpResponseWriter,
			"Sender device identity does not match authenticated mTLS certificate",
			http.StatusUnauthorized,
		)
		return
	}

	if incomingTransferMeta.ChunkSize > maxChunkSize {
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
	incomingTransferRx.sharedStateMutex.Lock()
	defer incomingTransferRx.sharedStateMutex.Unlock()

	incomingTransferNow := time.Now()
	stagedPeerActive := 0

	for currentRecordID, rangeValueSession := range incomingTransferRx.activeIncomingTransfers {
		if incomingTransferNow.After(rangeValueSession.stagedExpiresValue) {
			os.RemoveAll(rangeValueSession.stagedRootText)
			delete(incomingTransferRx.activeIncomingTransfers, currentRecordID)
			continue
		}

		if rangeValueSession.transferSenderKey == stagedPeerID && !rangeValueSession.stagedCompletedFlag {
			stagedPeerActive++
		}
	}

	if stagedPeerActive >= maxPerPeer {
		http.Error(
			httpResponseWriter,
			"Too many concurrent transfers for this peer",
			http.StatusTooManyRequests,
		)
		return
	}

	// Also place a global ceiling on staged receiver sessions.
	if len(incomingTransferRx.activeIncomingTransfers) >= 64 {
		http.Error(
			httpResponseWriter,
			"Too many active transfers",
			http.StatusServiceUnavailable,
		)
		return
	}

	// Generate a random transfer identifier instead of using predictable IDs.
	var incomingTransferNonce [16]byte
	if _, operationReadError := rand.Read(incomingTransferNonce[:]); operationReadError != nil {
		http.Error(
			httpResponseWriter,
			"Cannot create transfer ID",
			http.StatusInternalServerError,
		)
		return
	}

	activeTransferID := hex.EncodeToString(incomingTransferNonce[:])

	/*
		Create an isolated temporary staging directory. Chunks remain here until
		the transfer is complete and verified, preventing incomplete incoming
		data from being installed directly into the active workspace.
	*/
	stagedStagingBase := filepath.Join(
		incomingTransferRx.stagedProjectRoot,
		"File Chunks",
		".transfers",
	)

	if mkdirAllError := os.MkdirAll(stagedStagingBase, 0755); mkdirAllError != nil {
		http.Error(
			httpResponseWriter,
			"Cannot create transfer storage",
			http.StatusInternalServerError,
		)
		return
	}

	stagedSafePrefix := strings.NewReplacer(
		"/", "_",
		"\\", "_",
		"*", "_",
	).Replace(incomingTransferMeta.FileName)

	stagedStageRoot, stagingCreationError := os.MkdirTemp(
		stagedStagingBase,
		stagedSafePrefix+"-incoming-",
	)

	if stagingCreationError != nil {
		http.Error(
			httpResponseWriter,
			"Cannot create transfer folder",
			http.StatusInternalServerError,
		)
		return
	}

	stagedStageDir := filepath.Join(
		stagedStageRoot,
		filepath.FromSlash(incomingTransferMeta.FileName),
	)

	if currentOperationError := os.MkdirAll(stagedStageDir, 0755); currentOperationError != nil {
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
	stagedPriorDirs := findResumableStaging(
		stagedStagingBase,
		stagedSafePrefix+"-incoming-",
		stagedStageRoot,
	)

	incomingTransferMissing := make([]int, 0)
	incomingTransferReused := make([]bool, len(incomingTransferMeta.ChunkHashes))

	for currentChunkIndex := range incomingTransferMeta.ChunkHashes {
		stagedBlkName := fmt.Sprintf(
			"chunk_%d.chunk",
			currentChunkIndex,
		)

		stagedCachedPath := filepath.Join(
			incomingTransferRx.stagedProjectRoot,
			"File Chunks",
			incomingTransferMeta.FileName,
			stagedBlkName,
		)

		_, readVerifiedError := readVerifiedChunk(
			stagedCachedPath,
			incomingTransferMeta,
			currentChunkIndex,
		)

		switch {
		case os.IsNotExist(readVerifiedError) ||
			readVerifiedError == errChunkMismatch ||
			errors.Is(readVerifiedError, ErrReceivedChunkIntegrity):

			// Resume a valid chunk from a previous incomplete transfer if possible.
			if resumableChunkResumed, hasMatchingValue := readResumableChunk(
				stagedPriorDirs,
				incomingTransferMeta,
				currentChunkIndex,
			); hasMatchingValue {
				if os.WriteFile(
					filepath.Join(stagedStageDir, stagedBlkName),
					resumableChunkResumed,
					0644,
				) == nil {
					continue
				}
			}

			incomingTransferMissing = append(incomingTransferMissing, currentChunkIndex)

		case readVerifiedError != nil:
			http.Error(
				httpResponseWriter,
				"Cannot read cached chunk",
				http.StatusInternalServerError,
			)
			return

		default:
			incomingTransferReused[currentChunkIndex] = true
		}
	}

	expiryDurationTtl := incomingTransferRx.stagingExpiryDuration
	if expiryDurationTtl <= 0 {
		expiryDurationTtl = defaultStagingTtl
	}

	// Store the negotiated session before returning its requested chunk indexes.
	incomingTransferRx.activeIncomingTransfers[activeTransferID] = &incomingChunkTransfer{
		transferSenderKey:    stagedPeerID,
		transferFileMetadata: incomingTransferMeta,
		stagedRootText:       stagedStageRoot,
		reusedChunkCount:     incomingTransferReused,
		receivedChunkSet:     make(map[int]int),
		stagedExpiresValue:   time.Now().Add(expiryDurationTtl),
	}

	writeTransferJSON(
		httpResponseWriter,
		TransferPlan{
			TransferID:   activeTransferID,
			NeededChunks: incomingTransferMissing,
		},
	)
}

// errChunkMismatch identifies a locally cached chunk whose size or content
// does not match the transfer metadata.
var errChunkMismatch = fmt.Errorf(
	"chunk size or hash mismatch",
)

// readVerifiedChunk reads a chunk from disk and verifies it against the
// expected size and SHA-based integrity metadata before returning its bytes.
func readVerifiedChunk(
	candidateFilePath string,
	verifiedChunkMeta FileMetadata,
	currentChunkIndex int,
) ([]byte, error) {
	openedFileStream, operationOpenError := os.Open(candidateFilePath)
	if operationOpenError != nil {
		return nil, operationOpenError
	}

	defer openedFileStream.Close()

	/*
		Normal chunks use the configured chunk size. The final chunk may be
		shorter because it contains only the remaining bytes of the file.
	*/
	stagedWantSize := verifiedChunkMeta.ChunkSize

	if currentChunkIndex == len(verifiedChunkMeta.ChunkHashes)-1 {
		stagedWantSize =
			verifiedChunkMeta.FileSize -
				int64(currentChunkIndex)*verifiedChunkMeta.ChunkSize
	}

	if stagedWantSize > maxChunkSize {
		return nil, fmt.Errorf(
			"chunk size exceeds transfer limit",
		)
	}

	/*
		Read at most one byte beyond the expected size. This lets integrity
		validation detect an oversized chunk without loading unlimited data.
	*/
	fileReadBuffer, operationOpenError := io.ReadAll(
		io.LimitReader(openedFileStream, stagedWantSize+1),
	)

	if operationOpenError != nil {
		return nil, operationOpenError
	}

	if validateReceivedError := ValidateReceivedChunkIntegrity(
		verifiedChunkMeta,
		currentChunkIndex,
		fileReadBuffer,
	); validateReceivedError != nil {
		return nil, validateReceivedError
	}

	return fileReadBuffer, nil
}

// receiveTransferChunk stages one block for an existing transfer session.
//
// The peer identity, transfer ID, chunk index, payload size, and integrity are
// all checked before the chunk is written into the staging directory.
func (transferChunkRx *stagedTransferReceiver) receiveTransferChunk(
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

	stagedPeerID, authenticatePeerError := authenticatePeerMTLS(
		transferChunkRx.activeDeviceRegistry,
		incomingHTTPRequest,
		"",
	)

	if authenticatePeerError != nil {
		http.Error(
			httpResponseWriter,
			authenticatePeerError.Error(),
			http.StatusUnauthorized,
		)
		return
	}

	// Locate the transfer without holding the receiver-wide mutex afterward.
	transferChunkRx.sharedStateMutex.Lock()
	incomingTransfersSession :=
		transferChunkRx.activeIncomingTransfers[incomingHTTPRequest.URL.Query().Get("transferId")]
	transferChunkRx.sharedStateMutex.Unlock()

	if incomingTransfersSession == nil {
		http.Error(
			httpResponseWriter,
			"Unknown or expired transfer",
			http.StatusNotFound,
		)
		return
	}

	/*
		The session read lock prevents completion from changing or removing
		transfer state while this chunk upload is being validated and stored.
	*/
	incomingTransfersSession.transferStateMutex.RLock()
	defer incomingTransfersSession.transferStateMutex.RUnlock()

	if incomingTransfersSession.transferSenderKey != stagedPeerID {
		http.Error(
			httpResponseWriter,
			"Transfer belongs to a different peer",
			http.StatusUnauthorized,
		)
		return
	}

	if time.Now().After(incomingTransfersSession.stagedExpiresValue) {
		http.Error(
			httpResponseWriter,
			"Unknown or expired transfer",
			http.StatusNotFound,
		)
		return
	}

	if incomingTransfersSession.stagedCompletedFlag {
		http.Error(
			httpResponseWriter,
			"Transfer already completed",
			http.StatusConflict,
		)
		return
	}

	// The chunk index must refer to one of the hashes declared at transfer start.
	currentChunkIndex, numberParseError := strconv.Atoi(
		incomingHTTPRequest.URL.Query().Get("chunkIndex"),
	)

	if numberParseError != nil ||
		currentChunkIndex < 0 ||
		currentChunkIndex >= len(incomingTransfersSession.transferFileMetadata.ChunkHashes) {
		http.Error(
			httpResponseWriter,
			"Invalid chunk index",
			http.StatusBadRequest,
		)
		return
	}

	stagedWantSize := incomingTransfersSession.transferFileMetadata.ChunkSize

	if currentChunkIndex == len(incomingTransfersSession.transferFileMetadata.ChunkHashes)-1 {
		stagedWantSize =
			incomingTransfersSession.transferFileMetadata.FileSize -
				int64(currentChunkIndex)*incomingTransfersSession.transferFileMetadata.ChunkSize
	}

	if stagedWantSize > maxChunkSize {
		http.Error(
			httpResponseWriter,
			"Chunk exceeds transfer limit",
			http.StatusBadRequest,
		)
		return
	}

	/*
		Limit the HTTP body before reading it so a peer cannot send an
		arbitrarily large payload for a small expected chunk.
	*/
	incomingHTTPRequest.Body = http.MaxBytesReader(
		httpResponseWriter,
		incomingHTTPRequest.Body,
		stagedWantSize+1,
	)

	currentRequestPayload, numberParseError := io.ReadAll(incomingHTTPRequest.Body)
	if numberParseError != nil {
		http.Error(
			httpResponseWriter,
			"Cannot read chunk",
			http.StatusBadRequest,
		)
		return
	}

	// Reject the chunk unless its expected size and hash both match.
	if validateReceivedError := ValidateReceivedChunkIntegrity(
		incomingTransfersSession.transferFileMetadata,
		currentChunkIndex,
		currentRequestPayload,
	); validateReceivedError != nil {
		http.Error(
			httpResponseWriter,
			"Chunk size or hash mismatch",
			http.StatusBadRequest,
		)
		return
	}

	transferChunkDest := filepath.Join(
		incomingTransfersSession.stagedRootText,
		incomingTransfersSession.transferFileMetadata.FileName,
		fmt.Sprintf("chunk_%d.chunk", currentChunkIndex),
	)

	if writeFileError := os.WriteFile(
		transferChunkDest,
		currentRequestPayload,
		0644,
	); writeFileError != nil {
		http.Error(
			httpResponseWriter,
			"Cannot save chunk",
			http.StatusInternalServerError,
		)
		return
	}

	// Count each verified chunk once even when the sender retries an upload.
	incomingTransfersSession.receivedChunkMutex.Lock()
	incomingTransfersSession.receivedChunkSet[currentChunkIndex] = len(currentRequestPayload)
	incomingTransfersSession.receivedChunkMutex.Unlock()

	httpResponseWriter.WriteHeader(http.StatusOK)
}

// commitIncomingTransfer finalizes a staged transfer.
//
// It verifies/materializes every required chunk, passes the complete staged
// file to reconstruction, handles conflict outcomes, caches accepted chunks,
// and returns a TransferCompletion result to the sender.
func (incomingTransferRx *stagedTransferReceiver) commitIncomingTransfer(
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

	stagedPeerID, authenticatePeerError := authenticatePeerMTLS(
		incomingTransferRx.activeDeviceRegistry,
		incomingHTTPRequest,
		"",
	)

	if authenticatePeerError != nil {
		http.Error(
			httpResponseWriter,
			authenticatePeerError.Error(),
			http.StatusUnauthorized,
		)
		return
	}

	var outboundHTTPRequest struct {
		TransferID string `json:"transferId"`
	}

	if readTransferError := readTransferJSON(
		httpResponseWriter,
		incomingHTTPRequest,
		&outboundHTTPRequest,
	); readTransferError != nil {
		http.Error(
			httpResponseWriter,
			"Invalid completion request",
			http.StatusBadRequest,
		)
		return
	}

	incomingTransferRx.sharedStateMutex.Lock()
	incomingTransfersSession := incomingTransferRx.activeIncomingTransfers[outboundHTTPRequest.TransferID]
	incomingTransferRx.sharedStateMutex.Unlock()

	if incomingTransfersSession == nil {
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
	incomingTransfersSession.transferStateMutex.Lock()
	defer incomingTransfersSession.transferStateMutex.Unlock()

	if incomingTransfersSession.transferSenderKey != stagedPeerID {
		http.Error(
			httpResponseWriter,
			"Transfer belongs to a different peer",
			http.StatusUnauthorized,
		)
		return
	}

	if time.Now().After(incomingTransfersSession.stagedExpiresValue) {
		http.Error(
			httpResponseWriter,
			"Unknown or expired transfer",
			http.StatusNotFound,
		)
		return
	}

	/*
		Completion is idempotent. If the sender retries after receiving an
		uncertain response, return the already recorded final outcome instead
		of reconstructing the file again.
	*/
	if incomingTransfersSession.stagedCompletedFlag {
		writeTransferJSON(
			httpResponseWriter,
			TransferCompletion{
				TransferID: outboundHTTPRequest.TransferID,
				Completed: incomingTransfersSession.stagedConflictFile == "" &&
					!incomingTransfersSession.stagedKeepLocal,
				ConflictFile: incomingTransfersSession.stagedConflictFile,
				KeepLocal:    incomingTransfersSession.stagedKeepLocal,
				FileHash:     incomingTransfersSession.transferFileMetadata.FileHash,
			},
		)

		return
	}

	/*
		Bring reusable cached chunks into the staging directory and then verify
		every chunk before reconstruction is allowed to begin.
	*/
	if !incomingTransferRx.verifyTransferStaging(
		httpResponseWriter,
		incomingHTTPRequest,
		outboundHTTPRequest.TransferID,
		incomingTransfersSession,
	) {
		return
	}

	// The reconstruction logic in this transfer flow was implemented by Nisham Karki.
	if incomingTransferRx.stagedReconstructValue == nil {
		http.Error(
			httpResponseWriter,
			"Reconstruction unavailable",
			http.StatusInternalServerError,
		)
		return
	}

	// Count network data while the session lock keeps uploads out.
	transferStatsStats := ReceivedTransferStats{
		ChunksReceived: len(incomingTransfersSession.receivedChunkSet),
	}

	for _, currentFileSize := range incomingTransfersSession.receivedChunkSet {
		transferStatsStats.BytesReceived += int64(currentFileSize)
	}

	/*
		The reconstruction/apply callback can produce three broad outcomes:
		success, keep the existing local copy, or create a conflict record.
		Expected conflict decisions are returned to the sender as normal transfer
		results rather than generic server failures.
	*/
	if operationReconstructError := incomingTransferRx.stagedReconstructValue(
		incomingTransfersSession.transferFileMetadata,
		incomingTransfersSession.stagedRootText,
		transferStatsStats,
	); operationReconstructError != nil {
		var stagedKeepErr *KeepLocalError
		var stagedConflictErr *SyncConflictError

		switch {
		case errors.As(operationReconstructError, &stagedKeepErr):
			incomingTransfersSession.stagedCompletedFlag = true
			incomingTransfersSession.stagedKeepLocal = true

			os.RemoveAll(incomingTransfersSession.stagedRootText)

			writeTransferJSON(
				httpResponseWriter,
				TransferCompletion{
					TransferID: outboundHTTPRequest.TransferID,
					KeepLocal:  true,
				},
			)

		case errors.As(operationReconstructError, &stagedConflictErr):
			incomingTransfersSession.stagedCompletedFlag = true
			incomingTransfersSession.stagedConflictFile =
				stagedConflictErr.ConflictFile

			os.RemoveAll(incomingTransfersSession.stagedRootText)

			writeTransferJSON(
				httpResponseWriter,
				TransferCompletion{
					TransferID: outboundHTTPRequest.TransferID,
					ConflictFile: stagedConflictErr.
						ConflictFile,
				},
			)

		default:
			reportTransferFailure(
				httpResponseWriter,
				outboundHTTPRequest.TransferID,
				incomingTransfersSession.transferFileMetadata.FileName,
				"Apply verified file",
				operationReconstructError,
				http.StatusInternalServerError,
			)
		}

		return
	}

	/*
		Only after reconstruction succeeds are the verified staged chunks copied
		into FileSync's normal chunk cache for later reuse.
	*/
	if cacheVerifiedError := cacheVerifiedTransfer(
		incomingTransferRx.stagedProjectRoot,
		incomingTransfersSession.stagedRootText,
		incomingTransfersSession.transferFileMetadata,
		incomingTransferRx.cachedChunkIndex,
	); cacheVerifiedError != nil {
		reportTransferFailure(
			httpResponseWriter,
			outboundHTTPRequest.TransferID,
			incomingTransfersSession.transferFileMetadata.FileName,
			"Cache verified chunks",
			cacheVerifiedError,
			http.StatusInternalServerError,
		)
		return
	}

	// Remove old staging folders belonging to this file after successful apply.
	removeFileStaging(
		filepath.Join(
			incomingTransferRx.stagedProjectRoot,
			"File Chunks",
			".transfers",
		),
		strings.ReplaceAll(
			incomingTransfersSession.transferFileMetadata.FileName,
			"*",
			"_",
		)+"-incoming-",
	)

	// Notify the application that a remote transfer was accepted.
	if incomingTransferRx.onTransferAccepted != nil {
		go incomingTransferRx.onTransferAccepted()
	}

	incomingTransfersSession.stagedCompletedFlag = true

	writeTransferJSON(
		httpResponseWriter,
		TransferCompletion{
			TransferID: outboundHTTPRequest.TransferID,
			Completed:  true,
			FileHash:   incomingTransfersSession.transferFileMetadata.FileHash,
		},
	)
}

// verifyTransferStaging prepares the staging folder for reconstruction.
//
// Valid chunks that were reused from the local cache are copied into staging,
// then every expected staged chunk is independently verified. If one is
// unavailable locally, FileSync may attempt retrieval from another registered
// peer using the expected chunk hash.
func (transferStagingRx *stagedTransferReceiver) verifyTransferStaging(
	httpResponseWriter http.ResponseWriter,
	incomingHTTPRequest *http.Request,
	activeTransferID string,
	transferStagingSession *incomingChunkTransfer,
) bool {

	/*
		Copy locally reusable chunks into the transfer's isolated staging area.
		They are re-read through readVerifiedChunk so reuse never bypasses
		integrity validation.
	*/
	for currentChunkIndex, stagedIsReused := range transferStagingSession.reusedChunkCount {
		if !stagedIsReused {
			continue
		}

		stagedBlkName := fmt.Sprintf(
			"chunk_%d.chunk",
			currentChunkIndex,
		)

		stagedCachedPath := filepath.Join(
			transferStagingRx.stagedProjectRoot,
			"File Chunks",
			transferStagingSession.transferFileMetadata.FileName,
			stagedBlkName,
		)

		currentRequestPayload, readVerifiedError := readVerifiedChunk(
			stagedCachedPath,
			transferStagingSession.transferFileMetadata,
			currentChunkIndex,
		)

		if readVerifiedError != nil {
			reportTransferFailure(
				httpResponseWriter,
				activeTransferID,
				transferStagingSession.transferFileMetadata.FileName,
				fmt.Sprintf(
					"Read cached chunk %d",
					currentChunkIndex,
				),
				readVerifiedError,
				http.StatusConflict,
			)

			return false
		}

		stagedChunkPath := filepath.Join(
			transferStagingSession.stagedRootText,
			transferStagingSession.transferFileMetadata.FileName,
			stagedBlkName,
		)

		if writeFileError := os.WriteFile(
			stagedChunkPath,
			currentRequestPayload,
			0644,
		); writeFileError != nil {
			reportTransferFailure(
				httpResponseWriter,
				activeTransferID,
				transferStagingSession.transferFileMetadata.FileName,
				fmt.Sprintf(
					"Stage cached chunk %d",
					currentChunkIndex,
				),
				writeFileError,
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
	for rangeIndexIdx, stagedWantHash := range transferStagingSession.transferFileMetadata.ChunkHashes {

		stagedBlkPath := filepath.Join(
			transferStagingSession.stagedRootText,
			transferStagingSession.transferFileMetadata.FileName,
			fmt.Sprintf(
				"chunk_%d.chunk",
				rangeIndexIdx,
			),
		)

		if _, verifiedChunkError := readVerifiedChunk(
			stagedBlkPath,
			transferStagingSession.transferFileMetadata,
			rangeIndexIdx,
		); verifiedChunkError != nil {

			if transferStagingRx.activeDeviceRegistry != nil &&
				transferStagingRx.activeDeviceRegistry.Status().Registered {

				if stagedPeerBytes, _, retrieveChunkError :=
					transferStagingRx.activeDeviceRegistry.RetrieveChunk(
						incomingHTTPRequest.Context(),
						stagedWantHash,
					); retrieveChunkError == nil {

					if os.WriteFile(
						stagedBlkPath,
						stagedPeerBytes,
						0644,
					) == nil {

						if _, stagedRecheckErr :=
							readVerifiedChunk(
								stagedBlkPath,
								transferStagingSession.transferFileMetadata,
								rangeIndexIdx,
							); stagedRecheckErr == nil {

							// Count a verified peer fetch as network data for this chunk.
							transferStagingSession.receivedChunkSet[rangeIndexIdx] =
								len(stagedPeerBytes)

							continue
						}
					}
				}
			}

			reportTransferFailure(
				httpResponseWriter,
				activeTransferID,
				transferStagingSession.transferFileMetadata.FileName,
				fmt.Sprintf(
					"Verify chunk %d",
					rangeIndexIdx,
				),
				verifiedChunkError,
				http.StatusConflict,
			)

			return false
		}
	}

	return true
}

// findResumableStaging returns older staging directories for the same file,
// excluding the directory belonging to the newly created transfer session.
func findResumableStaging(
	stagedStagingRoot string,
	resumableStagingPrefix string,
	stagedCurrentRoot string,
) []string {
	readDirEntries, readDirError := os.ReadDir(stagedStagingRoot)
	if readDirError != nil {
		return nil
	}

	var resumableStagingDirs []string

	for _, currentListEntry := range readDirEntries {
		if !currentListEntry.IsDir() ||
			!strings.HasPrefix(
				currentListEntry.Name(),
				resumableStagingPrefix,
			) {
			continue
		}

		resumableStagingCandidate := filepath.Join(
			stagedStagingRoot,
			currentListEntry.Name(),
		)

		if filepath.Clean(resumableStagingCandidate) !=
			filepath.Clean(stagedCurrentRoot) {
			resumableStagingDirs = append(
				resumableStagingDirs,
				resumableStagingCandidate,
			)
		}
	}

	return resumableStagingDirs
}

// readResumableChunk searches previous staging folders for the requested
// chunk and returns it only when it still matches the current manifest.
func readResumableChunk(
	stagedPriorDirs []string,
	resumableChunkMeta FileMetadata,
	currentChunkIndex int,
) ([]byte, bool) {
	stagedBlkName := fmt.Sprintf(
		"chunk_%d.chunk",
		currentChunkIndex,
	)

	for _, rangeValueDir := range stagedPriorDirs {
		resumableChunkP := filepath.Join(
			rangeValueDir,
			resumableChunkMeta.FileName,
			stagedBlkName,
		)

		if currentPayloadData, readVerifiedError :=
			readVerifiedChunk(
				resumableChunkP,
				resumableChunkMeta,
				currentChunkIndex,
			); readVerifiedError == nil {
			return currentPayloadData, true
		}
	}

	return nil, false
}

// removeFileStaging removes all temporary incoming staging directories
// whose names match the supplied file-specific prefix.
func removeFileStaging(
	stagedStagingRoot string,
	fileStagingPrefix string,
) {
	readDirEntries, readDirError := os.ReadDir(stagedStagingRoot)
	if readDirError != nil {
		return
	}

	for _, currentListEntry := range readDirEntries {
		if currentListEntry.IsDir() &&
			strings.HasPrefix(
				currentListEntry.Name(),
				fileStagingPrefix,
			) {
			_ = os.RemoveAll(
				filepath.Join(
					stagedStagingRoot,
					currentListEntry.Name(),
				),
			)
		}
	}
}
