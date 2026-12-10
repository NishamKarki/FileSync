// Author: Nisham Karki

// An import can reuse an existing workspace filename when the contents match.
// The comparison streams SHA-256 from disk so it can handle large files.

package main

import "fmt"

// CompareFiles compares a new import with a workspace copy using SHA-256.
// If either file is unreadable, the import cannot treat the copies as equal.
func CompareFiles(importFilePath string, existingFilePath string) bool {
	importFileDigest, importHashError := CalculateFileChecksum(importFilePath)
	if importHashError != nil {
		fmt.Println(importHashError)
		return false
	}

	// Stream the workspace copy only after the input has been read successfully.
	existingFileDigest, existingHashError := CalculateFileChecksum(existingFilePath)
	if existingHashError != nil {
		fmt.Println(existingHashError)
		return false
	}

	return importFileDigest == existingFileDigest
}
