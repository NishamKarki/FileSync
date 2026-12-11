// Author: Santosh Tripathee
//
// The conflict screen lists open records and dispatches a user choice through the corresponding
// filesystem action before recording the resolution.

package main

import (
	"fmt"
	"path/filepath"

	"github.com/wailsapp/wails/v2/pkg/runtime"
)

// GetOpenFileConflicts returns all open conflict records for the Conflicts panel.
//
// Only unresolved conflicts are exposed here so the frontend does not have to
// filter historical records itself.
func (fileSyncApp *App) GetOpenFileConflicts() ([]ConflictRecord, error) {
	// The conflict list is backed by SQLite, so the UI cannot load it until
	// the application's metadata database is available.
	if fileSyncApp.syncMetadataDatabase == nil {
		return nil, fmt.Errorf("metadata database is unavailable")
	}

	// Keep the database filtering and ordering logic in the shared conflict
	// persistence helper rather than duplicating SQL in the UI-facing method.
	return ListOpenConflicts(fileSyncApp.syncMetadataDatabase)
}

// Supported conflict resolution actions initiated by the user.
//
// These string values are shared with the frontend and are also persisted as
// the recorded resolution choice in the conflicts table.
const (
	KeepMineChoice    = "keep-mine"
	UseIncomingChoice = "use-incoming"
	KeepBothChoice    = "keep-both"
)

// ConflictResolution describes the outcome returned to the UI after resolving a conflict.
//
// Message supplies a user-facing explanation, while Saved identifies where each retained version
// can now be found on disk.
type ConflictResolution struct {
	ResolvedConflictFileID    string         `json:"fileId"`
	ConflictResolutionMessage string         `json:"message"`
	SavedConflictVersions     []SavedVersion `json:"saved"`
}

// SavedVersion identifies where one side of a resolved conflict is stored in local storage.
//
// The owner label identifies which revision came from the workspace and which came from the peer so the
// frontend can clearly explain which version was kept in each location.
type SavedVersion struct {
	SavedVersionOwner string `json:"owner"`
	SavedVersionPath  string `json:"path"`
}

// ResolveFileVersionConflict records the choice in SQLite after the selected filesystem operation succeeds.
//
// The filesystem change is intentionally performed before MarkConflictResolved.
// This prevents FileSync from marking a conflict resolved when the requested
// copy, backup, or replacement operation failed.
func (fileSyncApp *App) ResolveFileVersionConflict(conflictRecordID int64, requestedResolutionChoice string) (ConflictResolution, error) {
	var currentSyncOutcome ConflictResolution

	// PreserveConflictingRevisions resolution depends on both persisted conflict metadata and file
	// version state, so refuse the operation until SQLite is available.
	if fileSyncApp.syncMetadataDatabase == nil {
		return currentSyncOutcome, fmt.Errorf("metadata database is unavailable")
	}

	// Serialize conflict resolution with watcher processing and received file application. Without
	// this lock, another filesystem event could change the active file while the user's resolution
	// is being applied.
	fileSyncApp.fileProcessingMutex.Lock()
	defer fileSyncApp.fileProcessingMutex.Unlock()

	// Reload the conflict from SQLite instead of trusting stale frontend data.
	// GetOpenConflict also ensures the conflict has not already been resolved.
	selectedConflictRecord, currentOperationError := GetOpenConflict(fileSyncApp.syncMetadataDatabase, conflictRecordID)
	if currentOperationError != nil {
		return currentSyncOutcome, currentOperationError
	}

	// Perform the actual file operation selected by the user. This may leave the local file
	// untouched, replace it with the received version, or create a second conflict copy inside
	// Synced Files.
	operationResultSummary, wasArchiveSaved, currentOperationError := fileSyncApp.applyConflictChoice(selectedConflictRecord, requestedResolutionChoice)
	if currentOperationError != nil {
		return currentSyncOutcome, currentOperationError
	}

	// Save the decision only once all required filesystem work completed. MarkConflictResolved
	// also updates the last agreed revision hash when the received version becomes the accepted
	// active copy.
	if currentOperationError := MarkConflictResolved(fileSyncApp.syncMetadataDatabase, selectedConflictRecord, requestedResolutionChoice); currentOperationError != nil {
		return currentSyncOutcome, currentOperationError
	}

	// Assemble the result returned to the frontend so the user can see exactly what happened and
	// where the preserved versions are now stored.
	currentSyncOutcome.ResolvedConflictFileID = selectedConflictRecord.ConflictingFileID
	currentSyncOutcome.SavedConflictVersions = wasArchiveSaved
	currentSyncOutcome.ConflictResolutionMessage = operationResultSummary + fmt.Sprintf(" Sync %s to the other device so it gets your decision.", selectedConflictRecord.ConflictingFileID)

	// Log the resolution in FileSync's activity log for later inspection.
	fileSyncApp.emitSystemLog("info", "Conflict", fmt.Sprintf("Resolved conflict for %s using %s", selectedConflictRecord.ConflictingFileID, requestedResolutionChoice))

	// Notify the conflict panel only when the desktop runtime is active.
	// The frontend can then refresh its list and remove the resolved entry.
	if fileSyncApp.desktopRuntimeContext != nil && fileSyncApp.desktopRuntimeContext.Value("events") != nil {
		runtime.EventsEmit(fileSyncApp.desktopRuntimeContext, "conflict-resolved", selectedConflictRecord.ConflictingFileID)
	}

	return currentSyncOutcome, nil
}

// applyConflictChoice performs the filesystem operation associated with one
// supported conflict-resolution choice and reports which versions were preserved.
//
// Database state is deliberately not modified here. The caller records the
// resolution only after this function returns successfully.
func (fileSyncApp *App) applyConflictChoice(selectedConflictRecord ConflictRecord, requestedResolutionChoice string) (string, []SavedVersion, error) {
	switch requestedResolutionChoice {
	case KeepMineChoice:
		// Keep Mine performs no replacement. The current Synced Files version
		// remains active while the peer's incoming copy stays preserved in the
		// conflict directory for reference or manual recovery.
		statusMessageText := fmt.Sprintf("Kept your version of %s. The other device's version stays archived in Synced Files Conflict.", selectedConflictRecord.ConflictingFileID)
		wasArchiveSaved := []SavedVersion{
			{SavedVersionOwner: "mine", SavedVersionPath: filepath.Join("Synced Files", selectedConflictRecord.ConflictingFileID)},
			{SavedVersionOwner: "other", SavedVersionPath: selectedConflictRecord.SavedConflictCopyPath},
		}
		return statusMessageText, wasArchiveSaved, nil

	case UseIncomingChoice:
		// Replace the active local file with the verified incoming copy.
		// useIncomingVersion first preserves the current local file in the
		// conflict directory and verifies the local file did not change.
		localBackupName, currentOperationError := fileSyncApp.useIncomingVersion(selectedConflictRecord)
		if currentOperationError != nil {
			return "", nil, currentOperationError
		}

		// After replacement, the peer version occupies the normal workspace
		// location while the former local version remains available as backup.
		statusMessageText := fmt.Sprintf("%s now has the other device's version. Your previous version was saved as %s in Synced Files Conflict.", selectedConflictRecord.ConflictingFileID, localBackupName)
		wasArchiveSaved := []SavedVersion{
			{SavedVersionOwner: "other", SavedVersionPath: filepath.Join("Synced Files", selectedConflictRecord.ConflictingFileID)},
			{SavedVersionOwner: "mine", SavedVersionPath: filepath.Join("Synced Files Conflict", localBackupName)},
		}
		return statusMessageText, wasArchiveSaved, nil

	case KeepBothChoice:
		// Keep the current local file under its original name and promote the
		// verified incoming copy into Synced Files under a unique conflict-copy name.
		renamedConflictCopy, currentOperationError := fileSyncApp.keepBothVersions(selectedConflictRecord)
		if currentOperationError != nil {
			return "", nil, currentOperationError
		}

		// Both versions are now normal workspace files, allowing the user to
		// inspect, rename, merge, or synchronize them independently.
		statusMessageText := fmt.Sprintf("Kept both: your version stays as %s, and the other device's version is now %s.", selectedConflictRecord.ConflictingFileID, renamedConflictCopy)
		wasArchiveSaved := []SavedVersion{
			{SavedVersionOwner: "mine", SavedVersionPath: filepath.Join("Synced Files", selectedConflictRecord.ConflictingFileID)},
			{SavedVersionOwner: "other", SavedVersionPath: filepath.Join("Synced Files", renamedConflictCopy)},
		}
		return statusMessageText, wasArchiveSaved, nil

	default:
		// Refuse unknown values instead of silently falling back to one of the destructive
		// resolution options.
		return "", nil, fmt.Errorf("unknown choice %q", requestedResolutionChoice)
	}
}
