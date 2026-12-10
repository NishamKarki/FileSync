// Author: Santosh Tripathee
//
// Conflict persistence and resolution metadata for FileSync.
//
// This file stores unresolved synchronization conflicts in SQLite, exposes them
// to the desktop UI, retrieves individual conflict records for inspection or
// resolution, and records the user's final decision. The shared synchronization
// base is updated only when the incoming version becomes the accepted file.

package main

import (
	"database/sql"
	"fmt"
)

// ConflictRecord holds an unresolved sync conflict entry exposed to the desktop UI.
//
// The three hashes capture the state used by FileSync's conflict detector:
// LocalHash is the receiver's file, IncomingHash is the peer's proposed version,
// and BaseHash is the last whole-file digest both peers previously agreed on.
//
// ConflictCopy points to the preserved incoming copy so the user can inspect or
// recover it without losing either side of the conflict.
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
//
// Duplicate suppression uses the file ID together with the local and incoming
// hashes. This prevents repeated sync attempts involving the same two versions
// from creating multiple identical conflict rows in the UI.
func RecordConflict(db *sql.DB, entry ConflictRecord) error {
	// Check whether this exact local/incoming version pair has already been
	// recorded for the file before inserting another conflict entry.
	var count int
	err := db.QueryRow(
		`SELECT COUNT(*) FROM conflicts
		 WHERE file_id = ? AND local_hash = ? AND incoming_hash = ?`,
		entry.FileID, entry.LocalHash, entry.IncomingHash,
	).Scan(&count)
	if err != nil {
		return err
	}

	// An existing row already preserves this conflict, so no second database
	// record is needed even if another transfer detects the same condition.
	if count > 0 {
		return nil
	}

	// Persist the hashes, sender identity, and preserved conflict-copy location.
	// detected_at and status are supplied by the table defaults/schema.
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
//
// Only records still awaiting a user decision are returned. Nullable historical
// fields are normalized to empty strings so the frontend receives predictable
// JSON values instead of SQL NULL values.
func ListOpenConflicts(db *sql.DB) ([]ConflictRecord, error) {
	// Read the newest unresolved conflicts first so the conflict panel surfaces
	// the most recently detected problems at the top of the list.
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

	// Convert each database row into the structure exposed through Wails.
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

	// rows.Err catches database/iteration failures that can occur after the
	// query itself succeeded and some rows were already returned.
	return results, rows.Err()
}

// GetOpenConflict retrieves a single unresolved conflict record by ID.
//
// Resolution code uses this lookup so an already-resolved conflict cannot be
// processed again using stale UI state.
func GetOpenConflict(db *sql.DB, conflictID int64) (ConflictRecord, error) {
	var item ConflictRecord

	// Restrict the lookup to status='open'. A resolved row therefore behaves
	// the same as an unknown ID from the resolver's point of view.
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

	// Give the caller a clearer conflict-specific message rather than exposing
	// the raw sql.ErrNoRows value to the desktop UI.
	if err == sql.ErrNoRows {
		return item, fmt.Errorf("conflict %d was not found or is already resolved", conflictID)
	}

	return item, err
}

// MarkConflictResolved commits the user's resolution choice and updates the file's shared base hash.
//
// The conflict row update and any synchronization-base change occur inside one
// transaction so FileSync never records a resolution without also applying the
// corresponding metadata update when one is required.
func MarkConflictResolved(db *sql.DB, entry ConflictRecord, resolution string) error {
	// Start a transaction because resolving a conflict can affect both the
	// conflicts table and the file's last agreed synchronization hash.
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	// Mark the conflict resolved only if it is still open. Including the status
	// condition prevents two UI actions or concurrent requests from resolving
	// the same conflict more than once.
	res, err := tx.Exec(
		`UPDATE conflicts
		 SET status = 'resolved', resolution = ?, resolved_at = CURRENT_TIMESTAMP
		 WHERE id = ? AND status = 'open'`,
		resolution, entry.ID,
	)
	if err != nil {
		return err
	}

	// Confirm that exactly one open conflict row was changed.
	// Zero affected rows means another operation already resolved it or the ID
	// was invalid, so the transaction must not continue.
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
		// Once the incoming version becomes the active file, its SHA-256 digest
		// becomes the new common synchronization base for future three-way checks.
		if _, err := tx.Exec(
			"UPDATE files SET last_synced_hash = ? WHERE id = ?",
			entry.IncomingHash, entry.FileID,
		); err != nil {
			return err
		}
	}

	// Commit both the resolution record and any base-hash change together.
	// If either part failed above, the deferred rollback leaves both tables unchanged.
	return tx.Commit()
}
