//////// Author: Santosh Tripathee
//
// Local file versioning and metadata persistence for FileSync.
//
// This file records new local revisions in SQLite after chunking has completed.
// Existing versions are deduplicated by comparing their ordered chunk hashes,
// while genuinely changed content receives a new local version number together
// with complete-file and per-chunk SHA-256 metadata.
//
// All database changes for one revision are performed inside a transaction so
// the files, file_versions, and chunks tables cannot be left partially updated.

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
// RecordFileVersion records a file's chunks and metadata as a new revision when its content changes.
// Version management: Santosh Tripathee.
//
// This convenience wrapper uses a background context for callers that do not
// need cancellation while the file is checked and its version is recorded.
func RecordFileVersion(db *sql.DB, syncFolderPath, filePath, deviceID string, chunks []Chunk) error {
	return recordFileVersionContext(context.Background(), db, syncFolderPath, filePath, deviceID, chunks)
}

// Rabindra Neupane
// recordFileVersionContext executes version deduplication and persistence within a cancelable transaction.
//
// The file is first allowed a short period to become readable, which helps with
// editors that temporarily lock files while saving. FileSync then derives the
// workspace-relative identity, calculates the complete-file SHA-256 from the
// ordered chunks, and compares the result against the currently active version.
//
// If the active version already contains the same ordered chunk hashes, no new
// version number is created. Otherwise, the files row, version-history row, and
// all chunk hashes are committed together in one SQLite transaction.
func recordFileVersionContext(ctx context.Context, db *sql.DB, syncFolderPath, filePath, deviceID string, chunks []Chunk) error {
	// Wait briefly for external editors or applications to release temporary
	// file locks before beginning metadata work.
	if err := waitForFileReadyContext(ctx, filePath); err != nil {
		return err
	}

	// Convert the absolute filesystem path into FileSync's workspace-relative
	// file ID so database records remain portable across machines.
	rel, err := filepath.Rel(syncFolderPath, filePath)
	if err != nil {
		return err
	}
	relSlash := filepath.ToSlash(rel)

	// Read the current file metadata after the readiness check. The stored size
	// belongs to the version being recorded in this transaction.
	stat, err := os.Stat(filePath)
	if err != nil {
		return err
	}

	// Reconstruct the whole-file SHA-256 by hashing the chunk bytes in order.
	// This gives the version a complete content fingerprint in addition to the
	// individual chunk hashes stored later.
	wholeDigest, err := hashChunksWithContext(ctx, chunks)
	if err != nil {
		return err
	}

	// Begin one cancelable transaction for every database change associated with
	// this version. Any failure before Commit causes the deferred rollback.
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	// Determine whether FileSync already tracks this file and, if so, which
	// local version is currently active.
	var activeVer int
	verErr := tx.QueryRowContext(ctx, "SELECT current_version FROM files WHERE id = ?", relSlash).Scan(&activeVer)
	if verErr != nil && verErr != sql.ErrNoRows {
		return verErr
	}

	exists := verErr == nil

	if exists {
		// Resolve the database row belonging to the active version so its chunk
		// identities can be compared with the newly generated snapshot.
		var verRowID int64
		if err := tx.QueryRowContext(ctx, "SELECT id FROM file_versions WHERE file_id = ? AND version_number = ? ORDER BY id DESC LIMIT 1", relSlash, activeVer).Scan(&verRowID); err != nil {
			return err
		}

		// compareRecordedChunks requires exact equality of chunk count, numeric
		// positions, and SHA-256 hashes.
		cmpErr := compareRecordedChunks(tx, verRowID, chunks)

		// Identical chunks mean the file contents have not changed enough to
		// justify another logical version. Refresh the complete-file digest and
		// commit without inserting duplicate version/chunk rows.
		if cmpErr == nil {
			if _, err := tx.ExecContext(ctx, "UPDATE file_versions SET content_hash=? WHERE id=?", wholeDigest, verRowID); err != nil {
				return err
			}
			return tx.Commit()
		}

		// A normal chunk mismatch means a new version should be created.
		// Other errors indicate an actual database or query problem and must stop.
		if !errors.Is(cmpErr, errVersionChunksDiffer) {
			return cmpErr
		}
	}

	// Query the largest version number ever used for this file. This prevents
	// version-number reuse if current_version points behind historical records.
	var maxVer sql.NullInt64
	if err := tx.QueryRowContext(ctx, "SELECT MAX(version_number) FROM file_versions WHERE file_id = ?", relSlash).Scan(&maxVer); err != nil {
		return err
	}

	// Normally increment the active version by one.
	nextVer := activeVer + 1

	// If historical rows already contain that number or a larger one, advance
	// beyond the maximum so version identifiers remain monotonically increasing.
	if maxVer.Valid && int64(nextVer) <= maxVer.Int64 {
		nextVer = int(maxVer.Int64) + 1
	}

	// Insert a new file record or advance the existing file to the new version.
	// updated_at is refreshed automatically when an existing row is updated.
	if _, err := tx.ExecContext(ctx, `INSERT INTO files (id,path,name,current_version,size,modified_by)
        VALUES (?,?,?,?,?,?) ON CONFLICT(id) DO UPDATE SET
        current_version=excluded.current_version,size=excluded.size,
        modified_by=excluded.modified_by,updated_at=CURRENT_TIMESTAMP`,
		relSlash, relSlash, filepath.Base(filePath), nextVer, stat.Size(), deviceID); err != nil {
		return err
	}

	// Record which previous local version the new revision is based on.
	// A newly tracked file has no predecessor, so based_on_version remains NULL.
	var basedOn interface{}
	if exists {
		basedOn = activeVer
	}

	// Create the version-history row with the complete-file SHA-256 and the
	// device responsible for producing this local revision.
	res, err := tx.ExecContext(ctx, "INSERT INTO file_versions (file_id, version_number, based_on_version, device_id, content_hash) VALUES (?,?,?,?,?)",
		relSlash, nextVer, basedOn, deviceID, wholeDigest)
	if err != nil {
		return err
	}

	// Capture the generated version-row ID so every chunk hash can be linked to
	// this exact revision.
	newVerID, err := res.LastInsertId()
	if err != nil {
		return err
	}

	// Store the ordered chunk identities for later deduplication, reconstruction,
	// transfer planning, integrity verification, and damaged-chunk recovery.
	for _, blk := range chunks {
		if _, err := tx.ExecContext(ctx, "INSERT INTO chunks (file_version_id, chunk_index, chunk_hash) VALUES (?,?,?)", newVerID, blk.Index, blk.Hash); err != nil {
			return err
		}
	}

	// Commit only after the file row, version row, and all chunk rows have been
	// written successfully.
	return tx.Commit()
}

// hashChunksWithContext calculates the complete-file SHA-256 from ordered chunk data.
//
// Because the chunks contain the file's original sequential bytes, hashing each
// block into one continuous SHA-256 state produces the same digest as hashing
// the complete file directly, provided the chunk order is correct.
func hashChunksWithContext(ctx context.Context, chunks []Chunk) (string, error) {
	// Create one SHA-256 state for the entire reconstructed byte stream.
	digest := sha256.New()

	for _, blk := range chunks {
		// Check cancellation between chunks so hashing a large file can stop
		// promptly when the surrounding operation is cancelled.
		if err := ctx.Err(); err != nil {
			return "", err
		}

		// Feed each chunk into the same digest in sequence. No separator is added,
		// because the goal is to reproduce the exact original file byte stream.
		digest.Write(blk.Data)
	}

	// Return the complete-file digest in the hexadecimal format used throughout FileSync.
	return fmt.Sprintf("%x", digest.Sum(nil)), nil
}

// Rabindra Neupane
// waitForFileReadyContext retries opening a file briefly to let external editors release locks.
//
// Some applications temporarily hold exclusive locks while saving. Rather than
// failing version processing immediately, FileSync makes a small number of
// attempts while still honoring context cancellation.
func waitForFileReadyContext(ctx context.Context, filePath string) error {
	var lastOpenErr error

	// Try up to five times before returning the most recent open error.
	for try := 0; try < 5; try++ {
		// Cancellation takes priority over another filesystem attempt.
		if err := ctx.Err(); err != nil {
			return err
		}

		// A successful open is enough to show that FileSync can currently access
		// the file for the versioning operation.
		handle, err := os.Open(filePath)
		if err == nil {
			handle.Close()
			return nil
		}

		lastOpenErr = err

		// Wait briefly before retrying, but allow the caller to cancel during
		// the delay rather than blocking for the entire retry period.
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(300 * time.Millisecond):
		}
	}

	// After all retries fail, return the last filesystem error so the caller
	// receives the most relevant reason the file could not become ready.
	return lastOpenErr
}
