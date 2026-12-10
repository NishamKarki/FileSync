// Author: Santosh Tripathee

// The workspace reads transfer and conflict history from the locally saved CSV logs.
// The Wails calls return recent measurements for the Sync Insights view.

package main

import (
	"encoding/csv"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// Only the newest rows are sent to the page, so a long log stays fast.
//
// Keeping a bounded history prevents the Insights page from spending increasing
// amounts of time parsing and transferring CSV data as the log grows over time.
const insightsRowLimit = 500

// SyncMetricRecord is one row of sync_metrics.csv.
//
// These fields describe an outgoing synchronization attempt, including how much
// data was prepared and transferred, how long the different phases took, and
// how much chunk storage was involved.
type SyncMetricRecord struct {
	Time              string  `json:"time"`
	File              string  `json:"file"`
	Mode              string  `json:"mode"`
	FileSizeBytes     int64   `json:"fileSizeBytes"`
	ChunkSizeBytes    int64   `json:"chunkSizeBytes"`
	TotalChunks       int64   `json:"totalChunks"`
	ChunksSent        int64   `json:"chunksSent"`
	ChunkBytesSent    int64   `json:"chunkBytesSent"`
	MetadataBytes     int64   `json:"metadataBytes"`
	TotalBytesSent    int64   `json:"totalBytesSent"`
	PrepareMs         float64 `json:"prepareMs"`
	TransferMs        float64 `json:"transferMs"`
	TotalMs           float64 `json:"totalMs"`
	CPUMs             float64 `json:"cpuMs"`
	ChunkStorageBytes int64   `json:"chunkStorageBytes"`
	Outcome           string  `json:"outcome"`
}

// Rabindra Neupane
// ReceiveMetricRecord describes one verified incoming file.
//
// Receive metrics complement the outgoing sync log by recording what this
// device actually accepted from another FileSync peer.
type ReceiveMetricRecord struct {
	Time           string `json:"time"`
	File           string `json:"file"`
	Mode           string `json:"mode"`
	FileSizeBytes  int64  `json:"fileSizeBytes"`
	ChunkSizeBytes int64  `json:"chunkSizeBytes"`
	TotalChunks    int64  `json:"totalChunks"`
	ChunksReceived int64  `json:"chunksReceived"`
	BytesReceived  int64  `json:"bytesReceived"`
}

// ConflictMetricRecord is one row of conflict_metrics.csv.
//
// The record captures how FileSync classified a potential conflict and how long
// the conflict-detection step took for that file.
type ConflictMetricRecord struct {
	Time          string  `json:"time"`
	File          string  `json:"file"`
	FileSizeBytes int64   `json:"fileSizeBytes"`
	Decision      string  `json:"decision"`
	DetectionMs   float64 `json:"detectionMs"`
}

// GetSyncMetrics returns the newest rows of this device's sync log, oldest first.
//
// CSV values are read as strings first and converted into the numeric types
// expected by the frontend. Invalid or missing numeric cells become zero so an
// older row does not prevent the remaining history from being displayed.
func (fileSyncApplication *App) GetSyncMetrics() ([]SyncMetricRecord, error) {
	// Read the bounded set of raw CSV rows using the shared performance-log parser.
	activeLogRows, readPerformanceError := fileSyncApplication.readPerformanceLog("sync_metrics.csv")
	if readPerformanceError != nil {
		return nil, readPerformanceError
	}

	// Convert each header-keyed row into the typed structure exposed through Wails.
	syncMetricsRecords := make([]SyncMetricRecord, 0, len(activeLogRows))
	for _, activeLogRow := range activeLogRows {
		syncMetricsRecords = append(syncMetricsRecords, SyncMetricRecord{
			Time:              activeLogRow["time"],
			File:              activeLogRow["file"],
			Mode:              activeLogRow["mode"],
			FileSizeBytes:     parseLogInteger(activeLogRow["file_size_bytes"]),
			ChunkSizeBytes:    parseLogInteger(activeLogRow["chunk_size_bytes"]),
			TotalChunks:       parseLogInteger(activeLogRow["total_chunks"]),
			ChunksSent:        parseLogInteger(activeLogRow["chunks_sent"]),
			ChunkBytesSent:    parseLogInteger(activeLogRow["chunk_bytes_sent"]),
			MetadataBytes:     parseLogInteger(activeLogRow["metadata_bytes"]),
			TotalBytesSent:    parseLogInteger(activeLogRow["total_bytes_sent"]),
			PrepareMs:         parseLogNumber(activeLogRow["prepare_ms"]),
			TransferMs:        parseLogNumber(activeLogRow["transfer_ms"]),
			TotalMs:           parseLogNumber(activeLogRow["total_ms"]),
			CPUMs:             parseLogNumber(activeLogRow["cpu_ms"]),
			ChunkStorageBytes: parseLogInteger(activeLogRow["chunk_storage_bytes"]),
			Outcome:           activeLogRow["outcome"],
		})
	}

	return syncMetricsRecords, nil
}

// Rabindra Neupane
// GetReceiveMetrics returns the newest verified receipts, oldest first.
//
// The receive log shows the amount of data this device actually obtained from
// peers after transfer verification completed.
func (fileSyncApplication *App) GetReceiveMetrics() ([]ReceiveMetricRecord, error) {
	// Read the local receipt log and report errors to Sync Insights.
	activeLogRows, readPerformanceError := fileSyncApplication.readPerformanceLog(receiveMetricsFilename)
	if readPerformanceError != nil {
		return nil, readPerformanceError
	}

	// Convert each CSV row to the types used by the desktop.
	// Numeric parsing is tolerant of missing historical columns.
	receiveMetricsRecords := make([]ReceiveMetricRecord, 0, len(activeLogRows))
	for _, activeLogRow := range activeLogRows {
		receiveMetricsRecords = append(receiveMetricsRecords, ReceiveMetricRecord{
			Time:           activeLogRow["time"],
			File:           activeLogRow["file"],
			Mode:           activeLogRow["mode"],
			FileSizeBytes:  parseLogInteger(activeLogRow["file_size_bytes"]),
			ChunkSizeBytes: parseLogInteger(activeLogRow["chunk_size_bytes"]),
			TotalChunks:    parseLogInteger(activeLogRow["total_chunks"]),
			ChunksReceived: parseLogInteger(activeLogRow["chunks_received"]),
			BytesReceived:  parseLogInteger(activeLogRow["bytes_received"]),
		})
	}

	return receiveMetricsRecords, nil
}

// GetConflictMetrics returns the newest rows of this device's conflict log, oldest first.
//
// Conflict metrics are kept separate from transfer metrics because they measure
// decision latency and classification rather than network throughput.
func (fileSyncApplication *App) GetConflictMetrics() ([]ConflictMetricRecord, error) {
	// Read the same bounded CSV representation used by the other Insights logs.
	activeLogRows, readPerformanceError := fileSyncApplication.readPerformanceLog("conflict_metrics.csv")
	if readPerformanceError != nil {
		return nil, readPerformanceError
	}

	// Convert the raw string cells into the conflict-specific frontend model.
	conflictMetricsRecords := make([]ConflictMetricRecord, 0, len(activeLogRows))
	for _, activeLogRow := range activeLogRows {
		conflictMetricsRecords = append(conflictMetricsRecords, ConflictMetricRecord{
			Time:          activeLogRow["time"],
			File:          activeLogRow["file"],
			FileSizeBytes: parseLogInteger(activeLogRow["file_size_bytes"]),
			Decision:      activeLogRow["decision"],
			DetectionMs:   parseLogNumber(activeLogRow["detection_ms"]),
		})
	}

	return conflictMetricsRecords, nil
}

// readPerformanceLog reads one CSV log into rows keyed by the header names.
// A log that doesn't exist yet just means nothing was synced, so it returns no rows.
//
// The reader accepts rows with fewer columns than the current schema so older
// metric files remain usable after new fields are introduced. Damaged individual
// rows are skipped rather than causing the entire Insights history to fail.
func (fileSyncApplication *App) readPerformanceLog(logFileName string) ([]map[string]string, error) {
	// Without the workspace path there is no resolved Performance Logs directory yet.
	if fileSyncApplication.syncFolderPath == "" {
		return []map[string]string{}, nil
	}

	// Performance logs are stored in FileSync's managed logging directory.
	logFilePath := filepath.Join(fileSyncApplication.performanceLogFolder(), logFileName)

	// same lock the writers use, so we never read half a row
	// Sharing this mutex with the CSV writers prevents the reader from observing
	// a row while another goroutine is still appending it.
	performanceLogMutex.Lock()
	defer performanceLogMutex.Unlock()

	// A missing log is a valid initial state: it simply means this type of event
	// has not been recorded on the device yet.
	activeLogFile, operationOpenError := os.Open(logFilePath)
	if errors.Is(operationOpenError, os.ErrNotExist) {
		return []map[string]string{}, nil
	}
	if operationOpenError != nil {
		return nil, operationOpenError
	}
	defer activeLogFile.Close()

	// Parse the CSV using the first row as the field-name source.
	activeCSVReader := csv.NewReader(activeLogFile)

	// older rows may have fewer columns, so don't fail on that
	// Setting FieldsPerRecord to -1 permits schema evolution between older and
	// newer FileSync log rows.
	activeCSVReader.FieldsPerRecord = -1

	// The header controls the map keys used for every following row.
	activeHeaderRow, operationReadError := activeCSVReader.Read()
	if errors.Is(operationReadError, io.EOF) {
		return []map[string]string{}, nil
	}
	if operationReadError != nil {
		return nil, operationReadError
	}

	activeLogRows := []map[string]string{}

	// Read until EOF, converting every valid row into a header-keyed map.
	for {
		activeCSVRow, activeRowError := activeCSVReader.Read()
		if errors.Is(activeRowError, io.EOF) {
			break
		}

		if activeRowError != nil {
			// skip a damaged line instead of hiding the whole log
			// Metrics are diagnostic data, so preserving the remaining readable
			// history is more useful than failing the complete Insights page.
			continue
		}

		// Map only columns that are actually present in this row. Missing fields
		// remain absent and later numeric parsing safely interprets them as zero.
		activeLogRow := make(map[string]string, len(activeHeaderRow))
		for activeColumnIndex, activeColumnName := range activeHeaderRow {
			if activeColumnIndex < len(activeCSVRow) {
				// Trim CSV whitespace so header changes or manually inspected logs
				// do not introduce accidental spaces into frontend values.
				activeLogRow[strings.TrimSpace(activeColumnName)] = strings.TrimSpace(activeCSVRow[activeColumnIndex])
			}
		}

		activeLogRows = append(activeLogRows, activeLogRow)
	}

	// keep only the newest rows
	// Slice from the end because rows remain in chronological file order. The
	// returned subset therefore still runs oldest-to-newest within the retained window.
	if len(activeLogRows) > insightsRowLimit {
		activeLogRows = activeLogRows[len(activeLogRows)-insightsRowLimit:]
	}

	return activeLogRows, nil
}

// parseLogInteger reads a whole number from a log cell; an empty or bad cell counts as 0.
//
// Returning zero keeps older or partially populated CSV schemas compatible with
// the typed metric records without spreading parsing error handling throughout
// every Get*Metrics function.
func parseLogInteger(activeCellText string) int64 {
	// Base 10 and 64-bit width cover byte counts, chunk counts, and related metrics.
	activeParsedValue, integerParseError := strconv.ParseInt(activeCellText, 10, 64)
	if integerParseError != nil {
		return 0
	}

	return activeParsedValue
}

// parseLogNumber reads a decimal number from a log cell; an empty or bad cell counts as 0.
//
// Floating-point parsing is used for timing and CPU measurements because these
// values may include fractional milliseconds.
func parseLogNumber(activeCellText string) float64 {
	activeParsedValue, parseFloatError := strconv.ParseFloat(activeCellText, 64)
	if parseFloatError != nil {
		return 0
	}

	return activeParsedValue
}
