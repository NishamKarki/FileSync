// Author: Santosh Tripathee
//
// Conflict notification bridge between the network transfer layer,
// SQLite conflict history, and the Wails frontend.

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
func (app *App) recordDetectedConflict(meta network.FileMetadata, localDigest string, applyErr error) {
	// Ignore ordinary transfer failures. Only SyncConflictError carries the
	// preserved conflict-copy path needed to create a conflict record.
	var conflictErr *network.SyncConflictError
	if !errors.As(applyErr, &conflictErr) {
		return
	}

	// Save enough information to reproduce the three-way conflict decision later.
	// LocalHash is the receiver's current version, IncomingHash is the peer's
	// version, and BaseHash is the last digest both sides previously agreed on.
	err := RecordConflict(app.db, ConflictRecord{
		FileID:         meta.FileID,
		LocalHash:      localDigest,
		IncomingHash:   meta.FileHash,
		BaseHash:       meta.BaseHash,
		SenderDeviceID: meta.DeviceID,
		ConflictCopy:   conflictErr.ConflictFile,
	})
	if err != nil {
		// Do not notify the UI when persistence failed, because the conflict
		// panel would have nothing reliable to load from SQLite.
		fmt.Println("Failed to record conflict:", err)
		return
	}

	// Notify the desktop UI only when a Wails runtime context is available.
	// The frontend can then refresh its open-conflict list and show the user
	// that manual resolution is required.
	if app.ctx != nil && app.ctx.Value("events") != nil {
		runtime.EventsEmit(app.ctx, "conflict-detected", meta.FileName)
	}
}
