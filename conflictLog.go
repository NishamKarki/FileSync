// Author: Santosh Tripathee
//
// SQLite persistence for open and resolved synchronization conflicts, linking
// local/incoming/base SHA-256 hashes, conflict copy paths, and user choices.

package main

import (
	"database/sql"
	"fmt"
)

// ConflictRecord models an unresolved three-way sync conflict row serialized
// to the Wails frontend conflicts view.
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

// ListOpenConflicts returns all unresolved conflicts ordered newest-first,
// normalizing nullable columns into empty strings for JSON consumers.
func ListOpenConflicts(sqliteDbHandle *sql.DB) ([]ConflictRecord, error) {
	// Query open conflict rows ordered by descending primary key.
	openRowCursor, rowQueryErr := sqliteDbHandle.Query(
		`SELECT id, file_id, local_hash, incoming_hash,
		        COALESCE(base_hash, ''), COALESCE(sender_device_id, ''),
		        conflict_copy, strftime('%Y-%m-%dT%H:%M:%SZ', detected_at)
		 FROM conflicts
		 WHERE status = 'open'
		 ORDER BY id DESC`,
	)
	if rowQueryErr != nil {
		return nil, rowQueryErr
	}
	defer openRowCursor.Close()

	// Scan each row into a typed ConflictRecord slice for the frontend.
	pendingRecordSlice := make([]ConflictRecord, 0)
	for openRowCursor.Next() {
		var scannedRowItem ConflictRecord
		if rowScanErr := openRowCursor.Scan(
			&scannedRowItem.ID, &scannedRowItem.FileID, &scannedRowItem.LocalHash, &scannedRowItem.IncomingHash,
			&scannedRowItem.BaseHash, &scannedRowItem.SenderDeviceID,
			&scannedRowItem.ConflictCopy, &scannedRowItem.DetectedAt,
		); rowScanErr != nil {
			return nil, rowScanErr
		}
		pendingRecordSlice = append(pendingRecordSlice, scannedRowItem)
	}

	// Surface any trailing cursor iteration error before returning results.
	return pendingRecordSlice, openRowCursor.Err()
}

// GetOpenConflict loads one unresolved conflict record by targetRowID,
// returning a clear error if the row is missing or already resolved.
func GetOpenConflict(sqliteDbHandle *sql.DB, targetRowID int64) (ConflictRecord, error) {
	var fetchedRowItem ConflictRecord

	// Filter strictly on status='open' so stale UI actions cannot double-resolve.
	rowScanErr := sqliteDbHandle.QueryRow(
		`SELECT id, file_id, local_hash, incoming_hash,
		        COALESCE(base_hash, ''), COALESCE(sender_device_id, ''),
		        conflict_copy, strftime('%Y-%m-%dT%H:%M:%SZ', detected_at)
		 FROM conflicts
		 WHERE id = ? AND status = 'open'`,
		targetRowID,
	).Scan(
		&fetchedRowItem.ID, &fetchedRowItem.FileID, &fetchedRowItem.LocalHash, &fetchedRowItem.IncomingHash,
		&fetchedRowItem.BaseHash, &fetchedRowItem.SenderDeviceID,
		&fetchedRowItem.ConflictCopy, &fetchedRowItem.DetectedAt,
	)

	// Translate sql.ErrNoRows into an actionable conflict status message.
	if rowScanErr == sql.ErrNoRows {
		return fetchedRowItem, fmt.Errorf("conflict %d was not found or is already resolved", targetRowID)
	}
	return fetchedRowItem, rowScanErr
}

// RecordConflict inserts a new conflict entry unless the same file, local
// hash, and incoming hash combination is already stored.
func RecordConflict(sqliteDbHandle *sql.DB, conflictItem ConflictRecord) error {
	// Deduplicate repeated detections of the exact same local/incoming pair.
	var existingMatchCount int
	countScanErr := sqliteDbHandle.QueryRow(
		`SELECT COUNT(*) FROM conflicts
		 WHERE file_id = ? AND local_hash = ? AND incoming_hash = ?`,
		conflictItem.FileID, conflictItem.LocalHash, conflictItem.IncomingHash,
	).Scan(&existingMatchCount)
	if countScanErr != nil {
		return countScanErr
	}
	if existingMatchCount > 0 {
		return nil
	}

	// Insert the preserved conflict details; schema defaults fill timestamps.
	_, insertExecErr := sqliteDbHandle.Exec(
		`INSERT INTO conflicts
		 (file_id, local_hash, incoming_hash, base_hash, sender_device_id, conflict_copy)
		 VALUES (?, ?, ?, ?, ?, ?)`,
		conflictItem.FileID, conflictItem.LocalHash, conflictItem.IncomingHash,
		conflictItem.BaseHash, conflictItem.SenderDeviceID, conflictItem.ConflictCopy,
	)
	return insertExecErr
}

// MarkConflictResolved marks conflictItem resolved inside a SQLite transaction
// and advances last_synced_hash when the incoming copy was accepted.
func MarkConflictResolved(sqliteDbHandle *sql.DB, conflictItem ConflictRecord, chosenActionStr string) error {
	// Open a transaction so resolution status and base-hash updates stay atomic.
	sqliteTxHandle, txBeginErr := sqliteDbHandle.Begin()
	if txBeginErr != nil {
		return txBeginErr
	}
	defer sqliteTxHandle.Rollback()

	// Guard the update with status='open' to prevent concurrent double resolution.
	updateExecRes, updateExecErr := sqliteTxHandle.Exec(
		`UPDATE conflicts
		 SET status = 'resolved', resolution = ?, resolved_at = CURRENT_TIMESTAMP
		 WHERE id = ? AND status = 'open'`,
		chosenActionStr, conflictItem.ID,
	)
	if updateExecErr != nil {
		return updateExecErr
	}

	// Verify exactly one open row transitioned to resolved.
	changedRowCount, rowsCountErr := updateExecRes.RowsAffected()
	if rowsCountErr != nil {
		return rowsCountErr
	}
	if changedRowCount != 1 {
		return fmt.Errorf("conflict %d was not found or is already resolved", conflictItem.ID)
	}

	// Advance the shared sync base only when the peer's incoming copy won.
	if chosenActionStr == UseIncomingChoice {
		if _, baseUpdateErr := sqliteTxHandle.Exec(
			"UPDATE files SET last_synced_hash = ? WHERE id = ?",
			conflictItem.IncomingHash, conflictItem.FileID,
		); baseUpdateErr != nil {
			return baseUpdateErr
		}
	}

	return sqliteTxHandle.Commit()
}
