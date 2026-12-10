// Author: Rabindra Neupane
//
// Whole-file transfer support for FileSync.
//
// This path sends the complete file as one multipart upload and is kept mainly
// for comparison against the normal block-level synchronization approach.
// The receiver still divides the uploaded bytes into verified chunks locally
// before applying and caching the completed file.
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
func NewWholeFileSendHandler(root string, apply func(FileMetadata, string, ReceivedTransferStats) error, transferAccepted func(), registry *DeviceRegistry, chunkIndex *ChunkFileIndex) http.Handler {
	return NewWholeFileSendHandlerWithLimit(root, apply, transferAccepted, registry, chunkIndex, DefaultMaxWholeFileUploadBytes)
}

// NewWholeFileSendHandlerWithLimit handles whole-file multipart uploads over mTLS up to maxUploadBytes.
//
// The handler authenticates the sender, validates transfer metadata, streams
// and verifies the complete uploaded file, applies the verified revision, and
// then caches the locally reconstructed chunks for future block-level reuse.
func NewWholeFileSendHandlerWithLimit(root string, apply func(FileMetadata, string, ReceivedTransferStats) error, transferAccepted func(), registry *DeviceRegistry, chunkIndex *ChunkFileIndex, maxUploadBytes int64) http.Handler {
	if maxUploadBytes <= 0 {
		maxUploadBytes = DefaultMaxWholeFileUploadBytes
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Whole-file transfers are accepted only through POST requests.
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", "POST")
			http.Error(w, "Only POST requests are allowed", http.StatusMethodNotAllowed)
			return
		}

		// Authenticate the sending FileSync device using its verified mTLS certificate.
		peerID, authErr := authenticatePeerMTLS(registry, r, "")
		if authErr != nil {
			http.Error(w, authErr.Error(), http.StatusUnauthorized)
			return
		}

		// Bound the complete multipart request before parsing any uploaded content.
		r.Body = http.MaxBytesReader(w, r.Body, maxUploadBytes)
		mr, err := r.MultipartReader()
		if err != nil {
			http.Error(w, "Expected multipart metadata and file", http.StatusBadRequest)
			return
		}

		// Metadata must be the first multipart section and must match the authenticated sender.
		meta, ok := readWholeFileMetadataPart(w, mr, peerID, maxUploadBytes)
		if !ok {
			return
		}

		// The second multipart section must contain the file described by the metadata.
		filePart, err := mr.NextPart()
		if err != nil || filePart.FormName() != "file" || filePart.FileName() != meta.FileName {
			var limitErr *http.MaxBytesError
			if errors.As(err, &limitErr) {
				http.Error(w, "Whole-file upload exceeds maximum allowed size", http.StatusRequestEntityTooLarge)
				return
			}
			http.Error(w, "Expected matching file part", http.StatusBadRequest)
			return
		}

		/*
			Stage the upload under File Chunks/.transfers so incomplete or invalid
			whole-file transfers never overwrite the active synchronized file.
		*/
		stagingBase := filepath.Join(root, "File Chunks", ".transfers")
		if err := os.MkdirAll(stagingBase, 0755); err != nil {
			http.Error(w, "Cannot create transfer storage", http.StatusInternalServerError)
			return
		}
		stageRoot, err := os.MkdirTemp(stagingBase, strings.ReplaceAll(meta.FileName, "*", "_")+"-incoming-")
		if err != nil {
			http.Error(w, "Cannot create transfer folder", http.StatusInternalServerError)
			return
		}
		defer os.RemoveAll(stageRoot)

		stageDir := filepath.Join(stageRoot, meta.FileName)
		if err := os.Mkdir(stageDir, 0755); err != nil {
			http.Error(w, "Cannot create chunk folder", http.StatusInternalServerError)
			return
		}

		// Stream the uploaded bytes into verified local chunks before applying the revision.
		if !streamAndVerifyWholeFile(w, filePart, stageDir, meta) {
			return
		}

		// Reject unexpected multipart sections after the metadata and file parts.
		if _, err := mr.NextPart(); err != io.EOF {
			http.Error(w, "Unexpected multipart content", http.StatusBadRequest)
			return
		}
		if apply == nil {
			http.Error(w, "File application unavailable", http.StatusServiceUnavailable)
			return
		}

		// Report the whole payload separately from the chunks built locally.
		stats := ReceivedTransferStats{BytesReceived: meta.FileSize, WholeFile: true}
		if applyErr := apply(meta, stageRoot, stats); applyErr != nil {
			var keepErr *KeepLocalError
			var conflictErr *SyncConflictError
			switch {
			case errors.As(applyErr, &keepErr):
				writeTransferJSON(w, TransferCompletion{KeepLocal: true})
			case errors.As(applyErr, &conflictErr):
				writeTransferJSON(w, TransferCompletion{ConflictFile: conflictErr.ConflictFile})
			default:
				http.Error(w, fmt.Sprintf("Apply verified file: %v", applyErr), http.StatusInternalServerError)
			}
			return
		}

		/*
			After the file has been successfully applied, copy its verified staged
			chunks into the normal cache so later incremental transfers can reuse them.
		*/
		if err := cacheVerifiedTransfer(root, stageRoot, meta, chunkIndex); err != nil {
			http.Error(w, fmt.Sprintf("Cache verified chunks: %v", err), http.StatusInternalServerError)
			return
		}

		if transferAccepted != nil {
			go transferAccepted()
		}

		// A completed response includes the verified whole-file hash.
		writeTransferJSON(w, TransferCompletion{Completed: true, FileHash: meta.FileHash})
	})
}

// readWholeFileMetadataPart reads and validates the first multipart section.
//
// The metadata must be structurally valid, belong to the authenticated mTLS
// peer, and stay within both whole-file and individual chunk size limits.
func readWholeFileMetadataPart(w http.ResponseWriter, mr *multipart.Reader, peerID string, maxUploadBytes int64) (FileMetadata, bool) {
	var meta FileMetadata

	// The first multipart section must contain transfer metadata.
	part, err := mr.NextPart()
	if err != nil || part.FormName() != "metadata" {
		var limitErr *http.MaxBytesError
		if errors.As(err, &limitErr) {
			http.Error(w, "Whole-file upload exceeds maximum allowed size", http.StatusRequestEntityTooLarge)
			return meta, false
		}
		http.Error(w, "Transfer metadata is required; update both peers", http.StatusBadRequest)
		return meta, false
	}

	// Bound metadata independently so a malformed request cannot provide excessive JSON.
	raw, err := io.ReadAll(io.LimitReader(part, (8<<20)+1))
	if err != nil || len(raw) > 8<<20 {
		var limitErr *http.MaxBytesError
		if errors.As(err, &limitErr) {
			http.Error(w, "Whole-file upload exceeds maximum allowed size", http.StatusRequestEntityTooLarge)
			return meta, false
		}
		http.Error(w, "Invalid transfer metadata", http.StatusBadRequest)
		return meta, false
	}

	// Decode one strict metadata object and reject unknown fields.
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&meta); err != nil {
		http.Error(w, "Invalid transfer metadata", http.StatusBadRequest)
		return meta, false
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		http.Error(w, "Expected one metadata object", http.StatusBadRequest)
		return meta, false
	}

	// Apply the same path, size, identity, chunk-count, and hash validation as chunk transfers.
	if err := validateFileMetadata(meta); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return meta, false
	}

	// Bind the metadata sender identity to the device authenticated through mTLS.
	if meta.DeviceID != peerID {
		http.Error(w, "Sender device identity does not match authenticated mTLS certificate", http.StatusUnauthorized)
		return meta, false
	}

	if meta.FileSize > maxUploadBytes {
		http.Error(w, "Declared file size exceeds whole-file upload limit", http.StatusRequestEntityTooLarge)
		return meta, false
	}
	if meta.ChunkSize > maxTransferChunkSize {
		http.Error(w, "Chunk size exceeds transfer limit", http.StatusBadRequest)
		return meta, false
	}

	return meta, true
}

// streamAndVerifyWholeFile reads the multipart file sequentially and rebuilds
// the same fixed-size chunk layout described by the transfer metadata.
//
// Every chunk's SHA-256 digest is checked before the chunk is staged. After all
// chunks are processed, the complete uploaded byte stream is also checked
// against the expected whole-file SHA-256 digest.
func streamAndVerifyWholeFile(w http.ResponseWriter, filePart *multipart.Part, stageDir string, meta FileMetadata) bool {
	// Maintain a running SHA-256 digest while processing the file chunk by chunk.
	wholeDigest := sha256.New()
	left := meta.FileSize

	for seq, wantHash := range meta.ChunkHashes {
		// Normal chunks use ChunkSize; only the final block may be shorter.
		blkLen := meta.ChunkSize
		if left < blkLen {
			blkLen = left
		}

		// Read exactly the number of bytes expected for this chunk.
		buf := make([]byte, int(blkLen))
		if _, err := io.ReadFull(filePart, buf); err != nil {
			var limitErr *http.MaxBytesError
			if errors.As(err, &limitErr) {
				http.Error(w, "Whole-file upload exceeds maximum allowed size", http.StatusRequestEntityTooLarge)
				return false
			}
			http.Error(w, "Incomplete uploaded file", http.StatusBadRequest)
			return false
		}

		// Verify the chunk before allowing it into staging.
		blkSum := sha256.Sum256(buf)
		if hex.EncodeToString(blkSum[:]) != wantHash {
			http.Error(w, "Uploaded chunk hash mismatch", http.StatusConflict)
			return false
		}
		if err := os.WriteFile(filepath.Join(stageDir, fmt.Sprintf("chunk_%d.chunk", seq)), buf, 0644); err != nil {
			http.Error(w, "Cannot stage uploaded chunk", http.StatusInternalServerError)
			return false
		}

		wholeDigest.Write(buf)
		left -= blkLen
	}

	// Exactly meta.FileSize bytes must be present; any trailing byte is rejected.
	var trailing [1]byte
	if n, err := filePart.Read(trailing[:]); n != 0 || err != io.EOF {
		http.Error(w, "Uploaded size mismatch", http.StatusBadRequest)
		return false
	}

	// Final verification confirms that all staged chunks reconstruct the expected file.
	if hex.EncodeToString(wholeDigest.Sum(nil)) != meta.FileHash {
		http.Error(w, "Uploaded file hash mismatch", http.StatusConflict)
		return false
	}

	return true
}
