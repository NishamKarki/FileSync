// Author: Rabindra Neupane
//
// Shared transfer validation and helper utilities for FileSync.
//
// This file validates received chunk integrity, provides strict JSON helpers
// for transfer endpoints, reports transfer failures, and moves verified staged
// chunks into the persistent File Chunks cache.
package network

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
)

// Limit a single transferred chunk to 16 MiB.
const maxTransferChunkSize = 16 << 20

// This received-chunk integrity validation was implemented by Nisham Karki.
//
// ErrReceivedChunkIntegrity is the sentinel error wrapped by all received-chunk
// integrity failures so callers can recognize integrity problems with errors.Is.
var ErrReceivedChunkIntegrity = errors.New("received chunk integrity verification failed")

// ReceivedChunkIntegrityCode classifies the specific reason an incoming or
// staged chunk failed validation.
type ReceivedChunkIntegrityCode string

const (
	IntegrityInvalidMetadata ReceivedChunkIntegrityCode = "INVALID_METADATA"
	IntegrityInvalidIndex    ReceivedChunkIntegrityCode = "INVALID_INDEX"
	IntegritySizeMismatch    ReceivedChunkIntegrityCode = "SIZE_MISMATCH"
	IntegrityHashMismatch    ReceivedChunkIntegrityCode = "HASH_MISMATCH"
)

// ReceivedChunkIntegrityError carries structured diagnostics for a rejected
// chunk, including expected and actual size/hash values where available.
type ReceivedChunkIntegrityError struct {
	Code         ReceivedChunkIntegrityCode
	ChunkIndex   int
	ExpectedSize int64
	ActualSize   int64
	ExpectedHash string
	ActualHash   string
	Cause        error
}

// Error returns a detailed explanation for the specific integrity check that failed.
func (e *ReceivedChunkIntegrityError) Error() string {
	switch e.Code {
	case IntegrityInvalidMetadata:
		return fmt.Sprintf("chunk %d rejected because transfer metadata is invalid: %v", e.ChunkIndex, e.Cause)
	case IntegrityInvalidIndex:
		return fmt.Sprintf("chunk %d rejected because the chunk index is outside the expected range", e.ChunkIndex)
	case IntegritySizeMismatch:
		return fmt.Sprintf("chunk %d rejected because its size does not match: expected %d bytes, received %d bytes", e.ChunkIndex, e.ExpectedSize, e.ActualSize)
	case IntegrityHashMismatch:
		return fmt.Sprintf("chunk %d rejected because its SHA-256 hash does not match: expected %s, received %s", e.ChunkIndex, e.ExpectedHash, e.ActualHash)
	default:
		return fmt.Sprintf("chunk %d failed integrity verification", e.ChunkIndex)
	}
}

// Unwrap allows errors.Is to match every structured integrity failure against
// the shared ErrReceivedChunkIntegrity sentinel.
func (e *ReceivedChunkIntegrityError) Unwrap() error {
	return ErrReceivedChunkIntegrity
}

// expectedReceivedChunkSize validates the transfer metadata and calculates the
// exact expected byte length for one chunk.
//
// Normal chunks use meta.ChunkSize while the final chunk may contain fewer
// bytes depending on the total file size.
func expectedReceivedChunkSize(meta FileMetadata, idx int) (int64, error) {
	if err := validateFileMetadata(meta); err != nil {
		return 0, &ReceivedChunkIntegrityError{Code: IntegrityInvalidMetadata, ChunkIndex: idx, Cause: err}
	}
	if idx < 0 || idx >= len(meta.ChunkHashes) {
		return 0, &ReceivedChunkIntegrityError{Code: IntegrityInvalidIndex, ChunkIndex: idx}
	}

	wantSize := meta.ChunkSize
	if idx == len(meta.ChunkHashes)-1 {
		wantSize = meta.FileSize - int64(idx)*meta.ChunkSize
	}

	// Reject impossible or oversized expected chunk lengths before reading data.
	if wantSize < 0 || wantSize > maxTransferChunkSize {
		return 0, &ReceivedChunkIntegrityError{Code: IntegritySizeMismatch, ChunkIndex: idx, ExpectedSize: wantSize, ActualSize: -1}
	}

	return wantSize, nil
}

// This received-chunk validation logic was implemented by Nisham Karki.
//
// ValidateReceivedChunkIntegrity verifies metadata, chunk index, byte length,
// and SHA-256 digest before a received chunk is written to staging or used for
// reconstruction.
func ValidateReceivedChunkIntegrity(meta FileMetadata, idx int, chunkData []byte) error {
	// Determine the exact number of bytes this chunk should contain.
	wantSize, err := expectedReceivedChunkSize(meta, idx)
	if err != nil {
		return err
	}

	// Size validation catches truncated or oversized chunks before hashing them.
	gotSize := int64(len(chunkData))
	if gotSize != wantSize {
		return &ReceivedChunkIntegrityError{
			Code:         IntegritySizeMismatch,
			ChunkIndex:   idx,
			ExpectedSize: wantSize,
			ActualSize:   gotSize,
		}
	}

	/*
		Recompute SHA-256 from the received bytes and compare it with the
		expected digest from the ordered file metadata.
	*/
	sum := sha256.Sum256(chunkData)
	gotHash := hex.EncodeToString(sum[:])
	wantHash := meta.ChunkHashes[idx]
	if gotHash != wantHash {
		return &ReceivedChunkIntegrityError{
			Code:         IntegrityHashMismatch,
			ChunkIndex:   idx,
			ExpectedSize: wantSize,
			ActualSize:   gotSize,
			ExpectedHash: wantHash,
			ActualHash:   gotHash,
		}
	}

	return nil
}

// readTransferJSON validates a POST request and decodes exactly one strict JSON payload.
//
// Unknown fields and additional JSON values are rejected so transfer endpoints
// do not silently accept malformed or ambiguous requests.
func readTransferJSON(w http.ResponseWriter, r *http.Request, target interface{}) error {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		return fmt.Errorf("only POST requests are allowed")
	}

	// Bound request bodies to prevent unexpectedly large JSON payloads.
	r.Body = http.MaxBytesReader(w, r.Body, 8<<20)
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()

	if err := dec.Decode(target); err != nil {
		return err
	}

	// Require the body to contain exactly one JSON object/value.
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		return fmt.Errorf("expected one JSON object")
	}

	return nil
}

// writeTransferJSON serializes a transfer response as application/json.
func writeTransferJSON(w http.ResponseWriter, payload interface{}) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(payload)
}

// reportTransferFailure logs transfer-stage diagnostics and returns the same
// failure to the remote peer as an HTTP error response.
func reportTransferFailure(w http.ResponseWriter, transferID, fileName, stage string, err error, code int) {
	fmt.Printf(
		"Transfer completion failed: id=%q file=%q stage=%q error=%q\n",
		transferID, fileName, stage, err.Error(),
	)
	http.Error(w, fmt.Sprintf("%s: %v", stage, err), code)
}

// cacheVerifiedTransfer copies a completed transfer's verified staged chunks
// into FileSync's persistent File Chunks directory and updates the optional
// chunk index.
//
// Every staged chunk is verified again before it becomes reusable cached data.
func cacheVerifiedTransfer(root, staging string, meta FileMetadata, indexes ...*ChunkFileIndex) error {
	var idxStore *ChunkFileIndex
	if len(indexes) > 0 {
		idxStore = indexes[0]
	}

	// Create the persistent chunk directory for this synchronized file.
	chunkDir := filepath.Join(root, "File Chunks", meta.FileName)
	if err := os.MkdirAll(chunkDir, 0755); err != nil {
		return err
	}

	/*
		Process chunks in metadata order, verifying each staged copy before
		writing it into the normal chunk cache.
	*/
	for seq := range meta.ChunkHashes {
		blkName := fmt.Sprintf("chunk_%d.chunk", seq)
		stagedPath := filepath.Join(staging, meta.FileName, blkName)

		payload, err := readVerifiedChunk(stagedPath, meta, seq)
		if err != nil {
			return err
		}

		storedPath := filepath.Join(chunkDir, blkName)
		if err := os.WriteFile(storedPath, payload, 0644); err != nil {
			return err
		}

		// Register the verified cached path for later chunk lookup when an index is available.
		if idxStore != nil {
			idxStore.Add(meta.ChunkHashes[seq], storedPath)
		}
	}

	return nil
}
