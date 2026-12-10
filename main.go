// Desktop launcher wiring embedded frontend assets to the Go App backend
// through Wails window lifecycle hooks.

package main

import (
	"embed"

	"github.com/wailsapp/wails/v2"
	"github.com/wailsapp/wails/v2/pkg/options"
	"github.com/wailsapp/wails/v2/pkg/options/assetserver"
)

//go:embed all:frontend/dist
var bundledUiAssets embed.FS

// main instantiates the FileSync backend controller, configures the Wails
// desktop shell, and starts the native event loop.
func main() {
	// Construct the stateful App coordinator prior to binding lifecycle hooks.
	desktopAppHost := NewApp()

	// Configure window dimensions, embedded asset serving, drag-and-drop CSS
	// filtering, and Go-to-TypeScript method bindings.
	wailsLaunchErr := wails.Run(&options.App{
		Title:  "FileSync",
		Width:  920,
		Height: 700,
		AssetServer: &assetserver.Options{
			Assets: bundledUiAssets,
		},
		BackgroundColour: &options.RGBA{R: 27, G: 38, B: 54, A: 1},
		DragAndDrop: &options.DragAndDrop{
			// Restrict dropped file acceptance to DOM regions carrying the drop token.
			EnableFileDrop:  true,
			CSSDropProperty: "--wails-drop-target",
			CSSDropValue:    "drop",
		},
		OnStartup:  desktopAppHost.startup,
		OnShutdown: desktopAppHost.shutdown,
		Bind: []interface{}{
			desktopAppHost,
		},
	})

	// Report any fatal Wails initialization failure directly to standard output.
	if wailsLaunchErr != nil {
		println("Error:", wailsLaunchErr.Error())
	}
}
