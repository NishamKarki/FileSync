// Author: Santosh Tripathee

package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// conflictFilePaths resolves and confines the local and archived copy paths
// to Synced Files and Synced Files Conflict respectively.
func (app *App) conflictFilePaths(entry ConflictRecord) (string, string, error) {
	relPath, err := validateSyncedRelativePath(entry.FileID)
	if err != nil {
		return "", "", fmt.Errorf("conflict %d has an invalid file name", entry.ID)
	}
	localFile := filepath.Join(app.syncFolderPath, filepath.FromSlash(relPath))

	workspaceRoot := filepath.Dir(app.syncFolderPath)
	conflictDir := filepath.Join(workspaceRoot, "Synced Files Conflict")
	archivedCopy := filepath.Join(workspaceRoot, filepath.FromSlash(entry.ConflictCopy))
	relCopy, relErr := filepath.Rel(conflictDir, archivedCopy)
	if relErr != nil || relCopy == "." || strings.HasPrefix(relCopy, "..") || filepath.IsAbs(relCopy) {
		return "", "", fmt.Errorf("conflict %d has an invalid copy location", entry.ID)
	}

	return localFile, archivedCopy, nil
}

// checkSavedCopy verifies that the archived conflict copy exists and matches its recorded SHA-256 digest.
func checkSavedCopy(copyPath string, expectedDigest string) error {
	actualDigest, err := HashFileOnDisk(copyPath)
	if err != nil {
		return err
	}
	if actualDigest != expectedDigest {
		return fmt.Errorf("the saved copy of the other device's version is missing or damaged: %s", filepath.Base(copyPath))
	}
	return nil
}

// keepBothVersions promotes the archived remote copy into Synced Files under a
// non-colliding "(conflict copy)" filename while keeping the local file untouched.
func (app *App) keepBothVersions(entry ConflictRecord) (string, error) {
	_, archivedCopy, err := app.conflictFilePaths(entry)
	if err != nil {
		return "", err
	}
	if err := checkSavedCopy(archivedCopy, entry.IncomingHash); err != nil {
		return "", err
	}

	ext := filepath.Ext(entry.FileID)
	stem := strings.TrimSuffix(entry.FileID, ext)

	for seq := 1; seq <= 100; seq++ {
		tag := "conflict copy"
		if seq > 1 {
			tag = fmt.Sprintf("conflict copy %d", seq)
		}
		candidateName := fmt.Sprintf("%s (%s)%s", stem, tag, ext)
		candidatePath := filepath.Join(app.syncFolderPath, candidateName)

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
func (app *App) useIncomingVersion(entry ConflictRecord) (string, error) {
	localFile, archivedCopy, err := app.conflictFilePaths(entry)
	if err != nil {
		return "", err
	}
	if err := checkSavedCopy(archivedCopy, entry.IncomingHash); err != nil {
		return "", err
	}
	if err := checkLocalFileUnchanged(localFile, entry); err != nil {
		return "", err
	}

	conflictDir := filepath.Dir(archivedCopy)
	ext := filepath.Ext(entry.FileID)
	shortDigest := entry.LocalHash
	if len(shortDigest) > 8 {
		shortDigest = shortDigest[:8]
	}
	backupName := strings.TrimSuffix(entry.FileID, ext) + ".replaced-" + shortDigest + ext
	backupPath := filepath.Join(conflictDir, backupName)

	if backupErr := copyRemoteBackup(localFile, backupPath); backupErr != nil {
		if !os.IsExist(backupErr) {
			return "", backupErr
		}
		if verifyErr := checkSavedCopy(backupPath, entry.LocalHash); verifyErr != nil {
			return "", verifyErr
		}
	}

	stagedIncoming := filepath.Join(conflictDir, "incoming-"+entry.IncomingHash+".tmp")
	os.Remove(stagedIncoming)
	if err := copyRemoteBackup(archivedCopy, stagedIncoming); err != nil {
		return "", err
	}

	if err := checkLocalFileUnchanged(localFile, entry); err != nil {
		os.Remove(stagedIncoming)
		return "", err
	}
	if err := replaceVerifiedFile(stagedIncoming, localFile); err != nil {
		os.Remove(stagedIncoming)
		return "", err
	}

	return backupName, nil
}

// checkLocalFileUnchanged confirms the local file was not modified after the conflict was logged.
func checkLocalFileUnchanged(localPath string, entry ConflictRecord) error {
	digest, err := HashFileOnDisk(localPath)
	if err != nil {
		return err
	}
	if digest != entry.LocalHash {
		return fmt.Errorf("%s changed after the conflict was detected. Sync it again so FileSync can decide with the latest version", entry.FileID)
	}
	return nil
}
