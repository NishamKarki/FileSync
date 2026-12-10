// Author: Rabindra Neupane
//
// Command-line benchmark aggregator that groups sync_metrics.csv and
// conflict_metrics.csv trials by scenario and emits CSV + Markdown summaries.

package main

import (
	"encoding/csv"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

// scenarioBucketStats accumulates numeric trial samples for one combination
// of file size, edit region, chunk size, and transfer mode.
type scenarioBucketStats struct {
	bucketFileSizeTag string
	bucketEditRegion  string
	bucketBlockBytes  string
	bucketSyncMode    string
	chunkByteSamples  []float64
	metaByteSamples   []float64
	totalByteSamples  []float64
	savedPctSamples   []float64
	chunkRatioSamples []float64
	prepMsSamples     []float64
	transferMsSamples []float64
	totalMsSamples    []float64
	cpuMsSamples      []float64
	cacheByteSamples  []float64
	conflictMsSamples []float64
}

// abortReportCli prints failureErr to stderr and terminates with exit code 1.
func abortReportCli(failureErr error) {
	fmt.Fprintln(os.Stderr, "benchreport:", failureErr)
	os.Exit(1)
}

// parseMetricFloat converts a numeric CSV cell to float64, returning zero for
// blank or malformed legacy cells.
func parseMetricFloat(rawCellStr string) float64 {
	parsedNumVal, _ := strconv.ParseFloat(rawCellStr, 64)
	return parsedNumVal
}

// safeRatioDivide returns numeratorVal / denominatorVal, or zero if denominatorVal is zero.
func safeRatioDivide(numeratorVal, denominatorVal float64) float64 {
	if denominatorVal == 0 {
		return 0
	}
	return numeratorVal / denominatorVal
}

// computeSliceMean returns the arithmetic mean of sampleSlice, or zero if empty.
func computeSliceMean(sampleSlice []float64) float64 {
	if len(sampleSlice) == 0 {
		return 0
	}
	runningSum := 0.0
	for _, sampleVal := range sampleSlice {
		runningSum += sampleVal
	}
	return runningSum / float64(len(sampleSlice))
}

// computeSliceMedian computes the median on a cloned slice so caller order
// remains untouched.
func computeSliceMedian(sampleSlice []float64) float64 {
	if len(sampleSlice) == 0 {
		return 0
	}
	sortedCopy := append([]float64(nil), sampleSlice...)
	sort.Float64s(sortedCopy)
	midSlotIdx := len(sortedCopy) / 2
	if len(sortedCopy)%2 == 0 {
		return (sortedCopy[midSlotIdx-1] + sortedCopy[midSlotIdx]) / 2
	}
	return sortedCopy[midSlotIdx]
}

// formatThreeDecimals formats valFloat with fixed three-decimal precision.
func formatThreeDecimals(valFloat float64) string {
	return strconv.FormatFloat(valFloat, 'f', 3, 64)
}

// buildHeaderIndex maps trimmed CSV header names to zero-based column indices.
func buildHeaderIndex(headerRow []string) map[string]int {
	headerIndexMap := make(map[string]int, len(headerRow))
	for colPosIdx, colTitleStr := range headerRow {
		headerIndexMap[strings.TrimSpace(colTitleStr)] = colPosIdx
	}
	return headerIndexMap
}

// lookupCsvCell fetches a cell by header name or falls back to fallbackColIdx
// for older CSV schemas.
func lookupCsvCell(csvRowFields []string, headerIndexMap map[string]int, colTitleStr string, fallbackColIdx int) string {
	if colPosIdx, hasCol := headerIndexMap[colTitleStr]; hasCol && colPosIdx < len(csvRowFields) {
		return csvRowFields[colPosIdx]
	}
	if fallbackColIdx >= 0 && fallbackColIdx < len(csvRowFields) {
		return csvRowFields[fallbackColIdx]
	}
	return ""
}

// splitScenarioLabel extracts size and edit-location tokens from benchmark
// filenames such as bench_4MB_middle_trial1.bin.
func splitScenarioLabel(fileNameStr, fallbackByteStr string) (string, string) {
	stemParts := strings.Split(strings.TrimSuffix(fileNameStr, filepath.Ext(fileNameStr)), "_")
	if len(stemParts) >= 3 && stemParts[0] == "bench" {
		return stemParts[1], stemParts[2]
	}
	return fallbackByteStr, "unspecified"
}

// fetchOrInitBucket retrieves or allocates the scenarioBucketStats for the
// given scenario key tuple.
func fetchOrInitBucket(bucketMap map[string]*scenarioBucketStats, sizeTag, editRegion, blockBytes, syncMode string) *scenarioBucketStats {
	compositeKey := strings.Join([]string{sizeTag, editRegion, blockBytes, syncMode}, "|")
	if bucketMap[compositeKey] == nil {
		bucketMap[compositeKey] = &scenarioBucketStats{
			bucketFileSizeTag: sizeTag,
			bucketEditRegion:  editRegion,
			bucketBlockBytes:  blockBytes,
			bucketSyncMode:    syncMode,
		}
	}
	return bucketMap[compositeKey]
}

// ingestSyncCsv parses non-failed transfer rows from sync_metrics.csv into bucketMap.
func ingestSyncCsv(csvFilePath string, bucketMap map[string]*scenarioBucketStats) error {
	csvFileHandle, fileOpenErr := os.Open(csvFilePath)
	if fileOpenErr != nil {
		return fileOpenErr
	}
	defer csvFileHandle.Close()

	allCsvRows, csvReadErr := csv.NewReader(csvFileHandle).ReadAll()
	if csvReadErr != nil {
		return csvReadErr
	}
	if len(allCsvRows) < 2 {
		return nil
	}
	headerIndexMap := buildHeaderIndex(allCsvRows[0])

	for _, csvRowFields := range allCsvRows[1:] {
		if len(csvRowFields) < 15 {
			continue
		}
		if lookupCsvCell(csvRowFields, headerIndexMap, "outcome", len(csvRowFields)-1) == "failed" {
			continue
		}

		fileNameStr := lookupCsvCell(csvRowFields, headerIndexMap, "file", 1)
		syncModeStr := lookupCsvCell(csvRowFields, headerIndexMap, "mode", 2)
		declaredBytesStr := lookupCsvCell(csvRowFields, headerIndexMap, "file_size_bytes", 3)
		blockBytesStr := lookupCsvCell(csvRowFields, headerIndexMap, "chunk_size_bytes", 4)
		sizeTag, editRegion := splitScenarioLabel(fileNameStr, declaredBytesStr)

		targetBucket := fetchOrInitBucket(bucketMap, sizeTag, editRegion, blockBytesStr, syncModeStr)
		payloadBytesVal := parseMetricFloat(lookupCsvCell(csvRowFields, headerIndexMap, "chunk_bytes_sent", 7))
		metaBytesVal := parseMetricFloat(lookupCsvCell(csvRowFields, headerIndexMap, "metadata_bytes", -1))
		combinedBytesVal := payloadBytesVal + metaBytesVal
		if rawCombined := lookupCsvCell(csvRowFields, headerIndexMap, "total_bytes_sent", -1); rawCombined != "" {
			combinedBytesVal = parseMetricFloat(rawCombined)
		}

		targetBucket.chunkByteSamples = append(targetBucket.chunkByteSamples, payloadBytesVal)
		targetBucket.metaByteSamples = append(targetBucket.metaByteSamples, metaBytesVal)
		targetBucket.totalByteSamples = append(targetBucket.totalByteSamples, combinedBytesVal)
		targetBucket.savedPctSamples = append(targetBucket.savedPctSamples, parseMetricFloat(lookupCsvCell(csvRowFields, headerIndexMap, "bytes_saved_percent", 8)))
		targetBucket.chunkRatioSamples = append(targetBucket.chunkRatioSamples, safeRatioDivide(
			parseMetricFloat(lookupCsvCell(csvRowFields, headerIndexMap, "chunks_sent", 6)),
			parseMetricFloat(lookupCsvCell(csvRowFields, headerIndexMap, "total_chunks", 5)),
		))
		targetBucket.prepMsSamples = append(targetBucket.prepMsSamples, parseMetricFloat(lookupCsvCell(csvRowFields, headerIndexMap, "prepare_ms", 9)))
		targetBucket.transferMsSamples = append(targetBucket.transferMsSamples, parseMetricFloat(lookupCsvCell(csvRowFields, headerIndexMap, "transfer_ms", 10)))
		targetBucket.totalMsSamples = append(targetBucket.totalMsSamples, parseMetricFloat(lookupCsvCell(csvRowFields, headerIndexMap, "total_ms", 11)))
		targetBucket.cpuMsSamples = append(targetBucket.cpuMsSamples, parseMetricFloat(lookupCsvCell(csvRowFields, headerIndexMap, "cpu_ms", 12)))
		targetBucket.cacheByteSamples = append(targetBucket.cacheByteSamples, parseMetricFloat(lookupCsvCell(csvRowFields, headerIndexMap, "chunk_storage_bytes", 13)))
	}
	return nil
}

// ingestConflictCsv attaches conflict_metrics.csv detection latencies to
// matching scenario buckets.
func ingestConflictCsv(csvFilePath string, bucketMap map[string]*scenarioBucketStats) error {
	csvFileHandle, fileOpenErr := os.Open(csvFilePath)
	if fileOpenErr != nil {
		return fileOpenErr
	}
	defer csvFileHandle.Close()

	allCsvRows, csvReadErr := csv.NewReader(csvFileHandle).ReadAll()
	if csvReadErr != nil {
		return csvReadErr
	}
	for _, csvRowFields := range allCsvRows[1:] {
		if len(csvRowFields) < 5 {
			continue
		}
		sizeTag, editRegion := splitScenarioLabel(csvRowFields[1], csvRowFields[2])
		for _, targetBucket := range bucketMap {
			if targetBucket.bucketFileSizeTag == sizeTag && targetBucket.bucketEditRegion == editRegion {
				targetBucket.conflictMsSamples = append(targetBucket.conflictMsSamples, parseMetricFloat(csvRowFields[4]))
			}
		}
		if len(bucketMap) == 0 {
			for _, syncModeStr := range []string{"incremental", "whole-file"} {
				emptyBucket := fetchOrInitBucket(bucketMap, sizeTag, editRegion, "0", syncModeStr)
				emptyBucket.conflictMsSamples = append(emptyBucket.conflictMsSamples, parseMetricFloat(csvRowFields[4]))
			}
		}
	}
	return nil
}

// collectBenchmarkBuckets loads optional sync and conflict CSV logs from logDirPath.
func collectBenchmarkBuckets(logDirPath string) (map[string]*scenarioBucketStats, error) {
	bucketMap := make(map[string]*scenarioBucketStats)
	if syncErr := ingestSyncCsv(filepath.Join(logDirPath, "sync_metrics.csv"), bucketMap); syncErr != nil && !os.IsNotExist(syncErr) {
		return nil, syncErr
	}
	if conflictErr := ingestConflictCsv(filepath.Join(logDirPath, "conflict_metrics.csv"), bucketMap); conflictErr != nil && !os.IsNotExist(conflictErr) {
		return nil, conflictErr
	}
	return bucketMap, nil
}

// writeSummaryArtifacts renders sorted scenario buckets into benchmark_summary.csv
// and benchmark_summary.md inside logDirPath.
func writeSummaryArtifacts(logDirPath string, bucketMap map[string]*scenarioBucketStats) error {
	if mkdirErr := os.MkdirAll(logDirPath, 0755); mkdirErr != nil {
		return mkdirErr
	}

	sortedBuckets := make([]*scenarioBucketStats, 0, len(bucketMap))
	for _, targetBucket := range bucketMap {
		sortedBuckets = append(sortedBuckets, targetBucket)
	}
	sort.Slice(sortedBuckets, func(leftIdx, rightIdx int) bool {
		leftSortKey := sortedBuckets[leftIdx].bucketFileSizeTag + "|" + sortedBuckets[leftIdx].bucketBlockBytes + "|" + sortedBuckets[leftIdx].bucketEditRegion + "|" + sortedBuckets[leftIdx].bucketSyncMode
		rightSortKey := sortedBuckets[rightIdx].bucketFileSizeTag + "|" + sortedBuckets[rightIdx].bucketBlockBytes + "|" + sortedBuckets[rightIdx].bucketEditRegion + "|" + sortedBuckets[rightIdx].bucketSyncMode
		return leftSortKey < rightSortKey
	})

	csvOutHandle, csvCreateErr := os.Create(filepath.Join(logDirPath, "benchmark_summary.csv"))
	if csvCreateErr != nil {
		return csvCreateErr
	}
	defer csvOutHandle.Close()

	csvOutWriter := csv.NewWriter(csvOutHandle)
	summaryColumns := []string{"file_size", "edit_location", "chunk_size_bytes", "mode", "mean_chunk_bytes_sent", "median_chunk_bytes_sent", "mean_metadata_bytes", "mean_total_bytes_sent", "mean_bytes_saved_percent", "mean_chunks_sent_ratio", "mean_prepare_ms", "mean_transfer_ms", "mean_total_ms", "mean_cpu_ms", "mean_chunk_storage_bytes", "mean_conflict_detection_ms"}
	if headerWriteErr := csvOutWriter.Write(summaryColumns); headerWriteErr != nil {
		return headerWriteErr
	}

	markdownLines := []string{"# FileSync Benchmark Summary", "", "| File size | Edit location | Chunk size | Mode | Mean chunk bytes | Median chunk bytes | Mean metadata bytes | Mean total bytes | Mean saved | Mean chunk ratio | Mean total ms | Mean conflict detection ms |", "|---|---|---:|---|---:|---:|---:|---:|---:|---:|---:|---:|"}
	for _, targetBucket := range sortedBuckets {
		formattedRow := []string{
			targetBucket.bucketFileSizeTag, targetBucket.bucketEditRegion, targetBucket.bucketBlockBytes, targetBucket.bucketSyncMode,
			formatThreeDecimals(computeSliceMean(targetBucket.chunkByteSamples)), formatThreeDecimals(computeSliceMedian(targetBucket.chunkByteSamples)),
			formatThreeDecimals(computeSliceMean(targetBucket.metaByteSamples)), formatThreeDecimals(computeSliceMean(targetBucket.totalByteSamples)),
			formatThreeDecimals(computeSliceMean(targetBucket.savedPctSamples)), formatThreeDecimals(computeSliceMean(targetBucket.chunkRatioSamples)),
			formatThreeDecimals(computeSliceMean(targetBucket.prepMsSamples)), formatThreeDecimals(computeSliceMean(targetBucket.transferMsSamples)),
			formatThreeDecimals(computeSliceMean(targetBucket.totalMsSamples)), formatThreeDecimals(computeSliceMean(targetBucket.cpuMsSamples)),
			formatThreeDecimals(computeSliceMean(targetBucket.cacheByteSamples)), formatThreeDecimals(computeSliceMean(targetBucket.conflictMsSamples)),
		}
		if rowWriteErr := csvOutWriter.Write(formattedRow); rowWriteErr != nil {
			return rowWriteErr
		}
		markdownLines = append(markdownLines, fmt.Sprintf("| %s | %s | %s | %s | %s | %s | %s | %s | %s%% | %s | %s | %s |", targetBucket.bucketFileSizeTag, targetBucket.bucketEditRegion, targetBucket.bucketBlockBytes, targetBucket.bucketSyncMode, formattedRow[4], formattedRow[5], formattedRow[6], formattedRow[7], formattedRow[8], formattedRow[9], formattedRow[12], formattedRow[15]))
	}
	csvOutWriter.Flush()
	if flushErr := csvOutWriter.Error(); flushErr != nil {
		return flushErr
	}
	return os.WriteFile(filepath.Join(logDirPath, "benchmark_summary.md"), []byte(strings.Join(markdownLines, "\n")+"\n"), 0644)
}

// main reads performance logs from FILESYNC_PERFORMANCE_LOG_DIR (or Performance Logs)
// and generates CSV + Markdown benchmark summary artifacts.
func main() {
	logDirPath := os.Getenv("FILESYNC_PERFORMANCE_LOG_DIR")
	if logDirPath == "" {
		logDirPath = "Performance Logs"
	}
	bucketMap, collectErr := collectBenchmarkBuckets(logDirPath)
	if collectErr != nil {
		abortReportCli(collectErr)
	}
	if writeErr := writeSummaryArtifacts(logDirPath, bucketMap); writeErr != nil {
		abortReportCli(writeErr)
	}
}
