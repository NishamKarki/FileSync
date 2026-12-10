// Author: Rabindra Neupane
//
// Staged incremental chunk-transfer HTTP endpoints (/transfer/start, /chunk,
// and /complete) with resumable staging, mTLS peer checks, and TTL cleanup.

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
	// maxPerPeer bounds concurrent unfinished transfers per remote device.
	maxPerPeer = 4

	// defaultStagingTtl expires abandoned transfer sessions after one hour.
	defaultStagingTtl = time.Hour

	// defaultCleanupInterval sets how often expired staging directories are pruned.
	defaultCleanupInterval = time.Minute
)

// errChunkMismatch signals that a cached block disagrees with expected metadata.
var errChunkMismatch = fmt.Errorf("chunk size or hash mismatch")

type stagedSessionState struct {
	sessionGuardMutex sync.RWMutex
	senderDeviceKey   string
	expectedFileMeta  FileMetadata
	sessionStageRoot  string
	reusableBlockMask []bool
	receivedCountLock sync.Mutex
	receivedByteSizes map[int]int
	sessionFinalized  bool
	conflictCopyRel   string
	keptLocalFlag     bool
	sessionExpiryTime time.Time
}

type chunkTransferHost struct {
	hostMapMutex      sync.Mutex
	workspaceRootDir  string
	applyVerifiedFn   func(FileMetadata, string, ReceivedTransferStats) error
	onAcceptedHook    func()
	peerRegistryRef   *DeviceRegistry
	chunkIndexRef     *ChunkFileIndex
	activeSessionMap  map[string]*stagedSessionState
	sessionTtlSpan    time.Duration
	cleanupSweepTick  time.Duration
}

// readVerifiedChunk reads diskBlockPath bounded by expected length + 1 byte and
// validates its size and SHA-256 digest against metaSpecObj.
func readVerifiedChunk(diskBlockPath string, metaSpecObj FileMetadata, blockIdx int) ([]byte, error) {
	blockFileHandle, fileOpenErr := os.Open(diskBlockPath)
	if fileOpenErr != nil {
		return nil, fileOpenErr
	}
	defer blockFileHandle.Close()

	expectedByteLen := metaSpecObj.ChunkSize
	if blockIdx == len(metaSpecObj.ChunkHashes)-1 {
		expectedByteLen = metaSpecObj.FileSize - int64(blockIdx)*metaSpecObj.ChunkSize
	}
	if expectedByteLen > maxChunkSize {
		return nil, fmt.Errorf("chunk size exceeds transfer limit")
	}

	rawBlockBytes, boundedReadErr := io.ReadAll(io.LimitReader(blockFileHandle, expectedByteLen+1))
	if boundedReadErr != nil {
		return nil, boundedReadErr
	}
	if verifyErr := ValidateReceivedChunkIntegrity(metaSpecObj, blockIdx, rawBlockBytes); verifyErr != nil {
		return nil, verifyErr
	}
	return rawBlockBytes, nil
}

// findResumableStaging returns earlier staging directories matching prefixStr
// under transfersBaseDir, excluding currentStageDir.
func findResumableStaging(transfersBaseDir, prefixStr, currentStageDir string) []string {
	dirEntryList, dirReadErr := os.ReadDir(transfersBaseDir)
	if dirReadErr != nil {
		return nil
	}

	var priorStageDirs []string
	for _, entryItem := range dirEntryList {
		if !entryItem.IsDir() || !strings.HasPrefix(entryItem.Name(), prefixStr) {
			continue
		}
		candidateDirPath := filepath.Join(transfersBaseDir, entryItem.Name())
		if filepath.Clean(candidateDirPath) != filepath.Clean(currentStageDir) {
			priorStageDirs = append(priorStageDirs, candidateDirPath)
		}
	}
	return priorStageDirs
}

// readResumableChunk probes priorStageDirs for a valid cached copy of blockIdx.
func readResumableChunk(priorStageDirs []string, metaSpecObj FileMetadata, blockIdx int) ([]byte, bool) {
	blockFileName := fmt.Sprintf("chunk_%d.chunk", blockIdx)
	for _, priorDirPath := range priorStageDirs {
		priorBlockPath := filepath.Join(priorDirPath, metaSpecObj.FileName, blockFileName)
		if verifiedBytes, verifyErr := readVerifiedChunk(priorBlockPath, metaSpecObj, blockIdx); verifyErr == nil {
			return verifiedBytes, true
		}
	}
	return nil, false
}

// removeFileStaging deletes all temporary transfer folders matching prefixStr.
func removeFileStaging(transfersBaseDir, prefixStr string) {
	dirEntryList, dirReadErr := os.ReadDir(transfersBaseDir)
	if dirReadErr != nil {
		return
	}
	for _, entryItem := range dirEntryList {
		if entryItem.IsDir() && strings.HasPrefix(entryItem.Name(), prefixStr) {
			_ = os.RemoveAll(filepath.Join(transfersBaseDir, entryItem.Name()))
		}
	}
}

// newChunkTransferHost allocates a chunkTransferHost with default TTLs.
func newChunkTransferHost(
	projectRootDir string,
	applyVerifiedFn func(FileMetadata, string, ReceivedTransferStats) error,
	onAcceptedHook func(),
	peerRegistryRef *DeviceRegistry,
	chunkIndexRef *ChunkFileIndex,
) *chunkTransferHost {
	return &chunkTransferHost{
		workspaceRootDir: projectRootDir,
		applyVerifiedFn:  applyVerifiedFn,
		onAcceptedHook:   onAcceptedHook,
		peerRegistryRef:  peerRegistryRef,
		chunkIndexRef:    chunkIndexRef,
		activeSessionMap: make(map[string]*stagedSessionState),
		sessionTtlSpan:   defaultStagingTtl,
		cleanupSweepTick: defaultCleanupInterval,
	}
}

// NewTransferHandlerWithContext mounts /transfer/start, /transfer/chunk, and
// /transfer/complete and starts background TTL cleanup tied to callerCancelCtx.
func NewTransferHandlerWithContext(
	callerCancelCtx context.Context,
	projectRootDir string,
	applyVerifiedFn func(FileMetadata, string, ReceivedTransferStats) error,
	onAcceptedHook func(),
	peerRegistryRef *DeviceRegistry,
	chunkIndexRef *ChunkFileIndex,
) http.Handler {
	transferHostPtr := newChunkTransferHost(projectRootDir, applyVerifiedFn, onAcceptedHook, peerRegistryRef, chunkIndexRef)
	if callerCancelCtx != nil {
		go transferHostPtr.runStagingCleanup(callerCancelCtx)
	}

	httpRouteMux := http.NewServeMux()
	httpRouteMux.HandleFunc("/transfer/start", transferHostPtr.startIncomingTransfer)
	httpRouteMux.HandleFunc("/transfer/chunk", transferHostPtr.receiveTransferChunk)
	httpRouteMux.HandleFunc("/transfer/complete", transferHostPtr.commitIncomingTransfer)
	return httpRouteMux
}

// runStagingCleanup periodically sweeps expired staged sessions until cancelled.
func (transferHostPtr *chunkTransferHost) runStagingCleanup(callerCancelCtx context.Context) {
	sweepInterval := transferHostPtr.cleanupSweepTick
	if sweepInterval <= 0 {
		sweepInterval = defaultCleanupInterval
	}
	sweepTicker := time.NewTicker(sweepInterval)
	defer sweepTicker.Stop()

	for {
		select {
		case <-callerCancelCtx.Done():
			return
		case <-sweepTicker.C:
			transferHostPtr.removeExpiredStaging()
		}
	}
}

// removeExpiredStaging evicts expired sessions from activeSessionMap and removes
// abandoned staging directories older than sessionTtlSpan.
func (transferHostPtr *chunkTransferHost) removeExpiredStaging() {
	currentStamp := time.Now()
	ttlDuration := transferHostPtr.sessionTtlSpan
	if ttlDuration <= 0 {
		ttlDuration = defaultStagingTtl
	}

	transferHostPtr.hostMapMutex.Lock()
	activeStageDirs := make(map[string]bool)
	for sessionKey, sessionPtr := range transferHostPtr.activeSessionMap {
		if currentStamp.After(sessionPtr.sessionExpiryTime) {
			os.RemoveAll(sessionPtr.sessionStageRoot)
			delete(transferHostPtr.activeSessionMap, sessionKey)
			continue
		}
		if sessionPtr.sessionStageRoot != "" {
			activeStageDirs[filepath.Clean(sessionPtr.sessionStageRoot)] = true
		}
	}
	transferHostPtr.hostMapMutex.Unlock()

	transfersBaseDir := filepath.Join(transferHostPtr.workspaceRootDir, "File Chunks", ".transfers")
	dirEntryList, dirReadErr := os.ReadDir(transfersBaseDir)
	if dirReadErr != nil {
		return
	}
	for _, entryItem := range dirEntryList {
		if !entryItem.IsDir() {
			continue
		}
		candidatePath := filepath.Clean(filepath.Join(transfersBaseDir, entryItem.Name()))
		if activeStageDirs[candidatePath] {
			continue
		}
		if entryInfo, infoErr := entryItem.Info(); infoErr == nil && currentStamp.Sub(entryInfo.ModTime()) > ttlDuration {
			_ = os.RemoveAll(candidatePath)
		}
	}
}

// startIncomingTransfer authenticates the sender, negotiates reusable chunks
// and resumable staging blocks, and returns a TransferPlan.
func (transferHostPtr *chunkTransferHost) startIncomingTransfer(respWriter http.ResponseWriter, inboundHttpReq *http.Request) {
	if inboundHttpReq.Method != http.MethodPost {
		respWriter.Header().Set("Allow", "POST")
		http.Error(respWriter, "Only POST requests are allowed", http.StatusMethodNotAllowed)
		return
	}

	senderDeviceID, authErr := authenticatePeerMTLS(transferHostPtr.peerRegistryRef, inboundHttpReq, "")
	if authErr != nil {
		http.Error(respWriter, authErr.Error(), http.StatusUnauthorized)
		return
	}

	var inboundMeta FileMetadata
	if jsonErr := readTransferJSON(respWriter, inboundHttpReq, &inboundMeta); jsonErr != nil {
		http.Error(respWriter, "Invalid transfer metadata", http.StatusBadRequest)
		return
	}
	if metaValidErr := validateFileMetadata(inboundMeta); metaValidErr != nil {
		http.Error(respWriter, metaValidErr.Error(), http.StatusBadRequest)
		return
	}
	if inboundMeta.DeviceID != senderDeviceID {
		http.Error(respWriter, "Sender device identity does not match authenticated mTLS certificate", http.StatusUnauthorized)
		return
	}
	if inboundMeta.ChunkSize > maxChunkSize {
		http.Error(respWriter, "Chunk size exceeds 16 MiB transfer limit", http.StatusBadRequest)
		return
	}

	// Enforce per-peer and global active transfer concurrency limits under lock.
	transferHostPtr.hostMapMutex.Lock()
	defer transferHostPtr.hostMapMutex.Unlock()

	currentStamp := time.Now()
	peerActiveCount := 0
	for sessionKey, sessionPtr := range transferHostPtr.activeSessionMap {
		if currentStamp.After(sessionPtr.sessionExpiryTime) {
			os.RemoveAll(sessionPtr.sessionStageRoot)
			delete(transferHostPtr.activeSessionMap, sessionKey)
			continue
		}
		if sessionPtr.senderDeviceKey == senderDeviceID && !sessionPtr.sessionFinalized {
			peerActiveCount++
		}
	}
	if peerActiveCount >= maxPerPeer {
		http.Error(respWriter, "Too many concurrent transfers for this peer", http.StatusTooManyRequests)
		return
	}
	if len(transferHostPtr.activeSessionMap) >= 64 {
		http.Error(respWriter, "Too many active transfers", http.StatusServiceUnavailable)
		return
	}

	var randomNonceBytes [16]byte
	if _, randErr := rand.Read(randomNonceBytes[:]); randErr != nil {
		http.Error(respWriter, "Cannot create transfer ID", http.StatusInternalServerError)
		return
	}
	newSessionID := hex.EncodeToString(randomNonceBytes[:])

	// Prepare isolated temporary staging folders for this transfer session.
	transfersBaseDir := filepath.Join(transferHostPtr.workspaceRootDir, "File Chunks", ".transfers")
	if mkdirErr := os.MkdirAll(transfersBaseDir, 0755); mkdirErr != nil {
		http.Error(respWriter, "Cannot create transfer storage", http.StatusInternalServerError)
		return
	}
	safeStagePrefix := strings.NewReplacer("/", "_", "\\", "_", "*", "_").Replace(inboundMeta.FileName)
	sessionStageRoot, tempDirErr := os.MkdirTemp(transfersBaseDir, safeStagePrefix+"-incoming-")
	if tempDirErr != nil {
		http.Error(respWriter, "Cannot create transfer folder", http.StatusInternalServerError)
		return
	}
	stagedTargetDir := filepath.Join(sessionStageRoot, filepath.FromSlash(inboundMeta.FileName))
	if mkdirErr := os.MkdirAll(stagedTargetDir, 0755); mkdirErr != nil {
		http.Error(respWriter, "Cannot create chunk folder", http.StatusInternalServerError)
		return
	}

	// Identify which blocks can be reused from File Chunks or prior staging runs.
	priorStageDirs := findResumableStaging(transfersBaseDir, safeStagePrefix+"-incoming-", sessionStageRoot)
	neededIndices := make([]int, 0)
	reusableMask := make([]bool, len(inboundMeta.ChunkHashes))

	for blockIdx := range inboundMeta.ChunkHashes {
		blockFileName := fmt.Sprintf("chunk_%d.chunk", blockIdx)
		cachedBlockPath := filepath.Join(transferHostPtr.workspaceRootDir, "File Chunks", inboundMeta.FileName, blockFileName)
		_, verifyErr := readVerifiedChunk(cachedBlockPath, inboundMeta, blockIdx)

		switch {
		case os.IsNotExist(verifyErr) || verifyErr == errChunkMismatch || errors.Is(verifyErr, ErrReceivedChunkIntegrity):
			if resumedBytes, foundPrior := readResumableChunk(priorStageDirs, inboundMeta, blockIdx); foundPrior {
				if os.WriteFile(filepath.Join(stagedTargetDir, blockFileName), resumedBytes, 0644) == nil {
					continue
				}
			}
			neededIndices = append(neededIndices, blockIdx)
		case verifyErr != nil:
			http.Error(respWriter, "Cannot read cached chunk", http.StatusInternalServerError)
			return
		default:
			reusableMask[blockIdx] = true
		}
	}

	ttlDuration := transferHostPtr.sessionTtlSpan
	if ttlDuration <= 0 {
		ttlDuration = defaultStagingTtl
	}
	transferHostPtr.activeSessionMap[newSessionID] = &stagedSessionState{
		senderDeviceKey:   senderDeviceID,
		expectedFileMeta:  inboundMeta,
		sessionStageRoot:  sessionStageRoot,
		reusableBlockMask: reusableMask,
		receivedByteSizes: make(map[int]int),
		sessionExpiryTime: time.Now().Add(ttlDuration),
	}
	writeTransferJSON(respWriter, TransferPlan{TransferID: newSessionID, NeededChunks: neededIndices})
}

// receiveTransferChunk verifies and stages one uploaded chunk block for an active session.
func (transferHostPtr *chunkTransferHost) receiveTransferChunk(respWriter http.ResponseWriter, inboundHttpReq *http.Request) {
	if inboundHttpReq.Method != http.MethodPost {
		respWriter.Header().Set("Allow", "POST")
		http.Error(respWriter, "Only POST requests are allowed", http.StatusMethodNotAllowed)
		return
	}

	senderDeviceID, authErr := authenticatePeerMTLS(transferHostPtr.peerRegistryRef, inboundHttpReq, "")
	if authErr != nil {
		http.Error(respWriter, authErr.Error(), http.StatusUnauthorized)
		return
	}

	transferHostPtr.hostMapMutex.Lock()
	sessionPtr := transferHostPtr.activeSessionMap[inboundHttpReq.URL.Query().Get("transferId")]
	transferHostPtr.hostMapMutex.Unlock()
	if sessionPtr == nil {
		http.Error(respWriter, "Unknown or expired transfer", http.StatusNotFound)
		return
	}

	sessionPtr.sessionGuardMutex.RLock()
	defer sessionPtr.sessionGuardMutex.RUnlock()

	if sessionPtr.senderDeviceKey != senderDeviceID {
		http.Error(respWriter, "Transfer belongs to a different peer", http.StatusUnauthorized)
		return
	}
	if time.Now().After(sessionPtr.sessionExpiryTime) {
		http.Error(respWriter, "Unknown or expired transfer", http.StatusNotFound)
		return
	}
	if sessionPtr.sessionFinalized {
		http.Error(respWriter, "Transfer already completed", http.StatusConflict)
		return
	}

	blockIdx, parseIdxErr := strconv.Atoi(inboundHttpReq.URL.Query().Get("chunkIndex"))
	if parseIdxErr != nil || blockIdx < 0 || blockIdx >= len(sessionPtr.expectedFileMeta.ChunkHashes) {
		http.Error(respWriter, "Invalid chunk index", http.StatusBadRequest)
		return
	}

	expectedByteLen := sessionPtr.expectedFileMeta.ChunkSize
	if blockIdx == len(sessionPtr.expectedFileMeta.ChunkHashes)-1 {
		expectedByteLen = sessionPtr.expectedFileMeta.FileSize - int64(blockIdx)*sessionPtr.expectedFileMeta.ChunkSize
	}
	if expectedByteLen > maxChunkSize {
		http.Error(respWriter, "Chunk exceeds transfer limit", http.StatusBadRequest)
		return
	}

	inboundHttpReq.Body = http.MaxBytesReader(respWriter, inboundHttpReq.Body, expectedByteLen+1)
	rawBlockBytes, bodyReadErr := io.ReadAll(inboundHttpReq.Body)
	if bodyReadErr != nil {
		http.Error(respWriter, "Cannot read chunk", http.StatusBadRequest)
		return
	}
	if verifyErr := ValidateReceivedChunkIntegrity(sessionPtr.expectedFileMeta, blockIdx, rawBlockBytes); verifyErr != nil {
		http.Error(respWriter, "Chunk size or hash mismatch", http.StatusBadRequest)
		return
	}

	stagedBlockPath := filepath.Join(sessionPtr.sessionStageRoot, sessionPtr.expectedFileMeta.FileName, fmt.Sprintf("chunk_%d.chunk", blockIdx))
	if writeErr := os.WriteFile(stagedBlockPath, rawBlockBytes, 0644); writeErr != nil {
		http.Error(respWriter, "Cannot save chunk", http.StatusInternalServerError)
		return
	}

	// Track unique received chunk indices for accurate byte telemetry.
	sessionPtr.receivedCountLock.Lock()
	sessionPtr.receivedByteSizes[blockIdx] = len(rawBlockBytes)
	sessionPtr.receivedCountLock.Unlock()
	respWriter.WriteHeader(http.StatusOK)
}

// commitIncomingTransfer materializes reused chunks, verifies every block,
// invokes applyVerifiedFn, caches accepted blocks, and returns TransferCompletion.
func (transferHostPtr *chunkTransferHost) commitIncomingTransfer(respWriter http.ResponseWriter, inboundHttpReq *http.Request) {
	if inboundHttpReq.Method != http.MethodPost {
		respWriter.Header().Set("Allow", "POST")
		http.Error(respWriter, "Only POST requests are allowed", http.StatusMethodNotAllowed)
		return
	}

	senderDeviceID, authErr := authenticatePeerMTLS(transferHostPtr.peerRegistryRef, inboundHttpReq, "")
	if authErr != nil {
		http.Error(respWriter, authErr.Error(), http.StatusUnauthorized)
		return
	}

	var completeReqBody struct {
		TransferID string `json:"transferId"`
	}
	if jsonErr := readTransferJSON(respWriter, inboundHttpReq, &completeReqBody); jsonErr != nil {
		http.Error(respWriter, "Invalid completion request", http.StatusBadRequest)
		return
	}

	transferHostPtr.hostMapMutex.Lock()
	sessionPtr := transferHostPtr.activeSessionMap[completeReqBody.TransferID]
	transferHostPtr.hostMapMutex.Unlock()
	if sessionPtr == nil {
		http.Error(respWriter, "Unknown or expired transfer", http.StatusNotFound)
		return
	}

	sessionPtr.sessionGuardMutex.Lock()
	defer sessionPtr.sessionGuardMutex.Unlock()

	if sessionPtr.senderDeviceKey != senderDeviceID {
		http.Error(respWriter, "Transfer belongs to a different peer", http.StatusUnauthorized)
		return
	}
	if time.Now().After(sessionPtr.sessionExpiryTime) {
		http.Error(respWriter, "Unknown or expired transfer", http.StatusNotFound)
		return
	}

	// Return cached completion outcome if sender retries /transfer/complete.
	if sessionPtr.sessionFinalized {
		writeTransferJSON(respWriter, TransferCompletion{
			TransferID:   completeReqBody.TransferID,
			Completed:    sessionPtr.conflictCopyRel == "" && !sessionPtr.keptLocalFlag,
			ConflictFile: sessionPtr.conflictCopyRel,
			KeepLocal:    sessionPtr.keptLocalFlag,
			FileHash:     sessionPtr.expectedFileMeta.FileHash,
		})
		return
	}

	if !transferHostPtr.verifyTransferStaging(respWriter, inboundHttpReq, completeReqBody.TransferID, sessionPtr) {
		return
	}
	if transferHostPtr.applyVerifiedFn == nil {
		http.Error(respWriter, "Reconstruction unavailable", http.StatusInternalServerError)
		return
	}

	receiptStats := ReceivedTransferStats{ChunksReceived: len(sessionPtr.receivedByteSizes)}
	for _, blockByteLen := range sessionPtr.receivedByteSizes {
		receiptStats.BytesReceived += int64(blockByteLen)
	}

	if applyErr := transferHostPtr.applyVerifiedFn(sessionPtr.expectedFileMeta, sessionPtr.sessionStageRoot, receiptStats); applyErr != nil {
		var keepLocalErr *KeepLocalError
		var syncConflictErr *SyncConflictError
		switch {
		case errors.As(applyErr, &keepLocalErr):
			sessionPtr.sessionFinalized = true
			sessionPtr.keptLocalFlag = true
			os.RemoveAll(sessionPtr.sessionStageRoot)
			writeTransferJSON(respWriter, TransferCompletion{TransferID: completeReqBody.TransferID, KeepLocal: true})
		case errors.As(applyErr, &syncConflictErr):
			sessionPtr.sessionFinalized = true
			sessionPtr.conflictCopyRel = syncConflictErr.ConflictFile
			os.RemoveAll(sessionPtr.sessionStageRoot)
			writeTransferJSON(respWriter, TransferCompletion{TransferID: completeReqBody.TransferID, ConflictFile: syncConflictErr.ConflictFile})
		default:
			reportTransferFailure(respWriter, completeReqBody.TransferID, sessionPtr.expectedFileMeta.FileName, "Apply verified file", applyErr, http.StatusInternalServerError)
		}
		return
	}

	if cacheErr := cacheVerifiedTransfer(transferHostPtr.workspaceRootDir, sessionPtr.sessionStageRoot, sessionPtr.expectedFileMeta, transferHostPtr.chunkIndexRef); cacheErr != nil {
		reportTransferFailure(respWriter, completeReqBody.TransferID, sessionPtr.expectedFileMeta.FileName, "Cache verified chunks", cacheErr, http.StatusInternalServerError)
		return
	}

	removeFileStaging(
		filepath.Join(transferHostPtr.workspaceRootDir, "File Chunks", ".transfers"),
		strings.ReplaceAll(sessionPtr.expectedFileMeta.FileName, "*", "_")+"-incoming-",
	)
	if transferHostPtr.onAcceptedHook != nil {
		go transferHostPtr.onAcceptedHook()
	}

	sessionPtr.sessionFinalized = true
	writeTransferJSON(respWriter, TransferCompletion{
		TransferID: completeReqBody.TransferID,
		Completed:  true,
		FileHash:   sessionPtr.expectedFileMeta.FileHash,
	})
}

// verifyTransferStaging copies reusable cached blocks into staging and verifies
// every expected chunk, fetching missing blocks from registered peers if needed.
func (transferHostPtr *chunkTransferHost) verifyTransferStaging(
	respWriter http.ResponseWriter,
	inboundHttpReq *http.Request,
	sessionIDStr string,
	sessionPtr *stagedSessionState,
) bool {
	for blockIdx, isReusable := range sessionPtr.reusableBlockMask {
		if !isReusable {
			continue
		}
		blockFileName := fmt.Sprintf("chunk_%d.chunk", blockIdx)
		cachedBlockPath := filepath.Join(transferHostPtr.workspaceRootDir, "File Chunks", sessionPtr.expectedFileMeta.FileName, blockFileName)
		verifiedBytes, readVerifyErr := readVerifiedChunk(cachedBlockPath, sessionPtr.expectedFileMeta, blockIdx)
		if readVerifyErr != nil {
			reportTransferFailure(respWriter, sessionIDStr, sessionPtr.expectedFileMeta.FileName, fmt.Sprintf("Read cached chunk %d", blockIdx), readVerifyErr, http.StatusConflict)
			return false
		}
		stagedBlockPath := filepath.Join(sessionPtr.sessionStageRoot, sessionPtr.expectedFileMeta.FileName, blockFileName)
		if writeErr := os.WriteFile(stagedBlockPath, verifiedBytes, 0644); writeErr != nil {
			reportTransferFailure(respWriter, sessionIDStr, sessionPtr.expectedFileMeta.FileName, fmt.Sprintf("Stage cached chunk %d", blockIdx), writeErr, http.StatusInternalServerError)
			return false
		}
	}

	for blockIdx, wantedHexDigest := range sessionPtr.expectedFileMeta.ChunkHashes {
		stagedBlockPath := filepath.Join(sessionPtr.sessionStageRoot, sessionPtr.expectedFileMeta.FileName, fmt.Sprintf("chunk_%d.chunk", blockIdx))
		if _, verifyErr := readVerifiedChunk(stagedBlockPath, sessionPtr.expectedFileMeta, blockIdx); verifyErr != nil {
			if transferHostPtr.peerRegistryRef != nil && transferHostPtr.peerRegistryRef.Status().Registered {
				if peerBlockBytes, _, fetchErr := transferHostPtr.peerRegistryRef.RetrieveChunk(inboundHttpReq.Context(), wantedHexDigest); fetchErr == nil {
					if os.WriteFile(stagedBlockPath, peerBlockBytes, 0644) == nil {
						if _, reverifyErr := readVerifiedChunk(stagedBlockPath, sessionPtr.expectedFileMeta, blockIdx); reverifyErr == nil {
							sessionPtr.receivedByteSizes[blockIdx] = len(peerBlockBytes)
							continue
						}
					}
				}
			}
			reportTransferFailure(respWriter, sessionIDStr, sessionPtr.expectedFileMeta.FileName, fmt.Sprintf("Verify chunk %d", blockIdx), verifyErr, http.StatusConflict)
			return false
		}
	}
	return true
}
