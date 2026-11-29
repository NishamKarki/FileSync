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
	transferRetryAttempts  int                    // Number of retry attempts used for transient chunk uploads.
	syncDefaultsMutex      sync.RWMutex           // Protects configurable chunk and retry defaults.
	autoSyncEnabled        bool                   // When true, file watcher pushes changes automatically
	autoSyncTarget         string                 // Peer address or "all" for automatic sync
	autoSyncMutex          sync.RWMutex           // Protects autoSyncEnabled and autoSyncTarget
	fileTimers             map[string]*time.Timer // Stores tier for files that are being modified
	timerMutex             sync.Mutex             // Protects fileTimer from being accessed by multiple go routine at the same time
	transferMutex          sync.Mutex             // Prevent overlapping outgoing transfers from this app.
	benchmarkMutex         sync.Mutex             // Serializes controlled benchmark scenarios.
	fileProcessingMutex    sync.Mutex             // Serialize watcher processing with remote apply.
	remoteFileHashes       map[string]string      // Verified remote contents, guarded by fileProcessingMutex.
	activeTransfers        sync.Map               // Tracks files with an outgoing transfer for integrity state.
	failedTransfers        sync.Map               // Stores the latest outgoing failure for workspace state.
	deviceRegistry         *network.DeviceRegistry
	chunkIndex             *network.ChunkFileIndex
	networkCancel          context.CancelFunc
	allowApplicationQuit   atomic.Bool // Lets the explicit tray Quit action bypass close-to-tray behavior.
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
// TransferProgress reports one outgoing transfer stage to the Wails workspace.
type TransferProgress struct {
	FileName         string  `json:"fileName"`
	Mode             string  `json:"mode"`
	TotalChunks      int     `json:"totalChunks"`
	ReusedChunks     int     `json:"reusedChunks"`
	ChunksSent       int     `json:"chunksSent"`
	BytesSent        int64   `json:"bytesSent"`
	TotalBytes       int64   `json:"totalBytes"`
	SpeedBytesPerSec float64 `json:"speedBytesPerSec"`
	ETASeconds       float64 `json:"etaSeconds"`
	Status           string  `json:"status"`
	Resumed          bool    `json:"resumed"`
}

// PeerDiagnosticResult reports a bounded authenticated health check for one registered peer.
type PeerDiagnosticResult struct {
	Reachable        bool   `json:"reachable"`
	LatencyMS        int64  `json:"latencyMs"`
	DeviceID         string `json:"deviceId"`
	DeviceName       string `json:"deviceName"`
	CertificateValid bool   `json:"certificateValid"`
	ErrorDetail      string `json:"errorDetail,omitempty"`
}

// Rabindra Neupane
// emitTransferProgress sends UI telemetry only when the Wails runtime is available.
func (app *App) emitTransferProgress(progress TransferProgress) {
	if app != nil && app.ctx != nil {
		runtime.EventsEmit(app.ctx, "transfer-progress", progress)
	}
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

// Rabindra Neupane
// sendPreparedFile prepares one stable snapshot and runs incremental or benchmark transfer.
// Both modes use Santosh's conflict metadata and verified acknowledgements.
func (app *App) sendPreparedFile(address, fileName string, whole bool) (syncResult *SyncResult, syncError error) {
	// Lock transfer work so two outgoing syncs cannot mix progress and state.
	if !app.transferMutex.TryLock() {
		return nil, fmt.Errorf("another file transfer is already running")
	}
	defer app.transferMutex.Unlock()
	if fileName == "" || fileName == "." || fileName == ".." || strings.ContainsAny(fileName, "/\\:\x00") {
		return nil, fmt.Errorf("select a valid file name")
	}
	// Mark this file as syncing until every transfer exit path has completed.
	app.activeTransfers.Store(fileName, struct{}{})
	app.failedTransfers.Delete(fileName)
	defer func() {
		// Clear the active marker and retain any failure for the workspace status badge.
		app.activeTransfers.Delete(fileName)
		if syncError != nil {
			app.failedTransfers.Store(fileName, syncError.Error())
		}
	}()
	// Describe the selected transfer mode before preparing the local snapshot.
	mode := "incremental"
	if whole {
		mode = "whole-file"
	}
	// Santosh Tripathee: start measuring the complete synchronization workflow.
	cpuTimeAtStart := processCPUTime()
	prepareStart := time.Now()
	// Tell the workspace that snapshot preparation has started.
	app.emitTransferProgress(TransferProgress{FileName: fileName, Mode: mode, Status: "preparing"})
	// Release the processing lock before network I/O to allow reverse transfers.
	app.fileProcessingMutex.Lock()
	chunks, metadata, filePreparationError := app.prepareFileForSync(fileName)
	app.fileProcessingMutex.Unlock()
	if filePreparationError != nil {
		// Report the preparation failure before returning it to the caller.
		app.emitTransferProgress(TransferProgress{FileName: fileName, Mode: mode, Status: "failed"})
		return nil, filePreparationError
	}
	if metadata.DeviceID == "" {
		// Report the registration failure before returning it to the caller.
		app.emitTransferProgress(TransferProgress{FileName: fileName, Mode: mode, TotalChunks: len(chunks), TotalBytes: metadata.FileSize, Status: "failed"})
		return nil, fmt.Errorf("register this device with a coordinator before sending files")
	}
	// Santosh Tripathee: record metrics after every completed or failed transfer.
	prepareTime := time.Since(prepareStart)
	transferStart := time.Now()
	defer func() {
		// Publish the final state after every measured transfer result.
		status := "completed"
		if syncError != nil {
			status = "failed"
		}
		progress := TransferProgress{FileName: fileName, Mode: mode, TotalChunks: len(chunks), TotalBytes: metadata.FileSize, Status: status}
		if syncResult != nil {
			progress.ChunksSent = syncResult.ChunksSent
			progress.BytesSent = syncResult.ChunkBytesSent
		}
		app.emitTransferProgress(progress)
		// Save the completed or failed measurement without affecting the transfer result.
		app.recordSyncPerformance(fileName, address, whole, metadata.FileSize, metadata.ChunkSize, len(chunks),
			metadataSizeBytes(metadata), prepareTime, transferStart, cpuTimeAtStart, syncResult, syncError)
	}()
	requestContext := app.ctx
	if requestContext == nil {
		requestContext = context.Background()
	}
	result := &SyncResult{TotalChunks: len(chunks)}
	app.emitTransferProgress(TransferProgress{FileName: fileName, Mode: mode, TotalChunks: len(chunks), TotalBytes: metadata.FileSize, Status: "preparing"})
	transferClient := app.deviceRegistry.TransferHTTPClient()
	if whole {
		data := make([]byte, 0, metadata.FileSize)
		for _, chunk := range chunks {
			data = append(data, chunk.Data...)
		}
		fileSendingError := network.SendFile(requestContext, address, metadata, data, transferClient)
		result.ChunksSent, result.ChunkBytesSent = len(chunks), int64(len(data))
		app.emitTransferProgress(TransferProgress{FileName: fileName, Mode: mode, TotalChunks: len(chunks), ChunksSent: len(chunks), BytesSent: int64(len(data)), TotalBytes: metadata.FileSize, Status: "verifying"})
		return app.finishOutgoingSync(fileName, metadata, result, fileSendingError)
	}
	transferPlan, transferStartError := network.StartChunkTransfer(requestContext, address, metadata, transferClient)
	if transferStartError != nil {
		return nil, fmt.Errorf("start incremental sync: %w", transferStartError)
	}
	reusedChunks := len(chunks) - len(transferPlan.NeededChunks)
	// Announce verified reuse before only the remaining chunks are uploaded.
	if reusedChunks > 0 {
		app.emitTransferProgress(TransferProgress{FileName: fileName, Mode: mode, TotalChunks: len(chunks), ReusedChunks: reusedChunks, TotalBytes: metadata.FileSize, Status: "resuming", Resumed: true})
	}
	transferProgressStart := time.Now()
	app.emitTransferProgress(TransferProgress{FileName: fileName, Mode: mode, TotalChunks: len(chunks), ReusedChunks: reusedChunks, TotalBytes: metadata.FileSize, Status: "transferring", Resumed: reusedChunks > 0})
	if chunkSendingError := sendNeededChunks(requestContext, transferClient, address, transferPlan.TransferID, transferPlan.NeededChunks, chunks, result, app.GetTransferRetryAttempts(), func(sent int, bytes int64) {
		// Derive speed and ETA from accepted chunk uploads, not optimistic queue work.
		elapsedSeconds := time.Since(transferProgressStart).Seconds()
		speed := 0.0
		eta := 0.0
		if elapsedSeconds > 0 && bytes > 0 {
			speed = float64(bytes) / elapsedSeconds
			remainingBytes := metadata.FileSize - bytes
			if speed > 0 && remainingBytes > 0 {
				eta = float64(remainingBytes) / speed
			}
		}
		app.emitTransferProgress(TransferProgress{FileName: fileName, Mode: mode, TotalChunks: len(chunks), ReusedChunks: reusedChunks, ChunksSent: sent, BytesSent: bytes, TotalBytes: metadata.FileSize, SpeedBytesPerSec: speed, ETASeconds: eta, Status: "transferring", Resumed: reusedChunks > 0})
	}); chunkSendingError != nil {
		return nil, chunkSendingError
	}
	app.emitTransferProgress(TransferProgress{FileName: fileName, Mode: mode, TotalChunks: len(chunks), ReusedChunks: reusedChunks, ChunksSent: result.ChunksSent, BytesSent: result.ChunkBytesSent, TotalBytes: metadata.FileSize, Status: "verifying", Resumed: reusedChunks > 0})
	// Even an unchanged or empty file needs explicit receiver verification.
	transferCompletionError := network.CompleteChunkTransfer(requestContext, address, transferPlan.TransferID, metadata.FileHash, transferClient)
	return app.finishOutgoingSync(fileName, metadata, result, transferCompletionError)
}

// Rabindra Neupane
// sendNeededChunks uploads missing chunks using a small worker pool so large files reuse connections cleanly.
func sendNeededChunks(requestContext context.Context, transferClient *http.Client, address, transferID string, needed []int, chunks []Chunk, result *SyncResult, retryAttempts int, reportProgress func(int, int64)) error {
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
				if uploadContext.Err() != nil {
					return
				}
				chunk := chunks[chunkIndex]
				if chunkSendError := network.SendTransferChunkWithRetries(uploadContext, address, transferID, chunkIndex, chunk.Data, retryAttempts, transferClient); chunkSendError != nil {
					errorMutex.Lock()
					if firstUploadError == nil {
						firstUploadError = fmt.Errorf("send chunk %d: %w", chunkIndex, chunkSendError)
						cancelUploads()
					}
					errorMutex.Unlock()
					return
				}
				sentChunks := sentChunkCount.Add(1)
				sentBytes := sentChunkBytes.Add(int64(len(chunk.Data)))
				// Report periodically so large files update smoothly without flooding the UI.
				if reportProgress != nil && (sentChunks%16 == 0 || sentChunks == int64(len(needed))) {
					reportProgress(int(sentChunks), sentBytes)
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

// startup is called when the wails application starts.
// Initializes main folders, database, file watcher, timer storage, and local network server

func (app *App) startup(ctx context.Context) {
	// Save the Wails context used by dialogs and frontend events.
	app.ctx = ctx

	// Initialize the map that is used to manage file processing timers.
	app.fileTimers = make(map[string]*time.Timer)
	// Allow an optional startup chunk size override through the environment.
	environmentChunkSizeSet := false
	if environmentChunkSize := strings.TrimSpace(os.Getenv("FILESYNC_CHUNK_SIZE")); environmentChunkSize != "" {
		if parsedChunkSize, chunkSizeParseError := strconv.Atoi(environmentChunkSize); chunkSizeParseError == nil && parsedChunkSize >= 1024 && parsedChunkSize <= 16<<20 {
			app.chunkSize = parsedChunkSize
			environmentChunkSizeSet = true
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
		return
	}
	app.db = database
	// Load persistent defaults after SQLite is ready; a supplied environment value stays authoritative.
	app.loadSavedSyncDefaults(environmentChunkSizeSet)
	// Start the native tray after the Wails context and preferences become available.
	app.startSystemTray()
	serviceContext, cancelNetwork := context.WithCancel(ctx)
	app.networkCancel = cancelNetwork
	deviceRegistry, deviceRegistryOpeningError := network.OpenDeviceRegistry(serviceContext, database, getProjectDirectory, 8080)
	app.deviceRegistry = deviceRegistry
	if deviceRegistry != nil {
		deviceRegistry.SetChunkFileIndex(app.chunkIndex)
	}
	if deviceRegistryOpeningError != nil {
		fmt.Println("Device registration setup failed:", deviceRegistryOpeningError)
	}

	// Initialize FileWatcher function and start monitoring "Synced Files" folder at startup
	app.FileWatcher(app.syncFolderPath)

	// Start the local HTTP Server
	// Reconstruction implementation: Nisham Karki
	go network.StartServer(serviceContext, "8080", app.completeIncomingTransfer, app.deviceRegistry, app.scheduleLocalChunkInventoryReport, app.prepareFileMetadataForPeer)

	// Santosh Tripathee: check the archive and remove expired copies, now and every hour
	go app.runArchiveMaintenance(serviceContext.Done())
}

// Rabindra Neupane
// ConfigureCoordinator applies the coordinator role or remote address from the frontend.
func (app *App) ConfigureCoordinator(coordinator bool, address string, pairingCode string) error {
	// Check that startup created the device registry.
	if app.deviceRegistry == nil {
		return fmt.Errorf("device registration is unavailable; check startup logs")
	}
	// Save the new role or coordinator address.
	return app.deviceRegistry.Configure(coordinator, address, pairingCode)
}

// SetDeviceName updates the safe public name shown to registered FileSync peers.
func (app *App) SetDeviceName(deviceName string) error {
	// Check that startup created the registry before changing its persisted identity.
	if app.deviceRegistry == nil {
		return fmt.Errorf("device registration is unavailable")
	}
	// Save the display name through the registry so the next heartbeat advertises it.
	return app.deviceRegistry.SetDisplayName(deviceName)
}

// ClearCoordinatorCredentials removes saved client pairing and trusted coordinator identity.
func (app *App) ClearCoordinatorCredentials() error {
	// Check that startup created the registry before removing persisted credentials.
	if app.deviceRegistry == nil {
		return fmt.Errorf("device registration is unavailable")
	}
	// Return this client to a safe unconfigured state without deleting local synchronized files.
	return app.deviceRegistry.ClearClientCredentials()
}

// Rabindra Neupane
// StartCoordinatorPairing creates a temporary single-use code for one new client.
func (app *App) StartCoordinatorPairing() (network.PairingStatus, error) {
	// Check that startup created the device registry.
	if app.deviceRegistry == nil {
		return network.PairingStatus{}, fmt.Errorf("device registration is unavailable")
	}
	// Open the secure pairing window on the local coordinator.
	return app.deviceRegistry.StartPairing()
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
	return app.deviceRegistry.RevokeDevice(deviceID)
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

// TestPeerConnection verifies an authenticated HTTPS round trip to one registered peer.
func (app *App) TestPeerConnection(address string) (PeerDiagnosticResult, error) {
	// Reject incomplete or unsafe peer addresses before using them in a request.
	if _, _, addressSplitError := net.SplitHostPort(strings.TrimSpace(address)); addressSplitError != nil {
		return PeerDiagnosticResult{ErrorDetail: "Enter an IP address and port."}, fmt.Errorf("invalid peer address: %w", addressSplitError)
	}
	if app.deviceRegistry == nil || !app.deviceRegistry.Status().Registered {
		return PeerDiagnosticResult{ErrorDetail: "This device is not registered."}, fmt.Errorf("peer diagnostics require device registration")
	}
	// Find the registered identity so the result can show the expected peer ID.
	result := PeerDiagnosticResult{}
	if devices, deviceListError := app.deviceRegistry.Devices(); deviceListError == nil {
		for _, device := range devices {
			if net.JoinHostPort(device.DeviceIP, strconv.Itoa(device.DevicePort)) == address {
				result.DeviceID = device.DeviceID
				result.DeviceName = device.DeviceName
				break
			}
		}
	}
	// Use the existing mTLS client so success proves certificate authentication too.
	diagnosticStart := time.Now()
	pingResponse, pingError := network.PingDevice(address, app.deviceRegistry.TransferHTTPClient())
	result.LatencyMS = time.Since(diagnosticStart).Milliseconds()
	if pingError != nil {
		result.ErrorDetail = pingError.Error()
		return result, nil
	}
	// Mark only a successful mTLS ping as reachable and certificate-valid.
	result.Reachable = pingResponse.Success
	result.CertificateValid = pingResponse.Success
	if pingResponse.DeviceName != "" {
		result.DeviceName = pingResponse.DeviceName
	}
	return result, nil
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

// beforeClose hides the desktop window when the user enabled close-to-tray behavior.
func (app *App) beforeClose(ctx context.Context) bool {
	// Allow only the explicit tray Quit command to shut down all FileSync services.
	if app.allowApplicationQuit.Load() {
		return false
	}
	// Keep local receiving and automatic sync available while the window stays out of the way.
	if app.ShouldCloseToTray() {
		runtime.WindowHide(ctx)
		return true
	}
	return false
}

// Rabindra Neupane
// Reconstruction implementation: Nisham Karki
// Network integration: Rabindra Neupane
// completeIncomingTransfer applies a receiver transfer after chunk verification.
func (app *App) completeIncomingTransfer(metadata network.FileMetadata, chunkRoot string) error {
	// Apply the verified staged chunks through receiver conflict handling.
	return app.applyIncomingTransfer(metadata, chunkRoot)
}

// Rabindra Neupane
// DiscoverDevices scans the local subnet for FileSync devices.
func (app *App) DiscoverDevices() []network.Device {
	// Scan the local subnet through the network package.
	return network.DiscoverDevices()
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
	// Save the current automatic-sync choice before updating in-memory transfer behavior.
	_ = app.saveAppSetting(syncAutoEnabledSettingKey, strconv.FormatBool(enabled))
	app.autoSyncMutex.Lock()
	app.autoSyncEnabled = enabled
	app.autoSyncTarget = strings.TrimSpace(targetAddress)
	app.autoSyncMutex.Unlock()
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
	if fileName == "" || fileName == "." || fileName == ".." || strings.ContainsAny(fileName, "/\\:\x00") {
		return network.FileMetadata{}, fmt.Errorf("invalid file name")
	}
	app.fileProcessingMutex.Lock()
	defer app.fileProcessingMutex.Unlock()
	_, metadata, preparationError := app.prepareFileForSync(fileName)
	return metadata, preparationError
}

// Rabindra Neupane
// PullFile downloads missing chunks from a peer and safely applies the file here.
func (app *App) PullFile(address string, fileName string) (*SyncResult, error) {
	if !app.transferMutex.TryLock() {
		return nil, fmt.Errorf("another file transfer is already running")
	}
	defer app.transferMutex.Unlock()
	if fileName == "" || fileName == "." || fileName == ".." || strings.ContainsAny(fileName, "/\\:\x00") {
		return nil, fmt.Errorf("select a valid file name")
	}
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
	stagingRoot, stagingFolderError := os.MkdirTemp(stagingParent, strings.ReplaceAll(fileName, "*", "_")+"-pull-")
	if stagingFolderError != nil {
		return nil, stagingFolderError
	}
	defer os.RemoveAll(stagingRoot)

	stagedFileDirectory := filepath.Join(stagingRoot, fileName)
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
		// Read the in-memory transfer markers before selecting the visible file state.
		_, syncing := app.activeTransfers.Load(fileID)
		_, failed := app.failedTransfers.Load(fileID)
		switch {
		case syncing:
			statuses[fileID] = "Syncing"
		case openConflicts[fileID]:
			statuses[fileID] = "Conflict"
		case failed:
			statuses[fileID] = "Failed"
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
