/////// AUTHOR : Nisham Karki
//
// Workspace actions import, organize, list, open, and export files for the desktop interface.
// Relative paths identify entries within Synced Files, and directory export packages a tree into a
// ZIP archive.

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

// FileImportResult provides successfully imported workspace paths and per-item failures.
// Rabindra Neupane (multi-file selection extends Nisham Karki's picker workflow).
type FileImportResult struct {
	ImportedWorkspaceNames []string `json:"names"`
	WorkspaceImportErrors  []string `json:"errors"`
}

// Rabindra Neupane
// ImportSelectedWorkspaceFiles prompts for one or more local files and imports them into Synced Files.
func (fileSyncApp *App) ImportSelectedWorkspaceFiles() (*FileImportResult, error) {
	// Let the user select multiple source files in one dialog. The returned paths
	// remain outside FileSync until the shared import helper copies them in.
	cachedPathList, currentOperationError := runtime.OpenMultipleFilesDialog(fileSyncApp.desktopRuntimeContext, runtime.OpenDialogOptions{
		Title: "Select files to add to FileSync",
	})
	if currentOperationError != nil {
		return nil, currentOperationError
	}

	// Import into the Synced Files root; per-item failures are collected instead
	// of aborting the whole multi-file selection.
	return fileSyncApp.importPathsIntoFolder(cachedPathList, ""), nil
}

// AddDroppedFilesToFolder imports drag-and-dropped files or directories into a workspace subfolder.
func (fileSyncApp *App) AddDroppedFilesToFolder(selectedFilePaths []string, targetFolderRelPath string) *FileImportResult {
	// Drag-and-drop shares the validated import pipeline as the picker so collision handling and
	// folder recreation stay consistent.
	return fileSyncApp.importPathsIntoFolder(selectedFilePaths, targetFolderRelPath)
}

// ImportSelectedWorkspaceFolder prompts for a directory and copies its contents into Synced Files.
func (fileSyncApp *App) ImportSelectedWorkspaceFolder() (*FileImportResult, error) {
	// Choose one external directory; importDirectoryTree later recreates its hierarchy under
	// Synced Files rather than moving the original folder.
	selectedDestinationDirectory, currentOperationError := runtime.OpenDirectoryDialog(fileSyncApp.desktopRuntimeContext, runtime.OpenDialogOptions{
		Title: "Select a folder to add to FileSync",
	})
	if currentOperationError != nil {
		return nil, currentOperationError
	}

	// A blank selection means the user cancelled the dialog, not an import error.
	if selectedDestinationDirectory == "" {
		return &FileImportResult{ImportedWorkspaceNames: []string{}, WorkspaceImportErrors: []string{}}, nil
	}

	// Route folder import through the same batch helper used by files and drops.
	return fileSyncApp.importPathsIntoFolder([]string{selectedDestinationDirectory}, ""), nil
}

// CreateSyncFolder sets up a subfolder inside Synced Files and attaches a filesystem watch.
func (fileSyncApp *App) CreateSyncFolder(relativeFolderPath string) error {
	// Workspace operations require the startup path to be initialized first.
	if fileSyncApp.syncFolderPath == "" {
		return fmt.Errorf("Synced Files is not ready")
	}

	// Standardize and confine the requested relative path before joining it with the managed
	// workspace root.
	normalizedRelativePath, currentOperationError := validateSyncedRelativePath(relativeFolderPath)
	if currentOperationError != nil {
		return fmt.Errorf("enter a valid folder name")
	}

	// MkdirAll supports nested folder creation while leaving existing parents intact.
	absoluteFolderPath := filepath.Join(fileSyncApp.syncFolderPath, filepath.FromSlash(normalizedRelativePath))
	if directoryCreationError := os.MkdirAll(absoluteFolderPath, 0755); directoryCreationError != nil {
		return fmt.Errorf("create folder %s: %w", normalizedRelativePath, directoryCreationError)
	}

	// Install the new directory with the watcher immediately so later file changes inside it can
	// enter the normal processing pipeline.
	if fileSyncApp.workspaceFileWatcher != nil {
		_ = fileSyncApp.workspaceFileWatcher.Add(absoluteFolderPath)
	}

	// Notify the desktop only when the Wails event runtime is available.
	if fileSyncApp.desktopRuntimeContext != nil && fileSyncApp.desktopRuntimeContext.Value("events") != nil {
		runtime.EventsEmit(fileSyncApp.desktopRuntimeContext, "file-change", "Created folder: "+normalizedRelativePath)
	}

	// Keep a persistent activity entry in addition to the transient UI event.
	fileSyncApp.emitSystemLog("info", "Workspace", "Created folder "+normalizedRelativePath)
	return nil
}

// DeleteSyncedFolder snapshots a workspace directory into Archive before removing it from Synced Files.
func (fileSyncApp *App) DeleteSyncedFolder(folderRelPath string) error {
	// Deletion is allowed only after the managed workspace has been initialized.
	if fileSyncApp.syncFolderPath == "" {
		return fmt.Errorf("Synced Files is not ready")
	}

	// Refuse paths that do not resolve to a safe location under Synced Files.
	normalizedRelativePath, currentOperationError := validateSyncedRelativePath(folderRelPath)
	if currentOperationError != nil {
		return fmt.Errorf("select a valid folder name")
	}

	// Serialize archive-and-delete with file processing so watcher work cannot
	// race with the snapshot or removal of the directory tree.
	fileSyncApp.fileProcessingMutex.Lock()
	defer fileSyncApp.fileProcessingMutex.Unlock()

	// Determine the directory through the archive path helper before touching disk.
	targetDirectoryPath, currentOperationError := archiveWorkspacePath(fileSyncApp.syncFolderPath, normalizedRelativePath)
	if currentOperationError != nil {
		return currentOperationError
	}

	// Confirm the target still exists and is actually a directory. A stale UI
	// selection should not archive or remove a different filesystem object.
	currentFileInfo, currentOperationError := os.Stat(targetDirectoryPath)
	switch {
	case os.IsNotExist(currentOperationError):
		return fmt.Errorf("%s is no longer in Synced Files", normalizedRelativePath)
	case currentOperationError != nil:
		return currentOperationError
	case !currentFileInfo.IsDir():
		return fmt.Errorf("%s is not a folder", normalizedRelativePath)
	}

	// Set up the archive snapshot before any destructive operation. If this fails, the live folder
	// remains in Synced Files.
	if currentOperationError := fileSyncApp.saveFolderArchive(normalizedRelativePath, targetDirectoryPath); currentOperationError != nil {
		return fmt.Errorf("archive folder %s: %w", normalizedRelativePath, currentOperationError)
	}

	// Suppress archive handling for every path about to disappear and detach
	// watcher registrations from directories. Otherwise the deliberate delete
	// could be mistaken for an external removal and archived a second time.
	_ = filepath.WalkDir(targetDirectoryPath, func(walkedEntryPath string, walkDirectoryEntry os.DirEntry, directoryWalkError error) error {
		if directoryWalkError != nil {
			return nil
		}
		suppressArchiveForPath(walkedEntryPath)
		if fileSyncApp.workspaceFileWatcher != nil && walkDirectoryEntry.IsDir() {
			_ = fileSyncApp.workspaceFileWatcher.Remove(walkedEntryPath)
		}
		return nil
	})

	// Remove the live tree only after the archive has succeeded. If removal is
	// partial, refresh archive state and report that distinction to the caller.
	if directoryRemovalError := os.RemoveAll(targetDirectoryPath); directoryRemovalError != nil {
		fileSyncApp.notifyArchiveChange("")
		return fmt.Errorf("folder %s was archived but could not be fully removed: %w", normalizedRelativePath, directoryRemovalError)
	}

	// Refresh the archive UI and record the completed user action.
	fileSyncApp.notifyArchiveChange("Archived folder: " + normalizedRelativePath)
	fileSyncApp.emitSystemLog("info", "Archive", "Archived folder "+normalizedRelativePath)
	return nil
}

// MoveSyncedEntry relocates a workspace file or directory into targetFolderRelPath ("" for root).
func (fileSyncApp *App) MoveSyncedEntry(sourceRelPath string, targetFolderRelPath string) (string, error) {
	// Moves operate only inside an initialized Synced Files workspace.
	if fileSyncApp.syncFolderPath == "" {
		return "", fmt.Errorf("Synced Files is not ready")
	}

	// Check the source path before resolving it on disk.
	sourceRelativePath, currentOperationError := validateSyncedRelativePath(sourceRelPath)
	if currentOperationError != nil {
		return "", fmt.Errorf("invalid source path")
	}

	// The empty target denotes the workspace root; non-empty targets must also
	// be validated as relative Synced Files paths.
	destinationRelativePath := ""
	if strings.TrimSpace(targetFolderRelPath) != "" {
		destinationRelativePath, currentOperationError = validateSyncedRelativePath(targetFolderRelPath)
		if currentOperationError != nil {
			return "", fmt.Errorf("invalid target folder")
		}
	}

	// Inspect the source before selecting a destination so folder-specific
	// safety checks and watcher rescheduling can be applied correctly.
	sourceAbsolutePath := filepath.Join(fileSyncApp.syncFolderPath, filepath.FromSlash(sourceRelativePath))
	sourceFileStatus, currentOperationError := os.Stat(sourceAbsolutePath)
	if currentOperationError != nil {
		return "", fmt.Errorf("source not found: %w", currentOperationError)
	}

	// Prevent recursive moves such as placing a folder inside itself or one of
	// its descendants, which would create an invalid directory operation.
	if sourceFileStatus.IsDir() && (destinationRelativePath == sourceRelativePath || strings.HasPrefix(destinationRelativePath, sourceRelativePath+"/")) {
		return "", fmt.Errorf("cannot move a folder into itself")
	}

	// Preserve the source basename while changing only its parent directory.
	currentBaseName := filepath.Base(filepath.FromSlash(sourceRelativePath))
	dstParentFull := fileSyncApp.syncFolderPath

	// Set up a missing destination folder when the move targets a nested path.
	if destinationRelativePath != "" {
		dstParentFull = filepath.Join(fileSyncApp.syncFolderPath, filepath.FromSlash(destinationRelativePath))
		if directoryCreationError := os.MkdirAll(dstParentFull, 0755); directoryCreationError != nil {
			return "", fmt.Errorf("prepare target folder: %w", directoryCreationError)
		}
	}

	// Returning early for an identical source/destination avoids unnecessary
	// watcher churn and filesystem rename calls.
	targetAbsolutePath := filepath.Join(dstParentFull, currentBaseName)
	if filepath.Clean(sourceAbsolutePath) == filepath.Clean(targetAbsolutePath) {
		return sourceRelativePath, nil
	}

	// If another item already uses the destination name, choose a numbered
	// variant rather than overwriting unrelated workspace data.
	targetAbsolutePath = resolveUniqueMoveTarget(dstParentFull, currentBaseName, targetAbsolutePath)

	// Suppress archive reactions before the rename. Moving an entry causes the
	// watcher to observe disappearance at the old path, but that disappearance
	// is intentional and must not create an Archive copy.
	if sourceFileStatus.IsDir() {
		_ = filepath.WalkDir(sourceAbsolutePath, func(walkedEntryPath string, _ os.DirEntry, directoryWalkError error) error {
			if directoryWalkError == nil {
				suppressArchiveForPath(walkedEntryPath)
			}
			return nil
		})
	} else {
		suppressArchiveForPath(sourceAbsolutePath)
	}

	// Perform the filesystem rename only after validation and suppression setup.
	if fileRenameError := os.Rename(sourceAbsolutePath, targetAbsolutePath); fileRenameError != nil {
		return "", fmt.Errorf("move %s: %w", sourceRelativePath, fileRenameError)
	}

	// Translate the final location back to the slash-normalized relative form used by the frontend
	// and FileSync metadata.
	movedRelativePath, currentOperationError := filepath.Rel(fileSyncApp.syncFolderPath, targetAbsolutePath)
	if currentOperationError != nil {
		return "", currentOperationError
	}

	// Return the moved entry as a slash-delimited workspace path so the frontend can refer to it
	// consistently across platforms.
	movedWorkspacePath := filepath.ToSlash(movedRelativePath)

	// Reattach watches and schedule processing at the new path so metadata and
	// chunk state catch up with the move.
	fileSyncApp.rescheduleMovedEntry(targetAbsolutePath, sourceFileStatus.IsDir())

	// Broadcast the visible workspace change and persist it in the activity log.
	if fileSyncApp.desktopRuntimeContext != nil && fileSyncApp.desktopRuntimeContext.Value("events") != nil {
		runtime.EventsEmit(fileSyncApp.desktopRuntimeContext, "file-change", fmt.Sprintf("Moved %s to %s", sourceRelativePath, movedWorkspacePath))
	}

	fileSyncApp.emitSystemLog("info", "Workspace", fmt.Sprintf("Moved %s -> %s", sourceRelativePath, movedWorkspacePath))
	return movedWorkspacePath, nil
}

// RenameSyncedEntry renames a file or folder within its current directory inside Synced Files.
func (fileSyncApp *App) RenameSyncedEntry(workspaceRelativePath string, newEntryName string) (string, error) {
	// Renaming requires an initialized workspace.
	if fileSyncApp.syncFolderPath == "" {
		return "", fmt.Errorf("Synced Files is not ready")
	}

	// Check the current path so the operation cannot escape Synced Files.
	sourceRelativePath, currentOperationError := validateSyncedRelativePath(workspaceRelativePath)
	if currentOperationError != nil {
		return "", fmt.Errorf("invalid source path")
	}

	// Refuse empty names, traversal tokens, path separators, and characters that are invalid in
	// common desktop filesystems.
	trimmedInputText := strings.TrimSpace(newEntryName)
	if trimmedInputText == "" || trimmedInputText == "." || trimmedInputText == ".." || strings.ContainsAny(trimmedInputText, `<>:"/\|?*`) {
		return "", fmt.Errorf("invalid file or folder name")
	}

	// Stat the current entry to determine whether extension preservation and
	// recursive watcher handling are needed.
	sourceAbsolutePath := filepath.Join(fileSyncApp.syncFolderPath, filepath.FromSlash(sourceRelativePath))
	sourceFileStatus, currentOperationError := os.Stat(sourceAbsolutePath)
	if currentOperationError != nil {
		return "", fmt.Errorf("source not found: %w", currentOperationError)
	}

	// For regular files, preserve the original extension when the user enters
	// only a new stem. This avoids accidentally changing the file type.
	if !sourceFileStatus.IsDir() {
		if originalFileExtension := filepath.Ext(sourceRelativePath); originalFileExtension != "" && !strings.HasSuffix(strings.ToLower(trimmedInputText), strings.ToLower(originalFileExtension)) {
			trimmedInputText += originalFileExtension
		}
	}

	// Renames stay within the current parent directory.
	destinationParentDirectory := filepath.Dir(sourceAbsolutePath)
	targetAbsolutePath := filepath.Join(destinationParentDirectory, trimmedInputText)
	if filepath.Clean(sourceAbsolutePath) == filepath.Clean(targetAbsolutePath) {
		return sourceRelativePath, nil
	}

	// Refuse to overwrite another entry. Equal-fold handling allows case-only
	// renames on filesystems where the source and destination refer to one item.
	if _, fileStatusError := os.Stat(targetAbsolutePath); fileStatusError == nil && !strings.EqualFold(sourceAbsolutePath, targetAbsolutePath) {
		return "", fmt.Errorf("an item named %q already exists", trimmedInputText)
	}

	// Suppress the old path before renaming so FileSync does not interpret the
	// watcher removal event as a user deletion that needs archiving.
	if sourceFileStatus.IsDir() {
		_ = filepath.WalkDir(sourceAbsolutePath, func(walkedEntryPath string, _ os.DirEntry, directoryWalkError error) error {
			if directoryWalkError == nil {
				suppressArchiveForPath(walkedEntryPath)
			}
			return nil
		})
	} else {
		suppressArchiveForPath(sourceAbsolutePath)
	}

	// Apply the rename once all path and collision checks have passed.
	if fileRenameError := os.Rename(sourceAbsolutePath, targetAbsolutePath); fileRenameError != nil {
		return "", fmt.Errorf("rename %s: %w", sourceRelativePath, fileRenameError)
	}

	// Standardize the new relative path for UI and metadata use.
	renamedRelativePath, currentOperationError := filepath.Rel(fileSyncApp.syncFolderPath, targetAbsolutePath)
	if currentOperationError != nil {
		return "", currentOperationError
	}

	renamedWorkspacePath := filepath.ToSlash(renamedRelativePath)

	// Re-register watchers or schedule file processing at the renamed location.
	fileSyncApp.rescheduleMovedEntry(targetAbsolutePath, sourceFileStatus.IsDir())

	// Notify the desktop and log the completed rename.
	if fileSyncApp.desktopRuntimeContext != nil && fileSyncApp.desktopRuntimeContext.Value("events") != nil {
		runtime.EventsEmit(fileSyncApp.desktopRuntimeContext, "file-change", fmt.Sprintf("Renamed %s to %s", sourceRelativePath, renamedWorkspacePath))
	}

	fileSyncApp.emitSystemLog("info", "Workspace", fmt.Sprintf("Renamed %s -> %s", sourceRelativePath, renamedWorkspacePath))
	return renamedWorkspacePath, nil
}

// resolveUniqueMoveTarget reports the requested destination when available, otherwise it searches
// numbered filename variants until it finds a free path. This keeps MoveSyncedEntry
// non-destructive when the destination already contains another item with the same basename.
func resolveUniqueMoveTarget(destinationParentDirectory, entryBaseName, initialDestinationPath string) string {
	// Prefer the original destination when nothing already occupies it.
	if _, fileStatError := os.Stat(initialDestinationPath); fileStatError != nil {
		return initialDestinationPath
	}

	// Insert numeric suffixes before the extension so names remain recognizable
	// and retain their original file type.
	fileNameExtension := filepath.Ext(entryBaseName)
	fileNameStem := strings.TrimSuffix(entryBaseName, fileNameExtension)
	for currentChunkSequence := 1; ; currentChunkSequence++ {
		candidateOutputPath := filepath.Join(destinationParentDirectory, fmt.Sprintf("%s (%d)%s", fileNameStem, currentChunkSequence, fileNameExtension))
		if _, fileStatError := os.Stat(candidateOutputPath); os.IsNotExist(fileStatError) {
			return candidateOutputPath
		}
	}
}

// rescheduleMovedEntry reconnects watcher/processing state after a workspace move or rename.
// Files can be processed directly, while directories must be walked so every new
// subdirectory is watched and every regular file is scheduled at its new path.
func (fileSyncApp *App) rescheduleMovedEntry(destinationAbsolutePath string, isDirectoryEntry bool) {
	// A single file needs no recursive watcher setup.
	if !isDirectoryEntry {
		fileSyncApp.ScheduleFileProcessing(destinationAbsolutePath)
		return
	}

	// Walk a moved directory because watcher registrations are path-based and the
	// old directory paths are no longer useful after os.Rename.
	_ = filepath.WalkDir(destinationAbsolutePath, func(walkedEntryPath string, walkDirectoryEntry os.DirEntry, directoryWalkError error) error {
		if directoryWalkError != nil {
			return nil
		}

		// Reattach directory watches and queue regular files for the normal
		// metadata/chunk processing pipeline.
		switch {
		case walkDirectoryEntry.IsDir() && fileSyncApp.workspaceFileWatcher != nil:
			_ = fileSyncApp.workspaceFileWatcher.Add(walkedEntryPath)
		case walkDirectoryEntry.Type().IsRegular():
			fileSyncApp.ScheduleFileProcessing(walkedEntryPath)
		}
		return nil
	})
}

// importPathsIntoFolder copies external files and folders into targetFolderRelPath inside Synced Files.
func (fileSyncApp *App) importPathsIntoFolder(selectedImportPaths []string, targetFolderRelPath string) *FileImportResult {
	// Return successes and failures together so one bad selection does not hide
	// files that were imported successfully.
	currentSyncOutcome := &FileImportResult{ImportedWorkspaceNames: []string{}, WorkspaceImportErrors: []string{}}

	// Maintain returned workspace paths to avoid duplicate names in the UI result.
	visitedDirectoryPaths := make(map[string]bool)

	// Imports default to the workspace root unless the caller supplied a
	// validated subfolder destination.
	destinationStorageRoot := fileSyncApp.syncFolderPath
	if strings.TrimSpace(targetFolderRelPath) != "" {
		validatedTargetPath, currentOperationError := validateSyncedRelativePath(targetFolderRelPath)
		if currentOperationError != nil {
			currentSyncOutcome.WorkspaceImportErrors = append(currentSyncOutcome.WorkspaceImportErrors, "Invalid target folder")
			return currentSyncOutcome
		}

		// Make sure the chosen workspace subfolder exists before processing selections.
		destinationStorageRoot = filepath.Join(fileSyncApp.syncFolderPath, filepath.FromSlash(validatedTargetPath))
		if directoryCreationError := os.MkdirAll(destinationStorageRoot, 0755); directoryCreationError != nil {
			currentSyncOutcome.WorkspaceImportErrors = append(currentSyncOutcome.WorkspaceImportErrors, "Could not prepare target folder")
			return currentSyncOutcome
		}
	}

	// Process each selection independently so batch import can continue after
	// a missing, inaccessible, or unsupported item.
	for _, sourceWorkspacePath := range selectedImportPaths {
		currentFileInfo, fileStatError := os.Stat(sourceWorkspacePath)
		if fileStatError != nil {
			currentSyncOutcome.WorkspaceImportErrors = append(currentSyncOutcome.WorkspaceImportErrors, "Could not import "+filepath.Base(sourceWorkspacePath))
			continue
		}

		// Directories are mirrored recursively; the helper also attaches watches
		// to recreated subdirectories as it walks the source tree.
		if currentFileInfo.IsDir() {
			workspaceDirectoryRelativePath, trackedWorkspaceFiles, directoryAccessError := fileSyncApp.importDirectoryTree(sourceWorkspacePath, destinationStorageRoot)
			if directoryAccessError != nil {
				currentSyncOutcome.WorkspaceImportErrors = append(currentSyncOutcome.WorkspaceImportErrors, fmt.Sprintf("Could not import folder %s: %v", filepath.Base(sourceWorkspacePath), directoryAccessError))
			}

			// Report the top-level imported folder once, while still marking the
			// files returned by the recursive helper as already visited.
			if workspaceDirectoryRelativePath != "" && !visitedDirectoryPaths[workspaceDirectoryRelativePath] {
				currentSyncOutcome.ImportedWorkspaceNames = append(currentSyncOutcome.ImportedWorkspaceNames, workspaceDirectoryRelativePath)
				visitedDirectoryPaths[workspaceDirectoryRelativePath] = true
			}
			for _, openedFileHandle := range trackedWorkspaceFiles {
				visitedDirectoryPaths[openedFileHandle] = true
			}
			continue
		}

		// Ignore special filesystem objects because FileSync imports only normal
		// files and directories into its managed workspace.
		if !currentFileInfo.Mode().IsRegular() {
			currentSyncOutcome.WorkspaceImportErrors = append(currentSyncOutcome.WorkspaceImportErrors, "Could not import "+filepath.Base(sourceWorkspacePath))
			continue
		}

		// Single files use collision-aware copying so an unrelated existing file
		// is never overwritten by an import.
		relativeEntryPath := fileSyncApp.addSelectedFileToDir(sourceWorkspacePath, destinationStorageRoot)
		if relativeEntryPath == "" {
			currentSyncOutcome.WorkspaceImportErrors = append(currentSyncOutcome.WorkspaceImportErrors, "Could not import "+filepath.Base(sourceWorkspacePath))
		} else if !visitedDirectoryPaths[relativeEntryPath] {
			currentSyncOutcome.ImportedWorkspaceNames = append(currentSyncOutcome.ImportedWorkspaceNames, relativeEntryPath)
			visitedDirectoryPaths[relativeEntryPath] = true
		}
	}

	// Log one summary event for the batch. Any per-item failure raises the severity to warn while
	// retaining successful imports.
	if len(selectedImportPaths) > 0 {
		systemLogSeverity := "info"
		if len(currentSyncOutcome.WorkspaceImportErrors) > 0 {
			systemLogSeverity = "warn"
		}
		fileSyncApp.emitSystemLog(systemLogSeverity, "Workspace", fmt.Sprintf("Imported %d item(s) into Synced Files", len(currentSyncOutcome.ImportedWorkspaceNames)))
	}

	return currentSyncOutcome
}

// importDirectoryTree mirrors an external directory hierarchy into destParent.
func (fileSyncApp *App) importDirectoryTree(sourceDirectoryPath string, destinationParentDirectory string) (string, []string, error) {
	// Recreate the selected folder under the requested workspace parent using
	// the source directory's basename.
	currentDirectoryName := filepath.Base(sourceDirectoryPath)
	destinationFolderPath := filepath.Join(destinationParentDirectory, currentDirectoryName)
	if directoryCreationError := os.MkdirAll(destinationFolderPath, 0755); directoryCreationError != nil {
		return "", nil, directoryCreationError
	}

	// Watch the new root immediately so changes made during/after import are seen.
	if fileSyncApp.workspaceFileWatcher != nil {
		_ = fileSyncApp.workspaceFileWatcher.Add(destinationFolderPath)
	}

	// Keep the successfully copied workspace file paths for the batch result.
	copiedByteCount := make([]string, 0)

	// Walk the external tree and recreate its relative hierarchy under destDir.
	directoryWalkError := filepath.WalkDir(sourceDirectoryPath, func(walkedEntryPath string, walkDirectoryEntry os.DirEntry, walkedEntryError error) error {
		if walkedEntryError != nil {
			return walkedEntryError
		}

		// Calculate each entry's path relative to the selected source root so the same directory
		// structure can be reproduced inside Synced Files.
		relativeEntryPath, relativePathError := filepath.Rel(sourceDirectoryPath, walkedEntryPath)
		if relativePathError != nil || relativeEntryPath == "." {
			return relativePathError
		}

		// Directory entries are created and watched; regular files are copied by
		// the same collision-aware helper used for individual imports.
		resolvedTargetPath := filepath.Join(destinationFolderPath, relativeEntryPath)
		if walkDirectoryEntry.IsDir() {
			if directoryCreationError := os.MkdirAll(resolvedTargetPath, 0755); directoryCreationError != nil {
				return directoryCreationError
			}
			if fileSyncApp.workspaceFileWatcher != nil {
				_ = fileSyncApp.workspaceFileWatcher.Add(resolvedTargetPath)
			}
			return nil
		}

		// Skip symlinks and other special entries rather than importing objects
		// whose behavior would not match a normal synchronized file.
		if !walkDirectoryEntry.Type().IsRegular() {
			return nil
		}

		if workspaceRelativePath := fileSyncApp.addSelectedFileToDir(walkedEntryPath, filepath.Dir(resolvedTargetPath)); workspaceRelativePath != "" {
			copiedByteCount = append(copiedByteCount, workspaceRelativePath)
		}
		return nil
	})

	// Return the imported directory using FileSync's slash-normalized workspace
	// path. File-level successes are preserved even if the walk later failed.
	relativeFolderPath, relativePathError := filepath.Rel(fileSyncApp.syncFolderPath, destinationFolderPath)
	if relativePathError != nil {
		return currentDirectoryName, copiedByteCount, directoryWalkError
	}

	return filepath.ToSlash(relativeFolderPath), copiedByteCount, directoryWalkError
}

// addSelectedFileToDir copies a single file into targetDir using a non-colliding filename.
func (fileSyncApp *App) addSelectedFileToDir(sourceInputPath string, targetFolderDirectory string) string {
	// Make sure the destination directory exists before resolving a filename.
	if directoryCreationError := os.MkdirAll(targetFolderDirectory, 0755); directoryCreationError != nil {
		return ""
	}

	// Reuse an identical existing file when possible; otherwise the helper
	// returns an unused numbered path so unrelated data is not overwritten.
	destinationOutputPath, wasAlreadySynchronized := GetAvailableFilePath(sourceInputPath, targetFolderDirectory)
	if !wasAlreadySynchronized {
		// Open the external source only when a copy is actually required.
		sourceInputFile, inputOpenError := os.Open(sourceInputPath)
		if inputOpenError != nil {
			return ""
		}
		defer sourceInputFile.Close()

		// Set up the selected destination and stream bytes instead of loading the entire source
		// file into memory.
		destinationFileHandle, inputOpenError := os.Create(destinationOutputPath)
		if inputOpenError != nil {
			return ""
		}
		defer destinationFileHandle.Close()

		// Treat either a copy failure or final close/flush failure as incomplete;
		// remove the partial destination so it is never presented as a valid import.
		_, fileCopyError := io.Copy(destinationFileHandle, sourceInputFile)
		fileCloseError := destinationFileHandle.Close()
		if fileCopyError != nil || fileCloseError != nil {
			os.Remove(destinationOutputPath)
			return ""
		}
	}

	// Translate the copied/reused destination back to a workspace-relative path for display and
	// later FileSync operations.
	relativeEntryPath, relativePathError := filepath.Rel(fileSyncApp.syncFolderPath, destinationOutputPath)
	if relativePathError != nil {
		return filepath.Base(destinationOutputPath)
	}

	return filepath.ToSlash(relativeEntryPath)
}

// Rabindra Neupane
// SyncedFile represents an entry inside Synced Files.
type SyncedFile struct {
	WorkspaceEntryName       string `json:"name"`
	WorkspaceEntrySize       int64  `json:"size"`
	WorkspaceEntryModifiedAt string `json:"modified"`
	IsWorkspaceDirectory     bool   `json:"isDir"`
	LastSyncChunkSize        int64  `json:"lastSyncChunkSize"`
}

// lastSyncChunkSizes collects each file's most recent synced chunk size from SQLite,
// falling back to historical sync metrics or multi-chunk cache files when absent.
func (fileSyncApp *App) lastSyncChunkSizes() map[string]int64 {
	// Assemble one lookup keyed by slash-normalized workspace file IDs.
	storedChunkSizes := make(map[string]int64)

	// Historical metrics provide a useful fallback for older records that may
	// not yet have last_sync_chunk_size stored in the files table.
	if syncPerformanceMetrics, currentOperationError := fileSyncApp.GetSyncMetrics(); currentOperationError == nil {
		for _, currentMetricsRecord := range syncPerformanceMetrics {
			if currentMetricsRecord.SyncOperationOutcome == "synced" && currentMetricsRecord.ChunkSizeBytes > 0 {
				storedChunkSizes[filepath.ToSlash(currentMetricsRecord.SyncedFileName)] = currentMetricsRecord.ChunkSizeBytes
			}
		}
	}

	// Prefer current metadata from SQLite when available. Database values are
	// applied after metrics so they overwrite older historical observations.
	if fileSyncApp.syncMetadataDatabase != nil {
		if databaseResultRows, databaseQueryError := fileSyncApp.syncMetadataDatabase.Query("SELECT id, COALESCE(last_sync_chunk_size, 0) FROM files"); databaseQueryError == nil {
			defer databaseResultRows.Close()

			// Ignore invalid/zero sizes; only a positive recorded chunk size is useful.
			for databaseResultRows.Next() {
				var trackedFileID string
				var configuredChunkSize int64
				if rowScanError := databaseResultRows.Scan(&trackedFileID, &configuredChunkSize); rowScanError == nil && configuredChunkSize > 0 {
					storedChunkSizes[trackedFileID] = configuredChunkSize
				}
			}
			_ = databaseResultRows.Err()
		}
	}

	// Callers may still infer a size from cached chunks when no entry exists here.
	return storedChunkSizes
}

// inferredCachedChunkSize reports chunk_0 size when at least two cached chunks exist for relSlash.
func (fileSyncApp *App) inferredCachedChunkSize(slashRelativePath string) int64 {
	// Without a chunk-storage root there is no cache from which to infer a size.
	if fileSyncApp.chunkStoragePath == "" {
		return 0
	}

	// Require chunk_1 to exist before treating chunk_0 length as the configured
	// chunk size. A one-chunk file may be shorter than the actual setting.
	chunkStorageDirectory := filepath.Join(fileSyncApp.chunkStoragePath, filepath.FromSlash(slashRelativePath))
	if _, fileStatError := os.Stat(filepath.Join(chunkStorageDirectory, "chunk_1.chunk")); fileStatError != nil {
		return 0
	}

	// For a multi-chunk fixed-size file, chunk_0 is a full block and therefore
	// reveals the chunk size used for that cached snapshot.
	currentFileDetails, fileStatError := os.Stat(filepath.Join(chunkStorageDirectory, "chunk_0.chunk"))
	if fileStatError != nil {
		return 0
	}

	return currentFileDetails.Size()
}

// Rabindra Neupane
// ListSyncedFiles enumerates directories and regular files under Synced Files with rolled-up folder sizes.
func (fileSyncApp *App) ListSyncedFiles() ([]SyncedFile, error) {
	// The listing is unavailable until the workspace root has been established.
	if fileSyncApp.syncFolderPath == "" {
		return nil, fmt.Errorf("Synced Files is not ready")
	}

	// Preload known chunk sizes once instead of querying metadata for every file.
	storedChunkSizes := fileSyncApp.lastSyncChunkSizes()

	// dirBytes accumulates descendant file sizes so directory entries can display
	// rolled-up totals even though directories themselves report no useful size.
	currentDirectoryEntries := make([]SyncedFile, 0)
	directoryTotalBytes := make(map[string]int64)

	// Walk the complete workspace so nested files and folders can be shown in one
	// slash-normalized list.
	directoryWalkError := filepath.WalkDir(fileSyncApp.syncFolderPath, func(walkedEntryPath string, walkDirectoryEntry os.DirEntry, walkedEntryError error) error {
		// Entries can disappear while a live workspace is being enumerated; ignore
		// that race but surface other filesystem failures.
		if walkedEntryError != nil {
			if os.IsNotExist(walkedEntryError) {
				return nil
			}
			return walkedEntryError
		}

		// Skip the workspace root itself and ignore special non-regular entries.
		if walkedEntryPath == fileSyncApp.syncFolderPath || (!walkDirectoryEntry.IsDir() && !walkDirectoryEntry.Type().IsRegular()) {
			return nil
		}

		// Record relative paths because absolute machine paths should not leak into the frontend's
		// workspace model.
		relativeEntryPath, relativePathError := filepath.Rel(fileSyncApp.syncFolderPath, walkedEntryPath)
		if relativePathError != nil || relativeEntryPath == "." {
			return relativePathError
		}

		// Read fresh metadata for size and modification time. A file removed between
		// WalkDir and Info is skipped as another benign live-workspace race.
		currentFileInfo, fileStatusError := walkDirectoryEntry.Info()
		if os.IsNotExist(fileStatusError) {
			return nil
		}
		if fileStatusError != nil {
			return fileStatusError
		}

		// Standardize path separators so UI keys remain stable across operating systems.
		slashRelativePath := filepath.ToSlash(relativeEntryPath)
		workspaceEntrySize := currentFileInfo.Size()

		// Regular-file bytes are added to every ancestor directory so folder sizes
		// represent the total contents of each subtree.
		if walkDirectoryEntry.IsDir() {
			workspaceEntrySize = 0
		} else {
			for ancestorFolderPath := slashRelativePath; ; {
				currentBytePosition := strings.LastIndex(ancestorFolderPath, "/")
				if currentBytePosition <= 0 {
					break
				}
				ancestorFolderPath = ancestorFolderPath[:currentBytePosition]
				directoryTotalBytes[ancestorFolderPath] += workspaceEntrySize
			}
		}

		// Display the chunk size used by the most recent sync when known. For older
		// data, infer it from a multi-chunk local cache.
		var lastSyncChunkSize int64
		if !walkDirectoryEntry.IsDir() {
			lastSyncChunkSize = storedChunkSizes[slashRelativePath]
			if lastSyncChunkSize <= 0 {
				lastSyncChunkSize = fileSyncApp.inferredCachedChunkSize(slashRelativePath)
			}
		}

		// Include the entry now; directory sizes are filled in after the full walk has accumulated
		// all descendant file bytes.
		currentDirectoryEntries = append(currentDirectoryEntries, SyncedFile{
			WorkspaceEntryName:       slashRelativePath,
			WorkspaceEntrySize:       workspaceEntrySize,
			WorkspaceEntryModifiedAt: currentFileInfo.ModTime().UTC().Format(time.RFC3339Nano),
			IsWorkspaceDirectory:     walkDirectoryEntry.IsDir(),
			LastSyncChunkSize:        lastSyncChunkSize,
		})
		return nil
	})

	// Fail the listing only for walk errors that were not safely ignored above.
	if directoryWalkError != nil {
		return nil, fmt.Errorf("read Synced Files: %w", directoryWalkError)
	}

	// Replace each directory's temporary zero size with its rolled-up byte total.
	for workspaceEntryIndex := range currentDirectoryEntries {
		if currentDirectoryEntries[workspaceEntryIndex].IsWorkspaceDirectory {
			currentDirectoryEntries[workspaceEntryIndex].WorkspaceEntrySize = directoryTotalBytes[currentDirectoryEntries[workspaceEntryIndex].WorkspaceEntryName]
		}
	}

	// Present folders before files, then sort names case-insensitively for a
	// predictable file-browser style order.
	sort.Slice(currentDirectoryEntries, func(leftSortIndex, rightLoopIndex int) bool {
		if currentDirectoryEntries[leftSortIndex].IsWorkspaceDirectory != currentDirectoryEntries[rightLoopIndex].IsWorkspaceDirectory {
			return currentDirectoryEntries[leftSortIndex].IsWorkspaceDirectory
		}
		return strings.ToLower(currentDirectoryEntries[leftSortIndex].WorkspaceEntryName) < strings.ToLower(currentDirectoryEntries[rightLoopIndex].WorkspaceEntryName)
	})

	return currentDirectoryEntries, nil
}

// Rabindra Neupane
// folderLaunchCommand determines the platform file explorer executable and arguments.
func folderLaunchCommand(targetOperatingSystem string, workspaceFolderPath string) (string, []string, error) {
	// Use the native shell opener for each supported desktop platform.
	switch targetOperatingSystem {
	case "windows":
		return "explorer.exe", []string{workspaceFolderPath}, nil
	case "darwin":
		return "open", []string{workspaceFolderPath}, nil
	case "linux":
		return "xdg-open", []string{workspaceFolderPath}, nil
	default:
		return "", nil, fmt.Errorf("opening folders is not supported on %s", targetOperatingSystem)
	}
}

// WorkspaceFolderInfo represents a managed FileSync workspace directory for Settings. The stable
// Key is used by the frontend for actions, while Label/Path/SizeBytes provide the human-readable
// settings information.
type WorkspaceFolderInfo struct {
	WorkspaceFolderKey   string `json:"key"`
	WorkspaceFolderLabel string `json:"label"`
	WorkspaceFolderPath  string `json:"path"`
	WorkspaceFolderBytes int64  `json:"sizeBytes"`
}

// calculateDirectoryBytes totals regular file sizes beneath a directory.
// Individual unreadable entries are skipped so Settings can still show a best-effort
// size for the rest of the managed workspace.
func calculateDirectoryBytes(targetDirectoryPath string) int64 {
	var computedDigestBytes int64

	// Walk recursively and ignore directory entries themselves; only file sizes
	// contribute to the byte total.
	_ = filepath.WalkDir(targetDirectoryPath, func(_ string, walkDirectoryEntry os.DirEntry, walkedEntryError error) error {
		if walkedEntryError != nil || walkDirectoryEntry.IsDir() {
			return nil
		}

		// If metadata for one entry cannot be read, leave it out rather than failing
		// the entire Settings overview.
		if currentFileInfo, fileStatusError := walkDirectoryEntry.Info(); fileStatusError == nil {
			computedDigestBytes += currentFileInfo.Size()
		}
		return nil
	})

	return computedDigestBytes
}

// workspaceFolderList determines the six directories managed by FileSync. It centralizes their
// keys and paths so Settings and folder-opening actions use the same workspace layout.
func (fileSyncApp *App) workspaceFolderList() ([]WorkspaceFolderInfo, error) {
	// Synced Files anchors the rest of the workspace layout.
	if fileSyncApp.syncFolderPath == "" {
		return nil, fmt.Errorf("Synced Files is not ready")
	}

	// Determine sibling directories from the Synced Files parent, while honoring explicit
	// reconstructed/chunk paths already configured on the App.
	activeStorageRoot := filepath.Dir(fileSyncApp.syncFolderPath)
	rebuiltFileHandle := fileSyncApp.reconstructedFilesPath
	if rebuiltFileHandle == "" {
		rebuiltFileHandle = filepath.Join(activeStorageRoot, "Reconstructed Files")
	}

	orderedFileChunks := fileSyncApp.chunkStoragePath
	if orderedFileChunks == "" {
		orderedFileChunks = filepath.Join(activeStorageRoot, "File Chunks")
	}

	// Keep stable keys for frontend commands and human-readable labels for Settings.
	return []WorkspaceFolderInfo{
		{WorkspaceFolderKey: "synced", WorkspaceFolderLabel: "Synced Files", WorkspaceFolderPath: fileSyncApp.syncFolderPath},
		{WorkspaceFolderKey: "reconstructed", WorkspaceFolderLabel: "Reconstructed Files", WorkspaceFolderPath: rebuiltFileHandle},
		{WorkspaceFolderKey: "conflict", WorkspaceFolderLabel: "Synced Files Conflict", WorkspaceFolderPath: filepath.Join(activeStorageRoot, "Synced Files Conflict")},
		{WorkspaceFolderKey: "logs", WorkspaceFolderLabel: "Performance Logs", WorkspaceFolderPath: filepath.Join(activeStorageRoot, "Performance Logs")},
		{WorkspaceFolderKey: "archive", WorkspaceFolderLabel: "Archive", WorkspaceFolderPath: fileSyncApp.archiveFolderPath()},
		{WorkspaceFolderKey: "chunks", WorkspaceFolderLabel: "File Chunks", WorkspaceFolderPath: orderedFileChunks},
	}, nil
}

// GetWorkspaceFolders reports all six managed directories with their current byte totals.
func (fileSyncApp *App) GetWorkspaceFolders() ([]WorkspaceFolderInfo, error) {
	// Determine the canonical managed paths first.
	currentRecordList, currentOperationError := fileSyncApp.workspaceFolderList()
	if currentOperationError != nil {
		return nil, currentOperationError
	}

	// Compute sizes on demand so the Settings page reflects current disk usage.
	for workspaceFolderIndex := range currentRecordList {
		currentRecordList[workspaceFolderIndex].WorkspaceFolderBytes = calculateDirectoryBytes(currentRecordList[workspaceFolderIndex].WorkspaceFolderPath)
	}

	return currentRecordList, nil
}

// OpenWorkspaceFolder opens a known FileSync directory in the host file browser.
func (fileSyncApp *App) OpenWorkspaceFolder(workspaceFolderKey string) error {
	// Determine only known managed folders; arbitrary filesystem paths are not accepted from the
	// frontend.
	currentRecordList, currentOperationError := fileSyncApp.workspaceFolderList()
	if currentOperationError != nil {
		return currentOperationError
	}

	// Match the stable key supplied by the UI to one canonical workspace entry.
	var selectedWorkspaceFolder *WorkspaceFolderInfo
	for workspaceFolderIndex := range currentRecordList {
		if currentRecordList[workspaceFolderIndex].WorkspaceFolderKey == workspaceFolderKey {
			selectedWorkspaceFolder = &currentRecordList[workspaceFolderIndex]
			break
		}
	}

	// Refuse unknown keys rather than passing untrusted paths to the OS launcher.
	if selectedWorkspaceFolder == nil {
		return fmt.Errorf("unknown folder key: %s", workspaceFolderKey)
	}

	// Set up a managed folder if it has not been used yet so opening it is reliable.
	if directoryCreationError := os.MkdirAll(selectedWorkspaceFolder.WorkspaceFolderPath, 0755); directoryCreationError != nil {
		return fmt.Errorf("prepare %s folder: %w", selectedWorkspaceFolder.WorkspaceFolderLabel, directoryCreationError)
	}

	// Translate the platform into the appropriate native file-browser command.
	launcherBinaryName, commandLineArguments, currentOperationError := folderLaunchCommand(goruntime.GOOS, selectedWorkspaceFolder.WorkspaceFolderPath)
	if currentOperationError != nil {
		return currentOperationError
	}

	// Begin asynchronously; FileSync does not need to wait for the external file manager process
	// to exit.
	if currentOperationError := exec.Command(launcherBinaryName, commandLineArguments...).Start(); currentOperationError != nil {
		return fmt.Errorf("open %s folder: %w", selectedWorkspaceFolder.WorkspaceFolderLabel, currentOperationError)
	}

	return nil
}

// Rabindra Neupane
// OpenSyncedFilesFolder opens Synced Files in the native file manager.
func (fileSyncApp *App) OpenSyncedFilesFolder() error {
	return fileSyncApp.OpenWorkspaceFolder("synced")
}

// OpenSyncedFile launches a regular file inside Synced Files using the host OS default application.
func (fileSyncApp *App) OpenSyncedFile(workspaceFileName string) error {
	// Opening is unavailable until Synced Files has been initialized.
	if fileSyncApp.syncFolderPath == "" {
		return fmt.Errorf("Synced Files is not ready")
	}

	// Check and confine the relative path before launching anything externally.
	normalizedRelativePath, currentOperationError := validateSyncedRelativePath(workspaceFileName)
	if currentOperationError != nil {
		return fmt.Errorf("select a valid file name")
	}

	// Confirm the target exists and is a file rather than a directory.
	absoluteFilePath := filepath.Join(fileSyncApp.syncFolderPath, filepath.FromSlash(normalizedRelativePath))
	currentFileInfo, currentOperationError := os.Stat(absoluteFilePath)
	if currentOperationError != nil {
		return fmt.Errorf("open %s: %w", normalizedRelativePath, currentOperationError)
	}
	if currentFileInfo.IsDir() {
		return fmt.Errorf("%s is a folder", normalizedRelativePath)
	}

	// Reuse the platform launcher so the host OS opens the file with its default app.
	launcherBinaryName, commandLineArguments, currentOperationError := folderLaunchCommand(goruntime.GOOS, absoluteFilePath)
	if currentOperationError != nil {
		return currentOperationError
	}

	if currentOperationError := exec.Command(launcherBinaryName, commandLineArguments...).Start(); currentOperationError != nil {
		return fmt.Errorf("open %s: %w", normalizedRelativePath, currentOperationError)
	}

	return nil
}

// SaveSyncedFileToComputer exports a workspace file or zipped folder to a user-selected path.
func (fileSyncApp *App) SaveSyncedFileToComputer(workspaceFileName string) (string, error) {
	// Check the requested workspace path before constructing the source location.
	normalizedRelativePath, currentOperationError := validateSyncedRelativePath(workspaceFileName)
	if currentOperationError != nil {
		return "", fmt.Errorf("select a valid file or folder name")
	}

	// Export requires both the workspace and Wails dialog context to be ready.
	if fileSyncApp.syncFolderPath == "" || fileSyncApp.desktopRuntimeContext == nil {
		return "", fmt.Errorf("Synced Files is not ready")
	}

	// Inspect the source and permit only normal files or directories.
	sourceWorkspacePath := filepath.Join(fileSyncApp.syncFolderPath, filepath.FromSlash(normalizedRelativePath))
	sourceFileStatus, currentOperationError := os.Stat(sourceWorkspacePath)
	if currentOperationError != nil {
		return "", fmt.Errorf("read synced item: %w", currentOperationError)
	}
	isDirectoryEntry := sourceFileStatus.IsDir()
	if !isDirectoryEntry && !sourceFileStatus.Mode().IsRegular() {
		return "", fmt.Errorf("%s is not a regular file or folder", normalizedRelativePath)
	}

	// Prefer the user's Downloads directory as a convenient default when it exists.
	defaultOutputDirectory := ""
	if currentHomeDirectory, homeDirectoryError := os.UserHomeDir(); homeDirectoryError == nil {
		downloadResultData := filepath.Join(currentHomeDirectory, "Downloads")
		if downloadedFileInfo, downloadRequestError := os.Stat(downloadResultData); downloadRequestError == nil && downloadedFileInfo.IsDir() {
			defaultOutputDirectory = downloadResultData
		}
	}

	// ConfigureDeviceRegistryRole the save dialog differently for files and folders. Directories
	// are exported as ZIP archives because a save dialog selects one destination file.
	currentBaseName := filepath.Base(sourceWorkspacePath)
	certificateVerifyOptions := runtime.SaveDialogOptions{
		Title:            "Save FileSync file to computer",
		DefaultDirectory: defaultOutputDirectory,
		DefaultFilename:  currentBaseName,
	}
	if isDirectoryEntry {
		certificateVerifyOptions.Title = "Save FileSync folder as ZIP"
		certificateVerifyOptions.DefaultFilename = currentBaseName + ".zip"
		certificateVerifyOptions.Filters = []runtime.FileFilter{{DisplayName: "ZIP Archive (*.zip)", Pattern: "*.zip"}}
	}

	// Let the user choose the final destination; an empty path is a normal cancel.
	destinationOutputPath, currentOperationError := runtime.SaveFileDialog(fileSyncApp.desktopRuntimeContext, certificateVerifyOptions)
	if currentOperationError != nil {
		return "", fmt.Errorf("choose save location: %w", currentOperationError)
	}
	if destinationOutputPath == "" {
		return "", nil
	}

	// Make sure folder exports retain a .zip extension even if the user omitted it.
	if isDirectoryEntry && !strings.EqualFold(filepath.Ext(destinationOutputPath), ".zip") {
		destinationOutputPath += ".zip"
	}

	// Refuse an export destination that resolves to the exact source path. This
	// avoids replacing a live Synced Files item with its own exported output.
	absoluteSourcePath, srcAbsErr := filepath.Abs(sourceWorkspacePath)
	absoluteDestinationPath, dstAbsErr := filepath.Abs(destinationOutputPath)
	if srcAbsErr == nil && dstAbsErr == nil && filepath.Clean(absoluteSourcePath) == filepath.Clean(absoluteDestinationPath) {
		return "", fmt.Errorf("choose a folder outside Synced Files")
	}

	// Serialize the final read/export with other file processing so the source
	// remains stable while its bytes are being copied or archived.
	fileSyncApp.fileProcessingMutex.Lock()
	defer fileSyncApp.fileProcessingMutex.Unlock()

	// Folders are packaged as ZIPs; regular files use an atomic temporary-copy path.
	if isDirectoryEntry {
		if currentOperationError := writeFolderZipToComputer(sourceWorkspacePath, destinationOutputPath, false); currentOperationError != nil {
			return "", currentOperationError
		}
		fileSyncApp.emitSystemLog("info", "Workspace", "Downloaded folder "+normalizedRelativePath+" as ZIP")
		return destinationOutputPath, nil
	}

	// Copy the selected regular file to the user's destination with its source permissions.
	if currentOperationError := copyFileToComputer(sourceWorkspacePath, destinationOutputPath, sourceFileStatus.Mode()); currentOperationError != nil {
		return "", currentOperationError
	}

	fileSyncApp.emitSystemLog("info", "Workspace", "Downloaded "+normalizedRelativePath+" to the computer")
	return destinationOutputPath, nil
}

// writeFolderZipToComputer saves a complete ZIP before publishing it.
func writeFolderZipToComputer(sourceDirectoryPath string, destinationZipPath string, requireAllEntries bool) error {
	// Stage in the destination directory so the final rename stays on the same
	// filesystem and can publish the completed archive atomically.
	outputDestinationDirectory := filepath.Dir(destinationZipPath)

	// Write the ZIP under a temporary name while entries are still being added.
	temporaryOutputFile, temporaryFileError := os.CreateTemp(outputDestinationDirectory, ".filesync-zip-*")
	if temporaryFileError != nil {
		return temporaryFileError
	}

	temporaryOutputPath := temporaryOutputFile.Name()
	// Register cleanup for the staging path so an early return discards the temporary output.
	defer os.Remove(temporaryOutputPath)

	// Keep the selected directory as the ZIP's top-level folder rather than
	// flattening all descendants into the archive root.
	archiveZIPWriter := zip.NewWriter(temporaryOutputFile)
	extractionRootName := filepath.Base(sourceDirectoryPath)

	// Walk every entry and translate platform-specific paths into slash-based
	// ZIP entry names.
	directoryWalkError := filepath.WalkDir(sourceDirectoryPath, func(walkedFilePath string, currentDirectoryEntry os.DirEntry, walkedEntryError error) error {
		if walkedEntryError != nil {
			return walkedEntryError
		}

		// Preserve the directory hierarchy relative to sourceDir.
		workspaceRelativePath, relativePathError := filepath.Rel(sourceDirectoryPath, walkedFilePath)
		if relativePathError != nil {
			return relativePathError
		}

		zipEntryName := extractionRootName
		if workspaceRelativePath != "." {
			zipEntryName = filepath.ToSlash(filepath.Join(extractionRootName, workspaceRelativePath))
		}

		// Publish explicit directory entries so empty folders survive the export.
		if currentDirectoryEntry.IsDir() {
			_, archiveHeaderError := archiveZIPWriter.Create(zipEntryName + "/")
			return archiveHeaderError
		}

		if !currentDirectoryEntry.Type().IsRegular() {
			// Refuse entries the archive cannot restore before removing the folder.
			if requireAllEntries {
				return fmt.Errorf("unsupported folder entry %s", workspaceRelativePath)
			}
			return nil
		}

		// Capture metadata before copying; strict archive mode later compares it
		// again to detect files that changed during the snapshot.
		currentFileDetails, fileInfoError := currentDirectoryEntry.Info()
		if fileInfoError != nil {
			return fileInfoError
		}

		// Assemble a ZIP header from the source metadata and use deflate compression.
		responseHeaderValues, archiveHeaderError := zip.FileInfoHeader(currentFileDetails)
		if archiveHeaderError != nil {
			return archiveHeaderError
		}
		responseHeaderValues.Name = zipEntryName
		responseHeaderValues.Method = zip.Deflate

		zipEntryWriter, fileCreationError := archiveZIPWriter.CreateHeader(responseHeaderValues)
		if fileCreationError != nil {
			return fileCreationError
		}

		// Stream each regular file directly into its ZIP entry.
		sourceFileHandle, fileOpenError := os.Open(walkedFilePath)
		if fileOpenError != nil {
			return fileOpenError
		}

		// In strict mode (used for archival safety), verify the source remained
		// unchanged in both size and modification time while it was being copied.
		totalCopiedBytes, fileCopyError := io.Copy(zipEntryWriter, sourceFileHandle)
		if fileCopyError == nil && requireAllEntries {
			// Keep the original folder if a file changed while the ZIP was being written.
			latestFileInfo, fileStatusError := sourceFileHandle.Stat()
			if fileStatusError != nil {
				fileCopyError = fileStatusError
			} else if totalCopiedBytes != currentFileDetails.Size() || latestFileInfo.Size() != currentFileDetails.Size() || !latestFileInfo.ModTime().Equal(currentFileDetails.ModTime()) {
				fileCopyError = fmt.Errorf("%s changed during archiving; try again", workspaceRelativePath)
			}
		}

		sourceFileHandle.Close()
		return fileCopyError
	})

	// Close the ZIP writer first so central-directory metadata is finalized.
	closeZipErr := archiveZIPWriter.Close()

	// Strict archive mode also syncs the temporary file to disk before publishing.
	if directoryWalkError == nil && closeZipErr == nil && requireAllEntries {
		closeZipErr = temporaryOutputFile.Sync()
	}

	// Close the underlying file and report errors in walk -> ZIP -> file order.
	closeFileErr := temporaryOutputFile.Close()
	if directoryWalkError != nil {
		return directoryWalkError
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
	return os.Rename(temporaryOutputPath, destinationZipPath)
}

// Rabindra Neupane
// copyFileToComputer saves to a sibling temporary file before atomically swapping it into place.
func copyFileToComputer(sourceInputPath string, targetDestinationPath string, sourceFileMode os.FileMode) error {
	// Open the source first; the destination is not touched if reading cannot begin.
	sourceInputFile, inputOpenError := os.Open(sourceInputPath)
	if inputOpenError != nil {
		return inputOpenError
	}
	defer sourceInputFile.Close()

	// Stage the new contents beside the destination so the final rename can be
	// performed within the same filesystem.
	destinationParentFolder := filepath.Dir(targetDestinationPath)
	temporaryStagingFile, inputOpenError := os.CreateTemp(destinationParentFolder, ".filesync-download-*")
	if inputOpenError != nil {
		return inputOpenError
	}

	temporaryStagingPath := temporaryStagingFile.Name()
	// Register cleanup for the staging path so an early return discards the temporary output.
	defer os.Remove(temporaryStagingPath)

	// Stream the bytes, preserve permission bits, and fully close the temporary
	// file before it is eligible to replace an existing destination.
	if _, streamCopyError := io.Copy(temporaryStagingFile, sourceInputFile); streamCopyError != nil {
		temporaryStagingFile.Close()
		return streamCopyError
	}
	if filePermissionError := temporaryStagingFile.Chmod(sourceFileMode.Perm()); filePermissionError != nil {
		temporaryStagingFile.Close()
		return filePermissionError
	}
	// Check for a close error here because it can surface a failure completing the output.
	if resourceCloseError := temporaryStagingFile.Close(); resourceCloseError != nil {
		return resourceCloseError
	}

	// If the destination is already present, move it aside temporarily instead of deleting it.
	// This provides a rollback copy if publishing the new file fails.
	previousFileBackup := ""
	if destinationFileStatus, fileStatusError := os.Stat(targetDestinationPath); fileStatusError == nil {
		if destinationFileStatus.IsDir() {
			return fmt.Errorf("choose a file name, not a folder")
		}

		// Set up a unique sibling name, remove the placeholder, then rename the existing
		// destination into that backup path.
		temporaryBackupFile, stagingFileCreationError := os.CreateTemp(destinationParentFolder, ".filesync-backup-*")
		if stagingFileCreationError != nil {
			return stagingFileCreationError
		}
		previousFileBackup = temporaryBackupFile.Name()
		// Check for a close error here because it can surface a failure completing the output.
		if resourceCloseError := temporaryBackupFile.Close(); resourceCloseError != nil {
			return resourceCloseError
		}
		if fileRemovalError := os.Remove(previousFileBackup); fileRemovalError != nil {
			return fileRemovalError
		}
		// Check the rename before proceeding so the caller can react if the destination was never
		// installed.
		if fileRenameError := os.Rename(targetDestinationPath, previousFileBackup); fileRenameError != nil {
			return fileRenameError
		}
		defer os.Remove(previousFileBackup)

		// Surface stat errors other than a normal missing destination.
	} else if !os.IsNotExist(fileStatusError) {
		return fileStatusError
	}

	// Publish the completed temporary file atomically. If the rename fails, restore the prior
	// destination from its backup before returning.
	if fileRenameError := os.Rename(temporaryStagingPath, targetDestinationPath); fileRenameError != nil {
		if previousFileBackup != "" {
			_ = os.Rename(previousFileBackup, targetDestinationPath)
		}
		return fileRenameError
	}

	// Success leaves the new file at destinationPath; deferred cleanup removes
	// any temporary or prior-backup paths that still exist.
	return nil
}
