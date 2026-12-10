// Author: Rabindra Neupane

// Backend diagnostics are published to the monitoring UI with their source and severity.
// Logging is tied to the running application context.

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
func (fileSyncApplication *App) emitSystemLog(currentLogLevel, currentEventSource, currentStatusMessage string) {
	// Remove surrounding whitespace before deciding whether there is anything
	// meaningful to send to the System Log.
	systemLogTrimmed := strings.TrimSpace(currentStatusMessage)

	// Skip empty messages and calls made before the Wails event context exists.
	// Backend work can still continue normally even when the desktop UI is not active.
	if systemLogTrimmed == "" || fileSyncApplication.wailsRuntimeContext == nil || fileSyncApplication.wailsRuntimeContext.Value("events") == nil {
		return
	}

	// Limit emitted severity values to the levels understood by the frontend.
	// Unknown values fall back to info rather than introducing an unsupported state.
	switch currentLogLevel {
	case "info", "warn", "error":
	default:
		currentLogLevel = "info"
	}

	// Emit one normalized event. Source is trimmed separately so UI labels do not
	// contain accidental leading or trailing whitespace.
	runtime.EventsEmit(fileSyncApplication.wailsRuntimeContext, "system-log", SystemLogEvent{
		Level:   currentLogLevel,
		Source:  strings.TrimSpace(currentEventSource),
		Message: systemLogTrimmed,
	})
}
