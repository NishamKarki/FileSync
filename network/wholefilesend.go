// Author: Rabindra Neupane

// Benchmark uploads stream the whole file through the regular receiver pipeline.
// The receiver still checks its declared chunk layout and whole-file digest.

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

// NewWholeFileSendHandler handles whole-file multipart uploads over mTLS using the default size cap.
// It verifies the incoming file before invoking the supplied receiver callback.
func NewWholeFileSendHandler(sendHandlerRoot string, sendHandlerApply func(FileMetadata, string, ReceivedTransferStats) error, uploadTransferAccepted func(), sendHandlerRegistry *DeviceRegistry, uploadChunkIndex *ChunkFileIndex) http.Handler {
	return NewWholeFileSendHandlerWithLimit(sendHandlerRoot, sendHandlerApply, uploadTransferAccepted, sendHandlerRegistry, uploadChunkIndex, DefaultMaxWholeFileUploadBytes)
}

// NewWholeFileSendHandlerWithLimit handles whole-file multipart uploads over mTLS up to maxUploadBytes.
//
// The handler authenticates the sender, validates transfer metadata, streams
// and verifies the complete uploaded file, applies the verified revision, and
// then caches the locally reconstructed chunks for future block-level reuse.
func NewWholeFileSendHandlerWithLimit(withLimitRoot string, withLimitApply func(FileMetadata, string, ReceivedTransferStats) error, uploadTransferAccepted func(), withLimitRegistry *DeviceRegistry, uploadChunkIndex *ChunkFileIndex, maxUploadBytes int64) http.Handler {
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
		uploadPeerID, authenticatePeerError := authenticatePeerMTLS(withLimitRegistry, incomingHTTPRequest, "")
		if authenticatePeerError != nil {
			http.Error(httpResponseWriter, authenticatePeerError.Error(), http.StatusUnauthorized)
			return
		}

		// Bound the complete multipart request before parsing any uploaded content.
		incomingHTTPRequest.Body = http.MaxBytesReader(httpResponseWriter, incomingHTTPRequest.Body, maxUploadBytes)
		multipartReaderMr, multipartReaderError := incomingHTTPRequest.MultipartReader()
		if multipartReaderError != nil {
			http.Error(httpResponseWriter, "Expected multipart metadata and file", http.StatusBadRequest)
			return
		}

		// Metadata must be the first multipart section and must match the authenticated sender.
		uploadMetadataMeta, hasMatchingValue := readUploadMetadata(httpResponseWriter, multipartReaderMr, uploadPeerID, maxUploadBytes)
		if !hasMatchingValue {
			return
		}

		// The second multipart section must contain the file described by the metadata.
		uploadFilePart, multipartReaderError := multipartReaderMr.NextPart()
		if multipartReaderError != nil || uploadFilePart.FormName() != "file" || uploadFilePart.FileName() != uploadMetadataMeta.FileName {
			var uploadLimitErr *http.MaxBytesError
			if errors.As(multipartReaderError, &uploadLimitErr) {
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
		uploadStagingBase := filepath.Join(withLimitRoot, "File Chunks", ".transfers")
		if mkdirAllError := os.MkdirAll(uploadStagingBase, 0755); mkdirAllError != nil {
			http.Error(httpResponseWriter, "Cannot create transfer storage", http.StatusInternalServerError)
			return
		}
		uploadStageRoot, multipartReaderError := os.MkdirTemp(uploadStagingBase, strings.ReplaceAll(uploadMetadataMeta.FileName, "*", "_")+"-incoming-")
		if multipartReaderError != nil {
			http.Error(httpResponseWriter, "Cannot create transfer folder", http.StatusInternalServerError)
			return
		}
		defer os.RemoveAll(uploadStageRoot)

		uploadStageDir := filepath.Join(uploadStageRoot, uploadMetadataMeta.FileName)
		if operationMkdirError := os.Mkdir(uploadStageDir, 0755); operationMkdirError != nil {
			http.Error(httpResponseWriter, "Cannot create chunk folder", http.StatusInternalServerError)
			return
		}

		// Stream the uploaded bytes into verified local chunks before applying the revision.
		if !verifyWholeUpload(httpResponseWriter, uploadFilePart, uploadStageDir, uploadMetadataMeta) {
			return
		}

		// Reject unexpected multipart sections after the metadata and file parts.
		if _, nextPartError := multipartReaderMr.NextPart(); nextPartError != io.EOF {
			http.Error(httpResponseWriter, "Unexpected multipart content", http.StatusBadRequest)
			return
		}
		if withLimitApply == nil {
			http.Error(httpResponseWriter, "File application unavailable", http.StatusServiceUnavailable)
			return
		}

		// Report the whole payload separately from the chunks built locally.
		transferStatsStats := ReceivedTransferStats{BytesReceived: uploadMetadataMeta.FileSize, WholeFile: true}
		if operationApplyError := withLimitApply(uploadMetadataMeta, uploadStageRoot, transferStatsStats); operationApplyError != nil {
			var uploadKeepErr *KeepLocalError
			var uploadConflictErr *SyncConflictError
			switch {
			case errors.As(operationApplyError, &uploadKeepErr):
				writeTransferJSON(httpResponseWriter, TransferCompletion{KeepLocal: true})
			case errors.As(operationApplyError, &uploadConflictErr):
				writeTransferJSON(httpResponseWriter, TransferCompletion{ConflictFile: uploadConflictErr.ConflictFile})
			default:
				http.Error(httpResponseWriter, fmt.Sprintf("Apply verified file: %v", operationApplyError), http.StatusInternalServerError)
			}
			return
		}

		/*
			After the file has been successfully applied, copy its verified staged
			chunks into the normal cache so later incremental transfers can reuse them.
		*/
		if cacheVerifiedError := cacheVerifiedTransfer(withLimitRoot, uploadStageRoot, uploadMetadataMeta, uploadChunkIndex); cacheVerifiedError != nil {
			http.Error(httpResponseWriter, fmt.Sprintf("Cache verified chunks: %v", cacheVerifiedError), http.StatusInternalServerError)
			return
		}

		if uploadTransferAccepted != nil {
			go uploadTransferAccepted()
		}

		// A completed response includes the verified whole-file hash.
		writeTransferJSON(httpResponseWriter, TransferCompletion{Completed: true, FileHash: uploadMetadataMeta.FileHash})
	})
}

// readUploadMetadata reads and validates the first multipart section.
//
// The metadata must be structurally valid, belong to the authenticated mTLS
// peer, and stay within both whole-file and individual chunk size limits.
func readUploadMetadata(httpResponseWriter http.ResponseWriter, uploadMetadataMr *multipart.Reader, uploadPeerID string, maxUploadBytes int64) (FileMetadata, bool) {
	var uploadMetadataMeta FileMetadata

	// The first multipart section must contain transfer metadata.
	nextPartPart, nextPartError := uploadMetadataMr.NextPart()
	if nextPartError != nil || nextPartPart.FormName() != "metadata" {
		var uploadLimitErr *http.MaxBytesError
		if errors.As(nextPartError, &uploadLimitErr) {
			http.Error(httpResponseWriter, "Whole-file upload exceeds maximum allowed size", http.StatusRequestEntityTooLarge)
			return uploadMetadataMeta, false
		}
		http.Error(httpResponseWriter, "Transfer metadata is required; update both peers", http.StatusBadRequest)
		return uploadMetadataMeta, false
	}

	// Bound metadata independently so a malformed request cannot provide excessive JSON.
	rawInputBytes, nextPartError := io.ReadAll(io.LimitReader(nextPartPart, (8<<20)+1))
	if nextPartError != nil || len(rawInputBytes) > 8<<20 {
		var receivedLimitErr *http.MaxBytesError
		if errors.As(nextPartError, &receivedLimitErr) {
			http.Error(httpResponseWriter, "Whole-file upload exceeds maximum allowed size", http.StatusRequestEntityTooLarge)
			return uploadMetadataMeta, false
		}
		http.Error(httpResponseWriter, "Invalid transfer metadata", http.StatusBadRequest)
		return uploadMetadataMeta, false
	}

	// Decode one strict metadata object and reject unknown fields.
	newDecoderDec := json.NewDecoder(bytes.NewReader(rawInputBytes))
	newDecoderDec.DisallowUnknownFields()
	if payloadDecodingError := newDecoderDec.Decode(&uploadMetadataMeta); payloadDecodingError != nil {
		http.Error(httpResponseWriter, "Invalid transfer metadata", http.StatusBadRequest)
		return uploadMetadataMeta, false
	}
	if operationDecodeError := newDecoderDec.Decode(&struct{}{}); operationDecodeError != io.EOF {
		http.Error(httpResponseWriter, "Expected one metadata object", http.StatusBadRequest)
		return uploadMetadataMeta, false
	}

	// Apply the same path, size, identity, chunk-count, and hash validation as chunk transfers.
	if validateFileError := validateFileMetadata(uploadMetadataMeta); validateFileError != nil {
		http.Error(httpResponseWriter, validateFileError.Error(), http.StatusBadRequest)
		return uploadMetadataMeta, false
	}

	// Bind the metadata sender identity to the device authenticated through mTLS.
	if uploadMetadataMeta.DeviceID != uploadPeerID {
		http.Error(httpResponseWriter, "Sender device identity does not match authenticated mTLS certificate", http.StatusUnauthorized)
		return uploadMetadataMeta, false
	}

	if uploadMetadataMeta.FileSize > maxUploadBytes {
		http.Error(httpResponseWriter, "Declared file size exceeds whole-file upload limit", http.StatusRequestEntityTooLarge)
		return uploadMetadataMeta, false
	}
	if uploadMetadataMeta.ChunkSize > maxChunkSize {
		http.Error(httpResponseWriter, "Chunk size exceeds transfer limit", http.StatusBadRequest)
		return uploadMetadataMeta, false
	}

	return uploadMetadataMeta, true
}

// verifyWholeUpload reads the multipart file sequentially and rebuilds
// the same fixed-size chunk layout described by the transfer metadata.
//
// Every chunk's SHA-256 digest is checked before the chunk is staged. After all
// chunks are processed, the complete uploaded byte stream is also checked
// against the expected whole-file SHA-256 digest.
func verifyWholeUpload(httpResponseWriter http.ResponseWriter, uploadFilePart *multipart.Part, uploadStageDir string, wholeUploadMeta FileMetadata) bool {
	// Maintain a running SHA-256 digest while processing the file chunk by chunk.
	uploadWholeDigest := sha256.New()
	fileSizeLeft := wholeUploadMeta.FileSize

	for chunkSequenceNumber, uploadWantHash := range wholeUploadMeta.ChunkHashes {
		// Normal chunks use ChunkSize; only the final block may be shorter.
		uploadBlkLen := wholeUploadMeta.ChunkSize
		if fileSizeLeft < uploadBlkLen {
			uploadBlkLen = fileSizeLeft
		}

		// Read exactly the number of bytes expected for this chunk.
		fileReadBuffer := make([]byte, int(uploadBlkLen))
		if _, payloadReadError := io.ReadFull(uploadFilePart, fileReadBuffer); payloadReadError != nil {
			var uploadLimitErr *http.MaxBytesError
			if errors.As(payloadReadError, &uploadLimitErr) {
				http.Error(httpResponseWriter, "Whole-file upload exceeds maximum allowed size", http.StatusRequestEntityTooLarge)
				return false
			}
			http.Error(httpResponseWriter, "Incomplete uploaded file", http.StatusBadRequest)
			return false
		}

		// Verify the chunk before allowing it into staging.
		uploadBlkSum := sha256.Sum256(fileReadBuffer)
		if hex.EncodeToString(uploadBlkSum[:]) != uploadWantHash {
			http.Error(httpResponseWriter, "Uploaded chunk hash mismatch", http.StatusConflict)
			return false
		}
		if writeFileError := os.WriteFile(filepath.Join(uploadStageDir, fmt.Sprintf("chunk_%d.chunk", chunkSequenceNumber)), fileReadBuffer, 0644); writeFileError != nil {
			http.Error(httpResponseWriter, "Cannot stage uploaded chunk", http.StatusInternalServerError)
			return false
		}

		uploadWholeDigest.Write(fileReadBuffer)
		fileSizeLeft -= uploadBlkLen
	}

	// Exactly meta.FileSize bytes must be present; any trailing byte is rejected.
	var wholeUploadTrailing [1]byte
	if currentItemCount, operationReadError := uploadFilePart.Read(wholeUploadTrailing[:]); currentItemCount != 0 || operationReadError != io.EOF {
		http.Error(httpResponseWriter, "Uploaded size mismatch", http.StatusBadRequest)
		return false
	}

	// Final verification confirms that all staged chunks reconstruct the expected file.
	if hex.EncodeToString(uploadWholeDigest.Sum(nil)) != wholeUploadMeta.FileHash {
		http.Error(httpResponseWriter, "Uploaded file hash mismatch", http.StatusConflict)
		return false
	}

	return true
}
