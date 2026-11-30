// Author: Nisham Karki

package main

import (
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"os"
)

// Use 4 KiB chunks by default so small edits transfer less data while large files remain practical.
const defaultChunkSize = 4 * 1024

// Rabindra Neupane
// effectiveChunkSize returns the active fixed chunk size for this App instance.
func (app *App) effectiveChunkSize() int {
	// Use a valid per-app setting when one has been configured.
	if app != nil && app.chunkSize >= 1024 && app.chunkSize <= 16<<20 {
		return app.chunkSize
	}
	// Fall back to the safe default for a new or unset application.
	return defaultChunkSize
}

// Rabindra Neupane
// GetChunkSize returns the active fixed chunk size in bytes.
func (app *App) GetChunkSize() int {
	// Return the validated size used by the next chunking operation.
	return app.effectiveChunkSize()
}

// Rabindra Neupane
// SetChunkSize updates the fixed chunk size in bytes for subsequent sync and benchmark runs.
func (app *App) SetChunkSize(size int) error {
	// Reject values outside the transfer protocol limits.
	if size < 1024 || size > 16<<20 {
		return fmt.Errorf("chunk size must be between 1024 bytes and 16 MiB")
	}
	// Save the chosen size for future local snapshots.
	app.chunkSize = size
	return nil
}

// Rabindra Neupane
// Chunk represents one fixed-size file block and its SHA-256 hash.
type Chunk struct {
	Index int
	Data  []byte
	Hash  string // SHA-256 hash of Data, hex-encoded
}

// ChunkFile divides a file into fixed blocks and hashes each block for comparison.
func (app *App) ChunkFile(filePath string) ([]Chunk, error) {
	// Keep standalone chunking available for callers that do not own a transfer.
	return app.chunkFileContext(context.Background(), filePath, nil)
}

// Rabindra Neupane
// chunkFileContext splits a source file into fixed blocks while honoring context cancellation.
func (app *App) chunkFileContext(ctx context.Context, filePath string, progress func(int64)) ([]Chunk, error) {
	blockSize := app.effectiveChunkSize()
	var blocks []Chunk

	handle, err := os.Open(filePath)
	if err != nil {
		fmt.Print("File opening error: ", err)
		return blocks, err
	}
	defer handle.Close()

	readBuf := make([]byte, blockSize)
	var totalBytes int64
	seq := 0

	for {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, ctxErr
		}

		n, readErr := handle.Read(readBuf)
		if n > 0 {
			payload := make([]byte, n)
			copy(payload, readBuf[:n])
			sum := sha256.Sum256(payload)
			blocks = append(blocks, Chunk{
				Index: seq,
				Data:  payload,
				Hash:  fmt.Sprintf("%x", sum),
			})
			totalBytes += int64(n)
			if progress != nil {
				progress(totalBytes)
			}
			seq++
		}

		switch {
		case readErr == io.EOF:
			fmt.Println("Total Chunks gotten:", len(blocks))
			return blocks, ctx.Err()
		case readErr != nil:
			fmt.Println("File reading error:", readErr)
			return blocks, readErr
		}
	}
}
