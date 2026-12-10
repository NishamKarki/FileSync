// Author: Nisham Karki
//
// Local chunk cache persistence and stale-block pruning for workspace files.
// Unchanged blocks are verified by SHA-256 and indexed without rewriting disk.

package main

import (
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
)

// writeChunkCache stores updated file blocks under File Chunks, skips blocks
// whose on-disk SHA-256 already matches, and prunes trailing blocks if shrunk.
// Author: Rabindra Neupane (error handling), Nisham Karki (chunk persistence)
func (syncAppHost *App) writeChunkCache(syncedRelSource string, chunkSliceList []Chunk) error {
	// Resolve the per-file cache folder using the workspace-relative key.
	storeFolderSlug := syncAppHost.chunkStoreKey(syncedRelSource)
	targetCacheDir := filepath.Join(syncAppHost.chunkStoragePath, storeFolderSlug)

	// Ensure the destination chunk directory hierarchy exists on disk.
	if dirCreateErr := os.MkdirAll(targetCacheDir, 0755); dirCreateErr != nil {
		fmt.Println("Chunk folder creation error:", dirCreateErr)
		return dirCreateErr
	}

	// Inspect and persist each block from the snapshot in sequence order.
	for _, blockItem := range chunkSliceList {
		blockFileName := fmt.Sprintf("chunk_%d.chunk", blockItem.Index)
		blockDiskPath := filepath.Join(targetCacheDir, blockFileName)

		// Compare against any pre-existing block on disk to avoid redundant writes.
		if priorDiskBytes, diskReadErr := os.ReadFile(blockDiskPath); diskReadErr == nil {
			priorShaDigest := fmt.Sprintf("%x", sha256.Sum256(priorDiskBytes))
			if priorShaDigest == blockItem.Hash {
				fmt.Println("CHUNK UNCHANGED: ", blockFileName)
				// Refresh the content-addressable index for this verified local block.
				if syncAppHost.cachedChunkIndex != nil {
					syncAppHost.cachedChunkIndex.Add(blockItem.Hash, blockDiskPath)
				}
				continue
			}
			fmt.Println("CHANGED/NEW CHUNK:", blockFileName)
		}

		// Persist modified or newly added block bytes to the canonical cache path.
		if blockWriteErr := os.WriteFile(blockDiskPath, blockItem.Data, 0644); blockWriteErr != nil {
			fmt.Println("Chunk saving error:", blockWriteErr)
			return blockWriteErr
		}

		// Register the written chunk path in the in-memory hash index.
		if syncAppHost.cachedChunkIndex != nil {
			syncAppHost.cachedChunkIndex.Add(blockItem.Hash, blockDiskPath)
		}
	}

	// Remove trailing chunk files left over when a file shrinks in size.
	return syncAppHost.pruneExcessChunks(targetCacheDir, len(chunkSliceList))
}

// chunkStoreKey computes the relative directory key inside File Chunks so
// identically named files in nested folders keep separate chunk caches.
func (syncAppHost *App) chunkStoreKey(syncedRelSource string) string {
	// Fall back to the basename when no workspace root is configured.
	fallbackBaseKey := filepath.Base(syncedRelSource)
	if syncAppHost.syncFolderPath == "" {
		return fallbackBaseKey
	}

	// Preserve subfolder structure relative to Synced Files whenever possible.
	if relStoreSlug, relComputeErr := filepath.Rel(syncAppHost.syncFolderPath, syncedRelSource); relComputeErr == nil && relStoreSlug != "." && !filepath.IsAbs(relStoreSlug) {
		return relStoreSlug
	}
	return fallbackBaseKey
}

// pruneExcessChunks removes cached block files at or above activeBlockCount
// so truncated files do not retain stale trailing chunks on disk.
func (syncAppHost *App) pruneExcessChunks(targetCacheDir string, activeBlockCount int) error {
	// List existing directory entries to bound the trailing index cleanup loop.
	dirItemList, dirListErr := os.ReadDir(targetCacheDir)
	if dirListErr != nil {
		fmt.Println("Chunk folder reading error:", dirListErr)
		return dirListErr
	}

	// Delete each obsolete chunk_N.chunk file and evict it from the hash index.
	for staleOrdinal := activeBlockCount; staleOrdinal < len(dirItemList); staleOrdinal++ {
		staleFileName := fmt.Sprintf("chunk_%d.chunk", staleOrdinal)
		staleFilePath := filepath.Join(targetCacheDir, staleFileName)

		// Abort cleanup if unlinking fails so cache state errors surface immediately.
		if staleUnlinkErr := os.Remove(staleFilePath); staleUnlinkErr != nil {
			fmt.Println("Old chunk removal error:", staleUnlinkErr)
			return staleUnlinkErr
		}

		// Evict the removed chunk path from the in-memory lookup index.
		if syncAppHost.cachedChunkIndex != nil {
			syncAppHost.cachedChunkIndex.RemovePath(staleFilePath)
		}
		fmt.Println("Removed old chunk:", staleFileName)
	}
	return nil
}
