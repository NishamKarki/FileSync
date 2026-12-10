// Author: Santosh Tripathee

// Conflict records connect saved revisions, user decisions, and their paths.
// The database keeps the evidence available when the UI closes or the app restarts.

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
func RecordConflict(recordConflictDb *sql.DB, currentListEntry ConflictRecord) error {
	// Check whether this exact local/incoming version pair has already been
	// recorded for the file before inserting another conflict entry.
	var totalItemCount int
	databaseScanError := recordConflictDb.QueryRow(
		`SELECT COUNT(*) FROM conflicts
		 WHERE file_id = ? AND local_hash = ? AND incoming_hash = ?`,
		currentListEntry.FileID, currentListEntry.LocalHash, currentListEntry.IncomingHash,
	).Scan(&totalItemCount)
	if databaseScanError != nil {
		return databaseScanError
	}

	// An existing row already preserves this conflict, so no second database
	// record is needed even if another transfer detects the same condition.
	if totalItemCount > 0 {
		return nil
	}

	// Persist the hashes, sender identity, and preserved conflict-copy location.
	// detected_at and status are supplied by the table defaults/schema.
	_, databaseScanError = recordConflictDb.Exec(
		`INSERT INTO conflicts
		 (file_id, local_hash, incoming_hash, base_hash, sender_device_id, conflict_copy)
		 VALUES (?, ?, ?, ?, ?, ?)`,
		currentListEntry.FileID, currentListEntry.LocalHash, currentListEntry.IncomingHash,
		currentListEntry.BaseHash, currentListEntry.SenderDeviceID, currentListEntry.ConflictCopy,
	)
	return databaseScanError
}

// ListOpenConflicts fetches all unresolved conflicts ordered from newest to oldest.
//
// Only records still awaiting a user decision are returned. Nullable historical
// fields are normalized to empty strings so the frontend receives predictable
// JSON values instead of SQL NULL values.
func ListOpenConflicts(openConflictsDb *sql.DB) ([]ConflictRecord, error) {
	// Read the newest unresolved conflicts first so the conflict panel surfaces
	// the most recently detected problems at the top of the list.
	queryResultRows, databaseQueryError := openConflictsDb.Query(
		`SELECT id, file_id, local_hash, incoming_hash,
		        COALESCE(base_hash, ''), COALESCE(sender_device_id, ''),
		        conflict_copy, strftime('%Y-%m-%dT%H:%M:%SZ', detected_at)
		 FROM conflicts
		 WHERE status = 'open'
		 ORDER BY id DESC`,
	)
	if databaseQueryError != nil {
		return nil, databaseQueryError
	}
	defer queryResultRows.Close()

	// Convert each database row into the structure exposed through Wails.
	openConflictsResults := make([]ConflictRecord, 0)
	for queryResultRows.Next() {
		var currentListItem ConflictRecord
		if databaseScanError := queryResultRows.Scan(
			&currentListItem.ID, &currentListItem.FileID, &currentListItem.LocalHash, &currentListItem.IncomingHash,
			&currentListItem.BaseHash, &currentListItem.SenderDeviceID,
			&currentListItem.ConflictCopy, &currentListItem.DetectedAt,
		); databaseScanError != nil {
			return nil, databaseScanError
		}

		openConflictsResults = append(openConflictsResults, currentListItem)
	}

	// rows.Err catches database/iteration failures that can occur after the
	// query itself succeeded and some rows were already returned.
	return openConflictsResults, queryResultRows.Err()
}

// GetOpenConflict retrieves a single unresolved conflict record by ID.
//
// Resolution code uses this lookup so an already-resolved conflict cannot be
// processed again using stale UI state.
func GetOpenConflict(openConflictDb *sql.DB, activeConflictID int64) (ConflictRecord, error) {
	var currentListItem ConflictRecord

	// Restrict the lookup to status='open'. A resolved row therefore behaves
	// the same as an unknown ID from the resolver's point of view.
	databaseScanError := openConflictDb.QueryRow(
		`SELECT id, file_id, local_hash, incoming_hash,
		        COALESCE(base_hash, ''), COALESCE(sender_device_id, ''),
		        conflict_copy, strftime('%Y-%m-%dT%H:%M:%SZ', detected_at)
		 FROM conflicts
		 WHERE id = ? AND status = 'open'`,
		activeConflictID,
	).Scan(
		&currentListItem.ID, &currentListItem.FileID, &currentListItem.LocalHash, &currentListItem.IncomingHash,
		&currentListItem.BaseHash, &currentListItem.SenderDeviceID,
		&currentListItem.ConflictCopy, &currentListItem.DetectedAt,
	)

	// Give the caller a clearer conflict-specific message rather than exposing
	// the raw sql.ErrNoRows value to the desktop UI.
	if databaseScanError == sql.ErrNoRows {
		return currentListItem, fmt.Errorf("conflict %d was not found or is already resolved", activeConflictID)
	}

	return currentListItem, databaseScanError
}

// MarkConflictResolved commits the user's resolution choice and updates the file's shared base hash.
//
// The conflict row update and any synchronization-base change occur inside one
// transaction so FileSync never records a resolution without also applying the
// corresponding metadata update when one is required.
func MarkConflictResolved(conflictResolvedDb *sql.DB, currentListEntry ConflictRecord, conflictResolvedResolution string) error {
	// Start a transaction because resolving a conflict can affect both the
	// conflicts table and the file's last agreed synchronization hash.
	activeDatabaseTransaction, transactionBeginError := conflictResolvedDb.Begin()
	if transactionBeginError != nil {
		return transactionBeginError
	}
	defer activeDatabaseTransaction.Rollback()

	// Mark the conflict resolved only if it is still open. Including the status
	// condition prevents two UI actions or concurrent requests from resolving
	// the same conflict more than once.
	currentOperationResult, transactionBeginError := activeDatabaseTransaction.Exec(
		`UPDATE conflicts
		 SET status = 'resolved', resolution = ?, resolved_at = CURRENT_TIMESTAMP
		 WHERE id = ? AND status = 'open'`,
		conflictResolvedResolution, currentListEntry.ID,
	)
	if transactionBeginError != nil {
		return transactionBeginError
	}

	// Confirm that exactly one open conflict row was changed.
	// Zero affected rows means another operation already resolved it or the ID
	// was invalid, so the transaction must not continue.
	rowsAffectedAffected, transactionBeginError := currentOperationResult.RowsAffected()
	if transactionBeginError != nil {
		return transactionBeginError
	}
	if rowsAffectedAffected != 1 {
		return fmt.Errorf("conflict %d was not found or is already resolved", currentListEntry.ID)
	}

	// Advance the shared base only when the user accepted the incoming version,
	// so Keep mine / Keep both still surface a conflict on the peer if synced before both sides match.
	if conflictResolvedResolution == UseIncomingChoice {
		// Once the incoming version becomes the active file, its SHA-256 digest
		// becomes the new common synchronization base for future three-way checks.
		if _, databaseWriteError := activeDatabaseTransaction.Exec(
			"UPDATE files SET last_synced_hash = ? WHERE id = ?",
			currentListEntry.IncomingHash, currentListEntry.FileID,
		); databaseWriteError != nil {
			return databaseWriteError
		}
	}

	// Commit both the resolution record and any base-hash change together.
	// If either part failed above, the deferred rollback leaves both tables unchanged.
	return activeDatabaseTransaction.Commit()
}
