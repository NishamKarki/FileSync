// Author: Nisham Karki
//
// Chunk persistence writes ordered blocks into a local cache. Staging and publication keep a
// replacement cache separate from the previously saved data while the write is in progress.

package main

import (
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
)

// Rabindra Neupane
// saveFileChunkCache saves modified chunks into the local chunk store and prunes obsolete trailing blocks.
// Chunk storage implementation: Nisham Karki. Error propagation: Rabindra Neupane.
//
// Each synchronized file receives its own directory inside File Chunks. Existing
// blocks are hashed before being overwritten so FileSync can leave identical
// chunk data untouched while still registering it in the local chunk index.
func (fileSyncApp *App) saveFileChunkCache(targetFilePath string, orderedFileChunks []Chunk) error {
	// Determine a stable storage key from the file's location. Files inside Synced Files retain
	// their relative path so identically named files in different workspace folders do not share
	// the same chunk directory.
	relativeChunkKey := fileSyncApp.chunkStoreKey(targetFilePath)
	chunkStorageDirectory := filepath.Join(fileSyncApp.chunkStoragePath, relativeChunkKey)

	// Set up the per-file cache directory before writing any chunk data.
	if directoryCreationError := os.MkdirAll(chunkStorageDirectory, 0755); directoryCreationError != nil {
		fmt.Println("Chunk folder creation error:", directoryCreationError)
		return directoryCreationError
	}

	// Process each chunk produced by the latest file snapshot independently.
	for _, currentFileChunk := range orderedFileChunks {
		// The numeric chunk index determines both the on-disk filename and the
		// position this block will occupy during reconstruction.
		chunkBlockName := fmt.Sprintf("chunk_%d.chunk", currentFileChunk.FileChunkIndex)
		chunkBlockPath := filepath.Join(chunkStorageDirectory, chunkBlockName)

		// If a chunk is already present at this position, hash its current bytes before deciding
		// whether another disk write is necessary.
		if existingChunkBytes, inputReadError := os.ReadFile(chunkBlockPath); inputReadError == nil {
			existingFileDigest := fmt.Sprintf("%x", sha256.Sum256(existingChunkBytes))

			// Matching SHA-256 means this block is unchanged from the newly
			// generated snapshot. Reuse the existing file rather than rewriting it.
			if existingFileDigest == currentFileChunk.FileChunkDigest {
				fmt.Println("CHUNK UNCHANGED: ", chunkBlockName)

				// Even an unchanged block is registered with the content-hash
				// index so other FileSync operations can locate this local copy.
				if fileSyncApp.cachedChunkFileIndex != nil {
					fileSyncApp.cachedChunkFileIndex.AddChunkFileLocation(currentFileChunk.FileChunkDigest, chunkBlockPath)
				}
				continue
			}

			// A file is already present at this index but its bytes no longer match the new chunk
			// hash, so this position must be replaced.
			fmt.Println("CHANGED/NEW CHUNK:", chunkBlockName)
		}

		// Write the latest verified chunk bytes to their canonical cache path.
		// Any write failure is returned immediately because continuing would
		// leave the stored chunk set inconsistent with the new file snapshot.
		if fileWriteError := os.WriteFile(chunkBlockPath, currentFileChunk.FileChunkBytes, 0644); fileWriteError != nil {
			fmt.Println("Chunk saving error:", fileWriteError)
			return fileWriteError
		}

		// Install the newly written content by SHA-256 so the local cache can later participate in
		// reconstruction and peer chunk retrieval.
		if fileSyncApp.cachedChunkFileIndex != nil {
			fileSyncApp.cachedChunkFileIndex.AddChunkFileLocation(currentFileChunk.FileChunkDigest, chunkBlockPath)
		}
	}

	// A file can become shorter after editing. Remove chunk files whose indexes
	// are now beyond the number of blocks in the latest snapshot.
	return fileSyncApp.pruneExcessChunks(chunkStorageDirectory, len(orderedFileChunks))
}

// chunkStoreKey determines the directory key used to store one file's chunks.
//
// Files inside Synced Files use their workspace-relative path so nested files
// remain isolated from other files with the same basename. Paths outside the
// known workspace fall back to the basename.
func (fileSyncApp *App) chunkStoreKey(targetFilePath string) string {
	// Begin with the basename as a safe fallback when no workspace-relative location can be
	// calculated.
	currentLookupKey := filepath.Base(targetFilePath)

	// Without an initialized Synced Files root, FileSync cannot derive a
	// meaningful workspace-relative key.
	if fileSyncApp.syncFolderPath == "" {
		return currentLookupKey
	}

	// Preserve the relative workspace hierarchy whenever filePath belongs to
	// Synced Files. This avoids collisions such as folderA/report.txt and
	// folderB/report.txt sharing one chunk cache directory.
	if relativeEntryPath, relativePathError := filepath.Rel(fileSyncApp.syncFolderPath, targetFilePath); relativePathError == nil && relativeEntryPath != "." && !filepath.IsAbs(relativeEntryPath) {
		return relativeEntryPath
	}

	return currentLookupKey
}

// pruneExcessChunks removes cached trailing blocks that no longer belong to the current file version.
//
// This is needed when a file shrinks. For example, if an older version required
// six chunks but the new version requires only four, chunk_4 and chunk_5 must
// be removed so later reconstruction does not append obsolete bytes.
func (fileSyncApp *App) pruneExcessChunks(chunkStorageDirectory string, activeSessionCount int) error {
	// Read the current cache directory to determine how many stored chunk
	// positions may remain from an older, longer version of the file.
	currentDirectoryEntries, directoryReadError := os.ReadDir(chunkStorageDirectory)
	if directoryReadError != nil {
		fmt.Println("Chunk folder reading error:", directoryReadError)
		return directoryReadError
	}

	// Starting at activeCount, remove chunk filenames that represent positions
	// beyond the end of the newly generated chunk list.
	//
	// The current implementation uses the number of directory entries as the
	// upper bound for the trailing indexes it attempts to remove.
	for currentChunkIndex := activeSessionCount; currentChunkIndex < len(currentDirectoryEntries); currentChunkIndex++ {
		staleChunkName := fmt.Sprintf("chunk_%d.chunk", currentChunkIndex)
		staleChunkPath := filepath.Join(chunkStorageDirectory, staleChunkName)

		// Delete the obsolete bytes from disk first. A failure stops cleanup so
		// FileSync does not report an incomplete cache update as successful.
		if fileRemovalError := os.Remove(staleChunkPath); fileRemovalError != nil {
			fmt.Println("Old chunk removal error:", fileRemovalError)
			return fileRemovalError
		}

		// Remove the deleted path from the in-memory content index as well so future lookups
		// cannot advertise a chunk file that has disappeared.
		if fileSyncApp.cachedChunkFileIndex != nil {
			fileSyncApp.cachedChunkFileIndex.RemoveIndexedChunkPath(staleChunkPath)
		}

		fmt.Println("Removed old chunk:", staleChunkName)
	}

	return nil
}
