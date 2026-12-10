// Core desktop application orchestration connecting Wails bindings, workspace
// snapshots, chunked and whole-file transfers, peer pulls, and coordinator setup.

package main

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

// App owns the workspace paths, SQLite handle, transfer controls, network
// registry, and background goroutine lifecycle for the desktop session.
type App struct {
	wailsRuntimeContext        context.Context
	syncFolderPath             string
	workspaceChangeWatcher     *fsnotify.Watcher
	chunkStoragePath           string
	rebuiltOutputPath          string
	localMetadataDatabase      *sql.DB
	configuredChunkBytes       atomic.Int64
	autoSyncEnabled            bool
	autoSyncTarget             string
	autoSyncMutex              sync.RWMutex
	pendingFileTimers          map[string]*time.Timer
	fileTimerMutex             sync.Mutex
	outgoingTransferMutex      sync.Mutex
	transferControlMutex       sync.Mutex
	cancelCurrentTransfer      context.CancelFunc
	outgoingTransferPaused     atomic.Bool
	fileProcessingMutex        sync.Mutex
	remoteFileHashes           map[string]string
	localDeviceRegistry        *network.DeviceRegistry
	cachedChunkIndex           *network.ChunkFileIndex
	cancelNetworkServices      context.CancelFunc
	startupReadySignal         chan struct{}
	registrationStartupFailure error
}

// SyncResult summarizes chunk transfer counts, payload byte volume, conflict
// state, and whether the sender's shared synchronization base advanced.
// Author: Rabindra Neupane
type SyncResult struct {
	KeepLocal      bool   `json:"keepLocal,omitempty"`
	BaseUpdated    bool   `json:"baseUpdated"`
	TotalChunks    int    `json:"totalChunks"`
	ChunksSent     int    `json:"chunksSent"`
	ChunkBytesSent int64  `json:"chunkBytesSent"`
	ConflictFile   string `json:"conflictFile,omitempty"`
}

// TransferProgress carries live preparation or upload progress metrics to the
// desktop UI via the "transfer-progress" Wails event channel.
// Author: Rabindra Neupane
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

// NewApp allocates an App instance with its startup synchronization barrier
// ready for Wails lifecycle initialization.
func NewApp() *App {
	return &App{startupReadySignal: make(chan struct{})}
}

// validateWorkspacePath normalizes slash separators on rawInputPath and checks
// that it stays confined inside Synced Files without traversal segments.
func validateWorkspacePath(rawInputPath string) (string, error) {
	slashCleanPath := strings.ReplaceAll(strings.TrimSpace(rawInputPath), "\\", "/")
	return network.ValidateRelativeFilePath(slashCleanPath)
}

// startup initializes workspace folders, opens SQLite, starts the peer HTTP
// server and device registry, attaches the file watcher, and launches maintenance.
// Author: Rabindra Neupane / Nisham Karki / Santosh Tripathee
func (syncAppHost *App) startup(lifecycleCtx context.Context) {
	syncAppHost.wailsRuntimeContext = lifecycleCtx
	if syncAppHost.startupReadySignal != nil {
		defer close(syncAppHost.startupReadySignal)
	}
	syncAppHost.pendingFileTimers = make(map[string]*time.Timer)

	// Honor an optional environment override for initial block granularity.
	if envChunkRaw := strings.TrimSpace(os.Getenv("FILESYNC_CHUNK_SIZE")); envChunkRaw != "" {
		if parsedByteLen, intParseErr := strconv.Atoi(envChunkRaw); intParseErr == nil && parsedByteLen >= 1024 && parsedByteLen <= 16<<20 {
			syncAppHost.configuredChunkBytes.Store(int64(parsedByteLen))
		}
	}

	// Resolve working directory roots for Synced Files, File Chunks, and Reconstructed Files.
	workingRootDir, cwdLookupErr := os.Getwd()
	if cwdLookupErr != nil {
		fmt.Println("Error getting project directory: ", cwdLookupErr)
	}

	syncAppHost.syncFolderPath = filepath.Join(workingRootDir, "Synced Files")
	fmt.Println("Sync folder path:", syncAppHost.syncFolderPath)
	os.MkdirAll(syncAppHost.syncFolderPath, 0755)

	syncAppHost.chunkStoragePath = filepath.Join(workingRootDir, "File Chunks")
	os.MkdirAll(syncAppHost.chunkStoragePath, 0755)
	syncAppHost.cachedChunkIndex = network.NewEmptyChunkFileIndex(syncAppHost.chunkStoragePath)

	syncAppHost.rebuiltOutputPath = filepath.Join(workingRootDir, "Reconstructed Files")
	os.MkdirAll(syncAppHost.rebuiltOutputPath, 0755)

	// Open SQLite metadata store before bringing up peer networking.
	openedSqliteDb, dbInitErr := InitDatabase(syncAppHost.syncFolderPath)
	if dbInitErr != nil {
		syncAppHost.registrationStartupFailure = fmt.Errorf("open metadata database: %w", dbInitErr)
		fmt.Println("Database setup failed:", dbInitErr)
		syncAppHost.emitSystemLog("error", "Startup", syncAppHost.registrationStartupFailure.Error())
		return
	}
	syncAppHost.localMetadataDatabase = openedSqliteDb

	// Start the device registry and bind the in-memory chunk lookup index.
	serviceBaseCtx, cancelServicesFn := context.WithCancel(lifecycleCtx)
	syncAppHost.cancelNetworkServices = cancelServicesFn
	openedRegistryPtr, regOpenErr := network.OpenDeviceRegistry(serviceBaseCtx, openedSqliteDb, workingRootDir, 8080)
	syncAppHost.localDeviceRegistry = openedRegistryPtr
	if openedRegistryPtr != nil {
		openedRegistryPtr.SetChunkFileIndex(syncAppHost.cachedChunkIndex)
	}
	if regOpenErr != nil {
		syncAppHost.registrationStartupFailure = fmt.Errorf("open device registry: %w", regOpenErr)
		fmt.Println("Device registration setup failed:", regOpenErr)
		syncAppHost.emitSystemLog("error", "Startup", "Device registration setup failed: "+regOpenErr.Error())
	}

	// Start filesystem watching, peer HTTP server, index warming, and archive tasks.
	syncAppHost.FileWatcher(syncAppHost.syncFolderPath)
	go network.StartServer(serviceBaseCtx, "8080", syncAppHost.completeIncomingTransfer, syncAppHost.localDeviceRegistry, syncAppHost.scheduleInventoryUpdate, syncAppHost.preparePeerMetadata)
	go syncAppHost.cachedChunkIndex.Warm(serviceBaseCtx)
	go syncAppHost.runArchiveMaintenance(serviceBaseCtx.Done())
	go syncAppHost.prepareArchiveBaseline(serviceBaseCtx)

	syncAppHost.emitSystemLog("info", "Startup", fmt.Sprintf("FileSync ready; watching %s with %d-byte chunks", syncAppHost.syncFolderPath, syncAppHost.effectiveChunkSize()))
}

// shutdown cancels background network services, closes the registry and
// filesystem watcher, and stops any pending file debounce timers.
// Author: Rabindra Neupane
func (syncAppHost *App) shutdown(lifecycleCtx context.Context) {
	if syncAppHost.cancelNetworkServices != nil {
		syncAppHost.cancelNetworkServices()
	}
	if syncAppHost.localDeviceRegistry != nil {
		syncAppHost.localDeviceRegistry.Close()
	}
	if syncAppHost.workspaceChangeWatcher != nil {
		syncAppHost.workspaceChangeWatcher.Close()
	}

	// Cancel all armed debounce timers under fileTimerMutex.
	syncAppHost.fileTimerMutex.Lock()
	for _, armedTimerPtr := range syncAppHost.pendingFileTimers {
		armedTimerPtr.Stop()
	}
	syncAppHost.fileTimerMutex.Unlock()
}

// SyncFile executes an incremental chunk-verified upload of targetRelPath to peerEndpointAddr.
// Author: Rabindra Neupane / Nisham Karki / Santosh Tripathee
func (syncAppHost *App) SyncFile(peerEndpointAddr, targetRelPath string) (*SyncResult, error) {
	return syncAppHost.executePreparedTransfer(peerEndpointAddr, targetRelPath, false)
}

// SendFile executes a whole-file benchmark transfer of targetRelPath to peerEndpointAddr.
// Author: Rabindra Neupane
func (syncAppHost *App) SendFile(peerEndpointAddr string, targetRelPath string) (*SyncResult, error) {
	return syncAppHost.executePreparedTransfer(peerEndpointAddr, targetRelPath, true)
}

// SetTransferPaused toggles pause state for in-flight outgoing chunk workers.
// Author: Rabindra Neupane
func (syncAppHost *App) SetTransferPaused(pauseRequested bool) {
	syncAppHost.outgoingTransferPaused.Store(pauseRequested)
}

// CancelActiveTransfer aborts the active outgoing transfer while leaving any
// already-uploaded chunks reusable on the receiver.
// Author: Rabindra Neupane
func (syncAppHost *App) CancelActiveTransfer() bool {
	syncAppHost.transferControlMutex.Lock()
	activeCancelFn := syncAppHost.cancelCurrentTransfer
	syncAppHost.transferControlMutex.Unlock()

	if activeCancelFn == nil {
		return false
	}
	activeCancelFn()
	return true
}

// awaitTransferResume blocks while outgoingTransferPaused is true, polling every
// 100ms until resumed or callerCancelCtx is cancelled.
// Author: Rabindra Neupane
func (syncAppHost *App) awaitTransferResume(callerCancelCtx context.Context) error {
	for syncAppHost.outgoingTransferPaused.Load() {
		select {
		case <-callerCancelCtx.Done():
			return callerCancelCtx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
	return callerCancelCtx.Err()
}

// emitTransferProgress publishes a TransferProgress event to the Wails UI if active.
// Author: Rabindra Neupane
func (syncAppHost *App) emitTransferProgress(progressPayload TransferProgress) {
	if syncAppHost.wailsRuntimeContext == nil || syncAppHost.wailsRuntimeContext.Value("events") == nil {
		return
	}
	runtime.EventsEmit(syncAppHost.wailsRuntimeContext, "transfer-progress", progressPayload)
}

// executePreparedTransfer prepares a consistent file snapshot, transmits either
// missing chunks or the full file payload, and records transfer metrics.
// Author: Rabindra Neupane / Santosh Tripathee
func (syncAppHost *App) executePreparedTransfer(peerEndpointAddr, targetRelPath string, useWholeFile bool) (finalSyncOut *SyncResult, finalSyncErr error) {
	transferModeTag := "incremental"
	if useWholeFile {
		transferModeTag = "whole-file benchmark"
	}

	syncAppHost.emitSystemLog("info", "Transfer", fmt.Sprintf("Started %s sync of %s to %s", transferModeTag, targetRelPath, peerEndpointAddr))
	defer func() {
		// Emit a final outcome log entry covering success, conflict, keep-local, or failure.
		switch {
		case errors.Is(finalSyncErr, context.Canceled):
			syncAppHost.emitSystemLog("info", "Transfer", fmt.Sprintf("Cancelled %s for %s", transferModeTag, targetRelPath))
		case finalSyncErr != nil:
			syncAppHost.emitSystemLog("error", "Transfer", fmt.Sprintf("%s sync of %s failed: %v", transferModeTag, targetRelPath, finalSyncErr))
		case finalSyncOut == nil:
			return
		case finalSyncOut.ConflictFile != "":
			syncAppHost.emitSystemLog("warn", "Conflict", fmt.Sprintf("Sync of %s preserved both versions as %s", targetRelPath, finalSyncOut.ConflictFile))
		case finalSyncOut.KeepLocal:
			syncAppHost.emitSystemLog("warn", "Transfer", fmt.Sprintf("Peer kept its newer version of %s", targetRelPath))
		default:
			syncAppHost.emitSystemLog("info", "Transfer", fmt.Sprintf("Verified %s: sent %d of %d chunks (%d bytes), base updated: %t", targetRelPath, finalSyncOut.ChunksSent, finalSyncOut.TotalChunks, finalSyncOut.ChunkBytesSent, finalSyncOut.BaseUpdated))
		}
	}()

	// Prevent concurrent outgoing transfers from interleaving state and progress.
	if !syncAppHost.outgoingTransferMutex.TryLock() {
		return nil, fmt.Errorf("another file transfer is already running")
	}
	defer syncAppHost.outgoingTransferMutex.Unlock()

	cleanRelPath, pathValidErr := validateWorkspacePath(targetRelPath)
	if pathValidErr != nil {
		return nil, fmt.Errorf("select a valid file name")
	}
	targetRelPath = cleanRelPath

	// Initialize timing, CPU baseline, and cancellable transfer context.
	startCpuStamp := processCPUTime()
	prepStartStamp := time.Now()
	parentRuntimeCtx := syncAppHost.wailsRuntimeContext
	if parentRuntimeCtx == nil {
		parentRuntimeCtx = context.Background()
	}

	transferCancelCtx, cancelTransferFn := context.WithCancel(parentRuntimeCtx)
	syncAppHost.transferControlMutex.Lock()
	syncAppHost.cancelCurrentTransfer = cancelTransferFn
	syncAppHost.transferControlMutex.Unlock()
	syncAppHost.outgoingTransferPaused.Store(false)
	defer func() {
		cancelTransferFn()
		syncAppHost.transferControlMutex.Lock()
		syncAppHost.cancelCurrentTransfer = nil
		syncAppHost.transferControlMutex.Unlock()
	}()

	// Throttle preparation progress updates while always emitting step transitions.
	var lastEmitStamp time.Time
	lastEmitStage := ""
	reportPrepStep := func(stepLabel string, doneBytes, totalBytes int64) {
		currentStamp := time.Now()
		if stepLabel == lastEmitStage && doneBytes != totalBytes && currentStamp.Sub(lastEmitStamp) < 150*time.Millisecond {
			return
		}
		lastEmitStamp, lastEmitStage = currentStamp, stepLabel
		syncAppHost.emitTransferProgress(TransferProgress{
			FileName: targetRelPath, Address: peerEndpointAddr, Phase: "Preparing",
			PreparationStep: stepLabel, BytesPrepared: doneBytes, TotalBytes: totalBytes,
		})
	}

	reportPrepStep("Waiting for workspace", 0, 0)
	if lockWaitErr := syncAppHost.lockTransferPreparation(transferCancelCtx); lockWaitErr != nil {
		return nil, lockWaitErr
	}

	// Build snapshot under lock, then release fileProcessingMutex before network I/O.
	chunkSliceList, preparedMetaSpec, snapPrepErr := syncAppHost.prepareTransferSnapshot(transferCancelCtx, targetRelPath, reportPrepStep)
	syncAppHost.fileProcessingMutex.Unlock()
	if snapPrepErr != nil {
		return nil, errors.Join(transferCancelCtx.Err(), snapPrepErr)
	}
	if ctxErr := transferCancelCtx.Err(); ctxErr != nil {
		return nil, ctxErr
	}
	if preparedMetaSpec.DeviceID == "" {
		return nil, fmt.Errorf("register this device with a coordinator before sending files")
	}

	// Record outgoing sync performance metrics on exit.
	prepElapsedSpan := time.Since(prepStartStamp)
	netStartStamp := time.Now()
	defer func() {
		syncAppHost.recordSyncPerformance(targetRelPath, useWholeFile, preparedMetaSpec.FileSize, preparedMetaSpec.ChunkSize, len(chunkSliceList),
			metadataSizeBytes(preparedMetaSpec), prepElapsedSpan, netStartStamp, startCpuStamp, finalSyncOut, finalSyncErr)
	}()

	transferOutcome := &SyncResult{TotalChunks: len(chunkSliceList)}
	peerHttpClient := syncAppHost.localDeviceRegistry.TransferHTTPClient()

	// Whole-file benchmark path sends all bytes in a single HTTP upload.
	if useWholeFile {
		wholeFileBuf := make([]byte, 0, preparedMetaSpec.FileSize)
		for _, blockItem := range chunkSliceList {
			if ctxErr := transferCancelCtx.Err(); ctxErr != nil {
				return nil, ctxErr
			}
			wholeFileBuf = append(wholeFileBuf, blockItem.Data...)
		}

		syncAppHost.emitTransferProgress(TransferProgress{FileName: targetRelPath, Address: peerEndpointAddr, Phase: "Sending whole file", TotalChunks: len(chunkSliceList), TotalBytes: preparedMetaSpec.FileSize})
		wholeSendErr := network.SendFile(transferCancelCtx, peerEndpointAddr, preparedMetaSpec, wholeFileBuf, peerHttpClient)
		transferOutcome.ChunksSent, transferOutcome.ChunkBytesSent = len(chunkSliceList), int64(len(wholeFileBuf))
		syncAppHost.emitTransferProgress(TransferProgress{FileName: targetRelPath, Address: peerEndpointAddr, Phase: "Verifying", ChunksSent: transferOutcome.ChunksSent, TotalChunks: len(chunkSliceList), BytesSent: transferOutcome.ChunkBytesSent, TotalBytes: preparedMetaSpec.FileSize})
		return syncAppHost.finishOutgoingSync(targetRelPath, preparedMetaSpec, transferOutcome, wholeSendErr)
	}

	// Incremental path negotiates missing chunk indices, uploads them, then verifies.
	receiverPlan, startPlanErr := network.StartChunkTransfer(transferCancelCtx, peerEndpointAddr, preparedMetaSpec, peerHttpClient)
	if startPlanErr != nil {
		return nil, fmt.Errorf("start incremental sync: %w", startPlanErr)
	}

	syncAppHost.emitTransferProgress(TransferProgress{FileName: targetRelPath, Address: peerEndpointAddr, Phase: "Sending chunks", TotalChunks: len(chunkSliceList), TotalBytes: preparedMetaSpec.FileSize})
	if uploadChunksErr := sendNeededChunks(transferCancelCtx, peerHttpClient, peerEndpointAddr, receiverPlan.TransferID, receiverPlan.NeededChunks, chunkSliceList, transferOutcome, syncAppHost.awaitTransferResume, func(doneCount int, doneBytes int64) {
		syncAppHost.emitTransferProgress(TransferProgress{FileName: targetRelPath, Address: peerEndpointAddr, Phase: "Sending chunks", ChunksSent: doneCount, TotalChunks: len(chunkSliceList), BytesSent: doneBytes, TotalBytes: preparedMetaSpec.FileSize})
	}); uploadChunksErr != nil {
		return nil, uploadChunksErr
	}

	syncAppHost.emitTransferProgress(TransferProgress{FileName: targetRelPath, Address: peerEndpointAddr, Phase: "Verifying", ChunksSent: transferOutcome.ChunksSent, TotalChunks: len(chunkSliceList), BytesSent: transferOutcome.ChunkBytesSent, TotalBytes: preparedMetaSpec.FileSize})
	completeSyncErr := network.CompleteChunkTransfer(transferCancelCtx, peerEndpointAddr, receiverPlan.TransferID, preparedMetaSpec.FileHash, peerHttpClient)
	return syncAppHost.finishOutgoingSync(targetRelPath, preparedMetaSpec, transferOutcome, completeSyncErr)
}

// sendNeededChunks uploads only requestedIndices across up to six concurrent
// workers, honoring pause/cancel hooks and reporting completed byte counts.
// Author: Rabindra Neupane
func sendNeededChunks(
	callerCancelCtx context.Context,
	peerHttpClient *http.Client,
	peerEndpointAddr,
	transferSessionID string,
	requestedIndices []int,
	chunkSliceList []Chunk,
	transferOutcome *SyncResult,
	pauseCheckFn func(context.Context) error,
	progressCallback func(int, int64),
) error {
	if len(requestedIndices) == 0 {
		return nil
	}

	workerPoolSize := min(6, len(requestedIndices))
	workerCancelCtx, cancelWorkersFn := context.WithCancel(callerCancelCtx)
	defer cancelWorkersFn()

	// Enqueue all needed chunk indices for the worker pool.
	chunkIndexQueue := make(chan int, len(requestedIndices))
	for _, neededIdx := range requestedIndices {
		chunkIndexQueue <- neededIdx
	}
	close(chunkIndexQueue)

	var doneChunkCounter atomic.Int64
	var doneByteCounter atomic.Int64
	var capturedUploadErr error
	var uploadErrMutex sync.Mutex
	var workersWaitGroup sync.WaitGroup

	for workerIdx := 0; workerIdx < workerPoolSize; workerIdx++ {
		workersWaitGroup.Add(1)
		go func() {
			defer workersWaitGroup.Done()
			for targetBlockIdx := range chunkIndexQueue {
				if pauseWaitErr := pauseCheckFn(workerCancelCtx); pauseWaitErr != nil {
					uploadErrMutex.Lock()
					if capturedUploadErr == nil {
						capturedUploadErr = pauseWaitErr
						cancelWorkersFn()
					}
					uploadErrMutex.Unlock()
					return
				}
				if workerCancelCtx.Err() != nil {
					return
				}

				blockPayload := chunkSliceList[targetBlockIdx]
				if sendBlockErr := network.SendTransferChunk(workerCancelCtx, peerEndpointAddr, transferSessionID, targetBlockIdx, blockPayload.Data, peerHttpClient); sendBlockErr != nil {
					uploadErrMutex.Lock()
					if capturedUploadErr == nil {
						capturedUploadErr = fmt.Errorf("send chunk %d: %w", targetBlockIdx, sendBlockErr)
						cancelWorkersFn()
					}
					uploadErrMutex.Unlock()
					return
				}

				// Record accepted bytes and throttle UI progress emissions.
				totalDoneChunks := int(doneChunkCounter.Add(1))
				totalDoneBytes := doneByteCounter.Add(int64(len(blockPayload.Data)))
				if progressCallback != nil && (totalDoneChunks == len(requestedIndices) || totalDoneChunks%8 == 0) {
					progressCallback(totalDoneChunks, totalDoneBytes)
				}
			}
		}()
	}

	workersWaitGroup.Wait()
	transferOutcome.ChunksSent = int(doneChunkCounter.Load())
	transferOutcome.ChunkBytesSent = doneByteCounter.Load()
	return capturedUploadErr
}

// finishOutgoingSync maps receiver conflict/keep-local errors into SyncResult
// or advances last_synced_hash when the local file still matches preparedMetaSpec.
// Author: Rabindra Neupane
func (syncAppHost *App) finishOutgoingSync(targetRelPath string, preparedMetaSpec network.FileMetadata, transferOutcome *SyncResult, peerOutcomeErr error) (*SyncResult, error) {
	if peerOutcomeErr != nil {
		var conflictOutcomeErr *network.SyncConflictError
		var keepLocalOutcomeErr *network.KeepLocalError
		switch {
		case errors.As(peerOutcomeErr, &conflictOutcomeErr):
			transferOutcome.ConflictFile = conflictOutcomeErr.ConflictFile
			return transferOutcome, nil
		case errors.As(peerOutcomeErr, &keepLocalOutcomeErr):
			transferOutcome.KeepLocal = true
			return transferOutcome, nil
		default:
			return nil, fmt.Errorf("complete verified sync: %w", peerOutcomeErr)
		}
	}

	// Re-verify local file and DB version under lock before updating base hash.
	syncAppHost.fileProcessingMutex.Lock()
	defer syncAppHost.fileProcessingMutex.Unlock()

	currentDiskHash, diskHashErr := HashFileOnDisk(filepath.Join(syncAppHost.syncFolderPath, targetRelPath))
	if diskHashErr != nil {
		return nil, diskHashErr
	}
	var dbActiveVer int
	if verScanErr := syncAppHost.localMetadataDatabase.QueryRow("SELECT current_version FROM files WHERE id=?", targetRelPath).Scan(&dbActiveVer); verScanErr != nil {
		return nil, verScanErr
	}

	if currentDiskHash == preparedMetaSpec.FileHash && dbActiveVer == preparedMetaSpec.Version {
		if baseUpdateErr := SetBaseHash(syncAppHost.localMetadataDatabase, targetRelPath, preparedMetaSpec.FileHash); baseUpdateErr != nil {
			return nil, fmt.Errorf("receiver verified file but saving sender base failed: %w", baseUpdateErr)
		}
		transferOutcome.BaseUpdated = true
	}

	if _, chunkSizeUpdateErr := syncAppHost.localMetadataDatabase.Exec("UPDATE files SET last_sync_chunk_size = ? WHERE id = ?", preparedMetaSpec.ChunkSize, targetRelPath); chunkSizeUpdateErr != nil {
		return nil, fmt.Errorf("saving last sync chunk size failed: %w", chunkSizeUpdateErr)
	}

	fmt.Printf("Verified sync of %s: %d/%d chunks, %d chunk data bytes (excluding metadata/HTTP)\n", targetRelPath, transferOutcome.ChunksSent, transferOutcome.TotalChunks, transferOutcome.ChunkBytesSent)
	return transferOutcome, nil
}

// buildFileSnapshot prepares and caches a snapshot for targetRelPath without a
// progress callback; caller must hold fileProcessingMutex.
// Author: Rabindra Neupane / Nisham Karki / Santosh Tripathee
func (syncAppHost *App) buildFileSnapshot(targetRelPath string) ([]Chunk, network.FileMetadata, error) {
	return syncAppHost.prepareTransferSnapshot(context.Background(), targetRelPath, nil)
}

// prepareTransferSnapshot reads, hashes, caches, and versions targetRelPath
// while ensuring the file does not change mid-preparation.
// Author: Rabindra Neupane
func (syncAppHost *App) prepareTransferSnapshot(
	callerCancelCtx context.Context,
	targetRelPath string,
	progressStepHook func(string, int64, int64),
) (_ []Chunk, builtMetaSpec network.FileMetadata, prepFailureErr error) {
	if syncAppHost.localMetadataDatabase == nil {
		return nil, builtMetaSpec, fmt.Errorf("file metadata database is unavailable")
	}

	absSourcePath := filepath.Join(syncAppHost.syncFolderPath, targetRelPath)
	if progressStepHook != nil {
		progressStepHook("Waiting for file", 0, 0)
	}
	if waitLockErr := awaitReadableFile(callerCancelCtx, absSourcePath); waitLockErr != nil {
		return nil, builtMetaSpec, waitLockErr
	}

	statBeforeSnap, statBeforeErr := os.Stat(absSourcePath)
	if statBeforeErr != nil {
		return nil, builtMetaSpec, statBeforeErr
	}

	sourceByteTotal := statBeforeSnap.Size()
	blockByteSize := syncAppHost.effectiveChunkSize()
	chunkSliceList, chunkReadErr := readFileChunks(callerCancelCtx, absSourcePath, blockByteSize, func(hashedBytesSoFar int64) {
		if progressStepHook != nil {
			progressStepHook("Hashing file", hashedBytesSoFar, sourceByteTotal)
		}
	})
	if chunkReadErr != nil {
		return nil, builtMetaSpec, chunkReadErr
	}

	// Stage or write local chunks depending on whether progress UI is active.
	var cacheFinalizeFn func(bool) error
	snapshotCommitted := false
	if progressStepHook != nil {
		var cacheStageErr error
		cacheFinalizeFn, cacheStageErr = syncAppHost.stageTransferCache(callerCancelCtx, targetRelPath, chunkSliceList, progressStepHook, sourceByteTotal)
		if cacheStageErr != nil {
			return nil, builtMetaSpec, fmt.Errorf("save local chunks: %w", cacheStageErr)
		}
		defer func() {
			if finalizeErr := cacheFinalizeFn(snapshotCommitted); finalizeErr != nil {
				prepFailureErr = errors.Join(prepFailureErr, fmt.Errorf("finish chunk cache update: %w", finalizeErr))
			}
			if snapshotCommitted {
				syncAppHost.scheduleInventoryUpdate()
			}
		}()
	} else if cacheWriteErr := syncAppHost.writeChunkCache(absSourcePath, chunkSliceList); cacheWriteErr != nil {
		return nil, builtMetaSpec, fmt.Errorf("save local chunks: %w", cacheWriteErr)
	}

	// Reject if the file was modified on disk while chunking/caching ran.
	statAfterSnap, statAfterErr := os.Stat(absSourcePath)
	if statAfterErr != nil {
		return nil, builtMetaSpec, statAfterErr
	}
	if !os.SameFile(statBeforeSnap, statAfterSnap) || statBeforeSnap.Size() != statAfterSnap.Size() || !statBeforeSnap.ModTime().Equal(statAfterSnap.ModTime()) {
		return nil, builtMetaSpec, fmt.Errorf("file changed during preparation; finish saving and try Sync Now again")
	}

	originDeviceID := ""
	if syncAppHost.localDeviceRegistry != nil {
		originDeviceID = syncAppHost.localDeviceRegistry.Status().DeviceID
	}
	if progressStepHook != nil {
		progressStepHook("Recording version", sourceByteTotal, sourceByteTotal)
	}
	if verRecordErr := recordLocalRevision(callerCancelCtx, syncAppHost.localMetadataDatabase, syncAppHost.syncFolderPath, absSourcePath, originDeviceID, chunkSliceList); verRecordErr != nil {
		return nil, builtMetaSpec, fmt.Errorf("record local file version: %w", verRecordErr)
	}

	snapshotCommitted = true
	builtMetaSpec, metaLoadErr := syncAppHost.metadataForSync(callerCancelCtx, targetRelPath, chunkSliceList, blockByteSize)
	if metaLoadErr == nil && cacheFinalizeFn == nil {
		syncAppHost.scheduleInventoryUpdate()
	}
	return chunkSliceList, builtMetaSpec, metaLoadErr
}

// metadataForSync constructs network.FileMetadata from chunkSliceList and
// verifies consistency against the active SQLite revision.
// Author: Rabindra Neupane
func (syncAppHost *App) metadataForSync(callerCancelCtx context.Context, targetRelPath string, chunkSliceList []Chunk, blockByteSize int) (network.FileMetadata, error) {
	outboundMeta := network.FileMetadata{
		FileID:      targetRelPath,
		FileName:    targetRelPath,
		ChunkSize:   int64(blockByteSize),
		ChunkHashes: make([]string, len(chunkSliceList)),
	}

	// Compute total byte size and whole-file SHA-256 from the ordered chunks.
	wholeShaHasher := sha256.New()
	for blockIdx, blockItem := range chunkSliceList {
		if ctxErr := callerCancelCtx.Err(); ctxErr != nil {
			return outboundMeta, ctxErr
		}
		outboundMeta.ChunkHashes[blockIdx] = blockItem.Hash
		outboundMeta.FileSize += int64(len(blockItem.Data))
		wholeShaHasher.Write(blockItem.Data)
	}
	outboundMeta.FileHash = hex.EncodeToString(wholeShaHasher.Sum(nil))

	if syncAppHost.localMetadataDatabase == nil {
		return outboundMeta, fmt.Errorf("file metadata database is unavailable")
	}
	if syncAppHost.localDeviceRegistry != nil {
		outboundMeta.DeviceID = syncAppHost.localDeviceRegistry.Status().DeviceID
	}

	// Query active version row and its recorded chunks inside one transaction.
	sqliteTxHandle, txBeginErr := syncAppHost.localMetadataDatabase.BeginTx(callerCancelCtx, nil)
	if txBeginErr != nil {
		return outboundMeta, txBeginErr
	}
	defer sqliteTxHandle.Rollback()

	var dbVersionRowID, dbRecordedBytes int64
	verScanErr := sqliteTxHandle.QueryRowContext(callerCancelCtx, `SELECT v.id, v.version_number, f.size, COALESCE(f.last_synced_hash, '')
		FROM files f JOIN file_versions v ON v.file_id = f.id AND v.version_number = f.current_version
		WHERE f.id = ? ORDER BY v.id DESC LIMIT 1`, targetRelPath).Scan(&dbVersionRowID, &outboundMeta.Version, &dbRecordedBytes, &outboundMeta.BaseHash)
	switch {
	case verScanErr == sql.ErrNoRows:
		return outboundMeta, fmt.Errorf("file is still being processed; wait a moment and try Sync Now again")
	case verScanErr != nil:
		return outboundMeta, fmt.Errorf("read file version: %w", verScanErr)
	}

	chunkHashRows, rowQueryErr := sqliteTxHandle.QueryContext(callerCancelCtx, "SELECT chunk_index, chunk_hash FROM chunks WHERE file_version_id = ? ORDER BY chunk_index", dbVersionRowID)
	if rowQueryErr != nil {
		return outboundMeta, rowQueryErr
	}
	defer chunkHashRows.Close()

	matchedChunkTotal := 0
	for chunkHashRows.Next() {
		var rowChunkIdx int
		var rowChunkDigest string
		if rowScanErr := chunkHashRows.Scan(&rowChunkIdx, &rowChunkDigest); rowScanErr != nil {
			return outboundMeta, rowScanErr
		}
		if matchedChunkTotal >= len(chunkSliceList) || rowChunkIdx != matchedChunkTotal || rowChunkDigest != chunkSliceList[matchedChunkTotal].Hash {
			return outboundMeta, fmt.Errorf("file version is still being processed; wait a moment and try Sync Now again")
		}
		matchedChunkTotal++
	}
	if cursorIterErr := chunkHashRows.Err(); cursorIterErr != nil {
		return outboundMeta, cursorIterErr
	}
	if matchedChunkTotal != len(chunkSliceList) || dbRecordedBytes != outboundMeta.FileSize {
		return outboundMeta, fmt.Errorf("file version is still being processed; wait a moment and try Sync Now again")
	}
	return outboundMeta, nil
}

// registrationStartupError blocks until startup finishes and returns any fatal
// registry initialization error.
func (syncAppHost *App) registrationStartupError() error {
	if syncAppHost.startupReadySignal != nil {
		<-syncAppHost.startupReadySignal
	}
	if syncAppHost.localDeviceRegistry != nil {
		return nil
	}
	if syncAppHost.registrationStartupFailure != nil {
		return fmt.Errorf("local registration startup failed: %w", syncAppHost.registrationStartupFailure)
	}
	return fmt.Errorf("local registration startup failed: device registry is unavailable")
}

// ConfigureCoordinator switches this device to coordinator mode or enrolls it
// as a client with a remote coordinator using pairingCodeInput.
// Author: Rabindra Neupane
func (syncAppHost *App) ConfigureCoordinator(enableCoordRole bool, peerEndpointAddr string, pairingCodeInput string) error {
	if startupErr := syncAppHost.registrationStartupError(); startupErr != nil {
		return startupErr
	}
	if regConfigErr := syncAppHost.localDeviceRegistry.Configure(enableCoordRole, peerEndpointAddr, pairingCodeInput); regConfigErr != nil {
		syncAppHost.emitSystemLog("error", "Registration", "Role configuration failed: "+regConfigErr.Error())
		return regConfigErr
	}
	if enableCoordRole {
		syncAppHost.emitSystemLog("info", "Registration", "This device started as the coordinator")
	} else {
		syncAppHost.emitSystemLog("info", "Registration", "This device switched to client mode")
	}
	return nil
}

// DisconnectCoordinator pauses coordinator connectivity while keeping saved credentials.
func (syncAppHost *App) DisconnectCoordinator() error {
	if startupErr := syncAppHost.registrationStartupError(); startupErr != nil {
		return startupErr
	}
	if disconnectErr := syncAppHost.localDeviceRegistry.Disconnect(); disconnectErr != nil {
		syncAppHost.emitSystemLog("error", "Registration", "Disconnect failed: "+disconnectErr.Error())
		return disconnectErr
	}
	syncAppHost.emitSystemLog("info", "Registration", "Disconnected from coordinator (registration data kept)")
	return nil
}

// ReconnectCoordinator resumes client connectivity using the stored coordinator address.
func (syncAppHost *App) ReconnectCoordinator() error {
	if startupErr := syncAppHost.registrationStartupError(); startupErr != nil {
		return startupErr
	}
	regStatusSnap := syncAppHost.localDeviceRegistry.Status()
	if regStatusSnap.Coordinator {
		return fmt.Errorf("reconnect is only available in client mode")
	}
	if strings.TrimSpace(regStatusSnap.CoordinatorAddress) == "" {
		return fmt.Errorf("no saved coordinator address to reconnect to")
	}
	if regConfigErr := syncAppHost.localDeviceRegistry.Configure(false, regStatusSnap.CoordinatorAddress, ""); regConfigErr != nil {
		syncAppHost.emitSystemLog("error", "Registration", "Reconnect failed: "+regConfigErr.Error())
		return regConfigErr
	}
	syncAppHost.emitSystemLog("info", "Registration", "Reconnecting to coordinator "+regStatusSnap.CoordinatorAddress)
	return nil
}

// SwitchToClientMode transitions the node to client mode and restores any saved client registration.
func (syncAppHost *App) SwitchToClientMode() error {
	if startupErr := syncAppHost.registrationStartupError(); startupErr != nil {
		return startupErr
	}
	if restoreModeErr := syncAppHost.localDeviceRegistry.RestoreClientOrReset(); restoreModeErr != nil {
		syncAppHost.emitSystemLog("error", "Registration", "Role configuration failed: "+restoreModeErr.Error())
		return restoreModeErr
	}
	syncAppHost.emitSystemLog("info", "Registration", "This device switched to client mode")
	return nil
}

// ForgetCoordinatorRegistration erases stored client certificates, ID, and coordinator address.
func (syncAppHost *App) ForgetCoordinatorRegistration() error {
	if startupErr := syncAppHost.registrationStartupError(); startupErr != nil {
		return startupErr
	}
	if forgetRegErr := syncAppHost.localDeviceRegistry.ForgetClientRegistration(); forgetRegErr != nil {
		return forgetRegErr
	}
	syncAppHost.emitSystemLog("info", "Registration", "Forgot saved coordinator registration data")
	return nil
}

// StartCoordinatorPairing opens a temporary enrollment window on the coordinator.
// Author: Rabindra Neupane
func (syncAppHost *App) StartCoordinatorPairing() (network.PairingStatus, error) {
	if syncAppHost.localDeviceRegistry == nil {
		return network.PairingStatus{}, fmt.Errorf("device registration is unavailable")
	}
	pairingStateSnap, startPairErr := syncAppHost.localDeviceRegistry.StartPairing()
	if startPairErr != nil {
		syncAppHost.emitSystemLog("error", "Pairing", "Could not open pairing window: "+startPairErr.Error())
		return pairingStateSnap, startPairErr
	}
	syncAppHost.emitSystemLog("info", "Pairing", "Secure pairing window opened for two minutes")
	return pairingStateSnap, nil
}

// StopCoordinatorPairing closes the active pairing window while keeping existing peers enrolled.
func (syncAppHost *App) StopCoordinatorPairing() (network.PairingStatus, error) {
	if syncAppHost.localDeviceRegistry == nil {
		return network.PairingStatus{}, fmt.Errorf("device registration is unavailable")
	}
	pairingStateSnap, stopPairErr := syncAppHost.localDeviceRegistry.StopPairing()
	if stopPairErr != nil {
		syncAppHost.emitSystemLog("error", "Pairing", "Could not close pairing window: "+stopPairErr.Error())
		return pairingStateSnap, stopPairErr
	}
	syncAppHost.emitSystemLog("info", "Pairing", "Secure pairing window stopped by coordinator")
	return pairingStateSnap, nil
}

// StopCoordinator terminates the active coordinator session on this device.
func (syncAppHost *App) StopCoordinator() error {
	if startupErr := syncAppHost.registrationStartupError(); startupErr != nil {
		return startupErr
	}
	if stopCoordErr := syncAppHost.localDeviceRegistry.StopCoordinator(); stopCoordErr != nil {
		syncAppHost.emitSystemLog("error", "Registration", "Could not stop coordinator: "+stopCoordErr.Error())
		return stopCoordErr
	}
	syncAppHost.emitSystemLog("info", "Registration", "Coordinator session ended")
	return nil
}

// SetCoordinatorOptions updates coordinator display name, LAN discoverability, and pairing timer.
func (syncAppHost *App) SetCoordinatorOptions(customNodeTitle string, allowLanBeacon bool, pairingWindowMins int) error {
	if startupErr := syncAppHost.registrationStartupError(); startupErr != nil {
		return startupErr
	}
	if saveOptsErr := syncAppHost.localDeviceRegistry.SetCoordinatorOptions(customNodeTitle, allowLanBeacon, pairingWindowMins); saveOptsErr != nil {
		syncAppHost.emitSystemLog("error", "Registration", "Could not save coordinator options: "+saveOptsErr.Error())
		return saveOptsErr
	}
	syncAppHost.emitSystemLog("info", "Registration", fmt.Sprintf("Updated coordinator options (discoverable=%v, timer=%d min)", allowLanBeacon, pairingWindowMins))
	return nil
}

// GetCoordinatorPairingStatus returns the current coordinator pairing window status.
// Author: Rabindra Neupane
func (syncAppHost *App) GetCoordinatorPairingStatus() (network.PairingStatus, error) {
	if syncAppHost.localDeviceRegistry == nil {
		return network.PairingStatus{}, fmt.Errorf("device registration is unavailable")
	}
	return syncAppHost.localDeviceRegistry.GetPairingStatus(), nil
}

// RemoveRegisteredDevice revokes a paired client's certificate and token on the coordinator.
// Author: Rabindra Neupane
func (syncAppHost *App) RemoveRegisteredDevice(targetDeviceID string) error {
	if syncAppHost.localDeviceRegistry == nil {
		return fmt.Errorf("device registration is unavailable")
	}
	if revokePeerErr := syncAppHost.localDeviceRegistry.RevokeDevice(targetDeviceID); revokePeerErr != nil {
		syncAppHost.emitSystemLog("error", "Registration", "Device revocation failed: "+revokePeerErr.Error())
		return revokePeerErr
	}
	syncAppHost.emitSystemLog("warn", "Registration", "A registered device was revoked")
	return nil
}

// GetRegistrationStatus returns the local node's registration state.
// Author: Rabindra Neupane
func (syncAppHost *App) GetRegistrationStatus() (network.RegistrationStatus, error) {
	if startupErr := syncAppHost.registrationStartupError(); startupErr != nil {
		return network.RegistrationStatus{}, startupErr
	}
	return syncAppHost.localDeviceRegistry.Status(), nil
}

// GetRegisteredDevices returns all online and offline devices tracked by the coordinator.
// Author: Rabindra Neupane
func (syncAppHost *App) GetRegisteredDevices() ([]network.Device, error) {
	if startupErr := syncAppHost.registrationStartupError(); startupErr != nil {
		return nil, startupErr
	}
	return syncAppHost.localDeviceRegistry.Devices()
}

// DiscoverDevices scans the local subnet for FileSync peers.
// Author: Rabindra Neupane
func (syncAppHost *App) DiscoverDevices() []network.Device {
	foundPeerList := network.DiscoverDevices()
	syncAppHost.emitSystemLog("info", "Discovery", fmt.Sprintf("LAN discovery found %d FileSync device(s)", len(foundPeerList)))
	return foundPeerList
}

// completeIncomingTransfer applies a verified incoming transfer and logs failures to the UI.
// Author: Rabindra Neupane / Nisham Karki
func (syncAppHost *App) completeIncomingTransfer(inboundMeta network.FileMetadata, transferStageRoot string, inboundStats network.ReceivedTransferStats) error {
	applyResultErr := syncAppHost.applyIncomingTransfer(inboundMeta, transferStageRoot, inboundStats)
	if applyResultErr != nil {
		syncAppHost.emitSystemLog("error", "Receiver", fmt.Sprintf("Incoming %s could not be applied: %v", inboundMeta.FileName, applyResultErr))
	}
	return applyResultErr
}

// SetAutoSync enables or disables automatic background synchronization for targetPeerSpec.
// Author: Rabindra Neupane
func (syncAppHost *App) SetAutoSync(enableAutoFlag bool, targetPeerSpec string) {
	syncAppHost.autoSyncMutex.Lock()
	syncAppHost.autoSyncEnabled = enableAutoFlag
	syncAppHost.autoSyncTarget = strings.TrimSpace(targetPeerSpec)
	syncAppHost.autoSyncMutex.Unlock()

	if enableAutoFlag {
		syncAppHost.emitSystemLog("info", "Auto-Sync", "Automatic sync enabled")
	} else {
		syncAppHost.emitSystemLog("info", "Auto-Sync", "Automatic sync disabled")
	}
}

// GetAutoSync reports whether automatic synchronization on local edits is enabled.
// Author: Rabindra Neupane
func (syncAppHost *App) GetAutoSync() bool {
	syncAppHost.autoSyncMutex.RLock()
	defer syncAppHost.autoSyncMutex.RUnlock()
	return syncAppHost.autoSyncEnabled
}

// syncWatchedFile pushes a debounced local file change to the configured peer or all online peers.
// Author: Rabindra Neupane
func (syncAppHost *App) syncWatchedFile(targetRelPath string) {
	syncAppHost.autoSyncMutex.RLock()
	autoSyncActive := syncAppHost.autoSyncEnabled
	configuredTarget := syncAppHost.autoSyncTarget
	syncAppHost.autoSyncMutex.RUnlock()

	if !autoSyncActive || syncAppHost.localDeviceRegistry == nil || !syncAppHost.localDeviceRegistry.Status().Registered {
		return
	}

	var peerAddrTargets []string
	if configuredTarget == "" || configuredTarget == "all" {
		registeredPeers, peerListErr := syncAppHost.localDeviceRegistry.Devices()
		if peerListErr != nil {
			return
		}
		ownDeviceID := syncAppHost.localDeviceRegistry.Status().DeviceID
		for _, peerRecord := range registeredPeers {
			if peerRecord.DeviceOnline && peerRecord.DeviceID != ownDeviceID {
				peerAddrTargets = append(peerAddrTargets, net.JoinHostPort(peerRecord.DeviceIP, strconv.Itoa(peerRecord.DevicePort)))
			}
		}
	} else {
		peerAddrTargets = []string{configuredTarget}
	}

	for _, peerAddr := range peerAddrTargets {
		syncOutcome, pushErr := syncAppHost.SyncFile(peerAddr, targetRelPath)
		if syncAppHost.wailsRuntimeContext != nil && syncAppHost.wailsRuntimeContext.Value("events") != nil {
			switch {
			case pushErr != nil:
				runtime.EventsEmit(syncAppHost.wailsRuntimeContext, "auto-sync-result", fmt.Sprintf("Auto-sync %s to %s failed: %v", targetRelPath, peerAddr, pushErr))
			case syncOutcome.ConflictFile != "":
				runtime.EventsEmit(syncAppHost.wailsRuntimeContext, "auto-sync-result", fmt.Sprintf("Auto-sync %s to %s: conflict (%s)", targetRelPath, peerAddr, syncOutcome.ConflictFile))
			case syncOutcome.KeepLocal:
				runtime.EventsEmit(syncAppHost.wailsRuntimeContext, "auto-sync-result", fmt.Sprintf("Auto-sync %s to %s: peer has newer version", targetRelPath, peerAddr))
			default:
				runtime.EventsEmit(syncAppHost.wailsRuntimeContext, "auto-sync-result", fmt.Sprintf("Auto-sync %s to %s: %d/%d chunks (%d bytes)", targetRelPath, peerAddr, syncOutcome.ChunksSent, syncOutcome.TotalChunks, syncOutcome.ChunkBytesSent))
			}
		}
	}
}

// preparePeerMetadata snapshots targetRelPath under lock when a peer requests a pull.
// Author: Rabindra Neupane
func (syncAppHost *App) preparePeerMetadata(targetRelPath string) (network.FileMetadata, error) {
	cleanRelPath, pathValidErr := validateWorkspacePath(targetRelPath)
	if pathValidErr != nil {
		return network.FileMetadata{}, fmt.Errorf("invalid file name")
	}

	syncAppHost.fileProcessingMutex.Lock()
	defer syncAppHost.fileProcessingMutex.Unlock()
	_, builtMetaSpec, snapErr := syncAppHost.buildFileSnapshot(cleanRelPath)
	return builtMetaSpec, snapErr
}

// PullFile fetches missing chunks for targetRelPath from peerEndpointAddr,
// applies the verified file locally, and caches downloaded chunks.
// Author: Rabindra Neupane
func (syncAppHost *App) PullFile(peerEndpointAddr string, targetRelPath string) (*SyncResult, error) {
	if !syncAppHost.outgoingTransferMutex.TryLock() {
		return nil, fmt.Errorf("another file transfer is already running")
	}
	defer syncAppHost.outgoingTransferMutex.Unlock()

	cleanRelPath, pathValidErr := validateWorkspacePath(targetRelPath)
	if pathValidErr != nil {
		return nil, fmt.Errorf("select a valid file name")
	}
	targetRelPath = cleanRelPath

	callBaseCtx := syncAppHost.wailsRuntimeContext
	if callBaseCtx == nil {
		callBaseCtx = context.Background()
	}

	peerHttpClient := syncAppHost.localDeviceRegistry.TransferHTTPClient()
	chunkHttpClient := syncAppHost.localDeviceRegistry.ChunkRetrievalHTTPClient()

	remoteMetaSpec, metaFetchErr := network.FetchFileMetadata(callBaseCtx, peerEndpointAddr, targetRelPath, peerHttpClient)
	if metaFetchErr != nil {
		return nil, fmt.Errorf("fetch peer metadata: %w", metaFetchErr)
	}

	// Stage pulled chunks inside an isolated temporary directory under .transfers.
	transfersTempRoot := filepath.Join(syncAppHost.chunkStoragePath, ".transfers")
	if dirEnsureErr := os.MkdirAll(transfersTempRoot, 0755); dirEnsureErr != nil {
		return nil, dirEnsureErr
	}
	safeTempPrefix := strings.NewReplacer("/", "_", "\\", "_", "*", "_").Replace(targetRelPath)
	pullStageRoot, stageMkdirErr := os.MkdirTemp(transfersTempRoot, safeTempPrefix+"-pull-")
	if stageMkdirErr != nil {
		return nil, stageMkdirErr
	}
	defer os.RemoveAll(pullStageRoot)

	stagedFileDir := filepath.Join(pullStageRoot, filepath.FromSlash(targetRelPath))
	if dirEnsureErr := os.MkdirAll(stagedFileDir, 0755); dirEnsureErr != nil {
		return nil, dirEnsureErr
	}

	// Reuse matching local cached chunks or download missing blocks from peer/registry.
	pullOutcome := &SyncResult{TotalChunks: len(remoteMetaSpec.ChunkHashes)}
	for blockIdx, wantedHexDigest := range remoteMetaSpec.ChunkHashes {
		blockFileName := fmt.Sprintf("chunk_%d.chunk", blockIdx)
		localCachePath := filepath.Join(syncAppHost.chunkStoragePath, targetRelPath, blockFileName)
		stagedBlockPath := filepath.Join(stagedFileDir, blockFileName)

		if cachedBytes, readCacheErr := os.ReadFile(localCachePath); readCacheErr == nil {
			cachedShaBytes := sha256.Sum256(cachedBytes)
			if hex.EncodeToString(cachedShaBytes[:]) == wantedHexDigest && os.WriteFile(stagedBlockPath, cachedBytes, 0644) == nil {
				continue
			}
		}

		downloadedBlock, fetchBlockErr := network.FetchChunkFromAddress(callBaseCtx, peerEndpointAddr, wantedHexDigest, chunkHttpClient)
		if fetchBlockErr != nil && syncAppHost.localDeviceRegistry != nil && syncAppHost.localDeviceRegistry.Status().Registered {
			if fallbackData, _, fallbackErr := syncAppHost.localDeviceRegistry.RetrieveChunk(callBaseCtx, wantedHexDigest); fallbackErr == nil {
				downloadedBlock = fallbackData
				fetchBlockErr = nil
			}
		}
		if fetchBlockErr != nil {
			return nil, fmt.Errorf("pull chunk %d: %w", blockIdx, fetchBlockErr)
		}
		if writeBlockErr := os.WriteFile(stagedBlockPath, downloadedBlock, 0644); writeBlockErr != nil {
			return nil, writeBlockErr
		}

		pullOutcome.ChunksSent++
		pullOutcome.ChunkBytesSent += int64(len(downloadedBlock))
	}

	// Apply the pulled file through standard conflict and atomic replacement logic.
	receiptStats := network.ReceivedTransferStats{ChunksReceived: pullOutcome.ChunksSent, BytesReceived: pullOutcome.ChunkBytesSent}
	if applyPullErr := syncAppHost.applyIncomingTransfer(remoteMetaSpec, pullStageRoot, receiptStats); applyPullErr != nil {
		var conflictOutcomeErr *network.SyncConflictError
		var keepLocalOutcomeErr *network.KeepLocalError
		switch {
		case errors.As(applyPullErr, &conflictOutcomeErr):
			pullOutcome.ConflictFile = conflictOutcomeErr.ConflictFile
			return pullOutcome, nil
		case errors.As(applyPullErr, &keepLocalOutcomeErr):
			pullOutcome.KeepLocal = true
			return pullOutcome, nil
		default:
			return nil, fmt.Errorf("apply pulled file: %w", applyPullErr)
		}
	}

	syncAppHost.cachePulledChunks(targetRelPath, stagedFileDir, remoteMetaSpec.ChunkHashes)
	pullOutcome.BaseUpdated = true
	syncAppHost.emitSystemLog("info", "Peer Pull", fmt.Sprintf("Fetched and verified %s: downloaded %d of %d chunks (%d bytes)", targetRelPath, pullOutcome.ChunksSent, pullOutcome.TotalChunks, pullOutcome.ChunkBytesSent))
	return pullOutcome, nil
}

// cachePulledChunks installs accepted pulled chunks into the per-file local
// cache and updates the in-memory index and coordinator inventory.
func (syncAppHost *App) cachePulledChunks(targetRelPath, stagedFileDir string, orderedDigests []string) {
	perFileCacheDir := filepath.Join(syncAppHost.chunkStoragePath, targetRelPath)
	if os.MkdirAll(perFileCacheDir, 0755) != nil {
		return
	}

	for blockIdx, wantedHexDigest := range orderedDigests {
		blockFileName := fmt.Sprintf("chunk_%d.chunk", blockIdx)
		stagedBytes, readStageErr := os.ReadFile(filepath.Join(stagedFileDir, blockFileName))
		if readStageErr != nil {
			continue
		}
		destBlockPath := filepath.Join(perFileCacheDir, blockFileName)
		if os.WriteFile(destBlockPath, stagedBytes, 0644) == nil && syncAppHost.cachedChunkIndex != nil {
			syncAppHost.cachedChunkIndex.Add(wantedHexDigest, destBlockPath)
		}
	}
	syncAppHost.scheduleInventoryUpdate()
}

// GetFileSyncStatuses returns a map from workspace file ID to UI badge state
// ("Conflict", "Local only", "Synced", or "Modified").
// Author: Rabindra Neupane
func (syncAppHost *App) GetFileSyncStatuses() map[string]string {
	statusBadgeMap := make(map[string]string)
	if syncAppHost.localMetadataDatabase == nil {
		return statusBadgeMap
	}

	// Collect files with open conflicts first because conflict overrides sync state.
	openConflictSet := make(map[string]bool)
	if conflictRows, conflictQueryErr := syncAppHost.localMetadataDatabase.Query("SELECT DISTINCT file_id FROM conflicts WHERE status = 'open'"); conflictQueryErr == nil {
		for conflictRows.Next() {
			var conflictFileID string
			if conflictRows.Scan(&conflictFileID) == nil {
				openConflictSet[conflictFileID] = true
			}
		}
		_ = conflictRows.Err()
		_ = conflictRows.Close()
	}

	statusRows, statusQueryErr := syncAppHost.localMetadataDatabase.Query(`SELECT f.id, COALESCE(f.last_synced_hash, ''), COALESCE(v.content_hash, '')
		FROM files f
		LEFT JOIN file_versions v ON v.file_id = f.id AND v.version_number = f.current_version`)
	if statusQueryErr != nil {
		return statusBadgeMap
	}
	defer statusRows.Close()

	for statusRows.Next() {
		var rowFileID, rowBaseHash, rowContentHash string
		if statusRows.Scan(&rowFileID, &rowBaseHash, &rowContentHash) != nil {
			continue
		}

		switch {
		case openConflictSet[rowFileID]:
			statusBadgeMap[rowFileID] = "Conflict"
		case rowBaseHash == "":
			statusBadgeMap[rowFileID] = "Local only"
		case rowBaseHash == rowContentHash && rowContentHash != "":
			statusBadgeMap[rowFileID] = "Synced"
		default:
			statusBadgeMap[rowFileID] = "Modified"
		}
	}
	if statusRows.Err() != nil {
		return statusBadgeMap
	}
	return statusBadgeMap
}
