// Author: Santosh Tripathee
//
// PreserveConflictingRevisions actions validate the saved incoming copy and the local revision before changing
// workspace data. The selected action can preserve both revisions or promote the incoming one.

package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// conflictFilePaths determines and confines the local and archived copy paths to Synced Files and
// Synced Files Conflict respectively.
//
// PreserveConflictingRevisions stores come from the database, so their stored paths are validated again before any
// filesystem operation. This prevents malformed or stale conflict metadata from pointing outside
// FileSync's managed directories.
func (fileSyncApp *App) conflictFilePaths(selectedConflictRecord ConflictRecord) (string, string, error) {
	// Check the tracked file path before building the workspace location. FileID is expected to be
	// a safe path relative to Synced Files.
	workspaceRelativePath, currentOperationError := validateSyncedRelativePath(selectedConflictRecord.ConflictingFileID)
	if currentOperationError != nil {
		return "", "", fmt.Errorf("conflict %d has an invalid file name", selectedConflictRecord.ConflictRecordID)
	}

	// Determine the active local copy that participated in this conflict.
	localWorkspaceFile := filepath.Join(fileSyncApp.syncFolderPath, filepath.FromSlash(workspaceRelativePath))

	// PreserveConflictingRevisions copies are stored beside Synced Files in a dedicated folder.
	// Resolve both the trusted folder root and the path stored in the conflict record.
	managedWorkspaceRoot := filepath.Dir(fileSyncApp.syncFolderPath)
	conflictCopyDirectory := filepath.Join(managedWorkspaceRoot, "Synced Files Conflict")
	retainedArchiveCopy := filepath.Join(managedWorkspaceRoot, filepath.FromSlash(selectedConflictRecord.SavedConflictCopyPath))

	// Translate the stored copy back to a path relative to the conflict directory. If it escapes
	// through "..", becomes absolute, or resolves to the directory itself, the record is rejected
	// before the file is accessed.
	relativeCopyPath, relativePathError := filepath.Rel(conflictCopyDirectory, retainedArchiveCopy)
	if relativePathError != nil || relativeCopyPath == "." || strings.HasPrefix(relativeCopyPath, "..") || filepath.IsAbs(relativeCopyPath) {
		return "", "", fmt.Errorf("conflict %d has an invalid copy location", selectedConflictRecord.ConflictRecordID)
	}

	return localWorkspaceFile, retainedArchiveCopy, nil
}

// checkSavedCopy confirms that the archived conflict copy exists and matches its recorded SHA-256
// digest.
//
// PreserveConflictingRevisions resolution never trusts the preserved file only because it exists
// on disk. Its current bytes must still match the digest recorded when the
// conflict was originally detected.
func checkSavedCopy(savedCopyPath string, expectedContentDigest string) error {
	// Re-hash the saved file immediately before it is used.
	actualFileDigest, currentOperationError := HashFileOnDisk(savedCopyPath)
	if currentOperationError != nil {
		return currentOperationError
	}

	// A missing file produces an empty digest through HashFileOnDisk, while an
	// edited or corrupted file produces a different digest. Both cases are
	// treated as unsafe because the saved version is no longer trustworthy.
	if actualFileDigest != expectedContentDigest {
		return fmt.Errorf("the saved copy of the other device's version is missing or damaged: %s", filepath.Base(savedCopyPath))
	}

	return nil
}

// keepBothVersions promotes the archived remote copy into Synced Files under a
// non-colliding "(conflict copy)" filename while keeping the local file untouched.
//
// This option preserves the user's current working file and creates another complete file from the
// verified received version so neither side of the conflict is discarded.
func (fileSyncApp *App) keepBothVersions(selectedConflictRecord ConflictRecord) (string, error) {
	// Determine the conflict paths first so the saved copy cannot point outside the dedicated
	// conflict storage directory.
	_, retainedArchiveCopy, currentOperationError := fileSyncApp.conflictFilePaths(selectedConflictRecord)
	if currentOperationError != nil {
		return "", currentOperationError
	}

	// Verify the preserved received version before copying it back into the workspace. This
	// ensures a damaged conflict archive cannot become an active synced file.
	if currentOperationError := checkSavedCopy(retainedArchiveCopy, selectedConflictRecord.IncomingVersionDigest); currentOperationError != nil {
		return "", currentOperationError
	}

	// Separate the extension so the conflict label is inserted before it.
	// For example, report.docx becomes report (conflict copy).docx.
	fileNameExtension := filepath.Ext(selectedConflictRecord.ConflictingFileID)
	fileNameStem := strings.TrimSuffix(selectedConflictRecord.ConflictingFileID, fileNameExtension)

	// Try numbered conflict-copy names until an unused destination is found.
	// The loop is capped so a pathological number of existing copies cannot
	// cause an endless search.
	for currentChunkSequence := 1; currentChunkSequence <= 100; currentChunkSequence++ {
		entryNameSuffix := "conflict copy"
		if currentChunkSequence > 1 {
			entryNameSuffix = fmt.Sprintf("conflict copy %d", currentChunkSequence)
		}

		candidateEntryName := fmt.Sprintf("%s (%s)%s", fileNameStem, entryNameSuffix, fileNameExtension)
		candidateEntryPath := filepath.Join(fileSyncApp.syncFolderPath, candidateEntryName)

		// copyRemoteBackup creates the destination without overwriting an
		// existing file. os.IsExist therefore means FileSync should simply
		// try the next numbered candidate instead of treating it as failure.
		fileCopyError := copyRemoteBackup(retainedArchiveCopy, candidateEntryPath)
		switch {
		case fileCopyError == nil:
			return candidateEntryName, nil
		case !os.IsExist(fileCopyError):
			return "", fileCopyError
		}
	}

	return "", fmt.Errorf("too many conflict copies of %s already exist in Synced Files", selectedConflictRecord.ConflictingFileID)
}

// useIncomingVersion backs up the current local file in Synced Files Conflict and
// atomically swaps the verified incoming copy into Synced Files.
//
// The local version is preserved before replacement, and the active file is
// checked twice to ensure it was not edited while the user was resolving the
// conflict. The incoming copy is staged separately before atomic replacement.
func (fileSyncApp *App) useIncomingVersion(selectedConflictRecord ConflictRecord) (string, error) {
	// Determine both filesystem paths and ensure the saved conflict location is valid.
	localWorkspaceFile, retainedArchiveCopy, currentOperationError := fileSyncApp.conflictFilePaths(selectedConflictRecord)
	if currentOperationError != nil {
		return "", currentOperationError
	}

	// Verify the incoming conflict copy before allowing it to replace anything.
	// Its digest must still match the version originally received from the peer.
	if currentOperationError := checkSavedCopy(retainedArchiveCopy, selectedConflictRecord.IncomingVersionDigest); currentOperationError != nil {
		return "", currentOperationError
	}

	// Confirm that the active local file still represents the version involved
	// in the conflict. If the user edited it afterward, the old conflict decision
	// is no longer safe to apply.
	if currentOperationError := checkLocalFileUnchanged(localWorkspaceFile, selectedConflictRecord); currentOperationError != nil {
		return "", currentOperationError
	}

	// Preserve the current local version before replacing it.
	// The first eight characters of its SHA-256 digest make the backup name
	// identifiable without placing the full hash in the filename.
	conflictCopyDirectory := filepath.Dir(retainedArchiveCopy)
	fileNameExtension := filepath.Ext(selectedConflictRecord.ConflictingFileID)
	shortContentDigest := selectedConflictRecord.LocalVersionDigest
	if len(shortContentDigest) > 8 {
		shortContentDigest = shortContentDigest[:8]
	}

	// Put a short digest in the backup name so the displaced revision can be identified while
	// preserving its extension.
	localBackupName := strings.TrimSuffix(selectedConflictRecord.ConflictingFileID, fileNameExtension) + ".replaced-" + shortContentDigest + fileNameExtension
	localBackupPath := filepath.Join(conflictCopyDirectory, localBackupName)

	// Store the current local version in the conflict directory before the swap. If the backup is
	// already present, verify that it really contains the expected local version rather than
	// overwriting it blindly.
	if backupCreationError := copyRemoteBackup(localWorkspaceFile, localBackupPath); backupCreationError != nil {
		if !os.IsExist(backupCreationError) {
			return "", backupCreationError
		}

		// Confirm that the backup still contains the recorded local revision before replacing the
		// workspace file.
		if contentVerificationError := checkSavedCopy(localBackupPath, selectedConflictRecord.LocalVersionDigest); contentVerificationError != nil {
			return "", contentVerificationError
		}
	}

	// Set up a fresh staged copy of the received version. Replacement is performed from this
	// temporary copy so the preserved original conflict archive remains available until the
	// operation succeeds.
	stagedIncomingFile := filepath.Join(conflictCopyDirectory, "incoming-"+selectedConflictRecord.IncomingVersionDigest+".tmp")
	os.Remove(stagedIncomingFile)
	if currentOperationError := copyRemoteBackup(retainedArchiveCopy, stagedIncomingFile); currentOperationError != nil {
		return "", currentOperationError
	}

	// Recheck the active file immediately before replacement.
	// There is a time window between the first integrity check and this point,
	// so this second check prevents overwriting an edit made during resolution.
	if currentOperationError := checkLocalFileUnchanged(localWorkspaceFile, selectedConflictRecord); currentOperationError != nil {
		os.Remove(stagedIncomingFile)
		return "", currentOperationError
	}

	// Atomically install the verified received file. If replacement fails, remove the staging copy
	// and leave the original workspace file untouched.
	if currentOperationError := replaceVerifiedFile(stagedIncomingFile, localWorkspaceFile); currentOperationError != nil {
		os.Remove(stagedIncomingFile)
		return "", currentOperationError
	}

	return localBackupName, nil
}

// checkLocalFileUnchanged confirms the local file was not modified after the conflict was logged.
//
// PreserveConflictingRevisions decisions are based on the LocalHash recorded when the conflict
// occurred. If the workspace file now has a different SHA-256 digest, FileSync
// refuses to apply the old decision and requires a new synchronization attempt.
func checkLocalFileUnchanged(localWorkspacePath string, selectedConflictRecord ConflictRecord) error {
	// Hash the current workspace copy instead of relying on timestamps or size,
	// because same-size modifications would otherwise be easy to miss.
	computedContentDigest, currentOperationError := HashFileOnDisk(localWorkspacePath)
	if currentOperationError != nil {
		return currentOperationError
	}

	// A different digest means the conflict information is stale and replacing
	// the file could destroy a newer local edit.
	if computedContentDigest != selectedConflictRecord.LocalVersionDigest {
		return fmt.Errorf("%s changed after the conflict was detected. Sync it again so FileSync can decide with the latest version", selectedConflictRecord.ConflictingFileID)
	}

	return nil
}
