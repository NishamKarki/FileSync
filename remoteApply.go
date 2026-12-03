// Author: Rabindra Neupane
package main

import (
	"FileSyncWails/network"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/wailsapp/wails/v2/pkg/runtime"
)

// Rabindra Neupane
// hashStoredFile computes the lowercase hex SHA-256 digest of a file on disk.
func hashStoredFile(path string) (string, error) {
	handle, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer handle.Close()

	digest := sha256.New()
	if _, err := io.Copy(digest, handle); err != nil {
		return "", err
	}
	return hex.EncodeToString(digest.Sum(nil)), nil
}

// Rabindra Neupane
// matchesRemoteFile suppresses watcher events triggered by a recently applied remote update
// while allowing subsequent local modifications to proceed normally. Caller holds fileProcessingMutex.
func (app *App) matchesRemoteFile(path string) bool {
	cleaned := filepath.Clean(path)
	expectedDigest, ok := app.remoteFileHashes[cleaned]
	if !ok {
		return false
	}

	diskDigest, err := hashStoredFile(cleaned)
	if err != nil {
		if os.IsNotExist(err) {
			delete(app.remoteFileHashes, cleaned)
		}
		return false
	}
	if diskDigest == expectedDigest {
		return true
	}

	delete(app.remoteFileHashes, cleaned)
	return false
}

// Rabindra Neupane
// Reconstruction: Nisham Karki. Version schema: Santosh Tripathee.
// Remote application and watcher coordination: Rabindra Neupane.
// applyIncomingTransfer reconstructs an incoming file in isolation, checks conflicts,
// and commits both the workspace file and its SQLite metadata atomically.
func (app *App) applyIncomingTransfer(meta network.FileMetadata, chunkRoot string, stats network.ReceivedTransferStats) error {
	app.fileProcessingMutex.Lock()
	defer app.fileProcessingMutex.Unlock()

	if app.db == nil || app.syncFolderPath == "" {
		return fmt.Errorf("receiver storage or metadata database is unavailable")
	}
	cleanRel, err := validateSyncedRelativePath(meta.FileName)
	if err != nil || meta.FileID != cleanRel || meta.FileName != cleanRel || meta.Version < 1 {
		return fmt.Errorf("invalid received file identity or version")
	}

	stagingOut, err := os.MkdirTemp(chunkRoot, "verified-output-")
	if err != nil {
		return err
	}
	discardStaging := true
	defer func() {
		if discardStaging {
			os.RemoveAll(stagingOut)
		}
	}()

	isolatedApp := &App{chunkStoragePath: chunkRoot, reconstructedFilesPath: stagingOut}
	if err := isolatedApp.reconstructStoredFile(meta.FileName, &meta); err != nil {
		return err
	}

	stagedFile := filepath.Join(stagingOut, filepath.FromSlash(meta.FileName))
	targetFile := filepath.Join(app.syncFolderPath, filepath.FromSlash(meta.FileName))
	if err := os.MkdirAll(filepath.Dir(targetFile), 0755); err != nil {
		return err
	}

	// Conflict decision: Santosh Tripathee.
	stopTimer := app.startConflictCheckTimer(meta.FileName, meta.FileSize)
	priorDigest, err := HashFileOnDisk(targetFile)
	if err != nil {
		return err
	}
	existed := priorDigest != ""
	decision := DetectConflict(meta.BaseHash, priorDigest, meta.FileHash)
	stopTimer(decision)

	switch decision {
	case KeepLocal:
		return &network.KeepLocalError{}
	case Conflict:
		// Author: Santosh Tripathee
		preserveErr := app.preserveIncomingConflict(meta, stagedFile)
		app.recordDetectedConflict(meta, priorDigest, preserveErr)
		return preserveErr
	case InSync, AcceptRemote:
	default:
		return fmt.Errorf("unknown conflict decision")
	}

	rollbackDir, err := os.MkdirTemp(stagingOut, "backup-")
	if err != nil {
		return err
	}
	rollbackFile := filepath.Join(rollbackDir, "previous-file")
	if existed {
		if err := copyRemoteBackup(targetFile, rollbackFile); err != nil {
			return err
		}
	}

	tx, err := app.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	if err := app.recordReceivedVersion(tx, meta); err != nil {
		return err
	}

	recheckDigest, recheckErr := hashStoredFile(targetFile)
	if (existed && (recheckErr != nil || recheckDigest != priorDigest)) || (!existed && !os.IsNotExist(recheckErr)) {
		return fmt.Errorf("destination changed during transfer; retry after local processing")
	}

	if err := replaceVerifiedFile(stagedFile, targetFile); err != nil {
		return err
	}

	if commitErr := tx.Commit(); commitErr != nil {
		var restoreErr error
		if existed {
			restoreErr = replaceVerifiedFile(rollbackFile, targetFile)
		} else {
			restoreErr = os.Remove(targetFile)
		}
		if restoreErr != nil {
			discardStaging = false
			return fmt.Errorf("metadata commit failed: %v; file rollback failed: %v; recovery files retained at %s", commitErr, restoreErr, stagingOut)
		}
		if existed {
			app.rememberRemoteHash(targetFile, priorDigest)
		}
		return fmt.Errorf("received metadata commit failed: %w", commitErr)
	}

	app.rememberRemoteHash(targetFile, meta.FileHash)
	app.scheduleLocalChunkInventoryReport()

	// Record only verified files that were saved to the workspace.
	app.logReceiveMetrics(meta, stats)
	// Use the same receipt in System Logs and Activity History.
	totalChunks := len(meta.ChunkHashes)
	message := fmt.Sprintf("%s: Received %d of %d chunks (%d bytes). File verified.", meta.FileName, stats.ChunksReceived, totalChunks, stats.BytesReceived)
	if stats.WholeFile {
		message = fmt.Sprintf("%s: Received whole file (%d bytes). Verified %d local chunks.", meta.FileName, stats.BytesReceived, totalChunks)
	}
	app.emitSystemLog("info", "Receive", message)
	if app.ctx != nil && app.ctx.Value("events") != nil {
		runtime.EventsEmit(app.ctx, "file-received", message)
	}
	fmt.Println(message)
	return nil
}

func (app *App) rememberRemoteHash(targetPath, digest string) {
	if app.remoteFileHashes == nil {
		app.remoteFileHashes = make(map[string]string)
	}
	app.remoteFileHashes[filepath.Clean(targetPath)] = digest
}

// Rabindra Neupane
// copyRemoteBackup writes a new file exclusively at destination without clobbering existing files.
func copyRemoteBackup(srcPath, dstPath string) error {
	src, err := os.Open(srcPath)
	if err != nil {
		return err
	}
	defer src.Close()

	dst, err := os.OpenFile(dstPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	_, copyErr := io.Copy(dst, src)
	closeErr := dst.Close()
	if copyErr != nil {
		os.Remove(dstPath)
		return copyErr
	}
	if closeErr != nil {
		os.Remove(dstPath)
	}
	return closeErr
}

// Rabindra Neupane
// Version schema: Santosh Tripathee. Receiver mapping: Rabindra Neupane.
// recordReceivedVersion logs an accepted remote revision using the receiver's local version sequence.
func (app *App) recordReceivedVersion(tx *sql.Tx, meta network.FileMetadata) error {
	var activeVer int
	verErr := tx.QueryRow("SELECT current_version FROM files WHERE id = ?", meta.FileID).Scan(&activeVer)
	if verErr != nil && verErr != sql.ErrNoRows {
		return verErr
	}
	exists := verErr == nil
	if exists {
		var verRowID int64
		if err := tx.QueryRow("SELECT id FROM file_versions WHERE file_id = ? AND version_number = ? ORDER BY id DESC LIMIT 1", meta.FileID, activeVer).Scan(&verRowID); err != nil {
			return err
		}
		incoming := make([]Chunk, len(meta.ChunkHashes))
		for idx, h := range meta.ChunkHashes {
			incoming[idx] = Chunk{Index: idx, Hash: h}
		}
		cmpErr := compareRecordedChunks(tx, verRowID, incoming)
		if cmpErr == nil {
			if _, err := tx.Exec("UPDATE file_versions SET content_hash=? WHERE id=?", meta.FileHash, verRowID); err != nil {
				return err
			}
			_, err := tx.Exec("UPDATE files SET size=?, last_synced_hash=?, modified_by=?, last_sync_chunk_size=? WHERE id=?", meta.FileSize, meta.FileHash, meta.DeviceID, meta.ChunkSize, meta.FileID)
			return err
		}
		if !errors.Is(cmpErr, errVersionChunksDiffer) {
			return cmpErr
		}
	}

	var maxVer sql.NullInt64
	if err := tx.QueryRow("SELECT MAX(version_number) FROM file_versions WHERE file_id = ?", meta.FileID).Scan(&maxVer); err != nil {
		return err
	}
	nextVer := activeVer + 1
	if maxVer.Valid && int64(nextVer) <= maxVer.Int64 {
		nextVer = int(maxVer.Int64) + 1
	}

	if _, err := tx.Exec(`INSERT INTO files (id, path, name, current_version, size, modified_by, last_synced_hash, last_sync_chunk_size)
        VALUES (?, ?, ?, ?, ?, ?, ?, ?)
        ON CONFLICT(id) DO UPDATE SET current_version=excluded.current_version,
        size=excluded.size, modified_by=excluded.modified_by, last_synced_hash=excluded.last_synced_hash, last_sync_chunk_size=excluded.last_sync_chunk_size, updated_at=CURRENT_TIMESTAMP`,
		meta.FileID, meta.FileID, meta.FileName, nextVer, meta.FileSize, meta.DeviceID, meta.FileHash, meta.ChunkSize); err != nil {
		return err
	}

	var basedOn interface{}
	if exists {
		basedOn = activeVer
	}
	res, err := tx.Exec("INSERT INTO file_versions (file_id, version_number, based_on_version, device_id, content_hash) VALUES (?, ?, ?, ?, ?)",
		meta.FileID, nextVer, basedOn, meta.DeviceID, meta.FileHash)
	if err != nil {
		return err
	}
	verID, err := res.LastInsertId()
	if err != nil {
		return err
	}
	for idx, h := range meta.ChunkHashes {
		if _, err := tx.Exec("INSERT INTO chunks (file_version_id, chunk_index, chunk_hash) VALUES (?, ?, ?)", verID, idx, h); err != nil {
			return err
		}
	}
	return nil
}

// Rabindra Neupane
// preserveIncomingConflict stores the incoming file inside Synced Files Conflict without altering local state.
func (app *App) preserveIncomingConflict(meta network.FileMetadata, stagedFile string) error {
	conflictRoot := filepath.Join(filepath.Dir(app.syncFolderPath), "Synced Files Conflict")
	if err := os.MkdirAll(conflictRoot, 0755); err != nil {
		return err
	}

	ext := filepath.Ext(meta.FileName)
	copyName := strings.TrimSuffix(meta.FileName, ext) + ".conflict-" + meta.FileHash + ext
	copyDest := filepath.Join(conflictRoot, filepath.FromSlash(copyName))
	if err := os.MkdirAll(filepath.Dir(copyDest), 0755); err != nil {
		return err
	}

	existingDigest, err := hashStoredFile(copyDest)
	switch {
	case err == nil:
		if existingDigest != meta.FileHash {
			return fmt.Errorf("existing conflict copy differs; preserve it before retrying")
		}
	case os.IsNotExist(err):
		if copyErr := copyRemoteBackup(stagedFile, copyDest); copyErr != nil {
			return fmt.Errorf("preserve incoming conflict: %w", copyErr)
		}
	default:
		return err
	}

	relCopy := filepath.Join("Synced Files Conflict", copyName)
	fmt.Printf("Synchronization conflict for %q: kept current file; incoming copy saved at %q\n", meta.FileName, relCopy)
	return &network.SyncConflictError{ConflictFile: relCopy}
}

// Rabindra Neupane
// errVersionChunksDiffer signals a mismatch between stored DB chunk hashes and current chunks.
var errVersionChunksDiffer = errors.New("version chunk contents differ")

// Rabindra Neupane
// compareRecordedChunks checks ordered DB chunk hashes for a version against the supplied chunk slice.
func compareRecordedChunks(tx *sql.Tx, versionID int64, chunks []Chunk) error {
	rows, err := tx.Query("SELECT chunk_index, chunk_hash FROM chunks WHERE file_version_id = ? ORDER BY chunk_index", versionID)
	if err != nil {
		return err
	}
	defer rows.Close()

	pos := 0
	for rows.Next() {
		var idx int
		var digest string
		if scanErr := rows.Scan(&idx, &digest); scanErr != nil {
			return scanErr
		}
		if pos >= len(chunks) || idx != pos || digest != chunks[pos].Hash {
			return fmt.Errorf("%w: chunk hashes differ", errVersionChunksDiffer)
		}
		pos++
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if pos != len(chunks) {
		return fmt.Errorf("%w: chunk counts differ", errVersionChunksDiffer)
	}
	return nil
}
