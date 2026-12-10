// Author: Rabindra Neupane

// The network models define the contract for discovery, registration, and transfer.
// Field names on the wire must remain compatible with clients using the same protocol.

package network

import "context"

// FileMetadata is the manifest a sender offers before shipping data. The
// ordered digests let the receiver reuse cached bytes and verify the result.
// BaseHash is the shared whole-file SHA-256 used for conflict detection.
// Santosh Tripathee contributed the shared-version conflict logic.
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
// The stored path is returned to the sender as part of the transfer outcome.
type SyncConflictError struct{ ConflictFile string }

// KeepLocalError indicates the receiver holds a newer revision and declined the incoming update.
// The sender receives a signal to fetch the current revision rather than retry an older one.
type KeepLocalError struct{}

// Error returns a user-facing message explaining that the peer has a newer revision.
func (*KeepLocalError) Error() string {
	return "receiver has a newer version; pull it before syncing this older copy"
}

// Error returns the relative path where the incoming conflict copy was saved.
func (caughtOperationError *SyncConflictError) Error() string {
	return "sync conflict: incoming copy preserved at " + caughtOperationError.ConflictFile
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

// ChunkLocationStore maps SHA-256 chunk digests to registered devices. Each
// report replaces one device's inventory so removed chunks stop appearing in
// lookups. Callers supply a context for both database operations.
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
