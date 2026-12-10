///// Author: Nisham Karki
//
// Filesystem watcher and debounced local-change processing for FileSync.
//
// This file monitors the complete Synced Files directory tree and converts raw
// filesystem events into controlled FileSync processing work. Rapid editor save
// bursts are debounced, remote-applied changes are ignored to prevent sync loops,
// directory watches are added dynamically, and local files are prepared,
// reconstructed, and optionally auto-synchronized after changes settle.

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
//
// fsnotify watches individual directories rather than an entire recursive tree,
// so every existing directory is registered during startup. New directories are
// added later by HandleFileEvent and watchAddedDirectory.
func (app *App) FileWatcher(syncFolderPath string) error {
	// Create the shared fsnotify watcher that will remain active for the lifetime
	// of the FileSync application.
	watcher, err := fsnotify.NewWatcher()
	if err != nil {
		return err
	}
	app.fileWatcher = watcher

	// Register every directory already present under Synced Files.
	// Errors for individual paths are ignored here so one inaccessible directory
	// does not prevent the watcher from starting for the rest of the workspace.
	_ = filepath.WalkDir(syncFolderPath, func(p string, d os.DirEntry, walkErr error) error {
		if walkErr == nil && d.IsDir() {
			_ = watcher.Add(p)
		}
		return nil
	})

	fmt.Println("Watching Foldre in: ", syncFolderPath)

	// Process filesystem events asynchronously so application startup can return
	// while the watcher continues listening in the background.
	go func() {
		for ev := range watcher.Events {
			app.HandleFileEvent(ev)
		}
	}()

	return nil
}

// isTransientEditorFile identifies temporary files that should not enter FileSync's normal processing flow.
//
// Many editors save by creating short-lived temporary files before replacing the
// real document. Ignoring these names prevents unnecessary chunking, versioning,
// reconstruction, and UI events for files that are not intended to be synchronized.
func isTransientEditorFile(baseName string) bool {
	lower := strings.ToLower(baseName)

	// Cover common temporary naming patterns such as "~document", ".~tmp",
	// and files using the normal .tmp extension.
	return strings.HasPrefix(baseName, "~") ||
		strings.HasSuffix(lower, ".~tmp") ||
		filepath.Ext(lower) == ".tmp"
}

// HandleFileEvent filters fsnotify events, updates directory watches, and queues debounced processing.
//
// Raw filesystem notifications can arrive rapidly and may represent changes
// produced either locally or by an incoming synchronization. This handler
// filters temporary and remote-generated events before scheduling local work.
func (app *App) HandleFileEvent(ev fsnotify.Event) {
	// Work with the final path component first because temporary editor files
	// can be rejected before any more expensive processing occurs.
	baseName := filepath.Base(ev.Name)
	if isTransientEditorFile(baseName) {
		fmt.Println("IGNORED temporary file:", baseName)
		return
	}

	// Watcher implementation: Nisham Karki
	// Serialize watcher decisions with other file-processing operations.
	// This reduces races between local watcher events, incoming remote applies,
	// archive actions, reconstruction, and manual workspace operations.
	app.fileProcessingMutex.Lock()
	defer app.fileProcessingMutex.Unlock()

	// Ignore events caused by FileSync applying a remote file. Without this
	// guard, an incoming synchronization could be detected as a new local edit
	// and immediately sent back to the peer, creating a synchronization loop.
	if app.matchesRemoteFile(ev.Name) {
		return
	}

	// Prefer a workspace-relative label for logs and frontend notifications.
	// Falling back to the basename still provides a useful label when the path
	// cannot safely be expressed relative to Synced Files.
	displayLabel := baseName
	if app.syncFolderPath != "" {
		if rel, err := filepath.Rel(app.syncFolderPath, ev.Name); err == nil && rel != "." && !strings.HasPrefix(rel, "..") {
			displayLabel = filepath.ToSlash(rel)
		}
	}

	// Creation can represent either a new directory or a regular file.
	if ev.Op&fsnotify.Create != 0 {
		fmt.Println("CREATE:", displayLabel)

		// A newly created directory must be watched recursively because fsnotify
		// does not automatically begin monitoring its descendants.
		if info, statErr := os.Stat(ev.Name); statErr == nil && info.IsDir() {
			app.watchAddedDirectory(ev.Name)
			runtime.EventsEmit(app.ctx, "file-change", "Created folder: "+displayLabel)
			return
		}

		// New files are not processed immediately. Scheduling allows editors and
		// copy operations time to finish writing before FileSync reads the file.
		app.ScheduleFileProcessing(ev.Name)

		// Santosh Tripathee: a restored file already gets a "Restored" line
		// Avoid emitting a second generic creation message when Archive restore
		// has already produced its own user-facing event.
		if !wasJustRestored(ev.Name) {
			runtime.EventsEmit(app.ctx, "file-change", "Created: "+displayLabel)
		}
	}

	// Write events represent modifications to existing files, but directory
	// metadata changes do not require chunking or version creation.
	if ev.Op&fsnotify.Write != 0 {
		if info, statErr := os.Stat(ev.Name); statErr == nil && info.IsDir() {
			return
		}

		fmt.Println("WRITE:", displayLabel)

		// Debounce the modified file because one save action can produce several
		// fsnotify write events in quick succession.
		app.ScheduleFileProcessing(ev.Name)
		runtime.EventsEmit(app.ctx, "file-change", "Modified: "+displayLabel)
	}

	// Santosh Tripathee: renames/moves/deletes trigger a delayed archive check.
	// Rename events may be produced by a move or by editors that save through
	// replacement. Delay archive handling so FileSync can determine whether the
	// original path truly disappeared.
	if ev.Op&fsnotify.Rename != 0 {
		fmt.Println("RENAME:", baseName)
		app.scheduleArchiveCheck(ev.Name, "renamed or moved")
	}

	// Removal is also delayed before archiving so intentional FileSync moves,
	// restores, or other suppressed operations are not archived accidentally.
	if ev.Op&fsnotify.Remove != 0 {
		fmt.Println("REMOVE:", baseName)
		app.scheduleArchiveCheck(ev.Name, "deleted")
	}
}

// watchAddedDirectory registers a newly created directory tree with fsnotify
// and schedules any regular files already present inside it for processing.
//
// This is important when an entire populated directory is copied into Synced Files:
// fsnotify reports the directory creation, but its existing children still need
// watcher registrations and normal FileSync processing.
func (app *App) watchAddedDirectory(dirPath string) {
	// Nothing can be registered until the application watcher has been created.
	if app.fileWatcher == nil {
		return
	}

	// Walk the complete new subtree. Directories receive watcher registrations
	// while regular files enter the standard debounced processing pipeline.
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
//
// Editors commonly generate several create/write notifications for one logical
// save. FileSync keeps one timer per path and resets it whenever another event
// arrives, so processing begins only after activity has been quiet for 700 ms.
func (app *App) ScheduleFileProcessing(filePath string) {
	// Protect the shared timer map because watcher events and timer callbacks
	// can run concurrently on different goroutines.
	app.timerMutex.Lock()

	// Lazily create the timer map when the first file event is scheduled.
	if app.fileTimers == nil {
		app.fileTimers = make(map[string]*time.Timer)
	}

	// Stop any pending timer for this same file. The new event replaces it and
	// restarts the debounce window from the latest observed write.
	if prior, ok := app.fileTimers[filePath]; ok {
		prior.Stop()
	}

	// After 700 ms without another reset, remove the timer entry and perform the
	// actual metadata, chunking, reconstruction, and optional sync work.
	app.fileTimers[filePath] = time.AfterFunc(700*time.Millisecond, func() {
		app.timerMutex.Lock()
		delete(app.fileTimers, filePath)
		app.timerMutex.Unlock()

		app.processDebouncedFile(filePath)
	})

	app.timerMutex.Unlock()
}

// processDebouncedFile performs FileSync processing after a local file has remained stable
// for the debounce period.
//
// The file is validated again because it may have been deleted, renamed, or
// replaced while the timer was waiting. Valid files are prepared for sync,
// reconstructed for integrity verification, and optionally auto-synchronized.
func (app *App) processDebouncedFile(filePath string) {
	// Serialize this processing pass with watcher, archive, and remote-apply work.
	app.fileProcessingMutex.Lock()
	defer app.fileProcessingMutex.Unlock()

	// Recheck the remote-file suppression state because the event may have been
	// scheduled before an incoming synchronization finished applying the file.
	if app.matchesRemoteFile(filePath) {
		return
	}

	// The file may no longer exist after the debounce period because editors
	// frequently rename or replace temporary save files.
	info, err := os.Stat(filePath)
	if err != nil {
		fmt.Println("File no longer exists:", filepath.Base(filePath))
		return
	}

	// Directories are handled by watcher registration rather than file chunking.
	if info.IsDir() {
		return
	}

	fmt.Println("PROCESSING:", filepath.Base(filePath))

	// Watcher: Nisham Karki.
	// Convert the absolute watcher path back into FileSync's relative workspace
	// identifier before updating metadata or chunk storage.
	rel, err := filepath.Rel(app.syncFolderPath, filePath)
	if err != nil {
		return
	}

	// Validate the relative path again before using it as a FileSync file ID.
	// This ensures a watcher event can never make processing escape Synced Files.
	relSlash, err := validateSyncedRelativePath(filepath.ToSlash(rel))
	if err != nil {
		return
	}

	// Build the latest local snapshot for this file. prepareFileForSync handles
	// version metadata, chunking, chunk hashes, and the data required by later
	// synchronization operations.
	if _, _, err := app.prepareFileForSync(relSlash); err != nil {
		fmt.Println("File processing error:", err)
		return
	}

	// Santosh Tripathee: the file exists again, so its record is active.
	// Clear a previous archive marker when a path that had been removed is now
	// present again in the active workspace.
	app.clearArchivedMark(relSlash)

	// Reconstruct the freshly prepared chunks and verify integrity before allowing
	// the change to continue into automatic synchronization.
	if err := app.ReconstructFile(relSlash); err != nil {
		fmt.Println("File reconstruction error:", err)
		return
	}

	// Auto-sync runs asynchronously only after local processing and reconstruction
	// succeeded. Manual mode leaves the verified change ready for explicit sync.
	if app.GetAutoSync() {
		go app.autoSyncChangedFile(relSlash)
	}
}
