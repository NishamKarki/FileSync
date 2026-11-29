// Author: Rabindra Neupane
package main

import (
	"FileSyncWails/network"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// PeerRecoveryChunk records the peer that supplied one verified recovered block.
type PeerRecoveryChunk struct {
	ChunkIndex int    `json:"chunkIndex"`
	PeerName   string `json:"peerName"`
	PeerID     string `json:"peerId"`
}

// PeerRecoveryResult reports the verified recovery and reconstruction outcome for one file.
type PeerRecoveryResult struct {
	FileName        string              `json:"fileName"`
	RecoveredChunks int                 `json:"recoveredChunks"`
	SuppliedBy      []PeerRecoveryChunk `json:"suppliedBy"`
	Reconstructed   bool                `json:"reconstructed"`
}

// PeerChunkAvailability lists registered online holders for one recorded file chunk.
type PeerChunkAvailability struct {
	ChunkIndex int              `json:"chunkIndex"`
	ChunkHash  string           `json:"chunkHash"`
	Devices    []network.Device `json:"devices"`
}

// Rabindra Neupane
// reportLocalChunkInventory reports every verified chunk currently stored here.
// The coordinator uses this complete list to locate available peer copies.
func (app *App) reportLocalChunkInventory() error {
	// Skip reporting until this device has a registered coordinator identity.
	if app.deviceRegistry == nil || !app.deviceRegistry.Status().Registered {
		return nil
	}

	// Read the accepted per-file chunk folders from local storage.
	fileFolders, folderReadingError := os.ReadDir(app.chunkStoragePath)
	if folderReadingError != nil {
		return fmt.Errorf("read local chunk storage: %w", folderReadingError)
	}

	// Hash each stored chunk and keep each content identity only once.
	uniqueHashes := make(map[string]struct{})
	for _, fileFolder := range fileFolders {
		// Ignore transfer staging and non-folder entries because they are not accepted chunks.
		if !fileFolder.IsDir() || fileFolder.Name() == ".transfers" {
			continue
		}
		chunkFolderPath := filepath.Join(app.chunkStoragePath, fileFolder.Name())
		chunkFiles, chunkFolderReadingError := os.ReadDir(chunkFolderPath)
		if chunkFolderReadingError != nil {
			return fmt.Errorf("read chunk folder %s: %w", fileFolder.Name(), chunkFolderReadingError)
		}
		for _, chunkFile := range chunkFiles {
			// Report only the normal chunk files produced by FileSync.
			if chunkFile.IsDir() || !strings.HasSuffix(chunkFile.Name(), ".chunk") {
				continue
			}
			chunkHash, chunkHashingError := hashStoredFile(filepath.Join(chunkFolderPath, chunkFile.Name()))
			if chunkHashingError != nil {
				return fmt.Errorf("hash stored chunk %s: %w", chunkFile.Name(), chunkHashingError)
			}
			uniqueHashes[chunkHash] = struct{}{}
		}
	}

	// Use stable ordering so identical inventories produce predictable requests.
	chunkHashes := make([]string, 0, len(uniqueHashes))
	for chunkHash := range uniqueHashes {
		chunkHashes = append(chunkHashes, chunkHash)
	}
	sort.Strings(chunkHashes)

	// Bound inventory reporting so a slow coordinator does not block FileSync.
	reportContext := app.ctx
	if reportContext == nil {
		reportContext = context.Background()
	}
	reportContext, cancelReport := context.WithTimeout(reportContext, 30*time.Second)
	defer cancelReport()
	return app.deviceRegistry.ReportChunks(reportContext, chunkHashes)
}

// Rabindra Neupane
// scheduleLocalChunkInventoryReport updates locations without delaying a sync.
func (app *App) scheduleLocalChunkInventoryReport() {
	// Report in the background because verified file handling is already complete.
	go func() {
		if inventoryReportingError := app.reportLocalChunkInventory(); inventoryReportingError != nil {
			fmt.Println("Chunk inventory report error:", inventoryReportingError)
		}
	}()
}

// Rabindra Neupane
// FetchMissingChunkFromPeers downloads one missing chunk from a peer and saves it locally.
func (app *App) FetchMissingChunkFromPeers(requestContext context.Context, fileName string, chunkIndex int, chunkHash string) error {
	// Retrieve the chunk while discarding the provider details for compatibility callers.
	_, retrievalError := app.fetchMissingChunkFromPeers(requestContext, fileName, chunkIndex, chunkHash)
	return retrievalError
}

// fetchMissingChunkFromPeers retrieves, verifies, and atomically installs one missing chunk.
func (app *App) fetchMissingChunkFromPeers(requestContext context.Context, fileName string, chunkIndex int, chunkHash string) (network.Device, error) {
	if fileName == "" || filepath.Base(fileName) != fileName || chunkIndex < 0 {
		return network.Device{}, fmt.Errorf("invalid missing chunk target")
	}
	if app.deviceRegistry == nil {
		return network.Device{}, fmt.Errorf("chunk retrieval requires device registration")
	}
	if requestContext == nil {
		requestContext = app.ctx
	}
	if requestContext == nil {
		requestContext = context.Background()
	}

	// Ask the coordinator for a peer copy of this chunk and check its hash.
	chunkData, provider, chunkRetrievalError := app.deviceRegistry.RetrieveChunk(requestContext, chunkHash)
	if chunkRetrievalError != nil {
		return network.Device{}, fmt.Errorf("retrieve missing chunk: %w", chunkRetrievalError)
	}
	retrievedHash := sha256.Sum256(chunkData)
	if hex.EncodeToString(retrievedHash[:]) != chunkHash {
		return network.Device{}, fmt.Errorf("retrieved chunk hash does not match requested hash")
	}

	// Stage the verified bytes first so a partial chunk never appears in cache.
	fileChunkDirectory := filepath.Join(app.chunkStoragePath, fileName)
	if directoryCreationError := os.MkdirAll(fileChunkDirectory, 0755); directoryCreationError != nil {
		return network.Device{}, fmt.Errorf("create missing chunk directory: %w", directoryCreationError)
	}
	temporaryChunkFile, temporaryCreationError := os.CreateTemp(fileChunkDirectory, ".chunk-*")
	if temporaryCreationError != nil {
		return network.Device{}, fmt.Errorf("stage missing chunk: %w", temporaryCreationError)
	}
	temporaryChunkPath := temporaryChunkFile.Name()
	defer os.Remove(temporaryChunkPath)
	if _, chunkWritingError := temporaryChunkFile.Write(chunkData); chunkWritingError != nil {
		temporaryChunkFile.Close()
		return network.Device{}, fmt.Errorf("write missing chunk: %w", chunkWritingError)
	}
	if temporaryClosingError := temporaryChunkFile.Close(); temporaryClosingError != nil {
		return network.Device{}, fmt.Errorf("close missing chunk: %w", temporaryClosingError)
	}

	// Move the verified chunk into place and update our local chunk index.
	finalChunkPath := filepath.Join(fileChunkDirectory, fmt.Sprintf("chunk_%d.chunk", chunkIndex))
	if chunkRenameError := os.Rename(temporaryChunkPath, finalChunkPath); chunkRenameError != nil {
		return network.Device{}, fmt.Errorf("install missing chunk: %w", chunkRenameError)
	}
	if app.chunkIndex != nil {
		app.chunkIndex.Add(chunkHash, finalChunkPath)
	}
	app.scheduleLocalChunkInventoryReport()
	return provider, nil
}

// GetPeerChunkAvailability lists online peers that the coordinator reports for every recorded chunk.
func (app *App) GetPeerChunkAvailability(fileName string) ([]PeerChunkAvailability, error) {
	// Validate the flat file name before querying its recorded metadata.
	if fileName == "" || filepath.Base(fileName) != fileName {
		return nil, fmt.Errorf("select a valid file name")
	}
	if app.db == nil || app.deviceRegistry == nil || !app.deviceRegistry.Status().Registered {
		return nil, fmt.Errorf("peer availability requires a registered device")
	}
	// Read ordered chunk hashes for the file version that reconstruction would use.
	chunkRows, queryError := app.db.Query(`SELECT c.chunk_index, c.chunk_hash
		FROM files f
		JOIN file_versions v ON v.file_id = f.id AND v.version_number = f.current_version
		JOIN chunks c ON c.file_version_id = v.id
		WHERE f.id = ?
		ORDER BY c.chunk_index`, fileName)
	if queryError != nil {
		return nil, fmt.Errorf("read recorded chunks: %w", queryError)
	}
	defer chunkRows.Close()
	availability := make([]PeerChunkAvailability, 0)
	requestContext := app.ctx
	if requestContext == nil {
		requestContext = context.Background()
	}
	// Ask the coordinator for online holders of each content-addressed chunk.
	for chunkRows.Next() {
		var record PeerChunkAvailability
		if scanError := chunkRows.Scan(&record.ChunkIndex, &record.ChunkHash); scanError != nil {
			return nil, fmt.Errorf("read recorded chunk: %w", scanError)
		}
		devices, locateError := app.deviceRegistry.LocateChunk(requestContext, record.ChunkHash)
		if locateError != nil {
			return nil, fmt.Errorf("locate chunk %d: %w", record.ChunkIndex, locateError)
		}
		record.Devices = devices
		availability = append(availability, record)
	}
	if iterationError := chunkRows.Err(); iterationError != nil {
		return nil, fmt.Errorf("iterate recorded chunks: %w", iterationError)
	}
	return availability, nil
}
