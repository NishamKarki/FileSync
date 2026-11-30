package main

import (
	"embed"

	"github.com/wailsapp/wails/v2"
	"github.com/wailsapp/wails/v2/pkg/options"
	"github.com/wailsapp/wails/v2/pkg/options/assetserver"
)

//go:embed all:frontend/dist
var assets embed.FS

// main creates the Wails desktop application and starts its event loop.
func main() {

	// Create the application state before Wails starts lifecycle callbacks.
	app := NewApp()

	// Configure the desktop window, embedded assets, and Go bindings.
	applicationRunError := wails.Run(&options.App{
		Title:  "FileSync",
		Width:  920,
		Height: 700,
		// Serve the compiled frontend from the embedded assets.
		AssetServer: &assetserver.Options{
			Assets: assets,
		},
		BackgroundColour: &options.RGBA{R: 27, G: 38, B: 54, A: 1},
		// Accept file drops only from frontend elements marked as a valid drop target.
		DragAndDrop: &options.DragAndDrop{
			EnableFileDrop:  true,
			CSSDropProperty: "--wails-drop-target",
			CSSDropValue:    "drop",
		},
		// Register the callbacks that own the app's startup and cleanup.
		OnStartup:  app.startup,
		OnShutdown: app.shutdown,
		// Expose the app methods the frontend calls through Wails.
		Bind: []interface{}{
			app,
		},
	})

	// Print the startup failure when Wails cannot run the application.
	if applicationRunError != nil {
		println("Error:", applicationRunError.Error())
	}
}
