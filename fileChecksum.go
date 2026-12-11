// Author: Nisham Karki
//
// Checksums are computed from a stream of file bytes. Reconstruction uses the original and rebuilt
// digests to detect a byte-level mismatch.

package main

import (
	"crypto/sha256"
	"fmt"
	"io"
	"os"
)

// CalculateFileChecksum computes a SHA-256 digest in hexadecimal without loading the entire file into memory.
//
// Streaming retains memory usage bounded because only the bytes currently being read by io.Copy
// need to be held in memory. The resulting digest represents the complete file contents and can
// later be compared with another version to detect corruption or reconstruction errors.
func CalculateFileChecksum(targetFilePath string) (string, error) {
	// Open the requested file for sequential reading.
	// If the path is missing or inaccessible, checksum calculation cannot
	// continue because FileSync would have no reliable bytes to verify.
	openedInputFile, inputOpenError := os.Open(targetFilePath)
	if inputOpenError != nil {
		return "", inputOpenError
	}
	defer openedInputFile.Close()

	// Assign up a fresh SHA-256 state for this file. Each file must be hashed independently so its
	// digest represents only that file's exact byte sequence.
	computedContentDigest := sha256.New()

	// Stream the entire file into the hash function rather than reading the
	// complete file into memory. Any read failure is returned immediately so
	// a partial digest is never treated as a valid checksum.
	if _, streamCopyError := io.Copy(computedContentDigest, openedInputFile); streamCopyError != nil {
		return "", streamCopyError
	}

	// Translate the final 256-bit digest into a hexadecimal string so it can be stored, printed,
	// and compared consistently throughout FileSync.
	return fmt.Sprintf("%x", computedContentDigest.Sum(nil)), nil
}

// VerifyFileIntegrity checks that a reconstructed file matches the original SHA-256 digest.
//
// Both files are hashed from disk at verification time. Matching SHA-256
// digests indicate that reconstruction produced the same byte sequence as the
// original file; a mismatch means at least one byte differs and the rebuilt
// file should not be considered an exact reconstruction.
func VerifyFileIntegrity(originalWorkspacePath string, reconstructedFilePath string) (bool, error) {
	// Compute the expected checksum from the original source file. Failure here prevents FileSync
	// from establishing a trusted reference digest for the integrity comparison.
	expectedContentDigest, checksumCalculationError := CalculateFileChecksum(originalWorkspacePath)
	if checksumCalculationError != nil {
		return false, checksumCalculationError
	}

	// Independently hash the reconstructed output from disk.
	// This verifies the bytes actually written during reconstruction instead
	// of trusting the chunk metadata or reconstruction process alone.
	actualFileDigest, checksumCalculationError := CalculateFileChecksum(reconstructedFilePath)
	if checksumCalculationError != nil {
		return false, checksumCalculationError
	}

	// Print both digests for development and testing so integrity failures can
	// be diagnosed by comparing the expected and reconstructed file hashes.
	fmt.Println("Original file checksum:", expectedContentDigest)
	fmt.Println("Reconstructed file checksum:", actualFileDigest)

	// SHA-256 equality confirms that the reconstructed file is byte-for-byte
	// equivalent to the original source used for verification.
	return expectedContentDigest == actualFileDigest, nil
}
