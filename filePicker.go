/////// AUTHOR : Nisham Karki

package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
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
	// Create separate result lists for imported files and failed imports.
	result := &FileImportResult{Names: make([]string, 0), Errors: make([]string, 0)}
	// Track imported names so the result does not contain duplicates.
	seen := make(map[string]bool)
	// Import every file selected in the system dialog.
	for _, selectedFilePath := range selectedFilePaths {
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
	// Return all successful imports and individual failures.
	return result, nil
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
// FileIntegrityDetails exposes verified local metadata for the workspace inspector.
type FileIntegrityDetails struct {
	FileName       string  `json:"fileName"`
	SHA256         string  `json:"sha256"`
	SyncState      string  `json:"syncState"`
	ChunkSize      int     `json:"chunkSize"`
	TotalChunks    int     `json:"totalChunks"`
	VerifiedChunks int     `json:"verifiedChunks"`
	LastSyncedAt   string  `json:"lastSyncedAt"`
	BytesSaved     float64 `json:"lastBytesSavedPercent"`
}

// Rabindra Neupane
// GetFileIntegrityDetails reads one safe workspace file and its recorded chunk metadata.
func (app *App) GetFileIntegrityDetails(fileName string) (*FileIntegrityDetails, error) {
	// Validate the name before joining it to the workspace path.
	if fileName == "" || filepath.Base(fileName) != fileName {
		return nil, fmt.Errorf("select a valid file name")
	}
	// Read the current file so the displayed hash always matches disk contents.
	filePath := filepath.Join(app.syncFolderPath, fileName)
	fileInfo, statError := os.Stat(filePath)
	if statError != nil || !fileInfo.Mode().IsRegular() {
		return nil, fmt.Errorf("read synced file: %w", statError)
	}
	fileHash, hashError := HashFileOnDisk(filePath)
	if hashError != nil {
		return nil, hashError
	}
	// Start with deterministic on-disk chunk counts before optional database lookups.
	chunkSize := app.effectiveChunkSize()
	totalChunks := int((fileInfo.Size() + int64(chunkSize) - 1) / int64(chunkSize))
	details := &FileIntegrityDetails{FileName: fileName, SHA256: fileHash, SyncState: "local-only", ChunkSize: chunkSize, TotalChunks: totalChunks}
	// Report a currently running outgoing transfer before reading persisted state.
	if _, syncing := app.activeTransfers.Load(fileName); syncing {
		details.SyncState = "syncing"
	}
	if app.db == nil {
		return details, nil
	}
	// Bound database reads so an inspector never blocks the user interface indefinitely.
	queryContext, cancelQuery := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancelQuery()
	// Check unresolved conflicts first because they take precedence over hash state.
	var openConflictCount int
	if conflictQueryError := app.db.QueryRowContext(queryContext, `SELECT COUNT(*) FROM conflicts WHERE file_id = ? AND status = 'open'`, fileName).Scan(&openConflictCount); conflictQueryError != nil {
		return nil, fmt.Errorf("read conflict state: %w", conflictQueryError)
	}
	// Read the latest saved base and version metadata for synchronization state.
	var baseHash, contentHash, updatedAt string
	queryError := app.db.QueryRowContext(queryContext, `SELECT COALESCE(f.last_synced_hash, ''), COALESCE(v.content_hash, ''), COALESCE(f.updated_at, '') FROM files f LEFT JOIN file_versions v ON v.file_id=f.id AND v.version_number=f.current_version WHERE f.id=?`, fileName).Scan(&baseHash, &contentHash, &updatedAt)
	if queryError != nil && !errors.Is(queryError, sql.ErrNoRows) {
		return nil, fmt.Errorf("read file integrity metadata: %w", queryError)
	}
	if openConflictCount > 0 {
		details.SyncState = "conflict-detected"
	} else if _, syncing := app.activeTransfers.Load(fileName); syncing {
		details.SyncState = "syncing"
	} else if _, failed := app.failedTransfers.Load(fileName); failed {
		details.SyncState = "failed"
	} else if baseHash != "" {
		details.LastSyncedAt = updatedAt
		if baseHash == fileHash && contentHash == fileHash {
			details.SyncState = "up-to-date"
		} else {
			details.SyncState = "modified-locally"
		}
	}
	// Read the recorded current-version chunk hashes before trusting cached chunk files.
	chunkRows, chunkQueryError := app.db.QueryContext(queryContext, `SELECT c.chunk_index, c.chunk_hash FROM files f JOIN file_versions v ON v.file_id = f.id AND v.version_number = f.current_version JOIN chunks c ON c.file_version_id = v.id WHERE f.id = ? ORDER BY c.chunk_index`, fileName)
	if chunkQueryError != nil {
		return nil, fmt.Errorf("read recorded chunks: %w", chunkQueryError)
	}
	defer chunkRows.Close()
	for chunkRows.Next() {
		var chunkIndex int
		var expectedHash string
		if chunkScanError := chunkRows.Scan(&chunkIndex, &expectedHash); chunkScanError != nil {
			return nil, fmt.Errorf("read recorded chunk: %w", chunkScanError)
		}
		// Count only a cached chunk that still matches its recorded SHA-256 hash.
		cachedHash, cachedHashError := hashStoredFile(filepath.Join(app.chunkStoragePath, fileName, fmt.Sprintf("chunk_%d.chunk", chunkIndex)))
		if cachedHashError == nil && cachedHash == expectedHash {
			details.VerifiedChunks++
		}
	}
	if chunkIterationError := chunkRows.Err(); chunkIterationError != nil {
		return nil, fmt.Errorf("iterate recorded chunks: %w", chunkIterationError)
	}
	// Read the latest successful incremental saving percentage when it is available.
	if savings, savingsFound := app.latestBytesSavedPercent(fileName); savingsFound {
		details.BytesSaved = savings
	}
	return details, nil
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
