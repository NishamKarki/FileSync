// Author: Santosh Tripathee
//
// The conflict details view loads both saved versions and describes their filesystem state. It
// builds a small text preview when the sampled bytes can be shown safely as text.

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

	// Cap the preview vertically so the conflict panel stays compact.
	previewMaxLines = 3

	// Cap each preview line by Unicode characters rather than raw bytes.
	previewLineChars = 80
)

// VersionDetails represents one version of a conflicted file.
//
// Found distinguishes a missing/unavailable copy from a valid zero-byte file.
// Preview remains empty for binary data or files that cannot be safely shown as UTF-8 text.
type VersionDetails struct {
	VersionSizeBytes        int64  `json:"sizeBytes"`
	VersionModificationTime string `json:"modifiedAt"`
	VersionTextPreview      string `json:"preview"`
	WasVersionFound         bool   `json:"found"`
}

// ConflictDetails includes metadata for both the local and incoming sides of a conflict.
//
// Mine models the version at present in Synced Files, while Other represents the preserved received
// version stored in the conflict directory.
type ConflictDetails struct {
	LocalVersionDetails    VersionDetails `json:"mine"`
	IncomingVersionDetails VersionDetails `json:"other"`
}

// GetConflictDetails returns size, modification timestamp, and a short text preview for both
// revisions.
//
// The conflict record is loaded first so the two paths are derived from the
// same saved conflict metadata used by the resolution functions.
func (fileSyncApp *App) GetConflictDetails(conflictRecordID int64) (ConflictDetails, error) {
	var requestedConflictDetails ConflictDetails

	// PreserveConflictingRevisions metadata lives in SQLite, so details cannot be resolved until
	// the application database has finished initializing.
	if fileSyncApp.syncMetadataDatabase == nil {
		return requestedConflictDetails, fmt.Errorf("metadata database is unavailable")
	}

	// Only an open conflict is valid for comparison in the conflict panel.
	// The returned record contains the file identity and saved incoming-copy path.
	selectedConflictRecord, currentOperationError := GetOpenConflict(fileSyncApp.syncMetadataDatabase, conflictRecordID)
	if currentOperationError != nil {
		return requestedConflictDetails, currentOperationError
	}

	// Determine both paths through the shared confinement helper instead of trusting database
	// paths directly. This keeps reads inside FileSync's Synced Files and Synced Files Conflict
	// directories.
	localWorkspaceFile, retainedArchiveCopy, currentOperationError := fileSyncApp.conflictFilePaths(selectedConflictRecord)
	if currentOperationError != nil {
		return requestedConflictDetails, currentOperationError
	}

	// Read each side independently. A missing file is represented through
	// VersionDetails.Found rather than making the entire details request fail.
	requestedConflictDetails.LocalVersionDetails = readVersionDetails(localWorkspaceFile)
	requestedConflictDetails.IncomingVersionDetails = readVersionDetails(retainedArchiveCopy)

	return requestedConflictDetails, nil
}

// readVersionDetails collects stat metadata and a truncated text snippet for one filesystem path.
//
// File metadata is still returned when the file can be statted but cannot be
// opened for preview, allowing the UI to show useful size/date information
// even when preview generation is unavailable.
func readVersionDetails(targetEntryPath string) VersionDetails {
	var savedVersionDetails VersionDetails

	// Stat the file first so a missing or inaccessible path can be represented
	// simply as Found=false without attempting any further reads.
	currentFileInfo, fileStatError := os.Stat(targetEntryPath)
	if fileStatError != nil {
		return savedVersionDetails
	}

	// Log the basic properties shown beside each conflict version. UTC/RFC3339 keeps timestamps
	// consistent between backend and frontend.
	savedVersionDetails.WasVersionFound = true
	savedVersionDetails.VersionSizeBytes = currentFileInfo.Size()
	savedVersionDetails.VersionModificationTime = currentFileInfo.ModTime().UTC().Format(time.RFC3339)

	// Open the file only after its basic metadata has been collected.
	// A preview failure does not discard the metadata already gathered above.
	openedInputFile, fileStatError := os.Open(targetEntryPath)
	if fileStatError != nil {
		return savedVersionDetails
	}
	defer openedInputFile.Close()

	// Load only a bounded prefix rather than loading the entire file into memory.
	// The preview helper decides whether those bytes are suitable for display.
	previewSampleBytes, _ := io.ReadAll(io.LimitReader(openedInputFile, previewReadBytes))
	savedVersionDetails.VersionTextPreview = createConflictTextPreview(previewSampleBytes)

	return savedVersionDetails
}

// createConflictTextPreview reads out up to previewMaxLines UTF-8 lines, returning "" for binary data.
//
// The helper rejects obvious binary content, repairs an incomplete UTF-8 rune
// caused by the byte read limit, normalizes line endings, and then truncates
// the result to a small UI-friendly preview.
func createConflictTextPreview(previewSampleBytes []byte) string {
	// Empty data needs no preview. A NUL byte is treated as a strong signal
	// that the sample is binary rather than readable text.
	if len(previewSampleBytes) == 0 || bytes.IndexByte(previewSampleBytes, 0) >= 0 {
		return ""
	}

	// LimitReader may stop in the middle of a multi-byte UTF-8 character.
	// Remove at most three trailing bytes so an otherwise valid text sample
	// is not rejected just because the read boundary split one rune.
	for trimmedTrailingByteCount := 0; trimmedTrailingByteCount < 3 && !utf8.Valid(previewSampleBytes); trimmedTrailingByteCount++ {
		previewSampleBytes = previewSampleBytes[:len(previewSampleBytes)-1]
	}

	// If the sample is still invalid after trimming the possible partial rune,
	// treat it as non-text data rather than displaying corrupted characters.
	if !utf8.Valid(previewSampleBytes) {
		return ""
	}

	// Standardize Windows CRLF endings before splitting so line counting behaves the same
	// regardless of the platform where the file was created.
	normalizedSettingValue := strings.ReplaceAll(string(previewSampleBytes), "\r\n", "\n")
	bufferedTextLines := strings.Split(normalizedSettingValue, "\n")

	// Keep only the first few lines so conflict previews do not dominate the UI.
	if len(bufferedTextLines) > previewMaxLines {
		bufferedTextLines = bufferedTextLines[:previewMaxLines]
	}

	// Truncate by Unicode rune count rather than byte count so multi-byte
	// characters are never cut in the middle of their UTF-8 representation.
	for previewLineIndex, currentTextLine := range bufferedTextLines {
		if previewTextRunes := []rune(currentTextLine); len(previewTextRunes) > previewLineChars {
			bufferedTextLines[previewLineIndex] = string(previewTextRunes[:previewLineChars]) + "…"
		}
	}

	// Remove only trailing newline characters from the assembled preview while
	// preserving any meaningful spacing inside the selected lines.
	return strings.TrimRight(strings.Join(bufferedTextLines, "\n"), "\n")
}
