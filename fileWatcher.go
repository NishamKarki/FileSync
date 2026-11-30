///// Author: Nisham Karki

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

// FileWatcher monitors the Synced Files directory tree for local edits and schedules sync work.
func (app *App) FileWatcher(syncFolderPath string) error {
	watcher, err := fsnotify.NewWatcher()
	if err != nil {
		return err
	}
	app.fileWatcher = watcher

	_ = filepath.WalkDir(syncFolderPath, func(p string, d os.DirEntry, walkErr error) error {
		if walkErr == nil && d.IsDir() {
			_ = watcher.Add(p)
		}
		return nil
	})

	fmt.Println("Watching Foldre in: ", syncFolderPath)

	go func() {
		for ev := range watcher.Events {
			app.HandleFileEvent(ev)
		}
	}()

	return nil
}

func isTransientEditorFile(baseName string) bool {
	lower := strings.ToLower(baseName)
	return strings.HasPrefix(baseName, "~") ||
		strings.HasSuffix(lower, ".~tmp") ||
		filepath.Ext(lower) == ".tmp"
}

// HandleFileEvent filters fsnotify events, updates directory watches, and queues debounced processing.
func (app *App) HandleFileEvent(ev fsnotify.Event) {
	baseName := filepath.Base(ev.Name)
	if isTransientEditorFile(baseName) {
		fmt.Println("IGNORED temporary file:", baseName)
		return
	}

	// Watcher implementation: Nisham Karki
	app.fileProcessingMutex.Lock()
	defer app.fileProcessingMutex.Unlock()
	if app.matchesRemoteFile(ev.Name) {
		return
	}

	displayLabel := baseName
	if app.syncFolderPath != "" {
		if rel, err := filepath.Rel(app.syncFolderPath, ev.Name); err == nil && rel != "." && !strings.HasPrefix(rel, "..") {
			displayLabel = filepath.ToSlash(rel)
		}
	}

	if ev.Op&fsnotify.Create != 0 {
		fmt.Println("CREATE:", displayLabel)
		if info, statErr := os.Stat(ev.Name); statErr == nil && info.IsDir() {
			app.watchAddedDirectory(ev.Name)
			runtime.EventsEmit(app.ctx, "file-change", "Created folder: "+displayLabel)
			return
		}
		app.ScheduleFileProcessing(ev.Name)
		// Santosh Tripathee: a restored file already gets a "Restored" line
		if !wasJustRestored(ev.Name) {
			runtime.EventsEmit(app.ctx, "file-change", "Created: "+displayLabel)
		}
	}

	if ev.Op&fsnotify.Write != 0 {
		if info, statErr := os.Stat(ev.Name); statErr == nil && info.IsDir() {
			return
		}
		fmt.Println("WRITE:", displayLabel)
		app.ScheduleFileProcessing(ev.Name)
		runtime.EventsEmit(app.ctx, "file-change", "Modified: "+displayLabel)
	}

	// Santosh Tripathee: renames/moves/deletes trigger a delayed archive check.
	if ev.Op&fsnotify.Rename != 0 {
		fmt.Println("RENAME:", baseName)
		app.scheduleArchiveCheck(ev.Name, "renamed or moved")
	}
	if ev.Op&fsnotify.Remove != 0 {
		fmt.Println("REMOVE:", baseName)
		app.scheduleArchiveCheck(ev.Name, "deleted")
	}
}

func (app *App) watchAddedDirectory(dirPath string) {
	if app.fileWatcher == nil {
		return
	}
	_ = filepath.WalkDir(dirPath, func(p string, d os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return nil
		}
		switch {
		case d.IsDir():
			_ = app.fileWatcher.Add(p)
		case d.Type().IsRegular():
			app.ScheduleFileProcessing(p)
		}
		return nil
	})
}

// ScheduleFileProcessing debounces rapid save bursts by waiting 700ms before chunking and versioning.
func (app *App) ScheduleFileProcessing(filePath string) {
	app.timerMutex.Lock()
	if app.fileTimers == nil {
		app.fileTimers = make(map[string]*time.Timer)
	}
	if prior, ok := app.fileTimers[filePath]; ok {
		prior.Stop()
	}

	app.fileTimers[filePath] = time.AfterFunc(700*time.Millisecond, func() {
		app.timerMutex.Lock()
		delete(app.fileTimers, filePath)
		app.timerMutex.Unlock()

		app.processDebouncedFile(filePath)
	})
	app.timerMutex.Unlock()
}

func (app *App) processDebouncedFile(filePath string) {
	app.fileProcessingMutex.Lock()
	defer app.fileProcessingMutex.Unlock()
	if app.matchesRemoteFile(filePath) {
		return
	}

	info, err := os.Stat(filePath)
	if err != nil {
		fmt.Println("File no longer exists:", filepath.Base(filePath))
		return
	}
	if info.IsDir() {
		return
	}

	fmt.Println("PROCESSING:", filepath.Base(filePath))

	// Watcher: Nisham Karki.
	rel, err := filepath.Rel(app.syncFolderPath, filePath)
	if err != nil {
		return
	}
	relSlash, err := validateSyncedRelativePath(filepath.ToSlash(rel))
	if err != nil {
		return
	}

	if _, _, err := app.prepareFileForSync(relSlash); err != nil {
		fmt.Println("File processing error:", err)
		return
	}

	// Santosh Tripathee: the file exists again, so its record is active.
	app.clearArchivedMark(relSlash)

	if err := app.ReconstructFile(relSlash); err != nil {
		fmt.Println("File reconstruction error:", err)
		return
	}

	if app.GetAutoSync() {
		go app.autoSyncChangedFile(relSlash)
	}
}
