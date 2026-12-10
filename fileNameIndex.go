// Author: Nisham Karki
//
// Filename collision handling for files imported into a synchronization folder.
//
// FileSync prefers to keep the original filename when possible. If that name
// already exists, the existing file is compared byte-for-byte through SHA-256
// before a numbered alternative such as "file (1).txt" is chosen.

package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// GetAvailableFilePath resolves a non-colliding path inside the target sync directory.
// It returns true when an existing file at the candidate path already matches byte-for-byte.
//
// The original filename is tried first. If a different file already occupies
// that path, numbered variants are tested until FileSync either finds an
// identical existing copy or reaches an unused destination.
func GetAvailableFilePath(sourcePath string, targetDir string) (string, bool) {
	// Split the source filename into its stem and extension so numeric suffixes
	// can be inserted before the extension rather than after it.
	baseName := filepath.Base(sourcePath)
	ext := filepath.Ext(baseName)
	stem := strings.TrimSuffix(baseName, ext)

	// Keep testing the original name and then numbered alternatives until a
	// safe destination is found. The loop exits only by returning a result.
	for suffix := 0; ; suffix++ {
		candidateName := baseName

		// Preserve the exact source name on the first attempt. Later attempts
		// use the familiar "name (1).ext", "name (2).ext" pattern.
		if suffix > 0 {
			candidateName = fmt.Sprintf("%s (%d)%s", stem, suffix, ext)
		}

		candidatePath := filepath.Join(targetDir, candidateName)

		// An unused path can be selected immediately because no existing file
		// would be overwritten. The false result tells the caller that a new
		// copy still needs to be written there.
		if _, statErr := os.Stat(candidatePath); os.IsNotExist(statErr) {
			return candidatePath, false
		}

		// If the candidate already exists, compare its contents with the source.
		// Matching SHA-256 digests mean FileSync can reuse the existing file
		// instead of creating a redundant numbered duplicate.
		if CompareFiles(sourcePath, candidatePath) {
			return candidatePath, true
		}

		// A different existing file occupies this name, so continue to the next
		// numbered candidate without overwriting either version.
	}
}
