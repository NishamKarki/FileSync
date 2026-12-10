// Author: Santosh Tripathee
//
// Three-way conflict decision logic for FileSync.
//
// The detector compares the last hash both peers agreed on with the current
// local and incoming SHA-256 hashes. This allows FileSync to distinguish a
// normal one-sided update from two devices editing the same file independently.

package main

// ConflictDecision classifies the outcome of comparing a received file against local state.
//
// The decision is later used by the receiver to determine whether the incoming
// revision can be applied automatically, should be ignored in favor of the
// local copy, or must be preserved as a conflict for user resolution.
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

// DetectConflict evaluates base, local, and remote SHA-256 digests to determine
// whether an incoming transfer can be applied directly or must be flagged as a conflict.
//
// baseHash represents the last whole-file digest both peers agreed on.
// localHash represents the receiver's current file, while remoteHash represents
// the incoming revision. Comparing all three values provides a simple three-way
// conflict check without relying only on timestamps or version numbers.
func DetectConflict(baseHash string, localHash string, remoteHash string) ConflictDecision {
	switch {
	// Identical current hashes mean both peers already contain the same bytes,
	// regardless of which version number or transfer path produced them.
	case localHash == remoteHash:
		return InSync

	// This branch represents the case where the local side is considered
	// unchanged relative to the shared base, allowing the incoming revision
	// to become the new active version.
	case localHash == "", baseHash != "" && localHash == baseHash:
		return AcceptRemote

	// If the incoming hash is still equal to the shared base, the peer has not
	// changed the file while the local device has. Keep the newer local work
	// instead of replacing it with the previously synchronized contents.
	case baseHash != "" && remoteHash == baseHash:
		return KeepLocal

	// Any remaining combination means FileSync cannot safely determine that
	// only one side changed. This includes independent edits and cases where
	// there is no usable shared base, so both versions must be preserved.
	default:
		return Conflict
	}
}
