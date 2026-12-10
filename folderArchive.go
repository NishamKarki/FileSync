// Author: Rabindra Neupane

// Folders are archived as ZIP files so their relative layout can be restored.
// Extraction resolves each entry beneath the selected restore directory.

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

// archiveWorkspacePath walks archiveRelativePath beneath restoreWorkspacePath and verifies each component is a real directory.
//
// Each path component is inspected with Lstat before the final path is returned.
// This prevents a workspace directory path from unexpectedly traversing through
// a non-directory filesystem object while archive operations are resolving it.
func archiveWorkspacePath(restoreWorkspacePath, archiveRelativePath string) (string, error) {
	// Convert the slash-separated relative path into a form valid for the host OS.
	// Invalid or non-local path syntax is rejected before filesystem traversal begins.
	if _, operationLocalizeError := filepath.Localize(archiveRelativePath); operationLocalizeError != nil {
		return "", fmt.Errorf("invalid workspace directory: %w", operationLocalizeError)
	}

	// Start from the trusted workspace root and resolve one component at a time.
	workspacePathCur := restoreWorkspacePath
	for _, workspacePathSeg := range strings.Split(archiveRelativePath, "/") {
		workspacePathCur = filepath.Join(workspacePathCur, workspacePathSeg)

		// Use Lstat so path components themselves are inspected rather than
		// automatically following their final target.
		currentFileInfo, pathInspectionError := os.Lstat(workspacePathCur)
		switch {
		// Propagate filesystem errors other than a missing component.
		case pathInspectionError != nil && !os.IsNotExist(pathInspectionError):
			return "", pathInspectionError

		// Existing components must be directories because the path is being used
		// as part of a managed workspace directory hierarchy.
		case pathInspectionError == nil && !currentFileInfo.IsDir():
			return "", fmt.Errorf("%s is not a regular directory", workspacePathCur)
		}
	}

	return workspacePathCur, nil
}

// saveFolderArchive packages a workspace directory into a read-only SHA-256 ZIP and logs it in SQLite.
//
// The ZIP is fully written and fingerprinted before the database record is
// committed. If any step fails before commit, the newly created archive file
// is removed so the filesystem and archive database do not disagree.
func (fileSyncApplication *App) saveFolderArchive(archiveRelativePath, archiveSourcePath string) error {
	// Folder archives require SQLite because retention, status, fingerprint,
	// and audit information are stored alongside the physical ZIP.
	if fileSyncApplication.localMetadataDatabase == nil {
		return fmt.Errorf("database is not ready")
	}

	// Ensure the Archive directory exists before creating the ZIP.
	archiveStorageDirectory := fileSyncApplication.archiveFolderPath()
	if mkdirAllError := os.MkdirAll(archiveStorageDirectory, 0755); mkdirAllError != nil {
		return mkdirAllError
	}

	// Use a timestamp plus the original folder name for a recognizable archive
	// filename. findUnusedPath prevents two archives from colliding on disk.
	archiveNowUtc := time.Now().UTC()
	archiveDirBase := filepath.Base(archiveSourcePath)
	archiveZIPPath := findUnusedPath(archiveStorageDirectory, archiveNowUtc.Local().Format("2006-01-02 15-04-05")+" "+archiveDirBase+".zip")

	// Strict ZIP mode requires every supported source entry to be captured and
	// detects files that change while the archive is being written.
	if exportFolderError := exportFolderZIP(archiveSourcePath, archiveZIPPath, true); exportFolderError != nil {
		return exportFolderError
	}

	// Until the database transaction commits successfully, treat the ZIP as
	// temporary. Any later failure removes it to avoid leaving an untracked archive.
	folderArchiveCommitted := false
	defer func() {
		if !folderArchiveCommitted {
			_ = os.Chmod(archiveZIPPath, 0644)
			_ = os.Remove(archiveZIPPath)
		}
	}()

	// Calculate a whole-ZIP SHA-256 digest after the archive has been finalized.
	// This fingerprint is later used to detect corruption or modification.
	computedFileDigest, hashStoredError := hashStoredFile(archiveZIPPath)
	if hashStoredError != nil {
		return hashStoredError
	}

	// Capture the final archive size for UI display and archive metadata.
	archiveZIPStat, hashStoredError := os.Stat(archiveZIPPath)
	if hashStoredError != nil {
		return hashStoredError
	}

	// Make the stored ZIP read-only after hashing so accidental local changes are
	// less likely while the archive remains retained.
	if operationChmodError := os.Chmod(archiveZIPPath, 0444); operationChmodError != nil {
		return operationChmodError
	}

	// Determine the user-selected retention period, but always respect the
	// minimum archive lock so recently archived data cannot disappear too soon.
	archiveRetentionDays := archiveRetentionChoices[fileSyncApplication.getAppSetting(archiveRetentionKey, defaultArchiveRetention)]
	archiveLockUntil := archiveNowUtc.AddDate(0, 0, max(archiveRetentionDays, minimumRetentionDays))
	archiveDevID := fileSyncApplication.localDeviceID()
	activeRequestContext := context.Background()

	// Store the archive row and its corresponding audit event atomically.
	activeDatabaseTransaction, hashStoredError := fileSyncApplication.localMetadataDatabase.BeginTx(activeRequestContext, nil)
	if hashStoredError != nil {
		return hashStoredError
	}
	defer activeDatabaseTransaction.Rollback()

	// Record the physical path, SHA-256 fingerprint, size, source device,
	// retention deadline, status, and automatic-delete policy.
	currentOperationResult, hashStoredError := activeDatabaseTransaction.ExecContext(activeRequestContext, `INSERT INTO archived_files
		(file_id, file_name, archive_path, size, content_hash, reason, device_id, archived_at, retain_until, status, auto_delete)
		VALUES (?,?,?,?,?,?,?,?,?,?,?)`,
		archiveRelativePath, archiveDirBase, archiveZIPPath, archiveZIPStat.Size(), computedFileDigest,
		folderArchiveReason, archiveDevID, archiveNowUtc.Format(time.RFC3339), archiveLockUntil.Format(time.RFC3339),
		archiveStatusOK, boolToInt(archiveRetentionDays > 0),
	)
	if hashStoredError != nil {
		return hashStoredError
	}

	// Capture the new archive ID so the audit event references the same row.
	restoreRowID, hashStoredError := currentOperationResult.LastInsertId()
	if hashStoredError != nil {
		return hashStoredError
	}

	// Add the initial archive-history event inside the same transaction.
	if logArchiveError := logArchiveEvent(activeDatabaseTransaction, restoreRowID, "archived", "Saved folder tree as a SHA-256 fingerprinted ZIP", archiveDevID); logArchiveError != nil {
		return logArchiveError
	}

	// Commit metadata only after the ZIP, hash, permissions, and log entry are valid.
	if transactionCommitError := activeDatabaseTransaction.Commit(); transactionCommitError != nil {
		return transactionCommitError
	}

	// Mark success so the deferred cleanup keeps the committed archive file.
	folderArchiveCommitted = true
	return nil
}

// restoreFolderArchive validates an archived folder ZIP and extracts it back to Synced Files.
//
// Restoration is serialized with other file-processing work, verifies the stored
// SHA-256 before and after extraction, stages the folder outside Synced Files,
// and then publishes it with a single rename into a non-colliding destination.
func (fileSyncApplication *App) restoreFolderArchive(requestedArchiveID int64, savedArchivePath, archiveRelativePath, archiveStoredHash string) (string, error) {
	// Prevent concurrent watcher/file-processing operations from changing the
	// target workspace while restoration is underway.
	fileSyncApplication.fileProcessingMutex.Lock()
	defer fileSyncApplication.fileProcessingMutex.Unlock()

	// Reload the archive record instead of trusting stale UI state.
	// Only an archive still marked healthy can be restored.
	_, _, _, _, currentPeerStatus, _, loadArchiveError := fileSyncApplication.loadArchiveRow(requestedArchiveID)
	if loadArchiveError != nil {
		return "", loadArchiveError
	}
	if currentPeerStatus != archiveStatusOK {
		return "", fmt.Errorf("this folder copy is %s, so it cannot be restored", currentPeerStatus)
	}

	// Normalize the stored workspace-relative folder path before resolving where
	// the restored directory should return.
	archiveCleanRel, loadArchiveError := validateWorkspacePath(archiveRelativePath)
	if loadArchiveError != nil {
		return "", loadArchiveError
	}

	// Resolve the parent directory separately because the archived folder itself
	// may no longer exist inside Synced Files.
	archiveParentRel := filepath.ToSlash(filepath.Dir(archiveCleanRel))
	archiveParentDir, loadArchiveError := archiveWorkspacePath(fileSyncApplication.syncFolderPath, archiveParentRel)
	if loadArchiveError != nil {
		return "", loadArchiveError
	}

	// Verify the archive against its database fingerprint before reading any ZIP
	// entries. A modified or damaged archive is never extracted.
	archiveDiskDigest, loadArchiveError := hashStoredFile(savedArchivePath)
	if loadArchiveError != nil || archiveDiskDigest != archiveStoredHash {
		return "", fmt.Errorf("the archived folder no longer matches its fingerprint")
	}

	// Extract into a temporary directory under Archive first. Nothing becomes
	// visible in Synced Files until all archive entries have been validated.
	archiveStageDir, loadArchiveError := os.MkdirTemp(fileSyncApplication.archiveFolderPath(), "restoring-folder-*")
	if loadArchiveError != nil {
		return "", loadArchiveError
	}
	defer os.RemoveAll(archiveStageDir)

	// The ZIP is expected to contain one top-level folder matching the original name.
	archiveDirName := filepath.Base(archiveCleanRel)
	if extractArchivedError := extractArchivedFolder(savedArchivePath, archiveStageDir, archiveDirName); extractArchivedError != nil {
		return "", extractArchivedError
	}

	// Re-hash the ZIP after extraction. This catches a file that was modified
	// concurrently while FileSync was reading it.
	archiveDiskDigest, loadArchiveError = hashStoredFile(savedArchivePath)
	if loadArchiveError != nil || archiveDiskDigest != archiveStoredHash {
		return "", fmt.Errorf("the archived folder changed during restore")
	}

	// Ensure the original parent hierarchy exists before selecting the destination.
	if mkdirAllError := os.MkdirAll(archiveParentDir, 0755); mkdirAllError != nil {
		return "", mkdirAllError
	}

	// Avoid overwriting an existing folder by selecting "restored" name variants
	// when the original location is already occupied.
	archiveDestDir, loadArchiveError := chooseRestoreDirectory(archiveParentDir, archiveDirName)
	if loadArchiveError != nil {
		return "", loadArchiveError
	}

	// Convert the final destination into FileSync's workspace-relative format
	// before committing archive metadata.
	archiveRestoredRel, loadArchiveError := filepath.Rel(fileSyncApplication.syncFolderPath, archiveDestDir)
	if loadArchiveError != nil {
		return "", loadArchiveError
	}
	archiveRestoredRel = filepath.ToSlash(archiveRestoredRel)

	// Publish the fully extracted staging directory into Synced Files only after
	// all ZIP validation and destination checks have succeeded.
	if operationRenameError := os.Rename(archiveStageDir, archiveDestDir); operationRenameError != nil {
		return "", operationRenameError
	}

	// Mark the archive restored and remember the actual final workspace name.
	// If this metadata update fails, the restored directory is left in place and
	// the error clearly reports that only the record update failed.
	if _, databaseWriteError := fileSyncApplication.localMetadataDatabase.ExecContext(context.Background(),
		"UPDATE archived_files SET status = ?, restored_as = ?, finished_at = ? WHERE id = ?",
		archiveStatusRestored, archiveRestoredRel, time.Now().UTC().Format(time.RFC3339), requestedArchiveID,
	); databaseWriteError != nil {
		return "", fmt.Errorf("folder restored to %s but the archive record could not be updated: %w", archiveRestoredRel, databaseWriteError)
	}

	// Once the folder has been restored successfully, the retained ZIP is no
	// longer needed. Make it writable again before deleting it.
	_ = os.Chmod(savedArchivePath, 0644)
	_ = os.Remove(savedArchivePath)

	// Record the restoration in archive history, refresh the UI, and add a
	// system-log entry describing where the folder returned.
	fileSyncApplication.recordArchiveEvent(requestedArchiveID, "restored", "Restored folder as "+archiveRestoredRel)
	fileSyncApplication.notifyArchiveChange("Restored folder: " + archiveRestoredRel)
	fileSyncApplication.emitSystemLog("info", "Archive", "Restored folder "+archiveRestoredRel+" to Synced Files")

	return archiveRestoredRel, nil
}

// chooseRestoreDirectory returns an unused directory path for a restored folder.
//
// The original name is preferred. If that location already exists, FileSync
// tries "(restored)", "(restored 2)", and subsequent numbered variants rather
// than overwriting an existing workspace directory.
func chooseRestoreDirectory(archiveParentDir, archiveBaseName string) (string, error) {
	// Start with the exact original folder name.
	restoreDirectoryCandidate := filepath.Join(archiveParentDir, archiveBaseName)

	for currentPairingAttempt := 1; ; currentPairingAttempt++ {
		// Lstat checks whether anything already occupies the destination path.
		_, pathInspectionError := os.Lstat(restoreDirectoryCandidate)
		if os.IsNotExist(pathInspectionError) {
			return restoreDirectoryCandidate, nil
		}
		if pathInspectionError != nil {
			return "", pathInspectionError
		}

		// The first collision uses "(restored)"; later collisions receive numbers.
		restoreDirectoryTag := " (restored)"
		if currentPairingAttempt > 1 {
			restoreDirectoryTag = fmt.Sprintf(" (restored %d)", currentPairingAttempt)
		}

		restoreDirectoryCandidate = filepath.Join(archiveParentDir, archiveBaseName+restoreDirectoryTag)
	}
}

// extractArchivedFolder unpacks an archived folder ZIP using an os.Root confined to archiveStagingPath.
//
// os.Root confines filesystem operations to the temporary restore directory.
// Every ZIP entry is additionally required to remain beneath the expected
// top-level folder and must represent either a directory or regular file.
func extractArchivedFolder(savedArchivePath, archiveStagingPath, archiveFolderName string) error {
	// Open the ZIP structure without extracting anything yet.
	openReaderZr, openReaderError := zip.OpenReader(savedArchivePath)
	if openReaderError != nil {
		return openReaderError
	}
	defer openReaderZr.Close()

	// Open a confined filesystem root so created paths cannot escape archiveStagingPath.
	archiveConfinedRoot, openReaderError := os.OpenRoot(archiveStagingPath)
	if openReaderError != nil {
		return openReaderError
	}
	defer archiveConfinedRoot.Close()

	// Validate and extract every ZIP entry independently.
	for _, rangeValueF := range openReaderZr.File {
		// Strip a directory's trailing slash before checking its logical path.
		archivedFolderTrimmed := strings.TrimSuffix(rangeValueF.Name, "/")

		// The ZIP's top-level directory corresponds to the staging root itself,
		// so no nested directory needs to be created for that entry.
		if archivedFolderTrimmed == archiveFolderName && rangeValueF.FileInfo().IsDir() {
			continue
		}

		// Every remaining entry must begin with the expected folder name.
		// Remove that prefix and localize the remainder for safe OS access.
		relativeFilePath, hasMatchingValue := strings.CutPrefix(archivedFolderTrimmed, archiveFolderName+"/")
		archiveLocalRel, operationLocalizeError := filepath.Localize(relativeFilePath)
		if !hasMatchingValue || operationLocalizeError != nil || archiveLocalRel == "." {
			return fmt.Errorf("invalid archived folder entry %q", rangeValueF.Name)
		}

		// Recreate directory entries inside the confined staging root.
		if rangeValueF.FileInfo().IsDir() {
			if mkdirAllError := archiveConfinedRoot.MkdirAll(archiveLocalRel, 0755); mkdirAllError != nil {
				return mkdirAllError
			}
			continue
		}

		// Reject symlinks or other special ZIP entries. Folder archives are
		// restored only as normal directories and regular files.
		if !rangeValueF.Mode().IsRegular() {
			return fmt.Errorf("unsupported archived folder entry %q", rangeValueF.Name)
		}

		// Ensure the parent hierarchy exists before creating the file.
		if currentOperationError := archiveConfinedRoot.MkdirAll(filepath.Dir(archiveLocalRel), 0755); currentOperationError != nil {
			return currentOperationError
		}

		// Copy the ZIP entry into a newly created file under the confined root.
		if extractArchiveError := extractArchiveEntry(archiveConfinedRoot, archiveLocalRel, rangeValueF); extractArchiveError != nil {
			return extractArchiveError
		}
	}

	return nil
}

// extractArchiveEntry streams one ZIP file entry into a new regular file beneath an os.Root.
//
// O_EXCL prevents extraction from silently replacing another staged file with
// the same path, and errors from copying or closing either handle are combined.
func extractArchiveEntry(archiveEntryRoot *os.Root, archiveRelPath string, currentListEntry *zip.File) error {
	// Open the compressed ZIP entry for reading.
	archiveEntrySrc, operationOpenError := currentListEntry.Open()
	if operationOpenError != nil {
		return operationOpenError
	}

	// Create a brand-new file inside the confined restore root.
	// O_EXCL ensures duplicate ZIP entries cannot overwrite one another.
	destinationFilePath, operationOpenError := archiveEntryRoot.OpenFile(archiveRelPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0644)
	if operationOpenError != nil {
		archiveEntrySrc.Close()
		return operationOpenError
	}

	// Stream the contents and return any copy or close failures together so no
	// extraction error is accidentally hidden by cleanup.
	_, streamCopyError := io.Copy(destinationFilePath, archiveEntrySrc)
	return errors.Join(streamCopyError, destinationFilePath.Close(), archiveEntrySrc.Close())
}
