// Author: Santosh Tripathee
//
// Three-way reconciliation compares the current local and incoming SHA-256 digests with the last
// shared digest. The relationship between those hashes determines whether the receiver applies the
// transfer, keeps its current file, or preserves both revisions for review.

package main

// ConflictDecision describes how to handle a received revision after comparing the available digests.
//
// The decision is later used by the receiver to determine whether the received revision can be
// applied automatically, should be ignored in favor of the local copy, or must be preserved as a
// conflict for user resolution.
type ConflictDecision string

const (
	// FileRevisionsInSync indicates both endpoints hold identical content hashes.
	// No file replacement or conflict handling is required because both
	// devices already contain the same file contents.
	FileRevisionsInSync ConflictDecision = "in-sync"

	// AcceptRemoteRevision means the local file is absent or still matches the shared digest. The
	// received version can therefore replace the unchanged local version without losing an
	// independent local edit.
	AcceptRemoteRevision ConflictDecision = "accept-remote"

	// KeepLocalRevision indicates only the local copy diverged from the last agreed revision. The received
	// file represents an older or unchanged version, so the current local contents should remain
	// in Synced Files.
	KeepLocalRevision ConflictDecision = "keep-local"

	// PreserveConflictingRevisions records a difference that cannot be reconciled automatically.
	// FileSync preserves both versions instead of choosing one automatically.
	PreserveConflictingRevisions ConflictDecision = "conflict"
)

// DetectFileVersionConflict compares the SHA-256 digests of the two versions and their common base to decide
// whether to install the transfer, retain local bytes, or save both copies for review.
//
// The base digest identifies the most recently synchronized contents. The local digest identifies
// the receiver's current file, while remoteHash represents the received revision. Comparing all
// three values provides a simple three-way conflict check without relying only on timestamps or
// version numbers.
func DetectFileVersionConflict(agreedBaseDigest string, localVersionDigest string, remoteVersionDigest string) ConflictDecision {
	switch {
	// Equal local and received digests establish that both devices already hold the same contents,
	// independent of their version numbers.
	case localVersionDigest == remoteVersionDigest:
		return FileRevisionsInSync

	// Apply the received revision when there is no local file or the local digest still matches
	// the last agreed revision.
	case localVersionDigest == "", agreedBaseDigest != "" && localVersionDigest == agreedBaseDigest:
		return AcceptRemoteRevision

	// The sender still holds the last agreed revision and the receiver has diverged. Keep the
	// receiver's existing bytes.
	case agreedBaseDigest != "" && remoteVersionDigest == agreedBaseDigest:
		return KeepLocalRevision

	// Keep both revisions for review when their digests differ and the comparison provides no
	// basis for selecting one automatically.
	default:
		return PreserveConflictingRevisions
	}
}
