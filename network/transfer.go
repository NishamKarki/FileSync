// Author: Rabindra Neupane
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

const maxTransferChunkSize = 16 << 20

// Nisham Karki
// ErrReceivedChunkIntegrity is the sentinel error wrapped by all received-chunk integrity failures.
var ErrReceivedChunkIntegrity = errors.New("received chunk integrity verification failed")

// ReceivedChunkIntegrityCode classifies why an incoming or staged chunk failed validation.
type ReceivedChunkIntegrityCode string

const (
	IntegrityInvalidMetadata ReceivedChunkIntegrityCode = "INVALID_METADATA"
	IntegrityInvalidIndex    ReceivedChunkIntegrityCode = "INVALID_INDEX"
	IntegritySizeMismatch    ReceivedChunkIntegrityCode = "SIZE_MISMATCH"
	IntegrityHashMismatch    ReceivedChunkIntegrityCode = "HASH_MISMATCH"
)

// ReceivedChunkIntegrityError carries structured diagnostics for a rejected chunk.
type ReceivedChunkIntegrityError struct {
	Code         ReceivedChunkIntegrityCode
	ChunkIndex   int
	ExpectedSize int64
	ActualSize   int64
	ExpectedHash string
	ActualHash   string
	Cause        error
}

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

func (e *ReceivedChunkIntegrityError) Unwrap() error {
	return ErrReceivedChunkIntegrity
}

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
	if wantSize < 0 || wantSize > maxTransferChunkSize {
		return 0, &ReceivedChunkIntegrityError{Code: IntegritySizeMismatch, ChunkIndex: idx, ExpectedSize: wantSize, ActualSize: -1}
	}
	return wantSize, nil
}

// ValidateReceivedChunkIntegrity verifies metadata, chunk index, byte length, and SHA-256 digest
// before a received chunk is written to staging or used for reconstruction.
func ValidateReceivedChunkIntegrity(meta FileMetadata, idx int, chunkData []byte) error {
	wantSize, err := expectedReceivedChunkSize(meta, idx)
	if err != nil {
		return err
	}
	gotSize := int64(len(chunkData))
	if gotSize != wantSize {
		return &ReceivedChunkIntegrityError{
			Code:         IntegritySizeMismatch,
			ChunkIndex:   idx,
			ExpectedSize: wantSize,
			ActualSize:   gotSize,
		}
	}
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

// readTransferJSON validates a POST request and decodes a single strict JSON payload.
func readTransferJSON(w http.ResponseWriter, r *http.Request, target interface{}) error {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		return fmt.Errorf("only POST requests are allowed")
	}

	r.Body = http.MaxBytesReader(w, r.Body, 8<<20)
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()

	if err := dec.Decode(target); err != nil {
		return err
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		return fmt.Errorf("expected one JSON object")
	}
	return nil
}

// writeTransferJSON serializes payload as application/json to the response writer.
func writeTransferJSON(w http.ResponseWriter, payload interface{}) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(payload)
}

// reportTransferFailure logs stage diagnostics and writes an HTTP error response.
func reportTransferFailure(w http.ResponseWriter, transferID, fileName, stage string, err error, code int) {
	fmt.Printf(
		"Transfer completion failed: id=%q file=%q stage=%q error=%q\n",
		transferID, fileName, stage, err.Error(),
	)
	http.Error(w, fmt.Sprintf("%s: %v", stage, err), code)
}

// cacheVerifiedTransfer persists verified staged chunks into File Chunks and updates any provided index.
func cacheVerifiedTransfer(root, staging string, meta FileMetadata, indexes ...*ChunkFileIndex) error {
	var idxStore *ChunkFileIndex
	if len(indexes) > 0 {
		idxStore = indexes[0]
	}

	chunkDir := filepath.Join(root, "File Chunks", meta.FileName)
	if err := os.MkdirAll(chunkDir, 0755); err != nil {
		return err
	}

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
		if idxStore != nil {
			idxStore.Add(meta.ChunkHashes[seq], storedPath)
		}
	}
	return nil
}
