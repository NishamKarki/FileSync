// Author: Santosh Tripathee
//
// Metadata and bounded UTF-8 text preview extraction for open conflicts so the
// UI can compare local and incoming file revisions without loading large files.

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
	// previewReadBytes caps how many bytes are inspected for text previews.
	previewReadBytes = 4096

	// previewMaxLines limits the vertical height of conflict previews.
	previewMaxLines = 3

	// previewLineChars bounds each preview line by Unicode rune count.
	previewLineChars = 80
)

// VersionDetails holds size, UTC modification time, availability flag, and a
// short UTF-8 text snippet for one side of a conflict.
type VersionDetails struct {
	SizeBytes  int64  `json:"sizeBytes"`
	ModifiedAt string `json:"modifiedAt"`
	Preview    string `json:"preview"`
	Found      bool   `json:"found"`
}

// ConflictDetails pairs VersionDetails for the local workspace file (Mine)
// and the preserved peer copy (Other).
type ConflictDetails struct {
	Mine  VersionDetails `json:"mine"`
	Other VersionDetails `json:"other"`
}

// GetConflictDetails retrieves file stats and bounded text previews for both
// sides of an unresolved conflict identified by targetRowID.
func (syncAppHost *App) GetConflictDetails(targetRowID int64) (ConflictDetails, error) {
	var detailsResult ConflictDetails
	if syncAppHost.localMetadataDatabase == nil {
		return detailsResult, fmt.Errorf("metadata database is unavailable")
	}

	// Load the open conflict and resolve confined workspace/archive paths.
	openConflictItem, fetchRowErr := GetOpenConflict(syncAppHost.localMetadataDatabase, targetRowID)
	if fetchRowErr != nil {
		return detailsResult, fetchRowErr
	}
	localFilePath, archivedCopyPath, pathResolveErr := syncAppHost.conflictFilePaths(openConflictItem)
	if pathResolveErr != nil {
		return detailsResult, pathResolveErr
	}

	// Populate both sides independently; missing files report Found=false.
	detailsResult.Mine = readVersionDetails(localFilePath)
	detailsResult.Other = readVersionDetails(archivedCopyPath)
	return detailsResult, nil
}

// previewTextFile converts a bounded byte prefix into at most previewMaxLines
// UTF-8 lines, returning an empty string for binary or invalid UTF-8 input.
func previewTextFile(rawPrefixBytes []byte) string {
	// Treat empty buffers and NUL-containing data as binary/non-previewable.
	if len(rawPrefixBytes) == 0 || bytes.IndexByte(rawPrefixBytes, 0) >= 0 {
		return ""
	}

	// Trim up to three trailing bytes in case LimitReader split a multi-byte rune.
	for trimByteStep := 0; trimByteStep < 3 && !utf8.Valid(rawPrefixBytes); trimByteStep++ {
		rawPrefixBytes = rawPrefixBytes[:len(rawPrefixBytes)-1]
	}
	if !utf8.Valid(rawPrefixBytes) {
		return ""
	}

	// Normalize CRLF line endings and cap the total line count for display.
	unixLineText := strings.ReplaceAll(string(rawPrefixBytes), "\r\n", "\n")
	splitLineSlice := strings.Split(unixLineText, "\n")
	if len(splitLineSlice) > previewMaxLines {
		splitLineSlice = splitLineSlice[:previewMaxLines]
	}

	// Truncate overly long lines on rune boundaries to keep the UI compact.
	for lineIdx, lineTextVal := range splitLineSlice {
		if lineRuneSlice := []rune(lineTextVal); len(lineRuneSlice) > previewLineChars {
			splitLineSlice[lineIdx] = string(lineRuneSlice[:previewLineChars]) + "…"
		}
	}
	return strings.TrimRight(strings.Join(splitLineSlice, "\n"), "\n")
}

// readVersionDetails gathers filesystem stat metadata and a bounded preview
// snippet for diskFilePath, returning Found=false when inaccessible.
func readVersionDetails(diskFilePath string) VersionDetails {
	var versionMeta VersionDetails
	diskStatInfo, statCheckErr := os.Stat(diskFilePath)
	if statCheckErr != nil {
		return versionMeta
	}

	// Record size and UTC timestamp before attempting to read preview bytes.
	versionMeta.Found = true
	versionMeta.SizeBytes = diskStatInfo.Size()
	versionMeta.ModifiedAt = diskStatInfo.ModTime().UTC().Format(time.RFC3339)

	// Open read-only and inspect at most previewReadBytes for text rendering.
	diskReadHandle, fileOpenErr := os.Open(diskFilePath)
	if fileOpenErr != nil {
		return versionMeta
	}
	defer diskReadHandle.Close()

	boundedPrefix, _ := io.ReadAll(io.LimitReader(diskReadHandle, previewReadBytes))
	versionMeta.Preview = previewTextFile(boundedPrefix)
	return versionMeta
}
