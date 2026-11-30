// Author: Santosh Tripathee

package main

import (
	"fmt"
	"path/filepath"
)

// Called by the screen (the Conflicts button) to get the conflicts that
// still need the user's decision. Wails makes every exported App method
// available to the frontend automatically.
func (app *App) GetConflicts() ([]ConflictRecord, error) {
	// Check that conflict storage is available before reading it.
	if app.db == nil {
		return nil, fmt.Errorf("metadata database is unavailable")
	}
	// Return every unresolved conflict for the frontend.
	return ListOpenConflicts(app.db)
}

// The three choices the conflict window can send
const (
	// Keep the local file when the user chooses their version.
	KeepMineChoice    = "keep-mine"
	// Install the incoming file when the user chooses the other version.
	UseIncomingChoice = "use-incoming"
	// Preserve both versions as separate files.
	KeepBothChoice    = "keep-both"
)

// What the conflict window shows after the user's choice is carried out
type ConflictResolution struct {
	FileID  string `json:"fileId"`
	Message string `json:"message"`
	// Where each version ended up, for the "Saved:" notice
	Saved []SavedVersion `json:"saved"`
}

// One version and where it is now, for example
// {Owner: "mine", Path: "Synced Files\notes.txt"}
type SavedVersion struct {
	Owner string `json:"owner"` // "mine" or "other"
	Path  string `json:"path"`
}

// Called by the screen when the user clicks Keep mine, Use incoming or
// Keep both. It carries out the choice, then saves the decision and moves
// the file's base (MarkConflictResolved).
//
// Files are changed first and the decision is saved after, so if a file
// step fails, the conflict stays open and the user can choose again.
func (app *App) ResolveConflict(conflictID int64, choice string) (ConflictResolution, error) {
	// Create an empty result for errors that happen before resolution.
	var resolution ConflictResolution
	// Check that conflict storage is available before changing files.
	if app.db == nil {
		return resolution, fmt.Errorf("metadata database is unavailable")
	}

	// The same lock Rabindra's receive code and Nisham's watcher use, so a
	// file arriving from another device can't change these files while the
	// choice is being carried out
	app.fileProcessingMutex.Lock()
	defer app.fileProcessingMutex.Unlock()

	// Load the unresolved conflict selected by the user.
	conflict, loadError := GetOpenConflict(app.db, conflictID)
	if loadError != nil {
		return resolution, loadError
	}

	// Carry out the requested file action and prepare its user message.
	var resultMessage string
	// Run the selected resolution before marking the conflict as handled.
	switch choice {

	case KeepMineChoice:
		// No files change: the user's file stays, and the other device's
		// version stays archived in Synced Files Conflict
		resultMessage = fmt.Sprintf("Kept your version of %s. The other device's version stays archived in Synced Files Conflict.", conflict.FileID)
		resolution.Saved = []SavedVersion{
			{Owner: "mine", Path: filepath.Join("Synced Files", conflict.FileID)},
			{Owner: "other", Path: conflict.ConflictCopy},
		}

	case UseIncomingChoice:
		backupName, useIncomingError := app.useIncomingVersion(conflict)
		if useIncomingError != nil {
			return resolution, useIncomingError
		}
		resultMessage = fmt.Sprintf("%s now has the other device's version. Your previous version was saved as %s in Synced Files Conflict.", conflict.FileID, backupName)
		resolution.Saved = []SavedVersion{
			{Owner: "other", Path: filepath.Join("Synced Files", conflict.FileID)},
			{Owner: "mine", Path: filepath.Join("Synced Files Conflict", backupName)},
		}

	case KeepBothChoice:
		newFileName, keepBothError := app.keepBothVersions(conflict)
		if keepBothError != nil {
			return resolution, keepBothError
		}
		resultMessage = fmt.Sprintf("Kept both: your version stays as %s, and the other device's version is now %s.", conflict.FileID, newFileName)
		resolution.Saved = []SavedVersion{
			{Owner: "mine", Path: filepath.Join("Synced Files", conflict.FileID)},
			{Owner: "other", Path: filepath.Join("Synced Files", newFileName)},
		}

	default:
		return resolution, fmt.Errorf("unknown choice %q", choice)
	}

	// Save the decision and move the base, together
	if resolveError := MarkConflictResolved(app.db, conflict, choice); resolveError != nil {
		return resolution, resolveError
	}

	// Return the resolved file and instructions for sharing the decision.
	resolution.FileID = conflict.FileID
	resolution.Message = resultMessage + fmt.Sprintf(" Sync %s to the other device so it gets your decision.", conflict.FileID)
	app.emitSystemLog("info", "Conflict", fmt.Sprintf("Resolved conflict for %s using %s", conflict.FileID, choice))
	return resolution, nil
}
