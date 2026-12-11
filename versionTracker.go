//////// Author: Santosh Tripathee
//
// Local version tracking records changes under a stable file identity. It compares whole-file
// digests and writes the resulting version and chunk metadata together.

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
// RecordFileVersion maps a file's chunks and metadata as a new revision when its content
// differs from the latest recorded revision.
// Version management: Santosh Tripathee.
//
// This convenience wrapper uses a background context for callers that do not
// need cancellation while the file is checked and its version is recorded.
func RecordFileVersion(metadataDatabaseHandle *sql.DB, syncFolderPath, targetFilePath, registeredDeviceID string, orderedFileChunks []Chunk) error {
	return recordFileVersionContext(context.Background(), metadataDatabaseHandle, syncFolderPath, targetFilePath, registeredDeviceID, orderedFileChunks)
}

// Rabindra Neupane
// recordFileVersionContext checks for duplicate revisions and updates version metadata in a context-aware transaction.
//
// The file is first allowed a short period to become readable, which helps with
// editors that temporarily lock files while saving. FileSync then derives the
// workspace-relative identity, calculates the complete-file SHA-256 from the
// ordered chunks, and compares the result against the currently active version.
//
// If the active version already contains the same ordered chunk hashes, no new
// version number is created. Otherwise, the files row, version-history row, and
// all chunk hashes are committed together in one SQLite transaction.
func recordFileVersionContext(operationRequestContext context.Context, metadataDatabaseHandle *sql.DB, syncFolderPath, targetFilePath, registeredDeviceID string, orderedFileChunks []Chunk) error {
	// Pause briefly for external editors or applications to release temporary file locks before
	// beginning metadata work.
	if currentOperationError := waitForFileReadyContext(operationRequestContext, targetFilePath); currentOperationError != nil {
		return currentOperationError
	}

	// Translate the absolute filesystem path into FileSync's workspace-relative file ID so
	// database records remain portable across machines.
	relativeEntryPath, relativePathError := filepath.Rel(syncFolderPath, targetFilePath)
	if relativePathError != nil {
		return relativePathError
	}
	slashRelativePath := filepath.ToSlash(relativeEntryPath)

	// Read the current file metadata after the readiness check. The stored size
	// belongs to the version being recorded in this transaction.
	currentFileInfo, relativePathError := os.Stat(targetFilePath)
	if relativePathError != nil {
		return relativePathError
	}

	// Reconstruct the whole-file SHA-256 by hashing the chunk bytes in order.
	// This gives the version a complete content fingerprint in addition to the
	// individual chunk hashes stored later.
	wholeFileHasher, relativePathError := hashChunksWithContext(operationRequestContext, orderedFileChunks)
	if relativePathError != nil {
		return relativePathError
	}

	// Begin one cancelable transaction for every database change associated with
	// this version. Any failure before Commit causes the deferred rollback.
	metadataWriteTransaction, relativePathError := metadataDatabaseHandle.BeginTx(operationRequestContext, nil)
	if relativePathError != nil {
		return relativePathError
	}
	// An early return leaves this transaction uncommitted, so release it and discard any pending
	// changes.
	defer metadataWriteTransaction.Rollback()

	// Identify whether FileSync already tracks this file and, if so, which local version is
	// currently active.
	var activeVersionNumber int
	versionLookupError := metadataWriteTransaction.QueryRowContext(operationRequestContext, "SELECT current_version FROM files WHERE id = ?", slashRelativePath).Scan(&activeVersionNumber)
	if versionLookupError != nil && versionLookupError != sql.ErrNoRows {
		return versionLookupError
	}

	// A successful lookup gives this revision an existing file history. The following checks
	// distinguish a new file from a query failure.
	doesRecordExist := versionLookupError == nil

	if doesRecordExist {
		// Determine the database row belonging to the active version so its chunk identities can
		// be compared with the newly generated snapshot.
		var verRowID int64
		if currentOperationError := metadataWriteTransaction.QueryRowContext(operationRequestContext, "SELECT id FROM file_versions WHERE file_id = ? AND version_number = ? ORDER BY id DESC LIMIT 1", slashRelativePath, activeVersionNumber).Scan(&verRowID); currentOperationError != nil {
			return currentOperationError
		}

		// compareRecordedChunks checks that both layouts have the same block count, numeric
		// positions, and SHA-256 hashes.
		fileComparisonError := compareRecordedChunks(metadataWriteTransaction, verRowID, orderedFileChunks)

		// Identical chunks mean the file bytes have not changed enough to justify another logical
		// version. Refresh the complete-file digest and commit without inserting duplicate
		// version/chunk rows.
		if fileComparisonError == nil {
			if _, currentOperationError := metadataWriteTransaction.ExecContext(operationRequestContext, "UPDATE file_versions SET content_hash=? WHERE id=?", wholeFileHasher, verRowID); currentOperationError != nil {
				return currentOperationError
			}
			return metadataWriteTransaction.Commit()
		}

		// A normal chunk mismatch means a new version should be created.
		// Other errors indicate an actual database or query problem and must stop.
		if !errors.Is(fileComparisonError, errVersionChunksDiffer) {
			return fileComparisonError
		}
	}

	// Query the largest version number ever used for this file. This prevents
	// version-number reuse if current_version points behind historical records.
	var maximumVersionNumber sql.NullInt64
	if currentOperationError := metadataWriteTransaction.QueryRowContext(operationRequestContext, "SELECT MAX(version_number) FROM file_versions WHERE file_id = ?", slashRelativePath).Scan(&maximumVersionNumber); currentOperationError != nil {
		return currentOperationError
	}

	// Normally increment the active version by one.
	nextVersionNumber := activeVersionNumber + 1

	// If historical rows already contain that number or a larger one, advance
	// beyond the maximum so version identifiers remain monotonically increasing.
	if maximumVersionNumber.Valid && int64(nextVersionNumber) <= maximumVersionNumber.Int64 {
		nextVersionNumber = int(maximumVersionNumber.Int64) + 1
	}

	// Insert a new file record or advance the existing file to the new version.
	// updated_at is refreshed automatically when an existing row is updated.
	if _, currentOperationError := metadataWriteTransaction.ExecContext(operationRequestContext, `INSERT INTO files (id,path,name,current_version,size,modified_by)
        VALUES (?,?,?,?,?,?) ON CONFLICT(id) DO UPDATE SET
        current_version=excluded.current_version,size=excluded.size,
        modified_by=excluded.modified_by,updated_at=CURRENT_TIMESTAMP`,
		slashRelativePath, slashRelativePath, filepath.Base(targetFilePath), nextVersionNumber, currentFileInfo.Size(), registeredDeviceID); currentOperationError != nil {
		return currentOperationError
	}

	// Log which previous local version the new revision is based on. A newly tracked file has no
	// predecessor, so based_on_version remains NULL.
	var baseVersionDigest interface{}
	if doesRecordExist {
		baseVersionDigest = activeVersionNumber
	}

	// Set up the version-history row with the complete-file SHA-256 and the device responsible for
	// producing this local revision.
	databaseExecutionResult, relativePathError := metadataWriteTransaction.ExecContext(operationRequestContext, "INSERT INTO file_versions (file_id, version_number, based_on_version, device_id, content_hash) VALUES (?,?,?,?,?)",
		slashRelativePath, nextVersionNumber, baseVersionDigest, registeredDeviceID, wholeFileHasher)
	if relativePathError != nil {
		return relativePathError
	}

	// Capture the generated version-row ID so each chunk hash can be linked to this exact
	// revision.
	newVerID, relativePathError := databaseExecutionResult.LastInsertId()
	if relativePathError != nil {
		return relativePathError
	}

	// Record the ordered chunk identities for later deduplication, reconstruction, transfer
	// planning, integrity verification, and damaged-chunk recovery.
	for _, currentFileChunk := range orderedFileChunks {
		if _, currentOperationError := metadataWriteTransaction.ExecContext(operationRequestContext, "INSERT INTO chunks (file_version_id, chunk_index, chunk_hash) VALUES (?,?,?)", newVerID, currentFileChunk.FileChunkIndex, currentFileChunk.FileChunkDigest); currentOperationError != nil {
			return currentOperationError
		}
	}

	// Commit only after the file row, version row, and all chunk rows have been
	// written successfully.
	return metadataWriteTransaction.Commit()
}

// hashChunksWithContext calculates the complete-file SHA-256 from ordered chunk data.
//
// Because the chunks contain the file's original sequential bytes, hashing each
// block into one continuous SHA-256 state produces the same digest as hashing
// the complete file directly, provided the chunk order is correct.
func hashChunksWithContext(operationRequestContext context.Context, orderedFileChunks []Chunk) (string, error) {
	// Set up one SHA-256 state for the entire reconstructed byte stream.
	computedContentDigest := sha256.New()

	for _, currentFileChunk := range orderedFileChunks {
		// Inspect cancellation between chunks so hashing a large file can stop promptly when the
		// surrounding operation is cancelled.
		if contextCancellationError := operationRequestContext.Err(); contextCancellationError != nil {
			return "", contextCancellationError
		}

		// Feed each chunk into the same digest in sequence. No separator is added,
		// because the goal is to reproduce the exact original file byte stream.
		computedContentDigest.Write(currentFileChunk.FileChunkBytes)
	}

	// Return the complete-file digest in the hexadecimal format used throughout FileSync.
	return fmt.Sprintf("%x", computedContentDigest.Sum(nil)), nil
}

// Rabindra Neupane
// waitForFileReadyContext retries briefly while another process may still hold the file open.
//
// Some applications temporarily hold exclusive locks while saving. Rather than
// failing version processing immediately, FileSync makes a small number of
// attempts while still honoring context cancellation.
func waitForFileReadyContext(operationRequestContext context.Context, targetFilePath string) error {
	var lastOpenErr error

	// Try up to five times before returning the most recent open error.
	for currentRetryAttempt := 0; currentRetryAttempt < 5; currentRetryAttempt++ {
		// Cancellation takes priority over another filesystem attempt.
		if contextCancellationError := operationRequestContext.Err(); contextCancellationError != nil {
			return contextCancellationError
		}

		// A successful open is enough to show that FileSync can currently access
		// the file for the versioning operation.
		openedInputFile, inputOpenError := os.Open(targetFilePath)
		if inputOpenError == nil {
			openedInputFile.Close()
			return nil
		}

		lastOpenErr = inputOpenError

		// Pause briefly before retrying, but allow the caller to cancel during the delay rather
		// than blocking for the entire retry period.
		select {
		case <-operationRequestContext.Done():
			return operationRequestContext.Err()
		case <-time.After(300 * time.Millisecond):
		}
	}

	// Once all retries fail, return the last filesystem error so the caller receives the most
	// relevant reason the file could not become ready.
	return lastOpenErr
}
