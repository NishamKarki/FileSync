// Author: Rabindra Neupane

// Incoming revisions are reconstructed and checked before installation in Synced Files.
// The receiver compares the shared base and preserves divergent copies before choosing an outcome.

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
func hashStoredFile(candidateFilePath string) (string, error) {
	// Open the exact bytes currently stored on disk.
	openedFileStream, operationOpenError := os.Open(candidateFilePath)
	if operationOpenError != nil {
		return "", operationOpenError
	}

	defer openedFileStream.Close()

	// Stream the complete file into SHA-256. A read failure prevents a partial
	// digest from being treated as a valid file fingerprint.
	computedFileDigest := sha256.New()
	if _, streamCopyError := io.Copy(computedFileDigest, openedFileStream); streamCopyError != nil {
		return "", streamCopyError
	}

	// FileSync stores hashes as lowercase hexadecimal strings throughout its
	// metadata and transfer protocols.
	return hex.EncodeToString(computedFileDigest.Sum(nil)), nil
}

// Rabindra Neupane
// matchesRemoteFile suppresses watcher events triggered by a recently applied remote update
// while allowing subsequent local modifications to proceed normally. Caller holds fileProcessingMutex.
//
// After FileSync installs a remote file, fsnotify will observe that disk change.
// The expected remote digest is remembered temporarily so that exact event can
// be ignored instead of being mistaken for a new local edit and synchronized
// back to the sender.
func (fileSyncApplication *App) matchesRemoteFile(candidateFilePath string) bool {
	// Normalize the filesystem path because the suppression map is keyed by
	// cleaned destination paths.
	remoteFileCleaned := filepath.Clean(candidateFilePath)

	// If FileSync has not recently applied this path, the watcher should treat
	// the event as an ordinary local change.
	activeExpectedDigest, hasMatchingValue := fileSyncApplication.remoteFileHashes[remoteFileCleaned]
	if !hasMatchingValue {
		return false
	}

	// Hash the current disk contents to determine whether the event corresponds
	// to the exact remote version that FileSync installed.
	activeDiskDigest, hashStoredError := hashStoredFile(remoteFileCleaned)
	if hashStoredError != nil {
		// A deleted file can no longer match the remembered remote version, so
		// remove the stale suppression entry.
		if os.IsNotExist(hashStoredError) {
			delete(fileSyncApplication.remoteFileHashes, remoteFileCleaned)
		}
		return false
	}

	// Matching SHA-256 means this is still the remote-applied content and the
	// watcher event should be suppressed.
	if activeDiskDigest == activeExpectedDigest {
		return true
	}

	// Different bytes mean the user modified the file after the remote update.
	// Clear suppression so the new local edit is processed normally.
	delete(fileSyncApplication.remoteFileHashes, remoteFileCleaned)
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
func (fileSyncApplication *App) applyIncomingTransfer(incomingTransferMeta network.FileMetadata, activeChunkRoot string, incomingTransferStats network.ReceivedTransferStats) error {
	// Serialize remote application with watcher processing, archive operations,
	// manual conflict resolution, and other filesystem changes.
	fileSyncApplication.fileProcessingMutex.Lock()
	defer fileSyncApplication.fileProcessingMutex.Unlock()

	// Applying a transfer requires both the active workspace and the metadata
	// database because file contents and version state must advance together.
	if fileSyncApplication.localMetadataDatabase == nil || fileSyncApplication.syncFolderPath == "" {
		return fmt.Errorf("receiver storage or metadata database is unavailable")
	}

	// Validate the received identity before using any peer-supplied values in
	// filesystem paths or metadata updates.
	activeCleanRel, validateWorkspaceError := validateWorkspacePath(incomingTransferMeta.FileName)
	if validateWorkspaceError != nil || incomingTransferMeta.FileID != activeCleanRel || incomingTransferMeta.FileName != activeCleanRel || incomingTransferMeta.Version < 1 {
		return fmt.Errorf("invalid received file identity or version")
	}

	// Create an isolated reconstruction directory underneath the transfer's
	// chunk staging root. Nothing here is visible in Synced Files yet.
	activeStagingOut, validateWorkspaceError := os.MkdirTemp(activeChunkRoot, "verified-output-")
	if validateWorkspaceError != nil {
		return validateWorkspaceError
	}

	// Remove temporary reconstruction and rollback data on normal success or
	// ordinary failure. It is retained only when rollback itself fails and the
	// user may need the recovery files.
	activeDiscardStaging := true
	defer func() {
		if activeDiscardStaging {
			os.RemoveAll(activeStagingOut)
		}
	}()

	// Reconstruction: Nisham Karki.
	// Build a minimal isolated App that points reconstruction at the incoming
	// chunk root and temporary output directory rather than live workspace data.
	activeIsolatedApp := &App{chunkStoragePath: activeChunkRoot, rebuiltOutputPath: activeStagingOut}

	// reconstructStoredFile checks ordered chunks, expected count, final size,
	// and whole-file SHA-256 before the staged file can be considered valid.
	if reconstructStoredError := activeIsolatedApp.reconstructStoredFile(incomingTransferMeta.FileName, &incomingTransferMeta); reconstructStoredError != nil {
		return reconstructStoredError
	}

	// Resolve the verified staged file and its eventual Synced Files destination.
	activeStagedFile := filepath.Join(activeStagingOut, filepath.FromSlash(incomingTransferMeta.FileName))
	activeTargetFile := filepath.Join(fileSyncApplication.syncFolderPath, filepath.FromSlash(incomingTransferMeta.FileName))

	// Recreate nested workspace directories if this is a new remote path.
	if mkdirAllError := os.MkdirAll(filepath.Dir(activeTargetFile), 0755); mkdirAllError != nil {
		return mkdirAllError
	}

	// Conflict decision: Santosh Tripathee.
	// Time the three-way comparison separately for performance evaluation.
	activeStopTimer := fileSyncApplication.beginConflictTiming(incomingTransferMeta.FileName, incomingTransferMeta.FileSize)

	// Hash the current workspace file. A missing file produces an empty digest
	// through HashFileOnDisk and represents a new remote file.
	activePriorDigest, validateWorkspaceError := HashFileOnDisk(activeTargetFile)
	if validateWorkspaceError != nil {
		return validateWorkspaceError
	}

	incomingTransferExisted := activePriorDigest != ""

	// Compare the shared base, current local digest, and verified incoming digest
	// to determine whether the remote version can be applied automatically.
	detectConflictDecision := DetectConflict(incomingTransferMeta.BaseHash, activePriorDigest, incomingTransferMeta.FileHash)
	activeStopTimer(detectConflictDecision)

	switch detectConflictDecision {
	// The local file changed while the peer still represents the shared base.
	// Preserve the local workspace copy and tell the sender no replacement occurred.
	case KeepLocal:
		return &network.KeepLocalError{}

	// Both sides diverged or no safe shared history exists. Preserve the incoming
	// version separately and leave the active local file untouched.
	case Conflict:
		// Author: Santosh Tripathee
		preserveIncomingError := fileSyncApplication.preserveIncomingConflict(incomingTransferMeta, activeStagedFile)

		// Persist the conflict only when preserveIncomingConflict produced the
		// expected SyncConflictError carrying the saved-copy path.
		fileSyncApplication.recordDetectedConflict(incomingTransferMeta, activePriorDigest, preserveIncomingError)
		return preserveIncomingError

	// InSync requires no conflict handling, while AcceptRemote means the incoming
	// file is safe to install over an unchanged local base.
	case InSync, AcceptRemote:

	default:
		return fmt.Errorf("unknown conflict decision")
	}

	// Create rollback storage inside activeStagingOut before touching the live file.
	activeRollbackDir, validateWorkspaceError := os.MkdirTemp(activeStagingOut, "backup-")
	if validateWorkspaceError != nil {
		return validateWorkspaceError
	}

	activeRollbackFile := filepath.Join(activeRollbackDir, "previous-file")

	// When a target already exists, preserve its exact current bytes so they can
	// be restored if the later SQLite commit fails.
	if incomingTransferExisted {
		if copyRemoteError := copyRemoteBackup(activeTargetFile, activeRollbackFile); copyRemoteError != nil {
			return copyRemoteError
		}
	}

	// Begin the metadata transaction before replacing the file. The transaction
	// is committed only after the new version record has been prepared and the
	// destination is successfully replaced.
	activeDatabaseTransaction, validateWorkspaceError := fileSyncApplication.localMetadataDatabase.Begin()
	if validateWorkspaceError != nil {
		return validateWorkspaceError
	}
	defer activeDatabaseTransaction.Rollback()

	// Record the incoming revision using the receiver's local version sequence.
	// This may reuse the current version when its chunk hashes are already identical.
	if recordReceivedError := fileSyncApplication.recordReceivedVersion(activeDatabaseTransaction, incomingTransferMeta); recordReceivedError != nil {
		return recordReceivedError
	}

	// Re-hash the destination immediately before replacement.
	// This closes the race between initial conflict detection and final apply:
	// if another local operation changed the file, the incoming transfer is aborted.
	activeRecheckDigest, hashStoredError := hashStoredFile(activeTargetFile)
	if (incomingTransferExisted && (hashStoredError != nil || activeRecheckDigest != activePriorDigest)) || (!incomingTransferExisted && !os.IsNotExist(hashStoredError)) {
		return fmt.Errorf("destination changed during transfer; retry after local processing")
	}

	// Atomically promote the fully reconstructed and verified staging file into
	// Synced Files only after conflict and race checks have passed.
	if replaceVerifiedError := replaceVerifiedFile(activeStagedFile, activeTargetFile); replaceVerifiedError != nil {
		return replaceVerifiedError
	}

	// Commit metadata after the disk replacement. If SQLite commit fails, restore
	// the previous workspace state so file contents and metadata do not diverge.
	if transactionCommitError := activeDatabaseTransaction.Commit(); transactionCommitError != nil {
		var activeRestoreErr error

		if incomingTransferExisted {
			// Restore the saved previous file when this transfer replaced one.
			activeRestoreErr = replaceVerifiedFile(activeRollbackFile, activeTargetFile)
		} else {
			// A newly created remote file has no previous copy, so rollback removes it.
			activeRestoreErr = os.Remove(activeTargetFile)
		}

		// If both metadata commit and file rollback fail, retain staging data for
		// manual recovery rather than deleting potentially useful copies.
		if activeRestoreErr != nil {
			activeDiscardStaging = false
			return fmt.Errorf("metadata commit failed: %v; file rollback failed: %v; recovery files retained at %s", transactionCommitError, activeRestoreErr, activeStagingOut)
		}

		// Restoring an existing file also restores watcher suppression state for
		// the digest that is now back on disk.
		if incomingTransferExisted {
			fileSyncApplication.rememberRemoteHash(activeTargetFile, activePriorDigest)
		}

		return fmt.Errorf("received metadata commit failed: %w", transactionCommitError)
	}

	// Remember the accepted remote digest so the fsnotify event caused by this
	// replacement does not immediately trigger a reverse synchronization.
	fileSyncApplication.rememberRemoteHash(activeTargetFile, incomingTransferMeta.FileHash)

	// The accepted chunks are now available on this device, so refresh the
	// coordinator's distributed chunk-location inventory asynchronously.
	fileSyncApplication.scheduleInventoryUpdate()

	// Record only verified files that were saved to the workspace.
	fileSyncApplication.logReceiveMetrics(incomingTransferMeta, incomingTransferStats)

	// Use the same receipt in System Logs and Activity History.
	// Incremental transfers report actual received chunks, while whole-file mode
	// reports payload bytes and the number of local chunks verified afterward.
	activeTotalChunks := len(incomingTransferMeta.ChunkHashes)
	currentStatusMessage := fmt.Sprintf("%s: Received %d of %d chunks (%d bytes). File verified.", incomingTransferMeta.FileName, incomingTransferStats.ChunksReceived, activeTotalChunks, incomingTransferStats.BytesReceived)
	if incomingTransferStats.WholeFile {
		currentStatusMessage = fmt.Sprintf("%s: Received whole file (%d bytes). Verified %d local chunks.", incomingTransferMeta.FileName, incomingTransferStats.BytesReceived, activeTotalChunks)
	}

	// Persist the receive result and notify the desktop UI only after the file
	// and metadata have both committed successfully.
	fileSyncApplication.emitSystemLog("info", "Receive", currentStatusMessage)
	if fileSyncApplication.wailsRuntimeContext != nil && fileSyncApplication.wailsRuntimeContext.Value("events") != nil {
		runtime.EventsEmit(fileSyncApplication.wailsRuntimeContext, "file-received", currentStatusMessage)
	}

	fmt.Println(currentStatusMessage)
	return nil
}

// rememberRemoteHash records the exact SHA-256 that FileSync just installed at a workspace path.
//
// The watcher uses this one-shot content identity to distinguish a remote apply
// from a genuine local modification.
func (fileSyncApplication *App) rememberRemoteHash(activeTargetPath, computedFileDigest string) {
	// Lazily create the suppression map when the first remote update is applied.
	if fileSyncApplication.remoteFileHashes == nil {
		fileSyncApplication.remoteFileHashes = make(map[string]string)
	}

	// Store using a normalized filesystem path so later fsnotify events match
	// the same key even if path formatting differs.
	fileSyncApplication.remoteFileHashes[filepath.Clean(activeTargetPath)] = computedFileDigest
}

// Rabindra Neupane
// copyRemoteBackup writes a new file exclusively at destination without clobbering existing files.
//
// O_EXCL is important for conflict and rollback copies because an existing file
// must never be silently replaced by another backup.
func copyRemoteBackup(activeSrcPath, activeDstPath string) error {
	// Open the verified source for streaming.
	remoteBackupSrc, operationOpenError := os.Open(activeSrcPath)
	if operationOpenError != nil {
		return operationOpenError
	}
	defer remoteBackupSrc.Close()

	// Create a brand-new destination. O_EXCL guarantees that an already-existing
	// backup or conflict copy remains untouched.
	destinationFilePath, operationOpenError := os.OpenFile(activeDstPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if operationOpenError != nil {
		return operationOpenError
	}

	// Stream the complete source into the backup and then close the destination.
	_, streamCopyError := io.Copy(destinationFilePath, remoteBackupSrc)
	resourceCloseError := destinationFilePath.Close()

	// Remove partial output when copying fails so callers never treat it as a
	// complete preserved version.
	if streamCopyError != nil {
		os.Remove(activeDstPath)
		return streamCopyError
	}

	// A close failure may indicate buffered filesystem data was not finalized,
	// so remove the destination in that case as well.
	if resourceCloseError != nil {
		os.Remove(activeDstPath)
	}

	return resourceCloseError
}

// Rabindra Neupane
// Version schema: Santosh Tripathee. Receiver mapping: Rabindra Neupane.
// recordReceivedVersion logs an accepted remote revision using the receiver's local version sequence.
//
// Remote version numbers are not copied directly into the receiver database.
// FileSync preserves its own monotonically increasing local version history while
// storing the incoming content hash, chunk hashes, sender ID, and synchronization base.
func (fileSyncApplication *App) recordReceivedVersion(activeDatabaseTransaction *sql.Tx, receivedVersionMeta network.FileMetadata) error {
	// Check whether this file already has an active local version.
	var activeVersionNumber int
	databaseScanError := activeDatabaseTransaction.QueryRow("SELECT current_version FROM files WHERE id = ?", receivedVersionMeta.FileID).Scan(&activeVersionNumber)
	if databaseScanError != nil && databaseScanError != sql.ErrNoRows {
		return databaseScanError
	}

	hasExistingRecord := databaseScanError == nil

	if hasExistingRecord {
		// Load the row ID corresponding to the currently active local version so
		// its recorded chunk hashes can be compared with the incoming revision.
		var verRowID int64
		if operationScanError := activeDatabaseTransaction.QueryRow("SELECT id FROM file_versions WHERE file_id = ? AND version_number = ? ORDER BY id DESC LIMIT 1", receivedVersionMeta.FileID, activeVersionNumber).Scan(&verRowID); operationScanError != nil {
			return operationScanError
		}

		// Convert incoming chunk hashes into the same ordered Chunk representation
		// used by the local version-comparison helper.
		receivedVersionIncoming := make([]Chunk, len(receivedVersionMeta.ChunkHashes))
		for currentChunkIndex, rangeValueH := range receivedVersionMeta.ChunkHashes {
			receivedVersionIncoming[currentChunkIndex] = Chunk{Index: currentChunkIndex, Hash: rangeValueH}
		}

		// If the current version already has exactly the same ordered chunk hashes,
		// no new logical version is needed. Refresh its complete-file hash and
		// synchronization metadata instead.
		compareRecordedError := compareRecordedChunks(activeDatabaseTransaction, verRowID, receivedVersionIncoming)
		if compareRecordedError == nil {
			if _, databaseWriteError := activeDatabaseTransaction.Exec("UPDATE file_versions SET content_hash=? WHERE id=?", receivedVersionMeta.FileHash, verRowID); databaseWriteError != nil {
				return databaseWriteError
			}

			// Advance the last shared hash and remember which peer supplied the
			// accepted data and which chunk size was used.
			_, operationExecError := activeDatabaseTransaction.Exec("UPDATE files SET size=?, last_synced_hash=?, modified_by=?, last_sync_chunk_size=? WHERE id=?", receivedVersionMeta.FileSize, receivedVersionMeta.FileHash, receivedVersionMeta.DeviceID, receivedVersionMeta.ChunkSize, receivedVersionMeta.FileID)
			return operationExecError
		}

		// Only the expected "chunks differ" condition should create a new version.
		// Database or scan failures must be surfaced directly.
		if !errors.Is(compareRecordedError, errChunksDiffer) {
			return compareRecordedError
		}
	}

	// Find the largest version number ever recorded for this file so a new
	// revision never reuses an older historical number.
	var activeMaxVer sql.NullInt64
	if currentOperationError := activeDatabaseTransaction.QueryRow("SELECT MAX(version_number) FROM file_versions WHERE file_id = ?", receivedVersionMeta.FileID).Scan(&activeMaxVer); currentOperationError != nil {
		return currentOperationError
	}

	// Normally advance from the current version, but also protect against history
	// containing a larger version number than current_version.
	activeNextVer := activeVersionNumber + 1
	if activeMaxVer.Valid && int64(activeNextVer) <= activeMaxVer.Int64 {
		activeNextVer = int(activeMaxVer.Int64) + 1
	}

	// Insert a new files row or update the existing one so it points to the newly
	// accepted local version and shared SHA-256 state.
	if _, receivedVersionErr := activeDatabaseTransaction.Exec(`INSERT INTO files (id, path, name, current_version, size, modified_by, last_synced_hash, last_sync_chunk_size)
        VALUES (?, ?, ?, ?, ?, ?, ?, ?)
        ON CONFLICT(id) DO UPDATE SET current_version=excluded.current_version,
        size=excluded.size, modified_by=excluded.modified_by, last_synced_hash=excluded.last_synced_hash, last_sync_chunk_size=excluded.last_sync_chunk_size, updated_at=CURRENT_TIMESTAMP`,
		receivedVersionMeta.FileID, receivedVersionMeta.FileID, receivedVersionMeta.FileName, activeNextVer, receivedVersionMeta.FileSize, receivedVersionMeta.DeviceID, receivedVersionMeta.FileHash, receivedVersionMeta.ChunkSize); receivedVersionErr != nil {
		return receivedVersionErr
	}

	// Existing files record which local version the new remote revision was based
	// on. New files have no previous local version and therefore store NULL.
	var activeBasedOn interface{}
	if hasExistingRecord {
		activeBasedOn = activeVersionNumber
	}

	// Create the new version-history row with its whole-file SHA-256 digest.
	currentOperationResult, activeWriteError := activeDatabaseTransaction.Exec("INSERT INTO file_versions (file_id, version_number, based_on_version, device_id, content_hash) VALUES (?, ?, ?, ?, ?)",
		receivedVersionMeta.FileID, activeNextVer, activeBasedOn, receivedVersionMeta.DeviceID, receivedVersionMeta.FileHash)
	if activeWriteError != nil {
		return activeWriteError
	}

	// Capture the generated version row ID so every incoming chunk hash can be
	// associated with this exact revision.
	activeVerID, activeWriteError := currentOperationResult.LastInsertId()
	if activeWriteError != nil {
		return activeWriteError
	}

	// Persist the complete ordered chunk-hash list used later for comparison,
	// reconstruction verification, and repair.
	for rangeIndexIdx, receivedVersionH := range receivedVersionMeta.ChunkHashes {
		if _, currentWriteError := activeDatabaseTransaction.Exec("INSERT INTO chunks (file_version_id, chunk_index, chunk_hash) VALUES (?, ?, ?)", activeVerID, rangeIndexIdx, receivedVersionH); currentWriteError != nil {
			return currentWriteError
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
func (fileSyncApplication *App) preserveIncomingConflict(incomingConflictMeta network.FileMetadata, activeStagedFile string) error {
	// Create the dedicated conflict directory beside Synced Files when needed.
	activeConflictRoot := filepath.Join(filepath.Dir(fileSyncApplication.syncFolderPath), "Synced Files Conflict")
	if mkdirAllError := os.MkdirAll(activeConflictRoot, 0755); mkdirAllError != nil {
		return mkdirAllError
	}

	// Include the complete incoming SHA-256 in the filename so repeated detection
	// of the same remote version maps to the same preserved copy.
	incomingConflictExt := filepath.Ext(incomingConflictMeta.FileName)
	activeCopyName := strings.TrimSuffix(incomingConflictMeta.FileName, incomingConflictExt) + ".conflict-" + incomingConflictMeta.FileHash + incomingConflictExt
	activeCopyDest := filepath.Join(activeConflictRoot, filepath.FromSlash(activeCopyName))

	// Recreate nested directories when the conflicted file lives in a workspace subfolder.
	if currentOperationError := os.MkdirAll(filepath.Dir(activeCopyDest), 0755); currentOperationError != nil {
		return currentOperationError
	}

	// If the conflict copy already exists, verify that it really contains the
	// same incoming version instead of overwriting it blindly.
	activeExistingDigest, hashStoredError := hashStoredFile(activeCopyDest)
	switch {
	case hashStoredError == nil:
		if activeExistingDigest != incomingConflictMeta.FileHash {
			return fmt.Errorf("existing conflict copy differs; preserve it before retrying")
		}

	// No previous copy exists, so create one exclusively from the verified staged file.
	case os.IsNotExist(hashStoredError):
		if copyRemoteError := copyRemoteBackup(activeStagedFile, activeCopyDest); copyRemoteError != nil {
			return fmt.Errorf("preserve incoming conflict: %w", copyRemoteError)
		}

	// Surface other filesystem failures such as permission or I/O errors.
	default:
		return hashStoredError
	}

	// Return the workspace-relative conflict path through SyncConflictError so
	// the caller can persist it in SQLite and expose it to the conflict UI.
	activeRelCopy := filepath.Join("Synced Files Conflict", activeCopyName)
	fmt.Printf("Synchronization conflict for %q: kept current file; incoming copy saved at %q\n", incomingConflictMeta.FileName, activeRelCopy)
	return &network.SyncConflictError{ConflictFile: activeRelCopy}
}

// Rabindra Neupane
// errChunksDiffer signals a mismatch between stored DB chunk hashes and current chunks.
//
// A sentinel error lets recordReceivedVersion distinguish an expected content
// difference from an actual SQLite or query failure.
var errChunksDiffer = errors.New("version chunk contents differ")

// Rabindra Neupane
// compareRecordedChunks checks ordered DB chunk hashes for a version against the supplied chunk slice.
//
// Exact equality requires the same chunk count, contiguous indexes, and matching
// SHA-256 digest at every position.
func compareRecordedChunks(activeDatabaseTransaction *sql.Tx, activeVersionID int64, preparedFileBlocks []Chunk) error {
	// Read chunk identities in numeric order so the database sequence can be
	// compared position-by-position with the supplied incoming slice.
	queryResultRows, databaseQueryError := activeDatabaseTransaction.Query("SELECT chunk_index, chunk_hash FROM chunks WHERE file_version_id = ? ORDER BY chunk_index", activeVersionID)
	if databaseQueryError != nil {
		return databaseQueryError
	}

	defer queryResultRows.Close()

	recordedChunksPos := 0

	for queryResultRows.Next() {
		var currentChunkIndex int
		var computedFileDigest string

		if databaseScanError := queryResultRows.Scan(&currentChunkIndex, &computedFileDigest); databaseScanError != nil {
			return databaseScanError
		}

		// A missing supplied chunk, non-contiguous database index, or different
		// SHA-256 means the two revisions are not content-identical.
		if recordedChunksPos >= len(preparedFileBlocks) || currentChunkIndex != recordedChunksPos || computedFileDigest != preparedFileBlocks[recordedChunksPos].Hash {
			return fmt.Errorf("%w: chunk hashes differ", errChunksDiffer)
		}

		recordedChunksPos++
	}

	// Report database iteration failures separately from normal hash mismatch.
	if requestContextError := queryResultRows.Err(); requestContextError != nil {
		return requestContextError
	}

	// Even if every database row matched, an extra incoming chunk still means
	// the revisions contain different content.
	if recordedChunksPos != len(preparedFileBlocks) {
		return fmt.Errorf("%w: chunk counts differ", errChunksDiffer)
	}

	return nil
}
