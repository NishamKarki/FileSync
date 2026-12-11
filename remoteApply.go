// Author: Rabindra Neupane
//
// A received revision is reconstructed in staging and compared with the local file and the shared
// synchronization base. When it can be applied, the workflow preserves the previous workspace copy
// until metadata is committed.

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
// hashStoredFile computes the lowercase hex SHA-256 digest of a file in local storage.
//
// Files are streamed through SHA-256 rather than loaded completely into memory,
// allowing the helper to be used for large workspace files, conflict copies,
// archived data, and cached chunks.
func hashStoredFile(currentFilePath string) (string, error) {
	// Open the exact bytes currently stored on disk.
	openedInputFile, inputOpenError := os.Open(currentFilePath)
	if inputOpenError != nil {
		return "", inputOpenError
	}

	defer openedInputFile.Close()

	// Feed the complete stream into SHA-256. Propagate read errors to avoid returning a partial
	// digest from being treated as a valid file fingerprint.
	computedContentDigest := sha256.New()
	if _, streamCopyError := io.Copy(computedContentDigest, openedInputFile); streamCopyError != nil {
		return "", streamCopyError
	}

	// FileSync stores hashes as lowercase hexadecimal strings throughout its
	// metadata and transfer protocols.
	return hex.EncodeToString(computedContentDigest.Sum(nil)), nil
}

// Rabindra Neupane
// matchesRemoteFile checks whether a watcher notification reflects bytes just installed from a peer
// so a subsequent local edit still gets processed. Call with fileProcessingMutex held.
//
// After FileSync installs a remote file, fsnotify will observe that disk change.
// The expected remote digest is remembered temporarily so that exact event can
// be ignored instead of being mistaken for a new local edit and synchronized
// back to the sender.
func (fileSyncApp *App) matchesRemoteFile(currentFilePath string) bool {
	// Standardize the filesystem path because the suppression map is keyed by cleaned destination
	// paths.
	normalizedWorkspacePath := filepath.Clean(currentFilePath)

	// If FileSync has not recently applied this path, the watcher should treat
	// the event as an ordinary local change.
	expectedContentDigest, wasOperationSuccessful := fileSyncApp.remoteFileHashes[normalizedWorkspacePath]
	if !wasOperationSuccessful {
		return false
	}

	// Hash the current disk contents to determine whether the event corresponds
	// to the exact remote version that FileSync installed.
	onDiskFileDigest, currentOperationError := hashStoredFile(normalizedWorkspacePath)
	if currentOperationError != nil {
		// A deleted file can no longer match the remembered remote version, so
		// remove the stale suppression entry.
		if os.IsNotExist(currentOperationError) {
			delete(fileSyncApp.remoteFileHashes, normalizedWorkspacePath)
		}
		return false
	}

	// Matching SHA-256 means this is still the remote-applied content and the
	// watcher event should be suppressed.
	if onDiskFileDigest == expectedContentDigest {
		return true
	}

	// Different bytes mean the user modified the file after the remote update.
	// Clear suppression so the new local edit is processed normally.
	delete(fileSyncApp.remoteFileHashes, normalizedWorkspacePath)
	return false
}

// Rabindra Neupane
// Reconstruction: Nisham Karki. Version schema: Santosh Tripathee.
// Remote application and watcher coordination: Rabindra Neupane.
// applyIncomingTransfer assembles the received revision in staging, checks for divergence, and coordinates updates to
// the workspace copy and its SQLite version record.
//
// The received file is never assembled directly over the active workspace copy. It is
// reconstructed in temporary storage, verified, checked against the local and shared-base hashes,
// and only then promoted into Synced Files.
//
// A rollback copy protects the prior workspace file in case the filesystem replacement succeeds
// but the SQLite transaction later fails.
func (fileSyncApp *App) applyIncomingTransfer(proposedFileMetadata network.FileMetadata, chunkStorageRoot string, receivedTransferStats network.ReceivedTransferStats) error {
	// Serialize remote application with watcher processing, archive operations,
	// manual conflict resolution, and other filesystem changes.
	fileSyncApp.fileProcessingMutex.Lock()
	defer fileSyncApp.fileProcessingMutex.Unlock()

	// Applying a transfer requires both the active workspace and the metadata
	// database because file contents and version state must advance together.
	if fileSyncApp.syncMetadataDatabase == nil || fileSyncApp.syncFolderPath == "" {
		return fmt.Errorf("receiver storage or metadata database is unavailable")
	}

	// Validate the received identity before using any peer-supplied values in filesystem paths or
	// metadata updates.
	normalizedRelativePath, currentOperationError := validateSyncedRelativePath(proposedFileMetadata.RelativeFileName)
	if currentOperationError != nil || proposedFileMetadata.TrackedFileID != normalizedRelativePath || proposedFileMetadata.RelativeFileName != normalizedRelativePath || proposedFileMetadata.FileRevisionNumber < 1 {
		return fmt.Errorf("invalid received file identity or version")
	}

	// Set up an isolated reconstruction directory underneath the transfer's chunk staging root.
	// Nothing here is visible in Synced Files yet.
	stagingOutputDirectory, currentOperationError := os.MkdirTemp(chunkStorageRoot, "verified-output-")
	if currentOperationError != nil {
		return currentOperationError
	}

	// Remove temporary reconstruction and rollback data on normal success or
	// ordinary failure. It is retained only when rollback itself fails and the
	// user may need the recovery files.
	discardTransferStaging := true
	defer func() {
		if discardTransferStaging {
			os.RemoveAll(stagingOutputDirectory)
		}
	}()

	// Reconstruction: Nisham Karki.
	// Assemble a minimal isolated App that points reconstruction at the incoming chunk root and
	// temporary output directory rather than live workspace data.
	stagingReconstructionApp := &App{chunkStoragePath: chunkStorageRoot, reconstructedFilesPath: stagingOutputDirectory}

	// reconstructStoredFile checks ordered chunks, expected count, final size,
	// and whole-file SHA-256 before the staged file can be considered valid.
	if currentOperationError := stagingReconstructionApp.reconstructStoredFile(proposedFileMetadata.RelativeFileName, &proposedFileMetadata); currentOperationError != nil {
		return currentOperationError
	}

	// Determine the verified staged file and its eventual Synced Files destination.
	stagedOutputFile := filepath.Join(stagingOutputDirectory, filepath.FromSlash(proposedFileMetadata.RelativeFileName))
	targetFileHandle := filepath.Join(fileSyncApp.syncFolderPath, filepath.FromSlash(proposedFileMetadata.RelativeFileName))

	// Recreate nested workspace directories if this is a new remote path.
	if directoryCreationError := os.MkdirAll(filepath.Dir(targetFileHandle), 0755); directoryCreationError != nil {
		return directoryCreationError
	}

	// PreserveConflictingRevisions decision: Santosh Tripathee.
	// Time the three-way comparison separately for performance evaluation.
	maintenanceStopTimer := fileSyncApp.startConflictCheckTimer(proposedFileMetadata.RelativeFileName, proposedFileMetadata.FileContentSize)

	// Hash the current workspace file. A missing file produces an empty digest
	// through HashFileOnDisk and represents a new remote file.
	previousFileDigest, currentOperationError := HashFileOnDisk(targetFileHandle)
	if currentOperationError != nil {
		return currentOperationError
	}

	didFileExist := previousFileDigest != ""

	// Compare the last agreed revision, current local digest, and verified incoming digest to
	// determine whether the remote version can be applied automatically.
	fileConflictDecision := DetectFileVersionConflict(proposedFileMetadata.AgreedBaseDigest, previousFileDigest, proposedFileMetadata.WholeFileDigest)
	maintenanceStopTimer(fileConflictDecision)

	switch fileConflictDecision {
	// The local file changed while the peer still represents the last agreed revision. Preserve
	// the local workspace copy and tell the sender no replacement occurred.
	case KeepLocalRevision:
		return &network.KeepLocalError{}

	// Both sides diverged or no safe shared history exists. Preserve the received version
	// separately and leave the active local file untouched.
	case PreserveConflictingRevisions:
		// Author: Santosh Tripathee
		conflictPreservationError := fileSyncApp.preserveIncomingConflict(proposedFileMetadata, stagedOutputFile)

		// Save the conflict only when preserveIncomingConflict produced the expected
		// SyncConflictError carrying the saved-copy path.
		fileSyncApp.recordDetectedConflict(proposedFileMetadata, previousFileDigest, conflictPreservationError)
		return conflictPreservationError

	// FileRevisionsInSync requires no conflict handling, while AcceptRemote means the received file is safe to
	// install over an unchanged local base.
	case FileRevisionsInSync, AcceptRemoteRevision:

	default:
		return fmt.Errorf("unknown conflict decision")
	}

	// Set up rollback storage inside stagingOut before touching the live file.
	rollbackStorageDirectory, currentOperationError := os.MkdirTemp(stagingOutputDirectory, "backup-")
	if currentOperationError != nil {
		return currentOperationError
	}

	// Reserve a path for the previous workspace revision so a failed metadata update can restore
	// it.
	rollbackBackupFile := filepath.Join(rollbackStorageDirectory, "previous-file")

	// When a target is already present, preserve its exact current bytes so they can be restored
	// if the later SQLite commit fails.
	if didFileExist {
		if currentOperationError := copyRemoteBackup(targetFileHandle, rollbackBackupFile); currentOperationError != nil {
			return currentOperationError
		}
	}

	// Begin the metadata transaction before replacing the file. The transaction
	// is committed only after the new version record has been prepared and the
	// destination is successfully replaced.
	metadataWriteTransaction, currentOperationError := fileSyncApp.syncMetadataDatabase.Begin()
	if currentOperationError != nil {
		return currentOperationError
	}
	// An early return leaves this transaction uncommitted, so release it and discard any pending
	// changes.
	defer metadataWriteTransaction.Rollback()

	// Log the received revision using the receiver's local version sequence. This may reuse the
	// current version when its chunk hashes are already identical.
	if currentOperationError := fileSyncApp.recordReceivedVersion(metadataWriteTransaction, proposedFileMetadata); currentOperationError != nil {
		return currentOperationError
	}

	// Re-hash the destination immediately before replacement.
	// This closes the race between initial conflict detection and final apply:
	// if another local operation changed the file, the incoming transfer is aborted.
	recheckedFileDigest, fileRecheckError := hashStoredFile(targetFileHandle)
	if (didFileExist && (fileRecheckError != nil || recheckedFileDigest != previousFileDigest)) || (!didFileExist && !os.IsNotExist(fileRecheckError)) {
		return fmt.Errorf("destination changed during transfer; retry after local processing")
	}

	// Move the verified staging file with a rename into
	// Synced Files only after conflict and race checks have passed.
	if currentOperationError := replaceVerifiedFile(stagedOutputFile, targetFileHandle); currentOperationError != nil {
		return currentOperationError
	}

	// Commit metadata after the disk replacement. If SQLite commit fails, restore the prior
	// workspace state so file contents and metadata do not diverge.
	if transactionCommitError := metadataWriteTransaction.Commit(); transactionCommitError != nil {
		var archiveRestoreError error

		if didFileExist {
			// Restore the saved previous file when this transfer replaced one.
			archiveRestoreError = replaceVerifiedFile(rollbackBackupFile, targetFileHandle)
		} else {
			// A newly created remote file has no previous copy, so rollback removes it.
			archiveRestoreError = os.Remove(targetFileHandle)
		}

		// If both metadata commit and file rollback fail, retain staging data for
		// manual recovery rather than deleting potentially useful copies.
		if archiveRestoreError != nil {
			discardTransferStaging = false
			return fmt.Errorf("metadata commit failed: %v; file rollback failed: %v; recovery files retained at %s", transactionCommitError, archiveRestoreError, stagingOutputDirectory)
		}

		// Restoring an existing file also restores watcher suppression state for
		// the digest that is now back on disk.
		if didFileExist {
			fileSyncApp.rememberRemoteHash(targetFileHandle, previousFileDigest)
		}

		return fmt.Errorf("received metadata commit failed: %w", transactionCommitError)
	}

	// Remember the accepted remote digest so the fsnotify event caused by this
	// replacement does not immediately trigger a reverse synchronization.
	fileSyncApp.rememberRemoteHash(targetFileHandle, proposedFileMetadata.WholeFileDigest)

	// The accepted chunks are now available on this device, so refresh the
	// coordinator's distributed chunk-location inventory asynchronously.
	fileSyncApp.scheduleLocalChunkInventoryReport()

	// Log only verified files that were saved to the workspace.
	fileSyncApp.logReceiveMetrics(proposedFileMetadata, receivedTransferStats)

	// Use the same receipt in System Logs and Activity History.
	// Incremental transfers report actual received chunks, while whole-file mode
	// reports payload bytes and the number of local chunks verified afterward.
	totalChunkCount := len(proposedFileMetadata.OrderedChunkDigests)
	operationMessageText := fmt.Sprintf("%s: Received %d of %d chunks (%d bytes). File verified.", proposedFileMetadata.RelativeFileName, receivedTransferStats.ReceivedChunkCount, totalChunkCount, receivedTransferStats.ReceivedPayloadBytes)
	if receivedTransferStats.UsedWholeFileTransfer {
		operationMessageText = fmt.Sprintf("%s: Received whole file (%d bytes). Verified %d local chunks.", proposedFileMetadata.RelativeFileName, receivedTransferStats.ReceivedPayloadBytes, totalChunkCount)
	}

	// Save the receive result and notify the desktop UI only after the file and metadata have both
	// committed successfully.
	fileSyncApp.emitSystemLog("info", "Receive", operationMessageText)
	if fileSyncApp.desktopRuntimeContext != nil && fileSyncApp.desktopRuntimeContext.Value("events") != nil {
		runtime.EventsEmit(fileSyncApp.desktopRuntimeContext, "file-received", operationMessageText)
	}

	fmt.Println(operationMessageText)
	return nil
}

// rememberRemoteHash stores the exact SHA-256 that FileSync just installed at a workspace path.
//
// The watcher uses this one-shot content identity to distinguish a remote apply
// from a genuine local modification.
func (fileSyncApp *App) rememberRemoteHash(targetEntryPath, computedContentDigest string) {
	// Initialize the map on the first update that needs a watcher suppression marker.
	if fileSyncApp.remoteFileHashes == nil {
		fileSyncApp.remoteFileHashes = make(map[string]string)
	}

	// Record using a normalized filesystem path so later fsnotify events match the same key even
	// if path formatting differs.
	fileSyncApp.remoteFileHashes[filepath.Clean(targetEntryPath)] = computedContentDigest
}

// Rabindra Neupane
// copyRemoteBackup records a new file exclusively at destination without clobbering existing files.
//
// O_EXCL is important for conflict and rollback copies because an existing file
// must never be silently replaced by another backup.
func copyRemoteBackup(sourceWorkspacePath, targetOutputFilePath string) error {
	// Open the verified source for streaming.
	sourceInputFile, inputOpenError := os.Open(sourceWorkspacePath)
	if inputOpenError != nil {
		return inputOpenError
	}
	defer sourceInputFile.Close()

	// Assign up a brand-new destination. O_EXCL guarantees that an already-existing backup or
	// conflict copy remains untouched.
	destinationFileHandle, inputOpenError := os.OpenFile(targetOutputFilePath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if inputOpenError != nil {
		return inputOpenError
	}

	// Stream the complete source into the backup and then close the destination.
	_, fileCopyError := io.Copy(destinationFileHandle, sourceInputFile)
	fileCloseError := destinationFileHandle.Close()

	// Remove partial output when copying fails so callers never treat it as a
	// complete preserved version.
	if fileCopyError != nil {
		os.Remove(targetOutputFilePath)
		return fileCopyError
	}

	// A close failure may indicate buffered filesystem data was not finalized,
	// so remove the destination in that case as well.
	if fileCloseError != nil {
		os.Remove(targetOutputFilePath)
	}

	return fileCloseError
}

// Rabindra Neupane
// Version schema: Santosh Tripathee. Receiver mapping: Rabindra Neupane.
// recordReceivedVersion assigns the next local version number to the accepted peer revision.
//
// Remote version numbers are not copied directly into the receiver database.
// FileSync preserves its own monotonically increasing local version history while
// storing the incoming content hash, chunk hashes, sender ID, and synchronization base.
func (fileSyncApp *App) recordReceivedVersion(metadataWriteTransaction *sql.Tx, proposedFileMetadata network.FileMetadata) error {
	// Inspect whether this file already has an active local version.
	var activeVersionNumber int
	versionLookupError := metadataWriteTransaction.QueryRow("SELECT current_version FROM files WHERE id = ?", proposedFileMetadata.TrackedFileID).Scan(&activeVersionNumber)
	if versionLookupError != nil && versionLookupError != sql.ErrNoRows {
		return versionLookupError
	}

	doesRecordExist := versionLookupError == nil

	if doesRecordExist {
		// Load the row ID corresponding to the currently active local version so its recorded
		// chunk hashes can be compared with the received revision.
		var verRowID int64
		if currentOperationError := metadataWriteTransaction.QueryRow("SELECT id FROM file_versions WHERE file_id = ? AND version_number = ? ORDER BY id DESC LIMIT 1", proposedFileMetadata.TrackedFileID, activeVersionNumber).Scan(&verRowID); currentOperationError != nil {
			return currentOperationError
		}

		// Convert incoming chunk hashes into the same ordered Chunk representation used by the
		// local version-comparison helper.
		incomingFileDetails := make([]Chunk, len(proposedFileMetadata.OrderedChunkDigests))
		for currentChunkIndex, incomingChunkDigest := range proposedFileMetadata.OrderedChunkDigests {
			incomingFileDetails[currentChunkIndex] = Chunk{FileChunkIndex: currentChunkIndex, FileChunkDigest: incomingChunkDigest}
		}

		// If the current version already has exactly the same ordered chunk hashes,
		// no new logical version is needed. Refresh its complete-file hash and
		// synchronization metadata instead.
		fileComparisonError := compareRecordedChunks(metadataWriteTransaction, verRowID, incomingFileDetails)
		if fileComparisonError == nil {
			if _, statementExecutionError := metadataWriteTransaction.Exec("UPDATE file_versions SET content_hash=? WHERE id=?", proposedFileMetadata.WholeFileDigest, verRowID); statementExecutionError != nil {
				return statementExecutionError
			}

			// Advance the last shared hash and remember which peer supplied the
			// accepted data and which chunk size was used.
			_, statementExecutionError := metadataWriteTransaction.Exec("UPDATE files SET size=?, last_synced_hash=?, modified_by=?, last_sync_chunk_size=? WHERE id=?", proposedFileMetadata.FileContentSize, proposedFileMetadata.WholeFileDigest, proposedFileMetadata.RequestingDeviceID, proposedFileMetadata.FixedChunkSize, proposedFileMetadata.TrackedFileID)
			return statementExecutionError
		}

		// Only the expected "chunks differ" condition should create a new version.
		// Database or scan failures must be surfaced directly.
		if !errors.Is(fileComparisonError, errVersionChunksDiffer) {
			return fileComparisonError
		}
	}

	// Locate the largest version number ever recorded for this file so a new revision never reuses
	// an older historical number.
	var maximumVersionNumber sql.NullInt64
	if currentOperationError := metadataWriteTransaction.QueryRow("SELECT MAX(version_number) FROM file_versions WHERE file_id = ?", proposedFileMetadata.TrackedFileID).Scan(&maximumVersionNumber); currentOperationError != nil {
		return currentOperationError
	}

	// Normally advance from the current version, but also protect against history
	// containing a larger version number than current_version.
	nextVersionNumber := activeVersionNumber + 1
	if maximumVersionNumber.Valid && int64(nextVersionNumber) <= maximumVersionNumber.Int64 {
		nextVersionNumber = int(maximumVersionNumber.Int64) + 1
	}

	// Insert a new files row or update the existing one so it points to the newly
	// accepted local version and shared SHA-256 state.
	if _, statementExecutionError := metadataWriteTransaction.Exec(`INSERT INTO files (id, path, name, current_version, size, modified_by, last_synced_hash, last_sync_chunk_size)
        VALUES (?, ?, ?, ?, ?, ?, ?, ?)
        ON CONFLICT(id) DO UPDATE SET current_version=excluded.current_version,
        size=excluded.size, modified_by=excluded.modified_by, last_synced_hash=excluded.last_synced_hash, last_sync_chunk_size=excluded.last_sync_chunk_size, updated_at=CURRENT_TIMESTAMP`,
		proposedFileMetadata.TrackedFileID, proposedFileMetadata.TrackedFileID, proposedFileMetadata.RelativeFileName, nextVersionNumber, proposedFileMetadata.FileContentSize, proposedFileMetadata.RequestingDeviceID, proposedFileMetadata.WholeFileDigest, proposedFileMetadata.FixedChunkSize); statementExecutionError != nil {
		return statementExecutionError
	}

	// Existing files record which local version the new remote revision was based
	// on. New files have no previous local version and therefore store NULL.
	var baseVersionDigest interface{}
	if doesRecordExist {
		baseVersionDigest = activeVersionNumber
	}

	// Set up the new version-history row with its whole-file SHA-256 digest.
	databaseExecutionResult, statementExecutionError := metadataWriteTransaction.Exec("INSERT INTO file_versions (file_id, version_number, based_on_version, device_id, content_hash) VALUES (?, ?, ?, ?, ?)",
		proposedFileMetadata.TrackedFileID, nextVersionNumber, baseVersionDigest, proposedFileMetadata.RequestingDeviceID, proposedFileMetadata.WholeFileDigest)
	if statementExecutionError != nil {
		return statementExecutionError
	}

	// Capture the generated version row ID so every incoming chunk hash can be
	// associated with this exact revision.
	trackedVersionRowID, statementExecutionError := databaseExecutionResult.LastInsertId()
	if statementExecutionError != nil {
		return statementExecutionError
	}

	// Save the complete ordered chunk-hash list used later for comparison, reconstruction
	// verification, and repair.
	for currentChunkIndex, appliedChunkDigest := range proposedFileMetadata.OrderedChunkDigests {
		if _, statementExecutionError := metadataWriteTransaction.Exec("INSERT INTO chunks (file_version_id, chunk_index, chunk_hash) VALUES (?, ?, ?)", trackedVersionRowID, currentChunkIndex, appliedChunkDigest); statementExecutionError != nil {
			return statementExecutionError
		}
	}

	return nil
}

// Rabindra Neupane
// preserveIncomingConflict stores the received file inside Synced Files Conflict without altering
// the active workspace copy.
//
// The received file has already passed transfer and reconstruction verification. This helper
// preserves that verified version under a content-addressed conflict name while leaving the active
// Synced Files copy untouched.
func (fileSyncApp *App) preserveIncomingConflict(proposedFileMetadata network.FileMetadata, stagedOutputFile string) error {
	// Set up the dedicated conflict directory beside Synced Files when needed.
	conflictStorageRoot := filepath.Join(filepath.Dir(fileSyncApp.syncFolderPath), "Synced Files Conflict")
	if directoryCreationError := os.MkdirAll(conflictStorageRoot, 0755); directoryCreationError != nil {
		return directoryCreationError
	}

	// Include the complete incoming SHA-256 in the filename so repeated detection
	// of the same remote version maps to the same preserved copy.
	fileNameExtension := filepath.Ext(proposedFileMetadata.RelativeFileName)
	retainedCopyName := strings.TrimSuffix(proposedFileMetadata.RelativeFileName, fileNameExtension) + ".conflict-" + proposedFileMetadata.WholeFileDigest + fileNameExtension
	copyDestinationPath := filepath.Join(conflictStorageRoot, filepath.FromSlash(retainedCopyName))

	// Recreate nested directories when the conflicted file lives in a workspace subfolder.
	if directoryCreationError := os.MkdirAll(filepath.Dir(copyDestinationPath), 0755); directoryCreationError != nil {
		return directoryCreationError
	}

	// If the conflict copy is already present, verify that it really contains the same received
	// version instead of overwriting it blindly.
	existingFileDigest, currentOperationError := hashStoredFile(copyDestinationPath)
	switch {
	case currentOperationError == nil:
		if existingFileDigest != proposedFileMetadata.WholeFileDigest {
			return fmt.Errorf("existing conflict copy differs; preserve it before retrying")
		}

	// No previous copy exists, so create one exclusively from the verified staged file.
	case os.IsNotExist(currentOperationError):
		if fileCopyError := copyRemoteBackup(stagedOutputFile, copyDestinationPath); fileCopyError != nil {
			return fmt.Errorf("preserve incoming conflict: %w", fileCopyError)
		}

	// Surface other filesystem failures such as permission or I/O errors.
	default:
		return currentOperationError
	}

	// Return the workspace-relative conflict path through SyncConflictError to let the caller
	// persist it in SQLite and expose it to the conflict UI.
	relativeCopyPath := filepath.Join("Synced Files Conflict", retainedCopyName)
	fmt.Printf("Synchronization conflict for %q: kept current file; incoming copy saved at %q\n", proposedFileMetadata.RelativeFileName, relativeCopyPath)
	return &network.SyncConflictError{SavedConflictFile: relativeCopyPath}
}

// Rabindra Neupane
// errVersionChunksDiffer indicates that the database and the file disagree on the ordered block digests.
//
// A sentinel error lets recordReceivedVersion distinguish an expected content
// difference from an actual SQLite or query failure.
var errVersionChunksDiffer = errors.New("version chunk contents differ")

// Rabindra Neupane
// compareRecordedChunks checks ordered DB chunk hashes for a version against the supplied chunk
// list.
//
// Exact equality requires the same chunk count, contiguous indexes, and matching
// SHA-256 digest at every position.
func compareRecordedChunks(metadataWriteTransaction *sql.Tx, databaseVersionID int64, orderedFileChunks []Chunk) error {
	// Read chunk identities in numeric order so the database sequence can be
	// compared position-by-position with the supplied incoming slice.
	databaseResultRows, databaseQueryError := metadataWriteTransaction.Query("SELECT chunk_index, chunk_hash FROM chunks WHERE file_version_id = ? ORDER BY chunk_index", databaseVersionID)
	if databaseQueryError != nil {
		return databaseQueryError
	}

	defer databaseResultRows.Close()

	currentBytePosition := 0

	for databaseResultRows.Next() {
		var currentChunkIndex int
		var computedContentDigest string

		if rowScanError := databaseResultRows.Scan(&currentChunkIndex, &computedContentDigest); rowScanError != nil {
			return rowScanError
		}

		// A missing supplied chunk, non-contiguous database index, or different
		// SHA-256 means the two revisions are not content-identical.
		if currentBytePosition >= len(orderedFileChunks) || currentChunkIndex != currentBytePosition || computedContentDigest != orderedFileChunks[currentBytePosition].FileChunkDigest {
			return fmt.Errorf("%w: chunk hashes differ", errVersionChunksDiffer)
		}

		currentBytePosition++
	}

	// Report database iteration failures separately from normal hash mismatch.
	if contextCancellationError := databaseResultRows.Err(); contextCancellationError != nil {
		return contextCancellationError
	}

	// Even if every database row matched, an extra incoming chunk still means
	// the revisions contain different content.
	if currentBytePosition != len(orderedFileChunks) {
		return fmt.Errorf("%w: chunk counts differ", errVersionChunksDiffer)
	}

	return nil
}
