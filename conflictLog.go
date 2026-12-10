// Author: Santosh Tripathee
//
// SQLite conflict records link the saved revisions with their hashes and resolution state. The
// lookup functions expose open entries, and a completed resolution records the choice.

package main

import (
	"database/sql"
	"fmt"
)

// ConflictRecord contains an unresolved sync conflict entry exposed to the desktop UI.
//
// The three hashes capture the state used by FileSync's conflict detector: LocalVersionDigest is the
// receiver's file, IncomingVersionDigest is the peer's proposed version, and AgreedBaseDigest is the last digest of
// the complete file both peers previously agreed on.
//
// ConflictCopy points to the preserved incoming copy so the user can inspect or
// recover it without losing either side of the conflict.
type ConflictRecord struct {
	ConflictRecordID      int64  `json:"id"`
	ConflictingFileID     string `json:"fileId"`
	LocalVersionDigest    string `json:"localHash"`
	IncomingVersionDigest string `json:"incomingHash"`
	AgreedBaseDigest      string `json:"baseHash"`
	SenderDeviceID        string `json:"senderDeviceId"`
	SavedConflictCopyPath string `json:"conflictCopy"`
	ConflictDetectionTime string `json:"detectedAt"`
}

// RecordFileVersionConflict saves an incoming conflict entry unless an identical pair is already stored.
//
// Duplicate suppression uses the file ID together with the local and incoming
// hashes. This prevents repeated sync attempts involving the same two versions
// from creating multiple identical conflict rows in the UI.
func RecordFileVersionConflict(metadataDatabaseHandle *sql.DB, selectedConflictRecord ConflictRecord) error {
	// Inspect whether this exact local/received version pair has already been recorded for the
	// file before inserting another conflict entry.
	var currentItemCount int
	currentOperationError := metadataDatabaseHandle.QueryRow(
		`SELECT COUNT(*) FROM conflicts
		 WHERE file_id = ? AND local_hash = ? AND incoming_hash = ?`,
		selectedConflictRecord.ConflictingFileID, selectedConflictRecord.LocalVersionDigest, selectedConflictRecord.IncomingVersionDigest,
	).Scan(&currentItemCount)
	if currentOperationError != nil {
		return currentOperationError
	}

	// An existing row already preserves this conflict, so no second database
	// record is needed even if another transfer detects the same condition.
	if currentItemCount > 0 {
		return nil
	}

	// Save the hashes, sender identity, and preserved conflict-copy location. detected_at and
	// status are supplied by the table defaults/schema.
	_, currentOperationError = metadataDatabaseHandle.Exec(
		`INSERT INTO conflicts
		 (file_id, local_hash, incoming_hash, base_hash, sender_device_id, conflict_copy)
		 VALUES (?, ?, ?, ?, ?, ?)`,
		selectedConflictRecord.ConflictingFileID, selectedConflictRecord.LocalVersionDigest, selectedConflictRecord.IncomingVersionDigest,
		selectedConflictRecord.AgreedBaseDigest, selectedConflictRecord.SenderDeviceID, selectedConflictRecord.SavedConflictCopyPath,
	)
	return currentOperationError
}

// ListOpenConflicts retrieves all unresolved conflicts ordered from newest to oldest.
//
// Only stores still awaiting a user decision are returned. Nullable historical fields are
// normalized to empty strings so the frontend receives predictable JSON values instead of SQL NULL
// values.
func ListOpenConflicts(metadataDatabaseHandle *sql.DB) ([]ConflictRecord, error) {
	// Read the newest unresolved conflicts first so the conflict panel surfaces
	// the most recently detected problems at the top of the list.
	databaseResultRows, databaseQueryError := metadataDatabaseHandle.Query(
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
	defer databaseResultRows.Close()

	// Translate each database row into the structure exposed through Wails.
	operationResultList := make([]ConflictRecord, 0)
	for databaseResultRows.Next() {
		var selectedConflictRecord ConflictRecord
		if rowScanError := databaseResultRows.Scan(
			&selectedConflictRecord.ConflictRecordID, &selectedConflictRecord.ConflictingFileID, &selectedConflictRecord.LocalVersionDigest, &selectedConflictRecord.IncomingVersionDigest,
			&selectedConflictRecord.AgreedBaseDigest, &selectedConflictRecord.SenderDeviceID,
			&selectedConflictRecord.SavedConflictCopyPath, &selectedConflictRecord.ConflictDetectionTime,
		); rowScanError != nil {
			return nil, rowScanError
		}

		// Keep the decoded record only after all of its columns were scanned successfully.
		operationResultList = append(operationResultList, selectedConflictRecord)
	}

	// rows.Err catches database/iteration failures that can occur after the
	// query itself succeeded and some rows were already returned.
	return operationResultList, databaseResultRows.Err()
}

// GetOpenConflict retrieves a single unresolved conflict record by ID.
//
// Resolution code uses this lookup so an already-resolved conflict cannot be
// processed again using stale UI state.
func GetOpenConflict(metadataDatabaseHandle *sql.DB, conflictRecordID int64) (ConflictRecord, error) {
	var selectedConflictRecord ConflictRecord

	// Restrict the lookup to status='open'. A resolved row therefore behaves
	// the same as an unknown ID from the resolver's point of view.
	currentOperationError := metadataDatabaseHandle.QueryRow(
		`SELECT id, file_id, local_hash, incoming_hash,
		        COALESCE(base_hash, ''), COALESCE(sender_device_id, ''),
		        conflict_copy, strftime('%Y-%m-%dT%H:%M:%SZ', detected_at)
		 FROM conflicts
		 WHERE id = ? AND status = 'open'`,
		conflictRecordID,
	).Scan(
		&selectedConflictRecord.ConflictRecordID, &selectedConflictRecord.ConflictingFileID, &selectedConflictRecord.LocalVersionDigest, &selectedConflictRecord.IncomingVersionDigest,
		&selectedConflictRecord.AgreedBaseDigest, &selectedConflictRecord.SenderDeviceID,
		&selectedConflictRecord.SavedConflictCopyPath, &selectedConflictRecord.ConflictDetectionTime,
	)

	// Give the caller a clearer conflict-specific message rather than exposing
	// the raw sql.ErrNoRows value to the desktop UI.
	if currentOperationError == sql.ErrNoRows {
		return selectedConflictRecord, fmt.Errorf("conflict %d was not found or is already resolved", conflictRecordID)
	}

	return selectedConflictRecord, currentOperationError
}

// MarkConflictResolved commits the user's resolution choice and updates the file's last agreed
// revision hash.
//
// The conflict row update and any synchronization-base change occur inside one
// transaction so FileSync never records a resolution without also applying the
// corresponding metadata update when one is required.
func MarkConflictResolved(metadataDatabaseHandle *sql.DB, selectedConflictRecord ConflictRecord, conflictResolutionResult string) error {
	// Begin a transaction because resolving a conflict can affect both the conflicts table and the
	// file's last agreed synchronization hash.
	metadataWriteTransaction, transactionStartError := metadataDatabaseHandle.Begin()
	if transactionStartError != nil {
		return transactionStartError
	}
	// An early return leaves this transaction uncommitted, so release it and discard any pending
	// changes.
	defer metadataWriteTransaction.Rollback()

	// Flag the conflict resolved only if it is still open. Including the status condition prevents
	// two UI actions or concurrent requests from resolving the same conflict more than once.
	databaseExecutionResult, transactionStartError := metadataWriteTransaction.Exec(
		`UPDATE conflicts
		 SET status = 'resolved', resolution = ?, resolved_at = CURRENT_TIMESTAMP
		 WHERE id = ? AND status = 'open'`,
		conflictResolutionResult, selectedConflictRecord.ConflictRecordID,
	)
	if transactionStartError != nil {
		return transactionStartError
	}

	// Confirm that exactly one open conflict row was changed.
	// Zero affected rows means another operation already resolved it or the ID
	// was invalid, so the transaction must not continue.
	affectedDatabaseRowCount, transactionStartError := databaseExecutionResult.RowsAffected()
	if transactionStartError != nil {
		return transactionStartError
	}
	if affectedDatabaseRowCount != 1 {
		return fmt.Errorf("conflict %d was not found or is already resolved", selectedConflictRecord.ConflictRecordID)
	}

	// Advance the last agreed revision only when the user accepted the received version, so Keep
	// mine / Keep both still surface a conflict on the peer if synced before both sides match.
	if conflictResolutionResult == UseIncomingChoice {
		// Once the received version becomes the active file, its SHA-256 digest becomes the new
		// common synchronization base for future three-way checks.
		if _, statementExecutionError := metadataWriteTransaction.Exec(
			"UPDATE files SET last_synced_hash = ? WHERE id = ?",
			selectedConflictRecord.IncomingVersionDigest, selectedConflictRecord.ConflictingFileID,
		); statementExecutionError != nil {
			return statementExecutionError
		}
	}

	// Commit both the resolution record and any base-hash change together.
	// If either part failed above, the deferred rollback leaves both tables unchanged.
	return metadataWriteTransaction.Commit()
}
