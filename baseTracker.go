// Author: Santosh Tripathee

// A shared digest is updated after the peer acknowledges a verified transfer.
// Conflict detection compares each current copy with that common version.

package main

import (
	"database/sql"
	"os"
)

// Rabindra Neupane
// HashFileOnDisk returns the SHA-256 digest of the current workspace copy.
// An absent file has no local version to compare, so it returns an empty digest.
func HashFileOnDisk(localFilePath string) (string, error) {
	currentFileDigest, fileHashError := hashStoredFile(localFilePath)
	if os.IsNotExist(fileHashError) {
		return "", nil
	}
	return currentFileDigest, fileHashError
}

// Rabindra Neupane

// SetBaseHash records the digest acknowledged by the receiver. A later sync
// uses it as the common version when comparing concurrent changes.
func SetBaseHash(metadataDatabaseHandle *sql.DB, workspaceFileID string, sharedFileDigest string) error {
	_, digestUpdateError := metadataDatabaseHandle.Exec(
		"UPDATE files SET last_synced_hash = ? WHERE id = ?",
		sharedFileDigest, workspaceFileID,
	)
	return digestUpdateError
}
