// Author: Santosh Tripathee

package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
)

// prepareExistingFilesForArchive runs once at startup. Files that were put in
// Synced Files while the app was closed never get a watcher event, so they have
// no chunks and no copy in Reconstructed Files. If one of them is deleted from
// File Explorer later, the archive has nothing to rebuild it from. This walks the
// folder and prepares a stored copy for every file that doesn't have one yet.
// It does not send anything to other devices.
func (app *App) prepareExistingFilesForArchive(serviceContext context.Context) {
	preparedFileCount := 0
	walkError := filepath.WalkDir(app.syncFolderPath, func(filePath string, directoryEntry os.DirEntry, entryError error) error {
		// stop early if the app is shutting down
		if serviceContext.Err() != nil {
			return serviceContext.Err()
		}
		if entryError != nil || directoryEntry.IsDir() || !directoryEntry.Type().IsRegular() {
			return nil
		}
		if isTransientEditorFile(directoryEntry.Name()) {
			return nil
		}

		relativePath, relativePathError := filepath.Rel(app.syncFolderPath, filePath)
		if relativePathError != nil {
			return nil
		}
		syncedRelativePath, validationError := validateSyncedRelativePath(filepath.ToSlash(relativePath))
		if validationError != nil {
			return nil
		}

		// the archive rebuilds from Reconstructed Files, so if that copy is
		// already there this file is fine and we skip it
		storedCopyPath := filepath.Join(app.reconstructedFilesPath, filepath.FromSlash(syncedRelativePath))
		if _, storedCopyError := os.Stat(storedCopyPath); storedCopyError == nil {
			return nil
		}

		if app.prepareOneExistingFile(filePath, syncedRelativePath) {
			preparedFileCount++
		}
		return nil
	})
	if walkError != nil && serviceContext.Err() == nil {
		fmt.Println("Startup archive scan error:", walkError)
	}
	if preparedFileCount > 0 {
		fmt.Println("Startup archive scan: prepared", preparedFileCount, "existing file(s)")
		app.emitSystemLog("info", "Archive", fmt.Sprintf("Prepared %d existing file(s) so they can be archived", preparedFileCount))
	}
}

// prepareOneExistingFile chunks one file and saves its copy in Reconstructed Files.
// It takes the same lock as normal file processing so it never runs at the same
// time as a save, a sync or an archive.
func (app *App) prepareOneExistingFile(filePath string, syncedRelativePath string) bool {
	app.fileProcessingMutex.Lock()
	defer app.fileProcessingMutex.Unlock()

	// the file may have been deleted or replaced by a sync while we waited
	if _, fileStatError := os.Stat(filePath); fileStatError != nil {
		return false
	}
	if app.matchesRemoteFile(filePath) {
		return false
	}

	if _, _, prepareError := app.prepareFileForSync(syncedRelativePath); prepareError != nil {
		fmt.Println("Startup archive scan: couldn't prepare", syncedRelativePath, "-", prepareError)
		return false
	}
	if reconstructError := app.ReconstructFile(syncedRelativePath); reconstructError != nil {
		fmt.Println("Startup archive scan: couldn't save a copy of", syncedRelativePath, "-", reconstructError)
		return false
	}
	return true
}
