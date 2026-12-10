// Author: Rabindra Neupane
//
// The benchreport command reads synchronization and conflict CSV logs, groups recorded
// measurements by benchmark scenario, and writes aggregate statistics as a CSV report.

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
	scenarioFileSize, scenarioEditLocation, scenarioChunkSize, scenarioTransferMode                                                                                string
	sentChunkByteSamples, sentMetadataByteSamples, totalBytesSent, transferSavingsSamples                                                                          []float64
	sentChunkRatioSamples, preparationTimeSamples, networkTimeSamples, totalDurationSamples, processTimeSamples, workspaceStorageSamples, conflictDetectionSamples []float64
}

// main loads benchmark CSV logs and writes the summary reports.
func main() {
	// Read the log directory override before using the usual folder.
	performanceLogDirectory := os.Getenv("FILESYNC_PERFORMANCE_LOG_DIR")
	if performanceLogDirectory == "" {
		performanceLogDirectory = "Performance Logs"
	}
	scenarioMetricSummaries, dataLoadingError := loadBenchmarkScenarioSummaries(performanceLogDirectory)
	if dataLoadingError != nil {
		exitBenchmarkReportWithError(dataLoadingError)
	}
	if chunkWritingError := writeBenchmarkScenarioSummaries(performanceLogDirectory, scenarioMetricSummaries); chunkWritingError != nil {
		exitBenchmarkReportWithError(chunkWritingError)
	}
}

// exitBenchmarkReportWithError prints the error to stderr and exits with a failure code.
func exitBenchmarkReportWithError(benchmarkReportError error) {
	// Print the error to standard error before exiting.
	fmt.Fprintln(os.Stderr, "benchreport:", benchmarkReportError)
	os.Exit(1)
}

// loadBenchmarkScenarioSummaries loads sync and conflict CSV logs into grouped benchmark buckets.
func loadBenchmarkScenarioSummaries(performanceLogDirectory string) (map[string]*groupSummary, error) {
	// Gather the sync and conflict metrics in the same scenario map.
	scenarioMetricSummaries := make(map[string]*groupSummary)
	if syncReadError := readSyncMetrics(filepath.Join(performanceLogDirectory, "sync_metrics.csv"), scenarioMetricSummaries); syncReadError != nil && !os.IsNotExist(syncReadError) {
		return nil, syncReadError
	}
	if conflictReadError := readConflictMetrics(filepath.Join(performanceLogDirectory, "conflict_metrics.csv"), scenarioMetricSummaries); conflictReadError != nil && !os.IsNotExist(conflictReadError) {
		return nil, conflictReadError
	}
	return scenarioMetricSummaries, nil
}

// mapHeaderIndexes associates CSV column names so old and new log formats both parse cleanly.
func mapHeaderIndexes(csvHeaderRow []string) map[string]int {
	csvColumnIndexes := make(map[string]int, len(csvHeaderRow))
	// Index CSV headers so the reader can find named columns.
	for csvColumnIndex, csvColumnName := range csvHeaderRow {
		csvColumnIndexes[strings.TrimSpace(csvColumnName)] = csvColumnIndex
	}
	return csvColumnIndexes
}

// readBenchmarkColumnValue loads the named column or falls back to its legacy position.
func readBenchmarkColumnValue(currentCSVRow []string, csvColumnIndexes map[string]int, csvColumnName string, fallbackColumnIndex int) string {
	// Prefer a named field when the CSV provides one at a valid position.
	if csvColumnIndex, wasMatchingEntryFound := csvColumnIndexes[csvColumnName]; wasMatchingEntryFound && csvColumnIndex < len(currentCSVRow) {
		return currentCSVRow[csvColumnIndex]
	}
	if fallbackColumnIndex >= 0 && fallbackColumnIndex < len(currentCSVRow) {
		return currentCSVRow[fallbackColumnIndex]
	}
	return ""
}

// readSyncMetrics parses completed transfer rows from sync_metrics.csv.
func readSyncMetrics(metricsCSVPath string, scenarioMetricSummaries map[string]*groupSummary) error {
	openedCSVFile, fileOpenError := os.Open(metricsCSVPath)
	if fileOpenError != nil {
		return fileOpenError
	}
	defer openedCSVFile.Close()

	databaseResultRows, csvReadError := csv.NewReader(openedCSVFile).ReadAll()
	if csvReadError != nil {
		return csvReadError
	}
	if len(databaseResultRows) < 2 {
		return nil
	}
	csvColumnIndexes := mapHeaderIndexes(databaseResultRows[0])

	// Group sync trials by their file size, edit location, chunk size, and mode.
	for _, currentCSVRow := range databaseResultRows[1:] {
		if len(currentCSVRow) < 15 {
			continue
		}
		syncOutcomeField := readBenchmarkColumnValue(currentCSVRow, csvColumnIndexes, "outcome", len(currentCSVRow)-1)
		if syncOutcomeField == "failed" {
			continue
		}
		targetFileName := readBenchmarkColumnValue(currentCSVRow, csvColumnIndexes, "file", 1)
		outgoingTransferMode := readBenchmarkColumnValue(currentCSVRow, csvColumnIndexes, "mode", 2)
		declaredPayloadSize := readBenchmarkColumnValue(currentCSVRow, csvColumnIndexes, "file_size_bytes", 3)
		configuredChunkSize := readBenchmarkColumnValue(currentCSVRow, csvColumnIndexes, "chunk_size_bytes", 4)
		fileSizeLabel, scenarioEditLocation := parseScenarioName(targetFileName, declaredPayloadSize)

		// Use the scenario dimensions as the group identity so runs with different edits, chunk
		// sizes, or transfer modes are aggregated independently.
		benchmarkSummaryGroup := getSummaryGroup(scenarioMetricSummaries, fileSizeLabel, scenarioEditLocation, configuredChunkSize, outgoingTransferMode)
		chunkBytesSent := parseFloatOrZero(readBenchmarkColumnValue(currentCSVRow, csvColumnIndexes, "chunk_bytes_sent", 7))
		transferMetadataBytes := parseFloatOrZero(readBenchmarkColumnValue(currentCSVRow, csvColumnIndexes, "metadata_bytes", -1))
		totalBytesSent := chunkBytesSent + transferMetadataBytes
		if rawTotalBytes := readBenchmarkColumnValue(currentCSVRow, csvColumnIndexes, "total_bytes_sent", -1); rawTotalBytes != "" {
			totalBytesSent = parseFloatOrZero(rawTotalBytes)
		}

		benchmarkSummaryGroup.sentChunkByteSamples = append(benchmarkSummaryGroup.sentChunkByteSamples, chunkBytesSent)
		benchmarkSummaryGroup.sentMetadataByteSamples = append(benchmarkSummaryGroup.sentMetadataByteSamples, transferMetadataBytes)
		benchmarkSummaryGroup.totalBytesSent = append(benchmarkSummaryGroup.totalBytesSent, totalBytesSent)
		benchmarkSummaryGroup.transferSavingsSamples = append(benchmarkSummaryGroup.transferSavingsSamples, parseFloatOrZero(readBenchmarkColumnValue(currentCSVRow, csvColumnIndexes, "bytes_saved_percent", 8)))
		benchmarkSummaryGroup.sentChunkRatioSamples = append(benchmarkSummaryGroup.sentChunkRatioSamples, divideOrReturnZero(
			parseFloatOrZero(readBenchmarkColumnValue(currentCSVRow, csvColumnIndexes, "chunks_sent", 6)),
			parseFloatOrZero(readBenchmarkColumnValue(currentCSVRow, csvColumnIndexes, "total_chunks", 5)),
		))
		benchmarkSummaryGroup.preparationTimeSamples = append(benchmarkSummaryGroup.preparationTimeSamples, parseFloatOrZero(readBenchmarkColumnValue(currentCSVRow, csvColumnIndexes, "prepare_ms", 9)))
		benchmarkSummaryGroup.networkTimeSamples = append(benchmarkSummaryGroup.networkTimeSamples, parseFloatOrZero(readBenchmarkColumnValue(currentCSVRow, csvColumnIndexes, "transfer_ms", 10)))
		benchmarkSummaryGroup.totalDurationSamples = append(benchmarkSummaryGroup.totalDurationSamples, parseFloatOrZero(readBenchmarkColumnValue(currentCSVRow, csvColumnIndexes, "total_ms", 11)))
		benchmarkSummaryGroup.processTimeSamples = append(benchmarkSummaryGroup.processTimeSamples, parseFloatOrZero(readBenchmarkColumnValue(currentCSVRow, csvColumnIndexes, "cpu_ms", 12)))
		benchmarkSummaryGroup.workspaceStorageSamples = append(benchmarkSummaryGroup.workspaceStorageSamples, parseFloatOrZero(readBenchmarkColumnValue(currentCSVRow, csvColumnIndexes, "chunk_storage_bytes", 13)))
	}
	return nil
}

// readConflictMetrics matches conflict detection timing rows to existing scenario groups.
func readConflictMetrics(metricsCSVPath string, scenarioMetricSummaries map[string]*groupSummary) error {
	openedCSVFile, fileOpenError := os.Open(metricsCSVPath)
	if fileOpenError != nil {
		return fileOpenError
	}
	defer openedCSVFile.Close()

	databaseResultRows, csvReadError := csv.NewReader(openedCSVFile).ReadAll()
	if csvReadError != nil {
		return csvReadError
	}
	// Gather conflict timings from each recorded trial.
	for _, currentCSVRow := range databaseResultRows[1:] {
		if len(currentCSVRow) < 5 {
			continue
		}
		fileSizeLabel, scenarioEditLocation := parseScenarioName(currentCSVRow[1], currentCSVRow[2])
		for _, benchmarkSummaryGroup := range scenarioMetricSummaries {
			if benchmarkSummaryGroup.scenarioFileSize == fileSizeLabel && benchmarkSummaryGroup.scenarioEditLocation == scenarioEditLocation {
				benchmarkSummaryGroup.conflictDetectionSamples = append(benchmarkSummaryGroup.conflictDetectionSamples, parseFloatOrZero(currentCSVRow[4]))
			}
		}
		if len(scenarioMetricSummaries) == 0 {
			for _, outgoingTransferMode := range []string{"incremental", "whole-file"} {
				getSummaryGroup(scenarioMetricSummaries, fileSizeLabel, scenarioEditLocation, "0", outgoingTransferMode).conflictDetectionSamples = append(
					getSummaryGroup(scenarioMetricSummaries, fileSizeLabel, scenarioEditLocation, "0", outgoingTransferMode).conflictDetectionSamples,
					parseFloatOrZero(currentCSVRow[4]),
				)
			}
		}
	}
	return nil
}

// parseScenarioName pulls the size and edit location out of names like bench_4MB_middle_trial1.bin.
func parseScenarioName(targetFileName, fallbackFileSize string) (string, string) {
	// Read the size and edit scenario from the benchmark filename.
	splitNameParts := strings.Split(strings.TrimSuffix(targetFileName, filepath.Ext(targetFileName)), "_")
	if len(splitNameParts) >= 3 && splitNameParts[0] == "bench" {
		return splitNameParts[1], splitNameParts[2]
	}
	return fallbackFileSize, "unspecified"
}

// getSummaryGroup finds or creates the bucket for a single benchmark scenario.
func getSummaryGroup(allScenarioGroups map[string]*groupSummary, currentFileSize, scenarioEditLocation, configuredChunkSize, requestedTransferMode string) *groupSummary {
	// Assemble the grouping key from the scenario fields.
	scenarioGroupKey := strings.Join([]string{currentFileSize, scenarioEditLocation, configuredChunkSize, requestedTransferMode}, "|")
	if allScenarioGroups[scenarioGroupKey] == nil {
		allScenarioGroups[scenarioGroupKey] = &groupSummary{scenarioFileSize: currentFileSize, scenarioEditLocation: scenarioEditLocation, scenarioChunkSize: configuredChunkSize, scenarioTransferMode: requestedTransferMode}
	}
	return allScenarioGroups[scenarioGroupKey]
}

// writeBenchmarkScenarioSummaries exports grouped benchmark results to CSV and Markdown files.
func writeBenchmarkScenarioSummaries(performanceLogDirectory string, scenarioMetricSummaries map[string]*groupSummary) error {
	if folderCreationError := os.MkdirAll(performanceLogDirectory, 0755); folderCreationError != nil {
		return folderCreationError
	}
	sortedScenarioGroups := make([]*groupSummary, 0, len(scenarioMetricSummaries))
	// Assemble the list of groups before sorting it for both reports.
	for _, benchmarkSummaryGroup := range scenarioMetricSummaries {
		sortedScenarioGroups = append(sortedScenarioGroups, benchmarkSummaryGroup)
	}
	sort.Slice(sortedScenarioGroups, func(leftSortIndex, rightSortIndex int) bool {
		firstKeyValue := sortedScenarioGroups[leftSortIndex].scenarioFileSize + "|" + sortedScenarioGroups[leftSortIndex].scenarioChunkSize + "|" + sortedScenarioGroups[leftSortIndex].scenarioEditLocation + "|" + sortedScenarioGroups[leftSortIndex].scenarioTransferMode
		secondKeyValue := sortedScenarioGroups[rightSortIndex].scenarioFileSize + "|" + sortedScenarioGroups[rightSortIndex].scenarioChunkSize + "|" + sortedScenarioGroups[rightSortIndex].scenarioEditLocation + "|" + sortedScenarioGroups[rightSortIndex].scenarioTransferMode
		return firstKeyValue < secondKeyValue
	})

	// Create the report alongside the source logs so it can be regenerated from measurements in
	// this run directory.
	benchmarkSummaryFile, fileCreationError := os.Create(filepath.Join(performanceLogDirectory, "benchmark_summary.csv"))
	if fileCreationError != nil {
		return fileCreationError
	}
	defer benchmarkSummaryFile.Close()

	metricCSVWriter := csv.NewWriter(benchmarkSummaryFile)
	responseHeaderValues := []string{"file_size", "edit_location", "chunk_size_bytes", "mode", "mean_chunk_bytes_sent", "median_chunk_bytes_sent", "mean_metadata_bytes", "mean_total_bytes_sent", "mean_bytes_saved_percent", "mean_chunks_sent_ratio", "mean_prepare_ms", "mean_transfer_ms", "mean_total_ms", "mean_cpu_ms", "mean_chunk_storage_bytes", "mean_conflict_detection_ms"}
	if headerWriteError := metricCSVWriter.Write(responseHeaderValues); headerWriteError != nil {
		return headerWriteError
	}

	markdownOutputLines := []string{"# FileSync Benchmark Summary", "", "| File size | Edit location | Chunk size | Mode | Mean chunk bytes | Median chunk bytes | Mean metadata bytes | Mean total bytes | Mean saved | Mean chunk ratio | Mean total ms | Mean conflict detection ms |", "|---|---|---:|---|---:|---:|---:|---:|---:|---:|---:|---:|"}
	// Write each group in the same order in the CSV and Markdown reports.
	for _, benchmarkSummaryGroup := range sortedScenarioGroups {
		currentCSVRow := []string{
			benchmarkSummaryGroup.scenarioFileSize, benchmarkSummaryGroup.scenarioEditLocation, benchmarkSummaryGroup.scenarioChunkSize, benchmarkSummaryGroup.scenarioTransferMode,
			formatBenchmarkMetricValue(calculateMetricMean(benchmarkSummaryGroup.sentChunkByteSamples)), formatBenchmarkMetricValue(calculateMetricMedian(benchmarkSummaryGroup.sentChunkByteSamples)),
			formatBenchmarkMetricValue(calculateMetricMean(benchmarkSummaryGroup.sentMetadataByteSamples)), formatBenchmarkMetricValue(calculateMetricMean(benchmarkSummaryGroup.totalBytesSent)),
			formatBenchmarkMetricValue(calculateMetricMean(benchmarkSummaryGroup.transferSavingsSamples)), formatBenchmarkMetricValue(calculateMetricMean(benchmarkSummaryGroup.sentChunkRatioSamples)),
			formatBenchmarkMetricValue(calculateMetricMean(benchmarkSummaryGroup.preparationTimeSamples)), formatBenchmarkMetricValue(calculateMetricMean(benchmarkSummaryGroup.networkTimeSamples)),
			formatBenchmarkMetricValue(calculateMetricMean(benchmarkSummaryGroup.totalDurationSamples)), formatBenchmarkMetricValue(calculateMetricMean(benchmarkSummaryGroup.processTimeSamples)),
			formatBenchmarkMetricValue(calculateMetricMean(benchmarkSummaryGroup.workspaceStorageSamples)), formatBenchmarkMetricValue(calculateMetricMean(benchmarkSummaryGroup.conflictDetectionSamples)),
		}
		if rowWriteError := metricCSVWriter.Write(currentCSVRow); rowWriteError != nil {
			return rowWriteError
		}
		markdownOutputLines = append(markdownOutputLines, fmt.Sprintf("| %s | %s | %s | %s | %s | %s | %s | %s | %s%% | %s | %s | %s |", benchmarkSummaryGroup.scenarioFileSize, benchmarkSummaryGroup.scenarioEditLocation, benchmarkSummaryGroup.scenarioChunkSize, benchmarkSummaryGroup.scenarioTransferMode, currentCSVRow[4], currentCSVRow[5], currentCSVRow[6], currentCSVRow[7], currentCSVRow[8], currentCSVRow[9], currentCSVRow[12], currentCSVRow[15]))
	}
	metricCSVWriter.Flush()
	if csvFlushError := metricCSVWriter.Error(); csvFlushError != nil {
		return csvFlushError
	}
	return os.WriteFile(filepath.Join(performanceLogDirectory, "benchmark_summary.md"), []byte(strings.Join(markdownOutputLines, "\n")+"\n"), 0644)
}

// parseFloatOrZero parses a numeric CSV field and treats blank/bad text as zero.
func parseFloatOrZero(rawInputValue string) float64 {
	// Decode the CSV metric as a number or use the parser's zero value.
	parsedColumnValue, _ := strconv.ParseFloat(rawInputValue, 64)
	return parsedColumnValue
}

// divideOrReturnZero divides two numbers without crashing on a zero denominator.
func divideOrReturnZero(metricRatioNumerator, metricRatioDenominator float64) float64 {
	// Return zero when there are no samples to average.
	if metricRatioDenominator == 0 {
		return 0
	}
	return metricRatioNumerator / metricRatioDenominator
}

// calculateMetricMean reports the average of the recorded trial values.
func calculateMetricMean(metricSampleValues []float64) float64 {
	if len(metricSampleValues) == 0 {
		return 0
	}
	aggregateMetricTotal := 0.0
	// Include each sample before dividing by the sample count.
	for _, currentInputValue := range metricSampleValues {
		aggregateMetricTotal += currentInputValue
	}
	return aggregateMetricTotal / float64(len(metricSampleValues))
}

// calculateMetricMedian reports the middle value from a copy of the trial slice.
func calculateMetricMedian(metricSampleValues []float64) float64 {
	// Process missing samples before sorting a copy to find the median.
	if len(metricSampleValues) == 0 {
		return 0
	}
	sortedMetricValues := append([]float64(nil), metricSampleValues...)
	sort.Float64s(sortedMetricValues)
	sortedMiddleIndex := len(sortedMetricValues) / 2
	if len(sortedMetricValues)%2 == 0 {
		return (sortedMetricValues[sortedMiddleIndex-1] + sortedMetricValues[sortedMiddleIndex]) / 2
	}
	return sortedMetricValues[sortedMiddleIndex]
}

// formatBenchmarkMetricValue renders summary numbers with three decimal places.
func formatBenchmarkMetricValue(currentInputValue float64) string {
	// Use a consistent three-decimal display in the summary.
	return strconv.FormatFloat(currentInputValue, 'f', 3, 64)
}
