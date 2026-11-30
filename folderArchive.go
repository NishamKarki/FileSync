// Author: Rabindra Neupane

package main

import (
	"archive/zip"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Identify archive entries created by removing a folder.
const folderArchiveReason = "folder deleted"

// archiveWorkspacePath resolves a workspace path without following links inside it.
func archiveWorkspacePath(workspacePath, relativePath string) (string, error) {
	if _, err := filepath.Localize(relativePath); err != nil {
		return "", fmt.Errorf("invalid workspace directory: %w", err)
	}
	// Check each existing component before letting a delete or restore use the path.
	path := workspacePath
	// Reject path components that could escape the workspace.
	for _, component := range strings.Split(relativePath, "/") {
		path = filepath.Join(path, component)
		info, statError := os.Lstat(path)
		if statError != nil && !os.IsNotExist(statError) {
			return "", statError
		}
		if statError == nil && !info.IsDir() {
			return "", fmt.Errorf("%s is not a regular directory", path)
		}
	}
	return path, nil
}

// saveFolderArchive saves a ZIP and commits its Archive entry before workspace removal.
func (app *App) saveFolderArchive(relativePath, sourcePath string) error {
	// Check that Archive is ready before writing the snapshot.
	if app.db == nil {
		return fmt.Errorf("database is not ready")
	}
	archiveFolder := app.archiveFolderPath()
	if err := os.MkdirAll(archiveFolder, 0755); err != nil {
		return err
	}
	archivedAt := time.Now().UTC()
	folderName := filepath.Base(sourcePath)
	archivePath := uniquePath(archiveFolder, archivedAt.Local().Format("2006-01-02 15-04-05")+" "+folderName+".zip")
	if err := writeFolderZipToComputer(sourcePath, archivePath, true); err != nil {
		return err
	}
	// Clean up an unregistered snapshot if verification or the database write fails.
	saved := false
	defer func() {
		if !saved {
			_ = os.Chmod(archivePath, 0644)
			_ = os.Remove(archivePath)
		}
	}()
	contentHash, err := hashStoredFile(archivePath)
	if err != nil {
		return err
	}
	info, err := os.Stat(archivePath)
	if err != nil {
		return err
	}
	if err := os.Chmod(archivePath, 0444); err != nil {
		return err
	}

	// Read retention settings before taking the database connection for the transaction.
	autoDeleteDays := archiveAutoDeleteChoices[app.getAppSetting(archiveAutoDeleteSettingKey, archiveAutoDeleteDefault)]
	retainUntil := archivedAt.AddDate(0, 0, max(autoDeleteDays, minimumArchiveLockDays))
	deviceID := app.localDeviceID()
	ctx := context.Background()
	tx, err := app.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	// Save one row and its audit event so Archive can display and restore the folder.
	result, err := tx.ExecContext(ctx, `INSERT INTO archived_files
		(file_id, file_name, archive_path, size, content_hash, reason, device_id, archived_at, retain_until, status, auto_delete)
		VALUES (?,?,?,?,?,?,?,?,?,?,?)`, relativePath, folderName, archivePath, info.Size(), contentHash,
		folderArchiveReason, deviceID, archivedAt.Format(time.RFC3339), retainUntil.Format(time.RFC3339),
		archiveStatusOK, boolToInt(autoDeleteDays > 0))
	if err != nil {
		return err
	}
	archiveID, err := result.LastInsertId()
	if err != nil {
		return err
	}
	if err := logArchiveEvent(tx, archiveID, "archived", "Saved folder tree as a SHA-256 fingerprinted ZIP", deviceID); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	saved = true
	return nil
}

// restoreFolderArchive verifies and restores a folder at its original workspace location.
func (app *App) restoreFolderArchive(archiveID int64, archivePath, relativePath, storedHash string) (string, error) {
	// Lock the workspace while staging the folder and choosing its final name.
	app.fileProcessingMutex.Lock()
	defer app.fileProcessingMutex.Unlock()
	_, _, _, _, status, _, err := app.loadArchiveRow(archiveID)
	if err != nil {
		return "", err
	}
	if status != archiveStatusOK {
		return "", fmt.Errorf("this folder copy is %s, so it cannot be restored", status)
	}
	cleanPath, err := validateSyncedRelativePath(relativePath)
	if err != nil {
		return "", err
	}
	parentRelative := filepath.ToSlash(filepath.Dir(cleanPath))
	parent, err := archiveWorkspacePath(app.syncFolderPath, parentRelative)
	if err != nil {
		return "", err
	}
	// Verify the ZIP before extracting it outside the watched workspace.
	currentHash, err := hashStoredFile(archivePath)
	if err != nil || currentHash != storedHash {
		return "", fmt.Errorf("the archived folder no longer matches its fingerprint")
	}
	stagingPath, err := os.MkdirTemp(app.archiveFolderPath(), "restoring-folder-*")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(stagingPath)
	folderName := filepath.Base(cleanPath)
	if err := extractArchivedFolder(archivePath, stagingPath, folderName); err != nil {
		return "", err
	}
	currentHash, err = hashStoredFile(archivePath)
	if err != nil || currentHash != storedHash {
		return "", fmt.Errorf("the archived folder changed during restore")
	}

	// Recreate the original parent and find a name that does not replace existing content.
	if err := os.MkdirAll(parent, 0755); err != nil {
		return "", err
	}
	restoredPath := filepath.Join(parent, folderName)
	// Choose a free name before restoring the folder into the workspace.
	for index := 1; ; index++ {
		_, statError := os.Lstat(restoredPath)
		if os.IsNotExist(statError) {
			break
		}
		if statError != nil {
			return "", statError
		}
		suffix := " (restored)"
		if index > 1 {
			suffix = fmt.Sprintf(" (restored %d)", index)
		}
		restoredPath = filepath.Join(parent, folderName+suffix)
	}
	restoredRelative, err := filepath.Rel(app.syncFolderPath, restoredPath)
	if err != nil {
		return "", err
	}
	restoredRelative = filepath.ToSlash(restoredRelative)

	// Publish the complete tree and record the restore before removing the ZIP.
	if err := os.Rename(stagingPath, restoredPath); err != nil {
		return "", err
	}
	if _, err := app.db.ExecContext(context.Background(),
		"UPDATE archived_files SET status = ?, restored_as = ?, finished_at = ? WHERE id = ?",
		archiveStatusRestored, restoredRelative, time.Now().UTC().Format(time.RFC3339), archiveID); err != nil {
		return "", fmt.Errorf("folder restored to %s but the archive record could not be updated: %w", restoredRelative, err)
	}
	_ = os.Chmod(archivePath, 0644)
	_ = os.Remove(archivePath)
	app.logArchiveEventNow(archiveID, "restored", "Restored folder as "+restoredRelative)
	app.notifyArchiveChange("Restored folder: " + restoredRelative)
	app.emitSystemLog("info", "Archive", "Restored folder "+restoredRelative+" to Synced Files")
	return restoredRelative, nil
}

// extractArchivedFolder restores ZIP entries within a private staging directory.
func extractArchivedFolder(archivePath, stagingPath, folderName string) error {
	// Open the ZIP and restrict all writes to the staging directory.
	archive, err := zip.OpenReader(archivePath)
	if err != nil {
		return err
	}
	defer archive.Close()
	root, err := os.OpenRoot(stagingPath)
	if err != nil {
		return err
	}
	defer root.Close()
	// Extract each archived entry through the staging directory's restricted root.
	for _, entry := range archive.File {
		// Check the expected top-level folder and reject invalid or special entries.
		entryName := strings.TrimSuffix(entry.Name, "/")
		if entryName == folderName && entry.FileInfo().IsDir() {
			continue
		}
		relativeName, validPrefix := strings.CutPrefix(entryName, folderName+"/")
		localName, pathError := filepath.Localize(relativeName)
		if !validPrefix || pathError != nil || localName == "." {
			return fmt.Errorf("invalid archived folder entry %q", entry.Name)
		}
		if entry.FileInfo().IsDir() {
			if err := root.MkdirAll(localName, 0755); err != nil {
				return err
			}
			continue
		}
		if !entry.Mode().IsRegular() {
			return fmt.Errorf("unsupported archived folder entry %q", entry.Name)
		}
		if err := root.MkdirAll(filepath.Dir(localName), 0755); err != nil {
			return err
		}
		// Copy each file completely so ZIP read errors abort the entire restore.
		reader, err := entry.Open()
		if err != nil {
			return err
		}
		output, err := root.OpenFile(localName, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0644)
		if err != nil {
			reader.Close()
			return err
		}
		_, copyError := io.Copy(output, reader)
		if err := errors.Join(copyError, output.Close(), reader.Close()); err != nil {
			return err
		}
	}
	return nil
}
