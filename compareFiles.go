// Author: Nisham Karki
//
// File comparison streams both inputs through SHA-256 so the caller can compare their contents
// while using bounded memory.

package main

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"io"
	"os"
)

// CompareFileContentDigests examines whether two local files produce identical SHA-256 digests so FileSync
// imports can skip overwriting an already-synced copy.
func CompareFileContentDigests(leftFilePath string, rightFilePath string) bool {
	// Hash each file independently so their contents can be compared without loading
	// the complete files into memory.
	leftContentDigest, leftHashError := streamFileSHA256Digest(leftFilePath)
	if leftHashError != nil {
		fmt.Println(leftHashError)
		return false
	}

	// Hash the second file only after the first file can be read. Both digests are needed before
	// declaring the files equal.
	rightFileDigest, rightHashError := streamFileSHA256Digest(rightFilePath)
	if rightHashError != nil {
		fmt.Println(rightHashError)
		return false
	}

	// Equal SHA-256 digests indicate that both files contain the same data.
	return bytes.Equal(leftContentDigest, rightFileDigest)
}

// streamFileSHA256Digest loads a file sequentially and returns its SHA-256 digest without loading the entire
// file into memory.
func streamFileSHA256Digest(currentFilePath string) ([]byte, error) {
	openedInputFile, inputOpenError := os.Open(currentFilePath)
	if inputOpenError != nil {
		return nil, inputOpenError
	}
	defer openedInputFile.Close()

	// Feed the open file into SHA-256 through a stream so comparison memory stays bounded as file
	// size grows.
	contentSHA256Hasher := sha256.New()
	if _, streamCopyError := io.Copy(contentSHA256Hasher, openedInputFile); streamCopyError != nil {
		return nil, streamCopyError
	}
	return contentSHA256Hasher.Sum(nil), nil
}
