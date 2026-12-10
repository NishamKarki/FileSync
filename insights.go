// Author: Santosh Tripathee
//
// The Insights view reads performance CSVs and maps named columns to records consumed by the
// frontend.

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
	MetricRecordTimestamp string  `json:"time"`
	SyncedFileName        string  `json:"file"`
	OutgoingTransferMode  string  `json:"mode"`
	FileSizeBytes         int64   `json:"fileSizeBytes"`
	ChunkSizeBytes        int64   `json:"chunkSizeBytes"`
	TotalFileChunks       int64   `json:"totalChunks"`
	SentChunkCount        int64   `json:"chunksSent"`
	ChunkBytesSent        int64   `json:"chunkBytesSent"`
	SentMetadataBytes     int64   `json:"metadataBytes"`
	TotalBytesSent        int64   `json:"totalBytesSent"`
	TransferPreparationMs float64 `json:"prepareMs"`
	NetworkTransferMs     float64 `json:"transferMs"`
	TotalOperationMs      float64 `json:"totalMs"`
	ProcessCPUTimeMs      float64 `json:"cpuMs"`
	ChunkStorageBytes     int64   `json:"chunkStorageBytes"`
	SyncOperationOutcome  string  `json:"outcome"`
}

// Rabindra Neupane
// ReceiveMetricRecord represents one verified received file.
//
// Receive metrics complement the outgoing sync log by recording what this
// device actually accepted from another FileSync peer.
type ReceiveMetricRecord struct {
	MetricRecordTimestamp string `json:"time"`
	ReceivedFileName      string `json:"file"`
	IncomingTransferMode  string `json:"mode"`
	FileSizeBytes         int64  `json:"fileSizeBytes"`
	ChunkSizeBytes        int64  `json:"chunkSizeBytes"`
	TotalFileChunks       int64  `json:"totalChunks"`
	ReceivedChunkCount    int64  `json:"chunksReceived"`
	ReceivedChunkBytes    int64  `json:"bytesReceived"`
}

// ConflictMetricRecord is one row of conflict_metrics.csv.
//
// The record captures how FileSync classified a potential conflict and how long
// the conflict-detection step took for that file.
type ConflictMetricRecord struct {
	MetricRecordTimestamp      string  `json:"time"`
	ConflictingFileName        string  `json:"file"`
	FileSizeBytes              int64   `json:"fileSizeBytes"`
	ConflictResolutionDecision string  `json:"decision"`
	ConflictDetectionMs        float64 `json:"detectionMs"`
}

// GetSyncMetrics reports the newest rows of this device's sync log, oldest first.
//
// CSV values are read as strings first and converted into the numeric types
// expected by the frontend. Invalid or missing numeric cells become zero so an
// older row does not prevent the remaining history from being displayed.
func (fileSyncApp *App) GetSyncMetrics() ([]SyncMetricRecord, error) {
	// Read the bounded set of raw CSV rows using the shared performance-log parser.
	performanceLogRows, fileReadError := fileSyncApp.readPerformanceLog("sync_metrics.csv")
	if fileReadError != nil {
		return nil, fileReadError
	}

	// Translate each header-keyed row into the typed structure exposed through Wails.
	metricRecordList := make([]SyncMetricRecord, 0, len(performanceLogRows))
	for _, performanceLogRow := range performanceLogRows {
		metricRecordList = append(metricRecordList, SyncMetricRecord{
			MetricRecordTimestamp: performanceLogRow["time"],
			SyncedFileName:        performanceLogRow["file"],
			OutgoingTransferMode:  performanceLogRow["mode"],
			FileSizeBytes:         parseLogInteger(performanceLogRow["file_size_bytes"]),
			ChunkSizeBytes:        parseLogInteger(performanceLogRow["chunk_size_bytes"]),
			TotalFileChunks:       parseLogInteger(performanceLogRow["total_chunks"]),
			SentChunkCount:        parseLogInteger(performanceLogRow["chunks_sent"]),
			ChunkBytesSent:        parseLogInteger(performanceLogRow["chunk_bytes_sent"]),
			SentMetadataBytes:     parseLogInteger(performanceLogRow["metadata_bytes"]),
			TotalBytesSent:        parseLogInteger(performanceLogRow["total_bytes_sent"]),
			TransferPreparationMs: parseLogNumber(performanceLogRow["prepare_ms"]),
			NetworkTransferMs:     parseLogNumber(performanceLogRow["transfer_ms"]),
			TotalOperationMs:      parseLogNumber(performanceLogRow["total_ms"]),
			ProcessCPUTimeMs:      parseLogNumber(performanceLogRow["cpu_ms"]),
			ChunkStorageBytes:     parseLogInteger(performanceLogRow["chunk_storage_bytes"]),
			SyncOperationOutcome:  performanceLogRow["outcome"],
		})
	}

	return metricRecordList, nil
}

// Rabindra Neupane
// GetReceiveMetrics reports the newest verified receipts, oldest first.
//
// The receive log shows the amount of data this device actually obtained from
// peers after transfer verification completed.
func (fileSyncApp *App) GetReceiveMetrics() ([]ReceiveMetricRecord, error) {
	// Read the local receipt log and report errors to Sync Insights.
	performanceLogRows, fileReadError := fileSyncApp.readPerformanceLog(receiveMetricsFilename)
	if fileReadError != nil {
		return nil, fileReadError
	}

	// Translate each CSV row to the types used by the desktop. Numeric parsing is tolerant of
	// missing historical columns.
	metricRecordList := make([]ReceiveMetricRecord, 0, len(performanceLogRows))
	for _, performanceLogRow := range performanceLogRows {
		metricRecordList = append(metricRecordList, ReceiveMetricRecord{
			MetricRecordTimestamp: performanceLogRow["time"],
			ReceivedFileName:      performanceLogRow["file"],
			IncomingTransferMode:  performanceLogRow["mode"],
			FileSizeBytes:         parseLogInteger(performanceLogRow["file_size_bytes"]),
			ChunkSizeBytes:        parseLogInteger(performanceLogRow["chunk_size_bytes"]),
			TotalFileChunks:       parseLogInteger(performanceLogRow["total_chunks"]),
			ReceivedChunkCount:    parseLogInteger(performanceLogRow["chunks_received"]),
			ReceivedChunkBytes:    parseLogInteger(performanceLogRow["bytes_received"]),
		})
	}

	return metricRecordList, nil
}

// GetConflictMetrics reports the newest rows of this device's conflict log, oldest first.
//
// PreserveConflictingRevisions metrics are kept separate from transfer metrics because they measure
// decision latency and classification rather than network throughput.
func (fileSyncApp *App) GetConflictMetrics() ([]ConflictMetricRecord, error) {
	// Read the same bounded CSV representation used by the other Insights logs.
	performanceLogRows, fileReadError := fileSyncApp.readPerformanceLog("conflict_metrics.csv")
	if fileReadError != nil {
		return nil, fileReadError
	}

	// Translate the raw string cells into the conflict-specific frontend model.
	metricRecordList := make([]ConflictMetricRecord, 0, len(performanceLogRows))
	for _, performanceLogRow := range performanceLogRows {
		metricRecordList = append(metricRecordList, ConflictMetricRecord{
			MetricRecordTimestamp:      performanceLogRow["time"],
			ConflictingFileName:        performanceLogRow["file"],
			FileSizeBytes:              parseLogInteger(performanceLogRow["file_size_bytes"]),
			ConflictResolutionDecision: performanceLogRow["decision"],
			ConflictDetectionMs:        parseLogNumber(performanceLogRow["detection_ms"]),
		})
	}

	return metricRecordList, nil
}

// readPerformanceLog loads one CSV log into rows keyed by the header names. A log that is missing
// yet just means nothing was synced, so it returns no rows.
//
// The reader accepts rows with fewer columns than the current schema so older
// metric files remain usable after new fields are introduced. Damaged individual
// rows are skipped rather than causing the entire Insights history to fail.
func (fileSyncApp *App) readPerformanceLog(logFileName string) ([]map[string]string, error) {
	// Without the workspace path there is no resolved Performance Logs directory yet.
	if fileSyncApp.syncFolderPath == "" {
		return []map[string]string{}, nil
	}

	// Performance logs are stored in FileSync's managed logging directory.
	logFilePath := filepath.Join(fileSyncApp.performanceLogFolder(), logFileName)

	// same lock the writers use, so we never read half a row
	// Sharing this mutex with the CSV writers prevents the reader from observing
	// a row while another goroutine is still appending it.
	performanceLogMutex.Lock()
	defer performanceLogMutex.Unlock()

	// A missing log is a valid initial state: it simply means this type of event
	// has not been recorded on the device yet.
	performanceLogFile, inputOpenError := os.Open(logFilePath)
	if errors.Is(inputOpenError, os.ErrNotExist) {
		return []map[string]string{}, nil
	}
	if inputOpenError != nil {
		return nil, inputOpenError
	}
	defer performanceLogFile.Close()

	// Decode the CSV using the first row as the field-name source.
	metricCSVReader := csv.NewReader(performanceLogFile)

	// older rows may have fewer columns, so don't fail on that
	// Setting FieldsPerRecord to -1 permits schema evolution between older and
	// newer FileSync log rows.
	metricCSVReader.FieldsPerRecord = -1

	// The header controls the map keys used for every following row.
	csvHeaderRow, csvHeaderError := metricCSVReader.Read()
	if errors.Is(csvHeaderError, io.EOF) {
		return []map[string]string{}, nil
	}
	if csvHeaderError != nil {
		return nil, csvHeaderError
	}

	performanceLogRows := []map[string]string{}

	// Read until EOF, converting every valid row into a header-keyed map.
	for {
		metricCSVRow, csvRowError := metricCSVReader.Read()
		if errors.Is(csvRowError, io.EOF) {
			break
		}

		if csvRowError != nil {
			// skip a damaged line instead of hiding the whole log
			// Metrics are diagnostic data, so preserving the remaining readable
			// history is more useful than failing the complete Insights page.
			continue
		}

		// Translate only columns that are actually present in this row. Missing fields remain
		// absent and later numeric parsing safely interprets them as zero.
		performanceLogRow := make(map[string]string, len(csvHeaderRow))
		for csvColumnIndex, csvColumnName := range csvHeaderRow {
			if csvColumnIndex < len(metricCSVRow) {
				// Trim CSV whitespace so header changes or manually inspected logs
				// do not introduce accidental spaces into frontend values.
				performanceLogRow[strings.TrimSpace(csvColumnName)] = strings.TrimSpace(metricCSVRow[csvColumnIndex])
			}
		}

		// Keep each decoded CSV row as a column-name map so callers can look up the fields they
		// need.
		performanceLogRows = append(performanceLogRows, performanceLogRow)
	}

	// keep only the newest rows
	// Slice from the end because rows remain in chronological file order. The
	// returned subset therefore still runs oldest-to-newest within the retained window.
	if len(performanceLogRows) > insightsRowLimit {
		performanceLogRows = performanceLogRows[len(performanceLogRows)-insightsRowLimit:]
	}

	return performanceLogRows, nil
}

// parseLogInteger loads a whole number from a log cell; an empty or bad cell counts as 0.
//
// Returning zero keeps older or partially populated CSV schemas compatible with
// the typed metric records without spreading parsing error handling throughout
// every Get*Metrics function.
func parseLogInteger(metricCellText string) int64 {
	// Base 10 and 64-bit width cover byte counts, chunk counts, and related metrics.
	parsedColumnValue, valueParsingError := strconv.ParseInt(metricCellText, 10, 64)
	if valueParsingError != nil {
		return 0
	}

	return parsedColumnValue
}

// parseLogNumber loads a decimal number from a log cell; an empty or bad cell counts as 0.
//
// Floating-point parsing is used for timing and CPU measurements because these
// values may include fractional milliseconds.
func parseLogNumber(metricCellText string) float64 {
	parsedColumnValue, valueParsingError := strconv.ParseFloat(metricCellText, 64)
	if valueParsingError != nil {
		return 0
	}

	return parsedColumnValue
}
