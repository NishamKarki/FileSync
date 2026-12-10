//go:build !windows

// Author: Santosh Tripathee

// The benchmark uses the fallback process CPU timing on non-Windows builds.
// This implementation keeps the timing interface available across build targets.

package main

import (
	"syscall"
	"time"
)

// processCPUTime returns the CPU time used by this process on non-Windows systems.
//
// CPU time is different from elapsed time: it measures how long the operating
// system actually scheduled FileSync on the processor. Both user-mode work and
// operating-system work performed on behalf of the process are included.
func processCPUTime() time.Duration {
	// Read the current process resource usage from the operating system.
	// RUSAGE_SELF limits the measurement to this FileSync process rather than
	// including unrelated applications running on the computer.
	var resourceUsage syscall.Rusage
	if resourceUsageError := syscall.Getrusage(syscall.RUSAGE_SELF, &resourceUsage); resourceUsageError != nil {
		// Use zero when the operating system cannot report process CPU time.
		// Performance logging should not interrupt synchronization just because
		// an optional benchmark measurement is unavailable.
		return 0
	}

	// Combine user-mode and system-mode CPU time.
	// Utime measures time spent executing FileSync code, while Stime measures
	// kernel work performed for this process such as filesystem and network operations.
	return time.Duration(resourceUsage.Utime.Nano() + resourceUsage.Stime.Nano())
}
