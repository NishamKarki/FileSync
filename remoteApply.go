// Author: Rabindra Neupane
//
// Receiver-side application, conflict preservation, and metadata commit logic.
//
// Incoming transfers are reconstructed and verified away from Synced Files first.
// Only after integrity checks and conflict detection succeed does FileSync replace
// the active workspace file and commit the corresponding version metadata.
//
// The workflow also keeps rollback copies, suppresses watcher feedback loops,
// preserves unresolved incoming versions, and records successful receipts.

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
//
// Files are streamed through SHA-256 rather than loaded completely into memory,
// allowing the helper to be used for large workspace files, conflict copies,
// archived data, and cached chunks.
func hashStoredFile(path string) (string, error) {
	// Open the exact bytes currently stored on disk.
	handle, err := os.Open(path)
	if err != nil {
		return "", err
	}

	defer handle.Close()

	// Stream the complete file into SHA-256. A read failure prevents a partial
	// digest from being treated as a valid file fingerprint.
	digest := sha256.New()
	if _, err := io.Copy(digest, handle); err != nil {
		return "", err
	}

	// FileSync stores hashes as lowercase hexadecimal strings throughout its
	// metadata and transfer protocols.
	return hex.EncodeToString(digest.Sum(nil)), nil
}

// Rabindra Neupane
// matchesRemoteFile suppresses watcher events triggered by a recently applied remote update
// while allowing subsequent local modifications to proceed normally. Caller holds fileProcessingMutex.
//
// After FileSync installs a remote file, fsnotify will observe that disk change.
// The expected remote digest is remembered temporarily so that exact event can
// be ignored instead of being mistaken for a new local edit and synchronized
// back to the sender.
func (app *App) matchesRemoteFile(path string) bool {
	// Normalize the filesystem path because the suppression map is keyed by
	// cleaned destination paths.
	cleaned := filepath.Clean(path)

	// If FileSync has not recently applied this path, the watcher should treat
	// the event as an ordinary local change.
	expectedDigest, ok := app.remoteFileHashes[cleaned]
	if !ok {
		return false
	}

	// Hash the current disk contents to determine whether the event corresponds
	// to the exact remote version that FileSync installed.
	diskDigest, err := hashStoredFile(cleaned)
	if err != nil {
		// A deleted file can no longer match the remembered remote version, so
		// remove the stale suppression entry.
		if os.IsNotExist(err) {
			delete(app.remoteFileHashes, cleaned)
		}
		return false
	}

	// Matching SHA-256 means this is still the remote-applied content and the
	// watcher event should be suppressed.
	if diskDigest == expectedDigest {
		return true
	}

	// Different bytes mean the user modified the file after the remote update.
	// Clear suppression so the new local edit is processed normally.
	delete(app.remoteFileHashes, cleaned)
	return false
}

// Rabindra Neupane
// Reconstruction: Nisham Karki. Version schema: Santosh Tripathee.
// Remote application and watcher coordination: Rabindra Neupane.
// applyIncomingTransfer reconstructs an incoming file in isolation, checks conflicts,
// and commits both the workspace file and its SQLite metadata atomically.
//
// The incoming file is never assembled directly over the active workspace copy.
// It is reconstructed in temporary storage, verified, checked against the local
// and shared-base hashes, and only then promoted into Synced Files.
//
// A rollback copy protects the previous workspace file in case the filesystem
// replacement succeeds but the SQLite transaction later fails.
func (app *App) applyIncomingTransfer(meta network.FileMetadata, chunkRoot string, stats network.ReceivedTransferStats) error {
	// Serialize remote application with watcher processing, archive operations,
	// manual conflict resolution, and other filesystem changes.
	app.fileProcessingMutex.Lock()
	defer app.fileProcessingMutex.Unlock()

	// Applying a transfer requires both the active workspace and the metadata
	// database because file contents and version state must advance together.
	if app.db == nil || app.syncFolderPath == "" {
		return fmt.Errorf("receiver storage or metadata database is unavailable")
	}

	// Validate the received identity before using any peer-supplied values in
	// filesystem paths or metadata updates.
	cleanRel, err := validateSyncedRelativePath(meta.FileName)
	if err != nil || meta.FileID != cleanRel || meta.FileName != cleanRel || meta.Version < 1 {
		return fmt.Errorf("invalid received file identity or version")
	}

	// Create an isolated reconstruction directory underneath the transfer's
	// chunk staging root. Nothing here is visible in Synced Files yet.
	stagingOut, err := os.MkdirTemp(chunkRoot, "verified-output-")
	if err != nil {
		return err
	}

	// Remove temporary reconstruction and rollback data on normal success or
	// ordinary failure. It is retained only when rollback itself fails and the
	// user may need the recovery files.
	discardStaging := true
	defer func() {
		if discardStaging {
			os.RemoveAll(stagingOut)
		}
	}()

	// Reconstruction: Nisham Karki.
	// Build a minimal isolated App that points reconstruction at the incoming
	// chunk root and temporary output directory rather than live workspace data.
	isolatedApp := &App{chunkStoragePath: chunkRoot, reconstructedFilesPath: stagingOut}

	// reconstructStoredFile checks ordered chunks, expected count, final size,
	// and whole-file SHA-256 before the staged file can be considered valid.
	if err := isolatedApp.reconstructStoredFile(meta.FileName, &meta); err != nil {
		return err
	}

	// Resolve the verified staged file and its eventual Synced Files destination.
	stagedFile := filepath.Join(stagingOut, filepath.FromSlash(meta.FileName))
	targetFile := filepath.Join(app.syncFolderPath, filepath.FromSlash(meta.FileName))

	// Recreate nested workspace directories if this is a new remote path.
	if err := os.MkdirAll(filepath.Dir(targetFile), 0755); err != nil {
		return err
	}

	// Conflict decision: Santosh Tripathee.
	// Time the three-way comparison separately for performance evaluation.
	stopTimer := app.startConflictCheckTimer(meta.FileName, meta.FileSize)

	// Hash the current workspace file. A missing file produces an empty digest
	// through HashFileOnDisk and represents a new remote file.
	priorDigest, err := HashFileOnDisk(targetFile)
	if err != nil {
		return err
	}

	existed := priorDigest != ""

	// Compare the shared base, current local digest, and verified incoming digest
	// to determine whether the remote version can be applied automatically.
	decision := DetectConflict(meta.BaseHash, priorDigest, meta.FileHash)
	stopTimer(decision)

	switch decision {
	// The local file changed while the peer still represents the shared base.
	// Preserve the local workspace copy and tell the sender no replacement occurred.
	case KeepLocal:
		return &network.KeepLocalError{}

	// Both sides diverged or no safe shared history exists. Preserve the incoming
	// version separately and leave the active local file untouched.
	case Conflict:
		// Author: Santosh Tripathee
		preserveErr := app.preserveIncomingConflict(meta, stagedFile)

		// Persist the conflict only when preserveIncomingConflict produced the
		// expected SyncConflictError carrying the saved-copy path.
		app.recordDetectedConflict(meta, priorDigest, preserveErr)
		return preserveErr

	// InSync requires no conflict handling, while AcceptRemote means the incoming
	// file is safe to install over an unchanged local base.
	case InSync, AcceptRemote:

	default:
		return fmt.Errorf("unknown conflict decision")
	}

	// Create rollback storage inside stagingOut before touching the live file.
	rollbackDir, err := os.MkdirTemp(stagingOut, "backup-")
	if err != nil {
		return err
	}

	rollbackFile := filepath.Join(rollbackDir, "previous-file")

	// When a target already exists, preserve its exact current bytes so they can
	// be restored if the later SQLite commit fails.
	if existed {
		if err := copyRemoteBackup(targetFile, rollbackFile); err != nil {
			return err
		}
	}

	// Begin the metadata transaction before replacing the file. The transaction
	// is committed only after the new version record has been prepared and the
	// destination is successfully replaced.
	tx, err := app.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	// Record the incoming revision using the receiver's local version sequence.
	// This may reuse the current version when its chunk hashes are already identical.
	if err := app.recordReceivedVersion(tx, meta); err != nil {
		return err
	}

	// Re-hash the destination immediately before replacement.
	// This closes the race between initial conflict detection and final apply:
	// if another local operation changed the file, the incoming transfer is aborted.
	recheckDigest, recheckErr := hashStoredFile(targetFile)
	if (existed && (recheckErr != nil || recheckDigest != priorDigest)) || (!existed && !os.IsNotExist(recheckErr)) {
		return fmt.Errorf("destination changed during transfer; retry after local processing")
	}

	// Atomically promote the fully reconstructed and verified staging file into
	// Synced Files only after conflict and race checks have passed.
	if err := replaceVerifiedFile(stagedFile, targetFile); err != nil {
		return err
	}

	// Commit metadata after the disk replacement. If SQLite commit fails, restore
	// the previous workspace state so file contents and metadata do not diverge.
	if commitErr := tx.Commit(); commitErr != nil {
		var restoreErr error

		if existed {
			// Restore the saved previous file when this transfer replaced one.
			restoreErr = replaceVerifiedFile(rollbackFile, targetFile)
		} else {
			// A newly created remote file has no previous copy, so rollback removes it.
			restoreErr = os.Remove(targetFile)
		}

		// If both metadata commit and file rollback fail, retain staging data for
		// manual recovery rather than deleting potentially useful copies.
		if restoreErr != nil {
			discardStaging = false
			return fmt.Errorf("metadata commit failed: %v; file rollback failed: %v; recovery files retained at %s", commitErr, restoreErr, stagingOut)
		}

		// Restoring an existing file also restores watcher suppression state for
		// the digest that is now back on disk.
		if existed {
			app.rememberRemoteHash(targetFile, priorDigest)
		}

		return fmt.Errorf("received metadata commit failed: %w", commitErr)
	}

	// Remember the accepted remote digest so the fsnotify event caused by this
	// replacement does not immediately trigger a reverse synchronization.
	app.rememberRemoteHash(targetFile, meta.FileHash)

	// The accepted chunks are now available on this device, so refresh the
	// coordinator's distributed chunk-location inventory asynchronously.
	app.scheduleLocalChunkInventoryReport()

	// Record only verified files that were saved to the workspace.
	app.logReceiveMetrics(meta, stats)

	// Use the same receipt in System Logs and Activity History.
	// Incremental transfers report actual received chunks, while whole-file mode
	// reports payload bytes and the number of local chunks verified afterward.
	totalChunks := len(meta.ChunkHashes)
	message := fmt.Sprintf("%s: Received %d of %d chunks (%d bytes). File verified.", meta.FileName, stats.ChunksReceived, totalChunks, stats.BytesReceived)
	if stats.WholeFile {
		message = fmt.Sprintf("%s: Received whole file (%d bytes). Verified %d local chunks.", meta.FileName, stats.BytesReceived, totalChunks)
	}

	// Persist the receive result and notify the desktop UI only after the file
	// and metadata have both committed successfully.
	app.emitSystemLog("info", "Receive", message)
	if app.ctx != nil && app.ctx.Value("events") != nil {
		runtime.EventsEmit(app.ctx, "file-received", message)
	}

	fmt.Println(message)
	return nil
}

// rememberRemoteHash records the exact SHA-256 that FileSync just installed at a workspace path.
//
// The watcher uses this one-shot content identity to distinguish a remote apply
// from a genuine local modification.
func (app *App) rememberRemoteHash(targetPath, digest string) {
	// Lazily create the suppression map when the first remote update is applied.
	if app.remoteFileHashes == nil {
		app.remoteFileHashes = make(map[string]string)
	}

	// Store using a normalized filesystem path so later fsnotify events match
	// the same key even if path formatting differs.
	app.remoteFileHashes[filepath.Clean(targetPath)] = digest
}

// Rabindra Neupane
// copyRemoteBackup writes a new file exclusively at destination without clobbering existing files.
//
// O_EXCL is important for conflict and rollback copies because an existing file
// must never be silently replaced by another backup.
func copyRemoteBackup(srcPath, dstPath string) error {
	// Open the verified source for streaming.
	src, err := os.Open(srcPath)
	if err != nil {
		return err
	}
	defer src.Close()

	// Create a brand-new destination. O_EXCL guarantees that an already-existing
	// backup or conflict copy remains untouched.
	dst, err := os.OpenFile(dstPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}

	// Stream the complete source into the backup and then close the destination.
	_, copyErr := io.Copy(dst, src)
	closeErr := dst.Close()

	// Remove partial output when copying fails so callers never treat it as a
	// complete preserved version.
	if copyErr != nil {
		os.Remove(dstPath)
		return copyErr
	}

	// A close failure may indicate buffered filesystem data was not finalized,
	// so remove the destination in that case as well.
	if closeErr != nil {
		os.Remove(dstPath)
	}

	return closeErr
}

// Rabindra Neupane
// Version schema: Santosh Tripathee. Receiver mapping: Rabindra Neupane.
// recordReceivedVersion logs an accepted remote revision using the receiver's local version sequence.
//
// Remote version numbers are not copied directly into the receiver database.
// FileSync preserves its own monotonically increasing local version history while
// storing the incoming content hash, chunk hashes, sender ID, and synchronization base.
func (app *App) recordReceivedVersion(tx *sql.Tx, meta network.FileMetadata) error {
	// Check whether this file already has an active local version.
	var activeVer int
	verErr := tx.QueryRow("SELECT current_version FROM files WHERE id = ?", meta.FileID).Scan(&activeVer)
	if verErr != nil && verErr != sql.ErrNoRows {
		return verErr
	}

	exists := verErr == nil

	if exists {
		// Load the row ID corresponding to the currently active local version so
		// its recorded chunk hashes can be compared with the incoming revision.
		var verRowID int64
		if err := tx.QueryRow("SELECT id FROM file_versions WHERE file_id = ? AND version_number = ? ORDER BY id DESC LIMIT 1", meta.FileID, activeVer).Scan(&verRowID); err != nil {
			return err
		}

		// Convert incoming chunk hashes into the same ordered Chunk representation
		// used by the local version-comparison helper.
		incoming := make([]Chunk, len(meta.ChunkHashes))
		for idx, h := range meta.ChunkHashes {
			incoming[idx] = Chunk{Index: idx, Hash: h}
		}

		// If the current version already has exactly the same ordered chunk hashes,
		// no new logical version is needed. Refresh its complete-file hash and
		// synchronization metadata instead.
		cmpErr := compareRecordedChunks(tx, verRowID, incoming)
		if cmpErr == nil {
			if _, err := tx.Exec("UPDATE file_versions SET content_hash=? WHERE id=?", meta.FileHash, verRowID); err != nil {
				return err
			}

			// Advance the last shared hash and remember which peer supplied the
			// accepted data and which chunk size was used.
			_, err := tx.Exec("UPDATE files SET size=?, last_synced_hash=?, modified_by=?, last_sync_chunk_size=? WHERE id=?", meta.FileSize, meta.FileHash, meta.DeviceID, meta.ChunkSize, meta.FileID)
			return err
		}

		// Only the expected "chunks differ" condition should create a new version.
		// Database or scan failures must be surfaced directly.
		if !errors.Is(cmpErr, errVersionChunksDiffer) {
			return cmpErr
		}
	}

	// Find the largest version number ever recorded for this file so a new
	// revision never reuses an older historical number.
	var maxVer sql.NullInt64
	if err := tx.QueryRow("SELECT MAX(version_number) FROM file_versions WHERE file_id = ?", meta.FileID).Scan(&maxVer); err != nil {
		return err
	}

	// Normally advance from the current version, but also protect against history
	// containing a larger version number than current_version.
	nextVer := activeVer + 1
	if maxVer.Valid && int64(nextVer) <= maxVer.Int64 {
		nextVer = int(maxVer.Int64) + 1
	}

	// Insert a new files row or update the existing one so it points to the newly
	// accepted local version and shared SHA-256 state.
	if _, err := tx.Exec(`INSERT INTO files (id, path, name, current_version, size, modified_by, last_synced_hash, last_sync_chunk_size)
        VALUES (?, ?, ?, ?, ?, ?, ?, ?)
        ON CONFLICT(id) DO UPDATE SET current_version=excluded.current_version,
        size=excluded.size, modified_by=excluded.modified_by, last_synced_hash=excluded.last_synced_hash, last_sync_chunk_size=excluded.last_sync_chunk_size, updated_at=CURRENT_TIMESTAMP`,
		meta.FileID, meta.FileID, meta.FileName, nextVer, meta.FileSize, meta.DeviceID, meta.FileHash, meta.ChunkSize); err != nil {
		return err
	}

	// Existing files record which local version the new remote revision was based
	// on. New files have no previous local version and therefore store NULL.
	var basedOn interface{}
	if exists {
		basedOn = activeVer
	}

	// Create the new version-history row with its whole-file SHA-256 digest.
	res, err := tx.Exec("INSERT INTO file_versions (file_id, version_number, based_on_version, device_id, content_hash) VALUES (?, ?, ?, ?, ?)",
		meta.FileID, nextVer, basedOn, meta.DeviceID, meta.FileHash)
	if err != nil {
		return err
	}

	// Capture the generated version row ID so every incoming chunk hash can be
	// associated with this exact revision.
	verID, err := res.LastInsertId()
	if err != nil {
		return err
	}

	// Persist the complete ordered chunk-hash list used later for comparison,
	// reconstruction verification, and repair.
	for idx, h := range meta.ChunkHashes {
		if _, err := tx.Exec("INSERT INTO chunks (file_version_id, chunk_index, chunk_hash) VALUES (?, ?, ?)", verID, idx, h); err != nil {
			return err
		}
	}

	return nil
}

// Rabindra Neupane
// preserveIncomingConflict stores the incoming file inside Synced Files Conflict without altering local state.
//
// The incoming file has already passed transfer and reconstruction verification.
// This helper preserves that verified version under a content-addressed conflict
// name while leaving the active Synced Files copy untouched.
func (app *App) preserveIncomingConflict(meta network.FileMetadata, stagedFile string) error {
	// Create the dedicated conflict directory beside Synced Files when needed.
	conflictRoot := filepath.Join(filepath.Dir(app.syncFolderPath), "Synced Files Conflict")
	if err := os.MkdirAll(conflictRoot, 0755); err != nil {
		return err
	}

	// Include the complete incoming SHA-256 in the filename so repeated detection
	// of the same remote version maps to the same preserved copy.
	ext := filepath.Ext(meta.FileName)
	copyName := strings.TrimSuffix(meta.FileName, ext) + ".conflict-" + meta.FileHash + ext
	copyDest := filepath.Join(conflictRoot, filepath.FromSlash(copyName))

	// Recreate nested directories when the conflicted file lives in a workspace subfolder.
	if err := os.MkdirAll(filepath.Dir(copyDest), 0755); err != nil {
		return err
	}

	// If the conflict copy already exists, verify that it really contains the
	// same incoming version instead of overwriting it blindly.
	existingDigest, err := hashStoredFile(copyDest)
	switch {
	case err == nil:
		if existingDigest != meta.FileHash {
			return fmt.Errorf("existing conflict copy differs; preserve it before retrying")
		}

	// No previous copy exists, so create one exclusively from the verified staged file.
	case os.IsNotExist(err):
		if copyErr := copyRemoteBackup(stagedFile, copyDest); copyErr != nil {
			return fmt.Errorf("preserve incoming conflict: %w", copyErr)
		}

	// Surface other filesystem failures such as permission or I/O errors.
	default:
		return err
	}

	// Return the workspace-relative conflict path through SyncConflictError so
	// the caller can persist it in SQLite and expose it to the conflict UI.
	relCopy := filepath.Join("Synced Files Conflict", copyName)
	fmt.Printf("Synchronization conflict for %q: kept current file; incoming copy saved at %q\n", meta.FileName, relCopy)
	return &network.SyncConflictError{ConflictFile: relCopy}
}

// Rabindra Neupane
// errVersionChunksDiffer signals a mismatch between stored DB chunk hashes and current chunks.
//
// A sentinel error lets recordReceivedVersion distinguish an expected content
// difference from an actual SQLite or query failure.
var errVersionChunksDiffer = errors.New("version chunk contents differ")

// Rabindra Neupane
// compareRecordedChunks checks ordered DB chunk hashes for a version against the supplied chunk slice.
//
// Exact equality requires the same chunk count, contiguous indexes, and matching
// SHA-256 digest at every position.
func compareRecordedChunks(tx *sql.Tx, versionID int64, chunks []Chunk) error {
	// Read chunk identities in numeric order so the database sequence can be
	// compared position-by-position with the supplied incoming slice.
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

		// A missing supplied chunk, non-contiguous database index, or different
		// SHA-256 means the two revisions are not content-identical.
		if pos >= len(chunks) || idx != pos || digest != chunks[pos].Hash {
			return fmt.Errorf("%w: chunk hashes differ", errVersionChunksDiffer)
		}

		pos++
	}

	// Report database iteration failures separately from normal hash mismatch.
	if err := rows.Err(); err != nil {
		return err
	}

	// Even if every database row matched, an extra incoming chunk still means
	// the revisions contain different content.
	if pos != len(chunks) {
		return fmt.Errorf("%w: chunk counts differ", errVersionChunksDiffer)
	}

	return nil
}
