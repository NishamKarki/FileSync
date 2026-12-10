// Author: Rabindra Neupane
//
// Shared network models used by FileSync's transfer, conflict, discovery,
// device-registry, and distributed chunk-location systems.
package network

import "context"

// FileMetadata describes a proposed file revision along with its ordered chunk SHA-256 digests.
// BaseHash carries the last agreed whole-file digest for three-way conflict detection (with Santosh Tripathee).
//
// The receiver uses this metadata to determine which chunks are already
// available, validate incoming data, reconstruct the file, and confirm that
// the completed revision matches the sender's expected whole-file hash.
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

// ReceivedTransferStats counts verified file data received over the network.
//
// These values are passed into the receiving/apply path so FileSync can record
// how much network traffic was required for a completed synchronization.
type ReceivedTransferStats struct {
	ChunksReceived int
	BytesReceived  int64
	WholeFile      bool
}

// TransferPlan identifies an active staged transfer and the chunk indexes the receiver still needs.
//
// NeededChunks allows the sender to skip chunks that the receiver already has
// and send only the missing or invalid parts of the file.
type TransferPlan struct {
	TransferID   string `json:"transferId"`
	NeededChunks []int  `json:"neededChunks"`
}

// TransferCompletion carries the receiver's final acknowledgement or conflict/keep-local outcome.
//
// A normal completed transfer returns the verified file hash, while conflict
// and keep-local results tell the sender why the update was not installed.
type TransferCompletion struct {
	KeepLocal    bool   `json:"keepLocal,omitempty"`
	FileHash     string `json:"fileHash,omitempty"`
	TransferID   string `json:"transferId"`
	Completed    bool   `json:"completed"`
	ConflictFile string `json:"conflictFile,omitempty"`
}

// SyncConflictError indicates the receiver kept its local file and archived the incoming copy.
type SyncConflictError struct{ ConflictFile string }

// KeepLocalError indicates the receiver holds a newer revision and declined the incoming update.
type KeepLocalError struct{}

// Error returns a user-facing message explaining that the peer has a newer revision.
func (*KeepLocalError) Error() string {
	return "receiver has a newer version; pull it before syncing this older copy"
}

// Error returns the relative path where the incoming conflict copy was saved.
func (e *SyncConflictError) Error() string {
	return "sync conflict: incoming copy preserved at " + e.ConflictFile
}

// Device represents a registered or discovered peer in the FileSync network.
//
// The same model is used for coordinator registry responses and LAN discovery,
// allowing the frontend and transfer logic to work with one common peer format.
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

// ChunkLocationStore abstracts persistent chunk-to-device inventory tracking (implemented in SQLite).
//
// Implementations can replace the complete chunk inventory reported by one
// device and query which registered devices currently advertise a chunk hash.
type ChunkLocationStore interface {
	ReplaceDeviceChunks(context.Context, string, []string) error
	DeviceIDsForChunk(context.Context, string) ([]string, error)
}

// ChunkReport carries the full set of chunk digests currently cached by a peer.
//
// Peers report this inventory to the coordinator so FileSync can later locate
// alternative sources for missing chunks.
type ChunkReport struct {
	DeviceID    string   `json:"deviceId"`
	ChunkHashes []string `json:"chunkHashes"`
}

// ChunkLocations lists online registered peers that currently advertise a given chunk hash.
//
// This response is used when FileSync needs to retrieve a particular chunk
// from another device rather than from the original sender.
type ChunkLocations struct {
	ChunkHash string   `json:"chunkHash"`
	Devices   []Device `json:"devices"`
}
