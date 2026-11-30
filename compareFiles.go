// Author: Nisham Karki

package main

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"io"
	"os"
)

// CompareFiles returns true when two files have the same SHA-256 content hash.
// It lets imports avoid overwriting an existing Synced Files copy with identical data.
func CompareFiles(firstFilePath string, secondFilePath string) bool {

	// Open the first file for streaming hash calculation.
	firstFile, firstFileOpenError := os.Open(firstFilePath)

	// Check error during opening the first file
	if firstFileOpenError != nil {
		fmt.Println(firstFileOpenError)
		return false
	}

	// Close the first file after comparison finishes.
	defer firstFile.Close()

	// Open the second file for streaming hash calculation.
	secondFile, secondFileOpenError := os.Open(secondFilePath)

	// Check error during opening the second file
	if secondFileOpenError != nil {
		fmt.Println(secondFileOpenError)
		return false
	}

	// Close the second file after comparison finishes.
	defer secondFile.Close()

	// Create one SHA-256 hasher for each file.
	firstFileHasher := sha256.New()
	secondFileHasher := sha256.New()

	// Stream each file into its corresponding hasher.
	io.Copy(firstFileHasher, firstFile)
	io.Copy(secondFileHasher, secondFile)

	// Read the final SHA-256 value for each file.
	firstFileHash := firstFileHasher.Sum(nil)
	secondFileHash := secondFileHasher.Sum(nil)

	// Return whether both complete file contents match.
	// Compare the hashes to check byte equality regardless of file name.
	return bytes.Equal(firstFileHash, secondFileHash)
}
