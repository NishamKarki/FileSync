// Author: Santosh Tripathee

package main

import (
	"database/sql"
	"os"
)

// Rabindra Neupane
// HashFileOnDisk returns the current complete-file hash from disk.
// Missing files return an empty value, while empty files still have a SHA-256 hash.
func HashFileOnDisk(path string) (string, error) {
	fileHash, fileHashingError := hashStoredFile(path)
	if os.IsNotExist(fileHashingError) {
		return "", nil
	}
	return fileHash, fileHashingError
}

// GetBaseHash returns the hash both devices last agreed on for this file.
// Returns "" if the file has never been synced, or isn't in the database.
func GetBaseHash(db *sql.DB, fileID string) (string, error) {
	var baseHash sql.NullString
	baseHashQueryError := db.QueryRow(
		"SELECT last_synced_hash FROM files WHERE id = ?", fileID,
	).Scan(&baseHash)
	if baseHashQueryError == sql.ErrNoRows {
		return "", nil
	}
	if baseHashQueryError != nil {
		return "", baseHashQueryError
	}
	return baseHash.String, nil
}

// SetBaseHash saves the hash both devices now agree on after a successful sync.
func SetBaseHash(db *sql.DB, fileID string, agreedHash string) error {
	_, baseHashUpdateError := db.Exec(
		"UPDATE files SET last_synced_hash = ? WHERE id = ?",
		agreedHash, fileID,
	)
	return baseHashUpdateError
}
