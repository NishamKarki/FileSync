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

// lockTransferPreparation waits for workspace processing without blocking cancellation.
func (app *App) lockTransferPreparation(ctx context.Context) error {
	// Wait briefly between lock attempts while the watcher or a receiver owns the workspace.
	ticker := time.NewTicker(25 * time.Millisecond)
	defer ticker.Stop()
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
		case <-ticker.C:
		}
	}
}

// stageTransferCache builds a replacement off to the side and swaps it in as one tree.
// The returned callback keeps the new cache only after the version transaction commits.
func (app *App) stageTransferCache(ctx context.Context, fileName string, chunks []Chunk, progress func(string, int64, int64), totalBytes int64) (func(bool) error, error) {
	// Read the old directory so unchanged transfers can reuse it without any writes.
	cachePath := filepath.Join(app.chunkStoragePath, filepath.FromSlash(fileName))
	entries, readError := os.ReadDir(cachePath)
	if readError != nil && !os.IsNotExist(readError) {
		return nil, readError
	}
	// Require a flat cache so cleanup can safely replace it as one unit.
	for _, entry := range entries {
		if entry.IsDir() {
			return nil, fmt.Errorf("chunk cache contains a nested directory: %s", entry.Name())
		}
	}
	unchanged := make([]bool, len(chunks))
	needsReplacement := readError != nil || len(entries) != len(chunks)
	var checkedBytes int64
	progress("Checking cache", 0, totalBytes)
	for index, chunk := range chunks {
		// Check cancellation before reading or hashing the next cached block.
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		chunkPath := filepath.Join(cachePath, fmt.Sprintf("chunk_%d.chunk", chunk.Index))
		stored, err := os.ReadFile(chunkPath)
		unchanged[index] = err == nil && fmt.Sprintf("%x", sha256.Sum256(stored)) == chunk.Hash
		needsReplacement = needsReplacement || !unchanged[index]
		checkedBytes += int64(len(chunk.Data))
		progress("Checking cache", checkedBytes, totalBytes)
	}
	if !needsReplacement {
		return func(committed bool) error {
			// Refresh inventory only after the version is safely recorded.
			if committed {
				app.indexTransferCache(cachePath, chunks)
			}
			return nil
		}, ctx.Err()
	}

	// Stage on the same volume outside the cache root so peers never advertise partial data.
	stagingRoot, err := os.MkdirTemp(filepath.Dir(app.chunkStoragePath), ".filesync-prepare-*")
	if err != nil {
		return nil, err
	}
	keepStaging := false
	defer func() {
		if !keepStaging {
			_ = os.RemoveAll(stagingRoot)
		}
	}()
	nextPath := filepath.Join(stagingRoot, "next")
	backupPath := filepath.Join(stagingRoot, "previous")
	if err := os.Mkdir(nextPath, 0755); err != nil {
		return nil, err
	}
	var stagedBytes int64
	progress("Staging chunks", 0, totalBytes)
	for index, chunk := range chunks {
		// Check cancellation before linking or writing the next block.
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		name := fmt.Sprintf("chunk_%d.chunk", chunk.Index)
		destination := filepath.Join(nextPath, name)
		if !unchanged[index] || os.Link(filepath.Join(cachePath, name), destination) != nil {
			if err := os.WriteFile(destination, chunk.Data, 0644); err != nil {
				return nil, err
			}
		}
		stagedBytes += int64(len(chunk.Data))
		progress("Staging chunks", stagedBytes, totalBytes)
	}
	if err := os.MkdirAll(filepath.Dir(cachePath), 0755); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	// Save the previous cache so cancellation during version recording can restore it.
	hadCache := readError == nil
	if hadCache {
		if err := os.Rename(cachePath, backupPath); err != nil {
			return nil, err
		}
	}
	if err := os.Rename(nextPath, cachePath); err != nil {
		if hadCache {
			rollbackError := os.Rename(backupPath, cachePath)
			keepStaging = rollbackError != nil
			return nil, errors.Join(err, rollbackError)
		}
		return nil, err
	}
	keepStaging = true
	return func(committed bool) error {
		// Restore the old tree on cancellation or keep the new tree and update the index.
		if committed {
			app.indexTransferCache(cachePath, chunks)
		} else {
			if err := os.Rename(cachePath, nextPath); err != nil {
				return err
			}
			if hadCache {
				if err := os.Rename(backupPath, cachePath); err != nil {
					return err
				}
			}
		}
		return os.RemoveAll(stagingRoot)
	}, nil
}

// indexTransferCache publishes only the chunks from a committed cache snapshot.
func (app *App) indexTransferCache(cachePath string, chunks []Chunk) {
	// Skip indexing when the app has no active inventory service.
	if app.chunkIndex == nil {
		return
	}
	app.chunkIndex.RemoveDir(cachePath)
	// Register the hashes again after the staged cache has been published.
	for _, chunk := range chunks {
		app.chunkIndex.Add(chunk.Hash, filepath.Join(cachePath, fmt.Sprintf("chunk_%d.chunk", chunk.Index)))
	}
}
