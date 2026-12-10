//go:build !windows

// Author: Santosh Tripathee
//
// Non-Windows platforms query POSIX resource accounting counters so benchmark
// telemetry still captures processor consumption without Windows APIs.

package main

import (
	"syscall"
	"time"
)

// processCPUTime samples cumulative user and kernel processor duration for
// the running process on Unix-like operating systems.
//
// When the platform refuses or fails the resource query, the helper returns
// zero rather than aborting transfer or metric pipelines.
func processCPUTime() time.Duration {
	// Allocate a resource accounting struct scoped strictly to this process
	// so sibling desktop applications never skew FileSync telemetry.
	var procUsageStats syscall.Rusage
	if usageReadErr := syscall.Getrusage(syscall.RUSAGE_SELF, &procUsageStats); usageReadErr != nil {
		// Fall back to zero duration when kernel accounting is unavailable
		// because CPU telemetry is purely diagnostic.
		return 0
	}

	// Sum user-space execution nanoseconds with kernel-space system call time
	// to reflect total processor effort spent on FileSync work.
	return time.Duration(procUsageStats.Utime.Nano() + procUsageStats.Stime.Nano())
}
