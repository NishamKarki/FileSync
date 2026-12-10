//go:build windows

// Santosh Tripathee
// Reads CPU time consumed by the FileSync process on Windows.
//
// This implementation is compiled only on Windows. FileSync uses the returned
// process CPU duration for performance measurements so benchmark logs can
// distinguish actual processor usage from ordinary elapsed wall-clock time.

package main

import (
	"syscall"
	"time"
)

// processCPUTime returns the CPU time used by this process on Windows.
//
// Windows reports process CPU consumption through separate kernel-mode and
// user-mode FILETIME counters. Adding both values gives the total processor
// time consumed by FileSync up to the moment this function is called.
func processCPUTime() time.Duration {
	// Open a handle for the current FileSync process.
	// The process handle is required before Windows can return timing
	// information for this running application.
	currentProcess, processHandleError := syscall.GetCurrentProcess()
	if processHandleError != nil {
		// CPU measurement is diagnostic only, so a failure here should not
		// interrupt synchronization or performance logging.
		return 0
	}

	// Read kernel and user CPU time from the process handle.
	// creationTime and exitTime are required by the Windows API call even
	// though FileSync only needs the kernelTime and userTime measurements.
	var creationTime, exitTime, kernelTime, userTime syscall.Filetime
	if processTimesError := syscall.GetProcessTimes(currentProcess, &creationTime, &exitTime, &kernelTime, &userTime); processTimesError != nil {
		return 0
	}

	// Combine the two Windows FILETIME CPU counters.
	// kernelTime represents CPU time spent in operating-system code on behalf
	// of FileSync, while userTime represents time spent executing application code.
	totalSteps := filetimeSteps(kernelTime) + filetimeSteps(userTime)

	// Convert the Windows counter from 100-nanosecond steps to a Go duration.
	// time.Duration is measured in nanoseconds, so each FILETIME step is
	// multiplied by 100 before returning the result.
	return time.Duration(totalSteps * 100)
}

// filetimeSteps converts a Windows FILETIME value into 100-nanosecond steps.
//
// FILETIME stores one 64-bit counter as separate high and low 32-bit fields.
// Recombining them produces the full Windows timing value used above.
func filetimeSteps(fileTime syscall.Filetime) int64 {
	// Join the high and low 32-bit FILETIME values.
	// Shifting the high portion restores it to the upper half of the 64-bit
	// counter before the low portion is combined with it.
	return int64(fileTime.HighDateTime)<<32 | int64(fileTime.LowDateTime)
}
