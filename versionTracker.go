// Author: Santosh Tripathee

// SQLite versions a workspace file when the ordered chunk digests change.
// The file row, revision, and chunk metadata are committed as one transaction.

package main

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// Rabindra Neupane
// recordLocalRevision commits the file and its chunk hashes as one SQLite
// transaction. A snapshot with the same ordered chunks retains its revision
// number. Cancellation interrupts the readiness check and database operations.
func recordLocalRevision(activeRequestContext context.Context, localRevisionDb *sql.DB, syncFolderPath, workspaceFilePath, activeDeviceID string, preparedFileBlocks []Chunk) error {
	// Wait briefly for external editors or applications to release temporary
	// file locks before beginning metadata work.
	if awaitReadableError := awaitReadableFile(activeRequestContext, workspaceFilePath); awaitReadableError != nil {
		return awaitReadableError
	}

	// Convert the absolute filesystem path into FileSync's workspace-relative
	// file ID so database records remain portable across machines.
	relativeFilePath, operationRelError := filepath.Rel(syncFolderPath, workspaceFilePath)
	if operationRelError != nil {
		return operationRelError
	}
	normalizedRelativePath := filepath.ToSlash(relativeFilePath)

	// Read the current file metadata after the readiness check. The stored size
	// belongs to the version being recorded in this transaction.
	currentFileInfo, operationRelError := os.Stat(workspaceFilePath)
	if operationRelError != nil {
		return operationRelError
	}

	// Reconstruct the whole-file SHA-256 by hashing the chunk bytes in order.
	// This gives the version a complete content fingerprint in addition to the
	// individual chunk hashes stored later.
	activeWholeDigest, operationRelError := digestOrderedChunks(activeRequestContext, preparedFileBlocks)
	if operationRelError != nil {
		return operationRelError
	}

	// Begin one cancelable transaction for every database change associated with
	// this version. Any failure before Commit causes the deferred rollback.
	activeDatabaseTransaction, operationRelError := localRevisionDb.BeginTx(activeRequestContext, nil)
	if operationRelError != nil {
		return operationRelError
	}
	defer activeDatabaseTransaction.Rollback()

	// Determine whether FileSync already tracks this file and, if so, which
	// local version is currently active.
	var activeVersionNumber int
	databaseScanError := activeDatabaseTransaction.QueryRowContext(activeRequestContext, "SELECT current_version FROM files WHERE id = ?", normalizedRelativePath).Scan(&activeVersionNumber)
	if databaseScanError != nil && databaseScanError != sql.ErrNoRows {
		return databaseScanError
	}

	hasExistingRecord := databaseScanError == nil

	if hasExistingRecord {
		// Resolve the database row belonging to the active version so its chunk
		// identities can be compared with the newly generated snapshot.
		var verRowID int64
		if operationScanError := activeDatabaseTransaction.QueryRowContext(activeRequestContext, "SELECT id FROM file_versions WHERE file_id = ? AND version_number = ? ORDER BY id DESC LIMIT 1", normalizedRelativePath, activeVersionNumber).Scan(&verRowID); operationScanError != nil {
			return operationScanError
		}

		// compareRecordedChunks requires exact equality of chunk count, numeric
		// positions, and SHA-256 hashes.
		compareRecordedError := compareRecordedChunks(activeDatabaseTransaction, verRowID, preparedFileBlocks)

		// Identical chunks mean the file contents have not changed enough to
		// justify another logical version. Refresh the complete-file digest and
		// commit without inserting duplicate version/chunk rows.
		if compareRecordedError == nil {
			if _, databaseWriteError := activeDatabaseTransaction.ExecContext(activeRequestContext, "UPDATE file_versions SET content_hash=? WHERE id=?", activeWholeDigest, verRowID); databaseWriteError != nil {
				return databaseWriteError
			}
			return activeDatabaseTransaction.Commit()
		}

		// A normal chunk mismatch means a new version should be created.
		// Other errors indicate an actual database or query problem and must stop.
		if !errors.Is(compareRecordedError, errChunksDiffer) {
			return compareRecordedError
		}
	}

	// Query the largest version number ever used for this file. This prevents
	// version-number reuse if current_version points behind historical records.
	var activeMaxVer sql.NullInt64
	if currentOperationError := activeDatabaseTransaction.QueryRowContext(activeRequestContext, "SELECT MAX(version_number) FROM file_versions WHERE file_id = ?", normalizedRelativePath).Scan(&activeMaxVer); currentOperationError != nil {
		return currentOperationError
	}

	// Normally increment the active version by one.
	activeNextVer := activeVersionNumber + 1

	// If historical rows already contain that number or a larger one, advance
	// beyond the maximum so version identifiers remain monotonically increasing.
	if activeMaxVer.Valid && int64(activeNextVer) <= activeMaxVer.Int64 {
		activeNextVer = int(activeMaxVer.Int64) + 1
	}

	// Insert a new file record or advance the existing file to the new version.
	// updated_at is refreshed automatically when an existing row is updated.
	if _, execContextError := activeDatabaseTransaction.ExecContext(activeRequestContext, `INSERT INTO files (id,path,name,current_version,size,modified_by)
        VALUES (?,?,?,?,?,?) ON CONFLICT(id) DO UPDATE SET
        current_version=excluded.current_version,size=excluded.size,
        modified_by=excluded.modified_by,updated_at=CURRENT_TIMESTAMP`,
		normalizedRelativePath, normalizedRelativePath, filepath.Base(workspaceFilePath), activeNextVer, currentFileInfo.Size(), activeDeviceID); execContextError != nil {
		return execContextError
	}

	// Record which previous local version the new revision is based on.
	// A newly tracked file has no predecessor, so based_on_version remains NULL.
	var activeBasedOn interface{}
	if hasExistingRecord {
		activeBasedOn = activeVersionNumber
	}

	// Create the version-history row with the complete-file SHA-256 and the
	// device responsible for producing this local revision.
	currentOperationResult, operationRelError := activeDatabaseTransaction.ExecContext(activeRequestContext, "INSERT INTO file_versions (file_id, version_number, based_on_version, device_id, content_hash) VALUES (?,?,?,?,?)",
		normalizedRelativePath, activeNextVer, activeBasedOn, activeDeviceID, activeWholeDigest)
	if operationRelError != nil {
		return operationRelError
	}

	// Capture the generated version-row ID so every chunk hash can be linked to
	// this exact revision.
	newVerID, operationRelError := currentOperationResult.LastInsertId()
	if operationRelError != nil {
		return operationRelError
	}

	// Store the ordered chunk identities for later deduplication, reconstruction,
	// transfer planning, integrity verification, and damaged-chunk recovery.
	for _, currentFileBlock := range preparedFileBlocks {
		if _, execContextErr := activeDatabaseTransaction.ExecContext(activeRequestContext, "INSERT INTO chunks (file_version_id, chunk_index, chunk_hash) VALUES (?,?,?)", newVerID, currentFileBlock.Index, currentFileBlock.Hash); execContextErr != nil {
			return execContextErr
		}
	}

	// Commit only after the file row, version row, and all chunk rows have been
	// written successfully.
	return activeDatabaseTransaction.Commit()
}

// digestOrderedChunks calculates the complete-file SHA-256 from ordered chunk data.
//
// Because the chunks contain the file's original sequential bytes, hashing each
// block into one continuous SHA-256 state produces the same digest as hashing
// the complete file directly, provided the chunk order is correct.
func digestOrderedChunks(activeRequestContext context.Context, preparedFileBlocks []Chunk) (string, error) {
	// Create one SHA-256 state for the entire reconstructed byte stream.
	computedFileDigest := sha256.New()

	for _, currentFileBlock := range preparedFileBlocks {
		// Check cancellation between chunks so hashing a large file can stop
		// promptly when the surrounding operation is cancelled.
		if requestContextError := activeRequestContext.Err(); requestContextError != nil {
			return "", requestContextError
		}

		// Feed each chunk into the same digest in sequence. No separator is added,
		// because the goal is to reproduce the exact original file byte stream.
		computedFileDigest.Write(currentFileBlock.Data)
	}

	// Return the complete-file digest in the hexadecimal format used throughout FileSync.
	return fmt.Sprintf("%x", computedFileDigest.Sum(nil)), nil
}

// Rabindra Neupane
// awaitReadableFile retries opening a file briefly to let external editors release locks.
//
// Some applications temporarily hold exclusive locks while saving. Rather than
// failing version processing immediately, FileSync makes a small number of
// attempts while still honoring context cancellation.
func awaitReadableFile(activeRequestContext context.Context, workspaceFilePath string) error {
	var lastOpenErr error

	// Try up to five times before returning the most recent open error.
	for readableFileTry := 0; readableFileTry < 5; readableFileTry++ {
		// Cancellation takes priority over another filesystem attempt.
		if requestContextError := activeRequestContext.Err(); requestContextError != nil {
			return requestContextError
		}

		// A successful open is enough to show that FileSync can currently access
		// the file for the versioning operation.
		openedFileStream, operationOpenError := os.Open(workspaceFilePath)
		if operationOpenError == nil {
			openedFileStream.Close()
			return nil
		}

		lastOpenErr = operationOpenError

		// Wait briefly before retrying, but allow the caller to cancel during
		// the delay rather than blocking for the entire retry period.
		select {
		case <-activeRequestContext.Done():
			return activeRequestContext.Err()
		case <-time.After(300 * time.Millisecond):
		}
	}

	// After all retries fail, return the last filesystem error so the caller
	// receives the most relevant reason the file could not become ready.
	return lastOpenErr
}
