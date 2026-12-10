// Author: Nisham Karki
//
// Fixed-size block splitter that slices local files into indexed, SHA-256
// verified Chunk records for deduplication and peer synchronization.

package main

import (
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"os"
)

// defaultChunkSize sets the fallback 4 KiB block granularity for new instances.
const defaultChunkSize = 4 * 1024

// Chunk represents a single fixed-size slice of a file together with its
// zero-based sequence index and hex-encoded SHA-256 content digest.
// Author: Rabindra Neupane
type Chunk struct {
	Index int
	Data  []byte
	Hash  string // SHA-256 hash of Data, hex-encoded
}

// GetChunkSize returns the byte size applied to newly generated file snapshots.
// Safe for concurrent reads while background watchers or transfers run.
// Author: Rabindra Neupane
func (syncAppHost *App) GetChunkSize() int {
	return syncAppHost.effectiveChunkSize()
}

// SetChunkSize updates the block byte size for subsequent file snapshots,
// rejecting values outside the supported 1 KiB to 16 MiB bounds.
// Author: Rabindra Neupane
func (syncAppHost *App) SetChunkSize(desiredBlockBytes int) error {
	// Enforce supported bounds before atomically publishing the new block size.
	if desiredBlockBytes < 1024 || desiredBlockBytes > 16<<20 {
		return fmt.Errorf("chunk size must be between 1024 bytes and 16 MiB")
	}

	// Store atomically so in-flight snapshots retain their initial block size.
	syncAppHost.configuredChunkBytes.Store(int64(desiredBlockBytes))
	return nil
}

// ChunkFile splits and hashes a local file using the active chunk size setting.
func (syncAppHost *App) ChunkFile(inputFilePath string) ([]Chunk, error) {
	return readFileChunks(context.Background(), inputFilePath, syncAppHost.effectiveChunkSize(), nil)
}

// effectiveChunkSize loads the configured block byte size or falls back to
// defaultChunkSize when the receiver is nil or uninitialized.
// Author: Rabindra Neupane
func (syncAppHost *App) effectiveChunkSize() int {
	if syncAppHost == nil {
		return defaultChunkSize
	}

	// Read the atomic integer once to validate and return a consistent value.
	storedBlockBytes := int(syncAppHost.configuredChunkBytes.Load())
	if storedBlockBytes >= 1024 && storedBlockBytes <= 16<<20 {
		return storedBlockBytes
	}
	return defaultChunkSize
}

// readFileChunks streams a file sequentially into fixed-size Chunk structs,
// honoring context cancellation and invoking progressByteHook after each block.
// Author: Rabindra Neupane
func readFileChunks(callerCancelCtx context.Context, inputFilePath string, blockByteSize int, progressByteHook func(int64)) ([]Chunk, error) {
	var chunkResultList []Chunk

	// Open the source file for sequential reads; fail early if inaccessible.
	diskFileReader, diskOpenErr := os.Open(inputFilePath)
	if diskOpenErr != nil {
		fmt.Print("File opening error: ", diskOpenErr)
		return chunkResultList, diskOpenErr
	}
	defer diskFileReader.Close()

	// Allocate a single reusable scratch buffer and track cumulative byte offsets.
	reusableReadSlice := make([]byte, blockByteSize)
	var writtenByteTotal int64
	nextBlockOrdinal := 0

	for {
		// Bail out immediately if the caller cancelled or timed out the operation.
		if ctxAbortErr := callerCancelCtx.Err(); ctxAbortErr != nil {
			return nil, ctxAbortErr
		}

		// Pull up to blockByteSize bytes from the file stream.
		bytesReadCount, diskReadErr := diskFileReader.Read(reusableReadSlice)
		if bytesReadCount > 0 {
			// Copy into a dedicated slice so subsequent reads never mutate stored chunks.
			copiedBlockBytes := make([]byte, bytesReadCount)
			copy(copiedBlockBytes, reusableReadSlice[:bytesReadCount])

			// Compute the SHA-256 fingerprint for deduplication and integrity checks.
			blockShaArray := sha256.Sum256(copiedBlockBytes)
			chunkResultList = append(chunkResultList, Chunk{
				Index: nextBlockOrdinal,
				Data:  copiedBlockBytes,
				Hash:  fmt.Sprintf("%x", blockShaArray),
			})

			// Advance byte progress and invoke the optional UI/telemetry callback.
			writtenByteTotal += int64(bytesReadCount)
			if progressByteHook != nil {
				progressByteHook(writtenByteTotal)
			}
			nextBlockOrdinal++
		}

		// Terminate cleanly on EOF or propagate any non-EOF filesystem read error.
		switch {
		case diskReadErr == io.EOF:
			fmt.Println("Total Chunks gotten:", len(chunkResultList))
			return chunkResultList, callerCancelCtx.Err()
		case diskReadErr != nil:
			fmt.Println("File reading error:", diskReadErr)
			return chunkResultList, diskReadErr
		}
	}
}
