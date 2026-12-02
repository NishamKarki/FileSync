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

// Rabindra Neupane
// RecordFileVersion records a file's chunks and metadata as a new revision when its content changes.
// Version management: Santosh Tripathee.
func RecordFileVersion(db *sql.DB, syncFolderPath, filePath, deviceID string, chunks []Chunk) error {
	return recordFileVersionContext(context.Background(), db, syncFolderPath, filePath, deviceID, chunks)
}

// Rabindra Neupane
// recordFileVersionContext executes version deduplication and persistence within a cancelable transaction.
func recordFileVersionContext(ctx context.Context, db *sql.DB, syncFolderPath, filePath, deviceID string, chunks []Chunk) error {
	if err := waitForFileReadyContext(ctx, filePath); err != nil {
		return err
	}
	rel, err := filepath.Rel(syncFolderPath, filePath)
	if err != nil {
		return err
	}
	relSlash := filepath.ToSlash(rel)
	stat, err := os.Stat(filePath)
	if err != nil {
		return err
	}

	wholeDigest, err := hashChunksWithContext(ctx, chunks)
	if err != nil {
		return err
	}

	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	var activeVer int
	verErr := tx.QueryRowContext(ctx, "SELECT current_version FROM files WHERE id = ?", relSlash).Scan(&activeVer)
	if verErr != nil && verErr != sql.ErrNoRows {
		return verErr
	}
	exists := verErr == nil
	if exists {
		var verRowID int64
		if err := tx.QueryRowContext(ctx, "SELECT id FROM file_versions WHERE file_id = ? AND version_number = ? ORDER BY id DESC LIMIT 1", relSlash, activeVer).Scan(&verRowID); err != nil {
			return err
		}
		cmpErr := compareRecordedChunks(tx, verRowID, chunks)
		if cmpErr == nil {
			if _, err := tx.ExecContext(ctx, "UPDATE file_versions SET content_hash=? WHERE id=?", wholeDigest, verRowID); err != nil {
				return err
			}
			return tx.Commit()
		}
		if !errors.Is(cmpErr, errVersionChunksDiffer) {
			return cmpErr
		}
	}

	var maxVer sql.NullInt64
	if err := tx.QueryRowContext(ctx, "SELECT MAX(version_number) FROM file_versions WHERE file_id = ?", relSlash).Scan(&maxVer); err != nil {
		return err
	}
	nextVer := activeVer + 1
	if maxVer.Valid && int64(nextVer) <= maxVer.Int64 {
		nextVer = int(maxVer.Int64) + 1
	}

	if _, err := tx.ExecContext(ctx, `INSERT INTO files (id,path,name,current_version,size,modified_by)
        VALUES (?,?,?,?,?,?) ON CONFLICT(id) DO UPDATE SET
        current_version=excluded.current_version,size=excluded.size,
        modified_by=excluded.modified_by,updated_at=CURRENT_TIMESTAMP`,
		relSlash, relSlash, filepath.Base(filePath), nextVer, stat.Size(), deviceID); err != nil {
		return err
	}

	var basedOn interface{}
	if exists {
		basedOn = activeVer
	}
	res, err := tx.ExecContext(ctx, "INSERT INTO file_versions (file_id, version_number, based_on_version, device_id, content_hash) VALUES (?,?,?,?,?)",
		relSlash, nextVer, basedOn, deviceID, wholeDigest)
	if err != nil {
		return err
	}
	newVerID, err := res.LastInsertId()
	if err != nil {
		return err
	}
	for _, blk := range chunks {
		if _, err := tx.ExecContext(ctx, "INSERT INTO chunks (file_version_id, chunk_index, chunk_hash) VALUES (?,?,?)", newVerID, blk.Index, blk.Hash); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func hashChunksWithContext(ctx context.Context, chunks []Chunk) (string, error) {
	digest := sha256.New()
	for _, blk := range chunks {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		digest.Write(blk.Data)
	}
	return fmt.Sprintf("%x", digest.Sum(nil)), nil
}

// Rabindra Neupane
// waitForFileReadyContext retries opening a file briefly to let external editors release locks.
func waitForFileReadyContext(ctx context.Context, filePath string) error {
	var lastOpenErr error
	for try := 0; try < 5; try++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		handle, err := os.Open(filePath)
		if err == nil {
			handle.Close()
			return nil
		}
		lastOpenErr = err
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(300 * time.Millisecond):
		}
	}
	return lastOpenErr
}
