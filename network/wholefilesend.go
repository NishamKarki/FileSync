// Author: Rabindra Neupane
//
// Bounded multipart whole-file upload handler over mTLS that verifies every
// chunk and complete-file SHA-256 before applying and caching local chunks.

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

// DefaultMaxWholeFileUploadBytes caps whole-file benchmark uploads at 512 MiB.
const DefaultMaxWholeFileUploadBytes int64 = 512 << 20

// NewWholeFileSendHandler constructs the whole-file upload handler using
// DefaultMaxWholeFileUploadBytes as the request size ceiling.
func NewWholeFileSendHandler(
	projectRootDir string,
	applyTransferFn func(FileMetadata, string, ReceivedTransferStats) error,
	onAcceptedFn func(),
	peerRegistryRef *DeviceRegistry,
	chunkIndexRef *ChunkFileIndex,
) http.Handler {
	return NewWholeFileSendHandlerWithLimit(projectRootDir, applyTransferFn, onAcceptedFn, peerRegistryRef, chunkIndexRef, DefaultMaxWholeFileUploadBytes)
}

// NewWholeFileSendHandlerWithLimit authenticates mTLS peers, parses bounded
// multipart metadata and file streams, verifies SHA-256 digests, and applies updates.
func NewWholeFileSendHandlerWithLimit(
	projectRootDir string,
	applyTransferFn func(FileMetadata, string, ReceivedTransferStats) error,
	onAcceptedFn func(),
	peerRegistryRef *DeviceRegistry,
	chunkIndexRef *ChunkFileIndex,
	maxAllowedBytes int64,
) http.Handler {
	if maxAllowedBytes <= 0 {
		maxAllowedBytes = DefaultMaxWholeFileUploadBytes
	}
	return http.HandlerFunc(func(respWriter http.ResponseWriter, inboundHttpReq *http.Request) {
		if inboundHttpReq.Method != http.MethodPost {
			respWriter.Header().Set("Allow", "POST")
			http.Error(respWriter, "Only POST requests are allowed", http.StatusMethodNotAllowed)
			return
		}

		// Authenticate sender identity from the verified mTLS client certificate.
		senderDeviceID, authCheckErr := authenticatePeerMTLS(peerRegistryRef, inboundHttpReq, "")
		if authCheckErr != nil {
			http.Error(respWriter, authCheckErr.Error(), http.StatusUnauthorized)
			return
		}

		inboundHttpReq.Body = http.MaxBytesReader(respWriter, inboundHttpReq.Body, maxAllowedBytes)
		multipartStream, readerInitErr := inboundHttpReq.MultipartReader()
		if readerInitErr != nil {
			http.Error(respWriter, "Expected multipart metadata and file", http.StatusBadRequest)
			return
		}

		parsedMetaSpec, metaValidOk := readUploadMetadata(respWriter, multipartStream, senderDeviceID, maxAllowedBytes)
		if !metaValidOk {
			return
		}

		filePartStream, partReadErr := multipartStream.NextPart()
		if partReadErr != nil || filePartStream.FormName() != "file" || filePartStream.FileName() != parsedMetaSpec.FileName {
			var maxBytesHitErr *http.MaxBytesError
			if errors.As(partReadErr, &maxBytesHitErr) {
				http.Error(respWriter, "Whole-file upload exceeds maximum allowed size", http.StatusRequestEntityTooLarge)
				return
			}
			http.Error(respWriter, "Expected matching file part", http.StatusBadRequest)
			return
		}

		// Stage uploaded chunks inside File Chunks/.transfers before applying.
		transfersStageBase := filepath.Join(projectRootDir, "File Chunks", ".transfers")
		if mkdirErr := os.MkdirAll(transfersStageBase, 0755); mkdirErr != nil {
			http.Error(respWriter, "Cannot create transfer storage", http.StatusInternalServerError)
			return
		}
		uploadTempRoot, tempMkdirErr := os.MkdirTemp(transfersStageBase, strings.ReplaceAll(parsedMetaSpec.FileName, "*", "_")+"-incoming-")
		if tempMkdirErr != nil {
			http.Error(respWriter, "Cannot create transfer folder", http.StatusInternalServerError)
			return
		}
		defer os.RemoveAll(uploadTempRoot)

		stagedFileDir := filepath.Join(uploadTempRoot, parsedMetaSpec.FileName)
		if dirCreateErr := os.Mkdir(stagedFileDir, 0755); dirCreateErr != nil {
			http.Error(respWriter, "Cannot create chunk folder", http.StatusInternalServerError)
			return
		}

		if !verifyWholeUpload(respWriter, filePartStream, stagedFileDir, parsedMetaSpec) {
			return
		}
		if _, trailingPartErr := multipartStream.NextPart(); trailingPartErr != io.EOF {
			http.Error(respWriter, "Unexpected multipart content", http.StatusBadRequest)
			return
		}
		if applyTransferFn == nil {
			http.Error(respWriter, "File application unavailable", http.StatusServiceUnavailable)
			return
		}

		// Apply verified file and map conflict/keep-local outcomes to JSON responses.
		receiptStats := ReceivedTransferStats{BytesReceived: parsedMetaSpec.FileSize, WholeFile: true}
		if applyOutcomeErr := applyTransferFn(parsedMetaSpec, uploadTempRoot, receiptStats); applyOutcomeErr != nil {
			var keepLocalErr *KeepLocalError
			var syncConflictErr *SyncConflictError
			switch {
			case errors.As(applyOutcomeErr, &keepLocalErr):
				writeTransferJSON(respWriter, TransferCompletion{KeepLocal: true})
			case errors.As(applyOutcomeErr, &syncConflictErr):
				writeTransferJSON(respWriter, TransferCompletion{ConflictFile: syncConflictErr.ConflictFile})
			default:
				http.Error(respWriter, fmt.Sprintf("Apply verified file: %v", applyOutcomeErr), http.StatusInternalServerError)
			}
			return
		}

		if cacheErr := cacheVerifiedTransfer(projectRootDir, uploadTempRoot, parsedMetaSpec, chunkIndexRef); cacheErr != nil {
			http.Error(respWriter, fmt.Sprintf("Cache verified chunks: %v", cacheErr), http.StatusInternalServerError)
			return
		}
		if onAcceptedFn != nil {
			go onAcceptedFn()
		}
		writeTransferJSON(respWriter, TransferCompletion{Completed: true, FileHash: parsedMetaSpec.FileHash})
	})
}

// readUploadMetadata parses and validates the leading JSON metadata multipart
// section against mTLS identity and size limits.
func readUploadMetadata(respWriter http.ResponseWriter, multipartStream *multipart.Reader, senderDeviceID string, maxAllowedBytes int64) (FileMetadata, bool) {
	var parsedMetaSpec FileMetadata
	metaPartStream, partReadErr := multipartStream.NextPart()
	if partReadErr != nil || metaPartStream.FormName() != "metadata" {
		var maxBytesHitErr *http.MaxBytesError
		if errors.As(partReadErr, &maxBytesHitErr) {
			http.Error(respWriter, "Whole-file upload exceeds maximum allowed size", http.StatusRequestEntityTooLarge)
			return parsedMetaSpec, false
		}
		http.Error(respWriter, "Transfer metadata is required; update both peers", http.StatusBadRequest)
		return parsedMetaSpec, false
	}

	boundedJsonBytes, jsonReadErr := io.ReadAll(io.LimitReader(metaPartStream, (8<<20)+1))
	if jsonReadErr != nil || len(boundedJsonBytes) > 8<<20 {
		var maxBytesHitErr *http.MaxBytesError
		if errors.As(jsonReadErr, &maxBytesHitErr) {
			http.Error(respWriter, "Whole-file upload exceeds maximum allowed size", http.StatusRequestEntityTooLarge)
			return parsedMetaSpec, false
		}
		http.Error(respWriter, "Invalid transfer metadata", http.StatusBadRequest)
		return parsedMetaSpec, false
	}

	strictJsonDec := json.NewDecoder(bytes.NewReader(boundedJsonBytes))
	strictJsonDec.DisallowUnknownFields()
	if decodeErr := strictJsonDec.Decode(&parsedMetaSpec); decodeErr != nil {
		http.Error(respWriter, "Invalid transfer metadata", http.StatusBadRequest)
		return parsedMetaSpec, false
	}
	if trailingErr := strictJsonDec.Decode(&struct{}{}); trailingErr != io.EOF {
		http.Error(respWriter, "Expected one metadata object", http.StatusBadRequest)
		return parsedMetaSpec, false
	}

	if metaValidErr := validateFileMetadata(parsedMetaSpec); metaValidErr != nil {
		http.Error(respWriter, metaValidErr.Error(), http.StatusBadRequest)
		return parsedMetaSpec, false
	}
	if parsedMetaSpec.DeviceID != senderDeviceID {
		http.Error(respWriter, "Sender device identity does not match authenticated mTLS certificate", http.StatusUnauthorized)
		return parsedMetaSpec, false
	}
	if parsedMetaSpec.FileSize > maxAllowedBytes {
		http.Error(respWriter, "Declared file size exceeds whole-file upload limit", http.StatusRequestEntityTooLarge)
		return parsedMetaSpec, false
	}
	if parsedMetaSpec.ChunkSize > maxChunkSize {
		http.Error(respWriter, "Chunk size exceeds transfer limit", http.StatusBadRequest)
		return parsedMetaSpec, false
	}
	return parsedMetaSpec, true
}

// verifyWholeUpload slices the uploaded stream according to parsedMetaSpec,
// verifies each block's SHA-256 digest, stages chunk files, and validates the whole-file hash.
func verifyWholeUpload(respWriter http.ResponseWriter, filePartStream *multipart.Part, stagedFileDir string, parsedMetaSpec FileMetadata) bool {
	wholeShaHasher := sha256.New()
	remainingBytes := parsedMetaSpec.FileSize

	for blockIdx, expectedBlockHash := range parsedMetaSpec.ChunkHashes {
		expectedBlockLen := parsedMetaSpec.ChunkSize
		if remainingBytes < expectedBlockLen {
			expectedBlockLen = remainingBytes
		}

		blockReadBuf := make([]byte, int(expectedBlockLen))
		if _, fullReadErr := io.ReadFull(filePartStream, blockReadBuf); fullReadErr != nil {
			var maxBytesHitErr *http.MaxBytesError
			if errors.As(fullReadErr, &maxBytesHitErr) {
				http.Error(respWriter, "Whole-file upload exceeds maximum allowed size", http.StatusRequestEntityTooLarge)
				return false
			}
			http.Error(respWriter, "Incomplete uploaded file", http.StatusBadRequest)
			return false
		}

		actualBlockSha := sha256.Sum256(blockReadBuf)
		if hex.EncodeToString(actualBlockSha[:]) != expectedBlockHash {
			http.Error(respWriter, "Uploaded chunk hash mismatch", http.StatusConflict)
			return false
		}
		if writeBlockErr := os.WriteFile(filepath.Join(stagedFileDir, fmt.Sprintf("chunk_%d.chunk", blockIdx)), blockReadBuf, 0644); writeBlockErr != nil {
			http.Error(respWriter, "Cannot stage uploaded chunk", http.StatusInternalServerError)
			return false
		}

		wholeShaHasher.Write(blockReadBuf)
		remainingBytes -= expectedBlockLen
	}

	var trailingProbeBuf [1]byte
	if extraReadCount, probeReadErr := filePartStream.Read(trailingProbeBuf[:]); extraReadCount != 0 || probeReadErr != io.EOF {
		http.Error(respWriter, "Uploaded size mismatch", http.StatusBadRequest)
		return false
	}
	if hex.EncodeToString(wholeShaHasher.Sum(nil)) != parsedMetaSpec.FileHash {
		http.Error(respWriter, "Uploaded file hash mismatch", http.StatusConflict)
		return false
	}
	return true
}
