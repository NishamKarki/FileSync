// App coordinates the desktop lifecycle and the work behind each Wails action. Outgoing sync
// prepares a local revision, chooses a transfer mode, and reports progress. Incoming sync and peer
// pulls share the logic that decides whether to apply a remote revision.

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

// App contains the workspace, database, transfer controls, network registry, and background
// services that FileSync keeps open for the lifetime of the desktop app.
type App struct {
	desktopRuntimeContext    context.Context
	syncFolderPath           string            // Workspace folder watched for changes.
	workspaceFileWatcher     *fsnotify.Watcher // Reports file changes to the backend.
	chunkStoragePath         string            // Local cache for file chunks.
	reconstructedFilesPath   string
	syncMetadataDatabase     *sql.DB
	configuredChunkSize      int                    // Active fixed chunk size in bytes (defaults to 4 KiB)
	autoSyncEnabled          bool                   // When true, file watcher pushes changes automatically
	autoSyncTarget           string                 // Peer address or "all" for automatic sync
	autoSyncMutex            sync.RWMutex           // Protects autoSyncEnabled and autoSyncTarget
	processingTimersByPath   map[string]*time.Timer // Pause for edits to settle before processing a file.
	processingTimerMutex     sync.Mutex             // Protects timers shared by watcher callbacks.
	outgoingTransferMutex    sync.Mutex             // Prevent overlapping outgoing transfers from this app.
	transferControlMutex     sync.Mutex             // Protects the active outgoing transfer cancellation function.
	activeTransferCancel     context.CancelFunc     // Cancels the current outgoing transfer when requested by the workspace.
	isOutgoingTransferPaused atomic.Bool            // Pauses chunk workers between requests without discarding completed chunks.
	fileProcessingMutex      sync.Mutex             // Serialize watcher processing with remote apply.
	remoteFileHashes         map[string]string      // Verified remote contents, guarded by fileProcessingMutex.
	peerDeviceRegistry       *network.DeviceRegistry
	cachedChunkFileIndex     *network.ChunkFileIndex
	cancelNetworkServices    context.CancelFunc
	startupCompletionSignal  chan struct{} // Releases registration calls once startup finishes.
	registrationInitError    error         // Records why the local registry could not start.
}

// Rabindra Neupane
// SyncResult provides chunk content bytes, excluding metadata and HTTP overhead.
type SyncResult struct {
	KeptLocalRevision bool   `json:"keepLocal,omitempty"`
	SyncBaseUpdated   bool   `json:"baseUpdated"`
	TotalFileChunks   int    `json:"totalChunks"`
	SentChunkCount    int    `json:"chunksSent"`
	ChunkBytesSent    int64  `json:"chunkBytesSent"`
	SavedConflictFile string `json:"conflictFile,omitempty"`
}

// Rabindra Neupane
// TransferProgress provides the current preparation or upload step to the workspace.
type TransferProgress struct {
	TransferringFileName   string `json:"fileName"`
	DestinationPeerAddress string `json:"address"`
	CurrentTransferPhase   string `json:"phase"`
	SentChunkCount         int    `json:"chunksSent"`
	TotalChunkCount        int    `json:"totalChunks"`
	SentPayloadBytes       int64  `json:"bytesSent"`
	TotalPayloadBytes      int64  `json:"totalBytes"`
	CurrentPreparationStep string `json:"preparationStep,omitempty"`
	PreparedPayloadBytes   int64  `json:"bytesPrepared,omitempty"`
}

// Rabindra Neupane
// Chunking implementation: Nisham Karki
// Version metadata implementation: Santosh Tripathee
// Incremental network integration: Rabindra Neupane
// SyncFileWithPeer transmits only the chunks requested by the selected receiver.
func (fileSyncApp *App) SyncFileWithPeer(targetPeerAddress, workspaceFileName string) (*SyncResult, error) {
	// Begin the normal incremental transfer workflow.
	return fileSyncApp.sendPreparedFile(targetPeerAddress, workspaceFileName, false)
}

// validateSyncedRelativePath checks and normalizes a relative path inside Synced Files.
func validateSyncedRelativePath(unvalidatedWorkspacePath string) (string, error) {
	// Accept Windows separators and pass one path format to the shared validator.
	normalizedSettingValue := strings.ReplaceAll(strings.TrimSpace(unvalidatedWorkspacePath), "\\", "/")
	return network.ValidateRelativeFilePath(normalizedSettingValue)
}

// Rabindra Neupane
// sendPreparedFile prepares one stable snapshot and runs incremental or benchmark transfer.
// Both modes use Santosh's conflict metadata and verified acknowledgements.
func (fileSyncApp *App) sendPreparedFile(targetPeerAddress, workspaceFileName string, useWholeFileTransfer bool) (fileSyncResult *SyncResult, syncOperationError error) {
	// Log one start and one outcome entry instead of logging thousands of individual chunks.
	outgoingTransferMode := "incremental"
	if useWholeFileTransfer {
		outgoingTransferMode = "whole-file benchmark"
	}

	// Log the selected mode and peer before starting the transfer so the System Log can correlate
	// later progress and failures.
	fileSyncApp.emitSystemLog("info", "Transfer", fmt.Sprintf("Started %s sync of %s to %s", outgoingTransferMode, workspaceFileName, targetPeerAddress))
	defer func() {
		// Tell Live Activity how the send ended, including cancellations and conflicts.
		if errors.Is(syncOperationError, context.Canceled) {
			fileSyncApp.emitSystemLog("info", "Transfer", fmt.Sprintf("Cancelled %s for %s", outgoingTransferMode, workspaceFileName))
			return
		}

		if syncOperationError != nil {
			fileSyncApp.emitSystemLog("error", "Transfer", fmt.Sprintf("%s sync of %s failed: %v", outgoingTransferMode, workspaceFileName, syncOperationError))
			return
		}

		if fileSyncResult == nil {
			return
		}

		if fileSyncResult.SavedConflictFile != "" {
			fileSyncApp.emitSystemLog("warn", "Conflict", fmt.Sprintf("Sync of %s preserved both versions as %s", workspaceFileName, fileSyncResult.SavedConflictFile))
			return
		}

		if fileSyncResult.KeptLocalRevision {
			fileSyncApp.emitSystemLog("warn", "Transfer", fmt.Sprintf("Peer kept its newer version of %s", workspaceFileName))
			return
		}

		fileSyncApp.emitSystemLog("info", "Transfer", fmt.Sprintf("Verified %s: sent %d of %d chunks (%d bytes), base updated: %t", workspaceFileName, fileSyncResult.SentChunkCount, fileSyncResult.TotalFileChunks, fileSyncResult.ChunkBytesSent, fileSyncResult.SyncBaseUpdated))
	}()

	// Lock transfer work so two outgoing syncs cannot mix progress and state.
	if !fileSyncApp.outgoingTransferMutex.TryLock() {
		return nil, fmt.Errorf("another file transfer is already running")
	}

	defer fileSyncApp.outgoingTransferMutex.Unlock()

	// Check the workspace path before opening the file.
	cleanRelPath, pathValidationError := validateSyncedRelativePath(workspaceFileName)
	if pathValidationError != nil {
		return nil, fmt.Errorf("select a valid file name")
	}

	workspaceFileName = cleanRelPath

	// Santosh Tripathee: start measuring the complete synchronization workflow.
	cpuTimeAtStart := processCPUTime()
	filePreparationStart := time.Now()
	parentOperationContext := fileSyncApp.desktopRuntimeContext
	if parentOperationContext == nil {
		parentOperationContext = context.Background()
	}

	// Install cancellation before waiting for the workspace or reading the file.
	peerRequestContext, cancelTransferContext := context.WithCancel(parentOperationContext)
	fileSyncApp.transferControlMutex.Lock()
	fileSyncApp.activeTransferCancel = cancelTransferContext
	fileSyncApp.transferControlMutex.Unlock()
	fileSyncApp.isOutgoingTransferPaused.Store(false)
	defer func() {
		// Release the current control handle after this transfer has completely stopped.
		cancelTransferContext()
		fileSyncApp.transferControlMutex.Lock()
		fileSyncApp.activeTransferCancel = nil
		fileSyncApp.transferControlMutex.Unlock()
	}()

	var lastPreparationUpdate time.Time
	lastPreparationStep := ""
	reportPreparationProgress := func(currentPreparationStep string, preparedContentBytes, totalContentBytes int64) {
		// Cap frequent events but show each new stage and its final byte count.
		currentReferenceTime := time.Now()
		if currentPreparationStep == lastPreparationStep && preparedContentBytes != totalContentBytes && currentReferenceTime.Sub(lastPreparationUpdate) < 150*time.Millisecond {
			return
		}

		lastPreparationUpdate, lastPreparationStep = currentReferenceTime, currentPreparationStep
		fileSyncApp.emitTransferProgress(TransferProgress{TransferringFileName: workspaceFileName, DestinationPeerAddress: targetPeerAddress, CurrentTransferPhase: "Preparing",
			CurrentPreparationStep: currentPreparationStep, PreparedPayloadBytes: preparedContentBytes, TotalPayloadBytes: totalContentBytes})
	}

	reportPreparationProgress("Waiting for workspace", 0, 0)

	// Let Cancel interrupt the wait if the watcher is already processing a file.
	if currentOperationError := fileSyncApp.lockTransferPreparation(peerRequestContext); currentOperationError != nil {
		return nil, currentOperationError
	}

	// Release the processing lock before network I/O to allow reverse transfers.
	orderedFileChunks, transferFileMetadata, filePreparationError := fileSyncApp.prepareFileForSyncContext(peerRequestContext, workspaceFileName, reportPreparationProgress)
	fileSyncApp.fileProcessingMutex.Unlock()
	if filePreparationError != nil {
		return nil, errors.Join(peerRequestContext.Err(), filePreparationError)
	}

	// Inspect for cancellation again before opening a connection to the peer.
	if contextCancellationError := peerRequestContext.Err(); contextCancellationError != nil {
		return nil, contextCancellationError
	}

	if transferFileMetadata.RequestingDeviceID == "" {
		return nil, fmt.Errorf("register this device with a coordinator before sending files")
	}

	// Santosh Tripathee: record metrics after every completed or failed network transfer.
	filePreparationTime := time.Since(filePreparationStart)
	networkTransferStart := time.Now()
	defer func() {
		fileSyncApp.recordSyncPerformance(workspaceFileName, useWholeFileTransfer, transferFileMetadata.FileContentSize, transferFileMetadata.FixedChunkSize, len(orderedFileChunks),
			metadataSizeBytes(transferFileMetadata), filePreparationTime, networkTransferStart, cpuTimeAtStart, fileSyncResult, syncOperationError)
	}()

	outgoingTransferResult := &SyncResult{TotalFileChunks: len(orderedFileChunks)}

	// Use the registry's authenticated client for all requests in the send.
	peerTransferClient := fileSyncApp.peerDeviceRegistry.TransferHTTPClient()
	if useWholeFileTransfer {
		// Assemble the benchmark payload only after the cancellable context is ready.
		wholeFilePayload := make([]byte, 0, transferFileMetadata.FileContentSize)
		for _, currentTransferChunk := range orderedFileChunks {
			if contextCancellationError := peerRequestContext.Err(); contextCancellationError != nil {
				return nil, contextCancellationError
			}
			wholeFilePayload = append(wholeFilePayload, currentTransferChunk.FileChunkBytes...)
		}

		fileSyncApp.emitTransferProgress(TransferProgress{TransferringFileName: workspaceFileName, DestinationPeerAddress: targetPeerAddress, CurrentTransferPhase: "Sending whole file", TotalChunkCount: len(orderedFileChunks), TotalPayloadBytes: transferFileMetadata.FileContentSize})

		// Transmit the entire snapshot as the benchmark comparison.
		fileSendingError := network.SendWholeFileToPeer(peerRequestContext, targetPeerAddress, transferFileMetadata, wholeFilePayload, peerTransferClient)
		outgoingTransferResult.SentChunkCount, outgoingTransferResult.ChunkBytesSent = len(orderedFileChunks), int64(len(wholeFilePayload))
		fileSyncApp.emitTransferProgress(TransferProgress{TransferringFileName: workspaceFileName, DestinationPeerAddress: targetPeerAddress, CurrentTransferPhase: "Verifying", SentChunkCount: outgoingTransferResult.SentChunkCount, TotalChunkCount: len(orderedFileChunks), SentPayloadBytes: outgoingTransferResult.ChunkBytesSent, TotalPayloadBytes: transferFileMetadata.FileContentSize})
		return fileSyncApp.finishOutgoingSync(workspaceFileName, transferFileMetadata, outgoingTransferResult, fileSendingError)
	}

	// Ask the receiver which content blocks are missing before uploads begin.
	outgoingTransferPlan, transferStartError := network.StartChunkTransfer(peerRequestContext, targetPeerAddress, transferFileMetadata, peerTransferClient)
	if transferStartError != nil {
		return nil, fmt.Errorf("start incremental sync: %w", transferStartError)
	}

	fileSyncApp.emitTransferProgress(TransferProgress{TransferringFileName: workspaceFileName, DestinationPeerAddress: targetPeerAddress, CurrentTransferPhase: "Sending chunks", TotalChunkCount: len(orderedFileChunks), TotalPayloadBytes: transferFileMetadata.FileContentSize})
	if chunkSendingError := sendNeededChunks(peerRequestContext, peerTransferClient, targetPeerAddress, outgoingTransferPlan.StagedTransferID, outgoingTransferPlan.MissingChunkIndexes, orderedFileChunks, outgoingTransferResult, fileSyncApp.waitForTransferResume, func(sentChunkCount int, sentPayloadBytes int64) {
		// Publish bounded real progress from completed chunk uploads.
		fileSyncApp.emitTransferProgress(TransferProgress{TransferringFileName: workspaceFileName, DestinationPeerAddress: targetPeerAddress, CurrentTransferPhase: "Sending chunks", SentChunkCount: sentChunkCount, TotalChunkCount: len(orderedFileChunks), SentPayloadBytes: sentPayloadBytes, TotalPayloadBytes: transferFileMetadata.FileContentSize})
	}); chunkSendingError != nil {
		return nil, chunkSendingError
	}

	// Even an unchanged or empty file needs explicit receiver verification.
	fileSyncApp.emitTransferProgress(TransferProgress{TransferringFileName: workspaceFileName, DestinationPeerAddress: targetPeerAddress, CurrentTransferPhase: "Verifying", SentChunkCount: outgoingTransferResult.SentChunkCount, TotalChunkCount: len(orderedFileChunks), SentPayloadBytes: outgoingTransferResult.ChunkBytesSent, TotalPayloadBytes: transferFileMetadata.FileContentSize})
	transferCompletionError := network.CompleteChunkTransfer(peerRequestContext, targetPeerAddress, outgoingTransferPlan.StagedTransferID, transferFileMetadata.WholeFileDigest, peerTransferClient)
	return fileSyncApp.finishOutgoingSync(workspaceFileName, transferFileMetadata, outgoingTransferResult, transferCompletionError)
}

// Rabindra Neupane
// sendNeededChunks uploads missing chunks using a small worker pool so large files reuse connections cleanly.
func sendNeededChunks(peerRequestContext context.Context, peerTransferClient *http.Client, targetPeerAddress, activeTransferID string, neededChunkIndexes []int, orderedFileChunks []Chunk, chunkSyncResult *SyncResult, waitForResume func(context.Context) error, reportTransferProgress func(int, int64)) error {
	// Skip uploading when the receiver already has each chunk.
	if len(neededChunkIndexes) == 0 {
		return nil
	}

	// Cap parallel workers so large files reuse open connections cleanly.
	uploadWorkerCount := 6
	if len(neededChunkIndexes) < uploadWorkerCount {
		uploadWorkerCount = len(neededChunkIndexes)
	}

	// Stop remaining workers right away if one chunk upload fails.
	chunkUploadContext, cancelUploadContext := context.WithCancel(peerRequestContext)
	defer cancelUploadContext()

	// Put every needed chunk index into the work channel.
	pendingChunkJobs := make(chan int, len(neededChunkIndexes))
	for _, requestedChunkIndex := range neededChunkIndexes {
		pendingChunkJobs <- requestedChunkIndex
	}

	close(pendingChunkJobs)

	var sentChunkCount atomic.Int64
	var sentChunkBytes atomic.Int64
	var firstUploadError error
	var transferErrorMutex sync.Mutex
	var uploadWaitGroup sync.WaitGroup

	// Begin upload workers that share the pooled HTTP client.
	for uploadWorkerIndex := 0; uploadWorkerIndex < uploadWorkerCount; uploadWorkerIndex++ {
		uploadWaitGroup.Add(1)
		go func() {
			defer uploadWaitGroup.Done()

			// Take one chunk at a time per worker so cancellation can stop the remaining jobs.
			for requestedChunkIndex := range pendingChunkJobs {
				// Pause safely between chunk requests while retaining prior completed uploads.
				if resumeWaitError := waitForResume(chunkUploadContext); resumeWaitError != nil {
					transferErrorMutex.Lock()
					if firstUploadError == nil {
						firstUploadError = resumeWaitError
						cancelUploadContext()
					}
					transferErrorMutex.Unlock()
					return
				}

				if chunkUploadContext.Err() != nil {
					return
				}

				// Read the requested block from the snapshot and keep the first upload error.
				currentTransferChunk := orderedFileChunks[requestedChunkIndex]
				if chunkSendError := network.SendTransferChunk(chunkUploadContext, targetPeerAddress, activeTransferID, requestedChunkIndex, currentTransferChunk.FileChunkBytes, peerTransferClient); chunkSendError != nil {
					transferErrorMutex.Lock()
					if firstUploadError == nil {
						firstUploadError = fmt.Errorf("send chunk %d: %w", requestedChunkIndex, chunkSendError)
						cancelUploadContext()
					}
					transferErrorMutex.Unlock()
					return
				}

				// Tally bytes only after the receiver accepts the block.
				completedChunkCount := int(sentChunkCount.Add(1))
				completedPayloadBytes := sentChunkBytes.Add(int64(len(currentTransferChunk.FileChunkBytes)))

				// Cap UI events while always reporting the final completed chunk.
				if reportTransferProgress != nil && (completedChunkCount == len(neededChunkIndexes) || completedChunkCount%8 == 0) {
					reportTransferProgress(completedChunkCount, completedPayloadBytes)
				}
			}
		}()
	}

	// Pause for all workers before returning the final totals and error.
	uploadWaitGroup.Wait()
	chunkSyncResult.SentChunkCount = int(sentChunkCount.Load())
	chunkSyncResult.ChunkBytesSent = sentChunkBytes.Load()
	return firstUploadError
}

// Rabindra Neupane
// SetTransferPaused pauses or resumes chunk uploads for the active outgoing transfer.
func (fileSyncApp *App) SetTransferPaused(shouldPauseTransfer bool) {
	// Record the requested state atomically so every worker sees it before its next chunk.
	fileSyncApp.isOutgoingTransferPaused.Store(shouldPauseTransfer)
}

// Rabindra Neupane
// CancelActiveTransfer stops the current outgoing transfer and keeps completed chunks reusable.
func (fileSyncApp *App) CancelActiveTransfer() bool {
	// Read the current cancellation function under the control mutex.
	fileSyncApp.transferControlMutex.Lock()
	cancelTransferContext := fileSyncApp.activeTransferCancel
	fileSyncApp.transferControlMutex.Unlock()

	// Report whether there was an active transfer to stop.
	if cancelTransferContext == nil {
		return false
	}

	// Cancel all request and chunk-worker contexts for this transfer.
	cancelTransferContext()
	return true
}

// Rabindra Neupane
// waitForTransferResume yields until the user resumes or cancels the active transfer.
func (fileSyncApp *App) waitForTransferResume(operationRequestContext context.Context) error {
	for fileSyncApp.isOutgoingTransferPaused.Load() {
		select {
		// Exit this wait when the context is canceled or reaches its deadline.
		case <-operationRequestContext.Done():
			return operationRequestContext.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
	return operationRequestContext.Err()
}

// Rabindra Neupane
// emitTransferProgress publishes transfer progress events when a Wails runtime context is present.
func (fileSyncApp *App) emitTransferProgress(transferProgressUpdate TransferProgress) {
	if fileSyncApp.desktopRuntimeContext == nil || fileSyncApp.desktopRuntimeContext.Value("events") == nil {
		return
	}

	runtime.EventsEmit(fileSyncApp.desktopRuntimeContext, "transfer-progress", transferProgressUpdate)
}

// Rabindra Neupane
// finishOutgoingSync translates receiver outcomes into SyncResult and advances the last agreed
// revision only when the local workspace still matches the verified snapshot.
func (fileSyncApp *App) finishOutgoingSync(workspaceFileName string, proposedFileMetadata network.FileMetadata, outgoingSyncResult *SyncResult, networkTransferError error) (*SyncResult, error) {
	// Translate receiver conflict and keep-local outcomes into normal SyncResult states.
	if networkTransferError != nil {
		var reportedSyncConflict *network.SyncConflictError
		var keepLocalTransferError *network.KeepLocalError
		switch {
		case errors.As(networkTransferError, &reportedSyncConflict):
			outgoingSyncResult.SavedConflictFile = reportedSyncConflict.SavedConflictFile
			return outgoingSyncResult, nil
		case errors.As(networkTransferError, &keepLocalTransferError):
			outgoingSyncResult.KeptLocalRevision = true
			return outgoingSyncResult, nil
		default:
			return nil, fmt.Errorf("complete verified sync: %w", networkTransferError)
		}
	}

	// Recheck the local workspace before advancing the shared synchronization base.
	fileSyncApp.fileProcessingMutex.Lock()
	defer fileSyncApp.fileProcessingMutex.Unlock()

	onDiskChunkDigest, currentOperationError := HashFileOnDisk(filepath.Join(fileSyncApp.syncFolderPath, workspaceFileName))
	if currentOperationError != nil {
		return nil, currentOperationError
	}

	var currentVersionNumber int
	if currentOperationError := fileSyncApp.syncMetadataDatabase.QueryRow("SELECT current_version FROM files WHERE id=?", workspaceFileName).Scan(&currentVersionNumber); currentOperationError != nil {
		return nil, currentOperationError
	}

	// Advance the last agreed revision only if the local file still matches the exact snapshot the
	// peer verified.
	if onDiskChunkDigest == proposedFileMetadata.WholeFileDigest && currentVersionNumber == proposedFileMetadata.FileRevisionNumber {
		if currentOperationError := SetBaseHash(fileSyncApp.syncMetadataDatabase, workspaceFileName, proposedFileMetadata.WholeFileDigest); currentOperationError != nil {
			return nil, fmt.Errorf("receiver verified file but saving sender base failed: %w", currentOperationError)
		}
		outgoingSyncResult.SyncBaseUpdated = true
	}

	if _, statementExecutionError := fileSyncApp.syncMetadataDatabase.Exec("UPDATE files SET last_sync_chunk_size = ? WHERE id = ?", proposedFileMetadata.FixedChunkSize, workspaceFileName); statementExecutionError != nil {
		return nil, fmt.Errorf("saving last sync chunk size failed: %w", statementExecutionError)
	}

	fmt.Printf("Verified sync of %s: %d/%d chunks, %d chunk data bytes (excluding metadata/HTTP)\n", workspaceFileName, outgoingSyncResult.SentChunkCount, outgoingSyncResult.TotalFileChunks, outgoingSyncResult.ChunkBytesSent)
	return outgoingSyncResult, nil
}

// Rabindra Neupane
// Caller holds fileProcessingMutex. Chunking/storage: Nisham Karki.
// Version recording: Santosh Tripathee. Preparation coordination: Rabindra Neupane.
// prepareFileForSync stores and returns one stable outgoing file snapshot.
func (fileSyncApp *App) prepareFileForSync(workspaceFileName string) ([]Chunk, network.FileMetadata, error) {
	// Keep watcher and peer-metadata callers on the existing preparation path.
	return fileSyncApp.prepareFileForSyncContext(context.Background(), workspaceFileName, nil)
}

// Rabindra Neupane
// prepareFileForSyncContext hashes, caches, and records a consistent snapshot of fileName.
func (fileSyncApp *App) prepareFileForSyncContext(operationRequestContext context.Context, workspaceFileName string, transferProgressUpdate func(string, int64, int64)) (_ []Chunk, proposedFileMetadata network.FileMetadata, filePreparationError error) {
	if fileSyncApp.syncMetadataDatabase == nil {
		return nil, proposedFileMetadata, fmt.Errorf("file metadata database is unavailable")
	}

	absoluteFilePath := filepath.Join(fileSyncApp.syncFolderPath, workspaceFileName)
	if transferProgressUpdate != nil {
		transferProgressUpdate("Waiting for file", 0, 0)
	}

	if currentOperationError := waitForFileReadyContext(operationRequestContext, absoluteFilePath); currentOperationError != nil {
		return nil, proposedFileMetadata, currentOperationError
	}

	fileInfoBeforeRead, fileStatError := os.Stat(absoluteFilePath)
	if fileStatError != nil {
		return nil, proposedFileMetadata, fileStatError
	}

	totalContentBytes := fileInfoBeforeRead.Size()
	orderedFileChunks, fileStatError := fileSyncApp.chunkFileContext(operationRequestContext, absoluteFilePath, func(fileWasHashed int64) {
		if transferProgressUpdate != nil {
			transferProgressUpdate("Hashing file", fileWasHashed, totalContentBytes)
		}
	})
	if fileStatError != nil {
		return nil, proposedFileMetadata, fileStatError
	}

	var finalizePreparedCache func(bool) error
	wasTransactionCommitted := false
	if transferProgressUpdate != nil {
		var stagingOperationError error
		finalizePreparedCache, stagingOperationError = fileSyncApp.stageTransferCache(operationRequestContext, workspaceFileName, orderedFileChunks, transferProgressUpdate, totalContentBytes)
		if stagingOperationError != nil {
			return nil, proposedFileMetadata, fmt.Errorf("save local chunks: %w", stagingOperationError)
		}

		defer func() {
			if transferApplyCallbackError := finalizePreparedCache(wasTransactionCommitted); transferApplyCallbackError != nil {
				filePreparationError = errors.Join(filePreparationError, fmt.Errorf("finish chunk cache update: %w", transferApplyCallbackError))
			}
			if wasTransactionCommitted {
				fileSyncApp.scheduleLocalChunkInventoryReport()
			}
		}()
	} else if currentOperationError := fileSyncApp.saveFileChunkCache(absoluteFilePath, orderedFileChunks); currentOperationError != nil {
		return nil, proposedFileMetadata, fmt.Errorf("save local chunks: %w", currentOperationError)
	}

	fileInfoAfterRead, fileStatError := os.Stat(absoluteFilePath)
	if fileStatError != nil {
		return nil, proposedFileMetadata, fileStatError
	}

	if !os.SameFile(fileInfoBeforeRead, fileInfoAfterRead) || fileInfoBeforeRead.Size() != fileInfoAfterRead.Size() || !fileInfoBeforeRead.ModTime().Equal(fileInfoAfterRead.ModTime()) {
		return nil, proposedFileMetadata, fmt.Errorf("file changed during preparation; finish saving and try Sync Now again")
	}

	localDeviceIdentifier := ""
	if fileSyncApp.peerDeviceRegistry != nil {
		localDeviceIdentifier = fileSyncApp.peerDeviceRegistry.GetDeviceRegistrationState().LocalDeviceID
	}

	if transferProgressUpdate != nil {
		transferProgressUpdate("Recording version", totalContentBytes, totalContentBytes)
	}

	if currentOperationError := recordFileVersionContext(operationRequestContext, fileSyncApp.syncMetadataDatabase, fileSyncApp.syncFolderPath, absoluteFilePath, localDeviceIdentifier, orderedFileChunks); currentOperationError != nil {
		return nil, proposedFileMetadata, fmt.Errorf("record local file version: %w", currentOperationError)
	}

	wasTransactionCommitted = true

	proposedFileMetadata, fileStatError = fileSyncApp.metadataForSync(operationRequestContext, workspaceFileName, orderedFileChunks)
	if fileStatError == nil && finalizePreparedCache == nil {
		fileSyncApp.scheduleLocalChunkInventoryReport()
	}

	return orderedFileChunks, proposedFileMetadata, fileStatError
}

// Rabindra Neupane
// metadataForSync assembles verified FileMetadata from the active SQLite revision and prepared
// chunks.
func (fileSyncApp *App) metadataForSync(operationRequestContext context.Context, workspaceFileName string, orderedFileChunks []Chunk) (network.FileMetadata, error) {
	// Assemble the network-facing metadata directly from the prepared chunk snapshot.
	proposedFileMetadata := network.FileMetadata{
		TrackedFileID:       workspaceFileName,
		RelativeFileName:    workspaceFileName,
		FixedChunkSize:      int64(fileSyncApp.effectiveChunkSize()),
		OrderedChunkDigests: make([]string, len(orderedFileChunks)),
	}

	// Recalculate ordered chunk hashes, total size, and the digest of the complete file from the
	// snapshot.
	computedContentDigest := sha256.New()
	for currentChunkIndex, currentFileChunk := range orderedFileChunks {
		if contextCancellationError := operationRequestContext.Err(); contextCancellationError != nil {
			return proposedFileMetadata, contextCancellationError
		}

		proposedFileMetadata.OrderedChunkDigests[currentChunkIndex] = currentFileChunk.FileChunkDigest
		proposedFileMetadata.FileContentSize += int64(len(currentFileChunk.FileChunkBytes))
		computedContentDigest.Write(currentFileChunk.FileChunkBytes)
	}

	proposedFileMetadata.WholeFileDigest = hex.EncodeToString(computedContentDigest.Sum(nil))
	if fileSyncApp.syncMetadataDatabase == nil {
		return proposedFileMetadata, fmt.Errorf("file metadata database is unavailable")
	}

	if fileSyncApp.peerDeviceRegistry != nil {
		proposedFileMetadata.RequestingDeviceID = fileSyncApp.peerDeviceRegistry.GetDeviceRegistrationState().LocalDeviceID
	}

	// Read version metadata and chunk records in one transaction so they describe one database snapshot.
	metadataWriteTransaction, transactionStartError := fileSyncApp.syncMetadataDatabase.BeginTx(operationRequestContext, nil)
	if transactionStartError != nil {
		return proposedFileMetadata, transactionStartError
	}

	// An early return leaves this transaction uncommitted, so release it and discard any pending
	// changes.
	defer metadataWriteTransaction.Rollback()

	var trackedVersionRowID, metadataDatabaseSize int64
	versionLookupError := metadataWriteTransaction.QueryRowContext(operationRequestContext, `SELECT v.id, v.version_number, f.size, COALESCE(f.last_synced_hash, '')
		FROM files f JOIN file_versions v ON v.file_id = f.id AND v.version_number = f.current_version
		WHERE f.id = ? ORDER BY v.id DESC LIMIT 1`, workspaceFileName).Scan(&trackedVersionRowID, &proposedFileMetadata.FileRevisionNumber, &metadataDatabaseSize, &proposedFileMetadata.AgreedBaseDigest)
	switch {
	case versionLookupError == sql.ErrNoRows:
		return proposedFileMetadata, fmt.Errorf("file is still being processed; wait a moment and try Sync Now again")
	case versionLookupError != nil:
		return proposedFileMetadata, fmt.Errorf("read file version: %w", versionLookupError)
	}

	databaseResultRows, transactionStartError := metadataWriteTransaction.QueryContext(operationRequestContext, "SELECT chunk_index, chunk_hash FROM chunks WHERE file_version_id = ? ORDER BY chunk_index", trackedVersionRowID)
	if transactionStartError != nil {
		return proposedFileMetadata, transactionStartError
	}

	defer databaseResultRows.Close()

	// Confirm the database chunk order and hashes still match the prepared in-memory snapshot.
	didPatternMatch := 0
	for databaseResultRows.Next() {
		var currentChunkIndex int
		var currentContentDigest string
		if rowScanError := databaseResultRows.Scan(&currentChunkIndex, &currentContentDigest); rowScanError != nil {
			return proposedFileMetadata, rowScanError
		}

		if didPatternMatch >= len(orderedFileChunks) || currentChunkIndex != didPatternMatch || currentContentDigest != orderedFileChunks[didPatternMatch].FileChunkDigest {
			return proposedFileMetadata, fmt.Errorf("file version is still being processed; wait a moment and try Sync Now again")
		}

		didPatternMatch++
	}

	// Check the context before starting the next unit of work so cancellation can end the
	// operation.
	if contextCancellationError := databaseResultRows.Err(); contextCancellationError != nil {
		return proposedFileMetadata, contextCancellationError
	}

	if didPatternMatch != len(orderedFileChunks) || metadataDatabaseSize != proposedFileMetadata.FileContentSize {
		return proposedFileMetadata, fmt.Errorf("file version is still being processed; wait a moment and try Sync Now again")
	}

	return proposedFileMetadata, nil
}

// NewFileSyncApp sets up the application state that startup will fill in.
func NewFileSyncApp() *App {
	// Set up the application state before Wails startup fills its services.
	return &App{startupCompletionSignal: make(chan struct{})}
}

// Rabindra Neupane
// startFileSyncServices opens the FileSync workspace and starts its services when Wails launches.
func (fileSyncApp *App) startFileSyncServices(operationRequestContext context.Context) {
	// Store the Wails context used by dialogs and frontend events.
	fileSyncApp.desktopRuntimeContext = operationRequestContext

	// Release any registration calls waiting on the database and registry.
	if fileSyncApp.startupCompletionSignal != nil {
		defer close(fileSyncApp.startupCompletionSignal)
	}

	// Set up the map that is used to manage file processing timers.
	fileSyncApp.processingTimersByPath = make(map[string]*time.Timer)

	// Allow an optional startup chunk size override through the environment.
	if environmentChunkSize := strings.TrimSpace(os.Getenv("FILESYNC_CHUNK_SIZE")); environmentChunkSize != "" {
		if parsedChunkSize, chunkSizeParseError := strconv.Atoi(environmentChunkSize); chunkSizeParseError == nil && parsedChunkSize >= 1024 && parsedChunkSize <= 16<<20 {
			fileSyncApp.configuredChunkSize = parsedChunkSize
		}
	}

	// Use the working directory as the home for FileSync's local files.
	getProjectDirectory, projectDirectoryError := os.Getwd()

	// Log a directory lookup error for startup diagnostics.
	if projectDirectoryError != nil {
		fmt.Println("Error getting project directory: ", projectDirectoryError)
	}

	// Assign the workspace path that the watcher will monitor.
	fileSyncApp.syncFolderPath = filepath.Join(
		getProjectDirectory,
		"Synced Files",
	)

	// Print the active workspace so it is easy to find during testing.
	fmt.Println("Sync folder path:", fileSyncApp.syncFolderPath)

	// Set up the workspace if this is the first run.
	os.MkdirAll(fileSyncApp.syncFolderPath, 0755)

	// Keep reusable chunks in their own folder.
	fileSyncApp.chunkStoragePath = filepath.Join(
		getProjectDirectory,
		"File Chunks",
	)

	// Set up the index without scanning old chunks on the registration path.
	os.MkdirAll(fileSyncApp.chunkStoragePath, 0755)
	fileSyncApp.cachedChunkFileIndex = network.NewEmptyChunkFileIndex(fileSyncApp.chunkStoragePath)

	// Set up path used to store reconstructed files.
	fileSyncApp.reconstructedFilesPath = filepath.Join(
		getProjectDirectory,
		"Reconstructed Files",
	)

	// Set up the Reconstructed Files folder if it does not already exist.
	os.MkdirAll(
		fileSyncApp.reconstructedFilesPath,
		0755,
	)

	// Open the database that stores file versions and device registration.
	syncMetadataDatabase, databaseInitializationError := InitializeMetadataDatabase(fileSyncApp.syncFolderPath)

	if databaseInitializationError != nil {
		// Keep the original SQLite error available after the frontend loads.
		fileSyncApp.registrationInitError = fmt.Errorf("open metadata database: %w", databaseInitializationError)
		fmt.Println("Database setup failed:", databaseInitializationError)
		fileSyncApp.emitSystemLog("error", "Startup", fileSyncApp.registrationInitError.Error())
		return
	}

	fileSyncApp.syncMetadataDatabase = syncMetadataDatabase

	// Use one shutdown signal for the registry, server, and archive maintenance.
	backgroundServiceContext, cancelNetworkContext := context.WithCancel(operationRequestContext)
	fileSyncApp.cancelNetworkServices = cancelNetworkContext
	localDeviceRegistry, deviceRegistryOpeningError := network.OpenDeviceRegistry(backgroundServiceContext, syncMetadataDatabase, getProjectDirectory, 8080)
	fileSyncApp.peerDeviceRegistry = localDeviceRegistry
	if localDeviceRegistry != nil {
		// Give the registry access to the chunks this device can share.
		localDeviceRegistry.SetChunkFileIndex(fileSyncApp.cachedChunkFileIndex)
	}

	if deviceRegistryOpeningError != nil {
		fileSyncApp.registrationInitError = fmt.Errorf("open device registry: %w", deviceRegistryOpeningError)
		fmt.Println("Device registration setup failed:", deviceRegistryOpeningError)
		fileSyncApp.emitSystemLog("error", "Startup", "Device registration setup failed: "+deviceRegistryOpeningError.Error())
	}

	// Watch the workspace for creates, edits, and removals.
	fileSyncApp.StartWorkspaceFileWatcher(fileSyncApp.syncFolderPath)

	// Begin the peer server that receives transfers and serves file metadata.
	// Reconstruction implementation: Nisham Karki
	go network.StartPeerTransferServer(backgroundServiceContext, "8080", fileSyncApp.completeIncomingTransfer, fileSyncApp.peerDeviceRegistry, fileSyncApp.scheduleLocalChunkInventoryReport, fileSyncApp.prepareFileMetadataForPeer)

	// Index verified cache files without delaying registration or the file list.
	go fileSyncApp.cachedChunkFileIndex.WarmChunkFileIndex(backgroundServiceContext)

	// Santosh Tripathee: check the archive and remove expired copies, now and every hour
	go fileSyncApp.runArchiveMaintenance(backgroundServiceContext.Done())

	// Santosh Tripathee: give files that were added while the app was closed a stored copy, so they can be archived if deleted
	go fileSyncApp.prepareExistingFilesForArchive(backgroundServiceContext)

	// Report the workspace and effective chunk size after the startup services are ready.
	fileSyncApp.emitSystemLog("info", "Startup", fmt.Sprintf("FileSync ready; watching %s with %d-byte chunks", fileSyncApp.syncFolderPath, fileSyncApp.effectiveChunkSize()))
}

// registrationStartupError pauses for startup and reports why the local registry is unavailable.
func (fileSyncApp *App) registrationStartupError() error {
	// Pause for startup to finish publishing the registry and its error.
	if fileSyncApp.startupCompletionSignal != nil {
		<-fileSyncApp.startupCompletionSignal
	}

	if fileSyncApp.peerDeviceRegistry != nil {
		return nil
	}

	// Keep startup errors distinct from failures to reach a remote coordinator.
	if fileSyncApp.registrationInitError != nil {
		return fmt.Errorf("local registration startup failed: %w", fileSyncApp.registrationInitError)
	}

	return fmt.Errorf("local registration startup failed: device registry is unavailable")
}

// Rabindra Neupane
// ConfigureCoordinatorConnection refreshes whether this node acts as coordinator or pairs with one.
func (fileSyncApp *App) ConfigureCoordinatorConnection(isCoordinatorDevice bool, targetPeerAddress string, devicePairingCode string) error {
	if currentOperationError := fileSyncApp.registrationStartupError(); currentOperationError != nil {
		return currentOperationError
	}

	if currentOperationError := fileSyncApp.peerDeviceRegistry.ConfigureDeviceRegistryRole(isCoordinatorDevice, targetPeerAddress, devicePairingCode); currentOperationError != nil {
		fileSyncApp.emitSystemLog("error", "Registration", "Role configuration failed: "+currentOperationError.Error())
		return currentOperationError
	}

	if isCoordinatorDevice {
		fileSyncApp.emitSystemLog("info", "Registration", "This device started as the coordinator")
	} else {
		fileSyncApp.emitSystemLog("info", "Registration", "This device switched to client mode")
	}

	return nil
}

// DisconnectFromCoordinator pauses the client's coordinator connection while keeping saved registration data.
func (fileSyncApp *App) DisconnectFromCoordinator() error {
	if currentOperationError := fileSyncApp.registrationStartupError(); currentOperationError != nil {
		return currentOperationError
	}

	if currentOperationError := fileSyncApp.peerDeviceRegistry.DisconnectRegistryFromCoordinator(); currentOperationError != nil {
		fileSyncApp.emitSystemLog("error", "Registration", "Disconnect failed: "+currentOperationError.Error())
		return currentOperationError
	}

	fileSyncApp.emitSystemLog("info", "Registration", "Disconnected from coordinator (registration data kept)")
	return nil
}

// ReconnectToCoordinator resumes a paused client connection using saved registration data.
func (fileSyncApp *App) ReconnectToCoordinator() error {
	if currentOperationError := fileSyncApp.registrationStartupError(); currentOperationError != nil {
		return currentOperationError
	}

	currentRecordStatus := fileSyncApp.peerDeviceRegistry.GetDeviceRegistrationState()
	if currentRecordStatus.IsCoordinatorDevice {
		return fmt.Errorf("reconnect is only available in client mode")
	}

	if strings.TrimSpace(currentRecordStatus.ConfiguredCoordinatorAddress) == "" {
		return fmt.Errorf("no saved coordinator address to reconnect to")
	}

	if currentOperationError := fileSyncApp.peerDeviceRegistry.ConfigureDeviceRegistryRole(false, currentRecordStatus.ConfiguredCoordinatorAddress, ""); currentOperationError != nil {
		fileSyncApp.emitSystemLog("error", "Registration", "Reconnect failed: "+currentOperationError.Error())
		return currentOperationError
	}

	fileSyncApp.emitSystemLog("info", "Registration", "Reconnecting to coordinator "+currentRecordStatus.ConfiguredCoordinatorAddress)
	return nil
}

// SwitchToClientMode switches to Client mode and restores any saved Client registration if present.
func (fileSyncApp *App) SwitchToClientMode() error {
	if currentOperationError := fileSyncApp.registrationStartupError(); currentOperationError != nil {
		return currentOperationError
	}

	if currentOperationError := fileSyncApp.peerDeviceRegistry.RestoreClientOrReset(); currentOperationError != nil {
		fileSyncApp.emitSystemLog("error", "Registration", "Role configuration failed: "+currentOperationError.Error())
		return currentOperationError
	}

	fileSyncApp.emitSystemLog("info", "Registration", "This device switched to client mode")
	return nil
}

// ForgetCoordinatorRegistration clears saved client certificates, device ID, and coordinator address.
func (fileSyncApp *App) ForgetCoordinatorRegistration() error {
	if currentOperationError := fileSyncApp.registrationStartupError(); currentOperationError != nil {
		return currentOperationError
	}

	if currentOperationError := fileSyncApp.peerDeviceRegistry.ForgetClientRegistration(); currentOperationError != nil {
		return currentOperationError
	}

	fileSyncApp.emitSystemLog("info", "Registration", "Forgot saved coordinator registration data")
	return nil
}

// Rabindra Neupane
// StartCoordinatorPairing activates a temporary pairing window on the local coordinator.
func (fileSyncApp *App) StartCoordinatorPairing() (network.PairingStatus, error) {
	if fileSyncApp.peerDeviceRegistry == nil {
		return network.PairingStatus{}, fmt.Errorf("device registration is unavailable")
	}

	currentRecordStatus, currentOperationError := fileSyncApp.peerDeviceRegistry.StartDevicePairingWindow()
	if currentOperationError != nil {
		fileSyncApp.emitSystemLog("error", "Pairing", "Could not open pairing window: "+currentOperationError.Error())
		return currentRecordStatus, currentOperationError
	}

	fileSyncApp.emitSystemLog("info", "Pairing", "Secure pairing window opened for two minutes")
	return currentRecordStatus, nil
}

// StopCoordinatorPairing immediately closes the active pairing window on the local coordinator.
func (fileSyncApp *App) StopCoordinatorPairing() (network.PairingStatus, error) {
	if fileSyncApp.peerDeviceRegistry == nil {
		return network.PairingStatus{}, fmt.Errorf("device registration is unavailable")
	}

	currentRecordStatus, currentOperationError := fileSyncApp.peerDeviceRegistry.StopDevicePairingWindow()
	if currentOperationError != nil {
		fileSyncApp.emitSystemLog("error", "Pairing", "Could not close pairing window: "+currentOperationError.Error())
		return currentRecordStatus, currentOperationError
	}

	fileSyncApp.emitSystemLog("info", "Pairing", "Secure pairing window stopped by coordinator")
	return currentRecordStatus, nil
}

// StopCoordinatorRegistry ends the active coordinator session on this device.
func (fileSyncApp *App) StopCoordinatorRegistry() error {
	if currentOperationError := fileSyncApp.registrationStartupError(); currentOperationError != nil {
		return currentOperationError
	}

	if currentOperationError := fileSyncApp.peerDeviceRegistry.StopCoordinatorRegistry(); currentOperationError != nil {
		fileSyncApp.emitSystemLog("error", "Registration", "Could not stop coordinator: "+currentOperationError.Error())
		return currentOperationError
	}

	fileSyncApp.emitSystemLog("info", "Registration", "Coordinator session ended")
	return nil
}

// SetCoordinatorOptions saves custom coordinator display name, LAN discovery visibility, and pairing timer.
func (fileSyncApp *App) SetCoordinatorOptions(customDeviceName string, isCoordinatorDiscoverable bool, pairingWindowMinutes int) error {
	if currentOperationError := fileSyncApp.registrationStartupError(); currentOperationError != nil {
		return currentOperationError
	}

	if currentOperationError := fileSyncApp.peerDeviceRegistry.SetCoordinatorOptions(customDeviceName, isCoordinatorDiscoverable, pairingWindowMinutes); currentOperationError != nil {
		fileSyncApp.emitSystemLog("error", "Registration", "Could not save coordinator options: "+currentOperationError.Error())
		return currentOperationError
	}

	fileSyncApp.emitSystemLog("info", "Registration", fmt.Sprintf("Updated coordinator options (discoverable=%v, timer=%d min)", isCoordinatorDiscoverable, pairingWindowMinutes))
	return nil
}

// Rabindra Neupane
// GetCoordinatorPairingStatus reports the current coordinator pairing window state.
func (fileSyncApp *App) GetCoordinatorPairingStatus() (network.PairingStatus, error) {
	if fileSyncApp.peerDeviceRegistry == nil {
		return network.PairingStatus{}, fmt.Errorf("device registration is unavailable")
	}

	return fileSyncApp.peerDeviceRegistry.GetPairingStatus(), nil
}

// Rabindra Neupane
// RemoveRegisteredDevice revokes a paired client certificate and token on the coordinator.
func (fileSyncApp *App) RemoveRegisteredDevice(registeredDeviceID string) error {
	if fileSyncApp.peerDeviceRegistry == nil {
		return fmt.Errorf("device registration is unavailable")
	}

	if currentOperationError := fileSyncApp.peerDeviceRegistry.RevokeRegisteredPeerDevice(registeredDeviceID); currentOperationError != nil {
		fileSyncApp.emitSystemLog("error", "Registration", "Device revocation failed: "+currentOperationError.Error())
		return currentOperationError
	}

	fileSyncApp.emitSystemLog("warn", "Registration", "A registered device was revoked")
	return nil
}

// Rabindra Neupane
// GetRegistrationStatus reports the local node's registration state.
func (fileSyncApp *App) GetRegistrationStatus() (network.RegistrationStatus, error) {
	if currentOperationError := fileSyncApp.registrationStartupError(); currentOperationError != nil {
		return network.RegistrationStatus{}, currentOperationError
	}

	return fileSyncApp.peerDeviceRegistry.GetDeviceRegistrationState(), nil
}

// Rabindra Neupane
// GetRegisteredDevices reports the coordinator's current online and offline devices.
func (fileSyncApp *App) GetRegisteredDevices() ([]network.Device, error) {
	// Inspect that registration is available before requesting devices.
	if applicationStartupError := fileSyncApp.registrationStartupError(); applicationStartupError != nil {
		return nil, applicationStartupError
	}

	// Read devices locally or from the selected coordinator.
	return fileSyncApp.peerDeviceRegistry.ListRegistryPeerDevices()
}

// Rabindra Neupane
// shutdownFileSyncServices stops the network services and pending workspace work.
func (fileSyncApp *App) shutdownFileSyncServices(operationRequestContext context.Context) {
	// Stop the HTTP server before closing shared services.
	if fileSyncApp.cancelNetworkServices != nil {
		fileSyncApp.cancelNetworkServices()
	}

	if fileSyncApp.peerDeviceRegistry != nil {
		// Stop device registration and heartbeat work.
		fileSyncApp.peerDeviceRegistry.CloseDeviceRegistryService()
	}

	if fileSyncApp.workspaceFileWatcher != nil {
		// Stop receiving new workspace events.
		fileSyncApp.workspaceFileWatcher.Close()
	}

	// Stop pending file jobs while holding the timer lock.
	fileSyncApp.processingTimerMutex.Lock()
	for _, activeProcessingTimer := range fileSyncApp.processingTimersByPath {
		activeProcessingTimer.Stop()
	}
	fileSyncApp.processingTimerMutex.Unlock()
}

// Rabindra Neupane
// Reconstruction implementation: Nisham Karki
// Network integration: Rabindra Neupane
// completeIncomingTransfer applies a receiver transfer after chunk verification.
func (fileSyncApp *App) completeIncomingTransfer(transferFileMetadata network.FileMetadata, chunkStorageRoot string, receivedTransferStats network.ReceivedTransferStats) error {
	// Apply the verified staged chunks through receiver conflict handling.
	incomingApplyError := fileSyncApp.applyIncomingTransfer(transferFileMetadata, chunkStorageRoot, receivedTransferStats)
	if incomingApplyError != nil {
		fileSyncApp.emitSystemLog("error", "Receiver", fmt.Sprintf("Incoming %s could not be applied: %v", transferFileMetadata.RelativeFileName, incomingApplyError))
	}

	return incomingApplyError
}

// Rabindra Neupane
// DiscoverSyncPeerDevices searches the local subnet for FileSync devices.
func (fileSyncApp *App) DiscoverSyncPeerDevices() []network.Device {
	// Scan the local subnet through the network package.
	registeredPeerDevices := network.DiscoverSyncPeerDevices()
	fileSyncApp.emitSystemLog("info", "Discovery", fmt.Sprintf("LAN discovery found %d FileSync device(s)", len(registeredPeerDevices)))
	return registeredPeerDevices
}

// Rabindra Neupane
// SendWholeFileToPeer executes the whole-file benchmark transfer for the selected file.
func (fileSyncApp *App) SendWholeFileToPeer(targetPeerAddress string, workspaceFileName string) (*SyncResult, error) {
	// Begin the whole-file benchmark workflow.
	return fileSyncApp.sendPreparedFile(targetPeerAddress, workspaceFileName, true)
}

// Rabindra Neupane
// SetAutoSync turns automatic background sync on or off for a chosen peer.
func (fileSyncApp *App) SetAutoSync(isAutoSyncEnabled bool, transferTargetAddress string) {
	// Store the flag and destination together so the watcher reads a matching pair.
	fileSyncApp.autoSyncMutex.Lock()
	fileSyncApp.autoSyncEnabled = isAutoSyncEnabled
	fileSyncApp.autoSyncTarget = strings.TrimSpace(transferTargetAddress)
	fileSyncApp.autoSyncMutex.Unlock()

	// Report whether future file changes will trigger a send.
	if isAutoSyncEnabled {
		fileSyncApp.emitSystemLog("info", "Auto-Sync", "Automatic sync enabled")
	} else {
		fileSyncApp.emitSystemLog("info", "Auto-Sync", "Automatic sync disabled")
	}
}

// Rabindra Neupane
// GetAutoSync provides whether automatic sync on file changes is enabled.
func (fileSyncApp *App) GetAutoSync() bool {
	// Take a read lock because the settings page may be updating the flag.
	fileSyncApp.autoSyncMutex.RLock()
	defer fileSyncApp.autoSyncMutex.RUnlock()
	return fileSyncApp.autoSyncEnabled
}

// Rabindra Neupane
// autoSyncChangedFile transmits a modified file to the chosen peer or all online peers.
func (fileSyncApp *App) autoSyncChangedFile(workspaceFileName string) {
	// Read the current settings before looking up or contacting peers.
	fileSyncApp.autoSyncMutex.RLock()
	isAutoSyncEnabled := fileSyncApp.autoSyncEnabled
	automaticSyncTarget := fileSyncApp.autoSyncTarget
	fileSyncApp.autoSyncMutex.RUnlock()

	// Skip auto-sync when it is off or the device cannot use the registry yet.
	if !isAutoSyncEnabled || fileSyncApp.peerDeviceRegistry == nil || !fileSyncApp.peerDeviceRegistry.GetDeviceRegistrationState().IsDeviceRegistered {
		return
	}

	// Assemble the list of peer addresses to notify.
	var onlinePeerTargets []string
	if automaticSyncTarget == "" || automaticSyncTarget == "all" {
		// Ask the coordinator which peers are currently available.
		registeredPeerDevices, deviceListError := fileSyncApp.peerDeviceRegistry.ListRegistryPeerDevices()
		if deviceListError != nil {
			return
		}

		localDeviceID := fileSyncApp.peerDeviceRegistry.GetDeviceRegistrationState().LocalDeviceID

		// Skip offline peers and this device to avoid sending a file to itself.
		for _, currentPeerDevice := range registeredPeerDevices {
			if currentPeerDevice.IsPeerOnline && currentPeerDevice.PeerDeviceID != localDeviceID {
				onlinePeerTargets = append(onlinePeerTargets, net.JoinHostPort(currentPeerDevice.PeerDeviceIP, strconv.Itoa(currentPeerDevice.PeerDevicePort)))
			}
		}
	} else {
		onlinePeerTargets = []string{automaticSyncTarget}
	}

	// Transmit the changed file to each target and update the activity log.
	for _, remotePeerAddress := range onlinePeerTargets {
		fileSyncResult, syncOperationError := fileSyncApp.SyncFileWithPeer(remotePeerAddress, workspaceFileName)

		// Transmit the result to Live Activity only when the desktop runtime is present.
		if fileSyncApp.desktopRuntimeContext != nil && fileSyncApp.desktopRuntimeContext.Value("events") != nil {
			if syncOperationError != nil {
				runtime.EventsEmit(fileSyncApp.desktopRuntimeContext, "auto-sync-result", fmt.Sprintf("Auto-sync %s to %s failed: %v", workspaceFileName, remotePeerAddress, syncOperationError))
			} else if fileSyncResult.SavedConflictFile != "" {
				runtime.EventsEmit(fileSyncApp.desktopRuntimeContext, "auto-sync-result", fmt.Sprintf("Auto-sync %s to %s: conflict (%s)", workspaceFileName, remotePeerAddress, fileSyncResult.SavedConflictFile))
			} else if fileSyncResult.KeptLocalRevision {
				runtime.EventsEmit(fileSyncApp.desktopRuntimeContext, "auto-sync-result", fmt.Sprintf("Auto-sync %s to %s: peer has newer version", workspaceFileName, remotePeerAddress))
			} else {
				runtime.EventsEmit(fileSyncApp.desktopRuntimeContext, "auto-sync-result", fmt.Sprintf("Auto-sync %s to %s: %d/%d chunks (%d bytes)", workspaceFileName, remotePeerAddress, fileSyncResult.SentChunkCount, fileSyncResult.TotalFileChunks, fileSyncResult.ChunkBytesSent))
			}
		}
	}
}

// Rabindra Neupane
// prepareFileMetadataForPeer snapshots one local file when another device asks to pull it.
func (fileSyncApp *App) prepareFileMetadataForPeer(workspaceFileName string) (network.FileMetadata, error) {
	// Refuse paths outside the workspace before reading a peer's requested file.
	cleanRelPath, pathValidationError := validateSyncedRelativePath(workspaceFileName)
	if pathValidationError != nil {
		return network.FileMetadata{}, fmt.Errorf("invalid file name")
	}

	// Snapshot the file while watcher and receiver work are paused by the lock.
	fileSyncApp.fileProcessingMutex.Lock()
	defer fileSyncApp.fileProcessingMutex.Unlock()
	_, transferFileMetadata, transferPreparationError := fileSyncApp.prepareFileForSync(cleanRelPath)
	return transferFileMetadata, transferPreparationError
}

// Rabindra Neupane
// PullFileFromPeer retrieves a file's missing chunks from a peer and applies the verified version locally.
func (fileSyncApp *App) PullFileFromPeer(targetPeerAddress string, workspaceFileName string) (*SyncResult, error) {
	// Reuse the outgoing transfer lock so push and pull operations cannot overlap.
	if !fileSyncApp.outgoingTransferMutex.TryLock() {
		return nil, fmt.Errorf("another file transfer is already running")
	}

	defer fileSyncApp.outgoingTransferMutex.Unlock()

	normalizedRelativePath, currentOperationError := validateSyncedRelativePath(workspaceFileName)
	if currentOperationError != nil {
		return nil, fmt.Errorf("select a valid file name")
	}

	workspaceFileName = normalizedRelativePath

	outgoingRequestContext := fileSyncApp.desktopRuntimeContext
	if outgoingRequestContext == nil {
		outgoingRequestContext = context.Background()
	}

	transferHTTPClient := fileSyncApp.peerDeviceRegistry.TransferHTTPClient()
	chunkRetrievalHTTPClient := fileSyncApp.peerDeviceRegistry.ChunkRetrievalHTTPClient()

	// Fetch the peer's current metadata before deciding which chunks must be downloaded.
	proposedFileMetadata, currentOperationError := network.FetchFileMetadata(outgoingRequestContext, targetPeerAddress, workspaceFileName, transferHTTPClient)
	if currentOperationError != nil {
		return nil, fmt.Errorf("fetch peer metadata: %w", currentOperationError)
	}

	activeTransfersDirectory := filepath.Join(fileSyncApp.chunkStoragePath, ".transfers")
	if directoryCreationError := os.MkdirAll(activeTransfersDirectory, 0755); directoryCreationError != nil {
		return nil, directoryCreationError
	}

	allowedPathPrefix := strings.NewReplacer("/", "_", "\\", "_", "*", "_").Replace(workspaceFileName)
	transferStagingRoot, currentOperationError := os.MkdirTemp(activeTransfersDirectory, allowedPathPrefix+"-pull-")
	if currentOperationError != nil {
		return nil, currentOperationError
	}

	// Register cleanup for the staging path so an early return discards the temporary output.
	defer os.RemoveAll(transferStagingRoot)

	stageChunkDir := filepath.Join(transferStagingRoot, filepath.FromSlash(workspaceFileName))
	if directoryCreationError := os.MkdirAll(stageChunkDir, 0755); directoryCreationError != nil {
		return nil, directoryCreationError
	}

	// Reuse locally cached chunks when their SHA-256 hash matches the requested revision.
	currentSyncOutcome := &SyncResult{TotalFileChunks: len(proposedFileMetadata.OrderedChunkDigests)}
	for currentChunkIndex, expectedChunkHash := range proposedFileMetadata.OrderedChunkDigests {
		cachedChunkFileName := fmt.Sprintf("chunk_%d.chunk", currentChunkIndex)
		localCacheChunk := filepath.Join(fileSyncApp.chunkStoragePath, workspaceFileName, cachedChunkFileName)
		stagedCacheChunk := filepath.Join(stageChunkDir, cachedChunkFileName)

		if rawInputBytes, inputReadError := os.ReadFile(localCacheChunk); inputReadError == nil {
			computedDigestBytes := sha256.Sum256(rawInputBytes)
			if hex.EncodeToString(computedDigestBytes[:]) == expectedChunkHash && os.WriteFile(stagedCacheChunk, rawInputBytes, 0644) == nil {
				continue
			}
		}

		// Fetch a missing chunk from the selected peer, then fall back to another registered holder.
		fetchedChunkData, peerFetchError := network.FetchChunkFromAddress(outgoingRequestContext, targetPeerAddress, expectedChunkHash, chunkRetrievalHTTPClient)
		if peerFetchError != nil && fileSyncApp.peerDeviceRegistry != nil && fileSyncApp.peerDeviceRegistry.GetDeviceRegistrationState().IsDeviceRegistered {
			if alternateChunkData, _, alternateChunkError := fileSyncApp.peerDeviceRegistry.RetrieveCachedPeerChunk(outgoingRequestContext, expectedChunkHash); alternateChunkError == nil {
				fetchedChunkData = alternateChunkData
				peerFetchError = nil
			}
		}

		if peerFetchError != nil {
			return nil, fmt.Errorf("pull chunk %d: %w", currentChunkIndex, peerFetchError)
		}

		if fileWriteError := os.WriteFile(stagedCacheChunk, fetchedChunkData, 0644); fileWriteError != nil {
			return nil, fileWriteError
		}

		currentSyncOutcome.SentChunkCount++
		currentSyncOutcome.ChunkBytesSent += int64(len(fetchedChunkData))
	}

	// Pass the downloaded chunk count to the receiver activity log.
	receivedTransferStats := network.ReceivedTransferStats{ReceivedChunkCount: currentSyncOutcome.SentChunkCount, ReceivedPayloadBytes: currentSyncOutcome.ChunkBytesSent}
	if transferApplyError := fileSyncApp.applyIncomingTransfer(proposedFileMetadata, transferStagingRoot, receivedTransferStats); transferApplyError != nil {
		var reportedSyncConflict *network.SyncConflictError
		var keepLocalTransferError *network.KeepLocalError
		switch {
		case errors.As(transferApplyError, &reportedSyncConflict):
			currentSyncOutcome.SavedConflictFile = reportedSyncConflict.SavedConflictFile
			return currentSyncOutcome, nil
		case errors.As(transferApplyError, &keepLocalTransferError):
			currentSyncOutcome.KeptLocalRevision = true
			return currentSyncOutcome, nil
		default:
			return nil, fmt.Errorf("apply pulled file: %w", transferApplyError)
		}
	}

	// Cache the accepted verified chunks only after the pulled revision was applied successfully.
	fileSyncApp.cacheAcceptedPullChunks(workspaceFileName, stageChunkDir, proposedFileMetadata.OrderedChunkDigests)
	currentSyncOutcome.SyncBaseUpdated = true
	fileSyncApp.emitSystemLog("info", "Peer Pull", fmt.Sprintf("Fetched and verified %s: downloaded %d of %d chunks (%d bytes)", workspaceFileName, currentSyncOutcome.SentChunkCount, currentSyncOutcome.TotalFileChunks, currentSyncOutcome.ChunkBytesSent))
	return currentSyncOutcome, nil
}

// cacheAcceptedPullChunks copies an accepted pulled revision into the reusable local chunk cache
// and updates the in-memory chunk index before reporting the new inventory.
func (fileSyncApp *App) cacheAcceptedPullChunks(workspaceFileName, stageChunkDir string, orderedContentHashes []string) {
	transferCacheDirectory := filepath.Join(fileSyncApp.chunkStoragePath, workspaceFileName)
	if os.MkdirAll(transferCacheDirectory, 0755) != nil {
		return
	}

	// Duplicate each accepted staged chunk into its normal per-file cache location.
	for currentChunkIndex, expectedChunkHash := range orderedContentHashes {
		cachedChunkFileName := fmt.Sprintf("chunk_%d.chunk", currentChunkIndex)
		rawInputBytes, fileReadError := os.ReadFile(filepath.Join(stageChunkDir, cachedChunkFileName))
		if fileReadError != nil {
			continue
		}

		destinationFileHandle := filepath.Join(transferCacheDirectory, cachedChunkFileName)
		if os.WriteFile(destinationFileHandle, rawInputBytes, 0644) == nil && fileSyncApp.cachedChunkFileIndex != nil {
			fileSyncApp.cachedChunkFileIndex.AddChunkFileLocation(expectedChunkHash, destinationFileHandle)
		}
	}

	fileSyncApp.scheduleLocalChunkInventoryReport()
}

// Rabindra Neupane
// GetFileSyncStatuses calculates the sync status badge for every tracked file in SQLite.
func (fileSyncApp *App) GetFileSyncStatuses() map[string]string {
	// Assemble a lightweight status map used by the frontend file list.
	currentStateMap := make(map[string]string)
	if fileSyncApp.syncMetadataDatabase == nil {
		return currentStateMap
	}

	// Open conflicts take precedence over ordinary local/synced/modified states.
	conflictedFilesByPath := make(map[string]bool)
	if chunkQueryRows, databaseQueryError := fileSyncApp.syncMetadataDatabase.Query("SELECT DISTINCT file_id FROM conflicts WHERE status = 'open'"); databaseQueryError == nil {
		for chunkQueryRows.Next() {
			var trackedFileIdentifier string
			if chunkQueryRows.Scan(&trackedFileIdentifier) == nil {
				conflictedFilesByPath[trackedFileIdentifier] = true
			}
		}
		_ = chunkQueryRows.Err()
		_ = chunkQueryRows.Close()
	}

	databaseResultRows, databaseQueryError := fileSyncApp.syncMetadataDatabase.Query(`SELECT f.id, COALESCE(f.last_synced_hash, ''), COALESCE(v.content_hash, '')
		FROM files f
		LEFT JOIN file_versions v ON v.file_id = f.id AND v.version_number = f.current_version`)
	if databaseQueryError != nil {
		return currentStateMap
	}

	defer databaseResultRows.Close()

	// Compare each file's current content hash with its last agreed synchronization base.
	for databaseResultRows.Next() {
		var trackedFileID, agreedBaseDigest, fileContentDigest string
		if databaseResultRows.Scan(&trackedFileID, &agreedBaseDigest, &fileContentDigest) != nil {
			continue
		}

		switch {
		case conflictedFilesByPath[trackedFileID]:
			currentStateMap[trackedFileID] = "Conflict"
		case agreedBaseDigest == "":
			currentStateMap[trackedFileID] = "Local only"
		case agreedBaseDigest == fileContentDigest && fileContentDigest != "":
			currentStateMap[trackedFileID] = "Synced"
		default:
			currentStateMap[trackedFileID] = "Modified"
		}
	}

	if databaseResultRows.Err() != nil {
		return currentStateMap
	}

	return currentStateMap
}
