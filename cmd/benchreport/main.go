// Author: Rabindra Neupane
// Command benchreport summarizes FileSync transfer and conflict CSV measurements.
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

// groupSummary collects benchmark measurements for one file size, edit place, chunk size, and mode.
type groupSummary struct {
	fileSize, editLocation, chunkSize, mode                       string
	chunkBytes, metadataBytes, totalBytesSent, savings            []float64
	chunkRatio, prepare, transfer, total, cpu, storage, detection []float64
}

// main reads benchmark CSV logs and writes the summary reports.
func main() {
	// Read the log directory override before using the usual folder.
	logDirectory := os.Getenv("FILESYNC_PERFORMANCE_LOG_DIR")
	if logDirectory == "" {
		logDirectory = "Performance Logs"
	}
	summaries, loadingError := loadSummaries(logDirectory)
	if loadingError != nil {
		fail(loadingError)
	}
	if writingError := writeSummaries(logDirectory, summaries); writingError != nil {
		fail(writingError)
	}
}

// fail prints the error to stderr and exits with a failure code.
func fail(failureError error) {
	// Print the error to standard error before exiting.
	fmt.Fprintln(os.Stderr, "benchreport:", failureError)
	os.Exit(1)
}

// loadSummaries reads sync and conflict CSV logs into grouped benchmark buckets.
func loadSummaries(logDirectory string) (map[string]*groupSummary, error) {
	// Collect the sync and conflict metrics in the same scenario map.
	summaries := make(map[string]*groupSummary)
	if syncReadError := readSyncMetrics(filepath.Join(logDirectory, "sync_metrics.csv"), summaries); syncReadError != nil && !os.IsNotExist(syncReadError) {
		return nil, syncReadError
	}
	if conflictReadError := readConflictMetrics(filepath.Join(logDirectory, "conflict_metrics.csv"), summaries); conflictReadError != nil && !os.IsNotExist(conflictReadError) {
		return nil, conflictReadError
	}
	return summaries, nil
}

// mapHeaderIndexes maps CSV column names so old and new log formats both parse cleanly.
func mapHeaderIndexes(headerRow []string) map[string]int {
	columnIndexes := make(map[string]int, len(headerRow))
	// Index CSV headers so the reader can find named columns.
	for columnIndex, columnName := range headerRow {
		columnIndexes[strings.TrimSpace(columnName)] = columnIndex
	}
	return columnIndexes
}

// columnValue reads the named column or falls back to its legacy position.
func columnValue(row []string, columnIndexes map[string]int, columnName string, fallbackIndex int) string {
	// Prefer a named field when the CSV provides one at a valid position.
	if columnIndex, found := columnIndexes[columnName]; found && columnIndex < len(row) {
		return row[columnIndex]
	}
	if fallbackIndex >= 0 && fallbackIndex < len(row) {
		return row[fallbackIndex]
	}
	return ""
}

// readSyncMetrics parses completed transfer rows from sync_metrics.csv.
func readSyncMetrics(csvPath string, summaries map[string]*groupSummary) error {
	csvFile, fileOpenError := os.Open(csvPath)
	if fileOpenError != nil {
		return fileOpenError
	}
	defer csvFile.Close()

	rows, csvReadError := csv.NewReader(csvFile).ReadAll()
	if csvReadError != nil {
		return csvReadError
	}
	if len(rows) < 2 {
		return nil
	}
	columnIndexes := mapHeaderIndexes(rows[0])

	// Group sync trials by their file size, edit location, chunk size, and mode.
	for _, row := range rows[1:] {
		if len(row) < 15 {
			continue
		}
		outcomeValue := columnValue(row, columnIndexes, "outcome", len(row)-1)
		if outcomeValue == "failed" {
			continue
		}
		fileName := columnValue(row, columnIndexes, "file", 1)
		transferMode := columnValue(row, columnIndexes, "mode", 2)
		declaredSize := columnValue(row, columnIndexes, "file_size_bytes", 3)
		chunkSize := columnValue(row, columnIndexes, "chunk_size_bytes", 4)
		fileSizeLabel, editLocation := parseScenarioName(fileName, declaredSize)

		summaryGroup := getSummaryGroup(summaries, fileSizeLabel, editLocation, chunkSize, transferMode)
		chunkBytesSent := parseFloatOrZero(columnValue(row, columnIndexes, "chunk_bytes_sent", 7))
		metadataBytes := parseFloatOrZero(columnValue(row, columnIndexes, "metadata_bytes", -1))
		totalBytesSent := chunkBytesSent + metadataBytes
		if rawTotalBytes := columnValue(row, columnIndexes, "total_bytes_sent", -1); rawTotalBytes != "" {
			totalBytesSent = parseFloatOrZero(rawTotalBytes)
		}

		summaryGroup.chunkBytes = append(summaryGroup.chunkBytes, chunkBytesSent)
		summaryGroup.metadataBytes = append(summaryGroup.metadataBytes, metadataBytes)
		summaryGroup.totalBytesSent = append(summaryGroup.totalBytesSent, totalBytesSent)
		summaryGroup.savings = append(summaryGroup.savings, parseFloatOrZero(columnValue(row, columnIndexes, "bytes_saved_percent", 8)))
		summaryGroup.chunkRatio = append(summaryGroup.chunkRatio, safeDivide(
			parseFloatOrZero(columnValue(row, columnIndexes, "chunks_sent", 6)),
			parseFloatOrZero(columnValue(row, columnIndexes, "total_chunks", 5)),
		))
		summaryGroup.prepare = append(summaryGroup.prepare, parseFloatOrZero(columnValue(row, columnIndexes, "prepare_ms", 9)))
		summaryGroup.transfer = append(summaryGroup.transfer, parseFloatOrZero(columnValue(row, columnIndexes, "transfer_ms", 10)))
		summaryGroup.total = append(summaryGroup.total, parseFloatOrZero(columnValue(row, columnIndexes, "total_ms", 11)))
		summaryGroup.cpu = append(summaryGroup.cpu, parseFloatOrZero(columnValue(row, columnIndexes, "cpu_ms", 12)))
		summaryGroup.storage = append(summaryGroup.storage, parseFloatOrZero(columnValue(row, columnIndexes, "chunk_storage_bytes", 13)))
	}
	return nil
}

// readConflictMetrics matches conflict detection timing rows to existing scenario groups.
func readConflictMetrics(csvPath string, summaries map[string]*groupSummary) error {
	csvFile, fileOpenError := os.Open(csvPath)
	if fileOpenError != nil {
		return fileOpenError
	}
	defer csvFile.Close()

	rows, csvReadError := csv.NewReader(csvFile).ReadAll()
	if csvReadError != nil {
		return csvReadError
	}
	// Collect conflict timings from each recorded trial.
	for _, row := range rows[1:] {
		if len(row) < 5 {
			continue
		}
		fileSizeLabel, editLocation := parseScenarioName(row[1], row[2])
		for _, summaryGroup := range summaries {
			if summaryGroup.fileSize == fileSizeLabel && summaryGroup.editLocation == editLocation {
				summaryGroup.detection = append(summaryGroup.detection, parseFloatOrZero(row[4]))
			}
		}
		if len(summaries) == 0 {
			for _, transferMode := range []string{"incremental", "whole-file"} {
				getSummaryGroup(summaries, fileSizeLabel, editLocation, "0", transferMode).detection = append(
					getSummaryGroup(summaries, fileSizeLabel, editLocation, "0", transferMode).detection,
					parseFloatOrZero(row[4]),
				)
			}
		}
	}
	return nil
}

// parseScenarioName pulls the size and edit location out of names like bench_4MB_middle_trial1.bin.
func parseScenarioName(fileName, fallbackSize string) (string, string) {
	// Read the size and edit scenario from the benchmark filename.
	nameParts := strings.Split(strings.TrimSuffix(fileName, filepath.Ext(fileName)), "_")
	if len(nameParts) >= 3 && nameParts[0] == "bench" {
		return nameParts[1], nameParts[2]
	}
	return fallbackSize, "unspecified"
}

// getSummaryGroup finds or creates the bucket for a single benchmark scenario.
func getSummaryGroup(allGroups map[string]*groupSummary, fileSize, editLocation, chunkSize, mode string) *groupSummary {
	// Build the grouping key from the scenario fields.
	groupKey := strings.Join([]string{fileSize, editLocation, chunkSize, mode}, "|")
	if allGroups[groupKey] == nil {
		allGroups[groupKey] = &groupSummary{fileSize: fileSize, editLocation: editLocation, chunkSize: chunkSize, mode: mode}
	}
	return allGroups[groupKey]
}

// writeSummaries exports grouped benchmark results to CSV and Markdown files.
func writeSummaries(logDirectory string, summaries map[string]*groupSummary) error {
	if folderCreationError := os.MkdirAll(logDirectory, 0755); folderCreationError != nil {
		return folderCreationError
	}
	sortedGroups := make([]*groupSummary, 0, len(summaries))
	// Build the list of groups before sorting it for both reports.
	for _, summaryGroup := range summaries {
		sortedGroups = append(sortedGroups, summaryGroup)
	}
	sort.Slice(sortedGroups, func(firstIndex, secondIndex int) bool {
		firstKey := sortedGroups[firstIndex].fileSize + "|" + sortedGroups[firstIndex].chunkSize + "|" + sortedGroups[firstIndex].editLocation + "|" + sortedGroups[firstIndex].mode
		secondKey := sortedGroups[secondIndex].fileSize + "|" + sortedGroups[secondIndex].chunkSize + "|" + sortedGroups[secondIndex].editLocation + "|" + sortedGroups[secondIndex].mode
		return firstKey < secondKey
	})

	summaryFile, fileCreationError := os.Create(filepath.Join(logDirectory, "benchmark_summary.csv"))
	if fileCreationError != nil {
		return fileCreationError
	}
	defer summaryFile.Close()

	csvWriter := csv.NewWriter(summaryFile)
	header := []string{"file_size", "edit_location", "chunk_size_bytes", "mode", "mean_chunk_bytes_sent", "median_chunk_bytes_sent", "mean_metadata_bytes", "mean_total_bytes_sent", "mean_bytes_saved_percent", "mean_chunks_sent_ratio", "mean_prepare_ms", "mean_transfer_ms", "mean_total_ms", "mean_cpu_ms", "mean_chunk_storage_bytes", "mean_conflict_detection_ms"}
	if headerWriteError := csvWriter.Write(header); headerWriteError != nil {
		return headerWriteError
	}

	markdownLines := []string{"# FileSync Benchmark Summary", "", "| File size | Edit location | Chunk size | Mode | Mean chunk bytes | Median chunk bytes | Mean metadata bytes | Mean total bytes | Mean saved | Mean chunk ratio | Mean total ms | Mean conflict detection ms |", "|---|---|---:|---|---:|---:|---:|---:|---:|---:|---:|---:|"}
	// Write each group in the same order in the CSV and Markdown reports.
	for _, summaryGroup := range sortedGroups {
		row := []string{
			summaryGroup.fileSize, summaryGroup.editLocation, summaryGroup.chunkSize, summaryGroup.mode,
			formatMetric(mean(summaryGroup.chunkBytes)), formatMetric(median(summaryGroup.chunkBytes)),
			formatMetric(mean(summaryGroup.metadataBytes)), formatMetric(mean(summaryGroup.totalBytesSent)),
			formatMetric(mean(summaryGroup.savings)), formatMetric(mean(summaryGroup.chunkRatio)),
			formatMetric(mean(summaryGroup.prepare)), formatMetric(mean(summaryGroup.transfer)),
			formatMetric(mean(summaryGroup.total)), formatMetric(mean(summaryGroup.cpu)),
			formatMetric(mean(summaryGroup.storage)), formatMetric(mean(summaryGroup.detection)),
		}
		if rowWriteError := csvWriter.Write(row); rowWriteError != nil {
			return rowWriteError
		}
		markdownLines = append(markdownLines, fmt.Sprintf("| %s | %s | %s | %s | %s | %s | %s | %s | %s%% | %s | %s | %s |", summaryGroup.fileSize, summaryGroup.editLocation, summaryGroup.chunkSize, summaryGroup.mode, row[4], row[5], row[6], row[7], row[8], row[9], row[12], row[15]))
	}
	csvWriter.Flush()
	if flushError := csvWriter.Error(); flushError != nil {
		return flushError
	}
	return os.WriteFile(filepath.Join(logDirectory, "benchmark_summary.md"), []byte(strings.Join(markdownLines, "\n")+"\n"), 0644)
}

// parseFloatOrZero parses a numeric CSV field and treats blank/bad text as zero.
func parseFloatOrZero(rawValue string) float64 {
	// Parse the CSV metric as a number or use the parser's zero value.
	parsedValue, _ := strconv.ParseFloat(rawValue, 64)
	return parsedValue
}

// safeDivide divides two numbers without crashing on a zero denominator.
func safeDivide(numerator, denominator float64) float64 {
	// Return zero when there are no samples to average.
	if denominator == 0 {
		return 0
	}
	return numerator / denominator
}

// mean returns the average of the recorded trial values.
func mean(values []float64) float64 {
	if len(values) == 0 {
		return 0
	}
	total := 0.0
	// Add each sample before dividing by the sample count.
	for _, value := range values {
		total += value
	}
	return total / float64(len(values))
}

// median returns the middle value from a copy of the trial slice.
func median(values []float64) float64 {
	// Handle missing samples before sorting a copy to find the median.
	if len(values) == 0 {
		return 0
	}
	sortedValues := append([]float64(nil), values...)
	sort.Float64s(sortedValues)
	middleIndex := len(sortedValues) / 2
	if len(sortedValues)%2 == 0 {
		return (sortedValues[middleIndex-1] + sortedValues[middleIndex]) / 2
	}
	return sortedValues[middleIndex]
}

// formatMetric renders summary numbers with three decimal places.
func formatMetric(value float64) string {
	// Use a consistent three-decimal display in the summary.
	return strconv.FormatFloat(value, 'f', 3, 64)
}
