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
// chunkFileContext stops between reads and reports the number of bytes hashed.
func (app *App) chunkFileContext(ctx context.Context, filePath string, progress func(int64)) ([]Chunk, error) {
	// Read the active size once so every block in this snapshot is consistent.
	activeChunkSize := app.effectiveChunkSize()
	// Collect the ordered chunks created from the file.
	var fileChunks []Chunk

	// Open the source file for sequential chunk reads.
	fileToChunk, fileOpenError := os.Open(filePath)

	// Stop when the source file cannot be opened.
	if fileOpenError != nil {
		fmt.Print("File opening error: ", fileOpenError)
		return fileChunks, fileOpenError
	}

	// Close the source file after chunking finishes.
	defer fileToChunk.Close()

	// Start chunk numbering at zero for stable storage and transfer indexes.
	chunkIndex := 0
	var bytesHashed int64

	// Read successive blocks until the snapshot reaches the end of the file.
	for {
		// Stop before reading or hashing another block after cancellation.
		if err := ctx.Err(); err != nil {
			return nil, err
		}

		// Allocate one reusable-size buffer for the next file block.
		chunkBuffer := make(
			[]byte,
			activeChunkSize,
		)

		// Read up to the active chunk size from the source file.
		totalBytesRead, fileReadingError :=
			fileToChunk.Read(chunkBuffer)

		// Hash and store every non-empty block before checking EOF.
		if totalBytesRead > 0 {

			// Copy only the bytes read so the final short chunk has no padding.
			chunkData := make(
				[]byte,
				totalBytesRead,
			)

			// Preserve this block after the next read reuses its buffer.
			copy(
				chunkData,
				chunkBuffer[:totalBytesRead],
			)

			// Hash the block so peers can identify changed content.
			chunkHash :=
				sha256.Sum256(chunkData)

			// Record the block index, immutable bytes, and comparison hash.
			newChunk := Chunk{
				Index: chunkIndex,
				Data:  chunkData,
				Hash:  fmt.Sprintf("%x", chunkHash),
			}

			// Append the ordered block to the file snapshot.
			fileChunks = append(
				fileChunks,
				newChunk,
			)

			// Report aggregate work instead of printing thousands of per-chunk lines.
			bytesHashed += int64(totalBytesRead)
			if progress != nil {
				progress(bytesHashed)
			}
			chunkIndex++
		}

		// Stop after processing the final partial block at end of file.
		if fileReadingError == io.EOF {
			break
		}

		// Return unexpected read failures to the caller.
		if fileReadingError != nil {

			fmt.Println(
				"File reading error:",
				fileReadingError,
			)

			return fileChunks, fileReadingError
		}
	}

	// Print the completed block count for diagnostics.
	fmt.Println(
		"Total Chunks gotten:",
		len(fileChunks),
	)

	return fileChunks, ctx.Err()
}
