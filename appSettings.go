// Author: Rabindra Neupane
// App settings persist practical desktop preferences without storing synchronized file content.
package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/wailsapp/wails/v2/pkg/runtime"
)

const (
	syncChunkSizeSettingKey     = "sync.chunk_size"
	syncRetryAttemptsSettingKey = "sync.retry_attempts"
	syncAutoEnabledSettingKey   = "sync.auto_enabled"
	desktopNotificationsSetting = "desktop.notifications"
	closeToTraySetting          = "desktop.close_to_tray"
)

// SyncPreferences collects transfer defaults shown in Settings.
type SyncPreferences struct {
	ChunkSizeBytes int  `json:"chunkSizeBytes"`
	RetryAttempts  int  `json:"retryAttempts"`
	AutoSync       bool `json:"autoSync"`
}

// DesktopPreferences collects desktop behavior settings shown in Settings.
type DesktopPreferences struct {
	NotificationsEnabled bool `json:"notificationsEnabled"`
	CloseToTray          bool `json:"closeToTray"`
}

// StorageHealth reports local storage use and safe maintenance information.
type StorageHealth struct {
	SyncedFilesPath        string `json:"syncedFilesPath"`
	ChunkCachePath         string `json:"chunkCachePath"`
	ReconstructedFilesPath string `json:"reconstructedFilesPath"`
	PerformanceLogsPath    string `json:"performanceLogsPath"`
	SyncedFilesBytes       int64  `json:"syncedFilesBytes"`
	ChunkCacheBytes        int64  `json:"chunkCacheBytes"`
	PerformanceLogBytes    int64  `json:"performanceLogBytes"`
	StaleTransferFolders   int    `json:"staleTransferFolders"`
}

// saveAppSetting saves one local preference after startup opens SQLite.
func (app *App) saveAppSetting(key, value string) error {
	// Avoid writing before startup creates the shared settings table.
	if app.db == nil {
		return nil
	}
	_, saveError := app.db.Exec(`INSERT INTO app_settings (key, value) VALUES (?, ?)
		ON CONFLICT(key) DO UPDATE SET value = excluded.value`, key, value)
	return saveError
}

// loadSavedSyncDefaults restores safe persisted defaults after database initialization.
func (app *App) loadSavedSyncDefaults(environmentChunkSizeSet bool) {
	// Preserve an explicit environment override for controlled testing.
	if !environmentChunkSizeSet {
		if size, parseError := strconv.Atoi(app.getAppSetting(syncChunkSizeSettingKey, "")); parseError == nil && size >= 1024 && size <= 16<<20 {
			app.chunkSize = size
		}
	}
	if attempts, parseError := strconv.Atoi(app.getAppSetting(syncRetryAttemptsSettingKey, "3")); parseError == nil && attempts >= 1 && attempts <= 5 {
		app.transferRetryAttempts = attempts
	} else {
		app.transferRetryAttempts = 3
	}
	app.autoSyncEnabled = app.getAppSetting(syncAutoEnabledSettingKey, "false") == "true"
}

// GetTransferRetryAttempts returns the bounded transient upload retry preference.
func (app *App) GetTransferRetryAttempts() int {
	// Read the value under the settings lock while Settings may update it.
	app.syncDefaultsMutex.RLock()
	attempts := app.transferRetryAttempts
	app.syncDefaultsMutex.RUnlock()
	if attempts < 1 || attempts > 5 {
		return 3
	}
	return attempts
}

// GetSyncPreferences returns the active chunk, retry, and automatic sync defaults.
func (app *App) GetSyncPreferences() SyncPreferences {
	// Read the separate synchronization controls through their own safe accessors.
	return SyncPreferences{ChunkSizeBytes: app.GetChunkSize(), RetryAttempts: app.GetTransferRetryAttempts(), AutoSync: app.GetAutoSync()}
}

// SaveSyncPreferences validates and persists transfer defaults used by future file changes.
func (app *App) SaveSyncPreferences(chunkSizeBytes, retryAttempts int, autoSync bool) error {
	// Validate retry attempts before updating runtime behavior.
	if retryAttempts < 1 || retryAttempts > 5 {
		return fmt.Errorf("retry attempts must be between 1 and 5")
	}
	// Save the chunk size through its existing validated public setter.
	if chunkSizeError := app.SetChunkSize(chunkSizeBytes); chunkSizeError != nil {
		return chunkSizeError
	}
	// Store retry attempts for future uploads and app launches.
	app.syncDefaultsMutex.Lock()
	app.transferRetryAttempts = retryAttempts
	app.syncDefaultsMutex.Unlock()
	if retrySaveError := app.saveAppSetting(syncRetryAttemptsSettingKey, strconv.Itoa(retryAttempts)); retrySaveError != nil {
		return retrySaveError
	}
	// Keep the current selected destination while changing the automatic-sync default.
	app.autoSyncMutex.Lock()
	app.autoSyncEnabled = autoSync
	app.autoSyncMutex.Unlock()
	return app.saveAppSetting(syncAutoEnabledSettingKey, strconv.FormatBool(autoSync))
}

// GetDesktopPreferences returns notification and close-to-tray choices.
func (app *App) GetDesktopPreferences() DesktopPreferences {
	// Default to notifications and tray hiding because FileSync is designed to keep receiving local transfers.
	return DesktopPreferences{
		NotificationsEnabled: app.getAppSetting(desktopNotificationsSetting, "true") == "true",
		CloseToTray:          app.getAppSetting(closeToTraySetting, "true") == "true",
	}
}

// SaveDesktopPreferences persists desktop behavior choices used by the Wails shell and frontend events.
func (app *App) SaveDesktopPreferences(notificationsEnabled, closeToTray bool) error {
	// Save notification preference before the close behavior so errors leave a clear partial state.
	if notificationSaveError := app.saveAppSetting(desktopNotificationsSetting, strconv.FormatBool(notificationsEnabled)); notificationSaveError != nil {
		return notificationSaveError
	}
	return app.saveAppSetting(closeToTraySetting, strconv.FormatBool(closeToTray))
}

// ShouldCloseToTray reports whether the Wails close callback should hide the window instead of shutting down.
func (app *App) ShouldCloseToTray() bool {
	// Read the persisted preference so a settings change applies to the next close action immediately.
	return app.GetDesktopPreferences().CloseToTray
}

// GetStorageHealth measures local folders without reading or exporting synchronized file contents.
func (app *App) GetStorageHealth() (StorageHealth, error) {
	// Check that startup created the local workspace paths.
	if app.syncFolderPath == "" {
		return StorageHealth{}, fmt.Errorf("FileSync is still starting")
	}
	stagingRoot := filepath.Join(app.chunkStoragePath, ".transfers")
	return StorageHealth{
		SyncedFilesPath: app.syncFolderPath, ChunkCachePath: app.chunkStoragePath,
		ReconstructedFilesPath: app.reconstructedFilesPath, PerformanceLogsPath: app.performanceLogFolder(),
		SyncedFilesBytes: folderSizeBytes(app.syncFolderPath), ChunkCacheBytes: folderSizeBytes(app.chunkStoragePath),
		PerformanceLogBytes: folderSizeBytes(app.performanceLogFolder()), StaleTransferFolders: countStaleTransferFolders(stagingRoot),
	}, nil
}

// countStaleTransferFolders finds resumable staging folders inactive for at least one day.
func countStaleTransferFolders(stagingRoot string) int {
	// Read only direct staging folders so active nested chunk files are never considered independently.
	entries, readError := os.ReadDir(stagingRoot)
	if readError != nil {
		return 0
	}
	cutoff := time.Now().Add(-24 * time.Hour)
	staleCount := 0
	for _, entry := range entries {
		if entry.IsDir() {
			if information, infoError := entry.Info(); infoError == nil && information.ModTime().Before(cutoff) {
				staleCount++
			}
		}
	}
	return staleCount
}

// CleanStaleTransferStaging removes only interrupted transfer folders older than one day.
func (app *App) CleanStaleTransferStaging() (StorageHealth, error) {
	// Keep active or recent resumable transfers intact while removing old interrupted staging work.
	stagingRoot := filepath.Join(app.chunkStoragePath, ".transfers")
	entries, readError := os.ReadDir(stagingRoot)
	if readError != nil && !os.IsNotExist(readError) {
		return StorageHealth{}, readError
	}
	cutoff := time.Now().Add(-24 * time.Hour)
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		information, infoError := entry.Info()
		if infoError != nil || !information.ModTime().Before(cutoff) {
			continue
		}
		if removeError := os.RemoveAll(filepath.Join(stagingRoot, entry.Name())); removeError != nil {
			return StorageHealth{}, removeError
		}
	}
	return app.GetStorageHealth()
}

// OpenStorageLocation opens one supported FileSync folder in the operating-system file manager.
func (app *App) OpenStorageLocation(location string) error {
	// Select only known local folders instead of accepting arbitrary paths from the frontend.
	locations := map[string]string{
		"synced": app.syncFolderPath, "chunks": app.chunkStoragePath, "reconstructed": app.reconstructedFilesPath, "logs": app.performanceLogFolder(),
	}
	folderPath, exists := locations[strings.TrimSpace(location)]
	if !exists || folderPath == "" || app.ctx == nil {
		return fmt.Errorf("unknown storage location")
	}
	// Create report storage on demand before opening it.
	if makeError := os.MkdirAll(folderPath, 0755); makeError != nil {
		return makeError
	}
	// Hand the local file URL to Wails so Windows opens Explorer.
	runtime.BrowserOpenURL(app.ctx, "file:///"+filepath.ToSlash(folderPath))
	return nil
}
