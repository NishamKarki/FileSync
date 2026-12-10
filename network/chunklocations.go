// Author: Rabindra Neupane

// Chunk recovery looks up verified files by SHA-256 and tracks which peers advertise them.
// Index and database lookups support local caching and distributed fallback.

package network

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"database/sql"
	"encoding/hex"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// Rabindra Neupane
// ChunkFileIndex keeps an in-memory map from SHA-256 hash to chunk file path so downloads skip disk scans.
type ChunkFileIndex struct {
	chunkIndexMutex        sync.RWMutex
	workspaceRootDirectory string
	acceptedChunkPaths     map[string]string
}

// Rabindra Neupane
// NewChunkFileIndex creates the chunk index and loads existing accepted chunks.
func NewChunkFileIndex(acceptedChunkRoot string) *ChunkFileIndex {
	// Load existing paths for callers that need the cache immediately.
	indexedChunkCache := NewEmptyChunkFileIndex(acceptedChunkRoot)
	indexedChunkCache.Warm(context.Background())
	return indexedChunkCache
}

// NewEmptyChunkFileIndex creates an index without reading the cache from disk.
// The caller can decide when to populate the returned index.
func NewEmptyChunkFileIndex(acceptedChunkRoot string) *ChunkFileIndex {
	// Normalize the cache root so new chunks can be indexed immediately.
	return &ChunkFileIndex{
		workspaceRootDirectory: filepath.Clean(acceptedChunkRoot),
		acceptedChunkPaths:     make(map[string]string),
	}
}

// isIndexablePath verifies that a path stays inside the accepted File Chunks folder and outside .transfers.
func (indexedChunkCache *ChunkFileIndex) isIndexablePath(chunkCandidatePath string) (string, bool) {
	// Reject empty candidates and indexes without a configured cache root.
	if indexedChunkCache == nil || indexedChunkCache.workspaceRootDirectory == "" || chunkCandidatePath == "" {
		return "", false
	}
	chunkCleanPath := filepath.Clean(chunkCandidatePath)
	chunkRelativePath, relativePathError := filepath.Rel(indexedChunkCache.workspaceRootDirectory, chunkCleanPath)
	if relativePathError != nil || chunkRelativePath == "." || strings.HasPrefix(chunkRelativePath, "..") {
		return "", false
	}
	chunkPathParts := strings.Split(chunkRelativePath, string(filepath.Separator))
	if len(chunkPathParts) < 2 || chunkPathParts[0] == ".transfers" {
		return "", false
	}
	return chunkCleanPath, true
}

// Rabindra Neupane
// Warm scans existing accepted chunk folders once at startup to populate the index.
func (indexedChunkCache *ChunkFileIndex) Warm(activeRequestContext context.Context) {
	// Avoid starting a scan after the application shuts down.
	if indexedChunkCache == nil || indexedChunkCache.workspaceRootDirectory == "" || activeRequestContext.Err() != nil {
		return
	}
	chunkFileFolders, rootReadError := os.ReadDir(indexedChunkCache.workspaceRootDirectory)
	if rootReadError != nil {
		return
	}
	chunkDiscoveredPaths := make(map[string]string)
	// Scan published cache folders and skip temporary transfers.
	for _, rangeValueFolder := range chunkFileFolders {
		if !rangeValueFolder.IsDir() || rangeValueFolder.Name() == ".transfers" {
			continue
		}
		inventoryFolderPath := filepath.Join(indexedChunkCache.workspaceRootDirectory, rangeValueFolder.Name())
		acceptedChunkEntries, folderReadError := os.ReadDir(inventoryFolderPath)
		if folderReadError != nil {
			continue
		}
		for _, currentListEntry := range acceptedChunkEntries {
			// Stop between reads when FileSync shuts down.
			if activeRequestContext.Err() != nil {
				return
			}
			if currentListEntry.IsDir() || !strings.HasSuffix(currentListEntry.Name(), ".chunk") {
				continue
			}
			acceptedChunkPath := filepath.Join(inventoryFolderPath, currentListEntry.Name())
			verifiedChunkData, chunkReadError := readBoundedChunk(acceptedChunkPath)
			if chunkReadError != nil {
				continue
			}
			chunkHashBytes := sha256.Sum256(verifiedChunkData)
			chunkDiscoveredPaths[hex.EncodeToString(chunkHashBytes[:])] = acceptedChunkPath
		}
	}
	indexedChunkCache.chunkIndexMutex.Lock()
	// Keep paths recorded by a transfer while the old cache was being scanned.
	for expectedChunkDigest, inventoryChunkPath := range chunkDiscoveredPaths {
		if _, hasExistingRecord := indexedChunkCache.acceptedChunkPaths[expectedChunkDigest]; !hasExistingRecord {
			indexedChunkCache.acceptedChunkPaths[expectedChunkDigest] = inventoryChunkPath
		}
	}
	indexedChunkCache.chunkIndexMutex.Unlock()
}

// Rabindra Neupane
// Add records the disk path for one verified chunk hash.
func (indexedChunkCache *ChunkFileIndex) Add(expectedChunkDigest, workspaceFilePath string) {
	// Validate the hash before adding its path to the index.
	if indexedChunkCache == nil || !validLocationHash(expectedChunkDigest) {
		return
	}
	chunkSafePath, chunkPathAllowed := indexedChunkCache.isIndexablePath(workspaceFilePath)
	if !chunkPathAllowed {
		return
	}
	indexedChunkCache.chunkIndexMutex.Lock()
	indexedChunkCache.acceptedChunkPaths[expectedChunkDigest] = chunkSafePath
	indexedChunkCache.chunkIndexMutex.Unlock()
}

// Rabindra Neupane
// RemovePath removes any index entry pointing to workspaceFilePath.
func (indexedChunkCache *ChunkFileIndex) RemovePath(workspaceFilePath string) {
	if indexedChunkCache == nil || workspaceFilePath == "" {
		return
	}
	chunkCleanTarget := filepath.Clean(workspaceFilePath)
	indexedChunkCache.chunkIndexMutex.Lock()
	// Remove every hash entry that points at the file being removed.
	for expectedChunkDigest, chunkStoredPath := range indexedChunkCache.acceptedChunkPaths {
		if chunkStoredPath == chunkCleanTarget {
			delete(indexedChunkCache.acceptedChunkPaths, expectedChunkDigest)
		}
	}
	indexedChunkCache.chunkIndexMutex.Unlock()
}

// Rabindra Neupane
// RemoveDir removes all indexed chunk paths stored inside chunkDirectoryPath.
func (indexedChunkCache *ChunkFileIndex) RemoveDir(chunkDirectoryPath string) {
	// Skip directory removal when the index or target is unavailable.
	if indexedChunkCache == nil || chunkDirectoryPath == "" {
		return
	}
	chunkCleanDirectory := filepath.Clean(chunkDirectoryPath)
	chunkDirectoryPrefix := chunkCleanDirectory + string(filepath.Separator)
	indexedChunkCache.chunkIndexMutex.Lock()
	for expectedChunkDigest, chunkStoredPath := range indexedChunkCache.acceptedChunkPaths {
		if chunkStoredPath == chunkCleanDirectory || strings.HasPrefix(chunkStoredPath, chunkDirectoryPrefix) {
			delete(indexedChunkCache.acceptedChunkPaths, expectedChunkDigest)
		}
	}
	indexedChunkCache.chunkIndexMutex.Unlock()
}

// Rabindra Neupane
// Lookup returns the saved file path for a chunk hash if it is indexed.
func (indexedChunkCache *ChunkFileIndex) Lookup(expectedChunkDigest string) (string, bool) {
	// Check the supplied hash before looking up its cached path.
	if indexedChunkCache == nil || !validLocationHash(expectedChunkDigest) {
		return "", false
	}
	indexedChunkCache.chunkIndexMutex.RLock()
	chunkStoredPath, hasMatchingEntry := indexedChunkCache.acceptedChunkPaths[expectedChunkDigest]
	indexedChunkCache.chunkIndexMutex.RUnlock()
	return chunkStoredPath, hasMatchingEntry
}

// Rabindra Neupane
// sqliteChunkInventory keeps the coordinator's device-to-chunk inventory
// in the same persistent database as device registration.
type sqliteChunkInventory struct {
	chunkInventoryDatabase *sql.DB
}

// Rabindra Neupane
// newLiteInventory creates the persistent inventory table and its
// hash index before chunk-location requests are accepted.
func newLiteInventory(liteInventoryDatabase *sql.DB) (*sqliteChunkInventory, error) {
	// Reject startup without the shared FileSync database.
	if liteInventoryDatabase == nil {
		return nil, fmt.Errorf("chunk-location database is unavailable")
	}

	// Create one unique device-and-hash row for every reported chunk location.
	if _, tableCreationError := liteInventoryDatabase.Exec(`CREATE TABLE IF NOT EXISTS chunk_locations (
		device_id TEXT NOT NULL,
		chunk_hash TEXT NOT NULL,
		PRIMARY KEY (device_id, chunk_hash)
	)`); tableCreationError != nil {
		return nil, fmt.Errorf("create chunk-location table: %w", tableCreationError)
	}

	// Index hash lookups because reconstruction searches by chunk hash.
	if _, indexCreationError := liteInventoryDatabase.Exec(`CREATE INDEX IF NOT EXISTS idx_chunk_locations_hash
		ON chunk_locations(chunk_hash)`); indexCreationError != nil {
		return nil, fmt.Errorf("create chunk-location index: %w", indexCreationError)
	}

	// Return the ready persistent store.
	return &sqliteChunkInventory{chunkInventoryDatabase: liteInventoryDatabase}, nil
}

// Rabindra Neupane
// ReplaceDeviceChunks atomically replaces one device's complete inventory.
func (deviceChunksStore *sqliteChunkInventory) ReplaceDeviceChunks(chunkRequestContext context.Context, chunkDeviceID string, reportedChunkHashes []string) error {
	// Start one transaction so readers never observe a partially replaced list.
	chunkDatabaseTransaction, transactionStartError := deviceChunksStore.chunkInventoryDatabase.BeginTx(chunkRequestContext, nil)
	if transactionStartError != nil {
		return transactionStartError
	}
	defer chunkDatabaseTransaction.Rollback()

	// Remove locations the device no longer reports.
	if _, inventoryDeletionError := chunkDatabaseTransaction.ExecContext(chunkRequestContext, "DELETE FROM chunk_locations WHERE device_id=?", chunkDeviceID); inventoryDeletionError != nil {
		return inventoryDeletionError
	}

	// Insert every verified unique hash from the replacement inventory.
	for _, expectedChunkDigest := range reportedChunkHashes {
		if _, inventoryInsertError := chunkDatabaseTransaction.ExecContext(chunkRequestContext,
			"INSERT INTO chunk_locations(device_id,chunk_hash) VALUES(?,?)", chunkDeviceID, expectedChunkDigest); inventoryInsertError != nil {
			return inventoryInsertError
		}
	}

	// Publish the replacement only after every row is stored.
	return chunkDatabaseTransaction.Commit()
}

// Rabindra Neupane
// DeviceIDsForChunk returns each device that most recently reported the hash.
func (forChunkStore *sqliteChunkInventory) DeviceIDsForChunk(chunkRequestContext context.Context, expectedChunkDigest string) ([]string, error) {
	// Read matching device IDs in stable order for predictable peer selection.
	chunkLocationRows, locationQueryError := forChunkStore.chunkInventoryDatabase.QueryContext(chunkRequestContext,
		"SELECT device_id FROM chunk_locations WHERE chunk_hash=? ORDER BY device_id", expectedChunkDigest)
	if locationQueryError != nil {
		return nil, locationQueryError
	}
	defer chunkLocationRows.Close()

	// Collect every matching registered-device identity.
	deviceIDs := make([]string, 0)
	for chunkLocationRows.Next() {
		var chunkDeviceID string
		if idReadingError := chunkLocationRows.Scan(&chunkDeviceID); idReadingError != nil {
			return nil, idReadingError
		}
		deviceIDs = append(deviceIDs, chunkDeviceID)
	}
	if locationRowsError := chunkLocationRows.Err(); locationRowsError != nil {
		return nil, locationRowsError
	}
	return deviceIDs, nil
}

// Reuse connections when reconstruction retrieves many chunks from one peer.
var chunkRetrievalClient = &http.Client{
	Transport: &http.Transport{
		Proxy:               nil,
		MaxIdleConnsPerHost: 8,
		TLSClientConfig:     &tls.Config{MinVersion: tls.VersionTLS12},
	},
	Timeout: 10 * time.Second,
	CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	},
}

// Rabindra Neupane
// validLocationHash checks that a chunk hash is a lowercase SHA-256 value.
func validLocationHash(expectedFileDigest string) bool {
	// Decode the value and require exactly 32 lowercase SHA-256 bytes.
	chunkDecodedHash, hashDecodingError := hex.DecodeString(expectedFileDigest)
	return hashDecodingError == nil && len(chunkDecodedHash) == 32 && expectedFileDigest == strings.ToLower(expectedFileDigest)
}

// Rabindra Neupane
// ReportChunks replaces this device's chunk inventory on the coordinator.
// An empty slice clears locations that the device no longer stores.
func (reportChunksRegistry *DeviceRegistry) ReportChunks(chunkRequestContext context.Context, reportedChunkHashes []string) error {
	// Read the current identity and coordinator selection.
	chunkRegistrationStatus := reportChunksRegistry.Status()
	if !chunkRegistrationStatus.Registered || chunkRegistrationStatus.DeviceID == "" {
		return fmt.Errorf("register this device before reporting chunks")
	}

	// Validate and deduplicate hashes before sending or saving the inventory.
	uniqueChunkHashes := make([]string, 0, len(reportedChunkHashes))
	seenChunkHashes := make(map[string]bool, len(reportedChunkHashes))
	for _, expectedChunkDigest := range reportedChunkHashes {
		if !validLocationHash(expectedChunkDigest) {
			return fmt.Errorf("chunk hashes must be lowercase SHA-256 hexadecimal strings")
		}
		if !seenChunkHashes[expectedChunkDigest] {
			uniqueChunkHashes = append(uniqueChunkHashes, expectedChunkDigest)
			seenChunkHashes[expectedChunkDigest] = true
		}
	}

	// Update coordinator storage directly when this device owns the registry.
	if chunkRegistrationStatus.Coordinator {
		reportChunksRegistry.registryMutexValue.Lock()
		coordinatorInventoryStore := reportChunksRegistry.peerInventoryStore
		reportChunksRegistry.registryMutexValue.Unlock()
		if coordinatorInventoryStore == nil {
			return fmt.Errorf("coordinator chunk-location storage is not connected")
		}
		return coordinatorInventoryStore.ReplaceDeviceChunks(chunkRequestContext, chunkRegistrationStatus.DeviceID, uniqueChunkHashes)
	}

	// Send the complete inventory to the selected coordinator.
	chunkReportReport := ChunkReport{DeviceID: chunkRegistrationStatus.DeviceID, ChunkHashes: uniqueChunkHashes}
	var currentOperationResult struct {
		Accepted   bool `json:"accepted"`
		ChunkCount int  `json:"chunkCount"`
	}
	if chunkReportError := reportChunksRegistry.sendRegistryRequest(chunkRequestContext, chunkRegistrationStatus.CoordinatorAddress, "/chunks/report", chunkReportReport, &currentOperationResult); chunkReportError != nil {
		return chunkReportError
	}
	if !currentOperationResult.Accepted || currentOperationResult.ChunkCount != len(uniqueChunkHashes) {
		return fmt.Errorf("coordinator did not accept the complete chunk inventory")
	}
	return nil
}

// Rabindra Neupane
// LocateChunk returns online registered devices that report a verified chunk.
func (locateChunkRegistry *DeviceRegistry) LocateChunk(chunkRequestContext context.Context, expectedChunkDigest string) ([]Device, error) {
	// Validate the requested hash before querying local or remote storage.
	if !validLocationHash(expectedChunkDigest) {
		return nil, fmt.Errorf("provide a lowercase SHA-256 hash")
	}
	chunkRegistrationStatus := locateChunkRegistry.Status()
	if !chunkRegistrationStatus.Registered || chunkRegistrationStatus.DeviceID == "" {
		return nil, fmt.Errorf("register this device before locating chunks")
	}

	// Query coordinator storage directly when this device owns the registry.
	if chunkRegistrationStatus.Coordinator {
		locateChunkRegistry.registryMutexValue.Lock()
		coordinatorInventoryStore := locateChunkRegistry.peerInventoryStore
		locateChunkRegistry.registryMutexValue.Unlock()
		if coordinatorInventoryStore == nil {
			return nil, fmt.Errorf("coordinator chunk-location storage is not connected")
		}
		deviceIDs, deviceIError := coordinatorInventoryStore.DeviceIDsForChunk(chunkRequestContext, expectedChunkDigest)
		if deviceIError != nil {
			return nil, deviceIError
		}
		chunkRegisteredDevices, registryReadingError := locateChunkRegistry.readRegisteredDevices(chunkRequestContext)
		if registryReadingError != nil {
			return nil, registryReadingError
		}
		devicesHoldingChunk := make(map[string]bool, len(deviceIDs))
		for _, chunkDeviceID := range deviceIDs {
			devicesHoldingChunk[chunkDeviceID] = true
		}
		locateChunkLocations := make([]Device, 0)
		for _, chunkRegisteredDevice := range chunkRegisteredDevices {
			if chunkRegisteredDevice.DeviceOnline && devicesHoldingChunk[chunkRegisteredDevice.DeviceID] {
				locateChunkLocations = append(locateChunkLocations, chunkRegisteredDevice)
			}
		}
		return locateChunkLocations, nil
	}

	// Ask the selected coordinator for currently available chunk sources.
	var chunkLocationsValue ChunkLocations
	chunkRequestPath := "/chunks/locations?hash=" + expectedChunkDigest
	if locationRequestError := locateChunkRegistry.sendRegistryRequest(chunkRequestContext, chunkRegistrationStatus.CoordinatorAddress, chunkRequestPath, nil, &chunkLocationsValue); locationRequestError != nil {
		return nil, locationRequestError
	}
	if chunkLocationsValue.ChunkHash != expectedChunkDigest {
		return nil, fmt.Errorf("coordinator returned locations for a different chunk")
	}
	if chunkLocationsValue.Devices == nil {
		chunkLocationsValue.Devices = make([]Device, 0)
	}
	return chunkLocationsValue.Devices, nil
}

// Rabindra Neupane
// RetrieveChunk locates online peers and returns the first valid chunk copy.
// Each downloaded result is hashed again before FileSync accepts its bytes.
func (retrieveChunkRegistry *DeviceRegistry) RetrieveChunk(chunkRequestContext context.Context, expectedChunkDigest string) ([]byte, Device, error) {
	// Ask the coordinator for currently available sources.
	chunkAvailableDevices, chunkLocationError := retrieveChunkRegistry.LocateChunk(chunkRequestContext, expectedChunkDigest)
	if chunkLocationError != nil {
		return nil, Device{}, chunkLocationError
	}
	if len(chunkAvailableDevices) == 0 {
		return nil, Device{}, fmt.Errorf("no online device contains chunk %s", expectedChunkDigest)
	}

	// Try each source until one returns the exact requested chunk over mTLS.
	inventoryRetrievalClient := retrieveChunkRegistry.ChunkRetrievalHTTPClient()
	var lastRetrievalError error
	for _, chunkAvailableDevice := range chunkAvailableDevices {
		verifiedChunkData, chunkRetrievalError := retrieveDeviceChunk(chunkRequestContext, inventoryRetrievalClient, chunkAvailableDevice, expectedChunkDigest)
		if chunkRetrievalError == nil {
			return verifiedChunkData, chunkAvailableDevice, nil
		}
		lastRetrievalError = chunkRetrievalError
	}

	// Return the last peer failure after every available source was attempted.
	return nil, Device{}, fmt.Errorf("cannot retrieve chunk %s from any online device: %w", expectedChunkDigest, lastRetrievalError)
}

// Rabindra Neupane
// retrieveDeviceChunk downloads one bounded chunk over HTTPS/mTLS and verifies its hash.
func retrieveDeviceChunk(chunkRequestContext context.Context, inventoryHTTPClient *http.Client, registeredPeerDevice Device, expectedChunkDigest string) ([]byte, error) {
	// Reject incomplete or offline coordinator records before making a request.
	if !registeredPeerDevice.DeviceOnline || registeredPeerDevice.DeviceIP == "" || registeredPeerDevice.DevicePort < 1 || registeredPeerDevice.DevicePort > 65535 {
		return nil, fmt.Errorf("device %q is not an available chunk source", registeredPeerDevice.DeviceName)
	}
	if inventoryHTTPClient == nil {
		inventoryHTTPClient = chunkRetrievalClient
	}

	// Create a bounded HTTPS request to the selected peer's chunk endpoint.
	chunkRequestAddress := "https://" + net.JoinHostPort(registeredPeerDevice.DeviceIP, fmt.Sprintf("%d", registeredPeerDevice.DevicePort)) + "/chunks/data?hash=" + expectedChunkDigest
	chunkHTTPRequest, requestCreationError := http.NewRequestWithContext(chunkRequestContext, http.MethodGet, chunkRequestAddress, nil)
	if requestCreationError != nil {
		return nil, requestCreationError
	}
	// Download the candidate chunk from this peer.
	chunkHTTPResponse, chunkRequestError := inventoryHTTPClient.Do(chunkHTTPRequest)
	if chunkRequestError != nil {
		return nil, fmt.Errorf("request chunk from %s: %w", registeredPeerDevice.DeviceName, chunkRequestError)
	}
	defer chunkHTTPResponse.Body.Close()
	if chunkHTTPResponse.StatusCode != http.StatusOK {
		chunkResponseDetails, _ := io.ReadAll(io.LimitReader(chunkHTTPResponse.Body, 4096))
		return nil, fmt.Errorf("device %s returned %s: %s", registeredPeerDevice.DeviceName, chunkHTTPResponse.Status, strings.TrimSpace(string(chunkResponseDetails)))
	}

	// Read one byte beyond the chunk limit so oversized responses are rejected.
	verifiedChunkData, chunkReadingError := io.ReadAll(io.LimitReader(chunkHTTPResponse.Body, maxChunkSize+1))
	if chunkReadingError != nil {
		return nil, chunkReadingError
	}
	if len(verifiedChunkData) > maxChunkSize {
		return nil, fmt.Errorf("device %s returned a chunk larger than the transfer limit", registeredPeerDevice.DeviceName)
	}

	// Verify the peer returned the exact content requested by hash.
	chunkDownloadedHash := sha256.Sum256(verifiedChunkData)
	if hex.EncodeToString(chunkDownloadedHash[:]) != expectedChunkDigest {
		return nil, fmt.Errorf("device %s returned a chunk with the wrong SHA-256 hash", registeredPeerDevice.DeviceName)
	}
	return verifiedChunkData, nil
}

// Rabindra Neupane
// chunkDataHandler serves verified accepted chunks by content hash over mTLS using
// an indexed path lookup rather than walking and hashing all chunks per request.
func chunkDataHandler(chunkProjectRoot string, dataHandlerRegistry *DeviceRegistry, indexedChunkCache *ChunkFileIndex) http.HandlerFunc {
	// Keep the accepted chunk root fixed when the server route is created.
	acceptedChunkRoot := filepath.Join(chunkProjectRoot, "File Chunks")
	if indexedChunkCache == nil {
		indexedChunkCache = NewChunkFileIndex(acceptedChunkRoot)
	}
	return func(chunkResponseWriter http.ResponseWriter, dataHandlerRequest *http.Request) {
		// Allow only read requests for peer chunk retrieval.
		if dataHandlerRequest.Method != http.MethodGet {
			chunkResponseWriter.Header().Set("Allow", http.MethodGet)
			http.Error(chunkResponseWriter, "Only GET requests are allowed", http.StatusMethodNotAllowed)
			return
		}
		if _, authenticatePeerError := authenticatePeerMTLS(dataHandlerRegistry, dataHandlerRequest, ""); authenticatePeerError != nil {
			http.Error(chunkResponseWriter, authenticatePeerError.Error(), http.StatusUnauthorized)
			return
		}

		// Validate the requested SHA-256 value before checking the index.
		chunkRequestedHash := dataHandlerRequest.URL.Query().Get("hash")
		if !validLocationHash(chunkRequestedHash) {
			http.Error(chunkResponseWriter, "Provide a lowercase SHA-256 hash", http.StatusBadRequest)
			return
		}

		// Read the chunk path straight from memory without scanning the folder.
		acceptedChunkPath, hasMatchingEntry := indexedChunkCache.Lookup(chunkRequestedHash)
		if !hasMatchingEntry {
			http.Error(chunkResponseWriter, "Chunk not found", http.StatusNotFound)
			return
		}
		if _, chunkPathAllowed := indexedChunkCache.isIndexablePath(acceptedChunkPath); !chunkPathAllowed {
			indexedChunkCache.RemovePath(acceptedChunkPath)
			http.Error(chunkResponseWriter, "Chunk not found", http.StatusNotFound)
			return
		}
		verifiedChunkData, chunkReadingError := readBoundedChunk(acceptedChunkPath)
		if chunkReadingError != nil {
			indexedChunkCache.RemovePath(acceptedChunkPath)
			http.Error(chunkResponseWriter, "Chunk not found", http.StatusNotFound)
			return
		}
		chunkStoredHash := sha256.Sum256(verifiedChunkData)
		if hex.EncodeToString(chunkStoredHash[:]) != chunkRequestedHash {
			indexedChunkCache.RemovePath(acceptedChunkPath)
			http.Error(chunkResponseWriter, "Chunk not found", http.StatusNotFound)
			return
		}
		chunkResponseWriter.Header().Set("Content-Type", "application/octet-stream")
		chunkResponseWriter.Header().Set("X-Chunk-SHA256", chunkRequestedHash)
		chunkResponseWriter.WriteHeader(http.StatusOK)
		_, _ = chunkResponseWriter.Write(verifiedChunkData)
	}
}

// Rabindra Neupane
// readBoundedChunk reads one local chunk without exceeding the transfer limit.
func readBoundedChunk(acceptedChunkPath string) ([]byte, error) {
	// Open the candidate chunk and close it after the bounded read.
	acceptedChunkFile, chunkOpeningError := os.Open(acceptedChunkPath)
	if chunkOpeningError != nil {
		return nil, chunkOpeningError
	}
	defer acceptedChunkFile.Close()

	// Read one extra byte so an oversized local file cannot be served.
	verifiedChunkData, chunkReadingError := io.ReadAll(io.LimitReader(acceptedChunkFile, maxChunkSize+1))
	if chunkReadingError != nil {
		return nil, chunkReadingError
	}
	if len(verifiedChunkData) > maxChunkSize {
		return nil, fmt.Errorf("chunk exceeds transfer limit")
	}
	return verifiedChunkData, nil
}

// Rabindra Neupane
// receiveChunkInventory records the chunks stored by a registered device.
func (chunkInventoryRegistry *DeviceRegistry) receiveChunkInventory(chunkResponseWriter http.ResponseWriter, chunkInventoryRequest *http.Request) {
	// Allow only POST requests when reporting chunks.
	if chunkInventoryRequest.Method != http.MethodPost {
		chunkResponseWriter.Header().Set("Allow", http.MethodPost)
		http.Error(chunkResponseWriter, "Only POST requests are allowed", http.StatusMethodNotAllowed)
		return
	}
	if _, authenticatePeerError := authenticatePeerMTLS(chunkInventoryRegistry, chunkInventoryRequest, ""); authenticatePeerError != nil {
		http.Error(chunkResponseWriter, authenticatePeerError.Error(), http.StatusUnauthorized)
		return
	}
	// Preserve the exact body before decoding and authenticating it.
	chunkRequestBody, readAuthenticationError := readAuthenticationBody(chunkResponseWriter, chunkInventoryRequest)
	if readAuthenticationError != nil {
		http.Error(chunkResponseWriter, "Cannot read chunk report", http.StatusBadRequest)
		return
	}
	// Read the device identity and complete chunk inventory.
	var chunkInventoryReport ChunkReport
	reportReadingError := readTransferJSON(chunkResponseWriter, chunkInventoryRequest, &chunkInventoryReport)
	// Require a complete registered identity and a non-nil inventory list.
	if reportReadingError != nil || chunkInventoryReport.DeviceID == "" || chunkInventoryReport.ChunkHashes == nil {
		http.Error(chunkResponseWriter, "Provide deviceId and chunkHashes (use [] to clear inventory)", http.StatusBadRequest)
		return
	}
	// Verify the signed device identity before accepting its inventory.
	registeredDeviceID, reportAuthenticationError := chunkInventoryRegistry.authenticateRegisteredRequest(chunkInventoryRequest, chunkRequestBody, chunkInventoryReport.DeviceID)
	if reportAuthenticationError != nil {
		http.Error(chunkResponseWriter, reportAuthenticationError.Error(), http.StatusUnauthorized)
		return
	}

	// Validate and deduplicate the reported chunk hashes.
	reportedChunkHashes := make([]string, 0, len(chunkInventoryReport.ChunkHashes))
	chunkSeenHashes := make(map[string]bool)
	// Check every reported hash before saving the complete inventory.
	for _, expectedChunkDigest := range chunkInventoryReport.ChunkHashes {
		// Reject any value that is not a lowercase SHA-256 hash.
		if !validLocationHash(expectedChunkDigest) {
			http.Error(chunkResponseWriter, "Chunk hashes must be lowercase SHA-256 hexadecimal strings", http.StatusBadRequest)
			return
		}
		// Add each valid hash only once.
		if !chunkSeenHashes[expectedChunkDigest] {
			reportedChunkHashes = append(reportedChunkHashes, expectedChunkDigest)
			chunkSeenHashes[expectedChunkDigest] = true
		}
	}
	// Lock the registry while checking storage and coordinator state.
	chunkInventoryRegistry.registryMutexValue.Lock()
	coordinatorInventoryStore := chunkInventoryRegistry.peerInventoryStore
	chunkIsCoordinator := chunkInventoryRegistry.currentDeviceSettings.Coordinator
	chunkInventoryRegistry.registryMutexValue.Unlock()
	// Confirm the coordinator and chunk-location storage are available.
	if !chunkIsCoordinator || coordinatorInventoryStore == nil {
		http.Error(chunkResponseWriter, "Coordinator chunk-location storage is not connected", http.StatusServiceUnavailable)
		return
	}

	// Replace the device's complete chunk inventory in one operation.
	inventorySavingError := coordinatorInventoryStore.ReplaceDeviceChunks(chunkInventoryRequest.Context(), registeredDeviceID, reportedChunkHashes)
	if inventorySavingError != nil {
		http.Error(chunkResponseWriter, "Cannot save chunk inventory", http.StatusInternalServerError)
		return
	}

	// Respond with the number of unique chunks that were accepted.
	writeTransferJSON(chunkResponseWriter, struct {
		Accepted   bool `json:"accepted"`
		ChunkCount int  `json:"chunkCount"`
	}{true, len(reportedChunkHashes)})
}

// Rabindra Neupane
// locatePeerChunk returns the online registered devices that hold a chunk.
func (peerChunkRegistry *DeviceRegistry) locatePeerChunk(chunkResponseWriter http.ResponseWriter, peerChunkRequest *http.Request) {
	// Allow only GET requests for locating chunks.
	if peerChunkRequest.Method != http.MethodGet {
		chunkResponseWriter.Header().Set("Allow", http.MethodGet)
		http.Error(chunkResponseWriter, "Only GET requests are allowed", http.StatusMethodNotAllowed)
		return
	}
	// Require a registered signed request before exposing chunk locations.
	if _, lookupAuthenticationError := peerChunkRegistry.authenticateRegisteredRequest(peerChunkRequest, nil, ""); lookupAuthenticationError != nil {
		http.Error(chunkResponseWriter, lookupAuthenticationError.Error(), http.StatusUnauthorized)
		return
	}

	// Read and validate the requested chunk hash from the query.
	expectedChunkDigest := peerChunkRequest.URL.Query().Get("hash")
	// Reject an invalid or missing SHA-256 value.
	if !validLocationHash(expectedChunkDigest) {
		http.Error(chunkResponseWriter, "Provide a lowercase SHA-256 hash", http.StatusBadRequest)
		return
	}

	// Lock briefly while copying the coordinator and storage state.
	peerChunkRegistry.registryMutexValue.Lock()
	coordinatorInventoryStore := peerChunkRegistry.peerInventoryStore
	chunkIsCoordinator := peerChunkRegistry.currentDeviceSettings.Coordinator
	peerChunkRegistry.registryMutexValue.Unlock()
	// Require this device to be the connected chunk-location coordinator.
	if !chunkIsCoordinator || coordinatorInventoryStore == nil {
		http.Error(chunkResponseWriter, "Coordinator chunk-location storage is not connected", http.StatusServiceUnavailable)
		return
	}

	// Search persistent storage for device IDs that report this chunk.
	deviceIDs, deviceIError := coordinatorInventoryStore.DeviceIDsForChunk(peerChunkRequest.Context(), expectedChunkDigest)
	if deviceIError != nil {
		http.Error(chunkResponseWriter, "Cannot look up chunk locations", http.StatusInternalServerError)
		return
	}

	// Read registered devices so offline locations can be filtered out.
	chunkRegisteredDevices, registryReadingError := peerChunkRegistry.readRegisteredDevices(peerChunkRequest.Context())
	if registryReadingError != nil {
		http.Error(chunkResponseWriter, "Cannot read registered devices", http.StatusServiceUnavailable)
		return
	}

	// Create a lookup map for the device IDs returned by storage.
	devicesHoldingChunk := make(map[string]bool, len(deviceIDs))
	for _, chunkDeviceID := range deviceIDs {
		// Mark this device as a reported location for the requested chunk.
		devicesHoldingChunk[chunkDeviceID] = true
	}

	// Build the response from online devices that hold the chunk.
	chunkLocationsLocations := ChunkLocations{ChunkHash: expectedChunkDigest, Devices: make([]Device, 0)}
	// Keep only online registered devices found in the location map.
	for _, chunkRegisteredDevice := range chunkRegisteredDevices {
		// Add an available source when both checks pass.
		if chunkRegisteredDevice.DeviceOnline && devicesHoldingChunk[chunkRegisteredDevice.DeviceID] {
			chunkLocationsLocations.Devices = append(chunkLocationsLocations.Devices, chunkRegisteredDevice)
		}
	}

	// Respond with the available devices for this chunk.
	writeTransferJSON(chunkResponseWriter, chunkLocationsLocations)
}
