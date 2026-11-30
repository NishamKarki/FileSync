// Author: Nisham Karki

package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// GetAvailableFilePath resolves a non-colliding path inside the target sync directory.
// It returns true when an existing file at the candidate path already matches byte-for-byte.
func GetAvailableFilePath(sourcePath string, targetDir string) (string, bool) {
	baseName := filepath.Base(sourcePath)
	ext := filepath.Ext(baseName)
	stem := strings.TrimSuffix(baseName, ext)

	for suffix := 0; ; suffix++ {
		candidateName := baseName
		if suffix > 0 {
			candidateName = fmt.Sprintf("%s (%d)%s", stem, suffix, ext)
		}

		candidatePath := filepath.Join(targetDir, candidateName)
		if _, statErr := os.Stat(candidatePath); os.IsNotExist(statErr) {
			return candidatePath, false
		}

		if CompareFiles(sourcePath, candidatePath) {
			return candidatePath, true
		}
	}
}
