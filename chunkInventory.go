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
// reportLocalChunkInventory provides every verified chunk currently stored here. The coordinator
// uses this complete list to locate available peer copies.
func (fileSyncApp *App) reportLocalChunkInventory() error {
	// Skip reporting until this device has a registered coordinator identity.
	if fileSyncApp.peerDeviceRegistry == nil || !fileSyncApp.peerDeviceRegistry.GetDeviceRegistrationState().IsDeviceRegistered {
		return nil
	}

	// Read the accepted per-file chunk folders from local storage.
	cachedFileFolders, folderReadingError := os.ReadDir(fileSyncApp.chunkStoragePath)
	if folderReadingError != nil {
		return fmt.Errorf("read local chunk storage: %w", folderReadingError)
	}

	// Hash each stored chunk and keep each content identity only once.
	uniqueChunkDigests := make(map[string]struct{})

	// Walk each file's cache folder to find chunks held on this device.
	for _, cachedFileFolder := range cachedFileFolders {
		// Ignore transfer staging and non-folder entries because they are not accepted chunks.
		if !cachedFileFolder.IsDir() || cachedFileFolder.Name() == ".transfers" {
			continue
		}

		chunkFolderPath := filepath.Join(fileSyncApp.chunkStoragePath, cachedFileFolder.Name())
		orderedChunkFiles, chunkFolderReadingError := os.ReadDir(chunkFolderPath)
		if chunkFolderReadingError != nil {
			return fmt.Errorf("read chunk folder %s: %w", cachedFileFolder.Name(), chunkFolderReadingError)
		}

		// Read cached chunks so the inventory reflects the current bytes.
		for _, cachedChunkFile := range orderedChunkFiles {
			// Report only the normal chunk files produced by FileSync.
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

	// Use stable ordering so identical inventories produce predictable requests.
	orderedChunkDigests := make([]string, 0, len(uniqueChunkDigests))

	// Turn the hash set into a list without duplicate entries.
	for expectedChunkDigest := range uniqueChunkDigests {
		orderedChunkDigests = append(orderedChunkDigests, expectedChunkDigest)
	}

	// Order the unique digests before reporting them so map iteration cannot change the order of
	// the inventory.
	sort.Strings(orderedChunkDigests)

	// Restrict inventory reporting so a slow coordinator does not block FileSync.
	inventoryReportContext := fileSyncApp.desktopRuntimeContext
	if inventoryReportContext == nil {
		inventoryReportContext = context.Background()
	}

	inventoryReportContext, cancelReportContext := context.WithTimeout(inventoryReportContext, 30*time.Second)
	defer cancelReportContext()

	return fileSyncApp.peerDeviceRegistry.ReportCachedChunkInventory(inventoryReportContext, orderedChunkDigests)
}

// Rabindra Neupane
// scheduleLocalChunkInventoryReport refreshes locations without delaying a sync.
func (fileSyncApp *App) scheduleLocalChunkInventoryReport() {
	// Report in the background because verified file handling is already complete.
	go func() {
		if inventoryReportingError := fileSyncApp.reportLocalChunkInventory(); inventoryReportingError != nil {
			fmt.Println("Chunk inventory report error:", inventoryReportingError)
		}
	}()
}

// Rabindra Neupane
// FetchMissingChunkFromPeers downloads one missing chunk from a peer and saves it locally.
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

	// Ask the coordinator for a peer copy of this chunk and check its hash.
	currentChunkBytes, sourcePeerDevice, chunkRetrievalError := fileSyncApp.peerDeviceRegistry.RetrieveCachedPeerChunk(peerRequestContext, expectedChunkDigest)
	if chunkRetrievalError != nil {
		return network.Device{}, fmt.Errorf("retrieve missing chunk: %w", chunkRetrievalError)
	}

	// Verify the returned bytes against the exact SHA-256 digest that was requested.
	retrievedChunkDigest := sha256.Sum256(currentChunkBytes)
	if hex.EncodeToString(retrievedChunkDigest[:]) != expectedChunkDigest {
		return network.Device{}, fmt.Errorf("retrieved chunk hash does not match requested hash")
	}

	// Stage the verified bytes first so a partial chunk never appears in cache.
	fileChunkDirectory := filepath.Join(fileSyncApp.chunkStoragePath, workspaceFileName)

	// Set up the cache folder for the file being rebuilt.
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

	// Check for a close error here because it can surface a failure completing the output.
	if temporaryClosingError := temporaryChunkFile.Close(); temporaryClosingError != nil {
		return network.Device{}, fmt.Errorf("close missing chunk: %w", temporaryClosingError)
	}

	// Relocate the verified chunk into place and update our local chunk index.
	finalChunkPath := filepath.Join(fileChunkDirectory, fmt.Sprintf("chunk_%d.chunk", requestedChunkIndex))

	// Publish the verified chunk after the temporary write succeeds.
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
