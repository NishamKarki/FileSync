// Author: Nisham Karki

// Filesystem events drive the local snapshot and archive workflows.
// Debouncing lets editor saves settle before FileSync reads a changed file.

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
func (fileSyncApplication *App) FileWatcher(syncFolderPath string) error {
	// Create the shared fsnotify watcher that will remain active for the lifetime
	// of the FileSync application.
	newWatcherWatcher, newWatcherError := fsnotify.NewWatcher()
	if newWatcherError != nil {
		return newWatcherError
	}
	fileSyncApplication.workspaceChangeWatcher = newWatcherWatcher

	// Register every directory already present under Synced Files.
	// Errors for individual paths are ignored here so one inaccessible directory
	// does not prevent the watcher from starting for the rest of the workspace.
	_ = filepath.WalkDir(syncFolderPath, func(fileWatcherP string, fileWatcherD os.DirEntry, watcherWalkErr error) error {
		if watcherWalkErr == nil && fileWatcherD.IsDir() {
			_ = newWatcherWatcher.Add(fileWatcherP)
		}
		return nil
	})

	fmt.Println("Watching Foldre in: ", syncFolderPath)

	// Process filesystem events asynchronously so application startup can return
	// while the watcher continues listening in the background.
	go func() {
		for currentWatcherEvent := range newWatcherWatcher.Events {
			fileSyncApplication.HandleFileEvent(currentWatcherEvent)
		}
	}()

	return nil
}

// isEditorTemporary identifies temporary files that should not enter FileSync's normal processing flow.
//
// Many editors save by creating short-lived temporary files before replacing the
// real document. Ignoring these names prevents unnecessary chunking, versioning,
// reconstruction, and UI events for files that are not intended to be synchronized.
func isEditorTemporary(watcherBaseName string) bool {
	toLowerLower := strings.ToLower(watcherBaseName)

	// Cover common temporary naming patterns such as "~document", ".~tmp",
	// and files using the normal .tmp extension.
	return strings.HasPrefix(watcherBaseName, "~") ||
		strings.HasSuffix(toLowerLower, ".~tmp") ||
		filepath.Ext(toLowerLower) == ".tmp"
}

// HandleFileEvent filters fsnotify events, updates directory watches, and queues debounced processing.
//
// Raw filesystem notifications can arrive rapidly and may represent changes
// produced either locally or by an incoming synchronization. This handler
// filters temporary and remote-generated events before scheduling local work.
func (fileSyncApplication *App) HandleFileEvent(currentWatcherEvent fsnotify.Event) {
	// Work with the final path component first because temporary editor files
	// can be rejected before any more expensive processing occurs.
	watcherBaseName := filepath.Base(currentWatcherEvent.Name)
	if isEditorTemporary(watcherBaseName) {
		fmt.Println("IGNORED temporary file:", watcherBaseName)
		return
	}

	// Watcher implementation: Nisham Karki
	// Serialize watcher decisions with other file-processing operations.
	// This reduces races between local watcher events, incoming remote applies,
	// archive actions, reconstruction, and manual workspace operations.
	fileSyncApplication.fileProcessingMutex.Lock()
	defer fileSyncApplication.fileProcessingMutex.Unlock()

	// Ignore events caused by FileSync applying a remote file. Without this
	// guard, an incoming synchronization could be detected as a new local edit
	// and immediately sent back to the peer, creating a synchronization loop.
	if fileSyncApplication.matchesRemoteFile(currentWatcherEvent.Name) {
		return
	}

	// Prefer a workspace-relative label for logs and frontend notifications.
	// Falling back to the basename still provides a useful label when the path
	// cannot safely be expressed relative to Synced Files.
	watcherDisplayLabel := watcherBaseName
	if fileSyncApplication.syncFolderPath != "" {
		if relativeFilePath, operationRelError := filepath.Rel(fileSyncApplication.syncFolderPath, currentWatcherEvent.Name); operationRelError == nil && relativeFilePath != "." && !strings.HasPrefix(relativeFilePath, "..") {
			watcherDisplayLabel = filepath.ToSlash(relativeFilePath)
		}
	}

	// Creation can represent either a new directory or a regular file.
	if currentWatcherEvent.Op&fsnotify.Create != 0 {
		fmt.Println("CREATE:", watcherDisplayLabel)

		// A newly created directory must be watched recursively because fsnotify
		// does not automatically begin monitoring its descendants.
		if fileEventInfo, operationStatError := os.Stat(currentWatcherEvent.Name); operationStatError == nil && fileEventInfo.IsDir() {
			fileSyncApplication.watchAddedDirectory(currentWatcherEvent.Name)
			runtime.EventsEmit(fileSyncApplication.wailsRuntimeContext, "file-change", "Created folder: "+watcherDisplayLabel)
			return
		}

		// New files are not processed immediately. Scheduling allows editors and
		// copy operations time to finish writing before FileSync reads the file.
		fileSyncApplication.ScheduleFileProcessing(currentWatcherEvent.Name)

		// Santosh Tripathee: a restored file already gets a "Restored" line
		// Avoid emitting a second generic creation message when Archive restore
		// has already produced its own user-facing event.
		if !wasJustRestored(currentWatcherEvent.Name) {
			runtime.EventsEmit(fileSyncApplication.wailsRuntimeContext, "file-change", "Created: "+watcherDisplayLabel)
		}
	}

	// Write events represent modifications to existing files, but directory
	// metadata changes do not require chunking or version creation.
	if currentWatcherEvent.Op&fsnotify.Write != 0 {
		if watcherInfoValue, watcherStatErr := os.Stat(currentWatcherEvent.Name); watcherStatErr == nil && watcherInfoValue.IsDir() {
			return
		}

		fmt.Println("WRITE:", watcherDisplayLabel)

		// Debounce the modified file because one save action can produce several
		// fsnotify write events in quick succession.
		fileSyncApplication.ScheduleFileProcessing(currentWatcherEvent.Name)
		runtime.EventsEmit(fileSyncApplication.wailsRuntimeContext, "file-change", "Modified: "+watcherDisplayLabel)
	}

	// Santosh Tripathee: renames/moves/deletes trigger a delayed archive check.
	// Rename events may be produced by a move or by editors that save through
	// replacement. Delay archive handling so FileSync can determine whether the
	// original path truly disappeared.
	if currentWatcherEvent.Op&fsnotify.Rename != 0 {
		fmt.Println("RENAME:", watcherBaseName)
		fileSyncApplication.scheduleArchiveCheck(currentWatcherEvent.Name, "renamed or moved")
	}

	// Removal is also delayed before archiving so intentional FileSync moves,
	// restores, or other suppressed operations are not archived accidentally.
	if currentWatcherEvent.Op&fsnotify.Remove != 0 {
		fmt.Println("REMOVE:", watcherBaseName)
		fileSyncApplication.scheduleArchiveCheck(currentWatcherEvent.Name, "deleted")
	}
}

// watchAddedDirectory registers a newly created directory tree with fsnotify
// and schedules any regular files already present inside it for processing.
//
// This is important when an entire populated directory is copied into Synced Files:
// fsnotify reports the directory creation, but its existing children still need
// watcher registrations and normal FileSync processing.
func (fileSyncApplication *App) watchAddedDirectory(watcherDirPath string) {
	// Nothing can be registered until the application watcher has been created.
	if fileSyncApplication.workspaceChangeWatcher == nil {
		return
	}

	// Walk the complete new subtree. Directories receive watcher registrations
	// while regular files enter the standard debounced processing pipeline.
	_ = filepath.WalkDir(watcherDirPath, func(addedDirectoryP string, addedDirectoryD os.DirEntry, watcherWalkErr error) error {
		if watcherWalkErr != nil {
			return nil
		}

		switch {
		case addedDirectoryD.IsDir():
			_ = fileSyncApplication.workspaceChangeWatcher.Add(addedDirectoryP)

		case addedDirectoryD.Type().IsRegular():
			fileSyncApplication.ScheduleFileProcessing(addedDirectoryP)
		}

		return nil
	})
}

// ScheduleFileProcessing debounces rapid save bursts by waiting 700ms before chunking and versioning.
//
// Editors commonly generate several create/write notifications for one logical
// save. FileSync keeps one timer per path and resets it whenever another event
// arrives, so processing begins only after activity has been quiet for 700 ms.
func (fileSyncApplication *App) ScheduleFileProcessing(workspaceFilePath string) {
	// Protect the shared timer map because watcher events and timer callbacks
	// can run concurrently on different goroutines.
	fileSyncApplication.fileTimerMutex.Lock()

	// Lazily create the timer map when the first file event is scheduled.
	if fileSyncApplication.pendingFileTimers == nil {
		fileSyncApplication.pendingFileTimers = make(map[string]*time.Timer)
	}

	// Stop any pending timer for this same file. The new event replaces it and
	// restarts the debounce window from the latest observed write.
	if fileTimersPrior, hasMatchingValue := fileSyncApplication.pendingFileTimers[workspaceFilePath]; hasMatchingValue {
		fileTimersPrior.Stop()
	}

	// After 700 ms without another reset, remove the timer entry and perform the
	// actual metadata, chunking, reconstruction, and optional sync work.
	fileSyncApplication.pendingFileTimers[workspaceFilePath] = time.AfterFunc(700*time.Millisecond, func() {
		fileSyncApplication.fileTimerMutex.Lock()
		delete(fileSyncApplication.pendingFileTimers, workspaceFilePath)
		fileSyncApplication.fileTimerMutex.Unlock()

		fileSyncApplication.processDebouncedFile(workspaceFilePath)
	})

	fileSyncApplication.fileTimerMutex.Unlock()
}

// processDebouncedFile performs FileSync processing after a local file has remained stable
// for the debounce period.
//
// The file is validated again because it may have been deleted, renamed, or
// replaced while the timer was waiting. Valid files are prepared for sync,
// reconstructed for integrity verification, and optionally auto-synchronized.
func (fileSyncApplication *App) processDebouncedFile(workspaceFilePath string) {
	// Serialize this processing pass with watcher, archive, and remote-apply work.
	fileSyncApplication.fileProcessingMutex.Lock()
	defer fileSyncApplication.fileProcessingMutex.Unlock()

	// Recheck the remote-file suppression state because the event may have been
	// scheduled before an incoming synchronization finished applying the file.
	if fileSyncApplication.matchesRemoteFile(workspaceFilePath) {
		return
	}

	// The file may no longer exist after the debounce period because editors
	// frequently rename or replace temporary save files.
	debouncedFileInfo, operationStatError := os.Stat(workspaceFilePath)
	if operationStatError != nil {
		fmt.Println("File no longer exists:", filepath.Base(workspaceFilePath))
		return
	}

	// Directories are handled by watcher registration rather than file chunking.
	if debouncedFileInfo.IsDir() {
		return
	}

	fmt.Println("PROCESSING:", filepath.Base(workspaceFilePath))

	// Watcher: Nisham Karki.
	// Convert the absolute watcher path back into FileSync's relative workspace
	// identifier before updating metadata or chunk storage.
	relativeFilePath, operationStatError := filepath.Rel(fileSyncApplication.syncFolderPath, workspaceFilePath)
	if operationStatError != nil {
		return
	}

	// Validate the relative path again before using it as a FileSync file ID.
	// This ensures a watcher event can never make processing escape Synced Files.
	normalizedRelativePath, operationStatError := validateWorkspacePath(filepath.ToSlash(relativeFilePath))
	if operationStatError != nil {
		return
	}

	// Build the latest local snapshot for this file. prepareSyncFile handles
	// version metadata, chunking, chunk hashes, and the data required by later
	// synchronization operations.
	if _, _, prepareSyncError := fileSyncApplication.buildFileSnapshot(normalizedRelativePath); prepareSyncError != nil {
		fmt.Println("File processing error:", prepareSyncError)
		return
	}

	// Santosh Tripathee: the file exists again, so its record is active.
	// Clear a previous archive marker when a path that had been removed is now
	// present again in the active workspace.
	fileSyncApplication.clearArchivedMark(normalizedRelativePath)

	// Reconstruct the freshly prepared chunks and verify integrity before allowing
	// the change to continue into automatic synchronization.
	if reconstructFileError := fileSyncApplication.ReconstructFile(normalizedRelativePath); reconstructFileError != nil {
		fmt.Println("File reconstruction error:", reconstructFileError)
		return
	}

	// Auto-sync runs asynchronously only after local processing and reconstruction
	// succeeded. Manual mode leaves the verified change ready for explicit sync.
	if fileSyncApplication.GetAutoSync() {
		go fileSyncApplication.syncWatchedFile(normalizedRelativePath)
	}
}
