// Author: Santosh Tripathee

// The archive lets a user recover files deleted from the workspace.
// SQLite records what can be restored. Verification and expiry checks read from the saved copy.

package main

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	goruntime "runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/wailsapp/wails/v2/pkg/runtime"
)

// Shortest time an archived copy is locked before it can be deleted.
// The minimum lock protects recently archived data even when automatic deletion is disabled
// or configured with a shorter effective retention elsewhere.
const minimumRetentionDays = 15

// Settings key and the choices offered in the Settings dropdown.
// "off" keeps archived files until the user deletes them.
const archiveRetentionKey = "archive_auto_delete_days"

// Keep automatic deletion off until the user chooses a retention period.
const defaultArchiveRetention = "off"

// The map converts the Settings value into the retention period used by archive calculations.
var archiveRetentionChoices = map[string]int{"off": 0, "15": 15, "30": 30, "45": 45}

// How long to wait after a delete or rename before archiving. Apps like Word
// save by renaming the old file and writing a new one with the same name, so
// we only archive if the file is still gone after this short wait.
// The delay also collapses short rename/remove bursts into one archive decision.
const archiveCheckDelay = 1500 * time.Millisecond

// Integrity states of an archived copy.
const (
	// Allow the original copy to be restored after verification.
	archiveStatusOK = "ok" // copy is on disk and unchanged
	// Flag an archive copy whose bytes no longer match its saved hash.
	archiveStatusChanged = "changed" // copy was edited outside FileSync
	// Flag an entry whose archive payload can no longer be found.
	archiveStatusMissing = "missing" // copy was removed outside FileSync
	// Keep a record of copies that were restored to the workspace.
	archiveStatusRestored = "restored" // copy was put back into Synced Files
	// Keep a record of copies permanently removed after retention.
	archiveStatusDeleted = "deleted" // copy was deleted after the lock ended
)

// ArchivedFile is one row of the archive, as the frontend sees it.
// The frontend receives only archive metadata here; the archived bytes remain on disk under Archive.
type ArchivedFile struct {
	ID                   int64  `json:"id"`
	FileName             string `json:"fileName"`
	OriginalPath         string `json:"originalPath"`
	SizeBytes            int64  `json:"sizeBytes"`
	Reason               string `json:"reason"`
	DeviceID             string `json:"deviceId"`
	ArchivedAt           string `json:"archivedAt"`
	RetainUntil          string `json:"retainUntil"`
	DaysUntilUnlock      int    `json:"daysUntilUnlock"`
	CanDeletePermanently bool   `json:"canDeletePermanently"`
	Status               string `json:"status"`
	MatchesOriginal      bool   `json:"matchesOriginal"`
	AutoDelete           bool   `json:"autoDelete"`
}

// ArchiveSettings is what the Settings window shows and saves.
// Its values configure expiry for files the user has archived.
type ArchiveSettings struct {
	AutoDeleteDays string `json:"autoDeleteDays"` // "off", "15", "30" or "45"
}

// ArchiveCheckSummary is the result of checking every archived copy.
// This summary lets the UI report one integrity scan without exposing internal database rows.
type ArchiveCheckSummary struct {
	Checked int `json:"checked"`
	OK      int `json:"ok"`
	Changed int `json:"changed"`
	Missing int `json:"missing"`
}

// Pending archive timers, one per file path, so several events for the
// same file (rename and remove) only archive it once.
// Timer access is protected because filesystem watcher callbacks can arrive concurrently.
var (
	archiveTimerMutex    sync.Mutex
	pendingArchiveTimers = map[string]*time.Timer{}
)

// Files that Restore just put back. The file watcher skips its own "Created"
// line for these, so Recent Activity shows one "Restored" line instead of two.
// Restore markers are separate from archive suppression: they only suppress the duplicate
// watcher activity line generated when FileSync itself puts a file back.
var (
	restoredPathsMutex    sync.Mutex
	recentlyRestoredPaths = map[string]bool{}
)

// wasJustRestored reports (once) whether this path was put back by Restore.
// The suppression marker is consumed so later independent edits are processed normally.
func wasJustRestored(workspaceFilePath string) bool {
	// Consume the restore marker while holding the lock so only one watcher event uses it.
	// Protect the shared marker map from concurrent watcher and restore operations.
	restoredPathsMutex.Lock()
	defer restoredPathsMutex.Unlock()

	// A restore marker is intentionally one-shot: the first matching watcher event consumes it.
	if recentlyRestoredPaths[workspaceFilePath] {
		delete(recentlyRestoredPaths, workspaceFilePath)
		return true
	}

	// No marker means this path should be treated as an ordinary filesystem event.
	return false
}

// Paths moved internally inside Synced Files (e.g. dragged into a subfolder)
// should not be treated as deleted/archived by the file watcher.
// Suppression entries expire automatically so a path moved by FileSync is not ignored forever.
var (
	suppressedArchiveMutex sync.Mutex
	suppressedArchivePaths = map[string]time.Time{}
)

// normalizeArchiveKey creates a consistent key for watcher and archive paths.
// The same key is used for the timer and the workspace path it represents.
func normalizeArchiveKey(workspaceFilePath string) string {
	// Clean the path before normalizing its case on Windows.
	archiveKeyCleaned := filepath.Clean(workspaceFilePath)

	if goruntime.GOOS == "windows" {
		return strings.ToLower(archiveKeyCleaned)
	}

	return archiveKeyCleaned
}

// suppressPathArchiving cancels queued archive work for the path and its children.
// The watcher can then distinguish a managed operation from user deletion.
func suppressPathArchiving(workspaceFilePath string) {
	// Use the same normalized key in both the suppression map and pending timer checks.
	currentLookupKey := normalizeArchiveKey(workspaceFilePath)

	// Mark the path suppressed before touching timers so a concurrently firing callback can see it.
	suppressedArchiveMutex.Lock()
	suppressedArchivePaths[currentLookupKey] = time.Now().Add(15 * time.Second)
	suppressedArchiveMutex.Unlock()

	// Pending delayed archive work for this exact path is no longer valid after an internal move.
	archiveTimerMutex.Lock()

	// Stop pending archive timers for this path and its children.
	for archiveTimerPath, archiveExistingTimer := range pendingArchiveTimers {
		if normalizeArchiveKey(archiveTimerPath) == currentLookupKey {
			archiveExistingTimer.Stop()
			delete(pendingArchiveTimers, archiveTimerPath)
		}
	}

	// Release timer state only after every matching pending callback has been cancelled.
	archiveTimerMutex.Unlock()
}

// isArchiveSuppressed checks whether a workspace operation is handling this path.
// A parent marker also applies to children moved by the same operation.
func isArchiveSuppressed(workspaceFilePath string) bool {
	// Normalize the key so this check uses the same path as the suppression entry.
	currentLookupKey := normalizeArchiveKey(workspaceFilePath)
	archiveSuppressedNow := time.Now()

	// Read and possibly expire the suppression entry atomically.
	suppressedArchiveMutex.Lock()
	defer suppressedArchiveMutex.Unlock()

	archivePathsExpiry, hasExistingRecord := suppressedArchivePaths[currentLookupKey]
	if !hasExistingRecord {
		return false
	}

	// Expired entries are removed lazily when the watcher next checks the path.
	if archiveSuppressedNow.After(archivePathsExpiry) {
		delete(suppressedArchivePaths, currentLookupKey)
		return false
	}

	// A live suppression window tells the watcher not to create an archive for this event.
	return true
}

// createArchiveTables adds the archive tables next to the other FileSync tables.
//
// Archive tables are created idempotently at startup. The archive record stores the
// durable copy and retention state, archive_events provides an audit trail, and
// app_settings stores this device's retention preference.
func createArchiveTables(archiveTablesDatabase *sql.DB) error {
	// archived_files: one row per archived copy, so a file deleted twice keeps both copies
	// Each deletion creates a new archived_files row rather than overwriting earlier history.
	archivedFilesTable := `
	CREATE TABLE IF NOT EXISTS archived_files (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		file_id TEXT NOT NULL,
		file_name TEXT NOT NULL,
		archive_path TEXT NOT NULL,
		size INTEGER NOT NULL,
		content_hash TEXT NOT NULL,
		matches_original INTEGER NOT NULL DEFAULT 0,
		reason TEXT NOT NULL,
		device_id TEXT,
		archived_at TEXT NOT NULL,
		retain_until TEXT NOT NULL,
		status TEXT NOT NULL,
		auto_delete INTEGER NOT NULL DEFAULT 0,
		restored_as TEXT,
		finished_at TEXT
	);`

	// archive_events: history of everything that happened to archived files
	// Event rows remain after restore or permanent deletion so archive actions stay auditable.
	archiveEventsTable := `
	CREATE TABLE IF NOT EXISTS archive_events (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		archived_file_id INTEGER NOT NULL,
		event TEXT NOT NULL,
		details TEXT,
		device_id TEXT,
		created_at TEXT NOT NULL,
		FOREIGN KEY (archived_file_id) REFERENCES archived_files(id)
	);`

	// app_settings: simple name/value settings saved on this device
	// Settings use a generic key/value table so the retention preference survives restarts.
	appSettingsTable := `
	CREATE TABLE IF NOT EXISTS app_settings (
		key TEXT PRIMARY KEY,
		value TEXT NOT NULL
	);`

	// Run every CREATE TABLE IF NOT EXISTS statement before applying schema migrations.
	// Create the archive tables before opening the workspace.
	for _, archiveTableQuery := range []string{archivedFilesTable, archiveEventsTable, appSettingsTable} {
		if executeTableError := executeTableCreation(archiveTablesDatabase, archiveTableQuery); executeTableError != nil {
			return executeTableError
		}
	}

	// Older databases may predate the auto_delete flag, so add it without recreating the table.
	// Archives made before the Settings option was added get the new column.
	return ensureMetadataColumn(archiveTablesDatabase, "archived_files", "auto_delete", "INTEGER NOT NULL DEFAULT 0")
}

// archiveFolderPath is the Archive folder next to Synced Files.
// The archive directory sits beside the workspace so watcher logic never interprets retained
// copies as new files that should be synchronized.
func (fileSyncApplication *App) archiveFolderPath() string {
	// Keep retained copies in a separate folder beside Synced Files.
	return filepath.Join(filepath.Dir(fileSyncApplication.syncFolderPath), "Archive")
}

// localDeviceID retrieves the registered device ID or "" prior to pairing.
// An empty identity is allowed while registration is unavailable.
func (fileSyncApplication *App) localDeviceID() string {
	// Before device registration completes there is no stable device identity to attach to events.
	if fileSyncApplication.localDeviceRegistry == nil {
		return ""
	}

	// Once paired, reuse the registry's current device ID for archive audit records.
	return fileSyncApplication.localDeviceRegistry.Status().DeviceID
}

// scheduleArchiveCheck is called by the file watcher when a file is removed
// or renamed. It waits briefly, then archives the file only if it is really gone.
//
// The delayed check prevents normal editor save patterns from being mistaken for deletions.
// Only a path that remains absent after the delay and after acquiring fileProcessingMutex
// is handed to archiveRemovedFile.
func (fileSyncApplication *App) scheduleArchiveCheck(workspaceFilePath string, archiveCheckReason string) {
	// Internal move/restore operations can explicitly suppress archiving for this path.
	if isArchiveSuppressed(workspaceFilePath) {
		return
	}

	// Serialize access to the per-path timer map before replacing an existing delay.
	archiveTimerMutex.Lock()
	defer archiveTimerMutex.Unlock()

	// Restarting the timer coalesces repeated rename/remove notifications for the same path.
	if archiveExistingTimer, archiveTimerExists := pendingArchiveTimers[workspaceFilePath]; archiveTimerExists {
		archiveExistingTimer.Stop()
	}

	// Run the actual archive decision after the editor-friendly grace period.
	pendingArchiveTimers[workspaceFilePath] = time.AfterFunc(archiveCheckDelay, func() {
		// Remove this timer from the registry as soon as its callback begins.
		archiveTimerMutex.Lock()
		delete(pendingArchiveTimers, workspaceFilePath)
		archiveTimerMutex.Unlock()

		// Recheck suppression because an internal operation may have started during the delay.
		if isArchiveSuppressed(workspaceFilePath) {
			return
		}

		// Serialize the final existence check and archive creation with other file-processing work.
		fileSyncApplication.fileProcessingMutex.Lock()
		defer fileSyncApplication.fileProcessingMutex.Unlock()

		// Recheck after taking the lock in case a save or restore put the file back.
		// If the path exists again, the event was transient and no archive should be created.
		if _, fileStatError := os.Lstat(workspaceFilePath); !os.IsNotExist(fileStatError) {
			return
		}

		// At this point the path is still gone, so preserve its last known content if possible.
		if archiveRemovedError := fileSyncApplication.archiveRemovedFile(workspaceFilePath, archiveCheckReason); archiveRemovedError != nil {
			fmt.Println("Archive error:", archiveRemovedError)
			fileSyncApplication.notifyArchiveChange("Removed: " + filepath.Base(workspaceFilePath) + " (couldn't archive)")
		}
	})
}

// Record when a file was removed explicitly from the workspace.
const archiveRemovalReason = "removed by user"

// archiveRemovedFile captures a removed file from Synced Files or reconstructs it from chunks.
//
// Explicit user removal is handled differently from watcher-detected deletion: when the user
// asks FileSync to archive a still-present file, the live workspace bytes are copied directly.
// Otherwise FileSync reconstructs the removed file from cached chunks, falling back to the
// reconstructed-file cache when necessary. The resulting copy is fingerprinted before the
// archive database transaction is committed.
func (fileSyncApplication *App) archiveRemovedFile(workspaceFilePath string, removedFileReason string) error {
	// A user-requested archive can read the still-present workspace file directly.
	archiveCaptureLive := removedFileReason == archiveRemovalReason

	// Watcher-triggered archive work must respect temporary suppression from internal moves.
	if !archiveCaptureLive && isArchiveSuppressed(workspaceFilePath) {
		return nil
	}

	// Archive metadata cannot be committed safely without the SQLite store.
	if fileSyncApplication.localMetadataDatabase == nil {
		return fmt.Errorf("database is not ready")
	}

	// Derive the stable workspace-relative identity used by files and archived_files.
	workspaceFileName := filepath.Base(workspaceFilePath)
	archiveRelPath, operationRelError := filepath.Rel(fileSyncApplication.syncFolderPath, workspaceFilePath)
	if operationRelError != nil {
		return operationRelError
	}

	// Validate the relative path before using it to resolve chunk or reconstruction storage.
	archiveRelPath, operationRelError = validateWorkspacePath(filepath.ToSlash(archiveRelPath))
	if operationRelError != nil {
		return operationRelError
	}

	archiveLocalRel := filepath.FromSlash(archiveRelPath)

	// Load the SHA-256 of the active recorded version so the archived bytes can be compared with it.
	var archiveRecordedHash sql.NullString
	databaseScanError := fileSyncApplication.localMetadataDatabase.QueryRow(`SELECT v.content_hash FROM files f
		JOIN file_versions v ON v.file_id = f.id AND v.version_number = f.current_version
		WHERE f.id = ? AND f.archived_at IS NULL ORDER BY v.id DESC LIMIT 1`, archiveRelPath).Scan(&archiveRecordedHash)

	switch {
	// No active version may mean the path was already archived by an earlier watcher event.
	case databaseScanError == sql.ErrNoRows:
		// Check the file row directly to avoid creating duplicate archive copies for one deletion.
		var archiveArchivedAt sql.NullString
		fileSyncApplication.localMetadataDatabase.QueryRow("SELECT archived_at FROM files WHERE id = ?", archiveRelPath).Scan(&archiveArchivedAt)

		if archiveArchivedAt.Valid && !archiveCaptureLive {
			return nil
		}

	// Database errors other than a missing row are real failures and stop archival.
	case databaseScanError != nil:
		return fmt.Errorf("read recorded hash: %w", databaseScanError)
	}

	// Ensure the physical Archive directory exists before staging the retained copy.
	if mkdirAllError := os.MkdirAll(fileSyncApplication.archiveFolderPath(), 0755); mkdirAllError != nil {
		return mkdirAllError
	}

	// Resolve both possible recovery sources for a watcher-detected removal.
	archiveChunkDir := filepath.Join(fileSyncApplication.chunkStoragePath, archiveLocalRel)
	archiveRebuiltPath := filepath.Join(fileSyncApplication.rebuiltOutputPath, archiveLocalRel)

	// Build the archive in a temporary file first so incomplete output is never published.
	archiveStagedOut, createTempError := os.CreateTemp(fileSyncApplication.archiveFolderPath(), "archiving-*")
	if createTempError != nil {
		return createTempError
	}

	archiveStagedPath := archiveStagedOut.Name()
	defer os.Remove(archiveStagedPath)

	// Size and SHA-256 are calculated while the retained bytes are produced.
	var archiveCopySize int64
	var archiveCopyHash string

	// For explicit removal, preserve the exact live workspace bytes before deleting anything.
	if archiveCaptureLive {
		if resourceCloseError := archiveStagedOut.Close(); resourceCloseError != nil {
			return resourceCloseError
		}

		var archiveCopyErr error
		archiveCopySize, archiveCopyHash, archiveCopyErr = copyHashFile(workspaceFilePath, archiveStagedPath)
		if archiveCopyErr != nil {
			return fmt.Errorf("copy %s to Archive: %w", archiveRelPath, archiveCopyErr)
		}

		// For an already-missing file, rebuild from sequential cached chunks.
	} else {
		var archiveRebuildErr error
		archiveCopySize, archiveCopyHash, archiveRebuildErr = writeOrderedChunks(archiveChunkDir, archiveStagedOut)

		if operationCloseError := archiveStagedOut.Close(); operationCloseError != nil {
			return operationCloseError
		}

		// If chunk reconstruction is unavailable, fall back to the last reconstructed whole-file copy.
		if archiveRebuildErr != nil {
			archiveCopySize, archiveCopyHash, archiveRebuildErr = copyHashFile(archiveRebuiltPath, archiveStagedPath)
			if archiveRebuildErr != nil {
				return fmt.Errorf("no stored copy of %s to archive: %w", archiveRelPath, archiveRebuildErr)
			}
		}
	}

	// Remember whether the retained bytes exactly match the current version recorded in SQLite.
	archiveMatchesOriginal := archiveRecordedHash.Valid && archiveRecordedHash.String == archiveCopyHash

	// Choose a collision-free archive filename while preserving a human-readable timestamp and name.
	retentionArchivedAt := time.Now()
	savedArchivePath := findUnusedPath(fileSyncApplication.archiveFolderPath(), retentionArchivedAt.Format("2006-01-02 15-04-05")+" "+workspaceFileName)

	// Publish the completed staged file into Archive with one rename.
	if operationRenameError := os.Rename(archiveStagedPath, savedArchivePath); operationRenameError != nil {
		return operationRenameError
	}

	// Mark retained content read-only to reduce accidental modification outside FileSync.
	os.Chmod(savedArchivePath, 0444)

	// Until the database transaction succeeds, treat the newly published archive as provisional.
	removedFileSaved := false
	defer func() {
		if !removedFileSaved {
			_ = os.Chmod(savedArchivePath, 0644)
			_ = os.Remove(savedArchivePath)
		}
	}()

	// Compute the retention deadline from settings while always enforcing the minimum lock period.
	archiveDeviceID := fileSyncApplication.localDeviceID()
	autoDeleteDays := archiveRetentionChoices[fileSyncApplication.getAppSetting(archiveRetentionKey, defaultArchiveRetention)]
	archiveLockDays := max(autoDeleteDays, minimumRetentionDays)

	// Persist the archive row, files marker, and audit event atomically.
	activeDatabaseTransaction, createTempError := fileSyncApplication.localMetadataDatabase.Begin()
	if createTempError != nil {
		return createTempError
	}
	defer activeDatabaseTransaction.Rollback()

	// Store UTC timestamps in the database so retention comparisons are consistent across locales.
	archivedAtText := retentionArchivedAt.UTC().Format(time.RFC3339)
	retainUntilText := retentionArchivedAt.Add(time.Duration(archiveLockDays) * 24 * time.Hour).UTC().Format(time.RFC3339)

	// Record the physical copy, fingerprint, provenance, retention policy, and initial integrity status.
	currentOperationResult, createTempError := activeDatabaseTransaction.Exec(`INSERT INTO archived_files
		(file_id, file_name, archive_path, size, content_hash, matches_original, reason, device_id, archived_at, retain_until, status, auto_delete)
		VALUES (?,?,?,?,?,?,?,?,?,?,?,?)`,
		archiveRelPath, workspaceFileName, savedArchivePath, archiveCopySize, archiveCopyHash, boolToInt(archiveMatchesOriginal), removedFileReason, archiveDeviceID, archivedAtText, retainUntilText, archiveStatusOK, boolToInt(autoDeleteDays > 0))
	if createTempError != nil {
		return createTempError
	}

	// The generated archive ID links this copy to its event history.
	requestedArchiveID, _ := currentOperationResult.LastInsertId()

	// Mark the live file record archived without deleting its historical version rows.
	if _, databaseWriteError := activeDatabaseTransaction.Exec("UPDATE files SET archived_at = ? WHERE id = ?", archivedAtText, archiveRelPath); databaseWriteError != nil {
		return databaseWriteError
	}

	// Describe whether the archive exactly matched the database version or came from a fallback source.
	currentItemDetails := "Verified against the recorded version"
	if !archiveMatchesOriginal {
		currentItemDetails = "Saved from the last stored copy"
		if archiveCaptureLive {
			currentItemDetails = "Saved from the current workspace file"
		}
	}

	// Keep the initial audit event in the same transaction as the archive metadata.
	if logArchiveError := logArchiveEvent(activeDatabaseTransaction, requestedArchiveID, "archived", currentItemDetails, archiveDeviceID); logArchiveError != nil {
		return logArchiveError
	}

	// Only after commit is the retained copy considered durable and safe to keep.
	if transactionCommitError := activeDatabaseTransaction.Commit(); transactionCommitError != nil {
		return transactionCommitError
	}

	// Prevent the deferred cleanup from deleting the successfully committed archive.
	removedFileSaved = true

	// The archived file no longer needs an active local chunk cache.
	os.RemoveAll(archiveChunkDir)

	// Remove corresponding in-memory chunk locations so peers are not told stale paths exist.
	if fileSyncApplication.cachedChunkIndex != nil {
		fileSyncApplication.cachedChunkIndex.RemoveDir(archiveChunkDir)
	}

	// Clear any remote-apply watcher suppression associated with the removed workspace path.
	if fileSyncApplication.remoteFileHashes != nil {
		delete(fileSyncApplication.remoteFileHashes, filepath.Clean(workspaceFilePath))
	}

	// Remove the old reconstructed helper copy and refresh distributed chunk availability.
	os.Remove(archiveRebuiltPath)
	fileSyncApplication.scheduleInventoryUpdate()

	// User-driven archive deletion reports through ArchiveSyncedFile after the workspace copy is removed.
	fmt.Println("ARCHIVED:", workspaceFileName, "->", savedArchivePath)
	if archiveCaptureLive {
		return nil
	}

	// Watcher-driven removals produce a user-facing activity message based on the event reason.
	if removedFileReason == "deleted" {
		fileSyncApplication.notifyArchiveChange("Deleted: " + workspaceFileName + " (archived)")
	} else {
		fileSyncApplication.notifyArchiveChange("Renamed or moved: " + workspaceFileName + " (archived)")
	}

	return nil
}

// Rabindra Neupane
// ArchiveSyncedFile preserves a verified copy before removing one file from Synced Files.
//
// This is the explicit UI-driven delete path. It archives first, verifies that the
// workspace file did not change while being copied, and only then removes the live file.
func (fileSyncApplication *App) ArchiveSyncedFile(workspaceFileName string) error {
	// Validate the selected path and lock the workspace before reading the file.
	archiveCleanPath, validateWorkspaceError := validateWorkspacePath(workspaceFileName)
	if fileSyncApplication.syncFolderPath == "" || validateWorkspaceError != nil {
		return fmt.Errorf("select a valid file name")
	}

	// Localize the validated relative path before using it with host filesystem operations.
	if _, operationLocalizeError := filepath.Localize(archiveCleanPath); operationLocalizeError != nil {
		return fmt.Errorf("select a valid file name: %w", operationLocalizeError)
	}

	// Hold the shared processing lock across verification, archive creation, and final removal.
	fileSyncApplication.fileProcessingMutex.Lock()
	defer fileSyncApplication.fileProcessingMutex.Unlock()

	// Resolve and verify the parent directory beneath Synced Files before joining the basename.
	workspacePathParent, archiveWorkspaceError := archiveWorkspacePath(fileSyncApplication.syncFolderPath, filepath.ToSlash(filepath.Dir(archiveCleanPath)))
	if archiveWorkspaceError != nil {
		return archiveWorkspaceError
	}

	workspaceFilePath := filepath.Join(workspacePathParent, filepath.Base(archiveCleanPath))

	// Confirm that the selected working file still exists before changing metadata.
	archiveFileInfo, fileInfoError := os.Lstat(workspaceFilePath)
	if fileInfoError != nil {
		if os.IsNotExist(fileInfoError) {
			return fmt.Errorf("%s is no longer in Synced Files", workspaceFileName)
		}
		return fileInfoError

		// Directories and special filesystem objects are not handled by this single-file archive path.
	} else if !archiveFileInfo.Mode().IsRegular() {
		return fmt.Errorf("%s is not a regular file", archiveCleanPath)
	}

	// Save the verified archive first so a failed archive never removes the working file.
	// archiveRemovedFile commits the durable archive before this function is allowed to delete the source.
	if archiveRemovedError := fileSyncApplication.archiveRemovedFile(workspaceFilePath, archiveRemovalReason); archiveRemovedError != nil {
		return archiveRemovedError
	}

	// Keep the workspace file if another program changed it during archiving.
	// Compare file identity, size, and modification time with the original snapshot.
	archiveCurrentInfo, pathInspectionError := os.Lstat(workspaceFilePath)
	if pathInspectionError != nil || !os.SameFile(archiveFileInfo, archiveCurrentInfo) || archiveFileInfo.Size() != archiveCurrentInfo.Size() || !archiveFileInfo.ModTime().Equal(archiveCurrentInfo.ModTime()) {
		fileSyncApplication.notifyArchiveChange("")
		return fmt.Errorf("%s was archived but changed before removal; check the workspace copy", archiveCleanPath)
	}

	// Remove the workspace copy only after the archive transaction succeeded.
	// Suppress the watcher event caused by FileSync's own deletion so it does not archive twice.
	suppressPathArchiving(workspaceFilePath)
	if fileRemovalError := os.Remove(workspaceFilePath); fileRemovalError != nil && !os.IsNotExist(fileRemovalError) {
		fileSyncApplication.notifyArchiveChange("")
		return fmt.Errorf("file was archived but could not be removed: %w", fileRemovalError)
	}

	// Notify both the archive UI and system log only after the workspace removal succeeds.
	fileSyncApplication.notifyArchiveChange("Deleted: " + archiveCleanPath + " (archived)")
	fileSyncApplication.emitSystemLog("info", "Archive", "Archived "+workspaceFileName+" before removing it from the workspace")
	return nil
}

// clearArchivedMark is called when a file shows up again under the same name,
// so its record counts as active again. Past archive copies are kept.
//
// Reappearing content becomes active again, but previous archive rows remain historical records.
func (fileSyncApplication *App) clearArchivedMark(workspaceFileName string) {
	// Skip the update when the metadata database is unavailable.
	if fileSyncApplication.localMetadataDatabase == nil {
		return
	}

	// Only the active files row is cleared; archived_files history is intentionally preserved.
	fileSyncApplication.localMetadataDatabase.Exec("UPDATE files SET archived_at = NULL WHERE id = ?", workspaceFileName)
}

// GetArchivedFiles lists the archived copies that can still be restored.
//
// Restored and permanently deleted rows stay in SQLite for history but are excluded from
// the active archive list returned to the frontend.
func (fileSyncApplication *App) GetArchivedFiles() ([]ArchivedFile, error) {
	if fileSyncApplication.localMetadataDatabase == nil {
		return nil, fmt.Errorf("database is not ready")
	}

	// Return only copies whose integrity state still matters for restore/delete actions.
	queryResultRows, databaseQueryError := fileSyncApplication.localMetadataDatabase.Query(`SELECT id, file_id, file_name, size, reason, COALESCE(device_id, ''),
		archived_at, retain_until, status, matches_original, auto_delete
		FROM archived_files WHERE status IN (?, ?, ?) ORDER BY archived_at DESC`,
		archiveStatusOK, archiveStatusChanged, archiveStatusMissing)
	if databaseQueryError != nil {
		return nil, databaseQueryError
	}
	defer queryResultRows.Close()

	// Build frontend DTOs while calculating retention information at read time.
	archiveArchivedFiles := []ArchivedFile{}
	archivedFilesNow := time.Now()

	// Read each archived entry for the restore list.
	for queryResultRows.Next() {
		var archiveArchivedFile ArchivedFile
		var archiveMatchesOriginal, archiveAutoDelete int

		if databaseScanError := queryResultRows.Scan(&archiveArchivedFile.ID, &archiveArchivedFile.OriginalPath, &archiveArchivedFile.FileName, &archiveArchivedFile.SizeBytes,
			&archiveArchivedFile.Reason, &archiveArchivedFile.DeviceID, &archiveArchivedFile.ArchivedAt, &archiveArchivedFile.RetainUntil,
			&archiveArchivedFile.Status, &archiveMatchesOriginal, &archiveAutoDelete); databaseScanError != nil {
			return nil, databaseScanError
		}

		// Convert SQLite integer flags back into frontend booleans.
		archiveArchivedFile.MatchesOriginal = archiveMatchesOriginal == 1
		archiveArchivedFile.AutoDelete = archiveAutoDelete == 1

		// Calculate remaining lock time from the saved UTC retention deadline.
		archiveRetainUntil, _ := time.Parse(time.RFC3339, archiveArchivedFile.RetainUntil)
		if archiveHoursLeft := archiveRetainUntil.Sub(archivedFilesNow).Hours(); archiveHoursLeft > 0 {
			archiveArchivedFile.DaysUntilUnlock = int(math.Ceil(archiveHoursLeft / 24))
		}

		// Permanent deletion becomes available only once the lock has fully expired.
		archiveArchivedFile.CanDeletePermanently = archiveArchivedFile.DaysUntilUnlock == 0
		archiveArchivedFiles = append(archiveArchivedFiles, archiveArchivedFile)
	}

	// rows.Err reports failures that occur during iteration after successful query creation.
	return archiveArchivedFiles, queryResultRows.Err()
}

// RestoreArchivedFile puts an archived copy back into Synced Files.
// It never overwrites a file: if the name is taken, it restores as
// "name (restored).ext". It returns the name the file was restored as.
//
// Restore is fail-safe: only an archive currently marked OK is eligible, its SHA-256 is
// checked again immediately before copying, the output is staged outside Synced Files, and
// a collision-free name is selected so existing workspace data is never overwritten.
func (fileSyncApplication *App) RestoreArchivedFile(requestedArchiveID int64) (string, error) {
	// Load only the durable archive metadata needed to validate and route the restore.
	savedArchivePath, _, archiveFileID, archiveStoredHash, currentPeerStatus, archiveRowReason, loadArchiveError := fileSyncApplication.loadArchiveRow(requestedArchiveID)
	if loadArchiveError != nil {
		return "", loadArchiveError
	}

	// Changed, missing, restored, or deleted archive records are not safe restore sources.
	if currentPeerStatus != archiveStatusOK {
		return "", fmt.Errorf("this copy is %s, so it can't be restored safely", currentPeerStatus)
	}

	// Restore a folder as one tree using its saved workspace path.
	// Folder archives use the ZIP/tree restore path rather than this single-file path.
	if archiveRowReason == folderArchiveReason {
		return fileSyncApplication.restoreFolderArchive(requestedArchiveID, savedArchivePath, archiveFileID, archiveStoredHash)
	}

	// Use the saved relative path so a nested file goes back into its original folder.
	// Validate the original relative path again before resolving a workspace destination.
	archiveOriginalPath, validateWorkspaceError := validateWorkspacePath(archiveFileID)
	if validateWorkspaceError != nil {
		return "", validateWorkspaceError
	}

	// Confirm every parent component is a real directory beneath the managed workspace.
	workspacePathParent, archiveWorkspaceError := archiveWorkspacePath(fileSyncApplication.syncFolderPath, filepath.ToSlash(filepath.Dir(archiveOriginalPath)))
	if archiveWorkspaceError != nil {
		return "", archiveWorkspaceError
	}

	// Check the copy one more time right before restoring it.
	// Re-hash the retained bytes immediately before restore to detect outside modification.
	archiveCurrentHash, hashStoredError := hashStoredFile(savedArchivePath)
	if hashStoredError != nil || archiveCurrentHash != archiveStoredHash {
		// Persist the integrity failure so future UI attempts no longer present the copy as healthy.
		fileSyncApplication.updateArchiveStatus(requestedArchiveID, archiveStatusChanged, "Copy changed before restore")
		return "", fmt.Errorf("the archived copy no longer matches its fingerprint, so it was not restored")
	}

	// Copy to a temporary file first, then move it in with one rename,
	// so the file watcher only sees the complete file.
	// Create the original parent hierarchy if it was removed after the file was archived.
	if mkdirAllError := os.MkdirAll(workspacePathParent, 0755); mkdirAllError != nil {
		return "", mkdirAllError
	}

	// Never overwrite an existing workspace file; add a restored suffix when needed.
	archiveRestoredPath := findUnusedPath(workspacePathParent, filepath.Base(archiveOriginalPath), " (restored)")

	// Convert the actual chosen destination back to the relative name stored in archive history.
	restoredRelativePath, operationRelError := filepath.Rel(fileSyncApplication.syncFolderPath, archiveRestoredPath)
	if operationRelError != nil {
		return "", operationRelError
	}

	archiveRestoredName := filepath.ToSlash(restoredRelativePath)

	// Stage the restored bytes in Archive so the watcher never observes a partially copied file.
	archiveTemporaryPath := filepath.Join(fileSyncApplication.archiveFolderPath(), "restoring-"+strconv.FormatInt(requestedArchiveID, 10))

	// Copy and hash in one pass before publishing the temporary file.
	if _, _, copyAndError := copyHashFile(savedArchivePath, archiveTemporaryPath); copyAndError != nil {
		os.Remove(archiveTemporaryPath)
		return "", copyAndError
	}

	// Restored workspace files should be writable even though retained archive copies are read-only.
	os.Chmod(archiveTemporaryPath, 0644)

	// Mark the destination before rename so the watcher can suppress the duplicate Created activity line.
	restoredPathsMutex.Lock()
	recentlyRestoredPaths[archiveRestoredPath] = true
	restoredPathsMutex.Unlock()

	// Move the staged copy into the workspace once it is ready.
	// Publish the complete staged copy with one rename into Synced Files.
	if operationRenameError := os.Rename(archiveTemporaryPath, archiveRestoredPath); operationRenameError != nil {
		wasJustRestored(archiveRestoredPath)
		os.Remove(archiveTemporaryPath)
		return "", operationRenameError
	}

	// After successful publication, retire the retained archive payload but keep its database history.
	// The file is back in Synced Files, so the archive copy is no longer needed.
	os.Chmod(savedArchivePath, 0644)
	os.Remove(savedArchivePath)

	// Record where the copy was restored and when the archive lifecycle finished.
	fileSyncApplication.localMetadataDatabase.Exec("UPDATE archived_files SET status = ?, restored_as = ?, finished_at = ? WHERE id = ?",
		archiveStatusRestored, archiveRestoredName, time.Now().UTC().Format(time.RFC3339), requestedArchiveID)

	// If the original name was recovered exactly, reactivate that files row.
	if archiveRestoredName == archiveOriginalPath {
		fileSyncApplication.clearArchivedMark(archiveOriginalPath)
	}

	// Add audit history and refresh both Archive and Recent Activity views.
	fileSyncApplication.recordArchiveEvent(requestedArchiveID, "restored", "Restored as "+archiveRestoredName)
	fileSyncApplication.notifyArchiveChange("Restored: " + archiveRestoredName)
	fileSyncApplication.emitSystemLog("info", "Archive", "Restored "+archiveRestoredName+" to Synced Files")
	return archiveRestoredName, nil
}

// DeleteArchivedFilePermanently deletes an archived copy, but only after
// the retention period has ended. The database record is kept.
//
// Retention is enforced from the database deadline, not just from the current Settings value.
func (fileSyncApplication *App) DeleteArchivedFilePermanently(requestedArchiveID int64) error {
	// Load the archive copy and its retention status before removing it.
	savedArchivePath, workspaceFileName, _, _, currentPeerStatus, _, loadArchiveError := fileSyncApplication.loadArchiveRow(requestedArchiveID)
	if loadArchiveError != nil {
		return loadArchiveError
	}

	// Completed archive lifecycles cannot be deleted a second time.
	if currentPeerStatus == archiveStatusRestored || currentPeerStatus == archiveStatusDeleted {
		return fmt.Errorf("this copy was already %s", currentPeerStatus)
	}

	// Load the saved unlock time for this exact archive copy.
	var retainUntilText string
	fileSyncApplication.localMetadataDatabase.QueryRow("SELECT retain_until FROM archived_files WHERE id = ?", requestedArchiveID).Scan(&retainUntilText)
	archiveRetainUntil, _ := time.Parse(time.RFC3339, retainUntilText)

	// Reject early deletion even if the user has since changed retention settings.
	if time.Now().Before(archiveRetainUntil) {
		return fmt.Errorf("%s is locked until %s", workspaceFileName, archiveRetainUntil.Local().Format("Jan 2, 2006"))
	}

	// Physical removal is delegated to the common delete-and-audit helper.
	return fileSyncApplication.removeArchivedCopy(requestedArchiveID, savedArchivePath, workspaceFileName, "deleted", "Deleted by the user after the lock ended")
}

// removeArchivedCopy deletes the copy on disk and marks the record as deleted.
// The database row and its history are kept.
//
// Physical bytes are removed, but the archived_files row and archive_events history remain
// so the UI and audit trail can show what happened to the copy.
func (fileSyncApplication *App) removeArchivedCopy(requestedArchiveID int64, savedArchivePath string, workspaceFileName string, currentBrowserEvent string, currentItemDetails string) error {
	// Restore write permission before removing the protected copy.
	// Archive copies are normally read-only, so restore write permission before removal.
	os.Chmod(savedArchivePath, 0644)

	if fileRemovalError := os.Remove(savedArchivePath); fileRemovalError != nil && !os.IsNotExist(fileRemovalError) {
		return fileRemovalError
	}

	// Mark the durable record finished after the on-disk payload is gone or already absent.
	fileSyncApplication.localMetadataDatabase.Exec("UPDATE archived_files SET status = ?, finished_at = ? WHERE id = ?",
		archiveStatusDeleted, time.Now().UTC().Format(time.RFC3339), requestedArchiveID)

	// Preserve the reason in history and notify the UI/system log.
	fileSyncApplication.recordArchiveEvent(requestedArchiveID, currentBrowserEvent, currentItemDetails)
	fileSyncApplication.notifyArchiveChange("Permanently deleted: " + workspaceFileName)
	fileSyncApplication.emitSystemLog("warn", "Archive", "Permanently deleted archived file "+workspaceFileName)
	return nil
}

// GetArchiveSettings returns the auto-delete choice for the Settings window.
// The stored value is returned in the same string form used by the Settings dropdown.
func (fileSyncApplication *App) GetArchiveSettings() ArchiveSettings {
	// Read the stored retention preference or fall back to its default.
	return ArchiveSettings{AutoDeleteDays: fileSyncApplication.getAppSetting(archiveRetentionKey, defaultArchiveRetention)}
}

// SaveArchiveSettings saves the auto-delete choice.
// A longer period (or Off) also applies to files already in the archive.
// A shorter period only applies to files archived from now on, so nothing
// is ever deleted earlier than the user was told.
//
// Increasing retention can extend existing auto-delete archives. Decreasing retention never
// shortens an already-promised deadline; the shorter value applies only to future archives.
func (fileSyncApplication *App) SaveArchiveSettings(autoDeleteDays string) error {
	// Reject values outside the explicit Settings choices before touching persistent state.
	deleteChoicesDays, hasMatchingValue := archiveRetentionChoices[autoDeleteDays]
	if !hasMatchingValue {
		return fmt.Errorf("unknown archive setting %q", autoDeleteDays)
	}

	if fileSyncApplication.localMetadataDatabase == nil {
		return fmt.Errorf("database is not ready")
	}

	// Upsert the local preference so it survives application restart.
	if _, databaseWriteError := fileSyncApplication.localMetadataDatabase.Exec(`INSERT INTO app_settings (key, value) VALUES (?, ?)
		ON CONFLICT(key) DO UPDATE SET value = excluded.value`, archiveRetentionKey, autoDeleteDays); databaseWriteError != nil {
		return databaseWriteError
	}

	// Turning auto-delete off immediately disables automatic removal for all active archive copies.
	if deleteChoicesDays == 0 {
		fileSyncApplication.localMetadataDatabase.Exec("UPDATE archived_files SET auto_delete = 0 WHERE status IN (?, ?, ?)",
			archiveStatusOK, archiveStatusChanged, archiveStatusMissing)
	} else {
		// When auto-delete remains enabled, inspect only copies already participating in that policy.
		queryResultRows, databaseQueryError := fileSyncApplication.localMetadataDatabase.Query("SELECT id, archived_at, retain_until FROM archived_files WHERE auto_delete = 1 AND status IN (?, ?, ?)",
			archiveStatusOK, archiveStatusChanged, archiveStatusMissing)
		if databaseQueryError != nil {
			return databaseQueryError
		}

		type archiveRetentionUpdate struct {
			archiveRowID        int64
			retentionExpiryTime string
		}

		// Collect extensions first so the SELECT cursor can be closed before issuing UPDATE statements.
		var archiveSettingsBumps []archiveRetentionUpdate
		for queryResultRows.Next() {
			var retentionRowID int64
			var archiveArchivedStr, archiveRetainStr string

			if queryResultRows.Scan(&retentionRowID, &archiveArchivedStr, &archiveRetainStr) != nil {
				continue
			}

			// Compare the newly requested deadline with the previously promised retain_until value.
			archiveArchivedAt, _ := time.Parse(time.RFC3339, archiveArchivedStr)
			archivePrevUntil, _ := time.Parse(time.RFC3339, archiveRetainStr)

			// Only extend deadlines; never move an existing archive's deletion date earlier.
			if archiveSettingsExtended := archiveArchivedAt.Add(time.Duration(deleteChoicesDays) * 24 * time.Hour); archiveSettingsExtended.After(archivePrevUntil) {
				archiveSettingsBumps = append(archiveSettingsBumps, archiveRetentionUpdate{retentionRowID, archiveSettingsExtended.UTC().Format(time.RFC3339)})
			}
		}

		if requestContextError := queryResultRows.Err(); requestContextError != nil {
			queryResultRows.Close()
			return requestContextError
		}

		queryResultRows.Close()

		// Apply the safe retention extensions after row iteration has completed.
		for _, currentListItem := range archiveSettingsBumps {
			fileSyncApplication.localMetadataDatabase.Exec("UPDATE archived_files SET retain_until = ? WHERE id = ?", currentListItem.retentionExpiryTime, currentListItem.archiveRowID)
		}
	}

	// Trigger a frontend refresh even though no Recent Activity message is required.
	fileSyncApplication.notifyArchiveChange("")
	return nil
}

// purgeExpiredArchives purges archived copies past their auto-delete deadline.
//
// Automatic cleanup only targets rows explicitly marked auto_delete whose retain_until
// timestamp has already passed. Historical database rows remain after physical deletion.
func (fileSyncApplication *App) purgeExpiredArchives() {
	if fileSyncApplication.localMetadataDatabase == nil {
		return
	}

	// Query eligible rows using UTC so the comparison matches stored retention timestamps.
	queryResultRows, databaseQueryError := fileSyncApplication.localMetadataDatabase.Query(`SELECT id, archive_path, file_name FROM archived_files
		WHERE auto_delete = 1 AND status IN (?, ?, ?) AND retain_until <= ?`,
		archiveStatusOK, archiveStatusChanged, archiveStatusMissing, time.Now().UTC().Format(time.RFC3339))
	if databaseQueryError != nil {
		fmt.Println("Archive cleanup error:", databaseQueryError)
		return
	}

	// Materialize the rows before deleting files so the query cursor does not stay open during updates.
	type expiredArchiveEntry struct {
		archiveRowID                           int64
		candidateFilePath, expiredArchivesName string
	}

	var expiredArchivesStale []expiredArchiveEntry

	// Ignore individual scan failures here but still detect iterator-level database errors afterward.
	for queryResultRows.Next() {
		var currentListEntry expiredArchiveEntry
		if queryResultRows.Scan(&currentListEntry.archiveRowID, &currentListEntry.candidateFilePath, &currentListEntry.expiredArchivesName) == nil {
			expiredArchivesStale = append(expiredArchivesStale, currentListEntry)
		}
	}

	if requestContextError := queryResultRows.Err(); requestContextError != nil {
		fmt.Println("Archive cleanup error:", requestContextError)
		queryResultRows.Close()
		return
	}

	queryResultRows.Close()

	// Reuse the same removal helper so auto-delete receives normal status, history, and UI updates.
	for _, rangeValueEntry := range expiredArchivesStale {
		fileSyncApplication.removeArchivedCopy(rangeValueEntry.archiveRowID, rangeValueEntry.candidateFilePath, rangeValueEntry.expiredArchivesName, "auto-deleted", "Deleted automatically after the archive period")
	}
}

// runArchiveMaintenance checks the archive and removes expired copies at
// startup and then every hour, until the app closes.
//
// Maintenance performs integrity checking before expiration cleanup on each cycle.
func (fileSyncApplication *App) runArchiveMaintenance(archiveStopSignal <-chan struct{}) {
	// Wait a moment so startup work, like device registration, finishes first.
	select {
	case <-time.After(5 * time.Second):
	case <-archiveStopSignal:
		return
	}

	// After the startup pass, repeat the maintenance cycle once per hour.
	archiveHourlyTicker := time.NewTicker(time.Hour)
	defer archiveHourlyTicker.Stop()

	// Each loop checks archive health first, then applies any eligible auto-deletions.
	for {
		if _, archiveCheckError := fileSyncApplication.CheckArchive(); archiveCheckError != nil {
			fmt.Println("Archive check error:", archiveCheckError)
		}

		fileSyncApplication.purgeExpiredArchives()

		// Sleep until the next scheduled pass, but exit immediately when application shutdown is signaled.
		select {
		case <-archiveHourlyTicker.C:
		case <-archiveStopSignal:
			return
		}
	}
}

// getAppSetting reads one saved setting, or returns the default.
// Settings reads are intentionally tolerant: unavailable or missing values fall back to
// the supplied default instead of preventing archive functionality.
func (fileSyncApplication *App) getAppSetting(currentLookupKey string, archiveDefaultValue string) string {
	// Use the default if the settings database is unavailable.
	if fileSyncApplication.localMetadataDatabase == nil {
		return archiveDefaultValue
	}

	// A missing key and a database read failure both use the caller-provided safe default.
	var currentFieldValue string
	if fileSyncApplication.localMetadataDatabase.QueryRow("SELECT value FROM app_settings WHERE key = ?", currentLookupKey).Scan(&currentFieldValue) != nil {
		return archiveDefaultValue
	}

	// Return the persisted value exactly as stored for the Settings layer.
	return currentFieldValue
}

// CheckArchive re-hashes every archived copy and reports whether it is
// unchanged, changed or missing. It runs at startup and from the archive panel.
//
// The scan compares each retained file's current SHA-256 with the fingerprint captured at
// archive time. Status transitions are logged only when the result changes, keeping history concise.
func (fileSyncApplication *App) CheckArchive() (ArchiveCheckSummary, error) {
	// Start with zero counts; the summary is populated from the current integrity pass.
	checkSummarySummary := ArchiveCheckSummary{}

	if fileSyncApplication.localMetadataDatabase == nil {
		return checkSummarySummary, fmt.Errorf("database is not ready")
	}

	// Materialize only the fields required for hashing and status comparison.
	type storedArchiveRow struct {
		currentRecordID                                         int64
		savedArchivePath, expectedFileDigest, currentPeerStatus string
	}

	// Restored and deleted rows no longer have active archive payloads and are excluded.
	queryResultRows, databaseQueryError := fileSyncApplication.localMetadataDatabase.Query("SELECT id, archive_path, content_hash, status FROM archived_files WHERE status IN (?, ?, ?)",
		archiveStatusOK, archiveStatusChanged, archiveStatusMissing)
	if databaseQueryError != nil {
		return checkSummarySummary, databaseQueryError
	}

	// Read query results into memory before hashing files, avoiding a long-lived DB cursor.
	var selectedArchiveRows []storedArchiveRow
	for queryResultRows.Next() {
		var currentDataRow storedArchiveRow
		if databaseScanError := queryResultRows.Scan(&currentDataRow.currentRecordID, &currentDataRow.savedArchivePath, &currentDataRow.expectedFileDigest, &currentDataRow.currentPeerStatus); databaseScanError == nil {
			selectedArchiveRows = append(selectedArchiveRows, currentDataRow)
		}
	}

	if rowIterationError := queryResultRows.Err(); rowIterationError != nil {
		queryResultRows.Close()
		return checkSummarySummary, rowIterationError
	}

	queryResultRows.Close()

	// Check every retained payload independently so one changed copy does not stop the scan.
	// Check the stored bytes for each archive entry.
	for _, rangeValueRow := range selectedArchiveRows {
		// Assume healthy until filesystem access or digest comparison proves otherwise.
		archiveNewStatus := archiveStatusOK
		archiveCurrentHash, hashStoredError := hashStoredFile(rangeValueRow.savedArchivePath)

		// Missing is distinguished from changed because the UI presents different recovery information.
		if os.IsNotExist(hashStoredError) {
			archiveNewStatus = archiveStatusMissing
		} else if hashStoredError != nil || archiveCurrentHash != rangeValueRow.expectedFileDigest {
			archiveNewStatus = archiveStatusChanged
		}

		// Count the result for the summary returned to the Archive panel.
		checkSummarySummary.Checked++
		switch archiveNewStatus {
		case archiveStatusOK:
			checkSummarySummary.OK++
		case archiveStatusChanged:
			checkSummarySummary.Changed++
		case archiveStatusMissing:
			checkSummarySummary.Missing++
		}

		// Persist only transitions; repeated hourly checks of an unchanged state should not spam history.
		// Only log when something changed, so the history stays readable.
		if archiveNewStatus != rangeValueRow.currentPeerStatus {
			fileSyncApplication.updateArchiveStatus(rangeValueRow.currentRecordID, archiveNewStatus, "Integrity check: "+archiveNewStatus)
		}
	}

	// Surface a warning activity message only when the scan finds changed or missing content.
	if checkSummarySummary.Changed > 0 || checkSummarySummary.Missing > 0 {
		fileSyncApplication.notifyArchiveChange(fmt.Sprintf("Archive check: %d changed, %d missing", checkSummarySummary.Changed, checkSummarySummary.Missing))
	}

	return checkSummarySummary, nil
}

// loadArchiveRow reads the fields needed to restore or delete a copy.
// Centralizing the lookup keeps restore and deletion paths consistent about which archive fields they trust.
func (fileSyncApplication *App) loadArchiveRow(requestedArchiveID int64) (savedArchivePath, workspaceFileName, archiveFileID, archiveContentHash, currentPeerStatus, archiveRowReason string, archiveLoadError error) {
	// Check for an open database before reading a saved archive entry.
	if fileSyncApplication.localMetadataDatabase == nil {
		return "", "", "", "", "", "", fmt.Errorf("database is not ready")
	}

	// Fetch the physical path, logical identity, fingerprint, lifecycle state, and reason in one query.
	archiveLoadError = fileSyncApplication.localMetadataDatabase.QueryRow("SELECT archive_path, file_name, file_id, content_hash, status, reason FROM archived_files WHERE id = ?",
		requestedArchiveID).Scan(&savedArchivePath, &workspaceFileName, &archiveFileID, &archiveContentHash, &currentPeerStatus, &archiveRowReason)

	// Translate sql.ErrNoRows into a user-facing archive-specific error.
	if archiveLoadError == sql.ErrNoRows {
		archiveLoadError = fmt.Errorf("archived file not found")
	}

	return
}

// updateArchiveStatus saves a new integrity status and logs it.
// Status updates are paired with an event entry so integrity transitions remain visible in history.
func (fileSyncApplication *App) updateArchiveStatus(requestedArchiveID int64, currentPeerStatus string, currentItemDetails string) {
	// Save the new status and record why it changed.
	// Save the new state first, then append the corresponding audit event.
	fileSyncApplication.localMetadataDatabase.Exec("UPDATE archived_files SET status = ? WHERE id = ?", currentPeerStatus, requestedArchiveID)
	fileSyncApplication.recordArchiveEvent(requestedArchiveID, currentPeerStatus, currentItemDetails)
}

// recordArchiveEvent writes one history row outside a transaction.
// This non-transactional helper is used after standalone archive actions have already completed.
func (fileSyncApplication *App) recordArchiveEvent(requestedArchiveID int64, currentBrowserEvent string, currentItemDetails string) {
	// Record an archive event immediately for this device.
	// Attribute the event to this device and store a UTC timestamp for consistent ordering.
	fileSyncApplication.localMetadataDatabase.Exec("INSERT INTO archive_events (archived_file_id, event, details, device_id, created_at) VALUES (?,?,?,?,?)",
		requestedArchiveID, currentBrowserEvent, currentItemDetails, fileSyncApplication.localDeviceID(), time.Now().UTC().Format(time.RFC3339))
}

// logArchiveEvent writes one history row inside an open transaction.
// Transactional archive creation uses this helper so metadata and its first audit event commit together.
func logArchiveEvent(archiveDatabaseTransaction *sql.Tx, requestedArchiveID int64, currentBrowserEvent string, currentItemDetails string, archiveDeviceID string) error {
	// Add the event to the caller's transaction so it commits with the archive change.
	// Return the insert error to the caller so a failed audit row can roll back the surrounding transaction.
	_, databaseWriteError := archiveDatabaseTransaction.Exec("INSERT INTO archive_events (archived_file_id, event, details, device_id, created_at) VALUES (?,?,?,?,?)",
		requestedArchiveID, currentBrowserEvent, currentItemDetails, archiveDeviceID, time.Now().UTC().Format(time.RFC3339))
	return databaseWriteError
}

// notifyArchiveChange tells the frontend to refresh the archive, and adds one
// line to Recent Activity when there is a message.
//
// archive-change tells the archive panel to reload. file-change is emitted only when there
// is a human-readable Recent Activity message associated with the operation.
func (fileSyncApplication *App) notifyArchiveChange(currentStatusMessage string) {
	// Emit updates only when the app has a runtime context.
	if fileSyncApplication.wailsRuntimeContext == nil {
		return
	}

	// Always refresh the archive panel when archive state changes.
	runtime.EventsEmit(fileSyncApplication.wailsRuntimeContext, "archive-change")

	// An empty message means refresh-only and should not create a Recent Activity entry.
	if currentStatusMessage != "" {
		runtime.EventsEmit(fileSyncApplication.wailsRuntimeContext, "file-change", currentStatusMessage)
	}
}

// writeOrderedChunks writes chunk_0, chunk_1, ... into the output file
// and returns the total size and the SHA-256 of everything written.
//
// Chunk filenames are parsed and sorted numerically so chunk_10 never sorts before chunk_2.
// The function also rejects numbering gaps and calculates the whole-file SHA-256 while writing.
func writeOrderedChunks(archiveChunkFolder string, orderedChunksOutput io.Writer) (int64, string, error) {
	// Read the cache directory once before selecting valid chunk_N.chunk entries.
	archiveFolderEntries, folderReadError := os.ReadDir(archiveChunkFolder)
	if folderReadError != nil {
		return 0, "", folderReadError
	}

	// Keep each parsed numeric index with its physical path for deterministic ordering.
	type cachedChunkFile struct {
		currentItemIndex  int
		candidateFilePath string
	}

	// Ignore unrelated files or directories rather than treating them as chunk payload.
	var archiveChunkFiles []cachedChunkFile
	for _, archiveFolderEntry := range archiveFolderEntries {
		archiveEntryName := archiveFolderEntry.Name()

		if archiveFolderEntry.IsDir() || !strings.HasPrefix(archiveEntryName, "chunk_") || !strings.HasSuffix(archiveEntryName, ".chunk") {
			continue
		}

		// Parse only the numeric portion between the chunk_ prefix and .chunk suffix.
		archiveChunkIndex, numberParseError := strconv.Atoi(strings.TrimSuffix(strings.TrimPrefix(archiveEntryName, "chunk_"), ".chunk"))
		if numberParseError != nil {
			continue
		}

		archiveChunkFiles = append(archiveChunkFiles, cachedChunkFile{archiveChunkIndex, filepath.Join(archiveChunkFolder, archiveEntryName)})
	}

	// Sort by numeric index before reconstruction.
	sort.Slice(archiveChunkFiles, func(orderedChunksFirst, orderedChunksSecond int) bool {
		return archiveChunkFiles[orderedChunksFirst].currentItemIndex < archiveChunkFiles[orderedChunksSecond].currentItemIndex
	})

	// MultiWriter sends the same bytes to the output and SHA-256 hasher in one pass.
	archiveContentHasher := sha256.New()
	multiWriterDestination := io.MultiWriter(orderedChunksOutput, archiveContentHasher)
	var archiveTotalSize int64

	// Enforce a contiguous 0..N-1 sequence while assembling the retained copy.
	for rangeIndexPosition, currentFileChunk := range archiveChunkFiles {
		// A gap in the numbering means a chunk is missing, so the copy would be wrong.
		if currentFileChunk.currentItemIndex != rangeIndexPosition {
			return 0, "", fmt.Errorf("chunk %d is missing", rangeIndexPosition)
		}

		// Read each chunk only after its expected position has been validated.
		archiveChunkData, readFileError := os.ReadFile(currentFileChunk.candidateFilePath)
		if readFileError != nil {
			return 0, "", readFileError
		}

		// Writing through destination simultaneously extends the output and fingerprint.
		orderedChunksWritten, operationWriteError := multiWriterDestination.Write(archiveChunkData)
		if operationWriteError != nil {
			return 0, "", operationWriteError
		}

		archiveTotalSize += int64(orderedChunksWritten)
	}

	// Return both the byte count and complete reconstructed SHA-256 to the archive caller.
	return archiveTotalSize, hex.EncodeToString(archiveContentHasher.Sum(nil)), nil
}

// copyHashFile copies a file and returns its size and SHA-256.
//
// The copy and fingerprint are produced from the same byte stream so the returned hash
// describes exactly what was written to archiveDestinationPath.
func copyHashFile(archiveSourcePath string, archiveDestinationPath string) (int64, string, error) {
	// Open the source before creating the copy and hashing its bytes.
	archiveSourceFile, operationOpenError := os.Open(archiveSourcePath)
	if operationOpenError != nil {
		return 0, "", operationOpenError
	}
	defer archiveSourceFile.Close()

	// Create or truncate the staged destination only after the source has opened successfully.
	archiveDestinationFile, operationCreateError := os.Create(archiveDestinationPath)
	if operationCreateError != nil {
		return 0, "", operationCreateError
	}

	// Hash the bytes at the same time they are copied to avoid a second full-file read.
	archiveContentHasher := sha256.New()
	archiveCopiedSize, streamCopyError := io.Copy(io.MultiWriter(archiveDestinationFile, archiveContentHasher), archiveSourceFile)

	// Close explicitly so final filesystem errors are observed before reporting success.
	resourceCloseError := archiveDestinationFile.Close()

	// Copy failure takes precedence because the destination is incomplete.
	if streamCopyError != nil {
		return 0, "", streamCopyError
	}

	// A close failure also means the staged copy cannot be trusted as complete.
	if resourceCloseError != nil {
		return 0, "", resourceCloseError
	}

	// Successful size and SHA-256 describe the exact copied payload.
	return archiveCopiedSize, hex.EncodeToString(archiveContentHasher.Sum(nil)), nil
}

// findUnusedPath returns folder/name, or adds a label and number until the name is free.
// Example: report.docx, report (restored).docx, report (restored 2).docx
//
// This helper is used for both archive filenames and restore destinations so existing
// user data is never overwritten simply because a name already exists.
func findUnusedPath(unusedPathFolder string, workspaceFileName string, visibleDisplayLabel ...string) string {
	// Prefer the original requested name whenever it is currently unused.
	unusedPathCandidate := filepath.Join(unusedPathFolder, workspaceFileName)
	if _, operationStatError := os.Stat(unusedPathCandidate); os.IsNotExist(operationStatError) {
		return unusedPathCandidate
	}

	// An optional label supports names such as "(restored)"; otherwise numeric suffixes are used.
	// Default label is just a number: "report (2).docx"
	archiveLabelText := ""
	if len(visibleDisplayLabel) > 0 {
		archiveLabelText = visibleDisplayLabel[0]
	}

	// Preserve the original extension while adding collision suffixes to the basename.
	unusedPathExtension := filepath.Ext(workspaceFileName)
	archiveBaseName := strings.TrimSuffix(workspaceFileName, unusedPathExtension)

	// Continue generating candidates until the filesystem reports an unused path.
	for unusedPathNumber := 1; ; unusedPathNumber++ {
		var archiveNameTag string

		switch {
		case archiveLabelText == "":
			archiveNameTag = fmt.Sprintf(" (%d)", unusedPathNumber+1)
		case unusedPathNumber == 1:
			archiveNameTag = archiveLabelText
		default:
			archiveNameTag = strings.TrimSuffix(archiveLabelText, ")") + fmt.Sprintf(" %d)", unusedPathNumber)
		}

		// Check each newly generated candidate before returning it.
		unusedPathCandidate = filepath.Join(unusedPathFolder, archiveBaseName+archiveNameTag+unusedPathExtension)
		if _, archiveStatError := os.Stat(unusedPathCandidate); os.IsNotExist(archiveStatError) {
			return unusedPathCandidate
		}
	}
}

// boolToInt stores a true/false value in SQLite.
// SQLite stores these archive flags as INTEGER values, so this helper keeps conversions consistent.
func boolToInt(currentFieldValue bool) int {
	// Map the boolean to the integer stored in SQLite.
	// SQLite uses 1 for true in these fields.
	if currentFieldValue {
		return 1
	}

	// False is stored as 0.
	return 0
}
