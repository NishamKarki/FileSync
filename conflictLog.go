// Author: Santosh Tripathee

package main

import (
	"database/sql"
	"fmt"
)

// ConflictRecord holds an unresolved sync conflict entry exposed to the desktop UI.
type ConflictRecord struct {
	ID             int64  `json:"id"`
	FileID         string `json:"fileId"`
	LocalHash      string `json:"localHash"`
	IncomingHash   string `json:"incomingHash"`
	BaseHash       string `json:"baseHash"`
	SenderDeviceID string `json:"senderDeviceId"`
	ConflictCopy   string `json:"conflictCopy"`
	DetectedAt     string `json:"detectedAt"`
}

// RecordConflict persists an incoming conflict entry unless an identical pair is already stored.
func RecordConflict(db *sql.DB, entry ConflictRecord) error {
	var count int
	err := db.QueryRow(
		`SELECT COUNT(*) FROM conflicts
		 WHERE file_id = ? AND local_hash = ? AND incoming_hash = ?`,
		entry.FileID, entry.LocalHash, entry.IncomingHash,
	).Scan(&count)
	if err != nil {
		return err
	}
	if count > 0 {
		return nil
	}

	_, err = db.Exec(
		`INSERT INTO conflicts
		 (file_id, local_hash, incoming_hash, base_hash, sender_device_id, conflict_copy)
		 VALUES (?, ?, ?, ?, ?, ?)`,
		entry.FileID, entry.LocalHash, entry.IncomingHash,
		entry.BaseHash, entry.SenderDeviceID, entry.ConflictCopy,
	)
	return err
}

// ListOpenConflicts fetches all unresolved conflicts ordered from newest to oldest.
func ListOpenConflicts(db *sql.DB) ([]ConflictRecord, error) {
	rows, err := db.Query(
		`SELECT id, file_id, local_hash, incoming_hash,
		        COALESCE(base_hash, ''), COALESCE(sender_device_id, ''),
		        conflict_copy, strftime('%Y-%m-%dT%H:%M:%SZ', detected_at)
		 FROM conflicts
		 WHERE status = 'open'
		 ORDER BY id DESC`,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	results := make([]ConflictRecord, 0)
	for rows.Next() {
		var item ConflictRecord
		if scanErr := rows.Scan(
			&item.ID, &item.FileID, &item.LocalHash, &item.IncomingHash,
			&item.BaseHash, &item.SenderDeviceID,
			&item.ConflictCopy, &item.DetectedAt,
		); scanErr != nil {
			return nil, scanErr
		}
		results = append(results, item)
	}
	return results, rows.Err()
}

// GetOpenConflict retrieves a single unresolved conflict record by ID.
func GetOpenConflict(db *sql.DB, conflictID int64) (ConflictRecord, error) {
	var item ConflictRecord
	err := db.QueryRow(
		`SELECT id, file_id, local_hash, incoming_hash,
		        COALESCE(base_hash, ''), COALESCE(sender_device_id, ''),
		        conflict_copy, strftime('%Y-%m-%dT%H:%M:%SZ', detected_at)
		 FROM conflicts
		 WHERE id = ? AND status = 'open'`,
		conflictID,
	).Scan(
		&item.ID, &item.FileID, &item.LocalHash, &item.IncomingHash,
		&item.BaseHash, &item.SenderDeviceID,
		&item.ConflictCopy, &item.DetectedAt,
	)
	if err == sql.ErrNoRows {
		return item, fmt.Errorf("conflict %d was not found or is already resolved", conflictID)
	}
	return item, err
}

// MarkConflictResolved commits the user's resolution choice and updates the file's shared base hash.
func MarkConflictResolved(db *sql.DB, entry ConflictRecord, resolution string) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	res, err := tx.Exec(
		`UPDATE conflicts
		 SET status = 'resolved', resolution = ?, resolved_at = CURRENT_TIMESTAMP
		 WHERE id = ? AND status = 'open'`,
		resolution, entry.ID,
	)
	if err != nil {
		return err
	}

	affected, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if affected != 1 {
		return fmt.Errorf("conflict %d was not found or is already resolved", entry.ID)
	}

	// Advance the shared base only when the user accepted the incoming version,
	// so Keep mine / Keep both still surface a conflict on the peer if synced before both sides match.
	if resolution == UseIncomingChoice {
		if _, err := tx.Exec(
			"UPDATE files SET last_synced_hash = ? WHERE id = ?",
			entry.IncomingHash, entry.FileID,
		); err != nil {
			return err
		}
	}

	return tx.Commit()
}
