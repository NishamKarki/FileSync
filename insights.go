// Author: Santosh Tripathee
// Sync Insights reads this device's outgoing transfers, verified receipts, and conflict checks.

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
const insightsRowLimit = 500

// SyncMetricRecord is one row of sync_metrics.csv.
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
type ConflictMetricRecord struct {
	Time          string  `json:"time"`
	File          string  `json:"file"`
	FileSizeBytes int64   `json:"fileSizeBytes"`
	Decision      string  `json:"decision"`
	DetectionMs   float64 `json:"detectionMs"`
}

// GetSyncMetrics returns the newest rows of this device's sync log, oldest first.
func (app *App) GetSyncMetrics() ([]SyncMetricRecord, error) {
	logRows, readError := app.readPerformanceLog("sync_metrics.csv")
	if readError != nil {
		return nil, readError
	}
	records := make([]SyncMetricRecord, 0, len(logRows))
	for _, logRow := range logRows {
		records = append(records, SyncMetricRecord{
			Time:              logRow["time"],
			File:              logRow["file"],
			Mode:              logRow["mode"],
			FileSizeBytes:     parseLogInteger(logRow["file_size_bytes"]),
			ChunkSizeBytes:    parseLogInteger(logRow["chunk_size_bytes"]),
			TotalChunks:       parseLogInteger(logRow["total_chunks"]),
			ChunksSent:        parseLogInteger(logRow["chunks_sent"]),
			ChunkBytesSent:    parseLogInteger(logRow["chunk_bytes_sent"]),
			MetadataBytes:     parseLogInteger(logRow["metadata_bytes"]),
			TotalBytesSent:    parseLogInteger(logRow["total_bytes_sent"]),
			PrepareMs:         parseLogNumber(logRow["prepare_ms"]),
			TransferMs:        parseLogNumber(logRow["transfer_ms"]),
			TotalMs:           parseLogNumber(logRow["total_ms"]),
			CPUMs:             parseLogNumber(logRow["cpu_ms"]),
			ChunkStorageBytes: parseLogInteger(logRow["chunk_storage_bytes"]),
			Outcome:           logRow["outcome"],
		})
	}
	return records, nil
}

// Rabindra Neupane
// GetReceiveMetrics returns the newest verified receipts, oldest first.
func (app *App) GetReceiveMetrics() ([]ReceiveMetricRecord, error) {
	// Read the local receipt log and report errors to Sync Insights.
	logRows, readError := app.readPerformanceLog(receiveMetricsFilename)
	if readError != nil {
		return nil, readError
	}

	// Convert each CSV row to the types used by the desktop.
	records := make([]ReceiveMetricRecord, 0, len(logRows))
	for _, logRow := range logRows {
		records = append(records, ReceiveMetricRecord{
			Time:           logRow["time"],
			File:           logRow["file"],
			Mode:           logRow["mode"],
			FileSizeBytes:  parseLogInteger(logRow["file_size_bytes"]),
			ChunkSizeBytes: parseLogInteger(logRow["chunk_size_bytes"]),
			TotalChunks:    parseLogInteger(logRow["total_chunks"]),
			ChunksReceived: parseLogInteger(logRow["chunks_received"]),
			BytesReceived:  parseLogInteger(logRow["bytes_received"]),
		})
	}
	return records, nil
}

// GetConflictMetrics returns the newest rows of this device's conflict log, oldest first.
func (app *App) GetConflictMetrics() ([]ConflictMetricRecord, error) {
	logRows, readError := app.readPerformanceLog("conflict_metrics.csv")
	if readError != nil {
		return nil, readError
	}
	records := make([]ConflictMetricRecord, 0, len(logRows))
	for _, logRow := range logRows {
		records = append(records, ConflictMetricRecord{
			Time:          logRow["time"],
			File:          logRow["file"],
			FileSizeBytes: parseLogInteger(logRow["file_size_bytes"]),
			Decision:      logRow["decision"],
			DetectionMs:   parseLogNumber(logRow["detection_ms"]),
		})
	}
	return records, nil
}

// readPerformanceLog reads one CSV log into rows keyed by the header names.
// A log that doesn't exist yet just means nothing was synced, so it returns no rows.
func (app *App) readPerformanceLog(logFileName string) ([]map[string]string, error) {
	if app.syncFolderPath == "" {
		return []map[string]string{}, nil
	}
	logFilePath := filepath.Join(app.performanceLogFolder(), logFileName)

	// same lock the writers use, so we never read half a row
	performanceLogMutex.Lock()
	defer performanceLogMutex.Unlock()

	logFile, openError := os.Open(logFilePath)
	if errors.Is(openError, os.ErrNotExist) {
		return []map[string]string{}, nil
	}
	if openError != nil {
		return nil, openError
	}
	defer logFile.Close()

	csvReader := csv.NewReader(logFile)
	// older rows may have fewer columns, so don't fail on that
	csvReader.FieldsPerRecord = -1

	headerRow, headerError := csvReader.Read()
	if errors.Is(headerError, io.EOF) {
		return []map[string]string{}, nil
	}
	if headerError != nil {
		return nil, headerError
	}

	logRows := []map[string]string{}
	for {
		csvRow, rowError := csvReader.Read()
		if errors.Is(rowError, io.EOF) {
			break
		}
		if rowError != nil {
			// skip a damaged line instead of hiding the whole log
			continue
		}
		logRow := make(map[string]string, len(headerRow))
		for columnIndex, columnName := range headerRow {
			if columnIndex < len(csvRow) {
				logRow[strings.TrimSpace(columnName)] = strings.TrimSpace(csvRow[columnIndex])
			}
		}
		logRows = append(logRows, logRow)
	}

	// keep only the newest rows
	if len(logRows) > insightsRowLimit {
		logRows = logRows[len(logRows)-insightsRowLimit:]
	}
	return logRows, nil
}

// parseLogInteger reads a whole number from a log cell; an empty or bad cell counts as 0.
func parseLogInteger(cellText string) int64 {
	parsedValue, parseError := strconv.ParseInt(cellText, 10, 64)
	if parseError != nil {
		return 0
	}
	return parsedValue
}

// parseLogNumber reads a decimal number from a log cell; an empty or bad cell counts as 0.
func parseLogNumber(cellText string) float64 {
	parsedValue, parseError := strconv.ParseFloat(cellText, 64)
	if parseError != nil {
		return 0
	}
	return parsedValue
}
