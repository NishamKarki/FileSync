// Author: Santosh Tripathee
// Read-only helpers for inspecting conflicted file metadata and text previews.
//
// This file supports the conflict-details UI without modifying either version.
// It reads basic file metadata and produces a small safe text preview so users
// can compare the local and incoming copies before choosing a resolution.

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
	// Read only a small prefix of each file so opening conflict details remains
	// lightweight even when the conflicting files themselves are very large.
	previewReadBytes = 4096

	// Limit the preview vertically so the conflict panel stays compact.
	previewMaxLines = 3

	// Limit each preview line by Unicode characters rather than raw bytes.
	previewLineChars = 80
)

// VersionDetails describes one version of a conflicted file.
//
// Found distinguishes a missing/unavailable copy from a valid zero-byte file.
// Preview remains empty for binary data or files that cannot be safely shown as UTF-8 text.
type VersionDetails struct {
	SizeBytes  int64  `json:"sizeBytes"`
	ModifiedAt string `json:"modifiedAt"`
	Preview    string `json:"preview"`
	Found      bool   `json:"found"`
}

// ConflictDetails holds metadata for both the local and incoming sides of a conflict.
//
// Mine represents the version currently in Synced Files, while Other represents
// the preserved incoming version stored in the conflict directory.
type ConflictDetails struct {
	Mine  VersionDetails `json:"mine"`
	Other VersionDetails `json:"other"`
}

// GetConflictDetails returns size, modification timestamp, and a short text preview for both versions.
//
// The conflict record is loaded first so the two paths are derived from the
// same saved conflict metadata used by the resolution functions.
func (app *App) GetConflictDetails(conflictID int64) (ConflictDetails, error) {
	var result ConflictDetails

	// Conflict metadata lives in SQLite, so details cannot be resolved until
	// the application database has finished initializing.
	if app.db == nil {
		return result, fmt.Errorf("metadata database is unavailable")
	}

	// Only an open conflict is valid for comparison in the conflict panel.
	// The returned record contains the file identity and saved incoming-copy path.
	entry, err := GetOpenConflict(app.db, conflictID)
	if err != nil {
		return result, err
	}

	// Resolve both paths through the shared confinement helper instead of
	// trusting database paths directly. This keeps reads inside FileSync's
	// Synced Files and Synced Files Conflict directories.
	localFile, archivedCopy, err := app.conflictFilePaths(entry)
	if err != nil {
		return result, err
	}

	// Read each side independently. A missing file is represented through
	// VersionDetails.Found rather than making the entire details request fail.
	result.Mine = readVersionDetails(localFile)
	result.Other = readVersionDetails(archivedCopy)

	return result, nil
}

// readVersionDetails collects stat metadata and a truncated text snippet for one file path.
//
// File metadata is still returned when the file can be statted but cannot be
// opened for preview, allowing the UI to show useful size/date information
// even when preview generation is unavailable.
func readVersionDetails(targetPath string) VersionDetails {
	var info VersionDetails

	// Stat the file first so a missing or inaccessible path can be represented
	// simply as Found=false without attempting any further reads.
	stat, err := os.Stat(targetPath)
	if err != nil {
		return info
	}

	// Record the basic properties shown beside each conflict version.
	// UTC/RFC3339 keeps timestamps consistent between backend and frontend.
	info.Found = true
	info.SizeBytes = stat.Size()
	info.ModifiedAt = stat.ModTime().UTC().Format(time.RFC3339)

	// Open the file only after its basic metadata has been collected.
	// A preview failure does not discard the metadata already gathered above.
	handle, err := os.Open(targetPath)
	if err != nil {
		return info
	}
	defer handle.Close()

	// Read only a bounded prefix rather than loading the entire file into memory.
	// The preview helper decides whether those bytes are suitable for display.
	sample, _ := io.ReadAll(io.LimitReader(handle, previewReadBytes))
	info.Preview = textPreview(sample)

	return info
}

// textPreview extracts up to previewMaxLines UTF-8 lines, returning "" for binary data.
//
// The helper rejects obvious binary content, repairs an incomplete UTF-8 rune
// caused by the byte read limit, normalizes line endings, and then truncates
// the result to a small UI-friendly preview.
func textPreview(sample []byte) string {
	// Empty data needs no preview. A NUL byte is treated as a strong signal
	// that the sample is binary rather than readable text.
	if len(sample) == 0 || bytes.IndexByte(sample, 0) >= 0 {
		return ""
	}

	// LimitReader may stop in the middle of a multi-byte UTF-8 character.
	// Remove at most three trailing bytes so an otherwise valid text sample
	// is not rejected just because the read boundary split one rune.
	for cut := 0; cut < 3 && !utf8.Valid(sample); cut++ {
		sample = sample[:len(sample)-1]
	}

	// If the sample is still invalid after trimming the possible partial rune,
	// treat it as non-text data rather than displaying corrupted characters.
	if !utf8.Valid(sample) {
		return ""
	}

	// Normalize Windows CRLF endings before splitting so line counting behaves
	// the same regardless of the platform where the file was created.
	normalized := strings.ReplaceAll(string(sample), "\r\n", "\n")
	lines := strings.Split(normalized, "\n")

	// Keep only the first few lines so conflict previews do not dominate the UI.
	if len(lines) > previewMaxLines {
		lines = lines[:previewMaxLines]
	}

	// Truncate by Unicode rune count rather than byte count so multi-byte
	// characters are never cut in the middle of their UTF-8 representation.
	for idx, line := range lines {
		if runes := []rune(line); len(runes) > previewLineChars {
			lines[idx] = string(runes[:previewLineChars]) + "…"
		}
	}

	// Remove only trailing newline characters from the assembled preview while
	// preserving any meaningful spacing inside the selected lines.
	return strings.TrimRight(strings.Join(lines, "\n"), "\n")
}
