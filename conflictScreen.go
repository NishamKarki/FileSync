// Author: Santosh Tripathee
//
// Wails-bound conflict query and resolution endpoints that apply filesystem
// choices before committing resolution state in SQLite and notifying the UI.

package main

import (
	"fmt"
	"path/filepath"

	"github.com/wailsapp/wails/v2/pkg/runtime"
)

// Supported resolution action identifiers shared with the TypeScript frontend.
const (
	KeepMineChoice    = "keep-mine"
	UseIncomingChoice = "use-incoming"
	KeepBothChoice    = "keep-both"
)

// ConflictResolution reports the outcome summary and retained file paths
// returned to the frontend after resolving a conflict.
type ConflictResolution struct {
	FileID  string         `json:"fileId"`
	Message string         `json:"message"`
	Saved   []SavedVersion `json:"saved"`
}

// SavedVersion describes the ownership label and disk path for one preserved
// copy resulting from a conflict resolution.
type SavedVersion struct {
	Owner string `json:"owner"`
	Path  string `json:"path"`
}

// GetConflicts returns all unresolved conflicts from SQLite for the UI panel.
func (syncAppHost *App) GetConflicts() ([]ConflictRecord, error) {
	if syncAppHost.localMetadataDatabase == nil {
		return nil, fmt.Errorf("metadata database is unavailable")
	}
	return ListOpenConflicts(syncAppHost.localMetadataDatabase)
}

// ResolveConflict executes the requested filesystem resolution under lock,
// marks the SQLite record resolved, and emits "conflict-resolved" to the UI.
func (syncAppHost *App) ResolveConflict(targetRowID int64, chosenActionStr string) (ConflictResolution, error) {
	var resolutionReply ConflictResolution
	if syncAppHost.localMetadataDatabase == nil {
		return resolutionReply, fmt.Errorf("metadata database is unavailable")
	}

	// Serialize against file watcher and incoming transfer handlers.
	syncAppHost.fileProcessingMutex.Lock()
	defer syncAppHost.fileProcessingMutex.Unlock()

	// Re-fetch the open conflict from SQLite so stale UI requests fail safely.
	openConflictItem, fetchRowErr := GetOpenConflict(syncAppHost.localMetadataDatabase, targetRowID)
	if fetchRowErr != nil {
		return resolutionReply, fetchRowErr
	}

	// Apply the filesystem action before mutating SQLite resolution status.
	summaryTextLine, preservedList, applyActionErr := syncAppHost.applyConflictChoice(openConflictItem, chosenActionStr)
	if applyActionErr != nil {
		return resolutionReply, applyActionErr
	}
	if markDbErr := MarkConflictResolved(syncAppHost.localMetadataDatabase, openConflictItem, chosenActionStr); markDbErr != nil {
		return resolutionReply, markDbErr
	}

	// Assemble the response payload and append a diagnostic system log entry.
	resolutionReply.FileID = openConflictItem.FileID
	resolutionReply.Saved = preservedList
	resolutionReply.Message = summaryTextLine + fmt.Sprintf(" Sync %s to the other device so it gets your decision.", openConflictItem.FileID)
	syncAppHost.emitSystemLog("info", "Conflict", fmt.Sprintf("Resolved conflict for %s using %s", openConflictItem.FileID, chosenActionStr))

	// Notify the frontend panel if the Wails runtime event bus is available.
	if syncAppHost.wailsRuntimeContext != nil && syncAppHost.wailsRuntimeContext.Value("events") != nil {
		runtime.EventsEmit(syncAppHost.wailsRuntimeContext, "conflict-resolved", openConflictItem.FileID)
	}
	return resolutionReply, nil
}

// applyConflictChoice dispatches the filesystem operation for chosenActionStr
// without touching database state, returning a user summary and saved paths.
func (syncAppHost *App) applyConflictChoice(openConflictItem ConflictRecord, chosenActionStr string) (string, []SavedVersion, error) {
	switch chosenActionStr {
	case KeepMineChoice:
		// Leave the local file untouched and keep the peer's copy archived.
		summaryTextLine := fmt.Sprintf("Kept your version of %s. The other device's version stays archived in Synced Files Conflict.", openConflictItem.FileID)
		preservedList := []SavedVersion{
			{Owner: "mine", Path: filepath.Join("Synced Files", openConflictItem.FileID)},
			{Owner: "other", Path: openConflictItem.ConflictCopy},
		}
		return summaryTextLine, preservedList, nil

	case UseIncomingChoice:
		// Back up the local copy first, then promote the incoming conflict copy.
		backupFileName, swapIncomingErr := syncAppHost.useIncomingVersion(openConflictItem)
		if swapIncomingErr != nil {
			return "", nil, swapIncomingErr
		}
		summaryTextLine := fmt.Sprintf("%s now has the other device's version. Your previous version was saved as %s in Synced Files Conflict.", openConflictItem.FileID, backupFileName)
		preservedList := []SavedVersion{
			{Owner: "other", Path: filepath.Join("Synced Files", openConflictItem.FileID)},
			{Owner: "mine", Path: filepath.Join("Synced Files Conflict", backupFileName)},
		}
		return summaryTextLine, preservedList, nil

	case KeepBothChoice:
		// Promote the incoming copy alongside the local file under a unique name.
		renamedCopyPath, promoteBothErr := syncAppHost.keepBothVersions(openConflictItem)
		if promoteBothErr != nil {
			return "", nil, promoteBothErr
		}
		summaryTextLine := fmt.Sprintf("Kept both: your version stays as %s, and the other device's version is now %s.", openConflictItem.FileID, renamedCopyPath)
		preservedList := []SavedVersion{
			{Owner: "mine", Path: filepath.Join("Synced Files", openConflictItem.FileID)},
			{Owner: "other", Path: filepath.Join("Synced Files", renamedCopyPath)},
		}
		return summaryTextLine, preservedList, nil

	default:
		return "", nil, fmt.Errorf("unknown choice %q", chosenActionStr)
	}
}
