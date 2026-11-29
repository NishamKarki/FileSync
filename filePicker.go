/////// AUTHOR : Nisham Karki

package main

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	goruntime "runtime"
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
	return app.importFiles(selectedFilePaths), nil
}

// Rabindra Neupane
// AddDroppedFiles imports files dropped onto the Sync Workspace.
func (app *App) AddDroppedFiles(selectedFilePaths []string) *FileImportResult {
	// Reuse the same safe import workflow as the native file picker.
	return app.importFiles(selectedFilePaths)
}

// Rabindra Neupane
// importFiles copies a set of valid files into Synced Files and reports each result.
func (app *App) importFiles(selectedFilePaths []string) *FileImportResult {
	// Create separate result lists for imported files and failed imports.
	result := &FileImportResult{Names: make([]string, 0), Errors: make([]string, 0)}
	// Track imported names so the result does not contain duplicates.
	seen := make(map[string]bool)
	// Import every file selected in the system dialog.
	for _, selectedFilePath := range selectedFilePaths {
		// Reject folders because the current transfer protocol handles files only.
		fileInformation, fileStatError := os.Stat(selectedFilePath)
		if fileStatError != nil || !fileInformation.Mode().IsRegular() {
			result.Errors = append(result.Errors, "Could not import "+filepath.Base(selectedFilePath))
			continue
		}
		// Copy or select this file inside Synced Files.
		name := app.addSelectedFile(selectedFilePath)
		// Record a failure or add the successfully imported name once.
		if name == "" {
			result.Errors = append(result.Errors, "Could not import "+filepath.Base(selectedFilePath))
		} else if !seen[name] {
			result.Names = append(result.Names, name)
			seen[name] = true
		}
	}
	// Record one summary for the complete import operation without exposing source paths.
	if len(selectedFilePaths) > 0 {
		level := "info"
		if len(result.Errors) > 0 {
			level = "warn"
		}
		app.emitSystemLog(level, "Workspace", fmt.Sprintf("Imported %d of %d selected file(s)", len(result.Names), len(selectedFilePaths)))
	}
	// Return all successful imports and individual failures.
	return result
}

// Rabindra Neupane
// addSelectedFile copies one selected file or selects its existing Synced Files copy.
// File copy: Nisham Karki. Existing-file handling: Rabindra Neupane.
func (app *App) addSelectedFile(selectFilePath string) string {

	// Check for an existing copy or find an available destination name.
	destinationFilePath, ifFileAlreadyExists :=
		GetAvailableFilePath(
			selectFilePath,
			app.syncFolderPath,
		)

	// Return the existing synced copy without overwriting it.
	if ifFileAlreadyExists {

		fmt.Println(
			filepath.Base(destinationFilePath),
			"selected from Synced Files",
		)

		return filepath.Base(destinationFilePath)
	}

	// Open the outside source file for reading.
	sourceFile, sourceFileOpenError :=
		os.Open(selectFilePath)

	if sourceFileOpenError != nil {
		return ""
	}

	// Close the source file when copying finishes.
	defer sourceFile.Close()

	// Create the new destination file.
	destinationFile, destinationFileCreationError :=
		os.Create(destinationFilePath)

	if destinationFileCreationError != nil {
		return ""
	}

	// Close the destination if the copy exits before the explicit close below.
	defer destinationFile.Close()

	// Copy all bytes and remove a partial destination when copying fails.
	_, fileCopyingError := io.Copy(destinationFile, sourceFile)
	destinationFileClosingError := destinationFile.Close()
	if fileCopyingError != nil || destinationFileClosingError != nil {
		// Remove incomplete output so it is not shown as a synced file.
		os.Remove(destinationFilePath)
		return ""
	}

	fmt.Println(
		filepath.Base(destinationFilePath),
		"copied successfully",
	)

	// Return the imported file name used by the frontend selection list.
	return filepath.Base(destinationFilePath)
}

// Rabindra Neupane
// SyncedFile describes a working file, without claiming it matches a remote peer.
type SyncedFile struct {
	Name     string `json:"name"`
	Size     int64  `json:"size"`
	Modified string `json:"modified"`
}

// Rabindra Neupane
// ListSyncedFiles reads the working folder directly; no metadata schema changes.
// The current sync protocol supports files in this folder, not nested folders.
func (app *App) ListSyncedFiles() ([]SyncedFile, error) {
	// Check that application startup prepared the working folder.
	if app.syncFolderPath == "" {
		return nil, fmt.Errorf("Synced Files is not ready")
	}
	// Read the current entries directly from Synced Files.
	directoryEntries, directoryReadingError := os.ReadDir(app.syncFolderPath)
	if directoryReadingError != nil {
		return nil, fmt.Errorf("read Synced Files: %w", directoryReadingError)
	}
	// Create the file list with enough capacity for all directory entries.
	files := make([]SyncedFile, 0, len(directoryEntries))
	// Inspect every entry and keep only normal files.
	for _, entry := range directoryEntries {
		// Skip folders and other non-file entries.
		if !entry.Type().IsRegular() {
			continue
		}
		// Read file size and modification time for the frontend table.
		fileInformation, informationReadingError := entry.Info()
		// Ignore a file that disappeared during the directory scan.
		if os.IsNotExist(informationReadingError) {
			continue
		}
		// Stop when file details fail for another reason.
		if informationReadingError != nil {
			return nil, fmt.Errorf("read file details: %w", informationReadingError)
		}
		// Add the file using a stable UTC modification timestamp.
		files = append(files, SyncedFile{Name: entry.Name(), Size: fileInformation.Size(), Modified: fileInformation.ModTime().UTC().Format(time.RFC3339Nano)})
	}
	// Return the complete current Synced Files list.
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

// Rabindra Neupane
// OpenSyncedFilesFolder opens the local FileSync working folder in the native file manager.
func (app *App) OpenSyncedFilesFolder() error {
	// Check that startup created the local working folder.
	if app.syncFolderPath == "" {
		return fmt.Errorf("Synced Files is not ready")
	}
	// Confirm that the known workspace path still exists as a folder.
	folderInformation, folderStatError := os.Stat(app.syncFolderPath)
	if folderStatError != nil {
		return fmt.Errorf("read Synced Files folder: %w", folderStatError)
	}
	if !folderInformation.IsDir() {
		return fmt.Errorf("Synced Files path is not a folder")
	}
	// Select the native file manager without accepting a path from the frontend.
	program, arguments, commandSelectionError := folderLaunchCommand(goruntime.GOOS, app.syncFolderPath)
	if commandSelectionError != nil {
		return commandSelectionError
	}
	// Start the file manager asynchronously so the desktop UI remains responsive.
	if folderOpeningError := exec.Command(program, arguments...).Start(); folderOpeningError != nil {
		return fmt.Errorf("open Synced Files folder: %w", folderOpeningError)
	}
	return nil
}

// Rabindra Neupane
// SaveSyncedFileToComputer copies one workspace file to a location chosen by the user.
func (app *App) SaveSyncedFileToComputer(fileName string) (string, error) {
	// Reject paths so the frontend can save only a direct file from Synced Files.
	if fileName == "" || fileName == "." || fileName == ".." || filepath.Base(fileName) != fileName {
		return "", fmt.Errorf("select a valid file name")
	}
	// Check that Wails startup prepared the workspace and native dialog context.
	if app.syncFolderPath == "" || app.ctx == nil {
		return "", fmt.Errorf("Synced Files is not ready")
	}
	// Read the known source file before showing it in the save workflow.
	sourcePath := filepath.Join(app.syncFolderPath, fileName)
	sourceInformation, sourceStatError := os.Stat(sourcePath)
	if sourceStatError != nil {
		return "", fmt.Errorf("read synced file: %w", sourceStatError)
	}
	if !sourceInformation.Mode().IsRegular() {
		return "", fmt.Errorf("%s is not a regular file", fileName)
	}
	// Prefer Downloads when it exists, while allowing the user to choose any location.
	defaultDirectory := ""
	if homeDirectory, homeDirectoryError := os.UserHomeDir(); homeDirectoryError == nil {
		downloadsDirectory := filepath.Join(homeDirectory, "Downloads")
		if downloadsInformation, downloadsStatError := os.Stat(downloadsDirectory); downloadsStatError == nil && downloadsInformation.IsDir() {
			defaultDirectory = downloadsDirectory
		}
	}
	// Let the operating system collect the destination and handle overwrite confirmation.
	destinationPath, saveDialogError := runtime.SaveFileDialog(app.ctx, runtime.SaveDialogOptions{
		Title:            "Save FileSync file to computer",
		DefaultDirectory: defaultDirectory,
		DefaultFilename:  fileName,
	})
	if saveDialogError != nil {
		return "", fmt.Errorf("choose save location: %w", saveDialogError)
	}
	// Treat canceling the native dialog as a successful no-op.
	if destinationPath == "" {
		return "", nil
	}
	// Prevent the save destination from replacing the active workspace source.
	absSourcePath, sourcePathError := filepath.Abs(sourcePath)
	absDestinationPath, destinationPathError := filepath.Abs(destinationPath)
	if sourcePathError == nil && destinationPathError == nil && filepath.Clean(absSourcePath) == filepath.Clean(absDestinationPath) {
		return "", fmt.Errorf("choose a folder outside Synced Files")
	}
	// Keep FileSync operations from changing the source while its copy is written.
	app.fileProcessingMutex.Lock()
	defer app.fileProcessingMutex.Unlock()
	// Copy through a temporary file so an incomplete save never replaces the chosen file.
	if fileSavingError := copyFileToComputer(sourcePath, destinationPath, sourceInformation.Mode()); fileSavingError != nil {
		return "", fileSavingError
	}
	app.emitSystemLog("info", "Workspace", "Downloaded "+fileName+" to the computer")
	return destinationPath, nil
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
