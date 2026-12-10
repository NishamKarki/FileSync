// Author: Nisham Karki

// The import path searches for an available workspace filename.
// When a candidate already contains the same bytes, FileSync can reuse it.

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
func GetAvailableFilePath(activeSourcePath string, activeTargetDir string) (string, bool) {
	// Split the source filename into its stem and extension so numeric suffixes
	// can be inserted before the extension rather than after it.
	activeBaseName := filepath.Base(activeSourcePath)
	filePathExt := filepath.Ext(activeBaseName)
	filePathStem := strings.TrimSuffix(activeBaseName, filePathExt)

	// Keep testing the original name and then numbered alternatives until a
	// safe destination is found. The loop exits only by returning a result.
	for filePathSuffix := 0; ; filePathSuffix++ {
		activeCandidateName := activeBaseName

		// Preserve the exact source name on the first attempt. Later attempts
		// use the familiar "name (1).ext", "name (2).ext" pattern.
		if filePathSuffix > 0 {
			activeCandidateName = fmt.Sprintf("%s (%d)%s", filePathStem, filePathSuffix, filePathExt)
		}

		activeCandidatePath := filepath.Join(activeTargetDir, activeCandidateName)

		// An unused path can be selected immediately because no existing file
		// would be overwritten. The false result tells the caller that a new
		// copy still needs to be written there.
		if _, operationStatError := os.Stat(activeCandidatePath); os.IsNotExist(operationStatError) {
			return activeCandidatePath, false
		}

		// If the candidate already exists, compare its contents with the source.
		// Matching SHA-256 digests mean FileSync can reuse the existing file
		// instead of creating a redundant numbered duplicate.
		if CompareFiles(activeSourcePath, activeCandidatePath) {
			return activeCandidatePath, true
		}

		// A different existing file occupies this name, so continue to the next
		// numbered candidate without overwriting either version.
	}
}
