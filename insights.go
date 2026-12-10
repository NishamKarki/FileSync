// Author: Santosh Tripathee
//
// Bounded CSV telemetry readers that parse sync, receive, and conflict logs
// into typed records for the Sync Insights dashboard.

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

// insightsRowLimit caps the number of recent CSV rows returned to the UI.
const insightsRowLimit = 500

// SyncMetricRecord models one outgoing synchronization row from sync_metrics.csv.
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

// ReceiveMetricRecord models one verified incoming transfer row from receive_metrics.csv.
// Author: Rabindra Neupane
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

// ConflictMetricRecord models one conflict classification latency row from conflict_metrics.csv.
type ConflictMetricRecord struct {
	Time          string  `json:"time"`
	File          string  `json:"file"`
	FileSizeBytes int64   `json:"fileSizeBytes"`
	Decision      string  `json:"decision"`
	DetectionMs   float64 `json:"detectionMs"`
}

// parseLogInteger parses a base-10 integer CSV cell, defaulting to zero on
// blank or malformed values so legacy rows never break dashboard loading.
func parseLogInteger(rawCellText string) int64 {
	parsedIntVal, intParseErr := strconv.ParseInt(rawCellText, 10, 64)
	if intParseErr != nil {
		return 0
	}
	return parsedIntVal
}

// parseLogNumber parses a floating-point CSV cell, defaulting to zero on
// blank or malformed values.
func parseLogNumber(rawCellText string) float64 {
	parsedFloatVal, floatParseErr := strconv.ParseFloat(rawCellText, 64)
	if floatParseErr != nil {
		return 0
	}
	return parsedFloatVal
}

// readPerformanceLog reads logFileName under Performance Logs into header-keyed
// maps, tolerating missing files, variable column counts, and corrupt lines.
func (syncAppHost *App) readPerformanceLog(logFileName string) ([]map[string]string, error) {
	if syncAppHost.syncFolderPath == "" {
		return []map[string]string{}, nil
	}
	targetCsvPath := filepath.Join(syncAppHost.performanceLogFolder(), logFileName)

	// Serialize with CSV writers so partial lines are never observed.
	performanceLogMutex.Lock()
	defer performanceLogMutex.Unlock()

	csvFileHandle, csvOpenErr := os.Open(targetCsvPath)
	if errors.Is(csvOpenErr, os.ErrNotExist) {
		return []map[string]string{}, nil
	}
	if csvOpenErr != nil {
		return nil, csvOpenErr
	}
	defer csvFileHandle.Close()

	// Allow variable column counts across schema versions and parse the header.
	csvStreamReader := csv.NewReader(csvFileHandle)
	csvStreamReader.FieldsPerRecord = -1
	headerNameList, headerReadErr := csvStreamReader.Read()
	if errors.Is(headerReadErr, io.EOF) {
		return []map[string]string{}, nil
	}
	if headerReadErr != nil {
		return nil, headerReadErr
	}

	// Read each record, skipping malformed rows rather than failing the log.
	parsedRowMaps := []map[string]string{}
	for {
		rawFieldSlice, rowReadErr := csvStreamReader.Read()
		if errors.Is(rowReadErr, io.EOF) {
			break
		}
		if rowReadErr != nil {
			continue
		}

		// Map present columns by trimmed header name.
		keyedRowMap := make(map[string]string, len(headerNameList))
		for colPosIdx, colHeaderName := range headerNameList {
			if colPosIdx < len(rawFieldSlice) {
				keyedRowMap[strings.TrimSpace(colHeaderName)] = strings.TrimSpace(rawFieldSlice[colPosIdx])
			}
		}
		parsedRowMaps = append(parsedRowMaps, keyedRowMap)
	}

	// Retain only the trailing insightsRowLimit rows in chronological order.
	if len(parsedRowMaps) > insightsRowLimit {
		parsedRowMaps = parsedRowMaps[len(parsedRowMaps)-insightsRowLimit:]
	}
	return parsedRowMaps, nil
}

// GetSyncMetrics returns up to insightsRowLimit recent outgoing sync records.
func (syncAppHost *App) GetSyncMetrics() ([]SyncMetricRecord, error) {
	rawRowMaps, logReadErr := syncAppHost.readPerformanceLog("sync_metrics.csv")
	if logReadErr != nil {
		return nil, logReadErr
	}

	// Convert each header-keyed row into a typed SyncMetricRecord.
	typedSyncList := make([]SyncMetricRecord, 0, len(rawRowMaps))
	for _, rowFieldMap := range rawRowMaps {
		typedSyncList = append(typedSyncList, SyncMetricRecord{
			Time:              rowFieldMap["time"],
			File:              rowFieldMap["file"],
			Mode:              rowFieldMap["mode"],
			FileSizeBytes:     parseLogInteger(rowFieldMap["file_size_bytes"]),
			ChunkSizeBytes:    parseLogInteger(rowFieldMap["chunk_size_bytes"]),
			TotalChunks:       parseLogInteger(rowFieldMap["total_chunks"]),
			ChunksSent:        parseLogInteger(rowFieldMap["chunks_sent"]),
			ChunkBytesSent:    parseLogInteger(rowFieldMap["chunk_bytes_sent"]),
			MetadataBytes:     parseLogInteger(rowFieldMap["metadata_bytes"]),
			TotalBytesSent:    parseLogInteger(rowFieldMap["total_bytes_sent"]),
			PrepareMs:         parseLogNumber(rowFieldMap["prepare_ms"]),
			TransferMs:        parseLogNumber(rowFieldMap["transfer_ms"]),
			TotalMs:           parseLogNumber(rowFieldMap["total_ms"]),
			CPUMs:             parseLogNumber(rowFieldMap["cpu_ms"]),
			ChunkStorageBytes: parseLogInteger(rowFieldMap["chunk_storage_bytes"]),
			Outcome:           rowFieldMap["outcome"],
		})
	}
	return typedSyncList, nil
}

// GetReceiveMetrics returns up to insightsRowLimit recent incoming transfer records.
// Author: Rabindra Neupane
func (syncAppHost *App) GetReceiveMetrics() ([]ReceiveMetricRecord, error) {
	rawRowMaps, logReadErr := syncAppHost.readPerformanceLog(receiveMetricsFilename)
	if logReadErr != nil {
		return nil, logReadErr
	}

	// Convert each CSV row into a typed ReceiveMetricRecord.
	typedReceiveList := make([]ReceiveMetricRecord, 0, len(rawRowMaps))
	for _, rowFieldMap := range rawRowMaps {
		typedReceiveList = append(typedReceiveList, ReceiveMetricRecord{
			Time:           rowFieldMap["time"],
			File:           rowFieldMap["file"],
			Mode:           rowFieldMap["mode"],
			FileSizeBytes:  parseLogInteger(rowFieldMap["file_size_bytes"]),
			ChunkSizeBytes: parseLogInteger(rowFieldMap["chunk_size_bytes"]),
			TotalChunks:    parseLogInteger(rowFieldMap["total_chunks"]),
			ChunksReceived: parseLogInteger(rowFieldMap["chunks_received"]),
			BytesReceived:  parseLogInteger(rowFieldMap["bytes_received"]),
		})
	}
	return typedReceiveList, nil
}

// GetConflictMetrics returns up to insightsRowLimit recent conflict check records.
func (syncAppHost *App) GetConflictMetrics() ([]ConflictMetricRecord, error) {
	rawRowMaps, logReadErr := syncAppHost.readPerformanceLog("conflict_metrics.csv")
	if logReadErr != nil {
		return nil, logReadErr
	}

	// Convert each CSV row into a typed ConflictMetricRecord.
	typedConflictList := make([]ConflictMetricRecord, 0, len(rawRowMaps))
	for _, rowFieldMap := range rawRowMaps {
		typedConflictList = append(typedConflictList, ConflictMetricRecord{
			Time:          rowFieldMap["time"],
			File:          rowFieldMap["file"],
			FileSizeBytes: parseLogInteger(rowFieldMap["file_size_bytes"]),
			Decision:      rowFieldMap["decision"],
			DetectionMs:   parseLogNumber(rowFieldMap["detection_ms"]),
		})
	}
	return typedConflictList, nil
}
