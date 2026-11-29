// Author: Nisham Karki

package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// GetAvailableFilePath finds a safe destination name without overwriting files.
// It reports whether an existing destination already contains the same data.
func GetAvailableFilePath(
	selectedFilePath string,
	syncFolderPath string,
) (string, bool) {
	fileName := filepath.Base(selectedFilePath)
	fileExtension := filepath.Ext(fileName)
	fileNameWithoutExtension := strings.TrimSuffix(fileName, fileExtension)
	fileIndex := 0

	for {
		var newFileName string
		if fileIndex == 0 {
			newFileName = fileName
		} else {
			// report (1).docx, report (2).docx, etc.
			newFileName = fmt.Sprintf("%s (%d)%s", fileNameWithoutExtension, fileIndex, fileExtension)
		}

		destinationFilePath := filepath.Join(syncFolderPath, newFileName)
		_, destinationCheckError := os.Stat(destinationFilePath)

		if os.IsNotExist(destinationCheckError) {
			return destinationFilePath, false
		}

		// Same contents means already synced — no copy needed.
		if CompareFiles(selectedFilePath, destinationFilePath) {
			return destinationFilePath, true
		}

		fileIndex++
	}
}
