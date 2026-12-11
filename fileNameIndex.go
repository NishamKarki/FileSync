// Author: Nisham Karki
//
// Import checks the requested name and then adds numeric suffixes before the extension. An
// occupied candidate can be reused when its SHA-256 digest matches the imported file.

package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// GetAvailableFilePath identifies a non-colliding path inside the target sync directory. It
// returns true when an existing file at the candidate path already matches by exact content.
//
// Candidates are checked in suffix order so a prior import of the same bytes can be reused.
func GetAvailableFilePath(sourceInputPath string, targetFolderDirectory string) (string, bool) {
	// Separate the source filename into its stem and extension so numeric suffixes can be inserted
	// before the extension rather than after it.
	entryBaseName := filepath.Base(sourceInputPath)
	fileNameExtension := filepath.Ext(entryBaseName)
	fileNameStem := strings.TrimSuffix(entryBaseName, fileNameExtension)

	// Try the plain filename first, then increment the suffix until a candidate is available or an
	// identical file can be reused.
	for nameCollisionSuffix := 0; ; nameCollisionSuffix++ {
		candidateEntryName := entryBaseName

		// Leave the base name intact at suffix zero. Insert a positive suffix before the extension
		// on later attempts.
		if nameCollisionSuffix > 0 {
			candidateEntryName = fmt.Sprintf("%s (%d)%s", fileNameStem, nameCollisionSuffix, fileNameExtension)
		}

		// Resolve each candidate within the requested import folder before checking for a
		// collision.
		candidateEntryPath := filepath.Join(targetFolderDirectory, candidateEntryName)

		// A missing candidate is available for a new copy. The false flag tells the caller that it
		// still has to write the bytes.
		if _, fileStatusError := os.Stat(candidateEntryPath); os.IsNotExist(fileStatusError) {
			return candidateEntryPath, false
		}

		// If the candidate is already present, compare its contents with the source. Matching
		// SHA-256 digests mean FileSync can reuse the existing file instead of creating a
		// redundant numbered duplicate.
		if CompareFileContentDigests(sourceInputPath, candidateEntryPath) {
			return candidateEntryPath, true
		}

		// A different existing file occupies this name, so continue to the next
		// numbered candidate without overwriting either version.
	}
}
