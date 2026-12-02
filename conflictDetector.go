// Author: Santosh Tripathee

package main

// ConflictDecision classifies the outcome of comparing a received file against local state.
type ConflictDecision string

const (
	// InSync indicates both endpoints hold identical content hashes.
	InSync ConflictDecision = "in-sync"
	// AcceptRemote indicates only the peer modified the file since the common base.
	AcceptRemote ConflictDecision = "accept-remote"
	// KeepLocal indicates only the local copy diverged from the common base.
	KeepLocal ConflictDecision = "keep-local"
	// Conflict indicates both endpoints diverged independently or lack a shared history.
	Conflict ConflictDecision = "conflict"
)

// DetectConflict evaluates base, local, and remote SHA-256 digests to determine
// whether an incoming transfer can be applied directly or must be flagged as a conflict.
func DetectConflict(baseHash string, localHash string, remoteHash string) ConflictDecision {
	switch {
	case localHash == remoteHash:
		return InSync
	case localHash == "", baseHash != "" && localHash == baseHash:
		return AcceptRemote
	case baseHash != "" && remoteHash == baseHash:
		return KeepLocal
	default:
		return Conflict
	}
}
