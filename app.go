// One application instance coordinates workspace edits, file uploads, and peer registration.
// Watcher events and Wails commands use the same version and transfer pipeline.

package main

// FileSync application orchestration.
//
// This file connects the desktop application to chunk preparation, version metadata,
// incremental and whole-file transfer, coordinator registration, automatic sync,
// peer pulls, startup/shutdown services, and frontend progress reporting.

import (
	"FileSyncWails/network"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/fsnotify/fsnotify"
	"github.com/wailsapp/wails/v2/pkg/runtime"
)

// App holds the workspace, database, transfer controls, network registry, and
// background services that FileSync keeps open for the lifetime of the desktop app.
type App struct {
	wailsRuntimeContext        context.Context
	syncFolderPath             string            // Workspace folder watched for changes.
	workspaceChangeWatcher     *fsnotify.Watcher // Reports file changes to the backend.
	chunkStoragePath           string            // Local cache for file chunks.
	rebuiltOutputPath          string
	localMetadataDatabase      *sql.DB
	configuredChunkBytes       atomic.Int64           // Read by workers while Settings can update the size.
	autoSyncEnabled            bool                   // When true, file watcher pushes changes automatically
	autoSyncTarget             string                 // Peer address or "all" for automatic sync
	autoSyncMutex              sync.RWMutex           // Protects autoSyncEnabled and autoSyncTarget
	pendingFileTimers          map[string]*time.Timer // Wait for edits to settle before processing a file.
	fileTimerMutex             sync.Mutex             // Protects timers shared by watcher callbacks.
	outgoingTransferMutex      sync.Mutex             // Prevent overlapping outgoing transfers from this app.
	transferControlMutex       sync.Mutex             // Protects the active outgoing transfer cancellation function.
	cancelCurrentTransfer      context.CancelFunc     // Cancels the current outgoing transfer when requested by the workspace.
	outgoingTransferPaused     atomic.Bool            // Pauses chunk workers between requests without discarding completed chunks.
	fileProcessingMutex        sync.Mutex             // Serialize watcher processing with remote apply.
	remoteFileHashes           map[string]string      // Verified remote contents, guarded by fileProcessingMutex.
	localDeviceRegistry        *network.DeviceRegistry
	cachedChunkIndex           *network.ChunkFileIndex
	cancelNetworkServices      context.CancelFunc
	startupReadySignal         chan struct{} // Releases registration calls once startup finishes.
	registrationStartupFailure error         // Records why the local registry could not start.
}

// Rabindra Neupane
// SyncResult reports chunk content bytes, excluding metadata and HTTP overhead.
type SyncResult struct {
	KeepLocal      bool   `json:"keepLocal,omitempty"`
	BaseUpdated    bool   `json:"baseUpdated"`
	TotalChunks    int    `json:"totalChunks"`
	ChunksSent     int    `json:"chunksSent"`
	ChunkBytesSent int64  `json:"chunkBytesSent"`
	ConflictFile   string `json:"conflictFile,omitempty"`
}

// Rabindra Neupane
// TransferProgress reports the current preparation or upload step to the workspace.
type TransferProgress struct {
	FileName        string `json:"fileName"`
	Address         string `json:"address"`
	Phase           string `json:"phase"`
	ChunksSent      int    `json:"chunksSent"`
	TotalChunks     int    `json:"totalChunks"`
	BytesSent       int64  `json:"bytesSent"`
	TotalBytes      int64  `json:"totalBytes"`
	PreparationStep string `json:"preparationStep,omitempty"`
	BytesPrepared   int64  `json:"bytesPrepared,omitempty"`
}

// Rabindra Neupane
// Chunking implementation: Nisham Karki
// Version metadata implementation: Santosh Tripathee
// Incremental network integration: Rabindra Neupane
// SyncFile sends only the chunks requested by the selected receiver.
func (fileSyncApplication *App) SyncFile(targetPeerAddress, workspaceFileName string) (*SyncResult, error) {
	// Start the normal incremental transfer workflow.
	return fileSyncApplication.executePreparedTransfer(targetPeerAddress, workspaceFileName, false)
}

// validateWorkspacePath validates and normalizes a relative path inside Synced Files.
// It accepts Windows separators and passes the normalized path to the common validator.
func validateWorkspacePath(transferRawPath string) (string, error) {
	// Accept Windows separators and pass one path format to the shared validator.
	normalizedFilePath := strings.ReplaceAll(strings.TrimSpace(transferRawPath), "\\", "/")
	return network.ValidateRelativeFilePath(normalizedFilePath)
}

// Rabindra Neupane
// executePreparedTransfer prepares one workspace snapshot and then sends either
// requested chunks or the whole file. Both paths use the conflict metadata
// contributed by Santosh Tripathee and wait for the receiver's acknowledgement.
func (fileSyncApplication *App) executePreparedTransfer(targetPeerAddress, workspaceFileName string, sendWholeFile bool) (outgoingSyncResult *SyncResult, outgoingSyncError error) {
	// Report the selected mode in the same log entry as the file and destination.
	selectedTransferMode := "incremental"
	if sendWholeFile {
		selectedTransferMode = "whole-file benchmark"
	}

	fileSyncApplication.emitSystemLog("info", "Transfer", fmt.Sprintf("Started %s sync of %s to %s", selectedTransferMode, workspaceFileName, targetPeerAddress))
	// Read the named results at return time so early exits are logged as well.
	defer func() {
		switch {
		case errors.Is(outgoingSyncError, context.Canceled):
			fileSyncApplication.emitSystemLog("info", "Transfer", fmt.Sprintf("Cancelled %s for %s", selectedTransferMode, workspaceFileName))
		case outgoingSyncError != nil:
			fileSyncApplication.emitSystemLog("error", "Transfer", fmt.Sprintf("%s sync of %s failed: %v", selectedTransferMode, workspaceFileName, outgoingSyncError))
		case outgoingSyncResult == nil:
			return
		// Both outcomes below preserve the receiver's file instead of claiming a verified overwrite.
		case outgoingSyncResult.ConflictFile != "":
			fileSyncApplication.emitSystemLog("warn", "Conflict", fmt.Sprintf("Sync of %s preserved both versions as %s", workspaceFileName, outgoingSyncResult.ConflictFile))
		case outgoingSyncResult.KeepLocal:
			fileSyncApplication.emitSystemLog("warn", "Transfer", fmt.Sprintf("Peer kept its newer version of %s", workspaceFileName))
		default:
			fileSyncApplication.emitSystemLog("info", "Transfer", fmt.Sprintf("Verified %s: sent %d of %d chunks (%d bytes), base updated: %t", workspaceFileName, outgoingSyncResult.ChunksSent, outgoingSyncResult.TotalChunks, outgoingSyncResult.ChunkBytesSent, outgoingSyncResult.BaseUpdated))
		}
	}()

	// Lock transfer work so two outgoing syncs cannot mix progress and state.
	if !fileSyncApplication.outgoingTransferMutex.TryLock() {
		return nil, fmt.Errorf("another file transfer is already running")
	}

	defer fileSyncApplication.outgoingTransferMutex.Unlock()

	// Validate the workspace path before opening the file.
	cleanRelPath, validateWorkspaceError := validateWorkspacePath(workspaceFileName)
	if validateWorkspaceError != nil {
		return nil, fmt.Errorf("select a valid file name")
	}

	workspaceFileName = cleanRelPath

	// Santosh Tripathee: start measuring the complete synchronization workflow.
	initialCPUTime := processCPUTime()
	transferPrepareStart := time.Now()
	transferParentContext := fileSyncApplication.wailsRuntimeContext
	if transferParentContext == nil {
		transferParentContext = context.Background()
	}

	// Register cancellation before waiting for the workspace or reading the file.
	workspaceRequestContext, cancelOutgoingTransfer := context.WithCancel(transferParentContext)
	fileSyncApplication.transferControlMutex.Lock()
	fileSyncApplication.cancelCurrentTransfer = cancelOutgoingTransfer
	fileSyncApplication.transferControlMutex.Unlock()
	fileSyncApplication.outgoingTransferPaused.Store(false)
	defer func() {
		// Release the current control handle after this transfer has completely stopped.
		cancelOutgoingTransfer()
		fileSyncApplication.transferControlMutex.Lock()
		fileSyncApplication.cancelCurrentTransfer = nil
		fileSyncApplication.transferControlMutex.Unlock()
	}()

	var lastPreparationUpdate time.Time
	lastPreparationStep := ""
	transferReportPreparation := func(preparedFileStep string, transferPreparedBytes, totalFileBytes int64) {
		// Limit frequent events but show each new stage and its final byte count.
		preparedFileNow := time.Now()
		if preparedFileStep == lastPreparationStep && transferPreparedBytes != totalFileBytes && preparedFileNow.Sub(lastPreparationUpdate) < 150*time.Millisecond {
			return
		}

		lastPreparationUpdate, lastPreparationStep = preparedFileNow, preparedFileStep
		fileSyncApplication.emitTransferProgress(TransferProgress{FileName: workspaceFileName, Address: targetPeerAddress, Phase: "Preparing",
			PreparationStep: preparedFileStep, BytesPrepared: transferPreparedBytes, TotalBytes: totalFileBytes})
	}

	transferReportPreparation("Waiting for workspace", 0, 0)

	// Let Cancel interrupt the wait if the watcher is already processing a file.
	if lockTransferError := fileSyncApplication.lockTransferPreparation(workspaceRequestContext); lockTransferError != nil {
		return nil, lockTransferError
	}

	// Release the processing lock before network I/O to allow reverse transfers.
	preparedFileBlocks, transferSnapshotMetadata, filePreparationError := fileSyncApplication.prepareTransferSnapshot(workspaceRequestContext, workspaceFileName, transferReportPreparation)
	fileSyncApplication.fileProcessingMutex.Unlock()
	if filePreparationError != nil {
		return nil, errors.Join(workspaceRequestContext.Err(), filePreparationError)
	}

	// Check for cancellation again before opening a connection to the peer.
	if requestContextError := workspaceRequestContext.Err(); requestContextError != nil {
		return nil, requestContextError
	}

	if transferSnapshotMetadata.DeviceID == "" {
		return nil, fmt.Errorf("register this device with a coordinator before sending files")
	}

	// Santosh Tripathee: record metrics after every completed or failed network transfer.
	transferPrepareTime := time.Since(transferPrepareStart)
	networkTransferStart := time.Now()
	defer func() {
		fileSyncApplication.recordSyncPerformance(workspaceFileName, sendWholeFile, transferSnapshotMetadata.FileSize, transferSnapshotMetadata.ChunkSize, len(preparedFileBlocks),
			metadataSizeBytes(transferSnapshotMetadata), transferPrepareTime, networkTransferStart, initialCPUTime, outgoingSyncResult, outgoingSyncError)
	}()

	currentOperationResult := &SyncResult{TotalChunks: len(preparedFileBlocks)}

	// Use the registry's authenticated client for all requests in the send.
	outgoingPeerClient := fileSyncApplication.localDeviceRegistry.TransferHTTPClient()
	if sendWholeFile {
		// Build the benchmark payload only after the cancellable context is ready.
		currentPayloadData := make([]byte, 0, transferSnapshotMetadata.FileSize)
		for _, currentFileChunk := range preparedFileBlocks {
			if currentOperationError := workspaceRequestContext.Err(); currentOperationError != nil {
				return nil, currentOperationError
			}
			currentPayloadData = append(currentPayloadData, currentFileChunk.Data...)
		}

		fileSyncApplication.emitTransferProgress(TransferProgress{FileName: workspaceFileName, Address: targetPeerAddress, Phase: "Sending whole file", TotalChunks: len(preparedFileBlocks), TotalBytes: transferSnapshotMetadata.FileSize})

		// Send the entire snapshot as the benchmark comparison.
		fileSendingError := network.SendFile(workspaceRequestContext, targetPeerAddress, transferSnapshotMetadata, currentPayloadData, outgoingPeerClient)
		currentOperationResult.ChunksSent, currentOperationResult.ChunkBytesSent = len(preparedFileBlocks), int64(len(currentPayloadData))
		fileSyncApplication.emitTransferProgress(TransferProgress{FileName: workspaceFileName, Address: targetPeerAddress, Phase: "Verifying", ChunksSent: currentOperationResult.ChunksSent, TotalChunks: len(preparedFileBlocks), BytesSent: currentOperationResult.ChunkBytesSent, TotalBytes: transferSnapshotMetadata.FileSize})
		return fileSyncApplication.finishOutgoingSync(workspaceFileName, transferSnapshotMetadata, currentOperationResult, fileSendingError)
	}

	// Ask the receiver which content blocks are missing before uploads begin.
	receiverChunkPlan, transferStartError := network.StartChunkTransfer(workspaceRequestContext, targetPeerAddress, transferSnapshotMetadata, outgoingPeerClient)
	if transferStartError != nil {
		return nil, fmt.Errorf("start incremental sync: %w", transferStartError)
	}

	fileSyncApplication.emitTransferProgress(TransferProgress{FileName: workspaceFileName, Address: targetPeerAddress, Phase: "Sending chunks", TotalChunks: len(preparedFileBlocks), TotalBytes: transferSnapshotMetadata.FileSize})
	if chunkSendingError := sendNeededChunks(workspaceRequestContext, outgoingPeerClient, targetPeerAddress, receiverChunkPlan.TransferID, receiverChunkPlan.NeededChunks, preparedFileBlocks, currentOperationResult, fileSyncApplication.awaitTransferResume, func(transferSentChunks int, transferSentBytes int64) {
		// Emit bounded real progress from completed chunk uploads.
		fileSyncApplication.emitTransferProgress(TransferProgress{FileName: workspaceFileName, Address: targetPeerAddress, Phase: "Sending chunks", ChunksSent: transferSentChunks, TotalChunks: len(preparedFileBlocks), BytesSent: transferSentBytes, TotalBytes: transferSnapshotMetadata.FileSize})
	}); chunkSendingError != nil {
		return nil, chunkSendingError
	}

	// Even an unchanged or empty file needs explicit receiver verification.
	fileSyncApplication.emitTransferProgress(TransferProgress{FileName: workspaceFileName, Address: targetPeerAddress, Phase: "Verifying", ChunksSent: currentOperationResult.ChunksSent, TotalChunks: len(preparedFileBlocks), BytesSent: currentOperationResult.ChunkBytesSent, TotalBytes: transferSnapshotMetadata.FileSize})
	transferCompletionError := network.CompleteChunkTransfer(workspaceRequestContext, targetPeerAddress, receiverChunkPlan.TransferID, transferSnapshotMetadata.FileHash, outgoingPeerClient)
	return fileSyncApplication.finishOutgoingSync(workspaceFileName, transferSnapshotMetadata, currentOperationResult, transferCompletionError)
}

// Rabindra Neupane
// sendNeededChunks uploads missing chunks using a small worker pool so large files reuse connections cleanly.
func sendNeededChunks(workspaceRequestContext context.Context, outgoingPeerClient *http.Client, targetPeerAddress, activeTransferID string, neededChunksNeeded []int, preparedFileBlocks []Chunk, currentOperationResult *SyncResult, waitForResume func(context.Context) error, transferReportProgress func(int, int64)) error {
	// Skip uploading when the receiver already has every chunk.
	if len(neededChunksNeeded) == 0 {
		return nil
	}

	// Start at most one worker per requested chunk, capped at six connections.
	transferWorkerCount := min(6, len(neededChunksNeeded))

	// Stop remaining workers right away if one chunk upload fails.
	transferUploadContext, transferCancelUploads := context.WithCancel(workspaceRequestContext)
	defer transferCancelUploads()

	// Put every needed chunk index into the work channel.
	transferChunkJobs := make(chan int, len(neededChunksNeeded))
	for _, transferChunkIndex := range neededChunksNeeded {
		transferChunkJobs <- transferChunkIndex
	}

	close(transferChunkJobs)

	var sentChunkCount atomic.Int64
	var sentChunkBytes atomic.Int64
	var firstUploadError error
	var transferErrorMutex sync.Mutex
	var uploadWaitGroup sync.WaitGroup

	// Start upload workers that share the pooled HTTP client.
	for transferWorkerIndex := 0; transferWorkerIndex < transferWorkerCount; transferWorkerIndex++ {
		uploadWaitGroup.Add(1)
		go func() {
			defer uploadWaitGroup.Done()

			// Take one chunk at a time per worker so cancellation can stop the remaining jobs.
			for workspaceChunkIndex := range transferChunkJobs {
				// Pause safely between chunk requests while retaining prior completed uploads.
				if waitForError := waitForResume(transferUploadContext); waitForError != nil {
					transferErrorMutex.Lock()
					if firstUploadError == nil {
						firstUploadError = waitForError
						transferCancelUploads()
					}
					transferErrorMutex.Unlock()
					return
				}

				if transferUploadContext.Err() != nil {
					return
				}

				// Read the requested block from the snapshot and keep the first upload error.
				currentFileChunk := preparedFileBlocks[workspaceChunkIndex]
				if chunkSendError := network.SendTransferChunk(transferUploadContext, targetPeerAddress, activeTransferID, workspaceChunkIndex, currentFileChunk.Data, outgoingPeerClient); chunkSendError != nil {
					transferErrorMutex.Lock()
					if firstUploadError == nil {
						firstUploadError = fmt.Errorf("send chunk %d: %w", workspaceChunkIndex, chunkSendError)
						transferCancelUploads()
					}
					transferErrorMutex.Unlock()
					return
				}

				// Count bytes only after the receiver accepts the block.
				transferCompletedChunks := int(sentChunkCount.Add(1))
				transferCompletedBytes := sentChunkBytes.Add(int64(len(currentFileChunk.Data)))

				// Limit UI events while always reporting the final completed chunk.
				if transferReportProgress != nil && (transferCompletedChunks == len(neededChunksNeeded) || transferCompletedChunks%8 == 0) {
					transferReportProgress(transferCompletedChunks, transferCompletedBytes)
				}
			}
		}()
	}

	// Wait for all workers before returning the final totals and error.
	uploadWaitGroup.Wait()
	currentOperationResult.ChunksSent = int(sentChunkCount.Load())
	currentOperationResult.ChunkBytesSent = sentChunkBytes.Load()
	return firstUploadError
}

// Rabindra Neupane
// SetTransferPaused pauses or resumes chunk uploads for the active outgoing transfer.
func (fileSyncApplication *App) SetTransferPaused(transferPausedPaused bool) {
	// Store the requested state atomically so every worker sees it before its next chunk.
	fileSyncApplication.outgoingTransferPaused.Store(transferPausedPaused)
}

// Rabindra Neupane
// CancelActiveTransfer stops the current outgoing transfer and keeps completed chunks reusable.
func (fileSyncApplication *App) CancelActiveTransfer() bool {
	// Read the current cancellation function under the control mutex.
	fileSyncApplication.transferControlMutex.Lock()
	transferCancelTransfer := fileSyncApplication.cancelCurrentTransfer
	fileSyncApplication.transferControlMutex.Unlock()

	// Report whether there was an active transfer to stop.
	if transferCancelTransfer == nil {
		return false
	}

	// Cancel all request and chunk-worker contexts for this transfer.
	transferCancelTransfer()
	return true
}

// Rabindra Neupane
// awaitTransferResume yields until the user resumes or cancels the active transfer.
func (fileSyncApplication *App) awaitTransferResume(activeRequestContext context.Context) error {
	for fileSyncApplication.outgoingTransferPaused.Load() {
		select {
		case <-activeRequestContext.Done():
			return activeRequestContext.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
	return activeRequestContext.Err()
}

// Rabindra Neupane
// emitTransferProgress publishes transfer progress events when a Wails runtime context is present.
func (fileSyncApplication *App) emitTransferProgress(reportTransferProgress TransferProgress) {
	if fileSyncApplication.wailsRuntimeContext == nil || fileSyncApplication.wailsRuntimeContext.Value("events") == nil {
		return
	}

	runtime.EventsEmit(fileSyncApplication.wailsRuntimeContext, "transfer-progress", reportTransferProgress)
}

// Rabindra Neupane
// finishOutgoingSync translates receiver outcomes into SyncResult and advances the shared base
// only when the local workspace still matches the verified snapshot.
func (fileSyncApplication *App) finishOutgoingSync(workspaceFileName string, outgoingSyncMeta network.FileMetadata, currentOperationResult *SyncResult, peerTransferError error) (*SyncResult, error) {
	// Translate receiver conflict and keep-local outcomes into normal SyncResult states.
	if peerTransferError != nil {
		var transferConflictErr *network.SyncConflictError
		var transferKeepErr *network.KeepLocalError
		switch {
		case errors.As(peerTransferError, &transferConflictErr):
			currentOperationResult.ConflictFile = transferConflictErr.ConflictFile
			return currentOperationResult, nil
		case errors.As(peerTransferError, &transferKeepErr):
			currentOperationResult.KeepLocal = true
			return currentOperationResult, nil
		default:
			return nil, fmt.Errorf("complete verified sync: %w", peerTransferError)
		}
	}

	// Recheck the local workspace before advancing the shared synchronization base.
	fileSyncApplication.fileProcessingMutex.Lock()
	defer fileSyncApplication.fileProcessingMutex.Unlock()

	transferDiskHash, hashFileError := HashFileOnDisk(filepath.Join(fileSyncApplication.syncFolderPath, workspaceFileName))
	if hashFileError != nil {
		return nil, hashFileError
	}

	var transferCurrentVer int
	if databaseScanError := fileSyncApplication.localMetadataDatabase.QueryRow("SELECT current_version FROM files WHERE id=?", workspaceFileName).Scan(&transferCurrentVer); databaseScanError != nil {
		return nil, databaseScanError
	}

	// Advance the shared base only if the local file still matches the exact snapshot the peer verified.
	if transferDiskHash == outgoingSyncMeta.FileHash && transferCurrentVer == outgoingSyncMeta.Version {
		if setBaseError := SetBaseHash(fileSyncApplication.localMetadataDatabase, workspaceFileName, outgoingSyncMeta.FileHash); setBaseError != nil {
			return nil, fmt.Errorf("receiver verified file but saving sender base failed: %w", setBaseError)
		}
		currentOperationResult.BaseUpdated = true
	}

	if _, databaseWriteError := fileSyncApplication.localMetadataDatabase.Exec("UPDATE files SET last_sync_chunk_size = ? WHERE id = ?", outgoingSyncMeta.ChunkSize, workspaceFileName); databaseWriteError != nil {
		return nil, fmt.Errorf("saving last sync chunk size failed: %w", databaseWriteError)
	}

	fmt.Printf("Verified sync of %s: %d/%d chunks, %d chunk data bytes (excluding metadata/HTTP)\n", workspaceFileName, currentOperationResult.ChunksSent, currentOperationResult.TotalChunks, currentOperationResult.ChunkBytesSent)
	return currentOperationResult, nil
}

// Rabindra Neupane
// Caller holds fileProcessingMutex. Chunking/storage: Nisham Karki.
// Version recording: Santosh Tripathee. Preparation coordination: Rabindra Neupane.
// buildFileSnapshot records and returns one stable outgoing file snapshot.
func (fileSyncApplication *App) buildFileSnapshot(workspaceFileName string) ([]Chunk, network.FileMetadata, error) {
	// Keep watcher and peer-metadata callers on the existing preparation path.
	return fileSyncApplication.prepareTransferSnapshot(context.Background(), workspaceFileName, nil)
}

// Rabindra Neupane
// prepareTransferSnapshot captures the chunk boundaries, caches the resulting
// blocks, and reads back the recorded version before returning transfer metadata.
// File edits or cancellation during preparation cause it to return an error.
func (fileSyncApplication *App) prepareTransferSnapshot(activeRequestContext context.Context, workspaceFileName string, reportTransferProgress func(string, int64, int64)) (_ []Chunk, transferSnapshotMeta network.FileMetadata, transferPrepErr error) {
	if fileSyncApplication.localMetadataDatabase == nil {
		return nil, transferSnapshotMeta, fmt.Errorf("file metadata database is unavailable")
	}

	absoluteFilePath := filepath.Join(fileSyncApplication.syncFolderPath, workspaceFileName)
	if reportTransferProgress != nil {
		reportTransferProgress("Waiting for file", 0, 0)
	}

	if awaitReadableError := awaitReadableFile(activeRequestContext, absoluteFilePath); awaitReadableError != nil {
		return nil, transferSnapshotMeta, awaitReadableError
	}

	transferStatBefore, operationStatError := os.Stat(absoluteFilePath)
	if operationStatError != nil {
		return nil, transferSnapshotMeta, operationStatError
	}

	totalFileBytes := transferStatBefore.Size()
	// Carry the same size through hashing and metadata even if Settings changes.
	snapshotChunkSize := fileSyncApplication.effectiveChunkSize()
	preparedFileBlocks, operationStatError := readFileChunks(activeRequestContext, absoluteFilePath, snapshotChunkSize, func(transferSnapshotHashed int64) {
		if reportTransferProgress != nil {
			reportTransferProgress("Hashing file", transferSnapshotHashed, totalFileBytes)
		}
	})
	if operationStatError != nil {
		return nil, transferSnapshotMeta, operationStatError
	}

	var transferFinalizeCache func(bool) error
	transferSnapshotCommitted := false
	if reportTransferProgress != nil {
		var transferStageErr error
		transferFinalizeCache, transferStageErr = fileSyncApplication.stageTransferCache(activeRequestContext, workspaceFileName, preparedFileBlocks, reportTransferProgress, totalFileBytes)
		if transferStageErr != nil {
			return nil, transferSnapshotMeta, fmt.Errorf("save local chunks: %w", transferStageErr)
		}

		defer func() {
			if finalizeCacheError := transferFinalizeCache(transferSnapshotCommitted); finalizeCacheError != nil {
				transferPrepErr = errors.Join(transferPrepErr, fmt.Errorf("finish chunk cache update: %w", finalizeCacheError))
			}
			if transferSnapshotCommitted {
				fileSyncApplication.scheduleInventoryUpdate()
			}
		}()
	} else if writeChunkError := fileSyncApplication.writeChunkCache(absoluteFilePath, preparedFileBlocks); writeChunkError != nil {
		return nil, transferSnapshotMeta, fmt.Errorf("save local chunks: %w", writeChunkError)
	}

	transferStatAfter, operationStatError := os.Stat(absoluteFilePath)
	if operationStatError != nil {
		return nil, transferSnapshotMeta, operationStatError
	}

	if !os.SameFile(transferStatBefore, transferStatAfter) || transferStatBefore.Size() != transferStatAfter.Size() || !transferStatBefore.ModTime().Equal(transferStatAfter.ModTime()) {
		return nil, transferSnapshotMeta, fmt.Errorf("file changed during preparation; finish saving and try Sync Now again")
	}

	transferDevID := ""
	if fileSyncApplication.localDeviceRegistry != nil {
		transferDevID = fileSyncApplication.localDeviceRegistry.Status().DeviceID
	}

	if reportTransferProgress != nil {
		reportTransferProgress("Recording version", totalFileBytes, totalFileBytes)
	}

	if recordLocalError := recordLocalRevision(activeRequestContext, fileSyncApplication.localMetadataDatabase, fileSyncApplication.syncFolderPath, absoluteFilePath, transferDevID, preparedFileBlocks); recordLocalError != nil {
		return nil, transferSnapshotMeta, fmt.Errorf("record local file version: %w", recordLocalError)
	}

	transferSnapshotCommitted = true

	transferSnapshotMeta, operationStatError = fileSyncApplication.metadataForSync(activeRequestContext, workspaceFileName, preparedFileBlocks, snapshotChunkSize)
	if operationStatError == nil && transferFinalizeCache == nil {
		fileSyncApplication.scheduleInventoryUpdate()
	}

	return preparedFileBlocks, transferSnapshotMeta, operationStatError
}

// Rabindra Neupane
// metadataForSync reads the active SQLite revision and checks that its recorded
// chunks still match the prepared snapshot before advertising it to a peer.
func (fileSyncApplication *App) metadataForSync(activeRequestContext context.Context, workspaceFileName string, preparedFileBlocks []Chunk, snapshotChunkSize int) (network.FileMetadata, error) {
	// The size belongs to this snapshot and may differ from the current setting.
	fileMetadataMeta := network.FileMetadata{
		FileID:      workspaceFileName,
		FileName:    workspaceFileName,
		ChunkSize:   int64(snapshotChunkSize),
		ChunkHashes: make([]string, len(preparedFileBlocks)),
	}

	// Recalculate ordered chunk hashes, total size, and the whole-file digest from the snapshot.
	computedFileDigest := sha256.New()
	for currentChunkIndex, currentFileBlock := range preparedFileBlocks {
		if requestContextError := activeRequestContext.Err(); requestContextError != nil {
			return fileMetadataMeta, requestContextError
		}

		fileMetadataMeta.ChunkHashes[currentChunkIndex] = currentFileBlock.Hash
		fileMetadataMeta.FileSize += int64(len(currentFileBlock.Data))
		computedFileDigest.Write(currentFileBlock.Data)
	}

	fileMetadataMeta.FileHash = hex.EncodeToString(computedFileDigest.Sum(nil))
	if fileSyncApplication.localMetadataDatabase == nil {
		return fileMetadataMeta, fmt.Errorf("file metadata database is unavailable")
	}

	if fileSyncApplication.localDeviceRegistry != nil {
		fileMetadataMeta.DeviceID = fileSyncApplication.localDeviceRegistry.Status().DeviceID
	}

	// Read version metadata and chunk records in one transaction so they describe one database snapshot.
	activeDatabaseTransaction, transactionBeginError := fileSyncApplication.localMetadataDatabase.BeginTx(activeRequestContext, nil)
	if transactionBeginError != nil {
		return fileMetadataMeta, transactionBeginError
	}

	defer activeDatabaseTransaction.Rollback()

	var transferVerID, transferDbSize int64
	databaseScanError := activeDatabaseTransaction.QueryRowContext(activeRequestContext, `SELECT v.id, v.version_number, f.size, COALESCE(f.last_synced_hash, '')
		FROM files f JOIN file_versions v ON v.file_id = f.id AND v.version_number = f.current_version
		WHERE f.id = ? ORDER BY v.id DESC LIMIT 1`, workspaceFileName).Scan(&transferVerID, &fileMetadataMeta.Version, &transferDbSize, &fileMetadataMeta.BaseHash)
	switch {
	case databaseScanError == sql.ErrNoRows:
		return fileMetadataMeta, fmt.Errorf("file is still being processed; wait a moment and try Sync Now again")
	case databaseScanError != nil:
		return fileMetadataMeta, fmt.Errorf("read file version: %w", databaseScanError)
	}

	queryResultRows, transactionBeginError := activeDatabaseTransaction.QueryContext(activeRequestContext, "SELECT chunk_index, chunk_hash FROM chunks WHERE file_version_id = ? ORDER BY chunk_index", transferVerID)
	if transactionBeginError != nil {
		return fileMetadataMeta, transactionBeginError
	}

	defer queryResultRows.Close()

	// Confirm the database chunk order and hashes still match the prepared in-memory snapshot.
	forSyncMatched := 0
	for queryResultRows.Next() {
		var forSyncIdx int
		var expectedFileDigest string
		if operationScanError := queryResultRows.Scan(&forSyncIdx, &expectedFileDigest); operationScanError != nil {
			return fileMetadataMeta, operationScanError
		}

		if forSyncMatched >= len(preparedFileBlocks) || forSyncIdx != forSyncMatched || expectedFileDigest != preparedFileBlocks[forSyncMatched].Hash {
			return fileMetadataMeta, fmt.Errorf("file version is still being processed; wait a moment and try Sync Now again")
		}

		forSyncMatched++
	}

	if currentOperationError := queryResultRows.Err(); currentOperationError != nil {
		return fileMetadataMeta, currentOperationError
	}

	if forSyncMatched != len(preparedFileBlocks) || transferDbSize != fileMetadataMeta.FileSize {
		return fileMetadataMeta, fmt.Errorf("file version is still being processed; wait a moment and try Sync Now again")
	}

	return fileMetadataMeta, nil
}

// NewApp creates the application state that startup will fill in.
// The returned instance is ready for Wails to populate through its startup callback.
func NewApp() *App {
	// Create the application state before Wails startup fills its services.
	return &App{startupReadySignal: make(chan struct{})}
}

// Rabindra Neupane
// startup opens the FileSync workspace and starts its services when Wails launches.
func (fileSyncApplication *App) startup(activeRequestContext context.Context) {
	// Save the Wails context used by dialogs and frontend events.
	fileSyncApplication.wailsRuntimeContext = activeRequestContext

	// Release any registration calls waiting on the database and registry.
	if fileSyncApplication.startupReadySignal != nil {
		defer close(fileSyncApplication.startupReadySignal)
	}

	// Initialize the map that is used to manage file processing timers.
	fileSyncApplication.pendingFileTimers = make(map[string]*time.Timer)

	// Allow an optional startup chunk size override through the environment.
	if environmentChunkSize := strings.TrimSpace(os.Getenv("FILESYNC_CHUNK_SIZE")); environmentChunkSize != "" {
		if parsedChunkSize, sizeParseError := strconv.Atoi(environmentChunkSize); sizeParseError == nil && parsedChunkSize >= 1024 && parsedChunkSize <= 16<<20 {
			fileSyncApplication.configuredChunkBytes.Store(int64(parsedChunkSize))
		}
	}

	// Use the working directory as the home for FileSync's local files.
	getProjectDirectory, projectDirectoryError := os.Getwd()

	// Log a directory lookup error for startup diagnostics.
	if projectDirectoryError != nil {
		fmt.Println("Error getting project directory: ", projectDirectoryError)
	}

	// Set the workspace path that the watcher will monitor.
	fileSyncApplication.syncFolderPath = filepath.Join(
		getProjectDirectory,
		"Synced Files",
	)

	// Print the active workspace so it is easy to find during testing.
	fmt.Println("Sync folder path:", fileSyncApplication.syncFolderPath)

	// Create the workspace if this is the first run.
	os.MkdirAll(fileSyncApplication.syncFolderPath, 0755)

	// Keep reusable chunks in their own folder.
	fileSyncApplication.chunkStoragePath = filepath.Join(
		getProjectDirectory,
		"File Chunks",
	)

	// Create the index without scanning old chunks on the registration path.
	os.MkdirAll(fileSyncApplication.chunkStoragePath, 0755)
	fileSyncApplication.cachedChunkIndex = network.NewEmptyChunkFileIndex(fileSyncApplication.chunkStoragePath)

	// Create path used to store reconstructed files.
	fileSyncApplication.rebuiltOutputPath = filepath.Join(
		getProjectDirectory,
		"Reconstructed Files",
	)

	// Create the Reconstructed Files folder if it does not already exist.
	os.MkdirAll(
		fileSyncApplication.rebuiltOutputPath,
		0755,
	)

	// Open the database that stores file versions and device registration.
	initDatabaseDatabase, databaseInitializationError := InitDatabase(fileSyncApplication.syncFolderPath)

	if databaseInitializationError != nil {
		// Keep the original SQLite error available after the frontend loads.
		fileSyncApplication.registrationStartupFailure = fmt.Errorf("open metadata database: %w", databaseInitializationError)
		fmt.Println("Database setup failed:", databaseInitializationError)
		fileSyncApplication.emitSystemLog("error", "Startup", fileSyncApplication.registrationStartupFailure.Error())
		return
	}

	fileSyncApplication.localMetadataDatabase = initDatabaseDatabase

	// Use one shutdown signal for the registry, server, and archive maintenance.
	transferServiceContext, transferCancelNetwork := context.WithCancel(activeRequestContext)
	fileSyncApplication.cancelNetworkServices = transferCancelNetwork
	transferDeviceRegistry, registryOpeningError := network.OpenDeviceRegistry(transferServiceContext, initDatabaseDatabase, getProjectDirectory, 8080)
	fileSyncApplication.localDeviceRegistry = transferDeviceRegistry
	if transferDeviceRegistry != nil {
		// Give the registry access to the chunks this device can share.
		transferDeviceRegistry.SetChunkFileIndex(fileSyncApplication.cachedChunkIndex)
	}

	if registryOpeningError != nil {
		fileSyncApplication.registrationStartupFailure = fmt.Errorf("open device registry: %w", registryOpeningError)
		fmt.Println("Device registration setup failed:", registryOpeningError)
		fileSyncApplication.emitSystemLog("error", "Startup", "Device registration setup failed: "+registryOpeningError.Error())
	}

	// Watch the workspace for creates, edits, and removals.
	fileSyncApplication.FileWatcher(fileSyncApplication.syncFolderPath)

	// Start the peer server that receives transfers and serves file metadata.
	// Reconstruction implementation: Nisham Karki
	go network.StartServer(transferServiceContext, "8080", fileSyncApplication.completeIncomingTransfer, fileSyncApplication.localDeviceRegistry, fileSyncApplication.scheduleInventoryUpdate, fileSyncApplication.preparePeerMetadata)

	// Index verified cache files without delaying registration or the file list.
	go fileSyncApplication.cachedChunkIndex.Warm(transferServiceContext)

	// Santosh Tripathee: check the archive and remove expired copies, now and every hour
	go fileSyncApplication.runArchiveMaintenance(transferServiceContext.Done())

	// Santosh Tripathee: give files that were added while the app was closed a stored copy, so they can be archived if deleted
	go fileSyncApplication.prepareArchiveBaseline(transferServiceContext)

	fileSyncApplication.emitSystemLog("info", "Startup", fmt.Sprintf("FileSync ready; watching %s with %d-byte chunks", fileSyncApplication.syncFolderPath, fileSyncApplication.effectiveChunkSize()))
}

// registrationStartupError waits for startup and reports why the local registry is unavailable.
// Registration calls wait for the service startup signal before reading its result.
func (fileSyncApplication *App) registrationStartupError() error {
	// Wait for startup to finish publishing the registry and its error.
	if fileSyncApplication.startupReadySignal != nil {
		<-fileSyncApplication.startupReadySignal
	}

	if fileSyncApplication.localDeviceRegistry != nil {
		return nil
	}

	// Keep startup errors distinct from failures to reach a remote coordinator.
	if fileSyncApplication.registrationStartupFailure != nil {
		return fmt.Errorf("local registration startup failed: %w", fileSyncApplication.registrationStartupFailure)
	}

	return fmt.Errorf("local registration startup failed: device registry is unavailable")
}

// Rabindra Neupane
// ConfigureCoordinator updates whether this node acts as coordinator or pairs with one.
func (fileSyncApplication *App) ConfigureCoordinator(configureCoordinatorCoordinator bool, targetPeerAddress string, transferPairingCode string) error {
	if startupErrorError := fileSyncApplication.registrationStartupError(); startupErrorError != nil {
		return startupErrorError
	}

	if operationConfigureError := fileSyncApplication.localDeviceRegistry.Configure(configureCoordinatorCoordinator, targetPeerAddress, transferPairingCode); operationConfigureError != nil {
		fileSyncApplication.emitSystemLog("error", "Registration", "Role configuration failed: "+operationConfigureError.Error())
		return operationConfigureError
	}

	if configureCoordinatorCoordinator {
		fileSyncApplication.emitSystemLog("info", "Registration", "This device started as the coordinator")
	} else {
		fileSyncApplication.emitSystemLog("info", "Registration", "This device switched to client mode")
	}

	return nil
}

// DisconnectCoordinator pauses the client's coordinator connection while keeping saved registration data.
// Saved credentials can still be used when the client reconnects.
func (fileSyncApplication *App) DisconnectCoordinator() error {
	if startupErrorError := fileSyncApplication.registrationStartupError(); startupErrorError != nil {
		return startupErrorError
	}

	if operationDisconnectError := fileSyncApplication.localDeviceRegistry.Disconnect(); operationDisconnectError != nil {
		fileSyncApplication.emitSystemLog("error", "Registration", "Disconnect failed: "+operationDisconnectError.Error())
		return operationDisconnectError
	}

	fileSyncApplication.emitSystemLog("info", "Registration", "Disconnected from coordinator (registration data kept)")
	return nil
}

// ReconnectCoordinator resumes a paused client connection using saved registration data.
// The registry restores the saved peer identity before refreshing the connection.
func (fileSyncApplication *App) ReconnectCoordinator() error {
	if startupErrorError := fileSyncApplication.registrationStartupError(); startupErrorError != nil {
		return startupErrorError
	}

	currentPeerStatus := fileSyncApplication.localDeviceRegistry.Status()
	if currentPeerStatus.Coordinator {
		return fmt.Errorf("reconnect is only available in client mode")
	}

	if strings.TrimSpace(currentPeerStatus.CoordinatorAddress) == "" {
		return fmt.Errorf("no saved coordinator address to reconnect to")
	}

	if operationConfigureError := fileSyncApplication.localDeviceRegistry.Configure(false, currentPeerStatus.CoordinatorAddress, ""); operationConfigureError != nil {
		fileSyncApplication.emitSystemLog("error", "Registration", "Reconnect failed: "+operationConfigureError.Error())
		return operationConfigureError
	}

	fileSyncApplication.emitSystemLog("info", "Registration", "Reconnecting to coordinator "+currentPeerStatus.CoordinatorAddress)
	return nil
}

// SwitchToClientMode switches to Client mode and restores any saved Client registration if present.
// The previous coordinator session closes before the saved client setup is used.
func (fileSyncApplication *App) SwitchToClientMode() error {
	if startupErrorError := fileSyncApplication.registrationStartupError(); startupErrorError != nil {
		return startupErrorError
	}

	if restoreClientError := fileSyncApplication.localDeviceRegistry.RestoreClientOrReset(); restoreClientError != nil {
		fileSyncApplication.emitSystemLog("error", "Registration", "Role configuration failed: "+restoreClientError.Error())
		return restoreClientError
	}

	fileSyncApplication.emitSystemLog("info", "Registration", "This device switched to client mode")
	return nil
}

// ForgetCoordinatorRegistration clears saved client certificates, device ID, and coordinator address.
// The client will need fresh pairing credentials for its next registration.
func (fileSyncApplication *App) ForgetCoordinatorRegistration() error {
	if startupErrorError := fileSyncApplication.registrationStartupError(); startupErrorError != nil {
		return startupErrorError
	}

	if forgetClientError := fileSyncApplication.localDeviceRegistry.ForgetClientRegistration(); forgetClientError != nil {
		return forgetClientError
	}

	fileSyncApplication.emitSystemLog("info", "Registration", "Forgot saved coordinator registration data")
	return nil
}

// Rabindra Neupane
// StartCoordinatorPairing activates a temporary pairing window on the local coordinator.
func (fileSyncApplication *App) StartCoordinatorPairing() (network.PairingStatus, error) {
	if fileSyncApplication.localDeviceRegistry == nil {
		return network.PairingStatus{}, fmt.Errorf("device registration is unavailable")
	}

	currentPeerStatus, startPairingError := fileSyncApplication.localDeviceRegistry.StartPairing()
	if startPairingError != nil {
		fileSyncApplication.emitSystemLog("error", "Pairing", "Could not open pairing window: "+startPairingError.Error())
		return currentPeerStatus, startPairingError
	}

	fileSyncApplication.emitSystemLog("info", "Pairing", "Secure pairing window opened for two minutes")
	return currentPeerStatus, nil
}

// StopCoordinatorPairing immediately closes the active pairing window on the local coordinator.
// Existing enrolled clients retain their registration after the window closes.
func (fileSyncApplication *App) StopCoordinatorPairing() (network.PairingStatus, error) {
	if fileSyncApplication.localDeviceRegistry == nil {
		return network.PairingStatus{}, fmt.Errorf("device registration is unavailable")
	}

	currentPeerStatus, stopPairingError := fileSyncApplication.localDeviceRegistry.StopPairing()
	if stopPairingError != nil {
		fileSyncApplication.emitSystemLog("error", "Pairing", "Could not close pairing window: "+stopPairingError.Error())
		return currentPeerStatus, stopPairingError
	}

	fileSyncApplication.emitSystemLog("info", "Pairing", "Secure pairing window stopped by coordinator")
	return currentPeerStatus, nil
}

// StopCoordinator ends the active coordinator session on this device.
// The registry stops coordinating local pairing and membership for this session.
func (fileSyncApplication *App) StopCoordinator() error {
	if startupErrorError := fileSyncApplication.registrationStartupError(); startupErrorError != nil {
		return startupErrorError
	}

	if stopCoordinatorError := fileSyncApplication.localDeviceRegistry.StopCoordinator(); stopCoordinatorError != nil {
		fileSyncApplication.emitSystemLog("error", "Registration", "Could not stop coordinator: "+stopCoordinatorError.Error())
		return stopCoordinatorError
	}

	fileSyncApplication.emitSystemLog("info", "Registration", "Coordinator session ended")
	return nil
}

// SetCoordinatorOptions saves custom coordinator display name, LAN discovery visibility, and pairing timer.
// Invalid updates or failures to save them are returned to Settings.
func (fileSyncApplication *App) SetCoordinatorOptions(transferCustomName string, coordinatorOptionsDiscoverable bool, transferPairingMinutes int) error {
	if startupErrorError := fileSyncApplication.registrationStartupError(); startupErrorError != nil {
		return startupErrorError
	}

	if setCoordinatorError := fileSyncApplication.localDeviceRegistry.SetCoordinatorOptions(transferCustomName, coordinatorOptionsDiscoverable, transferPairingMinutes); setCoordinatorError != nil {
		fileSyncApplication.emitSystemLog("error", "Registration", "Could not save coordinator options: "+setCoordinatorError.Error())
		return setCoordinatorError
	}

	fileSyncApplication.emitSystemLog("info", "Registration", fmt.Sprintf("Updated coordinator options (discoverable=%v, timer=%d min)", coordinatorOptionsDiscoverable, transferPairingMinutes))
	return nil
}

// Rabindra Neupane
// GetCoordinatorPairingStatus returns the current coordinator pairing window state.
func (fileSyncApplication *App) GetCoordinatorPairingStatus() (network.PairingStatus, error) {
	if fileSyncApplication.localDeviceRegistry == nil {
		return network.PairingStatus{}, fmt.Errorf("device registration is unavailable")
	}

	return fileSyncApplication.localDeviceRegistry.GetPairingStatus(), nil
}

// Rabindra Neupane
// RemoveRegisteredDevice revokes a paired client certificate and token on the coordinator.
func (fileSyncApplication *App) RemoveRegisteredDevice(transferDeviceID string) error {
	if fileSyncApplication.localDeviceRegistry == nil {
		return fmt.Errorf("device registration is unavailable")
	}

	if revokeDeviceError := fileSyncApplication.localDeviceRegistry.RevokeDevice(transferDeviceID); revokeDeviceError != nil {
		fileSyncApplication.emitSystemLog("error", "Registration", "Device revocation failed: "+revokeDeviceError.Error())
		return revokeDeviceError
	}

	fileSyncApplication.emitSystemLog("warn", "Registration", "A registered device was revoked")
	return nil
}

// Rabindra Neupane
// GetRegistrationStatus returns the local node's registration state.
func (fileSyncApplication *App) GetRegistrationStatus() (network.RegistrationStatus, error) {
	if startupErrorError := fileSyncApplication.registrationStartupError(); startupErrorError != nil {
		return network.RegistrationStatus{}, startupErrorError
	}

	return fileSyncApplication.localDeviceRegistry.Status(), nil
}

// Rabindra Neupane
// GetRegisteredDevices returns the coordinator's current online and offline devices.
func (fileSyncApplication *App) GetRegisteredDevices() ([]network.Device, error) {
	// Check that registration is available before requesting devices.
	if startupErrorError := fileSyncApplication.registrationStartupError(); startupErrorError != nil {
		return nil, startupErrorError
	}

	// Read devices locally or from the selected coordinator.
	return fileSyncApplication.localDeviceRegistry.Devices()
}

// Rabindra Neupane
// shutdown stops the network services and pending workspace work.
func (fileSyncApplication *App) shutdown(activeRequestContext context.Context) {
	// Stop the HTTP server before closing shared services.
	if fileSyncApplication.cancelNetworkServices != nil {
		fileSyncApplication.cancelNetworkServices()
	}

	if fileSyncApplication.localDeviceRegistry != nil {
		// Stop device registration and heartbeat work.
		fileSyncApplication.localDeviceRegistry.Close()
	}

	if fileSyncApplication.workspaceChangeWatcher != nil {
		// Stop receiving new workspace events.
		fileSyncApplication.workspaceChangeWatcher.Close()
	}

	// Stop pending file jobs while holding the timer lock.
	fileSyncApplication.fileTimerMutex.Lock()
	for _, rangeValueTimer := range fileSyncApplication.pendingFileTimers {
		rangeValueTimer.Stop()
	}
	fileSyncApplication.fileTimerMutex.Unlock()
}

// Rabindra Neupane
// Reconstruction implementation: Nisham Karki
// Network integration: Rabindra Neupane
// completeIncomingTransfer applies a receiver transfer after chunk verification.
func (fileSyncApplication *App) completeIncomingTransfer(incomingTransferMetadata network.FileMetadata, transferChunkRoot string, incomingTransferStats network.ReceivedTransferStats) error {
	// Apply the verified staged chunks through receiver conflict handling.
	applyIncomingError := fileSyncApplication.applyIncomingTransfer(incomingTransferMetadata, transferChunkRoot, incomingTransferStats)
	if applyIncomingError != nil {
		fileSyncApplication.emitSystemLog("error", "Receiver", fmt.Sprintf("Incoming %s could not be applied: %v", incomingTransferMetadata.FileName, applyIncomingError))
	}

	return applyIncomingError
}

// Rabindra Neupane
// DiscoverDevices scans the local subnet for FileSync devices.
func (fileSyncApplication *App) DiscoverDevices() []network.Device {
	// Scan the local subnet through the network package.
	discoverDevicesDevices := network.DiscoverDevices()
	fileSyncApplication.emitSystemLog("info", "Discovery", fmt.Sprintf("LAN discovery found %d FileSync device(s)", len(discoverDevicesDevices)))
	return discoverDevicesDevices
}

// Rabindra Neupane
// SendFile runs the whole-file benchmark transfer for the selected file.
func (fileSyncApplication *App) SendFile(targetPeerAddress string, workspaceFileName string) (*SyncResult, error) {
	// Start the whole-file benchmark workflow.
	return fileSyncApplication.executePreparedTransfer(targetPeerAddress, workspaceFileName, true)
}

// Rabindra Neupane
// SetAutoSync turns automatic background sync on or off for a chosen peer.
func (fileSyncApplication *App) SetAutoSync(transferEnabledFlag bool, transferTargetAddress string) {
	// Save the flag and destination together so the watcher reads a matching pair.
	fileSyncApplication.autoSyncMutex.Lock()
	fileSyncApplication.autoSyncEnabled = transferEnabledFlag
	fileSyncApplication.autoSyncTarget = strings.TrimSpace(transferTargetAddress)
	fileSyncApplication.autoSyncMutex.Unlock()

	// Report whether future file changes will trigger a send.
	if transferEnabledFlag {
		fileSyncApplication.emitSystemLog("info", "Auto-Sync", "Automatic sync enabled")
	} else {
		fileSyncApplication.emitSystemLog("info", "Auto-Sync", "Automatic sync disabled")
	}
}

// Rabindra Neupane
// GetAutoSync reports whether automatic sync on file changes is enabled.
func (fileSyncApplication *App) GetAutoSync() bool {
	// Take a read lock because the settings page may be updating the flag.
	fileSyncApplication.autoSyncMutex.RLock()
	defer fileSyncApplication.autoSyncMutex.RUnlock()
	return fileSyncApplication.autoSyncEnabled
}

// Rabindra Neupane
// syncWatchedFile sends a modified file to the chosen peer or all online peers.
func (fileSyncApplication *App) syncWatchedFile(workspaceFileName string) {
	// Read the current settings before looking up or contacting peers.
	fileSyncApplication.autoSyncMutex.RLock()
	syncEnabledEnabled := fileSyncApplication.autoSyncEnabled
	selectedTransferTarget := fileSyncApplication.autoSyncTarget
	fileSyncApplication.autoSyncMutex.RUnlock()

	// Skip auto-sync when it is off or the device cannot use the registry yet.
	if !syncEnabledEnabled || fileSyncApplication.localDeviceRegistry == nil || !fileSyncApplication.localDeviceRegistry.Status().Registered {
		return
	}

	// Build the list of peer addresses to notify.
	var watchedFileTargets []string
	if selectedTransferTarget == "" || selectedTransferTarget == "all" {
		// Ask the coordinator which peers are currently available.
		watchedFileDevices, deviceListError := fileSyncApplication.localDeviceRegistry.Devices()
		if deviceListError != nil {
			return
		}

		localDeviceID := fileSyncApplication.localDeviceRegistry.Status().DeviceID

		// Skip offline peers and this device to avoid sending a file to itself.
		for _, registeredPeerDevice := range watchedFileDevices {
			if registeredPeerDevice.DeviceOnline && registeredPeerDevice.DeviceID != localDeviceID {
				watchedFileTargets = append(watchedFileTargets, net.JoinHostPort(registeredPeerDevice.DeviceIP, strconv.Itoa(registeredPeerDevice.DevicePort)))
			}
		}
	} else {
		watchedFileTargets = []string{selectedTransferTarget}
	}

	// Send the changed file to each target and update the activity log.
	for _, transferPeerAddress := range watchedFileTargets {
		outgoingSyncResult, syncFileError := fileSyncApplication.SyncFile(transferPeerAddress, workspaceFileName)

		// Send the result to Live Activity only when the desktop runtime is present.
		if fileSyncApplication.wailsRuntimeContext != nil && fileSyncApplication.wailsRuntimeContext.Value("events") != nil {
			if syncFileError != nil {
				runtime.EventsEmit(fileSyncApplication.wailsRuntimeContext, "auto-sync-result", fmt.Sprintf("Auto-sync %s to %s failed: %v", workspaceFileName, transferPeerAddress, syncFileError))
			} else if outgoingSyncResult.ConflictFile != "" {
				runtime.EventsEmit(fileSyncApplication.wailsRuntimeContext, "auto-sync-result", fmt.Sprintf("Auto-sync %s to %s: conflict (%s)", workspaceFileName, transferPeerAddress, outgoingSyncResult.ConflictFile))
			} else if outgoingSyncResult.KeepLocal {
				runtime.EventsEmit(fileSyncApplication.wailsRuntimeContext, "auto-sync-result", fmt.Sprintf("Auto-sync %s to %s: peer has newer version", workspaceFileName, transferPeerAddress))
			} else {
				runtime.EventsEmit(fileSyncApplication.wailsRuntimeContext, "auto-sync-result", fmt.Sprintf("Auto-sync %s to %s: %d/%d chunks (%d bytes)", workspaceFileName, transferPeerAddress, outgoingSyncResult.ChunksSent, outgoingSyncResult.TotalChunks, outgoingSyncResult.ChunkBytesSent))
			}
		}
	}
}

// Rabindra Neupane
// preparePeerMetadata snapshots one local file when another device asks to pull it.
func (fileSyncApplication *App) preparePeerMetadata(workspaceFileName string) (network.FileMetadata, error) {
	// Reject paths outside the workspace before reading a peer's requested file.
	cleanRelPath, validateWorkspaceError := validateWorkspacePath(workspaceFileName)
	if validateWorkspaceError != nil {
		return network.FileMetadata{}, fmt.Errorf("invalid file name")
	}

	// Snapshot the file while watcher and receiver work are paused by the lock.
	fileSyncApplication.fileProcessingMutex.Lock()
	defer fileSyncApplication.fileProcessingMutex.Unlock()
	_, syncFileMetadata, prepareSyncError := fileSyncApplication.buildFileSnapshot(cleanRelPath)
	return syncFileMetadata, prepareSyncError
}

// Rabindra Neupane
// PullFile fetches a file's missing chunks from a peer and applies the verified version locally.
func (fileSyncApplication *App) PullFile(targetPeerAddress string, workspaceFileName string) (*SyncResult, error) {
	// Reuse the outgoing transfer lock so push and pull operations cannot overlap.
	if !fileSyncApplication.outgoingTransferMutex.TryLock() {
		return nil, fmt.Errorf("another file transfer is already running")
	}

	defer fileSyncApplication.outgoingTransferMutex.Unlock()

	transferCleanRel, validateWorkspaceError := validateWorkspacePath(workspaceFileName)
	if validateWorkspaceError != nil {
		return nil, fmt.Errorf("select a valid file name")
	}

	workspaceFileName = transferCleanRel

	transferReqCtx := fileSyncApplication.wailsRuntimeContext
	if transferReqCtx == nil {
		transferReqCtx = context.Background()
	}

	outgoingHTTPClient := fileSyncApplication.localDeviceRegistry.TransferHTTPClient()
	transferChunkHTTP := fileSyncApplication.localDeviceRegistry.ChunkRetrievalHTTPClient()

	// Fetch the peer's current metadata before deciding which chunks must be downloaded.
	fileMetadataMeta, validateWorkspaceError := network.FetchFileMetadata(transferReqCtx, targetPeerAddress, workspaceFileName, outgoingHTTPClient)
	if validateWorkspaceError != nil {
		return nil, fmt.Errorf("fetch peer metadata: %w", validateWorkspaceError)
	}

	transferTransfersDir := filepath.Join(fileSyncApplication.chunkStoragePath, ".transfers")
	if mkdirAllError := os.MkdirAll(transferTransfersDir, 0755); mkdirAllError != nil {
		return nil, mkdirAllError
	}

	transferSafePrefix := strings.NewReplacer("/", "_", "\\", "_", "*", "_").Replace(workspaceFileName)
	transferStageRoot, validateWorkspaceError := os.MkdirTemp(transferTransfersDir, transferSafePrefix+"-pull-")
	if validateWorkspaceError != nil {
		return nil, validateWorkspaceError
	}

	defer os.RemoveAll(transferStageRoot)

	stageChunkDir := filepath.Join(transferStageRoot, filepath.FromSlash(workspaceFileName))
	if currentOperationError := os.MkdirAll(stageChunkDir, 0755); currentOperationError != nil {
		return nil, currentOperationError
	}

	// Reuse locally cached chunks when their SHA-256 hash matches the requested revision.
	syncResultOutcome := &SyncResult{TotalChunks: len(fileMetadataMeta.ChunkHashes)}
	for currentChunkIndex, transferWantHash := range fileMetadataMeta.ChunkHashes {
		transferBlkName := fmt.Sprintf("chunk_%d.chunk", currentChunkIndex)
		transferLocalBlk := filepath.Join(fileSyncApplication.chunkStoragePath, workspaceFileName, transferBlkName)
		transferStagedBlk := filepath.Join(stageChunkDir, transferBlkName)

		if rawInputBytes, readFileError := os.ReadFile(transferLocalBlk); readFileError == nil {
			computedChunkDigest := sha256.Sum256(rawInputBytes)
			if hex.EncodeToString(computedChunkDigest[:]) == transferWantHash && os.WriteFile(transferStagedBlk, rawInputBytes, 0644) == nil {
				continue
			}
		}

		// Fetch a missing chunk from the selected peer, then fall back to another registered holder.
		fromAddressFetched, fetchChunkError := network.FetchChunkFromAddress(transferReqCtx, targetPeerAddress, transferWantHash, transferChunkHTTP)
		if fetchChunkError != nil && fileSyncApplication.localDeviceRegistry != nil && fileSyncApplication.localDeviceRegistry.Status().Registered {
			if transferAltData, _, retrieveChunkError := fileSyncApplication.localDeviceRegistry.RetrieveChunk(transferReqCtx, transferWantHash); retrieveChunkError == nil {
				fromAddressFetched = transferAltData
				fetchChunkError = nil
			}
		}

		if fetchChunkError != nil {
			return nil, fmt.Errorf("pull chunk %d: %w", currentChunkIndex, fetchChunkError)
		}

		if writeFileError := os.WriteFile(transferStagedBlk, fromAddressFetched, 0644); writeFileError != nil {
			return nil, writeFileError
		}

		syncResultOutcome.ChunksSent++
		syncResultOutcome.ChunkBytesSent += int64(len(fromAddressFetched))
	}

	// Pass the downloaded chunk count to the receiver activity log.
	transferStatsStats := network.ReceivedTransferStats{ChunksReceived: syncResultOutcome.ChunksSent, BytesReceived: syncResultOutcome.ChunkBytesSent}
	if applyIncomingError := fileSyncApplication.applyIncomingTransfer(fileMetadataMeta, transferStageRoot, transferStatsStats); applyIncomingError != nil {
		var transferConflictErr *network.SyncConflictError
		var transferKeepErr *network.KeepLocalError
		switch {
		case errors.As(applyIncomingError, &transferConflictErr):
			syncResultOutcome.ConflictFile = transferConflictErr.ConflictFile
			return syncResultOutcome, nil
		case errors.As(applyIncomingError, &transferKeepErr):
			syncResultOutcome.KeepLocal = true
			return syncResultOutcome, nil
		default:
			return nil, fmt.Errorf("apply pulled file: %w", applyIncomingError)
		}
	}

	// Cache the accepted verified chunks only after the pulled revision was applied successfully.
	fileSyncApplication.cachePulledChunks(workspaceFileName, stageChunkDir, fileMetadataMeta.ChunkHashes)
	syncResultOutcome.BaseUpdated = true
	fileSyncApplication.emitSystemLog("info", "Peer Pull", fmt.Sprintf("Fetched and verified %s: downloaded %d of %d chunks (%d bytes)", workspaceFileName, syncResultOutcome.ChunksSent, syncResultOutcome.TotalChunks, syncResultOutcome.ChunkBytesSent))
	return syncResultOutcome, nil
}

// cachePulledChunks copies an accepted pulled revision into the reusable local chunk cache
// and updates the in-memory chunk index before reporting the new inventory.
func (fileSyncApplication *App) cachePulledChunks(workspaceFileName, stageChunkDir string, orderedChunkDigests []string) {
	transferCacheDir := filepath.Join(fileSyncApplication.chunkStoragePath, workspaceFileName)
	if os.MkdirAll(transferCacheDir, 0755) != nil {
		return
	}

	// Copy each accepted staged chunk into its normal per-file cache location.
	for currentChunkIndex, transferWantHash := range orderedChunkDigests {
		transferBlkName := fmt.Sprintf("chunk_%d.chunk", currentChunkIndex)
		rawInputBytes, readFileError := os.ReadFile(filepath.Join(stageChunkDir, transferBlkName))
		if readFileError != nil {
			continue
		}

		destinationFilePath := filepath.Join(transferCacheDir, transferBlkName)
		if os.WriteFile(destinationFilePath, rawInputBytes, 0644) == nil && fileSyncApplication.cachedChunkIndex != nil {
			fileSyncApplication.cachedChunkIndex.Add(transferWantHash, destinationFilePath)
		}
	}

	fileSyncApplication.scheduleInventoryUpdate()
}

// Rabindra Neupane
// GetFileSyncStatuses computes the sync status badge for every tracked file in SQLite.
func (fileSyncApplication *App) GetFileSyncStatuses() map[string]string {
	// Build a lightweight status map used by the frontend file list.
	transferStateMap := make(map[string]string)
	if fileSyncApplication.localMetadataDatabase == nil {
		return transferStateMap
	}

	// Open conflicts take precedence over ordinary local/synced/modified states.
	syncStatusesConflicted := make(map[string]bool)
	if transferCRows, databaseQueryError := fileSyncApplication.localMetadataDatabase.Query("SELECT DISTINCT file_id FROM conflicts WHERE status = 'open'"); databaseQueryError == nil {
		for transferCRows.Next() {
			var currentRecordID string
			if transferCRows.Scan(&currentRecordID) == nil {
				syncStatusesConflicted[currentRecordID] = true
			}
		}
		_ = transferCRows.Err()
		_ = transferCRows.Close()
	}

	queryResultRows, operationQueryError := fileSyncApplication.localMetadataDatabase.Query(`SELECT f.id, COALESCE(f.last_synced_hash, ''), COALESCE(v.content_hash, '')
		FROM files f
		LEFT JOIN file_versions v ON v.file_id = f.id AND v.version_number = f.current_version`)
	if operationQueryError != nil {
		return transferStateMap
	}

	defer queryResultRows.Close()

	// Compare each file's current content hash with its last agreed synchronization base.
	for queryResultRows.Next() {
		var transferFileID, transferBaseDigest, transferContentDigest string
		if queryResultRows.Scan(&transferFileID, &transferBaseDigest, &transferContentDigest) != nil {
			continue
		}

		switch {
		case syncStatusesConflicted[transferFileID]:
			transferStateMap[transferFileID] = "Conflict"
		case transferBaseDigest == "":
			transferStateMap[transferFileID] = "Local only"
		case transferBaseDigest == transferContentDigest && transferContentDigest != "":
			transferStateMap[transferFileID] = "Synced"
		default:
			transferStateMap[transferFileID] = "Modified"
		}
	}

	if queryResultRows.Err() != nil {
		return transferStateMap
	}

	return transferStateMap
}
