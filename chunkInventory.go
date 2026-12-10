// Author: Rabindra Neupane

// Peers advertise the verified chunks they can serve by content digest.
// Recovery can ask the coordinator for alternate peers and verify their bytes before caching them.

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
// publishLocalInventory reports every verified chunk currently stored here.
// The coordinator uses this complete list to locate available peer copies.
func (fileSyncApplication *App) publishLocalInventory() error {
	// Skip reporting until this device has a registered coordinator identity.
	if fileSyncApplication.localDeviceRegistry == nil || !fileSyncApplication.localDeviceRegistry.Status().Registered {
		return nil
	}

	// Read the accepted per-file chunk folders from local storage.
	chunkFileFolders, folderReadingError := os.ReadDir(fileSyncApplication.chunkStoragePath)
	if folderReadingError != nil {
		return fmt.Errorf("read local chunk storage: %w", folderReadingError)
	}

	// Hash each stored chunk and keep each content identity only once.
	chunkUniqueHashes := make(map[string]struct{})

	// Walk each file's cache folder to find chunks held on this device.
	for _, chunkFileFolder := range chunkFileFolders {
		// Ignore transfer staging and non-folder entries because they are not accepted chunks.
		if !chunkFileFolder.IsDir() || chunkFileFolder.Name() == ".transfers" {
			continue
		}

		chunkFolderPath := filepath.Join(fileSyncApplication.chunkStoragePath, chunkFileFolder.Name())
		acceptedChunkFiles, readDirError := os.ReadDir(chunkFolderPath)
		if readDirError != nil {
			return fmt.Errorf("read chunk folder %s: %w", chunkFileFolder.Name(), readDirError)
		}

		// Read cached chunks so the inventory reflects the current bytes.
		for _, acceptedChunkFile := range acceptedChunkFiles {
			// Report only the normal chunk files produced by FileSync.
			if acceptedChunkFile.IsDir() || !strings.HasSuffix(acceptedChunkFile.Name(), ".chunk") {
				continue
			}

			expectedChunkDigest, chunkHashingError := hashStoredFile(filepath.Join(chunkFolderPath, acceptedChunkFile.Name()))
			if chunkHashingError != nil {
				return fmt.Errorf("hash stored chunk %s: %w", acceptedChunkFile.Name(), chunkHashingError)
			}

			chunkUniqueHashes[expectedChunkDigest] = struct{}{}
		}
	}

	// Use stable ordering so identical inventories produce predictable requests.
	reportedChunkHashes := make([]string, 0, len(chunkUniqueHashes))

	// Turn the hash set into a list without duplicate entries.
	for requestedChunkHash := range chunkUniqueHashes {
		reportedChunkHashes = append(reportedChunkHashes, requestedChunkHash)
	}

	sort.Strings(reportedChunkHashes)

	// Bound inventory reporting so a slow coordinator does not block FileSync.
	chunkReportContext := fileSyncApplication.wailsRuntimeContext
	if chunkReportContext == nil {
		chunkReportContext = context.Background()
	}

	chunkReportContext, chunkCancelReport := context.WithTimeout(chunkReportContext, 30*time.Second)
	defer chunkCancelReport()

	return fileSyncApplication.localDeviceRegistry.ReportChunks(chunkReportContext, reportedChunkHashes)
}

// Rabindra Neupane
// scheduleInventoryUpdate updates locations without delaying a sync.
func (fileSyncApplication *App) scheduleInventoryUpdate() {
	// Report in the background because verified file handling is already complete.
	go func() {
		if inventoryReportingError := fileSyncApplication.publishLocalInventory(); inventoryReportingError != nil {
			fmt.Println("Chunk inventory report error:", inventoryReportingError)
		}
	}()
}

// Rabindra Neupane
// FetchMissingChunkFromPeers downloads one missing chunk from a peer and saves it locally.
func (fileSyncApplication *App) FetchMissingChunkFromPeers(chunkRequestContext context.Context, workspaceFileName string, indexedChunkCache int, expectedChunkDigest string) error {
	_, fetchMissingError := fileSyncApplication.fetchMissingChunk(chunkRequestContext, workspaceFileName, indexedChunkCache, expectedChunkDigest)
	return fetchMissingError
}

// Rabindra Neupane
// fetchMissingChunk retrieves a chunk through the distributed chunk-location system,
// verifies its SHA-256 digest, installs it atomically in the local cache, and returns its source peer.
func (fileSyncApplication *App) fetchMissingChunk(chunkRequestContext context.Context, workspaceFileName string, indexedChunkCache int, expectedChunkDigest string) (network.Device, error) {
	// Reject unsafe file names or invalid chunk indexes before creating any local paths.
	if workspaceFileName == "" || filepath.Base(workspaceFileName) != workspaceFileName || indexedChunkCache < 0 {
		return network.Device{}, fmt.Errorf("invalid missing chunk target")
	}

	if fileSyncApplication.localDeviceRegistry == nil {
		return network.Device{}, fmt.Errorf("chunk retrieval requires device registration")
	}

	// Use the supplied operation context, then fall back to the app context.
	if chunkRequestContext == nil {
		chunkRequestContext = fileSyncApplication.wailsRuntimeContext
	}
	if chunkRequestContext == nil {
		chunkRequestContext = context.Background()
	}

	// Ask the coordinator for a peer copy of this chunk and check its hash.
	verifiedChunkData, chunkSourceDevice, chunkRetrievalError := fileSyncApplication.localDeviceRegistry.RetrieveChunk(chunkRequestContext, expectedChunkDigest)
	if chunkRetrievalError != nil {
		return network.Device{}, fmt.Errorf("retrieve missing chunk: %w", chunkRetrievalError)
	}

	// Verify the returned bytes against the exact SHA-256 digest that was requested.
	chunkRetrievedHash := sha256.Sum256(verifiedChunkData)
	if hex.EncodeToString(chunkRetrievedHash[:]) != expectedChunkDigest {
		return network.Device{}, fmt.Errorf("retrieved chunk hash does not match requested hash")
	}

	// Stage the verified bytes first so a partial chunk never appears in cache.
	fileChunkDirectory := filepath.Join(fileSyncApplication.chunkStoragePath, workspaceFileName)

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

	if _, chunkWritingError := temporaryChunkFile.Write(verifiedChunkData); chunkWritingError != nil {
		temporaryChunkFile.Close()
		return network.Device{}, fmt.Errorf("write missing chunk: %w", chunkWritingError)
	}

	if temporaryClosingError := temporaryChunkFile.Close(); temporaryClosingError != nil {
		return network.Device{}, fmt.Errorf("close missing chunk: %w", temporaryClosingError)
	}

	// Move the verified chunk into place and update our local chunk index.
	finalChunkPath := filepath.Join(fileChunkDirectory, fmt.Sprintf("chunk_%d.chunk", indexedChunkCache))

	// Publish the verified chunk after the temporary write succeeds.
	if chunkRenameError := os.Rename(temporaryChunkPath, finalChunkPath); chunkRenameError != nil {
		return network.Device{}, fmt.Errorf("install missing chunk: %w", chunkRenameError)
	}

	if fileSyncApplication.cachedChunkIndex != nil {
		fileSyncApplication.cachedChunkIndex.Add(expectedChunkDigest, finalChunkPath)
	}

	// Tell the coordinator this device can now serve the recovered chunk as well.
	fileSyncApplication.scheduleInventoryUpdate()
	return chunkSourceDevice, nil
}
