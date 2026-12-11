// Santosh Tripathee
//
// Transfer and conflict events are converted into CSV rows for the Insights view and the benchmark
// report command.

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
	SyncedFileName          string `json:"FileName"`
	OutgoingTransferMode    string `json:"Mode"`
	FileSizeBytes           int64
	ChunkSizeBytes          int64
	TotalFileChunks         int `json:"TotalChunks"`
	SentChunkCount          int `json:"ChunksSent"`
	ChunkBytesSent          int64
	SentMetadataBytes       int64         `json:"MetadataBytes"`
	TransferPreparationTime time.Duration `json:"PrepareTime"`
	NetworkTransferTime     time.Duration `json:"TransferTime"`
	ProcessCPUTime          time.Duration `json:"CPUTime"`
	ChunkStorageBytes       int64
	SyncOperationOutcome    string `json:"Outcome"`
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

// PreserveConflictingRevisions evaluation uses a smaller schema because it measures decision type
// and detection latency rather than network throughput.
var conflictMetricsHeader = []string{"time", "file", "file_size_bytes", "decision", "detection_ms"}

// performanceLogFolder returns the runtime metrics folder beside Synced Files.
//
// Keeping logs outside Synced Files prevents FileSync from treating its own
// performance measurements as user files that need chunking and synchronization.
func (fileSyncApp *App) performanceLogFolder() string {
	// Resolve the performance log directory relative to the workspace parent.
	return filepath.Join(filepath.Dir(fileSyncApp.syncFolderPath), "Performance Logs")
}

// appendCSVRow serializes log writes and adds the header when it creates a CSV.
//
// The same helper is used for every performance log so directory creation,
// header initialization, CSV formatting, and concurrent access are handled
// consistently.
func appendCSVRow(logFilePath string, responseHeaderValues []string, currentCSVRow []string) error {
	// Hold the log mutex while appending the row.
	performanceLogMutex.Lock()
	defer performanceLogMutex.Unlock()

	// Set up Performance Logs or any required parent directory before opening the requested CSV
	// file.
	if folderCreationError := os.MkdirAll(filepath.Dir(logFilePath), 0755); folderCreationError != nil {
		return folderCreationError
	}

	// Identify whether the file is new so the CSV header is written exactly once.
	_, fileStatError := os.Stat(logFilePath)
	isNewLogFile := os.IsNotExist(fileStatError)
	if fileStatError != nil && !isNewLogFile {
		return fileStatError
	}

	// Open in append mode so existing benchmark history is preserved across
	// application runs instead of being replaced.
	performanceLogFile, fileOpenError := os.OpenFile(logFilePath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0644)
	if fileOpenError != nil {
		return fileOpenError
	}
	defer performanceLogFile.Close()

	// Apply the CSV writer to quote fields correctly when a value contains a separator or newline.
	metricCSVWriter := csv.NewWriter(performanceLogFile)

	// Set up a newly created CSV with the schema expected by the Insights reader.
	if isNewLogFile {
		if headerWritingError := metricCSVWriter.Write(responseHeaderValues); headerWritingError != nil {
			return headerWritingError
		}
	}

	// Add the measurement as one complete CSV record.
	if rowWritingError := metricCSVWriter.Write(currentCSVRow); rowWritingError != nil {
		return rowWritingError
	}

	// csv.Writer buffers output, so Flush and Error are both required before the
	// write can be considered successful.
	metricCSVWriter.Flush()
	return metricCSVWriter.Error()
}

// formatDurationAsMilliseconds renders a duration with three decimal places.
//
// Durations are stored as text in CSV, so this helper gives all timing metrics
// the same millisecond precision.
func formatDurationAsMilliseconds(operationElapsedDuration time.Duration) string {
	// Convert microseconds to milliseconds while keeping three decimal places.
	return strconv.FormatFloat(float64(operationElapsedDuration.Microseconds())/1000, 'f', 3, 64)
}

// logSyncMetrics records one outgoing sync row to sync_metrics.csv.
//
// The method derives total transmitted bytes and bandwidth savings before
// converting the measurement into the CSV schema used by Sync Insights.
func (fileSyncApp *App) logSyncMetrics(syncPerformanceMetrics SyncMetrics) {
	// Add metadata overhead in total bytes sent and byte savings.
	// This gives a fairer comparison than counting only chunk payload bytes.
	totalBytesSent := syncPerformanceMetrics.ChunkBytesSent + syncPerformanceMetrics.SentMetadataBytes

	// Savings are meaningful only for a completed/non-failed transfer with a
	// non-zero original file size.
	bytesSavedPercent := ""
	if syncPerformanceMetrics.SyncOperationOutcome != "failed" && syncPerformanceMetrics.FileSizeBytes > 0 {
		savedPayloadRatio := 1 - float64(totalBytesSent)/float64(syncPerformanceMetrics.FileSizeBytes)
		bytesSavedPercent = strconv.FormatFloat(100*savedPayloadRatio, 'f', 2, 64)
	}

	// Translate every metric to its stable CSV representation.
	currentCSVRow := []string{
		time.Now().Format(time.RFC3339),
		syncPerformanceMetrics.SyncedFileName,
		syncPerformanceMetrics.OutgoingTransferMode,
		strconv.FormatInt(syncPerformanceMetrics.FileSizeBytes, 10),
		strconv.FormatInt(syncPerformanceMetrics.ChunkSizeBytes, 10),
		strconv.Itoa(syncPerformanceMetrics.TotalFileChunks),
		strconv.Itoa(syncPerformanceMetrics.SentChunkCount),
		strconv.FormatInt(syncPerformanceMetrics.ChunkBytesSent, 10),
		strconv.FormatInt(syncPerformanceMetrics.SentMetadataBytes, 10),
		strconv.FormatInt(totalBytesSent, 10),
		bytesSavedPercent,
		formatDurationAsMilliseconds(syncPerformanceMetrics.TransferPreparationTime),
		formatDurationAsMilliseconds(syncPerformanceMetrics.NetworkTransferTime),
		formatDurationAsMilliseconds(syncPerformanceMetrics.TransferPreparationTime + syncPerformanceMetrics.NetworkTransferTime),
		formatDurationAsMilliseconds(syncPerformanceMetrics.ProcessCPUTime),
		strconv.FormatInt(syncPerformanceMetrics.ChunkStorageBytes, 10),
		syncPerformanceMetrics.SyncOperationOutcome,
	}

	// Record outgoing benchmark rows separately from receive and conflict logs.
	logFilePath := filepath.Join(fileSyncApp.performanceLogFolder(), "sync_metrics.csv")
	if logWritingError := appendCSVRow(logFilePath, syncMetricsHeader, currentCSVRow); logWritingError != nil {
		fmt.Println("Could not write performance log:", logWritingError)
	}
}

// Rabindra Neupane
// logReceiveMetrics stores one verified and accepted received file.
//
// This metric is written only after the receive path has accepted the transfer,
// so it represents data actually received rather than an attempted transmission.
func (fileSyncApp *App) logReceiveMetrics(proposedFileMetadata network.FileMetadata, receivedTransferStats network.ReceivedTransferStats) {
	// Log whole-file payloads separately from incremental chunks. This lets Sync Insights compare
	// block-level synchronization with the full-file benchmark path.
	requestedTransferMode := "incremental"
	if receivedTransferStats.UsedWholeFileTransfer {
		requestedTransferMode = "whole-file"
	}

	// Keep verified receipt data separate from outgoing benchmarks and conflict checks.
	// FileMetadata provides the expected logical file/chunk information while
	// ReceivedTransferStats records what this receiver actually accepted.
	currentCSVRow := []string{
		time.Now().Format(time.RFC3339Nano),
		proposedFileMetadata.RelativeFileName,
		requestedTransferMode,
		strconv.FormatInt(proposedFileMetadata.FileContentSize, 10),
		strconv.FormatInt(proposedFileMetadata.FixedChunkSize, 10),
		strconv.Itoa(len(proposedFileMetadata.OrderedChunkDigests)),
		strconv.Itoa(receivedTransferStats.ReceivedChunkCount),
		strconv.FormatInt(receivedTransferStats.ReceivedPayloadBytes, 10),
	}

	// Add to the dedicated receive log used by Sync Insights.
	performanceLogPath := filepath.Join(fileSyncApp.performanceLogFolder(), receiveMetricsFilename)
	if currentOperationError := appendCSVRow(performanceLogPath, receiveMetricsHeader, currentCSVRow); currentOperationError != nil {
		fileSyncApp.emitSystemLog("warn", "Sync Insights", fmt.Sprintf("Could not record receipt for %s: %v", proposedFileMetadata.RelativeFileName, currentOperationError))
	}
}

// metadataSizeBytes measures the encoded FileMetadata sent for a sync.
//
// Metadata contributes real network overhead, so it is included when FileSync
// calculates total bytes sent and percentage savings.
func metadataSizeBytes(transferFileMetadata network.FileMetadata) int64 {
	// Measure the metadata using its serialized byte count.
	// If encoding unexpectedly fails, return zero rather than preventing the
	// synchronization itself for a benchmarking-only measurement.
	encodedFileMetadata, jsonEncodingError := json.Marshal(transferFileMetadata)
	if jsonEncodingError != nil {
		return 0
	}

	return int64(len(encodedFileMetadata))
}

// folderSizeBytes counts the storage bytes of the regular files in the directory tree.
//
// Sync performance uses this to report the current disk footprint of FileSync's
// chunk cache after an outgoing synchronization.
func folderSizeBytes(workspaceFolderPath string) int64 {
	// Add file sizes as the walk visits each entry under the folder.
	var totalContentBytes int64

	// This is a best-effort diagnostic measurement. Individual unreadable
	// entries are skipped so a storage statistic cannot break synchronization.
	_ = filepath.WalkDir(workspaceFolderPath, func(_ string, currentDirectoryEntry os.DirEntry, workspaceWalkError error) error {
		if workspaceWalkError != nil || currentDirectoryEntry.IsDir() {
			return nil
		}

		if currentFileInfo, entryInfoError := currentDirectoryEntry.Info(); entryInfoError == nil {
			totalContentBytes += currentFileInfo.Size()
		}
		return nil
	})

	return totalContentBytes
}

// recordSyncPerformance writes one benchmark row for the outgoing synchronization attempt.
//
// This helper is called after a transfer attempt and combines preparation time,
// network time, CPU time, bytes sent, chunk counts, cache storage, and the final
// transfer outcome into one SyncMetrics record.
func (fileSyncApp *App) recordSyncPerformance(workspaceFileName string, usedWholeFileTransfer bool, fileSizeBytes int64, chunkSizeBytes int64,
	totalChunkCount int, transferMetadataBytes int64, filePreparationTime time.Duration, networkTransferStart time.Time, cpuTimeAtStart time.Duration,
	fileSyncResult *SyncResult, syncOperationError error) {
	// Record whether the run used chunk negotiation or the whole-file
	// benchmark so the two approaches can be compared later.
	fileSyncMode := "incremental"
	if usedWholeFileTransfer {
		fileSyncMode = "whole-file"
	}

	// Assume success unless the result or error state indicates another outcome.
	fileSyncOutcome := "synced"
	sentChunkCount, chunkBytesSent := 0, int64(0)

	// Log failures and conflicts separately from completed syncs. keep-local is also preserved
	// because no normal remote replacement occurred.
	switch {
	case syncOperationError != nil || fileSyncResult == nil:
		fileSyncOutcome = "failed"
	case fileSyncResult.SavedConflictFile != "":
		fileSyncOutcome = "conflict"
	case fileSyncResult.KeptLocalRevision:
		fileSyncOutcome = "keep-local"
	}

	// A valid result contains the exact number of blocks and payload bytes that
	// the sender transmitted during this attempt.
	if fileSyncResult != nil {
		sentChunkCount, chunkBytesSent = fileSyncResult.SentChunkCount, fileSyncResult.ChunkBytesSent
	}

	// Capture transfer time and CPU usage at the end of the operation so the CSV
	// row represents the complete measured attempt.
	fileSyncApp.logSyncMetrics(SyncMetrics{
		SyncedFileName:          workspaceFileName,
		OutgoingTransferMode:    fileSyncMode,
		FileSizeBytes:           fileSizeBytes,
		ChunkSizeBytes:          chunkSizeBytes,
		TotalFileChunks:         totalChunkCount,
		SentChunkCount:          sentChunkCount,
		ChunkBytesSent:          chunkBytesSent,
		SentMetadataBytes:       transferMetadataBytes,
		TransferPreparationTime: filePreparationTime,
		NetworkTransferTime:     time.Since(networkTransferStart),
		ProcessCPUTime:          processCPUTime() - cpuTimeAtStart,
		ChunkStorageBytes:       folderSizeBytes(fileSyncApp.chunkStoragePath),
		SyncOperationOutcome:    fileSyncOutcome,
	})
}

// startConflictCheckTimer maps how long one conflict decision takes.
//
// It reports a closure to let the caller start timing immediately before conflict detection and
// then provide the resulting decision once the check finishes, without manually passing timestamps
// around.
func (fileSyncApp *App) startConflictCheckTimer(workspaceFileName string, fileSizeBytes int64) func(ConflictDecision) {
	// Start the benchmark timer before evaluating the version digests.
	integrityCheckStartTime := time.Now()

	return func(fileConflictDecision ConflictDecision) {
		// Build the row only after a decision has been reached so detection_ms measures the
		// complete conflict-evaluation interval.
		currentCSVRow := []string{
			time.Now().Format(time.RFC3339),
			workspaceFileName,
			strconv.FormatInt(fileSizeBytes, 10),
			string(fileConflictDecision),
			formatDurationAsMilliseconds(time.Since(integrityCheckStartTime)),
		}

		// PreserveConflictingRevisions measurements have their own file because their primary metric
		// is decision latency rather than transfer volume.
		logFilePath := filepath.Join(fileSyncApp.performanceLogFolder(), "conflict_metrics.csv")
		if logWritingError := appendCSVRow(logFilePath, conflictMetricsHeader, currentCSVRow); logWritingError != nil {
			fmt.Println("Could not write conflict performance log:", logWritingError)
		}
	}
}
