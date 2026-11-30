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

// Rabindra Neupane
// Keep individual chunks below 16 MiB during network transfer.
const maxTransferChunkSize = 16 << 20

// Nisham Karki
// General error used when a received chunk does not pass integrity verification.
var ErrReceivedChunkIntegrity = errors.New("received chunk integrity verification failed")

// Nisham Karki
// ReceivedChunkIntegrityCode identifies the specific reason a chunk was rejected.
type ReceivedChunkIntegrityCode string

const (
	IntegrityInvalidMetadata ReceivedChunkIntegrityCode = "INVALID_METADATA"
	IntegrityInvalidIndex    ReceivedChunkIntegrityCode = "INVALID_INDEX"
	IntegritySizeMismatch    ReceivedChunkIntegrityCode = "SIZE_MISMATCH"
	IntegrityHashMismatch    ReceivedChunkIntegrityCode = "HASH_MISMATCH"
)

// Nisham Karki
// ReceivedChunkIntegrityError provides a detailed reason for an integrity failure.
type ReceivedChunkIntegrityError struct {
	Code         ReceivedChunkIntegrityCode
	ChunkIndex   int
	ExpectedSize int64
	ActualSize   int64
	ExpectedHash string
	ActualHash   string
	Cause        error
}

// Nisham Karki
func (integrityError *ReceivedChunkIntegrityError) Error() string {
	switch integrityError.Code {

	case IntegrityInvalidMetadata:
		return fmt.Sprintf(
			"chunk %d rejected because transfer metadata is invalid: %v",
			integrityError.ChunkIndex,
			integrityError.Cause,
		)

	case IntegrityInvalidIndex:
		return fmt.Sprintf(
			"chunk %d rejected because the chunk index is outside the expected range",
			integrityError.ChunkIndex,
		)

	case IntegritySizeMismatch:
		return fmt.Sprintf(
			"chunk %d rejected because its size does not match: expected %d bytes, received %d bytes",
			integrityError.ChunkIndex,
			integrityError.ExpectedSize,
			integrityError.ActualSize,
		)

	case IntegrityHashMismatch:
		return fmt.Sprintf(
			"chunk %d rejected because its SHA-256 hash does not match: expected %s, received %s",
			integrityError.ChunkIndex,
			integrityError.ExpectedHash,
			integrityError.ActualHash,
		)

	default:
		return fmt.Sprintf(
			"chunk %d failed integrity verification",
			integrityError.ChunkIndex,
		)
	}
}

// Nisham Karki
// Allows errors.Is(error, ErrReceivedChunkIntegrity) to identify all
// received-chunk integrity failures.
func (integrityError *ReceivedChunkIntegrityError) Unwrap() error {
	return ErrReceivedChunkIntegrity
}

// Nisham Karki
// expectedReceivedChunkSize determines how many bytes a specific chunk
// is supposed to contain.
//
// Normal chunks must match metadata.ChunkSize exactly.
// The final chunk may be smaller when the file size is not an exact
// multiple of the selected chunk size.
func expectedReceivedChunkSize(
	metadata FileMetadata,
	chunkIndex int,
) (int64, error) {

	// Check the complete transfer metadata before trusting values from it.
	if metadataValidationError := validateFileMetadata(metadata); metadataValidationError != nil {
		return 0, &ReceivedChunkIntegrityError{
			Code:       IntegrityInvalidMetadata,
			ChunkIndex: chunkIndex,
			Cause:      metadataValidationError,
		}
	}

	// Make sure the requested chunk actually belongs to this file.
	if chunkIndex < 0 || chunkIndex >= len(metadata.ChunkHashes) {
		return 0, &ReceivedChunkIntegrityError{
			Code:       IntegrityInvalidIndex,
			ChunkIndex: chunkIndex,
		}
	}

	expectedSize := metadata.ChunkSize

	// The final chunk can contain fewer bytes than the normal chunk size.
	if chunkIndex == len(metadata.ChunkHashes)-1 {
		expectedSize =
			metadata.FileSize -
				int64(chunkIndex)*metadata.ChunkSize
	}

	// Reject impossible or unsafe chunk sizes.
	if expectedSize < 0 || expectedSize > maxTransferChunkSize {
		return 0, &ReceivedChunkIntegrityError{
			Code:         IntegritySizeMismatch,
			ChunkIndex:   chunkIndex,
			ExpectedSize: expectedSize,
			ActualSize:   -1,
		}
	}

	return expectedSize, nil
}

// Nisham Karki
// ValidateReceivedChunkIntegrity verifies incoming chunk bytes before
// FileSync is allowed to store or use them for reconstruction.
//
// Validation includes:
//  1. transfer metadata validity
//  2. valid chunk index
//  3. expected chunk size
//  4. SHA-256 comparison against the sender's expected chunk hash
//
// The caller must not save the received chunk if this function returns an error.
func ValidateReceivedChunkIntegrity(
	metadata FileMetadata,
	chunkIndex int,
	chunkData []byte,
) error {

	expectedSize, expectedSizeError :=
		expectedReceivedChunkSize(metadata, chunkIndex)

	if expectedSizeError != nil {
		return expectedSizeError
	}

	actualSize := int64(len(chunkData))

	// Check for truncated or oversized chunks.
	if actualSize != expectedSize {
		return &ReceivedChunkIntegrityError{
			Code:         IntegritySizeMismatch,
			ChunkIndex:   chunkIndex,
			ExpectedSize: expectedSize,
			ActualSize:   actualSize,
		}
	}

	// Calculate SHA-256 independently from the actual bytes received.
	calculatedHash := sha256.Sum256(chunkData)
	actualHash := hex.EncodeToString(calculatedHash[:])

	expectedHash := metadata.ChunkHashes[chunkIndex]

	// Reject any chunk whose contents do not match the expected hash.
	if actualHash != expectedHash {
		return &ReceivedChunkIntegrityError{
			Code:         IntegrityHashMismatch,
			ChunkIndex:   chunkIndex,
			ExpectedSize: expectedSize,
			ActualSize:   actualSize,
			ExpectedHash: expectedHash,
			ActualHash:   actualHash,
		}
	}

	return nil
}

// Rabindra Neupane
// readTransferJSON reads one JSON object from a transfer request.
func readTransferJSON(
	responseWriter http.ResponseWriter,
	request *http.Request,
	value interface{},
) error {

	// Validate that this endpoint received the expected request method.
	if request.Method != http.MethodPost {
		responseWriter.Header().Set("Allow", http.MethodPost)
		return fmt.Errorf("only POST requests are allowed")
	}

	// Limit the request body before decoding it into memory.
	request.Body =
		http.MaxBytesReader(
			responseWriter,
			request.Body,
			8<<20,
		)

	// Create a strict decoder that rejects fields the protocol does not define.
	decoder := json.NewDecoder(request.Body)
	decoder.DisallowUnknownFields()

	// Decode the required JSON object into the caller's value.
	if requestBodyDecodingError :=
		decoder.Decode(value); requestBodyDecodingError != nil {

		return requestBodyDecodingError
	}

	// Reject trailing JSON so one request cannot contain multiple commands.
	if extraRequestBodyDataError :=
		decoder.Decode(&struct{}{}); extraRequestBodyDataError != io.EOF {

		return fmt.Errorf("expected one JSON object")
	}

	return nil
}

// Rabindra Neupane
// writeTransferJSON sends a JSON response to the other FileSync device.
func writeTransferJSON(
	responseWriter http.ResponseWriter,
	value interface{},
) {

	responseWriter.Header().Set(
		"Content-Type",
		"application/json",
	)

	json.NewEncoder(responseWriter).Encode(value)
}

// Rabindra Neupane
// reportTransferFailure logs the failing stage and returns it to the sender.
func reportTransferFailure(
	responseWriter http.ResponseWriter,
	transferID string,
	fileName string,
	stage string,
	transferStageError error,
	statusCode int,
) {

	fmt.Printf(
		"Transfer completion failed: id=%q file=%q stage=%q error=%q\n",
		transferID,
		fileName,
		stage,
		transferStageError.Error(),
	)

	http.Error(
		responseWriter,
		fmt.Sprintf(
			"%s: %v",
			stage,
			transferStageError,
		),
		statusCode,
	)
}

// Rabindra Neupane
// cacheVerifiedTransfer saves verified chunks after a transfer succeeds
// and updates the chunk index.
//
// Nisham Karki:
// Every chunk is verified again before it is copied from temporary
// transfer storage into the permanent File Chunks cache.
func cacheVerifiedTransfer(
	root string,
	staging string,
	metadata FileMetadata,
	chunkIndexes ...*ChunkFileIndex,
) error {

	var selectedChunkIndex *ChunkFileIndex

	if len(chunkIndexes) > 0 {
		selectedChunkIndex = chunkIndexes[0]
	}

	chunkFolder := filepath.Join(
		root,
		"File Chunks",
		metadata.FileName,
	)

	if chunkFolderCreationError :=
		os.MkdirAll(
			chunkFolder,
			0755,
		); chunkFolderCreationError != nil {

		return chunkFolderCreationError
	}

	// Verify and copy each staged chunk into reusable local storage.
	for chunkIndex := range metadata.ChunkHashes {

		chunkName :=
			fmt.Sprintf(
				"chunk_%d.chunk",
				chunkIndex,
			)

		stagedChunk :=
			filepath.Join(
				staging,
				metadata.FileName,
				chunkName,
			)

		// readVerifiedChunk performs another integrity check on the staged
		// bytes before they can replace anything in permanent storage.
		chunkData, chunkVerificationError :=
			readVerifiedChunk(
				stagedChunk,
				metadata,
				chunkIndex,
			)

		if chunkVerificationError != nil {
			return fmt.Errorf(
				"chunk %d failed final integrity verification before cache commit: %w",
				chunkIndex,
				chunkVerificationError,
			)
		}

		storedChunk :=
			filepath.Join(
				chunkFolder,
				chunkName,
			)

		// Permanent data is only replaced after verification succeeds.
		if chunkWritingError :=
			os.WriteFile(
				storedChunk,
				chunkData,
				0644,
			); chunkWritingError != nil {

			return chunkWritingError
		}

		if selectedChunkIndex != nil {
			selectedChunkIndex.Add(
				metadata.ChunkHashes[chunkIndex],
				storedChunk,
			)
		}
	}

	return nil
}
