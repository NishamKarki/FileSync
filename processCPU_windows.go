//go:build windows

// Santosh Tripathee
//
// The Windows implementation samples cumulative process CPU time so performance logging can
// calculate usage across two samples.

package main

import (
	"syscall"
	"time"
)

// processCPUTime reports the CPU time used by this process on Windows.
//
// Windows provides process CPU consumption through separate kernel-mode and user-mode FILETIME
// counters. Adding both values gives the total processor time consumed by FileSync up to the
// moment this function is called.
func processCPUTime() time.Duration {
	// Open a handle for the current FileSync process.
	// The process handle is required before Windows can return timing
	// information for this running application.
	currentProcessHandle, processHandleError := syscall.GetCurrentProcess()
	if processHandleError != nil {
		// CPU measurement is diagnostic only, so a failure here should not
		// interrupt synchronization or performance logging.
		return 0
	}

	// Read kernel and user CPU time from the process handle.
	// creationTime and exitTime are required by the Windows API call even
	// though FileSync only needs the kernelTime and userTime measurements.
	var processCreationTime, processExitTime, processKernelTime, processUserTime syscall.Filetime
	if processTimesError := syscall.GetProcessTimes(currentProcessHandle, &processCreationTime, &processExitTime, &processKernelTime, &processUserTime); processTimesError != nil {
		return 0
	}

	// Add together the two Windows FILETIME CPU counters. kernelTime represents CPU time spent in
	// operating-system code on behalf of FileSync, while userTime represents time spent executing
	// application code.
	totalPreparationSteps := convertFiletimeToTicks(processKernelTime) + convertFiletimeToTicks(processUserTime)

	// Translate the Windows counter from 100-nanosecond steps to a Go duration. time.Duration is
	// measured in nanoseconds, so each FILETIME step is multiplied by 100 before returning the
	// result.
	return time.Duration(totalPreparationSteps * 100)
}

// convertFiletimeToTicks translates a Windows FILETIME value into 100-nanosecond steps.
//
// FILETIME records one 64-bit counter as separate high and low 32-bit fields. Recombining them
// produces the full Windows timing value used above.
func convertFiletimeToTicks(windowsFileTime syscall.Filetime) int64 {
	// Join the high and low 32-bit FILETIME values.
	// Shifting the high portion restores it to the upper half of the 64-bit
	// counter before the low portion is combined with it.
	return int64(windowsFileTime.HighDateTime)<<32 | int64(windowsFileTime.LowDateTime)
}
