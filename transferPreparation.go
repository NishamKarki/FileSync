// Author: Rabindra Neupane
//
// Transfer preparation selects or rebuilds cached chunks and records their metadata. It stages
// replacements so later transfer work sees a complete cache.

package main

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// lockTransferPreparation polls for the workspace lock and checks cancellation while waiting.
//
// A normal blocking mutex lock would prevent the caller from noticing context
// cancellation while another file operation holds the mutex. Polling TryLock
// at short intervals allows preparation to stop promptly when the transfer is cancelled.
func (fileSyncApp *App) lockTransferPreparation(operationRequestContext context.Context) error {
	// Inspect for the mutex every 25 ms. This is short enough to remain responsive without
	// continuously spinning and consuming CPU.
	transferResumeTicker := time.NewTicker(25 * time.Millisecond)
	defer transferResumeTicker.Stop()

	for {
		// Abort before another lock attempt if the transfer has already been cancelled.
		if contextCancellationError := operationRequestContext.Err(); contextCancellationError != nil {
			return contextCancellationError
		}

		// TryLock succeeds immediately when no other file-processing operation is active.
		if fileSyncApp.fileProcessingMutex.TryLock() {
			return nil
		}

		// Pause either for cancellation or for the next polling opportunity.
		select {
		case <-operationRequestContext.Done():
			return operationRequestContext.Err()
		case <-transferResumeTicker.C:
		}
	}
}

// stageTransferCache writes the replacement cache and returns a callback to publish or discard it.
//
// The existing cache is first checked chunk-by-chunk using SHA-256. If every
// cached block already matches the newly prepared snapshot, no filesystem swap
// is required. Otherwise, FileSync builds a complete replacement cache in a
// temporary directory and atomically swaps it into place.
//
// The returned function must be called after the surrounding metadata/version transaction
// finishes. Passing committed=true keeps the new cache and indexes it; committed=false restores
// the prior cache when possible.
func (fileSyncApp *App) stageTransferCache(operationRequestContext context.Context, workspaceFileName string, orderedFileChunks []Chunk, transferProgressUpdate func(string, int64, int64), totalContentBytes int64) (func(bool) error, error) {
	// Resolve the workspace-relative key to the file's published cache path.
	transferCacheDirectory := filepath.Join(fileSyncApp.chunkStoragePath, filepath.FromSlash(workspaceFileName))

	// Inspect the existing directory before deciding whether its contents can be reused.
	currentDirectoryEntries, inputReadError := os.ReadDir(transferCacheDirectory)
	if inputReadError != nil && !os.IsNotExist(inputReadError) {
		return nil, inputReadError
	}

	// Chunk cache directories are expected to contain files only. A nested
	// directory would make the cache layout ambiguous, so preparation stops.
	for _, currentDirectoryEntry := range currentDirectoryEntries {
		if currentDirectoryEntry.IsDir() {
			return nil, fmt.Errorf("chunk cache contains a nested directory: %s", currentDirectoryEntry.Name())
		}
	}

	// Each reuse flag records whether the block at the corresponding index already
	// has the exact SHA-256 expected by the new snapshot.
	isChunkReusable := make([]bool, len(orderedFileChunks))

	// Treat a missing cache or a different entry count as dirty immediately. Even when counts
	// match, each chunk is still hashed below.
	settingsNeedUpdate := inputReadError != nil || len(currentDirectoryEntries) != len(orderedFileChunks)

	var verifiedChunkBytes int64
	transferProgressUpdate("Checking cache", 0, totalContentBytes)

	// Verify every expected chunk independently against the cache.
	for cacheChunkPosition, currentFileChunk := range orderedFileChunks {
		// Long preparations remain cancellable between chunk checks.
		if contextCancellationError := operationRequestContext.Err(); contextCancellationError != nil {
			return nil, contextCancellationError
		}

		cachedChunkFilePath := filepath.Join(transferCacheDirectory, fmt.Sprintf("chunk_%d.chunk", currentFileChunk.FileChunkIndex))

		// Read the existing chunk and compare its SHA-256 with the prepared block.
		// Missing or mismatched content is marked for replacement.
		rawInputBytes, fileReadError := os.ReadFile(cachedChunkFilePath)
		isChunkReusable[cacheChunkPosition] = fileReadError == nil && fmt.Sprintf("%x", sha256.Sum256(rawInputBytes)) == currentFileChunk.FileChunkDigest
		settingsNeedUpdate = settingsNeedUpdate || !isChunkReusable[cacheChunkPosition]

		// Progress is based on the bytes represented by chunks already checked.
		verifiedChunkBytes += int64(len(currentFileChunk.FileChunkBytes))
		transferProgressUpdate("Checking cache", verifiedChunkBytes, totalContentBytes)
	}

	// If every cached chunk already matches, no staging or directory swap is needed.
	// The returned hook only indexes the existing cache after the caller confirms commit.
	if !settingsNeedUpdate {
		return func(wasTransactionCommitted bool) error {
			if wasTransactionCommitted {
				fileSyncApp.indexTransferCache(transferCacheDirectory, orderedFileChunks)
			}
			return nil
		}, operationRequestContext.Err()
	}

	// Assemble the replacement cache beside the normal chunk-storage root. Keeping staging on the
	// same filesystem makes later directory renames reliable.
	transferStagingRoot, currentOperationError := os.MkdirTemp(filepath.Dir(fileSyncApp.chunkStoragePath), ".filesync-prepare-*")
	if currentOperationError != nil {
		return nil, currentOperationError
	}

	// Unless ownership of the staging directory is handed to the returned
	// commit/rollback callback, clean it automatically on early failure.
	retainStagingData := false
	defer func() {
		if !retainStagingData {
			_ = os.RemoveAll(transferStagingRoot)
		}
	}()

	// "next" contains the replacement cache while "previous" temporarily holds
	// the old cache during the atomic swap.
	nextCacheDirectory := filepath.Join(transferStagingRoot, "next")
	previousCacheDirectory := filepath.Join(transferStagingRoot, "previous")

	// Create a separate directory for the replacement cache so partially prepared blocks cannot
	// appear in the active cache.
	if directoryCreationError := os.Mkdir(nextCacheDirectory, 0755); directoryCreationError != nil {
		return nil, directoryCreationError
	}

	var stagedChunkBytes int64
	transferProgressUpdate("Staging chunks", 0, totalContentBytes)

	// Construct a complete new cache, reusing unchanged blocks when possible.
	for cacheChunkPosition, currentFileChunk := range orderedFileChunks {
		if contextCancellationError := operationRequestContext.Err(); contextCancellationError != nil {
			return nil, contextCancellationError
		}

		cachedChunkFileName := fmt.Sprintf("chunk_%d.chunk", currentFileChunk.FileChunkIndex)
		targetOutputFilePath := filepath.Join(nextCacheDirectory, cachedChunkFileName)

		// When an existing block is verified, first try to hard-link it into the
		// staging directory. This avoids rewriting identical data.
		//
		// If the block is not reusable or hard-link creation fails, fall back to
		// writing the prepared chunk bytes normally.
		if !isChunkReusable[cacheChunkPosition] || os.Link(filepath.Join(transferCacheDirectory, cachedChunkFileName), targetOutputFilePath) != nil {
			if fileWriteError := os.WriteFile(targetOutputFilePath, currentFileChunk.FileChunkBytes, 0644); fileWriteError != nil {
				return nil, fileWriteError
			}
		}

		// Report progress only after the staged block is available.
		stagedChunkBytes += int64(len(currentFileChunk.FileChunkBytes))
		transferProgressUpdate("Staging chunks", stagedChunkBytes, totalContentBytes)
	}

	// Make sure the cache parent hierarchy exists before the directory swap.
	if directoryCreationError := os.MkdirAll(filepath.Dir(transferCacheDirectory), 0755); directoryCreationError != nil {
		return nil, directoryCreationError
	}

	// Inspect cancellation one last time before changing the live cache.
	if contextCancellationError := operationRequestContext.Err(); contextCancellationError != nil {
		return nil, contextCancellationError
	}

	// Remember whether an old cache exists so rollback knows whether it needs
	// to restore previous data or simply remove the new cache.
	hadPreviousCache := inputReadError == nil

	// Relocate the current cache out of the way without deleting it.
	if hadPreviousCache {
		if fileRenameError := os.Rename(transferCacheDirectory, previousCacheDirectory); fileRenameError != nil {
			return nil, fileRenameError
		}
	}

	// Publish the complete replacement cache with a directory rename.
	if fileRenameError := os.Rename(nextCacheDirectory, transferCacheDirectory); fileRenameError != nil {
		if hadPreviousCache {
			// If publishing fails, immediately try to put the old cache back.
			// Keep the staging directory only when restoration also fails so
			// recovery data is not destroyed.
			archiveRestoreError := os.Rename(previousCacheDirectory, transferCacheDirectory)
			retainStagingData = archiveRestoreError != nil
			return nil, errors.Join(fileRenameError, archiveRestoreError)
		}
		return nil, fileRenameError
	}

	// At this point the replacement cache is live, but the surrounding metadata
	// transaction has not necessarily committed yet. Hand staging ownership to
	// the callback so it can either finalize or roll back the cache.
	retainStagingData = true

	return func(wasTransactionCommitted bool) error {
		if wasTransactionCommitted {
			// Metadata and cache now describe the same version, so refresh the
			// in-memory content index to advertise the new chunk locations.
			fileSyncApp.indexTransferCache(transferCacheDirectory, orderedFileChunks)
		} else {
			// Relocate the new cache back into staging first so the prior cache can reclaim its
			// canonical path.
			if fileRenameError := os.Rename(transferCacheDirectory, nextCacheDirectory); fileRenameError != nil {
				return fileRenameError
			}

			// Restore the old cache when one existed before preparation.
			if hadPreviousCache {
				if fileRenameError := os.Rename(previousCacheDirectory, transferCacheDirectory); fileRenameError != nil {
					return fileRenameError
				}
			}
		}

		// Once commit or rollback has completed, the staging tree is no longer needed.
		return os.RemoveAll(transferStagingRoot)
	}, nil
}

// indexTransferCache updates the in-memory chunk inventory after a version transaction commits.
//
// The index is refreshed only after commit so other FileSync operations never
// advertise chunk paths that belong to an uncommitted or rolled-back snapshot.
func (fileSyncApp *App) indexTransferCache(transferCacheDirectory string, orderedFileChunks []Chunk) {
	// Chunk indexing is optional, so callers can still prepare caches when the
	// index has not been initialized.
	if fileSyncApp.cachedChunkFileIndex == nil {
		return
	}

	// Remove every old reference under this cache directory before inserting
	// the newly committed content mappings.
	fileSyncApp.cachedChunkFileIndex.RemoveIndexedChunkDirectory(transferCacheDirectory)

	// Install each committed chunk by its SHA-256 digest and canonical path.
	for _, currentFileChunk := range orderedFileChunks {
		fileSyncApp.cachedChunkFileIndex.AddChunkFileLocation(currentFileChunk.FileChunkDigest, filepath.Join(transferCacheDirectory, fmt.Sprintf("chunk_%d.chunk", currentFileChunk.FileChunkIndex)))
	}
}
