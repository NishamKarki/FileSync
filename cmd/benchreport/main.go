// Author: Rabindra Neupane

// The benchmark command groups saved sync and conflict measurements by scenario.
// The summary keeps repeated trials together and skips transfers recorded as failed.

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

// benchmarkGroupSummary collects benchmark measurements for one file size, edit place, chunk size, and mode.
// Samples are kept as slices so the report can compute spread and central values.
type benchmarkGroupSummary struct {
	scenarioFileSize, scenarioEditLocation, scenarioChunkSize, scenarioTransferMode                                                       string
	sentChunkSamples, sentMetadataSamples, totalBytesSent, payloadSavingsSamples                                                          []float64
	sentChunkRatios, preparationTimeSamples, transferTimeSamples, totalTimeSamples, cpuTimeSamples, cacheSizeSamples, conflictTimeSamples []float64
}

// main reads benchmark CSV logs and writes the summary reports.
func main() {
	// Read the log directory override before using the usual folder.
	benchmarkLogDirectory := os.Getenv("FILESYNC_PERFORMANCE_LOG_DIR")
	if benchmarkLogDirectory == "" {
		benchmarkLogDirectory = "Performance Logs"
	}
	groupedScenarioSummaries, readBenchmarkError := readBenchmarkGroups(benchmarkLogDirectory)
	if readBenchmarkError != nil {
		exitBenchmarkReport(readBenchmarkError)
	}
	if writeBenchmarkError := writeBenchmarkSummary(benchmarkLogDirectory, groupedScenarioSummaries); writeBenchmarkError != nil {
		exitBenchmarkReport(writeBenchmarkError)
	}
}

// exitBenchmarkReport prints the error to stderr and exits with a failure code.
// The nonzero result lets scripts detect missing output or a failed run.
func exitBenchmarkReport(activeFailureError error) {
	// Print the error to standard error before exiting.
	fmt.Fprintln(os.Stderr, "benchreport:", activeFailureError)
	os.Exit(1)
}

// readBenchmarkGroups reads sync and conflict CSV logs into grouped benchmark buckets.
// A missing optional log is skipped. A malformed or unreadable log is returned as an error.
func readBenchmarkGroups(benchmarkLogDirectory string) (map[string]*benchmarkGroupSummary, error) {
	// Collect the sync and conflict metrics in the same scenario map.
	groupedScenarioSummaries := make(map[string]*benchmarkGroupSummary)
	if syncReadError := readSyncMetrics(filepath.Join(benchmarkLogDirectory, "sync_metrics.csv"), groupedScenarioSummaries); syncReadError != nil && !os.IsNotExist(syncReadError) {
		return nil, syncReadError
	}
	if conflictReadError := readConflictMetrics(filepath.Join(benchmarkLogDirectory, "conflict_metrics.csv"), groupedScenarioSummaries); conflictReadError != nil && !os.IsNotExist(conflictReadError) {
		return nil, conflictReadError
	}
	return groupedScenarioSummaries, nil
}

// mapHeaderIndexes maps CSV column names so old and new log formats both parse cleanly.
// The lookup lets column order change while preserving support for older logs.
func mapHeaderIndexes(activeHeaderRow []string) map[string]int {
	activeColumnIndexes := make(map[string]int, len(activeHeaderRow))
	// Index CSV headers so the reader can find named columns.
	for activeColumnIndex, activeColumnName := range activeHeaderRow {
		activeColumnIndexes[strings.TrimSpace(activeColumnName)] = activeColumnIndex
	}
	return activeColumnIndexes
}

// readCSVColumn reads the named column or falls back to its legacy position.
// An absent column returns an empty value when no usable position exists.
func readCSVColumn(currentDataRow []string, activeColumnIndexes map[string]int, activeColumnName string, activeFallbackIndex int) string {
	// Prefer a named field when the CSV provides one at a valid position.
	if activeColumnIndex, hasMatchingEntry := activeColumnIndexes[activeColumnName]; hasMatchingEntry && activeColumnIndex < len(currentDataRow) {
		return currentDataRow[activeColumnIndex]
	}
	if activeFallbackIndex >= 0 && activeFallbackIndex < len(currentDataRow) {
		return currentDataRow[activeFallbackIndex]
	}
	return ""
}

// readSyncMetrics parses completed transfer rows from sync_metrics.csv.
// Only rows with the required columns and a successful outcome contribute transfer samples.
func readSyncMetrics(activeCSVPath string, syncMetricsSummaries map[string]*benchmarkGroupSummary) error {
	activeCSVFile, fileOpenError := os.Open(activeCSVPath)
	if fileOpenError != nil {
		return fileOpenError
	}
	defer activeCSVFile.Close()

	queryResultRows, csvReadError := csv.NewReader(activeCSVFile).ReadAll()
	if csvReadError != nil {
		return csvReadError
	}
	if len(queryResultRows) < 2 {
		return nil
	}
	activeColumnIndexes := mapHeaderIndexes(queryResultRows[0])

	// Group sync trials by their file size, edit location, chunk size, and mode.
	for _, currentDataRow := range queryResultRows[1:] {
		if len(currentDataRow) < 15 {
			continue
		}
		activeOutcomeValue := readCSVColumn(currentDataRow, activeColumnIndexes, "outcome", len(currentDataRow)-1)
		if activeOutcomeValue == "failed" {
			continue
		}
		workspaceFileName := readCSVColumn(currentDataRow, activeColumnIndexes, "file", 1)
		activeTransferMode := readCSVColumn(currentDataRow, activeColumnIndexes, "mode", 2)
		activeDeclaredSize := readCSVColumn(currentDataRow, activeColumnIndexes, "file_size_bytes", 3)
		activeChunkSize := readCSVColumn(currentDataRow, activeColumnIndexes, "chunk_size_bytes", 4)
		fileSizeLabel, activeEditLocation := parseScenarioName(workspaceFileName, activeDeclaredSize)

		activeSummaryGroup := getSummaryGroup(syncMetricsSummaries, fileSizeLabel, activeEditLocation, activeChunkSize, activeTransferMode)
		chunkBytesSent := parseMetricNumber(readCSVColumn(currentDataRow, activeColumnIndexes, "chunk_bytes_sent", 7))
		activeMetadataBytes := parseMetricNumber(readCSVColumn(currentDataRow, activeColumnIndexes, "metadata_bytes", -1))
		totalBytesSent := chunkBytesSent + activeMetadataBytes
		if rawTotalBytes := readCSVColumn(currentDataRow, activeColumnIndexes, "total_bytes_sent", -1); rawTotalBytes != "" {
			totalBytesSent = parseMetricNumber(rawTotalBytes)
		}

		activeSummaryGroup.sentChunkSamples = append(activeSummaryGroup.sentChunkSamples, chunkBytesSent)
		activeSummaryGroup.sentMetadataSamples = append(activeSummaryGroup.sentMetadataSamples, activeMetadataBytes)
		activeSummaryGroup.totalBytesSent = append(activeSummaryGroup.totalBytesSent, totalBytesSent)
		activeSummaryGroup.payloadSavingsSamples = append(activeSummaryGroup.payloadSavingsSamples, parseMetricNumber(readCSVColumn(currentDataRow, activeColumnIndexes, "bytes_saved_percent", 8)))
		activeSummaryGroup.sentChunkRatios = append(activeSummaryGroup.sentChunkRatios, divideMetricValues(
			parseMetricNumber(readCSVColumn(currentDataRow, activeColumnIndexes, "chunks_sent", 6)),
			parseMetricNumber(readCSVColumn(currentDataRow, activeColumnIndexes, "total_chunks", 5)),
		))
		activeSummaryGroup.preparationTimeSamples = append(activeSummaryGroup.preparationTimeSamples, parseMetricNumber(readCSVColumn(currentDataRow, activeColumnIndexes, "prepare_ms", 9)))
		activeSummaryGroup.transferTimeSamples = append(activeSummaryGroup.transferTimeSamples, parseMetricNumber(readCSVColumn(currentDataRow, activeColumnIndexes, "transfer_ms", 10)))
		activeSummaryGroup.totalTimeSamples = append(activeSummaryGroup.totalTimeSamples, parseMetricNumber(readCSVColumn(currentDataRow, activeColumnIndexes, "total_ms", 11)))
		activeSummaryGroup.cpuTimeSamples = append(activeSummaryGroup.cpuTimeSamples, parseMetricNumber(readCSVColumn(currentDataRow, activeColumnIndexes, "cpu_ms", 12)))
		activeSummaryGroup.cacheSizeSamples = append(activeSummaryGroup.cacheSizeSamples, parseMetricNumber(readCSVColumn(currentDataRow, activeColumnIndexes, "chunk_storage_bytes", 13)))
	}
	return nil
}

// readConflictMetrics matches conflict detection timing rows to existing scenario groups.
// Detection timing is associated with the matching scenario when a group exists.
func readConflictMetrics(activeCSVPath string, conflictMetricsSummaries map[string]*benchmarkGroupSummary) error {
	activeCSVFile, fileOpenError := os.Open(activeCSVPath)
	if fileOpenError != nil {
		return fileOpenError
	}
	defer activeCSVFile.Close()

	queryResultRows, csvReadError := csv.NewReader(activeCSVFile).ReadAll()
	if csvReadError != nil {
		return csvReadError
	}
	// Collect conflict timings from each recorded trial.
	for _, currentDataRow := range queryResultRows[1:] {
		if len(currentDataRow) < 5 {
			continue
		}
		fileSizeLabel, activeEditLocation := parseScenarioName(currentDataRow[1], currentDataRow[2])
		for _, activeSummaryGroup := range conflictMetricsSummaries {
			if activeSummaryGroup.scenarioFileSize == fileSizeLabel && activeSummaryGroup.scenarioEditLocation == activeEditLocation {
				activeSummaryGroup.conflictTimeSamples = append(activeSummaryGroup.conflictTimeSamples, parseMetricNumber(currentDataRow[4]))
			}
		}
		if len(conflictMetricsSummaries) == 0 {
			for _, activeTransferMode := range []string{"incremental", "whole-file"} {
				getSummaryGroup(conflictMetricsSummaries, fileSizeLabel, activeEditLocation, "0", activeTransferMode).conflictTimeSamples = append(
					getSummaryGroup(conflictMetricsSummaries, fileSizeLabel, activeEditLocation, "0", activeTransferMode).conflictTimeSamples,
					parseMetricNumber(currentDataRow[4]),
				)
			}
		}
	}
	return nil
}

// parseScenarioName pulls the size and edit location out of names like bench_4MB_middle_trial1.bin.
// When the filename has no scenario label, the declared byte count provides its size.
func parseScenarioName(workspaceFileName, activeFallbackSize string) (string, string) {
	// Read the size and edit scenario from the benchmark filename.
	activeNameParts := strings.Split(strings.TrimSuffix(workspaceFileName, filepath.Ext(workspaceFileName)), "_")
	if len(activeNameParts) >= 3 && activeNameParts[0] == "bench" {
		return activeNameParts[1], activeNameParts[2]
	}
	return activeFallbackSize, "unspecified"
}

// getSummaryGroup finds or creates the bucket for a single benchmark scenario.
// New keys start with an empty measurement set.
func getSummaryGroup(activeAllGroups map[string]*benchmarkGroupSummary, activeFileSize, activeEditLocation, activeChunkSize, currentTransferMode string) *benchmarkGroupSummary {
	// Build the grouping key from the scenario fields.
	activeGroupKey := strings.Join([]string{activeFileSize, activeEditLocation, activeChunkSize, currentTransferMode}, "|")
	if activeAllGroups[activeGroupKey] == nil {
		activeAllGroups[activeGroupKey] = &benchmarkGroupSummary{scenarioFileSize: activeFileSize, scenarioEditLocation: activeEditLocation, scenarioChunkSize: activeChunkSize, scenarioTransferMode: currentTransferMode}
	}
	return activeAllGroups[activeGroupKey]
}

// writeBenchmarkSummary exports grouped benchmark results to CSV and Markdown files.
// The report sorts scenario keys so repeated runs have stable output ordering.
func writeBenchmarkSummary(benchmarkLogDirectory string, benchmarkSummarySummaries map[string]*benchmarkGroupSummary) error {
	if folderCreationError := os.MkdirAll(benchmarkLogDirectory, 0755); folderCreationError != nil {
		return folderCreationError
	}
	activeSortedGroups := make([]*benchmarkGroupSummary, 0, len(benchmarkSummarySummaries))
	// Build the list of groups before sorting it for both reports.
	for _, activeSummaryGroup := range benchmarkSummarySummaries {
		activeSortedGroups = append(activeSortedGroups, activeSummaryGroup)
	}
	sort.Slice(activeSortedGroups, func(activeFirstIndex, activeSecondIndex int) bool {
		activeFirstKey := activeSortedGroups[activeFirstIndex].scenarioFileSize + "|" + activeSortedGroups[activeFirstIndex].scenarioChunkSize + "|" + activeSortedGroups[activeFirstIndex].scenarioEditLocation + "|" + activeSortedGroups[activeFirstIndex].scenarioTransferMode
		activeSecondKey := activeSortedGroups[activeSecondIndex].scenarioFileSize + "|" + activeSortedGroups[activeSecondIndex].scenarioChunkSize + "|" + activeSortedGroups[activeSecondIndex].scenarioEditLocation + "|" + activeSortedGroups[activeSecondIndex].scenarioTransferMode
		return activeFirstKey < activeSecondKey
	})

	activeSummaryFile, fileCreationError := os.Create(filepath.Join(benchmarkLogDirectory, "benchmark_summary.csv"))
	if fileCreationError != nil {
		return fileCreationError
	}
	defer activeSummaryFile.Close()

	activeCSVWriter := csv.NewWriter(activeSummaryFile)
	benchmarkSummaryHeader := []string{"file_size", "edit_location", "chunk_size_bytes", "mode", "mean_chunk_bytes_sent", "median_chunk_bytes_sent", "mean_metadata_bytes", "mean_total_bytes_sent", "mean_bytes_saved_percent", "mean_chunks_sent_ratio", "mean_prepare_ms", "mean_transfer_ms", "mean_total_ms", "mean_cpu_ms", "mean_chunk_storage_bytes", "mean_conflict_detection_ms"}
	if headerWriteError := activeCSVWriter.Write(benchmarkSummaryHeader); headerWriteError != nil {
		return headerWriteError
	}

	activeMarkdownLines := []string{"# FileSync Benchmark Summary", "", "| File size | Edit location | Chunk size | Mode | Mean chunk bytes | Median chunk bytes | Mean metadata bytes | Mean total bytes | Mean saved | Mean chunk ratio | Mean total ms | Mean conflict detection ms |", "|---|---|---:|---|---:|---:|---:|---:|---:|---:|---:|---:|"}
	// Write each group in the same order in the CSV and Markdown reports.
	for _, currentSummaryGroup := range activeSortedGroups {
		currentDataRow := []string{
			currentSummaryGroup.scenarioFileSize, currentSummaryGroup.scenarioEditLocation, currentSummaryGroup.scenarioChunkSize, currentSummaryGroup.scenarioTransferMode,
			formatMetricValue(calculateMetricMean(currentSummaryGroup.sentChunkSamples)), formatMetricValue(calculateMetricMedian(currentSummaryGroup.sentChunkSamples)),
			formatMetricValue(calculateMetricMean(currentSummaryGroup.sentMetadataSamples)), formatMetricValue(calculateMetricMean(currentSummaryGroup.totalBytesSent)),
			formatMetricValue(calculateMetricMean(currentSummaryGroup.payloadSavingsSamples)), formatMetricValue(calculateMetricMean(currentSummaryGroup.sentChunkRatios)),
			formatMetricValue(calculateMetricMean(currentSummaryGroup.preparationTimeSamples)), formatMetricValue(calculateMetricMean(currentSummaryGroup.transferTimeSamples)),
			formatMetricValue(calculateMetricMean(currentSummaryGroup.totalTimeSamples)), formatMetricValue(calculateMetricMean(currentSummaryGroup.cpuTimeSamples)),
			formatMetricValue(calculateMetricMean(currentSummaryGroup.cacheSizeSamples)), formatMetricValue(calculateMetricMean(currentSummaryGroup.conflictTimeSamples)),
		}
		if rowWriteError := activeCSVWriter.Write(currentDataRow); rowWriteError != nil {
			return rowWriteError
		}
		activeMarkdownLines = append(activeMarkdownLines, fmt.Sprintf("| %s | %s | %s | %s | %s | %s | %s | %s | %s%% | %s | %s | %s |", currentSummaryGroup.scenarioFileSize, currentSummaryGroup.scenarioEditLocation, currentSummaryGroup.scenarioChunkSize, currentSummaryGroup.scenarioTransferMode, currentDataRow[4], currentDataRow[5], currentDataRow[6], currentDataRow[7], currentDataRow[8], currentDataRow[9], currentDataRow[12], currentDataRow[15]))
	}
	activeCSVWriter.Flush()
	if operationErrorError := activeCSVWriter.Error(); operationErrorError != nil {
		return operationErrorError
	}
	return os.WriteFile(filepath.Join(benchmarkLogDirectory, "benchmark_summary.md"), []byte(strings.Join(activeMarkdownLines, "\n")+"\n"), 0644)
}

// parseMetricNumber parses a numeric CSV field and treats blank/bad text as zero.
// This lets older logs omit measurements the app did not yet collect.
func parseMetricNumber(activeRawValue string) float64 {
	// Parse the CSV metric as a number or use the parser's zero value.
	activeParsedValue, _ := strconv.ParseFloat(activeRawValue, 64)
	return activeParsedValue
}

// divideMetricValues divides two numbers without crashing on a zero denominator.
// A zero denominator has no comparable ratio and returns zero.
func divideMetricValues(metricValuesNumerator, metricValuesDenominator float64) float64 {
	// Return zero when there are no samples to average.
	if metricValuesDenominator == 0 {
		return 0
	}
	return metricValuesNumerator / metricValuesDenominator
}

// calculateMetricMean returns the average of the recorded trial values.
// An empty sample set is represented as zero.
func calculateMetricMean(metricMeanValues []float64) float64 {
	if len(metricMeanValues) == 0 {
		return 0
	}
	metricMeanTotal := 0.0
	// Add each sample before dividing by the sample count.
	for _, currentFieldValue := range metricMeanValues {
		metricMeanTotal += currentFieldValue
	}
	return metricMeanTotal / float64(len(metricMeanValues))
}

// calculateMetricMedian returns the middle value from a copy of the trial slice.
// Sorting the copy leaves the caller’s measurement order intact.
func calculateMetricMedian(metricMedianValues []float64) float64 {
	// Handle missing samples before sorting a copy to find the median.
	if len(metricMedianValues) == 0 {
		return 0
	}
	activeSortedValues := append([]float64(nil), metricMedianValues...)
	sort.Float64s(activeSortedValues)
	activeMiddleIndex := len(activeSortedValues) / 2
	if len(activeSortedValues)%2 == 0 {
		return (activeSortedValues[activeMiddleIndex-1] + activeSortedValues[activeMiddleIndex]) / 2
	}
	return activeSortedValues[activeMiddleIndex]
}

// formatMetricValue renders summary numbers with three decimal places.
// The same precision is used in the CSV and Markdown output.
func formatMetricValue(currentFieldValue float64) string {
	// Use a consistent three-decimal display in the summary.
	return strconv.FormatFloat(currentFieldValue, 'f', 3, 64)
}
