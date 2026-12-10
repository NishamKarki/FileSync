// Author: Nisham Karki
//
// Fixed-size chunking and per-chunk integrity support for FileSync.
//
// Files are divided into sequential blocks so synchronization can compare and
// transfer only the chunks that differ between devices. Every chunk receives
// its own SHA-256 digest, allowing FileSync to identify changed blocks and
// verify their contents independently during transfer and reconstruction.

package main

import (
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"os"
)

// Use 4 KiB chunks by default so small edits transfer less data while large files remain practical.
//
// A smaller fixed chunk size gives FileSync finer-grained change detection,
// although it also increases the number of chunk records that must be managed.
const defaultChunkSize = 4 * 1024

// Rabindra Neupane
// effectiveChunkSize returns the active fixed chunk size for this App instance.
//
// The application may override the default chunk size for testing or benchmark
// runs, but only values within the supported transfer limits are accepted.
func (app *App) effectiveChunkSize() int {
	// Use a valid per-app setting when one has been configured.
	// The lower and upper bounds keep local chunking consistent with the
	// limits enforced by the network transfer protocol.
	if app != nil && app.chunkSize >= 1024 && app.chunkSize <= 16<<20 {
		return app.chunkSize
	}

	// Fall back to the safe default for a new or unset application.
	return defaultChunkSize
}

// Rabindra Neupane
// GetChunkSize returns the active fixed chunk size in bytes.
//
// The returned value is always validated through effectiveChunkSize, so callers
// receive either the configured value or the 4 KiB fallback.
func (app *App) GetChunkSize() int {
	// Return the validated size used by the next chunking operation.
	return app.effectiveChunkSize()
}

// Rabindra Neupane
// SetChunkSize updates the fixed chunk size in bytes for subsequent sync and benchmark runs.
//
// Existing chunks are not rewritten here. The setting affects later chunking
// operations performed after the new value has been accepted.
func (app *App) SetChunkSize(size int) error {
	// Reject values outside the transfer protocol limits.
	// Extremely small chunks would create excessive metadata and request
	// overhead, while oversized chunks would reduce block-level efficiency.
	if size < 1024 || size > 16<<20 {
		return fmt.Errorf("chunk size must be between 1024 bytes and 16 MiB")
	}

	// Save the chosen size for future local snapshots.
	app.chunkSize = size
	return nil
}

// Rabindra Neupane
// Chunk represents one fixed-size file block and its SHA-256 hash.
//
// Index preserves the original byte order during reconstruction, Data contains
// the actual block bytes, and Hash provides the content identity used for
// comparison, transfer planning, caching, and integrity verification.
type Chunk struct {
	Index int
	Data  []byte
	Hash  string // SHA-256 hash of Data, hex-encoded
}

// ChunkFile divides a file into fixed blocks and hashes each block for comparison.
//
// This convenience wrapper uses a background context because callers using
// this method do not provide cancellation or progress reporting themselves.
func (app *App) ChunkFile(filePath string) ([]Chunk, error) {
	// Keep standalone chunking available for callers that do not own a transfer.
	return app.chunkFileContext(context.Background(), filePath, nil)
}

// Rabindra Neupane
// chunkFileContext splits a source file into fixed blocks while honoring context cancellation.
//
// The file is streamed sequentially rather than loaded completely into memory.
// Each block is copied into its own byte slice before hashing and storage so
// later reads into the shared buffer cannot overwrite previously created chunks.
//
// The optional progress callback receives the cumulative number of source bytes
// processed, allowing transfer or benchmark code to report chunking progress.
func (app *App) chunkFileContext(ctx context.Context, filePath string, progress func(int64)) ([]Chunk, error) {
	// Resolve the chunk size once at the beginning so every block produced
	// during this operation uses the same fixed boundary.
	blockSize := app.effectiveChunkSize()
	var blocks []Chunk

	// Open the source file for sequential reading.
	// If the file cannot be opened, no valid chunk list can be produced.
	handle, err := os.Open(filePath)
	if err != nil {
		fmt.Print("File opening error: ", err)
		return blocks, err
	}
	defer handle.Close()

	// Reuse one read buffer for the streaming loop to avoid allocating a new
	// temporary buffer for every filesystem read.
	readBuf := make([]byte, blockSize)

	// totalBytes tracks cumulative progress while seq becomes the stable numeric
	// position needed to reconstruct chunks in their original order.
	var totalBytes int64
	seq := 0

	for {
		// Check cancellation before every read so long chunking operations can
		// stop promptly when the surrounding sync or application context ends.
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, ctxErr
		}

		// Read at most one fixed-size block from the source file.
		// The final block may be smaller when the file size is not an exact
		// multiple of the configured chunk size.
		n, readErr := handle.Read(readBuf)
		if n > 0 {
			// Copy the bytes into an independent slice because readBuf will be
			// reused and overwritten during the next iteration.
			payload := make([]byte, n)
			copy(payload, readBuf[:n])

			// Hash exactly the bytes belonging to this chunk.
			// The digest becomes the block's content identity for later
			// comparison and integrity checking.
			sum := sha256.Sum256(payload)

			// Store the numeric position, immutable chunk bytes, and SHA-256
			// digest together so reconstruction can preserve order and verify data.
			blocks = append(blocks, Chunk{
				Index: seq,
				Data:  payload,
				Hash:  fmt.Sprintf("%x", sum),
			})

			// Update cumulative progress only after the current chunk has been
			// successfully copied and hashed.
			totalBytes += int64(n)
			if progress != nil {
				progress(totalBytes)
			}

			// Advance the sequence number for the next fixed block.
			seq++
		}

		switch {
		// EOF means every available byte has been converted into chunks.
		// An empty file therefore produces an empty chunk slice rather than
		// inventing a zero-length chunk.
		case readErr == io.EOF:
			fmt.Println("Total Chunks gotten:", len(blocks))
			return blocks, ctx.Err()

		// Any other read failure can leave the snapshot incomplete, so return
		// the error instead of treating the partial chunk list as complete.
		case readErr != nil:
			fmt.Println("File reading error:", readErr)
			return blocks, readErr
		}
	}
}
