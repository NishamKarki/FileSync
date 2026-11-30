// Author: Rabindra Neupane
package network

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
)

// Rabindra Neupane
// DefaultMaxWholeFileUploadBytes limits whole-file multipart uploads to 512 MiB.
const DefaultMaxWholeFileUploadBytes int64 = 512 << 20

// Rabindra Neupane
// NewWholeFileSendHandler receives a complete file over mTLS for benchmark comparison.
func NewWholeFileSendHandler(root string, apply func(FileMetadata, string) error, transferAccepted func(), registry *DeviceRegistry, chunkIndex *ChunkFileIndex) http.Handler {
	// Use the standard upload limit when the caller has no custom limit.
	return NewWholeFileSendHandlerWithLimit(root, apply, transferAccepted, registry, chunkIndex, DefaultMaxWholeFileUploadBytes)
}

// Rabindra Neupane
// NewWholeFileSendHandlerWithLimit enforces a byte limit on incoming whole-file uploads.
func NewWholeFileSendHandlerWithLimit(root string, apply func(FileMetadata, string) error, transferAccepted func(), registry *DeviceRegistry, chunkIndex *ChunkFileIndex, maxUploadBytes int64) http.Handler {
	if maxUploadBytes <= 0 {
		maxUploadBytes = DefaultMaxWholeFileUploadBytes
	}
	return http.HandlerFunc(func(responseWriter http.ResponseWriter, request *http.Request) {
		if request.Method != http.MethodPost {
			responseWriter.Header().Set("Allow", "POST")
			http.Error(responseWriter, "Only POST requests are allowed", http.StatusMethodNotAllowed)
			return
		}

		// Require a verified, non-revoked peer certificate before reading any upload bytes.
		certificateDeviceID, authenticationError := authenticatePeerMTLS(registry, request, "")
		if authenticationError != nil {
			http.Error(responseWriter, authenticationError.Error(), http.StatusUnauthorized)
			return
		}

		// Cap total request size so oversized uploads cannot fill memory or disk.
		request.Body = http.MaxBytesReader(responseWriter, request.Body, maxUploadBytes)

		multipartReader, multipartReaderCreationError := request.MultipartReader()
		if multipartReaderCreationError != nil {
			http.Error(responseWriter, "Expected multipart metadata and file", 400)
			return
		}

		metadataPart, metadataPartReadingError := multipartReader.NextPart()
		if metadataPartReadingError != nil || metadataPart.FormName() != "metadata" {
			var maxBytesError *http.MaxBytesError
			if errors.As(metadataPartReadingError, &maxBytesError) {
				http.Error(responseWriter, "Whole-file upload exceeds maximum allowed size", http.StatusRequestEntityTooLarge)
				return
			}
			http.Error(responseWriter, "Transfer metadata is required; update both peers", 400)
			return
		}

		metadataData, metadataReadingError := io.ReadAll(io.LimitReader(metadataPart, (8<<20)+1))
		if metadataReadingError != nil || len(metadataData) > 8<<20 {
			var maxBytesError *http.MaxBytesError
			if errors.As(metadataReadingError, &maxBytesError) {
				http.Error(responseWriter, "Whole-file upload exceeds maximum allowed size", http.StatusRequestEntityTooLarge)
				return
			}
			http.Error(responseWriter, "Invalid transfer metadata", 400)
			return
		}

		var metadata FileMetadata
		metadataDecoder := json.NewDecoder(bytes.NewReader(metadataData))
		metadataDecoder.DisallowUnknownFields()
		if metadataDecodingError := metadataDecoder.Decode(&metadata); metadataDecodingError != nil {
			http.Error(responseWriter, "Invalid transfer metadata", 400)
			return
		}
		if extraMetadataError := metadataDecoder.Decode(&struct{}{}); extraMetadataError != io.EOF {
			http.Error(responseWriter, "Expected one metadata object", 400)
			return
		}

		if metadataValidationError := validateFileMetadata(metadata); metadataValidationError != nil {
			http.Error(responseWriter, metadataValidationError.Error(), 400)
			return
		}
		if metadata.DeviceID != certificateDeviceID {
			http.Error(responseWriter, "Sender device identity does not match authenticated mTLS certificate", http.StatusUnauthorized)
			return
		}
		if metadata.FileSize > maxUploadBytes {
			http.Error(responseWriter, "Declared file size exceeds whole-file upload limit", http.StatusRequestEntityTooLarge)
			return
		}
		if metadata.ChunkSize > maxTransferChunkSize {
			http.Error(responseWriter, "Chunk size exceeds transfer limit", 400)
			return
		}

		filePart, filePartReadingError := multipartReader.NextPart()
		if filePartReadingError != nil || filePart.FormName() != "file" || filePart.FileName() != metadata.FileName {
			var maxBytesError *http.MaxBytesError
			if errors.As(filePartReadingError, &maxBytesError) {
				http.Error(responseWriter, "Whole-file upload exceeds maximum allowed size", http.StatusRequestEntityTooLarge)
				return
			}
			http.Error(responseWriter, "Expected matching file part", 400)
			return
		}

		staging := filepath.Join(root, "File Chunks", ".transfers")
		if stagingDirectoryCreationError := os.MkdirAll(staging, 0755); stagingDirectoryCreationError != nil {
			http.Error(responseWriter, "Cannot create transfer storage", 500)
			return
		}
		transferRoot, transferDirectoryCreationError := os.MkdirTemp(staging, strings.ReplaceAll(metadata.FileName, "*", "_")+"-incoming-")
		if transferDirectoryCreationError != nil {
			http.Error(responseWriter, "Cannot create transfer folder", 500)
			return
		}
		defer os.RemoveAll(transferRoot)

		folder := filepath.Join(transferRoot, metadata.FileName)
		if chunkDirectoryCreationError := os.Mkdir(folder, 0755); chunkDirectoryCreationError != nil {
			http.Error(responseWriter, "Cannot create chunk folder", 500)
			return
		}

		hasher := sha256.New()
		remaining := metadata.FileSize

		// Split, verify, and save each chunk in order.
		for chunkIndex, expectedHash := range metadata.ChunkHashes {
			// Trim the last block to the bytes still waiting to be read.
			chunkSize := metadata.ChunkSize
			if remaining < chunkSize {
				chunkSize = remaining
			}

			chunkData := make([]byte, int(chunkSize))
			if _, chunkReadingError := io.ReadFull(filePart, chunkData); chunkReadingError != nil {
				var maxBytesError *http.MaxBytesError
				if errors.As(chunkReadingError, &maxBytesError) {
					http.Error(responseWriter, "Whole-file upload exceeds maximum allowed size", http.StatusRequestEntityTooLarge)
					return
				}
				http.Error(responseWriter, "Incomplete uploaded file", 400)
				return
			}

			chunkHashBytes := sha256.Sum256(chunkData)
			if hex.EncodeToString(chunkHashBytes[:]) != expectedHash {
				http.Error(responseWriter, "Uploaded chunk hash mismatch", 409)
				return
			}

			if chunkWritingError := os.WriteFile(filepath.Join(folder, fmt.Sprintf("chunk_%d.chunk", chunkIndex)), chunkData, 0644); chunkWritingError != nil {
				http.Error(responseWriter, "Cannot stage uploaded chunk", 500)
				return
			}

			hasher.Write(chunkData)
			remaining -= chunkSize
		}

		// Check that the uploaded file contains no extra bytes.
		var extra [1]byte
		if extraByteCount, extraFileDataError := filePart.Read(extra[:]); extraByteCount != 0 || extraFileDataError != io.EOF {
			http.Error(responseWriter, "Uploaded size mismatch", 400)
			return
		}

		// Verify the complete file hash after all chunks pass verification.
		if hex.EncodeToString(hasher.Sum(nil)) != metadata.FileHash {
			http.Error(responseWriter, "Uploaded file hash mismatch", 409)
			return
		}

		// Check that the request contains no unexpected multipart sections.
		if _, extraMultipartPartError := multipartReader.NextPart(); extraMultipartPartError != io.EOF {
			http.Error(responseWriter, "Unexpected multipart content", 400)
			return
		}

		// Check that the application callback is available.
		if apply == nil {
			http.Error(responseWriter, "File application unavailable", 503)
			return
		}

		// Apply the verified file and return known conflict decisions as JSON.
		if verifiedFileApplyError := apply(metadata, transferRoot); verifiedFileApplyError != nil {
			var keepLocalError *KeepLocalError
			var syncConflictError *SyncConflictError
			// Tell the sender when the receiver keeps its newer local file.
			if errors.As(verifiedFileApplyError, &keepLocalError) {
				writeTransferJSON(responseWriter, TransferCompletion{KeepLocal: true})
				return
			}
			// Tell the sender where the incoming conflict copy was preserved.
			if errors.As(verifiedFileApplyError, &syncConflictError) {
				writeTransferJSON(responseWriter, TransferCompletion{ConflictFile: syncConflictError.ConflictFile})
				return
			}
			// Return an internal error for any unexpected apply failure.
			http.Error(responseWriter, fmt.Sprintf("Apply verified file: %v", verifiedFileApplyError), 500)
			return
		}

		// Cache the verified chunks for later incremental comparisons and update index.
		if verifiedChunkCachingError := cacheVerifiedTransfer(root, transferRoot, metadata, chunkIndex); verifiedChunkCachingError != nil {
			http.Error(responseWriter, fmt.Sprintf("Cache verified chunks: %v", verifiedChunkCachingError), 500)
			return
		}

		// Report the accepted cache after every verified benchmark transfer.
		if transferAccepted != nil {
			go transferAccepted()
		}

		// Respond with the verified file hash after the transfer completes.
		writeTransferJSON(responseWriter, TransferCompletion{Completed: true, FileHash: metadata.FileHash})
	})
}
