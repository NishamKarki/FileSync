// Author: Santosh Tripathee

// Wails exposes the saved conflict list and applies resolution requests from the workspace.
// Decisions are recorded after the corresponding filesystem work succeeds.

package main

import (
	"fmt"
	"path/filepath"

	"github.com/wailsapp/wails/v2/pkg/runtime"
)

// GetConflicts returns all open conflict records for the Conflicts panel.
//
// Only unresolved conflicts are exposed here so the frontend does not have to
// filter historical records itself.
func (fileSyncApplication *App) GetConflicts() ([]ConflictRecord, error) {
	// The conflict list is backed by SQLite, so the UI cannot load it until
	// the application's metadata database is available.
	if fileSyncApplication.localMetadataDatabase == nil {
		return nil, fmt.Errorf("metadata database is unavailable")
	}

	// Keep the database filtering and ordering logic in the shared conflict
	// persistence helper rather than duplicating SQL in the UI-facing method.
	return ListOpenConflicts(fileSyncApplication.localMetadataDatabase)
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
// Message provides a user-facing explanation, while Saved identifies where
// each retained version can now be found on disk.
type ConflictResolution struct {
	FileID  string         `json:"fileId"`
	Message string         `json:"message"`
	Saved   []SavedVersion `json:"saved"`
}

// SavedVersion identifies where one side of a resolved conflict is stored on disk.
//
// Owner distinguishes the local user's copy from the incoming peer copy so the
// frontend can clearly explain which version was kept in each location.
type SavedVersion struct {
	Owner string `json:"owner"`
	Path  string `json:"path"`
}

// ResolveConflict executes the chosen file-system action first and persists the DB decision only on success.
//
// The filesystem change is intentionally performed before MarkConflictResolved.
// This prevents FileSync from marking a conflict resolved when the requested
// copy, backup, or replacement operation failed.
func (fileSyncApplication *App) ResolveConflict(activeConflictID int64, resolveConflictChoice string) (ConflictResolution, error) {
	var resolveConflictOutcome ConflictResolution

	// Conflict resolution depends on both persisted conflict metadata and file
	// version state, so refuse the operation until SQLite is available.
	if fileSyncApplication.localMetadataDatabase == nil {
		return resolveConflictOutcome, fmt.Errorf("metadata database is unavailable")
	}

	// Serialize conflict resolution with watcher processing and incoming file
	// application. Without this lock, another filesystem event could change the
	// active file while the user's resolution is being applied.
	fileSyncApplication.fileProcessingMutex.Lock()
	defer fileSyncApplication.fileProcessingMutex.Unlock()

	// Reload the conflict from SQLite instead of trusting stale frontend data.
	// GetOpenConflict also ensures the conflict has not already been resolved.
	currentListEntry, getOpenError := GetOpenConflict(fileSyncApplication.localMetadataDatabase, activeConflictID)
	if getOpenError != nil {
		return resolveConflictOutcome, getOpenError
	}

	// Perform the actual file operation selected by the user.
	// This may leave the local file untouched, replace it with the incoming
	// version, or create a second conflict copy inside Synced Files.
	conflictChoiceSummary, conflictChoiceSaved, getOpenError := fileSyncApplication.applyConflictChoice(currentListEntry, resolveConflictChoice)
	if getOpenError != nil {
		return resolveConflictOutcome, getOpenError
	}

	// Persist the decision only after all required filesystem work completed.
	// MarkConflictResolved also updates the shared base hash when the incoming
	// version becomes the accepted active copy.
	if markConflictError := MarkConflictResolved(fileSyncApplication.localMetadataDatabase, currentListEntry, resolveConflictChoice); markConflictError != nil {
		return resolveConflictOutcome, markConflictError
	}

	// Build the result returned to the frontend so the user can see exactly
	// what happened and where the preserved versions are now stored.
	resolveConflictOutcome.FileID = currentListEntry.FileID
	resolveConflictOutcome.Saved = conflictChoiceSaved
	resolveConflictOutcome.Message = conflictChoiceSummary + fmt.Sprintf(" Sync %s to the other device so it gets your decision.", currentListEntry.FileID)

	// Record the resolution in FileSync's activity log for later inspection.
	fileSyncApplication.emitSystemLog("info", "Conflict", fmt.Sprintf("Resolved conflict for %s using %s", currentListEntry.FileID, resolveConflictChoice))

	// Notify the conflict panel only when the desktop runtime is active.
	// The frontend can then refresh its list and remove the resolved entry.
	if fileSyncApplication.wailsRuntimeContext != nil && fileSyncApplication.wailsRuntimeContext.Value("events") != nil {
		runtime.EventsEmit(fileSyncApplication.wailsRuntimeContext, "conflict-resolved", currentListEntry.FileID)
	}

	return resolveConflictOutcome, nil
}

// applyConflictChoice performs the filesystem operation associated with one
// supported conflict-resolution choice and reports which versions were preserved.
//
// Database state is deliberately not modified here. The caller records the
// resolution only after this function returns successfully.
func (fileSyncApplication *App) applyConflictChoice(currentListEntry ConflictRecord, conflictChoiceChoice string) (string, []SavedVersion, error) {
	switch conflictChoiceChoice {
	case KeepMineChoice:
		// Keep Mine performs no replacement. The current Synced Files version
		// remains active while the peer's incoming copy stays preserved in the
		// conflict directory for reference or manual recovery.
		conflictChoiceMsg := fmt.Sprintf("Kept your version of %s. The other device's version stays archived in Synced Files Conflict.", currentListEntry.FileID)
		conflictChoiceSaved := []SavedVersion{
			{Owner: "mine", Path: filepath.Join("Synced Files", currentListEntry.FileID)},
			{Owner: "other", Path: currentListEntry.ConflictCopy},
		}
		return conflictChoiceMsg, conflictChoiceSaved, nil

	case UseIncomingChoice:
		// Replace the active local file with the verified incoming copy.
		// useIncomingVersion first preserves the current local file in the
		// conflict directory and verifies the local file did not change.
		activeBackupName, useIncomingError := fileSyncApplication.useIncomingVersion(currentListEntry)
		if useIncomingError != nil {
			return "", nil, useIncomingError
		}

		// After replacement, the peer version occupies the normal workspace
		// location while the former local version remains available as backup.
		currentOperationMsg := fmt.Sprintf("%s now has the other device's version. Your previous version was saved as %s in Synced Files Conflict.", currentListEntry.FileID, activeBackupName)
		currentOperationSaved := []SavedVersion{
			{Owner: "other", Path: filepath.Join("Synced Files", currentListEntry.FileID)},
			{Owner: "mine", Path: filepath.Join("Synced Files Conflict", activeBackupName)},
		}
		return currentOperationMsg, currentOperationSaved, nil

	case KeepBothChoice:
		// Keep the current local file under its original name and promote the
		// verified incoming copy into Synced Files under a unique conflict-copy name.
		activeRenamedCopy, keepBothError := fileSyncApplication.keepBothVersions(currentListEntry)
		if keepBothError != nil {
			return "", nil, keepBothError
		}

		// Both versions are now normal workspace files, allowing the user to
		// inspect, rename, merge, or synchronize them independently.
		activeChoiceMsg := fmt.Sprintf("Kept both: your version stays as %s, and the other device's version is now %s.", currentListEntry.FileID, activeRenamedCopy)
		activeChoiceSaved := []SavedVersion{
			{Owner: "mine", Path: filepath.Join("Synced Files", currentListEntry.FileID)},
			{Owner: "other", Path: filepath.Join("Synced Files", activeRenamedCopy)},
		}
		return activeChoiceMsg, activeChoiceSaved, nil

	default:
		// Reject unknown values instead of silently falling back to one of the
		// destructive resolution options.
		return "", nil, fmt.Errorf("unknown choice %q", conflictChoiceChoice)
	}
}
