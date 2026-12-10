// Author: Nisham Karki

// File imports and reconstruction share the same streaming SHA-256 calculation.
// Verification reads from disk so it checks the bytes actually written.

package main

import (
	"crypto/sha256"
	"fmt"
	"io"
	"os"
)

// CalculateFileChecksum returns the hex SHA-256 digest of a file on disk.
// It uses bounded memory and returns an error if the whole file cannot be read.
func CalculateFileChecksum(sourceFilePath string) (string, error) {
	sourceFileHandle, sourceOpenError := os.Open(sourceFilePath)
	if sourceOpenError != nil {
		return "", sourceOpenError
	}
	defer sourceFileHandle.Close()

	// A failed read leaves only a partial hash. Return the read error in that case.
	sourceFileHasher := sha256.New()
	if _, sourceReadError := io.Copy(sourceFileHasher, sourceFileHandle); sourceReadError != nil {
		return "", sourceReadError
	}

	return fmt.Sprintf("%x", sourceFileHasher.Sum(nil)), nil
}

// VerifyFileIntegrity checks that a reconstructed file matches the original SHA-256 digest.
//
// Both files are hashed from disk at verification time. Matching SHA-256
// digests indicate that reconstruction produced the same byte sequence as the
// original file; a mismatch means at least one byte differs and the rebuilt
// file should not be considered an exact reconstruction.
func VerifyFileIntegrity(activeOriginalPath string, activeRebuiltPath string) (bool, error) {
	// Calculate the expected checksum from the original source file.
	// Failure here prevents FileSync from establishing a trusted reference
	// digest for the integrity comparison.
	activeExpectedDigest, calculateFileError := CalculateFileChecksum(activeOriginalPath)
	if calculateFileError != nil {
		return false, calculateFileError
	}

	// Independently hash the reconstructed output from disk.
	// This verifies the bytes actually written during reconstruction instead
	// of trusting the chunk metadata or reconstruction process alone.
	activeActualDigest, calculateFileError := CalculateFileChecksum(activeRebuiltPath)
	if calculateFileError != nil {
		return false, calculateFileError
	}

	// Print both digests for development and testing so integrity failures can
	// be diagnosed by comparing the expected and reconstructed file hashes.
	fmt.Println("Original file checksum:", activeExpectedDigest)
	fmt.Println("Reconstructed file checksum:", activeActualDigest)

	// SHA-256 equality confirms that the reconstructed file is byte-for-byte
	// equivalent to the original source used for verification.
	return activeExpectedDigest == activeActualDigest, nil
}
