// Author: Nisham Karki
//
// Local chunk persistence and cache-maintenance helpers for FileSync.
//
// After a file has been divided into fixed-size chunks, these functions store
// those blocks under File Chunks, avoid rewriting unchanged content, update the
// in-memory chunk index, and remove trailing chunks that no longer belong to a
// shorter version of the file.

package main

import (
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
)

// Rabindra Neupane
// saveChunks persists modified chunks into the local chunk store and prunes obsolete trailing blocks.
// Chunk storage implementation: Nisham Karki. Error propagation: Rabindra Neupane.
//
// Each synchronized file receives its own directory inside File Chunks. Existing
// blocks are hashed before being overwritten so FileSync can leave identical
// chunk data untouched while still registering it in the local chunk index.
func (app *App) saveChunks(filePath string, chunks []Chunk) error {
	// Derive a stable storage key from the file's location. Files inside
	// Synced Files retain their relative path so identically named files in
	// different workspace folders do not share the same chunk directory.
	relativeKey := app.chunkStoreKey(filePath)
	chunkDir := filepath.Join(app.chunkStoragePath, relativeKey)

	// Create the per-file cache directory before writing any chunk data.
	if err := os.MkdirAll(chunkDir, 0755); err != nil {
		fmt.Println("Chunk folder creation error:", err)
		return err
	}

	// Process every chunk produced by the latest file snapshot independently.
	for _, blk := range chunks {
		// The numeric chunk index determines both the on-disk filename and the
		// position this block will occupy during reconstruction.
		blockName := fmt.Sprintf("chunk_%d.chunk", blk.Index)
		blockPath := filepath.Join(chunkDir, blockName)

		// If a chunk already exists at this position, hash its current bytes
		// before deciding whether another disk write is necessary.
		if existingBytes, readErr := os.ReadFile(blockPath); readErr == nil {
			existingDigest := fmt.Sprintf("%x", sha256.Sum256(existingBytes))

			// Matching SHA-256 means this block is unchanged from the newly
			// generated snapshot. Reuse the existing file rather than rewriting it.
			if existingDigest == blk.Hash {
				fmt.Println("CHUNK UNCHANGED: ", blockName)

				// Even an unchanged block is registered with the content-hash
				// index so other FileSync operations can locate this local copy.
				if app.chunkIndex != nil {
					app.chunkIndex.Add(blk.Hash, blockPath)
				}
				continue
			}

			// A file already exists at this index but its bytes no longer match
			// the new chunk hash, so this position must be replaced.
			fmt.Println("CHANGED/NEW CHUNK:", blockName)
		}

		// Write the latest verified chunk bytes to their canonical cache path.
		// Any write failure is returned immediately because continuing would
		// leave the stored chunk set inconsistent with the new file snapshot.
		if err := os.WriteFile(blockPath, blk.Data, 0644); err != nil {
			fmt.Println("Chunk saving error:", err)
			return err
		}

		// Register the newly written content by SHA-256 so the local cache can
		// later participate in reconstruction and peer chunk retrieval.
		if app.chunkIndex != nil {
			app.chunkIndex.Add(blk.Hash, blockPath)
		}
	}

	// A file can become shorter after editing. Remove chunk files whose indexes
	// are now beyond the number of blocks in the latest snapshot.
	return app.pruneExcessChunks(chunkDir, len(chunks))
}

// chunkStoreKey determines the directory key used to store one file's chunks.
//
// Files inside Synced Files use their workspace-relative path so nested files
// remain isolated from other files with the same basename. Paths outside the
// known workspace fall back to the basename.
func (app *App) chunkStoreKey(filePath string) string {
	// Start with the basename as a safe fallback when no workspace-relative
	// location can be calculated.
	key := filepath.Base(filePath)

	// Without an initialized Synced Files root, FileSync cannot derive a
	// meaningful workspace-relative key.
	if app.syncFolderPath == "" {
		return key
	}

	// Preserve the relative workspace hierarchy whenever filePath belongs to
	// Synced Files. This avoids collisions such as folderA/report.txt and
	// folderB/report.txt sharing one chunk cache directory.
	if rel, err := filepath.Rel(app.syncFolderPath, filePath); err == nil && rel != "." && !filepath.IsAbs(rel) {
		return rel
	}

	return key
}

// pruneExcessChunks removes cached trailing blocks that no longer belong to the current file version.
//
// This is needed when a file shrinks. For example, if an older version required
// six chunks but the new version requires only four, chunk_4 and chunk_5 must
// be removed so later reconstruction does not append obsolete bytes.
func (app *App) pruneExcessChunks(chunkDir string, activeCount int) error {
	// Read the current cache directory to determine how many stored chunk
	// positions may remain from an older, longer version of the file.
	entries, err := os.ReadDir(chunkDir)
	if err != nil {
		fmt.Println("Chunk folder reading error:", err)
		return err
	}

	// Starting at activeCount, remove chunk filenames that represent positions
	// beyond the end of the newly generated chunk list.
	//
	// The current implementation uses the number of directory entries as the
	// upper bound for the trailing indexes it attempts to remove.
	for idx := activeCount; idx < len(entries); idx++ {
		staleName := fmt.Sprintf("chunk_%d.chunk", idx)
		stalePath := filepath.Join(chunkDir, staleName)

		// Delete the obsolete bytes from disk first. A failure stops cleanup so
		// FileSync does not report an incomplete cache update as successful.
		if err := os.Remove(stalePath); err != nil {
			fmt.Println("Old chunk removal error:", err)
			return err
		}

		// Remove the deleted path from the in-memory content index as well so
		// future lookups cannot advertise a chunk file that no longer exists.
		if app.chunkIndex != nil {
			app.chunkIndex.RemovePath(stalePath)
		}

		fmt.Println("Removed old chunk:", staleName)
	}

	return nil
}
