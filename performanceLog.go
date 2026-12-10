// Author: Santosh Tripathee

// FileSync records measurements from sync, receive, and conflict handling for later analysis.
// The CSV output preserves the distinction between chunk payload and transfer metadata.

package main

import (
	"FileSyncWails/network"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"time"
)

// SyncMetrics describes one outgoing synchronization measurement.
//
// The structure keeps network volume, timing, CPU usage, chunk-storage cost,
// and the final result together so one completed sync attempt can be written as
// a single row in sync_metrics.csv.
type SyncMetrics struct {
	FileName          string
	Mode              string
	FileSizeBytes     int64
	ChunkSizeBytes    int64
	TotalChunks       int
	ChunksSent        int
	ChunkBytesSent    int64
	MetadataBytes     int64
	PrepareTime       time.Duration
	TransferTime      time.Duration
	CPUTime           time.Duration
	ChunkStorageBytes int64
	Outcome           string
}

// Protect all performance CSV files with one mutex.
//
// Sync, receive, and conflict metrics may be written from different goroutines.
// Serializing the writes prevents two CSV rows from being interleaved or a
// reader from observing a partially written row.
var performanceLogMutex sync.Mutex

// Column order for outgoing synchronization measurements.
//
// Keeping the header in one shared slice ensures new files and appended rows use
// the same schema expected by Sync Insights.
var syncMetricsHeader = []string{
	"time", "file", "mode", "file_size_bytes", "chunk_size_bytes",
	"total_chunks", "chunks_sent", "chunk_bytes_sent", "metadata_bytes", "total_bytes_sent", "bytes_saved_percent",
	"prepare_ms", "transfer_ms", "total_ms", "cpu_ms", "chunk_storage_bytes", "outcome",
}

// Incoming verified transfers are kept in their own log instead of being mixed
// with sender-side benchmark results.
const receiveMetricsFilename = "receive_metrics.csv"

// Column order for verified incoming transfer measurements.
var receiveMetricsHeader = []string{
	"time", "file", "mode", "file_size_bytes", "chunk_size_bytes",
	"total_chunks", "chunks_received", "bytes_received",
}

// Conflict evaluation uses a smaller schema because it measures decision type
// and detection latency rather than network throughput.
var conflictMetricsHeader = []string{"time", "file", "file_size_bytes", "decision", "detection_ms"}

// performanceLogFolder returns the runtime metrics folder beside Synced Files.
//
// Keeping logs outside Synced Files prevents FileSync from treating its own
// performance measurements as user files that need chunking and synchronization.
func (fileSyncApplication *App) performanceLogFolder() string {
	// Keep performance logs beside the watched folder.
	return filepath.Join(filepath.Dir(fileSyncApplication.syncFolderPath), "Performance Logs")
}

// appendCSVRow safely adds one row and writes the header if the file is new.
//
// The same helper is used for every performance log so directory creation,
// header initialization, CSV formatting, and concurrent access are handled
// consistently.
func appendCSVRow(logFilePath string, csvRowHeader []string, currentDataRow []string) error {
	// Keep concurrent metric writers from interleaving CSV rows.
	performanceLogMutex.Lock()
	defer performanceLogMutex.Unlock()

	// Create Performance Logs or any required parent directory before opening
	// the requested CSV file.
	if folderCreationError := os.MkdirAll(filepath.Dir(logFilePath), 0755); folderCreationError != nil {
		return folderCreationError
	}

	// Determine whether the file is new so the CSV header is written exactly once.
	_, fileStatError := os.Stat(logFilePath)
	isLogFile := os.IsNotExist(fileStatError)
	if fileStatError != nil && !isLogFile {
		return fileStatError
	}

	// Open in append mode so existing benchmark history is preserved across
	// application runs instead of being replaced.
	activeLogFile, fileOpenError := os.OpenFile(logFilePath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0644)
	if fileOpenError != nil {
		return fileOpenError
	}
	defer activeLogFile.Close()

	activeCSVWriter := csv.NewWriter(activeLogFile)

	// Initialize a newly created CSV with the schema expected by the Insights reader.
	if isLogFile {
		if headerWritingError := activeCSVWriter.Write(csvRowHeader); headerWritingError != nil {
			return headerWritingError
		}
	}

	// Append the measurement as one complete CSV record.
	if rowWritingError := activeCSVWriter.Write(currentDataRow); rowWritingError != nil {
		return rowWritingError
	}

	// csv.Writer buffers output, so Flush and Error are both required before the
	// write can be considered successful.
	activeCSVWriter.Flush()
	return activeCSVWriter.Error()
}

// formatElapsedMilliseconds renders a duration with three decimal places.
//
// Durations are stored as text in CSV, so this helper gives all timing metrics
// the same millisecond precision.
func formatElapsedMilliseconds(elapsedMillisecondsDuration time.Duration) string {
	// Convert microseconds to milliseconds while keeping three decimal places.
	return strconv.FormatFloat(float64(elapsedMillisecondsDuration.Microseconds())/1000, 'f', 3, 64)
}

// logSyncMetrics saves one outgoing sync row to sync_metrics.csv.
//
// The method derives total transmitted bytes and bandwidth savings before
// converting the measurement into the CSV schema used by Sync Insights.
func (fileSyncApplication *App) logSyncMetrics(syncMetricsMetrics SyncMetrics) {
	// Include metadata overhead in total bytes sent and byte savings.
	// This gives a fairer comparison than counting only chunk payload bytes.
	totalBytesSent := syncMetricsMetrics.ChunkBytesSent + syncMetricsMetrics.MetadataBytes

	// Savings are meaningful only for a completed/non-failed transfer with a
	// non-zero original file size.
	bytesSavedPercent := ""
	if syncMetricsMetrics.Outcome != "failed" && syncMetricsMetrics.FileSizeBytes > 0 {
		activeSavedRatio := 1 - float64(totalBytesSent)/float64(syncMetricsMetrics.FileSizeBytes)
		bytesSavedPercent = strconv.FormatFloat(100*activeSavedRatio, 'f', 2, 64)
	}

	// Convert every metric to its stable CSV representation.
	currentDataRow := []string{
		time.Now().Format(time.RFC3339),
		syncMetricsMetrics.FileName,
		syncMetricsMetrics.Mode,
		strconv.FormatInt(syncMetricsMetrics.FileSizeBytes, 10),
		strconv.FormatInt(syncMetricsMetrics.ChunkSizeBytes, 10),
		strconv.Itoa(syncMetricsMetrics.TotalChunks),
		strconv.Itoa(syncMetricsMetrics.ChunksSent),
		strconv.FormatInt(syncMetricsMetrics.ChunkBytesSent, 10),
		strconv.FormatInt(syncMetricsMetrics.MetadataBytes, 10),
		strconv.FormatInt(totalBytesSent, 10),
		bytesSavedPercent,
		formatElapsedMilliseconds(syncMetricsMetrics.PrepareTime),
		formatElapsedMilliseconds(syncMetricsMetrics.TransferTime),
		formatElapsedMilliseconds(syncMetricsMetrics.PrepareTime + syncMetricsMetrics.TransferTime),
		formatElapsedMilliseconds(syncMetricsMetrics.CPUTime),
		strconv.FormatInt(syncMetricsMetrics.ChunkStorageBytes, 10),
		syncMetricsMetrics.Outcome,
	}

	// Store outgoing benchmark rows separately from receive and conflict logs.
	logFilePath := filepath.Join(fileSyncApplication.performanceLogFolder(), "sync_metrics.csv")
	if logWritingError := appendCSVRow(logFilePath, syncMetricsHeader, currentDataRow); logWritingError != nil {
		fmt.Println("Could not write performance log:", logWritingError)
	}
}

// Rabindra Neupane
// logReceiveMetrics records one verified and accepted incoming file.
//
// This metric is written only after the receive path has accepted the transfer,
// so it represents data actually received rather than an attempted transmission.
func (fileSyncApplication *App) logReceiveMetrics(receiveMetricsMeta network.FileMetadata, receiveMetricsStats network.ReceivedTransferStats) {
	// Record whole-file payloads separately from incremental chunks.
	// This lets Sync Insights compare block-level synchronization with the
	// full-file benchmark path.
	currentTransferMode := "incremental"
	if receiveMetricsStats.WholeFile {
		currentTransferMode = "whole-file"
	}

	// Keep verified receipt data separate from outgoing benchmarks and conflict checks.
	// FileMetadata provides the expected logical file/chunk information while
	// ReceivedTransferStats records what this receiver actually accepted.
	currentDataRow := []string{
		time.Now().Format(time.RFC3339Nano),
		receiveMetricsMeta.FileName,
		currentTransferMode,
		strconv.FormatInt(receiveMetricsMeta.FileSize, 10),
		strconv.FormatInt(receiveMetricsMeta.ChunkSize, 10),
		strconv.Itoa(len(receiveMetricsMeta.ChunkHashes)),
		strconv.Itoa(receiveMetricsStats.ChunksReceived),
		strconv.FormatInt(receiveMetricsStats.BytesReceived, 10),
	}

	// Append to the dedicated receive log used by Sync Insights.
	activeLogPath := filepath.Join(fileSyncApplication.performanceLogFolder(), receiveMetricsFilename)
	if appendCSVError := appendCSVRow(activeLogPath, receiveMetricsHeader, currentDataRow); appendCSVError != nil {
		fileSyncApplication.emitSystemLog("warn", "Sync Insights", fmt.Sprintf("Could not record receipt for %s: %v", receiveMetricsMeta.FileName, appendCSVError))
	}
}

// metadataSizeBytes measures the encoded FileMetadata sent for a sync.
//
// Metadata contributes real network overhead, so it is included when FileSync
// calculates total bytes sent and percentage savings.
func metadataSizeBytes(sizeBytesMetadata network.FileMetadata) int64 {
	// Encode the metadata to measure its size as it is sent.
	// If encoding unexpectedly fails, return zero rather than preventing the
	// synchronization itself for a benchmarking-only measurement.
	activeEncodedMetadata, jsonEncodingError := json.Marshal(sizeBytesMetadata)
	if jsonEncodingError != nil {
		return 0
	}

	return int64(len(activeEncodedMetadata))
}

// folderSizeBytes adds up the sizes of regular files inside a folder.
//
// Sync performance uses this to report the current disk footprint of FileSync's
// chunk cache after an outgoing synchronization.
func folderSizeBytes(activeFolderPath string) int64 {
	// Add file sizes as the walk visits each entry under the folder.
	var totalFileBytes int64

	// This is a best-effort diagnostic measurement. Individual unreadable
	// entries are skipped so a storage statistic cannot break synchronization.
	_ = filepath.WalkDir(activeFolderPath, func(_ string, currentListEntry os.DirEntry, activeWalkError error) error {
		if activeWalkError != nil || currentListEntry.IsDir() {
			return nil
		}

		if activeFileInfo, operationInfoError := currentListEntry.Info(); operationInfoError == nil {
			totalFileBytes += activeFileInfo.Size()
		}
		return nil
	})

	return totalFileBytes
}

// recordSyncPerformance converts an outgoing sync result into a CSV measurement.
//
// This helper is called after a transfer attempt and combines preparation time,
// network time, CPU time, bytes sent, chunk counts, cache storage, and the final
// transfer outcome into one SyncMetrics record.
func (fileSyncApplication *App) recordSyncPerformance(workspaceFileName string, activeWholeFile bool, fileSizeBytes int64, chunkSizeBytes int64,
	activeTotalChunks int, activeMetadataBytes int64, activePrepareTime time.Duration, activeTransferStart time.Time, initialCPUTime time.Duration,
	outgoingSyncResult *SyncResult, outgoingSyncError error) {
	// Distinguish the normal incremental block-transfer path from the whole-file
	// benchmark so the two approaches can be compared later.
	activeSyncMode := "incremental"
	if activeWholeFile {
		activeSyncMode = "whole-file"
	}

	// Assume success unless the result or error state indicates another outcome.
	activeSyncOutcome := "synced"
	activeChunksSent, chunkBytesSent := 0, int64(0)

	// Record failures and conflicts separately from completed syncs.
	// keep-local is also preserved because no normal remote replacement occurred.
	switch {
	case outgoingSyncError != nil || outgoingSyncResult == nil:
		activeSyncOutcome = "failed"
	case outgoingSyncResult.ConflictFile != "":
		activeSyncOutcome = "conflict"
	case outgoingSyncResult.KeepLocal:
		activeSyncOutcome = "keep-local"
	}

	// A valid result contains the exact number of blocks and payload bytes that
	// the sender transmitted during this attempt.
	if outgoingSyncResult != nil {
		activeChunksSent, chunkBytesSent = outgoingSyncResult.ChunksSent, outgoingSyncResult.ChunkBytesSent
	}

	// Capture transfer time and CPU usage at the end of the operation so the CSV
	// row represents the complete measured attempt.
	fileSyncApplication.logSyncMetrics(SyncMetrics{
		FileName:          workspaceFileName,
		Mode:              activeSyncMode,
		FileSizeBytes:     fileSizeBytes,
		ChunkSizeBytes:    chunkSizeBytes,
		TotalChunks:       activeTotalChunks,
		ChunksSent:        activeChunksSent,
		ChunkBytesSent:    chunkBytesSent,
		MetadataBytes:     activeMetadataBytes,
		PrepareTime:       activePrepareTime,
		TransferTime:      time.Since(activeTransferStart),
		CPUTime:           processCPUTime() - initialCPUTime,
		ChunkStorageBytes: folderSizeBytes(fileSyncApplication.chunkStoragePath),
		Outcome:           activeSyncOutcome,
	})
}

// beginConflictTiming records how long one conflict decision takes.
//
// It returns a closure so the caller can start timing immediately before
// conflict detection and then provide the resulting decision once the check
// finishes, without manually passing timestamps around.
func (fileSyncApplication *App) beginConflictTiming(workspaceFileName string, fileSizeBytes int64) func(ConflictDecision) {
	// Capture the start time before conflict detection begins.
	activeCheckStart := time.Now()

	return func(conflictTimingDecision ConflictDecision) {
		// Build the row only after a decision has been reached so detection_ms
		// measures the complete conflict-evaluation interval.
		currentDataRow := []string{
			time.Now().Format(time.RFC3339),
			workspaceFileName,
			strconv.FormatInt(fileSizeBytes, 10),
			string(conflictTimingDecision),
			formatElapsedMilliseconds(time.Since(activeCheckStart)),
		}

		// Conflict measurements have their own file because their primary metric
		// is decision latency rather than transfer volume.
		logFilePath := filepath.Join(fileSyncApplication.performanceLogFolder(), "conflict_metrics.csv")
		if logWritingError := appendCSVRow(logFilePath, conflictMetricsHeader, currentDataRow); logWritingError != nil {
			fmt.Println("Could not write conflict performance log:", logWritingError)
		}
	}
}
