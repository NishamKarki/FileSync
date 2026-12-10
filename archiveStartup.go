// Author: Santosh Tripathee
//
// Startup archive baseline scanner that ensures pre-existing workspace files
// without reconstructed copies are snapshotted so later deletions can archive.

package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
)

// prepareArchiveBaseline walks Synced Files once during startup, snapshotting
// any regular non-temporary file lacking a backup copy in Reconstructed Files
// without transmitting data to peers.
func (syncAppHost *App) prepareArchiveBaseline(startupCancelCtx context.Context) {
	stagedBaselineTotal := 0
	dirWalkErr := filepath.WalkDir(syncAppHost.syncFolderPath, func(diskEntryPath string, walkDirItem os.DirEntry, itemVisitErr error) error {
		// Abort scanning promptly when the application shutdown context cancels.
		if startupCancelCtx.Err() != nil {
			return startupCancelCtx.Err()
		}
		if itemVisitErr != nil || walkDirItem.IsDir() || !walkDirItem.Type().IsRegular() {
			return nil
		}
		if isEditorTemporary(walkDirItem.Name()) {
			return nil
		}

		// Convert the absolute path into a validated workspace-relative ID.
		relEntryPath, relCalcErr := filepath.Rel(syncAppHost.syncFolderPath, diskEntryPath)
		if relCalcErr != nil {
			return nil
		}
		safeRelPath, pathValidErr := validateWorkspacePath(filepath.ToSlash(relEntryPath))
		if pathValidErr != nil {
			return nil
		}

		// Skip files that already have a copy staged in Reconstructed Files.
		rebuiltCopyPath := filepath.Join(syncAppHost.rebuiltOutputPath, filepath.FromSlash(safeRelPath))
		if _, rebuiltStatErr := os.Stat(rebuiltCopyPath); rebuiltStatErr == nil {
			return nil
		}
		if syncAppHost.prepareArchiveFile(diskEntryPath, safeRelPath) {
			stagedBaselineTotal++
		}
		return nil
	})

	// Report unexpected walk failures and emit a startup summary if any ran.
	if dirWalkErr != nil && startupCancelCtx.Err() == nil {
		fmt.Println("Startup archive scan error:", dirWalkErr)
	}
	if stagedBaselineTotal > 0 {
		fmt.Println("Startup archive scan: prepared", stagedBaselineTotal, "existing file(s)")
		syncAppHost.emitSystemLog("info", "Archive", fmt.Sprintf("Prepared %d existing file(s) so they can be archived", stagedBaselineTotal))
	}
}

// prepareArchiveFile chunks and reconstructs a single pre-existing workspace
// file under fileProcessingMutex so it never races with watcher or sync work.
func (syncAppHost *App) prepareArchiveFile(diskEntryPath string, safeRelPath string) bool {
	syncAppHost.fileProcessingMutex.Lock()
	defer syncAppHost.fileProcessingMutex.Unlock()

	// Skip files removed or replaced by an incoming transfer before lock acquisition.
	if _, diskStatErr := os.Stat(diskEntryPath); diskStatErr != nil {
		return false
	}
	if syncAppHost.matchesRemoteFile(diskEntryPath) {
		return false
	}

	// Build local chunk metadata and save the verified copy to Reconstructed Files.
	if _, _, snapBuildErr := syncAppHost.buildFileSnapshot(safeRelPath); snapBuildErr != nil {
		fmt.Println("Startup archive scan: couldn't prepare", safeRelPath, "-", snapBuildErr)
		return false
	}
	if rebuildFileErr := syncAppHost.ReconstructFile(safeRelPath); rebuildFileErr != nil {
		fmt.Println("Startup archive scan: couldn't save a copy of", safeRelPath, "-", rebuildFileErr)
		return false
	}
	return true
}
