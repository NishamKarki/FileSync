// Author: Santosh Tripathee

// A conflict detected while applying a revision becomes a frontend notification.
// The receiver records it before the workspace offers the user a resolution.

package main

import (
	"FileSyncWails/network"
	"errors"
	"fmt"

	"github.com/wailsapp/wails/v2/pkg/runtime"
)

// recordDetectedConflict logs a preserved conflict copy in SQLite and notifies the Wails UI.
//
// The transfer layer returns SyncConflictError only after the incoming version
// has been preserved safely. This helper extracts that conflict information,
// records the local/incoming/base hashes for later resolution, and then tells
// the frontend that a new unresolved conflict is available.
func (fileSyncApplication *App) recordDetectedConflict(detectedConflictMeta network.FileMetadata, activeLocalDigest string, activeApplyErr error) {
	// Ignore ordinary transfer failures. Only SyncConflictError carries the
	// preserved conflict-copy path needed to create a conflict record.
	var activeConflictErr *network.SyncConflictError
	if !errors.As(activeApplyErr, &activeConflictErr) {
		return
	}

	// Save enough information to reproduce the three-way conflict decision later.
	// LocalHash is the receiver's current version, IncomingHash is the peer's
	// version, and BaseHash is the last digest both sides previously agreed on.
	recordConflictError := RecordConflict(fileSyncApplication.localMetadataDatabase, ConflictRecord{
		FileID:         detectedConflictMeta.FileID,
		LocalHash:      activeLocalDigest,
		IncomingHash:   detectedConflictMeta.FileHash,
		BaseHash:       detectedConflictMeta.BaseHash,
		SenderDeviceID: detectedConflictMeta.DeviceID,
		ConflictCopy:   activeConflictErr.ConflictFile,
	})
	if recordConflictError != nil {
		// Do not notify the UI when persistence failed, because the conflict
		// panel would have nothing reliable to load from SQLite.
		fmt.Println("Failed to record conflict:", recordConflictError)
		return
	}

	// Notify the desktop UI only when a Wails runtime context is available.
	// The frontend can then refresh its open-conflict list and show the user
	// that manual resolution is required.
	if fileSyncApplication.wailsRuntimeContext != nil && fileSyncApplication.wailsRuntimeContext.Value("events") != nil {
		runtime.EventsEmit(fileSyncApplication.wailsRuntimeContext, "conflict-detected", detectedConflictMeta.FileName)
	}
}
