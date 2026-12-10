// Author: Nisham Karki
//
// Workspace file/folder import, drag-and-drop, move/rename, directory listing,
// native explorer launching, and atomic ZIP/file export endpoints.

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

// FileImportResult lists successfully imported workspace paths and per-item errors.
// Author: Rabindra Neupane / Nisham Karki
type FileImportResult struct {
	Names  []string `json:"names"`
	Errors []string `json:"errors"`
}

// SyncedFile describes one directory or regular file inside Synced Files.
// Author: Rabindra Neupane
type SyncedFile struct {
	Name              string `json:"name"`
	Size              int64  `json:"size"`
	Modified          string `json:"modified"`
	IsDir             bool   `json:"isDir"`
	LastSyncChunkSize int64  `json:"lastSyncChunkSize"`
}

// WorkspaceFolderInfo describes one managed FileSync directory for Settings.
type WorkspaceFolderInfo struct {
	Key       string `json:"key"`
	Label     string `json:"label"`
	Path      string `json:"path"`
	SizeBytes int64  `json:"sizeBytes"`
}

// folderLaunchCommand maps hostOsName to the platform file-manager binary and args.
// Author: Rabindra Neupane
func folderLaunchCommand(hostOsName string, targetDiskPath string) (string, []string, error) {
	switch hostOsName {
	case "windows":
		return "explorer.exe", []string{targetDiskPath}, nil
	case "darwin":
		return "open", []string{targetDiskPath}, nil
	case "linux":
		return "xdg-open", []string{targetDiskPath}, nil
	default:
		return "", nil, fmt.Errorf("opening folders is not supported on %s", hostOsName)
	}
}

// calculateDirectoryBytes totals regular file sizes under rootFolderPath on a
// best-effort basis, skipping unreadable entries.
func calculateDirectoryBytes(rootFolderPath string) int64 {
	var summedByteTotal int64
	_ = filepath.WalkDir(rootFolderPath, func(_ string, walkEntry os.DirEntry, visitErr error) error {
		if visitErr != nil || walkEntry.IsDir() {
			return nil
		}
		if entryInfo, infoErr := walkEntry.Info(); infoErr == nil {
			summedByteTotal += entryInfo.Size()
		}
		return nil
	})
	return summedByteTotal
}

// resolveMoveDestination chooses initialDestPath if free, or finds a numbered
// sibling path inside destParentDir without overwriting existing workspace items.
func resolveMoveDestination(destParentDir, sourceBaseName, initialDestPath string) string {
	if _, statErr := os.Stat(initialDestPath); statErr != nil {
		return initialDestPath
	}
	nameExt := filepath.Ext(sourceBaseName)
	nameStem := strings.TrimSuffix(sourceBaseName, nameExt)
	for suffixNum := 1; ; suffixNum++ {
		candidateDestPath := filepath.Join(destParentDir, fmt.Sprintf("%s (%d)%s", nameStem, suffixNum, nameExt))
		if _, statErr := os.Stat(candidateDestPath); os.IsNotExist(statErr) {
			return candidateDestPath
		}
	}
}

// AddFiles opens a multi-file picker dialog and copies selected files into Synced Files.
// Author: Rabindra Neupane
func (syncAppHost *App) AddFiles() (*FileImportResult, error) {
	chosenFilePaths, dialogErr := runtime.OpenMultipleFilesDialog(syncAppHost.wailsRuntimeContext, runtime.OpenDialogOptions{
		Title: "Select files to add to FileSync",
	})
	if dialogErr != nil {
		return nil, dialogErr
	}
	return syncAppHost.importWorkspacePaths(chosenFilePaths, ""), nil
}

// AddDroppedFilesToFolder imports drag-and-dropped paths into targetRelPath.
func (syncAppHost *App) AddDroppedFilesToFolder(droppedPathList []string, targetRelPath string) *FileImportResult {
	return syncAppHost.importWorkspacePaths(droppedPathList, targetRelPath)
}

// AddFolder opens a directory picker and mirrors the selected folder into Synced Files.
func (syncAppHost *App) AddFolder() (*FileImportResult, error) {
	chosenDirPath, dialogErr := runtime.OpenDirectoryDialog(syncAppHost.wailsRuntimeContext, runtime.OpenDialogOptions{
		Title: "Select a folder to add to FileSync",
	})
	if dialogErr != nil {
		return nil, dialogErr
	}
	if chosenDirPath == "" {
		return &FileImportResult{Names: []string{}, Errors: []string{}}, nil
	}
	return syncAppHost.importWorkspacePaths([]string{chosenDirPath}, ""), nil
}

// CreateSyncFolder creates a validated subfolder inside Synced Files and registers
// it with the active filesystem watcher.
func (syncAppHost *App) CreateSyncFolder(newFolderRel string) error {
	if syncAppHost.syncFolderPath == "" {
		return fmt.Errorf("Synced Files is not ready")
	}
	cleanFolderRel, pathValidErr := validateWorkspacePath(newFolderRel)
	if pathValidErr != nil {
		return fmt.Errorf("enter a valid folder name")
	}

	absFolderPath := filepath.Join(syncAppHost.syncFolderPath, filepath.FromSlash(cleanFolderRel))
	if mkdirErr := os.MkdirAll(absFolderPath, 0755); mkdirErr != nil {
		return fmt.Errorf("create folder %s: %w", cleanFolderRel, mkdirErr)
	}
	if syncAppHost.workspaceChangeWatcher != nil {
		_ = syncAppHost.workspaceChangeWatcher.Add(absFolderPath)
	}
	if syncAppHost.wailsRuntimeContext != nil && syncAppHost.wailsRuntimeContext.Value("events") != nil {
		runtime.EventsEmit(syncAppHost.wailsRuntimeContext, "file-change", "Created folder: "+cleanFolderRel)
	}
	syncAppHost.emitSystemLog("info", "Workspace", "Created folder "+cleanFolderRel)
	return nil
}

// DeleteSyncedFolder archives folderRelPath as a verified ZIP before removing
// the directory tree from Synced Files.
func (syncAppHost *App) DeleteSyncedFolder(folderRelPath string) error {
	if syncAppHost.syncFolderPath == "" {
		return fmt.Errorf("Synced Files is not ready")
	}
	cleanFolderRel, pathValidErr := validateWorkspacePath(folderRelPath)
	if pathValidErr != nil {
		return fmt.Errorf("select a valid folder name")
	}

	syncAppHost.fileProcessingMutex.Lock()
	defer syncAppHost.fileProcessingMutex.Unlock()

	absFolderPath, folderResolveErr := archiveWorkspacePath(syncAppHost.syncFolderPath, cleanFolderRel)
	if folderResolveErr != nil {
		return folderResolveErr
	}

	folderStatInfo, statCheckErr := os.Stat(absFolderPath)
	switch {
	case os.IsNotExist(statCheckErr):
		return fmt.Errorf("%s is no longer in Synced Files", cleanFolderRel)
	case statCheckErr != nil:
		return statCheckErr
	case !folderStatInfo.IsDir():
		return fmt.Errorf("%s is not a folder", cleanFolderRel)
	}

	// Archive the folder tree before unwatching or removing it from disk.
	if archiveSaveErr := syncAppHost.saveFolderArchive(cleanFolderRel, absFolderPath); archiveSaveErr != nil {
		return fmt.Errorf("archive folder %s: %w", cleanFolderRel, archiveSaveErr)
	}

	_ = filepath.WalkDir(absFolderPath, func(visitedPath string, visitedEntry os.DirEntry, visitErr error) error {
		if visitErr != nil {
			return nil
		}
		suppressPathArchiving(visitedPath)
		if syncAppHost.workspaceChangeWatcher != nil && visitedEntry.IsDir() {
			_ = syncAppHost.workspaceChangeWatcher.Remove(visitedPath)
		}
		return nil
	})

	if removeAllErr := os.RemoveAll(absFolderPath); removeAllErr != nil {
		syncAppHost.notifyArchiveChange("")
		return fmt.Errorf("folder %s was archived but could not be fully removed: %w", cleanFolderRel, removeAllErr)
	}

	syncAppHost.notifyArchiveChange("Archived folder: " + cleanFolderRel)
	syncAppHost.emitSystemLog("info", "Archive", "Archived folder "+cleanFolderRel)
	return nil
}

// MoveSyncedEntry relocates a workspace file or directory into targetRelPath
// ("" for workspace root) without overwriting collisions or triggering archive.
func (syncAppHost *App) MoveSyncedEntry(sourceRelPath string, targetRelPath string) (string, error) {
	if syncAppHost.syncFolderPath == "" {
		return "", fmt.Errorf("Synced Files is not ready")
	}
	cleanSourceRel, sourceValidErr := validateWorkspacePath(sourceRelPath)
	if sourceValidErr != nil {
		return "", fmt.Errorf("invalid source path")
	}

	cleanTargetRel := ""
	if strings.TrimSpace(targetRelPath) != "" {
		var targetValidErr error
		cleanTargetRel, targetValidErr = validateWorkspacePath(targetRelPath)
		if targetValidErr != nil {
			return "", fmt.Errorf("invalid target folder")
		}
	}

	absSourcePath := filepath.Join(syncAppHost.syncFolderPath, filepath.FromSlash(cleanSourceRel))
	sourceStatInfo, sourceStatErr := os.Stat(absSourcePath)
	if sourceStatErr != nil {
		return "", fmt.Errorf("source not found: %w", sourceStatErr)
	}
	if sourceStatInfo.IsDir() && (cleanTargetRel == cleanSourceRel || strings.HasPrefix(cleanTargetRel, cleanSourceRel+"/")) {
		return "", fmt.Errorf("cannot move a folder into itself")
	}

	entryBaseName := filepath.Base(filepath.FromSlash(cleanSourceRel))
	destParentDir := syncAppHost.syncFolderPath
	if cleanTargetRel != "" {
		destParentDir = filepath.Join(syncAppHost.syncFolderPath, filepath.FromSlash(cleanTargetRel))
		if mkdirErr := os.MkdirAll(destParentDir, 0755); mkdirErr != nil {
			return "", fmt.Errorf("prepare target folder: %w", mkdirErr)
		}
	}

	absDestPath := filepath.Join(destParentDir, entryBaseName)
	if filepath.Clean(absSourcePath) == filepath.Clean(absDestPath) {
		return cleanSourceRel, nil
	}
	absDestPath = resolveMoveDestination(destParentDir, entryBaseName, absDestPath)

	// Suppress archive checks on the source subtree prior to renaming.
	if sourceStatInfo.IsDir() {
		_ = filepath.WalkDir(absSourcePath, func(visitedPath string, _ os.DirEntry, visitErr error) error {
			if visitErr == nil {
				suppressPathArchiving(visitedPath)
			}
			return nil
		})
	} else {
		suppressPathArchiving(absSourcePath)
	}

	if renameErr := os.Rename(absSourcePath, absDestPath); renameErr != nil {
		return "", fmt.Errorf("move %s: %w", cleanSourceRel, renameErr)
	}

	movedRelPath, relCalcErr := filepath.Rel(syncAppHost.syncFolderPath, absDestPath)
	if relCalcErr != nil {
		return "", relCalcErr
	}
	movedSlashPath := filepath.ToSlash(movedRelPath)
	syncAppHost.rescheduleMovedEntry(absDestPath, sourceStatInfo.IsDir())

	if syncAppHost.wailsRuntimeContext != nil && syncAppHost.wailsRuntimeContext.Value("events") != nil {
		runtime.EventsEmit(syncAppHost.wailsRuntimeContext, "file-change", fmt.Sprintf("Moved %s to %s", cleanSourceRel, movedSlashPath))
	}
	syncAppHost.emitSystemLog("info", "Workspace", fmt.Sprintf("Moved %s -> %s", cleanSourceRel, movedSlashPath))
	return movedSlashPath, nil
}

// RenameSyncedEntry renames a workspace file or folder within its parent
// directory, preserving file extensions when omitted and avoiding overwrites.
func (syncAppHost *App) RenameSyncedEntry(sourceRelPath string, desiredNewName string) (string, error) {
	if syncAppHost.syncFolderPath == "" {
		return "", fmt.Errorf("Synced Files is not ready")
	}
	cleanSourceRel, sourceValidErr := validateWorkspacePath(sourceRelPath)
	if sourceValidErr != nil {
		return "", fmt.Errorf("invalid source path")
	}

	trimmedNewName := strings.TrimSpace(desiredNewName)
	if trimmedNewName == "" || trimmedNewName == "." || trimmedNewName == ".." || strings.ContainsAny(trimmedNewName, `<>:"/\|?*`) {
		return "", fmt.Errorf("invalid file or folder name")
	}

	absSourcePath := filepath.Join(syncAppHost.syncFolderPath, filepath.FromSlash(cleanSourceRel))
	sourceStatInfo, sourceStatErr := os.Stat(absSourcePath)
	if sourceStatErr != nil {
		return "", fmt.Errorf("source not found: %w", sourceStatErr)
	}

	if !sourceStatInfo.IsDir() {
		if origFileExt := filepath.Ext(cleanSourceRel); origFileExt != "" && !strings.HasSuffix(strings.ToLower(trimmedNewName), strings.ToLower(origFileExt)) {
			trimmedNewName += origFileExt
		}
	}

	absDestPath := filepath.Join(filepath.Dir(absSourcePath), trimmedNewName)
	if filepath.Clean(absSourcePath) == filepath.Clean(absDestPath) {
		return cleanSourceRel, nil
	}
	if _, destStatErr := os.Stat(absDestPath); destStatErr == nil && !strings.EqualFold(absSourcePath, absDestPath) {
		return "", fmt.Errorf("an item named %q already exists", trimmedNewName)
	}

	// Suppress archive checks on the old path before executing the rename.
	if sourceStatInfo.IsDir() {
		_ = filepath.WalkDir(absSourcePath, func(visitedPath string, _ os.DirEntry, visitErr error) error {
			if visitErr == nil {
				suppressPathArchiving(visitedPath)
			}
			return nil
		})
	} else {
		suppressPathArchiving(absSourcePath)
	}

	if renameErr := os.Rename(absSourcePath, absDestPath); renameErr != nil {
		return "", fmt.Errorf("rename %s: %w", cleanSourceRel, renameErr)
	}

	renamedRelPath, relCalcErr := filepath.Rel(syncAppHost.syncFolderPath, absDestPath)
	if relCalcErr != nil {
		return "", relCalcErr
	}
	renamedSlashPath := filepath.ToSlash(renamedRelPath)
	syncAppHost.rescheduleMovedEntry(absDestPath, sourceStatInfo.IsDir())

	if syncAppHost.wailsRuntimeContext != nil && syncAppHost.wailsRuntimeContext.Value("events") != nil {
		runtime.EventsEmit(syncAppHost.wailsRuntimeContext, "file-change", fmt.Sprintf("Renamed %s to %s", cleanSourceRel, renamedSlashPath))
	}
	syncAppHost.emitSystemLog("info", "Workspace", fmt.Sprintf("Renamed %s -> %s", cleanSourceRel, renamedSlashPath))
	return renamedSlashPath, nil
}

// rescheduleMovedEntry re-registers watcher directories and schedules
// debounced processing for moved or renamed files.
func (syncAppHost *App) rescheduleMovedEntry(absDestPath string, isDirFlag bool) {
	if !isDirFlag {
		syncAppHost.ScheduleFileProcessing(absDestPath)
		return
	}
	_ = filepath.WalkDir(absDestPath, func(visitedPath string, visitedEntry os.DirEntry, visitErr error) error {
		if visitErr != nil {
			return nil
		}
		switch {
		case visitedEntry.IsDir() && syncAppHost.workspaceChangeWatcher != nil:
			_ = syncAppHost.workspaceChangeWatcher.Add(visitedPath)
		case visitedEntry.Type().IsRegular():
			syncAppHost.ScheduleFileProcessing(visitedPath)
		}
		return nil
	})
}

// importWorkspacePaths copies external files and folders into targetRelPath
// inside Synced Files, collecting both imported names and per-item errors.
func (syncAppHost *App) importWorkspacePaths(externalPaths []string, targetRelPath string) *FileImportResult {
	batchOutcome := &FileImportResult{Names: []string{}, Errors: []string{}}
	seenRelSet := make(map[string]bool)

	destRootFolder := syncAppHost.syncFolderPath
	if strings.TrimSpace(targetRelPath) != "" {
		cleanTargetRel, targetValidErr := validateWorkspacePath(targetRelPath)
		if targetValidErr != nil {
			batchOutcome.Errors = append(batchOutcome.Errors, "Invalid target folder")
			return batchOutcome
		}
		destRootFolder = filepath.Join(syncAppHost.syncFolderPath, filepath.FromSlash(cleanTargetRel))
		if mkdirErr := os.MkdirAll(destRootFolder, 0755); mkdirErr != nil {
			batchOutcome.Errors = append(batchOutcome.Errors, "Could not prepare target folder")
			return batchOutcome
		}
	}

	for _, extItemPath := range externalPaths {
		extStatInfo, statErr := os.Stat(extItemPath)
		if statErr != nil {
			batchOutcome.Errors = append(batchOutcome.Errors, "Could not import "+filepath.Base(extItemPath))
			continue
		}

		if extStatInfo.IsDir() {
			dirRelPath, copiedChildList, treeImportErr := syncAppHost.importDirectoryTree(extItemPath, destRootFolder)
			if treeImportErr != nil {
				batchOutcome.Errors = append(batchOutcome.Errors, fmt.Sprintf("Could not import folder %s: %v", filepath.Base(extItemPath), treeImportErr))
			}
			if dirRelPath != "" && !seenRelSet[dirRelPath] {
				batchOutcome.Names = append(batchOutcome.Names, dirRelPath)
				seenRelSet[dirRelPath] = true
			}
			for _, childRel := range copiedChildList {
				seenRelSet[childRel] = true
			}
			continue
		}

		if !extStatInfo.Mode().IsRegular() {
			batchOutcome.Errors = append(batchOutcome.Errors, "Could not import "+filepath.Base(extItemPath))
			continue
		}

		importedRelPath := syncAppHost.importSelectedFile(extItemPath, destRootFolder)
		if importedRelPath == "" {
			batchOutcome.Errors = append(batchOutcome.Errors, "Could not import "+filepath.Base(extItemPath))
		} else if !seenRelSet[importedRelPath] {
			batchOutcome.Names = append(batchOutcome.Names, importedRelPath)
			seenRelSet[importedRelPath] = true
		}
	}

	if len(externalPaths) > 0 {
		logSeverityTag := "info"
		if len(batchOutcome.Errors) > 0 {
			logSeverityTag = "warn"
		}
		syncAppHost.emitSystemLog(logSeverityTag, "Workspace", fmt.Sprintf("Imported %d item(s) into Synced Files", len(batchOutcome.Names)))
	}
	return batchOutcome
}

// importDirectoryTree recursively copies sourceDirPath beneath destParentDir
// and registers recreated directories with fsnotify.
func (syncAppHost *App) importDirectoryTree(sourceDirPath string, destParentDir string) (string, []string, error) {
	sourceBaseDir := filepath.Base(sourceDirPath)
	destFolderDir := filepath.Join(destParentDir, sourceBaseDir)
	if mkdirErr := os.MkdirAll(destFolderDir, 0755); mkdirErr != nil {
		return "", nil, mkdirErr
	}
	if syncAppHost.workspaceChangeWatcher != nil {
		_ = syncAppHost.workspaceChangeWatcher.Add(destFolderDir)
	}

	copiedRelList := make([]string, 0)
	treeWalkErr := filepath.WalkDir(sourceDirPath, func(visitedPath string, visitedEntry os.DirEntry, visitErr error) error {
		if visitErr != nil {
			return visitErr
		}
		relSubPath, relCalcErr := filepath.Rel(sourceDirPath, visitedPath)
		if relCalcErr != nil || relSubPath == "." {
			return relCalcErr
		}

		targetChildPath := filepath.Join(destFolderDir, relSubPath)
		if visitedEntry.IsDir() {
			if subMkdirErr := os.MkdirAll(targetChildPath, 0755); subMkdirErr != nil {
				return subMkdirErr
			}
			if syncAppHost.workspaceChangeWatcher != nil {
				_ = syncAppHost.workspaceChangeWatcher.Add(targetChildPath)
			}
			return nil
		}
		if !visitedEntry.Type().IsRegular() {
			return nil
		}

		if copiedRel := syncAppHost.importSelectedFile(visitedPath, filepath.Dir(targetChildPath)); copiedRel != "" {
			copiedRelList = append(copiedRelList, copiedRel)
		}
		return nil
	})

	dirRelPath, relCalcErr := filepath.Rel(syncAppHost.syncFolderPath, destFolderDir)
	if relCalcErr != nil {
		return sourceBaseDir, copiedRelList, treeWalkErr
	}
	return filepath.ToSlash(dirRelPath), copiedRelList, treeWalkErr
}

// importSelectedFile copies sourceFilePath into targetFolderDir at an unused
// or byte-identical path, returning its slash-normalized workspace path.
func (syncAppHost *App) importSelectedFile(sourceFilePath string, targetFolderDir string) string {
	if mkdirErr := os.MkdirAll(targetFolderDir, 0755); mkdirErr != nil {
		return ""
	}

	destDiskPath, alreadyIdentical := GetAvailableFilePath(sourceFilePath, targetFolderDir)
	if !alreadyIdentical {
		srcStreamHandle, srcOpenErr := os.Open(sourceFilePath)
		if srcOpenErr != nil {
			return ""
		}
		defer srcStreamHandle.Close()

		dstOutHandle, dstCreateErr := os.Create(destDiskPath)
		if dstCreateErr != nil {
			return ""
		}
		defer dstOutHandle.Close()

		_, streamCopyErr := io.Copy(dstOutHandle, srcStreamHandle)
		dstCloseErr := dstOutHandle.Close()
		if streamCopyErr != nil || dstCloseErr != nil {
			os.Remove(destDiskPath)
			return ""
		}
	}

	relDestPath, relCalcErr := filepath.Rel(syncAppHost.syncFolderPath, destDiskPath)
	if relCalcErr != nil {
		return filepath.Base(destDiskPath)
	}
	return filepath.ToSlash(relDestPath)
}

// readChunkSizes builds a map of last known sync chunk sizes from CSV metrics
// and SQLite files rows.
func (syncAppHost *App) readChunkSizes() map[string]int64 {
	chunkSizeMap := make(map[string]int64)
	if syncMetricList, metricsErr := syncAppHost.GetSyncMetrics(); metricsErr == nil {
		for _, metricRow := range syncMetricList {
			if metricRow.Outcome == "synced" && metricRow.ChunkSizeBytes > 0 {
				chunkSizeMap[filepath.ToSlash(metricRow.File)] = metricRow.ChunkSizeBytes
			}
		}
	}

	if syncAppHost.localMetadataDatabase != nil {
		if sizeRows, queryErr := syncAppHost.localMetadataDatabase.Query("SELECT id, COALESCE(last_sync_chunk_size, 0) FROM files"); queryErr == nil {
			defer sizeRows.Close()
			for sizeRows.Next() {
				var rowFileID string
				var rowChunkBytes int64
				if sizeRows.Scan(&rowFileID, &rowChunkBytes) == nil && rowChunkBytes > 0 {
					chunkSizeMap[rowFileID] = rowChunkBytes
				}
			}
			_ = sizeRows.Err()
		}
	}
	return chunkSizeMap
}

// inferChunkSize inspects chunk_0 size when chunk_1 also exists in local cache.
func (syncAppHost *App) inferChunkSize(safeRelPath string) int64 {
	if syncAppHost.chunkStoragePath == "" {
		return 0
	}
	perFileCacheDir := filepath.Join(syncAppHost.chunkStoragePath, filepath.FromSlash(safeRelPath))
	if _, chunk1Err := os.Stat(filepath.Join(perFileCacheDir, "chunk_1.chunk")); chunk1Err != nil {
		return 0
	}
	chunk0Stat, chunk0Err := os.Stat(filepath.Join(perFileCacheDir, "chunk_0.chunk"))
	if chunk0Err != nil {
		return 0
	}
	return chunk0Stat.Size()
}

// ListSyncedFiles enumerates all directories and regular files under Synced Files
// with rolled-up directory sizes and last synced chunk sizes.
// Author: Rabindra Neupane
func (syncAppHost *App) ListSyncedFiles() ([]SyncedFile, error) {
	if syncAppHost.syncFolderPath == "" {
		return nil, fmt.Errorf("Synced Files is not ready")
	}

	knownChunkSizes := syncAppHost.readChunkSizes()
	listedEntries := make([]SyncedFile, 0)
	folderByteTotals := make(map[string]int64)

	treeWalkErr := filepath.WalkDir(syncAppHost.syncFolderPath, func(visitedPath string, visitedEntry os.DirEntry, visitErr error) error {
		if visitErr != nil {
			if os.IsNotExist(visitErr) {
				return nil
			}
			return visitErr
		}
		if visitedPath == syncAppHost.syncFolderPath || (!visitedEntry.IsDir() && !visitedEntry.Type().IsRegular()) {
			return nil
		}

		relItemPath, relCalcErr := filepath.Rel(syncAppHost.syncFolderPath, visitedPath)
		if relCalcErr != nil || relItemPath == "." {
			return relCalcErr
		}
		itemStatInfo, infoReadErr := visitedEntry.Info()
		if os.IsNotExist(infoReadErr) {
			return nil
		}
		if infoReadErr != nil {
			return infoReadErr
		}

		slashRelPath := filepath.ToSlash(relItemPath)
		itemByteLen := itemStatInfo.Size()
		if visitedEntry.IsDir() {
			itemByteLen = 0
		} else {
			// Roll regular file byte sizes up into every ancestor directory.
			for ancestorCursor := slashRelPath; ; {
				slashPos := strings.LastIndex(ancestorCursor, "/")
				if slashPos <= 0 {
					break
				}
				ancestorCursor = ancestorCursor[:slashPos]
				folderByteTotals[ancestorCursor] += itemByteLen
			}
		}

		var recordedBlockSize int64
		if !visitedEntry.IsDir() {
			recordedBlockSize = knownChunkSizes[slashRelPath]
			if recordedBlockSize <= 0 {
				recordedBlockSize = syncAppHost.inferChunkSize(slashRelPath)
			}
		}

		listedEntries = append(listedEntries, SyncedFile{
			Name:              slashRelPath,
			Size:              itemByteLen,
			Modified:          itemStatInfo.ModTime().UTC().Format(time.RFC3339Nano),
			IsDir:             visitedEntry.IsDir(),
			LastSyncChunkSize: recordedBlockSize,
		})
		return nil
	})
	if treeWalkErr != nil {
		return nil, fmt.Errorf("read Synced Files: %w", treeWalkErr)
	}

	for entryIdx := range listedEntries {
		if listedEntries[entryIdx].IsDir {
			listedEntries[entryIdx].Size = folderByteTotals[listedEntries[entryIdx].Name]
		}
	}

	// Order directories before files, then case-insensitively by relative path.
	sort.Slice(listedEntries, func(leftIdx, rightIdx int) bool {
		if listedEntries[leftIdx].IsDir != listedEntries[rightIdx].IsDir {
			return listedEntries[leftIdx].IsDir
		}
		return strings.ToLower(listedEntries[leftIdx].Name) < strings.ToLower(listedEntries[rightIdx].Name)
	})
	return listedEntries, nil
}

// workspaceFolderList returns the six managed FileSync directory descriptors.
func (syncAppHost *App) workspaceFolderList() ([]WorkspaceFolderInfo, error) {
	if syncAppHost.syncFolderPath == "" {
		return nil, fmt.Errorf("Synced Files is not ready")
	}
	workspaceParentDir := filepath.Dir(syncAppHost.syncFolderPath)
	rebuiltDirPath := syncAppHost.rebuiltOutputPath
	if rebuiltDirPath == "" {
		rebuiltDirPath = filepath.Join(workspaceParentDir, "Reconstructed Files")
	}
	chunksDirPath := syncAppHost.chunkStoragePath
	if chunksDirPath == "" {
		chunksDirPath = filepath.Join(workspaceParentDir, "File Chunks")
	}

	return []WorkspaceFolderInfo{
		{Key: "synced", Label: "Synced Files", Path: syncAppHost.syncFolderPath},
		{Key: "reconstructed", Label: "Reconstructed Files", Path: rebuiltDirPath},
		{Key: "conflict", Label: "Synced Files Conflict", Path: filepath.Join(workspaceParentDir, "Synced Files Conflict")},
		{Key: "logs", Label: "Performance Logs", Path: filepath.Join(workspaceParentDir, "Performance Logs")},
		{Key: "archive", Label: "Archive", Path: syncAppHost.archiveFolderPath()},
		{Key: "chunks", Label: "File Chunks", Path: chunksDirPath},
	}, nil
}

// GetWorkspaceFolders returns the six managed folders populated with disk usage.
func (syncAppHost *App) GetWorkspaceFolders() ([]WorkspaceFolderInfo, error) {
	managedFolders, listErr := syncAppHost.workspaceFolderList()
	if listErr != nil {
		return nil, listErr
	}
	for folderIdx := range managedFolders {
		managedFolders[folderIdx].SizeBytes = calculateDirectoryBytes(managedFolders[folderIdx].Path)
	}
	return managedFolders, nil
}

// OpenWorkspaceFolder opens the managed directory identified by folderKeyTag
// in the host operating system's file explorer.
func (syncAppHost *App) OpenWorkspaceFolder(folderKeyTag string) error {
	managedFolders, listErr := syncAppHost.workspaceFolderList()
	if listErr != nil {
		return listErr
	}

	var matchedFolderInfo *WorkspaceFolderInfo
	for folderIdx := range managedFolders {
		if managedFolders[folderIdx].Key == folderKeyTag {
			matchedFolderInfo = &managedFolders[folderIdx]
			break
		}
	}
	if matchedFolderInfo == nil {
		return fmt.Errorf("unknown folder key: %s", folderKeyTag)
	}
	if mkdirErr := os.MkdirAll(matchedFolderInfo.Path, 0755); mkdirErr != nil {
		return fmt.Errorf("prepare %s folder: %w", matchedFolderInfo.Label, mkdirErr)
	}

	openerBin, openerArgs, cmdErr := folderLaunchCommand(goruntime.GOOS, matchedFolderInfo.Path)
	if cmdErr != nil {
		return cmdErr
	}
	if startErr := exec.Command(openerBin, openerArgs...).Start(); startErr != nil {
		return fmt.Errorf("open %s folder: %w", matchedFolderInfo.Label, startErr)
	}
	return nil
}

// OpenSyncedFilesFolder opens Synced Files in the native file manager.
// Author: Rabindra Neupane
func (syncAppHost *App) OpenSyncedFilesFolder() error {
	return syncAppHost.OpenWorkspaceFolder("synced")
}

// OpenSyncedFile launches targetRelPath using the host OS default application.
func (syncAppHost *App) OpenSyncedFile(targetRelPath string) error {
	if syncAppHost.syncFolderPath == "" {
		return fmt.Errorf("Synced Files is not ready")
	}
	cleanRelPath, pathValidErr := validateWorkspacePath(targetRelPath)
	if pathValidErr != nil {
		return fmt.Errorf("select a valid file name")
	}

	absTargetPath := filepath.Join(syncAppHost.syncFolderPath, filepath.FromSlash(cleanRelPath))
	targetStatInfo, statErr := os.Stat(absTargetPath)
	if statErr != nil {
		return fmt.Errorf("open %s: %w", cleanRelPath, statErr)
	}
	if targetStatInfo.IsDir() {
		return fmt.Errorf("%s is a folder", cleanRelPath)
	}

	openerBin, openerArgs, cmdErr := folderLaunchCommand(goruntime.GOOS, absTargetPath)
	if cmdErr != nil {
		return cmdErr
	}
	if startErr := exec.Command(openerBin, openerArgs...).Start(); startErr != nil {
		return fmt.Errorf("open %s: %w", cleanRelPath, startErr)
	}
	return nil
}

// SaveSyncedFileToComputer exports a workspace file or zipped directory to a
// user-chosen destination path outside Synced Files.
func (syncAppHost *App) SaveSyncedFileToComputer(targetRelPath string) (string, error) {
	cleanRelPath, pathValidErr := validateWorkspacePath(targetRelPath)
	if pathValidErr != nil {
		return "", fmt.Errorf("select a valid file or folder name")
	}
	if syncAppHost.syncFolderPath == "" || syncAppHost.wailsRuntimeContext == nil {
		return "", fmt.Errorf("Synced Files is not ready")
	}

	absSourcePath := filepath.Join(syncAppHost.syncFolderPath, filepath.FromSlash(cleanRelPath))
	sourceStatInfo, statErr := os.Stat(absSourcePath)
	if statErr != nil {
		return "", fmt.Errorf("read synced item: %w", statErr)
	}
	isDirFlag := sourceStatInfo.IsDir()
	if !isDirFlag && !sourceStatInfo.Mode().IsRegular() {
		return "", fmt.Errorf("%s is not a regular file or folder", cleanRelPath)
	}

	defaultSaveDir := ""
	if userHomeDir, homeErr := os.UserHomeDir(); homeErr == nil {
		downloadsPath := filepath.Join(userHomeDir, "Downloads")
		if dlStatInfo, dlErr := os.Stat(downloadsPath); dlErr == nil && dlStatInfo.IsDir() {
			defaultSaveDir = downloadsPath
		}
	}

	sourceBaseName := filepath.Base(absSourcePath)
	saveDialogCfg := runtime.SaveDialogOptions{
		Title:            "Save FileSync file to computer",
		DefaultDirectory: defaultSaveDir,
		DefaultFilename:  sourceBaseName,
	}
	if isDirFlag {
		saveDialogCfg.Title = "Save FileSync folder as ZIP"
		saveDialogCfg.DefaultFilename = sourceBaseName + ".zip"
		saveDialogCfg.Filters = []runtime.FileFilter{{DisplayName: "ZIP Archive (*.zip)", Pattern: "*.zip"}}
	}

	chosenSavePath, dialogErr := runtime.SaveFileDialog(syncAppHost.wailsRuntimeContext, saveDialogCfg)
	if dialogErr != nil {
		return "", fmt.Errorf("choose save location: %w", dialogErr)
	}
	if chosenSavePath == "" {
		return "", nil
	}
	if isDirFlag && !strings.EqualFold(filepath.Ext(chosenSavePath), ".zip") {
		chosenSavePath += ".zip"
	}

	absSrcResolved, srcAbsErr := filepath.Abs(absSourcePath)
	absDstResolved, dstAbsErr := filepath.Abs(chosenSavePath)
	if srcAbsErr == nil && dstAbsErr == nil && filepath.Clean(absSrcResolved) == filepath.Clean(absDstResolved) {
		return "", fmt.Errorf("choose a folder outside Synced Files")
	}

	syncAppHost.fileProcessingMutex.Lock()
	defer syncAppHost.fileProcessingMutex.Unlock()

	if isDirFlag {
		if zipExportErr := exportFolderZIP(absSourcePath, chosenSavePath, false); zipExportErr != nil {
			return "", zipExportErr
		}
		syncAppHost.emitSystemLog("info", "Workspace", "Downloaded folder "+cleanRelPath+" as ZIP")
		return chosenSavePath, nil
	}

	if fileExportErr := exportWorkspaceFile(absSourcePath, chosenSavePath, sourceStatInfo.Mode()); fileExportErr != nil {
		return "", fileExportErr
	}
	syncAppHost.emitSystemLog("info", "Workspace", "Downloaded "+cleanRelPath+" to the computer")
	return chosenSavePath, nil
}

// exportFolderZIP packages sourceDirPath into a temporary ZIP beside
// destZipPath and atomically renames it on completion.
func exportFolderZIP(sourceDirPath string, destZipPath string, strictModeFlag bool) error {
	destParentDir := filepath.Dir(destZipPath)
	stagedZipFile, tempCreateErr := os.CreateTemp(destParentDir, ".filesync-zip-*")
	if tempCreateErr != nil {
		return tempCreateErr
	}
	stagedZipPath := stagedZipFile.Name()
	defer os.Remove(stagedZipPath)

	zipStreamWriter := zip.NewWriter(stagedZipFile)
	topFolderName := filepath.Base(sourceDirPath)

	treeWalkErr := filepath.WalkDir(sourceDirPath, func(visitedPath string, visitedEntry os.DirEntry, visitErr error) error {
		if visitErr != nil {
			return visitErr
		}
		relEntryPath, relCalcErr := filepath.Rel(sourceDirPath, visitedPath)
		if relCalcErr != nil {
			return relCalcErr
		}

		archiveEntryName := topFolderName
		if relEntryPath != "." {
			archiveEntryName = filepath.ToSlash(filepath.Join(topFolderName, relEntryPath))
		}
		if visitedEntry.IsDir() {
			_, dirEntryErr := zipStreamWriter.Create(archiveEntryName + "/")
			return dirEntryErr
		}
		if !visitedEntry.Type().IsRegular() {
			if strictModeFlag {
				return fmt.Errorf("unsupported folder entry %s", relEntryPath)
			}
			return nil
		}

		entryStatInfo, infoReadErr := visitedEntry.Info()
		if infoReadErr != nil {
			return infoReadErr
		}
		zipFileHeader, headerErr := zip.FileInfoHeader(entryStatInfo)
		if headerErr != nil {
			return headerErr
		}
		zipFileHeader.Name = archiveEntryName
		zipFileHeader.Method = zip.Deflate

		zipEntryWriter, createEntryErr := zipStreamWriter.CreateHeader(zipFileHeader)
		if createEntryErr != nil {
			return createEntryErr
		}
		srcFileHandle, srcOpenErr := os.Open(visitedPath)
		if srcOpenErr != nil {
			return srcOpenErr
		}

		copiedByteLen, streamCopyErr := io.Copy(zipEntryWriter, srcFileHandle)
		if streamCopyErr == nil && strictModeFlag {
			latestStatInfo, statErr := srcFileHandle.Stat()
			if statErr != nil {
				streamCopyErr = statErr
			} else if copiedByteLen != entryStatInfo.Size() || latestStatInfo.Size() != entryStatInfo.Size() || !latestStatInfo.ModTime().Equal(entryStatInfo.ModTime()) {
				streamCopyErr = fmt.Errorf("%s changed during archiving; try again", relEntryPath)
			}
		}
		srcFileHandle.Close()
		return streamCopyErr
	})

	zipCloseErr := zipStreamWriter.Close()
	if treeWalkErr == nil && zipCloseErr == nil && strictModeFlag {
		zipCloseErr = stagedZipFile.Sync()
	}
	fileCloseErr := stagedZipFile.Close()
	if treeWalkErr != nil {
		return treeWalkErr
	}
	if zipCloseErr != nil {
		return zipCloseErr
	}
	if fileCloseErr != nil {
		return fileCloseErr
	}
	return os.Rename(stagedZipPath, destZipPath)
}

// exportWorkspaceFile writes sourceFilePath to a sibling temporary file and
// swaps it over destFilePath with rollback protection if an existing file is present.
// Author: Rabindra Neupane
func exportWorkspaceFile(sourceFilePath string, destFilePath string, sourceFileMode os.FileMode) error {
	srcStreamHandle, srcOpenErr := os.Open(sourceFilePath)
	if srcOpenErr != nil {
		return srcOpenErr
	}
	defer srcStreamHandle.Close()

	destParentDir := filepath.Dir(destFilePath)
	stagedTempFile, tempCreateErr := os.CreateTemp(destParentDir, ".filesync-download-*")
	if tempCreateErr != nil {
		return tempCreateErr
	}
	stagedTempPath := stagedTempFile.Name()
	defer os.Remove(stagedTempPath)

	if _, streamCopyErr := io.Copy(stagedTempFile, srcStreamHandle); streamCopyErr != nil {
		stagedTempFile.Close()
		return streamCopyErr
	}
	if chmodErr := stagedTempFile.Chmod(sourceFileMode.Perm()); chmodErr != nil {
		stagedTempFile.Close()
		return chmodErr
	}
	if tempCloseErr := stagedTempFile.Close(); tempCloseErr != nil {
		return tempCloseErr
	}

	// Preserve any existing destination file as a temporary backup before swap.
	backupTempPath := ""
	if destStatInfo, destStatErr := os.Stat(destFilePath); destStatErr == nil {
		if destStatInfo.IsDir() {
			return fmt.Errorf("choose a file name, not a folder")
		}
		backupPlaceholder, placeholderErr := os.CreateTemp(destParentDir, ".filesync-backup-*")
		if placeholderErr != nil {
			return placeholderErr
		}
		backupTempPath = backupPlaceholder.Name()
		if closeErr := backupPlaceholder.Close(); closeErr != nil {
			return closeErr
		}
		if removeErr := os.Remove(backupTempPath); removeErr != nil {
			return removeErr
		}
		if moveBackupErr := os.Rename(destFilePath, backupTempPath); moveBackupErr != nil {
			return moveBackupErr
		}
		defer os.Remove(backupTempPath)
	} else if !os.IsNotExist(destStatErr) {
		return destStatErr
	}

	if publishErr := os.Rename(stagedTempPath, destFilePath); publishErr != nil {
		if backupTempPath != "" {
			_ = os.Rename(backupTempPath, destFilePath)
		}
		return publishErr
	}
	return nil
}
