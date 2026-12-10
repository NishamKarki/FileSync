// Author: Rabindra Neupane
//
// Distributed chunk inventory reporting and peer block recovery, advertising
// local SHA-256 block digests to the coordinator and staging fetched repairs.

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

// scheduleInventoryUpdate dispatches an asynchronous chunk inventory report so
// completed sync or recovery paths never block on coordinator round-trips.
func (syncAppHost *App) scheduleInventoryUpdate() {
	go func() {
		if reportAsyncErr := syncAppHost.publishLocalInventory(); reportAsyncErr != nil {
			fmt.Println("Chunk inventory report error:", reportAsyncErr)
		}
	}()
}

// publishLocalInventory scans accepted per-file directories under File Chunks,
// deduplicates and sorts their SHA-256 digests, and submits them to the coordinator.
func (syncAppHost *App) publishLocalInventory() error {
	if syncAppHost.localDeviceRegistry == nil || !syncAppHost.localDeviceRegistry.Status().Registered {
		return nil
	}

	// Enumerate per-file directories inside chunkStoragePath.
	storageDirList, dirScanErr := os.ReadDir(syncAppHost.chunkStoragePath)
	if dirScanErr != nil {
		return fmt.Errorf("read local chunk storage: %w", dirScanErr)
	}

	// Collect unique content digests across all valid .chunk files.
	uniqueHashSet := make(map[string]struct{})
	for _, folderEntry := range storageDirList {
		if !folderEntry.IsDir() || folderEntry.Name() == ".transfers" {
			continue
		}

		perFileCacheDir := filepath.Join(syncAppHost.chunkStoragePath, folderEntry.Name())
		cachedFileList, fileReadErr := os.ReadDir(perFileCacheDir)
		if fileReadErr != nil {
			return fmt.Errorf("read chunk folder %s: %w", folderEntry.Name(), fileReadErr)
		}

		for _, blockEntry := range cachedFileList {
			if blockEntry.IsDir() || !strings.HasSuffix(blockEntry.Name(), ".chunk") {
				continue
			}
			blockHexHash, blockHashErr := hashStoredFile(filepath.Join(perFileCacheDir, blockEntry.Name()))
			if blockHashErr != nil {
				return fmt.Errorf("hash stored chunk %s: %w", blockEntry.Name(), blockHashErr)
			}
			uniqueHashSet[blockHexHash] = struct{}{}
		}
	}

	// Convert the digest map into a deterministically sorted slice.
	sortedHashList := make([]string, 0, len(uniqueHashSet))
	for digestItem := range uniqueHashSet {
		sortedHashList = append(sortedHashList, digestItem)
	}
	sort.Strings(sortedHashList)

	// Cap coordinator reporting to 30 seconds using a derived timeout context.
	reportBaseCtx := syncAppHost.wailsRuntimeContext
	if reportBaseCtx == nil {
		reportBaseCtx = context.Background()
	}
	reportTimedCtx, cancelReportFn := context.WithTimeout(reportBaseCtx, 30*time.Second)
	defer cancelReportFn()

	return syncAppHost.localDeviceRegistry.ReportChunks(reportTimedCtx, sortedHashList)
}

// FetchMissingChunkFromPeers downloads one missing chunk from a peer and
// installs it into the local cache.
func (syncAppHost *App) FetchMissingChunkFromPeers(callerCancelCtx context.Context, targetFileName string, targetBlockIdx int, wantedHexDigest string) error {
	_, fetchPeerErr := syncAppHost.fetchMissingChunk(callerCancelCtx, targetFileName, targetBlockIdx, wantedHexDigest)
	return fetchPeerErr
}

// fetchMissingChunk requests a block by SHA-256 through the coordinator/peer
// registry, validates its digest, stages it atomically, and returns the donor peer.
func (syncAppHost *App) fetchMissingChunk(callerCancelCtx context.Context, targetFileName string, targetBlockIdx int, wantedHexDigest string) (network.Device, error) {
	// Reject path-traversal names or negative chunk indices upfront.
	if targetFileName == "" || filepath.Base(targetFileName) != targetFileName || targetBlockIdx < 0 {
		return network.Device{}, fmt.Errorf("invalid missing chunk target")
	}
	if syncAppHost.localDeviceRegistry == nil {
		return network.Device{}, fmt.Errorf("chunk retrieval requires device registration")
	}

	// Ensure a non-nil context before invoking network retrieval.
	if callerCancelCtx == nil {
		callerCancelCtx = syncAppHost.wailsRuntimeContext
	}
	if callerCancelCtx == nil {
		callerCancelCtx = context.Background()
	}

	// Download the block from an advertising peer and verify its SHA-256 digest.
	fetchedBlockData, donorPeerObj, retrievePeerErr := syncAppHost.localDeviceRegistry.RetrieveChunk(callerCancelCtx, wantedHexDigest)
	if retrievePeerErr != nil {
		return network.Device{}, fmt.Errorf("retrieve missing chunk: %w", retrievePeerErr)
	}
	actualShaBytes := sha256.Sum256(fetchedBlockData)
	if hex.EncodeToString(actualShaBytes[:]) != wantedHexDigest {
		return network.Device{}, fmt.Errorf("retrieved chunk hash does not match requested hash")
	}

	// Stage the verified bytes into a temporary file inside the target cache folder.
	targetCacheFolder := filepath.Join(syncAppHost.chunkStoragePath, targetFileName)
	if dirEnsureErr := os.MkdirAll(targetCacheFolder, 0755); dirEnsureErr != nil {
		return network.Device{}, fmt.Errorf("create missing chunk directory: %w", dirEnsureErr)
	}
	stagedTempFile, tempCreateErr := os.CreateTemp(targetCacheFolder, ".chunk-*")
	if tempCreateErr != nil {
		return network.Device{}, fmt.Errorf("stage missing chunk: %w", tempCreateErr)
	}
	stagedTempPath := stagedTempFile.Name()
	defer os.Remove(stagedTempPath)

	// Flush and close the temporary file before renaming it into position.
	if _, tempWriteErr := stagedTempFile.Write(fetchedBlockData); tempWriteErr != nil {
		stagedTempFile.Close()
		return network.Device{}, fmt.Errorf("write missing chunk: %w", tempWriteErr)
	}
	if tempCloseErr := stagedTempFile.Close(); tempCloseErr != nil {
		return network.Device{}, fmt.Errorf("close missing chunk: %w", tempCloseErr)
	}

	// Atomically promote the chunk file, index it, and refresh peer inventory.
	destBlockPath := filepath.Join(targetCacheFolder, fmt.Sprintf("chunk_%d.chunk", targetBlockIdx))
	if renameBlockErr := os.Rename(stagedTempPath, destBlockPath); renameBlockErr != nil {
		return network.Device{}, fmt.Errorf("install missing chunk: %w", renameBlockErr)
	}
	if syncAppHost.cachedChunkIndex != nil {
		syncAppHost.cachedChunkIndex.Add(wantedHexDigest, destBlockPath)
	}
	syncAppHost.scheduleInventoryUpdate()
	return donorPeerObj, nil
}
