// Author: Rabindra Neupane
//
// Shared transfer helpers for strict JSON request/response handling, received
// chunk size/SHA-256 verification, and staging-to-cache promotion.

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

// maxChunkSize caps individual transferred chunk payloads at 16 MiB.
const maxChunkSize = 16 << 20

// ErrReceivedChunkIntegrity is the sentinel error wrapped by all received-chunk
// integrity failures.
// Author: Nisham Karki
var ErrReceivedChunkIntegrity = errors.New("received chunk integrity verification failed")

// ReceivedChunkIntegrityCode enumerates specific chunk validation failures.
type ReceivedChunkIntegrityCode string

const (
	IntegrityInvalidMetadata ReceivedChunkIntegrityCode = "INVALID_METADATA"
	IntegrityInvalidIndex    ReceivedChunkIntegrityCode = "INVALID_INDEX"
	IntegritySizeMismatch    ReceivedChunkIntegrityCode = "SIZE_MISMATCH"
	IntegrityHashMismatch    ReceivedChunkIntegrityCode = "HASH_MISMATCH"
)

// ReceivedChunkIntegrityError carries structured expected vs actual diagnostics
// when an incoming or staged chunk fails verification.
type ReceivedChunkIntegrityError struct {
	Code         ReceivedChunkIntegrityCode
	ChunkIndex   int
	ExpectedSize int64
	ActualSize   int64
	ExpectedHash string
	ActualHash   string
	Cause        error
}

// Error formats a human-readable diagnostic string for the failed check.
func (integrityErr *ReceivedChunkIntegrityError) Error() string {
	switch integrityErr.Code {
	case IntegrityInvalidMetadata:
		return fmt.Sprintf("chunk %d rejected because transfer metadata is invalid: %v", integrityErr.ChunkIndex, integrityErr.Cause)
	case IntegrityInvalidIndex:
		return fmt.Sprintf("chunk %d rejected because the chunk index is outside the expected range", integrityErr.ChunkIndex)
	case IntegritySizeMismatch:
		return fmt.Sprintf("chunk %d rejected because its size does not match: expected %d bytes, received %d bytes", integrityErr.ChunkIndex, integrityErr.ExpectedSize, integrityErr.ActualSize)
	case IntegrityHashMismatch:
		return fmt.Sprintf("chunk %d rejected because its SHA-256 hash does not match: expected %s, received %s", integrityErr.ChunkIndex, integrityErr.ExpectedHash, integrityErr.ActualHash)
	default:
		return fmt.Sprintf("chunk %d failed integrity verification", integrityErr.ChunkIndex)
	}
}

// Unwrap allows errors.Is to match against ErrReceivedChunkIntegrity.
func (integrityErr *ReceivedChunkIntegrityError) Unwrap() error {
	return ErrReceivedChunkIntegrity
}

// expectedChunkBytes computes and validates the exact expected byte length for
// blockIdx in metaSpecObj.
func expectedChunkBytes(metaSpecObj FileMetadata, blockIdx int) (int64, error) {
	if metaValidErr := validateFileMetadata(metaSpecObj); metaValidErr != nil {
		return 0, &ReceivedChunkIntegrityError{Code: IntegrityInvalidMetadata, ChunkIndex: blockIdx, Cause: metaValidErr}
	}
	if blockIdx < 0 || blockIdx >= len(metaSpecObj.ChunkHashes) {
		return 0, &ReceivedChunkIntegrityError{Code: IntegrityInvalidIndex, ChunkIndex: blockIdx}
	}

	targetByteLen := metaSpecObj.ChunkSize
	if blockIdx == len(metaSpecObj.ChunkHashes)-1 {
		targetByteLen = metaSpecObj.FileSize - int64(blockIdx)*metaSpecObj.ChunkSize
	}
	if targetByteLen < 0 || targetByteLen > maxChunkSize {
		return 0, &ReceivedChunkIntegrityError{Code: IntegritySizeMismatch, ChunkIndex: blockIdx, ExpectedSize: targetByteLen, ActualSize: -1}
	}
	return targetByteLen, nil
}

// ValidateReceivedChunkIntegrity checks metadata validity, chunk index bounds,
// byte length, and SHA-256 digest before accepting rawBlockBytes.
// Author: Nisham Karki
func ValidateReceivedChunkIntegrity(metaSpecObj FileMetadata, blockIdx int, rawBlockBytes []byte) error {
	expectedByteLen, lenCalcErr := expectedChunkBytes(metaSpecObj, blockIdx)
	if lenCalcErr != nil {
		return lenCalcErr
	}

	actualByteLen := int64(len(rawBlockBytes))
	if actualByteLen != expectedByteLen {
		return &ReceivedChunkIntegrityError{
			Code:         IntegritySizeMismatch,
			ChunkIndex:   blockIdx,
			ExpectedSize: expectedByteLen,
			ActualSize:   actualByteLen,
		}
	}

	actualShaSum := sha256.Sum256(rawBlockBytes)
	actualHexHash := hex.EncodeToString(actualShaSum[:])
	wantedHexHash := metaSpecObj.ChunkHashes[blockIdx]
	if actualHexHash != wantedHexHash {
		return &ReceivedChunkIntegrityError{
			Code:         IntegrityHashMismatch,
			ChunkIndex:   blockIdx,
			ExpectedSize: expectedByteLen,
			ActualSize:   actualByteLen,
			ExpectedHash: wantedHexHash,
			ActualHash:   actualHexHash,
		}
	}
	return nil
}

// readTransferJSON enforces POST, caps body size at 8 MiB, and decodes a single
// strict JSON object into targetStructPtr.
func readTransferJSON(respWriter http.ResponseWriter, inboundHttpReq *http.Request, targetStructPtr interface{}) error {
	if inboundHttpReq.Method != http.MethodPost {
		respWriter.Header().Set("Allow", http.MethodPost)
		return fmt.Errorf("only POST requests are allowed")
	}

	inboundHttpReq.Body = http.MaxBytesReader(respWriter, inboundHttpReq.Body, 8<<20)
	strictJsonDec := json.NewDecoder(inboundHttpReq.Body)
	strictJsonDec.DisallowUnknownFields()
	if decodeErr := strictJsonDec.Decode(targetStructPtr); decodeErr != nil {
		return decodeErr
	}
	if trailingErr := strictJsonDec.Decode(&struct{}{}); trailingErr != io.EOF {
		return fmt.Errorf("expected one JSON object")
	}
	return nil
}

// writeTransferJSON encodes replyPayload as application/json to respWriter.
func writeTransferJSON(respWriter http.ResponseWriter, replyPayload interface{}) {
	respWriter.Header().Set("Content-Type", "application/json")
	json.NewEncoder(respWriter).Encode(replyPayload)
}

// reportTransferFailure logs structured failure context and sends an HTTP error.
func reportTransferFailure(respWriter http.ResponseWriter, sessionIDStr, targetRelPath, failureStageStr string, failureCauseErr error, httpStatusNum int) {
	fmt.Printf(
		"Transfer completion failed: id=%q file=%q stage=%q error=%q\n",
		sessionIDStr, targetRelPath, failureStageStr, failureCauseErr.Error(),
	)
	http.Error(respWriter, fmt.Sprintf("%s: %v", failureStageStr, failureCauseErr), httpStatusNum)
}

// cacheVerifiedTransfer re-verifies each staged chunk under transferStageRoot
// and persists it into File Chunks and optional ChunkFileIndex.
func cacheVerifiedTransfer(projectRootDir, transferStageRoot string, metaSpecObj FileMetadata, optionalIndexes ...*ChunkFileIndex) error {
	var chunkIndexRef *ChunkFileIndex
	if len(optionalIndexes) > 0 {
		chunkIndexRef = optionalIndexes[0]
	}

	perFileCacheDir := filepath.Join(projectRootDir, "File Chunks", metaSpecObj.FileName)
	if mkdirErr := os.MkdirAll(perFileCacheDir, 0755); mkdirErr != nil {
		return mkdirErr
	}

	for blockIdx := range metaSpecObj.ChunkHashes {
		blockFileName := fmt.Sprintf("chunk_%d.chunk", blockIdx)
		stagedBlockPath := filepath.Join(transferStageRoot, metaSpecObj.FileName, blockFileName)

		verifiedBytes, readVerifyErr := readVerifiedChunk(stagedBlockPath, metaSpecObj, blockIdx)
		if readVerifyErr != nil {
			return readVerifyErr
		}
		destBlockPath := filepath.Join(perFileCacheDir, blockFileName)
		if writeErr := os.WriteFile(destBlockPath, verifiedBytes, 0644); writeErr != nil {
			return writeErr
		}
		if chunkIndexRef != nil {
			chunkIndexRef.Add(metaSpecObj.ChunkHashes[blockIdx], destBlockPath)
		}
	}
	return nil
}
