// Author: Nisham Karki

// Sequential blocks form the transfer snapshot for a file.
// Each block owns its bytes and records its position and SHA-256 digest.

package main

import (
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"os"
)

// The default favors localized edits at the cost of more chunk metadata.
const defaultChunkSize = 4 * 1024

// Rabindra Neupane
// effectiveChunkSize reads one setting for the next snapshot. A new application
// uses the default until a supported size is configured.
func (fileSyncApplication *App) effectiveChunkSize() int {
	if fileSyncApplication == nil {
		return defaultChunkSize
	}

	// Load once so both validation and return use the same concurrent value.
	configuredChunkSize := int(fileSyncApplication.configuredChunkBytes.Load())
	if configuredChunkSize >= 1024 && configuredChunkSize <= 16<<20 {
		return configuredChunkSize
	}
	return defaultChunkSize
}

// Rabindra Neupane
// GetChunkSize reports the number of bytes per block the next snapshot will use.
// The frontend can read the setting while sync and watcher workers are active.
func (fileSyncApplication *App) GetChunkSize() int {
	return fileSyncApplication.effectiveChunkSize()
}

// Rabindra Neupane
// SetChunkSize changes the block size for future snapshots. Values outside the
// supported range leave the current setting intact and return a validation error.
func (fileSyncApplication *App) SetChunkSize(requestedChunkSize int) error {
	if requestedChunkSize < 1024 || requestedChunkSize > 16<<20 {
		return fmt.Errorf("chunk size must be between 1024 bytes and 16 MiB")
	}

	// Background readers may continue using the size they already captured.
	fileSyncApplication.configuredChunkBytes.Store(int64(requestedChunkSize))
	return nil
}

// Rabindra Neupane
// Chunk owns one block's bytes, its zero-based position, and the hex SHA-256
// digest used to match those bytes against caches and transfer metadata.
type Chunk struct {
	Index int
	Data  []byte
	Hash  string // SHA-256 hash of Data, hex-encoded
}

// ChunkFile reads and hashes a local file using the current block size.
// This Wails entry point runs without a transfer context or progress callback.
func (fileSyncApplication *App) ChunkFile(sourceFilePath string) ([]Chunk, error) {
	return readFileChunks(context.Background(), sourceFilePath, fileSyncApplication.effectiveChunkSize(), nil)
}

// Rabindra Neupane
// readFileChunks reads sequentially with the caller's chosen block size. It
// checks for cancellation before each read and reports cumulative bytes after
// each block. A file read error can return a partial slice with the error.
func readFileChunks(transferRequestContext context.Context, sourceFilePath string, snapshotChunkSize int, reportByteProgress func(int64)) ([]Chunk, error) {
	var preparedFileBlocks []Chunk

	// Open the source file for sequential reading.
	// If the file cannot be opened, no valid chunk list can be produced.
	openedFileStream, operationOpenError := os.Open(sourceFilePath)
	if operationOpenError != nil {
		fmt.Print("File opening error: ", operationOpenError)
		return preparedFileBlocks, operationOpenError
	}
	defer openedFileStream.Close()

	// Reuse one read buffer for the streaming loop to avoid allocating a new
	// temporary buffer for every filesystem read.
	fileReadBuffer := make([]byte, snapshotChunkSize)

	// totalFileBytes tracks cumulative progress while seq becomes the stable numeric
	// position needed to reconstruct chunks in their original order.
	var totalFileBytes int64
	chunkSequenceNumber := 0

	for {
		// Check cancellation before every read so long chunking operations can
		// stop promptly when the surrounding sync or application context ends.
		if requestContextError := transferRequestContext.Err(); requestContextError != nil {
			return nil, requestContextError
		}

		// Read at most one fixed-size block from the source file.
		// The final block may be smaller when the file size is not an exact
		// multiple of the configured chunk size.
		currentItemCount, operationReadError := openedFileStream.Read(fileReadBuffer)
		if currentItemCount > 0 {
			// Copy the bytes into an independent slice because fileReadBuffer will be
			// reused and overwritten during the next iteration.
			currentRequestPayload := make([]byte, currentItemCount)
			copy(currentRequestPayload, fileReadBuffer[:currentItemCount])

			// Hash exactly the bytes belonging to this chunk.
			// The digest becomes the block's content identity for later
			// comparison and integrity checking.
			computedChunkDigest := sha256.Sum256(currentRequestPayload)

			// Store the numeric position, immutable chunk bytes, and SHA-256
			// digest together so reconstruction can preserve order and verify data.
			preparedFileBlocks = append(preparedFileBlocks, Chunk{
				Index: chunkSequenceNumber,
				Data:  currentRequestPayload,
				Hash:  fmt.Sprintf("%x", computedChunkDigest),
			})

			// Update cumulative progress only after the current chunk has been
			// successfully copied and hashed.
			totalFileBytes += int64(currentItemCount)
			if reportByteProgress != nil {
				reportByteProgress(totalFileBytes)
			}

			// Advance the sequence number for the next fixed block.
			chunkSequenceNumber++
		}

		switch {
		// EOF means every available byte has been converted into chunks.
		// An empty file therefore produces an empty chunk slice rather than
		// inventing a zero-length chunk.
		case operationReadError == io.EOF:
			fmt.Println("Total Chunks gotten:", len(preparedFileBlocks))
			return preparedFileBlocks, transferRequestContext.Err()

		// Any other read failure can leave the snapshot incomplete, so return
		// the error instead of treating the partial chunk list as complete.
		case operationReadError != nil:
			fmt.Println("File reading error:", operationReadError)
			return preparedFileBlocks, operationReadError
		}
	}
}
