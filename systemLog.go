// Author: Rabindra Neupane
//
// Structured diagnostic event publisher that forwards normalized backend logs
// to the Wails frontend monitoring store when a UI runtime context is active.

package main

import (
	"strings"

	"github.com/wailsapp/wails/v2/pkg/runtime"
)

// SystemLogEvent defines the JSON payload delivered on the "system-log" Wails
// event channel for live diagnostics in the desktop interface.
type SystemLogEvent struct {
	Level   string `json:"level"`
	Source  string `json:"source"`
	Message string `json:"message"`
}

// emitSystemLog normalizes severity and whitespace on logDetailText and emits
// a "system-log" event whenever the Wails runtime event bus is initialized.
func (syncAppHost *App) emitSystemLog(severityTag, originSubsystem, logDetailText string) {
	// Drop blank messages or calls executed outside an active Wails UI session.
	cleanDetailText := strings.TrimSpace(logDetailText)
	if cleanDetailText == "" || syncAppHost.wailsRuntimeContext == nil || syncAppHost.wailsRuntimeContext.Value("events") == nil {
		return
	}

	// Coerce any unrecognized severity label to "info" for UI consistency.
	switch severityTag {
	case "info", "warn", "error":
	default:
		severityTag = "info"
	}

	// Publish the structured log record onto the Wails frontend event bus.
	runtime.EventsEmit(syncAppHost.wailsRuntimeContext, "system-log", SystemLogEvent{
		Level:   severityTag,
		Source:  strings.TrimSpace(originSubsystem),
		Message: cleanDetailText,
	})
}
