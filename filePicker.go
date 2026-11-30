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

// Rabindra Neupane
// Multi-file selection extends Nisham Karki's picker and copy workflow.
type FileImportResult struct {
	Names  []string `json:"names"`
	Errors []string `json:"errors"`
}

// Rabindra Neupane
// AddFiles opens multi-file selection and imports each chosen file into Synced Files.
func (app *App) AddFiles() (*FileImportResult, error) {
	// Open the system dialog and allow more than one selected file.
	selectedFilePaths, fileDialogError := runtime.OpenMultipleFilesDialog(app.ctx, runtime.OpenDialogOptions{
		Title: "Select files to add to FileSync",
	})
	if fileDialogError != nil {
		return nil, fileDialogError
	}
	// Import every path chosen in the system dialog.
	return app.importPathsIntoFolder(selectedFilePaths, ""), nil
}

// AddDroppedFilesToFolder imports dropped files or folders into a target subfolder inside Synced Files.
func (app *App) AddDroppedFilesToFolder(selectedFilePaths []string, targetFolderRelPath string) *FileImportResult {
	// Reuse the normal import flow with the dropped paths and target folder.
	return app.importPathsIntoFolder(selectedFilePaths, targetFolderRelPath)
}

// AddFolder opens a native folder picker and copies the selected folder into Synced Files.
func (app *App) AddFolder() (*FileImportResult, error) {
	// Let the user choose a source directory in the native dialog.
	selectedFolderPath, folderDialogError := runtime.OpenDirectoryDialog(app.ctx, runtime.OpenDialogOptions{
		Title: "Select a folder to add to FileSync",
	})
	if folderDialogError != nil {
		return nil, folderDialogError
	}
	if selectedFolderPath == "" {
		return &FileImportResult{Names: make([]string, 0), Errors: make([]string, 0)}, nil
	}
	return app.importPathsIntoFolder([]string{selectedFolderPath}, ""), nil
}

// CreateSyncFolder creates a new subfolder inside Synced Files and registers it with the watcher.
func (app *App) CreateSyncFolder(relativeFolderPath string) error {
	if app.syncFolderPath == "" {
		return fmt.Errorf("Synced Files is not ready")
	}
	cleanRelPath, pathError := validateSyncedRelativePath(relativeFolderPath)
	if pathError != nil {
		return fmt.Errorf("enter a valid folder name")
	}
	targetDir := filepath.Join(app.syncFolderPath, filepath.FromSlash(cleanRelPath))
	// Create the requested folder and any missing parent folders.
	if mkdirError := os.MkdirAll(targetDir, 0755); mkdirError != nil {
		return fmt.Errorf("create folder %s: %w", cleanRelPath, mkdirError)
	}
	if app.fileWatcher != nil {
		_ = app.fileWatcher.Add(targetDir)
	}
	if app.ctx != nil && app.ctx.Value("events") != nil {
		runtime.EventsEmit(app.ctx, "file-change", "Created folder: "+cleanRelPath)
	}
	app.emitSystemLog("info", "Workspace", "Created folder "+cleanRelPath)
	return nil
}

// DeleteSyncedFolder archives a folder before removing it from Synced Files.
func (app *App) DeleteSyncedFolder(folderRelPath string) error {
	if app.syncFolderPath == "" {
		return fmt.Errorf("Synced Files is not ready")
	}
	cleanRelPath, pathError := validateSyncedRelativePath(folderRelPath)
	if pathError != nil {
		return fmt.Errorf("select a valid folder name")
	}
	// Lock the workspace before checking and copying the folder.
	app.fileProcessingMutex.Lock()
	defer app.fileProcessingMutex.Unlock()
	folderPath, folderPathError := archiveWorkspacePath(app.syncFolderPath, cleanRelPath)
	if folderPathError != nil {
		return folderPathError
	}
	folderInfo, statErr := os.Stat(folderPath)
	if statErr != nil {
		if os.IsNotExist(statErr) {
			return fmt.Errorf("%s is no longer in Synced Files", cleanRelPath)
		}
		return statErr
	}
	if !folderInfo.IsDir() {
		return fmt.Errorf("%s is not a folder", cleanRelPath)
	}

	// Save the complete folder and its archive record before removing anything.
	if archiveError := app.saveFolderArchive(cleanRelPath, folderPath); archiveError != nil {
		return fmt.Errorf("archive folder %s: %w", cleanRelPath, archiveError)
	}

	// Suppress individual archive events because the folder already has one entry.
	_ = filepath.WalkDir(folderPath, func(walkPath string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return nil
		}
		suppressArchiveForPath(walkPath)
		if app.fileWatcher != nil && entry.IsDir() {
			_ = app.fileWatcher.Remove(walkPath)
		}
		return nil
	})
	if removeErr := os.RemoveAll(folderPath); removeErr != nil {
		app.notifyArchiveChange("")
		return fmt.Errorf("folder %s was archived but could not be fully removed: %w", cleanRelPath, removeErr)
	}
	app.notifyArchiveChange("Archived folder: " + cleanRelPath)
	app.emitSystemLog("info", "Archive", "Archived folder "+cleanRelPath)
	return nil
}

// MoveSyncedEntry moves an existing file or folder inside Synced Files into targetFolderRelPath ("" = root).
func (app *App) MoveSyncedEntry(sourceRelPath string, targetFolderRelPath string) (string, error) {
	if app.syncFolderPath == "" {
		return "", fmt.Errorf("Synced Files is not ready")
	}
	cleanSource, sourceErr := validateSyncedRelativePath(sourceRelPath)
	if sourceErr != nil {
		return "", fmt.Errorf("invalid source path")
	}
	cleanTarget := ""
	if strings.TrimSpace(targetFolderRelPath) != "" {
		var targetErr error
		cleanTarget, targetErr = validateSyncedRelativePath(targetFolderRelPath)
		if targetErr != nil {
			return "", fmt.Errorf("invalid target folder")
		}
	}

	sourceFull := filepath.Join(app.syncFolderPath, filepath.FromSlash(cleanSource))
	sourceInfo, statErr := os.Stat(sourceFull)
	if statErr != nil {
		return "", fmt.Errorf("source not found: %w", statErr)
	}
	if sourceInfo.IsDir() && (cleanTarget == cleanSource || strings.HasPrefix(cleanTarget, cleanSource+"/")) {
		return "", fmt.Errorf("cannot move a folder into itself")
	}

	baseName := filepath.Base(filepath.FromSlash(cleanSource))
	targetDirFull := app.syncFolderPath
	if cleanTarget != "" {
		targetDirFull = filepath.Join(app.syncFolderPath, filepath.FromSlash(cleanTarget))
		if mkdirErr := os.MkdirAll(targetDirFull, 0755); mkdirErr != nil {
			return "", fmt.Errorf("prepare target folder: %w", mkdirErr)
		}
	}

	destFull := filepath.Join(targetDirFull, baseName)
	if filepath.Clean(sourceFull) == filepath.Clean(destFull) {
		return cleanSource, nil
	}

	if _, existErr := os.Stat(destFull); existErr == nil {
		ext := filepath.Ext(baseName)
		stem := strings.TrimSuffix(baseName, ext)
		// Try numbered names when the move target is already taken.
		for index := 1; ; index++ {
			candidate := filepath.Join(targetDirFull, fmt.Sprintf("%s (%d)%s", stem, index, ext))
			if _, checkErr := os.Stat(candidate); os.IsNotExist(checkErr) {
				destFull = candidate
				break
			}
		}
	}

	if sourceInfo.IsDir() {
		_ = filepath.WalkDir(sourceFull, func(walkPath string, entry os.DirEntry, walkErr error) error {
			if walkErr == nil {
				suppressArchiveForPath(walkPath)
			}
			return nil
		})
	} else {
		suppressArchiveForPath(sourceFull)
	}

	if renameErr := os.Rename(sourceFull, destFull); renameErr != nil {
		return "", fmt.Errorf("move %s: %w", cleanSource, renameErr)
	}
	newRel, relErr := filepath.Rel(app.syncFolderPath, destFull)
	if relErr != nil {
		return "", relErr
	}
	newRelSlash := filepath.ToSlash(newRel)
	if sourceInfo.IsDir() {
		_ = filepath.WalkDir(destFull, func(walkPath string, entry os.DirEntry, walkErr error) error {
			if walkErr != nil {
				return nil
			}
			if entry.IsDir() && app.fileWatcher != nil {
				_ = app.fileWatcher.Add(walkPath)
			} else if entry.Type().IsRegular() {
				app.ScheduleFileProcessing(walkPath)
			}
			return nil
		})
	} else {
		app.ScheduleFileProcessing(destFull)
	}
	if app.ctx != nil && app.ctx.Value("events") != nil {
		runtime.EventsEmit(app.ctx, "file-change", fmt.Sprintf("Moved %s to %s", cleanSource, newRelSlash))
	}
	app.emitSystemLog("info", "Workspace", fmt.Sprintf("Moved %s -> %s", cleanSource, newRelSlash))
	return newRelSlash, nil
}

// importPathsIntoFolder copies files and folders into targetFolderRelPath inside Synced Files.
func (app *App) importPathsIntoFolder(selectedPaths []string, targetFolderRelPath string) *FileImportResult {
	result := &FileImportResult{Names: make([]string, 0), Errors: make([]string, 0)}
	seen := make(map[string]bool)

	destRoot := app.syncFolderPath
	if strings.TrimSpace(targetFolderRelPath) != "" {
		cleanTarget, targetErr := validateSyncedRelativePath(targetFolderRelPath)
		if targetErr != nil {
			result.Errors = append(result.Errors, "Invalid target folder")
			return result
		}
		destRoot = filepath.Join(app.syncFolderPath, filepath.FromSlash(cleanTarget))
		if mkdirErr := os.MkdirAll(destRoot, 0755); mkdirErr != nil {
			result.Errors = append(result.Errors, "Could not prepare target folder")
			return result
		}
	}

	// Import each selected path independently so one failure can be reported on its own.
	for _, selectedPath := range selectedPaths {
		info, statErr := os.Stat(selectedPath)
		if statErr != nil {
			result.Errors = append(result.Errors, "Could not import "+filepath.Base(selectedPath))
			continue
		}
		if info.IsDir() {
			importedFolderRel, importedFiles, folderErr := app.importDirectoryTree(selectedPath, destRoot)
			if folderErr != nil {
				result.Errors = append(result.Errors, fmt.Sprintf("Could not import folder %s: %v", filepath.Base(selectedPath), folderErr))
			}
			if importedFolderRel != "" && !seen[importedFolderRel] {
				result.Names = append(result.Names, importedFolderRel)
				seen[importedFolderRel] = true
			}
			for _, f := range importedFiles {
				if !seen[f] {
					seen[f] = true
				}
			}
			continue
		}
		if !info.Mode().IsRegular() {
			result.Errors = append(result.Errors, "Could not import "+filepath.Base(selectedPath))
			continue
		}
		relName := app.addSelectedFileToDir(selectedPath, destRoot)
		if relName == "" {
			result.Errors = append(result.Errors, "Could not import "+filepath.Base(selectedPath))
		} else if !seen[relName] {
			result.Names = append(result.Names, relName)
			seen[relName] = true
		}
	}

	if len(selectedPaths) > 0 {
		level := "info"
		if len(result.Errors) > 0 {
			level = "warn"
		}
		app.emitSystemLog(level, "Workspace", fmt.Sprintf("Imported %d item(s) into Synced Files", len(result.Names)))
	}
	return result
}

// importDirectoryTree recreates an imported folder tree and collects its file paths.
func (app *App) importDirectoryTree(sourceDir string, destParent string) (string, []string, error) {
	folderName := filepath.Base(sourceDir)
	destFolder := filepath.Join(destParent, folderName)
	// Create a matching folder before copying its contents.
	if mkdirErr := os.MkdirAll(destFolder, 0755); mkdirErr != nil {
		return "", nil, mkdirErr
	}
	if app.fileWatcher != nil {
		_ = app.fileWatcher.Add(destFolder)
	}
	importedFiles := make([]string, 0)
	walkErr := filepath.WalkDir(sourceDir, func(walkPath string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		relFromSource, relErr := filepath.Rel(sourceDir, walkPath)
		if relErr != nil || relFromSource == "." {
			return relErr
		}
		destPath := filepath.Join(destFolder, relFromSource)
		if entry.IsDir() {
			if mkErr := os.MkdirAll(destPath, 0755); mkErr != nil {
				return mkErr
			}
			if app.fileWatcher != nil {
				_ = app.fileWatcher.Add(destPath)
			}
			return nil
		}
		if !entry.Type().IsRegular() {
			return nil
		}
		if copiedRel := app.addSelectedFileToDir(walkPath, filepath.Dir(destPath)); copiedRel != "" {
			importedFiles = append(importedFiles, copiedRel)
		}
		return nil
	})
	relFolder, relErr := filepath.Rel(app.syncFolderPath, destFolder)
	if relErr != nil {
		return folderName, importedFiles, walkErr
	}
	return filepath.ToSlash(relFolder), importedFiles, walkErr
}

// addSelectedFileToDir copies a selected file into the requested workspace folder.
func (app *App) addSelectedFileToDir(selectFilePath string, targetDir string) string {
	// Create the destination directory before choosing a safe file name.
	if mkdirErr := os.MkdirAll(targetDir, 0755); mkdirErr != nil {
		return ""
	}
	destinationFilePath, ifFileAlreadyExists := GetAvailableFilePath(selectFilePath, targetDir)
	if !ifFileAlreadyExists {
		sourceFile, sourceFileOpenError := os.Open(selectFilePath)
		if sourceFileOpenError != nil {
			return ""
		}
		defer sourceFile.Close()

		destinationFile, destinationFileCreationError := os.Create(destinationFilePath)
		if destinationFileCreationError != nil {
			return ""
		}
		defer destinationFile.Close()

		_, fileCopyingError := io.Copy(destinationFile, sourceFile)
		destinationFileClosingError := destinationFile.Close()
		if fileCopyingError != nil || destinationFileClosingError != nil {
			os.Remove(destinationFilePath)
			return ""
		}
	}
	relPath, relErr := filepath.Rel(app.syncFolderPath, destinationFilePath)
	if relErr != nil {
		return filepath.Base(destinationFilePath)
	}
	return filepath.ToSlash(relPath)
}

// Rabindra Neupane
// SyncedFile describes a working file or folder inside Synced Files.
type SyncedFile struct {
	Name     string `json:"name"`
	Size     int64  `json:"size"`
	Modified string `json:"modified"`
	IsDir    bool   `json:"isDir"`
}

// Rabindra Neupane
// ListSyncedFiles walks Synced Files and returns folders and regular files with forward-slash relative paths.
func (app *App) ListSyncedFiles() ([]SyncedFile, error) {
	if app.syncFolderPath == "" {
		return nil, fmt.Errorf("Synced Files is not ready")
	}
	files := make([]SyncedFile, 0)
	folderSizes := make(map[string]int64)
	walkError := filepath.WalkDir(app.syncFolderPath, func(walkPath string, entry os.DirEntry, err error) error {
		if err != nil {
			if os.IsNotExist(err) {
				return nil
			}
			return err
		}
		if walkPath == app.syncFolderPath {
			return nil
		}
		if !entry.IsDir() && !entry.Type().IsRegular() {
			return nil
		}
		relPath, relErr := filepath.Rel(app.syncFolderPath, walkPath)
		if relErr != nil || relPath == "." {
			return relErr
		}
		info, infoErr := entry.Info()
		if os.IsNotExist(infoErr) {
			return nil
		}
		if infoErr != nil {
			return infoErr
		}
		relSlash := filepath.ToSlash(relPath)
		size := info.Size()
		if entry.IsDir() {
			size = 0
		} else {
			// Accumulate file bytes into every ancestor folder.
			for parent := relSlash; ; {
				slashIdx := strings.LastIndex(parent, "/")
				if slashIdx <= 0 {
					break
				}
				parent = parent[:slashIdx]
				folderSizes[parent] += size
			}
		}
		files = append(files, SyncedFile{
			Name:     relSlash,
			Size:     size,
			Modified: info.ModTime().UTC().Format(time.RFC3339Nano),
			IsDir:    entry.IsDir(),
		})
		return nil
	})
	if walkError != nil {
		return nil, fmt.Errorf("read Synced Files: %w", walkError)
	}
	for i := range files {
		if files[i].IsDir {
			files[i].Size = folderSizes[files[i].Name]
		}
	}
	sort.Slice(files, func(i, j int) bool {
		if files[i].IsDir != files[j].IsDir {
			return files[i].IsDir
		}
		return strings.ToLower(files[i].Name) < strings.ToLower(files[j].Name)
	})
	return files, nil
}

// Rabindra Neupane
// folderLaunchCommand selects the native file-manager command for one supported desktop system.
func folderLaunchCommand(operatingSystem string, folderPath string) (string, []string, error) {
	// Use File Explorer on Windows so folders never open in a web browser.
	switch operatingSystem {
	case "windows":
		return "explorer.exe", []string{folderPath}, nil
	case "darwin":
		return "open", []string{folderPath}, nil
	case "linux":
		return "xdg-open", []string{folderPath}, nil
	default:
		return "", nil, fmt.Errorf("opening folders is not supported on %s", operatingSystem)
	}
}

// WorkspaceFolderInfo describes one managed FileSync directory for the Settings page.
type WorkspaceFolderInfo struct {
	Key       string `json:"key"`
	Label     string `json:"label"`
	Path      string `json:"path"`
	SizeBytes int64  `json:"sizeBytes"`
}

// calculateDirectoryBytes adds up the sizes of files under a folder.
func calculateDirectoryBytes(dirPath string) int64 {
	// Accumulate the sizes of files found below this directory.
	var total int64
	_ = filepath.WalkDir(dirPath, func(_ string, entry os.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return nil
		}
		if info, infoErr := entry.Info(); infoErr == nil {
			total += info.Size()
		}
		return nil
	})
	return total
}

// workspaceFolderList returns the app folders and their sizes for Settings.
func (app *App) workspaceFolderList() ([]WorkspaceFolderInfo, error) {
	// Wait for the workspace to be initialized before resolving its folders.
	if app.syncFolderPath == "" {
		return nil, fmt.Errorf("Synced Files is not ready")
	}
	projectRoot := filepath.Dir(app.syncFolderPath)
	reconstructed := app.reconstructedFilesPath
	if reconstructed == "" {
		reconstructed = filepath.Join(projectRoot, "Reconstructed Files")
	}
	chunks := app.chunkStoragePath
	if chunks == "" {
		chunks = filepath.Join(projectRoot, "File Chunks")
	}
	return []WorkspaceFolderInfo{
		{Key: "synced", Label: "Synced Files", Path: app.syncFolderPath},
		{Key: "reconstructed", Label: "Reconstructed Files", Path: reconstructed},
		{Key: "conflict", Label: "Synced Files Conflict", Path: filepath.Join(projectRoot, "Synced Files Conflict")},
		{Key: "logs", Label: "Performance Logs", Path: filepath.Join(projectRoot, "Performance Logs")},
		{Key: "archive", Label: "Archive", Path: app.archiveFolderPath()},
		{Key: "chunks", Label: "File Chunks", Path: chunks},
	}, nil
}

// GetWorkspaceFolders returns the 6 FileSync directories, their local paths, and disk usage.
func (app *App) GetWorkspaceFolders() ([]WorkspaceFolderInfo, error) {
	// Load the app folder list before calculating sizes.
	folders, err := app.workspaceFolderList()
	if err != nil {
		return nil, err
	}
	for i := range folders {
		folders[i].SizeBytes = calculateDirectoryBytes(folders[i].Path)
	}
	return folders, nil
}

// OpenWorkspaceFolder opens one allowlisted FileSync directory in the OS file manager.
func (app *App) OpenWorkspaceFolder(folderKey string) error {
	// Look up the supported app folders before resolving the selected one.
	folders, err := app.workspaceFolderList()
	if err != nil {
		return err
	}
	var target *WorkspaceFolderInfo
	for i := range folders {
		if folders[i].Key == folderKey {
			target = &folders[i]
			break
		}
	}
	if target == nil {
		return fmt.Errorf("unknown folder key: %s", folderKey)
	}
	if mkdirErr := os.MkdirAll(target.Path, 0755); mkdirErr != nil {
		return fmt.Errorf("prepare %s folder: %w", target.Label, mkdirErr)
	}
	program, arguments, commandSelectionError := folderLaunchCommand(goruntime.GOOS, target.Path)
	if commandSelectionError != nil {
		return commandSelectionError
	}
	if folderOpeningError := exec.Command(program, arguments...).Start(); folderOpeningError != nil {
		return fmt.Errorf("open %s folder: %w", target.Label, folderOpeningError)
	}
	return nil
}

// Rabindra Neupane
// OpenSyncedFilesFolder opens the local FileSync working folder in the native file manager.
func (app *App) OpenSyncedFilesFolder() error {
	// Open the watched folder using the same action as Folder Settings.
	return app.OpenWorkspaceFolder("synced")
}

// SaveSyncedFileToComputer copies one workspace file (or zips a workspace folder) to a location chosen by the user.
func (app *App) SaveSyncedFileToComputer(fileName string) (string, error) {
	// Validate the selected path before opening the native Save dialog.
	cleanRelPath, pathError := validateSyncedRelativePath(fileName)
	if pathError != nil {
		return "", fmt.Errorf("select a valid file or folder name")
	}
	if app.syncFolderPath == "" || app.ctx == nil {
		return "", fmt.Errorf("Synced Files is not ready")
	}
	sourcePath := filepath.Join(app.syncFolderPath, filepath.FromSlash(cleanRelPath))
	sourceInformation, sourceStatError := os.Stat(sourcePath)
	if sourceStatError != nil {
		return "", fmt.Errorf("read synced item: %w", sourceStatError)
	}
	isDir := sourceInformation.IsDir()
	if !isDir && !sourceInformation.Mode().IsRegular() {
		return "", fmt.Errorf("%s is not a regular file or folder", cleanRelPath)
	}

	defaultDirectory := ""
	if homeDirectory, homeDirectoryError := os.UserHomeDir(); homeDirectoryError == nil {
		downloadsDirectory := filepath.Join(homeDirectory, "Downloads")
		if downloadsInformation, downloadsStatError := os.Stat(downloadsDirectory); downloadsStatError == nil && downloadsInformation.IsDir() {
			defaultDirectory = downloadsDirectory
		}
	}

	baseName := filepath.Base(sourcePath)
	dialogOptions := runtime.SaveDialogOptions{
		Title:            "Save FileSync file to computer",
		DefaultDirectory: defaultDirectory,
		DefaultFilename:  baseName,
	}
	if isDir {
		dialogOptions.Title = "Save FileSync folder as ZIP"
		dialogOptions.DefaultFilename = baseName + ".zip"
		dialogOptions.Filters = []runtime.FileFilter{{DisplayName: "ZIP Archive (*.zip)", Pattern: "*.zip"}}
	}

	destinationPath, saveDialogError := runtime.SaveFileDialog(app.ctx, dialogOptions)
	if saveDialogError != nil {
		return "", fmt.Errorf("choose save location: %w", saveDialogError)
	}
	if destinationPath == "" {
		return "", nil
	}
	if isDir && !strings.EqualFold(filepath.Ext(destinationPath), ".zip") {
		destinationPath += ".zip"
	}

	absSourcePath, sourcePathError := filepath.Abs(sourcePath)
	absDestinationPath, destinationPathError := filepath.Abs(destinationPath)
	if sourcePathError == nil && destinationPathError == nil && filepath.Clean(absSourcePath) == filepath.Clean(absDestinationPath) {
		return "", fmt.Errorf("choose a folder outside Synced Files")
	}

	app.fileProcessingMutex.Lock()
	defer app.fileProcessingMutex.Unlock()
	if isDir {
		if zipError := writeFolderZipToComputer(sourcePath, destinationPath, false); zipError != nil {
			return "", zipError
		}
		app.emitSystemLog("info", "Workspace", "Downloaded folder "+cleanRelPath+" as ZIP")
		return destinationPath, nil
	}
	if fileSavingError := copyFileToComputer(sourcePath, destinationPath, sourceInformation.Mode()); fileSavingError != nil {
		return "", fileSavingError
	}
	app.emitSystemLog("info", "Workspace", "Downloaded "+cleanRelPath+" to the computer")
	return destinationPath, nil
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
// copyFileToComputer writes a complete temporary copy before atomically replacing the chosen destination.
func copyFileToComputer(sourcePath string, destinationPath string, sourceMode os.FileMode) error {
	// Open the source only after the caller holds the workspace processing lock.
	sourceFile, sourceOpeningError := os.Open(sourcePath)
	if sourceOpeningError != nil {
		return sourceOpeningError
	}
	defer sourceFile.Close()
	// Create the temporary output beside the requested destination for an atomic rename.
	destinationDirectory := filepath.Dir(destinationPath)
	temporaryFile, temporaryFileError := os.CreateTemp(destinationDirectory, ".filesync-download-*")
	if temporaryFileError != nil {
		return temporaryFileError
	}
	temporaryPath := temporaryFile.Name()
	defer os.Remove(temporaryPath)
	// Stream source bytes to disk and preserve the source permission mode when possible.
	if _, copyError := io.Copy(temporaryFile, sourceFile); copyError != nil {
		temporaryFile.Close()
		return copyError
	}
	if permissionError := temporaryFile.Chmod(sourceMode.Perm()); permissionError != nil {
		temporaryFile.Close()
		return permissionError
	}
	if closeError := temporaryFile.Close(); closeError != nil {
		return closeError
	}
	// Move any existing destination aside only after the replacement copy is complete.
	backupPath := ""
	if destinationInformation, destinationStatError := os.Stat(destinationPath); destinationStatError == nil {
		// Reject a folder selection because only a file can be replaced safely.
		if destinationInformation.IsDir() {
			return fmt.Errorf("choose a file name, not a folder")
		}
		backupFile, backupCreationError := os.CreateTemp(destinationDirectory, ".filesync-backup-*")
		if backupCreationError != nil {
			return backupCreationError
		}
		backupPath = backupFile.Name()
		if closeError := backupFile.Close(); closeError != nil {
			return closeError
		}
		if removeError := os.Remove(backupPath); removeError != nil {
			return removeError
		}
		if backupMoveError := os.Rename(destinationPath, backupPath); backupMoveError != nil {
			return backupMoveError
		}
		defer os.Remove(backupPath)
	} else if !os.IsNotExist(destinationStatError) {
		return destinationStatError
	}
	// Publish the completed copy and restore the prior file if publishing fails.
	if replaceError := os.Rename(temporaryPath, destinationPath); replaceError != nil {
		if backupPath != "" {
			_ = os.Rename(backupPath, destinationPath)
		}
		return replaceError
	}
	return nil
}
