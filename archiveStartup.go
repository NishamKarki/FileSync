// Author: Santosh Tripathee
//
// Startup walks Synced Files to prepare local recovery data for files added while the watcher was
// offline. The preparation shares the normal per-file processing lock.

package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
)

// prepareExistingFilesForArchive fills recovery gaps after startup. It walks the workspace for
// regular files that lack an entry in Reconstructed Files, then prepares local recovery data that
// the archive can use if a file is removed later.
func (fileSyncApp *App) prepareExistingFilesForArchive(backgroundServiceContext context.Context) {
	preparedFileCount := 0
	workspaceWalkError := filepath.WalkDir(fileSyncApp.syncFolderPath, func(targetFilePath string, walkedDirectoryEntry os.DirEntry, directoryEntryError error) error {
		// stop early if the app is shutting down
		if backgroundServiceContext.Err() != nil {
			return backgroundServiceContext.Err()
		}
		if directoryEntryError != nil || walkedDirectoryEntry.IsDir() || !walkedDirectoryEntry.Type().IsRegular() {
			return nil
		}
		if isTransientEditorFile(walkedDirectoryEntry.Name()) {
			return nil
		}

		// Express this file relative to Synced Files so its cache uses the same key as the
		// watcher.
		relativeWorkspacePath, relativePathError := filepath.Rel(fileSyncApp.syncFolderPath, targetFilePath)
		if relativePathError != nil {
			return nil
		}
		syncedRelativePath, inputValidationError := validateSyncedRelativePath(filepath.ToSlash(relativeWorkspacePath))
		if inputValidationError != nil {
			return nil
		}

		// the archive rebuilds from Reconstructed Files, so if that copy is
		// already there this file is fine and we skip it
		storedCopyPath := filepath.Join(fileSyncApp.reconstructedFilesPath, filepath.FromSlash(syncedRelativePath))
		if _, storedCopyError := os.Stat(storedCopyPath); storedCopyError == nil {
			return nil
		}

		if fileSyncApp.prepareOneExistingFile(targetFilePath, syncedRelativePath) {
			preparedFileCount++
		}
		return nil
	})
	if workspaceWalkError != nil && backgroundServiceContext.Err() == nil {
		fmt.Println("Startup archive scan error:", workspaceWalkError)
	}
	if preparedFileCount > 0 {
		fmt.Println("Startup archive scan: prepared", preparedFileCount, "existing file(s)")
		fileSyncApp.emitSystemLog("info", "Archive", fmt.Sprintf("Prepared %d existing file(s) so they can be archived", preparedFileCount))
	}
}

// prepareOneExistingFile checks the workspace file again under the processing mutex, then builds
// the chunks and reconstructed copy used for deletion recovery.
func (fileSyncApp *App) prepareOneExistingFile(targetFilePath string, syncedRelativePath string) bool {
	// Use the same lock as watcher processing so startup preparation cannot race with a save or a
	// sync.
	fileSyncApp.fileProcessingMutex.Lock()
	defer fileSyncApp.fileProcessingMutex.Unlock()

	// the file may have been deleted or replaced by a sync while we waited
	if _, fileStatError := os.Stat(targetFilePath); fileStatError != nil {
		return false
	}
	if fileSyncApp.matchesRemoteFile(targetFilePath) {
		return false
	}

	// Run the local preparation path to create recovery data for this workspace entry.
	if _, _, startupPreparationError := fileSyncApp.prepareFileForSync(syncedRelativePath); startupPreparationError != nil {
		fmt.Println("Startup archive scan: couldn't prepare", syncedRelativePath, "-", startupPreparationError)
		return false
	}
	if fileReconstructionError := fileSyncApp.ReconstructStoredFileContents(syncedRelativePath); fileReconstructionError != nil {
		fmt.Println("Startup archive scan: couldn't save a copy of", syncedRelativePath, "-", fileReconstructionError)
		return false
	}
	return true
}
