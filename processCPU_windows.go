//go:build windows

// Author: Santosh Tripathee
//
// Windows builds inspect process kernel and user FILETIME counters to measure
// actual CPU work separately from wall-clock network wait intervals.

package main

import (
	"syscall"
	"time"
)

// combineWinTicks merges the split 32-bit high and low fields of a Windows
// FILETIME structure into a single signed 64-bit 100-nanosecond tick count.
func combineWinTicks(winFileTimeVal syscall.Filetime) int64 {
	// Shift the high 32-bit word into the upper bits and OR the low word
	// so the full 64-bit tick counter can be summed cleanly.
	return int64(winFileTimeVal.HighDateTime)<<32 | int64(winFileTimeVal.LowDateTime)
}

// processCPUTime queries Windows process timing counters and returns the
// combined user-mode and kernel-mode processor duration for FileSync.
//
// Any OS lookup failure yields zero duration so diagnostic instrumentation
// never disrupts normal synchronization tasks.
func processCPUTime() time.Duration {
	// Acquire a pseudo-handle referencing the active FileSync process before
	// requesting kernel-maintained timing statistics.
	winProcHandle, procOpenErr := syscall.GetCurrentProcess()
	if procOpenErr != nil {
		return 0
	}

	// Declare the four FILETIME outputs required by GetProcessTimes; only
	// kernel and user counters are retained after the call returns.
	var procStartStamp, procExitStamp, kernelCpuStamp, userCpuStamp syscall.Filetime
	if procTimesErr := syscall.GetProcessTimes(winProcHandle, &procStartStamp, &procExitStamp, &kernelCpuStamp, &userCpuStamp); procTimesErr != nil {
		// Abort telemetry collection silently when Windows rejects the query.
		return 0
	}

	// Aggregate kernel and user 100-nanosecond ticks and scale by 100 to
	// produce a standard Go nanosecond duration.
	summedCpuTicks := combineWinTicks(kernelCpuStamp) + combineWinTicks(userCpuStamp)
	return time.Duration(summedCpuTicks * 100)
}
