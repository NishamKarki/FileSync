// Author: Rabindra Neupane
//
// The whole-file endpoint receives metadata followed by a file in a multipart request. The
// receiver builds the advertised chunks and verifies both their digests and the digest of the full
// upload before applying it.

package network

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"os"
	"path/filepath"
	"strings"
)

// DefaultMaxWholeFileUploadBytes caps whole-file multipart benchmark uploads at 512 MiB.
const DefaultMaxWholeFileUploadBytes int64 = 512 << 20

// NewWholeFileSendHandler installs the multipart receiver with the standard upload limit and
// mutual TLS authentication.
func NewWholeFileSendHandler(activeStorageRoot string, applyTransferCallback func(FileMetadata, string, ReceivedTransferStats) error, onTransferAccepted func(), localDeviceRegistry *DeviceRegistry, requestedChunkIndex *ChunkFileIndex) http.Handler {
	return NewWholeFileSendHandlerWithLimit(activeStorageRoot, applyTransferCallback, onTransferAccepted, localDeviceRegistry, requestedChunkIndex, DefaultMaxWholeFileUploadBytes)
}

// NewWholeFileSendHandlerWithLimit handles whole-file multipart uploads over mTLS up to maxUploadBytes.
//
// The handler authenticates the sender, validates transfer metadata, streams
// and verifies the complete uploaded file, applies the verified revision, and
// then caches the locally reconstructed chunks for future block-level reuse.
func NewWholeFileSendHandlerWithLimit(activeStorageRoot string, applyTransferCallback func(FileMetadata, string, ReceivedTransferStats) error, onTransferAccepted func(), localDeviceRegistry *DeviceRegistry, requestedChunkIndex *ChunkFileIndex, maxUploadBytes int64) http.Handler {
	if maxUploadBytes <= 0 {
		maxUploadBytes = DefaultMaxWholeFileUploadBytes
	}
	return http.HandlerFunc(func(httpResponseWriter http.ResponseWriter, incomingHTTPRequest *http.Request) {
		// Whole-file transfers are accepted only through POST requests.
		if incomingHTTPRequest.Method != http.MethodPost {
			httpResponseWriter.Header().Set("Allow", "POST")
			http.Error(httpResponseWriter, "Only POST requests are allowed", http.StatusMethodNotAllowed)
			return
		}

		// Authenticate the sending FileSync device using its verified mTLS certificate.
		authenticatedPeerID, peerAuthenticationError := authenticatePeerMTLS(localDeviceRegistry, incomingHTTPRequest, "")
		if peerAuthenticationError != nil {
			http.Error(httpResponseWriter, peerAuthenticationError.Error(), http.StatusUnauthorized)
			return
		}

		// Restrict the complete multipart request before parsing any uploaded content.
		incomingHTTPRequest.Body = http.MaxBytesReader(httpResponseWriter, incomingHTTPRequest.Body, maxUploadBytes)
		uploadMultipartReader, currentOperationError := incomingHTTPRequest.MultipartReader()
		if currentOperationError != nil {
			http.Error(httpResponseWriter, "Expected multipart metadata and file", http.StatusBadRequest)
			return
		}

		// Metadata must be the first multipart section and must match the authenticated sender.
		proposedFileMetadata, wasOperationSuccessful := readWholeFileMetadataPart(httpResponseWriter, uploadMultipartReader, authenticatedPeerID, maxUploadBytes)
		if !wasOperationSuccessful {
			return
		}

		// The second multipart section must contain the file described by the metadata.
		uploadedFilePart, currentOperationError := uploadMultipartReader.NextPart()
		if currentOperationError != nil || uploadedFilePart.FormName() != "file" || uploadedFilePart.FileName() != proposedFileMetadata.RelativeFileName {
			var payloadLimitError *http.MaxBytesError
			if errors.As(currentOperationError, &payloadLimitError) {
				http.Error(httpResponseWriter, "Whole-file upload exceeds maximum allowed size", http.StatusRequestEntityTooLarge)
				return
			}
			http.Error(httpResponseWriter, "Expected matching file part", http.StatusBadRequest)
			return
		}

		/*
			Stage the upload under File Chunks/.transfers so incomplete or invalid
			whole-file transfers never overwrite the active synchronized file.
		*/
		baseStagingDirectory := filepath.Join(activeStorageRoot, "File Chunks", ".transfers")
		if directoryCreationError := os.MkdirAll(baseStagingDirectory, 0755); directoryCreationError != nil {
			http.Error(httpResponseWriter, "Cannot create transfer storage", http.StatusInternalServerError)
			return
		}
		transferStagingRoot, currentOperationError := os.MkdirTemp(baseStagingDirectory, strings.ReplaceAll(proposedFileMetadata.RelativeFileName, "*", "_")+"-incoming-")
		if currentOperationError != nil {
			http.Error(httpResponseWriter, "Cannot create transfer folder", http.StatusInternalServerError)
			return
		}
		// Register cleanup for the staging path so an early return discards the temporary output.
		defer os.RemoveAll(transferStagingRoot)

		transferStagingDirectory := filepath.Join(transferStagingRoot, proposedFileMetadata.RelativeFileName)
		if directoryCreationError := os.Mkdir(transferStagingDirectory, 0755); directoryCreationError != nil {
			http.Error(httpResponseWriter, "Cannot create chunk folder", http.StatusInternalServerError)
			return
		}

		// Stream the uploaded bytes into verified local chunks before applying the revision.
		if !streamAndVerifyWholeFile(httpResponseWriter, uploadedFilePart, transferStagingDirectory, proposedFileMetadata) {
			return
		}

		// Refuse unexpected multipart sections after the metadata and file parts.
		if _, currentOperationError := uploadMultipartReader.NextPart(); currentOperationError != io.EOF {
			http.Error(httpResponseWriter, "Unexpected multipart content", http.StatusBadRequest)
			return
		}
		if applyTransferCallback == nil {
			http.Error(httpResponseWriter, "File application unavailable", http.StatusServiceUnavailable)
			return
		}

		// Report the whole payload separately from the chunks built locally.
		receivedTransferStats := ReceivedTransferStats{ReceivedPayloadBytes: proposedFileMetadata.FileContentSize, UsedWholeFileTransfer: true}
		if transferApplyError := applyTransferCallback(proposedFileMetadata, transferStagingRoot, receivedTransferStats); transferApplyError != nil {
			var keepLocalTransferError *KeepLocalError
			var reportedSyncConflict *SyncConflictError
			switch {
			case errors.As(transferApplyError, &keepLocalTransferError):
				writeTransferJSON(httpResponseWriter, TransferCompletion{KeptLocalRevision: true})
			case errors.As(transferApplyError, &reportedSyncConflict):
				writeTransferJSON(httpResponseWriter, TransferCompletion{SavedConflictFile: reportedSyncConflict.SavedConflictFile})
			default:
				http.Error(httpResponseWriter, fmt.Sprintf("Apply verified file: %v", transferApplyError), http.StatusInternalServerError)
			}
			return
		}

		/*
			After the file has been successfully applied, copy its verified staged
			chunks into the normal cache so later incremental transfers can reuse them.
		*/
		if currentOperationError := cacheVerifiedTransfer(activeStorageRoot, transferStagingRoot, proposedFileMetadata, requestedChunkIndex); currentOperationError != nil {
			http.Error(httpResponseWriter, fmt.Sprintf("Cache verified chunks: %v", currentOperationError), http.StatusInternalServerError)
			return
		}

		if onTransferAccepted != nil {
			go onTransferAccepted()
		}

		// A completed response includes the verified hash of the complete file.
		writeTransferJSON(httpResponseWriter, TransferCompletion{IsTransferComplete: true, VerifiedFileDigest: proposedFileMetadata.WholeFileDigest})
	})
}

// readWholeFileMetadataPart loads and validates the first multipart section.
//
// The metadata must be structurally valid, belong to the authenticated mTLS
// peer, and stay within both whole-file and individual chunk size limits.
func readWholeFileMetadataPart(httpResponseWriter http.ResponseWriter, uploadMultipartReader *multipart.Reader, authenticatedPeerID string, maxUploadBytes int64) (FileMetadata, bool) {
	var proposedFileMetadata FileMetadata

	// The first multipart section must contain transfer metadata.
	currentMultipartPart, currentOperationError := uploadMultipartReader.NextPart()
	if currentOperationError != nil || currentMultipartPart.FormName() != "metadata" {
		var payloadLimitError *http.MaxBytesError
		if errors.As(currentOperationError, &payloadLimitError) {
			http.Error(httpResponseWriter, "Whole-file upload exceeds maximum allowed size", http.StatusRequestEntityTooLarge)
			return proposedFileMetadata, false
		}
		http.Error(httpResponseWriter, "Transfer metadata is required; update both peers", http.StatusBadRequest)
		return proposedFileMetadata, false
	}

	// Restrict metadata independently so a malformed request cannot provide excessive JSON.
	rawInputBytes, currentOperationError := io.ReadAll(io.LimitReader(currentMultipartPart, (8<<20)+1))
	if currentOperationError != nil || len(rawInputBytes) > 8<<20 {
		var payloadLimitError *http.MaxBytesError
		if errors.As(currentOperationError, &payloadLimitError) {
			http.Error(httpResponseWriter, "Whole-file upload exceeds maximum allowed size", http.StatusRequestEntityTooLarge)
			return proposedFileMetadata, false
		}
		http.Error(httpResponseWriter, "Invalid transfer metadata", http.StatusBadRequest)
		return proposedFileMetadata, false
	}

	// Decode one strict metadata object and reject unknown fields.
	responseJSONDecoder := json.NewDecoder(bytes.NewReader(rawInputBytes))
	responseJSONDecoder.DisallowUnknownFields()
	if jsonDecodingError := responseJSONDecoder.Decode(&proposedFileMetadata); jsonDecodingError != nil {
		http.Error(httpResponseWriter, "Invalid transfer metadata", http.StatusBadRequest)
		return proposedFileMetadata, false
	}
	if jsonDecodingError := responseJSONDecoder.Decode(&struct{}{}); jsonDecodingError != io.EOF {
		http.Error(httpResponseWriter, "Expected one metadata object", http.StatusBadRequest)
		return proposedFileMetadata, false
	}

	// Apply the same path, size, identity, chunk-count, and hash validation as chunk transfers.
	if currentOperationError := validateFileMetadata(proposedFileMetadata); currentOperationError != nil {
		http.Error(httpResponseWriter, currentOperationError.Error(), http.StatusBadRequest)
		return proposedFileMetadata, false
	}

	// Bind the metadata sender identity to the device authenticated through mTLS.
	if proposedFileMetadata.RequestingDeviceID != authenticatedPeerID {
		http.Error(httpResponseWriter, "Sender device identity does not match authenticated mTLS certificate", http.StatusUnauthorized)
		return proposedFileMetadata, false
	}

	if proposedFileMetadata.FileContentSize > maxUploadBytes {
		http.Error(httpResponseWriter, "Declared file size exceeds whole-file upload limit", http.StatusRequestEntityTooLarge)
		return proposedFileMetadata, false
	}
	if proposedFileMetadata.FixedChunkSize > maxTransferChunkSize {
		http.Error(httpResponseWriter, "Chunk size exceeds transfer limit", http.StatusBadRequest)
		return proposedFileMetadata, false
	}

	return proposedFileMetadata, true
}

// streamAndVerifyWholeFile loads the multipart file sequentially and rebuilds the same fixed-size
// chunk layout described by the transfer metadata.
//
// Each chunk's SHA-256 digest is checked before the chunk is staged. Once all chunks are
// processed, the complete uploaded byte stream is also checked against the expected whole-file
// SHA-256 digest.
func streamAndVerifyWholeFile(httpResponseWriter http.ResponseWriter, uploadedFilePart *multipart.Part, transferStagingDirectory string, proposedFileMetadata FileMetadata) bool {
	// Maintain a running SHA-256 digest while processing the file chunk by chunk.
	wholeFileHasher := sha256.New()
	leftComparedValue := proposedFileMetadata.FileContentSize

	for currentChunkSequence, expectedChunkHash := range proposedFileMetadata.OrderedChunkDigests {
		// Normal chunks use ChunkSize; only the final block may be shorter.
		currentChunkLength := proposedFileMetadata.FixedChunkSize
		if leftComparedValue < currentChunkLength {
			currentChunkLength = leftComparedValue
		}

		// Read exactly the number of bytes expected for this chunk.
		chunkReadBuffer := make([]byte, int(currentChunkLength))
		if _, currentOperationError := io.ReadFull(uploadedFilePart, chunkReadBuffer); currentOperationError != nil {
			var payloadLimitError *http.MaxBytesError
			if errors.As(currentOperationError, &payloadLimitError) {
				http.Error(httpResponseWriter, "Whole-file upload exceeds maximum allowed size", http.StatusRequestEntityTooLarge)
				return false
			}
			http.Error(httpResponseWriter, "Incomplete uploaded file", http.StatusBadRequest)
			return false
		}

		// Verify the chunk before allowing it into staging.
		cachedChunkDigest := sha256.Sum256(chunkReadBuffer)
		if hex.EncodeToString(cachedChunkDigest[:]) != expectedChunkHash {
			http.Error(httpResponseWriter, "Uploaded chunk hash mismatch", http.StatusConflict)
			return false
		}
		if fileWriteError := os.WriteFile(filepath.Join(transferStagingDirectory, fmt.Sprintf("chunk_%d.chunk", currentChunkSequence)), chunkReadBuffer, 0644); fileWriteError != nil {
			http.Error(httpResponseWriter, "Cannot stage uploaded chunk", http.StatusInternalServerError)
			return false
		}

		// Feed each received block into the running digest in file order so the final value covers
		// the complete upload.
		wholeFileHasher.Write(chunkReadBuffer)
		leftComparedValue -= currentChunkLength
	}

	// After reading the advertised file size, probe for more payload bytes and reject the upload
	// if any remain.
	var trailingRequestPayload [1]byte
	if processedByteCount, inputReadError := uploadedFilePart.Read(trailingRequestPayload[:]); processedByteCount != 0 || inputReadError != io.EOF {
		http.Error(httpResponseWriter, "Uploaded size mismatch", http.StatusBadRequest)
		return false
	}

	// Final verification confirms that all staged chunks reconstruct the expected file.
	if hex.EncodeToString(wholeFileHasher.Sum(nil)) != proposedFileMetadata.WholeFileDigest {
		http.Error(httpResponseWriter, "Uploaded file hash mismatch", http.StatusConflict)
		return false
	}

	return true
}
