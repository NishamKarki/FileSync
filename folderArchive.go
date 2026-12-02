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

const folderArchiveReason = "folder deleted"

// archiveWorkspacePath walks relativePath beneath workspacePath and verifies each component is a real directory.
func archiveWorkspacePath(workspacePath, relativePath string) (string, error) {
	if _, err := filepath.Localize(relativePath); err != nil {
		return "", fmt.Errorf("invalid workspace directory: %w", err)
	}
	cur := workspacePath
	for _, seg := range strings.Split(relativePath, "/") {
		cur = filepath.Join(cur, seg)
		stat, err := os.Lstat(cur)
		switch {
		case err != nil && !os.IsNotExist(err):
			return "", err
		case err == nil && !stat.IsDir():
			return "", fmt.Errorf("%s is not a regular directory", cur)
		}
	}
	return cur, nil
}

// saveFolderArchive packages a workspace directory into a read-only SHA-256 ZIP and logs it in SQLite.
func (app *App) saveFolderArchive(relativePath, sourcePath string) error {
	if app.db == nil {
		return fmt.Errorf("database is not ready")
	}
	archiveDir := app.archiveFolderPath()
	if err := os.MkdirAll(archiveDir, 0755); err != nil {
		return err
	}

	nowUTC := time.Now().UTC()
	dirBase := filepath.Base(sourcePath)
	zipPath := uniquePath(archiveDir, nowUTC.Local().Format("2006-01-02 15-04-05")+" "+dirBase+".zip")
	if err := writeFolderZipToComputer(sourcePath, zipPath, true); err != nil {
		return err
	}

	committed := false
	defer func() {
		if !committed {
			_ = os.Chmod(zipPath, 0644)
			_ = os.Remove(zipPath)
		}
	}()

	digest, err := hashStoredFile(zipPath)
	if err != nil {
		return err
	}
	zipStat, err := os.Stat(zipPath)
	if err != nil {
		return err
	}
	if err := os.Chmod(zipPath, 0444); err != nil {
		return err
	}

	retentionDays := archiveAutoDeleteChoices[app.getAppSetting(archiveAutoDeleteSettingKey, archiveAutoDeleteDefault)]
	lockUntil := nowUTC.AddDate(0, 0, max(retentionDays, minimumArchiveLockDays))
	devID := app.localDeviceID()
	ctx := context.Background()

	tx, err := app.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	res, err := tx.ExecContext(ctx, `INSERT INTO archived_files
		(file_id, file_name, archive_path, size, content_hash, reason, device_id, archived_at, retain_until, status, auto_delete)
		VALUES (?,?,?,?,?,?,?,?,?,?,?)`,
		relativePath, dirBase, zipPath, zipStat.Size(), digest,
		folderArchiveReason, devID, nowUTC.Format(time.RFC3339), lockUntil.Format(time.RFC3339),
		archiveStatusOK, boolToInt(retentionDays > 0),
	)
	if err != nil {
		return err
	}
	rowID, err := res.LastInsertId()
	if err != nil {
		return err
	}
	if err := logArchiveEvent(tx, rowID, "archived", "Saved folder tree as a SHA-256 fingerprinted ZIP", devID); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	committed = true
	return nil
}

// restoreFolderArchive validates an archived folder ZIP and extracts it back to Synced Files.
func (app *App) restoreFolderArchive(archiveID int64, archivePath, relativePath, storedHash string) (string, error) {
	app.fileProcessingMutex.Lock()
	defer app.fileProcessingMutex.Unlock()

	_, _, _, _, status, _, err := app.loadArchiveRow(archiveID)
	if err != nil {
		return "", err
	}
	if status != archiveStatusOK {
		return "", fmt.Errorf("this folder copy is %s, so it cannot be restored", status)
	}
	cleanRel, err := validateSyncedRelativePath(relativePath)
	if err != nil {
		return "", err
	}
	parentRel := filepath.ToSlash(filepath.Dir(cleanRel))
	parentDir, err := archiveWorkspacePath(app.syncFolderPath, parentRel)
	if err != nil {
		return "", err
	}

	diskDigest, err := hashStoredFile(archivePath)
	if err != nil || diskDigest != storedHash {
		return "", fmt.Errorf("the archived folder no longer matches its fingerprint")
	}

	stageDir, err := os.MkdirTemp(app.archiveFolderPath(), "restoring-folder-*")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(stageDir)

	dirName := filepath.Base(cleanRel)
	if err := extractArchivedFolder(archivePath, stageDir, dirName); err != nil {
		return "", err
	}
	diskDigest, err = hashStoredFile(archivePath)
	if err != nil || diskDigest != storedHash {
		return "", fmt.Errorf("the archived folder changed during restore")
	}

	if err := os.MkdirAll(parentDir, 0755); err != nil {
		return "", err
	}
	destDir, err := pickAvailableRestoreDir(parentDir, dirName)
	if err != nil {
		return "", err
	}
	restoredRel, err := filepath.Rel(app.syncFolderPath, destDir)
	if err != nil {
		return "", err
	}
	restoredRel = filepath.ToSlash(restoredRel)

	if err := os.Rename(stageDir, destDir); err != nil {
		return "", err
	}
	if _, err := app.db.ExecContext(context.Background(),
		"UPDATE archived_files SET status = ?, restored_as = ?, finished_at = ? WHERE id = ?",
		archiveStatusRestored, restoredRel, time.Now().UTC().Format(time.RFC3339), archiveID,
	); err != nil {
		return "", fmt.Errorf("folder restored to %s but the archive record could not be updated: %w", restoredRel, err)
	}
	_ = os.Chmod(archivePath, 0644)
	_ = os.Remove(archivePath)
	app.logArchiveEventNow(archiveID, "restored", "Restored folder as "+restoredRel)
	app.notifyArchiveChange("Restored folder: " + restoredRel)
	app.emitSystemLog("info", "Archive", "Restored folder "+restoredRel+" to Synced Files")
	return restoredRel, nil
}

func pickAvailableRestoreDir(parentDir, baseName string) (string, error) {
	candidate := filepath.Join(parentDir, baseName)
	for attempt := 1; ; attempt++ {
		_, err := os.Lstat(candidate)
		if os.IsNotExist(err) {
			return candidate, nil
		}
		if err != nil {
			return "", err
		}
		tag := " (restored)"
		if attempt > 1 {
			tag = fmt.Sprintf(" (restored %d)", attempt)
		}
		candidate = filepath.Join(parentDir, baseName+tag)
	}
}

// extractArchivedFolder unpacks an archived folder ZIP using an os.Root confined to stagingPath.
func extractArchivedFolder(archivePath, stagingPath, folderName string) error {
	zr, err := zip.OpenReader(archivePath)
	if err != nil {
		return err
	}
	defer zr.Close()

	confinedRoot, err := os.OpenRoot(stagingPath)
	if err != nil {
		return err
	}
	defer confinedRoot.Close()

	for _, f := range zr.File {
		trimmed := strings.TrimSuffix(f.Name, "/")
		if trimmed == folderName && f.FileInfo().IsDir() {
			continue
		}
		rel, ok := strings.CutPrefix(trimmed, folderName+"/")
		localRel, locErr := filepath.Localize(rel)
		if !ok || locErr != nil || localRel == "." {
			return fmt.Errorf("invalid archived folder entry %q", f.Name)
		}
		if f.FileInfo().IsDir() {
			if err := confinedRoot.MkdirAll(localRel, 0755); err != nil {
				return err
			}
			continue
		}
		if !f.Mode().IsRegular() {
			return fmt.Errorf("unsupported archived folder entry %q", f.Name)
		}
		if err := confinedRoot.MkdirAll(filepath.Dir(localRel), 0755); err != nil {
			return err
		}
		if err := copyZipEntryToRoot(confinedRoot, localRel, f); err != nil {
			return err
		}
	}
	return nil
}

func copyZipEntryToRoot(root *os.Root, relPath string, entry *zip.File) error {
	src, err := entry.Open()
	if err != nil {
		return err
	}
	dst, err := root.OpenFile(relPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0644)
	if err != nil {
		src.Close()
		return err
	}
	_, copyErr := io.Copy(dst, src)
	return errors.Join(copyErr, dst.Close(), src.Close())
}
