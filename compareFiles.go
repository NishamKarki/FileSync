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

	return bytes.Equal(leftDigest, rightDigest)
}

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
