// Author: Nisham Karki
//
// Recursive fsnotify workspace monitoring with editor-temp filtering, 700ms
// write debouncing, archive deletion hooks, and optional auto-sync dispatch.

package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/fsnotify/fsnotify"
	"github.com/wailsapp/wails/v2/pkg/runtime"
)

// isEditorTemporary reports whether fileBaseName matches common editor
// scratch or swap file naming patterns that should not trigger versioning.
func isEditorTemporary(fileBaseName string) bool {
	lowerFileName := strings.ToLower(fileBaseName)
	return strings.HasPrefix(fileBaseName, "~") ||
		strings.HasSuffix(lowerFileName, ".~tmp") ||
		filepath.Ext(lowerFileName) == ".tmp"
}

// FileWatcher initializes an fsnotify watcher across syncRootFolder and
// dispatches filesystem events to HandleFileEvent on a background goroutine.
func (syncAppHost *App) FileWatcher(syncRootFolder string) error {
	fsEventWatcher, watcherInitErr := fsnotify.NewWatcher()
	if watcherInitErr != nil {
		return watcherInitErr
	}
	syncAppHost.workspaceChangeWatcher = fsEventWatcher

	// Register every existing directory under Synced Files individually.
	_ = filepath.WalkDir(syncRootFolder, func(visitedDirPath string, visitedDirItem os.DirEntry, visitStepErr error) error {
		if visitStepErr == nil && visitedDirItem.IsDir() {
			_ = fsEventWatcher.Add(visitedDirPath)
		}
		return nil
	})

	fmt.Println("Watching Foldre in: ", syncRootFolder)
	go func() {
		for incomingFsEvent := range fsEventWatcher.Events {
			syncAppHost.HandleFileEvent(incomingFsEvent)
		}
	}()
	return nil
}

// HandleFileEvent filters temporary and remote-applied events, registers new
// subdirectories, and schedules debounced snapshots or archive checks.
// Author: Nisham Karki / Santosh Tripathee
func (syncAppHost *App) HandleFileEvent(incomingFsEvent fsnotify.Event) {
	eventBaseName := filepath.Base(incomingFsEvent.Name)
	if isEditorTemporary(eventBaseName) {
		fmt.Println("IGNORED temporary file:", eventBaseName)
		return
	}

	// Serialize against remote applies, archive checks, and manual sync actions.
	syncAppHost.fileProcessingMutex.Lock()
	defer syncAppHost.fileProcessingMutex.Unlock()

	// Suppress echo events caused by FileSync installing a remote update.
	if syncAppHost.matchesRemoteFile(incomingFsEvent.Name) {
		return
	}

	// Compute a workspace-relative display label for logs and UI notifications.
	eventDisplayLabel := eventBaseName
	if syncAppHost.syncFolderPath != "" {
		if relEventPath, relCalcErr := filepath.Rel(syncAppHost.syncFolderPath, incomingFsEvent.Name); relCalcErr == nil && relEventPath != "." && !strings.HasPrefix(relEventPath, "..") {
			eventDisplayLabel = filepath.ToSlash(relEventPath)
		}
	}

	// Handle Create events for newly created folders or regular files.
	if incomingFsEvent.Op&fsnotify.Create != 0 {
		fmt.Println("CREATE:", eventDisplayLabel)
		if createdStatInfo, statCheckErr := os.Stat(incomingFsEvent.Name); statCheckErr == nil && createdStatInfo.IsDir() {
			syncAppHost.watchAddedDirectory(incomingFsEvent.Name)
			runtime.EventsEmit(syncAppHost.wailsRuntimeContext, "file-change", "Created folder: "+eventDisplayLabel)
			return
		}

		syncAppHost.ScheduleFileProcessing(incomingFsEvent.Name)
		// Skip duplicate "Created:" toast if archive restoration already notified UI.
		if !wasJustRestored(incomingFsEvent.Name) {
			runtime.EventsEmit(syncAppHost.wailsRuntimeContext, "file-change", "Created: "+eventDisplayLabel)
		}
	}

	// Debounce file Write events while ignoring directory metadata notifications.
	if incomingFsEvent.Op&fsnotify.Write != 0 {
		if writtenStatInfo, statCheckErr := os.Stat(incomingFsEvent.Name); statCheckErr == nil && writtenStatInfo.IsDir() {
			return
		}
		fmt.Println("WRITE:", eventDisplayLabel)
		syncAppHost.ScheduleFileProcessing(incomingFsEvent.Name)
		runtime.EventsEmit(syncAppHost.wailsRuntimeContext, "file-change", "Modified: "+eventDisplayLabel)
	}

	// Schedule delayed archive checks on Rename or Remove events.
	// Author: Santosh Tripathee
	if incomingFsEvent.Op&fsnotify.Rename != 0 {
		fmt.Println("RENAME:", eventBaseName)
		syncAppHost.scheduleArchiveCheck(incomingFsEvent.Name, "renamed or moved")
	}
	if incomingFsEvent.Op&fsnotify.Remove != 0 {
		fmt.Println("REMOVE:", eventBaseName)
		syncAppHost.scheduleArchiveCheck(incomingFsEvent.Name, "deleted")
	}
}

// watchAddedDirectory adds fsnotify watches to addedTreeRoot and all nested
// directories while scheduling any pre-populated regular files for processing.
func (syncAppHost *App) watchAddedDirectory(addedTreeRoot string) {
	if syncAppHost.workspaceChangeWatcher == nil {
		return
	}

	_ = filepath.WalkDir(addedTreeRoot, func(visitedSubPath string, visitedSubItem os.DirEntry, visitStepErr error) error {
		if visitStepErr != nil {
			return nil
		}
		switch {
		case visitedSubItem.IsDir():
			_ = syncAppHost.workspaceChangeWatcher.Add(visitedSubPath)
		case visitedSubItem.Type().IsRegular():
			syncAppHost.ScheduleFileProcessing(visitedSubPath)
		}
		return nil
	})
}

// ScheduleFileProcessing resets a 700ms per-path debounce timer so rapid editor
// write bursts settle before chunking and versioning run.
func (syncAppHost *App) ScheduleFileProcessing(absFilePath string) {
	syncAppHost.fileTimerMutex.Lock()
	if syncAppHost.pendingFileTimers == nil {
		syncAppHost.pendingFileTimers = make(map[string]*time.Timer)
	}

	// Cancel any existing debounce timer for this path before arming a fresh one.
	if priorPathTimer, timerExists := syncAppHost.pendingFileTimers[absFilePath]; timerExists {
		priorPathTimer.Stop()
	}

	syncAppHost.pendingFileTimers[absFilePath] = time.AfterFunc(700*time.Millisecond, func() {
		syncAppHost.fileTimerMutex.Lock()
		delete(syncAppHost.pendingFileTimers, absFilePath)
		syncAppHost.fileTimerMutex.Unlock()

		syncAppHost.processDebouncedFile(absFilePath)
	})
	syncAppHost.fileTimerMutex.Unlock()
}

// processDebouncedFile validates absFilePath after the debounce window,
// builds a local snapshot, reconstructs it for verification, and auto-syncs.
func (syncAppHost *App) processDebouncedFile(absFilePath string) {
	syncAppHost.fileProcessingMutex.Lock()
	defer syncAppHost.fileProcessingMutex.Unlock()

	// Re-check suppression in case a remote apply completed during debounce.
	if syncAppHost.matchesRemoteFile(absFilePath) {
		return
	}

	debouncedStatInfo, statCheckErr := os.Stat(absFilePath)
	if statCheckErr != nil {
		fmt.Println("File no longer exists:", filepath.Base(absFilePath))
		return
	}
	if debouncedStatInfo.IsDir() {
		return
	}

	fmt.Println("PROCESSING:", filepath.Base(absFilePath))
	relFilePath, relCalcErr := filepath.Rel(syncAppHost.syncFolderPath, absFilePath)
	if relCalcErr != nil {
		return
	}
	safeRelPath, pathValidErr := validateWorkspacePath(filepath.ToSlash(relFilePath))
	if pathValidErr != nil {
		return
	}

	// Snapshot chunks into SQLite and clear any prior archived flag on recreate.
	if _, _, snapBuildErr := syncAppHost.buildFileSnapshot(safeRelPath); snapBuildErr != nil {
		fmt.Println("File processing error:", snapBuildErr)
		return
	}
	// Author: Santosh Tripathee
	syncAppHost.clearArchivedMark(safeRelPath)

	// Verify local chunk assembly before optionally triggering auto-sync.
	if rebuildFileErr := syncAppHost.ReconstructFile(safeRelPath); rebuildFileErr != nil {
		fmt.Println("File reconstruction error:", rebuildFileErr)
		return
	}
	if syncAppHost.GetAutoSync() {
		go syncAppHost.syncWatchedFile(safeRelPath)
	}
}
