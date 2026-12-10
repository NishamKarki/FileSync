// Author: Santosh Tripathee
//
// Conflict resolution helpers for FileSync.
//
// This file handles the filesystem side of resolving stored synchronization
// conflicts. It verifies preserved conflict copies with SHA-256, keeps all
// paths confined to the expected workspace folders, supports keeping both
// versions, and safely replaces the local file when the incoming version wins.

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
func (app *App) conflictFilePaths(entry ConflictRecord) (string, string, error) {
	// Validate the tracked file path before building the workspace location.
	// FileID is expected to be a safe path relative to Synced Files.
	relPath, err := validateSyncedRelativePath(entry.FileID)
	if err != nil {
		return "", "", fmt.Errorf("conflict %d has an invalid file name", entry.ID)
	}

	// Resolve the active local copy that participated in this conflict.
	localFile := filepath.Join(app.syncFolderPath, filepath.FromSlash(relPath))

	// Conflict copies are stored beside Synced Files in a dedicated folder.
	// Resolve both the trusted folder root and the path stored in the conflict record.
	workspaceRoot := filepath.Dir(app.syncFolderPath)
	conflictDir := filepath.Join(workspaceRoot, "Synced Files Conflict")
	archivedCopy := filepath.Join(workspaceRoot, filepath.FromSlash(entry.ConflictCopy))

	// Convert the stored copy back to a path relative to the conflict directory.
	// If it escapes through "..", becomes absolute, or resolves to the directory
	// itself, the record is rejected before the file is accessed.
	relCopy, relErr := filepath.Rel(conflictDir, archivedCopy)
	if relErr != nil || relCopy == "." || strings.HasPrefix(relCopy, "..") || filepath.IsAbs(relCopy) {
		return "", "", fmt.Errorf("conflict %d has an invalid copy location", entry.ID)
	}

	return localFile, archivedCopy, nil
}

// checkSavedCopy verifies that the archived conflict copy exists and matches
// its recorded SHA-256 digest.
//
// Conflict resolution never trusts the preserved file only because it exists
// on disk. Its current bytes must still match the digest recorded when the
// conflict was originally detected.
func checkSavedCopy(copyPath string, expectedDigest string) error {
	// Re-hash the saved file immediately before it is used.
	actualDigest, err := HashFileOnDisk(copyPath)
	if err != nil {
		return err
	}

	// A missing file produces an empty digest through HashFileOnDisk, while an
	// edited or corrupted file produces a different digest. Both cases are
	// treated as unsafe because the saved version is no longer trustworthy.
	if actualDigest != expectedDigest {
		return fmt.Errorf("the saved copy of the other device's version is missing or damaged: %s", filepath.Base(copyPath))
	}

	return nil
}

// keepBothVersions promotes the archived remote copy into Synced Files under a
// non-colliding "(conflict copy)" filename while keeping the local file untouched.
//
// This option preserves the user's current working file and creates another
// complete file from the verified incoming version so neither side of the
// conflict is discarded.
func (app *App) keepBothVersions(entry ConflictRecord) (string, error) {
	// Resolve the conflict paths first so the saved copy cannot point outside
	// the dedicated conflict storage directory.
	_, archivedCopy, err := app.conflictFilePaths(entry)
	if err != nil {
		return "", err
	}

	// Verify the preserved incoming version before copying it back into the workspace.
	// This ensures a damaged conflict archive cannot become an active synced file.
	if err := checkSavedCopy(archivedCopy, entry.IncomingHash); err != nil {
		return "", err
	}

	// Separate the extension so the conflict label is inserted before it.
	// For example, report.docx becomes report (conflict copy).docx.
	ext := filepath.Ext(entry.FileID)
	stem := strings.TrimSuffix(entry.FileID, ext)

	// Try numbered conflict-copy names until an unused destination is found.
	// The loop is capped so a pathological number of existing copies cannot
	// cause an endless search.
	for seq := 1; seq <= 100; seq++ {
		tag := "conflict copy"
		if seq > 1 {
			tag = fmt.Sprintf("conflict copy %d", seq)
		}

		candidateName := fmt.Sprintf("%s (%s)%s", stem, tag, ext)
		candidatePath := filepath.Join(app.syncFolderPath, candidateName)

		// copyRemoteBackup creates the destination without overwriting an
		// existing file. os.IsExist therefore means FileSync should simply
		// try the next numbered candidate instead of treating it as failure.
		copyErr := copyRemoteBackup(archivedCopy, candidatePath)
		switch {
		case copyErr == nil:
			return candidateName, nil
		case !os.IsExist(copyErr):
			return "", copyErr
		}
	}

	return "", fmt.Errorf("too many conflict copies of %s already exist in Synced Files", entry.FileID)
}

// useIncomingVersion backs up the current local file in Synced Files Conflict and
// atomically swaps the verified incoming copy into Synced Files.
//
// The local version is preserved before replacement, and the active file is
// checked twice to ensure it was not edited while the user was resolving the
// conflict. The incoming copy is staged separately before atomic replacement.
func (app *App) useIncomingVersion(entry ConflictRecord) (string, error) {
	// Resolve both filesystem paths and ensure the saved conflict location is valid.
	localFile, archivedCopy, err := app.conflictFilePaths(entry)
	if err != nil {
		return "", err
	}

	// Verify the incoming conflict copy before allowing it to replace anything.
	// Its digest must still match the version originally received from the peer.
	if err := checkSavedCopy(archivedCopy, entry.IncomingHash); err != nil {
		return "", err
	}

	// Confirm that the active local file still represents the version involved
	// in the conflict. If the user edited it afterward, the old conflict decision
	// is no longer safe to apply.
	if err := checkLocalFileUnchanged(localFile, entry); err != nil {
		return "", err
	}

	// Preserve the current local version before replacing it.
	// The first eight characters of its SHA-256 digest make the backup name
	// identifiable without placing the full hash in the filename.
	conflictDir := filepath.Dir(archivedCopy)
	ext := filepath.Ext(entry.FileID)
	shortDigest := entry.LocalHash
	if len(shortDigest) > 8 {
		shortDigest = shortDigest[:8]
	}

	backupName := strings.TrimSuffix(entry.FileID, ext) + ".replaced-" + shortDigest + ext
	backupPath := filepath.Join(conflictDir, backupName)

	// Save the current local version in the conflict directory before the swap.
	// If the backup already exists, verify that it really contains the expected
	// local version rather than overwriting it blindly.
	if backupErr := copyRemoteBackup(localFile, backupPath); backupErr != nil {
		if !os.IsExist(backupErr) {
			return "", backupErr
		}

		if verifyErr := checkSavedCopy(backupPath, entry.LocalHash); verifyErr != nil {
			return "", verifyErr
		}
	}

	// Create a fresh staged copy of the incoming version.
	// Replacement is performed from this temporary copy so the preserved
	// original conflict archive remains available until the operation succeeds.
	stagedIncoming := filepath.Join(conflictDir, "incoming-"+entry.IncomingHash+".tmp")
	os.Remove(stagedIncoming)
	if err := copyRemoteBackup(archivedCopy, stagedIncoming); err != nil {
		return "", err
	}

	// Recheck the active file immediately before replacement.
	// There is a time window between the first integrity check and this point,
	// so this second check prevents overwriting an edit made during resolution.
	if err := checkLocalFileUnchanged(localFile, entry); err != nil {
		os.Remove(stagedIncoming)
		return "", err
	}

	// Atomically install the verified incoming file.
	// If replacement fails, remove the staging copy and leave the original
	// workspace file untouched.
	if err := replaceVerifiedFile(stagedIncoming, localFile); err != nil {
		os.Remove(stagedIncoming)
		return "", err
	}

	return backupName, nil
}

// checkLocalFileUnchanged confirms the local file was not modified after the conflict was logged.
//
// Conflict decisions are based on the LocalHash recorded when the conflict
// occurred. If the workspace file now has a different SHA-256 digest, FileSync
// refuses to apply the old decision and requires a new synchronization attempt.
func checkLocalFileUnchanged(localPath string, entry ConflictRecord) error {
	// Hash the current workspace copy instead of relying on timestamps or size,
	// because same-size modifications would otherwise be easy to miss.
	digest, err := HashFileOnDisk(localPath)
	if err != nil {
		return err
	}

	// A different digest means the conflict information is stale and replacing
	// the file could destroy a newer local edit.
	if digest != entry.LocalHash {
		return fmt.Errorf("%s changed after the conflict was detected. Sync it again so FileSync can decide with the latest version", entry.FileID)
	}

	return nil
}
