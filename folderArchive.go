// Author: Rabindra Neupane
//
// Folder removal retains a ZIP snapshot and records its digest. Restore verifies the snapshot and
// extracts it into staging before moving the recovered tree into Synced Files.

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
func archiveWorkspacePath(managedWorkspacePath, relativeWorkspacePath string) (string, error) {
	// Translate the slash-separated relative path into a form valid for the host OS. Invalid or
	// non-local path syntax is rejected before filesystem traversal begins.
	if _, pathLocalizationError := filepath.Localize(relativeWorkspacePath); pathLocalizationError != nil {
		return "", fmt.Errorf("invalid workspace directory: %w", pathLocalizationError)
	}

	// Begin from the trusted workspace root and resolve one component at a time.
	currentPathValue := managedWorkspacePath
	for _, currentPathSegment := range strings.Split(relativeWorkspacePath, "/") {
		currentPathValue = filepath.Join(currentPathValue, currentPathSegment)

		// Use Lstat so path components themselves are inspected rather than
		// automatically following their final target.
		currentFileInfo, fileStatusError := os.Lstat(currentPathValue)
		switch {
		// Propagate filesystem errors other than a missing component.
		case fileStatusError != nil && !os.IsNotExist(fileStatusError):
			return "", fileStatusError

		// Existing components must be directories because the path is being used
		// as part of a managed workspace directory hierarchy.
		case fileStatusError == nil && !currentFileInfo.IsDir():
			return "", fmt.Errorf("%s is not a regular directory", currentPathValue)
		}
	}

	return currentPathValue, nil
}

// saveFolderArchive packages a workspace directory into a read-only SHA-256 ZIP and logs it in SQLite.
//
// The ZIP is fully written and fingerprinted before the database record is
// committed. If any step fails before commit, the newly created archive file
// is removed so the filesystem and archive database do not disagree.
func (fileSyncApp *App) saveFolderArchive(relativeWorkspacePath, sourceInputPath string) error {
	// Folder archives require SQLite because retention, status, fingerprint,
	// and audit information are stored alongside the physical ZIP.
	if fileSyncApp.syncMetadataDatabase == nil {
		return fmt.Errorf("database is not ready")
	}

	// Make sure the Archive directory exists before creating the ZIP.
	archiveFolderPath := fileSyncApp.archiveFolderPath()
	if directoryCreationError := os.MkdirAll(archiveFolderPath, 0755); directoryCreationError != nil {
		return directoryCreationError
	}

	// Use a timestamp plus the original folder name for a recognizable archive
	// filename. chooseAvailableFilePath prevents two archives from colliding on disk.
	currentUTCTime := time.Now().UTC()
	directoryBaseName := filepath.Base(sourceInputPath)
	archiveZIPPath := chooseAvailableFilePath(archiveFolderPath, currentUTCTime.Local().Format("2006-01-02 15-04-05")+" "+directoryBaseName+".zip")

	// Strict ZIP mode requires every supported source entry to be captured and
	// detects files that change while the archive is being written.
	if currentOperationError := writeFolderZipToComputer(sourceInputPath, archiveZIPPath, true); currentOperationError != nil {
		return currentOperationError
	}

	// Until the database transaction commits successfully, treat the ZIP as
	// temporary. Any later failure removes it to avoid leaving an untracked archive.
	wasTransactionCommitted := false
	defer func() {
		if !wasTransactionCommitted {
			_ = os.Chmod(archiveZIPPath, 0644)
			_ = os.Remove(archiveZIPPath)
		}
	}()

	// Compute a whole-ZIP SHA-256 digest after the archive has been finalized. This fingerprint is
	// later used to detect corruption or modification.
	computedContentDigest, currentOperationError := hashStoredFile(archiveZIPPath)
	if currentOperationError != nil {
		return currentOperationError
	}

	// Capture the final archive size for UI display and archive metadata.
	archiveZIPInfo, currentOperationError := os.Stat(archiveZIPPath)
	if currentOperationError != nil {
		return currentOperationError
	}

	// Make the stored ZIP read-only after hashing so accidental local changes are
	// less likely while the archive remains retained.
	if filePermissionError := os.Chmod(archiveZIPPath, 0444); filePermissionError != nil {
		return filePermissionError
	}

	// Identify the user-selected retention period, but always respect the minimum archive lock so
	// recently archived data cannot disappear too soon.
	archiveRetentionDays := archiveAutoDeleteChoices[fileSyncApp.getAppSetting(archiveAutoDeleteSettingKey, archiveAutoDeleteDefault)]
	archiveLockDeadline := currentUTCTime.AddDate(0, 0, max(archiveRetentionDays, minimumArchiveLockDays))
	localDeviceIdentifier := fileSyncApp.localDeviceID()
	operationRequestContext := context.Background()

	// Record the archive row and its corresponding audit event atomically.
	metadataWriteTransaction, currentOperationError := fileSyncApp.syncMetadataDatabase.BeginTx(operationRequestContext, nil)
	if currentOperationError != nil {
		return currentOperationError
	}
	// An early return leaves this transaction uncommitted, so release it and discard any pending
	// changes.
	defer metadataWriteTransaction.Rollback()

	// Log the physical path, SHA-256 fingerprint, size, source device, retention deadline, status,
	// and automatic-delete policy.
	databaseExecutionResult, currentOperationError := metadataWriteTransaction.ExecContext(operationRequestContext, `INSERT INTO archived_files
		(file_id, file_name, archive_path, size, content_hash, reason, device_id, archived_at, retain_until, status, auto_delete)
		VALUES (?,?,?,?,?,?,?,?,?,?,?)`,
		relativeWorkspacePath, directoryBaseName, archiveZIPPath, archiveZIPInfo.Size(), computedContentDigest,
		folderArchiveReason, localDeviceIdentifier, currentUTCTime.Format(time.RFC3339), archiveLockDeadline.Format(time.RFC3339),
		archiveStatusOK, boolToInt(archiveRetentionDays > 0),
	)
	if currentOperationError != nil {
		return currentOperationError
	}

	// Capture the new archive ID so the audit event references the same row.
	databaseRowID, currentOperationError := databaseExecutionResult.LastInsertId()
	if currentOperationError != nil {
		return currentOperationError
	}

	// Include the initial archive-history event inside the same transaction.
	if currentOperationError := logArchiveEvent(metadataWriteTransaction, databaseRowID, "archived", "Saved folder tree as a SHA-256 fingerprinted ZIP", localDeviceIdentifier); currentOperationError != nil {
		return currentOperationError
	}

	// Commit metadata only after the ZIP, hash, permissions, and log entry are valid.
	if transactionCommitError := metadataWriteTransaction.Commit(); transactionCommitError != nil {
		return transactionCommitError
	}

	// Flag success so the deferred cleanup keeps the committed archive file.
	wasTransactionCommitted = true
	return nil
}

// restoreFolderArchive checks an archived folder ZIP and extracts it back to Synced Files.
//
// Restoration is serialized with other file-processing work, verifies the stored
// SHA-256 before and after extraction, stages the folder outside Synced Files,
// and then publishes it with a single rename into a non-colliding destination.
func (fileSyncApp *App) restoreFolderArchive(archiveRecordID int64, retainedArchivePath, relativeWorkspacePath, storedContentDigest string) (string, error) {
	// Prevent concurrent watcher/file-processing operations from changing the
	// target workspace while restoration is underway.
	fileSyncApp.fileProcessingMutex.Lock()
	defer fileSyncApp.fileProcessingMutex.Unlock()

	// Reload the archive record instead of trusting stale UI state.
	// Only an archive still marked healthy can be restored.
	_, _, _, _, currentRecordStatus, _, currentOperationError := fileSyncApp.loadArchiveRow(archiveRecordID)
	if currentOperationError != nil {
		return "", currentOperationError
	}
	if currentRecordStatus != archiveStatusOK {
		return "", fmt.Errorf("this folder copy is %s, so it cannot be restored", currentRecordStatus)
	}

	// Standardize the stored workspace-relative folder path before resolving where the restored
	// directory should return.
	normalizedRelativePath, currentOperationError := validateSyncedRelativePath(relativeWorkspacePath)
	if currentOperationError != nil {
		return "", currentOperationError
	}

	// Determine the parent directory separately because the archived folder itself may no longer
	// exist inside Synced Files.
	parentRelativePath := filepath.ToSlash(filepath.Dir(normalizedRelativePath))
	destinationParentDirectory, currentOperationError := archiveWorkspacePath(fileSyncApp.syncFolderPath, parentRelativePath)
	if currentOperationError != nil {
		return "", currentOperationError
	}

	// Verify the archive against its database fingerprint before reading any ZIP
	// entries. A modified or damaged archive is never extracted.
	onDiskFileDigest, currentOperationError := hashStoredFile(retainedArchivePath)
	if currentOperationError != nil || onDiskFileDigest != storedContentDigest {
		return "", fmt.Errorf("the archived folder no longer matches its fingerprint")
	}

	// Pull out into a temporary directory under Archive first. Nothing becomes visible in Synced
	// Files until all archive entries have been validated.
	transferStagingDirectory, currentOperationError := os.MkdirTemp(fileSyncApp.archiveFolderPath(), "restoring-folder-*")
	if currentOperationError != nil {
		return "", currentOperationError
	}
	// Register cleanup for the staging path so an early return discards the temporary output.
	defer os.RemoveAll(transferStagingDirectory)

	// The ZIP is expected to contain one top-level folder matching the original name.
	currentDirectoryName := filepath.Base(normalizedRelativePath)
	if currentOperationError := extractArchivedFolder(retainedArchivePath, transferStagingDirectory, currentDirectoryName); currentOperationError != nil {
		return "", currentOperationError
	}

	// Re-hash the ZIP after extraction. This catches a file that was modified
	// concurrently while FileSync was reading it.
	onDiskFileDigest, currentOperationError = hashStoredFile(retainedArchivePath)
	if currentOperationError != nil || onDiskFileDigest != storedContentDigest {
		return "", fmt.Errorf("the archived folder changed during restore")
	}

	// Make sure the original parent hierarchy exists before selecting the destination.
	if directoryCreationError := os.MkdirAll(destinationParentDirectory, 0755); directoryCreationError != nil {
		return "", directoryCreationError
	}

	// Avoid overwriting an existing folder by selecting "restored" name variants
	// when the original location is already occupied.
	destinationFolderPath, currentOperationError := pickAvailableRestoreDir(destinationParentDirectory, currentDirectoryName)
	if currentOperationError != nil {
		return "", currentOperationError
	}

	// Translate the final destination into FileSync's workspace-relative format before committing
	// archive metadata.
	restoredRelativePath, currentOperationError := filepath.Rel(fileSyncApp.syncFolderPath, destinationFolderPath)
	if currentOperationError != nil {
		return "", currentOperationError
	}
	restoredRelativePath = filepath.ToSlash(restoredRelativePath)

	// Publish the fully extracted staging directory into Synced Files only once all ZIP validation
	// and destination checks have succeeded.
	if fileRenameError := os.Rename(transferStagingDirectory, destinationFolderPath); fileRenameError != nil {
		return "", fileRenameError
	}

	// Flag the archive restored and remember the actual final workspace name. If this metadata
	// update fails, the restored directory is left in place and the error clearly reports that
	// only the record update failed.
	if _, currentOperationError := fileSyncApp.syncMetadataDatabase.ExecContext(context.Background(),
		"UPDATE archived_files SET status = ?, restored_as = ?, finished_at = ? WHERE id = ?",
		archiveStatusRestored, restoredRelativePath, time.Now().UTC().Format(time.RFC3339), archiveRecordID,
	); currentOperationError != nil {
		return "", fmt.Errorf("folder restored to %s but the archive record could not be updated: %w", restoredRelativePath, currentOperationError)
	}

	// Once the folder has been restored successfully, the retained ZIP is no
	// longer needed. Make it writable again before deleting it.
	_ = os.Chmod(retainedArchivePath, 0644)
	_ = os.Remove(retainedArchivePath)

	// Log the restoration in archive history, refresh the UI, and add a system-log entry
	// describing where the folder returned.
	fileSyncApp.logArchiveEventNow(archiveRecordID, "restored", "Restored folder as "+restoredRelativePath)
	fileSyncApp.notifyArchiveChange("Restored folder: " + restoredRelativePath)
	fileSyncApp.emitSystemLog("info", "Archive", "Restored folder "+restoredRelativePath+" to Synced Files")

	return restoredRelativePath, nil
}

// pickAvailableRestoreDir reports an unused directory path for a restored folder.
//
// The original name is preferred. If that location is already present, FileSync tries
// "(restored)", "(restored 2)", and subsequent numbered variants rather than overwriting an
// existing workspace directory.
func pickAvailableRestoreDir(destinationParentDirectory, entryBaseName string) (string, error) {
	// Begin with the exact original folder name.
	candidateOutputPath := filepath.Join(destinationParentDirectory, entryBaseName)

	for currentAttemptNumber := 1; ; currentAttemptNumber++ {
		// Lstat checks whether anything already occupies the destination path.
		_, fileStatusError := os.Lstat(candidateOutputPath)
		if os.IsNotExist(fileStatusError) {
			return candidateOutputPath, nil
		}
		if fileStatusError != nil {
			return "", fileStatusError
		}

		// The first collision uses "(restored)"; later collisions receive numbers.
		entryNameSuffix := " (restored)"
		if currentAttemptNumber > 1 {
			entryNameSuffix = fmt.Sprintf(" (restored %d)", currentAttemptNumber)
		}

		// Append the restore suffix to the original folder name and try it under the same parent
		// directory.
		candidateOutputPath = filepath.Join(destinationParentDirectory, entryBaseName+entryNameSuffix)
	}
}

// extractArchivedFolder unpacks an archived folder ZIP using an os.Root confined to stagingPath.
//
// os.Root confines filesystem operations to the temporary restore directory.
// Every ZIP entry is additionally required to remain beneath the expected
// top-level folder and must represent either a directory or regular file.
func extractArchivedFolder(retainedArchivePath, localStagingPath, workspaceFolderName string) error {
	// Open the ZIP structure without extracting anything yet.
	archiveZIPReader, currentOperationError := zip.OpenReader(retainedArchivePath)
	if currentOperationError != nil {
		return currentOperationError
	}
	defer archiveZIPReader.Close()

	// Open a confined filesystem root so created paths cannot escape stagingPath.
	confinedExtractionRoot, currentOperationError := os.OpenRoot(localStagingPath)
	if currentOperationError != nil {
		return currentOperationError
	}
	defer confinedExtractionRoot.Close()

	// Check and extract every ZIP entry independently.
	for _, openedFileHandle := range archiveZIPReader.File {
		// Strip a directory's trailing slash before checking its logical path.
		trimmedInputText := strings.TrimSuffix(openedFileHandle.Name, "/")

		// The ZIP's top-level directory corresponds to the staging root itself,
		// so no nested directory needs to be created for that entry.
		if trimmedInputText == workspaceFolderName && openedFileHandle.FileInfo().IsDir() {
			continue
		}

		// Every remaining entry must begin with the expected folder name.
		// Remove that prefix and localize the remainder for safe OS access.
		relativeEntryPath, wasOperationSuccessful := strings.CutPrefix(trimmedInputText, workspaceFolderName+"/")
		platformRelativePath, chunkLocationError := filepath.Localize(relativeEntryPath)
		if !wasOperationSuccessful || chunkLocationError != nil || platformRelativePath == "." {
			return fmt.Errorf("invalid archived folder entry %q", openedFileHandle.Name)
		}

		// Recreate directory entries inside the confined staging root.
		if openedFileHandle.FileInfo().IsDir() {
			if directoryCreationError := confinedExtractionRoot.MkdirAll(platformRelativePath, 0755); directoryCreationError != nil {
				return directoryCreationError
			}
			continue
		}

		// Refuse symlinks or other special ZIP entries. Folder archives are restored only as
		// normal directories and regular files.
		if !openedFileHandle.Mode().IsRegular() {
			return fmt.Errorf("unsupported archived folder entry %q", openedFileHandle.Name)
		}

		// Make sure the parent hierarchy exists before creating the file.
		if directoryCreationError := confinedExtractionRoot.MkdirAll(filepath.Dir(platformRelativePath), 0755); directoryCreationError != nil {
			return directoryCreationError
		}

		// Duplicate the ZIP entry into a newly created file under the confined root.
		if currentOperationError := copyZipEntryToRoot(confinedExtractionRoot, platformRelativePath, openedFileHandle); currentOperationError != nil {
			return currentOperationError
		}
	}

	return nil
}

// copyZipEntryToRoot streams one ZIP file entry into a new regular file beneath an os.Root.
//
// O_EXCL prevents extraction from silently replacing another staged file with
// the same path, and errors from copying or closing either handle are combined.
func copyZipEntryToRoot(confinedDirectoryRoot *os.Root, workspaceRelativePath string, currentArchiveEntry *zip.File) error {
	// Open the compressed ZIP entry for reading.
	sourceInputFile, inputOpenError := currentArchiveEntry.Open()
	if inputOpenError != nil {
		return inputOpenError
	}

	// Set up a brand-new file inside the confined restore root. O_EXCL ensures duplicate ZIP
	// entries cannot overwrite one another.
	destinationFileHandle, inputOpenError := confinedDirectoryRoot.OpenFile(workspaceRelativePath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0644)
	if inputOpenError != nil {
		sourceInputFile.Close()
		return inputOpenError
	}

	// Stream the contents and return any copy or close failures together so no
	// extraction error is accidentally hidden by cleanup.
	_, fileCopyError := io.Copy(destinationFileHandle, sourceInputFile)
	return errors.Join(fileCopyError, destinationFileHandle.Close(), sourceInputFile.Close())
}
