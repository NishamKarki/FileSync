// Author: Rabindra Neupane
//
// Shared wire-protocol data models, error types, and chunk-location store
// interface for peer discovery, coordinator registration, and file transfers.

package network

import "context"

// FileMetadata describes a file revision manifest exchanged before chunk or
// whole-file transfers, including BaseHash for three-way conflict detection.
// Author: Rabindra Neupane / Santosh Tripathee
type FileMetadata struct {
	BaseHash    string   `json:"baseHash"`
	DeviceID    string   `json:"deviceId"`
	FileID      string   `json:"fileId"`
	FileName    string   `json:"fileName"`
	Version     int      `json:"version"`
	FileSize    int64    `json:"fileSize"`
	ChunkSize   int64    `json:"chunkSize"`
	ChunkHashes []string `json:"chunkHashes"`
	FileHash    string   `json:"fileHash"`
}

// ReceivedTransferStats tracks accepted chunk counts and payload bytes for metrics.
type ReceivedTransferStats struct {
	ChunksReceived int
	BytesReceived  int64
	WholeFile      bool
}

// TransferPlan identifies a staged transfer session and the chunk indices requested.
type TransferPlan struct {
	TransferID   string `json:"transferId"`
	NeededChunks []int  `json:"neededChunks"`
}

// TransferCompletion conveys the receiver's final verification or conflict result.
type TransferCompletion struct {
	KeepLocal    bool   `json:"keepLocal,omitempty"`
	FileHash     string `json:"fileHash,omitempty"`
	TransferID   string `json:"transferId"`
	Completed    bool   `json:"completed"`
	ConflictFile string `json:"conflictFile,omitempty"`
}

// SyncConflictError reports that the receiver preserved an incoming copy in
// Synced Files Conflict rather than overwriting divergent local edits.
type SyncConflictError struct{ ConflictFile string }

// Error formats the preserved conflict-copy path for callers and logs.
func (conflictErrRef *SyncConflictError) Error() string {
	return "sync conflict: incoming copy preserved at " + conflictErrRef.ConflictFile
}

// KeepLocalError indicates the receiver retained its newer local file revision.
type KeepLocalError struct{}

// Error explains that the peer holds a newer revision that should be pulled first.
func (*KeepLocalError) Error() string {
	return "receiver has a newer version; pull it before syncing this older copy"
}

// Device models a registered or LAN-discovered peer node in the FileSync mesh.
type Device struct {
	DeviceID      string `json:"id"`
	CoordinatorID string `json:"coordinatorId,omitempty"`
	CAFingerprint string `json:"caFingerprint,omitempty"`
	DeviceName    string `json:"name"`
	DeviceIP      string `json:"ip"`
	DevicePort    int    `json:"port"`
	DeviceOnline  bool   `json:"online"`
	LastSeen      string `json:"lastSeen"`
	Coordinator   bool   `json:"coordinator"`
}

// ChunkLocationStore tracks which registered devices advertise each SHA-256 chunk.
type ChunkLocationStore interface {
	ReplaceDeviceChunks(context.Context, string, []string) error
	DeviceIDsForChunk(context.Context, string) ([]string, error)
}

// ChunkReport carries a peer's full list of cached chunk SHA-256 digests.
type ChunkReport struct {
	DeviceID    string   `json:"deviceId"`
	ChunkHashes []string `json:"chunkHashes"`
}

// ChunkLocations lists online peers currently advertising a requested chunk hash.
type ChunkLocations struct {
	ChunkHash string   `json:"chunkHash"`
	Devices   []Device `json:"devices"`
}
