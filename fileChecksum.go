// Author: Nisham Karki

package main

import (
	"crypto/sha256"
	"fmt"
	"io"
	"os"
)

// CalculateFileChecksum streams a file through SHA-256 and returns the hex digest.
func CalculateFileChecksum(filePath string) (string, error) {
	handle, err := os.Open(filePath)
	if err != nil {
		return "", err
	}
	defer handle.Close()

	digest := sha256.New()
	if _, err := io.Copy(digest, handle); err != nil {
		return "", err
	}

	return fmt.Sprintf("%x", digest.Sum(nil)), nil
}

// VerifyFileIntegrity checks that a reconstructed file matches the original SHA-256 digest.
func VerifyFileIntegrity(originalPath string, rebuiltPath string) (bool, error) {
	expectedDigest, err := CalculateFileChecksum(originalPath)
	if err != nil {
		return false, err
	}

	actualDigest, err := CalculateFileChecksum(rebuiltPath)
	if err != nil {
		return false, err
	}

	fmt.Println("Original file checksum:", expectedDigest)
	fmt.Println("Reconstructed file checksum:", actualDigest)

	return expectedDigest == actualDigest, nil
}
