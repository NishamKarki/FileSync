/////// AUTHOR : Nisham Karki
//
// Workspace import, organization, browsing, and export helpers for FileSync.
//
// The functions in this file manage user-facing operations around Synced Files:
// importing local files/folders, creating and reorganizing workspace entries,
// keeping watcher state aligned with moves, presenting workspace metadata, and
// exporting files or folders without exposing partially written output.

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
func (app *App) AddFiles() (*FileImportResult, error) {
	// Let the user select multiple source files in one dialog. The returned paths
	// remain outside FileSync until the shared import helper copies them in.
	paths, err := runtime.OpenMultipleFilesDialog(app.ctx, runtime.OpenDialogOptions{
		Title: "Select files to add to FileSync",
	})
	if err != nil {
		return nil, err
	}

	// Import into the Synced Files root; per-item failures are collected instead
	// of aborting the whole multi-file selection.
	return app.importPathsIntoFolder(paths, ""), nil
}

// AddDroppedFilesToFolder imports drag-and-dropped files or directories into a workspace subfolder.
func (app *App) AddDroppedFilesToFolder(selectedFilePaths []string, targetFolderRelPath string) *FileImportResult {
	// Drag-and-drop uses the same validated import pipeline as the picker so
	// collision handling and folder recreation stay consistent.
	return app.importPathsIntoFolder(selectedFilePaths, targetFolderRelPath)
}

// AddFolder prompts for a directory and copies its contents into Synced Files.
func (app *App) AddFolder() (*FileImportResult, error) {
	// Select one external directory; importDirectoryTree later recreates its
	// hierarchy under Synced Files rather than moving the original folder.
	chosenDir, err := runtime.OpenDirectoryDialog(app.ctx, runtime.OpenDialogOptions{
		Title: "Select a folder to add to FileSync",
	})
	if err != nil {
		return nil, err
	}

	// A blank selection means the user cancelled the dialog, not an import error.
	if chosenDir == "" {
		return &FileImportResult{Names: []string{}, Errors: []string{}}, nil
	}

	// Route folder import through the same batch helper used by files and drops.
	return app.importPathsIntoFolder([]string{chosenDir}, ""), nil
}

// CreateSyncFolder creates a subfolder inside Synced Files and attaches a filesystem watch.
func (app *App) CreateSyncFolder(relativeFolderPath string) error {
	// Workspace operations require the startup path to be initialized first.
	if app.syncFolderPath == "" {
		return fmt.Errorf("Synced Files is not ready")
	}

	// Normalize and confine the requested relative path before joining it with
	// the managed workspace root.
	cleanRel, err := validateSyncedRelativePath(relativeFolderPath)
	if err != nil {
		return fmt.Errorf("enter a valid folder name")
	}

	// MkdirAll supports nested folder creation while leaving existing parents intact.
	fullDir := filepath.Join(app.syncFolderPath, filepath.FromSlash(cleanRel))
	if err := os.MkdirAll(fullDir, 0755); err != nil {
		return fmt.Errorf("create folder %s: %w", cleanRel, err)
	}

	// Register the new directory with the watcher immediately so later file
	// changes inside it can enter the normal processing pipeline.
	if app.fileWatcher != nil {
		_ = app.fileWatcher.Add(fullDir)
	}

	// Notify the desktop only when the Wails event runtime is available.
	if app.ctx != nil && app.ctx.Value("events") != nil {
		runtime.EventsEmit(app.ctx, "file-change", "Created folder: "+cleanRel)
	}

	// Keep a persistent activity entry in addition to the transient UI event.
	app.emitSystemLog("info", "Workspace", "Created folder "+cleanRel)
	return nil
}

// DeleteSyncedFolder snapshots a workspace directory into Archive before removing it from Synced Files.
func (app *App) DeleteSyncedFolder(folderRelPath string) error {
	// Deletion is allowed only after the managed workspace has been initialized.
	if app.syncFolderPath == "" {
		return fmt.Errorf("Synced Files is not ready")
	}

	// Reject paths that do not resolve to a safe location under Synced Files.
	cleanRel, err := validateSyncedRelativePath(folderRelPath)
	if err != nil {
		return fmt.Errorf("select a valid folder name")
	}

	// Serialize archive-and-delete with file processing so watcher work cannot
	// race with the snapshot or removal of the directory tree.
	app.fileProcessingMutex.Lock()
	defer app.fileProcessingMutex.Unlock()

	// Resolve the directory through the archive path helper before touching disk.
	dirPath, err := archiveWorkspacePath(app.syncFolderPath, cleanRel)
	if err != nil {
		return err
	}

	// Confirm the target still exists and is actually a directory. A stale UI
	// selection should not archive or remove a different filesystem object.
	stat, err := os.Stat(dirPath)
	switch {
	case os.IsNotExist(err):
		return fmt.Errorf("%s is no longer in Synced Files", cleanRel)
	case err != nil:
		return err
	case !stat.IsDir():
		return fmt.Errorf("%s is not a folder", cleanRel)
	}

	// Create the archive snapshot before any destructive operation. If this
	// fails, the live folder remains in Synced Files.
	if err := app.saveFolderArchive(cleanRel, dirPath); err != nil {
		return fmt.Errorf("archive folder %s: %w", cleanRel, err)
	}

	// Suppress archive handling for every path about to disappear and detach
	// watcher registrations from directories. Otherwise the deliberate delete
	// could be mistaken for an external removal and archived a second time.
	_ = filepath.WalkDir(dirPath, func(p string, d os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return nil
		}
		suppressArchiveForPath(p)
		if app.fileWatcher != nil && d.IsDir() {
			_ = app.fileWatcher.Remove(p)
		}
		return nil
	})

	// Remove the live tree only after the archive has succeeded. If removal is
	// partial, refresh archive state and report that distinction to the caller.
	if err := os.RemoveAll(dirPath); err != nil {
		app.notifyArchiveChange("")
		return fmt.Errorf("folder %s was archived but could not be fully removed: %w", cleanRel, err)
	}

	// Refresh the archive UI and record the completed user action.
	app.notifyArchiveChange("Archived folder: " + cleanRel)
	app.emitSystemLog("info", "Archive", "Archived folder "+cleanRel)
	return nil
}

// MoveSyncedEntry relocates a workspace file or directory into targetFolderRelPath ("" for root).
func (app *App) MoveSyncedEntry(sourceRelPath string, targetFolderRelPath string) (string, error) {
	// Moves operate only inside an initialized Synced Files workspace.
	if app.syncFolderPath == "" {
		return "", fmt.Errorf("Synced Files is not ready")
	}

	// Validate the source path before resolving it on disk.
	srcRel, err := validateSyncedRelativePath(sourceRelPath)
	if err != nil {
		return "", fmt.Errorf("invalid source path")
	}

	// The empty target denotes the workspace root; non-empty targets must also
	// be validated as relative Synced Files paths.
	dstRel := ""
	if strings.TrimSpace(targetFolderRelPath) != "" {
		dstRel, err = validateSyncedRelativePath(targetFolderRelPath)
		if err != nil {
			return "", fmt.Errorf("invalid target folder")
		}
	}

	// Inspect the source before selecting a destination so folder-specific
	// safety checks and watcher rescheduling can be applied correctly.
	srcFull := filepath.Join(app.syncFolderPath, filepath.FromSlash(srcRel))
	srcStat, err := os.Stat(srcFull)
	if err != nil {
		return "", fmt.Errorf("source not found: %w", err)
	}

	// Prevent recursive moves such as placing a folder inside itself or one of
	// its descendants, which would create an invalid directory operation.
	if srcStat.IsDir() && (dstRel == srcRel || strings.HasPrefix(dstRel, srcRel+"/")) {
		return "", fmt.Errorf("cannot move a folder into itself")
	}

	// Preserve the source basename while changing only its parent directory.
	base := filepath.Base(filepath.FromSlash(srcRel))
	dstParentFull := app.syncFolderPath

	// Create a missing destination folder when the move targets a nested path.
	if dstRel != "" {
		dstParentFull = filepath.Join(app.syncFolderPath, filepath.FromSlash(dstRel))
		if err := os.MkdirAll(dstParentFull, 0755); err != nil {
			return "", fmt.Errorf("prepare target folder: %w", err)
		}
	}

	// Returning early for an identical source/destination avoids unnecessary
	// watcher churn and filesystem rename calls.
	dstFull := filepath.Join(dstParentFull, base)
	if filepath.Clean(srcFull) == filepath.Clean(dstFull) {
		return srcRel, nil
	}

	// If another item already uses the destination name, choose a numbered
	// variant rather than overwriting unrelated workspace data.
	dstFull = resolveUniqueMoveTarget(dstParentFull, base, dstFull)

	// Suppress archive reactions before the rename. Moving an entry causes the
	// watcher to observe disappearance at the old path, but that disappearance
	// is intentional and must not create an Archive copy.
	if srcStat.IsDir() {
		_ = filepath.WalkDir(srcFull, func(p string, _ os.DirEntry, walkErr error) error {
			if walkErr == nil {
				suppressArchiveForPath(p)
			}
			return nil
		})
	} else {
		suppressArchiveForPath(srcFull)
	}

	// Perform the filesystem rename only after validation and suppression setup.
	if err := os.Rename(srcFull, dstFull); err != nil {
		return "", fmt.Errorf("move %s: %w", srcRel, err)
	}

	// Convert the final location back to the slash-normalized relative form used
	// by the frontend and FileSync metadata.
	movedRel, err := filepath.Rel(app.syncFolderPath, dstFull)
	if err != nil {
		return "", err
	}

	movedSlash := filepath.ToSlash(movedRel)

	// Reattach watches and schedule processing at the new path so metadata and
	// chunk state catch up with the move.
	app.rescheduleMovedEntry(dstFull, srcStat.IsDir())

	// Broadcast the visible workspace change and persist it in the activity log.
	if app.ctx != nil && app.ctx.Value("events") != nil {
		runtime.EventsEmit(app.ctx, "file-change", fmt.Sprintf("Moved %s to %s", srcRel, movedSlash))
	}

	app.emitSystemLog("info", "Workspace", fmt.Sprintf("Moved %s -> %s", srcRel, movedSlash))
	return movedSlash, nil
}

// RenameSyncedEntry renames a file or folder within its current directory inside Synced Files.
func (app *App) RenameSyncedEntry(relPath string, newName string) (string, error) {
	// Renaming requires an initialized workspace.
	if app.syncFolderPath == "" {
		return "", fmt.Errorf("Synced Files is not ready")
	}

	// Validate the current path so the operation cannot escape Synced Files.
	srcRel, err := validateSyncedRelativePath(relPath)
	if err != nil {
		return "", fmt.Errorf("invalid source path")
	}

	// Reject empty names, traversal tokens, path separators, and characters that
	// are invalid in common desktop filesystems.
	trimmed := strings.TrimSpace(newName)
	if trimmed == "" || trimmed == "." || trimmed == ".." || strings.ContainsAny(trimmed, `<>:"/\|?*`) {
		return "", fmt.Errorf("invalid file or folder name")
	}

	// Stat the current entry to determine whether extension preservation and
	// recursive watcher handling are needed.
	srcFull := filepath.Join(app.syncFolderPath, filepath.FromSlash(srcRel))
	srcStat, err := os.Stat(srcFull)
	if err != nil {
		return "", fmt.Errorf("source not found: %w", err)
	}

	// For regular files, preserve the original extension when the user enters
	// only a new stem. This avoids accidentally changing the file type.
	if !srcStat.IsDir() {
		if origExt := filepath.Ext(srcRel); origExt != "" && !strings.HasSuffix(strings.ToLower(trimmed), strings.ToLower(origExt)) {
			trimmed += origExt
		}
	}

	// Renames stay within the current parent directory.
	parentDir := filepath.Dir(srcFull)
	dstFull := filepath.Join(parentDir, trimmed)
	if filepath.Clean(srcFull) == filepath.Clean(dstFull) {
		return srcRel, nil
	}

	// Refuse to overwrite another entry. Equal-fold handling allows case-only
	// renames on filesystems where the source and destination refer to one item.
	if _, statErr := os.Stat(dstFull); statErr == nil && !strings.EqualFold(srcFull, dstFull) {
		return "", fmt.Errorf("an item named %q already exists", trimmed)
	}

	// Suppress the old path before renaming so FileSync does not interpret the
	// watcher removal event as a user deletion that needs archiving.
	if srcStat.IsDir() {
		_ = filepath.WalkDir(srcFull, func(p string, _ os.DirEntry, walkErr error) error {
			if walkErr == nil {
				suppressArchiveForPath(p)
			}
			return nil
		})
	} else {
		suppressArchiveForPath(srcFull)
	}

	// Apply the rename after all path and collision checks have passed.
	if err := os.Rename(srcFull, dstFull); err != nil {
		return "", fmt.Errorf("rename %s: %w", srcRel, err)
	}

	// Normalize the new relative path for UI and metadata use.
	renamedRel, err := filepath.Rel(app.syncFolderPath, dstFull)
	if err != nil {
		return "", err
	}

	renamedSlash := filepath.ToSlash(renamedRel)

	// Re-register watchers or schedule file processing at the renamed location.
	app.rescheduleMovedEntry(dstFull, srcStat.IsDir())

	// Notify the desktop and log the completed rename.
	if app.ctx != nil && app.ctx.Value("events") != nil {
		runtime.EventsEmit(app.ctx, "file-change", fmt.Sprintf("Renamed %s to %s", srcRel, renamedSlash))
	}

	app.emitSystemLog("info", "Workspace", fmt.Sprintf("Renamed %s -> %s", srcRel, renamedSlash))
	return renamedSlash, nil
}

// resolveUniqueMoveTarget returns the requested destination when available,
// otherwise it searches numbered filename variants until it finds a free path.
// This keeps MoveSyncedEntry non-destructive when the destination already contains
// another item with the same basename.
func resolveUniqueMoveTarget(parentDir, baseName, initialDest string) string {
	// Prefer the original destination when nothing already occupies it.
	if _, err := os.Stat(initialDest); err != nil {
		return initialDest
	}

	// Insert numeric suffixes before the extension so names remain recognizable
	// and retain their original file type.
	ext := filepath.Ext(baseName)
	stem := strings.TrimSuffix(baseName, ext)
	for seq := 1; ; seq++ {
		candidate := filepath.Join(parentDir, fmt.Sprintf("%s (%d)%s", stem, seq, ext))
		if _, err := os.Stat(candidate); os.IsNotExist(err) {
			return candidate
		}
	}
}

// rescheduleMovedEntry reconnects watcher/processing state after a workspace move or rename.
// Files can be processed directly, while directories must be walked so every new
// subdirectory is watched and every regular file is scheduled at its new path.
func (app *App) rescheduleMovedEntry(destFull string, isDir bool) {
	// A single file needs no recursive watcher setup.
	if !isDir {
		app.ScheduleFileProcessing(destFull)
		return
	}

	// Walk a moved directory because watcher registrations are path-based and the
	// old directory paths are no longer useful after os.Rename.
	_ = filepath.WalkDir(destFull, func(p string, d os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return nil
		}

		// Reattach directory watches and queue regular files for the normal
		// metadata/chunk processing pipeline.
		switch {
		case d.IsDir() && app.fileWatcher != nil:
			_ = app.fileWatcher.Add(p)
		case d.Type().IsRegular():
			app.ScheduleFileProcessing(p)
		}
		return nil
	})
}

// importPathsIntoFolder copies external files and folders into targetFolderRelPath inside Synced Files.
func (app *App) importPathsIntoFolder(selectedPaths []string, targetFolderRelPath string) *FileImportResult {
	// Return successes and failures together so one bad selection does not hide
	// files that were imported successfully.
	outcome := &FileImportResult{Names: []string{}, Errors: []string{}}

	// Track returned workspace paths to avoid duplicate names in the UI result.
	visited := make(map[string]bool)

	// Imports default to the workspace root unless the caller supplied a
	// validated subfolder destination.
	destRoot := app.syncFolderPath
	if strings.TrimSpace(targetFolderRelPath) != "" {
		cleanTarget, err := validateSyncedRelativePath(targetFolderRelPath)
		if err != nil {
			outcome.Errors = append(outcome.Errors, "Invalid target folder")
			return outcome
		}

		// Ensure the chosen workspace subfolder exists before processing selections.
		destRoot = filepath.Join(app.syncFolderPath, filepath.FromSlash(cleanTarget))
		if err := os.MkdirAll(destRoot, 0755); err != nil {
			outcome.Errors = append(outcome.Errors, "Could not prepare target folder")
			return outcome
		}
	}

	// Process each selection independently so batch import can continue after
	// a missing, inaccessible, or unsupported item.
	for _, srcPath := range selectedPaths {
		stat, err := os.Stat(srcPath)
		if err != nil {
			outcome.Errors = append(outcome.Errors, "Could not import "+filepath.Base(srcPath))
			continue
		}

		// Directories are mirrored recursively; the helper also attaches watches
		// to recreated subdirectories as it walks the source tree.
		if stat.IsDir() {
			dirRel, files, dirErr := app.importDirectoryTree(srcPath, destRoot)
			if dirErr != nil {
				outcome.Errors = append(outcome.Errors, fmt.Sprintf("Could not import folder %s: %v", filepath.Base(srcPath), dirErr))
			}

			// Report the top-level imported folder once, while still marking the
			// files returned by the recursive helper as already visited.
			if dirRel != "" && !visited[dirRel] {
				outcome.Names = append(outcome.Names, dirRel)
				visited[dirRel] = true
			}
			for _, f := range files {
				visited[f] = true
			}
			continue
		}

		// Ignore special filesystem objects because FileSync imports only normal
		// files and directories into its managed workspace.
		if !stat.Mode().IsRegular() {
			outcome.Errors = append(outcome.Errors, "Could not import "+filepath.Base(srcPath))
			continue
		}

		// Single files use collision-aware copying so an unrelated existing file
		// is never overwritten by an import.
		rel := app.addSelectedFileToDir(srcPath, destRoot)
		if rel == "" {
			outcome.Errors = append(outcome.Errors, "Could not import "+filepath.Base(srcPath))
		} else if !visited[rel] {
			outcome.Names = append(outcome.Names, rel)
			visited[rel] = true
		}
	}

	// Record one summary event for the batch. Any per-item failure raises the
	// severity to warn while retaining successful imports.
	if len(selectedPaths) > 0 {
		severity := "info"
		if len(outcome.Errors) > 0 {
			severity = "warn"
		}
		app.emitSystemLog(severity, "Workspace", fmt.Sprintf("Imported %d item(s) into Synced Files", len(outcome.Names)))
	}

	return outcome
}

// importDirectoryTree mirrors an external directory hierarchy into destParent.
func (app *App) importDirectoryTree(sourceDir string, destParent string) (string, []string, error) {
	// Recreate the selected folder under the requested workspace parent using
	// the source directory's basename.
	dirName := filepath.Base(sourceDir)
	destDir := filepath.Join(destParent, dirName)
	if err := os.MkdirAll(destDir, 0755); err != nil {
		return "", nil, err
	}

	// Watch the new root immediately so changes made during/after import are seen.
	if app.fileWatcher != nil {
		_ = app.fileWatcher.Add(destDir)
	}

	// Keep the successfully copied workspace file paths for the batch result.
	copied := make([]string, 0)

	// Walk the external tree and recreate its relative hierarchy under destDir.
	walkErr := filepath.WalkDir(sourceDir, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}

		// Compute each entry's path relative to the selected source root so the
		// same directory structure can be reproduced inside Synced Files.
		rel, relErr := filepath.Rel(sourceDir, p)
		if relErr != nil || rel == "." {
			return relErr
		}

		// Directory entries are created and watched; regular files are copied by
		// the same collision-aware helper used for individual imports.
		target := filepath.Join(destDir, rel)
		if d.IsDir() {
			if mkErr := os.MkdirAll(target, 0755); mkErr != nil {
				return mkErr
			}
			if app.fileWatcher != nil {
				_ = app.fileWatcher.Add(target)
			}
			return nil
		}

		// Skip symlinks and other special entries rather than importing objects
		// whose behavior would not match a normal synchronized file.
		if !d.Type().IsRegular() {
			return nil
		}

		if relPath := app.addSelectedFileToDir(p, filepath.Dir(target)); relPath != "" {
			copied = append(copied, relPath)
		}
		return nil
	})

	// Return the imported directory using FileSync's slash-normalized workspace
	// path. File-level successes are preserved even if the walk later failed.
	relDir, relErr := filepath.Rel(app.syncFolderPath, destDir)
	if relErr != nil {
		return dirName, copied, walkErr
	}

	return filepath.ToSlash(relDir), copied, walkErr
}

// addSelectedFileToDir copies a single file into targetDir using a non-colliding filename.
func (app *App) addSelectedFileToDir(sourcePath string, targetDir string) string {
	// Ensure the destination directory exists before resolving a filename.
	if err := os.MkdirAll(targetDir, 0755); err != nil {
		return ""
	}

	// Reuse an identical existing file when possible; otherwise the helper
	// returns an unused numbered path so unrelated data is not overwritten.
	destPath, alreadySynced := GetAvailableFilePath(sourcePath, targetDir)
	if !alreadySynced {
		// Open the external source only when a copy is actually required.
		src, err := os.Open(sourcePath)
		if err != nil {
			return ""
		}
		defer src.Close()

		// Create the selected destination and stream bytes instead of loading the
		// entire source file into memory.
		dst, err := os.Create(destPath)
		if err != nil {
			return ""
		}
		defer dst.Close()

		// Treat either a copy failure or final close/flush failure as incomplete;
		// remove the partial destination so it is never presented as a valid import.
		_, copyErr := io.Copy(dst, src)
		closeErr := dst.Close()
		if copyErr != nil || closeErr != nil {
			os.Remove(destPath)
			return ""
		}
	}

	// Convert the copied/reused destination back to a workspace-relative path for
	// display and later FileSync operations.
	rel, err := filepath.Rel(app.syncFolderPath, destPath)
	if err != nil {
		return filepath.Base(destPath)
	}

	return filepath.ToSlash(rel)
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

// lastSyncChunkSizes collects each file's most recent synced chunk size from SQLite,
// falling back to historical sync metrics or multi-chunk cache files when absent.
func (app *App) lastSyncChunkSizes() map[string]int64 {
	// Build one lookup keyed by slash-normalized workspace file IDs.
	chunkSizes := make(map[string]int64)

	// Historical metrics provide a useful fallback for older records that may
	// not yet have last_sync_chunk_size stored in the files table.
	if metrics, err := app.GetSyncMetrics(); err == nil {
		for _, record := range metrics {
			if record.Outcome == "synced" && record.ChunkSizeBytes > 0 {
				chunkSizes[filepath.ToSlash(record.File)] = record.ChunkSizeBytes
			}
		}
	}

	// Prefer current metadata from SQLite when available. Database values are
	// applied after metrics so they overwrite older historical observations.
	if app.db != nil {
		if rows, err := app.db.Query("SELECT id, COALESCE(last_sync_chunk_size, 0) FROM files"); err == nil {
			defer rows.Close()

			// Ignore invalid/zero sizes; only a positive recorded chunk size is useful.
			for rows.Next() {
				var fileID string
				var chunkSize int64
				if scanErr := rows.Scan(&fileID, &chunkSize); scanErr == nil && chunkSize > 0 {
					chunkSizes[fileID] = chunkSize
				}
			}
			_ = rows.Err()
		}
	}

	// Callers may still infer a size from cached chunks when no entry exists here.
	return chunkSizes
}

// inferredCachedChunkSize returns chunk_0 size when at least two cached chunks exist for relSlash.
func (app *App) inferredCachedChunkSize(relSlash string) int64 {
	// Without a chunk-storage root there is no cache from which to infer a size.
	if app.chunkStoragePath == "" {
		return 0
	}

	// Require chunk_1 to exist before treating chunk_0 length as the configured
	// chunk size. A one-chunk file may be shorter than the actual setting.
	chunkDir := filepath.Join(app.chunkStoragePath, filepath.FromSlash(relSlash))
	if _, err := os.Stat(filepath.Join(chunkDir, "chunk_1.chunk")); err != nil {
		return 0
	}

	// For a multi-chunk fixed-size file, chunk_0 is a full block and therefore
	// reveals the chunk size used for that cached snapshot.
	info, err := os.Stat(filepath.Join(chunkDir, "chunk_0.chunk"))
	if err != nil {
		return 0
	}

	return info.Size()
}

// Rabindra Neupane
// ListSyncedFiles enumerates directories and regular files under Synced Files with rolled-up folder sizes.
func (app *App) ListSyncedFiles() ([]SyncedFile, error) {
	// The listing is unavailable until the workspace root has been established.
	if app.syncFolderPath == "" {
		return nil, fmt.Errorf("Synced Files is not ready")
	}

	// Preload known chunk sizes once instead of querying metadata for every file.
	chunkSizes := app.lastSyncChunkSizes()

	// dirBytes accumulates descendant file sizes so directory entries can display
	// rolled-up totals even though directories themselves report no useful size.
	entries := make([]SyncedFile, 0)
	dirBytes := make(map[string]int64)

	// Walk the complete workspace so nested files and folders can be shown in one
	// slash-normalized list.
	walkErr := filepath.WalkDir(app.syncFolderPath, func(p string, d os.DirEntry, err error) error {
		// Entries can disappear while a live workspace is being enumerated; ignore
		// that race but surface other filesystem failures.
		if err != nil {
			if os.IsNotExist(err) {
				return nil
			}
			return err
		}

		// Skip the workspace root itself and ignore special non-regular entries.
		if p == app.syncFolderPath || (!d.IsDir() && !d.Type().IsRegular()) {
			return nil
		}

		// Store relative paths because absolute machine paths should not leak into
		// the frontend's workspace model.
		rel, relErr := filepath.Rel(app.syncFolderPath, p)
		if relErr != nil || rel == "." {
			return relErr
		}

		// Read fresh metadata for size and modification time. A file removed between
		// WalkDir and Info is skipped as another benign live-workspace race.
		stat, statErr := d.Info()
		if os.IsNotExist(statErr) {
			return nil
		}
		if statErr != nil {
			return statErr
		}

		// Normalize path separators so UI keys remain stable across operating systems.
		relSlash := filepath.ToSlash(rel)
		size := stat.Size()

		// Regular-file bytes are added to every ancestor directory so folder sizes
		// represent the total contents of each subtree.
		if d.IsDir() {
			size = 0
		} else {
			for anc := relSlash; ; {
				pos := strings.LastIndex(anc, "/")
				if pos <= 0 {
					break
				}
				anc = anc[:pos]
				dirBytes[anc] += size
			}
		}

		// Display the chunk size used by the most recent sync when known. For older
		// data, infer it from a multi-chunk local cache.
		var lastSyncChunkSize int64
		if !d.IsDir() {
			lastSyncChunkSize = chunkSizes[relSlash]
			if lastSyncChunkSize <= 0 {
				lastSyncChunkSize = app.inferredCachedChunkSize(relSlash)
			}
		}

		// Add the entry now; directory sizes are filled in after the full walk has
		// accumulated all descendant file bytes.
		entries = append(entries, SyncedFile{
			Name:              relSlash,
			Size:              size,
			Modified:          stat.ModTime().UTC().Format(time.RFC3339Nano),
			IsDir:             d.IsDir(),
			LastSyncChunkSize: lastSyncChunkSize,
		})
		return nil
	})

	// Fail the listing only for walk errors that were not safely ignored above.
	if walkErr != nil {
		return nil, fmt.Errorf("read Synced Files: %w", walkErr)
	}

	// Replace each directory's temporary zero size with its rolled-up byte total.
	for idx := range entries {
		if entries[idx].IsDir {
			entries[idx].Size = dirBytes[entries[idx].Name]
		}
	}

	// Present folders before files, then sort names case-insensitively for a
	// predictable file-browser style order.
	sort.Slice(entries, func(i, j int) bool {
		if entries[i].IsDir != entries[j].IsDir {
			return entries[i].IsDir
		}
		return strings.ToLower(entries[i].Name) < strings.ToLower(entries[j].Name)
	})

	return entries, nil
}

// Rabindra Neupane
// folderLaunchCommand resolves the platform file explorer executable and arguments.
func folderLaunchCommand(goos string, folderPath string) (string, []string, error) {
	// Use the native shell opener for each supported desktop platform.
	switch goos {
	case "windows":
		return "explorer.exe", []string{folderPath}, nil
	case "darwin":
		return "open", []string{folderPath}, nil
	case "linux":
		return "xdg-open", []string{folderPath}, nil
	default:
		return "", nil, fmt.Errorf("opening folders is not supported on %s", goos)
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
func calculateDirectoryBytes(dirPath string) int64 {
	var sum int64

	// Walk recursively and ignore directory entries themselves; only file sizes
	// contribute to the byte total.
	_ = filepath.WalkDir(dirPath, func(_ string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}

		// If metadata for one entry cannot be read, leave it out rather than failing
		// the entire Settings overview.
		if stat, statErr := d.Info(); statErr == nil {
			sum += stat.Size()
		}
		return nil
	})

	return sum
}

// workspaceFolderList resolves the six directories managed by FileSync.
// It centralizes their keys and paths so Settings and folder-opening actions use
// the same workspace layout.
func (app *App) workspaceFolderList() ([]WorkspaceFolderInfo, error) {
	// Synced Files anchors the rest of the workspace layout.
	if app.syncFolderPath == "" {
		return nil, fmt.Errorf("Synced Files is not ready")
	}

	// Derive sibling directories from the Synced Files parent, while honoring
	// explicit reconstructed/chunk paths already configured on the App.
	root := filepath.Dir(app.syncFolderPath)
	rebuilt := app.reconstructedFilesPath
	if rebuilt == "" {
		rebuilt = filepath.Join(root, "Reconstructed Files")
	}

	chunks := app.chunkStoragePath
	if chunks == "" {
		chunks = filepath.Join(root, "File Chunks")
	}

	// Keep stable keys for frontend commands and human-readable labels for Settings.
	return []WorkspaceFolderInfo{
		{Key: "synced", Label: "Synced Files", Path: app.syncFolderPath},
		{Key: "reconstructed", Label: "Reconstructed Files", Path: rebuilt},
		{Key: "conflict", Label: "Synced Files Conflict", Path: filepath.Join(root, "Synced Files Conflict")},
		{Key: "logs", Label: "Performance Logs", Path: filepath.Join(root, "Performance Logs")},
		{Key: "archive", Label: "Archive", Path: app.archiveFolderPath()},
		{Key: "chunks", Label: "File Chunks", Path: chunks},
	}, nil
}

// GetWorkspaceFolders returns all six managed directories with their current byte totals.
func (app *App) GetWorkspaceFolders() ([]WorkspaceFolderInfo, error) {
	// Resolve the canonical managed paths first.
	list, err := app.workspaceFolderList()
	if err != nil {
		return nil, err
	}

	// Calculate sizes on demand so the Settings page reflects current disk usage.
	for idx := range list {
		list[idx].SizeBytes = calculateDirectoryBytes(list[idx].Path)
	}

	return list, nil
}

// OpenWorkspaceFolder opens a known FileSync directory in the host file browser.
func (app *App) OpenWorkspaceFolder(folderKey string) error {
	// Resolve only known managed folders; arbitrary filesystem paths are not
	// accepted from the frontend.
	list, err := app.workspaceFolderList()
	if err != nil {
		return err
	}

	// Match the stable key supplied by the UI to one canonical workspace entry.
	var chosen *WorkspaceFolderInfo
	for idx := range list {
		if list[idx].Key == folderKey {
			chosen = &list[idx]
			break
		}
	}

	// Reject unknown keys rather than passing untrusted paths to the OS launcher.
	if chosen == nil {
		return fmt.Errorf("unknown folder key: %s", folderKey)
	}

	// Create a managed folder if it has not been used yet so opening it is reliable.
	if err := os.MkdirAll(chosen.Path, 0755); err != nil {
		return fmt.Errorf("prepare %s folder: %w", chosen.Label, err)
	}

	// Translate the platform into the appropriate native file-browser command.
	bin, args, err := folderLaunchCommand(goruntime.GOOS, chosen.Path)
	if err != nil {
		return err
	}

	// Start asynchronously; FileSync does not need to wait for the external
	// file manager process to exit.
	if err := exec.Command(bin, args...).Start(); err != nil {
		return fmt.Errorf("open %s folder: %w", chosen.Label, err)
	}

	return nil
}

// Rabindra Neupane
// OpenSyncedFilesFolder opens Synced Files in the native file manager.
func (app *App) OpenSyncedFilesFolder() error {
	return app.OpenWorkspaceFolder("synced")
}

// OpenSyncedFile launches a regular file inside Synced Files using the host OS default application.
func (app *App) OpenSyncedFile(fileName string) error {
	// Opening is unavailable until Synced Files has been initialized.
	if app.syncFolderPath == "" {
		return fmt.Errorf("Synced Files is not ready")
	}

	// Validate and confine the relative path before launching anything externally.
	cleanRel, err := validateSyncedRelativePath(fileName)
	if err != nil {
		return fmt.Errorf("select a valid file name")
	}

	// Confirm the target exists and is a file rather than a directory.
	fullPath := filepath.Join(app.syncFolderPath, filepath.FromSlash(cleanRel))
	stat, err := os.Stat(fullPath)
	if err != nil {
		return fmt.Errorf("open %s: %w", cleanRel, err)
	}
	if stat.IsDir() {
		return fmt.Errorf("%s is a folder", cleanRel)
	}

	// Reuse the platform launcher so the host OS opens the file with its default app.
	bin, args, err := folderLaunchCommand(goruntime.GOOS, fullPath)
	if err != nil {
		return err
	}

	if err := exec.Command(bin, args...).Start(); err != nil {
		return fmt.Errorf("open %s: %w", cleanRel, err)
	}

	return nil
}

// SaveSyncedFileToComputer exports a workspace file or zipped folder to a user-selected path.
func (app *App) SaveSyncedFileToComputer(fileName string) (string, error) {
	// Validate the requested workspace path before constructing the source location.
	cleanRel, err := validateSyncedRelativePath(fileName)
	if err != nil {
		return "", fmt.Errorf("select a valid file or folder name")
	}

	// Export requires both the workspace and Wails dialog context to be ready.
	if app.syncFolderPath == "" || app.ctx == nil {
		return "", fmt.Errorf("Synced Files is not ready")
	}

	// Inspect the source and permit only normal files or directories.
	srcPath := filepath.Join(app.syncFolderPath, filepath.FromSlash(cleanRel))
	srcStat, err := os.Stat(srcPath)
	if err != nil {
		return "", fmt.Errorf("read synced item: %w", err)
	}
	isDir := srcStat.IsDir()
	if !isDir && !srcStat.Mode().IsRegular() {
		return "", fmt.Errorf("%s is not a regular file or folder", cleanRel)
	}

	// Prefer the user's Downloads directory as a convenient default when it exists.
	defaultDir := ""
	if home, homeErr := os.UserHomeDir(); homeErr == nil {
		dl := filepath.Join(home, "Downloads")
		if dlStat, dlErr := os.Stat(dl); dlErr == nil && dlStat.IsDir() {
			defaultDir = dl
		}
	}

	// Configure the save dialog differently for files and folders. Directories
	// are exported as ZIP archives because a save dialog selects one destination file.
	base := filepath.Base(srcPath)
	opts := runtime.SaveDialogOptions{
		Title:            "Save FileSync file to computer",
		DefaultDirectory: defaultDir,
		DefaultFilename:  base,
	}
	if isDir {
		opts.Title = "Save FileSync folder as ZIP"
		opts.DefaultFilename = base + ".zip"
		opts.Filters = []runtime.FileFilter{{DisplayName: "ZIP Archive (*.zip)", Pattern: "*.zip"}}
	}

	// Let the user choose the final destination; an empty path is a normal cancel.
	destPath, err := runtime.SaveFileDialog(app.ctx, opts)
	if err != nil {
		return "", fmt.Errorf("choose save location: %w", err)
	}
	if destPath == "" {
		return "", nil
	}

	// Ensure folder exports retain a .zip extension even if the user omitted it.
	if isDir && !strings.EqualFold(filepath.Ext(destPath), ".zip") {
		destPath += ".zip"
	}

	// Refuse an export destination that resolves to the exact source path. This
	// avoids replacing a live Synced Files item with its own exported output.
	absSrc, srcAbsErr := filepath.Abs(srcPath)
	absDst, dstAbsErr := filepath.Abs(destPath)
	if srcAbsErr == nil && dstAbsErr == nil && filepath.Clean(absSrc) == filepath.Clean(absDst) {
		return "", fmt.Errorf("choose a folder outside Synced Files")
	}

	// Serialize the final read/export with other file processing so the source
	// remains stable while its bytes are being copied or archived.
	app.fileProcessingMutex.Lock()
	defer app.fileProcessingMutex.Unlock()

	// Folders are packaged as ZIPs; regular files use an atomic temporary-copy path.
	if isDir {
		if err := writeFolderZipToComputer(srcPath, destPath, false); err != nil {
			return "", err
		}
		app.emitSystemLog("info", "Workspace", "Downloaded folder "+cleanRel+" as ZIP")
		return destPath, nil
	}

	if err := copyFileToComputer(srcPath, destPath, srcStat.Mode()); err != nil {
		return "", err
	}

	app.emitSystemLog("info", "Workspace", "Downloaded "+cleanRel+" to the computer")
	return destPath, nil
}

// writeFolderZipToComputer writes a complete ZIP before publishing it.
func writeFolderZipToComputer(sourceDir string, destinationZipPath string, requireAllEntries bool) error {
	// Stage in the destination directory so the final rename stays on the same
	// filesystem and can publish the completed archive atomically.
	destinationDirectory := filepath.Dir(destinationZipPath)

	// Stage the ZIP in a temporary file before exposing the download.
	temporaryFile, temporaryFileError := os.CreateTemp(destinationDirectory, ".filesync-zip-*")
	if temporaryFileError != nil {
		return temporaryFileError
	}

	temporaryPath := temporaryFile.Name()
	defer os.Remove(temporaryPath)

	// Keep the selected directory as the ZIP's top-level folder rather than
	// flattening all descendants into the archive root.
	zipWriter := zip.NewWriter(temporaryFile)
	rootName := filepath.Base(sourceDir)

	// Walk every entry and translate platform-specific paths into slash-based
	// ZIP entry names.
	walkErr := filepath.WalkDir(sourceDir, func(walkPath string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}

		// Preserve the directory hierarchy relative to sourceDir.
		relPath, relErr := filepath.Rel(sourceDir, walkPath)
		if relErr != nil {
			return relErr
		}

		zipEntryName := rootName
		if relPath != "." {
			zipEntryName = filepath.ToSlash(filepath.Join(rootName, relPath))
		}

		// Emit explicit directory entries so empty folders survive the export.
		if entry.IsDir() {
			_, headerErr := zipWriter.Create(zipEntryName + "/")
			return headerErr
		}

		if !entry.Type().IsRegular() {
			// Reject entries the archive cannot restore before removing the folder.
			if requireAllEntries {
				return fmt.Errorf("unsupported folder entry %s", relPath)
			}
			return nil
		}

		// Capture metadata before copying; strict archive mode later compares it
		// again to detect files that changed during the snapshot.
		info, infoErr := entry.Info()
		if infoErr != nil {
			return infoErr
		}

		// Build a ZIP header from the source metadata and use deflate compression.
		header, headerErr := zip.FileInfoHeader(info)
		if headerErr != nil {
			return headerErr
		}
		header.Name = zipEntryName
		header.Method = zip.Deflate

		entryWriter, createErr := zipWriter.CreateHeader(header)
		if createErr != nil {
			return createErr
		}

		// Stream each regular file directly into its ZIP entry.
		sourceFile, openErr := os.Open(walkPath)
		if openErr != nil {
			return openErr
		}

		// In strict mode (used for archival safety), verify the source remained
		// unchanged in both size and modification time while it was being copied.
		copiedBytes, copyErr := io.Copy(entryWriter, sourceFile)
		if copyErr == nil && requireAllEntries {
			// Keep the original folder if a file changed while the ZIP was being written.
			latestInfo, statErr := sourceFile.Stat()
			if statErr != nil {
				copyErr = statErr
			} else if copiedBytes != info.Size() || latestInfo.Size() != info.Size() || !latestInfo.ModTime().Equal(info.ModTime()) {
				copyErr = fmt.Errorf("%s changed during archiving; try again", relPath)
			}
		}

		sourceFile.Close()
		return copyErr
	})

	// Close the ZIP writer first so central-directory metadata is finalized.
	closeZipErr := zipWriter.Close()

	// Strict archive mode also syncs the temporary file to disk before publishing.
	if walkErr == nil && closeZipErr == nil && requireAllEntries {
		closeZipErr = temporaryFile.Sync()
	}

	// Close the underlying file and report errors in walk -> ZIP -> file order.
	closeFileErr := temporaryFile.Close()
	if walkErr != nil {
		return walkErr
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
	return os.Rename(temporaryPath, destinationZipPath)
}

// Rabindra Neupane
// copyFileToComputer writes to a sibling temporary file before atomically swapping it into place.
func copyFileToComputer(sourcePath string, destinationPath string, sourceMode os.FileMode) error {
	// Open the source first; the destination is not touched if reading cannot begin.
	src, err := os.Open(sourcePath)
	if err != nil {
		return err
	}
	defer src.Close()

	// Stage the new contents beside the destination so the final rename can be
	// performed within the same filesystem.
	dstDir := filepath.Dir(destinationPath)
	tmpFile, err := os.CreateTemp(dstDir, ".filesync-download-*")
	if err != nil {
		return err
	}

	tmpPath := tmpFile.Name()
	defer os.Remove(tmpPath)

	// Stream the bytes, preserve permission bits, and fully close the temporary
	// file before it is eligible to replace an existing destination.
	if _, err := io.Copy(tmpFile, src); err != nil {
		tmpFile.Close()
		return err
	}
	if err := tmpFile.Chmod(sourceMode.Perm()); err != nil {
		tmpFile.Close()
		return err
	}
	if err := tmpFile.Close(); err != nil {
		return err
	}

	// If the destination already exists, move it aside temporarily instead of
	// deleting it. This provides a rollback copy if publishing the new file fails.
	priorBackup := ""
	if dstStat, statErr := os.Stat(destinationPath); statErr == nil {
		if dstStat.IsDir() {
			return fmt.Errorf("choose a file name, not a folder")
		}

		// Create a unique sibling name, remove the placeholder, then rename the
		// existing destination into that backup path.
		backupTmp, err := os.CreateTemp(dstDir, ".filesync-backup-*")
		if err != nil {
			return err
		}
		priorBackup = backupTmp.Name()
		if err := backupTmp.Close(); err != nil {
			return err
		}
		if err := os.Remove(priorBackup); err != nil {
			return err
		}
		if err := os.Rename(destinationPath, priorBackup); err != nil {
			return err
		}
		defer os.Remove(priorBackup)

		// Surface stat errors other than a normal missing destination.
	} else if !os.IsNotExist(statErr) {
		return statErr
	}

	// Publish the completed temporary file atomically. If the rename fails,
	// restore the previous destination from its backup before returning.
	if err := os.Rename(tmpPath, destinationPath); err != nil {
		if priorBackup != "" {
			_ = os.Rename(priorBackup, destinationPath)
		}
		return err
	}

	// Success leaves the new file at destinationPath; deferred cleanup removes
	// any temporary or prior-backup paths that still exist.
	return nil
}
