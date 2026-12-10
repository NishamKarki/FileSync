// Author: Santosh Tripathee
//
// The synchronization base is the most recent whole-file digest the peers agreed on. Conflict
// detection compares this stored digest with the current local and incoming revisions.

package main

import (
	"database/sql"
	"os"
)

// Rabindra Neupane
// HashFileOnDisk returns a hexadecimal SHA-256 digest for a local path. A missing file yields an
// empty digest, which the reconciliation logic uses to represent the absence of a local copy.
func HashFileOnDisk(currentFilePath string) (string, error) {
	// Hash through the same helper used for stored versions so all comparisons use the same digest
	// representation.
	computedContentDigest, currentOperationError := hashStoredFile(currentFilePath)
	if os.IsNotExist(currentOperationError) {
		return "", nil
	}
	return computedContentDigest, currentOperationError
}

// Rabindra Neupane
// GetBaseHash retrieves the last digest the peers agreed on from the file's SQLite row. An empty
// result means there is no recorded synchronization base.
func GetBaseHash(metadataDatabaseHandle *sql.DB, trackedFileID string) (string, error) {
	var storedDatabaseValue sql.NullString
	currentOperationError := metadataDatabaseHandle.QueryRow(
		"SELECT last_synced_hash FROM files WHERE id = ?", trackedFileID,
	).Scan(&storedDatabaseValue)

	// A missing row and a row with a NULL digest both represent a file without an agreed base.
	// Other query errors still reach the caller.
	switch {
	case currentOperationError == sql.ErrNoRows:
		return "", nil
	case currentOperationError != nil:
		return "", currentOperationError
	default:
		return storedDatabaseValue.String, nil
	}
}

// Rabindra Neupane
// SetBaseHash records the digest agreed upon during synchronization so the next transfer can
// compare both revisions against it.
func SetBaseHash(metadataDatabaseHandle *sql.DB, trackedFileID string, agreedFileDigest string) error {
	// Store the digest of the complete file that both peers most recently agreed on.
	_, statementExecutionError := metadataDatabaseHandle.Exec(
		"UPDATE files SET last_synced_hash = ? WHERE id = ?",
		agreedFileDigest, trackedFileID,
	)
	return statementExecutionError
}
