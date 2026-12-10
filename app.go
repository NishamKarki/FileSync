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
	ctx                    context.Context
	syncFolderPath         string            // Workspace folder watched for changes.
	fileWatcher            *fsnotify.Watcher // Reports file changes to the backend.
	chunkStoragePath       string            // Local cache for file chunks.
	reconstructedFilesPath string
	db                     *sql.DB
	chunkSize              int                    // Active fixed chunk size in bytes (defaults to 4 KiB)
	autoSyncEnabled        bool                   // When true, file watcher pushes changes automatically
	autoSyncTarget         string                 // Peer address or "all" for automatic sync
	autoSyncMutex          sync.RWMutex           // Protects autoSyncEnabled and autoSyncTarget
	fileTimers             map[string]*time.Timer // Wait for edits to settle before processing a file.
	timerMutex             sync.Mutex             // Protects timers shared by watcher callbacks.
	transferMutex          sync.Mutex             // Prevent overlapping outgoing transfers from this app.
	transferControlMutex   sync.Mutex             // Protects the active outgoing transfer cancellation function.
	activeTransferCancel   context.CancelFunc     // Cancels the current outgoing transfer when requested by the workspace.
	transferPaused         atomic.Bool            // Pauses chunk workers between requests without discarding completed chunks.
	fileProcessingMutex    sync.Mutex             // Serialize watcher processing with remote apply.
	remoteFileHashes       map[string]string      // Verified remote contents, guarded by fileProcessingMutex.
	deviceRegistry         *network.DeviceRegistry
	chunkIndex             *network.ChunkFileIndex
	networkCancel          context.CancelFunc
	startupDone            chan struct{} // Releases registration calls once startup finishes.
	registrationInitError  error         // Records why the local registry could not start.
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
func (app *App) SyncFile(address, fileName string) (*SyncResult, error) {
	// Start the normal incremental transfer workflow.
	return app.sendPreparedFile(address, fileName, false)
}

// validateSyncedRelativePath validates and normalizes a relative path inside Synced Files.
func validateSyncedRelativePath(rawPath string) (string, error) {
	// Accept Windows separators and pass one path format to the shared validator.
	normalized := strings.ReplaceAll(strings.TrimSpace(rawPath), "\\", "/")
	return network.ValidateRelativeFilePath(normalized)
}

// Rabindra Neupane
// sendPreparedFile prepares one stable snapshot and runs incremental or benchmark transfer.
// Both modes use Santosh's conflict metadata and verified acknowledgements.
func (app *App) sendPreparedFile(address, fileName string, whole bool) (syncResult *SyncResult, syncError error) {
	// Record one start and one outcome entry instead of logging thousands of individual chunks.
	transferMode := "incremental"
	if whole {
		transferMode = "whole-file benchmark"
	}

	app.emitSystemLog("info", "Transfer", fmt.Sprintf("Started %s sync of %s to %s", transferMode, fileName, address))
	defer func() {
		// Tell Live Activity how the send ended, including cancellations and conflicts.
		if errors.Is(syncError, context.Canceled) {
			app.emitSystemLog("info", "Transfer", fmt.Sprintf("Cancelled %s for %s", transferMode, fileName))
			return
		}

		if syncError != nil {
			app.emitSystemLog("error", "Transfer", fmt.Sprintf("%s sync of %s failed: %v", transferMode, fileName, syncError))
			return
		}

		if syncResult == nil {
			return
		}

		if syncResult.ConflictFile != "" {
			app.emitSystemLog("warn", "Conflict", fmt.Sprintf("Sync of %s preserved both versions as %s", fileName, syncResult.ConflictFile))
			return
		}

		if syncResult.KeepLocal {
			app.emitSystemLog("warn", "Transfer", fmt.Sprintf("Peer kept its newer version of %s", fileName))
			return
		}

		app.emitSystemLog("info", "Transfer", fmt.Sprintf("Verified %s: sent %d of %d chunks (%d bytes), base updated: %t", fileName, syncResult.ChunksSent, syncResult.TotalChunks, syncResult.ChunkBytesSent, syncResult.BaseUpdated))
	}()

	// Lock transfer work so two outgoing syncs cannot mix progress and state.
	if !app.transferMutex.TryLock() {
		return nil, fmt.Errorf("another file transfer is already running")
	}

	defer app.transferMutex.Unlock()

	// Validate the workspace path before opening the file.
	cleanRelPath, pathError := validateSyncedRelativePath(fileName)
	if pathError != nil {
		return nil, fmt.Errorf("select a valid file name")
	}

	fileName = cleanRelPath

	// Santosh Tripathee: start measuring the complete synchronization workflow.
	cpuTimeAtStart := processCPUTime()
	prepareStart := time.Now()
	parentContext := app.ctx
	if parentContext == nil {
		parentContext = context.Background()
	}

	// Register cancellation before waiting for the workspace or reading the file.
	requestContext, cancelTransfer := context.WithCancel(parentContext)
	app.transferControlMutex.Lock()
	app.activeTransferCancel = cancelTransfer
	app.transferControlMutex.Unlock()
	app.transferPaused.Store(false)
	defer func() {
		// Release the current control handle after this transfer has completely stopped.
		cancelTransfer()
		app.transferControlMutex.Lock()
		app.activeTransferCancel = nil
		app.transferControlMutex.Unlock()
	}()

	var lastPreparationUpdate time.Time
	lastPreparationStep := ""
	reportPreparation := func(step string, preparedBytes, totalBytes int64) {
		// Limit frequent events but show each new stage and its final byte count.
		now := time.Now()
		if step == lastPreparationStep && preparedBytes != totalBytes && now.Sub(lastPreparationUpdate) < 150*time.Millisecond {
			return
		}

		lastPreparationUpdate, lastPreparationStep = now, step
		app.emitTransferProgress(TransferProgress{FileName: fileName, Address: address, Phase: "Preparing",
			PreparationStep: step, BytesPrepared: preparedBytes, TotalBytes: totalBytes})
	}

	reportPreparation("Waiting for workspace", 0, 0)

	// Let Cancel interrupt the wait if the watcher is already processing a file.
	if err := app.lockTransferPreparation(requestContext); err != nil {
		return nil, err
	}

	// Release the processing lock before network I/O to allow reverse transfers.
	chunks, metadata, filePreparationError := app.prepareFileForSyncContext(requestContext, fileName, reportPreparation)
	app.fileProcessingMutex.Unlock()
	if filePreparationError != nil {
		return nil, errors.Join(requestContext.Err(), filePreparationError)
	}

	// Check for cancellation again before opening a connection to the peer.
	if err := requestContext.Err(); err != nil {
		return nil, err
	}

	if metadata.DeviceID == "" {
		return nil, fmt.Errorf("register this device with a coordinator before sending files")
	}

	// Santosh Tripathee: record metrics after every completed or failed network transfer.
	prepareTime := time.Since(prepareStart)
	transferStart := time.Now()
	defer func() {
		app.recordSyncPerformance(fileName, whole, metadata.FileSize, metadata.ChunkSize, len(chunks),
			metadataSizeBytes(metadata), prepareTime, transferStart, cpuTimeAtStart, syncResult, syncError)
	}()

	result := &SyncResult{TotalChunks: len(chunks)}

	// Use the registry's authenticated client for all requests in the send.
	transferClient := app.deviceRegistry.TransferHTTPClient()
	if whole {
		// Build the benchmark payload only after the cancellable context is ready.
		data := make([]byte, 0, metadata.FileSize)
		for _, chunk := range chunks {
			if err := requestContext.Err(); err != nil {
				return nil, err
			}
			data = append(data, chunk.Data...)
		}

		app.emitTransferProgress(TransferProgress{FileName: fileName, Address: address, Phase: "Sending whole file", TotalChunks: len(chunks), TotalBytes: metadata.FileSize})

		// Send the entire snapshot as the benchmark comparison.
		fileSendingError := network.SendFile(requestContext, address, metadata, data, transferClient)
		result.ChunksSent, result.ChunkBytesSent = len(chunks), int64(len(data))
		app.emitTransferProgress(TransferProgress{FileName: fileName, Address: address, Phase: "Verifying", ChunksSent: result.ChunksSent, TotalChunks: len(chunks), BytesSent: result.ChunkBytesSent, TotalBytes: metadata.FileSize})
		return app.finishOutgoingSync(fileName, metadata, result, fileSendingError)
	}

	// Ask the receiver which content blocks are missing before uploads begin.
	transferPlan, transferStartError := network.StartChunkTransfer(requestContext, address, metadata, transferClient)
	if transferStartError != nil {
		return nil, fmt.Errorf("start incremental sync: %w", transferStartError)
	}

	app.emitTransferProgress(TransferProgress{FileName: fileName, Address: address, Phase: "Sending chunks", TotalChunks: len(chunks), TotalBytes: metadata.FileSize})
	if chunkSendingError := sendNeededChunks(requestContext, transferClient, address, transferPlan.TransferID, transferPlan.NeededChunks, chunks, result, app.waitForTransferResume, func(sentChunks int, sentBytes int64) {
		// Emit bounded real progress from completed chunk uploads.
		app.emitTransferProgress(TransferProgress{FileName: fileName, Address: address, Phase: "Sending chunks", ChunksSent: sentChunks, TotalChunks: len(chunks), BytesSent: sentBytes, TotalBytes: metadata.FileSize})
	}); chunkSendingError != nil {
		return nil, chunkSendingError
	}

	// Even an unchanged or empty file needs explicit receiver verification.
	app.emitTransferProgress(TransferProgress{FileName: fileName, Address: address, Phase: "Verifying", ChunksSent: result.ChunksSent, TotalChunks: len(chunks), BytesSent: result.ChunkBytesSent, TotalBytes: metadata.FileSize})
	transferCompletionError := network.CompleteChunkTransfer(requestContext, address, transferPlan.TransferID, metadata.FileHash, transferClient)
	return app.finishOutgoingSync(fileName, metadata, result, transferCompletionError)
}

// Rabindra Neupane
// sendNeededChunks uploads missing chunks using a small worker pool so large files reuse connections cleanly.
func sendNeededChunks(requestContext context.Context, transferClient *http.Client, address, transferID string, needed []int, chunks []Chunk, result *SyncResult, waitForResume func(context.Context) error, reportProgress func(int, int64)) error {
	// Skip uploading when the receiver already has every chunk.
	if len(needed) == 0 {
		return nil
	}

	// Limit parallel workers so large files reuse open connections cleanly.
	workerCount := 6
	if len(needed) < workerCount {
		workerCount = len(needed)
	}

	// Stop remaining workers right away if one chunk upload fails.
	uploadContext, cancelUploads := context.WithCancel(requestContext)
	defer cancelUploads()

	// Put every needed chunk index into the work channel.
	chunkJobs := make(chan int, len(needed))
	for _, chunkIndex := range needed {
		chunkJobs <- chunkIndex
	}

	close(chunkJobs)

	var sentChunkCount atomic.Int64
	var sentChunkBytes atomic.Int64
	var firstUploadError error
	var errorMutex sync.Mutex
	var uploadWaitGroup sync.WaitGroup

	// Start upload workers that share the pooled HTTP client.
	for workerIndex := 0; workerIndex < workerCount; workerIndex++ {
		uploadWaitGroup.Add(1)
		go func() {
			defer uploadWaitGroup.Done()

			// Take one chunk at a time per worker so cancellation can stop the remaining jobs.
			for chunkIndex := range chunkJobs {
				// Pause safely between chunk requests while retaining prior completed uploads.
				if pauseError := waitForResume(uploadContext); pauseError != nil {
					errorMutex.Lock()
					if firstUploadError == nil {
						firstUploadError = pauseError
						cancelUploads()
					}
					errorMutex.Unlock()
					return
				}

				if uploadContext.Err() != nil {
					return
				}

				// Read the requested block from the snapshot and keep the first upload error.
				chunk := chunks[chunkIndex]
				if chunkSendError := network.SendTransferChunk(uploadContext, address, transferID, chunkIndex, chunk.Data, transferClient); chunkSendError != nil {
					errorMutex.Lock()
					if firstUploadError == nil {
						firstUploadError = fmt.Errorf("send chunk %d: %w", chunkIndex, chunkSendError)
						cancelUploads()
					}
					errorMutex.Unlock()
					return
				}

				// Count bytes only after the receiver accepts the block.
				completedChunks := int(sentChunkCount.Add(1))
				completedBytes := sentChunkBytes.Add(int64(len(chunk.Data)))

				// Limit UI events while always reporting the final completed chunk.
				if reportProgress != nil && (completedChunks == len(needed) || completedChunks%8 == 0) {
					reportProgress(completedChunks, completedBytes)
				}
			}
		}()
	}

	// Wait for all workers before returning the final totals and error.
	uploadWaitGroup.Wait()
	result.ChunksSent = int(sentChunkCount.Load())
	result.ChunkBytesSent = sentChunkBytes.Load()
	return firstUploadError
}

// Rabindra Neupane
// SetTransferPaused pauses or resumes chunk uploads for the active outgoing transfer.
func (app *App) SetTransferPaused(paused bool) {
	// Store the requested state atomically so every worker sees it before its next chunk.
	app.transferPaused.Store(paused)
}

// Rabindra Neupane
// CancelActiveTransfer stops the current outgoing transfer and keeps completed chunks reusable.
func (app *App) CancelActiveTransfer() bool {
	// Read the current cancellation function under the control mutex.
	app.transferControlMutex.Lock()
	cancelTransfer := app.activeTransferCancel
	app.transferControlMutex.Unlock()

	// Report whether there was an active transfer to stop.
	if cancelTransfer == nil {
		return false
	}

	// Cancel all request and chunk-worker contexts for this transfer.
	cancelTransfer()
	return true
}

// Rabindra Neupane
// waitForTransferResume yields until the user resumes or cancels the active transfer.
func (app *App) waitForTransferResume(ctx context.Context) error {
	for app.transferPaused.Load() {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
	return ctx.Err()
}

// Rabindra Neupane
// emitTransferProgress publishes transfer progress events when a Wails runtime context is present.
func (app *App) emitTransferProgress(progress TransferProgress) {
	if app.ctx == nil || app.ctx.Value("events") == nil {
		return
	}

	runtime.EventsEmit(app.ctx, "transfer-progress", progress)
}

// Rabindra Neupane
// finishOutgoingSync translates receiver outcomes into SyncResult and advances the shared base
// only when the local workspace still matches the verified snapshot.
func (app *App) finishOutgoingSync(fileName string, meta network.FileMetadata, res *SyncResult, transferErr error) (*SyncResult, error) {
	// Translate receiver conflict and keep-local outcomes into normal SyncResult states.
	if transferErr != nil {
		var conflictErr *network.SyncConflictError
		var keepErr *network.KeepLocalError
		switch {
		case errors.As(transferErr, &conflictErr):
			res.ConflictFile = conflictErr.ConflictFile
			return res, nil
		case errors.As(transferErr, &keepErr):
			res.KeepLocal = true
			return res, nil
		default:
			return nil, fmt.Errorf("complete verified sync: %w", transferErr)
		}
	}

	// Recheck the local workspace before advancing the shared synchronization base.
	app.fileProcessingMutex.Lock()
	defer app.fileProcessingMutex.Unlock()

	diskHash, err := HashFileOnDisk(filepath.Join(app.syncFolderPath, fileName))
	if err != nil {
		return nil, err
	}

	var currentVer int
	if err := app.db.QueryRow("SELECT current_version FROM files WHERE id=?", fileName).Scan(&currentVer); err != nil {
		return nil, err
	}

	// Advance the shared base only if the local file still matches the exact snapshot the peer verified.
	if diskHash == meta.FileHash && currentVer == meta.Version {
		if err := SetBaseHash(app.db, fileName, meta.FileHash); err != nil {
			return nil, fmt.Errorf("receiver verified file but saving sender base failed: %w", err)
		}
		res.BaseUpdated = true
	}

	if _, err := app.db.Exec("UPDATE files SET last_sync_chunk_size = ? WHERE id = ?", meta.ChunkSize, fileName); err != nil {
		return nil, fmt.Errorf("saving last sync chunk size failed: %w", err)
	}

	fmt.Printf("Verified sync of %s: %d/%d chunks, %d chunk data bytes (excluding metadata/HTTP)\n", fileName, res.ChunksSent, res.TotalChunks, res.ChunkBytesSent)
	return res, nil
}

// Rabindra Neupane
// Caller holds fileProcessingMutex. Chunking/storage: Nisham Karki.
// Version recording: Santosh Tripathee. Preparation coordination: Rabindra Neupane.
// prepareFileForSync records and returns one stable outgoing file snapshot.
func (app *App) prepareFileForSync(fileName string) ([]Chunk, network.FileMetadata, error) {
	// Keep watcher and peer-metadata callers on the existing preparation path.
	return app.prepareFileForSyncContext(context.Background(), fileName, nil)
}

// Rabindra Neupane
// prepareFileForSyncContext hashes, caches, and records a consistent snapshot of fileName.
func (app *App) prepareFileForSyncContext(ctx context.Context, fileName string, progress func(string, int64, int64)) (_ []Chunk, meta network.FileMetadata, prepErr error) {
	if app.db == nil {
		return nil, meta, fmt.Errorf("file metadata database is unavailable")
	}

	fullPath := filepath.Join(app.syncFolderPath, fileName)
	if progress != nil {
		progress("Waiting for file", 0, 0)
	}

	if err := waitForFileReadyContext(ctx, fullPath); err != nil {
		return nil, meta, err
	}

	statBefore, err := os.Stat(fullPath)
	if err != nil {
		return nil, meta, err
	}

	totalBytes := statBefore.Size()
	chunks, err := app.chunkFileContext(ctx, fullPath, func(hashed int64) {
		if progress != nil {
			progress("Hashing file", hashed, totalBytes)
		}
	})
	if err != nil {
		return nil, meta, err
	}

	var finalizeCache func(bool) error
	committed := false
	if progress != nil {
		var stageErr error
		finalizeCache, stageErr = app.stageTransferCache(ctx, fileName, chunks, progress, totalBytes)
		if stageErr != nil {
			return nil, meta, fmt.Errorf("save local chunks: %w", stageErr)
		}

		defer func() {
			if hookErr := finalizeCache(committed); hookErr != nil {
				prepErr = errors.Join(prepErr, fmt.Errorf("finish chunk cache update: %w", hookErr))
			}
			if committed {
				app.scheduleLocalChunkInventoryReport()
			}
		}()
	} else if err := app.saveChunks(fullPath, chunks); err != nil {
		return nil, meta, fmt.Errorf("save local chunks: %w", err)
	}

	statAfter, err := os.Stat(fullPath)
	if err != nil {
		return nil, meta, err
	}

	if !os.SameFile(statBefore, statAfter) || statBefore.Size() != statAfter.Size() || !statBefore.ModTime().Equal(statAfter.ModTime()) {
		return nil, meta, fmt.Errorf("file changed during preparation; finish saving and try Sync Now again")
	}

	devID := ""
	if app.deviceRegistry != nil {
		devID = app.deviceRegistry.Status().DeviceID
	}

	if progress != nil {
		progress("Recording version", totalBytes, totalBytes)
	}

	if err := recordFileVersionContext(ctx, app.db, app.syncFolderPath, fullPath, devID, chunks); err != nil {
		return nil, meta, fmt.Errorf("record local file version: %w", err)
	}

	committed = true

	meta, err = app.metadataForSync(ctx, fileName, chunks)
	if err == nil && finalizeCache == nil {
		app.scheduleLocalChunkInventoryReport()
	}

	return chunks, meta, err
}

// Rabindra Neupane
// metadataForSync builds verified FileMetadata from the active SQLite revision and prepared chunks.
func (app *App) metadataForSync(ctx context.Context, fileName string, chunks []Chunk) (network.FileMetadata, error) {
	// Build the network-facing metadata directly from the prepared chunk snapshot.
	meta := network.FileMetadata{
		FileID:      fileName,
		FileName:    fileName,
		ChunkSize:   int64(app.effectiveChunkSize()),
		ChunkHashes: make([]string, len(chunks)),
	}

	// Recalculate ordered chunk hashes, total size, and the whole-file digest from the snapshot.
	digest := sha256.New()
	for idx, blk := range chunks {
		if err := ctx.Err(); err != nil {
			return meta, err
		}

		meta.ChunkHashes[idx] = blk.Hash
		meta.FileSize += int64(len(blk.Data))
		digest.Write(blk.Data)
	}

	meta.FileHash = hex.EncodeToString(digest.Sum(nil))
	if app.db == nil {
		return meta, fmt.Errorf("file metadata database is unavailable")
	}

	if app.deviceRegistry != nil {
		meta.DeviceID = app.deviceRegistry.Status().DeviceID
	}

	// Read version metadata and chunk records in one transaction so they describe one database snapshot.
	tx, err := app.db.BeginTx(ctx, nil)
	if err != nil {
		return meta, err
	}

	defer tx.Rollback()

	var verID, dbSize int64
	verErr := tx.QueryRowContext(ctx, `SELECT v.id, v.version_number, f.size, COALESCE(f.last_synced_hash, '')
		FROM files f JOIN file_versions v ON v.file_id = f.id AND v.version_number = f.current_version
		WHERE f.id = ? ORDER BY v.id DESC LIMIT 1`, fileName).Scan(&verID, &meta.Version, &dbSize, &meta.BaseHash)
	switch {
	case verErr == sql.ErrNoRows:
		return meta, fmt.Errorf("file is still being processed; wait a moment and try Sync Now again")
	case verErr != nil:
		return meta, fmt.Errorf("read file version: %w", verErr)
	}

	rows, err := tx.QueryContext(ctx, "SELECT chunk_index, chunk_hash FROM chunks WHERE file_version_id = ? ORDER BY chunk_index", verID)
	if err != nil {
		return meta, err
	}

	defer rows.Close()

	// Confirm the database chunk order and hashes still match the prepared in-memory snapshot.
	matched := 0
	for rows.Next() {
		var idx int
		var hash string
		if scanErr := rows.Scan(&idx, &hash); scanErr != nil {
			return meta, scanErr
		}

		if matched >= len(chunks) || idx != matched || hash != chunks[matched].Hash {
			return meta, fmt.Errorf("file version is still being processed; wait a moment and try Sync Now again")
		}

		matched++
	}

	if err := rows.Err(); err != nil {
		return meta, err
	}

	if matched != len(chunks) || dbSize != meta.FileSize {
		return meta, fmt.Errorf("file version is still being processed; wait a moment and try Sync Now again")
	}

	return meta, nil
}

// NewApp creates the application state that startup will fill in.
func NewApp() *App {
	// Create the application state before Wails startup fills its services.
	return &App{startupDone: make(chan struct{})}
}

// Rabindra Neupane
// startup opens the FileSync workspace and starts its services when Wails launches.
func (app *App) startup(ctx context.Context) {
	// Save the Wails context used by dialogs and frontend events.
	app.ctx = ctx

	// Release any registration calls waiting on the database and registry.
	if app.startupDone != nil {
		defer close(app.startupDone)
	}

	// Initialize the map that is used to manage file processing timers.
	app.fileTimers = make(map[string]*time.Timer)

	// Allow an optional startup chunk size override through the environment.
	if environmentChunkSize := strings.TrimSpace(os.Getenv("FILESYNC_CHUNK_SIZE")); environmentChunkSize != "" {
		if parsedChunkSize, chunkSizeParseError := strconv.Atoi(environmentChunkSize); chunkSizeParseError == nil && parsedChunkSize >= 1024 && parsedChunkSize <= 16<<20 {
			app.chunkSize = parsedChunkSize
		}
	}

	// Use the working directory as the home for FileSync's local files.
	getProjectDirectory, projectDirectoryError := os.Getwd()

	// Log a directory lookup error for startup diagnostics.
	if projectDirectoryError != nil {
		fmt.Println("Error getting project directory: ", projectDirectoryError)
	}

	// Set the workspace path that the watcher will monitor.
	app.syncFolderPath = filepath.Join(
		getProjectDirectory,
		"Synced Files",
	)

	// Print the active workspace so it is easy to find during testing.
	fmt.Println("Sync folder path:", app.syncFolderPath)

	// Create the workspace if this is the first run.
	os.MkdirAll(app.syncFolderPath, 0755)

	// Keep reusable chunks in their own folder.
	app.chunkStoragePath = filepath.Join(
		getProjectDirectory,
		"File Chunks",
	)

	// Create the index without scanning old chunks on the registration path.
	os.MkdirAll(app.chunkStoragePath, 0755)
	app.chunkIndex = network.NewEmptyChunkFileIndex(app.chunkStoragePath)

	// Create path used to store reconstructed files.
	app.reconstructedFilesPath = filepath.Join(
		getProjectDirectory,
		"Reconstructed Files",
	)

	// Create the Reconstructed Files folder if it does not already exist.
	os.MkdirAll(
		app.reconstructedFilesPath,
		0755,
	)

	// Open the database that stores file versions and device registration.
	database, databaseInitializationError := InitDatabase(app.syncFolderPath)

	if databaseInitializationError != nil {
		// Keep the original SQLite error available after the frontend loads.
		app.registrationInitError = fmt.Errorf("open metadata database: %w", databaseInitializationError)
		fmt.Println("Database setup failed:", databaseInitializationError)
		app.emitSystemLog("error", "Startup", app.registrationInitError.Error())
		return
	}

	app.db = database

	// Use one shutdown signal for the registry, server, and archive maintenance.
	serviceContext, cancelNetwork := context.WithCancel(ctx)
	app.networkCancel = cancelNetwork
	deviceRegistry, deviceRegistryOpeningError := network.OpenDeviceRegistry(serviceContext, database, getProjectDirectory, 8080)
	app.deviceRegistry = deviceRegistry
	if deviceRegistry != nil {
		// Give the registry access to the chunks this device can share.
		deviceRegistry.SetChunkFileIndex(app.chunkIndex)
	}

	if deviceRegistryOpeningError != nil {
		app.registrationInitError = fmt.Errorf("open device registry: %w", deviceRegistryOpeningError)
		fmt.Println("Device registration setup failed:", deviceRegistryOpeningError)
		app.emitSystemLog("error", "Startup", "Device registration setup failed: "+deviceRegistryOpeningError.Error())
	}

	// Watch the workspace for creates, edits, and removals.
	app.FileWatcher(app.syncFolderPath)

	// Start the peer server that receives transfers and serves file metadata.
	// Reconstruction implementation: Nisham Karki
	go network.StartServer(serviceContext, "8080", app.completeIncomingTransfer, app.deviceRegistry, app.scheduleLocalChunkInventoryReport, app.prepareFileMetadataForPeer)

	// Index verified cache files without delaying registration or the file list.
	go app.chunkIndex.Warm(serviceContext)

	// Santosh Tripathee: check the archive and remove expired copies, now and every hour
	go app.runArchiveMaintenance(serviceContext.Done())

	// Santosh Tripathee: give files that were added while the app was closed a stored copy, so they can be archived if deleted
	go app.prepareExistingFilesForArchive(serviceContext)

	app.emitSystemLog("info", "Startup", fmt.Sprintf("FileSync ready; watching %s with %d-byte chunks", app.syncFolderPath, app.effectiveChunkSize()))
}

// registrationStartupError waits for startup and reports why the local registry is unavailable.
func (app *App) registrationStartupError() error {
	// Wait for startup to finish publishing the registry and its error.
	if app.startupDone != nil {
		<-app.startupDone
	}

	if app.deviceRegistry != nil {
		return nil
	}

	// Keep startup errors distinct from failures to reach a remote coordinator.
	if app.registrationInitError != nil {
		return fmt.Errorf("local registration startup failed: %w", app.registrationInitError)
	}

	return fmt.Errorf("local registration startup failed: device registry is unavailable")
}

// Rabindra Neupane
// ConfigureCoordinator updates whether this node acts as coordinator or pairs with one.
func (app *App) ConfigureCoordinator(coordinator bool, address string, pairingCode string) error {
	if err := app.registrationStartupError(); err != nil {
		return err
	}

	if err := app.deviceRegistry.Configure(coordinator, address, pairingCode); err != nil {
		app.emitSystemLog("error", "Registration", "Role configuration failed: "+err.Error())
		return err
	}

	if coordinator {
		app.emitSystemLog("info", "Registration", "This device started as the coordinator")
	} else {
		app.emitSystemLog("info", "Registration", "This device switched to client mode")
	}

	return nil
}

// DisconnectCoordinator pauses the client's coordinator connection while keeping saved registration data.
func (app *App) DisconnectCoordinator() error {
	if err := app.registrationStartupError(); err != nil {
		return err
	}

	if err := app.deviceRegistry.Disconnect(); err != nil {
		app.emitSystemLog("error", "Registration", "Disconnect failed: "+err.Error())
		return err
	}

	app.emitSystemLog("info", "Registration", "Disconnected from coordinator (registration data kept)")
	return nil
}

// ReconnectCoordinator resumes a paused client connection using saved registration data.
func (app *App) ReconnectCoordinator() error {
	if err := app.registrationStartupError(); err != nil {
		return err
	}

	status := app.deviceRegistry.Status()
	if status.Coordinator {
		return fmt.Errorf("reconnect is only available in client mode")
	}

	if strings.TrimSpace(status.CoordinatorAddress) == "" {
		return fmt.Errorf("no saved coordinator address to reconnect to")
	}

	if err := app.deviceRegistry.Configure(false, status.CoordinatorAddress, ""); err != nil {
		app.emitSystemLog("error", "Registration", "Reconnect failed: "+err.Error())
		return err
	}

	app.emitSystemLog("info", "Registration", "Reconnecting to coordinator "+status.CoordinatorAddress)
	return nil
}

// SwitchToClientMode switches to Client mode and restores any saved Client registration if present.
func (app *App) SwitchToClientMode() error {
	if err := app.registrationStartupError(); err != nil {
		return err
	}

	if err := app.deviceRegistry.RestoreClientOrReset(); err != nil {
		app.emitSystemLog("error", "Registration", "Role configuration failed: "+err.Error())
		return err
	}

	app.emitSystemLog("info", "Registration", "This device switched to client mode")
	return nil
}

// ForgetCoordinatorRegistration clears saved client certificates, device ID, and coordinator address.
func (app *App) ForgetCoordinatorRegistration() error {
	if err := app.registrationStartupError(); err != nil {
		return err
	}

	if err := app.deviceRegistry.ForgetClientRegistration(); err != nil {
		return err
	}

	app.emitSystemLog("info", "Registration", "Forgot saved coordinator registration data")
	return nil
}

// Rabindra Neupane
// StartCoordinatorPairing activates a temporary pairing window on the local coordinator.
func (app *App) StartCoordinatorPairing() (network.PairingStatus, error) {
	if app.deviceRegistry == nil {
		return network.PairingStatus{}, fmt.Errorf("device registration is unavailable")
	}

	status, err := app.deviceRegistry.StartPairing()
	if err != nil {
		app.emitSystemLog("error", "Pairing", "Could not open pairing window: "+err.Error())
		return status, err
	}

	app.emitSystemLog("info", "Pairing", "Secure pairing window opened for two minutes")
	return status, nil
}

// StopCoordinatorPairing immediately closes the active pairing window on the local coordinator.
func (app *App) StopCoordinatorPairing() (network.PairingStatus, error) {
	if app.deviceRegistry == nil {
		return network.PairingStatus{}, fmt.Errorf("device registration is unavailable")
	}

	status, err := app.deviceRegistry.StopPairing()
	if err != nil {
		app.emitSystemLog("error", "Pairing", "Could not close pairing window: "+err.Error())
		return status, err
	}

	app.emitSystemLog("info", "Pairing", "Secure pairing window stopped by coordinator")
	return status, nil
}

// StopCoordinator ends the active coordinator session on this device.
func (app *App) StopCoordinator() error {
	if err := app.registrationStartupError(); err != nil {
		return err
	}

	if err := app.deviceRegistry.StopCoordinator(); err != nil {
		app.emitSystemLog("error", "Registration", "Could not stop coordinator: "+err.Error())
		return err
	}

	app.emitSystemLog("info", "Registration", "Coordinator session ended")
	return nil
}

// SetCoordinatorOptions saves custom coordinator display name, LAN discovery visibility, and pairing timer.
func (app *App) SetCoordinatorOptions(customName string, discoverable bool, pairingMinutes int) error {
	if err := app.registrationStartupError(); err != nil {
		return err
	}

	if err := app.deviceRegistry.SetCoordinatorOptions(customName, discoverable, pairingMinutes); err != nil {
		app.emitSystemLog("error", "Registration", "Could not save coordinator options: "+err.Error())
		return err
	}

	app.emitSystemLog("info", "Registration", fmt.Sprintf("Updated coordinator options (discoverable=%v, timer=%d min)", discoverable, pairingMinutes))
	return nil
}

// Rabindra Neupane
// GetCoordinatorPairingStatus returns the current coordinator pairing window state.
func (app *App) GetCoordinatorPairingStatus() (network.PairingStatus, error) {
	if app.deviceRegistry == nil {
		return network.PairingStatus{}, fmt.Errorf("device registration is unavailable")
	}

	return app.deviceRegistry.GetPairingStatus(), nil
}

// Rabindra Neupane
// RemoveRegisteredDevice revokes a paired client certificate and token on the coordinator.
func (app *App) RemoveRegisteredDevice(deviceID string) error {
	if app.deviceRegistry == nil {
		return fmt.Errorf("device registration is unavailable")
	}

	if err := app.deviceRegistry.RevokeDevice(deviceID); err != nil {
		app.emitSystemLog("error", "Registration", "Device revocation failed: "+err.Error())
		return err
	}

	app.emitSystemLog("warn", "Registration", "A registered device was revoked")
	return nil
}

// Rabindra Neupane
// GetRegistrationStatus returns the local node's registration state.
func (app *App) GetRegistrationStatus() (network.RegistrationStatus, error) {
	if err := app.registrationStartupError(); err != nil {
		return network.RegistrationStatus{}, err
	}

	return app.deviceRegistry.Status(), nil
}

// Rabindra Neupane
// GetRegisteredDevices returns the coordinator's current online and offline devices.
func (app *App) GetRegisteredDevices() ([]network.Device, error) {
	// Check that registration is available before requesting devices.
	if startupError := app.registrationStartupError(); startupError != nil {
		return nil, startupError
	}

	// Read devices locally or from the selected coordinator.
	return app.deviceRegistry.Devices()
}

// Rabindra Neupane
// shutdown stops the network services and pending workspace work.
func (app *App) shutdown(ctx context.Context) {
	// Stop the HTTP server before closing shared services.
	if app.networkCancel != nil {
		app.networkCancel()
	}

	if app.deviceRegistry != nil {
		// Stop device registration and heartbeat work.
		app.deviceRegistry.Close()
	}

	if app.fileWatcher != nil {
		// Stop receiving new workspace events.
		app.fileWatcher.Close()
	}

	// Stop pending file jobs while holding the timer lock.
	app.timerMutex.Lock()
	for _, timer := range app.fileTimers {
		timer.Stop()
	}
	app.timerMutex.Unlock()
}

// Rabindra Neupane
// Reconstruction implementation: Nisham Karki
// Network integration: Rabindra Neupane
// completeIncomingTransfer applies a receiver transfer after chunk verification.
func (app *App) completeIncomingTransfer(metadata network.FileMetadata, chunkRoot string, stats network.ReceivedTransferStats) error {
	// Apply the verified staged chunks through receiver conflict handling.
	applyError := app.applyIncomingTransfer(metadata, chunkRoot, stats)
	if applyError != nil {
		app.emitSystemLog("error", "Receiver", fmt.Sprintf("Incoming %s could not be applied: %v", metadata.FileName, applyError))
	}

	return applyError
}

// Rabindra Neupane
// DiscoverDevices scans the local subnet for FileSync devices.
func (app *App) DiscoverDevices() []network.Device {
	// Scan the local subnet through the network package.
	devices := network.DiscoverDevices()
	app.emitSystemLog("info", "Discovery", fmt.Sprintf("LAN discovery found %d FileSync device(s)", len(devices)))
	return devices
}

// Rabindra Neupane
// SendFile runs the whole-file benchmark transfer for the selected file.
func (app *App) SendFile(address string, fileName string) (*SyncResult, error) {
	// Start the whole-file benchmark workflow.
	return app.sendPreparedFile(address, fileName, true)
}

// Rabindra Neupane
// SetAutoSync turns automatic background sync on or off for a chosen peer.
func (app *App) SetAutoSync(enabled bool, targetAddress string) {
	// Save the flag and destination together so the watcher reads a matching pair.
	app.autoSyncMutex.Lock()
	app.autoSyncEnabled = enabled
	app.autoSyncTarget = strings.TrimSpace(targetAddress)
	app.autoSyncMutex.Unlock()

	// Report whether future file changes will trigger a send.
	if enabled {
		app.emitSystemLog("info", "Auto-Sync", "Automatic sync enabled")
	} else {
		app.emitSystemLog("info", "Auto-Sync", "Automatic sync disabled")
	}
}

// Rabindra Neupane
// GetAutoSync reports whether automatic sync on file changes is enabled.
func (app *App) GetAutoSync() bool {
	// Take a read lock because the settings page may be updating the flag.
	app.autoSyncMutex.RLock()
	defer app.autoSyncMutex.RUnlock()
	return app.autoSyncEnabled
}

// Rabindra Neupane
// autoSyncChangedFile sends a modified file to the chosen peer or all online peers.
func (app *App) autoSyncChangedFile(fileName string) {
	// Read the current settings before looking up or contacting peers.
	app.autoSyncMutex.RLock()
	enabled := app.autoSyncEnabled
	target := app.autoSyncTarget
	app.autoSyncMutex.RUnlock()

	// Skip auto-sync when it is off or the device cannot use the registry yet.
	if !enabled || app.deviceRegistry == nil || !app.deviceRegistry.Status().Registered {
		return
	}

	// Build the list of peer addresses to notify.
	var targets []string
	if target == "" || target == "all" {
		// Ask the coordinator which peers are currently available.
		devices, deviceListError := app.deviceRegistry.Devices()
		if deviceListError != nil {
			return
		}

		localDeviceID := app.deviceRegistry.Status().DeviceID

		// Skip offline peers and this device to avoid sending a file to itself.
		for _, device := range devices {
			if device.DeviceOnline && device.DeviceID != localDeviceID {
				targets = append(targets, net.JoinHostPort(device.DeviceIP, strconv.Itoa(device.DevicePort)))
			}
		}
	} else {
		targets = []string{target}
	}

	// Send the changed file to each target and update the activity log.
	for _, peerAddress := range targets {
		syncResult, syncError := app.SyncFile(peerAddress, fileName)

		// Send the result to Live Activity only when the desktop runtime is present.
		if app.ctx != nil && app.ctx.Value("events") != nil {
			if syncError != nil {
				runtime.EventsEmit(app.ctx, "auto-sync-result", fmt.Sprintf("Auto-sync %s to %s failed: %v", fileName, peerAddress, syncError))
			} else if syncResult.ConflictFile != "" {
				runtime.EventsEmit(app.ctx, "auto-sync-result", fmt.Sprintf("Auto-sync %s to %s: conflict (%s)", fileName, peerAddress, syncResult.ConflictFile))
			} else if syncResult.KeepLocal {
				runtime.EventsEmit(app.ctx, "auto-sync-result", fmt.Sprintf("Auto-sync %s to %s: peer has newer version", fileName, peerAddress))
			} else {
				runtime.EventsEmit(app.ctx, "auto-sync-result", fmt.Sprintf("Auto-sync %s to %s: %d/%d chunks (%d bytes)", fileName, peerAddress, syncResult.ChunksSent, syncResult.TotalChunks, syncResult.ChunkBytesSent))
			}
		}
	}
}

// Rabindra Neupane
// prepareFileMetadataForPeer snapshots one local file when another device asks to pull it.
func (app *App) prepareFileMetadataForPeer(fileName string) (network.FileMetadata, error) {
	// Reject paths outside the workspace before reading a peer's requested file.
	cleanRelPath, pathError := validateSyncedRelativePath(fileName)
	if pathError != nil {
		return network.FileMetadata{}, fmt.Errorf("invalid file name")
	}

	// Snapshot the file while watcher and receiver work are paused by the lock.
	app.fileProcessingMutex.Lock()
	defer app.fileProcessingMutex.Unlock()
	_, metadata, preparationError := app.prepareFileForSync(cleanRelPath)
	return metadata, preparationError
}

// Rabindra Neupane
// PullFile fetches a file's missing chunks from a peer and applies the verified version locally.
func (app *App) PullFile(address string, fileName string) (*SyncResult, error) {
	// Reuse the outgoing transfer lock so push and pull operations cannot overlap.
	if !app.transferMutex.TryLock() {
		return nil, fmt.Errorf("another file transfer is already running")
	}

	defer app.transferMutex.Unlock()

	cleanRel, err := validateSyncedRelativePath(fileName)
	if err != nil {
		return nil, fmt.Errorf("select a valid file name")
	}

	fileName = cleanRel

	reqCtx := app.ctx
	if reqCtx == nil {
		reqCtx = context.Background()
	}

	transferHTTP := app.deviceRegistry.TransferHTTPClient()
	chunkHTTP := app.deviceRegistry.ChunkRetrievalHTTPClient()

	// Fetch the peer's current metadata before deciding which chunks must be downloaded.
	meta, err := network.FetchFileMetadata(reqCtx, address, fileName, transferHTTP)
	if err != nil {
		return nil, fmt.Errorf("fetch peer metadata: %w", err)
	}

	transfersDir := filepath.Join(app.chunkStoragePath, ".transfers")
	if err := os.MkdirAll(transfersDir, 0755); err != nil {
		return nil, err
	}

	safePrefix := strings.NewReplacer("/", "_", "\\", "_", "*", "_").Replace(fileName)
	stageRoot, err := os.MkdirTemp(transfersDir, safePrefix+"-pull-")
	if err != nil {
		return nil, err
	}

	defer os.RemoveAll(stageRoot)

	stageChunkDir := filepath.Join(stageRoot, filepath.FromSlash(fileName))
	if err := os.MkdirAll(stageChunkDir, 0755); err != nil {
		return nil, err
	}

	// Reuse locally cached chunks when their SHA-256 hash matches the requested revision.
	outcome := &SyncResult{TotalChunks: len(meta.ChunkHashes)}
	for idx, wantHash := range meta.ChunkHashes {
		blkName := fmt.Sprintf("chunk_%d.chunk", idx)
		localBlk := filepath.Join(app.chunkStoragePath, fileName, blkName)
		stagedBlk := filepath.Join(stageChunkDir, blkName)

		if raw, readErr := os.ReadFile(localBlk); readErr == nil {
			sum := sha256.Sum256(raw)
			if hex.EncodeToString(sum[:]) == wantHash && os.WriteFile(stagedBlk, raw, 0644) == nil {
				continue
			}
		}

		// Fetch a missing chunk from the selected peer, then fall back to another registered holder.
		fetched, fetchErr := network.FetchChunkFromAddress(reqCtx, address, wantHash, chunkHTTP)
		if fetchErr != nil && app.deviceRegistry != nil && app.deviceRegistry.Status().Registered {
			if altData, _, altErr := app.deviceRegistry.RetrieveChunk(reqCtx, wantHash); altErr == nil {
				fetched = altData
				fetchErr = nil
			}
		}

		if fetchErr != nil {
			return nil, fmt.Errorf("pull chunk %d: %w", idx, fetchErr)
		}

		if err := os.WriteFile(stagedBlk, fetched, 0644); err != nil {
			return nil, err
		}

		outcome.ChunksSent++
		outcome.ChunkBytesSent += int64(len(fetched))
	}

	// Pass the downloaded chunk count to the receiver activity log.
	stats := network.ReceivedTransferStats{ChunksReceived: outcome.ChunksSent, BytesReceived: outcome.ChunkBytesSent}
	if applyErr := app.applyIncomingTransfer(meta, stageRoot, stats); applyErr != nil {
		var conflictErr *network.SyncConflictError
		var keepErr *network.KeepLocalError
		switch {
		case errors.As(applyErr, &conflictErr):
			outcome.ConflictFile = conflictErr.ConflictFile
			return outcome, nil
		case errors.As(applyErr, &keepErr):
			outcome.KeepLocal = true
			return outcome, nil
		default:
			return nil, fmt.Errorf("apply pulled file: %w", applyErr)
		}
	}

	// Cache the accepted verified chunks only after the pulled revision was applied successfully.
	app.cacheAcceptedPullChunks(fileName, stageChunkDir, meta.ChunkHashes)
	outcome.BaseUpdated = true
	app.emitSystemLog("info", "Peer Pull", fmt.Sprintf("Fetched and verified %s: downloaded %d of %d chunks (%d bytes)", fileName, outcome.ChunksSent, outcome.TotalChunks, outcome.ChunkBytesSent))
	return outcome, nil
}

// cacheAcceptedPullChunks copies an accepted pulled revision into the reusable local chunk cache
// and updates the in-memory chunk index before reporting the new inventory.
func (app *App) cacheAcceptedPullChunks(fileName, stageChunkDir string, hashes []string) {
	cacheDir := filepath.Join(app.chunkStoragePath, fileName)
	if os.MkdirAll(cacheDir, 0755) != nil {
		return
	}

	// Copy each accepted staged chunk into its normal per-file cache location.
	for idx, wantHash := range hashes {
		blkName := fmt.Sprintf("chunk_%d.chunk", idx)
		raw, err := os.ReadFile(filepath.Join(stageChunkDir, blkName))
		if err != nil {
			continue
		}

		dst := filepath.Join(cacheDir, blkName)
		if os.WriteFile(dst, raw, 0644) == nil && app.chunkIndex != nil {
			app.chunkIndex.Add(wantHash, dst)
		}
	}

	app.scheduleLocalChunkInventoryReport()
}

// Rabindra Neupane
// GetFileSyncStatuses computes the sync status badge for every tracked file in SQLite.
func (app *App) GetFileSyncStatuses() map[string]string {
	// Build a lightweight status map used by the frontend file list.
	stateMap := make(map[string]string)
	if app.db == nil {
		return stateMap
	}

	// Open conflicts take precedence over ordinary local/synced/modified states.
	conflicted := make(map[string]bool)
	if cRows, err := app.db.Query("SELECT DISTINCT file_id FROM conflicts WHERE status = 'open'"); err == nil {
		for cRows.Next() {
			var id string
			if cRows.Scan(&id) == nil {
				conflicted[id] = true
			}
		}
		_ = cRows.Err()
		_ = cRows.Close()
	}

	rows, err := app.db.Query(`SELECT f.id, COALESCE(f.last_synced_hash, ''), COALESCE(v.content_hash, '')
		FROM files f
		LEFT JOIN file_versions v ON v.file_id = f.id AND v.version_number = f.current_version`)
	if err != nil {
		return stateMap
	}

	defer rows.Close()

	// Compare each file's current content hash with its last agreed synchronization base.
	for rows.Next() {
		var fileID, baseDigest, contentDigest string
		if rows.Scan(&fileID, &baseDigest, &contentDigest) != nil {
			continue
		}

		switch {
		case conflicted[fileID]:
			stateMap[fileID] = "Conflict"
		case baseDigest == "":
			stateMap[fileID] = "Local only"
		case baseDigest == contentDigest && contentDigest != "":
			stateMap[fileID] = "Synced"
		default:
			stateMap[fileID] = "Modified"
		}
	}

	if rows.Err() != nil {
		return stateMap
	}

	return stateMap
}
