// Author: Santosh triparted
// Archive for removed files.
// When a file is deleted, renamed or moved out of Synced Files, FileSync keeps
// an exact copy in the "Archive" folder instead of losing it. The copy is
// rebuilt from the stored chunks, checked against the SHA-256 hash in the
// database, and marked read-only. The database keeps the record of every
// archived file, and every archive action is written to archive_events.
// Archived files can be restored at any time. In Settings the user picks
// whether archived files are deleted automatically after 15, 30 or 45 days,
// or kept until they delete them (Off). Either way a copy is locked for at
// least 15 days before it can be deleted.

// Archive operations are deliberately separated from the live Synced Files workspace.
// Copies are staged and fingerprinted before database state is committed, and restore
// operations re-verify the stored SHA-256 before publishing data back to the workspace.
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
const minimumArchiveLockDays = 15

// Settings key and the choices offered in the Settings dropdown.
// "off" keeps archived files until the user deletes them.
const archiveAutoDeleteSettingKey = "archive_auto_delete_days"

// Keep automatic deletion off until the user chooses a retention period.
const archiveAutoDeleteDefault = "off"

// The map converts the Settings value into the retention period used by archive calculations.
var archiveAutoDeleteChoices = map[string]int{"off": 0, "15": 15, "30": 30, "45": 45}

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
	archiveTimerMutex sync.Mutex
	archiveTimers     = map[string]*time.Timer{}
)

// Files that Restore just put back. The file watcher skips its own "Created"
// line for these, so Recent Activity shows one "Restored" line instead of two.
// Restore markers are separate from archive suppression: they only suppress the duplicate
// watcher activity line generated when FileSync itself puts a file back.
var (
	restoredPathsMutex sync.Mutex
	restoredPaths      = map[string]bool{}
)

// wasJustRestored reports (once) whether this path was put back by Restore.
func wasJustRestored(filePath string) bool {
	// Consume the restore marker while holding the lock so only one watcher event uses it.
	// Protect the shared marker map from concurrent watcher and restore operations.
	restoredPathsMutex.Lock()
	defer restoredPathsMutex.Unlock()

	// A restore marker is intentionally one-shot: the first matching watcher event consumes it.
	if restoredPaths[filePath] {
		delete(restoredPaths, filePath)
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
func normalizeArchiveKey(filePath string) string {
	// Clean the path before normalizing its case on Windows.
	cleaned := filepath.Clean(filePath)

	if goruntime.GOOS == "windows" {
		return strings.ToLower(cleaned)
	}

	return cleaned
}

// suppressArchiveForPath cancels queued archive work for the path and its children.
func suppressArchiveForPath(filePath string) {
	// Use the same normalized key in both the suppression map and pending timer checks.
	key := normalizeArchiveKey(filePath)

	// Mark the path suppressed before touching timers so a concurrently firing callback can see it.
	suppressedArchiveMutex.Lock()
	suppressedArchivePaths[key] = time.Now().Add(15 * time.Second)
	suppressedArchiveMutex.Unlock()

	// Pending delayed archive work for this exact path is no longer valid after an internal move.
	archiveTimerMutex.Lock()

	// Stop pending archive timers for this path and its children.
	for timerPath, existingTimer := range archiveTimers {
		if normalizeArchiveKey(timerPath) == key {
			existingTimer.Stop()
			delete(archiveTimers, timerPath)
		}
	}

	// Release timer state only after every matching pending callback has been cancelled.
	archiveTimerMutex.Unlock()
}

// isArchiveSuppressed checks whether a workspace operation is handling this path.
func isArchiveSuppressed(filePath string) bool {
	// Normalize the key so this check uses the same path as the suppression entry.
	key := normalizeArchiveKey(filePath)
	now := time.Now()

	// Read and possibly expire the suppression entry atomically.
	suppressedArchiveMutex.Lock()
	defer suppressedArchiveMutex.Unlock()

	expiry, exists := suppressedArchivePaths[key]
	if !exists {
		return false
	}

	// Expired entries are removed lazily when the watcher next checks the path.
	if now.After(expiry) {
		delete(suppressedArchivePaths, key)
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
func createArchiveTables(database *sql.DB) error {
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
	for _, tableQuery := range []string{archivedFilesTable, archiveEventsTable, appSettingsTable} {
		if tableError := executeTableCreation(database, tableQuery); tableError != nil {
			return tableError
		}
	}

	// Older databases may predate the auto_delete flag, so add it without recreating the table.
	// Archives made before the Settings option was added get the new column.
	return addColumnIfMissing(database, "archived_files", "auto_delete", "INTEGER NOT NULL DEFAULT 0")
}

// archiveFolderPath is the Archive folder next to Synced Files.
// The archive directory sits beside the workspace so watcher logic never interprets retained
// copies as new files that should be synchronized.
func (fileSyncApp *App) archiveFolderPath() string {
	// Keep retained copies in a separate folder beside Synced Files.
	return filepath.Join(filepath.Dir(fileSyncApp.syncFolderPath), "Archive")
}

// localDeviceID retrieves the registered device ID or "" prior to pairing.
func (fileSyncApp *App) localDeviceID() string {
	// Before device registration completes there is no stable device identity to attach to events.
	if fileSyncApp.peerDeviceRegistry == nil {
		return ""
	}

	// Once paired, reuse the registry's current device ID for archive audit records.
	return fileSyncApp.peerDeviceRegistry.GetDeviceRegistrationState().LocalDeviceID
}

// scheduleArchiveCheck is called by the file watcher when a file is removed
// or renamed. It waits briefly, then archives the file only if it is really gone.
//
// The delayed check prevents normal editor save patterns from being mistaken for deletions.
// Only a path that remains absent after the delay and after acquiring fileProcessingMutex
// is handed to archiveRemovedFile.
func (fileSyncApp *App) scheduleArchiveCheck(filePath string, reason string) {
	// Internal move/restore operations can explicitly suppress archiving for this path.
	if isArchiveSuppressed(filePath) {
		return
	}

	// Serialize access to the per-path timer map before replacing an existing delay.
	archiveTimerMutex.Lock()
	defer archiveTimerMutex.Unlock()

	// Restarting the timer coalesces repeated rename/remove notifications for the same path.
	if existingTimer, timerExists := archiveTimers[filePath]; timerExists {
		existingTimer.Stop()
	}

	// Run the actual archive decision after the editor-friendly grace period.
	archiveTimers[filePath] = time.AfterFunc(archiveCheckDelay, func() {
		// Remove this timer from the registry as soon as its callback begins.
		archiveTimerMutex.Lock()
		delete(archiveTimers, filePath)
		archiveTimerMutex.Unlock()

		// Recheck suppression because an internal operation may have started during the delay.
		if isArchiveSuppressed(filePath) {
			return
		}

		// Serialize the final existence check and archive creation with other file-processing work.
		fileSyncApp.fileProcessingMutex.Lock()
		defer fileSyncApp.fileProcessingMutex.Unlock()

		// Recheck after taking the lock in case a save or restore put the file back.
		// If the path exists again, the event was transient and no archive should be created.
		if _, fileStatError := os.Lstat(filePath); !os.IsNotExist(fileStatError) {
			return
		}

		// At this point the path is still gone, so preserve its last known content if possible.
		if archiveError := fileSyncApp.archiveRemovedFile(filePath, reason); archiveError != nil {
			fmt.Println("Archive error:", archiveError)
			fileSyncApp.notifyArchiveChange("Removed: " + filepath.Base(filePath) + " (couldn't archive)")
		}
	})
}

// Record when a file was removed explicitly from the workspace.
const archiveRemovedByUser = "removed by user"

// archiveRemovedFile captures a removed file from Synced Files or reconstructs it from chunks.
//
// Explicit user removal is handled differently from watcher-detected deletion: when the user
// asks FileSync to archive a still-present file, the live workspace bytes are copied directly.
// Otherwise FileSync reconstructs the removed file from cached chunks, falling back to the
// reconstructed-file cache when necessary. The resulting copy is fingerprinted before the
// archive database transaction is committed.
func (fileSyncApp *App) archiveRemovedFile(filePath string, reason string) error {
	// A user-requested archive can read the still-present workspace file directly.
	captureLive := reason == archiveRemovedByUser

	// Watcher-triggered archive work must respect temporary suppression from internal moves.
	if !captureLive && isArchiveSuppressed(filePath) {
		return nil
	}

	// Archive metadata cannot be committed safely without the SQLite store.
	if fileSyncApp.syncMetadataDatabase == nil {
		return fmt.Errorf("database is not ready")
	}

	// Derive the stable workspace-relative identity used by files and archived_files.
	fileName := filepath.Base(filePath)
	relPath, relErr := filepath.Rel(fileSyncApp.syncFolderPath, filePath)
	if relErr != nil {
		return relErr
	}

	// Validate the relative path before using it to resolve chunk or reconstruction storage.
	relPath, relErr = validateSyncedRelativePath(filepath.ToSlash(relPath))
	if relErr != nil {
		return relErr
	}

	localRel := filepath.FromSlash(relPath)

	// Load the SHA-256 of the active recorded version so the archived bytes can be compared with it.
	var recordedHash sql.NullString
	hashErr := fileSyncApp.syncMetadataDatabase.QueryRow(`SELECT v.content_hash FROM files f
		JOIN file_versions v ON v.file_id = f.id AND v.version_number = f.current_version
		WHERE f.id = ? AND f.archived_at IS NULL ORDER BY v.id DESC LIMIT 1`, relPath).Scan(&recordedHash)

	switch {
	// No active version may mean the path was already archived by an earlier watcher event.
	case hashErr == sql.ErrNoRows:
		// Check the file row directly to avoid creating duplicate archive copies for one deletion.
		var archivedAt sql.NullString
		fileSyncApp.syncMetadataDatabase.QueryRow("SELECT archived_at FROM files WHERE id = ?", relPath).Scan(&archivedAt)

		if archivedAt.Valid && !captureLive {
			return nil
		}

	// Database errors other than a missing row are real failures and stop archival.
	case hashErr != nil:
		return fmt.Errorf("read recorded hash: %w", hashErr)
	}

	// Ensure the physical Archive directory exists before staging the retained copy.
	if err := os.MkdirAll(fileSyncApp.archiveFolderPath(), 0755); err != nil {
		return err
	}

	// Resolve both possible recovery sources for a watcher-detected removal.
	chunkDir := filepath.Join(fileSyncApp.chunkStoragePath, localRel)
	rebuiltPath := filepath.Join(fileSyncApp.reconstructedFilesPath, localRel)

	// Build the archive in a temporary file first so incomplete output is never published.
	stagedOut, err := os.CreateTemp(fileSyncApp.archiveFolderPath(), "archiving-*")
	if err != nil {
		return err
	}

	stagedPath := stagedOut.Name()
	defer os.Remove(stagedPath)

	// Size and SHA-256 are calculated while the retained bytes are produced.
	var copySize int64
	var copyHash string

	// For explicit removal, preserve the exact live workspace bytes before deleting anything.
	if captureLive {
		if closeErr := stagedOut.Close(); closeErr != nil {
			return closeErr
		}

		var copyErr error
		copySize, copyHash, copyErr = copyFileWithHash(filePath, stagedPath)
		if copyErr != nil {
			return fmt.Errorf("copy %s to Archive: %w", relPath, copyErr)
		}

		// For an already-missing file, rebuild from sequential cached chunks.
	} else {
		var rebuildErr error
		copySize, copyHash, rebuildErr = writeChunksInOrder(chunkDir, stagedOut)

		if closeErr := stagedOut.Close(); closeErr != nil {
			return closeErr
		}

		// If chunk reconstruction is unavailable, fall back to the last reconstructed whole-file copy.
		if rebuildErr != nil {
			copySize, copyHash, rebuildErr = copyFileWithHash(rebuiltPath, stagedPath)
			if rebuildErr != nil {
				return fmt.Errorf("no stored copy of %s to archive: %w", relPath, rebuildErr)
			}
		}
	}

	// Remember whether the retained bytes exactly match the current version recorded in SQLite.
	matchesOriginal := recordedHash.Valid && recordedHash.String == copyHash

	// Choose a collision-free archive filename while preserving a human-readable timestamp and name.
	archivedAt := time.Now()
	archivePath := chooseAvailableFilePath(fileSyncApp.archiveFolderPath(), archivedAt.Format("2006-01-02 15-04-05")+" "+fileName)

	// Publish the completed staged file into Archive with one rename.
	if renameErr := os.Rename(stagedPath, archivePath); renameErr != nil {
		return renameErr
	}

	// Mark retained content read-only to reduce accidental modification outside FileSync.
	os.Chmod(archivePath, 0444)

	// Until the database transaction succeeds, treat the newly published archive as provisional.
	saved := false
	defer func() {
		if !saved {
			_ = os.Chmod(archivePath, 0644)
			_ = os.Remove(archivePath)
		}
	}()

	// Compute the retention deadline from settings while always enforcing the minimum lock period.
	deviceID := fileSyncApp.localDeviceID()
	autoDeleteDays := archiveAutoDeleteChoices[fileSyncApp.getAppSetting(archiveAutoDeleteSettingKey, archiveAutoDeleteDefault)]
	lockDays := max(autoDeleteDays, minimumArchiveLockDays)

	// Persist the archive row, files marker, and audit event atomically.
	tx, err := fileSyncApp.syncMetadataDatabase.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	// Store UTC timestamps in the database so retention comparisons are consistent across locales.
	archivedAtText := archivedAt.UTC().Format(time.RFC3339)
	retainUntilText := archivedAt.Add(time.Duration(lockDays) * 24 * time.Hour).UTC().Format(time.RFC3339)

	// Record the physical copy, fingerprint, provenance, retention policy, and initial integrity status.
	res, err := tx.Exec(`INSERT INTO archived_files
		(file_id, file_name, archive_path, size, content_hash, matches_original, reason, device_id, archived_at, retain_until, status, auto_delete)
		VALUES (?,?,?,?,?,?,?,?,?,?,?,?)`,
		relPath, fileName, archivePath, copySize, copyHash, boolToInt(matchesOriginal), reason, deviceID, archivedAtText, retainUntilText, archiveStatusOK, boolToInt(autoDeleteDays > 0))
	if err != nil {
		return err
	}

	// The generated archive ID links this copy to its event history.
	archiveID, _ := res.LastInsertId()

	// Mark the live file record archived without deleting its historical version rows.
	if _, err := tx.Exec("UPDATE files SET archived_at = ? WHERE id = ?", archivedAtText, relPath); err != nil {
		return err
	}

	// Describe whether the archive exactly matched the database version or came from a fallback source.
	details := "Verified against the recorded version"
	if !matchesOriginal {
		details = "Saved from the last stored copy"
		if captureLive {
			details = "Saved from the current workspace file"
		}
	}

	// Keep the initial audit event in the same transaction as the archive metadata.
	if err := logArchiveEvent(tx, archiveID, "archived", details, deviceID); err != nil {
		return err
	}

	// Only after commit is the retained copy considered durable and safe to keep.
	if err := tx.Commit(); err != nil {
		return err
	}

	// Prevent the deferred cleanup from deleting the successfully committed archive.
	saved = true

	// The archived file no longer needs an active local chunk cache.
	os.RemoveAll(chunkDir)

	// Remove corresponding in-memory chunk locations so peers are not told stale paths exist.
	if fileSyncApp.cachedChunkFileIndex != nil {
		fileSyncApp.cachedChunkFileIndex.RemoveIndexedChunkDirectory(chunkDir)
	}

	// Clear any remote-apply watcher suppression associated with the removed workspace path.
	if fileSyncApp.remoteFileHashes != nil {
		delete(fileSyncApp.remoteFileHashes, filepath.Clean(filePath))
	}

	// Remove the old reconstructed helper copy and refresh distributed chunk availability.
	os.Remove(rebuiltPath)
	fileSyncApp.scheduleLocalChunkInventoryReport()

	// User-driven archive deletion reports through ArchiveSyncedFile after the workspace copy is removed.
	fmt.Println("ARCHIVED:", fileName, "->", archivePath)
	if captureLive {
		return nil
	}

	// Watcher-driven removals produce a user-facing activity message based on the event reason.
	if reason == "deleted" {
		fileSyncApp.notifyArchiveChange("Deleted: " + fileName + " (archived)")
	} else {
		fileSyncApp.notifyArchiveChange("Renamed or moved: " + fileName + " (archived)")
	}

	return nil
}

// Rabindra Neupane
// ArchiveSyncedFile preserves a verified copy before removing one file from Synced Files.
//
// This is the explicit UI-driven delete path. It archives first, verifies that the
// workspace file did not change while being copied, and only then removes the live file.
func (fileSyncApp *App) ArchiveSyncedFile(fileName string) error {
	// Validate the selected path and lock the workspace before reading the file.
	cleanPath, pathError := validateSyncedRelativePath(fileName)
	if fileSyncApp.syncFolderPath == "" || pathError != nil {
		return fmt.Errorf("select a valid file name")
	}

	// Localize the validated relative path before using it with host filesystem operations.
	if _, pathError := filepath.Localize(cleanPath); pathError != nil {
		return fmt.Errorf("select a valid file name: %w", pathError)
	}

	// Hold the shared processing lock across verification, archive creation, and final removal.
	fileSyncApp.fileProcessingMutex.Lock()
	defer fileSyncApp.fileProcessingMutex.Unlock()

	// Resolve and verify the parent directory beneath Synced Files before joining the basename.
	parent, parentError := archiveWorkspacePath(fileSyncApp.syncFolderPath, filepath.ToSlash(filepath.Dir(cleanPath)))
	if parentError != nil {
		return parentError
	}

	filePath := filepath.Join(parent, filepath.Base(cleanPath))

	// Confirm that the selected working file still exists before changing metadata.
	fileInfo, fileInfoError := os.Lstat(filePath)
	if fileInfoError != nil {
		if os.IsNotExist(fileInfoError) {
			return fmt.Errorf("%s is no longer in Synced Files", fileName)
		}
		return fileInfoError

		// Directories and special filesystem objects are not handled by this single-file archive path.
	} else if !fileInfo.Mode().IsRegular() {
		return fmt.Errorf("%s is not a regular file", cleanPath)
	}

	// Save the verified archive first so a failed archive never removes the working file.
	// archiveRemovedFile commits the durable archive before this function is allowed to delete the source.
	if archiveError := fileSyncApp.archiveRemovedFile(filePath, archiveRemovedByUser); archiveError != nil {
		return archiveError
	}

	// Keep the workspace file if another program changed it during archiving.
	// Compare file identity, size, and modification time with the original snapshot.
	currentInfo, statError := os.Lstat(filePath)
	if statError != nil || !os.SameFile(fileInfo, currentInfo) || fileInfo.Size() != currentInfo.Size() || !fileInfo.ModTime().Equal(currentInfo.ModTime()) {
		fileSyncApp.notifyArchiveChange("")
		return fmt.Errorf("%s was archived but changed before removal; check the workspace copy", cleanPath)
	}

	// Remove the workspace copy only after the archive transaction succeeded.
	// Suppress the watcher event caused by FileSync's own deletion so it does not archive twice.
	suppressArchiveForPath(filePath)
	if removeError := os.Remove(filePath); removeError != nil && !os.IsNotExist(removeError) {
		fileSyncApp.notifyArchiveChange("")
		return fmt.Errorf("file was archived but could not be removed: %w", removeError)
	}

	// Notify both the archive UI and system log only after the workspace removal succeeds.
	fileSyncApp.notifyArchiveChange("Deleted: " + cleanPath + " (archived)")
	fileSyncApp.emitSystemLog("info", "Archive", "Archived "+fileName+" before removing it from the workspace")
	return nil
}

// clearArchivedMark is called when a file shows up again under the same name,
// so its record counts as active again. Past archive copies are kept.
//
// Reappearing content becomes active again, but previous archive rows remain historical records.
func (fileSyncApp *App) clearArchivedMark(fileName string) {
	// Skip the update when the metadata database is unavailable.
	if fileSyncApp.syncMetadataDatabase == nil {
		return
	}

	// Only the active files row is cleared; archived_files history is intentionally preserved.
	fileSyncApp.syncMetadataDatabase.Exec("UPDATE files SET archived_at = NULL WHERE id = ?", fileName)
}

// GetArchivedFiles lists the archived copies that can still be restored.
//
// Restored and permanently deleted rows stay in SQLite for history but are excluded from
// the active archive list returned to the frontend.
func (fileSyncApp *App) GetArchivedFiles() ([]ArchivedFile, error) {
	if fileSyncApp.syncMetadataDatabase == nil {
		return nil, fmt.Errorf("database is not ready")
	}

	// Return only copies whose integrity state still matters for restore/delete actions.
	rows, queryError := fileSyncApp.syncMetadataDatabase.Query(`SELECT id, file_id, file_name, size, reason, COALESCE(device_id, ''),
		archived_at, retain_until, status, matches_original, auto_delete
		FROM archived_files WHERE status IN (?, ?, ?) ORDER BY archived_at DESC`,
		archiveStatusOK, archiveStatusChanged, archiveStatusMissing)
	if queryError != nil {
		return nil, queryError
	}
	defer rows.Close()

	// Build frontend DTOs while calculating retention information at read time.
	archivedFiles := []ArchivedFile{}
	now := time.Now()

	// Read each archived entry for the restore list.
	for rows.Next() {
		var archivedFile ArchivedFile
		var matchesOriginal, autoDelete int

		if scanError := rows.Scan(&archivedFile.ID, &archivedFile.OriginalPath, &archivedFile.FileName, &archivedFile.SizeBytes,
			&archivedFile.Reason, &archivedFile.DeviceID, &archivedFile.ArchivedAt, &archivedFile.RetainUntil,
			&archivedFile.Status, &matchesOriginal, &autoDelete); scanError != nil {
			return nil, scanError
		}

		// Convert SQLite integer flags back into frontend booleans.
		archivedFile.MatchesOriginal = matchesOriginal == 1
		archivedFile.AutoDelete = autoDelete == 1

		// Calculate remaining lock time from the saved UTC retention deadline.
		retainUntil, _ := time.Parse(time.RFC3339, archivedFile.RetainUntil)
		if hoursLeft := retainUntil.Sub(now).Hours(); hoursLeft > 0 {
			archivedFile.DaysUntilUnlock = int(math.Ceil(hoursLeft / 24))
		}

		// Permanent deletion becomes available only once the lock has fully expired.
		archivedFile.CanDeletePermanently = archivedFile.DaysUntilUnlock == 0
		archivedFiles = append(archivedFiles, archivedFile)
	}

	// rows.Err reports failures that occur during iteration after successful query creation.
	return archivedFiles, rows.Err()
}

// RestoreArchivedFile puts an archived copy back into Synced Files.
// It never overwrites a file: if the name is taken, it restores as
// "name (restored).ext". It returns the name the file was restored as.
//
// Restore is fail-safe: only an archive currently marked OK is eligible, its SHA-256 is
// checked again immediately before copying, the output is staged outside Synced Files, and
// a collision-free name is selected so existing workspace data is never overwritten.
func (fileSyncApp *App) RestoreArchivedFile(archiveID int64) (string, error) {
	// Load only the durable archive metadata needed to validate and route the restore.
	archivePath, _, fileID, storedHash, status, reason, loadError := fileSyncApp.loadArchiveRow(archiveID)
	if loadError != nil {
		return "", loadError
	}

	// Changed, missing, restored, or deleted archive records are not safe restore sources.
	if status != archiveStatusOK {
		return "", fmt.Errorf("this copy is %s, so it can't be restored safely", status)
	}

	// Restore a folder as one tree using its saved workspace path.
	// Folder archives use the ZIP/tree restore path rather than this single-file path.
	if reason == folderArchiveReason {
		return fileSyncApp.restoreFolderArchive(archiveID, archivePath, fileID, storedHash)
	}

	// Use the saved relative path so a nested file goes back into its original folder.
	// Validate the original relative path again before resolving a workspace destination.
	originalPath, pathError := validateSyncedRelativePath(fileID)
	if pathError != nil {
		return "", pathError
	}

	// Confirm every parent component is a real directory beneath the managed workspace.
	parent, parentError := archiveWorkspacePath(fileSyncApp.syncFolderPath, filepath.ToSlash(filepath.Dir(originalPath)))
	if parentError != nil {
		return "", parentError
	}

	// Check the copy one more time right before restoring it.
	// Re-hash the retained bytes immediately before restore to detect outside modification.
	currentHash, hashError := hashStoredFile(archivePath)
	if hashError != nil || currentHash != storedHash {
		// Persist the integrity failure so future UI attempts no longer present the copy as healthy.
		fileSyncApp.updateArchiveStatus(archiveID, archiveStatusChanged, "Copy changed before restore")
		return "", fmt.Errorf("the archived copy no longer matches its fingerprint, so it was not restored")
	}

	// Copy to a temporary file first, then move it in with one rename,
	// so the file watcher only sees the complete file.
	// Create the original parent hierarchy if it was removed after the file was archived.
	if folderError := os.MkdirAll(parent, 0755); folderError != nil {
		return "", folderError
	}

	// Never overwrite an existing workspace file; add a restored suffix when needed.
	restoredPath := chooseAvailableFilePath(parent, filepath.Base(originalPath), " (restored)")

	// Convert the actual chosen destination back to the relative name stored in archive history.
	restoredRelativePath, relativeError := filepath.Rel(fileSyncApp.syncFolderPath, restoredPath)
	if relativeError != nil {
		return "", relativeError
	}

	restoredName := filepath.ToSlash(restoredRelativePath)

	// Stage the restored bytes in Archive so the watcher never observes a partially copied file.
	temporaryPath := filepath.Join(fileSyncApp.archiveFolderPath(), "restoring-"+strconv.FormatInt(archiveID, 10))

	// Copy and hash in one pass before publishing the temporary file.
	if _, _, copyError := copyFileWithHash(archivePath, temporaryPath); copyError != nil {
		os.Remove(temporaryPath)
		return "", copyError
	}

	// Restored workspace files should be writable even though retained archive copies are read-only.
	os.Chmod(temporaryPath, 0644)

	// Mark the destination before rename so the watcher can suppress the duplicate Created activity line.
	restoredPathsMutex.Lock()
	restoredPaths[restoredPath] = true
	restoredPathsMutex.Unlock()

	// Move the staged copy into the workspace once it is ready.
	// Publish the complete staged copy with one rename into Synced Files.
	if renameError := os.Rename(temporaryPath, restoredPath); renameError != nil {
		wasJustRestored(restoredPath)
		os.Remove(temporaryPath)
		return "", renameError
	}

	// After successful publication, retire the retained archive payload but keep its database history.
	// The file is back in Synced Files, so the archive copy is no longer needed.
	os.Chmod(archivePath, 0644)
	os.Remove(archivePath)

	// Record where the copy was restored and when the archive lifecycle finished.
	fileSyncApp.syncMetadataDatabase.Exec("UPDATE archived_files SET status = ?, restored_as = ?, finished_at = ? WHERE id = ?",
		archiveStatusRestored, restoredName, time.Now().UTC().Format(time.RFC3339), archiveID)

	// If the original name was recovered exactly, reactivate that files row.
	if restoredName == originalPath {
		fileSyncApp.clearArchivedMark(originalPath)
	}

	// Add audit history and refresh both Archive and Recent Activity views.
	fileSyncApp.logArchiveEventNow(archiveID, "restored", "Restored as "+restoredName)
	fileSyncApp.notifyArchiveChange("Restored: " + restoredName)
	fileSyncApp.emitSystemLog("info", "Archive", "Restored "+restoredName+" to Synced Files")
	return restoredName, nil
}

// DeleteArchivedFilePermanently deletes an archived copy, but only after
// the retention period has ended. The database record is kept.
//
// Retention is enforced from the database deadline, not just from the current Settings value.
func (fileSyncApp *App) DeleteArchivedFilePermanently(archiveID int64) error {
	// Load the archive copy and its retention status before removing it.
	archivePath, fileName, _, _, status, _, loadError := fileSyncApp.loadArchiveRow(archiveID)
	if loadError != nil {
		return loadError
	}

	// Completed archive lifecycles cannot be deleted a second time.
	if status == archiveStatusRestored || status == archiveStatusDeleted {
		return fmt.Errorf("this copy was already %s", status)
	}

	// Load the saved unlock time for this exact archive copy.
	var retainUntilText string
	fileSyncApp.syncMetadataDatabase.QueryRow("SELECT retain_until FROM archived_files WHERE id = ?", archiveID).Scan(&retainUntilText)
	retainUntil, _ := time.Parse(time.RFC3339, retainUntilText)

	// Reject early deletion even if the user has since changed retention settings.
	if time.Now().Before(retainUntil) {
		return fmt.Errorf("%s is locked until %s", fileName, retainUntil.Local().Format("Jan 2, 2006"))
	}

	// Physical removal is delegated to the common delete-and-audit helper.
	return fileSyncApp.removeArchivedCopy(archiveID, archivePath, fileName, "deleted", "Deleted by the user after the lock ended")
}

// removeArchivedCopy deletes the copy on disk and marks the record as deleted.
// The database row and its history are kept.
//
// Physical bytes are removed, but the archived_files row and archive_events history remain
// so the UI and audit trail can show what happened to the copy.
func (fileSyncApp *App) removeArchivedCopy(archiveID int64, archivePath string, fileName string, event string, details string) error {
	// Restore write permission before removing the protected copy.
	// Archive copies are normally read-only, so restore write permission before removal.
	os.Chmod(archivePath, 0644)

	if removeError := os.Remove(archivePath); removeError != nil && !os.IsNotExist(removeError) {
		return removeError
	}

	// Mark the durable record finished after the on-disk payload is gone or already absent.
	fileSyncApp.syncMetadataDatabase.Exec("UPDATE archived_files SET status = ?, finished_at = ? WHERE id = ?",
		archiveStatusDeleted, time.Now().UTC().Format(time.RFC3339), archiveID)

	// Preserve the reason in history and notify the UI/system log.
	fileSyncApp.logArchiveEventNow(archiveID, event, details)
	fileSyncApp.notifyArchiveChange("Permanently deleted: " + fileName)
	fileSyncApp.emitSystemLog("warn", "Archive", "Permanently deleted archived file "+fileName)
	return nil
}

// GetArchiveSettings returns the auto-delete choice for the Settings window.
// The stored value is returned in the same string form used by the Settings dropdown.
func (fileSyncApp *App) GetArchiveSettings() ArchiveSettings {
	// Read the stored retention preference or fall back to its default.
	return ArchiveSettings{AutoDeleteDays: fileSyncApp.getAppSetting(archiveAutoDeleteSettingKey, archiveAutoDeleteDefault)}
}

// SaveArchiveSettings saves the auto-delete choice.
// A longer period (or Off) also applies to files already in the archive.
// A shorter period only applies to files archived from now on, so nothing
// is ever deleted earlier than the user was told.
//
// Increasing retention can extend existing auto-delete archives. Decreasing retention never
// shortens an already-promised deadline; the shorter value applies only to future archives.
func (fileSyncApp *App) SaveArchiveSettings(autoDeleteDays string) error {
	// Reject values outside the explicit Settings choices before touching persistent state.
	days, ok := archiveAutoDeleteChoices[autoDeleteDays]
	if !ok {
		return fmt.Errorf("unknown archive setting %q", autoDeleteDays)
	}

	if fileSyncApp.syncMetadataDatabase == nil {
		return fmt.Errorf("database is not ready")
	}

	// Upsert the local preference so it survives application restart.
	if _, err := fileSyncApp.syncMetadataDatabase.Exec(`INSERT INTO app_settings (key, value) VALUES (?, ?)
		ON CONFLICT(key) DO UPDATE SET value = excluded.value`, archiveAutoDeleteSettingKey, autoDeleteDays); err != nil {
		return err
	}

	// Turning auto-delete off immediately disables automatic removal for all active archive copies.
	if days == 0 {
		fileSyncApp.syncMetadataDatabase.Exec("UPDATE archived_files SET auto_delete = 0 WHERE status IN (?, ?, ?)",
			archiveStatusOK, archiveStatusChanged, archiveStatusMissing)
	} else {
		// When auto-delete remains enabled, inspect only copies already participating in that policy.
		rows, err := fileSyncApp.syncMetadataDatabase.Query("SELECT id, archived_at, retain_until FROM archived_files WHERE auto_delete = 1 AND status IN (?, ?, ?)",
			archiveStatusOK, archiveStatusChanged, archiveStatusMissing)
		if err != nil {
			return err
		}

		type retentionBump struct {
			rowID       int64
			retainUntil string
		}

		// Collect extensions first so the SELECT cursor can be closed before issuing UPDATE statements.
		var bumps []retentionBump
		for rows.Next() {
			var rowID int64
			var archivedStr, retainStr string

			if rows.Scan(&rowID, &archivedStr, &retainStr) != nil {
				continue
			}

			// Compare the newly requested deadline with the previously promised retain_until value.
			archivedAt, _ := time.Parse(time.RFC3339, archivedStr)
			prevUntil, _ := time.Parse(time.RFC3339, retainStr)

			// Only extend deadlines; never move an existing archive's deletion date earlier.
			if extended := archivedAt.Add(time.Duration(days) * 24 * time.Hour); extended.After(prevUntil) {
				bumps = append(bumps, retentionBump{rowID, extended.UTC().Format(time.RFC3339)})
			}
		}

		if iterErr := rows.Err(); iterErr != nil {
			rows.Close()
			return iterErr
		}

		rows.Close()

		// Apply the safe retention extensions after row iteration has completed.
		for _, item := range bumps {
			fileSyncApp.syncMetadataDatabase.Exec("UPDATE archived_files SET retain_until = ? WHERE id = ?", item.retainUntil, item.rowID)
		}
	}

	// Trigger a frontend refresh even though no Recent Activity message is required.
	fileSyncApp.notifyArchiveChange("")
	return nil
}

// cleanUpExpiredArchives purges archived copies past their auto-delete deadline.
//
// Automatic cleanup only targets rows explicitly marked auto_delete whose retain_until
// timestamp has already passed. Historical database rows remain after physical deletion.
func (fileSyncApp *App) cleanUpExpiredArchives() {
	if fileSyncApp.syncMetadataDatabase == nil {
		return
	}

	// Query eligible rows using UTC so the comparison matches stored retention timestamps.
	rows, err := fileSyncApp.syncMetadataDatabase.Query(`SELECT id, archive_path, file_name FROM archived_files
		WHERE auto_delete = 1 AND status IN (?, ?, ?) AND retain_until <= ?`,
		archiveStatusOK, archiveStatusChanged, archiveStatusMissing, time.Now().UTC().Format(time.RFC3339))
	if err != nil {
		fmt.Println("Archive cleanup error:", err)
		return
	}

	// Materialize the rows before deleting files so the query cursor does not stay open during updates.
	type staleArchive struct {
		rowID      int64
		path, name string
	}

	var stale []staleArchive

	// Ignore individual scan failures here but still detect iterator-level database errors afterward.
	for rows.Next() {
		var entry staleArchive
		if rows.Scan(&entry.rowID, &entry.path, &entry.name) == nil {
			stale = append(stale, entry)
		}
	}

	if iterErr := rows.Err(); iterErr != nil {
		fmt.Println("Archive cleanup error:", iterErr)
		rows.Close()
		return
	}

	rows.Close()

	// Reuse the same removal helper so auto-delete receives normal status, history, and UI updates.
	for _, entry := range stale {
		fileSyncApp.removeArchivedCopy(entry.rowID, entry.path, entry.name, "auto-deleted", "Deleted automatically after the archive period")
	}
}

// runArchiveMaintenance checks the archive and removes expired copies at
// startup and then every hour, until the app closes.
//
// Maintenance performs integrity checking before expiration cleanup on each cycle.
func (fileSyncApp *App) runArchiveMaintenance(stopSignal <-chan struct{}) {
	// Wait a moment so startup work, like device registration, finishes first.
	select {
	case <-time.After(5 * time.Second):
	case <-stopSignal:
		return
	}

	// After the startup pass, repeat the maintenance cycle once per hour.
	hourlyTicker := time.NewTicker(time.Hour)
	defer hourlyTicker.Stop()

	// Each loop checks archive health first, then applies any eligible auto-deletions.
	for {
		if _, archiveCheckError := fileSyncApp.CheckArchiveCopyIntegrity(); archiveCheckError != nil {
			fmt.Println("Archive check error:", archiveCheckError)
		}

		fileSyncApp.cleanUpExpiredArchives()

		// Sleep until the next scheduled pass, but exit immediately when application shutdown is signaled.
		select {
		case <-hourlyTicker.C:
		case <-stopSignal:
			return
		}
	}
}

// getAppSetting reads one saved setting, or returns the default.
// Settings reads are intentionally tolerant: unavailable or missing values fall back to
// the supplied default instead of preventing archive functionality.
func (fileSyncApp *App) getAppSetting(key string, defaultValue string) string {
	// Use the default if the settings database is unavailable.
	if fileSyncApp.syncMetadataDatabase == nil {
		return defaultValue
	}

	// A missing key and a database read failure both use the caller-provided safe default.
	var value string
	if fileSyncApp.syncMetadataDatabase.QueryRow("SELECT value FROM app_settings WHERE key = ?", key).Scan(&value) != nil {
		return defaultValue
	}

	// Return the persisted value exactly as stored for the Settings layer.
	return value
}

// CheckArchiveCopyIntegrity re-hashes every archived copy and reports whether it is
// unchanged, changed or missing. It runs at startup and from the archive panel.
//
// The scan compares each retained file's current SHA-256 with the fingerprint captured at
// archive time. Status transitions are logged only when the result changes, keeping history concise.
func (fileSyncApp *App) CheckArchiveCopyIntegrity() (ArchiveCheckSummary, error) {
	// Start with zero counts; the summary is populated from the current integrity pass.
	summary := ArchiveCheckSummary{}

	if fileSyncApp.syncMetadataDatabase == nil {
		return summary, fmt.Errorf("database is not ready")
	}

	// Materialize only the fields required for hashing and status comparison.
	type archiveRow struct {
		id                        int64
		archivePath, hash, status string
	}

	// Restored and deleted rows no longer have active archive payloads and are excluded.
	rows, queryError := fileSyncApp.syncMetadataDatabase.Query("SELECT id, archive_path, content_hash, status FROM archived_files WHERE status IN (?, ?, ?)",
		archiveStatusOK, archiveStatusChanged, archiveStatusMissing)
	if queryError != nil {
		return summary, queryError
	}

	// Read query results into memory before hashing files, avoiding a long-lived DB cursor.
	var archiveRows []archiveRow
	for rows.Next() {
		var row archiveRow
		if scanError := rows.Scan(&row.id, &row.archivePath, &row.hash, &row.status); scanError == nil {
			archiveRows = append(archiveRows, row)
		}
	}

	if rowIterationError := rows.Err(); rowIterationError != nil {
		rows.Close()
		return summary, rowIterationError
	}

	rows.Close()

	// Check every retained payload independently so one changed copy does not stop the scan.
	// Check the stored bytes for each archive entry.
	for _, row := range archiveRows {
		// Assume healthy until filesystem access or digest comparison proves otherwise.
		newStatus := archiveStatusOK
		currentHash, hashError := hashStoredFile(row.archivePath)

		// Missing is distinguished from changed because the UI presents different recovery information.
		if os.IsNotExist(hashError) {
			newStatus = archiveStatusMissing
		} else if hashError != nil || currentHash != row.hash {
			newStatus = archiveStatusChanged
		}

		// Count the result for the summary returned to the Archive panel.
		summary.Checked++
		switch newStatus {
		case archiveStatusOK:
			summary.OK++
		case archiveStatusChanged:
			summary.Changed++
		case archiveStatusMissing:
			summary.Missing++
		}

		// Persist only transitions; repeated hourly checks of an unchanged state should not spam history.
		// Only log when something changed, so the history stays readable.
		if newStatus != row.status {
			fileSyncApp.updateArchiveStatus(row.id, newStatus, "Integrity check: "+newStatus)
		}
	}

	// Surface a warning activity message only when the scan finds changed or missing content.
	if summary.Changed > 0 || summary.Missing > 0 {
		fileSyncApp.notifyArchiveChange(fmt.Sprintf("Archive check: %d changed, %d missing", summary.Changed, summary.Missing))
	}

	return summary, nil
}

// loadArchiveRow reads the fields needed to restore or delete a copy.
// Centralizing the lookup keeps restore and deletion paths consistent about which archive fields they trust.
func (fileSyncApp *App) loadArchiveRow(archiveID int64) (archivePath, fileName, fileID, contentHash, status, reason string, loadError error) {
	// Check for an open database before reading a saved archive entry.
	if fileSyncApp.syncMetadataDatabase == nil {
		return "", "", "", "", "", "", fmt.Errorf("database is not ready")
	}

	// Fetch the physical path, logical identity, fingerprint, lifecycle state, and reason in one query.
	loadError = fileSyncApp.syncMetadataDatabase.QueryRow("SELECT archive_path, file_name, file_id, content_hash, status, reason FROM archived_files WHERE id = ?",
		archiveID).Scan(&archivePath, &fileName, &fileID, &contentHash, &status, &reason)

	// Translate sql.ErrNoRows into a user-facing archive-specific error.
	if loadError == sql.ErrNoRows {
		loadError = fmt.Errorf("archived file not found")
	}

	return
}

// updateArchiveStatus saves a new integrity status and logs it.
// Status updates are paired with an event entry so integrity transitions remain visible in history.
func (fileSyncApp *App) updateArchiveStatus(archiveID int64, status string, details string) {
	// Save the new status and record why it changed.
	// Save the new state first, then append the corresponding audit event.
	fileSyncApp.syncMetadataDatabase.Exec("UPDATE archived_files SET status = ? WHERE id = ?", status, archiveID)
	fileSyncApp.logArchiveEventNow(archiveID, status, details)
}

// logArchiveEventNow writes one history row outside a transaction.
// This non-transactional helper is used after standalone archive actions have already completed.
func (fileSyncApp *App) logArchiveEventNow(archiveID int64, event string, details string) {
	// Record an archive event immediately for this device.
	// Attribute the event to this device and store a UTC timestamp for consistent ordering.
	fileSyncApp.syncMetadataDatabase.Exec("INSERT INTO archive_events (archived_file_id, event, details, device_id, created_at) VALUES (?,?,?,?,?)",
		archiveID, event, details, fileSyncApp.localDeviceID(), time.Now().UTC().Format(time.RFC3339))
}

// logArchiveEvent writes one history row inside an open transaction.
// Transactional archive creation uses this helper so metadata and its first audit event commit together.
func logArchiveEvent(databaseTransaction *sql.Tx, archiveID int64, event string, details string, deviceID string) error {
	// Add the event to the caller's transaction so it commits with the archive change.
	// Return the insert error to the caller so a failed audit row can roll back the surrounding transaction.
	_, insertError := databaseTransaction.Exec("INSERT INTO archive_events (archived_file_id, event, details, device_id, created_at) VALUES (?,?,?,?,?)",
		archiveID, event, details, deviceID, time.Now().UTC().Format(time.RFC3339))
	return insertError
}

// notifyArchiveChange tells the frontend to refresh the archive, and adds one
// line to Recent Activity when there is a message.
//
// archive-change tells the archive panel to reload. file-change is emitted only when there
// is a human-readable Recent Activity message associated with the operation.
func (fileSyncApp *App) notifyArchiveChange(message string) {
	// Emit updates only when the app has a runtime context.
	if fileSyncApp.desktopRuntimeContext == nil {
		return
	}

	// Always refresh the archive panel when archive state changes.
	runtime.EventsEmit(fileSyncApp.desktopRuntimeContext, "archive-change")

	// An empty message means refresh-only and should not create a Recent Activity entry.
	if message != "" {
		runtime.EventsEmit(fileSyncApp.desktopRuntimeContext, "file-change", message)
	}
}

// writeChunksInOrder writes chunk_0, chunk_1, ... into the output file
// and returns the total size and the SHA-256 of everything written.
//
// Chunk filenames are parsed and sorted numerically so chunk_10 never sorts before chunk_2.
// The function also rejects numbering gaps and calculates the whole-file SHA-256 while writing.
func writeChunksInOrder(chunkFolder string, output io.Writer) (int64, string, error) {
	// Read the cache directory once before selecting valid chunk_N.chunk entries.
	folderEntries, folderReadError := os.ReadDir(chunkFolder)
	if folderReadError != nil {
		return 0, "", folderReadError
	}

	// Keep each parsed numeric index with its physical path for deterministic ordering.
	type chunkFile struct {
		index int
		path  string
	}

	// Ignore unrelated files or directories rather than treating them as chunk payload.
	var chunkFiles []chunkFile
	for _, folderEntry := range folderEntries {
		entryName := folderEntry.Name()

		if folderEntry.IsDir() || !strings.HasPrefix(entryName, "chunk_") || !strings.HasSuffix(entryName, ".chunk") {
			continue
		}

		// Parse only the numeric portion between the chunk_ prefix and .chunk suffix.
		chunkIndex, conversionError := strconv.Atoi(strings.TrimSuffix(strings.TrimPrefix(entryName, "chunk_"), ".chunk"))
		if conversionError != nil {
			continue
		}

		chunkFiles = append(chunkFiles, chunkFile{chunkIndex, filepath.Join(chunkFolder, entryName)})
	}

	// Sort by numeric index before reconstruction.
	sort.Slice(chunkFiles, func(first, second int) bool { return chunkFiles[first].index < chunkFiles[second].index })

	// MultiWriter sends the same bytes to the output and SHA-256 hasher in one pass.
	contentHasher := sha256.New()
	destination := io.MultiWriter(output, contentHasher)
	var totalSize int64

	// Enforce a contiguous 0..N-1 sequence while assembling the retained copy.
	for position, chunk := range chunkFiles {
		// A gap in the numbering means a chunk is missing, so the copy would be wrong.
		if chunk.index != position {
			return 0, "", fmt.Errorf("chunk %d is missing", position)
		}

		// Read each chunk only after its expected position has been validated.
		chunkData, readError := os.ReadFile(chunk.path)
		if readError != nil {
			return 0, "", readError
		}

		// Writing through destination simultaneously extends the output and fingerprint.
		written, writeError := destination.Write(chunkData)
		if writeError != nil {
			return 0, "", writeError
		}

		totalSize += int64(written)
	}

	// Return both the byte count and complete reconstructed SHA-256 to the archive caller.
	return totalSize, hex.EncodeToString(contentHasher.Sum(nil)), nil
}

// copyFileWithHash copies a file and returns its size and SHA-256.
//
// The copy and fingerprint are produced from the same byte stream so the returned hash
// describes exactly what was written to destinationPath.
func copyFileWithHash(sourcePath string, destinationPath string) (int64, string, error) {
	// Open the source before creating the copy and hashing its bytes.
	sourceFile, openError := os.Open(sourcePath)
	if openError != nil {
		return 0, "", openError
	}
	defer sourceFile.Close()

	// Create or truncate the staged destination only after the source has opened successfully.
	destinationFile, createError := os.Create(destinationPath)
	if createError != nil {
		return 0, "", createError
	}

	// Hash the bytes at the same time they are copied to avoid a second full-file read.
	contentHasher := sha256.New()
	copiedSize, copyError := io.Copy(io.MultiWriter(destinationFile, contentHasher), sourceFile)

	// Close explicitly so final filesystem errors are observed before reporting success.
	closeError := destinationFile.Close()

	// Copy failure takes precedence because the destination is incomplete.
	if copyError != nil {
		return 0, "", copyError
	}

	// A close failure also means the staged copy cannot be trusted as complete.
	if closeError != nil {
		return 0, "", closeError
	}

	// Successful size and SHA-256 describe the exact copied payload.
	return copiedSize, hex.EncodeToString(contentHasher.Sum(nil)), nil
}

// chooseAvailableFilePath returns folder/name, or adds a label and number until the name is free.
// Example: report.docx, report (restored).docx, report (restored 2).docx
//
// This helper is used for both archive filenames and restore destinations so existing
// user data is never overwritten simply because a name already exists.
func chooseAvailableFilePath(folder string, fileName string, label ...string) string {
	// Prefer the original requested name whenever it is currently unused.
	candidate := filepath.Join(folder, fileName)
	if _, statError := os.Stat(candidate); os.IsNotExist(statError) {
		return candidate
	}

	// An optional label supports names such as "(restored)"; otherwise numeric suffixes are used.
	// Default label is just a number: "report (2).docx"
	labelText := ""
	if len(label) > 0 {
		labelText = label[0]
	}

	// Preserve the original extension while adding collision suffixes to the basename.
	extension := filepath.Ext(fileName)
	baseName := strings.TrimSuffix(fileName, extension)

	// Continue generating candidates until the filesystem reports an unused path.
	for number := 1; ; number++ {
		var nameTag string

		switch {
		case labelText == "":
			nameTag = fmt.Sprintf(" (%d)", number+1)
		case number == 1:
			nameTag = labelText
		default:
			nameTag = strings.TrimSuffix(labelText, ")") + fmt.Sprintf(" %d)", number)
		}

		// Check each newly generated candidate before returning it.
		candidate = filepath.Join(folder, baseName+nameTag+extension)
		if _, statError := os.Stat(candidate); os.IsNotExist(statError) {
			return candidate
		}
	}
}

// boolToInt stores a true/false value in SQLite.
// SQLite stores these archive flags as INTEGER values, so this helper keeps conversions consistent.
func boolToInt(value bool) int {
	// Map the boolean to the integer stored in SQLite.
	// SQLite uses 1 for true in these fields.
	if value {
		return 1
	}

	// False is stored as 0.
	return 0
}
