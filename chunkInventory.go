// Author: Rabindra Neupane
//
// The local device reports the hashes it can serve to the coordinator. When reconstruction needs a
// missing chunk, it looks up candidate peers and retrieves the verified bytes.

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
// reportLocalChunkInventory supplies every verified chunk at present stored here. The coordinator
// looks for peers that have a copy of a requested digest.
func (fileSyncApp *App) reportLocalChunkInventory() error {
	// An unregistered device has no coordinator identity to attach to an inventory report.
	if fileSyncApp.peerDeviceRegistry == nil || !fileSyncApp.peerDeviceRegistry.GetDeviceRegistrationState().IsDeviceRegistered {
		return nil
	}

	// List the published chunk directories under the local cache root.
	cachedFileFolders, folderReadingError := os.ReadDir(fileSyncApp.chunkStoragePath)
	if folderReadingError != nil {
		return fmt.Errorf("read local chunk storage: %w", folderReadingError)
	}

	// Build a set of SHA-256 digests from the cached blocks.
	uniqueChunkDigests := make(map[string]struct{})

	// Traverse each file's cache folder to find chunks held on this device.
	for _, cachedFileFolder := range cachedFileFolders {
		// Skip transfer staging and non-folder entries since they are not accepted chunks.
		if !cachedFileFolder.IsDir() || cachedFileFolder.Name() == ".transfers" {
			continue
		}

		chunkFolderPath := filepath.Join(fileSyncApp.chunkStoragePath, cachedFileFolder.Name())
		orderedChunkFiles, chunkFolderReadingError := os.ReadDir(chunkFolderPath)
		if chunkFolderReadingError != nil {
			return fmt.Errorf("read chunk folder %s: %w", cachedFileFolder.Name(), chunkFolderReadingError)
		}

		// Load cached chunks so the inventory reflects the active bytes.
		for _, cachedChunkFile := range orderedChunkFiles {
			// Use the chunk filename convention to exclude unrelated cache files.
			if cachedChunkFile.IsDir() || !strings.HasSuffix(cachedChunkFile.Name(), ".chunk") {
				continue
			}

			expectedChunkDigest, chunkHashingError := hashStoredFile(filepath.Join(chunkFolderPath, cachedChunkFile.Name()))
			if chunkHashingError != nil {
				return fmt.Errorf("hash stored chunk %s: %w", cachedChunkFile.Name(), chunkHashingError)
			}

			uniqueChunkDigests[expectedChunkDigest] = struct{}{}
		}
	}

	// Apply stable ordering so identical inventories produce predictable requests.
	orderedChunkDigests := make([]string, 0, len(uniqueChunkDigests))

	// Collect the unique digests into the slice sent to the coordinator.
	for expectedChunkDigest := range uniqueChunkDigests {
		orderedChunkDigests = append(orderedChunkDigests, expectedChunkDigest)
	}

	// Order the unique digests before reporting them so map iteration cannot change the order of
	// the inventory.
	sort.Strings(orderedChunkDigests)

	// Limit inventory reporting so a slow coordinator does not block FileSync.
	inventoryReportContext := fileSyncApp.desktopRuntimeContext
	if inventoryReportContext == nil {
		inventoryReportContext = context.Background()
	}

	inventoryReportContext, cancelReportContext := context.WithTimeout(inventoryReportContext, 30*time.Second)
	defer cancelReportContext()

	return fileSyncApp.peerDeviceRegistry.ReportCachedChunkInventory(inventoryReportContext, orderedChunkDigests)
}

// Rabindra Neupane
// scheduleLocalChunkInventoryReport updates locations outside the critical path for a sync.
func (fileSyncApp *App) scheduleLocalChunkInventoryReport() {
	// Report in the background since verified file handling is already complete.
	go func() {
		if inventoryReportingError := fileSyncApp.reportLocalChunkInventory(); inventoryReportingError != nil {
			fmt.Println("Chunk inventory report error:", inventoryReportingError)
		}
	}()
}

// Rabindra Neupane
// FetchMissingChunkFromPeers fetches one missing chunk from a peer and saves it locally.
func (fileSyncApp *App) FetchMissingChunkFromPeers(peerRequestContext context.Context, workspaceFileName string, requestedChunkIndex int, expectedChunkDigest string) error {
	_, currentOperationError := fileSyncApp.fetchMissingChunkFromPeers(peerRequestContext, workspaceFileName, requestedChunkIndex, expectedChunkDigest)
	return currentOperationError
}

// Rabindra Neupane
// fetchMissingChunkFromPeers retrieves a chunk through the distributed chunk-location system,
// verifies its SHA-256 digest, installs it atomically in the local cache, and returns its source peer.
func (fileSyncApp *App) fetchMissingChunkFromPeers(peerRequestContext context.Context, workspaceFileName string, requestedChunkIndex int, expectedChunkDigest string) (network.Device, error) {
	// Refuse unsafe file names or invalid chunk indexes before creating any local paths.
	if workspaceFileName == "" || filepath.Base(workspaceFileName) != workspaceFileName || requestedChunkIndex < 0 {
		return network.Device{}, fmt.Errorf("invalid missing chunk target")
	}

	if fileSyncApp.peerDeviceRegistry == nil {
		return network.Device{}, fmt.Errorf("chunk retrieval requires device registration")
	}

	// Use the supplied operation context, then fall back to the app context.
	if peerRequestContext == nil {
		peerRequestContext = fileSyncApp.desktopRuntimeContext
	}
	if peerRequestContext == nil {
		peerRequestContext = context.Background()
	}

	// Query the coordinator for a peer copy of this chunk and check its hash.
	currentChunkBytes, sourcePeerDevice, chunkRetrievalError := fileSyncApp.peerDeviceRegistry.RetrieveCachedPeerChunk(peerRequestContext, expectedChunkDigest)
	if chunkRetrievalError != nil {
		return network.Device{}, fmt.Errorf("retrieve missing chunk: %w", chunkRetrievalError)
	}

	// Verify the returned bytes against the exact SHA-256 digest that was requested.
	retrievedChunkDigest := sha256.Sum256(currentChunkBytes)
	if hex.EncodeToString(retrievedChunkDigest[:]) != expectedChunkDigest {
		return network.Device{}, fmt.Errorf("retrieved chunk hash does not match requested hash")
	}

	// Prepare the verified bytes first so a partial chunk never appears in cache.
	fileChunkDirectory := filepath.Join(fileSyncApp.chunkStoragePath, workspaceFileName)

	// Assign up the cache folder for the file being rebuilt.
	if directoryCreationError := os.MkdirAll(fileChunkDirectory, 0755); directoryCreationError != nil {
		return network.Device{}, fmt.Errorf("create missing chunk directory: %w", directoryCreationError)
	}

	// Place the temporary file beside the destination so the verified chunk can be published by a
	// rename within the same directory.
	temporaryChunkFile, temporaryCreationError := os.CreateTemp(fileChunkDirectory, ".chunk-*")
	if temporaryCreationError != nil {
		return network.Device{}, fmt.Errorf("stage missing chunk: %w", temporaryCreationError)
	}

	temporaryChunkPath := temporaryChunkFile.Name()
	// Register cleanup for the staging path so an early return discards the temporary output.
	defer os.Remove(temporaryChunkPath)

	if _, chunkWritingError := temporaryChunkFile.Write(currentChunkBytes); chunkWritingError != nil {
		temporaryChunkFile.Close()
		return network.Device{}, fmt.Errorf("write missing chunk: %w", chunkWritingError)
	}

	// Validate for a close error here since it can surface a failure completing the output.
	if temporaryClosingError := temporaryChunkFile.Close(); temporaryClosingError != nil {
		return network.Device{}, fmt.Errorf("close missing chunk: %w", temporaryClosingError)
	}

	// Move the verified chunk into place and update our local chunk index.
	finalChunkPath := filepath.Join(fileChunkDirectory, fmt.Sprintf("chunk_%d.chunk", requestedChunkIndex))

	// Install the verified block after the staging file has been written successfully.
	if chunkRenameError := os.Rename(temporaryChunkPath, finalChunkPath); chunkRenameError != nil {
		return network.Device{}, fmt.Errorf("install missing chunk: %w", chunkRenameError)
	}

	if fileSyncApp.cachedChunkFileIndex != nil {
		fileSyncApp.cachedChunkFileIndex.AddChunkFileLocation(expectedChunkDigest, finalChunkPath)
	}

	// Tell the coordinator this device can now serve the recovered chunk as well.
	fileSyncApp.scheduleLocalChunkInventoryReport()
	return sourcePeerDevice, nil
}
