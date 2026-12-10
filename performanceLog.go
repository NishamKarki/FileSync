// Author: Santosh Tripathee
//
// Thread-safe CSV telemetry writers for outgoing syncs, verified incoming
// transfers, and conflict detection latency measurements used by Sync Insights.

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

// receiveMetricsFilename names the CSV log storing verified incoming transfers.
const receiveMetricsFilename = "receive_metrics.csv"

// SyncMetrics aggregates timing, payload volume, metadata overhead, CPU cost,
// and outcome status for a single outgoing synchronization run.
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

var (
	// performanceLogMutex serializes concurrent CSV appends across goroutines.
	performanceLogMutex sync.Mutex

	// syncMetricsHeader defines the column schema for sync_metrics.csv.
	syncMetricsHeader = []string{
		"time", "file", "mode", "file_size_bytes", "chunk_size_bytes",
		"total_chunks", "chunks_sent", "chunk_bytes_sent", "metadata_bytes", "total_bytes_sent", "bytes_saved_percent",
		"prepare_ms", "transfer_ms", "total_ms", "cpu_ms", "chunk_storage_bytes", "outcome",
	}

	// receiveMetricsHeader defines the column schema for receive_metrics.csv.
	receiveMetricsHeader = []string{
		"time", "file", "mode", "file_size_bytes", "chunk_size_bytes",
		"total_chunks", "chunks_received", "bytes_received",
	}

	// conflictMetricsHeader defines the column schema for conflict_metrics.csv.
	conflictMetricsHeader = []string{"time", "file", "file_size_bytes", "decision", "detection_ms"}
)

// performanceLogFolder resolves the sibling Performance Logs directory outside
// Synced Files so telemetry CSVs are never watched as user content.
func (syncAppHost *App) performanceLogFolder() string {
	return filepath.Join(filepath.Dir(syncAppHost.syncFolderPath), "Performance Logs")
}

// formatElapsedMilliseconds formats a duration as fractional milliseconds with
// three decimal digits for uniform CSV reporting.
func formatElapsedMilliseconds(spanDuration time.Duration) string {
	return strconv.FormatFloat(float64(spanDuration.Microseconds())/1000, 'f', 3, 64)
}

// metadataSizeBytes measures the serialized JSON byte size of metaPayload so
// network overhead is included in bandwidth-savings calculations.
func metadataSizeBytes(metaPayload network.FileMetadata) int64 {
	encodedJsonBytes, marshalJsonErr := json.Marshal(metaPayload)
	if marshalJsonErr != nil {
		return 0
	}
	return int64(len(encodedJsonBytes))
}

// folderSizeBytes sums the byte sizes of regular files under rootDirPath on a
// best-effort basis to track local chunk cache disk consumption.
func folderSizeBytes(rootDirPath string) int64 {
	var summedDiskBytes int64
	// Walk the directory tree and skip unreadable or directory entries.
	_ = filepath.WalkDir(rootDirPath, func(_ string, walkEntryItem os.DirEntry, walkStepErr error) error {
		if walkStepErr != nil || walkEntryItem.IsDir() {
			return nil
		}
		if entryStatInfo, infoReadErr := walkEntryItem.Info(); infoReadErr == nil {
			summedDiskBytes += entryStatInfo.Size()
		}
		return nil
	})
	return summedDiskBytes
}

// appendCSVRow writes headerColumns if targetCsvPath does not yet exist, then
// appends recordFields atomically under performanceLogMutex.
func appendCSVRow(targetCsvPath string, headerColumns []string, recordFields []string) error {
	performanceLogMutex.Lock()
	defer performanceLogMutex.Unlock()

	// Ensure the Performance Logs directory exists before inspecting the CSV.
	if dirEnsureErr := os.MkdirAll(filepath.Dir(targetCsvPath), 0755); dirEnsureErr != nil {
		return dirEnsureErr
	}

	// Detect new files so the CSV schema header is emitted only once.
	_, csvStatErr := os.Stat(targetCsvPath)
	needsHeaderRow := os.IsNotExist(csvStatErr)
	if csvStatErr != nil && !needsHeaderRow {
		return csvStatErr
	}

	// Open for append-only writes so historical telemetry stays intact.
	csvFileHandle, csvOpenErr := os.OpenFile(targetCsvPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0644)
	if csvOpenErr != nil {
		return csvOpenErr
	}
	defer csvFileHandle.Close()

	csvRecordWriter := csv.NewWriter(csvFileHandle)
	if needsHeaderRow {
		if headerWriteErr := csvRecordWriter.Write(headerColumns); headerWriteErr != nil {
			return headerWriteErr
		}
	}

	// Write the measurement row and flush buffered CSV data to disk.
	if rowWriteErr := csvRecordWriter.Write(recordFields); rowWriteErr != nil {
		return rowWriteErr
	}
	csvRecordWriter.Flush()
	return csvRecordWriter.Error()
}

// logSyncMetrics derives total transmitted bytes and bandwidth savings from
// syncSample and appends the formatted row to sync_metrics.csv.
func (syncAppHost *App) logSyncMetrics(syncSample SyncMetrics) {
	// Count both chunk payloads and metadata JSON in total transmitted bytes.
	combinedSentBytes := syncSample.ChunkBytesSent + syncSample.MetadataBytes
	savedRatioText := ""
	if syncSample.Outcome != "failed" && syncSample.FileSizeBytes > 0 {
		savedFraction := 1 - float64(combinedSentBytes)/float64(syncSample.FileSizeBytes)
		savedRatioText = strconv.FormatFloat(100*savedFraction, 'f', 2, 64)
	}

	// Format all numeric fields into the fixed sync_metrics.csv column layout.
	formattedRowSlice := []string{
		time.Now().Format(time.RFC3339),
		syncSample.FileName,
		syncSample.Mode,
		strconv.FormatInt(syncSample.FileSizeBytes, 10),
		strconv.FormatInt(syncSample.ChunkSizeBytes, 10),
		strconv.Itoa(syncSample.TotalChunks),
		strconv.Itoa(syncSample.ChunksSent),
		strconv.FormatInt(syncSample.ChunkBytesSent, 10),
		strconv.FormatInt(syncSample.MetadataBytes, 10),
		strconv.FormatInt(combinedSentBytes, 10),
		savedRatioText,
		formatElapsedMilliseconds(syncSample.PrepareTime),
		formatElapsedMilliseconds(syncSample.TransferTime),
		formatElapsedMilliseconds(syncSample.PrepareTime + syncSample.TransferTime),
		formatElapsedMilliseconds(syncSample.CPUTime),
		strconv.FormatInt(syncSample.ChunkStorageBytes, 10),
		syncSample.Outcome,
	}

	// Append the completed sync record to sync_metrics.csv.
	targetCsvPath := filepath.Join(syncAppHost.performanceLogFolder(), "sync_metrics.csv")
	if csvAppendErr := appendCSVRow(targetCsvPath, syncMetricsHeader, formattedRowSlice); csvAppendErr != nil {
		fmt.Println("Could not write performance log:", csvAppendErr)
	}
}

// logReceiveMetrics records an accepted incoming transfer to receive_metrics.csv.
// Author: Rabindra Neupane
func (syncAppHost *App) logReceiveMetrics(inboundMeta network.FileMetadata, inboundStats network.ReceivedTransferStats) {
	// Label whole-file transfers distinctly from incremental block syncs.
	transferKindTag := "incremental"
	if inboundStats.WholeFile {
		transferKindTag = "whole-file"
	}

	formattedRowSlice := []string{
		time.Now().Format(time.RFC3339Nano),
		inboundMeta.FileName,
		transferKindTag,
		strconv.FormatInt(inboundMeta.FileSize, 10),
		strconv.FormatInt(inboundMeta.ChunkSize, 10),
		strconv.Itoa(len(inboundMeta.ChunkHashes)),
		strconv.Itoa(inboundStats.ChunksReceived),
		strconv.FormatInt(inboundStats.BytesReceived, 10),
	}

	// Append the receipt row and log a UI warning if persistence fails.
	targetCsvPath := filepath.Join(syncAppHost.performanceLogFolder(), receiveMetricsFilename)
	if csvAppendErr := appendCSVRow(targetCsvPath, receiveMetricsHeader, formattedRowSlice); csvAppendErr != nil {
		syncAppHost.emitSystemLog("warn", "Sync Insights", fmt.Sprintf("Could not record receipt for %s: %v", inboundMeta.FileName, csvAppendErr))
	}
}

// recordSyncPerformance collects final transfer timing, CPU delta, and outcome
// status after an outgoing sync finishes and logs the row to sync_metrics.csv.
func (syncAppHost *App) recordSyncPerformance(
	targetRelPath string,
	usedWholeFile bool,
	sourceFileBytes int64,
	blockByteSize int64,
	totalBlockCount int,
	metaJsonBytes int64,
	prepElapsedSpan time.Duration,
	transferStartStamp time.Time,
	startCpuStamp time.Duration,
	syncOutcomePtr *SyncResult,
	syncStepErr error,
) {
	transferModeTag := "incremental"
	if usedWholeFile {
		transferModeTag = "whole-file"
	}

	// Classify outcome into synced, failed, conflict, or keep-local.
	outcomeLabelTag := "synced"
	sentBlockCount, sentPayloadBytes := 0, int64(0)
	switch {
	case syncStepErr != nil || syncOutcomePtr == nil:
		outcomeLabelTag = "failed"
	case syncOutcomePtr.ConflictFile != "":
		outcomeLabelTag = "conflict"
	case syncOutcomePtr.KeepLocal:
		outcomeLabelTag = "keep-local"
	}

	if syncOutcomePtr != nil {
		sentBlockCount, sentPayloadBytes = syncOutcomePtr.ChunksSent, syncOutcomePtr.ChunkBytesSent
	}

	// Emit the aggregated measurement row to sync_metrics.csv.
	syncAppHost.logSyncMetrics(SyncMetrics{
		FileName:          targetRelPath,
		Mode:              transferModeTag,
		FileSizeBytes:     sourceFileBytes,
		ChunkSizeBytes:    blockByteSize,
		TotalChunks:       totalBlockCount,
		ChunksSent:        sentBlockCount,
		ChunkBytesSent:    sentPayloadBytes,
		MetadataBytes:     metaJsonBytes,
		PrepareTime:       prepElapsedSpan,
		TransferTime:      time.Since(transferStartStamp),
		CPUTime:           processCPUTime() - startCpuStamp,
		ChunkStorageBytes: folderSizeBytes(syncAppHost.chunkStoragePath),
		Outcome:           outcomeLabelTag,
	})
}

// beginConflictTiming captures a start timestamp and returns a completion
// callback that logs conflict decision latency to conflict_metrics.csv.
func (syncAppHost *App) beginConflictTiming(targetRelPath string, sourceFileBytes int64) func(ConflictDecision) {
	checkStartStamp := time.Now()

	return func(finalDecision ConflictDecision) {
		formattedRowSlice := []string{
			time.Now().Format(time.RFC3339),
			targetRelPath,
			strconv.FormatInt(sourceFileBytes, 10),
			string(finalDecision),
			formatElapsedMilliseconds(time.Since(checkStartStamp)),
		}

		// Persist the conflict latency record to conflict_metrics.csv.
		targetCsvPath := filepath.Join(syncAppHost.performanceLogFolder(), "conflict_metrics.csv")
		if csvAppendErr := appendCSVRow(targetCsvPath, conflictMetricsHeader, formattedRowSlice); csvAppendErr != nil {
			fmt.Println("Could not write conflict performance log:", csvAppendErr)
		}
	}
}
