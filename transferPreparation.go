// Author: Rabindra Neupane
//
// Atomic chunk-cache staging and cancellation-aware locking for outgoing sync
// preparation, returning a commit-or-rollback callback for transaction safety.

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

// lockTransferPreparation acquires fileProcessingMutex by polling TryLock every
// 25ms so waiting transfers abort promptly when callerCancelCtx is cancelled.
func (syncAppHost *App) lockTransferPreparation(callerCancelCtx context.Context) error {
	pollTickTimer := time.NewTicker(25 * time.Millisecond)
	defer pollTickTimer.Stop()

	for {
		if ctxErr := callerCancelCtx.Err(); ctxErr != nil {
			return ctxErr
		}
		if syncAppHost.fileProcessingMutex.TryLock() {
			return nil
		}

		// Wait for either context cancellation or the next lock probe tick.
		select {
		case <-callerCancelCtx.Done():
			return callerCancelCtx.Err()
		case <-pollTickTimer.C:
		}
	}
}

// indexTransferCache refreshes the in-memory chunk hash index for cacheDirPath
// after the caller's metadata transaction commits.
func (syncAppHost *App) indexTransferCache(cacheDirPath string, chunkSliceList []Chunk) {
	if syncAppHost.cachedChunkIndex == nil {
		return
	}

	// Clear stale paths under cacheDirPath before registering committed chunks.
	syncAppHost.cachedChunkIndex.RemoveDir(cacheDirPath)
	for _, blockItem := range chunkSliceList {
		syncAppHost.cachedChunkIndex.Add(blockItem.Hash, filepath.Join(cacheDirPath, fmt.Sprintf("chunk_%d.chunk", blockItem.Index)))
	}
}

// stageTransferCache verifies existing cached blocks against chunkSliceList,
// stages a replacement directory via hard-links/writes when needed, and returns
// a commit-or-rollback finalizer hook.
func (syncAppHost *App) stageTransferCache(
	callerCancelCtx context.Context,
	targetRelPath string,
	chunkSliceList []Chunk,
	progressStepHook func(string, int64, int64),
	sourceByteTotal int64,
) (func(bool) error, error) {
	cacheDirPath := filepath.Join(syncAppHost.chunkStoragePath, filepath.FromSlash(targetRelPath))
	existingDirItems, dirReadErr := os.ReadDir(cacheDirPath)
	if dirReadErr != nil && !os.IsNotExist(dirReadErr) {
		return nil, dirReadErr
	}

	// Reject unexpected nested subdirectories inside a file's chunk cache.
	for _, dirEntryItem := range existingDirItems {
		if dirEntryItem.IsDir() {
			return nil, fmt.Errorf("chunk cache contains a nested directory: %s", dirEntryItem.Name())
		}
	}

	// Check each cached block's SHA-256 against the newly chunked snapshot.
	reusableBlockMask := make([]bool, len(chunkSliceList))
	cacheNeedsSwap := dirReadErr != nil || len(existingDirItems) != len(chunkSliceList)
	var checkedByteTotal int64
	progressStepHook("Checking cache", 0, sourceByteTotal)

	for blockIdx, blockItem := range chunkSliceList {
		if ctxErr := callerCancelCtx.Err(); ctxErr != nil {
			return nil, ctxErr
		}
		blockDiskPath := filepath.Join(cacheDirPath, fmt.Sprintf("chunk_%d.chunk", blockItem.Index))
		cachedBytes, fileReadErr := os.ReadFile(blockDiskPath)
		reusableBlockMask[blockIdx] = fileReadErr == nil && fmt.Sprintf("%x", sha256.Sum256(cachedBytes)) == blockItem.Hash
		cacheNeedsSwap = cacheNeedsSwap || !reusableBlockMask[blockIdx]

		checkedByteTotal += int64(len(blockItem.Data))
		progressStepHook("Checking cache", checkedByteTotal, sourceByteTotal)
	}

	// Fast path: reuse the intact cache and only refresh the index on commit.
	if !cacheNeedsSwap {
		return func(didCommit bool) error {
			if didCommit {
				syncAppHost.indexTransferCache(cacheDirPath, chunkSliceList)
			}
			return nil
		}, callerCancelCtx.Err()
	}

	// Create a sibling staging root so directory renames stay on one filesystem.
	stageTempRoot, stageMkdirErr := os.MkdirTemp(filepath.Dir(syncAppHost.chunkStoragePath), ".filesync-prepare-*")
	if stageMkdirErr != nil {
		return nil, stageMkdirErr
	}
	retainStageTree := false
	defer func() {
		if !retainStageTree {
			_ = os.RemoveAll(stageTempRoot)
		}
	}()

	stagedNextDir := filepath.Join(stageTempRoot, "next")
	stagedPrevDir := filepath.Join(stageTempRoot, "previous")
	if nextDirErr := os.Mkdir(stagedNextDir, 0755); nextDirErr != nil {
		return nil, nextDirErr
	}

	// Populate the replacement cache, hard-linking verified blocks when possible.
	var stagedByteTotal int64
	progressStepHook("Staging chunks", 0, sourceByteTotal)
	for blockIdx, blockItem := range chunkSliceList {
		if ctxErr := callerCancelCtx.Err(); ctxErr != nil {
			return nil, ctxErr
		}
		blockFileName := fmt.Sprintf("chunk_%d.chunk", blockItem.Index)
		stagedBlockPath := filepath.Join(stagedNextDir, blockFileName)

		if !reusableBlockMask[blockIdx] || os.Link(filepath.Join(cacheDirPath, blockFileName), stagedBlockPath) != nil {
			if writeBlockErr := os.WriteFile(stagedBlockPath, blockItem.Data, 0644); writeBlockErr != nil {
				return nil, writeBlockErr
			}
		}
		stagedByteTotal += int64(len(blockItem.Data))
		progressStepHook("Staging chunks", stagedByteTotal, sourceByteTotal)
	}

	// Ensure parent cache directories exist and confirm cancellation hasn't fired.
	if parentMkdirErr := os.MkdirAll(filepath.Dir(cacheDirPath), 0755); parentMkdirErr != nil {
		return nil, parentMkdirErr
	}
	if ctxErr := callerCancelCtx.Err(); ctxErr != nil {
		return nil, ctxErr
	}

	// Swap any existing cache to "previous" and promote "next" into place.
	hadPriorCache := dirReadErr == nil
	if hadPriorCache {
		if moveOldErr := os.Rename(cacheDirPath, stagedPrevDir); moveOldErr != nil {
			return nil, moveOldErr
		}
	}
	if promoteNewErr := os.Rename(stagedNextDir, cacheDirPath); promoteNewErr != nil {
		if hadPriorCache {
			restoreOldErr := os.Rename(stagedPrevDir, cacheDirPath)
			retainStageTree = restoreOldErr != nil
			return nil, errors.Join(promoteNewErr, restoreOldErr)
		}
		return nil, promoteNewErr
	}

	// Hand staging ownership to the caller's commit/rollback callback.
	retainStageTree = true
	return func(didCommit bool) error {
		if didCommit {
			syncAppHost.indexTransferCache(cacheDirPath, chunkSliceList)
		} else {
			if revertNewErr := os.Rename(cacheDirPath, stagedNextDir); revertNewErr != nil {
				return revertNewErr
			}
			if hadPriorCache {
				if revertOldErr := os.Rename(stagedPrevDir, cacheDirPath); revertOldErr != nil {
					return revertOldErr
				}
			}
		}
		return os.RemoveAll(stageTempRoot)
	}, nil
}
