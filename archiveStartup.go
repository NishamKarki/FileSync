// Author: Santosh Tripathee

// Existing workspace files need a recoverable version before the watcher can archive a deletion.
// Startup prepares those snapshots in the background and stops when the service context ends.

package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
)

// prepareArchiveBaseline runs once at startup. Files that were put in
// Synced Files while the app was closed never get a watcher event, so they have
// no chunks and no copy in Reconstructed Files. If one of them is deleted from
// File Explorer later, the archive has nothing to rebuild it from. This walks the
// folder and prepares a stored copy for every file that doesn't have one yet.
// It does not send anything to other devices.
func (fileSyncApplication *App) prepareArchiveBaseline(archiveServiceContext context.Context) {
	preparedFileCount := 0
	walkDirError := filepath.WalkDir(fileSyncApplication.syncFolderPath, func(workspaceFilePath string, archiveDirectoryEntry os.DirEntry, archiveEntryError error) error {
		// stop early if the app is shutting down
		if archiveServiceContext.Err() != nil {
			return archiveServiceContext.Err()
		}
		if archiveEntryError != nil || archiveDirectoryEntry.IsDir() || !archiveDirectoryEntry.Type().IsRegular() {
			return nil
		}
		if isEditorTemporary(archiveDirectoryEntry.Name()) {
			return nil
		}

		archiveRelativePath, relativePathError := filepath.Rel(fileSyncApplication.syncFolderPath, workspaceFilePath)
		if relativePathError != nil {
			return nil
		}
		syncedRelativePath, validateWorkspaceError := validateWorkspacePath(filepath.ToSlash(archiveRelativePath))
		if validateWorkspaceError != nil {
			return nil
		}

		// the archive rebuilds from Reconstructed Files, so if that copy is
		// already there this file is fine and we skip it
		storedCopyPath := filepath.Join(fileSyncApplication.rebuiltOutputPath, filepath.FromSlash(syncedRelativePath))
		if _, storedCopyError := os.Stat(storedCopyPath); storedCopyError == nil {
			return nil
		}

		if fileSyncApplication.prepareArchiveFile(workspaceFilePath, syncedRelativePath) {
			preparedFileCount++
		}
		return nil
	})
	if walkDirError != nil && archiveServiceContext.Err() == nil {
		fmt.Println("Startup archive scan error:", walkDirError)
	}
	if preparedFileCount > 0 {
		fmt.Println("Startup archive scan: prepared", preparedFileCount, "existing file(s)")
		fileSyncApplication.emitSystemLog("info", "Archive", fmt.Sprintf("Prepared %d existing file(s) so they can be archived", preparedFileCount))
	}
}

// prepareArchiveFile chunks one file and saves its copy in Reconstructed Files.
// It takes the same lock as normal file processing so it never runs at the same
// time as a save, a sync or an archive.
func (fileSyncApplication *App) prepareArchiveFile(workspaceFilePath string, syncedRelativePath string) bool {
	fileSyncApplication.fileProcessingMutex.Lock()
	defer fileSyncApplication.fileProcessingMutex.Unlock()

	// the file may have been deleted or replaced by a sync while we waited
	if _, fileStatError := os.Stat(workspaceFilePath); fileStatError != nil {
		return false
	}
	if fileSyncApplication.matchesRemoteFile(workspaceFilePath) {
		return false
	}

	if _, _, prepareSyncError := fileSyncApplication.buildFileSnapshot(syncedRelativePath); prepareSyncError != nil {
		fmt.Println("Startup archive scan: couldn't prepare", syncedRelativePath, "-", prepareSyncError)
		return false
	}
	if reconstructFileError := fileSyncApplication.ReconstructFile(syncedRelativePath); reconstructFileError != nil {
		fmt.Println("Startup archive scan: couldn't save a copy of", syncedRelativePath, "-", reconstructFileError)
		return false
	}
	return true
}
