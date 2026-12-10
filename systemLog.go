// Author: Rabindra Neupane
//
// Lightweight bridge between backend activity and the desktop System Log UI.
//
// Backend code can emit normalized diagnostic milestones without depending on
// frontend implementation details. Empty messages are ignored, log levels are
// constrained to the supported set, and events are sent only when the Wails
// runtime context is active.

package main

import (
	"strings"

	"github.com/wailsapp/wails/v2/pkg/runtime"
)

// SystemLogEvent carries a normalized diagnostic log record to the desktop UI.
//
// Level controls how the frontend presents the event, Source identifies the
// subsystem that produced it, and Message contains the user-readable detail.
type SystemLogEvent struct {
	Level   string `json:"level"`
	Source  string `json:"source"`
	Message string `json:"message"`
}

// emitSystemLog forwards a milestone log entry to the frontend when an event context is active.
//
// This helper keeps backend logging calls simple while enforcing a predictable
// event shape for the UI. It also prevents blank entries or events emitted
// before the Wails runtime is ready.
func (app *App) emitSystemLog(level, source, message string) {
	// Remove surrounding whitespace before deciding whether there is anything
	// meaningful to send to the System Log.
	trimmed := strings.TrimSpace(message)

	// Skip empty messages and calls made before the Wails event context exists.
	// Backend work can still continue normally even when the desktop UI is not active.
	if trimmed == "" || app.ctx == nil || app.ctx.Value("events") == nil {
		return
	}

	// Limit emitted severity values to the levels understood by the frontend.
	// Unknown values fall back to info rather than introducing an unsupported state.
	switch level {
	case "info", "warn", "error":
	default:
		level = "info"
	}

	// Emit one normalized event. Source is trimmed separately so UI labels do not
	// contain accidental leading or trailing whitespace.
	runtime.EventsEmit(app.ctx, "system-log", SystemLogEvent{
		Level:   level,
		Source:  strings.TrimSpace(source),
		Message: trimmed,
	})
}
