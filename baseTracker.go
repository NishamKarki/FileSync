// Author: Santosh Tripathee
//
// Sync base digest helpers used to record and inspect the last shared SHA-256
// revision acknowledged between peers for three-way conflict detection.

package main

import (
	"database/sql"
	"os"
)

// HashFileOnDisk computes the SHA-256 hex digest of diskFilePath, returning
// an empty string without error when the file is not present on disk.
// Author: Rabindra Neupane
func HashFileOnDisk(diskFilePath string) (string, error) {
	// Delegate streaming hash calculation to the local chunk hash helper.
	diskHexDigest, diskHashErr := hashStoredFile(diskFilePath)
	if os.IsNotExist(diskHashErr) {
		return "", nil
	}
	return diskHexDigest, diskHashErr
}

// SetBaseHash persists sharedHexDigest as last_synced_hash for recordFileID
// once a peer acknowledges receipt, establishing the next conflict baseline.
// Author: Rabindra Neupane
func SetBaseHash(sqliteDbHandle *sql.DB, recordFileID string, sharedHexDigest string) error {
	// Update the file row's shared base digest inside SQLite.
	_, sqlExecErr := sqliteDbHandle.Exec(
		"UPDATE files SET last_synced_hash = ? WHERE id = ?",
		sharedHexDigest, recordFileID,
	)
	return sqlExecErr
}
