// Author: Rabindra Neupane
//
// The coordinator maintains locations for reported chunk hashes. Authorized peers can use this
// inventory to locate other devices that have bytes needed for reconstruction.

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
// ChunkFileIndex keeps an in-memory map from SHA-256 hash to chunk filesystem path so downloads skip
// filesystem searches.
type ChunkFileIndex struct {
	chunkPathIndexMutex sync.RWMutex
	chunkCacheRoot      string
	chunkPathsByDigest  map[string]string
}

// Rabindra Neupane
// NewChunkFileIndex initializes the chunk index and loads existing accepted chunks.
func NewChunkFileIndex(acceptedChunkRoot string) *ChunkFileIndex {
	// Read existing paths for callers that need the cache immediately.
	requestedChunkIndex := NewEmptyChunkFileIndex(acceptedChunkRoot)
	requestedChunkIndex.WarmChunkFileIndex(context.Background())
	return requestedChunkIndex
}

// NewEmptyChunkFileIndex initializes an index without reading the cache from disk.
func NewEmptyChunkFileIndex(acceptedChunkRoot string) *ChunkFileIndex {
	// Normalize the cache directory before recording any block paths.
	return &ChunkFileIndex{
		chunkCacheRoot:     filepath.Clean(acceptedChunkRoot),
		chunkPathsByDigest: make(map[string]string),
	}
}

// isSafeAcceptedPath checks that a path stays inside the accepted File Chunks folder and outside
// the .transfers staging directory.
func (requestedChunkIndex *ChunkFileIndex) isSafeAcceptedPath(candidateEntryPath string) (string, bool) {
	// Reject empty candidates and indexes without a configured cache root.
	if requestedChunkIndex == nil || requestedChunkIndex.chunkCacheRoot == "" || candidateEntryPath == "" {
		return "", false
	}
	validatedRelativePath := filepath.Clean(candidateEntryPath)
	relativeWorkspacePath, relativePathError := filepath.Rel(requestedChunkIndex.chunkCacheRoot, validatedRelativePath)
	if relativePathError != nil || relativeWorkspacePath == "." || strings.HasPrefix(relativeWorkspacePath, "..") {
		return "", false
	}
	relativePathParts := strings.Split(relativeWorkspacePath, string(filepath.Separator))
	if len(relativePathParts) < 2 || relativePathParts[0] == ".transfers" {
		return "", false
	}
	return validatedRelativePath, true
}

// Rabindra Neupane
// WarmChunkFileIndex scans existing accepted chunk folders once during startup to populate the index.
func (requestedChunkIndex *ChunkFileIndex) WarmChunkFileIndex(operationRequestContext context.Context) {
	// Guard against starting a scan after the application shuts down.
	if requestedChunkIndex == nil || requestedChunkIndex.chunkCacheRoot == "" || operationRequestContext.Err() != nil {
		return
	}
	cachedFileFolders, rootReadError := os.ReadDir(requestedChunkIndex.chunkCacheRoot)
	if rootReadError != nil {
		return
	}
	discoveredChunkPaths := make(map[string]string)
	// Index committed cache folders and exclude staging directories.
	for _, currentWorkspaceFolder := range cachedFileFolders {
		if !currentWorkspaceFolder.IsDir() || currentWorkspaceFolder.Name() == ".transfers" {
			continue
		}
		workspaceFolderPath := filepath.Join(requestedChunkIndex.chunkCacheRoot, currentWorkspaceFolder.Name())
		cachedChunkEntries, folderReadError := os.ReadDir(workspaceFolderPath)
		if folderReadError != nil {
			continue
		}
		for _, currentDirectoryEntry := range cachedChunkEntries {
			// End between reads when FileSync shuts down.
			if operationRequestContext.Err() != nil {
				return
			}
			if currentDirectoryEntry.IsDir() || !strings.HasSuffix(currentDirectoryEntry.Name(), ".chunk") {
				continue
			}
			cachedChunkPath := filepath.Join(workspaceFolderPath, currentDirectoryEntry.Name())
			currentChunkBytes, chunkReadError := readBoundedChunkFile(cachedChunkPath)
			if chunkReadError != nil {
				continue
			}
			chunkHashBytes := sha256.Sum256(currentChunkBytes)
			discoveredChunkPaths[hex.EncodeToString(chunkHashBytes[:])] = cachedChunkPath
		}
	}
	requestedChunkIndex.chunkPathIndexMutex.Lock()
	// Merge in cache entries added by transfers while the scan was in progress.
	for expectedChunkDigest, cachedChunkPath := range discoveredChunkPaths {
		if _, doesRecordExist := requestedChunkIndex.chunkPathsByDigest[expectedChunkDigest]; !doesRecordExist {
			requestedChunkIndex.chunkPathsByDigest[expectedChunkDigest] = cachedChunkPath
		}
	}
	requestedChunkIndex.chunkPathIndexMutex.Unlock()
}

// Rabindra Neupane
// AddChunkFileLocation maps the disk path for one verified chunk hash.
func (requestedChunkIndex *ChunkFileIndex) AddChunkFileLocation(expectedChunkDigest, targetFilePath string) {
	// Validate the hash before adding its path to the index.
	if requestedChunkIndex == nil || !validLocationHash(expectedChunkDigest) {
		return
	}
	validatedOutputPath, isPathAllowed := requestedChunkIndex.isSafeAcceptedPath(targetFilePath)
	if !isPathAllowed {
		return
	}
	requestedChunkIndex.chunkPathIndexMutex.Lock()
	requestedChunkIndex.chunkPathsByDigest[expectedChunkDigest] = validatedOutputPath
	requestedChunkIndex.chunkPathIndexMutex.Unlock()
}

// Rabindra Neupane
// RemoveIndexedChunkPath clears any index entry pointing to filePath.
func (requestedChunkIndex *ChunkFileIndex) RemoveIndexedChunkPath(targetFilePath string) {
	if requestedChunkIndex == nil || targetFilePath == "" {
		return
	}
	validatedTargetPath := filepath.Clean(targetFilePath)
	requestedChunkIndex.chunkPathIndexMutex.Lock()
	// Drop all digest mappings for the deleted path.
	for expectedChunkDigest, storedChunkPath := range requestedChunkIndex.chunkPathsByDigest {
		if storedChunkPath == validatedTargetPath {
			delete(requestedChunkIndex.chunkPathsByDigest, expectedChunkDigest)
		}
	}
	requestedChunkIndex.chunkPathIndexMutex.Unlock()
}

// Rabindra Neupane
// RemoveIndexedChunkDirectory clears all indexed chunk paths stored inside directoryPath.
func (requestedChunkIndex *ChunkFileIndex) RemoveIndexedChunkDirectory(absoluteDirectoryPath string) {
	// Bypass directory removal when the index or target is unavailable.
	if requestedChunkIndex == nil || absoluteDirectoryPath == "" {
		return
	}
	validatedDirectoryPath := filepath.Clean(absoluteDirectoryPath)
	managedDirectoryPrefix := validatedDirectoryPath + string(filepath.Separator)
	requestedChunkIndex.chunkPathIndexMutex.Lock()
	for expectedChunkDigest, storedChunkPath := range requestedChunkIndex.chunkPathsByDigest {
		if storedChunkPath == validatedDirectoryPath || strings.HasPrefix(storedChunkPath, managedDirectoryPrefix) {
			delete(requestedChunkIndex.chunkPathsByDigest, expectedChunkDigest)
		}
	}
	requestedChunkIndex.chunkPathIndexMutex.Unlock()
}

// Rabindra Neupane
// LookupCachedChunkFile returns the cached filesystem path for a chunk hash if it is indexed.
func (requestedChunkIndex *ChunkFileIndex) LookupCachedChunkFile(expectedChunkDigest string) (string, bool) {
	// Examine the supplied hash before looking up its cached path.
	if requestedChunkIndex == nil || !validLocationHash(expectedChunkDigest) {
		return "", false
	}
	requestedChunkIndex.chunkPathIndexMutex.RLock()
	storedChunkPath, wasMatchingEntryFound := requestedChunkIndex.chunkPathsByDigest[expectedChunkDigest]
	requestedChunkIndex.chunkPathIndexMutex.RUnlock()
	return storedChunkPath, wasMatchingEntryFound
}

// Rabindra Neupane
// sqliteChunkLocationStore keeps the coordinator's device-to-chunk inventory in the same
// SQLite database that holds device registration.
type sqliteChunkLocationStore struct {
	chunkLocationDatabase *sql.DB
}

// Rabindra Neupane
// newSQLiteChunkLocationStore initializes the persistent inventory table and its hash index before
// the coordinator starts answering inventory lookups.
func newSQLiteChunkLocationStore(syncMetadataDatabase *sql.DB) (*sqliteChunkLocationStore, error) {
	// Reject startup without the shared FileSync database.
	if syncMetadataDatabase == nil {
		return nil, fmt.Errorf("chunk-location database is unavailable")
	}

	// Assign up one unique device-and-hash row for every reported chunk location.
	if _, tableCreationError := syncMetadataDatabase.Exec(`CREATE TABLE IF NOT EXISTS chunk_locations (
		device_id TEXT NOT NULL,
		chunk_hash TEXT NOT NULL,
		PRIMARY KEY (device_id, chunk_hash)
	)`); tableCreationError != nil {
		return nil, fmt.Errorf("create chunk-location table: %w", tableCreationError)
	}

	// Catalog hash lookups since reconstruction searches by chunk hash.
	if _, indexCreationError := syncMetadataDatabase.Exec(`CREATE INDEX IF NOT EXISTS idx_chunk_locations_hash
		ON chunk_locations(chunk_hash)`); indexCreationError != nil {
		return nil, fmt.Errorf("create chunk-location index: %w", indexCreationError)
	}

	// Provide the ready persistent store.
	return &sqliteChunkLocationStore{chunkLocationDatabase: syncMetadataDatabase}, nil
}

// Rabindra Neupane
// ReplaceDeviceChunks updates a device's complete chunk list within one transaction.
func (chunkInventoryStore *sqliteChunkLocationStore) ReplaceDeviceChunks(peerRequestContext context.Context, registeredDeviceID string, orderedChunkDigests []string) error {
	// Put the deletion and all replacement rows in the same transaction.
	chunkInventoryTransaction, transactionStartError := chunkInventoryStore.chunkLocationDatabase.BeginTx(peerRequestContext, nil)
	if transactionStartError != nil {
		return transactionStartError
	}
	// An early return leaves this transaction uncommitted, so release it and discard any pending
	// changes.
	defer chunkInventoryTransaction.Rollback()

	// Clear the previous digest mappings for this device.
	if _, inventoryDeletionError := chunkInventoryTransaction.ExecContext(peerRequestContext, "DELETE FROM chunk_locations WHERE device_id=?", registeredDeviceID); inventoryDeletionError != nil {
		return inventoryDeletionError
	}

	// Write one location row per valid, distinct digest.
	for _, expectedChunkDigest := range orderedChunkDigests {
		if _, inventoryInsertError := chunkInventoryTransaction.ExecContext(peerRequestContext,
			"INSERT INTO chunk_locations(device_id,chunk_hash) VALUES(?,?)", registeredDeviceID, expectedChunkDigest); inventoryInsertError != nil {
			return inventoryInsertError
		}
	}

	// Commit after all replacement rows have been inserted.
	return chunkInventoryTransaction.Commit()
}

// Rabindra Neupane
// DeviceIDsForChunk returns each device that most recently reported the hash.
func (chunkInventoryStore *sqliteChunkLocationStore) DeviceIDsForChunk(peerRequestContext context.Context, expectedChunkDigest string) ([]string, error) {
	// Load matching device IDs in stable order for predictable peer selection.
	chunkLocationRows, locationQueryError := chunkInventoryStore.chunkLocationDatabase.QueryContext(peerRequestContext,
		"SELECT device_id FROM chunk_locations WHERE chunk_hash=? ORDER BY device_id", expectedChunkDigest)
	if locationQueryError != nil {
		return nil, locationQueryError
	}
	defer chunkLocationRows.Close()

	// Collect the IDs of devices that reported this digest.
	deviceIDs := make([]string, 0)
	for chunkLocationRows.Next() {
		var registeredDeviceID string
		if deviceIDReadingError := chunkLocationRows.Scan(&registeredDeviceID); deviceIDReadingError != nil {
			return nil, deviceIDReadingError
		}
		deviceIDs = append(deviceIDs, registeredDeviceID)
	}
	// Check the context before starting the next unit of work so cancellation can end the
	// operation.
	if locationRowsError := chunkLocationRows.Err(); locationRowsError != nil {
		return nil, locationRowsError
	}
	return deviceIDs, nil
}

// Keep HTTP connections available for repeated fetches from the same peer.
var chunkRetrievalHTTPClient = &http.Client{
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
func validLocationHash(currentContentDigest string) bool {
	// Parse the value and require exactly 32 lowercase SHA-256 bytes.
	decodedChunkDigest, chunkHashDecodingError := hex.DecodeString(currentContentDigest)
	return chunkHashDecodingError == nil && len(decodedChunkDigest) == 32 && currentContentDigest == strings.ToLower(currentContentDigest)
}

// Rabindra Neupane
// ReportCachedChunkInventory sends the current device's full digest list to the coordinator.
// Send an empty list to clear all locations previously reported by this device.
func (localDeviceRegistry *DeviceRegistry) ReportCachedChunkInventory(peerRequestContext context.Context, orderedChunkDigests []string) error {
	// Load the active identity and coordinator selection.
	currentRegistrationStatus := localDeviceRegistry.GetDeviceRegistrationState()
	if !currentRegistrationStatus.IsDeviceRegistered || currentRegistrationStatus.LocalDeviceID == "" {
		return fmt.Errorf("register this device before reporting chunks")
	}

	// Validate and deduplicate hashes before sending or saving the inventory.
	uniqueChunkHashes := make([]string, 0, len(orderedChunkDigests))
	seenChunkHashes := make(map[string]bool, len(orderedChunkDigests))
	for _, expectedChunkDigest := range orderedChunkDigests {
		if !validLocationHash(expectedChunkDigest) {
			return fmt.Errorf("chunk hashes must be lowercase SHA-256 hexadecimal strings")
		}
		if !seenChunkHashes[expectedChunkDigest] {
			uniqueChunkHashes = append(uniqueChunkHashes, expectedChunkDigest)
			seenChunkHashes[expectedChunkDigest] = true
		}
	}

	// Update coordinator storage directly when this device owns the registry.
	if currentRegistrationStatus.IsCoordinatorDevice {
		localDeviceRegistry.registryStateMutex.Lock()
		chunkLocationStore := localDeviceRegistry.chunkLocationStore
		localDeviceRegistry.registryStateMutex.Unlock()
		if chunkLocationStore == nil {
			return fmt.Errorf("coordinator chunk-location storage is not connected")
		}
		return chunkLocationStore.ReplaceDeviceChunks(peerRequestContext, currentRegistrationStatus.LocalDeviceID, uniqueChunkHashes)
	}

	// Send the complete inventory to the selected coordinator.
	chunkInventoryReport := ChunkReport{ReportingDeviceID: currentRegistrationStatus.LocalDeviceID, ReportedChunkDigests: uniqueChunkHashes}
	var inventoryReportResult struct {
		WasReportAccepted  bool `json:"accepted"`
		ReportedChunkCount int  `json:"chunkCount"`
	}
	if chunkReportError := localDeviceRegistry.sendDeviceRegistryRequest(peerRequestContext, currentRegistrationStatus.ConfiguredCoordinatorAddress, "/chunks/report", chunkInventoryReport, &inventoryReportResult); chunkReportError != nil {
		return chunkReportError
	}
	if !inventoryReportResult.WasReportAccepted || inventoryReportResult.ReportedChunkCount != len(uniqueChunkHashes) {
		return fmt.Errorf("coordinator did not accept the complete chunk inventory")
	}
	return nil
}

// Rabindra Neupane
// LocatePeerChunkSources returns online registered devices that report a verified chunk.
func (localDeviceRegistry *DeviceRegistry) LocatePeerChunkSources(peerRequestContext context.Context, expectedChunkDigest string) ([]Device, error) {
	// Validate the requested hash before querying local or remote storage.
	if !validLocationHash(expectedChunkDigest) {
		return nil, fmt.Errorf("provide a lowercase SHA-256 hash")
	}
	currentRegistrationStatus := localDeviceRegistry.GetDeviceRegistrationState()
	if !currentRegistrationStatus.IsDeviceRegistered || currentRegistrationStatus.LocalDeviceID == "" {
		return nil, fmt.Errorf("register this device before locating chunks")
	}

	// Read the inventory locally when acting as the coordinator.
	if currentRegistrationStatus.IsCoordinatorDevice {
		localDeviceRegistry.registryStateMutex.Lock()
		chunkLocationStore := localDeviceRegistry.chunkLocationStore
		localDeviceRegistry.registryStateMutex.Unlock()
		if chunkLocationStore == nil {
			return nil, fmt.Errorf("coordinator chunk-location storage is not connected")
		}
		deviceIDs, chunkLocationQueryError := chunkLocationStore.DeviceIDsForChunk(peerRequestContext, expectedChunkDigest)
		if chunkLocationQueryError != nil {
			return nil, chunkLocationQueryError
		}
		coordinatorRegisteredDevices, deviceRegistryReadingError := localDeviceRegistry.readDeviceRegistryRows(peerRequestContext)
		if deviceRegistryReadingError != nil {
			return nil, deviceRegistryReadingError
		}
		devicesHoldingChunk := make(map[string]bool, len(deviceIDs))
		for _, registeredDeviceID := range deviceIDs {
			devicesHoldingChunk[registeredDeviceID] = true
		}
		peerChunkLocations := make([]Device, 0)
		for _, currentRegisteredDevice := range coordinatorRegisteredDevices {
			if currentRegisteredDevice.IsPeerOnline && devicesHoldingChunk[currentRegisteredDevice.PeerDeviceID] {
				peerChunkLocations = append(peerChunkLocations, currentRegisteredDevice)
			}
		}
		return peerChunkLocations, nil
	}

	// Query the selected coordinator for at present available chunk sources.
	var peerChunkLocations ChunkLocations
	requestEndpointPath := "/chunks/locations?hash=" + expectedChunkDigest
	if chunkLocationRequestError := localDeviceRegistry.sendDeviceRegistryRequest(peerRequestContext, currentRegistrationStatus.ConfiguredCoordinatorAddress, requestEndpointPath, nil, &peerChunkLocations); chunkLocationRequestError != nil {
		return nil, chunkLocationRequestError
	}
	if peerChunkLocations.RequestedChunkDigest != expectedChunkDigest {
		return nil, fmt.Errorf("coordinator returned locations for a different chunk")
	}
	if peerChunkLocations.AvailableChunkPeers == nil {
		peerChunkLocations.AvailableChunkPeers = make([]Device, 0)
	}
	return peerChunkLocations.AvailableChunkPeers, nil
}

// Rabindra Neupane
// RetrieveCachedPeerChunk tries online sources until one provides bytes that match the digest.
// Hash each response locally before accepting the chunk.
func (localDeviceRegistry *DeviceRegistry) RetrieveCachedPeerChunk(peerRequestContext context.Context, expectedChunkDigest string) ([]byte, Device, error) {
	// Query the coordinator for at present available sources.
	availableSourceDevices, chunkLocationError := localDeviceRegistry.LocatePeerChunkSources(peerRequestContext, expectedChunkDigest)
	if chunkLocationError != nil {
		return nil, Device{}, chunkLocationError
	}
	if len(availableSourceDevices) == 0 {
		return nil, Device{}, fmt.Errorf("no online device contains chunk %s", expectedChunkDigest)
	}

	// Request the block from candidate peers over mutual TLS and stop at the first valid copy.
	peerRetrievalClient := localDeviceRegistry.ChunkRetrievalHTTPClient()
	var lastRetrievalError error
	for _, availableSourceDevice := range availableSourceDevices {
		currentChunkBytes, chunkRetrievalError := retrieveChunkFromDevice(peerRequestContext, peerRetrievalClient, availableSourceDevice, expectedChunkDigest)
		if chunkRetrievalError == nil {
			return currentChunkBytes, availableSourceDevice, nil
		}
		lastRetrievalError = chunkRetrievalError
	}

	// Provide the last peer failure after every available source was attempted.
	return nil, Device{}, fmt.Errorf("cannot retrieve chunk %s from any online device: %w", expectedChunkDigest, lastRetrievalError)
}

// Rabindra Neupane
// retrieveChunkFromDevice fetches one bounded chunk over HTTPS/mTLS and verifies its hash.
func retrieveChunkFromDevice(peerRequestContext context.Context, requestHTTPClient *http.Client, currentPeerDevice Device, expectedChunkDigest string) ([]byte, error) {
	// Reject incomplete or offline coordinator records before making a request.
	if !currentPeerDevice.IsPeerOnline || currentPeerDevice.PeerDeviceIP == "" || currentPeerDevice.PeerDevicePort < 1 || currentPeerDevice.PeerDevicePort > 65535 {
		return nil, fmt.Errorf("device %q is not an available chunk source", currentPeerDevice.PeerDeviceName)
	}
	if requestHTTPClient == nil {
		requestHTTPClient = chunkRetrievalHTTPClient
	}

	// Assign up a bounded HTTPS request to the selected peer's chunk endpoint.
	coordinatorRequestAddress := "https://" + net.JoinHostPort(currentPeerDevice.PeerDeviceIP, fmt.Sprintf("%d", currentPeerDevice.PeerDevicePort)) + "/chunks/data?hash=" + expectedChunkDigest
	outboundHTTPRequest, chunkRequestCreationError := http.NewRequestWithContext(peerRequestContext, http.MethodGet, coordinatorRequestAddress, nil)
	if chunkRequestCreationError != nil {
		return nil, chunkRequestCreationError
	}
	// Request the block from the selected peer's chunk endpoint.
	receivedHTTPResponse, chunkRequestError := requestHTTPClient.Do(outboundHTTPRequest)
	if chunkRequestError != nil {
		return nil, fmt.Errorf("request chunk from %s: %w", currentPeerDevice.PeerDeviceName, chunkRequestError)
	}
	defer receivedHTTPResponse.Body.Close()
	if receivedHTTPResponse.StatusCode != http.StatusOK {
		coordinatorResponseDetails, _ := io.ReadAll(io.LimitReader(receivedHTTPResponse.Body, 4096))
		return nil, fmt.Errorf("device %s returned %s: %s", currentPeerDevice.PeerDeviceName, receivedHTTPResponse.Status, strings.TrimSpace(string(coordinatorResponseDetails)))
	}

	// Load one byte beyond the chunk limit so oversized responses are rejected.
	currentChunkBytes, chunkReadingError := io.ReadAll(io.LimitReader(receivedHTTPResponse.Body, maxTransferChunkSize+1))
	if chunkReadingError != nil {
		return nil, chunkReadingError
	}
	if len(currentChunkBytes) > maxTransferChunkSize {
		return nil, fmt.Errorf("device %s returned a chunk larger than the transfer limit", currentPeerDevice.PeerDeviceName)
	}

	// Confirm the peer returned the exact content requested by hash.
	downloadedFileDigest := sha256.Sum256(currentChunkBytes)
	if hex.EncodeToString(downloadedFileDigest[:]) != expectedChunkDigest {
		return nil, fmt.Errorf("device %s returned a chunk with the wrong SHA-256 hash", currentPeerDevice.PeerDeviceName)
	}
	return currentChunkBytes, nil
}

// Rabindra Neupane
// chunkDataHandler returns verified cache blocks by digest over mutual TLS using
// the cached digest-to-path index.
func chunkDataHandler(applicationProjectRoot string, localDeviceRegistry *DeviceRegistry, requestedChunkIndex *ChunkFileIndex) http.HandlerFunc {
	// Capture the published cache root when building the handler.
	acceptedChunkRoot := filepath.Join(applicationProjectRoot, "File Chunks")
	if requestedChunkIndex == nil {
		requestedChunkIndex = NewChunkFileIndex(acceptedChunkRoot)
	}
	return func(httpResponseWriter http.ResponseWriter, incomingHTTPRequest *http.Request) {
		// Let only read requests for peer chunk retrieval.
		if incomingHTTPRequest.Method != http.MethodGet {
			httpResponseWriter.Header().Set("Allow", http.MethodGet)
			http.Error(httpResponseWriter, "Only GET requests are allowed", http.StatusMethodNotAllowed)
			return
		}
		if _, requestAuthenticationError := authenticatePeerMTLS(localDeviceRegistry, incomingHTTPRequest, ""); requestAuthenticationError != nil {
			http.Error(httpResponseWriter, requestAuthenticationError.Error(), http.StatusUnauthorized)
			return
		}

		// Validate the requested SHA-256 value before checking the index.
		requestedChunkDigest := incomingHTTPRequest.URL.Query().Get("hash")
		if !validLocationHash(requestedChunkDigest) {
			http.Error(httpResponseWriter, "Provide a lowercase SHA-256 hash", http.StatusBadRequest)
			return
		}

		// Load the chunk path straight from memory without scanning the folder.
		cachedChunkPath, wasMatchingEntryFound := requestedChunkIndex.LookupCachedChunkFile(requestedChunkDigest)
		if !wasMatchingEntryFound {
			http.Error(httpResponseWriter, "Chunk not found", http.StatusNotFound)
			return
		}
		if _, isPathAllowed := requestedChunkIndex.isSafeAcceptedPath(cachedChunkPath); !isPathAllowed {
			requestedChunkIndex.RemoveIndexedChunkPath(cachedChunkPath)
			http.Error(httpResponseWriter, "Chunk not found", http.StatusNotFound)
			return
		}
		currentChunkBytes, chunkReadingError := readBoundedChunkFile(cachedChunkPath)
		if chunkReadingError != nil {
			requestedChunkIndex.RemoveIndexedChunkPath(cachedChunkPath)
			http.Error(httpResponseWriter, "Chunk not found", http.StatusNotFound)
			return
		}
		storedContentDigest := sha256.Sum256(currentChunkBytes)
		if hex.EncodeToString(storedContentDigest[:]) != requestedChunkDigest {
			requestedChunkIndex.RemoveIndexedChunkPath(cachedChunkPath)
			http.Error(httpResponseWriter, "Chunk not found", http.StatusNotFound)
			return
		}
		httpResponseWriter.Header().Set("Content-Type", "application/octet-stream")
		httpResponseWriter.Header().Set("X-Chunk-SHA256", requestedChunkDigest)
		httpResponseWriter.WriteHeader(http.StatusOK)
		_, _ = httpResponseWriter.Write(currentChunkBytes)
	}
}

// Rabindra Neupane
// readBoundedChunkFile reads one local chunk without exceeding the transfer limit.
func readBoundedChunkFile(cachedChunkPath string) ([]byte, error) {
	// Read the candidate under the size limit and release its file handle.
	cachedChunkFile, chunkOpeningError := os.Open(cachedChunkPath)
	if chunkOpeningError != nil {
		return nil, chunkOpeningError
	}
	defer cachedChunkFile.Close()

	// Load one extra byte so an oversized local file cannot be served.
	currentChunkBytes, chunkReadingError := io.ReadAll(io.LimitReader(cachedChunkFile, maxTransferChunkSize+1))
	if chunkReadingError != nil {
		return nil, chunkReadingError
	}
	if len(currentChunkBytes) > maxTransferChunkSize {
		return nil, fmt.Errorf("chunk exceeds transfer limit")
	}
	return currentChunkBytes, nil
}

// Rabindra Neupane
// handleCachedChunkReport maps the chunks stored by a registered device.
func (localDeviceRegistry *DeviceRegistry) handleCachedChunkReport(httpResponseWriter http.ResponseWriter, incomingHTTPRequest *http.Request) {
	// Let only POST requests when reporting chunks.
	if incomingHTTPRequest.Method != http.MethodPost {
		httpResponseWriter.Header().Set("Allow", http.MethodPost)
		http.Error(httpResponseWriter, "Only POST requests are allowed", http.StatusMethodNotAllowed)
		return
	}
	if _, requestAuthenticationError := authenticatePeerMTLS(localDeviceRegistry, incomingHTTPRequest, ""); requestAuthenticationError != nil {
		http.Error(httpResponseWriter, requestAuthenticationError.Error(), http.StatusUnauthorized)
		return
	}
	// Retain the exact body before decoding and authenticating it.
	encodedRequestBody, requestBodyReadingError := readAuthenticationBody(httpResponseWriter, incomingHTTPRequest)
	if requestBodyReadingError != nil {
		http.Error(httpResponseWriter, "Cannot read chunk report", http.StatusBadRequest)
		return
	}
	// Load the device identity and complete chunk inventory.
	var chunkInventoryReport ChunkReport
	chunkReportReadingError := readTransferJSON(httpResponseWriter, incomingHTTPRequest, &chunkInventoryReport)
	// Expect a complete registered identity and a non-nil inventory list.
	if chunkReportReadingError != nil || chunkInventoryReport.ReportingDeviceID == "" || chunkInventoryReport.ReportedChunkDigests == nil {
		http.Error(httpResponseWriter, "Provide deviceId and chunkHashes (use [] to clear inventory)", http.StatusBadRequest)
		return
	}
	// Confirm the signed device identity before accepting its inventory.
	registeredDeviceID, chunkReportAuthenticationError := localDeviceRegistry.authenticateRegisteredRequest(incomingHTTPRequest, encodedRequestBody, chunkInventoryReport.ReportingDeviceID)
	if chunkReportAuthenticationError != nil {
		http.Error(httpResponseWriter, chunkReportAuthenticationError.Error(), http.StatusUnauthorized)
		return
	}

	// Validate and deduplicate the reported chunk hashes.
	orderedChunkDigests := make([]string, 0, len(chunkInventoryReport.ReportedChunkDigests))
	seenChunkDigests := make(map[string]bool)
	// Examine every reported hash before saving the complete inventory.
	for _, expectedChunkDigest := range chunkInventoryReport.ReportedChunkDigests {
		// Reject any value that is not a lowercase SHA-256 hash.
		if !validLocationHash(expectedChunkDigest) {
			http.Error(httpResponseWriter, "Chunk hashes must be lowercase SHA-256 hexadecimal strings", http.StatusBadRequest)
			return
		}
		// Add each valid hash only once.
		if !seenChunkDigests[expectedChunkDigest] {
			orderedChunkDigests = append(orderedChunkDigests, expectedChunkDigest)
			seenChunkDigests[expectedChunkDigest] = true
		}
	}
	// Hold the registry mutex while examining the active role and inventory store.
	localDeviceRegistry.registryStateMutex.Lock()
	chunkLocationStore := localDeviceRegistry.chunkLocationStore
	isCoordinatorRole := localDeviceRegistry.currentDeviceSettings.IsCoordinatorDevice
	localDeviceRegistry.registryStateMutex.Unlock()
	// Verify the coordinator and chunk-location storage are available.
	if !isCoordinatorRole || chunkLocationStore == nil {
		http.Error(httpResponseWriter, "Coordinator chunk-location storage is not connected", http.StatusServiceUnavailable)
		return
	}

	// Update the device's complete chunk inventory in one operation.
	chunkInventorySavingError := chunkLocationStore.ReplaceDeviceChunks(incomingHTTPRequest.Context(), registeredDeviceID, orderedChunkDigests)
	if chunkInventorySavingError != nil {
		http.Error(httpResponseWriter, "Cannot save chunk inventory", http.StatusInternalServerError)
		return
	}

	// Reply with the number of unique chunks that were accepted.
	writeTransferJSON(httpResponseWriter, struct {
		WasReportAccepted  bool `json:"accepted"`
		ReportedChunkCount int  `json:"chunkCount"`
	}{true, len(orderedChunkDigests)})
}

// Rabindra Neupane
// handlePeerChunkLookup returns the online registered devices that hold a chunk.
func (localDeviceRegistry *DeviceRegistry) handlePeerChunkLookup(httpResponseWriter http.ResponseWriter, incomingHTTPRequest *http.Request) {
	// Let only GET requests for locating chunks.
	if incomingHTTPRequest.Method != http.MethodGet {
		httpResponseWriter.Header().Set("Allow", http.MethodGet)
		http.Error(httpResponseWriter, "Only GET requests are allowed", http.StatusMethodNotAllowed)
		return
	}
	// Expect a registered signed request before exposing chunk locations.
	if _, chunkLookupAuthenticationError := localDeviceRegistry.authenticateRegisteredRequest(incomingHTTPRequest, nil, ""); chunkLookupAuthenticationError != nil {
		http.Error(httpResponseWriter, chunkLookupAuthenticationError.Error(), http.StatusUnauthorized)
		return
	}

	// Load and validate the requested chunk hash from the query.
	expectedChunkDigest := incomingHTTPRequest.URL.Query().Get("hash")
	// Reject an invalid or missing SHA-256 value.
	if !validLocationHash(expectedChunkDigest) {
		http.Error(httpResponseWriter, "Provide a lowercase SHA-256 hash", http.StatusBadRequest)
		return
	}

	// Snapshot the active role and storage reference under the registry lock.
	localDeviceRegistry.registryStateMutex.Lock()
	chunkLocationStore := localDeviceRegistry.chunkLocationStore
	isCoordinatorRole := localDeviceRegistry.currentDeviceSettings.IsCoordinatorDevice
	localDeviceRegistry.registryStateMutex.Unlock()
	// Expect this device to be the connected chunk-location coordinator.
	if !isCoordinatorRole || chunkLocationStore == nil {
		http.Error(httpResponseWriter, "Coordinator chunk-location storage is not connected", http.StatusServiceUnavailable)
		return
	}

	// Look up the devices that advertised the requested digest in SQLite.
	deviceIDs, chunkLocationQueryError := chunkLocationStore.DeviceIDsForChunk(incomingHTTPRequest.Context(), expectedChunkDigest)
	if chunkLocationQueryError != nil {
		http.Error(httpResponseWriter, "Cannot look up chunk locations", http.StatusInternalServerError)
		return
	}

	// Load registered devices so offline locations can be filtered out.
	coordinatorRegisteredDevices, deviceRegistryReadingError := localDeviceRegistry.readDeviceRegistryRows(incomingHTTPRequest.Context())
	if deviceRegistryReadingError != nil {
		http.Error(httpResponseWriter, "Cannot read registered devices", http.StatusServiceUnavailable)
		return
	}

	// Assign up a lookup map for the device IDs returned by storage.
	devicesHoldingChunk := make(map[string]bool, len(deviceIDs))
	for _, registeredDeviceID := range deviceIDs {
		// Include the local device when it has a matching location.
		devicesHoldingChunk[registeredDeviceID] = true
	}

	// Build the response from online devices that hold the chunk.
	peerChunkLocations := ChunkLocations{RequestedChunkDigest: expectedChunkDigest, AvailableChunkPeers: make([]Device, 0)}
	// Intersect the reported locations with the online device list.
	for _, currentRegisteredDevice := range coordinatorRegisteredDevices {
		// Add an available source when both checks pass.
		if currentRegisteredDevice.IsPeerOnline && devicesHoldingChunk[currentRegisteredDevice.PeerDeviceID] {
			peerChunkLocations.AvailableChunkPeers = append(peerChunkLocations.AvailableChunkPeers, currentRegisteredDevice)
		}
	}

	// Reply with the available devices for this chunk.
	writeTransferJSON(httpResponseWriter, peerChunkLocations)
}
