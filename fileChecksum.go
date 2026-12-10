// Author: Nisham Karki
//
// Streaming SHA-256 verification shared between file ingestion and local
// chunk reassembly, reading directly from disk to validate persisted bytes.

package main

import (
	"crypto/sha256"
	"fmt"
	"io"
	"os"
)

// CalculateFileChecksum streams a file from disk through SHA-256 and returns
// its lowercase hexadecimal digest without buffering the entire file in RAM.
func CalculateFileChecksum(inputFilePath string) (string, error) {
	// Open the target path read-only so checksums reflect committed disk state.
	inputStreamHandle, streamOpenErr := os.Open(inputFilePath)
	if streamOpenErr != nil {
		return "", streamOpenErr
	}
	defer inputStreamHandle.Close()

	// Feed bytes incrementally into a fresh SHA-256 hasher and abort if any
	// read failure truncates the stream before EOF.
	shaDigestWriter := sha256.New()
	if _, streamCopyErr := io.Copy(shaDigestWriter, inputStreamHandle); streamCopyErr != nil {
		return "", streamCopyErr
	}

	// Format the 32-byte digest into standard lowercase hexadecimal text.
	return fmt.Sprintf("%x", shaDigestWriter.Sum(nil)), nil
}

// VerifyFileIntegrity hashes both an original source file and a reconstructed
// output file from disk, returning true only when their SHA-256 digests match.
func VerifyFileIntegrity(originFilePath string, rebuiltFilePath string) (bool, error) {
	// Compute the reference SHA-256 digest from the untouched original file.
	originHexHash, originHashErr := CalculateFileChecksum(originFilePath)
	if originHashErr != nil {
		return false, originHashErr
	}

	// Independently hash the reconstructed output on disk to confirm written bytes.
	rebuiltHexHash, rebuiltHashErr := CalculateFileChecksum(rebuiltFilePath)
	if rebuiltHashErr != nil {
		return false, rebuiltHashErr
	}

	// Emit both checksums to stdout for quick diagnostic comparison during runs.
	fmt.Println("Original file checksum:", originHexHash)
	fmt.Println("Reconstructed file checksum:", rebuiltHexHash)

	// Exact hex string equality proves byte-for-byte reconstruction fidelity.
	return originHexHash == rebuiltHexHash, nil
}
