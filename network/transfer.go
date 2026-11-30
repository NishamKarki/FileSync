// Author: Rabindra Neupane
package network

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
)

const maxTransferChunkSize = 16 << 20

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
