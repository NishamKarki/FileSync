// The desktop entry point embeds the compiled frontend and gives Wails the app instance, window
// options, and lifecycle callbacks.

package main

import (
	"embed"

	"github.com/wailsapp/wails/v2"
	"github.com/wailsapp/wails/v2/pkg/options"
	"github.com/wailsapp/wails/v2/pkg/options/assetserver"
)

//go:embed all:frontend/dist
var embeddedFrontendAssets embed.FS

// main hands Wails the desktop configuration and a bound App instance, then runs the desktop event
// loop.
func main() {

	// Set up the application state before Wails starts lifecycle callbacks.
	fileSyncApp := NewFileSyncApp()

	// ConfigureDeviceRegistryRole the desktop window, embedded assets, and Go bindings.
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
		// Install the callbacks that own the app's startup and cleanup.
		OnStartup:  fileSyncApp.startFileSyncServices,
		OnShutdown: fileSyncApp.shutdownFileSyncServices,
		// Expose the app methods the frontend calls through Wails.
		Bind: []interface{}{
			fileSyncApp,
		},
	})

	// Print the startup failure when Wails cannot run the application.
	if applicationRunError != nil {
		println("Error:", applicationRunError.Error())
	}
}
