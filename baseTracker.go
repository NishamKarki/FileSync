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
	// Create the hash from the file's current bytes.
	fileHash, fileHashingError := hashStoredFile(path)
	// Treat a missing file as absent content for conflict decisions.
	if os.IsNotExist(fileHashingError) {
		return "", nil
	}
	return fileHash, fileHashingError
}

// Rabindra Neupane
// Returns the hash both devices last agreed on for this file.
// Returns "" if the file has never been synced, or isn't in the database.
func GetBaseHash(db *sql.DB, fileID string) (string, error) {

	// NullString handles NULL, which means "never synced"
	var baseHash sql.NullString
	baseHashQueryError := db.QueryRow(
		"SELECT last_synced_hash FROM files WHERE id = ?", fileID,
	).Scan(&baseHash)

	// Treat a file without a tracked version as having no shared base.
	if baseHashQueryError == sql.ErrNoRows {
		return "", nil
	}
	if baseHashQueryError != nil {
		return "", baseHashQueryError
	}

	// A NULL value becomes "" here
	return baseHash.String, nil
}

// Rabindra Neupane
// Saves the hash both devices now agree on, after a successful sync.
// The sender calls this after sending a file, and the receiver after accepting it.
func SetBaseHash(db *sql.DB, fileID string, agreedHash string) error {
	// Save the whole-file hash that both devices now share.
	_, baseHashUpdateError := db.Exec(
		"UPDATE files SET last_synced_hash = ? WHERE id = ?",
		agreedHash, fileID,
	)
	// Return the database update result to the sync workflow.
	return baseHashUpdateError
}
