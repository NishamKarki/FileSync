// Author: Santosh Tripathee

// Choosing a conflict resolution can change the workspace and its backup copies.
// File operations check for newer edits before replacing the receiver’s active revision.

package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// conflictFilePaths resolves and confines the local and archived copy paths
// to Synced Files and Synced Files Conflict respectively.
//
// Conflict records come from the database, so their stored paths are validated
// again before any filesystem operation. This prevents malformed or stale
// conflict metadata from pointing outside FileSync's managed directories.
func (fileSyncApplication *App) conflictFilePaths(currentListEntry ConflictRecord) (string, string, error) {
	// Validate the tracked file path before building the workspace location.
	// FileID is expected to be a safe path relative to Synced Files.
	activeRelPath, validateWorkspaceError := validateWorkspacePath(currentListEntry.FileID)
	if validateWorkspaceError != nil {
		return "", "", fmt.Errorf("conflict %d has an invalid file name", currentListEntry.ID)
	}

	// Resolve the active local copy that participated in this conflict.
	activeLocalFile := filepath.Join(fileSyncApplication.syncFolderPath, filepath.FromSlash(activeRelPath))

	// Conflict copies are stored beside Synced Files in a dedicated folder.
	// Resolve both the trusted folder root and the path stored in the conflict record.
	activeWorkspaceRoot := filepath.Dir(fileSyncApplication.syncFolderPath)
	activeConflictDir := filepath.Join(activeWorkspaceRoot, "Synced Files Conflict")
	activeArchivedCopy := filepath.Join(activeWorkspaceRoot, filepath.FromSlash(currentListEntry.ConflictCopy))

	// Convert the stored copy back to a path relative to the conflict directory.
	// If it escapes through "..", becomes absolute, or resolves to the directory
	// itself, the record is rejected before the file is accessed.
	activeRelCopy, operationRelError := filepath.Rel(activeConflictDir, activeArchivedCopy)
	if operationRelError != nil || activeRelCopy == "." || strings.HasPrefix(activeRelCopy, "..") || filepath.IsAbs(activeRelCopy) {
		return "", "", fmt.Errorf("conflict %d has an invalid copy location", currentListEntry.ID)
	}

	return activeLocalFile, activeArchivedCopy, nil
}

// checkSavedCopy verifies that the archived conflict copy exists and matches
// its recorded SHA-256 digest.
//
// Conflict resolution never trusts the preserved file only because it exists
// on disk. Its current bytes must still match the digest recorded when the
// conflict was originally detected.
func checkSavedCopy(activeCopyPath string, activeExpectedDigest string) error {
	// Re-hash the saved file immediately before it is used.
	activeActualDigest, hashFileError := HashFileOnDisk(activeCopyPath)
	if hashFileError != nil {
		return hashFileError
	}

	// A missing file produces an empty digest through HashFileOnDisk, while an
	// edited or corrupted file produces a different digest. Both cases are
	// treated as unsafe because the saved version is no longer trustworthy.
	if activeActualDigest != activeExpectedDigest {
		return fmt.Errorf("the saved copy of the other device's version is missing or damaged: %s", filepath.Base(activeCopyPath))
	}

	return nil
}

// keepBothVersions promotes the archived remote copy into Synced Files under a
// non-colliding "(conflict copy)" filename while keeping the local file untouched.
//
// This option preserves the user's current working file and creates another
// complete file from the verified incoming version so neither side of the
// conflict is discarded.
func (fileSyncApplication *App) keepBothVersions(currentListEntry ConflictRecord) (string, error) {
	// Resolve the conflict paths first so the saved copy cannot point outside
	// the dedicated conflict storage directory.
	_, activeArchivedCopy, conflictFileError := fileSyncApplication.conflictFilePaths(currentListEntry)
	if conflictFileError != nil {
		return "", conflictFileError
	}

	// Verify the preserved incoming version before copying it back into the workspace.
	// This ensures a damaged conflict archive cannot become an active synced file.
	if checkSavedError := checkSavedCopy(activeArchivedCopy, currentListEntry.IncomingHash); checkSavedError != nil {
		return "", checkSavedError
	}

	// Separate the extension so the conflict label is inserted before it.
	// For example, report.docx becomes report (conflict copy).docx.
	bothVersionsExt := filepath.Ext(currentListEntry.FileID)
	bothVersionsStem := strings.TrimSuffix(currentListEntry.FileID, bothVersionsExt)

	// Try numbered conflict-copy names until an unused destination is found.
	// The loop is capped so a pathological number of existing copies cannot
	// cause an endless search.
	for chunkSequenceNumber := 1; chunkSequenceNumber <= 100; chunkSequenceNumber++ {
		bothVersionsTag := "conflict copy"
		if chunkSequenceNumber > 1 {
			bothVersionsTag = fmt.Sprintf("conflict copy %d", chunkSequenceNumber)
		}

		activeCandidateName := fmt.Sprintf("%s (%s)%s", bothVersionsStem, bothVersionsTag, bothVersionsExt)
		activeCandidatePath := filepath.Join(fileSyncApplication.syncFolderPath, activeCandidateName)

		// copyRemoteBackup creates the destination without overwriting an
		// existing file. os.IsExist therefore means FileSync should simply
		// try the next numbered candidate instead of treating it as failure.
		copyRemoteError := copyRemoteBackup(activeArchivedCopy, activeCandidatePath)
		switch {
		case copyRemoteError == nil:
			return activeCandidateName, nil
		case !os.IsExist(copyRemoteError):
			return "", copyRemoteError
		}
	}

	return "", fmt.Errorf("too many conflict copies of %s already exist in Synced Files", currentListEntry.FileID)
}

// useIncomingVersion backs up the current local file in Synced Files Conflict and
// atomically swaps the verified incoming copy into Synced Files.
//
// The local version is preserved before replacement, and the active file is
// checked twice to ensure it was not edited while the user was resolving the
// conflict. The incoming copy is staged separately before atomic replacement.
func (fileSyncApplication *App) useIncomingVersion(currentListEntry ConflictRecord) (string, error) {
	// Resolve both filesystem paths and ensure the saved conflict location is valid.
	activeLocalFile, activeArchivedCopy, conflictFileError := fileSyncApplication.conflictFilePaths(currentListEntry)
	if conflictFileError != nil {
		return "", conflictFileError
	}

	// Verify the incoming conflict copy before allowing it to replace anything.
	// Its digest must still match the version originally received from the peer.
	if checkSavedError := checkSavedCopy(activeArchivedCopy, currentListEntry.IncomingHash); checkSavedError != nil {
		return "", checkSavedError
	}

	// Confirm that the active local file still represents the version involved
	// in the conflict. If the user edited it afterward, the old conflict decision
	// is no longer safe to apply.
	if verifyLocalError := verifyLocalVersion(activeLocalFile, currentListEntry); verifyLocalError != nil {
		return "", verifyLocalError
	}

	// Preserve the current local version before replacing it.
	// The first eight characters of its SHA-256 digest make the backup name
	// identifiable without placing the full hash in the filename.
	activeConflictDir := filepath.Dir(activeArchivedCopy)
	incomingVersionExt := filepath.Ext(currentListEntry.FileID)
	activeShortDigest := currentListEntry.LocalHash
	if len(activeShortDigest) > 8 {
		activeShortDigest = activeShortDigest[:8]
	}

	activeBackupName := strings.TrimSuffix(currentListEntry.FileID, incomingVersionExt) + ".replaced-" + activeShortDigest + incomingVersionExt
	activeBackupPath := filepath.Join(activeConflictDir, activeBackupName)

	// Save the current local version in the conflict directory before the swap.
	// If the backup already exists, verify that it really contains the expected
	// local version rather than overwriting it blindly.
	if copyRemoteError := copyRemoteBackup(activeLocalFile, activeBackupPath); copyRemoteError != nil {
		if !os.IsExist(copyRemoteError) {
			return "", copyRemoteError
		}

		if savedCopyError := checkSavedCopy(activeBackupPath, currentListEntry.LocalHash); savedCopyError != nil {
			return "", savedCopyError
		}
	}

	// Create a fresh staged copy of the incoming version.
	// Replacement is performed from this temporary copy so the preserved
	// original conflict archive remains available until the operation succeeds.
	activeStagedIncoming := filepath.Join(activeConflictDir, "incoming-"+currentListEntry.IncomingHash+".tmp")
	os.Remove(activeStagedIncoming)
	if remoteBackupError := copyRemoteBackup(activeArchivedCopy, activeStagedIncoming); remoteBackupError != nil {
		return "", remoteBackupError
	}

	// Recheck the active file immediately before replacement.
	// There is a time window between the first integrity check and this point,
	// so this second check prevents overwriting an edit made during resolution.
	if localVersionError := verifyLocalVersion(activeLocalFile, currentListEntry); localVersionError != nil {
		os.Remove(activeStagedIncoming)
		return "", localVersionError
	}

	// Atomically install the verified incoming file.
	// If replacement fails, remove the staging copy and leave the original
	// workspace file untouched.
	if replaceVerifiedError := replaceVerifiedFile(activeStagedIncoming, activeLocalFile); replaceVerifiedError != nil {
		os.Remove(activeStagedIncoming)
		return "", replaceVerifiedError
	}

	return activeBackupName, nil
}

// verifyLocalVersion confirms the local file was not modified after the conflict was logged.
//
// Conflict decisions are based on the LocalHash recorded when the conflict
// occurred. If the workspace file now has a different SHA-256 digest, FileSync
// refuses to apply the old decision and requires a new synchronization attempt.
func verifyLocalVersion(activeLocalPath string, currentListEntry ConflictRecord) error {
	// Hash the current workspace copy instead of relying on timestamps or size,
	// because same-size modifications would otherwise be easy to miss.
	computedFileDigest, hashFileError := HashFileOnDisk(activeLocalPath)
	if hashFileError != nil {
		return hashFileError
	}

	// A different digest means the conflict information is stale and replacing
	// the file could destroy a newer local edit.
	if computedFileDigest != currentListEntry.LocalHash {
		return fmt.Errorf("%s changed after the conflict was detected. Sync it again so FileSync can decide with the latest version", currentListEntry.FileID)
	}

	return nil
}
