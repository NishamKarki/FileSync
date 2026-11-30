// Author: Santosh Tripathee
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
const minimumArchiveLockDays = 15

// Settings key and the choices offered in the Settings dropdown.
// "off" keeps archived files until the user deletes them.
const archiveAutoDeleteSettingKey = "archive_auto_delete_days"
// Keep automatic deletion off until the user chooses a retention period.
const archiveAutoDeleteDefault = "off"

var archiveAutoDeleteChoices = map[string]int{"off": 0, "15": 15, "30": 30, "45": 45}

// How long to wait after a delete or rename before archiving. Apps like Word
// save by renaming the old file and writing a new one with the same name, so
// we only archive if the file is still gone after this short wait.
const archiveCheckDelay = 1500 * time.Millisecond

// Integrity states of an archived copy.
const (
	// Allow the original copy to be restored after verification.
	archiveStatusOK       = "ok"       // copy is on disk and unchanged
	// Flag an archive copy whose bytes no longer match its saved hash.
	archiveStatusChanged  = "changed"  // copy was edited outside FileSync
	// Flag an entry whose archive payload can no longer be found.
	archiveStatusMissing  = "missing"  // copy was removed outside FileSync
	// Keep a record of copies that were restored to the workspace.
	archiveStatusRestored = "restored" // copy was put back into Synced Files
	// Keep a record of copies permanently removed after retention.
	archiveStatusDeleted  = "deleted"  // copy was deleted after the lock ended
)

// ArchivedFile is one row of the archive, as the frontend sees it.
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
type ArchiveCheckSummary struct {
	Checked int `json:"checked"`
	OK      int `json:"ok"`
	Changed int `json:"changed"`
	Missing int `json:"missing"`
}

// Pending archive timers, one per file path, so several events for the
// same file (rename and remove) only archive it once.
var (
	archiveTimerMutex sync.Mutex
	archiveTimers     = map[string]*time.Timer{}
)

// Files that Restore just put back. The file watcher skips its own "Created"
// line for these, so Recent Activity shows one "Restored" line instead of two.
var (
	restoredPathsMutex sync.Mutex
	restoredPaths      = map[string]bool{}
)

// wasJustRestored reports (once) whether this path was put back by Restore.
func wasJustRestored(filePath string) bool {
	// Consume the restore marker while holding the lock so only one watcher event uses it.
	restoredPathsMutex.Lock()
	defer restoredPathsMutex.Unlock()
	if restoredPaths[filePath] {
		delete(restoredPaths, filePath)
		return true
	}
	return false
}

// Paths moved internally inside Synced Files (e.g. dragged into a subfolder)
// should not be treated as deleted/archived by the file watcher.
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
	key := normalizeArchiveKey(filePath)
	suppressedArchiveMutex.Lock()
	suppressedArchivePaths[key] = time.Now().Add(15 * time.Second)
	suppressedArchiveMutex.Unlock()

	archiveTimerMutex.Lock()
	// Stop pending archive timers for this path and its children.
	for timerPath, existingTimer := range archiveTimers {
		if normalizeArchiveKey(timerPath) == key {
			existingTimer.Stop()
			delete(archiveTimers, timerPath)
		}
	}
	archiveTimerMutex.Unlock()
}

// isArchiveSuppressed checks whether a workspace operation is handling this path.
func isArchiveSuppressed(filePath string) bool {
	// Normalize the key so this check uses the same path as the suppression entry.
	key := normalizeArchiveKey(filePath)
	now := time.Now()
	suppressedArchiveMutex.Lock()
	defer suppressedArchiveMutex.Unlock()
	expiry, exists := suppressedArchivePaths[key]
	if !exists {
		return false
	}
	if now.After(expiry) {
		delete(suppressedArchivePaths, key)
		return false
	}
	return true
}

// createArchiveTables adds the archive tables next to the other FileSync tables.
func createArchiveTables(database *sql.DB) error {
	// archived_files: one row per archived copy, so a file deleted twice keeps both copies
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
	appSettingsTable := `
	CREATE TABLE IF NOT EXISTS app_settings (
		key TEXT PRIMARY KEY,
		value TEXT NOT NULL
	);`

	// Create the archive tables before opening the workspace.
	for _, tableQuery := range []string{archivedFilesTable, archiveEventsTable, appSettingsTable} {
		if tableError := executeTableCreation(database, tableQuery); tableError != nil {
			return tableError
		}
	}
	// Archives made before the Settings option was added get the new column.
	return addColumnIfMissing(database, "archived_files", "auto_delete", "INTEGER NOT NULL DEFAULT 0")
}

// archiveFolderPath is the Archive folder next to Synced Files.
func (app *App) archiveFolderPath() string {
	// Keep retained copies in a separate folder beside Synced Files.
	return filepath.Join(filepath.Dir(app.syncFolderPath), "Archive")
}

// localDeviceID returns this device's ID, or "" before registration.
func (app *App) localDeviceID() string {
	// Check whether a registry is available before reading the device ID.
	if app.deviceRegistry == nil {
		return ""
	}
	return app.deviceRegistry.Status().DeviceID
}

// scheduleArchiveCheck is called by the file watcher when a file is removed
// or renamed. It waits briefly, then archives the file only if it is really gone.
func (app *App) scheduleArchiveCheck(filePath string, reason string) {
	if isArchiveSuppressed(filePath) {
		return
	}
	archiveTimerMutex.Lock()
	defer archiveTimerMutex.Unlock()

	if existingTimer, timerExists := archiveTimers[filePath]; timerExists {
		existingTimer.Stop()
	}
	archiveTimers[filePath] = time.AfterFunc(archiveCheckDelay, func() {
		archiveTimerMutex.Lock()
		delete(archiveTimers, filePath)
		archiveTimerMutex.Unlock()

		if isArchiveSuppressed(filePath) {
			return
		}

		app.fileProcessingMutex.Lock()
		defer app.fileProcessingMutex.Unlock()
		// Recheck after taking the lock in case a save or restore put the file back.
		if _, fileStatError := os.Lstat(filePath); !os.IsNotExist(fileStatError) {
			return
		}
		if archiveError := app.archiveRemovedFile(filePath, reason); archiveError != nil {
			fmt.Println("Archive error:", archiveError)
			app.notifyArchiveChange("Removed: " + filepath.Base(filePath) + " (couldn't archive)")
		}
	})
}

// Record when a file was removed explicitly from the workspace.
const archiveRemovedByUser = "removed by user"

// archiveRemovedFile saves the live file for an explicit delete or rebuilds an already removed file.
func (app *App) archiveRemovedFile(filePath string, reason string) error {
	copyLiveFile := reason == archiveRemovedByUser
	if !copyLiveFile && isArchiveSuppressed(filePath) {
		return nil
	}
	if app.db == nil {
		return fmt.Errorf("database is not ready")
	}
	fileName := filepath.Base(filePath)
	relativePath, relativePathError := filepath.Rel(app.syncFolderPath, filePath)
	if relativePathError != nil {
		return relativePathError
	}
	// Use the full workspace-relative path for metadata and caches.
	relativePath, relativePathError = validateSyncedRelativePath(filepath.ToSlash(relativePath))
	if relativePathError != nil {
		return relativePathError
	}
	localRelativePath := filepath.FromSlash(relativePath)

	// Hash of the last version recorded for this file, used to verify the copy.
	var recordedHash sql.NullString
	hashQueryError := app.db.QueryRow(`SELECT v.content_hash FROM files f
		JOIN file_versions v ON v.file_id = f.id AND v.version_number = f.current_version
		WHERE f.id = ? AND f.archived_at IS NULL ORDER BY v.id DESC LIMIT 1`, relativePath).Scan(&recordedHash)
	if hashQueryError == sql.ErrNoRows {
		// Either never processed, or already archived by an earlier event.
		var archivedAt sql.NullString
		app.db.QueryRow("SELECT archived_at FROM files WHERE id = ?", relativePath).Scan(&archivedAt)
		if archivedAt.Valid && !copyLiveFile {
			return nil
		}
	} else if hashQueryError != nil {
		return fmt.Errorf("read recorded hash: %w", hashQueryError)
	}

	// Stage the archive copy before making it visible in Archive.
	if folderCreationError := os.MkdirAll(app.archiveFolderPath(), 0755); folderCreationError != nil {
		return folderCreationError
	}
	chunkFolder := filepath.Join(app.chunkStoragePath, localRelativePath)
	reconstructedPath := filepath.Join(app.reconstructedFilesPath, localRelativePath)
	temporaryFile, temporaryFileError := os.CreateTemp(app.archiveFolderPath(), "archiving-*")
	if temporaryFileError != nil {
		return temporaryFileError
	}
	temporaryPath := temporaryFile.Name()
	defer os.Remove(temporaryPath) // only matters if something below fails

	var copySize int64
	var copyHash string
	if copyLiveFile {
		// Copy the current workspace bytes, including edits the watcher has not processed.
		if closeError := temporaryFile.Close(); closeError != nil {
			return closeError
		}
		var copyError error
		copySize, copyHash, copyError = copyFileWithHash(filePath, temporaryPath)
		if copyError != nil {
			return fmt.Errorf("copy %s to Archive: %w", relativePath, copyError)
		}
	} else {
		var rebuildError error
		copySize, copyHash, rebuildError = writeChunksInOrder(chunkFolder, temporaryFile)
		if closeError := temporaryFile.Close(); closeError != nil {
			return closeError
		}
		if rebuildError != nil {
			// Check the reconstructed copy when the file was removed outside FileSync.
			copySize, copyHash, rebuildError = copyFileWithHash(reconstructedPath, temporaryPath)
			if rebuildError != nil {
				return fmt.Errorf("no stored copy of %s to archive: %w", relativePath, rebuildError)
			}
		}
	}
	matchesOriginal := recordedHash.Valid && recordedHash.String == copyHash

	// Give the copy a readable, unique name and make it read-only.
	archivedAt := time.Now()
	archivePath := uniquePath(app.archiveFolderPath(), archivedAt.Format("2006-01-02 15-04-05")+" "+fileName)
	// Publish the finished copy under its archive name.
	if renameError := os.Rename(temporaryPath, archivePath); renameError != nil {
		return renameError
	}
	os.Chmod(archivePath, 0444)
	saved := false
	defer func() {
		if !saved {
			_ = os.Chmod(archivePath, 0644)
			_ = os.Remove(archivePath)
		}
	}()

	// Record the archive and mark the file as archived (never delete the row).
	deviceID := app.localDeviceID()
	// Read the setting before the transaction starts. The database allows only one
	// connection, so a read through app.db inside the transaction would wait forever.
	// The lock lasts for the chosen period, or the 15-day minimum when auto-delete is off.
	autoDeleteDays := archiveAutoDeleteChoices[app.getAppSetting(archiveAutoDeleteSettingKey, archiveAutoDeleteDefault)]
	lockDays := autoDeleteDays
	if lockDays < minimumArchiveLockDays {
		lockDays = minimumArchiveLockDays
	}
	databaseTransaction, transactionError := app.db.Begin()
	if transactionError != nil {
		return transactionError
	}
	defer databaseTransaction.Rollback()
	archivedAtText := archivedAt.UTC().Format(time.RFC3339)
	retainUntilText := archivedAt.Add(time.Duration(lockDays) * 24 * time.Hour).UTC().Format(time.RFC3339)
	insertResult, insertError := databaseTransaction.Exec(`INSERT INTO archived_files
		(file_id, file_name, archive_path, size, content_hash, matches_original, reason, device_id, archived_at, retain_until, status, auto_delete)
		VALUES (?,?,?,?,?,?,?,?,?,?,?,?)`,
		relativePath, fileName, archivePath, copySize, copyHash, boolToInt(matchesOriginal), reason, deviceID, archivedAtText, retainUntilText, archiveStatusOK, boolToInt(autoDeleteDays > 0))
	if insertError != nil {
		return insertError
	}
	archiveID, _ := insertResult.LastInsertId()
	if _, markError := databaseTransaction.Exec("UPDATE files SET archived_at = ? WHERE id = ?", archivedAtText, relativePath); markError != nil {
		return markError
	}
	details := "Verified against the recorded version"
	if !matchesOriginal {
		details = "Saved from the last stored copy"
		if copyLiveFile {
			details = "Saved from the current workspace file"
		}
	}
	if eventError := logArchiveEvent(databaseTransaction, archiveID, "archived", details, deviceID); eventError != nil {
		return eventError
	}
	// Commit the archive entry only after the copy is ready.
	if commitError := databaseTransaction.Commit(); commitError != nil {
		return commitError
	}
	saved = true

	// The archive now holds the full copy, so the working chunks can go.
	os.RemoveAll(chunkFolder)
	if app.chunkIndex != nil {
		app.chunkIndex.RemoveDir(chunkFolder)
	}
	if app.remoteFileHashes != nil {
		delete(app.remoteFileHashes, filepath.Clean(filePath))
	}
	os.Remove(reconstructedPath)
	app.scheduleLocalChunkInventoryReport()

	fmt.Println("ARCHIVED:", fileName, "->", archivePath)
	if copyLiveFile {
		// Let the caller notify the UI after the workspace copy has been removed.
		return nil
	}
	if reason == "deleted" {
		app.notifyArchiveChange("Deleted: " + fileName + " (archived)")
	} else {
		app.notifyArchiveChange("Renamed or moved: " + fileName + " (archived)")
	}
	return nil
}

// Rabindra Neupane
// ArchiveSyncedFile preserves a verified copy before removing one file from Synced Files.
func (app *App) ArchiveSyncedFile(fileName string) error {
	// Validate the selected path and lock the workspace before reading the file.
	cleanPath, pathError := validateSyncedRelativePath(fileName)
	if app.syncFolderPath == "" || pathError != nil {
		return fmt.Errorf("select a valid file name")
	}
	if _, pathError := filepath.Localize(cleanPath); pathError != nil {
		return fmt.Errorf("select a valid file name: %w", pathError)
	}
	app.fileProcessingMutex.Lock()
	defer app.fileProcessingMutex.Unlock()
	parent, parentError := archiveWorkspacePath(app.syncFolderPath, filepath.ToSlash(filepath.Dir(cleanPath)))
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
	} else if !fileInfo.Mode().IsRegular() {
		return fmt.Errorf("%s is not a regular file", cleanPath)
	}
	// Save the verified archive first so a failed archive never removes the working file.
	if archiveError := app.archiveRemovedFile(filePath, archiveRemovedByUser); archiveError != nil {
		return archiveError
	}
	// Keep the workspace file if another program changed it during archiving.
	currentInfo, statError := os.Lstat(filePath)
	if statError != nil || !os.SameFile(fileInfo, currentInfo) || fileInfo.Size() != currentInfo.Size() || !fileInfo.ModTime().Equal(currentInfo.ModTime()) {
		app.notifyArchiveChange("")
		return fmt.Errorf("%s was archived but changed before removal; check the workspace copy", cleanPath)
	}
	// Remove the workspace copy only after the archive transaction succeeded.
	suppressArchiveForPath(filePath)
	if removeError := os.Remove(filePath); removeError != nil && !os.IsNotExist(removeError) {
		app.notifyArchiveChange("")
		return fmt.Errorf("file was archived but could not be removed: %w", removeError)
	}
	app.notifyArchiveChange("Deleted: " + cleanPath + " (archived)")
	app.emitSystemLog("info", "Archive", "Archived "+fileName+" before removing it from the workspace")
	return nil
}

// clearArchivedMark is called when a file shows up again under the same name,
// so its record counts as active again. Past archive copies are kept.
func (app *App) clearArchivedMark(fileName string) {
	// Skip the update when the metadata database is unavailable.
	if app.db == nil {
		return
	}
	app.db.Exec("UPDATE files SET archived_at = NULL WHERE id = ?", fileName)
}

// GetArchivedFiles lists the archived copies that can still be restored.
func (app *App) GetArchivedFiles() ([]ArchivedFile, error) {
	if app.db == nil {
		return nil, fmt.Errorf("database is not ready")
	}
	rows, queryError := app.db.Query(`SELECT id, file_id, file_name, size, reason, COALESCE(device_id, ''),
		archived_at, retain_until, status, matches_original, auto_delete
		FROM archived_files WHERE status IN (?, ?, ?) ORDER BY archived_at DESC`,
		archiveStatusOK, archiveStatusChanged, archiveStatusMissing)
	if queryError != nil {
		return nil, queryError
	}
	defer rows.Close()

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
		archivedFile.MatchesOriginal = matchesOriginal == 1
		archivedFile.AutoDelete = autoDelete == 1
		retainUntil, _ := time.Parse(time.RFC3339, archivedFile.RetainUntil)
		if hoursLeft := retainUntil.Sub(now).Hours(); hoursLeft > 0 {
			archivedFile.DaysUntilUnlock = int(math.Ceil(hoursLeft / 24))
		}
		archivedFile.CanDeletePermanently = archivedFile.DaysUntilUnlock == 0
		archivedFiles = append(archivedFiles, archivedFile)
	}
	return archivedFiles, rows.Err()
}

// RestoreArchivedFile puts an archived copy back into Synced Files.
// It never overwrites a file: if the name is taken, it restores as
// "name (restored).ext". It returns the name the file was restored as.
func (app *App) RestoreArchivedFile(archiveID int64) (string, error) {
	archivePath, _, fileID, storedHash, status, reason, loadError := app.loadArchiveRow(archiveID)
	if loadError != nil {
		return "", loadError
	}
	if status != archiveStatusOK {
		return "", fmt.Errorf("this copy is %s, so it can't be restored safely", status)
	}
	// Restore a folder as one tree using its saved workspace path.
	if reason == folderArchiveReason {
		return app.restoreFolderArchive(archiveID, archivePath, fileID, storedHash)
	}

	// Use the saved relative path so a nested file goes back into its original folder.
	originalPath, pathError := validateSyncedRelativePath(fileID)
	if pathError != nil {
		return "", pathError
	}
	parent, parentError := archiveWorkspacePath(app.syncFolderPath, filepath.ToSlash(filepath.Dir(originalPath)))
	if parentError != nil {
		return "", parentError
	}

	// Check the copy one more time right before restoring it.
	currentHash, hashError := hashStoredFile(archivePath)
	if hashError != nil || currentHash != storedHash {
		app.updateArchiveStatus(archiveID, archiveStatusChanged, "Copy changed before restore")
		return "", fmt.Errorf("the archived copy no longer matches its fingerprint, so it was not restored")
	}

	// Copy to a temporary file first, then move it in with one rename,
	// so the file watcher only sees the complete file.
	if folderError := os.MkdirAll(parent, 0755); folderError != nil {
		return "", folderError
	}
	restoredPath := uniquePath(parent, filepath.Base(originalPath), " (restored)")
	restoredRelativePath, relativeError := filepath.Rel(app.syncFolderPath, restoredPath)
	if relativeError != nil {
		return "", relativeError
	}
	restoredName := filepath.ToSlash(restoredRelativePath)
	temporaryPath := filepath.Join(app.archiveFolderPath(), "restoring-"+strconv.FormatInt(archiveID, 10))
	if _, _, copyError := copyFileWithHash(archivePath, temporaryPath); copyError != nil {
		os.Remove(temporaryPath)
		return "", copyError
	}
	os.Chmod(temporaryPath, 0644)
	restoredPathsMutex.Lock()
	restoredPaths[restoredPath] = true
	restoredPathsMutex.Unlock()
	// Move the staged copy into the workspace once it is ready.
	if renameError := os.Rename(temporaryPath, restoredPath); renameError != nil {
		wasJustRestored(restoredPath)
		os.Remove(temporaryPath)
		return "", renameError
	}

	// The file is back in Synced Files, so the archive copy is no longer needed.
	os.Chmod(archivePath, 0644)
	os.Remove(archivePath)
	app.db.Exec("UPDATE archived_files SET status = ?, restored_as = ?, finished_at = ? WHERE id = ?",
		archiveStatusRestored, restoredName, time.Now().UTC().Format(time.RFC3339), archiveID)
	if restoredName == originalPath {
		app.clearArchivedMark(originalPath)
	}
	app.logArchiveEventNow(archiveID, "restored", "Restored as "+restoredName)
	app.notifyArchiveChange("Restored: " + restoredName)
	app.emitSystemLog("info", "Archive", "Restored "+restoredName+" to Synced Files")
	return restoredName, nil
}

// DeleteArchivedFilePermanently deletes an archived copy, but only after
// the retention period has ended. The database record is kept.
func (app *App) DeleteArchivedFilePermanently(archiveID int64) error {
	// Load the archive copy and its retention status before removing it.
	archivePath, fileName, _, _, status, _, loadError := app.loadArchiveRow(archiveID)
	if loadError != nil {
		return loadError
	}
	if status == archiveStatusRestored || status == archiveStatusDeleted {
		return fmt.Errorf("this copy was already %s", status)
	}
	var retainUntilText string
	app.db.QueryRow("SELECT retain_until FROM archived_files WHERE id = ?", archiveID).Scan(&retainUntilText)
	retainUntil, _ := time.Parse(time.RFC3339, retainUntilText)
	if time.Now().Before(retainUntil) {
		return fmt.Errorf("%s is locked until %s", fileName, retainUntil.Local().Format("Jan 2, 2006"))
	}
	return app.removeArchivedCopy(archiveID, archivePath, fileName, "deleted", "Deleted by the user after the lock ended")
}

// removeArchivedCopy deletes the copy on disk and marks the record as deleted.
// The database row and its history are kept.
func (app *App) removeArchivedCopy(archiveID int64, archivePath string, fileName string, event string, details string) error {
	// Restore write permission before removing the protected copy.
	os.Chmod(archivePath, 0644)
	if removeError := os.Remove(archivePath); removeError != nil && !os.IsNotExist(removeError) {
		return removeError
	}
	app.db.Exec("UPDATE archived_files SET status = ?, finished_at = ? WHERE id = ?",
		archiveStatusDeleted, time.Now().UTC().Format(time.RFC3339), archiveID)
	app.logArchiveEventNow(archiveID, event, details)
	app.notifyArchiveChange("Permanently deleted: " + fileName)
	app.emitSystemLog("warn", "Archive", "Permanently deleted archived file "+fileName)
	return nil
}

// GetArchiveSettings returns the auto-delete choice for the Settings window.
func (app *App) GetArchiveSettings() ArchiveSettings {
	// Read the stored retention preference or fall back to its default.
	return ArchiveSettings{AutoDeleteDays: app.getAppSetting(archiveAutoDeleteSettingKey, archiveAutoDeleteDefault)}
}

// SaveArchiveSettings saves the auto-delete choice.
// A longer period (or Off) also applies to files already in the archive.
// A shorter period only applies to files archived from now on, so nothing
// is ever deleted earlier than the user was told.
func (app *App) SaveArchiveSettings(autoDeleteDays string) error {
	newDays, validChoice := archiveAutoDeleteChoices[autoDeleteDays]
	if !validChoice {
		return fmt.Errorf("unknown archive setting %q", autoDeleteDays)
	}
	if app.db == nil {
		return fmt.Errorf("database is not ready")
	}
	if _, saveError := app.db.Exec(`INSERT INTO app_settings (key, value) VALUES (?, ?)
		ON CONFLICT(key) DO UPDATE SET value = excluded.value`, archiveAutoDeleteSettingKey, autoDeleteDays); saveError != nil {
		return saveError
	}

	if newDays == 0 {
		// Off: nothing in the archive is deleted automatically any more.
		app.db.Exec("UPDATE archived_files SET auto_delete = 0 WHERE status IN (?, ?, ?)",
			archiveStatusOK, archiveStatusChanged, archiveStatusMissing)
	} else {
		// Push auto-delete dates later when the new period is longer. Files that
		// were kept with Off stay kept, because switching from Off is shorter.
		rows, queryError := app.db.Query("SELECT id, archived_at, retain_until FROM archived_files WHERE auto_delete = 1 AND status IN (?, ?, ?)",
			archiveStatusOK, archiveStatusChanged, archiveStatusMissing)
		if queryError != nil {
			return queryError
		}
		type extension struct {
			id          int64
			retainUntil string
		}
		var extensions []extension
		for rows.Next() {
			var archiveID int64
			var archivedAtText, retainUntilText string
			if rows.Scan(&archiveID, &archivedAtText, &retainUntilText) != nil {
				continue
			}
			archivedAt, _ := time.Parse(time.RFC3339, archivedAtText)
			currentUntil, _ := time.Parse(time.RFC3339, retainUntilText)
			if newUntil := archivedAt.Add(time.Duration(newDays) * 24 * time.Hour); newUntil.After(currentUntil) {
				extensions = append(extensions, extension{archiveID, newUntil.UTC().Format(time.RFC3339)})
			}
		}
		if rowIterationError := rows.Err(); rowIterationError != nil {
			rows.Close()
			return rowIterationError
		}
		rows.Close()
		for _, longer := range extensions {
			app.db.Exec("UPDATE archived_files SET retain_until = ? WHERE id = ?", longer.retainUntil, longer.id)
		}
	}
	app.notifyArchiveChange("")
	return nil
}

// cleanUpExpiredArchives deletes copies whose auto-delete date has passed.
func (app *App) cleanUpExpiredArchives() {
	if app.db == nil {
		return
	}
	rows, queryError := app.db.Query(`SELECT id, archive_path, file_name FROM archived_files
		WHERE auto_delete = 1 AND status IN (?, ?, ?) AND retain_until <= ?`,
		archiveStatusOK, archiveStatusChanged, archiveStatusMissing, time.Now().UTC().Format(time.RFC3339))
	if queryError != nil {
		fmt.Println("Archive cleanup error:", queryError)
		return
	}
	type expiredCopy struct {
		id                    int64
		archivePath, fileName string
	}
	var expiredCopies []expiredCopy
	// Collect expired entries before removing their files.
	for rows.Next() {
		var copyRow expiredCopy
		if rows.Scan(&copyRow.id, &copyRow.archivePath, &copyRow.fileName) == nil {
			expiredCopies = append(expiredCopies, copyRow)
		}
	}
	if rowIterationError := rows.Err(); rowIterationError != nil {
		fmt.Println("Archive cleanup error:", rowIterationError)
		rows.Close()
		return
	}
	rows.Close()
	// Purge expired copies after releasing the database rows.
	for _, copyRow := range expiredCopies {
		app.removeArchivedCopy(copyRow.id, copyRow.archivePath, copyRow.fileName, "auto-deleted", "Deleted automatically after the archive period")
	}
}

// runArchiveMaintenance checks the archive and removes expired copies at
// startup and then every hour, until the app closes.
func (app *App) runArchiveMaintenance(stopSignal <-chan struct{}) {
	// Wait a moment so startup work, like device registration, finishes first.
	select {
	case <-time.After(5 * time.Second):
	case <-stopSignal:
		return
	}
	hourlyTicker := time.NewTicker(time.Hour)
	defer hourlyTicker.Stop()
	for {
		if _, archiveCheckError := app.CheckArchive(); archiveCheckError != nil {
			fmt.Println("Archive check error:", archiveCheckError)
		}
		app.cleanUpExpiredArchives()
		select {
		case <-hourlyTicker.C:
		case <-stopSignal:
			return
		}
	}
}

// getAppSetting reads one saved setting, or returns the default.
func (app *App) getAppSetting(key string, defaultValue string) string {
	// Use the default if the settings database is unavailable.
	if app.db == nil {
		return defaultValue
	}
	var value string
	if app.db.QueryRow("SELECT value FROM app_settings WHERE key = ?", key).Scan(&value) != nil {
		return defaultValue
	}
	return value
}

// CheckArchive re-hashes every archived copy and reports whether it is
// unchanged, changed or missing. It runs at startup and from the archive panel.
func (app *App) CheckArchive() (ArchiveCheckSummary, error) {
	summary := ArchiveCheckSummary{}
	if app.db == nil {
		return summary, fmt.Errorf("database is not ready")
	}
	type archiveRow struct {
		id                        int64
		archivePath, hash, status string
	}
	rows, queryError := app.db.Query("SELECT id, archive_path, content_hash, status FROM archived_files WHERE status IN (?, ?, ?)",
		archiveStatusOK, archiveStatusChanged, archiveStatusMissing)
	if queryError != nil {
		return summary, queryError
	}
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

	// Check the stored bytes for each archive entry.
	for _, row := range archiveRows {
		newStatus := archiveStatusOK
		currentHash, hashError := hashStoredFile(row.archivePath)
		if os.IsNotExist(hashError) {
			newStatus = archiveStatusMissing
		} else if hashError != nil || currentHash != row.hash {
			newStatus = archiveStatusChanged
		}
		summary.Checked++
		switch newStatus {
		case archiveStatusOK:
			summary.OK++
		case archiveStatusChanged:
			summary.Changed++
		case archiveStatusMissing:
			summary.Missing++
		}
		// Only log when something changed, so the history stays readable.
		if newStatus != row.status {
			app.updateArchiveStatus(row.id, newStatus, "Integrity check: "+newStatus)
		}
	}
	if summary.Changed > 0 || summary.Missing > 0 {
		app.notifyArchiveChange(fmt.Sprintf("Archive check: %d changed, %d missing", summary.Changed, summary.Missing))
	}
	return summary, nil
}

// loadArchiveRow reads the fields needed to restore or delete a copy.
func (app *App) loadArchiveRow(archiveID int64) (archivePath, fileName, fileID, contentHash, status, reason string, loadError error) {
	// Check for an open database before reading a saved archive entry.
	if app.db == nil {
		return "", "", "", "", "", "", fmt.Errorf("database is not ready")
	}
	loadError = app.db.QueryRow("SELECT archive_path, file_name, file_id, content_hash, status, reason FROM archived_files WHERE id = ?",
		archiveID).Scan(&archivePath, &fileName, &fileID, &contentHash, &status, &reason)
	if loadError == sql.ErrNoRows {
		loadError = fmt.Errorf("archived file not found")
	}
	return
}

// updateArchiveStatus saves a new integrity status and logs it.
func (app *App) updateArchiveStatus(archiveID int64, status string, details string) {
	// Save the new status and record why it changed.
	app.db.Exec("UPDATE archived_files SET status = ? WHERE id = ?", status, archiveID)
	app.logArchiveEventNow(archiveID, status, details)
}

// logArchiveEventNow writes one history row outside a transaction.
func (app *App) logArchiveEventNow(archiveID int64, event string, details string) {
	// Record an archive event immediately for this device.
	app.db.Exec("INSERT INTO archive_events (archived_file_id, event, details, device_id, created_at) VALUES (?,?,?,?,?)",
		archiveID, event, details, app.localDeviceID(), time.Now().UTC().Format(time.RFC3339))
}

// logArchiveEvent writes one history row inside an open transaction.
func logArchiveEvent(databaseTransaction *sql.Tx, archiveID int64, event string, details string, deviceID string) error {
	// Add the event to the caller's transaction so it commits with the archive change.
	_, insertError := databaseTransaction.Exec("INSERT INTO archive_events (archived_file_id, event, details, device_id, created_at) VALUES (?,?,?,?,?)",
		archiveID, event, details, deviceID, time.Now().UTC().Format(time.RFC3339))
	return insertError
}

// notifyArchiveChange tells the frontend to refresh the archive, and adds one
// line to Recent Activity when there is a message.
func (app *App) notifyArchiveChange(message string) {
	// Emit updates only when the app has a runtime context.
	if app.ctx == nil {
		return
	}
	runtime.EventsEmit(app.ctx, "archive-change")
	if message != "" {
		runtime.EventsEmit(app.ctx, "file-change", message)
	}
}

// writeChunksInOrder writes chunk_0, chunk_1, ... into the output file
// and returns the total size and the SHA-256 of everything written.
func writeChunksInOrder(chunkFolder string, output io.Writer) (int64, string, error) {
	folderEntries, folderReadError := os.ReadDir(chunkFolder)
	if folderReadError != nil {
		return 0, "", folderReadError
	}
	type chunkFile struct {
		index int
		path  string
	}
	var chunkFiles []chunkFile
	for _, folderEntry := range folderEntries {
		entryName := folderEntry.Name()
		if folderEntry.IsDir() || !strings.HasPrefix(entryName, "chunk_") || !strings.HasSuffix(entryName, ".chunk") {
			continue
		}
		chunkIndex, conversionError := strconv.Atoi(strings.TrimSuffix(strings.TrimPrefix(entryName, "chunk_"), ".chunk"))
		if conversionError != nil {
			continue
		}
		chunkFiles = append(chunkFiles, chunkFile{chunkIndex, filepath.Join(chunkFolder, entryName)})
	}
	sort.Slice(chunkFiles, func(first, second int) bool { return chunkFiles[first].index < chunkFiles[second].index })

	contentHasher := sha256.New()
	destination := io.MultiWriter(output, contentHasher)
	var totalSize int64
	for position, chunk := range chunkFiles {
		// A gap in the numbering means a chunk is missing, so the copy would be wrong.
		if chunk.index != position {
			return 0, "", fmt.Errorf("chunk %d is missing", position)
		}
		chunkData, readError := os.ReadFile(chunk.path)
		if readError != nil {
			return 0, "", readError
		}
		written, writeError := destination.Write(chunkData)
		if writeError != nil {
			return 0, "", writeError
		}
		totalSize += int64(written)
	}
	return totalSize, hex.EncodeToString(contentHasher.Sum(nil)), nil
}

// copyFileWithHash copies a file and returns its size and SHA-256.
func copyFileWithHash(sourcePath string, destinationPath string) (int64, string, error) {
	// Open the source before creating the copy and hashing its bytes.
	sourceFile, openError := os.Open(sourcePath)
	if openError != nil {
		return 0, "", openError
	}
	defer sourceFile.Close()
	destinationFile, createError := os.Create(destinationPath)
	if createError != nil {
		return 0, "", createError
	}
	contentHasher := sha256.New()
	copiedSize, copyError := io.Copy(io.MultiWriter(destinationFile, contentHasher), sourceFile)
	closeError := destinationFile.Close()
	if copyError != nil {
		return 0, "", copyError
	}
	if closeError != nil {
		return 0, "", closeError
	}
	return copiedSize, hex.EncodeToString(contentHasher.Sum(nil)), nil
}

// uniquePath returns folder/name, or adds a label and number until the name is free.
// Example: report.docx, report (restored).docx, report (restored 2).docx
func uniquePath(folder string, fileName string, label ...string) string {
	candidate := filepath.Join(folder, fileName)
	if _, statError := os.Stat(candidate); os.IsNotExist(statError) {
		return candidate
	}
	// Default label is just a number: "report (2).docx"
	labelText := ""
	if len(label) > 0 {
		labelText = label[0]
	}
	extension := filepath.Ext(fileName)
	baseName := strings.TrimSuffix(fileName, extension)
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
		candidate = filepath.Join(folder, baseName+nameTag+extension)
		if _, statError := os.Stat(candidate); os.IsNotExist(statError) {
			return candidate
		}
	}
}

// boolToInt stores a true/false value in SQLite.
func boolToInt(value bool) int {
	// Map the boolean to the integer stored in SQLite.
	if value {
		return 1
	}
	return 0
}
