package main

import (
	"context"
	"encoding/csv"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"FileSyncWails/network"
	"github.com/wailsapp/wails/v2/pkg/runtime"
)

// BenchmarkComparisonResult compares one controlled incremental edit against a whole-file transfer.
type BenchmarkComparisonResult struct {
	FileName          string  `json:"fileName"`
	IncrementalBytes  int64   `json:"incrementalBytes"`
	WholeFileBytes    int64   `json:"wholeFileBytes"`
	BytesSavedPercent float64 `json:"bytesSavedPercent"`
	IncrementalMS     float64 `json:"incrementalMs"`
	WholeFileMS       float64 `json:"wholeFileMs"`
	ChunksSent        int     `json:"chunksSent"`
	TotalChunks       int     `json:"totalChunks"`
}

// RunGuidedBenchmark creates one deterministic file, edits it in one place, and compares both transfer modes.
func (app *App) RunGuidedBenchmark(address string, fileSizeBytes int64, chunkSizeBytes int, editLocation string) (*BenchmarkComparisonResult, error) {
	// Serialize benchmark scenarios so their temporary chunk-size setting cannot overlap.
	app.benchmarkMutex.Lock()
	defer app.benchmarkMutex.Unlock()
	// Validate the requested controlled scenario before it creates a workspace file.
	if fileSizeBytes < 512 || fileSizeBytes > 64<<20 {
		return nil, fmt.Errorf("benchmark file size must be between 512 bytes and 64 MiB")
	}
	if chunkSizeBytes < 1024 || chunkSizeBytes > 16<<20 {
		return nil, fmt.Errorf("benchmark chunk size must be between 1 KiB and 16 MiB")
	}
	editLocation = strings.ToLower(strings.TrimSpace(editLocation))
	if editLocation != "beginning" && editLocation != "middle" && editLocation != "end" {
		return nil, fmt.Errorf("edit location must be beginning, middle, or end")
	}
	if app.deviceRegistry == nil || !app.deviceRegistry.Status().Registered {
		return nil, fmt.Errorf("register this device with a coordinator before running a benchmark")
	}
	// Pause watcher-driven sends so the three measured transfers remain the only benchmark traffic.
	app.autoSyncMutex.Lock()
	previousAutoSyncEnabled := app.autoSyncEnabled
	app.autoSyncEnabled = false
	app.autoSyncMutex.Unlock()
	defer func() {
		// Restore the user's automatic-sync preference after every benchmark exit path.
		app.autoSyncMutex.Lock()
		app.autoSyncEnabled = previousAutoSyncEnabled
		app.autoSyncMutex.Unlock()
	}()
	// Keep the original working chunk size so normal future transfers are unchanged.
	originalChunkSize := app.GetChunkSize()
	if chunkSizeError := app.SetChunkSize(chunkSizeBytes); chunkSizeError != nil {
		return nil, chunkSizeError
	}
	defer app.SetChunkSize(originalChunkSize)

	// Create a unique deterministic binary fixture so the benchmark does not overwrite user files.
	sizeLabel := fmt.Sprintf("%dB", fileSizeBytes)
	if fileSizeBytes%(1024*1024) == 0 {
		sizeLabel = fmt.Sprintf("%dMB", fileSizeBytes/(1024*1024))
	} else if fileSizeBytes%1024 == 0 {
		sizeLabel = fmt.Sprintf("%dKB", fileSizeBytes/1024)
	}
	fileName := fmt.Sprintf("bench_%s_%s_%d.bin", sizeLabel, editLocation, time.Now().UnixNano())
	filePath := filepath.Join(app.syncFolderPath, fileName)
	payload := deterministicBenchmarkPayload(fileSizeBytes)
	if fileWritingError := os.WriteFile(filePath, payload, 0644); fileWritingError != nil {
		return nil, fmt.Errorf("create benchmark fixture: %w", fileWritingError)
	}

	// Establish an identical baseline so the next incremental transfer can identify unchanged chunks.
	if _, baselineError := app.SyncFile(address, fileName); baselineError != nil {
		return nil, fmt.Errorf("baseline benchmark sync: %w", baselineError)
	}
	// Change exactly 512 deterministic bytes at the chosen portion of the file.
	editOffset := benchmarkEditOffset(fileSizeBytes, editLocation)
	for index := int64(0); index < 512; index++ {
		payload[editOffset+index] ^= byte(0xA5 + index%23)
	}
	if fileWritingError := os.WriteFile(filePath, payload, 0644); fileWritingError != nil {
		return nil, fmt.Errorf("apply controlled benchmark edit: %w", fileWritingError)
	}

	// Time and run the incremental path after the controlled edit.
	incrementalStart := time.Now()
	incrementalResult, incrementalError := app.SyncFile(address, fileName)
	incrementalElapsed := time.Since(incrementalStart)
	if incrementalError != nil {
		return nil, fmt.Errorf("incremental benchmark sync: %w", incrementalError)
	}
	if checksumError := app.verifyPeerBenchmarkChecksum(address, fileName); checksumError != nil {
		return nil, fmt.Errorf("verify incremental benchmark: %w", checksumError)
	}

	// Time and run the whole-file comparison against the same verified content.
	wholeFileStart := time.Now()
	wholeFileResult, wholeFileError := app.SendFile(address, fileName)
	wholeFileElapsed := time.Since(wholeFileStart)
	if wholeFileError != nil {
		return nil, fmt.Errorf("whole-file benchmark sync: %w", wholeFileError)
	}
	if checksumError := app.verifyPeerBenchmarkChecksum(address, fileName); checksumError != nil {
		return nil, fmt.Errorf("verify whole-file benchmark: %w", checksumError)
	}

	// Return a concise comparison that the Benchmark Lab can render directly.
	bytesSavedPercent := 0.0
	if wholeFileResult.ChunkBytesSent > 0 {
		bytesSavedPercent = 100 * (1 - float64(incrementalResult.ChunkBytesSent)/float64(wholeFileResult.ChunkBytesSent))
	}
	return &BenchmarkComparisonResult{
		FileName: fileName, IncrementalBytes: incrementalResult.ChunkBytesSent,
		WholeFileBytes: wholeFileResult.ChunkBytesSent, BytesSavedPercent: bytesSavedPercent,
		IncrementalMS: float64(incrementalElapsed.Microseconds()) / 1000,
		WholeFileMS:   float64(wholeFileElapsed.Microseconds()) / 1000,
		ChunksSent:    incrementalResult.ChunksSent, TotalChunks: incrementalResult.TotalChunks,
	}, nil
}

// deterministicBenchmarkPayload creates repeatable fixture bytes without a random-number dependency.
func deterministicBenchmarkPayload(size int64) []byte {
	// Fill each byte from its stable index so every trial begins with identical content.
	payload := make([]byte, size)
	for index := range payload {
		payload[index] = byte((index*31 + 17) % 251)
	}
	return payload
}

// benchmarkEditOffset returns an in-range starting offset for the fixed 512-byte mutation.
func benchmarkEditOffset(fileSizeBytes int64, editLocation string) int64 {
	// Keep the complete edit within the generated fixture for every supported location.
	switch editLocation {
	case "middle":
		return fileSizeBytes/2 - 256
	case "end":
		return fileSizeBytes - 512
	default:
		return 0
	}
}

// verifyPeerBenchmarkChecksum compares the peer's published full-file SHA-256 with the local fixture.
func (app *App) verifyPeerBenchmarkChecksum(address, fileName string) error {
	// Hash the local file after the operation that is being measured.
	localHash, localHashError := HashFileOnDisk(filepath.Join(app.syncFolderPath, fileName))
	if localHashError != nil {
		return localHashError
	}
	// Ask the selected peer for its authoritative current metadata through mTLS.
	requestContext := app.ctx
	if requestContext == nil {
		requestContext = context.Background()
	}
	peerMetadata, peerMetadataError := network.FetchFileMetadata(requestContext, address, fileName, app.deviceRegistry.TransferHTTPClient())
	if peerMetadataError != nil {
		return peerMetadataError
	}
	if peerMetadata.FileHash != localHash {
		return fmt.Errorf("SHA-256 mismatch after transfer")
	}
	return nil
}

// ExportBenchmarkReport writes a grouped CSV and Markdown benchmark summary and optionally exports the Markdown file.
func (app *App) ExportBenchmarkReport() (string, error) {
	// Aggregate the existing immutable sync-metrics ledger into per-scenario rows.
	summaryCSV, summaryMarkdown, summaryError := app.buildBenchmarkSummary()
	if summaryError != nil {
		return "", summaryError
	}
	// Always retain report artifacts beside the source metrics for reproducible evaluation evidence.
	logFolder := app.performanceLogFolder()
	if folderError := os.MkdirAll(logFolder, 0755); folderError != nil {
		return "", folderError
	}
	csvPath := filepath.Join(logFolder, "benchmark_summary.csv")
	markdownPath := filepath.Join(logFolder, "benchmark_summary.md")
	if csvWriteError := os.WriteFile(csvPath, summaryCSV, 0644); csvWriteError != nil {
		return "", csvWriteError
	}
	if markdownWriteError := os.WriteFile(markdownPath, summaryMarkdown, 0644); markdownWriteError != nil {
		return "", markdownWriteError
	}
	// Offer a normal Wails save dialog only when this method is called from the running desktop app.
	if app.ctx != nil {
		exportPath, dialogError := runtime.SaveFileDialog(app.ctx, runtime.SaveDialogOptions{Title: "Export FileSync benchmark report", DefaultDirectory: logFolder, DefaultFilename: "FileSync Benchmark Summary.md"})
		if dialogError != nil {
			return markdownPath, dialogError
		}
		if exportPath != "" {
			if exportWriteError := os.WriteFile(exportPath, summaryMarkdown, 0644); exportWriteError != nil {
				return markdownPath, exportWriteError
			}
			return exportPath, nil
		}
	}
	return markdownPath, nil
}

// buildBenchmarkSummary reads the stable CSV header and produces portable CSV and Markdown output.
func (app *App) buildBenchmarkSummary() ([]byte, []byte, error) {
	// Open sync metrics; an empty data set still produces clear headers for a fresh install.
	metricsPath := filepath.Join(app.performanceLogFolder(), "sync_metrics.csv")
	metricsFile, openError := os.Open(metricsPath)
	if os.IsNotExist(openError) {
		return []byte("file_size,edit_location,chunk_size_bytes,mode,trials,mean_chunk_bytes,median_chunk_bytes,mean_bytes_saved_percent,mean_transfer_ms,mean_conflict_detection_ms\n"), []byte("# FileSync Benchmark Summary\n\nNo completed benchmark data is available yet.\n"), nil
	}
	if openError != nil {
		return nil, nil, openError
	}
	defer metricsFile.Close()
	rows, readError := csv.NewReader(metricsFile).ReadAll()
	if readError != nil {
		return nil, nil, readError
	}
	type summary struct {
		fileSize, editLocation            string
		chunkSize, mode                   string
		bytes, saved, transfer, detection []float64
	}
	groups := make(map[string]*summary)
	if len(rows) > 1 {
		header := make(map[string]int, len(rows[0]))
		for index, value := range rows[0] {
			header[value] = index
		}
		valueAt := func(row []string, key string) string {
			if index, found := header[key]; found && index < len(row) {
				return row[index]
			}
			return ""
		}
		for _, row := range rows[1:] {
			if valueAt(row, "outcome") != "synced" {
				continue
			}
			fileName, mode := valueAt(row, "file"), valueAt(row, "mode")
			if !strings.HasPrefix(fileName, "bench_") || (mode != "incremental" && mode != "whole-file") {
				continue
			}
			fileSize, editLocation, parsed := parseBenchmarkScenario(fileName)
			if !parsed {
				continue
			}
			chunkSize := valueAt(row, "chunk_size_bytes")
			key := strings.Join([]string{fileSize, editLocation, chunkSize, mode}, "|")
			if groups[key] == nil {
				groups[key] = &summary{fileSize: fileSize, editLocation: editLocation, chunkSize: chunkSize, mode: mode}
			}
			groups[key].bytes = append(groups[key].bytes, benchmarkFloat(valueAt(row, "chunk_bytes_sent")))
			groups[key].saved = append(groups[key].saved, benchmarkFloat(valueAt(row, "bytes_saved_percent")))
			groups[key].transfer = append(groups[key].transfer, benchmarkFloat(valueAt(row, "transfer_ms")))
		}
	}
	// Add conflict-detection measurements to every matching benchmark scenario when they exist.
	if conflictFile, conflictOpenError := os.Open(filepath.Join(app.performanceLogFolder(), "conflict_metrics.csv")); conflictOpenError == nil {
		defer conflictFile.Close()
		if conflictRows, conflictReadError := csv.NewReader(conflictFile).ReadAll(); conflictReadError == nil && len(conflictRows) > 1 {
			for _, row := range conflictRows[1:] {
				if len(row) < 5 {
					continue
				}
				fileSize, editLocation, parsed := parseBenchmarkScenario(row[1])
				if !parsed {
					continue
				}
				for _, group := range groups {
					if group.fileSize == fileSize && group.editLocation == editLocation {
						group.detection = append(group.detection, benchmarkFloat(row[4]))
					}
				}
			}
		}
	}
	keys := make([]string, 0, len(groups))
	for key := range groups {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	var csvOutput strings.Builder
	csvOutput.WriteString("file_size,edit_location,chunk_size_bytes,mode,trials,mean_chunk_bytes,median_chunk_bytes,mean_bytes_saved_percent,mean_transfer_ms,mean_conflict_detection_ms\n")
	var markdown strings.Builder
	markdown.WriteString("# FileSync Benchmark Summary\n\n| File size | Edit location | Chunk size | Mode | Trials | Mean chunk bytes | Median chunk bytes | Mean saved | Mean transfer ms | Mean conflict detection ms |\n|---|---|---:|---:|---|---:|---:|---:|---:|---:|\n")
	for _, key := range keys {
		group := groups[key]
		meanBytes, medianBytes := benchmarkMean(group.bytes), benchmarkMedian(group.bytes)
		meanSaved, meanTransfer := benchmarkMean(group.saved), benchmarkMean(group.transfer)
		meanDetection := benchmarkMean(group.detection)
		csvOutput.WriteString(fmt.Sprintf("%s,%s,%s,%s,%d,%.3f,%.3f,%.3f,%.3f,%.3f\n", group.fileSize, group.editLocation, group.chunkSize, group.mode, len(group.bytes), meanBytes, medianBytes, meanSaved, meanTransfer, meanDetection))
		markdown.WriteString(fmt.Sprintf("| %s | %s | %s | %s | %d | %.3f | %.3f | %.3f%% | %.3f | %.3f |\n", group.fileSize, group.editLocation, group.chunkSize, group.mode, len(group.bytes), meanBytes, medianBytes, meanSaved, meanTransfer, meanDetection))
	}
	return []byte(csvOutput.String()), []byte(markdown.String()), nil
}

// parseBenchmarkScenario extracts the size and edit location from a generated benchmark fixture name.
func parseBenchmarkScenario(fileName string) (string, string, bool) {
	// Remove the extension and split the stable bench_<size>_<edit>_<time> format.
	parts := strings.Split(strings.TrimSuffix(fileName, filepath.Ext(fileName)), "_")
	if len(parts) < 4 || parts[0] != "bench" {
		return "", "", false
	}
	return parts[1], parts[2], true
}

// benchmarkFloat converts one optional CSV measurement to a number for report aggregation.
func benchmarkFloat(value string) float64 {
	parsedValue, _ := strconv.ParseFloat(value, 64)
	return parsedValue
}

// benchmarkMean returns a zero-safe average for a measured value set.
func benchmarkMean(values []float64) float64 {
	if len(values) == 0 {
		return 0
	}
	total := 0.0
	for _, value := range values {
		total += value
	}
	return total / float64(len(values))
}

// benchmarkMedian returns the middle value without changing the stored measurement order.
func benchmarkMedian(values []float64) float64 {
	if len(values) == 0 {
		return 0
	}
	sortedValues := append([]float64(nil), values...)
	sort.Float64s(sortedValues)
	middle := len(sortedValues) / 2
	if len(sortedValues)%2 == 0 {
		return (sortedValues[middle-1] + sortedValues[middle]) / 2
	}
	return sortedValues[middle]
}
