// Author: Santosh Tripathee
//
// Filesystem execution for conflict resolution choices, validating archived
// copies and local hashes before creating backups or swapping workspace files.

package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// checkSavedCopy re-hashes archivedCopyPath and returns an error if the
// preserved conflict file is missing or no longer matches expectedHexDigest.
func checkSavedCopy(archivedCopyPath string, expectedHexDigest string) error {
	actualHexDigest, diskHashErr := HashFileOnDisk(archivedCopyPath)
	if diskHashErr != nil {
		return diskHashErr
	}

	// Reject missing or tampered conflict archives before touching workspace files.
	if actualHexDigest != expectedHexDigest {
		return fmt.Errorf("the saved copy of the other device's version is missing or damaged: %s", filepath.Base(archivedCopyPath))
	}
	return nil
}

// verifyLocalVersion ensures the workspace file at localFilePath still matches
// conflictItem.LocalHash so stale UI actions cannot clobber newer user edits.
func verifyLocalVersion(localFilePath string, conflictItem ConflictRecord) error {
	currentHexDigest, diskHashErr := HashFileOnDisk(localFilePath)
	if diskHashErr != nil {
		return diskHashErr
	}

	// Abort if the local workspace file changed since conflict detection.
	if currentHexDigest != conflictItem.LocalHash {
		return fmt.Errorf("%s changed after the conflict was detected. Sync it again so FileSync can decide with the latest version", conflictItem.FileID)
	}
	return nil
}

// conflictFilePaths validates conflictItem paths and confines them strictly
// inside Synced Files and Synced Files Conflict.
func (syncAppHost *App) conflictFilePaths(conflictItem ConflictRecord) (string, string, error) {
	safeRelPath, pathValidErr := validateWorkspacePath(conflictItem.FileID)
	if pathValidErr != nil {
		return "", "", fmt.Errorf("conflict %d has an invalid file name", conflictItem.ID)
	}

	// Resolve workspace root paths for both the active file and conflict copy.
	localFilePath := filepath.Join(syncAppHost.syncFolderPath, filepath.FromSlash(safeRelPath))
	workspaceBaseDir := filepath.Dir(syncAppHost.syncFolderPath)
	conflictStoreDir := filepath.Join(workspaceBaseDir, "Synced Files Conflict")
	archivedCopyPath := filepath.Join(workspaceBaseDir, filepath.FromSlash(conflictItem.ConflictCopy))

	// Reject relative paths that escape Synced Files Conflict or point to root.
	relArchivePath, relCheckErr := filepath.Rel(conflictStoreDir, archivedCopyPath)
	if relCheckErr != nil || relArchivePath == "." || strings.HasPrefix(relArchivePath, "..") || filepath.IsAbs(relArchivePath) {
		return "", "", fmt.Errorf("conflict %d has an invalid copy location", conflictItem.ID)
	}
	return localFilePath, archivedCopyPath, nil
}

// keepBothVersions promotes the verified incoming copy into Synced Files under
// a unique "(conflict copy)" filename while leaving the local copy untouched.
func (syncAppHost *App) keepBothVersions(conflictItem ConflictRecord) (string, error) {
	_, archivedCopyPath, pathResolveErr := syncAppHost.conflictFilePaths(conflictItem)
	if pathResolveErr != nil {
		return "", pathResolveErr
	}

	// Confirm the archived remote copy is intact prior to workspace promotion.
	if archiveValidErr := checkSavedCopy(archivedCopyPath, conflictItem.IncomingHash); archiveValidErr != nil {
		return "", archiveValidErr
	}

	// Probe numbered "(conflict copy)" filenames up to 100 attempts.
	fileNameExt := filepath.Ext(conflictItem.FileID)
	fileNameStem := strings.TrimSuffix(conflictItem.FileID, fileNameExt)
	for copyAttemptNum := 1; copyAttemptNum <= 100; copyAttemptNum++ {
		copyLabelTag := "conflict copy"
		if copyAttemptNum > 1 {
			copyLabelTag = fmt.Sprintf("conflict copy %d", copyAttemptNum)
		}

		candidateRelName := fmt.Sprintf("%s (%s)%s", fileNameStem, copyLabelTag, fileNameExt)
		candidateDiskPath := filepath.Join(syncAppHost.syncFolderPath, candidateRelName)

		// Continue probing when a candidate name already exists in Synced Files.
		copyBackupErr := copyRemoteBackup(archivedCopyPath, candidateDiskPath)
		switch {
		case copyBackupErr == nil:
			return candidateRelName, nil
		case !os.IsExist(copyBackupErr):
			return "", copyBackupErr
		}
	}
	return "", fmt.Errorf("too many conflict copies of %s already exist in Synced Files", conflictItem.FileID)
}

// useIncomingVersion archives the local copy inside Synced Files Conflict and
// atomically replaces the workspace file with the verified incoming version.
func (syncAppHost *App) useIncomingVersion(conflictItem ConflictRecord) (string, error) {
	localFilePath, archivedCopyPath, pathResolveErr := syncAppHost.conflictFilePaths(conflictItem)
	if pathResolveErr != nil {
		return "", pathResolveErr
	}

	// Verify both the preserved remote copy and the current local workspace file.
	if archiveValidErr := checkSavedCopy(archivedCopyPath, conflictItem.IncomingHash); archiveValidErr != nil {
		return "", archiveValidErr
	}
	if localCheckErr := verifyLocalVersion(localFilePath, conflictItem); localCheckErr != nil {
		return "", localCheckErr
	}

	// Derive a short digest suffix for backing up the replaced local file.
	conflictStoreDir := filepath.Dir(archivedCopyPath)
	fileNameExt := filepath.Ext(conflictItem.FileID)
	shortDigestPrefix := conflictItem.LocalHash
	if len(shortDigestPrefix) > 8 {
		shortDigestPrefix = shortDigestPrefix[:8]
	}

	backupFileName := strings.TrimSuffix(conflictItem.FileID, fileNameExt) + ".replaced-" + shortDigestPrefix + fileNameExt
	backupDiskPath := filepath.Join(conflictStoreDir, backupFileName)

	// Back up the local file before swapping; reuse if an identical backup exists.
	if backupCopyErr := copyRemoteBackup(localFilePath, backupDiskPath); backupCopyErr != nil {
		if !os.IsExist(backupCopyErr) {
			return "", backupCopyErr
		}
		if existingValidErr := checkSavedCopy(backupDiskPath, conflictItem.LocalHash); existingValidErr != nil {
			return "", existingValidErr
		}
	}

	// Stage the incoming copy to a temp file and re-verify local state before swap.
	stagedTempPath := filepath.Join(conflictStoreDir, "incoming-"+conflictItem.IncomingHash+".tmp")
	os.Remove(stagedTempPath)
	if stageCopyErr := copyRemoteBackup(archivedCopyPath, stagedTempPath); stageCopyErr != nil {
		return "", stageCopyErr
	}
	if recheckLocalErr := verifyLocalVersion(localFilePath, conflictItem); recheckLocalErr != nil {
		os.Remove(stagedTempPath)
		return "", recheckLocalErr
	}

	// Atomically promote the staged incoming file over the workspace copy.
	if swapFileErr := replaceVerifiedFile(stagedTempPath, localFilePath); swapFileErr != nil {
		os.Remove(stagedTempPath)
		return "", swapFileErr
	}
	return backupFileName, nil
}
