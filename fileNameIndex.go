// Author: Nisham Karki
//
// Workspace destination resolver that prevents silent overwrites during file
// imports while reusing existing byte-identical copies when present.

package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// GetAvailableFilePath selects a collision-free destination path inside
// destFolderPath and reports true if an existing file already matches originFilePath.
func GetAvailableFilePath(originFilePath string, destFolderPath string) (string, bool) {
	// Decompose the filename into stem and extension for numbered collision suffixes.
	originFileName := filepath.Base(originFilePath)
	originFileExt := filepath.Ext(originFileName)
	originFileStem := strings.TrimSuffix(originFileName, originFileExt)

	// Probe the base filename first, then increment numeric suffixes until free.
	for collisionIndex := 0; ; collisionIndex++ {
		trialFileName := originFileName
		if collisionIndex > 0 {
			trialFileName = fmt.Sprintf("%s (%d)%s", originFileStem, collisionIndex, originFileExt)
		}

		// Build the candidate destination path inside the target sync directory.
		trialDestPath := filepath.Join(destFolderPath, trialFileName)
		if _, statCheckErr := os.Stat(trialDestPath); os.IsNotExist(statCheckErr) {
			return trialDestPath, false
		}

		// Reuse the existing destination path when its SHA-256 content already matches.
		if CompareFiles(originFilePath, trialDestPath) {
			return trialDestPath, true
		}
	}
}
