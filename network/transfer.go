// Author: Rabindra Neupane

// Transfer handlers share request decoding, chunk validation, and cache staging.
// Length and SHA-256 checks prevent invalid chunk data from becoming reusable.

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
const maxChunkSize = 16 << 20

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
func (caughtOperationError *ReceivedChunkIntegrityError) Error() string {
	switch caughtOperationError.Code {
	case IntegrityInvalidMetadata:
		return fmt.Sprintf("chunk %d rejected because transfer metadata is invalid: %v", caughtOperationError.ChunkIndex, caughtOperationError.Cause)
	case IntegrityInvalidIndex:
		return fmt.Sprintf("chunk %d rejected because the chunk index is outside the expected range", caughtOperationError.ChunkIndex)
	case IntegritySizeMismatch:
		return fmt.Sprintf("chunk %d rejected because its size does not match: expected %d bytes, received %d bytes", caughtOperationError.ChunkIndex, caughtOperationError.ExpectedSize, caughtOperationError.ActualSize)
	case IntegrityHashMismatch:
		return fmt.Sprintf("chunk %d rejected because its SHA-256 hash does not match: expected %s, received %s", caughtOperationError.ChunkIndex, caughtOperationError.ExpectedHash, caughtOperationError.ActualHash)
	default:
		return fmt.Sprintf("chunk %d failed integrity verification", caughtOperationError.ChunkIndex)
	}
}

// Unwrap allows errors.Is to match every structured integrity failure against
// the shared ErrReceivedChunkIntegrity sentinel.
func (caughtOperationError *ReceivedChunkIntegrityError) Unwrap() error {
	return ErrReceivedChunkIntegrity
}

// expectedChunkBytes validates the transfer metadata and calculates the
// exact expected byte length for one chunk.
//
// Normal chunks use meta.ChunkSize while the final chunk may contain fewer
// bytes depending on the total file size.
func expectedChunkBytes(chunkBytesMeta FileMetadata, currentChunkIndex int) (int64, error) {
	if validateFileError := validateFileMetadata(chunkBytesMeta); validateFileError != nil {
		return 0, &ReceivedChunkIntegrityError{Code: IntegrityInvalidMetadata, ChunkIndex: currentChunkIndex, Cause: validateFileError}
	}
	if currentChunkIndex < 0 || currentChunkIndex >= len(chunkBytesMeta.ChunkHashes) {
		return 0, &ReceivedChunkIntegrityError{Code: IntegrityInvalidIndex, ChunkIndex: currentChunkIndex}
	}

	transferWantSize := chunkBytesMeta.ChunkSize
	if currentChunkIndex == len(chunkBytesMeta.ChunkHashes)-1 {
		transferWantSize = chunkBytesMeta.FileSize - int64(currentChunkIndex)*chunkBytesMeta.ChunkSize
	}

	// Reject impossible or oversized expected chunk lengths before reading data.
	if transferWantSize < 0 || transferWantSize > maxChunkSize {
		return 0, &ReceivedChunkIntegrityError{Code: IntegritySizeMismatch, ChunkIndex: currentChunkIndex, ExpectedSize: transferWantSize, ActualSize: -1}
	}

	return transferWantSize, nil
}

// This received-chunk validation logic was implemented by Nisham Karki.
//
// ValidateReceivedChunkIntegrity verifies metadata, chunk index, byte length,
// and SHA-256 digest before a received chunk is written to staging or used for
// reconstruction.
func ValidateReceivedChunkIntegrity(chunkIntegrityMeta FileMetadata, currentChunkIndex int, transferChunkData []byte) error {
	// Determine the exact number of bytes this chunk should contain.
	transferWantSize, expectedChunkError := expectedChunkBytes(chunkIntegrityMeta, currentChunkIndex)
	if expectedChunkError != nil {
		return expectedChunkError
	}

	// Size validation catches truncated or oversized chunks before hashing them.
	transferGotSize := int64(len(transferChunkData))
	if transferGotSize != transferWantSize {
		return &ReceivedChunkIntegrityError{
			Code:         IntegritySizeMismatch,
			ChunkIndex:   currentChunkIndex,
			ExpectedSize: transferWantSize,
			ActualSize:   transferGotSize,
		}
	}

	/*
		Recompute SHA-256 from the received bytes and compare it with the
		expected digest from the ordered file metadata.
	*/
	computedChunkDigest := sha256.Sum256(transferChunkData)
	transferGotHash := hex.EncodeToString(computedChunkDigest[:])
	transferWantHash := chunkIntegrityMeta.ChunkHashes[currentChunkIndex]
	if transferGotHash != transferWantHash {
		return &ReceivedChunkIntegrityError{
			Code:         IntegrityHashMismatch,
			ChunkIndex:   currentChunkIndex,
			ExpectedSize: transferWantSize,
			ActualSize:   transferGotSize,
			ExpectedHash: transferWantHash,
			ActualHash:   transferGotHash,
		}
	}

	return nil
}

// readTransferJSON validates a POST request and decodes exactly one strict JSON payload.
//
// Unknown fields and additional JSON values are rejected so transfer endpoints
// do not silently accept malformed or ambiguous requests.
func readTransferJSON(httpResponseWriter http.ResponseWriter, incomingHTTPRequest *http.Request, selectedTransferTarget interface{}) error {
	if incomingHTTPRequest.Method != http.MethodPost {
		httpResponseWriter.Header().Set("Allow", http.MethodPost)
		return fmt.Errorf("only POST requests are allowed")
	}

	// Bound request bodies to prevent unexpectedly large JSON payloads.
	incomingHTTPRequest.Body = http.MaxBytesReader(httpResponseWriter, incomingHTTPRequest.Body, 8<<20)
	newDecoderDec := json.NewDecoder(incomingHTTPRequest.Body)
	newDecoderDec.DisallowUnknownFields()

	if payloadDecodingError := newDecoderDec.Decode(selectedTransferTarget); payloadDecodingError != nil {
		return payloadDecodingError
	}

	// Require the body to contain exactly one JSON object/value.
	if operationDecodeError := newDecoderDec.Decode(&struct{}{}); operationDecodeError != io.EOF {
		return fmt.Errorf("expected one JSON object")
	}

	return nil
}

// writeTransferJSON serializes a transfer response as application/json.
// The handler sends the protocol response with its JSON content type.
func writeTransferJSON(httpResponseWriter http.ResponseWriter, currentRequestPayload interface{}) {
	httpResponseWriter.Header().Set("Content-Type", "application/json")
	json.NewEncoder(httpResponseWriter).Encode(currentRequestPayload)
}

// reportTransferFailure logs transfer-stage diagnostics and returns the same
// failure to the remote peer as an HTTP error response.
func reportTransferFailure(httpResponseWriter http.ResponseWriter, activeTransferID, workspaceFileName, transferFailureStage string, currentOperationError error, transferFailureCode int) {
	fmt.Printf(
		"Transfer completion failed: id=%q file=%q stage=%q error=%q\n",
		activeTransferID, workspaceFileName, transferFailureStage, currentOperationError.Error(),
	)
	http.Error(httpResponseWriter, fmt.Sprintf("%s: %v", transferFailureStage, currentOperationError), transferFailureCode)
}

// cacheVerifiedTransfer copies a completed transfer's verified staged chunks
// into FileSync's persistent File Chunks directory and updates the optional
// chunk index.
//
// Every staged chunk is verified again before it becomes reusable cached data.
func cacheVerifiedTransfer(verifiedTransferRoot, verifiedTransferStaging string, verifiedTransferMeta FileMetadata, verifiedTransferIndexes ...*ChunkFileIndex) error {
	var transferIdxStore *ChunkFileIndex
	if len(verifiedTransferIndexes) > 0 {
		transferIdxStore = verifiedTransferIndexes[0]
	}

	// Create the persistent chunk directory for this synchronized file.
	transferChunkDir := filepath.Join(verifiedTransferRoot, "File Chunks", verifiedTransferMeta.FileName)
	if mkdirAllError := os.MkdirAll(transferChunkDir, 0755); mkdirAllError != nil {
		return mkdirAllError
	}

	/*
		Process chunks in metadata order, verifying each staged copy before
		writing it into the normal chunk cache.
	*/
	for chunkSequenceNumber := range verifiedTransferMeta.ChunkHashes {
		transferBlkName := fmt.Sprintf("chunk_%d.chunk", chunkSequenceNumber)
		transferStagedPath := filepath.Join(verifiedTransferStaging, verifiedTransferMeta.FileName, transferBlkName)

		currentRequestPayload, readVerifiedError := readVerifiedChunk(transferStagedPath, verifiedTransferMeta, chunkSequenceNumber)
		if readVerifiedError != nil {
			return readVerifiedError
		}

		transferStoredPath := filepath.Join(transferChunkDir, transferBlkName)
		if writeFileError := os.WriteFile(transferStoredPath, currentRequestPayload, 0644); writeFileError != nil {
			return writeFileError
		}

		// Register the verified cached path for later chunk lookup when an index is available.
		if transferIdxStore != nil {
			transferIdxStore.Add(verifiedTransferMeta.ChunkHashes[chunkSequenceNumber], transferStoredPath)
		}
	}

	return nil
}
