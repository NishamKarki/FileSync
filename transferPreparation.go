// Author: Rabindra Neupane

// Outgoing snapshots prepare a complete replacement cache before installing it.
// The commit callback coordinates the on-disk cache with metadata persistence.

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

// lockTransferPreparation acquires fileProcessingMutex with polling so cancellation remains responsive.
//
// A normal blocking mutex lock would prevent the caller from noticing context
// cancellation while another file operation holds the mutex. Polling TryLock
// at short intervals allows preparation to stop promptly when the transfer is cancelled.
func (fileSyncApplication *App) lockTransferPreparation(activeRequestContext context.Context) error {
	// Check for the mutex every 25 ms. This is short enough to remain responsive
	// without continuously spinning and consuming CPU.
	newTickerPoll := time.NewTicker(25 * time.Millisecond)
	defer newTickerPoll.Stop()

	for {
		// Abort before another lock attempt if the transfer has already been cancelled.
		if requestContextError := activeRequestContext.Err(); requestContextError != nil {
			return requestContextError
		}

		// TryLock succeeds immediately when no other file-processing operation is active.
		if fileSyncApplication.fileProcessingMutex.TryLock() {
			return nil
		}

		// Wait either for cancellation or for the next polling opportunity.
		select {
		case <-activeRequestContext.Done():
			return activeRequestContext.Err()
		case <-newTickerPoll.C:
		}
	}
}

// stageTransferCache prepares a replacement chunk directory in staging and returns a commit/rollback hook.
//
// The existing cache is first checked chunk-by-chunk using SHA-256. If every
// cached block already matches the newly prepared snapshot, no filesystem swap
// is required. Otherwise, FileSync builds a complete replacement cache in a
// temporary directory and atomically swaps it into place.
//
// The returned function must be called after the surrounding metadata/version
// transaction finishes. Passing committed=true keeps the new cache and indexes
// it; committed=false restores the previous cache when possible.
func (fileSyncApplication *App) stageTransferCache(activeRequestContext context.Context, workspaceFileName string, preparedFileBlocks []Chunk, reportTransferProgress func(string, int64, int64), totalFileBytes int64) (func(bool) error, error) {
	// Resolve the canonical cache directory for this file.
	activeCacheDir := filepath.Join(fileSyncApplication.chunkStoragePath, filepath.FromSlash(workspaceFileName))

	// Inspect the existing directory before deciding whether its contents can be reused.
	readDirEntries, readDirError := os.ReadDir(activeCacheDir)
	if readDirError != nil && !os.IsNotExist(readDirError) {
		return nil, readDirError
	}

	// Chunk cache directories are expected to contain files only. A nested
	// directory would make the cache layout ambiguous, so preparation stops.
	for _, currentListEntry := range readDirEntries {
		if currentListEntry.IsDir() {
			return nil, fmt.Errorf("chunk cache contains a nested directory: %s", currentListEntry.Name())
		}
	}

	// reusable[i] records whether the existing chunk at this position already
	// has the exact SHA-256 expected by the new snapshot.
	transferCacheReusable := make([]bool, len(preparedFileBlocks))

	// Treat a missing cache or a different entry count as dirty immediately.
	// Even when counts match, every chunk is still hashed below.
	transferCacheDirty := readDirError != nil || len(readDirEntries) != len(preparedFileBlocks)

	var activeVerifiedBytes int64
	reportTransferProgress("Checking cache", 0, totalFileBytes)

	// Verify every expected chunk independently against the cache.
	for currentItemIndex, currentFileBlock := range preparedFileBlocks {
		// Long preparations remain cancellable between chunk checks.
		if requestContextError := activeRequestContext.Err(); requestContextError != nil {
			return nil, requestContextError
		}

		activeBlkPath := filepath.Join(activeCacheDir, fmt.Sprintf("chunk_%d.chunk", currentFileBlock.Index))

		// Read the existing chunk and compare its SHA-256 with the prepared block.
		// Missing or mismatched content is marked for replacement.
		rawInputBytes, readFileError := os.ReadFile(activeBlkPath)
		transferCacheReusable[currentItemIndex] = readFileError == nil && fmt.Sprintf("%x", sha256.Sum256(rawInputBytes)) == currentFileBlock.Hash
		transferCacheDirty = transferCacheDirty || !transferCacheReusable[currentItemIndex]

		// Progress is based on the bytes represented by chunks already checked.
		activeVerifiedBytes += int64(len(currentFileBlock.Data))
		reportTransferProgress("Checking cache", activeVerifiedBytes, totalFileBytes)
	}

	// If every cached chunk already matches, no staging or directory swap is needed.
	// The returned hook only indexes the existing cache after the caller confirms commit.
	if !transferCacheDirty {
		return func(transferCacheCommitted bool) error {
			if transferCacheCommitted {
				fileSyncApplication.indexTransferCache(activeCacheDir, preparedFileBlocks)
			}
			return nil
		}, activeRequestContext.Err()
	}

	// Build the replacement cache beside the normal chunk-storage root.
	// Keeping staging on the same filesystem makes later directory renames reliable.
	activeStageRoot, stagingCreationError := os.MkdirTemp(filepath.Dir(fileSyncApplication.chunkStoragePath), ".filesync-prepare-*")
	if stagingCreationError != nil {
		return nil, stagingCreationError
	}

	// Unless ownership of the staging directory is handed to the returned
	// commit/rollback callback, clean it automatically on early failure.
	activeKeepStage := false
	defer func() {
		if !activeKeepStage {
			_ = os.RemoveAll(activeStageRoot)
		}
	}()

	// "next" contains the replacement cache while "previous" temporarily holds
	// the old cache during the atomic swap.
	activeNextDir := filepath.Join(activeStageRoot, "next")
	activePrevDir := filepath.Join(activeStageRoot, "previous")

	if operationMkdirError := os.Mkdir(activeNextDir, 0755); operationMkdirError != nil {
		return nil, operationMkdirError
	}

	var activeStagedBytes int64
	reportTransferProgress("Staging chunks", 0, totalFileBytes)

	// Construct a complete new cache, reusing unchanged blocks when possible.
	for rangeIndexI, rangeValueBlk := range preparedFileBlocks {
		if currentOperationError := activeRequestContext.Err(); currentOperationError != nil {
			return nil, currentOperationError
		}

		activeBlkName := fmt.Sprintf("chunk_%d.chunk", rangeValueBlk.Index)
		activeDstPath := filepath.Join(activeNextDir, activeBlkName)

		// When an existing block is verified, first try to hard-link it into the
		// staging directory. This avoids rewriting identical data.
		//
		// If the block is not reusable or hard-link creation fails, fall back to
		// writing the prepared chunk bytes normally.
		if !transferCacheReusable[rangeIndexI] || os.Link(filepath.Join(activeCacheDir, activeBlkName), activeDstPath) != nil {
			if writeFileError := os.WriteFile(activeDstPath, rangeValueBlk.Data, 0644); writeFileError != nil {
				return nil, writeFileError
			}
		}

		// Report progress only after the staged block is available.
		activeStagedBytes += int64(len(rangeValueBlk.Data))
		reportTransferProgress("Staging chunks", activeStagedBytes, totalFileBytes)
	}

	// Ensure the cache parent hierarchy exists before the directory swap.
	if mkdirAllError := os.MkdirAll(filepath.Dir(activeCacheDir), 0755); mkdirAllError != nil {
		return nil, mkdirAllError
	}

	// Check cancellation one last time before changing the live cache.
	if transferCacheErr := activeRequestContext.Err(); transferCacheErr != nil {
		return nil, transferCacheErr
	}

	// Remember whether an old cache exists so rollback knows whether it needs
	// to restore previous data or simply remove the new cache.
	activeHadPrior := readDirError == nil

	// Move the current cache out of the way without deleting it.
	if activeHadPrior {
		if operationRenameError := os.Rename(activeCacheDir, activePrevDir); operationRenameError != nil {
			return nil, operationRenameError
		}
	}

	// Publish the complete replacement cache with a directory rename.
	if activeRenameError := os.Rename(activeNextDir, activeCacheDir); activeRenameError != nil {
		if activeHadPrior {
			// If publishing fails, immediately try to put the old cache back.
			// Keep the staging directory only when restoration also fails so
			// recovery data is not destroyed.
			activeRestoreErr := os.Rename(activePrevDir, activeCacheDir)
			activeKeepStage = activeRestoreErr != nil
			return nil, errors.Join(activeRenameError, activeRestoreErr)
		}
		return nil, activeRenameError
	}

	// At this point the replacement cache is live, but the surrounding metadata
	// transaction has not necessarily committed yet. Hand staging ownership to
	// the callback so it can either finalize or roll back the cache.
	activeKeepStage = true

	return func(currentOperationCommitted bool) error {
		if currentOperationCommitted {
			// Metadata and cache now describe the same version, so refresh the
			// in-memory content index to advertise the new chunk locations.
			fileSyncApplication.indexTransferCache(activeCacheDir, preparedFileBlocks)
		} else {
			// Move the new cache back into staging first so the previous cache
			// can reclaim its canonical path.
			if currentRenameError := os.Rename(activeCacheDir, activeNextDir); currentRenameError != nil {
				return currentRenameError
			}

			// Restore the old cache when one existed before preparation.
			if activeHadPrior {
				if localRenameError := os.Rename(activePrevDir, activeCacheDir); localRenameError != nil {
					return localRenameError
				}
			}
		}

		// Once commit or rollback has completed, the staging tree is no longer needed.
		return os.RemoveAll(activeStageRoot)
	}, nil
}

// indexTransferCache updates the in-memory chunk inventory after a version transaction commits.
//
// The index is refreshed only after commit so other FileSync operations never
// advertise chunk paths that belong to an uncommitted or rolled-back snapshot.
func (fileSyncApplication *App) indexTransferCache(activeCacheDir string, preparedFileBlocks []Chunk) {
	// Chunk indexing is optional, so callers can still prepare caches when the
	// index has not been initialized.
	if fileSyncApplication.cachedChunkIndex == nil {
		return
	}

	// Remove every old reference under this cache directory before inserting
	// the newly committed content mappings.
	fileSyncApplication.cachedChunkIndex.RemoveDir(activeCacheDir)

	// Register each committed chunk by its SHA-256 digest and canonical path.
	for _, currentFileBlock := range preparedFileBlocks {
		fileSyncApplication.cachedChunkIndex.Add(currentFileBlock.Hash, filepath.Join(activeCacheDir, fmt.Sprintf("chunk_%d.chunk", currentFileBlock.Index)))
	}
}
