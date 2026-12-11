// Author: Nisham Karki
//
// The chunker reads a file into fixed-size blocks using the current application setting. A final
// partial block is valid, and the context-aware path reports progress while honoring cancellation.

package main

import (
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"os"
)

// Apply 4 KiB chunks by default so small edits transfer less data while large files remain practical.
//
// A smaller fixed chunk size gives FileSync finer-grained change detection,
// although it also increases the number of chunk records that must be managed.
const defaultChunkSize = 4 * 1024

// Rabindra Neupane
// effectiveChunkSize returns the active fixed chunk size for this App instance.
//
// The application may override the default chunk size for testing or benchmark
// runs, but only values within the supported transfer limits are accepted.
func (fileSyncApp *App) effectiveChunkSize() int {
	// Apply a valid per-app setting when one has been configured.
	// The lower and upper bounds keep local chunking consistent with the
	// limits enforced by the network transfer protocol.
	if fileSyncApp != nil && fileSyncApp.configuredChunkSize >= 1024 && fileSyncApp.configuredChunkSize <= 16<<20 {
		return fileSyncApp.configuredChunkSize
	}

	// Use the default chunk size until an application setting supplies a value.
	return defaultChunkSize
}

// Rabindra Neupane
// GetChunkSize returns the active fixed chunk size in bytes.
//
// The returned value is always validated through effectiveChunkSize, so callers
// receive either the configured value or the 4 KiB fallback.
func (fileSyncApp *App) GetChunkSize() int {
	// Provide the validated size used by the next chunking operation.
	return fileSyncApp.effectiveChunkSize()
}

// Rabindra Neupane
// SetChunkSize updates the fixed chunk size in bytes for subsequent sync and benchmark runs.
//
// Existing chunks are not rewritten here. The setting affects later chunking
// operations performed after the new value has been accepted.
func (fileSyncApp *App) SetChunkSize(requestedChunkSize int) error {
	// Refuse values outside the transfer protocol limits. Extremely small chunks would create
	// excessive metadata and request overhead, while oversized chunks would reduce block-level
	// efficiency.
	if requestedChunkSize < 1024 || requestedChunkSize > 16<<20 {
		return fmt.Errorf("chunk size must be between 1024 bytes and 16 MiB")
	}

	// Save the chosen size for future local snapshots.
	fileSyncApp.configuredChunkSize = requestedChunkSize
	return nil
}

// Rabindra Neupane
// Chunk contains a block's bytes, its position in the file, and its SHA-256 digest.
//
// Catalog preserves the original byte order during reconstruction, Data contains
// the actual block bytes, and Hash provides the content identity used for
// comparison, transfer planning, caching, and integrity verification.
type Chunk struct {
	FileChunkIndex  int    `json:"Index"`
	FileChunkBytes  []byte `json:"Data"`
	FileChunkDigest string `json:"Hash"` // SHA-256 hash of Data, hex-encoded
}

// ChunkWorkspaceFileContents reads a workspace file as blocks and records a digest for each block.
//
// This convenience wrapper uses a background context because callers using
// this method do not provide cancellation or progress reporting themselves.
func (fileSyncApp *App) ChunkWorkspaceFileContents(targetFilePath string) ([]Chunk, error) {
	// Use a standalone context for chunking that runs outside a transfer.
	return fileSyncApp.chunkFileContext(context.Background(), targetFilePath, nil)
}

// Rabindra Neupane
// chunkFileContext reads fixed-size blocks and checks the caller's context between units of work.
//
// The file is streamed sequentially rather than loaded completely into memory.
// Each block is copied into its own byte slice before hashing and storage so
// later reads into the shared buffer cannot overwrite previously created chunks.
//
// The optional progress callback receives the cumulative number of source bytes
// processed, allowing transfer or benchmark code to report chunking progress.
func (fileSyncApp *App) chunkFileContext(operationRequestContext context.Context, targetFilePath string, transferProgressUpdate func(int64)) ([]Chunk, error) {
	// Determine the chunk size once at the beginning so every block produced during this operation
	// shares the fixed boundary.
	configuredBlockSize := fileSyncApp.effectiveChunkSize()
	var preparedFileChunks []Chunk

	// Open the source file for sequential reading.
	// If the file cannot be opened, no valid chunk list can be produced.
	openedInputFile, inputOpenError := os.Open(targetFilePath)
	if inputOpenError != nil {
		fmt.Print("File opening error: ", inputOpenError)
		return preparedFileChunks, inputOpenError
	}
	defer openedInputFile.Close()

	// Reuse one read buffer for the streaming loop to avoid allocating a new
	// temporary buffer for every filesystem read.
	fileReadBuffer := make([]byte, configuredBlockSize)

	// totalBytes tracks cumulative progress while seq becomes the stable numeric
	// position needed to reconstruct chunks in their original order.
	var totalContentBytes int64
	currentChunkSequence := 0

	for {
		// Inspect cancellation before every read so long chunking operations can stop promptly
		// when the surrounding sync or application context ends.
		if contextCancellationError := operationRequestContext.Err(); contextCancellationError != nil {
			return nil, contextCancellationError
		}

		// Read at most one fixed-size block from the source file.
		// The final block may be smaller when the file size is not an exact
		// multiple of the configured chunk size.
		processedByteCount, inputReadError := openedInputFile.Read(fileReadBuffer)
		if processedByteCount > 0 {
			// Duplicate the bytes into an independent slice because readBuf will be reused and
			// overwritten during the next iteration.
			requestPayloadBytes := make([]byte, processedByteCount)
			copy(requestPayloadBytes, fileReadBuffer[:processedByteCount])

			// Hash exactly the bytes belonging to this chunk.
			// The digest becomes the block's content identity for later
			// comparison and integrity checking.
			computedDigestBytes := sha256.Sum256(requestPayloadBytes)

			// Record the numeric position, immutable chunk bytes, and SHA-256 digest together so
			// reconstruction can preserve order and verify data.
			preparedFileChunks = append(preparedFileChunks, Chunk{
				FileChunkIndex:  currentChunkSequence,
				FileChunkBytes:  requestPayloadBytes,
				FileChunkDigest: fmt.Sprintf("%x", computedDigestBytes),
			})

			// Refresh cumulative progress only after the current chunk has been successfully
			// copied and hashed.
			totalContentBytes += int64(processedByteCount)
			if transferProgressUpdate != nil {
				transferProgressUpdate(totalContentBytes)
			}

			// Advance the sequence number for the next fixed block.
			currentChunkSequence++
		}

		switch {
		// EOF means every available byte has been converted into chunks.
		// An empty file therefore produces an empty chunk slice rather than
		// inventing a zero-length chunk.
		case inputReadError == io.EOF:
			fmt.Println("Total Chunks gotten:", len(preparedFileChunks))
			return preparedFileChunks, operationRequestContext.Err()

		// Any other read failure can leave the snapshot incomplete, so return
		// the error instead of treating the partial chunk list as complete.
		case inputReadError != nil:
			fmt.Println("File reading error:", inputReadError)
			return preparedFileChunks, inputReadError
		}
	}
}
