//go:build !windows

// Santosh Tripathee
//
// Non-Windows builds sample user and system CPU time with getrusage. Performance logging uses the
// change in CPU time over the transfer interval.

package main

import (
	"syscall"
	"time"
)

// processCPUTime returns the CPU time used by this process on non-Windows systems.
//
// CPU time counts the intervals during which the operating
// system actually scheduled FileSync on the processor. Both user-mode work and
// operating-system work performed on behalf of the process are included.
func processCPUTime() time.Duration {
	// Load the active process resource usage from the operating system.
	// Use RUSAGE_SELF to collect the time for this FileSync process without
	// including unrelated applications running on the computer.
	var processResourceUsage syscall.Rusage
	if resourceUsageError := syscall.Getrusage(syscall.RUSAGE_SELF, &processResourceUsage); resourceUsageError != nil {
		// Apply zero when the operating system cannot report process CPU time.
		// Performance logging should not interrupt synchronization just because
		// an optional benchmark measurement is unavailable.
		return 0
	}

	// Add together user-mode and system-mode CPU time. Utime measures time spent executing
	// FileSync code, while Stime measures kernel work performed for this process such as
	// filesystem and network operations.
	return time.Duration(processResourceUsage.Utime.Nano() + processResourceUsage.Stime.Nano())
}
