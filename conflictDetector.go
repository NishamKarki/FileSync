// Author: Santosh Tripathee
//
// Three-way file reconciliation policy comparing local and remote SHA-256
// digests against the last shared sync baseline to classify incoming edits.

package main

// ConflictDecision enumerates the four outcomes produced by three-way
// comparison of base, local, and incoming file SHA-256 digests.
type ConflictDecision string

const (
	// InSync indicates both devices hold identical content digests.
	InSync ConflictDecision = "in-sync"

	// AcceptRemote indicates only the remote peer changed since the shared base.
	AcceptRemote ConflictDecision = "accept-remote"

	// KeepLocal indicates only the local workspace diverged from the base.
	KeepLocal ConflictDecision = "keep-local"

	// Conflict indicates independent edits or missing shared history.
	Conflict ConflictDecision = "conflict"
)

// DetectConflict evaluates sharedBaseHash, localDiskHash, and peerIncomingHash
// to determine whether to accept, ignore, or flag a three-way conflict.
func DetectConflict(sharedBaseHash string, localDiskHash string, peerIncomingHash string) ConflictDecision {
	switch {
	// Identical digests require no file transfer or conflict handling.
	case localDiskHash == peerIncomingHash:
		return InSync

	// Accept remote bytes when no local file exists or local matches base.
	case localDiskHash == "", sharedBaseHash != "" && localDiskHash == sharedBaseHash:
		return AcceptRemote

	// Preserve local edits when the peer sent an unchanged base revision.
	case sharedBaseHash != "" && peerIncomingHash == sharedBaseHash:
		return KeepLocal

	// Divergent edits or absent baseline require manual conflict resolution.
	default:
		return Conflict
	}
}
