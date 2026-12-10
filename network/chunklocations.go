// Author: Rabindra Neupane
//
// In-memory SHA-256 chunk path index, SQLite coordinator chunk-location store,
// and mTLS HTTP handlers for distributed chunk inventory and peer retrieval.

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

// ChunkFileIndex maintains a thread-safe map from lowercase SHA-256 chunk
// digests to verified local cache file paths.
type ChunkFileIndex struct {
	chunkIndexMutex        sync.RWMutex
	workspaceRootDirectory string
	acceptedChunkPaths     map[string]string
}

type sqliteChunkInventory struct {
	chunkInventoryDatabase *sql.DB
}

// chunkRetrievalClient reuses TLS connections when pulling multiple blocks.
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

// validLocationHash verifies that hexDigestStr is a 64-character lowercase SHA-256 hex string.
func validLocationHash(hexDigestStr string) bool {
	decodedDigest, hexDecodeErr := hex.DecodeString(hexDigestStr)
	return hexDecodeErr == nil && len(decodedDigest) == 32 && hexDigestStr == strings.ToLower(hexDigestStr)
}

// readBoundedChunk reads diskChunkPath up to maxChunkSize bytes, failing if oversized.
func readBoundedChunk(diskChunkPath string) ([]byte, error) {
	chunkFileHandle, fileOpenErr := os.Open(diskChunkPath)
	if fileOpenErr != nil {
		return nil, fileOpenErr
	}
	defer chunkFileHandle.Close()

	chunkByteSlice, boundedReadErr := io.ReadAll(io.LimitReader(chunkFileHandle, maxChunkSize+1))
	if boundedReadErr != nil {
		return nil, boundedReadErr
	}
	if len(chunkByteSlice) > maxChunkSize {
		return nil, fmt.Errorf("chunk exceeds transfer limit")
	}
	return chunkByteSlice, nil
}

// NewEmptyChunkFileIndex allocates an unpopulated ChunkFileIndex rooted at cacheRootDir.
func NewEmptyChunkFileIndex(cacheRootDir string) *ChunkFileIndex {
	return &ChunkFileIndex{
		workspaceRootDirectory: filepath.Clean(cacheRootDir),
		acceptedChunkPaths:     make(map[string]string),
	}
}

// NewChunkFileIndex allocates and immediately warms a ChunkFileIndex from disk.
func NewChunkFileIndex(cacheRootDir string) *ChunkFileIndex {
	chunkIndexInst := NewEmptyChunkFileIndex(cacheRootDir)
	chunkIndexInst.Warm(context.Background())
	return chunkIndexInst
}

// isIndexablePath ensures candidatePath resides inside an accepted per-file
// subdirectory of File Chunks and outside .transfers.
func (chunkIndexInst *ChunkFileIndex) isIndexablePath(candidatePath string) (string, bool) {
	if chunkIndexInst == nil || chunkIndexInst.workspaceRootDirectory == "" || candidatePath == "" {
		return "", false
	}
	cleanedPath := filepath.Clean(candidatePath)
	relToRootPath, relCalcErr := filepath.Rel(chunkIndexInst.workspaceRootDirectory, cleanedPath)
	if relCalcErr != nil || relToRootPath == "." || strings.HasPrefix(relToRootPath, "..") {
		return "", false
	}
	pathSegments := strings.Split(relToRootPath, string(filepath.Separator))
	if len(pathSegments) < 2 || pathSegments[0] == ".transfers" {
		return "", false
	}
	return cleanedPath, true
}

// Warm scans accepted per-file directories under File Chunks, hashes each block,
// and populates missing index entries while respecting callerCancelCtx.
func (chunkIndexInst *ChunkFileIndex) Warm(callerCancelCtx context.Context) {
	if chunkIndexInst == nil || chunkIndexInst.workspaceRootDirectory == "" || callerCancelCtx.Err() != nil {
		return
	}
	rootDirEntries, dirReadErr := os.ReadDir(chunkIndexInst.workspaceRootDirectory)
	if dirReadErr != nil {
		return
	}

	scannedHashMap := make(map[string]string)
	for _, folderEntry := range rootDirEntries {
		if !folderEntry.IsDir() || folderEntry.Name() == ".transfers" {
			continue
		}
		perFileDir := filepath.Join(chunkIndexInst.workspaceRootDirectory, folderEntry.Name())
		blockEntries, subReadErr := os.ReadDir(perFileDir)
		if subReadErr != nil {
			continue
		}
		for _, blockFileEntry := range blockEntries {
			if callerCancelCtx.Err() != nil {
				return
			}
			if blockFileEntry.IsDir() || !strings.HasSuffix(blockFileEntry.Name(), ".chunk") {
				continue
			}
			diskBlockPath := filepath.Join(perFileDir, blockFileEntry.Name())
			blockDataBytes, readBlockErr := readBoundedChunk(diskBlockPath)
			if readBlockErr != nil {
				continue
			}
			blockShaSum := sha256.Sum256(blockDataBytes)
			scannedHashMap[hex.EncodeToString(blockShaSum[:])] = diskBlockPath
		}
	}

	// Merge scanned entries without overwriting newer live paths added concurrently.
	chunkIndexInst.chunkIndexMutex.Lock()
	for hexDigestKey, diskBlockPath := range scannedHashMap {
		if _, alreadyTracked := chunkIndexInst.acceptedChunkPaths[hexDigestKey]; !alreadyTracked {
			chunkIndexInst.acceptedChunkPaths[hexDigestKey] = diskBlockPath
		}
	}
	chunkIndexInst.chunkIndexMutex.Unlock()
}

// Add registers diskBlockPath under hexDigestKey if valid and indexable.
func (chunkIndexInst *ChunkFileIndex) Add(hexDigestKey, diskBlockPath string) {
	if chunkIndexInst == nil || !validLocationHash(hexDigestKey) {
		return
	}
	verifiedPath, pathAllowed := chunkIndexInst.isIndexablePath(diskBlockPath)
	if !pathAllowed {
		return
	}
	chunkIndexInst.chunkIndexMutex.Lock()
	chunkIndexInst.acceptedChunkPaths[hexDigestKey] = verifiedPath
	chunkIndexInst.chunkIndexMutex.Unlock()
}

// RemovePath deletes all index entries pointing to diskBlockPath.
func (chunkIndexInst *ChunkFileIndex) RemovePath(diskBlockPath string) {
	if chunkIndexInst == nil || diskBlockPath == "" {
		return
	}
	cleanedTarget := filepath.Clean(diskBlockPath)
	chunkIndexInst.chunkIndexMutex.Lock()
	for hexDigestKey, storedPath := range chunkIndexInst.acceptedChunkPaths {
		if storedPath == cleanedTarget {
			delete(chunkIndexInst.acceptedChunkPaths, hexDigestKey)
		}
	}
	chunkIndexInst.chunkIndexMutex.Unlock()
}

// RemoveDir deletes all index entries residing inside cacheDirPath.
func (chunkIndexInst *ChunkFileIndex) RemoveDir(cacheDirPath string) {
	if chunkIndexInst == nil || cacheDirPath == "" {
		return
	}
	cleanedDir := filepath.Clean(cacheDirPath)
	dirPrefixStr := cleanedDir + string(filepath.Separator)
	chunkIndexInst.chunkIndexMutex.Lock()
	for hexDigestKey, storedPath := range chunkIndexInst.acceptedChunkPaths {
		if storedPath == cleanedDir || strings.HasPrefix(storedPath, dirPrefixStr) {
			delete(chunkIndexInst.acceptedChunkPaths, hexDigestKey)
		}
	}
	chunkIndexInst.chunkIndexMutex.Unlock()
}

// Lookup returns the cached filesystem path for hexDigestKey if present.
func (chunkIndexInst *ChunkFileIndex) Lookup(hexDigestKey string) (string, bool) {
	if chunkIndexInst == nil || !validLocationHash(hexDigestKey) {
		return "", false
	}
	chunkIndexInst.chunkIndexMutex.RLock()
	storedPath, entryExists := chunkIndexInst.acceptedChunkPaths[hexDigestKey]
	chunkIndexInst.chunkIndexMutex.RUnlock()
	return storedPath, entryExists
}

// newLiteInventory initializes the chunk_locations table and hash index in sqliteDbConn.
func newLiteInventory(sqliteDbConn *sql.DB) (*sqliteChunkInventory, error) {
	if sqliteDbConn == nil {
		return nil, fmt.Errorf("chunk-location database is unavailable")
	}
	if _, tableErr := sqliteDbConn.Exec(`CREATE TABLE IF NOT EXISTS chunk_locations (
		device_id TEXT NOT NULL,
		chunk_hash TEXT NOT NULL,
		PRIMARY KEY (device_id, chunk_hash)
	)`); tableErr != nil {
		return nil, fmt.Errorf("create chunk-location table: %w", tableErr)
	}
	if _, indexErr := sqliteDbConn.Exec(`CREATE INDEX IF NOT EXISTS idx_chunk_locations_hash
		ON chunk_locations(chunk_hash)`); indexErr != nil {
		return nil, fmt.Errorf("create chunk-location index: %w", indexErr)
	}
	return &sqliteChunkInventory{chunkInventoryDatabase: sqliteDbConn}, nil
}

// ReplaceDeviceChunks atomically replaces all chunk hashes advertised by targetDeviceID.
func (storeRef *sqliteChunkInventory) ReplaceDeviceChunks(callerCancelCtx context.Context, targetDeviceID string, uniqueHashList []string) error {
	sqliteTxHandle, txBeginErr := storeRef.chunkInventoryDatabase.BeginTx(callerCancelCtx, nil)
	if txBeginErr != nil {
		return txBeginErr
	}
	defer sqliteTxHandle.Rollback()

	if _, deleteErr := sqliteTxHandle.ExecContext(callerCancelCtx, "DELETE FROM chunk_locations WHERE device_id=?", targetDeviceID); deleteErr != nil {
		return deleteErr
	}
	for _, hexDigestItem := range uniqueHashList {
		if _, insertErr := sqliteTxHandle.ExecContext(callerCancelCtx,
			"INSERT INTO chunk_locations(device_id,chunk_hash) VALUES(?,?)", targetDeviceID, hexDigestItem); insertErr != nil {
			return insertErr
		}
	}
	return sqliteTxHandle.Commit()
}

// DeviceIDsForChunk returns sorted device IDs currently advertising hexDigestKey.
func (storeRef *sqliteChunkInventory) DeviceIDsForChunk(callerCancelCtx context.Context, hexDigestKey string) ([]string, error) {
	deviceRows, queryErr := storeRef.chunkInventoryDatabase.QueryContext(callerCancelCtx,
		"SELECT device_id FROM chunk_locations WHERE chunk_hash=? ORDER BY device_id", hexDigestKey)
	if queryErr != nil {
		return nil, queryErr
	}
	defer deviceRows.Close()

	matchedDeviceList := make([]string, 0)
	for deviceRows.Next() {
		var rowDeviceID string
		if scanErr := deviceRows.Scan(&rowDeviceID); scanErr != nil {
			return nil, scanErr
		}
		matchedDeviceList = append(matchedDeviceList, rowDeviceID)
	}
	if iterErr := deviceRows.Err(); iterErr != nil {
		return nil, iterErr
	}
	return matchedDeviceList, nil
}

// ReportChunks replaces this device's advertised chunk inventory on the coordinator.
func (registryRef *DeviceRegistry) ReportChunks(callerCancelCtx context.Context, rawHashList []string) error {
	regStatusSnap := registryRef.Status()
	if !regStatusSnap.Registered || regStatusSnap.DeviceID == "" {
		return fmt.Errorf("register this device before reporting chunks")
	}

	// Validate and deduplicate reported SHA-256 digests.
	dedupedHashList := make([]string, 0, len(rawHashList))
	seenHashMap := make(map[string]bool, len(rawHashList))
	for _, digestStr := range rawHashList {
		if !validLocationHash(digestStr) {
			return fmt.Errorf("chunk hashes must be lowercase SHA-256 hexadecimal strings")
		}
		if !seenHashMap[digestStr] {
			dedupedHashList = append(dedupedHashList, digestStr)
			seenHashMap[digestStr] = true
		}
	}

	if regStatusSnap.Coordinator {
		registryRef.registryMutexValue.Lock()
		coordStore := registryRef.peerInventoryStore
		registryRef.registryMutexValue.Unlock()
		if coordStore == nil {
			return fmt.Errorf("coordinator chunk-location storage is not connected")
		}
		return coordStore.ReplaceDeviceChunks(callerCancelCtx, regStatusSnap.DeviceID, dedupedHashList)
	}

	reportPayload := ChunkReport{DeviceID: regStatusSnap.DeviceID, ChunkHashes: dedupedHashList}
	var reportReply struct {
		Accepted   bool `json:"accepted"`
		ChunkCount int  `json:"chunkCount"`
	}
	if rpcErr := registryRef.sendRegistryRequest(callerCancelCtx, regStatusSnap.CoordinatorAddress, "/chunks/report", reportPayload, &reportReply); rpcErr != nil {
		return rpcErr
	}
	if !reportReply.Accepted || reportReply.ChunkCount != len(dedupedHashList) {
		return fmt.Errorf("coordinator did not accept the complete chunk inventory")
	}
	return nil
}

// LocateChunk returns online registered peers advertising hexDigestKey.
func (registryRef *DeviceRegistry) LocateChunk(callerCancelCtx context.Context, hexDigestKey string) ([]Device, error) {
	if !validLocationHash(hexDigestKey) {
		return nil, fmt.Errorf("provide a lowercase SHA-256 hash")
	}
	regStatusSnap := registryRef.Status()
	if !regStatusSnap.Registered || regStatusSnap.DeviceID == "" {
		return nil, fmt.Errorf("register this device before locating chunks")
	}

	if regStatusSnap.Coordinator {
		registryRef.registryMutexValue.Lock()
		coordStore := registryRef.peerInventoryStore
		registryRef.registryMutexValue.Unlock()
		if coordStore == nil {
			return nil, fmt.Errorf("coordinator chunk-location storage is not connected")
		}
		holderDeviceIDs, lookupErr := coordStore.DeviceIDsForChunk(callerCancelCtx, hexDigestKey)
		if lookupErr != nil {
			return nil, lookupErr
		}
		enrolledDevices, listErr := registryRef.readRegisteredDevices(callerCancelCtx)
		if listErr != nil {
			return nil, listErr
		}
		holderSetMap := make(map[string]bool, len(holderDeviceIDs))
		for _, holderID := range holderDeviceIDs {
			holderSetMap[holderID] = true
		}
		onlineHolders := make([]Device, 0)
		for _, peerRecord := range enrolledDevices {
			if peerRecord.DeviceOnline && holderSetMap[peerRecord.DeviceID] {
				onlineHolders = append(onlineHolders, peerRecord)
			}
		}
		return onlineHolders, nil
	}

	var locationsResp ChunkLocations
	queryPath := "/chunks/locations?hash=" + hexDigestKey
	if rpcErr := registryRef.sendRegistryRequest(callerCancelCtx, regStatusSnap.CoordinatorAddress, queryPath, nil, &locationsResp); rpcErr != nil {
		return nil, rpcErr
	}
	if locationsResp.ChunkHash != hexDigestKey {
		return nil, fmt.Errorf("coordinator returned locations for a different chunk")
	}
	if locationsResp.Devices == nil {
		locationsResp.Devices = make([]Device, 0)
	}
	return locationsResp.Devices, nil
}

// RetrieveChunk downloads and SHA-256 verifies a missing chunk from the first
// reachable peer advertising hexDigestKey.
func (registryRef *DeviceRegistry) RetrieveChunk(callerCancelCtx context.Context, hexDigestKey string) ([]byte, Device, error) {
	candidatePeers, locateErr := registryRef.LocateChunk(callerCancelCtx, hexDigestKey)
	if locateErr != nil {
		return nil, Device{}, locateErr
	}
	if len(candidatePeers) == 0 {
		return nil, Device{}, fmt.Errorf("no online device contains chunk %s", hexDigestKey)
	}

	mtlsHttpClient := registryRef.ChunkRetrievalHTTPClient()
	var lastPeerErr error
	for _, peerCandidate := range candidatePeers {
		downloadedBytes, fetchErr := retrieveDeviceChunk(callerCancelCtx, mtlsHttpClient, peerCandidate, hexDigestKey)
		if fetchErr == nil {
			return downloadedBytes, peerCandidate, nil
		}
		lastPeerErr = fetchErr
	}
	return nil, Device{}, fmt.Errorf("cannot retrieve chunk %s from any online device: %w", hexDigestKey, lastPeerErr)
}

// retrieveDeviceChunk fetches one bounded chunk over HTTPS/mTLS from peerTarget
// and verifies its SHA-256 matches hexDigestKey.
func retrieveDeviceChunk(callerCancelCtx context.Context, mtlsHttpClient *http.Client, peerTarget Device, hexDigestKey string) ([]byte, error) {
	if !peerTarget.DeviceOnline || peerTarget.DeviceIP == "" || peerTarget.DevicePort < 1 || peerTarget.DevicePort > 65535 {
		return nil, fmt.Errorf("device %q is not an available chunk source", peerTarget.DeviceName)
	}
	if mtlsHttpClient == nil {
		mtlsHttpClient = chunkRetrievalClient
	}

	endpointUrl := "https://" + net.JoinHostPort(peerTarget.DeviceIP, fmt.Sprintf("%d", peerTarget.DevicePort)) + "/chunks/data?hash=" + hexDigestKey
	outboundReq, reqBuildErr := http.NewRequestWithContext(callerCancelCtx, http.MethodGet, endpointUrl, nil)
	if reqBuildErr != nil {
		return nil, reqBuildErr
	}
	peerResp, reqDoErr := mtlsHttpClient.Do(outboundReq)
	if reqDoErr != nil {
		return nil, fmt.Errorf("request chunk from %s: %w", peerTarget.DeviceName, reqDoErr)
	}
	defer peerResp.Body.Close()
	if peerResp.StatusCode != http.StatusOK {
		errSnippet, _ := io.ReadAll(io.LimitReader(peerResp.Body, 4096))
		return nil, fmt.Errorf("device %s returned %s: %s", peerTarget.DeviceName, peerResp.Status, strings.TrimSpace(string(errSnippet)))
	}

	chunkByteSlice, readBodyErr := io.ReadAll(io.LimitReader(peerResp.Body, maxChunkSize+1))
	if readBodyErr != nil {
		return nil, readBodyErr
	}
	if len(chunkByteSlice) > maxChunkSize {
		return nil, fmt.Errorf("device %s returned a chunk larger than the transfer limit", peerTarget.DeviceName)
	}

	actualShaSum := sha256.Sum256(chunkByteSlice)
	if hex.EncodeToString(actualShaSum[:]) != hexDigestKey {
		return nil, fmt.Errorf("device %s returned a chunk with the wrong SHA-256 hash", peerTarget.DeviceName)
	}
	return chunkByteSlice, nil
}

// chunkDataHandler serves verified local chunks by SHA-256 over mTLS using
// chunkIndexRef to avoid directory scans per request.
func chunkDataHandler(projectRootDir string, peerRegistryRef *DeviceRegistry, chunkIndexRef *ChunkFileIndex) http.HandlerFunc {
	acceptedCacheRoot := filepath.Join(projectRootDir, "File Chunks")
	if chunkIndexRef == nil {
		chunkIndexRef = NewChunkFileIndex(acceptedCacheRoot)
	}
	return func(respWriter http.ResponseWriter, inboundHttpReq *http.Request) {
		if inboundHttpReq.Method != http.MethodGet {
			respWriter.Header().Set("Allow", http.MethodGet)
			http.Error(respWriter, "Only GET requests are allowed", http.StatusMethodNotAllowed)
			return
		}
		if _, authErr := authenticatePeerMTLS(peerRegistryRef, inboundHttpReq, ""); authErr != nil {
			http.Error(respWriter, authErr.Error(), http.StatusUnauthorized)
			return
		}

		wantedHexHash := inboundHttpReq.URL.Query().Get("hash")
		if !validLocationHash(wantedHexHash) {
			http.Error(respWriter, "Provide a lowercase SHA-256 hash", http.StatusBadRequest)
			return
		}

		cachedFilePath, entryFound := chunkIndexRef.Lookup(wantedHexHash)
		if !entryFound {
			http.Error(respWriter, "Chunk not found", http.StatusNotFound)
			return
		}
		if _, pathAllowed := chunkIndexRef.isIndexablePath(cachedFilePath); !pathAllowed {
			chunkIndexRef.RemovePath(cachedFilePath)
			http.Error(respWriter, "Chunk not found", http.StatusNotFound)
			return
		}

		chunkByteSlice, readBlockErr := readBoundedChunk(cachedFilePath)
		if readBlockErr != nil {
			chunkIndexRef.RemovePath(cachedFilePath)
			http.Error(respWriter, "Chunk not found", http.StatusNotFound)
			return
		}
		actualShaSum := sha256.Sum256(chunkByteSlice)
		if hex.EncodeToString(actualShaSum[:]) != wantedHexHash {
			chunkIndexRef.RemovePath(cachedFilePath)
			http.Error(respWriter, "Chunk not found", http.StatusNotFound)
			return
		}

		respWriter.Header().Set("Content-Type", "application/octet-stream")
		respWriter.Header().Set("X-Chunk-SHA256", wantedHexHash)
		respWriter.WriteHeader(http.StatusOK)
		_, _ = respWriter.Write(chunkByteSlice)
	}
}

// receiveChunkInventory updates a registered device's advertised chunk list on
// the coordinator after authenticating its signed request.
func (registryRef *DeviceRegistry) receiveChunkInventory(respWriter http.ResponseWriter, inboundHttpReq *http.Request) {
	if inboundHttpReq.Method != http.MethodPost {
		respWriter.Header().Set("Allow", http.MethodPost)
		http.Error(respWriter, "Only POST requests are allowed", http.StatusMethodNotAllowed)
		return
	}
	if _, authErr := authenticatePeerMTLS(registryRef, inboundHttpReq, ""); authErr != nil {
		http.Error(respWriter, authErr.Error(), http.StatusUnauthorized)
		return
	}

	rawBodyBytes, bodyReadErr := readAuthenticationBody(respWriter, inboundHttpReq)
	if bodyReadErr != nil {
		http.Error(respWriter, "Cannot read chunk report", http.StatusBadRequest)
		return
	}
	var parsedReport ChunkReport
	jsonReadErr := readTransferJSON(respWriter, inboundHttpReq, &parsedReport)
	if jsonReadErr != nil || parsedReport.DeviceID == "" || parsedReport.ChunkHashes == nil {
		http.Error(respWriter, "Provide deviceId and chunkHashes (use [] to clear inventory)", http.StatusBadRequest)
		return
	}
	verifiedDeviceID, sigAuthErr := registryRef.authenticateRegisteredRequest(inboundHttpReq, rawBodyBytes, parsedReport.DeviceID)
	if sigAuthErr != nil {
		http.Error(respWriter, sigAuthErr.Error(), http.StatusUnauthorized)
		return
	}

	dedupedHashList := make([]string, 0, len(parsedReport.ChunkHashes))
	seenHashMap := make(map[string]bool)
	for _, digestStr := range parsedReport.ChunkHashes {
		if !validLocationHash(digestStr) {
			http.Error(respWriter, "Chunk hashes must be lowercase SHA-256 hexadecimal strings", http.StatusBadRequest)
			return
		}
		if !seenHashMap[digestStr] {
			dedupedHashList = append(dedupedHashList, digestStr)
			seenHashMap[digestStr] = true
		}
	}

	registryRef.registryMutexValue.Lock()
	coordStore := registryRef.peerInventoryStore
	isCoordRole := registryRef.currentDeviceSettings.Coordinator
	registryRef.registryMutexValue.Unlock()
	if !isCoordRole || coordStore == nil {
		http.Error(respWriter, "Coordinator chunk-location storage is not connected", http.StatusServiceUnavailable)
		return
	}
	if saveInvErr := coordStore.ReplaceDeviceChunks(inboundHttpReq.Context(), verifiedDeviceID, dedupedHashList); saveInvErr != nil {
		http.Error(respWriter, "Cannot save chunk inventory", http.StatusInternalServerError)
		return
	}
	writeTransferJSON(respWriter, struct {
		Accepted   bool `json:"accepted"`
		ChunkCount int  `json:"chunkCount"`
	}{true, len(dedupedHashList)})
}

// locatePeerChunk handles coordinator GET /chunks/locations queries for online
// devices holding the requested SHA-256 chunk.
func (registryRef *DeviceRegistry) locatePeerChunk(respWriter http.ResponseWriter, inboundHttpReq *http.Request) {
	if inboundHttpReq.Method != http.MethodGet {
		respWriter.Header().Set("Allow", http.MethodGet)
		http.Error(respWriter, "Only GET requests are allowed", http.StatusMethodNotAllowed)
		return
	}
	if _, authErr := registryRef.authenticateRegisteredRequest(inboundHttpReq, nil, ""); authErr != nil {
		http.Error(respWriter, authErr.Error(), http.StatusUnauthorized)
		return
	}

	wantedHexHash := inboundHttpReq.URL.Query().Get("hash")
	if !validLocationHash(wantedHexHash) {
		http.Error(respWriter, "Provide a lowercase SHA-256 hash", http.StatusBadRequest)
		return
	}

	registryRef.registryMutexValue.Lock()
	coordStore := registryRef.peerInventoryStore
	isCoordRole := registryRef.currentDeviceSettings.Coordinator
	registryRef.registryMutexValue.Unlock()
	if !isCoordRole || coordStore == nil {
		http.Error(respWriter, "Coordinator chunk-location storage is not connected", http.StatusServiceUnavailable)
		return
	}

	holderDeviceIDs, lookupErr := coordStore.DeviceIDsForChunk(inboundHttpReq.Context(), wantedHexHash)
	if lookupErr != nil {
		http.Error(respWriter, "Cannot look up chunk locations", http.StatusInternalServerError)
		return
	}
	enrolledDevices, listErr := registryRef.readRegisteredDevices(inboundHttpReq.Context())
	if listErr != nil {
		http.Error(respWriter, "Cannot read registered devices", http.StatusServiceUnavailable)
		return
	}

	holderSetMap := make(map[string]bool, len(holderDeviceIDs))
	for _, holderID := range holderDeviceIDs {
		holderSetMap[holderID] = true
	}

	locationsResp := ChunkLocations{ChunkHash: wantedHexHash, Devices: make([]Device, 0)}
	for _, peerRecord := range enrolledDevices {
		if peerRecord.DeviceOnline && holderSetMap[peerRecord.DeviceID] {
			locationsResp.Devices = append(locationsResp.Devices, peerRecord)
		}
	}
	writeTransferJSON(respWriter, locationsResp)
}
