// Author: Santosh Tripathee
//
// Transactional SQLite file-versioning helpers that record logical revisions
// and ordered chunk digests only when a workspace file's content actually changes.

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

// awaitReadableFile retries opening diskFilePath up to five times to tolerate
// transient exclusive locks held by editors while respecting context cancellation.
// Author: Rabindra Neupane
func awaitReadableFile(callerCancelCtx context.Context, diskFilePath string) error {
	var recentOpenErr error
	for probeAttemptIdx := 0; probeAttemptIdx < 5; probeAttemptIdx++ {
		if ctxErr := callerCancelCtx.Err(); ctxErr != nil {
			return ctxErr
		}

		// Close immediately once a read open succeeds.
		probeFileHandle, openAttemptErr := os.Open(diskFilePath)
		if openAttemptErr == nil {
			probeFileHandle.Close()
			return nil
		}
		recentOpenErr = openAttemptErr

		// Wait 300ms between attempts unless the caller cancels early.
		select {
		case <-callerCancelCtx.Done():
			return callerCancelCtx.Err()
		case <-time.After(300 * time.Millisecond):
		}
	}
	return recentOpenErr
}

// digestOrderedChunks hashes chunkSliceList sequentially into a single
// complete-file SHA-256 hex digest, checking cancellation between blocks.
func digestOrderedChunks(callerCancelCtx context.Context, chunkSliceList []Chunk) (string, error) {
	streamShaHasher := sha256.New()
	for _, blockItem := range chunkSliceList {
		if ctxErr := callerCancelCtx.Err(); ctxErr != nil {
			return "", ctxErr
		}
		streamShaHasher.Write(blockItem.Data)
	}
	return fmt.Sprintf("%x", streamShaHasher.Sum(nil)), nil
}

// recordLocalRevision stores a workspace file snapshot and its chunk hashes
// inside one SQLite transaction, reusing the current revision if chunks match.
// Author: Rabindra Neupane
func recordLocalRevision(
	callerCancelCtx context.Context,
	sqliteDbHandle *sql.DB,
	syncRootFolder,
	absSourcePath,
	localDeviceID string,
	chunkSliceList []Chunk,
) error {
	// Wait for transient editor locks before reading file stats or writing metadata.
	if waitLockErr := awaitReadableFile(callerCancelCtx, absSourcePath); waitLockErr != nil {
		return waitLockErr
	}

	// Normalize the workspace-relative path as the portable SQLite file ID.
	relPathStr, relCalcErr := filepath.Rel(syncRootFolder, absSourcePath)
	if relCalcErr != nil {
		return relCalcErr
	}
	slashFileID := filepath.ToSlash(relPathStr)

	// Stat the file and compute the combined whole-file SHA-256 digest.
	sourceStatInfo, statCheckErr := os.Stat(absSourcePath)
	if statCheckErr != nil {
		return statCheckErr
	}
	wholeHexDigest, wholeHashErr := digestOrderedChunks(callerCancelCtx, chunkSliceList)
	if wholeHashErr != nil {
		return wholeHashErr
	}

	// Start a cancellable SQLite transaction for atomic metadata updates.
	sqliteTxHandle, txStartErr := sqliteDbHandle.BeginTx(callerCancelCtx, nil)
	if txStartErr != nil {
		return txStartErr
	}
	defer sqliteTxHandle.Rollback()

	// Check whether this file already has an active revision in SQLite.
	var currentVerNum int
	verLookupErr := sqliteTxHandle.QueryRowContext(callerCancelCtx, "SELECT current_version FROM files WHERE id = ?", slashFileID).Scan(&currentVerNum)
	if verLookupErr != nil && verLookupErr != sql.ErrNoRows {
		return verLookupErr
	}
	fileAlreadyTracked := verLookupErr == nil

	if fileAlreadyTracked {
		var activeVerRowID int64
		if rowLookupErr := sqliteTxHandle.QueryRowContext(callerCancelCtx, "SELECT id FROM file_versions WHERE file_id = ? AND version_number = ? ORDER BY id DESC LIMIT 1", slashFileID, currentVerNum).Scan(&activeVerRowID); rowLookupErr != nil {
			return rowLookupErr
		}

		// When chunks match the active revision, refresh content_hash and finish.
		chunkDiffErr := compareRecordedChunks(sqliteTxHandle, activeVerRowID, chunkSliceList)
		if chunkDiffErr == nil {
			if _, hashPatchErr := sqliteTxHandle.ExecContext(callerCancelCtx, "UPDATE file_versions SET content_hash=? WHERE id=?", wholeHexDigest, activeVerRowID); hashPatchErr != nil {
				return hashPatchErr
			}
			return sqliteTxHandle.Commit()
		}
		if !errors.Is(chunkDiffErr, errChunksDiffer) {
			return chunkDiffErr
		}
	}

	// Compute a strictly monotonic next version number above all historical rows.
	var maxStoredVer sql.NullInt64
	if maxScanErr := sqliteTxHandle.QueryRowContext(callerCancelCtx, "SELECT MAX(version_number) FROM file_versions WHERE file_id = ?", slashFileID).Scan(&maxStoredVer); maxScanErr != nil {
		return maxScanErr
	}
	nextVersionNum := currentVerNum + 1
	if maxStoredVer.Valid && int64(nextVersionNum) <= maxStoredVer.Int64 {
		nextVersionNum = int(maxStoredVer.Int64) + 1
	}

	// Upsert the files row with the new version number and byte size.
	if _, upsertFileErr := sqliteTxHandle.ExecContext(callerCancelCtx, `INSERT INTO files (id,path,name,current_version,size,modified_by)
        VALUES (?,?,?,?,?,?) ON CONFLICT(id) DO UPDATE SET
        current_version=excluded.current_version,size=excluded.size,
        modified_by=excluded.modified_by,updated_at=CURRENT_TIMESTAMP`,
		slashFileID, slashFileID, filepath.Base(absSourcePath), nextVersionNum, sourceStatInfo.Size(), localDeviceID); upsertFileErr != nil {
		return upsertFileErr
	}

	// Link the new revision to its predecessor version when one existed.
	var parentVerRef interface{}
	if fileAlreadyTracked {
		parentVerRef = currentVerNum
	}

	verInsertRes, verInsertErr := sqliteTxHandle.ExecContext(callerCancelCtx, "INSERT INTO file_versions (file_id, version_number, based_on_version, device_id, content_hash) VALUES (?,?,?,?,?)",
		slashFileID, nextVersionNum, parentVerRef, localDeviceID, wholeHexDigest)
	if verInsertErr != nil {
		return verInsertErr
	}
	insertedVerID, lastIdErr := verInsertRes.LastInsertId()
	if lastIdErr != nil {
		return lastIdErr
	}

	// Persist every ordered chunk digest under the newly inserted version row.
	for _, blockItem := range chunkSliceList {
		if _, chunkInsErr := sqliteTxHandle.ExecContext(callerCancelCtx, "INSERT INTO chunks (file_version_id, chunk_index, chunk_hash) VALUES (?,?,?)", insertedVerID, blockItem.Index, blockItem.Hash); chunkInsErr != nil {
			return chunkInsErr
		}
	}
	return sqliteTxHandle.Commit()
}
