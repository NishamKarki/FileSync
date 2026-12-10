// Author: Santosh Tripathee
//
// Safe file-deletion archiving, SHA-256 integrity auditing, retention locking,
// non-overwriting workspace restoration, and automatic expiry cleanup.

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

const (
	// minimumRetentionDays enforces a 15-day lock floor on newly archived files.
	minimumRetentionDays = 15

	// archiveRetentionKey stores the user's auto-delete preference in app_settings.
	archiveRetentionKey = "archive_auto_delete_days"

	// defaultArchiveRetention disables automatic archive deletion by default.
	defaultArchiveRetention = "off"

	// archiveCheckDelay lets transient editor save-and-rename sequences settle.
	archiveCheckDelay = 1500 * time.Millisecond

	// archiveRemovalReason tags archives triggered by explicit UI deletion.
	archiveRemovalReason = "removed by user"

	archiveStatusOK       = "ok"
	archiveStatusChanged  = "changed"
	archiveStatusMissing  = "missing"
	archiveStatusRestored = "restored"
	archiveStatusDeleted  = "deleted"
)

var (
	archiveRetentionChoices = map[string]int{"off": 0, "15": 15, "30": 30, "45": 45}

	archiveTimerMutex    sync.Mutex
	pendingArchiveTimers = map[string]*time.Timer{}

	restoredPathsMutex    sync.Mutex
	recentlyRestoredPaths = map[string]bool{}

	suppressedArchiveMutex sync.Mutex
	suppressedArchivePaths = map[string]time.Time{}
)

// ArchivedFile describes an archived copy exposed to the Archive UI panel.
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

// ArchiveSettings stores the user-selected automatic expiry window.
type ArchiveSettings struct {
	AutoDeleteDays string `json:"autoDeleteDays"`
}

// ArchiveCheckSummary summarizes integrity scan counts across retained copies.
type ArchiveCheckSummary struct {
	Checked int `json:"checked"`
	OK      int `json:"ok"`
	Changed int `json:"changed"`
	Missing int `json:"missing"`
}

// boolToInt converts boolean flags to SQLite integer representation (1 or 0).
func boolToInt(flagValue bool) int {
	if flagValue {
		return 1
	}
	return 0
}

// normalizeArchiveKey cleans diskFilePath and lowercases it on Windows so
// timer and suppression maps treat equivalent paths identically.
func normalizeArchiveKey(diskFilePath string) string {
	cleanedKeyPath := filepath.Clean(diskFilePath)
	if goruntime.GOOS == "windows" {
		return strings.ToLower(cleanedKeyPath)
	}
	return cleanedKeyPath
}

// wasJustRestored consumes a one-shot restore marker so the watcher avoids
// emitting a duplicate "Created" activity line after RestoreArchivedFile.
func wasJustRestored(diskFilePath string) bool {
	restoredPathsMutex.Lock()
	defer restoredPathsMutex.Unlock()

	if recentlyRestoredPaths[diskFilePath] {
		delete(recentlyRestoredPaths, diskFilePath)
		return true
	}
	return false
}

// suppressPathArchiving marks diskFilePath suppressed for 15 seconds and stops
// any queued archive timers for the same normalized path.
func suppressPathArchiving(diskFilePath string) {
	normalizedKey := normalizeArchiveKey(diskFilePath)

	suppressedArchiveMutex.Lock()
	suppressedArchivePaths[normalizedKey] = time.Now().Add(15 * time.Second)
	suppressedArchiveMutex.Unlock()

	// Cancel pending delayed archive callbacks matching this path.
	archiveTimerMutex.Lock()
	for queuedPathKey, queuedTimerPtr := range pendingArchiveTimers {
		if normalizeArchiveKey(queuedPathKey) == normalizedKey {
			queuedTimerPtr.Stop()
			delete(pendingArchiveTimers, queuedPathKey)
		}
	}
	archiveTimerMutex.Unlock()
}

// isArchiveSuppressed reports whether diskFilePath currently falls within an
// active internal-operation suppression window, pruning expired entries lazily.
func isArchiveSuppressed(diskFilePath string) bool {
	normalizedKey := normalizeArchiveKey(diskFilePath)
	currentStamp := time.Now()

	suppressedArchiveMutex.Lock()
	defer suppressedArchiveMutex.Unlock()

	expiryStamp, entryExists := suppressedArchivePaths[normalizedKey]
	if !entryExists {
		return false
	}
	if currentStamp.After(expiryStamp) {
		delete(suppressedArchivePaths, normalizedKey)
		return false
	}
	return true
}

// createArchiveTables initializes archived_files, archive_events, and
// app_settings idempotently and migrates auto_delete if absent.
func createArchiveTables(sqliteDbConn *sql.DB) error {
	archivedFilesDdl := `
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

	archiveEventsDdl := `
	CREATE TABLE IF NOT EXISTS archive_events (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		archived_file_id INTEGER NOT NULL,
		event TEXT NOT NULL,
		details TEXT,
		device_id TEXT,
		created_at TEXT NOT NULL,
		FOREIGN KEY (archived_file_id) REFERENCES archived_files(id)
	);`

	appSettingsDdl := `
	CREATE TABLE IF NOT EXISTS app_settings (
		key TEXT PRIMARY KEY,
		value TEXT NOT NULL
	);`

	for _, ddlQueryStr := range []string{archivedFilesDdl, archiveEventsDdl, appSettingsDdl} {
		if ddlExecErr := executeTableCreation(sqliteDbConn, ddlQueryStr); ddlExecErr != nil {
			return ddlExecErr
		}
	}
	return ensureMetadataColumn(sqliteDbConn, "archived_files", "auto_delete", "INTEGER NOT NULL DEFAULT 0")
}

// archiveFolderPath returns the sibling Archive directory beside Synced Files.
func (syncAppHost *App) archiveFolderPath() string {
	return filepath.Join(filepath.Dir(syncAppHost.syncFolderPath), "Archive")
}

// localDeviceID returns this node's registered device ID or "" prior to pairing.
func (syncAppHost *App) localDeviceID() string {
	if syncAppHost.localDeviceRegistry == nil {
		return ""
	}
	return syncAppHost.localDeviceRegistry.Status().DeviceID
}

// getAppSetting reads settingKeyName from app_settings, returning fallbackValue
// if SQLite is uninitialized or the key is absent.
func (syncAppHost *App) getAppSetting(settingKeyName string, fallbackValue string) string {
	if syncAppHost.localMetadataDatabase == nil {
		return fallbackValue
	}
	var storedValStr string
	if syncAppHost.localMetadataDatabase.QueryRow("SELECT value FROM app_settings WHERE key = ?", settingKeyName).Scan(&storedValStr) != nil {
		return fallbackValue
	}
	return storedValStr
}

// notifyArchiveChange emits "archive-change" and optionally "file-change" when
// activityText is non-empty.
func (syncAppHost *App) notifyArchiveChange(activityText string) {
	if syncAppHost.wailsRuntimeContext == nil {
		return
	}
	runtime.EventsEmit(syncAppHost.wailsRuntimeContext, "archive-change")
	if activityText != "" {
		runtime.EventsEmit(syncAppHost.wailsRuntimeContext, "file-change", activityText)
	}
}

// clearArchivedMark clears archived_at on files when a previously archived
// filename reappears in Synced Files.
func (syncAppHost *App) clearArchivedMark(targetRelPath string) {
	if syncAppHost.localMetadataDatabase == nil {
		return
	}
	syncAppHost.localMetadataDatabase.Exec("UPDATE files SET archived_at = NULL WHERE id = ?", targetRelPath)
}

// logArchiveEvent inserts an archive_events audit row inside sqliteTxHandle.
func logArchiveEvent(sqliteTxHandle *sql.Tx, targetArchiveID int64, eventActionTag string, eventDetailText string, originDeviceID string) error {
	_, insertExecErr := sqliteTxHandle.Exec("INSERT INTO archive_events (archived_file_id, event, details, device_id, created_at) VALUES (?,?,?,?,?)",
		targetArchiveID, eventActionTag, eventDetailText, originDeviceID, time.Now().UTC().Format(time.RFC3339))
	return insertExecErr
}

// recordArchiveEvent writes a standalone archive_events audit row outside a transaction.
func (syncAppHost *App) recordArchiveEvent(targetArchiveID int64, eventActionTag string, eventDetailText string) {
	syncAppHost.localMetadataDatabase.Exec("INSERT INTO archive_events (archived_file_id, event, details, device_id, created_at) VALUES (?,?,?,?,?)",
		targetArchiveID, eventActionTag, eventDetailText, syncAppHost.localDeviceID(), time.Now().UTC().Format(time.RFC3339))
}

// updateArchiveStatus updates status on archived_files and appends an audit event.
func (syncAppHost *App) updateArchiveStatus(targetArchiveID int64, updatedStatusTag string, eventDetailText string) {
	syncAppHost.localMetadataDatabase.Exec("UPDATE archived_files SET status = ? WHERE id = ?", updatedStatusTag, targetArchiveID)
	syncAppHost.recordArchiveEvent(targetArchiveID, updatedStatusTag, eventDetailText)
}

// loadArchiveRow fetches physical path, names, fingerprint, status, and reason
// for targetArchiveID from archived_files.
func (syncAppHost *App) loadArchiveRow(targetArchiveID int64) (storedFilePath, rawFileName, trackedFileID, storedHexDigest, currentStateTag, archiveReasonTag string, rowLoadErr error) {
	if syncAppHost.localMetadataDatabase == nil {
		return "", "", "", "", "", "", fmt.Errorf("database is not ready")
	}
	rowLoadErr = syncAppHost.localMetadataDatabase.QueryRow("SELECT archive_path, file_name, file_id, content_hash, status, reason FROM archived_files WHERE id = ?",
		targetArchiveID).Scan(&storedFilePath, &rawFileName, &trackedFileID, &storedHexDigest, &currentStateTag, &archiveReasonTag)
	if rowLoadErr == sql.ErrNoRows {
		rowLoadErr = fmt.Errorf("archived file not found")
	}
	return
}

// scheduleArchiveCheck debounces rename/remove events for archiveCheckDelay
// and archives diskFilePath only if it remains absent under fileProcessingMutex.
func (syncAppHost *App) scheduleArchiveCheck(diskFilePath string, removalReasonStr string) {
	if isArchiveSuppressed(diskFilePath) {
		return
	}

	archiveTimerMutex.Lock()
	defer archiveTimerMutex.Unlock()

	// Coalesce repeated rename/delete notifications for the same path.
	if armedTimerPtr, timerExists := pendingArchiveTimers[diskFilePath]; timerExists {
		armedTimerPtr.Stop()
	}

	pendingArchiveTimers[diskFilePath] = time.AfterFunc(archiveCheckDelay, func() {
		archiveTimerMutex.Lock()
		delete(pendingArchiveTimers, diskFilePath)
		archiveTimerMutex.Unlock()

		if isArchiveSuppressed(diskFilePath) {
			return
		}

		// Confirm the file is still absent after acquiring fileProcessingMutex.
		syncAppHost.fileProcessingMutex.Lock()
		defer syncAppHost.fileProcessingMutex.Unlock()

		if _, lstatErr := os.Lstat(diskFilePath); !os.IsNotExist(lstatErr) {
			return
		}
		if archiveErr := syncAppHost.archiveRemovedFile(diskFilePath, removalReasonStr); archiveErr != nil {
			fmt.Println("Archive error:", archiveErr)
			syncAppHost.notifyArchiveChange("Removed: " + filepath.Base(diskFilePath) + " (couldn't archive)")
		}
	})
}

// archiveRemovedFile snapshots a live or deleted workspace file into Archive,
// hashes it with SHA-256, commits SQLite metadata, and cleans stale chunk caches.
func (syncAppHost *App) archiveRemovedFile(diskFilePath string, removalReasonStr string) error {
	captureLiveBytes := removalReasonStr == archiveRemovalReason
	if !captureLiveBytes && isArchiveSuppressed(diskFilePath) {
		return nil
	}
	if syncAppHost.localMetadataDatabase == nil {
		return fmt.Errorf("database is not ready")
	}

	// Derive and validate the workspace-relative file ID.
	baseFileName := filepath.Base(diskFilePath)
	relEntryPath, relCalcErr := filepath.Rel(syncAppHost.syncFolderPath, diskFilePath)
	if relCalcErr != nil {
		return relCalcErr
	}
	safeRelPath, pathValidErr := validateWorkspacePath(filepath.ToSlash(relEntryPath))
	if pathValidErr != nil {
		return pathValidErr
	}
	osRelPath := filepath.FromSlash(safeRelPath)

	// Look up the active version digest and skip duplicate watcher-triggered archives.
	var recordedVersionHash sql.NullString
	hashQueryErr := syncAppHost.localMetadataDatabase.QueryRow(`SELECT v.content_hash FROM files f
		JOIN file_versions v ON v.file_id = f.id AND v.version_number = f.current_version
		WHERE f.id = ? AND f.archived_at IS NULL ORDER BY v.id DESC LIMIT 1`, safeRelPath).Scan(&recordedVersionHash)
	switch {
	case hashQueryErr == sql.ErrNoRows:
		var priorArchivedAt sql.NullString
		syncAppHost.localMetadataDatabase.QueryRow("SELECT archived_at FROM files WHERE id = ?", safeRelPath).Scan(&priorArchivedAt)
		if priorArchivedAt.Valid && !captureLiveBytes {
			return nil
		}
	case hashQueryErr != nil:
		return fmt.Errorf("read recorded hash: %w", hashQueryErr)
	}

	if dirEnsureErr := os.MkdirAll(syncAppHost.archiveFolderPath(), 0755); dirEnsureErr != nil {
		return dirEnsureErr
	}

	perFileCacheDir := filepath.Join(syncAppHost.chunkStoragePath, osRelPath)
	rebuiltCopyPath := filepath.Join(syncAppHost.rebuiltOutputPath, osRelPath)

	// Stage archive payload in a temp file before publishing to Archive.
	stagedTempFile, tempCreateErr := os.CreateTemp(syncAppHost.archiveFolderPath(), "archiving-*")
	if tempCreateErr != nil {
		return tempCreateErr
	}
	stagedTempPath := stagedTempFile.Name()
	defer os.Remove(stagedTempPath)

	var archivedByteLen int64
	var archivedHexHash string
	if captureLiveBytes {
		if closeErr := stagedTempFile.Close(); closeErr != nil {
			return closeErr
		}
		var copyErr error
		archivedByteLen, archivedHexHash, copyErr = copyHashFile(diskFilePath, stagedTempPath)
		if copyErr != nil {
			return fmt.Errorf("copy %s to Archive: %w", safeRelPath, copyErr)
		}
	} else {
		var rebuildErr error
		archivedByteLen, archivedHexHash, rebuildErr = writeOrderedChunks(perFileCacheDir, stagedTempFile)
		if closeErr := stagedTempFile.Close(); closeErr != nil {
			return closeErr
		}
		if rebuildErr != nil {
			archivedByteLen, archivedHexHash, rebuildErr = copyHashFile(rebuiltCopyPath, stagedTempPath)
			if rebuildErr != nil {
				return fmt.Errorf("no stored copy of %s to archive: %w", safeRelPath, rebuildErr)
			}
		}
	}

	matchedRecordedVer := recordedVersionHash.Valid && recordedVersionHash.String == archivedHexHash
	archiveStampNow := time.Now()
	finalArchivePath := findUnusedPath(syncAppHost.archiveFolderPath(), archiveStampNow.Format("2006-01-02 15-04-05")+" "+baseFileName)
	if renameErr := os.Rename(stagedTempPath, finalArchivePath); renameErr != nil {
		return renameErr
	}
	os.Chmod(finalArchivePath, 0444)

	archiveCommitted := false
	defer func() {
		if !archiveCommitted {
			_ = os.Chmod(finalArchivePath, 0644)
			_ = os.Remove(finalArchivePath)
		}
	}()

	// Persist archived_files row, files.archived_at flag, and audit event atomically.
	originDeviceID := syncAppHost.localDeviceID()
	configuredAutoDays := archiveRetentionChoices[syncAppHost.getAppSetting(archiveRetentionKey, defaultArchiveRetention)]
	enforcedLockDays := max(configuredAutoDays, minimumRetentionDays)

	sqliteTxHandle, txBeginErr := syncAppHost.localMetadataDatabase.Begin()
	if txBeginErr != nil {
		return txBeginErr
	}
	defer sqliteTxHandle.Rollback()

	archivedAtUtcStr := archiveStampNow.UTC().Format(time.RFC3339)
	retainUntilUtcStr := archiveStampNow.Add(time.Duration(enforcedLockDays) * 24 * time.Hour).UTC().Format(time.RFC3339)
	insertExecRes, rowInsertErr := sqliteTxHandle.Exec(`INSERT INTO archived_files
		(file_id, file_name, archive_path, size, content_hash, matches_original, reason, device_id, archived_at, retain_until, status, auto_delete)
		VALUES (?,?,?,?,?,?,?,?,?,?,?,?)`,
		safeRelPath, baseFileName, finalArchivePath, archivedByteLen, archivedHexHash, boolToInt(matchedRecordedVer), removalReasonStr, originDeviceID, archivedAtUtcStr, retainUntilUtcStr, archiveStatusOK, boolToInt(configuredAutoDays > 0))
	if rowInsertErr != nil {
		return rowInsertErr
	}

	insertedRowID, _ := insertExecRes.LastInsertId()
	if _, markErr := sqliteTxHandle.Exec("UPDATE files SET archived_at = ? WHERE id = ?", archivedAtUtcStr, safeRelPath); markErr != nil {
		return markErr
	}

	auditDetailStr := "Verified against the recorded version"
	if !matchedRecordedVer {
		auditDetailStr = "Saved from the last stored copy"
		if captureLiveBytes {
			auditDetailStr = "Saved from the current workspace file"
		}
	}
	if eventErr := logArchiveEvent(sqliteTxHandle, insertedRowID, "archived", auditDetailStr, originDeviceID); eventErr != nil {
		return eventErr
	}
	if txCommitErr := sqliteTxHandle.Commit(); txCommitErr != nil {
		return txCommitErr
	}

	// Clean up obsolete local caches, watcher suppression, and chunk inventory.
	archiveCommitted = true
	os.RemoveAll(perFileCacheDir)
	if syncAppHost.cachedChunkIndex != nil {
		syncAppHost.cachedChunkIndex.RemoveDir(perFileCacheDir)
	}
	if syncAppHost.remoteFileHashes != nil {
		delete(syncAppHost.remoteFileHashes, filepath.Clean(diskFilePath))
	}
	os.Remove(rebuiltCopyPath)
	syncAppHost.scheduleInventoryUpdate()

	fmt.Println("ARCHIVED:", baseFileName, "->", finalArchivePath)
	if captureLiveBytes {
		return nil
	}
	if removalReasonStr == "deleted" {
		syncAppHost.notifyArchiveChange("Deleted: " + baseFileName + " (archived)")
	} else {
		syncAppHost.notifyArchiveChange("Renamed or moved: " + baseFileName + " (archived)")
	}
	return nil
}

// ArchiveSyncedFile archives a live workspace file and removes it from Synced Files
// only after verifying it was not modified during archival.
// Author: Rabindra Neupane
func (syncAppHost *App) ArchiveSyncedFile(targetRelPath string) error {
	cleanRelPath, pathValidErr := validateWorkspacePath(targetRelPath)
	if syncAppHost.syncFolderPath == "" || pathValidErr != nil {
		return fmt.Errorf("select a valid file name")
	}
	if _, localizeErr := filepath.Localize(cleanRelPath); localizeErr != nil {
		return fmt.Errorf("select a valid file name: %w", localizeErr)
	}

	syncAppHost.fileProcessingMutex.Lock()
	defer syncAppHost.fileProcessingMutex.Unlock()

	resolvedParentDir, parentCheckErr := archiveWorkspacePath(syncAppHost.syncFolderPath, filepath.ToSlash(filepath.Dir(cleanRelPath)))
	if parentCheckErr != nil {
		return parentCheckErr
	}
	diskFilePath := filepath.Join(resolvedParentDir, filepath.Base(cleanRelPath))

	initialStatInfo, initialStatErr := os.Lstat(diskFilePath)
	if initialStatErr != nil {
		if os.IsNotExist(initialStatErr) {
			return fmt.Errorf("%s is no longer in Synced Files", targetRelPath)
		}
		return initialStatErr
	}
	if !initialStatInfo.Mode().IsRegular() {
		return fmt.Errorf("%s is not a regular file", cleanRelPath)
	}

	// Create durable archive before deleting the live workspace copy.
	if archiveErr := syncAppHost.archiveRemovedFile(diskFilePath, archiveRemovalReason); archiveErr != nil {
		return archiveErr
	}

	// Abort deletion if another writer altered the file while archiving ran.
	afterStatInfo, afterStatErr := os.Lstat(diskFilePath)
	if afterStatErr != nil || !os.SameFile(initialStatInfo, afterStatInfo) || initialStatInfo.Size() != afterStatInfo.Size() || !initialStatInfo.ModTime().Equal(afterStatInfo.ModTime()) {
		syncAppHost.notifyArchiveChange("")
		return fmt.Errorf("%s was archived but changed before removal; check the workspace copy", cleanRelPath)
	}

	suppressPathArchiving(diskFilePath)
	if removeErr := os.Remove(diskFilePath); removeErr != nil && !os.IsNotExist(removeErr) {
		syncAppHost.notifyArchiveChange("")
		return fmt.Errorf("file was archived but could not be removed: %w", removeErr)
	}

	syncAppHost.notifyArchiveChange("Deleted: " + cleanRelPath + " (archived)")
	syncAppHost.emitSystemLog("info", "Archive", "Archived "+targetRelPath+" before removing it from the workspace")
	return nil
}

// GetArchivedFiles returns active restorable archive entries ordered newest-first.
func (syncAppHost *App) GetArchivedFiles() ([]ArchivedFile, error) {
	if syncAppHost.localMetadataDatabase == nil {
		return nil, fmt.Errorf("database is not ready")
	}

	archiveRows, rowQueryErr := syncAppHost.localMetadataDatabase.Query(`SELECT id, file_id, file_name, size, reason, COALESCE(device_id, ''),
		archived_at, retain_until, status, matches_original, auto_delete
		FROM archived_files WHERE status IN (?, ?, ?) ORDER BY archived_at DESC`,
		archiveStatusOK, archiveStatusChanged, archiveStatusMissing)
	if rowQueryErr != nil {
		return nil, rowQueryErr
	}
	defer archiveRows.Close()

	archivedItemList := []ArchivedFile{}
	currentTimeStamp := time.Now()
	for archiveRows.Next() {
		var dtoItem ArchivedFile
		var matchesFlagInt, autoDeleteFlagInt int
		if scanErr := archiveRows.Scan(&dtoItem.ID, &dtoItem.OriginalPath, &dtoItem.FileName, &dtoItem.SizeBytes,
			&dtoItem.Reason, &dtoItem.DeviceID, &dtoItem.ArchivedAt, &dtoItem.RetainUntil,
			&dtoItem.Status, &matchesFlagInt, &autoDeleteFlagInt); scanErr != nil {
			return nil, scanErr
		}

		dtoItem.MatchesOriginal = matchesFlagInt == 1
		dtoItem.AutoDelete = autoDeleteFlagInt == 1
		retainStamp, _ := time.Parse(time.RFC3339, dtoItem.RetainUntil)
		if hoursRemaining := retainStamp.Sub(currentTimeStamp).Hours(); hoursRemaining > 0 {
			dtoItem.DaysUntilUnlock = int(math.Ceil(hoursRemaining / 24))
		}
		dtoItem.CanDeletePermanently = dtoItem.DaysUntilUnlock == 0
		archivedItemList = append(archivedItemList, dtoItem)
	}
	return archivedItemList, archiveRows.Err()
}

// RestoreArchivedFile verifies SHA-256 integrity, stages the retained payload,
// and installs it into Synced Files without overwriting existing files.
func (syncAppHost *App) RestoreArchivedFile(targetArchiveID int64) (string, error) {
	storedFilePath, _, trackedFileID, storedHexDigest, currentStateTag, archiveReasonTag, rowLoadErr := syncAppHost.loadArchiveRow(targetArchiveID)
	if rowLoadErr != nil {
		return "", rowLoadErr
	}
	if currentStateTag != archiveStatusOK {
		return "", fmt.Errorf("this copy is %s, so it can't be restored safely", currentStateTag)
	}
	if archiveReasonTag == folderArchiveReason {
		return syncAppHost.restoreFolderArchive(targetArchiveID, storedFilePath, trackedFileID, storedHexDigest)
	}

	// Validate original workspace path and verify every parent directory component.
	safeRelPath, pathValidErr := validateWorkspacePath(trackedFileID)
	if pathValidErr != nil {
		return "", pathValidErr
	}
	resolvedParentDir, parentCheckErr := archiveWorkspacePath(syncAppHost.syncFolderPath, filepath.ToSlash(filepath.Dir(safeRelPath)))
	if parentCheckErr != nil {
		return "", parentCheckErr
	}

	// Re-verify the archived copy's SHA-256 right before staging the restore.
	diskHexDigest, diskHashErr := hashStoredFile(storedFilePath)
	if diskHashErr != nil || diskHexDigest != storedHexDigest {
		syncAppHost.updateArchiveStatus(targetArchiveID, archiveStatusChanged, "Copy changed before restore")
		return "", fmt.Errorf("the archived copy no longer matches its fingerprint, so it was not restored")
	}

	if mkdirErr := os.MkdirAll(resolvedParentDir, 0755); mkdirErr != nil {
		return "", mkdirErr
	}
	destRestorePath := findUnusedPath(resolvedParentDir, filepath.Base(safeRelPath), " (restored)")
	restoredRelPath, relCalcErr := filepath.Rel(syncAppHost.syncFolderPath, destRestorePath)
	if relCalcErr != nil {
		return "", relCalcErr
	}
	restoredRelName := filepath.ToSlash(restoredRelPath)

	// Stage outside Synced Files so fsnotify only observes the completed rename.
	stagingCopyPath := filepath.Join(syncAppHost.archiveFolderPath(), "restoring-"+strconv.FormatInt(targetArchiveID, 10))
	if _, _, copyHashErr := copyHashFile(storedFilePath, stagingCopyPath); copyHashErr != nil {
		os.Remove(stagingCopyPath)
		return "", copyHashErr
	}
	os.Chmod(stagingCopyPath, 0644)

	restoredPathsMutex.Lock()
	recentlyRestoredPaths[destRestorePath] = true
	restoredPathsMutex.Unlock()

	if renameErr := os.Rename(stagingCopyPath, destRestorePath); renameErr != nil {
		wasJustRestored(destRestorePath)
		os.Remove(stagingCopyPath)
		return "", renameErr
	}

	// Retire the consumed archive payload and update SQLite/UI state.
	os.Chmod(storedFilePath, 0644)
	os.Remove(storedFilePath)
	syncAppHost.localMetadataDatabase.Exec("UPDATE archived_files SET status = ?, restored_as = ?, finished_at = ? WHERE id = ?",
		archiveStatusRestored, restoredRelName, time.Now().UTC().Format(time.RFC3339), targetArchiveID)

	if restoredRelName == safeRelPath {
		syncAppHost.clearArchivedMark(safeRelPath)
	}
	syncAppHost.recordArchiveEvent(targetArchiveID, "restored", "Restored as "+restoredRelName)
	syncAppHost.notifyArchiveChange("Restored: " + restoredRelName)
	syncAppHost.emitSystemLog("info", "Archive", "Restored "+restoredRelName+" to Synced Files")
	return restoredRelName, nil
}

// DeleteArchivedFilePermanently deletes an unlocked archive copy on disk
// while retaining its SQLite record and audit history.
func (syncAppHost *App) DeleteArchivedFilePermanently(targetArchiveID int64) error {
	storedFilePath, rawFileName, _, _, currentStateTag, _, rowLoadErr := syncAppHost.loadArchiveRow(targetArchiveID)
	if rowLoadErr != nil {
		return rowLoadErr
	}
	if currentStateTag == archiveStatusRestored || currentStateTag == archiveStatusDeleted {
		return fmt.Errorf("this copy was already %s", currentStateTag)
	}

	var retainUntilText string
	syncAppHost.localMetadataDatabase.QueryRow("SELECT retain_until FROM archived_files WHERE id = ?", targetArchiveID).Scan(&retainUntilText)
	retainStamp, _ := time.Parse(time.RFC3339, retainUntilText)
	if time.Now().Before(retainStamp) {
		return fmt.Errorf("%s is locked until %s", rawFileName, retainStamp.Local().Format("Jan 2, 2006"))
	}
	return syncAppHost.removeArchivedCopy(targetArchiveID, storedFilePath, rawFileName, "deleted", "Deleted by the user after the lock ended")
}

// removeArchivedCopy deletes storedFilePath and marks targetArchiveID deleted.
func (syncAppHost *App) removeArchivedCopy(targetArchiveID int64, storedFilePath string, rawFileName string, eventActionTag string, eventDetailText string) error {
	os.Chmod(storedFilePath, 0644)
	if removeErr := os.Remove(storedFilePath); removeErr != nil && !os.IsNotExist(removeErr) {
		return removeErr
	}

	syncAppHost.localMetadataDatabase.Exec("UPDATE archived_files SET status = ?, finished_at = ? WHERE id = ?",
		archiveStatusDeleted, time.Now().UTC().Format(time.RFC3339), targetArchiveID)
	syncAppHost.recordArchiveEvent(targetArchiveID, eventActionTag, eventDetailText)
	syncAppHost.notifyArchiveChange("Permanently deleted: " + rawFileName)
	syncAppHost.emitSystemLog("warn", "Archive", "Permanently deleted archived file "+rawFileName)
	return nil
}

// GetArchiveSettings returns the current auto-delete retention setting.
func (syncAppHost *App) GetArchiveSettings() ArchiveSettings {
	return ArchiveSettings{AutoDeleteDays: syncAppHost.getAppSetting(archiveRetentionKey, defaultArchiveRetention)}
}

// SaveArchiveSettings updates the auto-delete preference and extends existing
// deadlines when lengthened without ever shortening already-promised locks.
func (syncAppHost *App) SaveArchiveSettings(autoDeleteDays string) error {
	selectedDaysVal, validChoice := archiveRetentionChoices[autoDeleteDays]
	if !validChoice {
		return fmt.Errorf("unknown archive setting %q", autoDeleteDays)
	}
	if syncAppHost.localMetadataDatabase == nil {
		return fmt.Errorf("database is not ready")
	}

	if _, upsertErr := syncAppHost.localMetadataDatabase.Exec(`INSERT INTO app_settings (key, value) VALUES (?, ?)
		ON CONFLICT(key) DO UPDATE SET value = excluded.value`, archiveRetentionKey, autoDeleteDays); upsertErr != nil {
		return upsertErr
	}

	if selectedDaysVal == 0 {
		syncAppHost.localMetadataDatabase.Exec("UPDATE archived_files SET auto_delete = 0 WHERE status IN (?, ?, ?)",
			archiveStatusOK, archiveStatusChanged, archiveStatusMissing)
	} else {
		activeRows, rowQueryErr := syncAppHost.localMetadataDatabase.Query("SELECT id, archived_at, retain_until FROM archived_files WHERE auto_delete = 1 AND status IN (?, ?, ?)",
			archiveStatusOK, archiveStatusChanged, archiveStatusMissing)
		if rowQueryErr != nil {
			return rowQueryErr
		}

		type retentionExtendRow struct {
			rowIDVal         int64
			extendedUntilStr string
		}
		var pendingUpdates []retentionExtendRow
		for activeRows.Next() {
			var rowIDVal int64
			var archivedAtStr, retainUntilStr string
			if activeRows.Scan(&rowIDVal, &archivedAtStr, &retainUntilStr) != nil {
				continue
			}
			archivedStamp, _ := time.Parse(time.RFC3339, archivedAtStr)
			prevRetainStamp, _ := time.Parse(time.RFC3339, retainUntilStr)
			if newRetainStamp := archivedStamp.Add(time.Duration(selectedDaysVal) * 24 * time.Hour); newRetainStamp.After(prevRetainStamp) {
				pendingUpdates = append(pendingUpdates, retentionExtendRow{rowIDVal, newRetainStamp.UTC().Format(time.RFC3339)})
			}
		}
		if iterErr := activeRows.Err(); iterErr != nil {
			activeRows.Close()
			return iterErr
		}
		activeRows.Close()

		for _, updateItem := range pendingUpdates {
			syncAppHost.localMetadataDatabase.Exec("UPDATE archived_files SET retain_until = ? WHERE id = ?", updateItem.extendedUntilStr, updateItem.rowIDVal)
		}
	}

	syncAppHost.notifyArchiveChange("")
	return nil
}

// purgeExpiredArchives removes auto-delete archive copies whose retain_until
// UTC deadline has elapsed.
func (syncAppHost *App) purgeExpiredArchives() {
	if syncAppHost.localMetadataDatabase == nil {
		return
	}
	expiredRows, rowQueryErr := syncAppHost.localMetadataDatabase.Query(`SELECT id, archive_path, file_name FROM archived_files
		WHERE auto_delete = 1 AND status IN (?, ?, ?) AND retain_until <= ?`,
		archiveStatusOK, archiveStatusChanged, archiveStatusMissing, time.Now().UTC().Format(time.RFC3339))
	if rowQueryErr != nil {
		fmt.Println("Archive cleanup error:", rowQueryErr)
		return
	}

	type expiredEntrySpec struct {
		rowIDVal        int64
		storedPathVal   string
		displayNameVal  string
	}
	var expiredList []expiredEntrySpec
	for expiredRows.Next() {
		var rowItem expiredEntrySpec
		if expiredRows.Scan(&rowItem.rowIDVal, &rowItem.storedPathVal, &rowItem.displayNameVal) == nil {
			expiredList = append(expiredList, rowItem)
		}
	}
	if iterErr := expiredRows.Err(); iterErr != nil {
		fmt.Println("Archive cleanup error:", iterErr)
		expiredRows.Close()
		return
	}
	expiredRows.Close()

	for _, expiredItem := range expiredList {
		syncAppHost.removeArchivedCopy(expiredItem.rowIDVal, expiredItem.storedPathVal, expiredItem.displayNameVal, "auto-deleted", "Deleted automatically after the archive period")
	}
}

// runArchiveMaintenance performs integrity verification and expired-copy
// cleanup shortly after startup and hourly thereafter until stopChanSignal closes.
func (syncAppHost *App) runArchiveMaintenance(stopChanSignal <-chan struct{}) {
	select {
	case <-time.After(5 * time.Second):
	case <-stopChanSignal:
		return
	}

	hourlyCheckTicker := time.NewTicker(time.Hour)
	defer hourlyCheckTicker.Stop()

	for {
		if _, checkErr := syncAppHost.CheckArchive(); checkErr != nil {
			fmt.Println("Archive check error:", checkErr)
		}
		syncAppHost.purgeExpiredArchives()

		select {
		case <-hourlyCheckTicker.C:
		case <-stopChanSignal:
			return
		}
	}
}

// CheckArchive re-hashes all active archive payloads on disk and updates any
// changed or missing status transitions in SQLite.
func (syncAppHost *App) CheckArchive() (ArchiveCheckSummary, error) {
	scanSummary := ArchiveCheckSummary{}
	if syncAppHost.localMetadataDatabase == nil {
		return scanSummary, fmt.Errorf("database is not ready")
	}

	type auditTargetRow struct {
		rowIDVal        int64
		storedPathVal   string
		expectedHashVal string
		priorStatusVal  string
	}
	auditRows, rowQueryErr := syncAppHost.localMetadataDatabase.Query("SELECT id, archive_path, content_hash, status FROM archived_files WHERE status IN (?, ?, ?)",
		archiveStatusOK, archiveStatusChanged, archiveStatusMissing)
	if rowQueryErr != nil {
		return scanSummary, rowQueryErr
	}

	var targetRowSlice []auditTargetRow
	for auditRows.Next() {
		var rowItem auditTargetRow
		if auditRows.Scan(&rowItem.rowIDVal, &rowItem.storedPathVal, &rowItem.expectedHashVal, &rowItem.priorStatusVal) == nil {
			targetRowSlice = append(targetRowSlice, rowItem)
		}
	}
	if iterErr := auditRows.Err(); iterErr != nil {
		auditRows.Close()
		return scanSummary, iterErr
	}
	auditRows.Close()

	for _, rowItem := range targetRowSlice {
		nextStatusTag := archiveStatusOK
		actualHexDigest, diskHashErr := hashStoredFile(rowItem.storedPathVal)
		if os.IsNotExist(diskHashErr) {
			nextStatusTag = archiveStatusMissing
		} else if diskHashErr != nil || actualHexDigest != rowItem.expectedHashVal {
			nextStatusTag = archiveStatusChanged
		}

		scanSummary.Checked++
		switch nextStatusTag {
		case archiveStatusOK:
			scanSummary.OK++
		case archiveStatusChanged:
			scanSummary.Changed++
		case archiveStatusMissing:
			scanSummary.Missing++
		}

		if nextStatusTag != rowItem.priorStatusVal {
			syncAppHost.updateArchiveStatus(rowItem.rowIDVal, nextStatusTag, "Integrity check: "+nextStatusTag)
		}
	}

	if scanSummary.Changed > 0 || scanSummary.Missing > 0 {
		syncAppHost.notifyArchiveChange(fmt.Sprintf("Archive check: %d changed, %d missing", scanSummary.Changed, scanSummary.Missing))
	}
	return scanSummary, nil
}

// writeOrderedChunks streams chunk_0..chunk_N in numeric order into outWriter
// while computing total bytes written and whole-file SHA-256.
func writeOrderedChunks(cacheFolderPath string, outWriter io.Writer) (int64, string, error) {
	dirEntryList, dirReadErr := os.ReadDir(cacheFolderPath)
	if dirReadErr != nil {
		return 0, "", dirReadErr
	}

	type indexedBlockFile struct {
		blockSeqIdx int
		diskPathStr string
	}
	var orderedBlockList []indexedBlockFile
	for _, dirEntryItem := range dirEntryList {
		entryNameStr := dirEntryItem.Name()
		if dirEntryItem.IsDir() || !strings.HasPrefix(entryNameStr, "chunk_") || !strings.HasSuffix(entryNameStr, ".chunk") {
			continue
		}
		parsedSeqIdx, intParseErr := strconv.Atoi(strings.TrimSuffix(strings.TrimPrefix(entryNameStr, "chunk_"), ".chunk"))
		if intParseErr != nil {
			continue
		}
		orderedBlockList = append(orderedBlockList, indexedBlockFile{parsedSeqIdx, filepath.Join(cacheFolderPath, entryNameStr)})
	}

	sort.Slice(orderedBlockList, func(leftIdx, rightIdx int) bool {
		return orderedBlockList[leftIdx].blockSeqIdx < orderedBlockList[rightIdx].blockSeqIdx
	})

	streamShaHasher := sha256.New()
	teeOutputWriter := io.MultiWriter(outWriter, streamShaHasher)
	var writtenByteTotal int64

	for expectedIdx, blockEntry := range orderedBlockList {
		if blockEntry.blockSeqIdx != expectedIdx {
			return 0, "", fmt.Errorf("chunk %d is missing", expectedIdx)
		}
		rawBlockData, fileReadErr := os.ReadFile(blockEntry.diskPathStr)
		if fileReadErr != nil {
			return 0, "", fileReadErr
		}
		bytesOutCount, writeErr := teeOutputWriter.Write(rawBlockData)
		if writeErr != nil {
			return 0, "", writeErr
		}
		writtenByteTotal += int64(bytesOutCount)
	}
	return writtenByteTotal, hex.EncodeToString(streamShaHasher.Sum(nil)), nil
}

// copyHashFile copies sourceFilePath to destFilePath while computing byte size
// and SHA-256 digest in a single streaming pass.
func copyHashFile(sourceFilePath string, destFilePath string) (int64, string, error) {
	srcReadHandle, srcOpenErr := os.Open(sourceFilePath)
	if srcOpenErr != nil {
		return 0, "", srcOpenErr
	}
	defer srcReadHandle.Close()

	dstWriteHandle, dstCreateErr := os.Create(destFilePath)
	if dstCreateErr != nil {
		return 0, "", dstCreateErr
	}

	streamShaHasher := sha256.New()
	copiedByteTotal, streamCopyErr := io.Copy(io.MultiWriter(dstWriteHandle, streamShaHasher), srcReadHandle)
	dstCloseErr := dstWriteHandle.Close()
	if streamCopyErr != nil {
		return 0, "", streamCopyErr
	}
	if dstCloseErr != nil {
		return 0, "", dstCloseErr
	}
	return copiedByteTotal, hex.EncodeToString(streamShaHasher.Sum(nil)), nil
}

// findUnusedPath returns a non-colliding path inside targetFolderDir,
// inserting optionalLabel or numbered suffixes before the file extension.
func findUnusedPath(targetFolderDir string, desiredBaseName string, optionalLabel ...string) string {
	candidatePath := filepath.Join(targetFolderDir, desiredBaseName)
	if _, statErr := os.Stat(candidatePath); os.IsNotExist(statErr) {
		return candidatePath
	}

	labelTextStr := ""
	if len(optionalLabel) > 0 {
		labelTextStr = optionalLabel[0]
	}

	nameExt := filepath.Ext(desiredBaseName)
	nameStem := strings.TrimSuffix(desiredBaseName, nameExt)
	for suffixNum := 1; ; suffixNum++ {
		var suffixTagStr string
		switch {
		case labelTextStr == "":
			suffixTagStr = fmt.Sprintf(" (%d)", suffixNum+1)
		case suffixNum == 1:
			suffixTagStr = labelTextStr
		default:
			suffixTagStr = strings.TrimSuffix(labelTextStr, ")") + fmt.Sprintf(" %d)", suffixNum)
		}

		candidatePath = filepath.Join(targetFolderDir, nameStem+suffixTagStr+nameExt)
		if _, statErr := os.Stat(candidatePath); os.IsNotExist(statErr) {
			return candidatePath
		}
	}
}
