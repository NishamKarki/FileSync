// Author: Rabindra Neupane
//
// These types provide a common representation for peer discovery, metadata exchange, and file
// result handling.

package network

import "context"

// FileMetadata describes a proposed file revision along with its ordered chunk SHA-256 digests.
// AgreedBaseDigest carries the last agreed whole-file digest for three-way conflict detection (with Santosh Tripathee).
//
// The receiver uses this metadata to determine which chunks are already available, validate
// incoming data, reconstruct the file, and confirm that the completed revision matches the
// sender's expected hash of the complete file.
type FileMetadata struct {
	AgreedBaseDigest    string   `json:"baseHash"`
	RequestingDeviceID  string   `json:"deviceId"`
	TrackedFileID       string   `json:"fileId"`
	RelativeFileName    string   `json:"fileName"`
	FileRevisionNumber  int      `json:"version"`
	FileContentSize     int64    `json:"fileSize"`
	FixedChunkSize      int64    `json:"chunkSize"`
	OrderedChunkDigests []string `json:"chunkHashes"`
	WholeFileDigest     string   `json:"fileHash"`
}

// ReceivedTransferStats counts verified file data received over the network.
//
// These values are passed into the receiving/apply path so FileSync can record
// how much network traffic was required for a completed synchronization.
type ReceivedTransferStats struct {
	ReceivedChunkCount    int   `json:"ChunksReceived"`
	ReceivedPayloadBytes  int64 `json:"BytesReceived"`
	UsedWholeFileTransfer bool  `json:"WholeFile"`
}

// TransferPlan identifies an active staged transfer and the chunk indexes the receiver still
// has to download.
//
// MissingChunkIndexes allows the sender to skip chunks that the receiver already has
// and send only the missing or invalid parts of the file.
type TransferPlan struct {
	StagedTransferID    string `json:"transferId"`
	MissingChunkIndexes []int  `json:"neededChunks"`
}

// TransferCompletion contains the receiver's final acknowledgement or conflict/keep-local outcome.
//
// A normal completed transfer returns the verified file hash, while conflict
// and keep-local results tell the sender why the update was not installed.
type TransferCompletion struct {
	KeptLocalRevision   bool   `json:"keepLocal,omitempty"`
	VerifiedFileDigest  string `json:"fileHash,omitempty"`
	CompletedTransferID string `json:"transferId"`
	IsTransferComplete  bool   `json:"completed"`
	SavedConflictFile   string `json:"conflictFile,omitempty"`
}

// SyncConflictError indicates that the receiver saved the transfer as a conflict copy and kept its local revision.
type SyncConflictError struct {
	SavedConflictFile string `json:"ConflictFile"`
}

// KeepLocalError tells the sender that the receiving device retained its newer revision.
type KeepLocalError struct{}

// Error describes why the receiving peer declined the older revision.
func (*KeepLocalError) Error() string {
	return "receiver has a newer version; pull it before syncing this older copy"
}

// Error includes the saved path of the peer's conflict copy.
func (reportedErrorDetails *SyncConflictError) Error() string {
	return "sync conflict: incoming copy preserved at " + reportedErrorDetails.SavedConflictFile
}

// Device holds the identity, address, and current status of a FileSync peer.
//
// The same model is used for coordinator registry responses and LAN discovery,
// allowing the frontend and transfer logic to work with one common peer format.
type Device struct {
	PeerDeviceID             string `json:"id"`
	PeerCoordinatorID        string `json:"coordinatorId,omitempty"`
	CoordinatorCAFingerprint string `json:"caFingerprint,omitempty"`
	PeerDeviceName           string `json:"name"`
	PeerDeviceIP             string `json:"ip"`
	PeerDevicePort           int    `json:"port"`
	IsPeerOnline             bool   `json:"online"`
	LastPeerContactTime      string `json:"lastSeen"`
	IsCoordinatorDevice      bool   `json:"coordinator"`
}

// ChunkLocationStore defines how the coordinator records and looks up peer chunk inventories.
//
// Implementations can replace the complete chunk inventory reported by one
// device and query which registered devices currently advertise a chunk hash.
type ChunkLocationStore interface {
	ReplaceDeviceChunks(context.Context, string, []string) error
	DeviceIDsForChunk(context.Context, string) ([]string, error)
}

// ChunkReport contains the full set of chunk digests at present cached by a peer.
//
// Peers report this inventory to the coordinator so FileSync can later locate
// alternative sources for missing chunks.
type ChunkReport struct {
	ReportingDeviceID    string   `json:"deviceId"`
	ReportedChunkDigests []string `json:"chunkHashes"`
}

// ChunkLocations enumerates online registered peers that at present advertise a given chunk hash.
//
// This response is used when FileSync needs to retrieve a particular chunk
// from another device rather than from the original sender.
type ChunkLocations struct {
	RequestedChunkDigest string   `json:"chunkHash"`
	AvailableChunkPeers  []Device `json:"devices"`
}
