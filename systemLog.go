// Author: Rabindra Neupane
//
// Backend services send normalized diagnostic events to the desktop System Log. The helper trims
// the message and emits it only when the Wails event context is available.

package main

import (
	"strings"

	"github.com/wailsapp/wails/v2/pkg/runtime"
)

// SystemLogEvent contains a normalized diagnostic log record to the desktop UI.
//
// LogSeverityLevel drives presentation in the frontend. LogSourceSubsystem identifies the
// subsystem that produced it, and Message contains the user-readable detail.
type SystemLogEvent struct {
	LogSeverityLevel   string `json:"level"`
	LogSourceSubsystem string `json:"source"`
	SystemLogMessage   string `json:"message"`
}

// emitSystemLog delivers a diagnostic event through Wails when an event context exists.
//
// Send a consistent event shape to the desktop log after trimming user-visible fields and
// confirming that the frontend can receive events.
func (fileSyncApp *App) emitSystemLog(logSeverityLevel, logSourceSubsystem, operationMessageText string) {
	// Remove surrounding whitespace before deciding whether there is anything
	// meaningful to send to the System Log.
	trimmedInputText := strings.TrimSpace(operationMessageText)

	// A blank message has no log entry. Calls made without an active Wails event context also
	// return immediately so backend services can run before the UI is ready.
	if trimmedInputText == "" || fileSyncApp.desktopRuntimeContext == nil || fileSyncApp.desktopRuntimeContext.Value("events") == nil {
		return
	}

	// Cap emitted severity values to the levels understood by the frontend. Unknown values fall
	// back to info rather than introducing an unsupported state.
	switch logSeverityLevel {
	case "info", "warn", "error":
	default:
		logSeverityLevel = "info"
	}

	// Publish one normalized event. Source is trimmed separately so UI labels do not contain
	// accidental leading or trailing whitespace.
	runtime.EventsEmit(fileSyncApp.desktopRuntimeContext, "system-log", SystemLogEvent{
		LogSeverityLevel:   logSeverityLevel,
		LogSourceSubsystem: strings.TrimSpace(logSourceSubsystem),
		SystemLogMessage:   trimmedInputText,
	})
}
