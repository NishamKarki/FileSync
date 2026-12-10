// Author: Rabindra Neupane
//
// Transfer-preparation staging and chunk-cache commit helpers.
//
// These functions prepare the local chunk cache for an outgoing transfer without
// exposing a partially updated cache. Existing verified chunks are reused when
// possible, replacement data is assembled in a temporary staging directory, and
// the caller receives a commit/rollback callback that finalizes the cache only
// after the surrounding version transaction succeeds.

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
func (app *App) lockTransferPreparation(ctx context.Context) error {
	// Check for the mutex every 25 ms. This is short enough to remain responsive
	// without continuously spinning and consuming CPU.
	poll := time.NewTicker(25 * time.Millisecond)
	defer poll.Stop()

	for {
		// Abort before another lock attempt if the transfer has already been cancelled.
		if err := ctx.Err(); err != nil {
			return err
		}

		// TryLock succeeds immediately when no other file-processing operation is active.
		if app.fileProcessingMutex.TryLock() {
			return nil
		}

		// Wait either for cancellation or for the next polling opportunity.
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-poll.C:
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
func (app *App) stageTransferCache(ctx context.Context, fileName string, chunks []Chunk, progress func(string, int64, int64), totalBytes int64) (func(bool) error, error) {
	// Resolve the canonical cache directory for this file.
	cacheDir := filepath.Join(app.chunkStoragePath, filepath.FromSlash(fileName))

	// Inspect the existing directory before deciding whether its contents can be reused.
	entries, readErr := os.ReadDir(cacheDir)
	if readErr != nil && !os.IsNotExist(readErr) {
		return nil, readErr
	}

	// Chunk cache directories are expected to contain files only. A nested
	// directory would make the cache layout ambiguous, so preparation stops.
	for _, entry := range entries {
		if entry.IsDir() {
			return nil, fmt.Errorf("chunk cache contains a nested directory: %s", entry.Name())
		}
	}

	// reusable[i] records whether the existing chunk at this position already
	// has the exact SHA-256 expected by the new snapshot.
	reusable := make([]bool, len(chunks))

	// Treat a missing cache or a different entry count as dirty immediately.
	// Even when counts match, every chunk is still hashed below.
	dirty := readErr != nil || len(entries) != len(chunks)

	var verifiedBytes int64
	progress("Checking cache", 0, totalBytes)

	// Verify every expected chunk independently against the cache.
	for i, blk := range chunks {
		// Long preparations remain cancellable between chunk checks.
		if err := ctx.Err(); err != nil {
			return nil, err
		}

		blkPath := filepath.Join(cacheDir, fmt.Sprintf("chunk_%d.chunk", blk.Index))

		// Read the existing chunk and compare its SHA-256 with the prepared block.
		// Missing or mismatched content is marked for replacement.
		raw, err := os.ReadFile(blkPath)
		reusable[i] = err == nil && fmt.Sprintf("%x", sha256.Sum256(raw)) == blk.Hash
		dirty = dirty || !reusable[i]

		// Progress is based on the bytes represented by chunks already checked.
		verifiedBytes += int64(len(blk.Data))
		progress("Checking cache", verifiedBytes, totalBytes)
	}

	// If every cached chunk already matches, no staging or directory swap is needed.
	// The returned hook only indexes the existing cache after the caller confirms commit.
	if !dirty {
		return func(committed bool) error {
			if committed {
				app.indexTransferCache(cacheDir, chunks)
			}
			return nil
		}, ctx.Err()
	}

	// Build the replacement cache beside the normal chunk-storage root.
	// Keeping staging on the same filesystem makes later directory renames reliable.
	stageRoot, err := os.MkdirTemp(filepath.Dir(app.chunkStoragePath), ".filesync-prepare-*")
	if err != nil {
		return nil, err
	}

	// Unless ownership of the staging directory is handed to the returned
	// commit/rollback callback, clean it automatically on early failure.
	keepStage := false
	defer func() {
		if !keepStage {
			_ = os.RemoveAll(stageRoot)
		}
	}()

	// "next" contains the replacement cache while "previous" temporarily holds
	// the old cache during the atomic swap.
	nextDir := filepath.Join(stageRoot, "next")
	prevDir := filepath.Join(stageRoot, "previous")

	if err := os.Mkdir(nextDir, 0755); err != nil {
		return nil, err
	}

	var stagedBytes int64
	progress("Staging chunks", 0, totalBytes)

	// Construct a complete new cache, reusing unchanged blocks when possible.
	for i, blk := range chunks {
		if err := ctx.Err(); err != nil {
			return nil, err
		}

		blkName := fmt.Sprintf("chunk_%d.chunk", blk.Index)
		dstPath := filepath.Join(nextDir, blkName)

		// When an existing block is verified, first try to hard-link it into the
		// staging directory. This avoids rewriting identical data.
		//
		// If the block is not reusable or hard-link creation fails, fall back to
		// writing the prepared chunk bytes normally.
		if !reusable[i] || os.Link(filepath.Join(cacheDir, blkName), dstPath) != nil {
			if err := os.WriteFile(dstPath, blk.Data, 0644); err != nil {
				return nil, err
			}
		}

		// Report progress only after the staged block is available.
		stagedBytes += int64(len(blk.Data))
		progress("Staging chunks", stagedBytes, totalBytes)
	}

	// Ensure the cache parent hierarchy exists before the directory swap.
	if err := os.MkdirAll(filepath.Dir(cacheDir), 0755); err != nil {
		return nil, err
	}

	// Check cancellation one last time before changing the live cache.
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	// Remember whether an old cache exists so rollback knows whether it needs
	// to restore previous data or simply remove the new cache.
	hadPrior := readErr == nil

	// Move the current cache out of the way without deleting it.
	if hadPrior {
		if err := os.Rename(cacheDir, prevDir); err != nil {
			return nil, err
		}
	}

	// Publish the complete replacement cache with a directory rename.
	if err := os.Rename(nextDir, cacheDir); err != nil {
		if hadPrior {
			// If publishing fails, immediately try to put the old cache back.
			// Keep the staging directory only when restoration also fails so
			// recovery data is not destroyed.
			restoreErr := os.Rename(prevDir, cacheDir)
			keepStage = restoreErr != nil
			return nil, errors.Join(err, restoreErr)
		}
		return nil, err
	}

	// At this point the replacement cache is live, but the surrounding metadata
	// transaction has not necessarily committed yet. Hand staging ownership to
	// the callback so it can either finalize or roll back the cache.
	keepStage = true

	return func(committed bool) error {
		if committed {
			// Metadata and cache now describe the same version, so refresh the
			// in-memory content index to advertise the new chunk locations.
			app.indexTransferCache(cacheDir, chunks)
		} else {
			// Move the new cache back into staging first so the previous cache
			// can reclaim its canonical path.
			if err := os.Rename(cacheDir, nextDir); err != nil {
				return err
			}

			// Restore the old cache when one existed before preparation.
			if hadPrior {
				if err := os.Rename(prevDir, cacheDir); err != nil {
					return err
				}
			}
		}

		// Once commit or rollback has completed, the staging tree is no longer needed.
		return os.RemoveAll(stageRoot)
	}, nil
}

// indexTransferCache updates the in-memory chunk inventory after a version transaction commits.
//
// The index is refreshed only after commit so other FileSync operations never
// advertise chunk paths that belong to an uncommitted or rolled-back snapshot.
func (app *App) indexTransferCache(cacheDir string, chunks []Chunk) {
	// Chunk indexing is optional, so callers can still prepare caches when the
	// index has not been initialized.
	if app.chunkIndex == nil {
		return
	}

	// Remove every old reference under this cache directory before inserting
	// the newly committed content mappings.
	app.chunkIndex.RemoveDir(cacheDir)

	// Register each committed chunk by its SHA-256 digest and canonical path.
	for _, blk := range chunks {
		app.chunkIndex.Add(blk.Hash, filepath.Join(cacheDir, fmt.Sprintf("chunk_%d.chunk", blk.Index)))
	}
}
