// Author: Santosh Tripathee
//
// Conflict notification bridge that persists detected SyncConflictError details
// into SQLite and broadcasts a "conflict-detected" event to the Wails UI.

package main

import (
	"FileSyncWails/network"
	"errors"
	"fmt"

	"github.com/wailsapp/wails/v2/pkg/runtime"
)

// recordDetectedConflict extracts conflict-copy metadata from applyOutcomeErr,
// saves the conflict record to SQLite, and notifies the desktop UI on success.
func (syncAppHost *App) recordDetectedConflict(inboundFileMeta network.FileMetadata, localHexDigest string, applyOutcomeErr error) {
	// Only handle SyncConflictError; other transfer errors do not create conflicts.
	var typedConflictErr *network.SyncConflictError
	if !errors.As(applyOutcomeErr, &typedConflictErr) {
		return
	}

	// Persist all three comparison hashes and the staged conflict-copy location.
	persistRowErr := RecordConflict(syncAppHost.localMetadataDatabase, ConflictRecord{
		FileID:         inboundFileMeta.FileID,
		LocalHash:      localHexDigest,
		IncomingHash:   inboundFileMeta.FileHash,
		BaseHash:       inboundFileMeta.BaseHash,
		SenderDeviceID: inboundFileMeta.DeviceID,
		ConflictCopy:   typedConflictErr.ConflictFile,
	})
	if persistRowErr != nil {
		// Suppress UI notification if SQLite persistence failed.
		fmt.Println("Failed to record conflict:", persistRowErr)
		return
	}

	// Emit the UI notification when the Wails event runtime is active.
	if syncAppHost.wailsRuntimeContext != nil && syncAppHost.wailsRuntimeContext.Value("events") != nil {
		runtime.EventsEmit(syncAppHost.wailsRuntimeContext, "conflict-detected", inboundFileMeta.FileName)
	}
}
