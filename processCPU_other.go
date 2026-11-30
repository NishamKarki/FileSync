//go:build !windows

// Santosh Tripathee
// Reads CPU time consumed by the FileSync process on macOS and Linux.
package main

import (
	"syscall"
	"time"
)

// processCPUTime returns the CPU time used by this process on non-Windows systems.
func processCPUTime() time.Duration {
	// Read the current process resource usage from the operating system.
	var resourceUsage syscall.Rusage
	if resourceUsageError := syscall.Getrusage(syscall.RUSAGE_SELF, &resourceUsage); resourceUsageError != nil {
		// Use zero when the operating system cannot report process CPU time.
		return 0
	}
	// Combine user-mode and system-mode CPU time.
	return time.Duration(resourceUsage.Utime.Nano() + resourceUsage.Stime.Nano())
}
