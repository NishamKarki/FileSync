// Santosh Tripathee
// Performance evaluation for FileSync records synchronization and conflict metrics.
//
// This file collects the measurements used by Sync Insights and project
// evaluation. Outgoing synchronization, verified incoming transfers, and
// conflict-detection timing are written to separate CSV logs so the different
// measurements can be compared without mixing their meanings.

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
func (app *App) performanceLogFolder() string {
	// Keep performance logs beside the watched folder.
	return filepath.Join(filepath.Dir(app.syncFolderPath), "Performance Logs")
}

// appendCSVRow safely adds one row and writes the header if the file is new.
//
// The same helper is used for every performance log so directory creation,
// header initialization, CSV formatting, and concurrent access are handled
// consistently.
func appendCSVRow(logFilePath string, header []string, row []string) error {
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
	isNewLogFile := os.IsNotExist(fileStatError)
	if fileStatError != nil && !isNewLogFile {
		return fileStatError
	}

	// Open in append mode so existing benchmark history is preserved across
	// application runs instead of being replaced.
	logFile, fileOpenError := os.OpenFile(logFilePath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0644)
	if fileOpenError != nil {
		return fileOpenError
	}
	defer logFile.Close()

	csvWriter := csv.NewWriter(logFile)

	// Initialize a newly created CSV with the schema expected by the Insights reader.
	if isNewLogFile {
		if headerWritingError := csvWriter.Write(header); headerWritingError != nil {
			return headerWritingError
		}
	}

	// Append the measurement as one complete CSV record.
	if rowWritingError := csvWriter.Write(row); rowWritingError != nil {
		return rowWritingError
	}

	// csv.Writer buffers output, so Flush and Error are both required before the
	// write can be considered successful.
	csvWriter.Flush()
	return csvWriter.Error()
}

// formatMilliseconds renders a duration with three decimal places.
//
// Durations are stored as text in CSV, so this helper gives all timing metrics
// the same millisecond precision.
func formatMilliseconds(duration time.Duration) string {
	// Convert microseconds to milliseconds while keeping three decimal places.
	return strconv.FormatFloat(float64(duration.Microseconds())/1000, 'f', 3, 64)
}

// logSyncMetrics saves one outgoing sync row to sync_metrics.csv.
//
// The method derives total transmitted bytes and bandwidth savings before
// converting the measurement into the CSV schema used by Sync Insights.
func (app *App) logSyncMetrics(metrics SyncMetrics) {
	// Include metadata overhead in total bytes sent and byte savings.
	// This gives a fairer comparison than counting only chunk payload bytes.
	totalBytesSent := metrics.ChunkBytesSent + metrics.MetadataBytes

	// Savings are meaningful only for a completed/non-failed transfer with a
	// non-zero original file size.
	bytesSavedPercent := ""
	if metrics.Outcome != "failed" && metrics.FileSizeBytes > 0 {
		savedRatio := 1 - float64(totalBytesSent)/float64(metrics.FileSizeBytes)
		bytesSavedPercent = strconv.FormatFloat(100*savedRatio, 'f', 2, 64)
	}

	// Convert every metric to its stable CSV representation.
	row := []string{
		time.Now().Format(time.RFC3339),
		metrics.FileName,
		metrics.Mode,
		strconv.FormatInt(metrics.FileSizeBytes, 10),
		strconv.FormatInt(metrics.ChunkSizeBytes, 10),
		strconv.Itoa(metrics.TotalChunks),
		strconv.Itoa(metrics.ChunksSent),
		strconv.FormatInt(metrics.ChunkBytesSent, 10),
		strconv.FormatInt(metrics.MetadataBytes, 10),
		strconv.FormatInt(totalBytesSent, 10),
		bytesSavedPercent,
		formatMilliseconds(metrics.PrepareTime),
		formatMilliseconds(metrics.TransferTime),
		formatMilliseconds(metrics.PrepareTime + metrics.TransferTime),
		formatMilliseconds(metrics.CPUTime),
		strconv.FormatInt(metrics.ChunkStorageBytes, 10),
		metrics.Outcome,
	}

	// Store outgoing benchmark rows separately from receive and conflict logs.
	logFilePath := filepath.Join(app.performanceLogFolder(), "sync_metrics.csv")
	if logWritingError := appendCSVRow(logFilePath, syncMetricsHeader, row); logWritingError != nil {
		fmt.Println("Could not write performance log:", logWritingError)
	}
}

// Rabindra Neupane
// logReceiveMetrics records one verified and accepted incoming file.
//
// This metric is written only after the receive path has accepted the transfer,
// so it represents data actually received rather than an attempted transmission.
func (app *App) logReceiveMetrics(meta network.FileMetadata, stats network.ReceivedTransferStats) {
	// Record whole-file payloads separately from incremental chunks.
	// This lets Sync Insights compare block-level synchronization with the
	// full-file benchmark path.
	mode := "incremental"
	if stats.WholeFile {
		mode = "whole-file"
	}

	// Keep verified receipt data separate from outgoing benchmarks and conflict checks.
	// FileMetadata provides the expected logical file/chunk information while
	// ReceivedTransferStats records what this receiver actually accepted.
	row := []string{
		time.Now().Format(time.RFC3339Nano),
		meta.FileName,
		mode,
		strconv.FormatInt(meta.FileSize, 10),
		strconv.FormatInt(meta.ChunkSize, 10),
		strconv.Itoa(len(meta.ChunkHashes)),
		strconv.Itoa(stats.ChunksReceived),
		strconv.FormatInt(stats.BytesReceived, 10),
	}

	// Append to the dedicated receive log used by Sync Insights.
	logPath := filepath.Join(app.performanceLogFolder(), receiveMetricsFilename)
	if err := appendCSVRow(logPath, receiveMetricsHeader, row); err != nil {
		app.emitSystemLog("warn", "Sync Insights", fmt.Sprintf("Could not record receipt for %s: %v", meta.FileName, err))
	}
}

// metadataSizeBytes measures the encoded FileMetadata sent for a sync.
//
// Metadata contributes real network overhead, so it is included when FileSync
// calculates total bytes sent and percentage savings.
func metadataSizeBytes(metadata network.FileMetadata) int64 {
	// Encode the metadata to measure its size as it is sent.
	// If encoding unexpectedly fails, return zero rather than preventing the
	// synchronization itself for a benchmarking-only measurement.
	encodedMetadata, encodingError := json.Marshal(metadata)
	if encodingError != nil {
		return 0
	}

	return int64(len(encodedMetadata))
}

// folderSizeBytes adds up the sizes of regular files inside a folder.
//
// Sync performance uses this to report the current disk footprint of FileSync's
// chunk cache after an outgoing synchronization.
func folderSizeBytes(folderPath string) int64 {
	// Add file sizes as the walk visits each entry under the folder.
	var totalBytes int64

	// This is a best-effort diagnostic measurement. Individual unreadable
	// entries are skipped so a storage statistic cannot break synchronization.
	_ = filepath.WalkDir(folderPath, func(_ string, entry os.DirEntry, walkError error) error {
		if walkError != nil || entry.IsDir() {
			return nil
		}

		if fileInfo, infoError := entry.Info(); infoError == nil {
			totalBytes += fileInfo.Size()
		}
		return nil
	})

	return totalBytes
}

// recordSyncPerformance converts an outgoing sync result into a CSV measurement.
//
// This helper is called after a transfer attempt and combines preparation time,
// network time, CPU time, bytes sent, chunk counts, cache storage, and the final
// transfer outcome into one SyncMetrics record.
func (app *App) recordSyncPerformance(fileName string, wholeFile bool, fileSizeBytes int64, chunkSizeBytes int64,
	totalChunks int, metadataBytes int64, prepareTime time.Duration, transferStart time.Time, cpuTimeAtStart time.Duration,
	syncResult *SyncResult, syncError error) {
	// Distinguish the normal incremental block-transfer path from the whole-file
	// benchmark so the two approaches can be compared later.
	syncMode := "incremental"
	if wholeFile {
		syncMode = "whole-file"
	}

	// Assume success unless the result or error state indicates another outcome.
	syncOutcome := "synced"
	chunksSent, chunkBytesSent := 0, int64(0)

	// Record failures and conflicts separately from completed syncs.
	// keep-local is also preserved because no normal remote replacement occurred.
	switch {
	case syncError != nil || syncResult == nil:
		syncOutcome = "failed"
	case syncResult.ConflictFile != "":
		syncOutcome = "conflict"
	case syncResult.KeepLocal:
		syncOutcome = "keep-local"
	}

	// A valid result contains the exact number of blocks and payload bytes that
	// the sender transmitted during this attempt.
	if syncResult != nil {
		chunksSent, chunkBytesSent = syncResult.ChunksSent, syncResult.ChunkBytesSent
	}

	// Capture transfer time and CPU usage at the end of the operation so the CSV
	// row represents the complete measured attempt.
	app.logSyncMetrics(SyncMetrics{
		FileName:          fileName,
		Mode:              syncMode,
		FileSizeBytes:     fileSizeBytes,
		ChunkSizeBytes:    chunkSizeBytes,
		TotalChunks:       totalChunks,
		ChunksSent:        chunksSent,
		ChunkBytesSent:    chunkBytesSent,
		MetadataBytes:     metadataBytes,
		PrepareTime:       prepareTime,
		TransferTime:      time.Since(transferStart),
		CPUTime:           processCPUTime() - cpuTimeAtStart,
		ChunkStorageBytes: folderSizeBytes(app.chunkStoragePath),
		Outcome:           syncOutcome,
	})
}

// startConflictCheckTimer records how long one conflict decision takes.
//
// It returns a closure so the caller can start timing immediately before
// conflict detection and then provide the resulting decision once the check
// finishes, without manually passing timestamps around.
func (app *App) startConflictCheckTimer(fileName string, fileSizeBytes int64) func(ConflictDecision) {
	// Capture the start time before conflict detection begins.
	checkStart := time.Now()

	return func(decision ConflictDecision) {
		// Build the row only after a decision has been reached so detection_ms
		// measures the complete conflict-evaluation interval.
		row := []string{
			time.Now().Format(time.RFC3339),
			fileName,
			strconv.FormatInt(fileSizeBytes, 10),
			string(decision),
			formatMilliseconds(time.Since(checkStart)),
		}

		// Conflict measurements have their own file because their primary metric
		// is decision latency rather than transfer volume.
		logFilePath := filepath.Join(app.performanceLogFolder(), "conflict_metrics.csv")
		if logWritingError := appendCSVRow(logFilePath, conflictMetricsHeader, row); logWritingError != nil {
			fmt.Println("Could not write conflict performance log:", logWritingError)
		}
	}
}
