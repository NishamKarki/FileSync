///// Author: Nisham Karki
//
// Filesystem notifications feed a per-path debounce queue for Synced Files. The watcher tracks
// nested folders and routes writes, removals, and renames to the appropriate processing path.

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

// StartWorkspaceFileWatcher monitors the Synced Files directory tree for local edits and schedules sync work.
//
// fsnotify watches individual directories rather than an entire recursive tree,
// so every existing directory is registered during startup. New directories are
// added later by HandleFileEvent and watchAddedDirectory.
func (fileSyncApp *App) StartWorkspaceFileWatcher(syncFolderPath string) error {
	// Set up the shared fsnotify watcher that will remain active for the lifetime of the FileSync
	// application.
	workspaceEventWatcher, currentOperationError := fsnotify.NewWatcher()
	if currentOperationError != nil {
		return currentOperationError
	}
	fileSyncApp.workspaceFileWatcher = workspaceEventWatcher

	// Install every directory already present under Synced Files. Errors for individual paths are
	// ignored here so one inaccessible directory does not prevent the watcher from starting for
	// the rest of the workspace.
	_ = filepath.WalkDir(syncFolderPath, func(walkedEntryPath string, walkDirectoryEntry os.DirEntry, directoryWalkError error) error {
		if directoryWalkError == nil && walkDirectoryEntry.IsDir() {
			_ = workspaceEventWatcher.Add(walkedEntryPath)
		}
		return nil
	})

	fmt.Println("Watching Foldre in: ", syncFolderPath)

	// Process filesystem events asynchronously so application startup can return
	// while the watcher continues listening in the background.
	go func() {
		for watcherFileEvent := range workspaceEventWatcher.Events {
			fileSyncApp.HandleFileEvent(watcherFileEvent)
		}
	}()

	return nil
}

// isTransientEditorFile determines temporary files that should not enter FileSync's normal
// processing flow.
//
// Many editors save by creating short-lived temporary files before replacing the
// real document. Ignoring these names prevents unnecessary chunking, versioning,
// reconstruction, and UI events for files that are not intended to be synchronized.
func isTransientEditorFile(entryBaseName string) bool {
	lowercaseEntryName := strings.ToLower(entryBaseName)

	// Cover common temporary naming patterns such as "~document", ".~tmp",
	// and files using the normal .tmp extension.
	return strings.HasPrefix(entryBaseName, "~") ||
		strings.HasSuffix(lowercaseEntryName, ".~tmp") ||
		filepath.Ext(lowercaseEntryName) == ".tmp"
}

// HandleFileEvent filters fsnotify events, updates directory watches, and queues debounced processing.
//
// Raw filesystem notifications can arrive rapidly and may represent changes
// produced either locally or by an incoming synchronization. This handler
// filters temporary and remote-generated events before scheduling local work.
func (fileSyncApp *App) HandleFileEvent(watcherFileEvent fsnotify.Event) {
	// Work with the final path component first because temporary editor files
	// can be rejected before any more expensive processing occurs.
	entryBaseName := filepath.Base(watcherFileEvent.Name)
	if isTransientEditorFile(entryBaseName) {
		fmt.Println("IGNORED temporary file:", entryBaseName)
		return
	}

	// Watcher implementation: Nisham Karki
	// Serialize watcher decisions with other file-processing operations.
	// This reduces races between local watcher events, incoming remote applies,
	// archive actions, reconstruction, and manual workspace operations.
	fileSyncApp.fileProcessingMutex.Lock()
	defer fileSyncApp.fileProcessingMutex.Unlock()

	// Ignore events caused by FileSync applying a remote file. Without this
	// guard, an incoming synchronization could be detected as a new local edit
	// and immediately sent back to the peer, creating a synchronization loop.
	if fileSyncApp.matchesRemoteFile(watcherFileEvent.Name) {
		return
	}

	// Prefer a workspace-relative label for logs and frontend notifications.
	// Falling back to the basename still provides a useful label when the path
	// cannot safely be expressed relative to Synced Files.
	entryDisplayLabel := entryBaseName
	if fileSyncApp.syncFolderPath != "" {
		if relativeEntryPath, relativePathError := filepath.Rel(fileSyncApp.syncFolderPath, watcherFileEvent.Name); relativePathError == nil && relativeEntryPath != "." && !strings.HasPrefix(relativeEntryPath, "..") {
			entryDisplayLabel = filepath.ToSlash(relativeEntryPath)
		}
	}

	// Creation can represent either a new directory or a regular file.
	if watcherFileEvent.Op&fsnotify.Create != 0 {
		fmt.Println("CREATE:", entryDisplayLabel)

		// A newly created directory must be watched recursively because fsnotify
		// does not automatically begin monitoring its descendants.
		if currentFileDetails, fileStatusError := os.Stat(watcherFileEvent.Name); fileStatusError == nil && currentFileDetails.IsDir() {
			fileSyncApp.watchAddedDirectory(watcherFileEvent.Name)
			runtime.EventsEmit(fileSyncApp.desktopRuntimeContext, "file-change", "Created folder: "+entryDisplayLabel)
			return
		}

		// New files are not processed immediately. Scheduling allows editors and
		// copy operations time to finish writing before FileSync reads the file.
		fileSyncApp.ScheduleFileProcessing(watcherFileEvent.Name)

		// Santosh Tripathee: a restored file already gets a "Restored" line
		// Avoid emitting a second generic creation message when Archive restore
		// has already produced its own user-facing event.
		if !wasJustRestored(watcherFileEvent.Name) {
			runtime.EventsEmit(fileSyncApp.desktopRuntimeContext, "file-change", "Created: "+entryDisplayLabel)
		}
	}

	// Write events represent modifications to existing files, but directory
	// metadata changes do not require chunking or version creation.
	if watcherFileEvent.Op&fsnotify.Write != 0 {
		if currentFileDetails, fileStatusError := os.Stat(watcherFileEvent.Name); fileStatusError == nil && currentFileDetails.IsDir() {
			return
		}

		fmt.Println("WRITE:", entryDisplayLabel)

		// Debounce the modified file because one save action can produce several
		// fsnotify write events in quick succession.
		fileSyncApp.ScheduleFileProcessing(watcherFileEvent.Name)
		runtime.EventsEmit(fileSyncApp.desktopRuntimeContext, "file-change", "Modified: "+entryDisplayLabel)
	}

	// Santosh Tripathee: renames/moves/deletes trigger a delayed archive check.
	// Rename events may be produced by a move or by editors that save through
	// replacement. Delay archive handling so FileSync can determine whether the
	// original path truly disappeared.
	if watcherFileEvent.Op&fsnotify.Rename != 0 {
		fmt.Println("RENAME:", entryBaseName)
		fileSyncApp.scheduleArchiveCheck(watcherFileEvent.Name, "renamed or moved")
	}

	// Removal is also delayed before archiving so intentional FileSync moves,
	// restores, or other suppressed operations are not archived accidentally.
	if watcherFileEvent.Op&fsnotify.Remove != 0 {
		fmt.Println("REMOVE:", entryBaseName)
		fileSyncApp.scheduleArchiveCheck(watcherFileEvent.Name, "deleted")
	}
}

// watchAddedDirectory installs a newly created directory tree with fsnotify and schedules any
// regular files already present inside it for processing.
//
// This is important when an entire populated directory is copied into Synced Files:
// fsnotify reports the directory creation, but its existing children still need
// watcher registrations and normal FileSync processing.
func (fileSyncApp *App) watchAddedDirectory(targetDirectoryPath string) {
	// Nothing can be registered until the application watcher has been created.
	if fileSyncApp.workspaceFileWatcher == nil {
		return
	}

	// Walk the complete new subtree. Directories receive watcher registrations
	// while regular files enter the standard debounced processing pipeline.
	_ = filepath.WalkDir(targetDirectoryPath, func(walkedEntryPath string, walkDirectoryEntry os.DirEntry, directoryWalkError error) error {
		if directoryWalkError != nil {
			return nil
		}

		switch {
		case walkDirectoryEntry.IsDir():
			_ = fileSyncApp.workspaceFileWatcher.Add(walkedEntryPath)

		case walkDirectoryEntry.Type().IsRegular():
			fileSyncApp.ScheduleFileProcessing(walkedEntryPath)
		}

		return nil
	})
}

// ScheduleFileProcessing debounces rapid save bursts by waiting 700ms before chunking and versioning.
//
// Editors commonly generate several create/write notifications for one logical
// save. FileSync keeps one timer per path and resets it whenever another event
// arrives, so processing begins only after activity has been quiet for 700 ms.
func (fileSyncApp *App) ScheduleFileProcessing(targetFilePath string) {
	// Protect the shared timer map because watcher events and timer callbacks
	// can run concurrently on different goroutines.
	fileSyncApp.processingTimerMutex.Lock()

	// Lazily create the timer map when the first file event is scheduled.
	if fileSyncApp.processingTimersByPath == nil {
		fileSyncApp.processingTimersByPath = make(map[string]*time.Timer)
	}

	// Stop any pending timer for this same file. The new event replaces it and
	// restarts the debounce window from the latest observed write.
	if previousProcessingTimer, wasOperationSuccessful := fileSyncApp.processingTimersByPath[targetFilePath]; wasOperationSuccessful {
		previousProcessingTimer.Stop()
	}

	// After 700 ms without another reset, remove the timer entry and perform the
	// actual metadata, chunking, reconstruction, and optional sync work.
	fileSyncApp.processingTimersByPath[targetFilePath] = time.AfterFunc(700*time.Millisecond, func() {
		fileSyncApp.processingTimerMutex.Lock()
		delete(fileSyncApp.processingTimersByPath, targetFilePath)
		fileSyncApp.processingTimerMutex.Unlock()

		// Hand the path to the processing workflow once its debounce timer fires. A later event
		// can start another timer for the same path.
		fileSyncApp.processDebouncedFile(targetFilePath)
	})

	fileSyncApp.processingTimerMutex.Unlock()
}

// processDebouncedFile performs FileSync processing after a local file has remained stable
// for the debounce period.
//
// The file is validated again because it may have been deleted, renamed, or
// replaced while the timer was waiting. Valid files are prepared for sync,
// reconstructed for integrity verification, and optionally auto-synchronized.
func (fileSyncApp *App) processDebouncedFile(targetFilePath string) {
	// Serialize this processing pass with watcher, archive, and remote-apply work.
	fileSyncApp.fileProcessingMutex.Lock()
	defer fileSyncApp.fileProcessingMutex.Unlock()

	// Recheck the remote-file suppression state because the event may have been
	// scheduled before an incoming synchronization finished applying the file.
	if fileSyncApp.matchesRemoteFile(targetFilePath) {
		return
	}

	// The file may no longer exist after the debounce period because editors
	// frequently rename or replace temporary save files.
	currentFileDetails, fileStatError := os.Stat(targetFilePath)
	if fileStatError != nil {
		fmt.Println("File no longer exists:", filepath.Base(targetFilePath))
		return
	}

	// Directories are handled by watcher registration rather than file chunking.
	if currentFileDetails.IsDir() {
		return
	}

	fmt.Println("PROCESSING:", filepath.Base(targetFilePath))

	// Watcher: Nisham Karki.
	// Translate the absolute watcher path back into FileSync's relative workspace identifier
	// before updating metadata or chunk storage.
	relativeEntryPath, fileStatError := filepath.Rel(fileSyncApp.syncFolderPath, targetFilePath)
	if fileStatError != nil {
		return
	}

	// Check the relative path again before using it as a FileSync file ID. This ensures a watcher
	// event can never make processing escape Synced Files.
	slashRelativePath, fileStatError := validateSyncedRelativePath(filepath.ToSlash(relativeEntryPath))
	if fileStatError != nil {
		return
	}

	// Assemble the latest local snapshot for this file. prepareFileForSync handles version
	// metadata, chunking, chunk hashes, and the data required by later synchronization operations.
	if _, _, currentOperationError := fileSyncApp.prepareFileForSync(slashRelativePath); currentOperationError != nil {
		fmt.Println("File processing error:", currentOperationError)
		return
	}

	// Santosh Tripathee: the file exists again, so its record is active.
	// Clear a previous archive marker when a path that had been removed is now
	// present again in the active workspace.
	fileSyncApp.clearArchivedMark(slashRelativePath)

	// Reconstruct the freshly prepared chunks and verify integrity before allowing
	// the change to continue into automatic synchronization.
	if currentOperationError := fileSyncApp.ReconstructStoredFileContents(slashRelativePath); currentOperationError != nil {
		fmt.Println("File reconstruction error:", currentOperationError)
		return
	}

	// Auto-sync runs asynchronously only after local processing and reconstruction
	// succeeded. Manual mode leaves the verified change ready for explicit sync.
	if fileSyncApp.GetAutoSync() {
		go fileSyncApp.autoSyncChangedFile(slashRelativePath)
	}
}
