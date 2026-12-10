// Author: Nisham Karki

// Workspace commands import, move, rename, and export files on behalf of the Wails UI.
// Paths are resolved under the workspace before the filesystem operation starts.

package main

import (
	"archive/zip"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	goruntime "runtime"
	"sort"
	"strings"
	"time"

	"github.com/wailsapp/wails/v2/pkg/runtime"
)

// FileImportResult reports successfully imported workspace paths and per-item failures.
// Rabindra Neupane (multi-file selection extends Nisham Karki's picker workflow).
type FileImportResult struct {
	Names  []string `json:"names"`
	Errors []string `json:"errors"`
}

// Rabindra Neupane
// AddFiles prompts for one or more local files and imports them into Synced Files.
func (fileSyncApplication *App) AddFiles() (*FileImportResult, error) {
	// Let the user select multiple source files in one dialog. The returned paths
	// remain outside FileSync until the shared import helper copies them in.
	filesDialogPaths, openMultipleError := runtime.OpenMultipleFilesDialog(fileSyncApplication.wailsRuntimeContext, runtime.OpenDialogOptions{
		Title: "Select files to add to FileSync",
	})
	if openMultipleError != nil {
		return nil, openMultipleError
	}

	// Import into the Synced Files root; per-item failures are collected instead
	// of aborting the whole multi-file selection.
	return fileSyncApplication.importWorkspacePaths(filesDialogPaths, ""), nil
}

// AddDroppedFilesToFolder imports drag-and-dropped files or directories into a workspace subfolder.
// The result lists imported names and any failures encountered during the copy.
func (fileSyncApplication *App) AddDroppedFilesToFolder(selectedFilePaths []string, targetRelPath string) *FileImportResult {
	// Drag-and-drop uses the same validated import pipeline as the picker so
	// collision handling and folder recreation stay consistent.
	return fileSyncApplication.importWorkspacePaths(selectedFilePaths, targetRelPath)
}

// AddFolder prompts for a directory and copies its contents into Synced Files.
// A cancelled folder dialog leaves the workspace unchanged.
func (fileSyncApplication *App) AddFolder() (*FileImportResult, error) {
	// Select one external directory; importDirectoryTree later recreates its
	// hierarchy under Synced Files rather than moving the original folder.
	workspaceChosenDir, openDirectoryError := runtime.OpenDirectoryDialog(fileSyncApplication.wailsRuntimeContext, runtime.OpenDialogOptions{
		Title: "Select a folder to add to FileSync",
	})
	if openDirectoryError != nil {
		return nil, openDirectoryError
	}

	// A blank selection means the user cancelled the dialog, not an import error.
	if workspaceChosenDir == "" {
		return &FileImportResult{Names: []string{}, Errors: []string{}}, nil
	}

	// Route folder import through the same batch helper used by files and drops.
	return fileSyncApplication.importWorkspacePaths([]string{workspaceChosenDir}, ""), nil
}

// CreateSyncFolder creates a subfolder inside Synced Files and attaches a filesystem watch.
// The directory path is validated before watching it for changes.
func (fileSyncApplication *App) CreateSyncFolder(relativeFolderPath string) error {
	// Workspace operations require the startup path to be initialized first.
	if fileSyncApplication.syncFolderPath == "" {
		return fmt.Errorf("Synced Files is not ready")
	}

	// Normalize and confine the requested relative path before joining it with
	// the managed workspace root.
	workspaceCleanRel, validateWorkspaceError := validateWorkspacePath(relativeFolderPath)
	if validateWorkspaceError != nil {
		return fmt.Errorf("enter a valid folder name")
	}

	// MkdirAll supports nested folder creation while leaving existing parents intact.
	workspaceFullDir := filepath.Join(fileSyncApplication.syncFolderPath, filepath.FromSlash(workspaceCleanRel))
	if mkdirAllError := os.MkdirAll(workspaceFullDir, 0755); mkdirAllError != nil {
		return fmt.Errorf("create folder %s: %w", workspaceCleanRel, mkdirAllError)
	}

	// Register the new directory with the watcher immediately so later file
	// changes inside it can enter the normal processing pipeline.
	if fileSyncApplication.workspaceChangeWatcher != nil {
		_ = fileSyncApplication.workspaceChangeWatcher.Add(workspaceFullDir)
	}

	// Notify the desktop only when the Wails event runtime is available.
	if fileSyncApplication.wailsRuntimeContext != nil && fileSyncApplication.wailsRuntimeContext.Value("events") != nil {
		runtime.EventsEmit(fileSyncApplication.wailsRuntimeContext, "file-change", "Created folder: "+workspaceCleanRel)
	}

	// Keep a persistent activity entry in addition to the transient UI event.
	fileSyncApplication.emitSystemLog("info", "Workspace", "Created folder "+workspaceCleanRel)
	return nil
}

// DeleteSyncedFolder snapshots a workspace directory into Archive before removing it from Synced Files.
// A failed archive prevents removal of the workspace folder.
func (fileSyncApplication *App) DeleteSyncedFolder(folderRelPath string) error {
	// Deletion is allowed only after the managed workspace has been initialized.
	if fileSyncApplication.syncFolderPath == "" {
		return fmt.Errorf("Synced Files is not ready")
	}

	// Reject paths that do not resolve to a safe location under Synced Files.
	workspaceCleanRel, validateWorkspaceError := validateWorkspacePath(folderRelPath)
	if validateWorkspaceError != nil {
		return fmt.Errorf("select a valid folder name")
	}

	// Serialize archive-and-delete with file processing so watcher work cannot
	// race with the snapshot or removal of the directory tree.
	fileSyncApplication.fileProcessingMutex.Lock()
	defer fileSyncApplication.fileProcessingMutex.Unlock()

	// Resolve the directory through the archive path helper before touching disk.
	workspaceDirPath, validateWorkspaceError := archiveWorkspacePath(fileSyncApplication.syncFolderPath, workspaceCleanRel)
	if validateWorkspaceError != nil {
		return validateWorkspaceError
	}

	// Confirm the target still exists and is actually a directory. A stale UI
	// selection should not archive or remove a different filesystem object.
	currentFileInfo, validateWorkspaceError := os.Stat(workspaceDirPath)
	switch {
	case os.IsNotExist(validateWorkspaceError):
		return fmt.Errorf("%s is no longer in Synced Files", workspaceCleanRel)
	case validateWorkspaceError != nil:
		return validateWorkspaceError
	case !currentFileInfo.IsDir():
		return fmt.Errorf("%s is not a folder", workspaceCleanRel)
	}

	// Create the archive snapshot before any destructive operation. If this
	// fails, the live folder remains in Synced Files.
	if saveFolderError := fileSyncApplication.saveFolderArchive(workspaceCleanRel, workspaceDirPath); saveFolderError != nil {
		return fmt.Errorf("archive folder %s: %w", workspaceCleanRel, saveFolderError)
	}

	// Suppress archive handling for every path about to disappear and detach
	// watcher registrations from directories. Otherwise the deliberate delete
	// could be mistaken for an external removal and archived a second time.
	_ = filepath.WalkDir(workspaceDirPath, func(syncedFolderP string, syncedFolderD os.DirEntry, workspaceWalkErr error) error {
		if workspaceWalkErr != nil {
			return nil
		}
		suppressPathArchiving(syncedFolderP)
		if fileSyncApplication.workspaceChangeWatcher != nil && syncedFolderD.IsDir() {
			_ = fileSyncApplication.workspaceChangeWatcher.Remove(syncedFolderP)
		}
		return nil
	})

	// Remove the live tree only after the archive has succeeded. If removal is
	// partial, refresh archive state and report that distinction to the caller.
	if directoryRemovalError := os.RemoveAll(workspaceDirPath); directoryRemovalError != nil {
		fileSyncApplication.notifyArchiveChange("")
		return fmt.Errorf("folder %s was archived but could not be fully removed: %w", workspaceCleanRel, directoryRemovalError)
	}

	// Refresh the archive UI and record the completed user action.
	fileSyncApplication.notifyArchiveChange("Archived folder: " + workspaceCleanRel)
	fileSyncApplication.emitSystemLog("info", "Archive", "Archived folder "+workspaceCleanRel)
	return nil
}

// MoveSyncedEntry relocates a workspace file or directory into targetRelPath ("" for root).
// The returned workspace path follows any collision handling used by the move.
func (fileSyncApplication *App) MoveSyncedEntry(sourceRelPath string, targetRelPath string) (string, error) {
	// Moves operate only inside an initialized Synced Files workspace.
	if fileSyncApplication.syncFolderPath == "" {
		return "", fmt.Errorf("Synced Files is not ready")
	}

	// Validate the source path before resolving it on disk.
	workspaceSrcRel, validateWorkspaceError := validateWorkspacePath(sourceRelPath)
	if validateWorkspaceError != nil {
		return "", fmt.Errorf("invalid source path")
	}

	// The empty target denotes the workspace root; non-empty targets must also
	// be validated as relative Synced Files paths.
	workspaceDstRel := ""
	if strings.TrimSpace(targetRelPath) != "" {
		workspaceDstRel, validateWorkspaceError = validateWorkspacePath(targetRelPath)
		if validateWorkspaceError != nil {
			return "", fmt.Errorf("invalid target folder")
		}
	}

	// Inspect the source before selecting a destination so folder-specific
	// safety checks and watcher rescheduling can be applied correctly.
	workspaceSrcFull := filepath.Join(fileSyncApplication.syncFolderPath, filepath.FromSlash(workspaceSrcRel))
	workspaceSrcStat, validateWorkspaceError := os.Stat(workspaceSrcFull)
	if validateWorkspaceError != nil {
		return "", fmt.Errorf("source not found: %w", validateWorkspaceError)
	}

	// Prevent recursive moves such as placing a folder inside itself or one of
	// its descendants, which would create an invalid directory operation.
	if workspaceSrcStat.IsDir() && (workspaceDstRel == workspaceSrcRel || strings.HasPrefix(workspaceDstRel, workspaceSrcRel+"/")) {
		return "", fmt.Errorf("cannot move a folder into itself")
	}

	// Preserve the source basename while changing only its parent directory.
	syncedEntryBase := filepath.Base(filepath.FromSlash(workspaceSrcRel))
	dstParentFull := fileSyncApplication.syncFolderPath

	// Create a missing destination folder when the move targets a nested path.
	if workspaceDstRel != "" {
		dstParentFull = filepath.Join(fileSyncApplication.syncFolderPath, filepath.FromSlash(workspaceDstRel))
		if mkdirAllError := os.MkdirAll(dstParentFull, 0755); mkdirAllError != nil {
			return "", fmt.Errorf("prepare target folder: %w", mkdirAllError)
		}
	}

	// Returning early for an identical source/destination avoids unnecessary
	// watcher churn and filesystem rename calls.
	workspaceDstFull := filepath.Join(dstParentFull, syncedEntryBase)
	if filepath.Clean(workspaceSrcFull) == filepath.Clean(workspaceDstFull) {
		return workspaceSrcRel, nil
	}

	// If another item already uses the destination name, choose a numbered
	// variant rather than overwriting unrelated workspace data.
	workspaceDstFull = resolveMoveDestination(dstParentFull, syncedEntryBase, workspaceDstFull)

	// Suppress archive reactions before the rename. Moving an entry causes the
	// watcher to observe disappearance at the old path, but that disappearance
	// is intentional and must not create an Archive copy.
	if workspaceSrcStat.IsDir() {
		_ = filepath.WalkDir(workspaceSrcFull, func(syncedEntryP string, _ os.DirEntry, workspaceWalkErr error) error {
			if workspaceWalkErr == nil {
				suppressPathArchiving(syncedEntryP)
			}
			return nil
		})
	} else {
		suppressPathArchiving(workspaceSrcFull)
	}

	// Perform the filesystem rename only after validation and suppression setup.
	if operationRenameError := os.Rename(workspaceSrcFull, workspaceDstFull); operationRenameError != nil {
		return "", fmt.Errorf("move %s: %w", workspaceSrcRel, operationRenameError)
	}

	// Convert the final location back to the slash-normalized relative form used
	// by the frontend and FileSync metadata.
	workspaceMovedRel, validateWorkspaceError := filepath.Rel(fileSyncApplication.syncFolderPath, workspaceDstFull)
	if validateWorkspaceError != nil {
		return "", validateWorkspaceError
	}

	workspaceMovedSlash := filepath.ToSlash(workspaceMovedRel)

	// Reattach watches and schedule processing at the new path so metadata and
	// chunk state catch up with the move.
	fileSyncApplication.rescheduleMovedEntry(workspaceDstFull, workspaceSrcStat.IsDir())

	// Broadcast the visible workspace change and persist it in the activity log.
	if fileSyncApplication.wailsRuntimeContext != nil && fileSyncApplication.wailsRuntimeContext.Value("events") != nil {
		runtime.EventsEmit(fileSyncApplication.wailsRuntimeContext, "file-change", fmt.Sprintf("Moved %s to %s", workspaceSrcRel, workspaceMovedSlash))
	}

	fileSyncApplication.emitSystemLog("info", "Workspace", fmt.Sprintf("Moved %s -> %s", workspaceSrcRel, workspaceMovedSlash))
	return workspaceMovedSlash, nil
}

// RenameSyncedEntry renames a file or folder within its current directory inside Synced Files.
// The caller receives the new workspace-relative path when the rename succeeds.
func (fileSyncApplication *App) RenameSyncedEntry(workspaceRelPath string, workspaceNewName string) (string, error) {
	// Renaming requires an initialized workspace.
	if fileSyncApplication.syncFolderPath == "" {
		return "", fmt.Errorf("Synced Files is not ready")
	}

	// Validate the current path so the operation cannot escape Synced Files.
	workspaceSrcRel, validateWorkspaceError := validateWorkspacePath(workspaceRelPath)
	if validateWorkspaceError != nil {
		return "", fmt.Errorf("invalid source path")
	}

	// Reject empty names, traversal tokens, path separators, and characters that
	// are invalid in common desktop filesystems.
	syncedEntryTrimmed := strings.TrimSpace(workspaceNewName)
	if syncedEntryTrimmed == "" || syncedEntryTrimmed == "." || syncedEntryTrimmed == ".." || strings.ContainsAny(syncedEntryTrimmed, `<>:"/\|?*`) {
		return "", fmt.Errorf("invalid file or folder name")
	}

	// Stat the current entry to determine whether extension preservation and
	// recursive watcher handling are needed.
	workspaceSrcFull := filepath.Join(fileSyncApplication.syncFolderPath, filepath.FromSlash(workspaceSrcRel))
	workspaceSrcStat, validateWorkspaceError := os.Stat(workspaceSrcFull)
	if validateWorkspaceError != nil {
		return "", fmt.Errorf("source not found: %w", validateWorkspaceError)
	}

	// For regular files, preserve the original extension when the user enters
	// only a new stem. This avoids accidentally changing the file type.
	if !workspaceSrcStat.IsDir() {
		if workspaceOrigExt := filepath.Ext(workspaceSrcRel); workspaceOrigExt != "" && !strings.HasSuffix(strings.ToLower(syncedEntryTrimmed), strings.ToLower(workspaceOrigExt)) {
			syncedEntryTrimmed += workspaceOrigExt
		}
	}

	// Renames stay within the current parent directory.
	workspaceParentDir := filepath.Dir(workspaceSrcFull)
	workspaceDstFull := filepath.Join(workspaceParentDir, syncedEntryTrimmed)
	if filepath.Clean(workspaceSrcFull) == filepath.Clean(workspaceDstFull) {
		return workspaceSrcRel, nil
	}

	// Refuse to overwrite another entry. Equal-fold handling allows case-only
	// renames on filesystems where the source and destination refer to one item.
	if _, operationStatError := os.Stat(workspaceDstFull); operationStatError == nil && !strings.EqualFold(workspaceSrcFull, workspaceDstFull) {
		return "", fmt.Errorf("an item named %q already exists", syncedEntryTrimmed)
	}

	// Suppress the old path before renaming so FileSync does not interpret the
	// watcher removal event as a user deletion that needs archiving.
	if workspaceSrcStat.IsDir() {
		_ = filepath.WalkDir(workspaceSrcFull, func(syncedEntryP string, _ os.DirEntry, workspaceWalkErr error) error {
			if workspaceWalkErr == nil {
				suppressPathArchiving(syncedEntryP)
			}
			return nil
		})
	} else {
		suppressPathArchiving(workspaceSrcFull)
	}

	// Apply the rename after all path and collision checks have passed.
	if operationRenameError := os.Rename(workspaceSrcFull, workspaceDstFull); operationRenameError != nil {
		return "", fmt.Errorf("rename %s: %w", workspaceSrcRel, operationRenameError)
	}

	// Normalize the new relative path for UI and metadata use.
	workspaceRenamedRel, validateWorkspaceError := filepath.Rel(fileSyncApplication.syncFolderPath, workspaceDstFull)
	if validateWorkspaceError != nil {
		return "", validateWorkspaceError
	}

	workspaceRenamedSlash := filepath.ToSlash(workspaceRenamedRel)

	// Re-register watchers or schedule file processing at the renamed location.
	fileSyncApplication.rescheduleMovedEntry(workspaceDstFull, workspaceSrcStat.IsDir())

	// Notify the desktop and log the completed rename.
	if fileSyncApplication.wailsRuntimeContext != nil && fileSyncApplication.wailsRuntimeContext.Value("events") != nil {
		runtime.EventsEmit(fileSyncApplication.wailsRuntimeContext, "file-change", fmt.Sprintf("Renamed %s to %s", workspaceSrcRel, workspaceRenamedSlash))
	}

	fileSyncApplication.emitSystemLog("info", "Workspace", fmt.Sprintf("Renamed %s -> %s", workspaceSrcRel, workspaceRenamedSlash))
	return workspaceRenamedSlash, nil
}

// resolveMoveDestination returns the requested destination when available,
// otherwise it searches numbered filename variants until it finds a free path.
// This keeps MoveSyncedEntry non-destructive when the destination already contains
// another item with the same basename.
func resolveMoveDestination(workspaceParentDir, workspaceBaseName, workspaceInitialDest string) string {
	// Prefer the original destination when nothing already occupies it.
	if _, operationStatError := os.Stat(workspaceInitialDest); operationStatError != nil {
		return workspaceInitialDest
	}

	// Insert numeric suffixes before the extension so names remain recognizable
	// and retain their original file type.
	moveDestinationExt := filepath.Ext(workspaceBaseName)
	moveDestinationStem := strings.TrimSuffix(workspaceBaseName, moveDestinationExt)
	for chunkSequenceNumber := 1; ; chunkSequenceNumber++ {
		moveDestinationCandidate := filepath.Join(workspaceParentDir, fmt.Sprintf("%s (%d)%s", moveDestinationStem, chunkSequenceNumber, moveDestinationExt))
		if _, currentOperationError := os.Stat(moveDestinationCandidate); os.IsNotExist(currentOperationError) {
			return moveDestinationCandidate
		}
	}
}

// rescheduleMovedEntry reconnects watcher/processing state after a workspace move or rename.
// Files can be processed directly, while directories must be walked so every new
// subdirectory is watched and every regular file is scheduled at its new path.
func (fileSyncApplication *App) rescheduleMovedEntry(workspaceDestFull string, isDirectoryEntry bool) {
	// A single file needs no recursive watcher setup.
	if !isDirectoryEntry {
		fileSyncApplication.ScheduleFileProcessing(workspaceDestFull)
		return
	}

	// Walk a moved directory because watcher registrations are path-based and the
	// old directory paths are no longer useful after os.Rename.
	_ = filepath.WalkDir(workspaceDestFull, func(movedEntryP string, movedEntryD os.DirEntry, workspaceWalkErr error) error {
		if workspaceWalkErr != nil {
			return nil
		}

		// Reattach directory watches and queue regular files for the normal
		// metadata/chunk processing pipeline.
		switch {
		case movedEntryD.IsDir() && fileSyncApplication.workspaceChangeWatcher != nil:
			_ = fileSyncApplication.workspaceChangeWatcher.Add(movedEntryP)
		case movedEntryD.Type().IsRegular():
			fileSyncApplication.ScheduleFileProcessing(movedEntryP)
		}
		return nil
	})
}

// importWorkspacePaths copies external files and folders into targetRelPath inside Synced Files.
// Each source is handled independently so one failed copy can be reported alongside successful imports.
func (fileSyncApplication *App) importWorkspacePaths(workspaceSelectedPaths []string, targetRelPath string) *FileImportResult {
	// Return successes and failures together so one bad selection does not hide
	// files that were imported successfully.
	importResultOutcome := &FileImportResult{Names: []string{}, Errors: []string{}}

	// Track returned workspace paths to avoid duplicate names in the UI result.
	workspacePathsVisited := make(map[string]bool)

	// Imports default to the workspace root unless the caller supplied a
	// validated subfolder destination.
	workspaceDestRoot := fileSyncApplication.syncFolderPath
	if strings.TrimSpace(targetRelPath) != "" {
		workspaceCleanTarget, validateWorkspaceError := validateWorkspacePath(targetRelPath)
		if validateWorkspaceError != nil {
			importResultOutcome.Errors = append(importResultOutcome.Errors, "Invalid target folder")
			return importResultOutcome
		}

		// Ensure the chosen workspace subfolder exists before processing selections.
		workspaceDestRoot = filepath.Join(fileSyncApplication.syncFolderPath, filepath.FromSlash(workspaceCleanTarget))
		if mkdirAllError := os.MkdirAll(workspaceDestRoot, 0755); mkdirAllError != nil {
			importResultOutcome.Errors = append(importResultOutcome.Errors, "Could not prepare target folder")
			return importResultOutcome
		}
	}

	// Process each selection independently so batch import can continue after
	// a missing, inaccessible, or unsupported item.
	for _, workspaceSrcPath := range workspaceSelectedPaths {
		currentFileInfo, operationStatError := os.Stat(workspaceSrcPath)
		if operationStatError != nil {
			importResultOutcome.Errors = append(importResultOutcome.Errors, "Could not import "+filepath.Base(workspaceSrcPath))
			continue
		}

		// Directories are mirrored recursively; the helper also attaches watches
		// to recreated subdirectories as it walks the source tree.
		if currentFileInfo.IsDir() {
			workspaceDirRel, directoryTreeFiles, importDirectoryError := fileSyncApplication.importDirectoryTree(workspaceSrcPath, workspaceDestRoot)
			if importDirectoryError != nil {
				importResultOutcome.Errors = append(importResultOutcome.Errors, fmt.Sprintf("Could not import folder %s: %v", filepath.Base(workspaceSrcPath), importDirectoryError))
			}

			// Report the top-level imported folder once, while still marking the
			// files returned by the recursive helper as already visited.
			if workspaceDirRel != "" && !workspacePathsVisited[workspaceDirRel] {
				importResultOutcome.Names = append(importResultOutcome.Names, workspaceDirRel)
				workspacePathsVisited[workspaceDirRel] = true
			}
			for _, rangeValueF := range directoryTreeFiles {
				workspacePathsVisited[rangeValueF] = true
			}
			continue
		}

		// Ignore special filesystem objects because FileSync imports only normal
		// files and directories into its managed workspace.
		if !currentFileInfo.Mode().IsRegular() {
			importResultOutcome.Errors = append(importResultOutcome.Errors, "Could not import "+filepath.Base(workspaceSrcPath))
			continue
		}

		// Single files use collision-aware copying so an unrelated existing file
		// is never overwritten by an import.
		relativeFilePath := fileSyncApplication.importSelectedFile(workspaceSrcPath, workspaceDestRoot)
		if relativeFilePath == "" {
			importResultOutcome.Errors = append(importResultOutcome.Errors, "Could not import "+filepath.Base(workspaceSrcPath))
		} else if !workspacePathsVisited[relativeFilePath] {
			importResultOutcome.Names = append(importResultOutcome.Names, relativeFilePath)
			workspacePathsVisited[relativeFilePath] = true
		}
	}

	// Record one summary event for the batch. Any per-item failure raises the
	// severity to warn while retaining successful imports.
	if len(workspaceSelectedPaths) > 0 {
		workspacePathsSeverity := "info"
		if len(importResultOutcome.Errors) > 0 {
			workspacePathsSeverity = "warn"
		}
		fileSyncApplication.emitSystemLog(workspacePathsSeverity, "Workspace", fmt.Sprintf("Imported %d item(s) into Synced Files", len(importResultOutcome.Names)))
	}

	return importResultOutcome
}

// importDirectoryTree mirrors an external directory hierarchy into workspaceDestParent.
// The imported directory and any failed children are reported to the caller.
func (fileSyncApplication *App) importDirectoryTree(workspaceSourceDir string, workspaceDestParent string) (string, []string, error) {
	// Recreate the selected folder under the requested workspace parent using
	// the source directory's basename.
	workspaceDirName := filepath.Base(workspaceSourceDir)
	workspaceDestDir := filepath.Join(workspaceDestParent, workspaceDirName)
	if mkdirAllError := os.MkdirAll(workspaceDestDir, 0755); mkdirAllError != nil {
		return "", nil, mkdirAllError
	}

	// Watch the new root immediately so changes made during/after import are seen.
	if fileSyncApplication.workspaceChangeWatcher != nil {
		_ = fileSyncApplication.workspaceChangeWatcher.Add(workspaceDestDir)
	}

	// Keep the successfully copied workspace file paths for the batch result.
	directoryTreeCopied := make([]string, 0)

	// Walk the external tree and recreate its relative hierarchy under workspaceDestDir.
	walkDirError := filepath.WalkDir(workspaceSourceDir, func(directoryTreeP string, directoryTreeD os.DirEntry, currentOperationError error) error {
		if currentOperationError != nil {
			return currentOperationError
		}

		// Compute each entry's path relative to the selected source root so the
		// same directory structure can be reproduced inside Synced Files.
		relativeFilePath, operationRelError := filepath.Rel(workspaceSourceDir, directoryTreeP)
		if operationRelError != nil || relativeFilePath == "." {
			return operationRelError
		}

		// Directory entries are created and watched; regular files are copied by
		// the same collision-aware helper used for individual imports.
		selectedTransferTarget := filepath.Join(workspaceDestDir, relativeFilePath)
		if directoryTreeD.IsDir() {
			if workspaceMkErr := os.MkdirAll(selectedTransferTarget, 0755); workspaceMkErr != nil {
				return workspaceMkErr
			}
			if fileSyncApplication.workspaceChangeWatcher != nil {
				_ = fileSyncApplication.workspaceChangeWatcher.Add(selectedTransferTarget)
			}
			return nil
		}

		// Skip symlinks and other special entries rather than importing objects
		// whose behavior would not match a normal synchronized file.
		if !directoryTreeD.Type().IsRegular() {
			return nil
		}

		if workspaceRelPath := fileSyncApplication.importSelectedFile(directoryTreeP, filepath.Dir(selectedTransferTarget)); workspaceRelPath != "" {
			directoryTreeCopied = append(directoryTreeCopied, workspaceRelPath)
		}
		return nil
	})

	// Return the imported directory using FileSync's slash-normalized workspace
	// path. File-level successes are preserved even if the walk later failed.
	workspaceRelDir, workspaceRelErr := filepath.Rel(fileSyncApplication.syncFolderPath, workspaceDestDir)
	if workspaceRelErr != nil {
		return workspaceDirName, directoryTreeCopied, walkDirError
	}

	return filepath.ToSlash(workspaceRelDir), directoryTreeCopied, walkDirError
}

// importSelectedFile copies a single file into workspaceTargetDir using a non-colliding filename.
// A matching existing file may be reused instead of creating another copy.
func (fileSyncApplication *App) importSelectedFile(workspaceSourcePath string, workspaceTargetDir string) string {
	// Ensure the destination directory exists before resolving a filename.
	if mkdirAllError := os.MkdirAll(workspaceTargetDir, 0755); mkdirAllError != nil {
		return ""
	}

	// Reuse an identical existing file when possible; otherwise the helper
	// returns an unused numbered path so unrelated data is not overwritten.
	workspaceDestPath, workspaceAlreadySynced := GetAvailableFilePath(workspaceSourcePath, workspaceTargetDir)
	if !workspaceAlreadySynced {
		// Open the external source only when a copy is actually required.
		selectedFileSrc, operationOpenError := os.Open(workspaceSourcePath)
		if operationOpenError != nil {
			return ""
		}
		defer selectedFileSrc.Close()

		// Create the selected destination and stream bytes instead of loading the
		// entire source file into memory.
		destinationFilePath, operationOpenError := os.Create(workspaceDestPath)
		if operationOpenError != nil {
			return ""
		}
		defer destinationFilePath.Close()

		// Treat either a copy failure or final close/flush failure as incomplete;
		// remove the partial destination so it is never presented as a valid import.
		_, streamCopyError := io.Copy(destinationFilePath, selectedFileSrc)
		resourceCloseError := destinationFilePath.Close()
		if streamCopyError != nil || resourceCloseError != nil {
			os.Remove(workspaceDestPath)
			return ""
		}
	}

	// Convert the copied/reused destination back to a workspace-relative path for
	// display and later FileSync operations.
	relativeFilePath, operationRelError := filepath.Rel(fileSyncApplication.syncFolderPath, workspaceDestPath)
	if operationRelError != nil {
		return filepath.Base(workspaceDestPath)
	}

	return filepath.ToSlash(relativeFilePath)
}

// Rabindra Neupane
// SyncedFile describes an entry inside Synced Files.
type SyncedFile struct {
	Name              string `json:"name"`
	Size              int64  `json:"size"`
	Modified          string `json:"modified"`
	IsDir             bool   `json:"isDir"`
	LastSyncChunkSize int64  `json:"lastSyncChunkSize"`
}

// readChunkSizes collects each file's most recent synced chunk size from SQLite,
// falling back to historical sync metrics or multi-chunk cache files when absent.
func (fileSyncApplication *App) readChunkSizes() map[string]int64 {
	// Build one lookup keyed by slash-normalized workspace file IDs.
	workspaceChunkSizes := make(map[string]int64)

	// Historical metrics provide a useful fallback for older records that may
	// not yet have last_sync_chunk_size stored in the files table.
	if chunkSizesMetrics, getSyncError := fileSyncApplication.GetSyncMetrics(); getSyncError == nil {
		for _, currentDatabaseRecord := range chunkSizesMetrics {
			if currentDatabaseRecord.Outcome == "synced" && currentDatabaseRecord.ChunkSizeBytes > 0 {
				workspaceChunkSizes[filepath.ToSlash(currentDatabaseRecord.File)] = currentDatabaseRecord.ChunkSizeBytes
			}
		}
	}

	// Prefer current metadata from SQLite when available. Database values are
	// applied after metrics so they overwrite older historical observations.
	if fileSyncApplication.localMetadataDatabase != nil {
		if queryResultRows, databaseQueryError := fileSyncApplication.localMetadataDatabase.Query("SELECT id, COALESCE(last_sync_chunk_size, 0) FROM files"); databaseQueryError == nil {
			defer queryResultRows.Close()

			// Ignore invalid/zero sizes; only a positive recorded chunk size is useful.
			for queryResultRows.Next() {
				var selectedFileID string
				var workspaceChunkSize int64
				if databaseScanError := queryResultRows.Scan(&selectedFileID, &workspaceChunkSize); databaseScanError == nil && workspaceChunkSize > 0 {
					workspaceChunkSizes[selectedFileID] = workspaceChunkSize
				}
			}
			_ = queryResultRows.Err()
		}
	}

	// Callers may still infer a size from cached chunks when no entry exists here.
	return workspaceChunkSizes
}

// inferChunkSize returns chunk_0 size when at least two cached chunks exist for normalizedRelativePath.
// A single cached block could be a short tail, so its size is not used to infer the setting.
func (fileSyncApplication *App) inferChunkSize(normalizedRelativePath string) int64 {
	// Without a chunk-storage root there is no cache from which to infer a size.
	if fileSyncApplication.chunkStoragePath == "" {
		return 0
	}

	// Require chunk_1 to exist before treating chunk_0 length as the configured
	// chunk size. A file with one chunk may be shorter than the configured size.
	workspaceChunkDir := filepath.Join(fileSyncApplication.chunkStoragePath, filepath.FromSlash(normalizedRelativePath))
	if _, operationStatError := os.Stat(filepath.Join(workspaceChunkDir, "chunk_1.chunk")); operationStatError != nil {
		return 0
	}

	// For a multi-chunk fixed-size file, chunk_0 is a full block and therefore
	// reveals the chunk size used for that cached snapshot.
	chunkSizeInfo, currentOperationError := os.Stat(filepath.Join(workspaceChunkDir, "chunk_0.chunk"))
	if currentOperationError != nil {
		return 0
	}

	return chunkSizeInfo.Size()
}

// Rabindra Neupane
// ListSyncedFiles enumerates directories and regular files under Synced Files with rolled-up folder sizes.
func (fileSyncApplication *App) ListSyncedFiles() ([]SyncedFile, error) {
	// The listing is unavailable until the workspace root has been established.
	if fileSyncApplication.syncFolderPath == "" {
		return nil, fmt.Errorf("Synced Files is not ready")
	}

	// Preload known chunk sizes once instead of querying metadata for every file.
	workspaceChunkSizes := fileSyncApplication.readChunkSizes()

	// workspaceDirBytes accumulates descendant file sizes so directory entries can display
	// rolled-up totals even though directories themselves report no useful size.
	syncedFilesEntries := make([]SyncedFile, 0)
	workspaceDirBytes := make(map[string]int64)

	// Walk the complete workspace so nested files and folders can be shown in one
	// slash-normalized list.
	walkDirError := filepath.WalkDir(fileSyncApplication.syncFolderPath, func(syncedFilesP string, syncedFilesD os.DirEntry, currentOperationError error) error {
		// Entries can disappear while a live workspace is being enumerated; ignore
		// that race but surface other filesystem failures.
		if currentOperationError != nil {
			if os.IsNotExist(currentOperationError) {
				return nil
			}
			return currentOperationError
		}

		// Skip the workspace root itself and ignore special non-regular entries.
		if syncedFilesP == fileSyncApplication.syncFolderPath || (!syncedFilesD.IsDir() && !syncedFilesD.Type().IsRegular()) {
			return nil
		}

		// Store relative paths because absolute machine paths should not leak into
		// the frontend's workspace model.
		relativeFilePath, operationRelError := filepath.Rel(fileSyncApplication.syncFolderPath, syncedFilesP)
		if operationRelError != nil || relativeFilePath == "." {
			return operationRelError
		}

		// Read fresh metadata for size and modification time. A file removed between
		// WalkDir and Info is skipped as another benign live-workspace race.
		currentFileInfo, operationInfoError := syncedFilesD.Info()
		if os.IsNotExist(operationInfoError) {
			return nil
		}
		if operationInfoError != nil {
			return operationInfoError
		}

		// Normalize path separators so UI keys remain stable across operating systems.
		normalizedRelativePath := filepath.ToSlash(relativeFilePath)
		currentFileSize := currentFileInfo.Size()

		// Regular-file bytes are added to every ancestor directory so folder sizes
		// represent the total contents of each subtree.
		if syncedFilesD.IsDir() {
			currentFileSize = 0
		} else {
			for relSlashAnc := normalizedRelativePath; ; {
				lastIndexPos := strings.LastIndex(relSlashAnc, "/")
				if lastIndexPos <= 0 {
					break
				}
				relSlashAnc = relSlashAnc[:lastIndexPos]
				workspaceDirBytes[relSlashAnc] += currentFileSize
			}
		}

		// Display the chunk size used by the most recent sync when known. For older
		// data, infer it from a multi-chunk local cache.
		var lastChunkSize int64
		if !syncedFilesD.IsDir() {
			lastChunkSize = workspaceChunkSizes[normalizedRelativePath]
			if lastChunkSize <= 0 {
				lastChunkSize = fileSyncApplication.inferChunkSize(normalizedRelativePath)
			}
		}

		// Add the entry now; directory sizes are filled in after the full walk has
		// accumulated all descendant file bytes.
		syncedFilesEntries = append(syncedFilesEntries, SyncedFile{
			Name:              normalizedRelativePath,
			Size:              currentFileSize,
			Modified:          currentFileInfo.ModTime().UTC().Format(time.RFC3339Nano),
			IsDir:             syncedFilesD.IsDir(),
			LastSyncChunkSize: lastChunkSize,
		})
		return nil
	})

	// Fail the listing only for walk errors that were not safely ignored above.
	if walkDirError != nil {
		return nil, fmt.Errorf("read Synced Files: %w", walkDirError)
	}

	// Replace each directory's temporary zero size with its rolled-up byte total.
	for currentChunkIndex := range syncedFilesEntries {
		if syncedFilesEntries[currentChunkIndex].IsDir {
			syncedFilesEntries[currentChunkIndex].Size = workspaceDirBytes[syncedFilesEntries[currentChunkIndex].Name]
		}
	}

	// Present folders before files, then sort names case-insensitively for a
	// predictable file-browser style order.
	sort.Slice(syncedFilesEntries, func(currentItemIndex, nextItemIndex int) bool {
		if syncedFilesEntries[currentItemIndex].IsDir != syncedFilesEntries[nextItemIndex].IsDir {
			return syncedFilesEntries[currentItemIndex].IsDir
		}
		return strings.ToLower(syncedFilesEntries[currentItemIndex].Name) < strings.ToLower(syncedFilesEntries[nextItemIndex].Name)
	})

	return syncedFilesEntries, nil
}

// Rabindra Neupane
// folderLaunchCommand resolves the platform file explorer executable and arguments.
func folderLaunchCommand(launchCommandGoos string, workspaceFolderPath string) (string, []string, error) {
	// Use the native shell opener for each supported desktop platform.
	switch launchCommandGoos {
	case "windows":
		return "explorer.exe", []string{workspaceFolderPath}, nil
	case "darwin":
		return "open", []string{workspaceFolderPath}, nil
	case "linux":
		return "xdg-open", []string{workspaceFolderPath}, nil
	default:
		return "", nil, fmt.Errorf("opening folders is not supported on %s", launchCommandGoos)
	}
}

// WorkspaceFolderInfo describes a managed FileSync workspace directory for Settings.
// The stable Key is used by the frontend for actions, while Label/Path/SizeBytes
// provide the human-readable settings information.
type WorkspaceFolderInfo struct {
	Key       string `json:"key"`
	Label     string `json:"label"`
	Path      string `json:"path"`
	SizeBytes int64  `json:"sizeBytes"`
}

// calculateDirectoryBytes totals regular file sizes beneath a directory.
// Individual unreadable entries are skipped so Settings can still show a best-effort
// size for the rest of the managed workspace.
func calculateDirectoryBytes(workspaceDirPath string) int64 {
	var computedChunkDigest int64

	// Walk recursively and ignore directory entries themselves; only file sizes
	// contribute to the byte total.
	_ = filepath.WalkDir(workspaceDirPath, func(_ string, directoryBytesD os.DirEntry, currentOperationError error) error {
		if currentOperationError != nil || directoryBytesD.IsDir() {
			return nil
		}

		// If metadata for one entry cannot be read, leave it out rather than failing
		// the entire Settings overview.
		if currentFileInfo, operationInfoError := directoryBytesD.Info(); operationInfoError == nil {
			computedChunkDigest += currentFileInfo.Size()
		}
		return nil
	})

	return computedChunkDigest
}

// workspaceFolderList resolves the six directories managed by FileSync.
// It centralizes their keys and paths so Settings and folder-opening actions use
// the same workspace layout.
func (fileSyncApplication *App) workspaceFolderList() ([]WorkspaceFolderInfo, error) {
	// Synced Files anchors the rest of the workspace layout.
	if fileSyncApplication.syncFolderPath == "" {
		return nil, fmt.Errorf("Synced Files is not ready")
	}

	// Derive sibling directories from the Synced Files parent, while honoring
	// explicit reconstructed/chunk paths already configured on the App.
	folderListRoot := filepath.Dir(fileSyncApplication.syncFolderPath)
	outputPathRebuilt := fileSyncApplication.rebuiltOutputPath
	if outputPathRebuilt == "" {
		outputPathRebuilt = filepath.Join(folderListRoot, "Reconstructed Files")
	}

	preparedFileBlocks := fileSyncApplication.chunkStoragePath
	if preparedFileBlocks == "" {
		preparedFileBlocks = filepath.Join(folderListRoot, "File Chunks")
	}

	// Keep stable keys for frontend commands and human-readable labels for Settings.
	return []WorkspaceFolderInfo{
		{Key: "synced", Label: "Synced Files", Path: fileSyncApplication.syncFolderPath},
		{Key: "reconstructed", Label: "Reconstructed Files", Path: outputPathRebuilt},
		{Key: "conflict", Label: "Synced Files Conflict", Path: filepath.Join(folderListRoot, "Synced Files Conflict")},
		{Key: "logs", Label: "Performance Logs", Path: filepath.Join(folderListRoot, "Performance Logs")},
		{Key: "archive", Label: "Archive", Path: fileSyncApplication.archiveFolderPath()},
		{Key: "chunks", Label: "File Chunks", Path: preparedFileBlocks},
	}, nil
}

// GetWorkspaceFolders returns all six managed directories with their current byte totals.
// The Settings view uses the results to show storage totals and open folder actions.
func (fileSyncApplication *App) GetWorkspaceFolders() ([]WorkspaceFolderInfo, error) {
	// Resolve the canonical managed paths first.
	folderListList, workspaceFolderError := fileSyncApplication.workspaceFolderList()
	if workspaceFolderError != nil {
		return nil, workspaceFolderError
	}

	// Calculate sizes on demand so the Settings page reflects current disk usage.
	for currentChunkIndex := range folderListList {
		folderListList[currentChunkIndex].SizeBytes = calculateDirectoryBytes(folderListList[currentChunkIndex].Path)
	}

	return folderListList, nil
}

// OpenWorkspaceFolder opens a known FileSync directory in the host file browser.
// The folder key must identify a configured application directory.
func (fileSyncApplication *App) OpenWorkspaceFolder(workspaceFolderKey string) error {
	// Resolve only known managed folders; arbitrary filesystem paths are not
	// accepted from the frontend.
	folderListList, workspaceFolderError := fileSyncApplication.workspaceFolderList()
	if workspaceFolderError != nil {
		return workspaceFolderError
	}

	// Match the stable key supplied by the UI to one canonical workspace entry.
	var workspaceFolderChosen *WorkspaceFolderInfo
	for currentChunkIndex := range folderListList {
		if folderListList[currentChunkIndex].Key == workspaceFolderKey {
			workspaceFolderChosen = &folderListList[currentChunkIndex]
			break
		}
	}

	// Reject unknown keys rather than passing untrusted paths to the OS launcher.
	if workspaceFolderChosen == nil {
		return fmt.Errorf("unknown folder key: %s", workspaceFolderKey)
	}

	// Create a managed folder if it has not been used yet so opening it is reliable.
	if mkdirAllError := os.MkdirAll(workspaceFolderChosen.Path, 0755); mkdirAllError != nil {
		return fmt.Errorf("prepare %s folder: %w", workspaceFolderChosen.Label, mkdirAllError)
	}

	// Translate the platform into the appropriate native file-browser command.
	launchCommandBin, launchCommandArgs, workspaceFolderError := folderLaunchCommand(goruntime.GOOS, workspaceFolderChosen.Path)
	if workspaceFolderError != nil {
		return workspaceFolderError
	}

	// Start asynchronously; FileSync does not need to wait for the external
	// file manager process to exit.
	if operationStartError := exec.Command(launchCommandBin, launchCommandArgs...).Start(); operationStartError != nil {
		return fmt.Errorf("open %s folder: %w", workspaceFolderChosen.Label, operationStartError)
	}

	return nil
}

// Rabindra Neupane
// OpenSyncedFilesFolder opens Synced Files in the native file manager.
func (fileSyncApplication *App) OpenSyncedFilesFolder() error {
	return fileSyncApplication.OpenWorkspaceFolder("synced")
}

// OpenSyncedFile launches a regular file inside Synced Files using the host OS default application.
// Path validation prevents the workspace action from opening an unrelated local file.
func (fileSyncApplication *App) OpenSyncedFile(workspaceFileName string) error {
	// Opening is unavailable until Synced Files has been initialized.
	if fileSyncApplication.syncFolderPath == "" {
		return fmt.Errorf("Synced Files is not ready")
	}

	// Validate and confine the relative path before launching anything externally.
	workspaceCleanRel, validateWorkspaceError := validateWorkspacePath(workspaceFileName)
	if validateWorkspaceError != nil {
		return fmt.Errorf("select a valid file name")
	}

	// Confirm the target exists and is a file rather than a directory.
	absoluteFilePath := filepath.Join(fileSyncApplication.syncFolderPath, filepath.FromSlash(workspaceCleanRel))
	currentFileInfo, validateWorkspaceError := os.Stat(absoluteFilePath)
	if validateWorkspaceError != nil {
		return fmt.Errorf("open %s: %w", workspaceCleanRel, validateWorkspaceError)
	}
	if currentFileInfo.IsDir() {
		return fmt.Errorf("%s is a folder", workspaceCleanRel)
	}

	// Reuse the platform launcher so the host OS opens the file with its default app.
	launchCommandBin, launchCommandArgs, validateWorkspaceError := folderLaunchCommand(goruntime.GOOS, absoluteFilePath)
	if validateWorkspaceError != nil {
		return validateWorkspaceError
	}

	if operationStartError := exec.Command(launchCommandBin, launchCommandArgs...).Start(); operationStartError != nil {
		return fmt.Errorf("open %s: %w", workspaceCleanRel, operationStartError)
	}

	return nil
}

// SaveSyncedFileToComputer exports a workspace file or zipped folder to a user-selected path.
// A cancelled destination dialog returns without exporting a copy.
func (fileSyncApplication *App) SaveSyncedFileToComputer(workspaceFileName string) (string, error) {
	// Validate the requested workspace path before constructing the source location.
	workspaceCleanRel, validateWorkspaceError := validateWorkspacePath(workspaceFileName)
	if validateWorkspaceError != nil {
		return "", fmt.Errorf("select a valid file or folder name")
	}

	// Export requires both the workspace and Wails dialog context to be ready.
	if fileSyncApplication.syncFolderPath == "" || fileSyncApplication.wailsRuntimeContext == nil {
		return "", fmt.Errorf("Synced Files is not ready")
	}

	// Inspect the source and permit only normal files or directories.
	workspaceSrcPath := filepath.Join(fileSyncApplication.syncFolderPath, filepath.FromSlash(workspaceCleanRel))
	workspaceSrcStat, validateWorkspaceError := os.Stat(workspaceSrcPath)
	if validateWorkspaceError != nil {
		return "", fmt.Errorf("read synced item: %w", validateWorkspaceError)
	}
	isDirectoryEntry := workspaceSrcStat.IsDir()
	if !isDirectoryEntry && !workspaceSrcStat.Mode().IsRegular() {
		return "", fmt.Errorf("%s is not a regular file or folder", workspaceCleanRel)
	}

	// Prefer the user's Downloads directory as a convenient default when it exists.
	workspaceDefaultDir := ""
	if homeDirHome, userHomeError := os.UserHomeDir(); userHomeError == nil {
		toComputerDl := filepath.Join(homeDirHome, "Downloads")
		if workspaceDlStat, operationStatError := os.Stat(toComputerDl); operationStatError == nil && workspaceDlStat.IsDir() {
			workspaceDefaultDir = toComputerDl
		}
	}

	// Configure the save dialog differently for files and folders. Directories
	// are exported as ZIP archives because a save dialog selects one destination file.
	toComputerBase := filepath.Base(workspaceSrcPath)
	dialogOptionsOpts := runtime.SaveDialogOptions{
		Title:            "Save FileSync file to computer",
		DefaultDirectory: workspaceDefaultDir,
		DefaultFilename:  toComputerBase,
	}
	if isDirectoryEntry {
		dialogOptionsOpts.Title = "Save FileSync folder as ZIP"
		dialogOptionsOpts.DefaultFilename = toComputerBase + ".zip"
		dialogOptionsOpts.Filters = []runtime.FileFilter{{DisplayName: "ZIP Archive (*.zip)", Pattern: "*.zip"}}
	}

	// Let the user choose the final destination; an empty path is a normal cancel.
	workspaceDestPath, validateWorkspaceError := runtime.SaveFileDialog(fileSyncApplication.wailsRuntimeContext, dialogOptionsOpts)
	if validateWorkspaceError != nil {
		return "", fmt.Errorf("choose save location: %w", validateWorkspaceError)
	}
	if workspaceDestPath == "" {
		return "", nil
	}

	// Ensure folder exports retain a .zip extension even if the user omitted it.
	if isDirectoryEntry && !strings.EqualFold(filepath.Ext(workspaceDestPath), ".zip") {
		workspaceDestPath += ".zip"
	}

	// Refuse an export destination that resolves to the exact source path. This
	// avoids replacing a live Synced Files item with its own exported output.
	workspaceAbsSrc, srcAbsErr := filepath.Abs(workspaceSrcPath)
	workspaceAbsDst, dstAbsErr := filepath.Abs(workspaceDestPath)
	if srcAbsErr == nil && dstAbsErr == nil && filepath.Clean(workspaceAbsSrc) == filepath.Clean(workspaceAbsDst) {
		return "", fmt.Errorf("choose a folder outside Synced Files")
	}

	// Serialize the final read/export with other file processing so the source
	// remains stable while its bytes are being copied or archived.
	fileSyncApplication.fileProcessingMutex.Lock()
	defer fileSyncApplication.fileProcessingMutex.Unlock()

	// Folders are packaged as ZIPs; regular files use an atomic temporary-copy path.
	if isDirectoryEntry {
		if exportFolderError := exportFolderZIP(workspaceSrcPath, workspaceDestPath, false); exportFolderError != nil {
			return "", exportFolderError
		}
		fileSyncApplication.emitSystemLog("info", "Workspace", "Downloaded folder "+workspaceCleanRel+" as ZIP")
		return workspaceDestPath, nil
	}

	if exportWorkspaceError := exportWorkspaceFile(workspaceSrcPath, workspaceDestPath, workspaceSrcStat.Mode()); exportWorkspaceError != nil {
		return "", exportWorkspaceError
	}

	fileSyncApplication.emitSystemLog("info", "Workspace", "Downloaded "+workspaceCleanRel+" to the computer")
	return workspaceDestPath, nil
}

// exportFolderZIP writes a complete ZIP before publishing it.
// The final path is published after the archive writer closes successfully.
func exportFolderZIP(workspaceSourceDir string, destinationZipPath string, requireAllEntries bool) error {
	// Stage in the destination directory so the final rename stays on the same
	// filesystem and can publish the completed archive atomically.
	workspaceDestinationDirectory := filepath.Dir(destinationZipPath)

	// Stage the ZIP in a temporary file before exposing the download.
	workspaceTemporaryFile, temporaryFileError := os.CreateTemp(workspaceDestinationDirectory, ".filesync-zip-*")
	if temporaryFileError != nil {
		return temporaryFileError
	}

	workspaceTemporaryPath := workspaceTemporaryFile.Name()
	defer os.Remove(workspaceTemporaryPath)

	// Keep the selected directory as the ZIP's top-level folder rather than
	// flattening all descendants into the archive root.
	workspaceZIPWriter := zip.NewWriter(workspaceTemporaryFile)
	workspaceRootName := filepath.Base(workspaceSourceDir)

	// Walk every entry and translate platform-specific paths into slash-based
	// ZIP entry names.
	walkDirError := filepath.WalkDir(workspaceSourceDir, func(workspaceWalkPath string, currentListEntry os.DirEntry, currentOperationError error) error {
		if currentOperationError != nil {
			return currentOperationError
		}

		// Preserve the directory hierarchy relative to workspaceSourceDir.
		workspaceRelPath, operationRelError := filepath.Rel(workspaceSourceDir, workspaceWalkPath)
		if operationRelError != nil {
			return operationRelError
		}

		zipEntryName := workspaceRootName
		if workspaceRelPath != "." {
			zipEntryName = filepath.ToSlash(filepath.Join(workspaceRootName, workspaceRelPath))
		}

		// Emit explicit directory entries so empty folders survive the export.
		if currentListEntry.IsDir() {
			_, operationCreateError := workspaceZIPWriter.Create(zipEntryName + "/")
			return operationCreateError
		}

		if !currentListEntry.Type().IsRegular() {
			// Reject entries the archive cannot restore before removing the folder.
			if requireAllEntries {
				return fmt.Errorf("unsupported folder entry %s", workspaceRelPath)
			}
			return nil
		}

		// Capture metadata before copying; strict archive mode later compares it
		// again to detect files that changed during the snapshot.
		folderZIPInfo, operationInfoError := currentListEntry.Info()
		if operationInfoError != nil {
			return operationInfoError
		}

		// Build a ZIP header from the source metadata and use deflate compression.
		infoHeaderHeader, infoHeaderError := zip.FileInfoHeader(folderZIPInfo)
		if infoHeaderError != nil {
			return infoHeaderError
		}
		infoHeaderHeader.Name = zipEntryName
		infoHeaderHeader.Method = zip.Deflate

		workspaceEntryWriter, createHeaderError := workspaceZIPWriter.CreateHeader(infoHeaderHeader)
		if createHeaderError != nil {
			return createHeaderError
		}

		// Stream each regular file directly into its ZIP entry.
		workspaceSourceFile, operationOpenError := os.Open(workspaceWalkPath)
		if operationOpenError != nil {
			return operationOpenError
		}

		// In strict mode (used for archival safety), verify the source remained
		// unchanged in both size and modification time while it was being copied.
		workspaceCopiedBytes, streamCopyError := io.Copy(workspaceEntryWriter, workspaceSourceFile)
		if streamCopyError == nil && requireAllEntries {
			// Keep the original folder if a file changed while the ZIP was being written.
			workspaceLatestInfo, operationStatError := workspaceSourceFile.Stat()
			if operationStatError != nil {
				streamCopyError = operationStatError
			} else if workspaceCopiedBytes != folderZIPInfo.Size() || workspaceLatestInfo.Size() != folderZIPInfo.Size() || !workspaceLatestInfo.ModTime().Equal(folderZIPInfo.ModTime()) {
				streamCopyError = fmt.Errorf("%s changed during archiving; try again", workspaceRelPath)
			}
		}

		workspaceSourceFile.Close()
		return streamCopyError
	})

	// Close the ZIP writer first so central-directory metadata is finalized.
	closeZipErr := workspaceZIPWriter.Close()

	// Strict archive mode also syncs the temporary file to disk before publishing.
	if walkDirError == nil && closeZipErr == nil && requireAllEntries {
		closeZipErr = workspaceTemporaryFile.Sync()
	}

	// Close the underlying file and report errors in walk -> ZIP -> file order.
	closeFileErr := workspaceTemporaryFile.Close()
	if walkDirError != nil {
		return walkDirError
	}
	if closeZipErr != nil {
		return closeZipErr
	}
	if closeFileErr != nil {
		return closeFileErr
	}

	// Rename only after the archive is complete, preventing callers from seeing
	// a partially written ZIP at the final destination.
	// Publish the completed export after its contents have been written.
	return os.Rename(workspaceTemporaryPath, destinationZipPath)
}

// Rabindra Neupane
// exportWorkspaceFile writes to a sibling temporary file before atomically swapping it into place.
func exportWorkspaceFile(workspaceSourcePath string, workspaceDestinationPath string, workspaceSourceMode os.FileMode) error {
	// Open the source first; the destination is not touched if reading cannot begin.
	workspaceFileSrc, operationOpenError := os.Open(workspaceSourcePath)
	if operationOpenError != nil {
		return operationOpenError
	}
	defer workspaceFileSrc.Close()

	// Stage the new contents beside the destination so the final rename can be
	// performed within the same filesystem.
	workspaceDstDir := filepath.Dir(workspaceDestinationPath)
	workspaceTmpFile, operationOpenError := os.CreateTemp(workspaceDstDir, ".filesync-download-*")
	if operationOpenError != nil {
		return operationOpenError
	}

	workspaceTmpPath := workspaceTmpFile.Name()
	defer os.Remove(workspaceTmpPath)

	// Stream the bytes, preserve permission bits, and fully close the temporary
	// file before it is eligible to replace an existing destination.
	if _, streamCopyError := io.Copy(workspaceTmpFile, workspaceFileSrc); streamCopyError != nil {
		workspaceTmpFile.Close()
		return streamCopyError
	}
	if operationChmodError := workspaceTmpFile.Chmod(workspaceSourceMode.Perm()); operationChmodError != nil {
		workspaceTmpFile.Close()
		return operationChmodError
	}
	if resourceCloseError := workspaceTmpFile.Close(); resourceCloseError != nil {
		return resourceCloseError
	}

	// If the destination already exists, move it aside temporarily instead of
	// deleting it. This provides a rollback copy if publishing the new file fails.
	workspacePriorBackup := ""
	if workspaceDstStat, operationStatError := os.Stat(workspaceDestinationPath); operationStatError == nil {
		if workspaceDstStat.IsDir() {
			return fmt.Errorf("choose a file name, not a folder")
		}

		// Create a unique sibling name, remove the placeholder, then rename the
		// existing destination into that backup path.
		workspaceBackupTmp, createTempError := os.CreateTemp(workspaceDstDir, ".filesync-backup-*")
		if createTempError != nil {
			return createTempError
		}
		workspacePriorBackup = workspaceBackupTmp.Name()
		if operationCloseError := workspaceBackupTmp.Close(); operationCloseError != nil {
			return operationCloseError
		}
		if fileRemovalError := os.Remove(workspacePriorBackup); fileRemovalError != nil {
			return fileRemovalError
		}
		if operationRenameError := os.Rename(workspaceDestinationPath, workspacePriorBackup); operationRenameError != nil {
			return operationRenameError
		}
		defer os.Remove(workspacePriorBackup)

		// Surface stat errors other than a normal missing destination.
	} else if !os.IsNotExist(operationStatError) {
		return operationStatError
	}

	// Publish the completed temporary file atomically. If the rename fails,
	// restore the previous destination from its backup before returning.
	if currentOperationError := os.Rename(workspaceTmpPath, workspaceDestinationPath); currentOperationError != nil {
		if workspacePriorBackup != "" {
			_ = os.Rename(workspacePriorBackup, workspaceDestinationPath)
		}
		return currentOperationError
	}

	// Success leaves the new file at workspaceDestinationPath; deferred cleanup removes
	// any temporary or prior-backup paths that still exist.
	return nil
}
