// Author: Rabindra Neupane
package main

import (
	"strings"

	"github.com/wailsapp/wails/v2/pkg/runtime"
)

// SystemLogEvent carries a normalized diagnostic log record to the desktop UI.
type SystemLogEvent struct {
	Level   string `json:"level"`
	Source  string `json:"source"`
	Message string `json:"message"`
}

// emitSystemLog forwards a milestone log entry to the frontend when an event context is active.
func (app *App) emitSystemLog(level, source, message string) {
	trimmed := strings.TrimSpace(message)
	if trimmed == "" || app.ctx == nil || app.ctx.Value("events") == nil {
		return
	}
	switch level {
	case "info", "warn", "error":
	default:
		level = "info"
	}
	runtime.EventsEmit(app.ctx, "system-log", SystemLogEvent{
		Level:   level,
		Source:  strings.TrimSpace(source),
		Message: trimmed,
	})
}
