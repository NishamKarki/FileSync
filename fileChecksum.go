// Author: Nisham Karki
//
// SHA-256 checksum and integrity-verification helpers for FileSync.
//
// These functions are used to confirm that reconstructed files contain the
// exact same bytes as their original source. The files are streamed through
// SHA-256 instead of being loaded completely into memory, so the same logic
// works safely for both small and large files.

package main

import (
	"crypto/sha256"
	"fmt"
	"io"
	"os"
)

// CalculateFileChecksum streams a file through SHA-256 and returns the hex digest.
//
// Streaming keeps memory usage bounded because only the bytes currently being
// read by io.Copy need to be held in memory. The resulting digest represents
// the complete file contents and can later be compared with another version
// to detect corruption or reconstruction errors.
func CalculateFileChecksum(filePath string) (string, error) {
	// Open the requested file for sequential reading.
	// If the path is missing or inaccessible, checksum calculation cannot
	// continue because FileSync would have no reliable bytes to verify.
	handle, err := os.Open(filePath)
	if err != nil {
		return "", err
	}
	defer handle.Close()

	// Create a fresh SHA-256 state for this file.
	// Each file must be hashed independently so its digest represents only
	// that file's exact byte sequence.
	digest := sha256.New()

	// Stream the entire file into the hash function rather than reading the
	// complete file into memory. Any read failure is returned immediately so
	// a partial digest is never treated as a valid checksum.
	if _, err := io.Copy(digest, handle); err != nil {
		return "", err
	}

	// Convert the final 256-bit digest into a hexadecimal string so it can be
	// stored, printed, and compared consistently throughout FileSync.
	return fmt.Sprintf("%x", digest.Sum(nil)), nil
}

// VerifyFileIntegrity checks that a reconstructed file matches the original SHA-256 digest.
//
// Both files are hashed from disk at verification time. Matching SHA-256
// digests indicate that reconstruction produced the same byte sequence as the
// original file; a mismatch means at least one byte differs and the rebuilt
// file should not be considered an exact reconstruction.
func VerifyFileIntegrity(originalPath string, rebuiltPath string) (bool, error) {
	// Calculate the expected checksum from the original source file.
	// Failure here prevents FileSync from establishing a trusted reference
	// digest for the integrity comparison.
	expectedDigest, err := CalculateFileChecksum(originalPath)
	if err != nil {
		return false, err
	}

	// Independently hash the reconstructed output from disk.
	// This verifies the bytes actually written during reconstruction instead
	// of trusting the chunk metadata or reconstruction process alone.
	actualDigest, err := CalculateFileChecksum(rebuiltPath)
	if err != nil {
		return false, err
	}

	// Print both digests for development and testing so integrity failures can
	// be diagnosed by comparing the expected and reconstructed file hashes.
	fmt.Println("Original file checksum:", expectedDigest)
	fmt.Println("Reconstructed file checksum:", actualDigest)

	// SHA-256 equality confirms that the reconstructed file is byte-for-byte
	// equivalent to the original source used for verification.
	return expectedDigest == actualDigest, nil
}
