//go:build windows

// Santosh Tripathee
// Reads CPU time consumed by the FileSync process on Windows.
package main

import (
	"syscall"
	"time"
)

// processCPUTime returns the CPU time used by this process on Windows.
func processCPUTime() time.Duration {
	// Open a handle for the current FileSync process.
	currentProcess, processHandleError := syscall.GetCurrentProcess()
	if processHandleError != nil {
		return 0
	}
	// Read kernel and user CPU time from the process handle.
	var creationTime, exitTime, kernelTime, userTime syscall.Filetime
	if processTimesError := syscall.GetProcessTimes(currentProcess, &creationTime, &exitTime, &kernelTime, &userTime); processTimesError != nil {
		return 0
	}
	// Combine the two Windows FILETIME CPU counters.
	totalSteps := filetimeSteps(kernelTime) + filetimeSteps(userTime)
	// Convert the Windows counter from 100-nanosecond steps to a Go duration.
	return time.Duration(totalSteps * 100)
}

// filetimeSteps converts a Windows FILETIME value into 100-nanosecond steps.
func filetimeSteps(fileTime syscall.Filetime) int64 {
	// Join the high and low 32-bit FILETIME values.
	return int64(fileTime.HighDateTime)<<32 | int64(fileTime.LowDateTime)
}
