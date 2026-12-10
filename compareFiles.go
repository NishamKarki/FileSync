// Author: Nisham Karki

package main

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"io"
	"os"
)

// CompareFiles checks whether two local files produce identical SHA-256 digests
// so FileSync imports can skip overwriting an already-synced copy.
func CompareFiles(leftPath string, rightPath string) bool {
	// Hash each file independently so their contents can be compared without loading
	// the complete files into memory.
	leftDigest, leftErr := streamSHA256(leftPath)
	if leftErr != nil {
		fmt.Println(leftErr)
		return false
	}

	rightDigest, rightErr := streamSHA256(rightPath)
	if rightErr != nil {
		fmt.Println(rightErr)
		return false
	}

	// Equal SHA-256 digests indicate that both files contain the same data.
	return bytes.Equal(leftDigest, rightDigest)
}

// streamSHA256 reads a file sequentially and returns its SHA-256 digest without
// loading the entire file into memory.
func streamSHA256(path string) ([]byte, error) {
	handle, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer handle.Close()

	hasher := sha256.New()
	if _, err := io.Copy(hasher, handle); err != nil {
		return nil, err
	}
	return hasher.Sum(nil), nil
}
