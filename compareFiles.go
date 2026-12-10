// Author: Nisham Karki
//
// Byte-level file equality helper used during workspace imports to reuse
// existing matching files instead of generating numbered duplicates.

package main

import "fmt"

// CompareFiles hashes both incomingPath and cachedFilePath via SHA-256 and
// returns true only when both files are readable and share identical digests.
func CompareFiles(incomingPath string, cachedFilePath string) bool {
	// Hash the newly imported candidate file first; unreadable files cannot match.
	incomingShaHex, incomingHashErr := CalculateFileChecksum(incomingPath)
	if incomingHashErr != nil {
		fmt.Println(incomingHashErr)
		return false
	}

	// Hash the existing workspace copy only after the candidate succeeds.
	cachedShaHex, cachedHashErr := CalculateFileChecksum(cachedFilePath)
	if cachedHashErr != nil {
		fmt.Println(cachedHashErr)
		return false
	}

	// Identical SHA-256 digests confirm the two files hold the same bytes.
	return incomingShaHex == cachedShaHex
}
