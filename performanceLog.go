// Santosh Tripathee
// Performance evaluation for FileSync records synchronization and conflict metrics.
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

var performanceLogMutex sync.Mutex

var syncMetricsHeader = []string{
	"time", "file", "mode", "file_size_bytes", "chunk_size_bytes",
	"total_chunks", "chunks_sent", "chunk_bytes_sent", "metadata_bytes", "total_bytes_sent", "bytes_saved_percent",
	"prepare_ms", "transfer_ms", "total_ms", "cpu_ms", "chunk_storage_bytes", "outcome",
}

const receiveMetricsFilename = "receive_metrics.csv"

var receiveMetricsHeader = []string{
	"time", "file", "mode", "file_size_bytes", "chunk_size_bytes",
	"total_chunks", "chunks_received", "bytes_received",
}

var conflictMetricsHeader = []string{"time", "file", "file_size_bytes", "decision", "detection_ms"}

// performanceLogFolder returns the runtime metrics folder beside Synced Files.
func (app *App) performanceLogFolder() string {
	// Keep performance logs beside the watched folder.
	return filepath.Join(filepath.Dir(app.syncFolderPath), "Performance Logs")
}

// appendCSVRow safely adds one row and writes the header if the file is new.
func appendCSVRow(logFilePath string, header []string, row []string) error {
	// Keep concurrent metric writers from interleaving CSV rows.
	performanceLogMutex.Lock()
	defer performanceLogMutex.Unlock()

	if folderCreationError := os.MkdirAll(filepath.Dir(logFilePath), 0755); folderCreationError != nil {
		return folderCreationError
	}
	_, fileStatError := os.Stat(logFilePath)
	isNewLogFile := os.IsNotExist(fileStatError)
	if fileStatError != nil && !isNewLogFile {
		return fileStatError
	}

	logFile, fileOpenError := os.OpenFile(logFilePath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0644)
	if fileOpenError != nil {
		return fileOpenError
	}
	defer logFile.Close()

	csvWriter := csv.NewWriter(logFile)
	if isNewLogFile {
		if headerWritingError := csvWriter.Write(header); headerWritingError != nil {
			return headerWritingError
		}
	}
	if rowWritingError := csvWriter.Write(row); rowWritingError != nil {
		return rowWritingError
	}
	csvWriter.Flush()
	return csvWriter.Error()
}

// formatMilliseconds renders a duration with three decimal places.
func formatMilliseconds(duration time.Duration) string {
	// Convert microseconds to milliseconds while keeping three decimal places.
	return strconv.FormatFloat(float64(duration.Microseconds())/1000, 'f', 3, 64)
}

// logSyncMetrics saves one outgoing sync row to sync_metrics.csv.
func (app *App) logSyncMetrics(metrics SyncMetrics) {
	// Include metadata overhead in total bytes sent and byte savings.
	totalBytesSent := metrics.ChunkBytesSent + metrics.MetadataBytes
	bytesSavedPercent := ""
	if metrics.Outcome != "failed" && metrics.FileSizeBytes > 0 {
		savedRatio := 1 - float64(totalBytesSent)/float64(metrics.FileSizeBytes)
		bytesSavedPercent = strconv.FormatFloat(100*savedRatio, 'f', 2, 64)
	}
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
	logFilePath := filepath.Join(app.performanceLogFolder(), "sync_metrics.csv")
	if logWritingError := appendCSVRow(logFilePath, syncMetricsHeader, row); logWritingError != nil {
		fmt.Println("Could not write performance log:", logWritingError)
	}
}

// Rabindra Neupane
// logReceiveMetrics records one verified and accepted incoming file.
func (app *App) logReceiveMetrics(meta network.FileMetadata, stats network.ReceivedTransferStats) {
	// Record whole-file payloads separately from incremental chunks.
	mode := "incremental"
	if stats.WholeFile {
		mode = "whole-file"
	}

	// Keep verified receipt data separate from outgoing benchmarks and conflict checks.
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
	logPath := filepath.Join(app.performanceLogFolder(), receiveMetricsFilename)
	if err := appendCSVRow(logPath, receiveMetricsHeader, row); err != nil {
		app.emitSystemLog("warn", "Sync Insights", fmt.Sprintf("Could not record receipt for %s: %v", meta.FileName, err))
	}
}

// metadataSizeBytes measures the encoded FileMetadata sent for a sync.
func metadataSizeBytes(metadata network.FileMetadata) int64 {
	// Encode the metadata to measure its size as it is sent.
	encodedMetadata, encodingError := json.Marshal(metadata)
	if encodingError != nil {
		return 0
	}
	return int64(len(encodedMetadata))
}

// folderSizeBytes adds up the sizes of regular files inside a folder.
func folderSizeBytes(folderPath string) int64 {
	// Add file sizes as the walk visits each entry under the folder.
	var totalBytes int64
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
func (app *App) recordSyncPerformance(fileName string, wholeFile bool, fileSizeBytes int64, chunkSizeBytes int64,
	totalChunks int, metadataBytes int64, prepareTime time.Duration, transferStart time.Time, cpuTimeAtStart time.Duration,
	syncResult *SyncResult, syncError error) {
	syncMode := "incremental"
	if wholeFile {
		syncMode = "whole-file"
	}
	syncOutcome := "synced"
	chunksSent, chunkBytesSent := 0, int64(0)
	// Record failures and conflicts separately from completed syncs.
	switch {
	case syncError != nil || syncResult == nil:
		syncOutcome = "failed"
	case syncResult.ConflictFile != "":
		syncOutcome = "conflict"
	case syncResult.KeepLocal:
		syncOutcome = "keep-local"
	}
	if syncResult != nil {
		chunksSent, chunkBytesSent = syncResult.ChunksSent, syncResult.ChunkBytesSent
	}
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
func (app *App) startConflictCheckTimer(fileName string, fileSizeBytes int64) func(ConflictDecision) {
	// Capture the start time before conflict detection begins.
	checkStart := time.Now()
	return func(decision ConflictDecision) {
		row := []string{
			time.Now().Format(time.RFC3339),
			fileName,
			strconv.FormatInt(fileSizeBytes, 10),
			string(decision),
			formatMilliseconds(time.Since(checkStart)),
		}
		logFilePath := filepath.Join(app.performanceLogFolder(), "conflict_metrics.csv")
		if logWritingError := appendCSVRow(logFilePath, conflictMetricsHeader, row); logWritingError != nil {
			fmt.Println("Could not write conflict performance log:", logWritingError)
		}
	}
}
