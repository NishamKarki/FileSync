// Author: Santosh Tripathee
// Details for the conflict panel: size, last change time and the first few
// lines of both versions, so the user can see what is different before
// choosing. This only reads the two files and never changes anything.

package main

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"
)

// How much of each file is shown in the preview
const (
	previewReadBytes = 2048
	previewMaxLines  = 12
	previewLineChars = 80
)

// VersionDetails describes one version of a conflicted file.
type VersionDetails struct {
	SizeBytes  int64  `json:"sizeBytes"`
	ModifiedAt string `json:"modifiedAt"`
	SHA256     string `json:"sha256"`
	Preview    string `json:"preview"` // empty when the file isn't plain text
	Found      bool   `json:"found"`
}

// ConflictDetails holds both versions of one conflict.
type ConflictDetails struct {
	Mine             VersionDetails `json:"mine"`
	Other            VersionDetails `json:"other"`
	SenderDeviceName string         `json:"senderDeviceName"`
}

// GetConflictDetails returns size, time and a short preview of both versions.
func (app *App) GetConflictDetails(conflictID int64) (ConflictDetails, error) {
	var details ConflictDetails
	if app.db == nil {
		return details, fmt.Errorf("metadata database is unavailable")
	}
	conflict, loadError := GetOpenConflict(app.db, conflictID)
	if loadError != nil {
		return details, loadError
	}
	localPath, copyPath, pathError := app.conflictFilePaths(conflict)
	if pathError != nil {
		return details, pathError
	}
	details.Mine = readVersionDetails(localPath)
	details.Other = readVersionDetails(copyPath)
	// Resolve a friendly sender name when the registry still has the device.
	if app.deviceRegistry != nil && conflict.SenderDeviceID != "" {
		if devices, deviceListError := app.deviceRegistry.Devices(); deviceListError == nil {
			for _, device := range devices {
				if device.DeviceID == conflict.SenderDeviceID {
					details.SenderDeviceName = device.DeviceName
					break
				}
			}
		}
	}
	return details, nil
}

// readVersionDetails reads the size, time and preview of one file.
func readVersionDetails(filePath string) VersionDetails {
	var details VersionDetails
	fileInfo, statError := os.Stat(filePath)
	if statError != nil {
		return details
	}
	details.Found = true
	details.SizeBytes = fileInfo.Size()
	details.ModifiedAt = fileInfo.ModTime().UTC().Format(time.RFC3339)
	details.SHA256, _ = HashFileOnDisk(filePath)
	// Restrict previews to formats explicitly intended for safe readable text.
	switch strings.ToLower(filepath.Ext(filePath)) {
	case ".txt", ".csv", ".json", ".md", ".log":
	default:
		return details
	}

	file, openError := os.Open(filePath)
	if openError != nil {
		return details
	}
	defer file.Close()
	firstBytes, _ := io.ReadAll(io.LimitReader(file, previewReadBytes))
	details.Preview = textPreview(firstBytes)
	return details
}

// textPreview returns the first few lines, or "" for files that aren't text
// (for example images or Word documents).
func textPreview(firstBytes []byte) string {
	if len(firstBytes) == 0 || bytes.IndexByte(firstBytes, 0) >= 0 {
		return ""
	}
	// Reading stops at 4 KB, which may cut a character in half at the end
	for trimmed := 0; trimmed < 3 && !utf8.Valid(firstBytes); trimmed++ {
		firstBytes = firstBytes[:len(firstBytes)-1]
	}
	if !utf8.Valid(firstBytes) {
		return ""
	}
	lines := strings.Split(strings.ReplaceAll(string(firstBytes), "\r\n", "\n"), "\n")
	if len(lines) > previewMaxLines {
		lines = lines[:previewMaxLines]
	}
	for lineIndex, line := range lines {
		if runes := []rune(line); len(runes) > previewLineChars {
			lines[lineIndex] = string(runes[:previewLineChars]) + "…"
		}
	}
	return strings.TrimRight(strings.Join(lines, "\n"), "\n")
}
