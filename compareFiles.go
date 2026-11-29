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
	firstFile, firstFileOpenError := os.Open(firstFilePath)
	if firstFileOpenError != nil {
		fmt.Println(firstFileOpenError)
		return false
	}
	defer firstFile.Close()

	secondFile, secondFileOpenError := os.Open(secondFilePath)
	if secondFileOpenError != nil {
		fmt.Println(secondFileOpenError)
		return false
	}
	defer secondFile.Close()

	firstFileHasher := sha256.New()
	secondFileHasher := sha256.New()
	io.Copy(firstFileHasher, firstFile)
	io.Copy(secondFileHasher, secondFile)
	return bytes.Equal(firstFileHasher.Sum(nil), secondFileHasher.Sum(nil))
}
