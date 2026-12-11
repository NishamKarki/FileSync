// Author: Santosh Tripathee
//
// A detected conflict is translated into the database record and desktop notification used by the
// review screen.

package main

import (
	"FileSyncWails/network"
	"errors"
	"fmt"

	"github.com/wailsapp/wails/v2/pkg/runtime"
)

// recordDetectedConflict stores the incoming copy's location in SQLite and alerts the desktop UI.
//
// The transfer layer returns SyncConflictError only after the received version has been preserved
// safely. This helper extracts that conflict information, records the local/incoming/base hashes
// for later resolution, and then tells the frontend that a new unresolved conflict is available.
func (fileSyncApp *App) recordDetectedConflict(proposedFileMetadata network.FileMetadata, localFileDigest string, transferApplyError error) {
	// Ignore ordinary transfer failures. Only SyncConflictError carries the
	// preserved conflict-copy path needed to create a conflict record.
	var reportedSyncConflict *network.SyncConflictError
	if !errors.As(transferApplyError, &reportedSyncConflict) {
		return
	}

	// Store enough information to reproduce the three-way conflict decision later. LocalVersionDigest is
	// the receiver's current version, IncomingVersionDigest is the peer's version, and AgreedBaseDigest is the last
	// digest both sides previously agreed on.
	currentOperationError := RecordFileVersionConflict(fileSyncApp.syncMetadataDatabase, ConflictRecord{
		ConflictingFileID:     proposedFileMetadata.TrackedFileID,
		LocalVersionDigest:    localFileDigest,
		IncomingVersionDigest: proposedFileMetadata.WholeFileDigest,
		AgreedBaseDigest:      proposedFileMetadata.AgreedBaseDigest,
		SenderDeviceID:        proposedFileMetadata.RequestingDeviceID,
		SavedConflictCopyPath: reportedSyncConflict.SavedConflictFile,
	})
	if currentOperationError != nil {
		// Do not notify the UI when persistence failed, because the conflict
		// panel would have nothing reliable to load from SQLite.
		fmt.Println("Failed to record conflict:", currentOperationError)
		return
	}

	// Notify the desktop UI only when a Wails runtime context is available.
	// The frontend can then refresh its open-conflict list and show the user
	// that manual resolution is required.
	if fileSyncApp.desktopRuntimeContext != nil && fileSyncApp.desktopRuntimeContext.Value("events") != nil {
		runtime.EventsEmit(fileSyncApp.desktopRuntimeContext, "conflict-detected", proposedFileMetadata.RelativeFileName)
	}
}
