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

	// Walk each file's cache folder to find chunks held on this device.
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

		// Read cached chunks so the inventory reflects the current bytes.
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

	// Turn the hash set into a list without duplicate entries.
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
	_, err := app.fetchMissingChunkFromPeers(requestContext, fileName, chunkIndex, chunkHash)
	return err
}

// Rabindra Neupane
// fetchMissingChunkFromPeers retrieves a chunk through the distributed chunk-location system,
// verifies its SHA-256 digest, installs it atomically in the local cache, and returns its source peer.
func (app *App) fetchMissingChunkFromPeers(requestContext context.Context, fileName string, chunkIndex int, chunkHash string) (network.Device, error) {
	// Reject unsafe file names or invalid chunk indexes before creating any local paths.
	if fileName == "" || filepath.Base(fileName) != fileName || chunkIndex < 0 {
		return network.Device{}, fmt.Errorf("invalid missing chunk target")
	}

	if app.deviceRegistry == nil {
		return network.Device{}, fmt.Errorf("chunk retrieval requires device registration")
	}

	// Use the supplied operation context, then fall back to the app context.
	if requestContext == nil {
		requestContext = app.ctx
	}
	if requestContext == nil {
		requestContext = context.Background()
	}

	// Ask the coordinator for a peer copy of this chunk and check its hash.
	chunkData, sourceDevice, chunkRetrievalError := app.deviceRegistry.RetrieveChunk(requestContext, chunkHash)
	if chunkRetrievalError != nil {
		return network.Device{}, fmt.Errorf("retrieve missing chunk: %w", chunkRetrievalError)
	}

	// Verify the returned bytes against the exact SHA-256 digest that was requested.
	retrievedHash := sha256.Sum256(chunkData)
	if hex.EncodeToString(retrievedHash[:]) != chunkHash {
		return network.Device{}, fmt.Errorf("retrieved chunk hash does not match requested hash")
	}

	// Stage the verified bytes first so a partial chunk never appears in cache.
	fileChunkDirectory := filepath.Join(app.chunkStoragePath, fileName)

	// Create the cache folder for the file being rebuilt.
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

	// Publish the verified chunk after the temporary write succeeds.
	if chunkRenameError := os.Rename(temporaryChunkPath, finalChunkPath); chunkRenameError != nil {
		return network.Device{}, fmt.Errorf("install missing chunk: %w", chunkRenameError)
	}

	if app.chunkIndex != nil {
		app.chunkIndex.Add(chunkHash, finalChunkPath)
	}

	// Tell the coordinator this device can now serve the recovered chunk as well.
	app.scheduleLocalChunkInventoryReport()
	return sourceDevice, nil
}
