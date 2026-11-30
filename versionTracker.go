//////// Aurthor: Santosh Tripathee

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

// Chunks a file, hashes it and records it as a new version in the database.
// If the file is new, its added to the files table with version 1.
// If it already exists, a new version is recoreded, linked back to the version it came
// from (this is what let us detect conflicts later).
// Rabindra Neupane
// Version management: Santosh Tripathee. Atomic recording and unchanged-content
// deduplication: Rabindra Neupane. Watcher events alone do not create revisions.
func RecordFileVersion(db *sql.DB, syncFolderPath, filePath, deviceID string, chunks []Chunk) error {
	// Preserve the original entry point for callers outside a transfer.
	return recordFileVersionContext(context.Background(), db, syncFolderPath, filePath, deviceID, chunks)
}

// Rabindra Neupane
// recordFileVersionContext records one complete version or rolls it back on cancellation.
func recordFileVersionContext(ctx context.Context, db *sql.DB, syncFolderPath, filePath, deviceID string, chunks []Chunk) error {
	// Wait for applications such as Word to finish writing the file.
	if fileReadyError := waitForFileReadyContext(ctx, filePath); fileReadyError != nil {
		return fileReadyError
	}
	relativePath, relativePathCalculationError := filepath.Rel(syncFolderPath, filePath)
	if relativePathCalculationError != nil {
		return relativePathCalculationError
	}
	relativePath = filepath.ToSlash(relativePath)
	fileInformation, fileStatError := os.Stat(filePath)
	if fileStatError != nil {
		return fileStatError
	}
	// Hash the snapshot before opening the version transaction.
	hasher := sha256.New()
	for _, chunk := range chunks {
		if err := ctx.Err(); err != nil {
			return err
		}
		hasher.Write(chunk.Data)
	}
	contentHash := fmt.Sprintf("%x", hasher.Sum(nil))
	databaseTransaction, transactionStartError := db.BeginTx(ctx, nil)
	if transactionStartError != nil {
		return transactionStartError
	}
	defer databaseTransaction.Rollback()
	var current int
	currentVersionQueryError := databaseTransaction.QueryRowContext(ctx, "SELECT current_version FROM files WHERE id = ?", relativePath).Scan(&current)
	if currentVersionQueryError != nil && currentVersionQueryError != sql.ErrNoRows {
		return currentVersionQueryError
	}
	known := currentVersionQueryError == nil
	if known {
		var id int64
		if versionIDQueryError := databaseTransaction.QueryRowContext(ctx, "SELECT id FROM file_versions WHERE file_id = ? AND version_number = ? ORDER BY id DESC LIMIT 1", relativePath, current).Scan(&id); versionIDQueryError != nil {
			return versionIDQueryError
		}
		comparison := compareRecordedChunks(databaseTransaction, id, chunks)
		if comparison == nil {
			// Backfill Santosh's whole-file hash for pre-migration versions.
			if _, contentHashUpdateError := databaseTransaction.ExecContext(ctx, "UPDATE file_versions SET content_hash=? WHERE id=?", contentHash, id); contentHashUpdateError != nil {
				return contentHashUpdateError
			}
			return databaseTransaction.Commit()
		}
		if !errors.Is(comparison, errVersionChunksDiffer) {
			return comparison
		}
	}
	var maximum sql.NullInt64
	if maximumVersionQueryError := databaseTransaction.QueryRowContext(ctx, "SELECT MAX(version_number) FROM file_versions WHERE file_id = ?", relativePath).Scan(&maximum); maximumVersionQueryError != nil {
		return maximumVersionQueryError
	}
	next := current + 1
	if maximum.Valid && int64(next) <= maximum.Int64 {
		next = int(maximum.Int64) + 1
	}
	_, fileRecordSavingError := databaseTransaction.ExecContext(ctx, `INSERT INTO files (id,path,name,current_version,size,modified_by)
        VALUES (?,?,?,?,?,?) ON CONFLICT(id) DO UPDATE SET
        current_version=excluded.current_version,size=excluded.size,
        modified_by=excluded.modified_by,updated_at=CURRENT_TIMESTAMP`, relativePath, relativePath, filepath.Base(filePath), next, fileInformation.Size(), deviceID)
	if fileRecordSavingError != nil {
		return fileRecordSavingError
	}
	var parent interface{}
	if known {
		parent = current
	}
	// Santosh's content hash joins the existing atomic version/chunk transaction.
	versionInsertResult, versionSavingError := databaseTransaction.ExecContext(ctx, "INSERT INTO file_versions (file_id, version_number, based_on_version, device_id, content_hash) VALUES (?,?,?,?,?)", relativePath, next, parent, deviceID, contentHash)
	if versionSavingError != nil {
		return versionSavingError
	}
	versionID, versionIDReadingError := versionInsertResult.LastInsertId()
	if versionIDReadingError != nil {
		return versionIDReadingError
	}
	// Write each chunk under the new version in the same database transaction.
	for _, chunk := range chunks {
		if _, chunkSavingError := databaseTransaction.ExecContext(ctx, "INSERT INTO chunks (file_version_id, chunk_index, chunk_hash) VALUES (?,?,?)", versionID, chunk.Index, chunk.Hash); chunkSavingError != nil {
			return chunkSavingError
		}
	}
	return databaseTransaction.Commit()
}

// Some apps (like Word, or Windows during a large copy) briefly lock a file
// while writing it. Instead of failing immediately, wait a moment and retry
// a few times before giving up.
func waitForFileReady(filePath string) error {
	// Preserve the existing wait behavior when there is no transfer context.
	return waitForFileReadyContext(context.Background(), filePath)
}

// Rabindra Neupane
// waitForFileReadyContext stops retrying a locked file when the transfer is cancelled.
func waitForFileReadyContext(ctx context.Context, filePath string) error {
	// Keep the last opening error so it can be returned after all retries fail.
	var lastError error

	// Retry briefly because another program may release the file after finishing a write.
	// Retry the file probe while another program may still be saving it.
	for attempt := 0; attempt < 5; attempt++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		// Open the file to check whether it is ready to be read.
		file, fileOpeningError := os.Open(filePath)
		// Return as soon as the file can be opened successfully.
		if fileOpeningError == nil {
			file.Close()
			return nil
		}
		// Save the error and wait before trying again.
		lastError = fileOpeningError
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(300 * time.Millisecond):
		}
	}

	// Return the final error after every retry has failed.
	return lastError
}

// Author: Santosh Tripathee. Integration: Rabindra Neupane.
// Rabindra Neupane
// computeContentHash calculates one SHA-256 hash for the whole file from its chunks.
// The chunks are fed in order, so the result is the same as hashing the
// complete file at once. The same content always gives the same hash, on any
// device and with any chunk size. Conflict detection compares these hashes
// instead of version numbers, because each device counts its own versions.
func computeContentHash(chunks []Chunk) string {
	// Create one hasher for the complete ordered file contents.
	contentHasher := sha256.New()

	// ChunkFile returns the chunks in order (index 0, 1, 2, ...)
	for _, chunk := range chunks {
		contentHasher.Write(chunk.Data)
	}

	return fmt.Sprintf("%x", contentHasher.Sum(nil))
}
