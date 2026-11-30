// Author: Rabindra Neupane
package main

import (
	"strings"

	"github.com/wailsapp/wails/v2/pkg/runtime"
)

// SystemLogEvent describes one important backend milestone for the desktop log viewer.
type SystemLogEvent struct {
	Level   string `json:"level"`
	Source  string `json:"source"`
	Message string `json:"message"`
}

// emitSystemLog sends a concise diagnostic event without affecting backend work.
func (app *App) emitSystemLog(level, source, message string) {
	// Skip empty messages and headless test contexts that do not provide Wails events.
	message = strings.TrimSpace(message)
	if message == "" || app.ctx == nil || app.ctx.Value("events") == nil {
		return
	}
	// Normalize unexpected levels so the frontend always receives a supported severity.
	switch level {
	case "info", "warn", "error":
	default:
		level = "info"
	}
	// Emit only milestone-level information; callers avoid secrets and per-chunk messages.
	runtime.EventsEmit(app.ctx, "system-log", SystemLogEvent{
		Level:   level,
		// Trim the source label so the log can display it consistently.
		Source:  strings.TrimSpace(source),
		Message: message,
	})
}
