// Author: Santosh Tripathee
//
// Conflict-resolution actions exposed to the FileSync desktop UI.
//
// This file translates a user's conflict choice into the corresponding
// filesystem operation, records the successful decision in SQLite, and
// reports which versions remain available after resolution.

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
func (app *App) GetConflicts() ([]ConflictRecord, error) {
	// The conflict list is backed by SQLite, so the UI cannot load it until
	// the application's metadata database is available.
	if app.db == nil {
		return nil, fmt.Errorf("metadata database is unavailable")
	}

	// Keep the database filtering and ordering logic in the shared conflict
	// persistence helper rather than duplicating SQL in the UI-facing method.
	return ListOpenConflicts(app.db)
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
func (app *App) ResolveConflict(conflictID int64, choice string) (ConflictResolution, error) {
	var outcome ConflictResolution

	// Conflict resolution depends on both persisted conflict metadata and file
	// version state, so refuse the operation until SQLite is available.
	if app.db == nil {
		return outcome, fmt.Errorf("metadata database is unavailable")
	}

	// Serialize conflict resolution with watcher processing and incoming file
	// application. Without this lock, another filesystem event could change the
	// active file while the user's resolution is being applied.
	app.fileProcessingMutex.Lock()
	defer app.fileProcessingMutex.Unlock()

	// Reload the conflict from SQLite instead of trusting stale frontend data.
	// GetOpenConflict also ensures the conflict has not already been resolved.
	entry, err := GetOpenConflict(app.db, conflictID)
	if err != nil {
		return outcome, err
	}

	// Perform the actual file operation selected by the user.
	// This may leave the local file untouched, replace it with the incoming
	// version, or create a second conflict copy inside Synced Files.
	summary, saved, err := app.applyConflictChoice(entry, choice)
	if err != nil {
		return outcome, err
	}

	// Persist the decision only after all required filesystem work completed.
	// MarkConflictResolved also updates the shared base hash when the incoming
	// version becomes the accepted active copy.
	if err := MarkConflictResolved(app.db, entry, choice); err != nil {
		return outcome, err
	}

	// Build the result returned to the frontend so the user can see exactly
	// what happened and where the preserved versions are now stored.
	outcome.FileID = entry.FileID
	outcome.Saved = saved
	outcome.Message = summary + fmt.Sprintf(" Sync %s to the other device so it gets your decision.", entry.FileID)

	// Record the resolution in FileSync's activity log for later inspection.
	app.emitSystemLog("info", "Conflict", fmt.Sprintf("Resolved conflict for %s using %s", entry.FileID, choice))

	// Notify the conflict panel only when the desktop runtime is active.
	// The frontend can then refresh its list and remove the resolved entry.
	if app.ctx != nil && app.ctx.Value("events") != nil {
		runtime.EventsEmit(app.ctx, "conflict-resolved", entry.FileID)
	}

	return outcome, nil
}

// applyConflictChoice performs the filesystem operation associated with one
// supported conflict-resolution choice and reports which versions were preserved.
//
// Database state is deliberately not modified here. The caller records the
// resolution only after this function returns successfully.
func (app *App) applyConflictChoice(entry ConflictRecord, choice string) (string, []SavedVersion, error) {
	switch choice {
	case KeepMineChoice:
		// Keep Mine performs no replacement. The current Synced Files version
		// remains active while the peer's incoming copy stays preserved in the
		// conflict directory for reference or manual recovery.
		msg := fmt.Sprintf("Kept your version of %s. The other device's version stays archived in Synced Files Conflict.", entry.FileID)
		saved := []SavedVersion{
			{Owner: "mine", Path: filepath.Join("Synced Files", entry.FileID)},
			{Owner: "other", Path: entry.ConflictCopy},
		}
		return msg, saved, nil

	case UseIncomingChoice:
		// Replace the active local file with the verified incoming copy.
		// useIncomingVersion first preserves the current local file in the
		// conflict directory and verifies the local file did not change.
		backupName, err := app.useIncomingVersion(entry)
		if err != nil {
			return "", nil, err
		}

		// After replacement, the peer version occupies the normal workspace
		// location while the former local version remains available as backup.
		msg := fmt.Sprintf("%s now has the other device's version. Your previous version was saved as %s in Synced Files Conflict.", entry.FileID, backupName)
		saved := []SavedVersion{
			{Owner: "other", Path: filepath.Join("Synced Files", entry.FileID)},
			{Owner: "mine", Path: filepath.Join("Synced Files Conflict", backupName)},
		}
		return msg, saved, nil

	case KeepBothChoice:
		// Keep the current local file under its original name and promote the
		// verified incoming copy into Synced Files under a unique conflict-copy name.
		renamedCopy, err := app.keepBothVersions(entry)
		if err != nil {
			return "", nil, err
		}

		// Both versions are now normal workspace files, allowing the user to
		// inspect, rename, merge, or synchronize them independently.
		msg := fmt.Sprintf("Kept both: your version stays as %s, and the other device's version is now %s.", entry.FileID, renamedCopy)
		saved := []SavedVersion{
			{Owner: "mine", Path: filepath.Join("Synced Files", entry.FileID)},
			{Owner: "other", Path: filepath.Join("Synced Files", renamedCopy)},
		}
		return msg, saved, nil

	default:
		// Reject unknown values instead of silently falling back to one of the
		// destructive resolution options.
		return "", nil, fmt.Errorf("unknown choice %q", choice)
	}
}
