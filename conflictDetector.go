// Author: Santosh Tripathee

// The receiver compares the two current digests with the last version both peers shared.
// When both copies diverge, FileSync preserves them for review.

package main

// ConflictDecision tells the receiver whether to keep its copy, accept the
// incoming copy, or keep both pending a user decision.
type ConflictDecision string

const (
	// InSync indicates both endpoints hold identical content hashes.
	// No file replacement or conflict handling is required because both
	// devices already contain the same file contents.
	InSync ConflictDecision = "in-sync"

	// AcceptRemote indicates only the peer modified the file since the common base.
	// The incoming version can therefore replace the unchanged local version
	// without losing an independent local edit.
	AcceptRemote ConflictDecision = "accept-remote"

	// KeepLocal indicates only the local copy diverged from the common base.
	// The received file represents an older or unchanged version, so the
	// current local contents should remain in Synced Files.
	KeepLocal ConflictDecision = "keep-local"

	// Conflict indicates both endpoints diverged independently or lack a shared history.
	// FileSync preserves both versions instead of choosing one automatically.
	Conflict ConflictDecision = "conflict"
)

// DetectConflict compares the receiver and sender digests against the shared
// SHA-256 digest. An empty local digest means the receiver has no copy. An
// empty shared digest means there is no recorded baseline for divergent copies.
func DetectConflict(sharedFileDigest string, localFileDigest string, incomingFileDigest string) ConflictDecision {
	switch {
	// Two identical copies need no file replacement.
	case localFileDigest == incomingFileDigest:
		return InSync

	// The incoming copy can be installed when there is no local edit to lose.
	case localFileDigest == "", sharedFileDigest != "" && localFileDigest == sharedFileDigest:
		return AcceptRemote

	// An unchanged sender cannot replace a divergent local copy.
	case sharedFileDigest != "" && incomingFileDigest == sharedFileDigest:
		return KeepLocal

	// Divergent edits and unknown history both require preserving the copies.
	default:
		return Conflict
	}
}
