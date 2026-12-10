// Author: Rabindra Neupane
//
// Folder-level Archive support for FileSync.
//
// This file packages deleted workspace directories into ZIP archives, records
// those archives in SQLite, verifies them with SHA-256, and restores them
// through a confined staging directory before making them visible in Synced Files.
//
// Folder restoration is designed to fail safely: archive fingerprints are checked
// before and after extraction, ZIP paths are confined to a temporary root, and
// existing workspace folders are never overwritten automatically.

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
//
// Each path component is inspected with Lstat before the final path is returned.
// This prevents a workspace directory path from unexpectedly traversing through
// a non-directory filesystem object while archive operations are resolving it.
func archiveWorkspacePath(workspacePath, relativePath string) (string, error) {
	// Convert the slash-separated relative path into a form valid for the host OS.
	// Invalid or non-local path syntax is rejected before filesystem traversal begins.
	if _, err := filepath.Localize(relativePath); err != nil {
		return "", fmt.Errorf("invalid workspace directory: %w", err)
	}

	// Start from the trusted workspace root and resolve one component at a time.
	cur := workspacePath
	for _, seg := range strings.Split(relativePath, "/") {
		cur = filepath.Join(cur, seg)

		// Use Lstat so path components themselves are inspected rather than
		// automatically following their final target.
		stat, err := os.Lstat(cur)
		switch {
		// Propagate filesystem errors other than a missing component.
		case err != nil && !os.IsNotExist(err):
			return "", err

		// Existing components must be directories because the path is being used
		// as part of a managed workspace directory hierarchy.
		case err == nil && !stat.IsDir():
			return "", fmt.Errorf("%s is not a regular directory", cur)
		}
	}

	return cur, nil
}

// saveFolderArchive packages a workspace directory into a read-only SHA-256 ZIP and logs it in SQLite.
//
// The ZIP is fully written and fingerprinted before the database record is
// committed. If any step fails before commit, the newly created archive file
// is removed so the filesystem and archive database do not disagree.
func (app *App) saveFolderArchive(relativePath, sourcePath string) error {
	// Folder archives require SQLite because retention, status, fingerprint,
	// and audit information are stored alongside the physical ZIP.
	if app.db == nil {
		return fmt.Errorf("database is not ready")
	}

	// Ensure the Archive directory exists before creating the ZIP.
	archiveDir := app.archiveFolderPath()
	if err := os.MkdirAll(archiveDir, 0755); err != nil {
		return err
	}

	// Use a timestamp plus the original folder name for a recognizable archive
	// filename. uniquePath prevents two archives from colliding on disk.
	nowUTC := time.Now().UTC()
	dirBase := filepath.Base(sourcePath)
	zipPath := uniquePath(archiveDir, nowUTC.Local().Format("2006-01-02 15-04-05")+" "+dirBase+".zip")

	// Strict ZIP mode requires every supported source entry to be captured and
	// detects files that change while the archive is being written.
	if err := writeFolderZipToComputer(sourcePath, zipPath, true); err != nil {
		return err
	}

	// Until the database transaction commits successfully, treat the ZIP as
	// temporary. Any later failure removes it to avoid leaving an untracked archive.
	committed := false
	defer func() {
		if !committed {
			_ = os.Chmod(zipPath, 0644)
			_ = os.Remove(zipPath)
		}
	}()

	// Calculate a whole-ZIP SHA-256 digest after the archive has been finalized.
	// This fingerprint is later used to detect corruption or modification.
	digest, err := hashStoredFile(zipPath)
	if err != nil {
		return err
	}

	// Capture the final archive size for UI display and archive metadata.
	zipStat, err := os.Stat(zipPath)
	if err != nil {
		return err
	}

	// Make the stored ZIP read-only after hashing so accidental local changes are
	// less likely while the archive remains retained.
	if err := os.Chmod(zipPath, 0444); err != nil {
		return err
	}

	// Determine the user-selected retention period, but always respect the
	// minimum archive lock so recently archived data cannot disappear too soon.
	retentionDays := archiveAutoDeleteChoices[app.getAppSetting(archiveAutoDeleteSettingKey, archiveAutoDeleteDefault)]
	lockUntil := nowUTC.AddDate(0, 0, max(retentionDays, minimumArchiveLockDays))
	devID := app.localDeviceID()
	ctx := context.Background()

	// Store the archive row and its corresponding audit event atomically.
	tx, err := app.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	// Record the physical path, SHA-256 fingerprint, size, source device,
	// retention deadline, status, and automatic-delete policy.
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

	// Capture the new archive ID so the audit event references the same row.
	rowID, err := res.LastInsertId()
	if err != nil {
		return err
	}

	// Add the initial archive-history event inside the same transaction.
	if err := logArchiveEvent(tx, rowID, "archived", "Saved folder tree as a SHA-256 fingerprinted ZIP", devID); err != nil {
		return err
	}

	// Commit metadata only after the ZIP, hash, permissions, and log entry are valid.
	if err := tx.Commit(); err != nil {
		return err
	}

	// Mark success so the deferred cleanup keeps the committed archive file.
	committed = true
	return nil
}

// restoreFolderArchive validates an archived folder ZIP and extracts it back to Synced Files.
//
// Restoration is serialized with other file-processing work, verifies the stored
// SHA-256 before and after extraction, stages the folder outside Synced Files,
// and then publishes it with a single rename into a non-colliding destination.
func (app *App) restoreFolderArchive(archiveID int64, archivePath, relativePath, storedHash string) (string, error) {
	// Prevent concurrent watcher/file-processing operations from changing the
	// target workspace while restoration is underway.
	app.fileProcessingMutex.Lock()
	defer app.fileProcessingMutex.Unlock()

	// Reload the archive record instead of trusting stale UI state.
	// Only an archive still marked healthy can be restored.
	_, _, _, _, status, _, err := app.loadArchiveRow(archiveID)
	if err != nil {
		return "", err
	}
	if status != archiveStatusOK {
		return "", fmt.Errorf("this folder copy is %s, so it cannot be restored", status)
	}

	// Normalize the stored workspace-relative folder path before resolving where
	// the restored directory should return.
	cleanRel, err := validateSyncedRelativePath(relativePath)
	if err != nil {
		return "", err
	}

	// Resolve the parent directory separately because the archived folder itself
	// may no longer exist inside Synced Files.
	parentRel := filepath.ToSlash(filepath.Dir(cleanRel))
	parentDir, err := archiveWorkspacePath(app.syncFolderPath, parentRel)
	if err != nil {
		return "", err
	}

	// Verify the archive against its database fingerprint before reading any ZIP
	// entries. A modified or damaged archive is never extracted.
	diskDigest, err := hashStoredFile(archivePath)
	if err != nil || diskDigest != storedHash {
		return "", fmt.Errorf("the archived folder no longer matches its fingerprint")
	}

	// Extract into a temporary directory under Archive first. Nothing becomes
	// visible in Synced Files until all archive entries have been validated.
	stageDir, err := os.MkdirTemp(app.archiveFolderPath(), "restoring-folder-*")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(stageDir)

	// The ZIP is expected to contain one top-level folder matching the original name.
	dirName := filepath.Base(cleanRel)
	if err := extractArchivedFolder(archivePath, stageDir, dirName); err != nil {
		return "", err
	}

	// Re-hash the ZIP after extraction. This catches a file that was modified
	// concurrently while FileSync was reading it.
	diskDigest, err = hashStoredFile(archivePath)
	if err != nil || diskDigest != storedHash {
		return "", fmt.Errorf("the archived folder changed during restore")
	}

	// Ensure the original parent hierarchy exists before selecting the destination.
	if err := os.MkdirAll(parentDir, 0755); err != nil {
		return "", err
	}

	// Avoid overwriting an existing folder by selecting "restored" name variants
	// when the original location is already occupied.
	destDir, err := pickAvailableRestoreDir(parentDir, dirName)
	if err != nil {
		return "", err
	}

	// Convert the final destination into FileSync's workspace-relative format
	// before committing archive metadata.
	restoredRel, err := filepath.Rel(app.syncFolderPath, destDir)
	if err != nil {
		return "", err
	}
	restoredRel = filepath.ToSlash(restoredRel)

	// Publish the fully extracted staging directory into Synced Files only after
	// all ZIP validation and destination checks have succeeded.
	if err := os.Rename(stageDir, destDir); err != nil {
		return "", err
	}

	// Mark the archive restored and remember the actual final workspace name.
	// If this metadata update fails, the restored directory is left in place and
	// the error clearly reports that only the record update failed.
	if _, err := app.db.ExecContext(context.Background(),
		"UPDATE archived_files SET status = ?, restored_as = ?, finished_at = ? WHERE id = ?",
		archiveStatusRestored, restoredRel, time.Now().UTC().Format(time.RFC3339), archiveID,
	); err != nil {
		return "", fmt.Errorf("folder restored to %s but the archive record could not be updated: %w", restoredRel, err)
	}

	// Once the folder has been restored successfully, the retained ZIP is no
	// longer needed. Make it writable again before deleting it.
	_ = os.Chmod(archivePath, 0644)
	_ = os.Remove(archivePath)

	// Record the restoration in archive history, refresh the UI, and add a
	// system-log entry describing where the folder returned.
	app.logArchiveEventNow(archiveID, "restored", "Restored folder as "+restoredRel)
	app.notifyArchiveChange("Restored folder: " + restoredRel)
	app.emitSystemLog("info", "Archive", "Restored folder "+restoredRel+" to Synced Files")

	return restoredRel, nil
}

// pickAvailableRestoreDir returns an unused directory path for a restored folder.
//
// The original name is preferred. If that location already exists, FileSync
// tries "(restored)", "(restored 2)", and subsequent numbered variants rather
// than overwriting an existing workspace directory.
func pickAvailableRestoreDir(parentDir, baseName string) (string, error) {
	// Start with the exact original folder name.
	candidate := filepath.Join(parentDir, baseName)

	for attempt := 1; ; attempt++ {
		// Lstat checks whether anything already occupies the destination path.
		_, err := os.Lstat(candidate)
		if os.IsNotExist(err) {
			return candidate, nil
		}
		if err != nil {
			return "", err
		}

		// The first collision uses "(restored)"; later collisions receive numbers.
		tag := " (restored)"
		if attempt > 1 {
			tag = fmt.Sprintf(" (restored %d)", attempt)
		}

		candidate = filepath.Join(parentDir, baseName+tag)
	}
}

// extractArchivedFolder unpacks an archived folder ZIP using an os.Root confined to stagingPath.
//
// os.Root confines filesystem operations to the temporary restore directory.
// Every ZIP entry is additionally required to remain beneath the expected
// top-level folder and must represent either a directory or regular file.
func extractArchivedFolder(archivePath, stagingPath, folderName string) error {
	// Open the ZIP structure without extracting anything yet.
	zr, err := zip.OpenReader(archivePath)
	if err != nil {
		return err
	}
	defer zr.Close()

	// Open a confined filesystem root so created paths cannot escape stagingPath.
	confinedRoot, err := os.OpenRoot(stagingPath)
	if err != nil {
		return err
	}
	defer confinedRoot.Close()

	// Validate and extract every ZIP entry independently.
	for _, f := range zr.File {
		// Strip a directory's trailing slash before checking its logical path.
		trimmed := strings.TrimSuffix(f.Name, "/")

		// The ZIP's top-level directory corresponds to the staging root itself,
		// so no nested directory needs to be created for that entry.
		if trimmed == folderName && f.FileInfo().IsDir() {
			continue
		}

		// Every remaining entry must begin with the expected folder name.
		// Remove that prefix and localize the remainder for safe OS access.
		rel, ok := strings.CutPrefix(trimmed, folderName+"/")
		localRel, locErr := filepath.Localize(rel)
		if !ok || locErr != nil || localRel == "." {
			return fmt.Errorf("invalid archived folder entry %q", f.Name)
		}

		// Recreate directory entries inside the confined staging root.
		if f.FileInfo().IsDir() {
			if err := confinedRoot.MkdirAll(localRel, 0755); err != nil {
				return err
			}
			continue
		}

		// Reject symlinks or other special ZIP entries. Folder archives are
		// restored only as normal directories and regular files.
		if !f.Mode().IsRegular() {
			return fmt.Errorf("unsupported archived folder entry %q", f.Name)
		}

		// Ensure the parent hierarchy exists before creating the file.
		if err := confinedRoot.MkdirAll(filepath.Dir(localRel), 0755); err != nil {
			return err
		}

		// Copy the ZIP entry into a newly created file under the confined root.
		if err := copyZipEntryToRoot(confinedRoot, localRel, f); err != nil {
			return err
		}
	}

	return nil
}

// copyZipEntryToRoot streams one ZIP file entry into a new regular file beneath an os.Root.
//
// O_EXCL prevents extraction from silently replacing another staged file with
// the same path, and errors from copying or closing either handle are combined.
func copyZipEntryToRoot(root *os.Root, relPath string, entry *zip.File) error {
	// Open the compressed ZIP entry for reading.
	src, err := entry.Open()
	if err != nil {
		return err
	}

	// Create a brand-new file inside the confined restore root.
	// O_EXCL ensures duplicate ZIP entries cannot overwrite one another.
	dst, err := root.OpenFile(relPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0644)
	if err != nil {
		src.Close()
		return err
	}

	// Stream the contents and return any copy or close failures together so no
	// extraction error is accidentally hidden by cleanup.
	_, copyErr := io.Copy(dst, src)
	return errors.Join(copyErr, dst.Close(), src.Close())
}
