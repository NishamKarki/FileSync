//go:build !windows

// Author: Rabindra Neupane
// Non-Windows builds keep the Settings API available without adding a platform tray dependency.
package main

// startSystemTray is intentionally empty on platforms without the Windows tray implementation.
func (app *App) startSystemTray() {}
