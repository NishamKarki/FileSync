// Author: Nisham Karki

// Workspace snapshots keep their block data in the local chunk cache.
// Matching verified files can stay in place while the chunk lookup index is refreshed.

package main

import (
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
)

// Rabindra Neupane
// writeChunkCache persists modified chunks into the local chunk store and prunes obsolete trailing blocks.
// Chunk storage implementation: Nisham Karki. Error propagation: Rabindra Neupane.
//
// Each synchronized file receives its own directory inside File Chunks. Existing
// blocks are hashed before being overwritten so FileSync can leave identical
// chunk data untouched while registering the path in the local index.
func (fileSyncApplication *App) writeChunkCache(workspaceFilePath string, preparedFileBlocks []Chunk) error {
	// Derive a stable storage key from the file's location. Files inside
	// Synced Files retain their relative path so identically named files in
	// different workspace folders do not share the same chunk directory.
	activeRelativeKey := fileSyncApplication.chunkStoreKey(workspaceFilePath)
	activeChunkDir := filepath.Join(fileSyncApplication.chunkStoragePath, activeRelativeKey)

	// Create the per-file cache directory before writing any chunk data.
	if mkdirAllError := os.MkdirAll(activeChunkDir, 0755); mkdirAllError != nil {
		fmt.Println("Chunk folder creation error:", mkdirAllError)
		return mkdirAllError
	}

	// Process every chunk produced by the latest file snapshot independently.
	for _, currentFileBlock := range preparedFileBlocks {
		// The numeric chunk index determines both the on-disk filename and the
		// position this block will occupy during reconstruction.
		activeBlockName := fmt.Sprintf("chunk_%d.chunk", currentFileBlock.Index)
		activeBlockPath := filepath.Join(activeChunkDir, activeBlockName)

		// If a chunk already exists at this position, hash its current bytes
		// before deciding whether another disk write is necessary.
		if activeExistingBytes, readFileError := os.ReadFile(activeBlockPath); readFileError == nil {
			activeExistingDigest := fmt.Sprintf("%x", sha256.Sum256(activeExistingBytes))

			// Matching SHA-256 means this block is unchanged from the newly
			// generated snapshot. Reuse the existing file rather than rewriting it.
			if activeExistingDigest == currentFileBlock.Hash {
				fmt.Println("CHUNK UNCHANGED: ", activeBlockName)

				// Even an unchanged block is registered with the content-hash
				// index so other FileSync operations can locate this local copy.
				if fileSyncApplication.cachedChunkIndex != nil {
					fileSyncApplication.cachedChunkIndex.Add(currentFileBlock.Hash, activeBlockPath)
				}
				continue
			}

			// A file already exists at this index but its bytes no longer match
			// the new chunk hash, so this position must be replaced.
			fmt.Println("CHANGED/NEW CHUNK:", activeBlockName)
		}

		// Write the latest verified chunk bytes to their canonical cache path.
		// Any write failure is returned immediately because continuing would
		// leave the stored chunk set inconsistent with the new file snapshot.
		if writeFileError := os.WriteFile(activeBlockPath, currentFileBlock.Data, 0644); writeFileError != nil {
			fmt.Println("Chunk saving error:", writeFileError)
			return writeFileError
		}

		// Register the newly written content by SHA-256 so the local cache can
		// later participate in reconstruction and peer chunk retrieval.
		if fileSyncApplication.cachedChunkIndex != nil {
			fileSyncApplication.cachedChunkIndex.Add(currentFileBlock.Hash, activeBlockPath)
		}
	}

	// A file can become shorter after editing. Remove chunk files whose indexes
	// are now beyond the number of blocks in the latest snapshot.
	return fileSyncApplication.pruneExcessChunks(activeChunkDir, len(preparedFileBlocks))
}

// chunkStoreKey determines the directory key used to store one file's chunks.
//
// Files inside Synced Files use their workspace-relative path so nested files
// remain isolated from other files with the same basename. Paths outside the
// known workspace fall back to the basename.
func (fileSyncApplication *App) chunkStoreKey(workspaceFilePath string) string {
	// Start with the basename as a safe fallback when no workspace-relative
	// location can be calculated.
	currentLookupKey := filepath.Base(workspaceFilePath)

	// Without an initialized Synced Files root, FileSync cannot derive a
	// meaningful workspace-relative key.
	if fileSyncApplication.syncFolderPath == "" {
		return currentLookupKey
	}

	// Preserve the relative workspace hierarchy whenever workspaceFilePath belongs to
	// Synced Files. This avoids collisions such as folderA/report.txt and
	// folderB/report.txt sharing one chunk cache directory.
	if relativeFilePath, operationRelError := filepath.Rel(fileSyncApplication.syncFolderPath, workspaceFilePath); operationRelError == nil && relativeFilePath != "." && !filepath.IsAbs(relativeFilePath) {
		return relativeFilePath
	}

	return currentLookupKey
}

// pruneExcessChunks removes cached trailing blocks that no longer belong to the current file version.
//
// This is needed when a file shrinks. For example, if an older version required
// six chunks but the new version requires only four, chunk_4 and chunk_5 must
// be removed so later reconstruction does not append obsolete bytes.
func (fileSyncApplication *App) pruneExcessChunks(activeChunkDir string, savedChunkCount int) error {
	// Read the current cache directory to determine how many stored chunk
	// positions may remain from an older, longer version of the file.
	readDirEntries, readDirError := os.ReadDir(activeChunkDir)
	if readDirError != nil {
		fmt.Println("Chunk folder reading error:", readDirError)
		return readDirError
	}

	// Starting at savedChunkCount, remove chunk filenames that represent positions
	// beyond the end of the newly generated chunk list.
	//
	// The current implementation uses the number of directory entries as the
	// upper bound for the trailing indexes it attempts to remove.
	for currentChunkIndex := savedChunkCount; currentChunkIndex < len(readDirEntries); currentChunkIndex++ {
		activeStaleName := fmt.Sprintf("chunk_%d.chunk", currentChunkIndex)
		activeStalePath := filepath.Join(activeChunkDir, activeStaleName)

		// Delete the obsolete bytes from disk first. A failure stops cleanup so
		// FileSync does not report an incomplete cache update as successful.
		if fileRemovalError := os.Remove(activeStalePath); fileRemovalError != nil {
			fmt.Println("Old chunk removal error:", fileRemovalError)
			return fileRemovalError
		}

		// Remove the deleted path from the in-memory content index as well so
		// future lookups cannot advertise a chunk file that no longer exists.
		if fileSyncApplication.cachedChunkIndex != nil {
			fileSyncApplication.cachedChunkIndex.RemovePath(activeStalePath)
		}

		fmt.Println("Removed old chunk:", activeStaleName)
	}

	return nil
}
