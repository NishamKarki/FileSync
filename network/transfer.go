// Author: Rabindra Neupane
//
// Shared transfer helpers bound JSON input, validate individual blocks, report failures, and
// publish verified staged chunks to the cache.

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

// ReceivedChunkIntegrityError holds structured diagnostics for a rejected chunk, including
// expected and actual size/hash values where available.
type ReceivedChunkIntegrityError struct {
	ChunkIntegrityErrorCode  ReceivedChunkIntegrityCode `json:"Code"`
	FailedChunkIndex         int                        `json:"ChunkIndex"`
	ExpectedChunkSize        int64                      `json:"ExpectedSize"`
	ActualChunkSize          int64                      `json:"ActualSize"`
	ExpectedChunkDigest      string                     `json:"ExpectedHash"`
	ActualChunkDigest        string                     `json:"ActualHash"`
	UnderlyingIntegrityError error                      `json:"Cause"`
}

// Error reports a detailed explanation for the specific integrity check that failed.
func (reportedErrorDetails *ReceivedChunkIntegrityError) Error() string {
	switch reportedErrorDetails.ChunkIntegrityErrorCode {
	case IntegrityInvalidMetadata:
		return fmt.Sprintf("chunk %d rejected because transfer metadata is invalid: %v", reportedErrorDetails.FailedChunkIndex, reportedErrorDetails.UnderlyingIntegrityError)
	case IntegrityInvalidIndex:
		return fmt.Sprintf("chunk %d rejected because the chunk index is outside the expected range", reportedErrorDetails.FailedChunkIndex)
	case IntegritySizeMismatch:
		return fmt.Sprintf("chunk %d rejected because its size does not match: expected %d bytes, received %d bytes", reportedErrorDetails.FailedChunkIndex, reportedErrorDetails.ExpectedChunkSize, reportedErrorDetails.ActualChunkSize)
	case IntegrityHashMismatch:
		return fmt.Sprintf("chunk %d rejected because its SHA-256 hash does not match: expected %s, received %s", reportedErrorDetails.FailedChunkIndex, reportedErrorDetails.ExpectedChunkDigest, reportedErrorDetails.ActualChunkDigest)
	default:
		return fmt.Sprintf("chunk %d failed integrity verification", reportedErrorDetails.FailedChunkIndex)
	}
}

// Unwrap allows errors.Is to match every structured integrity failure against
// the shared ErrReceivedChunkIntegrity sentinel.
func (reportedErrorDetails *ReceivedChunkIntegrityError) Unwrap() error {
	return ErrReceivedChunkIntegrity
}

// expectedReceivedChunkSize checks the transfer metadata and calculates the exact expected byte
// length for one chunk.
//
// Normal chunks use meta.ChunkSize while the final chunk may contain fewer
// bytes depending on the total file size.
func expectedReceivedChunkSize(proposedFileMetadata FileMetadata, currentChunkIndex int) (int64, error) {
	if currentOperationError := validateFileMetadata(proposedFileMetadata); currentOperationError != nil {
		return 0, &ReceivedChunkIntegrityError{ChunkIntegrityErrorCode: IntegrityInvalidMetadata, FailedChunkIndex: currentChunkIndex, UnderlyingIntegrityError: currentOperationError}
	}
	if currentChunkIndex < 0 || currentChunkIndex >= len(proposedFileMetadata.OrderedChunkDigests) {
		return 0, &ReceivedChunkIntegrityError{ChunkIntegrityErrorCode: IntegrityInvalidIndex, FailedChunkIndex: currentChunkIndex}
	}

	// Begin with the standard chunk size. The final chunk can be smaller when the file ends
	// partway through a block.
	expectedPayloadSize := proposedFileMetadata.FixedChunkSize
	if currentChunkIndex == len(proposedFileMetadata.OrderedChunkDigests)-1 {
		expectedPayloadSize = proposedFileMetadata.FileContentSize - int64(currentChunkIndex)*proposedFileMetadata.FixedChunkSize
	}

	// Refuse impossible or oversized expected chunk lengths before reading data.
	if expectedPayloadSize < 0 || expectedPayloadSize > maxTransferChunkSize {
		return 0, &ReceivedChunkIntegrityError{ChunkIntegrityErrorCode: IntegritySizeMismatch, FailedChunkIndex: currentChunkIndex, ExpectedChunkSize: expectedPayloadSize, ActualChunkSize: -1}
	}

	return expectedPayloadSize, nil
}

// This received-chunk validation logic was implemented by Nisham Karki.
//
// ValidateReceivedChunkIntegrity confirms metadata, chunk index, byte length, and SHA-256 digest
// before a received chunk is written to staging or used for reconstruction.
func ValidateReceivedChunkIntegrity(proposedFileMetadata FileMetadata, currentChunkIndex int, currentChunkBytes []byte) error {
	// Identify the exact number of bytes this chunk should contain.
	expectedPayloadSize, currentOperationError := expectedReceivedChunkSize(proposedFileMetadata, currentChunkIndex)
	if currentOperationError != nil {
		return currentOperationError
	}

	// Size validation catches truncated or oversized chunks before hashing them.
	receivedContentSize := int64(len(currentChunkBytes))
	if receivedContentSize != expectedPayloadSize {
		return &ReceivedChunkIntegrityError{
			ChunkIntegrityErrorCode: IntegritySizeMismatch,
			FailedChunkIndex:        currentChunkIndex,
			ExpectedChunkSize:       expectedPayloadSize,
			ActualChunkSize:         receivedContentSize,
		}
	}

	/*
		Recompute SHA-256 from the received bytes and compare it with the
		expected digest from the ordered file metadata.
	*/
	computedDigestBytes := sha256.Sum256(currentChunkBytes)
	receivedChunkDigest := hex.EncodeToString(computedDigestBytes[:])
	expectedChunkHash := proposedFileMetadata.OrderedChunkDigests[currentChunkIndex]
	if receivedChunkDigest != expectedChunkHash {
		return &ReceivedChunkIntegrityError{
			ChunkIntegrityErrorCode: IntegrityHashMismatch,
			FailedChunkIndex:        currentChunkIndex,
			ExpectedChunkSize:       expectedPayloadSize,
			ActualChunkSize:         receivedContentSize,
			ExpectedChunkDigest:     expectedChunkHash,
			ActualChunkDigest:       receivedChunkDigest,
		}
	}

	return nil
}

// readTransferJSON checks a POST request and decodes exactly one strict JSON payload.
//
// Unknown fields and additional JSON values are rejected so transfer endpoints
// do not silently accept malformed or ambiguous requests.
func readTransferJSON(httpResponseWriter http.ResponseWriter, incomingHTTPRequest *http.Request, jsonDecodeTarget interface{}) error {
	if incomingHTTPRequest.Method != http.MethodPost {
		httpResponseWriter.Header().Set("Allow", http.MethodPost)
		return fmt.Errorf("only POST requests are allowed")
	}

	// Restrict request bodies to prevent unexpectedly large JSON payloads.
	incomingHTTPRequest.Body = http.MaxBytesReader(httpResponseWriter, incomingHTTPRequest.Body, 8<<20)
	responseJSONDecoder := json.NewDecoder(incomingHTTPRequest.Body)
	responseJSONDecoder.DisallowUnknownFields()

	if jsonDecodingError := responseJSONDecoder.Decode(jsonDecodeTarget); jsonDecodingError != nil {
		return jsonDecodingError
	}

	// Require the body to contain exactly one JSON object/value.
	if jsonDecodingError := responseJSONDecoder.Decode(&struct{}{}); jsonDecodingError != io.EOF {
		return fmt.Errorf("expected one JSON object")
	}

	return nil
}

// writeTransferJSON serializes a transfer response as application/json.
func writeTransferJSON(httpResponseWriter http.ResponseWriter, requestPayloadBytes interface{}) {
	httpResponseWriter.Header().Set("Content-Type", "application/json")
	json.NewEncoder(httpResponseWriter).Encode(requestPayloadBytes)
}

// reportTransferFailure logs transfer-stage diagnostics and returns the same
// failure to the remote peer as an HTTP error response.
func reportTransferFailure(httpResponseWriter http.ResponseWriter, activeTransferID, targetFileName, failedTransferStage string, currentOperationError error, currentStatusCode int) {
	fmt.Printf(
		"Transfer completion failed: id=%q file=%q stage=%q error=%q\n",
		activeTransferID, targetFileName, failedTransferStage, currentOperationError.Error(),
	)
	http.Error(httpResponseWriter, fmt.Sprintf("%s: %v", failedTransferStage, currentOperationError), currentStatusCode)
}

// cacheVerifiedTransfer copies a completed transfer's verified staged chunks
// into FileSync's persistent File Chunks directory and updates the optional
// chunk index.
//
// Every staged chunk is verified again before it becomes reusable cached data.
func cacheVerifiedTransfer(activeStorageRoot, transferStagingPath string, proposedFileMetadata FileMetadata, requestedChunkIndexes ...*ChunkFileIndex) error {
	var cachedChunkFileIndex *ChunkFileIndex
	if len(requestedChunkIndexes) > 0 {
		cachedChunkFileIndex = requestedChunkIndexes[0]
	}

	// Set up the persistent chunk directory for this synchronized file.
	chunkStorageDirectory := filepath.Join(activeStorageRoot, "File Chunks", proposedFileMetadata.RelativeFileName)
	if directoryCreationError := os.MkdirAll(chunkStorageDirectory, 0755); directoryCreationError != nil {
		return directoryCreationError
	}

	/*
		Process chunks in metadata order, verifying each staged copy before
		writing it into the normal chunk cache.
	*/
	for currentChunkSequence := range proposedFileMetadata.OrderedChunkDigests {
		cachedChunkFileName := fmt.Sprintf("chunk_%d.chunk", currentChunkSequence)
		stagedFilePath := filepath.Join(transferStagingPath, proposedFileMetadata.RelativeFileName, cachedChunkFileName)

		requestPayloadBytes, currentOperationError := readVerifiedChunk(stagedFilePath, proposedFileMetadata, currentChunkSequence)
		if currentOperationError != nil {
			return currentOperationError
		}

		storedChunkPath := filepath.Join(chunkStorageDirectory, cachedChunkFileName)
		if fileWriteError := os.WriteFile(storedChunkPath, requestPayloadBytes, 0644); fileWriteError != nil {
			return fileWriteError
		}

		// Install the verified cached path for later chunk lookup when an index is available.
		if cachedChunkFileIndex != nil {
			cachedChunkFileIndex.AddChunkFileLocation(proposedFileMetadata.OrderedChunkDigests[currentChunkSequence], storedChunkPath)
		}
	}

	return nil
}
