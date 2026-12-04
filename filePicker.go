/////// AUTHOR : Nisham Karki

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
	paths, err := runtime.OpenMultipleFilesDialog(app.ctx, runtime.OpenDialogOptions{
		Title: "Select files to add to FileSync",
	})
	if err != nil {
		return nil, err
	}
	return app.importPathsIntoFolder(paths, ""), nil
}

// AddDroppedFilesToFolder imports drag-and-dropped files or directories into a workspace subfolder.
func (app *App) AddDroppedFilesToFolder(selectedFilePaths []string, targetFolderRelPath string) *FileImportResult {
	return app.importPathsIntoFolder(selectedFilePaths, targetFolderRelPath)
}

// AddFolder prompts for a directory and copies its contents into Synced Files.
func (app *App) AddFolder() (*FileImportResult, error) {
	chosenDir, err := runtime.OpenDirectoryDialog(app.ctx, runtime.OpenDialogOptions{
		Title: "Select a folder to add to FileSync",
	})
	if err != nil {
		return nil, err
	}
	if chosenDir == "" {
		return &FileImportResult{Names: []string{}, Errors: []string{}}, nil
	}
	return app.importPathsIntoFolder([]string{chosenDir}, ""), nil
}

// CreateSyncFolder creates a subfolder inside Synced Files and attaches a filesystem watch.
func (app *App) CreateSyncFolder(relativeFolderPath string) error {
	if app.syncFolderPath == "" {
		return fmt.Errorf("Synced Files is not ready")
	}
	cleanRel, err := validateSyncedRelativePath(relativeFolderPath)
	if err != nil {
		return fmt.Errorf("enter a valid folder name")
	}
	fullDir := filepath.Join(app.syncFolderPath, filepath.FromSlash(cleanRel))
	if err := os.MkdirAll(fullDir, 0755); err != nil {
		return fmt.Errorf("create folder %s: %w", cleanRel, err)
	}
	if app.fileWatcher != nil {
		_ = app.fileWatcher.Add(fullDir)
	}
	if app.ctx != nil && app.ctx.Value("events") != nil {
		runtime.EventsEmit(app.ctx, "file-change", "Created folder: "+cleanRel)
	}
	app.emitSystemLog("info", "Workspace", "Created folder "+cleanRel)
	return nil
}

// DeleteSyncedFolder snapshots a workspace directory into Archive before removing it from Synced Files.
func (app *App) DeleteSyncedFolder(folderRelPath string) error {
	if app.syncFolderPath == "" {
		return fmt.Errorf("Synced Files is not ready")
	}
	cleanRel, err := validateSyncedRelativePath(folderRelPath)
	if err != nil {
		return fmt.Errorf("select a valid folder name")
	}

	app.fileProcessingMutex.Lock()
	defer app.fileProcessingMutex.Unlock()

	dirPath, err := archiveWorkspacePath(app.syncFolderPath, cleanRel)
	if err != nil {
		return err
	}
	stat, err := os.Stat(dirPath)
	switch {
	case os.IsNotExist(err):
		return fmt.Errorf("%s is no longer in Synced Files", cleanRel)
	case err != nil:
		return err
	case !stat.IsDir():
		return fmt.Errorf("%s is not a folder", cleanRel)
	}

	if err := app.saveFolderArchive(cleanRel, dirPath); err != nil {
		return fmt.Errorf("archive folder %s: %w", cleanRel, err)
	}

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
	if err := os.RemoveAll(dirPath); err != nil {
		app.notifyArchiveChange("")
		return fmt.Errorf("folder %s was archived but could not be fully removed: %w", cleanRel, err)
	}
	app.notifyArchiveChange("Archived folder: " + cleanRel)
	app.emitSystemLog("info", "Archive", "Archived folder "+cleanRel)
	return nil
}

// MoveSyncedEntry relocates a workspace file or directory into targetFolderRelPath ("" for root).
func (app *App) MoveSyncedEntry(sourceRelPath string, targetFolderRelPath string) (string, error) {
	if app.syncFolderPath == "" {
		return "", fmt.Errorf("Synced Files is not ready")
	}
	srcRel, err := validateSyncedRelativePath(sourceRelPath)
	if err != nil {
		return "", fmt.Errorf("invalid source path")
	}
	dstRel := ""
	if strings.TrimSpace(targetFolderRelPath) != "" {
		dstRel, err = validateSyncedRelativePath(targetFolderRelPath)
		if err != nil {
			return "", fmt.Errorf("invalid target folder")
		}
	}

	srcFull := filepath.Join(app.syncFolderPath, filepath.FromSlash(srcRel))
	srcStat, err := os.Stat(srcFull)
	if err != nil {
		return "", fmt.Errorf("source not found: %w", err)
	}
	if srcStat.IsDir() && (dstRel == srcRel || strings.HasPrefix(dstRel, srcRel+"/")) {
		return "", fmt.Errorf("cannot move a folder into itself")
	}

	base := filepath.Base(filepath.FromSlash(srcRel))
	dstParentFull := app.syncFolderPath
	if dstRel != "" {
		dstParentFull = filepath.Join(app.syncFolderPath, filepath.FromSlash(dstRel))
		if err := os.MkdirAll(dstParentFull, 0755); err != nil {
			return "", fmt.Errorf("prepare target folder: %w", err)
		}
	}

	dstFull := filepath.Join(dstParentFull, base)
	if filepath.Clean(srcFull) == filepath.Clean(dstFull) {
		return srcRel, nil
	}
	dstFull = resolveUniqueMoveTarget(dstParentFull, base, dstFull)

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

	if err := os.Rename(srcFull, dstFull); err != nil {
		return "", fmt.Errorf("move %s: %w", srcRel, err)
	}
	movedRel, err := filepath.Rel(app.syncFolderPath, dstFull)
	if err != nil {
		return "", err
	}
	movedSlash := filepath.ToSlash(movedRel)
	app.rescheduleMovedEntry(dstFull, srcStat.IsDir())

	if app.ctx != nil && app.ctx.Value("events") != nil {
		runtime.EventsEmit(app.ctx, "file-change", fmt.Sprintf("Moved %s to %s", srcRel, movedSlash))
	}
	app.emitSystemLog("info", "Workspace", fmt.Sprintf("Moved %s -> %s", srcRel, movedSlash))
	return movedSlash, nil
}

// RenameSyncedEntry renames a file or folder within its current directory inside Synced Files.
func (app *App) RenameSyncedEntry(relPath string, newName string) (string, error) {
	if app.syncFolderPath == "" {
		return "", fmt.Errorf("Synced Files is not ready")
	}
	srcRel, err := validateSyncedRelativePath(relPath)
	if err != nil {
		return "", fmt.Errorf("invalid source path")
	}
	trimmed := strings.TrimSpace(newName)
	if trimmed == "" || trimmed == "." || trimmed == ".." || strings.ContainsAny(trimmed, `<>:"/\|?*`) {
		return "", fmt.Errorf("invalid file or folder name")
	}

	srcFull := filepath.Join(app.syncFolderPath, filepath.FromSlash(srcRel))
	srcStat, err := os.Stat(srcFull)
	if err != nil {
		return "", fmt.Errorf("source not found: %w", err)
	}
	if !srcStat.IsDir() {
		if origExt := filepath.Ext(srcRel); origExt != "" && !strings.HasSuffix(strings.ToLower(trimmed), strings.ToLower(origExt)) {
			trimmed += origExt
		}
	}

	parentDir := filepath.Dir(srcFull)
	dstFull := filepath.Join(parentDir, trimmed)
	if filepath.Clean(srcFull) == filepath.Clean(dstFull) {
		return srcRel, nil
	}
	if _, statErr := os.Stat(dstFull); statErr == nil && !strings.EqualFold(srcFull, dstFull) {
		return "", fmt.Errorf("an item named %q already exists", trimmed)
	}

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

	if err := os.Rename(srcFull, dstFull); err != nil {
		return "", fmt.Errorf("rename %s: %w", srcRel, err)
	}
	renamedRel, err := filepath.Rel(app.syncFolderPath, dstFull)
	if err != nil {
		return "", err
	}
	renamedSlash := filepath.ToSlash(renamedRel)
	app.rescheduleMovedEntry(dstFull, srcStat.IsDir())

	if app.ctx != nil && app.ctx.Value("events") != nil {
		runtime.EventsEmit(app.ctx, "file-change", fmt.Sprintf("Renamed %s to %s", srcRel, renamedSlash))
	}
	app.emitSystemLog("info", "Workspace", fmt.Sprintf("Renamed %s -> %s", srcRel, renamedSlash))
	return renamedSlash, nil
}

func resolveUniqueMoveTarget(parentDir, baseName, initialDest string) string {
	if _, err := os.Stat(initialDest); err != nil {
		return initialDest
	}
	ext := filepath.Ext(baseName)
	stem := strings.TrimSuffix(baseName, ext)
	for seq := 1; ; seq++ {
		candidate := filepath.Join(parentDir, fmt.Sprintf("%s (%d)%s", stem, seq, ext))
		if _, err := os.Stat(candidate); os.IsNotExist(err) {
			return candidate
		}
	}
}

func (app *App) rescheduleMovedEntry(destFull string, isDir bool) {
	if !isDir {
		app.ScheduleFileProcessing(destFull)
		return
	}
	_ = filepath.WalkDir(destFull, func(p string, d os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return nil
		}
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
	outcome := &FileImportResult{Names: []string{}, Errors: []string{}}
	visited := make(map[string]bool)

	destRoot := app.syncFolderPath
	if strings.TrimSpace(targetFolderRelPath) != "" {
		cleanTarget, err := validateSyncedRelativePath(targetFolderRelPath)
		if err != nil {
			outcome.Errors = append(outcome.Errors, "Invalid target folder")
			return outcome
		}
		destRoot = filepath.Join(app.syncFolderPath, filepath.FromSlash(cleanTarget))
		if err := os.MkdirAll(destRoot, 0755); err != nil {
			outcome.Errors = append(outcome.Errors, "Could not prepare target folder")
			return outcome
		}
	}

	for _, srcPath := range selectedPaths {
		stat, err := os.Stat(srcPath)
		if err != nil {
			outcome.Errors = append(outcome.Errors, "Could not import "+filepath.Base(srcPath))
			continue
		}
		if stat.IsDir() {
			dirRel, files, dirErr := app.importDirectoryTree(srcPath, destRoot)
			if dirErr != nil {
				outcome.Errors = append(outcome.Errors, fmt.Sprintf("Could not import folder %s: %v", filepath.Base(srcPath), dirErr))
			}
			if dirRel != "" && !visited[dirRel] {
				outcome.Names = append(outcome.Names, dirRel)
				visited[dirRel] = true
			}
			for _, f := range files {
				visited[f] = true
			}
			continue
		}
		if !stat.Mode().IsRegular() {
			outcome.Errors = append(outcome.Errors, "Could not import "+filepath.Base(srcPath))
			continue
		}
		rel := app.addSelectedFileToDir(srcPath, destRoot)
		if rel == "" {
			outcome.Errors = append(outcome.Errors, "Could not import "+filepath.Base(srcPath))
		} else if !visited[rel] {
			outcome.Names = append(outcome.Names, rel)
			visited[rel] = true
		}
	}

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
	dirName := filepath.Base(sourceDir)
	destDir := filepath.Join(destParent, dirName)
	if err := os.MkdirAll(destDir, 0755); err != nil {
		return "", nil, err
	}
	if app.fileWatcher != nil {
		_ = app.fileWatcher.Add(destDir)
	}

	copied := make([]string, 0)
	walkErr := filepath.WalkDir(sourceDir, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, relErr := filepath.Rel(sourceDir, p)
		if relErr != nil || rel == "." {
			return relErr
		}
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
		if !d.Type().IsRegular() {
			return nil
		}
		if relPath := app.addSelectedFileToDir(p, filepath.Dir(target)); relPath != "" {
			copied = append(copied, relPath)
		}
		return nil
	})

	relDir, relErr := filepath.Rel(app.syncFolderPath, destDir)
	if relErr != nil {
		return dirName, copied, walkErr
	}
	return filepath.ToSlash(relDir), copied, walkErr
}

// addSelectedFileToDir copies a single file into targetDir using a non-colliding filename.
func (app *App) addSelectedFileToDir(sourcePath string, targetDir string) string {
	if err := os.MkdirAll(targetDir, 0755); err != nil {
		return ""
	}
	destPath, alreadySynced := GetAvailableFilePath(sourcePath, targetDir)
	if !alreadySynced {
		src, err := os.Open(sourcePath)
		if err != nil {
			return ""
		}
		defer src.Close()

		dst, err := os.Create(destPath)
		if err != nil {
			return ""
		}
		defer dst.Close()

		_, copyErr := io.Copy(dst, src)
		closeErr := dst.Close()
		if copyErr != nil || closeErr != nil {
			os.Remove(destPath)
			return ""
		}
	}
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
	chunkSizes := make(map[string]int64)
	if metrics, err := app.GetSyncMetrics(); err == nil {
		for _, record := range metrics {
			if record.Outcome == "synced" && record.ChunkSizeBytes > 0 {
				chunkSizes[filepath.ToSlash(record.File)] = record.ChunkSizeBytes
			}
		}
	}
	if app.db != nil {
		if rows, err := app.db.Query("SELECT id, COALESCE(last_sync_chunk_size, 0) FROM files"); err == nil {
			defer rows.Close()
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
	return chunkSizes
}

// inferredCachedChunkSize returns chunk_0 size when at least two cached chunks exist for relSlash.
func (app *App) inferredCachedChunkSize(relSlash string) int64 {
	if app.chunkStoragePath == "" {
		return 0
	}
	chunkDir := filepath.Join(app.chunkStoragePath, filepath.FromSlash(relSlash))
	if _, err := os.Stat(filepath.Join(chunkDir, "chunk_1.chunk")); err != nil {
		return 0
	}
	info, err := os.Stat(filepath.Join(chunkDir, "chunk_0.chunk"))
	if err != nil {
		return 0
	}
	return info.Size()
}

// Rabindra Neupane
// ListSyncedFiles enumerates directories and regular files under Synced Files with rolled-up folder sizes.
func (app *App) ListSyncedFiles() ([]SyncedFile, error) {
	if app.syncFolderPath == "" {
		return nil, fmt.Errorf("Synced Files is not ready")
	}
	chunkSizes := app.lastSyncChunkSizes()
	entries := make([]SyncedFile, 0)
	dirBytes := make(map[string]int64)

	walkErr := filepath.WalkDir(app.syncFolderPath, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			if os.IsNotExist(err) {
				return nil
			}
			return err
		}
		if p == app.syncFolderPath || (!d.IsDir() && !d.Type().IsRegular()) {
			return nil
		}
		rel, relErr := filepath.Rel(app.syncFolderPath, p)
		if relErr != nil || rel == "." {
			return relErr
		}
		stat, statErr := d.Info()
		if os.IsNotExist(statErr) {
			return nil
		}
		if statErr != nil {
			return statErr
		}
		relSlash := filepath.ToSlash(rel)
		size := stat.Size()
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
		var lastSyncChunkSize int64
		if !d.IsDir() {
			lastSyncChunkSize = chunkSizes[relSlash]
			if lastSyncChunkSize <= 0 {
				lastSyncChunkSize = app.inferredCachedChunkSize(relSlash)
			}
		}
		entries = append(entries, SyncedFile{
			Name:              relSlash,
			Size:              size,
			Modified:          stat.ModTime().UTC().Format(time.RFC3339Nano),
			IsDir:             d.IsDir(),
			LastSyncChunkSize: lastSyncChunkSize,
		})
		return nil
	})
	if walkErr != nil {
		return nil, fmt.Errorf("read Synced Files: %w", walkErr)
	}
	for idx := range entries {
		if entries[idx].IsDir {
			entries[idx].Size = dirBytes[entries[idx].Name]
		}
	}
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
type WorkspaceFolderInfo struct {
	Key       string `json:"key"`
	Label     string `json:"label"`
	Path      string `json:"path"`
	SizeBytes int64  `json:"sizeBytes"`
}

func calculateDirectoryBytes(dirPath string) int64 {
	var sum int64
	_ = filepath.WalkDir(dirPath, func(_ string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		if stat, statErr := d.Info(); statErr == nil {
			sum += stat.Size()
		}
		return nil
	})
	return sum
}

func (app *App) workspaceFolderList() ([]WorkspaceFolderInfo, error) {
	if app.syncFolderPath == "" {
		return nil, fmt.Errorf("Synced Files is not ready")
	}
	root := filepath.Dir(app.syncFolderPath)
	rebuilt := app.reconstructedFilesPath
	if rebuilt == "" {
		rebuilt = filepath.Join(root, "Reconstructed Files")
	}
	chunks := app.chunkStoragePath
	if chunks == "" {
		chunks = filepath.Join(root, "File Chunks")
	}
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
	list, err := app.workspaceFolderList()
	if err != nil {
		return nil, err
	}
	for idx := range list {
		list[idx].SizeBytes = calculateDirectoryBytes(list[idx].Path)
	}
	return list, nil
}

// OpenWorkspaceFolder opens a known FileSync directory in the host file browser.
func (app *App) OpenWorkspaceFolder(folderKey string) error {
	list, err := app.workspaceFolderList()
	if err != nil {
		return err
	}
	var chosen *WorkspaceFolderInfo
	for idx := range list {
		if list[idx].Key == folderKey {
			chosen = &list[idx]
			break
		}
	}
	if chosen == nil {
		return fmt.Errorf("unknown folder key: %s", folderKey)
	}
	if err := os.MkdirAll(chosen.Path, 0755); err != nil {
		return fmt.Errorf("prepare %s folder: %w", chosen.Label, err)
	}
	bin, args, err := folderLaunchCommand(goruntime.GOOS, chosen.Path)
	if err != nil {
		return err
	}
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
	if app.syncFolderPath == "" {
		return fmt.Errorf("Synced Files is not ready")
	}
	cleanRel, err := validateSyncedRelativePath(fileName)
	if err != nil {
		return fmt.Errorf("select a valid file name")
	}
	fullPath := filepath.Join(app.syncFolderPath, filepath.FromSlash(cleanRel))
	stat, err := os.Stat(fullPath)
	if err != nil {
		return fmt.Errorf("open %s: %w", cleanRel, err)
	}
	if stat.IsDir() {
		return fmt.Errorf("%s is a folder", cleanRel)
	}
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
	cleanRel, err := validateSyncedRelativePath(fileName)
	if err != nil {
		return "", fmt.Errorf("select a valid file or folder name")
	}
	if app.syncFolderPath == "" || app.ctx == nil {
		return "", fmt.Errorf("Synced Files is not ready")
	}
	srcPath := filepath.Join(app.syncFolderPath, filepath.FromSlash(cleanRel))
	srcStat, err := os.Stat(srcPath)
	if err != nil {
		return "", fmt.Errorf("read synced item: %w", err)
	}
	isDir := srcStat.IsDir()
	if !isDir && !srcStat.Mode().IsRegular() {
		return "", fmt.Errorf("%s is not a regular file or folder", cleanRel)
	}

	defaultDir := ""
	if home, homeErr := os.UserHomeDir(); homeErr == nil {
		dl := filepath.Join(home, "Downloads")
		if dlStat, dlErr := os.Stat(dl); dlErr == nil && dlStat.IsDir() {
			defaultDir = dl
		}
	}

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

	destPath, err := runtime.SaveFileDialog(app.ctx, opts)
	if err != nil {
		return "", fmt.Errorf("choose save location: %w", err)
	}
	if destPath == "" {
		return "", nil
	}
	if isDir && !strings.EqualFold(filepath.Ext(destPath), ".zip") {
		destPath += ".zip"
	}

	absSrc, srcAbsErr := filepath.Abs(srcPath)
	absDst, dstAbsErr := filepath.Abs(destPath)
	if srcAbsErr == nil && dstAbsErr == nil && filepath.Clean(absSrc) == filepath.Clean(absDst) {
		return "", fmt.Errorf("choose a folder outside Synced Files")
	}

	app.fileProcessingMutex.Lock()
	defer app.fileProcessingMutex.Unlock()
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
	destinationDirectory := filepath.Dir(destinationZipPath)
	// Stage the ZIP in a temporary file before exposing the download.
	temporaryFile, temporaryFileError := os.CreateTemp(destinationDirectory, ".filesync-zip-*")
	if temporaryFileError != nil {
		return temporaryFileError
	}
	temporaryPath := temporaryFile.Name()
	defer os.Remove(temporaryPath)

	zipWriter := zip.NewWriter(temporaryFile)
	rootName := filepath.Base(sourceDir)
	walkErr := filepath.WalkDir(sourceDir, func(walkPath string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		relPath, relErr := filepath.Rel(sourceDir, walkPath)
		if relErr != nil {
			return relErr
		}
		zipEntryName := rootName
		if relPath != "." {
			zipEntryName = filepath.ToSlash(filepath.Join(rootName, relPath))
		}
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
		info, infoErr := entry.Info()
		if infoErr != nil {
			return infoErr
		}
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
		sourceFile, openErr := os.Open(walkPath)
		if openErr != nil {
			return openErr
		}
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
	closeZipErr := zipWriter.Close()
	if walkErr == nil && closeZipErr == nil && requireAllEntries {
		closeZipErr = temporaryFile.Sync()
	}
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
	// Publish the completed export after its contents have been written.
	return os.Rename(temporaryPath, destinationZipPath)
}

// Rabindra Neupane
// copyFileToComputer writes to a sibling temporary file before atomically swapping it into place.
func copyFileToComputer(sourcePath string, destinationPath string, sourceMode os.FileMode) error {
	src, err := os.Open(sourcePath)
	if err != nil {
		return err
	}
	defer src.Close()

	dstDir := filepath.Dir(destinationPath)
	tmpFile, err := os.CreateTemp(dstDir, ".filesync-download-*")
	if err != nil {
		return err
	}
	tmpPath := tmpFile.Name()
	defer os.Remove(tmpPath)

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

	priorBackup := ""
	if dstStat, statErr := os.Stat(destinationPath); statErr == nil {
		if dstStat.IsDir() {
			return fmt.Errorf("choose a file name, not a folder")
		}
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
	} else if !os.IsNotExist(statErr) {
		return statErr
	}

	if err := os.Rename(tmpPath, destinationPath); err != nil {
		if priorBackup != "" {
			_ = os.Rename(priorBackup, destinationPath)
		}
		return err
	}
	return nil
}
