// Author: Santosh Tripathee

package main

import (
	"database/sql"
	"os"
)

// Rabindra Neupane
// HashFileOnDisk computes the SHA-256 hex digest of a file on disk,
// returning "" without error when the path does not exist.
func HashFileOnDisk(path string) (string, error) {
	digest, err := hashStoredFile(path)
	if os.IsNotExist(err) {
		return "", nil
	}
	return digest, err
}

// Rabindra Neupane
// GetBaseHash reads the last_synced_hash shared between peers, or "" if untracked.
func GetBaseHash(db *sql.DB, fileID string) (string, error) {
	var stored sql.NullString
	err := db.QueryRow(
		"SELECT last_synced_hash FROM files WHERE id = ?", fileID,
	).Scan(&stored)

	switch {
	case err == sql.ErrNoRows:
		return "", nil
	case err != nil:
		return "", err
	default:
		return stored.String, nil
	}
}

// Rabindra Neupane
// SetBaseHash updates the agreed last_synced_hash for a file after a completed sync.
func SetBaseHash(db *sql.DB, fileID string, agreedHash string) error {
	_, err := db.Exec(
		"UPDATE files SET last_synced_hash = ? WHERE id = ?",
		agreedHash, fileID,
	)
	return err
}
