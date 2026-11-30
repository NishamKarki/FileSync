// Author: Santosh Tripathee
// Read-only helpers for inspecting conflicted file metadata and text previews.

package main

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	previewReadBytes = 4096
	previewMaxLines  = 3
	previewLineChars = 80
)

// VersionDetails describes one version of a conflicted file.
type VersionDetails struct {
	SizeBytes  int64  `json:"sizeBytes"`
	ModifiedAt string `json:"modifiedAt"`
	Preview    string `json:"preview"`
	Found      bool   `json:"found"`
}

// ConflictDetails holds metadata for both the local and incoming sides of a conflict.
type ConflictDetails struct {
	Mine  VersionDetails `json:"mine"`
	Other VersionDetails `json:"other"`
}

// GetConflictDetails returns size, modification timestamp, and a short text preview for both versions.
func (app *App) GetConflictDetails(conflictID int64) (ConflictDetails, error) {
	var result ConflictDetails
	if app.db == nil {
		return result, fmt.Errorf("metadata database is unavailable")
	}
	entry, err := GetOpenConflict(app.db, conflictID)
	if err != nil {
		return result, err
	}
	localFile, archivedCopy, err := app.conflictFilePaths(entry)
	if err != nil {
		return result, err
	}
	result.Mine = readVersionDetails(localFile)
	result.Other = readVersionDetails(archivedCopy)
	return result, nil
}

// readVersionDetails collects stat metadata and a truncated text snippet for one file path.
func readVersionDetails(targetPath string) VersionDetails {
	var info VersionDetails
	stat, err := os.Stat(targetPath)
	if err != nil {
		return info
	}
	info.Found = true
	info.SizeBytes = stat.Size()
	info.ModifiedAt = stat.ModTime().UTC().Format(time.RFC3339)

	handle, err := os.Open(targetPath)
	if err != nil {
		return info
	}
	defer handle.Close()

	sample, _ := io.ReadAll(io.LimitReader(handle, previewReadBytes))
	info.Preview = textPreview(sample)
	return info
}

// textPreview extracts up to previewMaxLines UTF-8 lines, returning "" for binary data.
func textPreview(sample []byte) string {
	if len(sample) == 0 || bytes.IndexByte(sample, 0) >= 0 {
		return ""
	}
	for cut := 0; cut < 3 && !utf8.Valid(sample); cut++ {
		sample = sample[:len(sample)-1]
	}
	if !utf8.Valid(sample) {
		return ""
	}

	normalized := strings.ReplaceAll(string(sample), "\r\n", "\n")
	lines := strings.Split(normalized, "\n")
	if len(lines) > previewMaxLines {
		lines = lines[:previewMaxLines]
	}
	for idx, line := range lines {
		if runes := []rune(line); len(runes) > previewLineChars {
			lines[idx] = string(runes[:previewLineChars]) + "…"
		}
	}
	return strings.TrimRight(strings.Join(lines, "\n"), "\n")
}
