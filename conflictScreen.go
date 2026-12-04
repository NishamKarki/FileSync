// Author: Santosh Tripathee

package main

import (
	"fmt"
	"path/filepath"

	"github.com/wailsapp/wails/v2/pkg/runtime"
)

// GetConflicts returns all open conflict records for the Conflicts panel.
func (app *App) GetConflicts() ([]ConflictRecord, error) {
	if app.db == nil {
		return nil, fmt.Errorf("metadata database is unavailable")
	}
	return ListOpenConflicts(app.db)
}

// Supported conflict resolution actions initiated by the user.
const (
	KeepMineChoice    = "keep-mine"
	UseIncomingChoice = "use-incoming"
	KeepBothChoice    = "keep-both"
)

// ConflictResolution describes the outcome returned to the UI after resolving a conflict.
type ConflictResolution struct {
	FileID  string         `json:"fileId"`
	Message string         `json:"message"`
	Saved   []SavedVersion `json:"saved"`
}

// SavedVersion identifies where one side of a resolved conflict is stored on disk.
type SavedVersion struct {
	Owner string `json:"owner"`
	Path  string `json:"path"`
}

// ResolveConflict executes the chosen file-system action first and persists the DB decision only on success.
func (app *App) ResolveConflict(conflictID int64, choice string) (ConflictResolution, error) {
	var outcome ConflictResolution
	if app.db == nil {
		return outcome, fmt.Errorf("metadata database is unavailable")
	}

	app.fileProcessingMutex.Lock()
	defer app.fileProcessingMutex.Unlock()

	entry, err := GetOpenConflict(app.db, conflictID)
	if err != nil {
		return outcome, err
	}

	summary, saved, err := app.applyConflictChoice(entry, choice)
	if err != nil {
		return outcome, err
	}

	if err := MarkConflictResolved(app.db, entry, choice); err != nil {
		return outcome, err
	}

	outcome.FileID = entry.FileID
	outcome.Saved = saved
	outcome.Message = summary + fmt.Sprintf(" Sync %s to the other device so it gets your decision.", entry.FileID)
	app.emitSystemLog("info", "Conflict", fmt.Sprintf("Resolved conflict for %s using %s", entry.FileID, choice))
	if app.ctx != nil && app.ctx.Value("events") != nil {
		runtime.EventsEmit(app.ctx, "conflict-resolved", entry.FileID)
	}
	return outcome, nil
}

func (app *App) applyConflictChoice(entry ConflictRecord, choice string) (string, []SavedVersion, error) {
	switch choice {
	case KeepMineChoice:
		msg := fmt.Sprintf("Kept your version of %s. The other device's version stays archived in Synced Files Conflict.", entry.FileID)
		saved := []SavedVersion{
			{Owner: "mine", Path: filepath.Join("Synced Files", entry.FileID)},
			{Owner: "other", Path: entry.ConflictCopy},
		}
		return msg, saved, nil

	case UseIncomingChoice:
		backupName, err := app.useIncomingVersion(entry)
		if err != nil {
			return "", nil, err
		}
		msg := fmt.Sprintf("%s now has the other device's version. Your previous version was saved as %s in Synced Files Conflict.", entry.FileID, backupName)
		saved := []SavedVersion{
			{Owner: "other", Path: filepath.Join("Synced Files", entry.FileID)},
			{Owner: "mine", Path: filepath.Join("Synced Files Conflict", backupName)},
		}
		return msg, saved, nil

	case KeepBothChoice:
		renamedCopy, err := app.keepBothVersions(entry)
		if err != nil {
			return "", nil, err
		}
		msg := fmt.Sprintf("Kept both: your version stays as %s, and the other device's version is now %s.", entry.FileID, renamedCopy)
		saved := []SavedVersion{
			{Owner: "mine", Path: filepath.Join("Synced Files", entry.FileID)},
			{Owner: "other", Path: filepath.Join("Synced Files", renamedCopy)},
		}
		return msg, saved, nil

	default:
		return "", nil, fmt.Errorf("unknown choice %q", choice)
	}
}
