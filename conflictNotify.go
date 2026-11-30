// Author: Santosh Tripathee

package main

import (
	"FileSyncWails/network"
	"errors"
	"fmt"

	"github.com/wailsapp/wails/v2/pkg/runtime"
)

// recordDetectedConflict logs a preserved conflict copy in SQLite and notifies the Wails UI.
func (app *App) recordDetectedConflict(meta network.FileMetadata, localDigest string, applyErr error) {
	var conflictErr *network.SyncConflictError
	if !errors.As(applyErr, &conflictErr) {
		return
	}

	err := RecordConflict(app.db, ConflictRecord{
		FileID:         meta.FileID,
		LocalHash:      localDigest,
		IncomingHash:   meta.FileHash,
		BaseHash:       meta.BaseHash,
		SenderDeviceID: meta.DeviceID,
		ConflictCopy:   conflictErr.ConflictFile,
	})
	if err != nil {
		fmt.Println("Failed to record conflict:", err)
		return
	}

	if app.ctx != nil && app.ctx.Value("events") != nil {
		runtime.EventsEmit(app.ctx, "conflict-detected", meta.FileName)
	}
}
