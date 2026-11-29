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

// App stores the shared application state used by the FileSync backend.
type App struct {
	ctx                    context.Context
	syncFolderPath         string            // Folder path containing Files monitored by FileSync
	fileWatcher            *fsnotify.Watcher // Watcher used to detect change inside the sync folder
	chunkStoragePath       string            // Path where the generated file chunks are store
	reconstructedFilesPath string
	db                     *sql.DB
	chunkSize              int                    // Active fixed chunk size in bytes (defaults to 4 KiB)
	autoSyncEnabled        bool                   // When true, file watcher pushes changes automatically
	autoSyncTarget         string                 // Peer address or "all" for automatic sync
	autoSyncMutex          sync.RWMutex           // Protects autoSyncEnabled and autoSyncTarget
	fileTimers             map[string]*time.Timer // Stores tier for files that are being modified
	timerMutex             sync.Mutex             // Protects fileTimer from being accessed by multiple go routine at the same time
	transferMutex          sync.Mutex             // Prevent overlapping outgoing transfers from this app.
	transferControlMutex   sync.Mutex             // Protects the active outgoing transfer cancellation function.
	activeTransferCancel   context.CancelFunc     // Cancels the current outgoing transfer when requested by the workspace.
	transferPaused         atomic.Bool            // Pauses chunk workers between requests without discarding completed chunks.
	fileProcessingMutex    sync.Mutex             // Serialize watcher processing with remote apply.
	remoteFileHashes       map[string]string      // Verified remote contents, guarded by fileProcessingMutex.
	deviceRegistry         *network.DeviceRegistry
	chunkIndex             *network.ChunkFileIndex
	networkCancel          context.CancelFunc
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
// TransferProgress describes one truthful point-in-time update for the active outgoing transfer.
type TransferProgress struct {
	FileName    string `json:"fileName"`
	Address     string `json:"address"`
	Phase       string `json:"phase"`
	ChunksSent  int    `json:"chunksSent"`
	TotalChunks int    `json:"totalChunks"`
	BytesSent   int64  `json:"bytesSent"`
	TotalBytes  int64  `json:"totalBytes"`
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
	cleanRelPath, pathError := validateSyncedRelativePath(fileName)
	if pathError != nil {
		return nil, fmt.Errorf("select a valid file name")
	}
	fileName = cleanRelPath
	// Santosh Tripathee: start measuring the complete synchronization workflow.
	cpuTimeAtStart := processCPUTime()
	prepareStart := time.Now()
	// Release the processing lock before network I/O to allow reverse transfers.
	app.fileProcessingMutex.Lock()
	chunks, metadata, filePreparationError := app.prepareFileForSync(fileName)
	app.fileProcessingMutex.Unlock()
	if filePreparationError != nil {
		return nil, filePreparationError
	}
	if metadata.DeviceID == "" {
		return nil, fmt.Errorf("register this device with a coordinator before sending files")
	}
	// Santosh Tripathee: record metrics after every completed or failed transfer.
	prepareTime := time.Since(prepareStart)
	transferStart := time.Now()
	defer func() {
		app.recordSyncPerformance(fileName, whole, metadata.FileSize, metadata.ChunkSize, len(chunks),
			metadataSizeBytes(metadata), prepareTime, transferStart, cpuTimeAtStart, syncResult, syncError)
	}()
	parentContext := app.ctx
	if parentContext == nil {
		parentContext = context.Background()
	}
	// Create one cancellable request context for the complete outgoing transfer.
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
	result := &SyncResult{TotalChunks: len(chunks)}
	// Report preparation completion before network requests begin.
	app.emitTransferProgress(TransferProgress{FileName: fileName, Address: address, Phase: "Preparing", TotalChunks: len(chunks), TotalBytes: metadata.FileSize})
	transferClient := app.deviceRegistry.TransferHTTPClient()
	if whole {
		// Build the benchmark payload only after the cancellable context is ready.
		data := make([]byte, 0, metadata.FileSize)
		for _, chunk := range chunks {
			data = append(data, chunk.Data...)
		}
		app.emitTransferProgress(TransferProgress{FileName: fileName, Address: address, Phase: "Sending whole file", TotalChunks: len(chunks), TotalBytes: metadata.FileSize})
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
				completedChunks := int(sentChunkCount.Add(1))
				completedBytes := sentChunkBytes.Add(int64(len(chunk.Data)))
				// Limit UI events while always reporting the final completed chunk.
				if reportProgress != nil && (completedChunks == len(needed) || completedChunks%8 == 0) {
					reportProgress(completedChunks, completedBytes)
				}
			}
		}()
	}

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
// waitForTransferResume blocks one chunk worker only while the user has paused the transfer.
func (app *App) waitForTransferResume(requestContext context.Context) error {
	// Poll the atomic user choice with context cancellation so Pause never prevents Cancel.
	for app.transferPaused.Load() {
		select {
		case <-requestContext.Done():
			return requestContext.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
	return requestContext.Err()
}

// Rabindra Neupane
// emitTransferProgress sends a best-effort progress event only when the desktop runtime is available.
func (app *App) emitTransferProgress(progress TransferProgress) {
	// Keep headless tests and offline backend calls independent from Wails runtime services.
	if app.ctx == nil || app.ctx.Value("events") == nil {
		return
	}
	// Notify the workspace without changing transfer success or failure behavior.
	runtime.EventsEmit(app.ctx, "transfer-progress", progress)
}

// Rabindra Neupane
// finishOutgoingSync handles the receiver result and advances only a verified shared base.
// Never advance a conflict, keep-local result, or file edited since the snapshot.
func (app *App) finishOutgoingSync(fileName string, metadata network.FileMetadata, result *SyncResult, outgoingTransferError error) (*SyncResult, error) {
	// Check whether the receiver reported a conflict, newer file, or transfer failure.
	if outgoingTransferError != nil {
		var syncConflictError *network.SyncConflictError
		var keepLocalError *network.KeepLocalError
		if errors.As(outgoingTransferError, &syncConflictError) {
			result.ConflictFile = syncConflictError.ConflictFile
			return result, nil
		}
		if errors.As(outgoingTransferError, &keepLocalError) {
			result.KeepLocal = true
			return result, nil
		}
		return nil, fmt.Errorf("complete verified sync: %w", outgoingTransferError)
	}
	app.fileProcessingMutex.Lock()
	defer app.fileProcessingMutex.Unlock()
	currentFileHash, fileHashingError := HashFileOnDisk(filepath.Join(app.syncFolderPath, fileName))
	if fileHashingError != nil {
		return nil, fileHashingError
	}
	var version int
	if versionQueryError := app.db.QueryRow("SELECT current_version FROM files WHERE id=?", fileName).Scan(&version); versionQueryError != nil {
		return nil, versionQueryError
	}
	if currentFileHash == metadata.FileHash && version == metadata.Version {
		if baseHashSavingError := SetBaseHash(app.db, fileName, metadata.FileHash); baseHashSavingError != nil {
			return nil, fmt.Errorf("receiver verified file but saving sender base failed: %w", baseHashSavingError)
		}
		result.BaseUpdated = true
	}
	fmt.Printf("Verified sync of %s: %d/%d chunks, %d chunk data bytes (excluding metadata/HTTP)\n", fileName, result.ChunksSent, result.TotalChunks, result.ChunkBytesSent)
	return result, nil
}

// Rabindra Neupane
// Caller holds fileProcessingMutex. Chunking/storage: Nisham Karki.
// Version recording: Santosh Tripathee. Preparation coordination: Rabindra Neupane.
// prepareFileForSync records and returns one stable outgoing file snapshot.
func (app *App) prepareFileForSync(fileName string) ([]Chunk, network.FileMetadata, error) {
	// Create an empty result used when preparation fails.
	var metadata network.FileMetadata
	if app.db == nil {
		return nil, metadata, fmt.Errorf("file metadata database is unavailable")
	}
	path := filepath.Join(app.syncFolderPath, fileName)
	if fileReadyError := waitForFileReady(path); fileReadyError != nil {
		return nil, metadata, fileReadyError
	}
	fileInformationBefore, initialFileStatError := os.Stat(path)
	if initialFileStatError != nil {
		return nil, metadata, initialFileStatError
	}
	chunks, fileChunkingError := app.ChunkFile(path)
	if fileChunkingError != nil {
		return nil, metadata, fileChunkingError
	}
	if chunkSavingError := app.saveChunks(path, chunks); chunkSavingError != nil {
		return nil, metadata, fmt.Errorf("save local chunks: %w", chunkSavingError)
	}
	fileInformationAfter, secondFileStatError := os.Stat(path)
	if secondFileStatError != nil {
		return nil, metadata, secondFileStatError
	}
	if !os.SameFile(fileInformationBefore, fileInformationAfter) || fileInformationBefore.Size() != fileInformationAfter.Size() || !fileInformationBefore.ModTime().Equal(fileInformationAfter.ModTime()) {
		return nil, metadata, fmt.Errorf("file changed during preparation; finish saving and try Sync Now again")
	}
	deviceID := ""
	if app.deviceRegistry != nil {
		deviceID = app.deviceRegistry.Status().DeviceID
	}
	if versionRecordingError := RecordFileVersion(app.db, app.syncFolderPath, path, deviceID, chunks); versionRecordingError != nil {
		return nil, metadata, fmt.Errorf("record local file version: %w", versionRecordingError)
	}
	metadata, metadataBuildingError := app.metadataForSync(fileName, chunks)
	if metadataBuildingError == nil {
		// Report the verified local cache so peers can locate these chunks later.
		app.scheduleLocalChunkInventoryReport()
	}
	return chunks, metadata, metadataBuildingError
}

// Rabindra Neupane
// metadataForSync reads Santosh's version records and creates network metadata.
// Serialized preparation records the current content before this read.
func (app *App) metadataForSync(fileName string, chunks []Chunk) (network.FileMetadata, error) {
	activeChunkSize := int64(app.effectiveChunkSize())
	// Create metadata with ordered space for every current chunk hash.
	metadata := network.FileMetadata{FileID: fileName, FileName: fileName, ChunkSize: activeChunkSize, ChunkHashes: make([]string, len(chunks))}
	hasher := sha256.New()
	for index, chunk := range chunks {
		metadata.ChunkHashes[index] = chunk.Hash
		metadata.FileSize += int64(len(chunk.Data))
		hasher.Write(chunk.Data)
	}
	metadata.FileHash = hex.EncodeToString(hasher.Sum(nil))
	if app.db == nil {
		return metadata, fmt.Errorf("file metadata database is unavailable")
	}
	baseHash, baseHashReadingError := GetBaseHash(app.db, fileName)
	if baseHashReadingError != nil {
		return metadata, baseHashReadingError
	}
	metadata.BaseHash = baseHash
	if app.deviceRegistry != nil {
		metadata.DeviceID = app.deviceRegistry.Status().DeviceID
	}
	databaseTransaction, transactionStartError := app.db.Begin()
	if transactionStartError != nil {
		return metadata, transactionStartError
	}
	defer databaseTransaction.Rollback()
	var versionID, recordedSize int64
	versionReadingError := databaseTransaction.QueryRow(`SELECT v.id, v.version_number, f.size
		FROM files f JOIN file_versions v ON v.file_id = f.id AND v.version_number = f.current_version
		WHERE f.id = ? ORDER BY v.id DESC LIMIT 1`, fileName).Scan(&versionID, &metadata.Version, &recordedSize)
	if versionReadingError == sql.ErrNoRows {
		return metadata, fmt.Errorf("file is still being processed; wait a moment and try Sync Now again")
	}
	if versionReadingError != nil {
		return metadata, fmt.Errorf("read file version: %w", versionReadingError)
	}
	chunkRows, chunkQueryError := databaseTransaction.Query("SELECT chunk_index, chunk_hash FROM chunks WHERE file_version_id = ? ORDER BY chunk_index", versionID)
	if chunkQueryError != nil {
		return metadata, chunkQueryError
	}
	defer chunkRows.Close()
	count := 0
	for chunkRows.Next() {
		var index int
		var hash string
		if chunkScanningError := chunkRows.Scan(&index, &hash); chunkScanningError != nil {
			return metadata, chunkScanningError
		}
		if count >= len(chunks) || index != count || hash != chunks[count].Hash {
			return metadata, fmt.Errorf("file version is still being processed; wait a moment and try Sync Now again")
		}
		count++
	}
	if chunkIterationError := chunkRows.Err(); chunkIterationError != nil {
		return metadata, chunkIterationError
	}
	if count != len(chunks) || recordedSize != metadata.FileSize {
		return metadata, fmt.Errorf("file version is still being processed; wait a moment and try Sync Now again")
	}
	return metadata, nil
}

// NewApp creates a new App application struct
func NewApp() *App {
	// Create the application state before Wails startup fills its services.
	return &App{}
}

// Rabindra Neupane
// startup is called when the wails application starts.
// Initializes main folders, database, file watcher, timer storage, and local network server
func (app *App) startup(ctx context.Context) {
	// Save the Wails context used by dialogs and frontend events.
	app.ctx = ctx

	// Initialize the map that is used to manage file processing timers.
	app.fileTimers = make(map[string]*time.Timer)
	// Allow an optional startup chunk size override through the environment.
	if environmentChunkSize := strings.TrimSpace(os.Getenv("FILESYNC_CHUNK_SIZE")); environmentChunkSize != "" {
		if parsedChunkSize, chunkSizeParseError := strconv.Atoi(environmentChunkSize); chunkSizeParseError == nil && parsedChunkSize >= 1024 && parsedChunkSize <= 16<<20 {
			app.chunkSize = parsedChunkSize
		}
	}

	// Get the project's current directory
	getProjectDirectory, projectDirectoryError := os.Getwd()

	// Print any project directory error
	if projectDirectoryError != nil {
		fmt.Println("Error getting project directory: ", projectDirectoryError)
	}

	// Create path to save files inside a dedicated synced files folder
	app.syncFolderPath = filepath.Join(
		getProjectDirectory,
		"Synced Files",
	)

	// Print output to test where the files are being saved
	fmt.Println("Sync folder path:", app.syncFolderPath)

	// Create the folder if it doesn't exist
	// Create "Synced Files" folder
	// 0755: File Permission.
	// The file owner (Owner) can read, write, and execute,
	// while the group and others can read and execute but cannot write
	os.MkdirAll(app.syncFolderPath, 0755)

	// Create path to save chunks inside "File Chunks" folder
	app.chunkStoragePath = filepath.Join(
		getProjectDirectory,
		"File Chunks",
	)

	// Create "File Chunks" folder, if it does not exist
	os.MkdirAll(app.chunkStoragePath, 0755)
	app.chunkIndex = network.NewChunkFileIndex(app.chunkStoragePath)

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

	// Initialize the metadata database
	database, databaseInitializationError := InitDatabase(app.syncFolderPath)

	if databaseInitializationError != nil {
		fmt.Println("Database setup failed:", databaseInitializationError)
		app.emitSystemLog("error", "Startup", "Database initialization failed: "+databaseInitializationError.Error())
		return
	}
	app.db = database
	serviceContext, cancelNetwork := context.WithCancel(ctx)
	app.networkCancel = cancelNetwork
	deviceRegistry, deviceRegistryOpeningError := network.OpenDeviceRegistry(serviceContext, database, getProjectDirectory, 8080)
	app.deviceRegistry = deviceRegistry
	if deviceRegistry != nil {
		deviceRegistry.SetChunkFileIndex(app.chunkIndex)
	}
	if deviceRegistryOpeningError != nil {
		fmt.Println("Device registration setup failed:", deviceRegistryOpeningError)
		app.emitSystemLog("error", "Startup", "Device registration setup failed: "+deviceRegistryOpeningError.Error())
	}

	// Initialize FileWatcher function and start monitoring "Synced Files" folder at startup
	app.FileWatcher(app.syncFolderPath)

	// Start the local HTTP Server
	// Reconstruction implementation: Nisham Karki
	go network.StartServer(serviceContext, "8080", app.completeIncomingTransfer, app.deviceRegistry, app.scheduleLocalChunkInventoryReport, app.prepareFileMetadataForPeer)

	// Santosh Tripathee: check the archive and remove expired copies, now and every hour
	go app.runArchiveMaintenance(serviceContext.Done())
	app.emitSystemLog("info", "Startup", fmt.Sprintf("FileSync ready; watching %s with %d-byte chunks", app.syncFolderPath, app.effectiveChunkSize()))
}

// Rabindra Neupane
// ConfigureCoordinator applies the coordinator role or remote address from the frontend.
func (app *App) ConfigureCoordinator(coordinator bool, address string, pairingCode string) error {
	// Check that startup created the device registry.
	if app.deviceRegistry == nil {
		return fmt.Errorf("device registration is unavailable; check startup logs")
	}
	// Save the new role or coordinator address.
	configurationError := app.deviceRegistry.Configure(coordinator, address, pairingCode)
	if configurationError != nil {
		app.emitSystemLog("error", "Registration", "Role configuration failed: "+configurationError.Error())
		return configurationError
	}
	if coordinator {
		app.emitSystemLog("info", "Registration", "This device started as the coordinator")
	} else {
		app.emitSystemLog("info", "Registration", "This device switched to client mode")
	}
	return nil
}

// Rabindra Neupane
// StartCoordinatorPairing creates a temporary single-use code for one new client.
func (app *App) StartCoordinatorPairing() (network.PairingStatus, error) {
	// Check that startup created the device registry.
	if app.deviceRegistry == nil {
		return network.PairingStatus{}, fmt.Errorf("device registration is unavailable")
	}
	// Open the secure pairing window on the local coordinator.
	pairingStatus, pairingError := app.deviceRegistry.StartPairing()
	if pairingError != nil {
		app.emitSystemLog("error", "Pairing", "Could not open pairing window: "+pairingError.Error())
		return pairingStatus, pairingError
	}
	app.emitSystemLog("info", "Pairing", "Secure pairing window opened for two minutes")
	return pairingStatus, nil
}

// Rabindra Neupane
// GetCoordinatorPairingStatus returns the local pairing window for display.
func (app *App) GetCoordinatorPairingStatus() (network.PairingStatus, error) {
	// Check that startup created the device registry.
	if app.deviceRegistry == nil {
		return network.PairingStatus{}, fmt.Errorf("device registration is unavailable")
	}
	// Return the current local pairing state.
	return app.deviceRegistry.GetPairingStatus(), nil
}

// Rabindra Neupane
// RemoveRegisteredDevice revokes a client credential on the coordinator.
func (app *App) RemoveRegisteredDevice(deviceID string) error {
	// Check that startup created the device registry.
	if app.deviceRegistry == nil {
		return fmt.Errorf("device registration is unavailable")
	}
	// Remove the selected device and invalidate its future signed requests.
	revocationError := app.deviceRegistry.RevokeDevice(deviceID)
	if revocationError != nil {
		app.emitSystemLog("error", "Registration", "Device revocation failed: "+revocationError.Error())
		return revocationError
	}
	app.emitSystemLog("warn", "Registration", "A registered device was revoked")
	return nil
}

// Rabindra Neupane
// GetRegistrationStatus returns this installation's public registration state.
func (app *App) GetRegistrationStatus() (network.RegistrationStatus, error) {
	// Check that registration is available before reading its status.
	if app.deviceRegistry == nil {
		return network.RegistrationStatus{}, fmt.Errorf("device registration is unavailable; check startup logs")
	}
	// Return a safe public snapshot to the frontend.
	return app.deviceRegistry.Status(), nil
}

// Rabindra Neupane
// GetRegisteredDevices returns the coordinator's current online and offline devices.
func (app *App) GetRegisteredDevices() ([]network.Device, error) {
	// Check that registration is available before requesting devices.
	if app.deviceRegistry == nil {
		return nil, fmt.Errorf("device registration is unavailable")
	}
	// Read devices locally or from the selected coordinator.
	return app.deviceRegistry.Devices()
}

// Rabindra Neupane
// shutdown stops network and registry services before closing the database.
func (app *App) shutdown(ctx context.Context) {
	// Stop the HTTP server before closing shared services.
	if app.networkCancel != nil {
		app.networkCancel()
	}
	if app.deviceRegistry != nil {
		app.deviceRegistry.Close()
	}
	if app.fileWatcher != nil {
		app.fileWatcher.Close()
	}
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
func (app *App) completeIncomingTransfer(metadata network.FileMetadata, chunkRoot string) error {
	// Apply the verified staged chunks through receiver conflict handling.
	applyError := app.applyIncomingTransfer(metadata, chunkRoot)
	if applyError != nil {
		app.emitSystemLog("error", "Receiver", fmt.Sprintf("Incoming %s could not be applied: %v", metadata.FileName, applyError))
		return applyError
	}
	app.emitSystemLog("info", "Receiver", fmt.Sprintf("Received and SHA-256 verified %s (%d chunks)", metadata.FileName, len(metadata.ChunkHashes)))
	return nil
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
	app.autoSyncMutex.Lock()
	app.autoSyncEnabled = enabled
	app.autoSyncTarget = strings.TrimSpace(targetAddress)
	app.autoSyncMutex.Unlock()
	if enabled {
		app.emitSystemLog("info", "Auto-Sync", "Automatic sync enabled")
	} else {
		app.emitSystemLog("info", "Auto-Sync", "Automatic sync disabled")
	}
}

// Rabindra Neupane
// GetAutoSync reports whether automatic sync on file changes is enabled.
func (app *App) GetAutoSync() bool {
	app.autoSyncMutex.RLock()
	defer app.autoSyncMutex.RUnlock()
	return app.autoSyncEnabled
}

// Rabindra Neupane
// autoSyncChangedFile sends a modified file to the chosen peer or all online peers.
func (app *App) autoSyncChangedFile(fileName string) {
	app.autoSyncMutex.RLock()
	enabled := app.autoSyncEnabled
	target := app.autoSyncTarget
	app.autoSyncMutex.RUnlock()
	if !enabled || app.deviceRegistry == nil || !app.deviceRegistry.Status().Registered {
		return
	}

	// Build the list of peer addresses to notify.
	var targets []string
	if target == "" || target == "all" {
		devices, deviceListError := app.deviceRegistry.Devices()
		if deviceListError != nil {
			return
		}
		localDeviceID := app.deviceRegistry.Status().DeviceID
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
	cleanRelPath, pathError := validateSyncedRelativePath(fileName)
	if pathError != nil {
		return network.FileMetadata{}, fmt.Errorf("invalid file name")
	}
	app.fileProcessingMutex.Lock()
	defer app.fileProcessingMutex.Unlock()
	_, metadata, preparationError := app.prepareFileForSync(cleanRelPath)
	return metadata, preparationError
}

// Rabindra Neupane
// PullFile downloads missing chunks from a peer and safely applies the file here.
func (app *App) PullFile(address string, fileName string) (*SyncResult, error) {
	if !app.transferMutex.TryLock() {
		return nil, fmt.Errorf("another file transfer is already running")
	}
	defer app.transferMutex.Unlock()
	cleanRelPath, pathError := validateSyncedRelativePath(fileName)
	if pathError != nil {
		return nil, fmt.Errorf("select a valid file name")
	}
	fileName = cleanRelPath
	requestContext := app.ctx
	if requestContext == nil {
		requestContext = context.Background()
	}

	// Ask the selected peer for the current file metadata.
	transferClient := app.deviceRegistry.TransferHTTPClient()
	chunkClient := app.deviceRegistry.ChunkRetrievalHTTPClient()
	metadata, metadataFetchError := network.FetchFileMetadata(requestContext, address, fileName, transferClient)
	if metadataFetchError != nil {
		return nil, fmt.Errorf("fetch peer metadata: %w", metadataFetchError)
	}

	// Stage the pulled chunks in a temporary folder outside Synced Files.
	stagingParent := filepath.Join(app.chunkStoragePath, ".transfers")
	if stagingParentError := os.MkdirAll(stagingParent, 0755); stagingParentError != nil {
		return nil, stagingParentError
	}
	stagingPrefix := strings.NewReplacer("/", "_", "\\", "_", "*", "_").Replace(fileName)
	stagingRoot, stagingFolderError := os.MkdirTemp(stagingParent, stagingPrefix+"-pull-")
	if stagingFolderError != nil {
		return nil, stagingFolderError
	}
	defer os.RemoveAll(stagingRoot)

	stagedFileDirectory := filepath.Join(stagingRoot, filepath.FromSlash(fileName))
	if directoryCreationError := os.MkdirAll(stagedFileDirectory, 0755); directoryCreationError != nil {
		return nil, directoryCreationError
	}

	// Reuse matching local chunks first and download any missing ones from peers.
	result := &SyncResult{TotalChunks: len(metadata.ChunkHashes)}
	for chunkIndex, expectedHash := range metadata.ChunkHashes {
		chunkFileName := fmt.Sprintf("chunk_%d.chunk", chunkIndex)
		localChunkPath := filepath.Join(app.chunkStoragePath, fileName, chunkFileName)
		stagedChunkPath := filepath.Join(stagedFileDirectory, chunkFileName)

		if existingChunkData, chunkReadError := os.ReadFile(localChunkPath); chunkReadError == nil {
			localChunkDigest := sha256.Sum256(existingChunkData)
			if hex.EncodeToString(localChunkDigest[:]) == expectedHash {
				if stagedWriteError := os.WriteFile(stagedChunkPath, existingChunkData, 0644); stagedWriteError == nil {
					continue
				}
			}
		}

		// Try the selected peer first, then fall back to any online peer holding that chunk.
		chunkData, chunkFetchError := network.FetchChunkFromAddress(requestContext, address, expectedHash, chunkClient)
		if chunkFetchError != nil && app.deviceRegistry != nil && app.deviceRegistry.Status().Registered {
			if fallbackChunkData, _, fallbackError := app.deviceRegistry.RetrieveChunk(requestContext, expectedHash); fallbackError == nil {
				chunkData = fallbackChunkData
				chunkFetchError = nil
			}
		}
		if chunkFetchError != nil {
			return nil, fmt.Errorf("pull chunk %d: %w", chunkIndex, chunkFetchError)
		}
		if stagedWriteError := os.WriteFile(stagedChunkPath, chunkData, 0644); stagedWriteError != nil {
			return nil, stagedWriteError
		}
		result.ChunksSent++
		result.ChunkBytesSent += int64(len(chunkData))
	}

	// Apply the verified staged chunks through normal conflict handling.
	applyError := app.applyIncomingTransfer(metadata, stagingRoot)
	if applyError != nil {
		var syncConflictError *network.SyncConflictError
		var keepLocalError *network.KeepLocalError
		if errors.As(applyError, &syncConflictError) {
			result.ConflictFile = syncConflictError.ConflictFile
			return result, nil
		}
		if errors.As(applyError, &keepLocalError) {
			result.KeepLocal = true
			return result, nil
		}
		return nil, fmt.Errorf("apply pulled file: %w", applyError)
	}

	// Cache the accepted chunks locally and tell the coordinator what we have.
	localChunkDirectory := filepath.Join(app.chunkStoragePath, fileName)
	if cacheDirectoryError := os.MkdirAll(localChunkDirectory, 0755); cacheDirectoryError == nil {
		for chunkIndex, expectedHash := range metadata.ChunkHashes {
			chunkFileName := fmt.Sprintf("chunk_%d.chunk", chunkIndex)
			if cachedChunkData, chunkReadError := os.ReadFile(filepath.Join(stagedFileDirectory, chunkFileName)); chunkReadError == nil {
				localChunkPath := filepath.Join(localChunkDirectory, chunkFileName)
				if cacheWriteError := os.WriteFile(localChunkPath, cachedChunkData, 0644); cacheWriteError == nil && app.chunkIndex != nil {
					app.chunkIndex.Add(expectedHash, localChunkPath)
				}
			}
		}
		app.scheduleLocalChunkInventoryReport()
	}
	result.BaseUpdated = true
	app.emitSystemLog("info", "Peer Pull", fmt.Sprintf("Fetched and verified %s: downloaded %d of %d chunks (%d bytes)", fileName, result.ChunksSent, result.TotalChunks, result.ChunkBytesSent))
	return result, nil
}

// Rabindra Neupane
// GetFileSyncStatuses returns each file's sync state for the workspace table.
func (app *App) GetFileSyncStatuses() map[string]string {
	statuses := make(map[string]string)
	if app.db == nil {
		return statuses
	}
	// Check which files currently have an unresolved conflict.
	openConflicts := make(map[string]bool)
	if conflictRows, conflictQueryError := app.db.Query("SELECT DISTINCT file_id FROM conflicts WHERE status = 'open'"); conflictQueryError == nil {
		for conflictRows.Next() {
			var fileID string
			if conflictRows.Scan(&fileID) == nil {
				openConflicts[fileID] = true
			}
		}
		_ = conflictRows.Err()
		_ = conflictRows.Close()
	}
	// Compare each file's current hash against the last synced hash.
	statusRows, statusQueryError := app.db.Query(`SELECT f.id, COALESCE(f.last_synced_hash, ''), COALESCE(v.content_hash, '')
		FROM files f
		LEFT JOIN file_versions v ON v.file_id = f.id AND v.version_number = f.current_version`)
	if statusQueryError != nil {
		return statuses
	}
	defer statusRows.Close()
	for statusRows.Next() {
		var fileID, baseHash, contentHash string
		if statusRows.Scan(&fileID, &baseHash, &contentHash) != nil {
			continue
		}
		switch {
		case openConflicts[fileID]:
			statuses[fileID] = "Conflict"
		case baseHash == "":
			statuses[fileID] = "Local only"
		case baseHash == contentHash && contentHash != "":
			statuses[fileID] = "Synced"
		default:
			statuses[fileID] = "Modified"
		}
	}
	if statusRows.Err() != nil {
		return statuses
	}
	return statuses
}
