// Author: Rabindra Neupane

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
func (app *App) lockTransferPreparation(ctx context.Context) error {
	poll := time.NewTicker(25 * time.Millisecond)
	defer poll.Stop()

	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		if app.fileProcessingMutex.TryLock() {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-poll.C:
		}
	}
}

// stageTransferCache prepares a replacement chunk directory in staging and returns a commit/rollback hook.
func (app *App) stageTransferCache(ctx context.Context, fileName string, chunks []Chunk, progress func(string, int64, int64), totalBytes int64) (func(bool) error, error) {
	cacheDir := filepath.Join(app.chunkStoragePath, filepath.FromSlash(fileName))
	entries, readErr := os.ReadDir(cacheDir)
	if readErr != nil && !os.IsNotExist(readErr) {
		return nil, readErr
	}
	for _, entry := range entries {
		if entry.IsDir() {
			return nil, fmt.Errorf("chunk cache contains a nested directory: %s", entry.Name())
		}
	}

	reusable := make([]bool, len(chunks))
	dirty := readErr != nil || len(entries) != len(chunks)
	var verifiedBytes int64
	progress("Checking cache", 0, totalBytes)
	for i, blk := range chunks {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		blkPath := filepath.Join(cacheDir, fmt.Sprintf("chunk_%d.chunk", blk.Index))
		raw, err := os.ReadFile(blkPath)
		reusable[i] = err == nil && fmt.Sprintf("%x", sha256.Sum256(raw)) == blk.Hash
		dirty = dirty || !reusable[i]
		verifiedBytes += int64(len(blk.Data))
		progress("Checking cache", verifiedBytes, totalBytes)
	}
	if !dirty {
		return func(committed bool) error {
			if committed {
				app.indexTransferCache(cacheDir, chunks)
			}
			return nil
		}, ctx.Err()
	}

	stageRoot, err := os.MkdirTemp(filepath.Dir(app.chunkStoragePath), ".filesync-prepare-*")
	if err != nil {
		return nil, err
	}
	keepStage := false
	defer func() {
		if !keepStage {
			_ = os.RemoveAll(stageRoot)
		}
	}()

	nextDir := filepath.Join(stageRoot, "next")
	prevDir := filepath.Join(stageRoot, "previous")
	if err := os.Mkdir(nextDir, 0755); err != nil {
		return nil, err
	}

	var stagedBytes int64
	progress("Staging chunks", 0, totalBytes)
	for i, blk := range chunks {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		blkName := fmt.Sprintf("chunk_%d.chunk", blk.Index)
		dstPath := filepath.Join(nextDir, blkName)
		if !reusable[i] || os.Link(filepath.Join(cacheDir, blkName), dstPath) != nil {
			if err := os.WriteFile(dstPath, blk.Data, 0644); err != nil {
				return nil, err
			}
		}
		stagedBytes += int64(len(blk.Data))
		progress("Staging chunks", stagedBytes, totalBytes)
	}

	if err := os.MkdirAll(filepath.Dir(cacheDir), 0755); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	hadPrior := readErr == nil
	if hadPrior {
		if err := os.Rename(cacheDir, prevDir); err != nil {
			return nil, err
		}
	}
	if err := os.Rename(nextDir, cacheDir); err != nil {
		if hadPrior {
			restoreErr := os.Rename(prevDir, cacheDir)
			keepStage = restoreErr != nil
			return nil, errors.Join(err, restoreErr)
		}
		return nil, err
	}

	keepStage = true
	return func(committed bool) error {
		if committed {
			app.indexTransferCache(cacheDir, chunks)
		} else {
			if err := os.Rename(cacheDir, nextDir); err != nil {
				return err
			}
			if hadPrior {
				if err := os.Rename(prevDir, cacheDir); err != nil {
					return err
				}
			}
		}
		return os.RemoveAll(stageRoot)
	}, nil
}

// indexTransferCache updates the in-memory chunk inventory after a version transaction commits.
func (app *App) indexTransferCache(cacheDir string, chunks []Chunk) {
	if app.chunkIndex == nil {
		return
	}
	app.chunkIndex.RemoveDir(cacheDir)
	for _, blk := range chunks {
		app.chunkIndex.Add(blk.Hash, filepath.Join(cacheDir, fmt.Sprintf("chunk_%d.chunk", blk.Index)))
	}
}
