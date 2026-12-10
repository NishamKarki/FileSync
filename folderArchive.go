// Author: Rabindra Neupane
//
// Folder deletion archiving and safe ZIP restoration, confining directory
// traversal and archive extraction strictly inside managed workspace roots.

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

// saveFolderArchive packages a deleted workspace folder into a read-only ZIP,
// hashes it with SHA-256, and records the archive row and audit event atomically.
func (syncAppHost *App) saveFolderArchive(folderRelPath, folderDiskPath string) error {
	if syncAppHost.localMetadataDatabase == nil {
		return fmt.Errorf("database is not ready")
	}

	// Ensure the Archive folder exists and choose a collision-free ZIP path.
	archiveRootDir := syncAppHost.archiveFolderPath()
	if dirEnsureErr := os.MkdirAll(archiveRootDir, 0755); dirEnsureErr != nil {
		return dirEnsureErr
	}
	archiveStampUtc := time.Now().UTC()
	folderBaseName := filepath.Base(folderDiskPath)
	targetZipPath := findUnusedPath(archiveRootDir, archiveStampUtc.Local().Format("2006-01-02 15-04-05")+" "+folderBaseName+".zip")

	// Export the folder strictly so concurrent edits abort archive creation.
	if zipExportErr := exportFolderZIP(folderDiskPath, targetZipPath, true); zipExportErr != nil {
		return zipExportErr
	}

	// Clean up the created ZIP if SQLite commit fails after this point.
	archiveTxCommitted := false
	defer func() {
		if !archiveTxCommitted {
			_ = os.Chmod(targetZipPath, 0644)
			_ = os.Remove(targetZipPath)
		}
	}()

	// Fingerprint and lock the finalized ZIP read-only before recording metadata.
	zipHexDigest, zipHashErr := hashStoredFile(targetZipPath)
	if zipHashErr != nil {
		return zipHashErr
	}
	zipStatInfo, zipStatErr := os.Stat(targetZipPath)
	if zipStatErr != nil {
		return zipStatErr
	}
	if zipChmodErr := os.Chmod(targetZipPath, 0444); zipChmodErr != nil {
		return zipChmodErr
	}

	// Compute retention lock duration respecting minimumRetentionDays.
	retentionDayCount := archiveRetentionChoices[syncAppHost.getAppSetting(archiveRetentionKey, defaultArchiveRetention)]
	retainUntilUtc := archiveStampUtc.AddDate(0, 0, max(retentionDayCount, minimumRetentionDays))
	originDeviceID := syncAppHost.localDeviceID()
	bgCallCtx := context.Background()

	// Insert the archived_files row and its initial audit event in one transaction.
	sqliteTxHandle, txBeginErr := syncAppHost.localMetadataDatabase.BeginTx(bgCallCtx, nil)
	if txBeginErr != nil {
		return txBeginErr
	}
	defer sqliteTxHandle.Rollback()

	insertExecRes, rowInsertErr := sqliteTxHandle.ExecContext(bgCallCtx, `INSERT INTO archived_files
		(file_id, file_name, archive_path, size, content_hash, reason, device_id, archived_at, retain_until, status, auto_delete)
		VALUES (?,?,?,?,?,?,?,?,?,?,?)`,
		folderRelPath, folderBaseName, targetZipPath, zipStatInfo.Size(), zipHexDigest,
		folderArchiveReason, originDeviceID, archiveStampUtc.Format(time.RFC3339), retainUntilUtc.Format(time.RFC3339),
		archiveStatusOK, boolToInt(retentionDayCount > 0),
	)
	if rowInsertErr != nil {
		return rowInsertErr
	}

	insertedRowID, lastIdErr := insertExecRes.LastInsertId()
	if lastIdErr != nil {
		return lastIdErr
	}
	if eventLogErr := logArchiveEvent(sqliteTxHandle, insertedRowID, "archived", "Saved folder tree as a SHA-256 fingerprinted ZIP", originDeviceID); eventLogErr != nil {
		return eventLogErr
	}
	if txCommitErr := sqliteTxHandle.Commit(); txCommitErr != nil {
		return txCommitErr
	}

	archiveTxCommitted = true
	return nil
}

// restoreFolderArchive verifies the stored ZIP SHA-256, extracts entries into
// an isolated staging directory, and atomically installs the restored folder.
func (syncAppHost *App) restoreFolderArchive(targetArchiveID int64, storedZipPath, folderRelPath, expectedZipHash string) (string, error) {
	syncAppHost.fileProcessingMutex.Lock()
	defer syncAppHost.fileProcessingMutex.Unlock()

	// Reload the archive row to verify it is still healthy and restorable.
	_, _, _, _, currentStateTag, _, rowLoadErr := syncAppHost.loadArchiveRow(targetArchiveID)
	if rowLoadErr != nil {
		return "", rowLoadErr
	}
	if currentStateTag != archiveStatusOK {
		return "", fmt.Errorf("this folder copy is %s, so it cannot be restored", currentStateTag)
	}

	// Validate the relative path and verify parent directory components on disk.
	cleanFolderRel, pathValidErr := validateWorkspacePath(folderRelPath)
	if pathValidErr != nil {
		return "", pathValidErr
	}
	parentRelPath := filepath.ToSlash(filepath.Dir(cleanFolderRel))
	resolvedParentDir, parentCheckErr := archiveWorkspacePath(syncAppHost.syncFolderPath, parentRelPath)
	if parentCheckErr != nil {
		return "", parentCheckErr
	}

	// Verify the archived ZIP's SHA-256 before extracting into staging.
	diskZipDigest, zipHashErr := hashStoredFile(storedZipPath)
	if zipHashErr != nil || diskZipDigest != expectedZipHash {
		return "", fmt.Errorf("the archived folder no longer matches its fingerprint")
	}

	stagingTempDir, stageMkdirErr := os.MkdirTemp(syncAppHost.archiveFolderPath(), "restoring-folder-*")
	if stageMkdirErr != nil {
		return "", stageMkdirErr
	}
	defer os.RemoveAll(stagingTempDir)

	folderBaseName := filepath.Base(cleanFolderRel)
	if zipExtractErr := extractArchivedFolder(storedZipPath, stagingTempDir, folderBaseName); zipExtractErr != nil {
		return "", zipExtractErr
	}

	// Re-hash the ZIP after extraction to detect concurrent tampering.
	diskZipDigest, zipHashErr = hashStoredFile(storedZipPath)
	if zipHashErr != nil || diskZipDigest != expectedZipHash {
		return "", fmt.Errorf("the archived folder changed during restore")
	}

	// Choose a non-colliding destination path and move the staged folder in.
	if parentMkdirErr := os.MkdirAll(resolvedParentDir, 0755); parentMkdirErr != nil {
		return "", parentMkdirErr
	}
	finalDestDir, destPickErr := chooseRestoreDirectory(resolvedParentDir, folderBaseName)
	if destPickErr != nil {
		return "", destPickErr
	}
	restoredRelPath, relCalcErr := filepath.Rel(syncAppHost.syncFolderPath, finalDestDir)
	if relCalcErr != nil {
		return "", relCalcErr
	}
	restoredRelPath = filepath.ToSlash(restoredRelPath)

	if moveFolderErr := os.Rename(stagingTempDir, finalDestDir); moveFolderErr != nil {
		return "", moveFolderErr
	}

	// Update SQLite archive status, delete the consumed ZIP, and notify the UI.
	if _, dbUpdateErr := syncAppHost.localMetadataDatabase.ExecContext(context.Background(),
		"UPDATE archived_files SET status = ?, restored_as = ?, finished_at = ? WHERE id = ?",
		archiveStatusRestored, restoredRelPath, time.Now().UTC().Format(time.RFC3339), targetArchiveID,
	); dbUpdateErr != nil {
		return "", fmt.Errorf("folder restored to %s but the archive record could not be updated: %w", restoredRelPath, dbUpdateErr)
	}

	_ = os.Chmod(storedZipPath, 0644)
	_ = os.Remove(storedZipPath)
	syncAppHost.recordArchiveEvent(targetArchiveID, "restored", "Restored folder as "+restoredRelPath)
	syncAppHost.notifyArchiveChange("Restored folder: " + restoredRelPath)
	syncAppHost.emitSystemLog("info", "Archive", "Restored folder "+restoredRelPath+" to Synced Files")
	return restoredRelPath, nil
}

// archiveWorkspacePath inspects each component of folderRelPath under
// workspaceRootDir via Lstat to ensure every existing segment is a directory.
func archiveWorkspacePath(workspaceRootDir, folderRelPath string) (string, error) {
	if _, localizePathErr := filepath.Localize(folderRelPath); localizePathErr != nil {
		return "", fmt.Errorf("invalid workspace directory: %w", localizePathErr)
	}

	// Traverse segment by segment with Lstat to prevent non-directory traversal.
	currentWalkPath := workspaceRootDir
	for _, pathSegment := range strings.Split(folderRelPath, "/") {
		currentWalkPath = filepath.Join(currentWalkPath, pathSegment)
		segmentStatInfo, lstatErr := os.Lstat(currentWalkPath)
		switch {
		case lstatErr != nil && !os.IsNotExist(lstatErr):
			return "", lstatErr
		case lstatErr == nil && !segmentStatInfo.IsDir():
			return "", fmt.Errorf("%s is not a regular directory", currentWalkPath)
		}
	}
	return currentWalkPath, nil
}

// chooseRestoreDirectory selects an unused directory name inside parentFolderDir,
// appending "(restored)" or "(restored N)" when collisions exist.
func chooseRestoreDirectory(parentFolderDir, targetBaseName string) (string, error) {
	candidateDirPath := filepath.Join(parentFolderDir, targetBaseName)
	for suffixNum := 1; ; suffixNum++ {
		_, lstatErr := os.Lstat(candidateDirPath)
		if os.IsNotExist(lstatErr) {
			return candidateDirPath, nil
		}
		if lstatErr != nil {
			return "", lstatErr
		}

		// Append numbered "(restored)" labels on subsequent collision probes.
		collisionSuffix := " (restored)"
		if suffixNum > 1 {
			collisionSuffix = fmt.Sprintf(" (restored %d)", suffixNum)
		}
		candidateDirPath = filepath.Join(parentFolderDir, targetBaseName+collisionSuffix)
	}
}

// extractArchivedFolder unpacks storedZipPath into stagingRootDir through a
// confined os.Root, rejecting entries outside expectedTopName or non-regular files.
func extractArchivedFolder(storedZipPath, stagingRootDir, expectedTopName string) error {
	zipArchiveReader, zipOpenErr := zip.OpenReader(storedZipPath)
	if zipOpenErr != nil {
		return zipOpenErr
	}
	defer zipArchiveReader.Close()

	// Confine all directory and file writes strictly inside stagingRootDir.
	confinedStageRoot, rootOpenErr := os.OpenRoot(stagingRootDir)
	if rootOpenErr != nil {
		return rootOpenErr
	}
	defer confinedStageRoot.Close()

	for _, zipEntryItem := range zipArchiveReader.File {
		trimmedEntryName := strings.TrimSuffix(zipEntryItem.Name, "/")
		if trimmedEntryName == expectedTopName && zipEntryItem.FileInfo().IsDir() {
			continue
		}

		// Strip the expected top folder prefix and verify OS-local safety.
		subEntryRel, hasTopPrefix := strings.CutPrefix(trimmedEntryName, expectedTopName+"/")
		safeLocalRel, localizePathErr := filepath.Localize(subEntryRel)
		if !hasTopPrefix || localizePathErr != nil || safeLocalRel == "." {
			return fmt.Errorf("invalid archived folder entry %q", zipEntryItem.Name)
		}

		// Recreate directories or extract regular files under confinedStageRoot.
		if zipEntryItem.FileInfo().IsDir() {
			if subDirErr := confinedStageRoot.MkdirAll(safeLocalRel, 0755); subDirErr != nil {
				return subDirErr
			}
			continue
		}
		if !zipEntryItem.Mode().IsRegular() {
			return fmt.Errorf("unsupported archived folder entry %q", zipEntryItem.Name)
		}
		if parentDirErr := confinedStageRoot.MkdirAll(filepath.Dir(safeLocalRel), 0755); parentDirErr != nil {
			return parentDirErr
		}
		if entryWriteErr := extractArchiveEntry(confinedStageRoot, safeLocalRel, zipEntryItem); entryWriteErr != nil {
			return entryWriteErr
		}
	}
	return nil
}

// extractArchiveEntry copies one regular ZIP file entry into a newly created
// exclusive file inside confinedStageRoot and joins any copy/close errors.
func extractArchiveEntry(confinedStageRoot *os.Root, safeLocalRel string, zipEntryItem *zip.File) error {
	entryStreamReader, entryOpenErr := zipEntryItem.Open()
	if entryOpenErr != nil {
		return entryOpenErr
	}

	// Open with O_EXCL so duplicate ZIP entries never overwrite each other.
	destFileHandle, destOpenErr := confinedStageRoot.OpenFile(safeLocalRel, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0644)
	if destOpenErr != nil {
		entryStreamReader.Close()
		return destOpenErr
	}

	// Stream contents and combine any read, write, or close errors.
	_, streamCopyErr := io.Copy(destFileHandle, entryStreamReader)
	return errors.Join(streamCopyErr, destFileHandle.Close(), entryStreamReader.Close())
}
