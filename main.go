// The desktop entry point connects the embedded frontend to one application instance.
// Wails invokes the startup and shutdown callbacks at the window lifecycle boundaries.

package main

import (
	"embed"

	"github.com/wailsapp/wails/v2"
	"github.com/wailsapp/wails/v2/pkg/options"
	"github.com/wailsapp/wails/v2/pkg/options/assetserver"
)

//go:embed all:frontend/dist
var embeddedFrontendAssets embed.FS

// main binds one FileSync instance to the desktop window and passes the bundled
// frontend to Wails. The application callbacks open and release local services.
func main() {

	// Create the application state before Wails starts lifecycle callbacks.
	fileSyncApplication := NewApp()

	// Centralize the Wails configuration where the frontend and Go state meet.
	applicationRunError := wails.Run(&options.App{
		Title:  "FileSync",
		Width:  920,
		Height: 700,
		// Serve the compiled frontend from the embedded assets.
		AssetServer: &assetserver.Options{
			Assets: embeddedFrontendAssets,
		},
		BackgroundColour: &options.RGBA{R: 27, G: 38, B: 54, A: 1},
		// Accept file drops only from frontend elements marked as a valid drop target.
		DragAndDrop: &options.DragAndDrop{
			EnableFileDrop:  true,
			CSSDropProperty: "--wails-drop-target",
			CSSDropValue:    "drop",
		},
		// Register the callbacks that own the app's startup and cleanup.
		OnStartup:  fileSyncApplication.startup,
		OnShutdown: fileSyncApplication.shutdown,
		// Expose the app methods the frontend calls through Wails.
		Bind: []interface{}{
			fileSyncApplication,
		},
	})

	// Print the startup failure when Wails cannot run the application.
	if applicationRunError != nil {
		println("Error:", applicationRunError.Error())
	}
}
