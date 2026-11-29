// Santosh Tripathee
// Performance evaluation for FileSync records synchronization and conflict metrics.
package main

import (
	"FileSyncWails/network"
	"archive/zip"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"time"

	"github.com/wailsapp/wails/v2/pkg/runtime"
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

var conflictMetricsHeader = []string{"time", "file", "file_size_bytes", "decision", "detection_ms"}

// performanceLogFolder returns the runtime metrics folder beside Synced Files.
func (app *App) performanceLogFolder() string {
	return filepath.Join(filepath.Dir(app.syncFolderPath), "Performance Logs")
}

// appendCSVRow safely adds one row and writes the header if the file is new.
func appendCSVRow(logFilePath string, header []string, row []string) error {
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

// metadataSizeBytes measures the encoded FileMetadata sent for a sync.
func metadataSizeBytes(metadata network.FileMetadata) int64 {
	encodedMetadata, encodingError := json.Marshal(metadata)
	if encodingError != nil {
		return 0
	}
	return int64(len(encodedMetadata))
}

// folderSizeBytes adds up the sizes of regular files inside a folder.
func folderSizeBytes(folderPath string) int64 {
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

// ExportPerformanceReport packages the capstone CSV evidence into one portable ZIP report.
func (app *App) ExportPerformanceReport() (string, error) {
	// Check that startup prepared a performance-log location and Wails save dialog context.
	if app.ctx == nil || app.syncFolderPath == "" {
		return "", fmt.Errorf("FileSync is still starting")
	}
	// Ask for a user-controlled destination instead of copying evidence to an arbitrary path.
	reportPath, dialogError := runtime.SaveFileDialog(app.ctx, runtime.SaveDialogOptions{
		Title: "Export FileSync performance report", DefaultFilename: "filesync-performance-report.zip",
		Filters: []runtime.FileFilter{{DisplayName: "ZIP archive", Pattern: "*.zip"}},
	})
	if dialogError != nil {
		return "", dialogError
	}
	if reportPath == "" {
		return "", nil
	}
	// Create a compact archive containing raw evidence and a README for reviewers.
	reportFile, reportOpenError := os.Create(reportPath)
	if reportOpenError != nil {
		return "", reportOpenError
	}
	zipWriter := zip.NewWriter(reportFile)
	completed := false
	// Remove a partial report if an I/O failure interrupts archive generation.
	defer func() {
		if !completed {
			_ = reportFile.Close()
			_ = os.Remove(reportPath)
		}
	}()
	closeReport := func(closeError error) (string, error) {
		writerError := zipWriter.Close()
		fileCloseError := reportFile.Close()
		if closeError != nil {
			return "", closeError
		}
		if writerError != nil {
			return "", writerError
		}
		if fileCloseError != nil {
			return "", fileCloseError
		}
		completed = true
		return reportPath, nil
	}
	// Add each log when present; a project with no transfers still receives an explanatory report.
	for _, reportName := range []string{"sync_metrics.csv", "conflict_metrics.csv"} {
		logData, readError := os.ReadFile(filepath.Join(app.performanceLogFolder(), reportName))
		if os.IsNotExist(readError) {
			continue
		}
		if readError != nil {
			return closeReport(readError)
		}
		entry, entryError := zipWriter.Create(reportName)
		if entryError != nil {
			return closeReport(entryError)
		}
		if _, writeError := entry.Write(logData); writeError != nil {
			return closeReport(writeError)
		}
	}
	readme, readmeError := zipWriter.Create("README.txt")
	if readmeError != nil {
		return closeReport(readmeError)
	}
	_, writeError := readme.Write([]byte("FileSync performance evidence\nGenerated: " + time.Now().Format(time.RFC3339) + "\n\nThe CSV files contain incremental and whole-file transfer measurements plus conflict-detection timing.\n"))
	return closeReport(writeError)
}

// startConflictCheckTimer records how long one conflict decision takes.
func (app *App) startConflictCheckTimer(fileName string, fileSizeBytes int64) func(ConflictDecision) {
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
