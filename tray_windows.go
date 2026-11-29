//go:build windows

// Author: Rabindra Neupane
// Windows tray support keeps FileSync reachable when users choose close-to-tray behavior.
package main

import (
	_ "embed"
	"sync"

	"github.com/getlantern/systray"
	"github.com/wailsapp/wails/v2/pkg/runtime"
)

//go:embed build/windows/icon.ico
var trayIcon []byte

var trayStartOnce sync.Once

// startSystemTray creates one Windows notification-area menu for reopening or quitting FileSync.
func (app *App) startSystemTray() {
	// Start once because Wails startup can be re-entered during development reloads.
	trayStartOnce.Do(func() {
		go systray.Run(func() {
			// Set the recognizable FileSync icon and a compact user-facing menu.
			systray.SetIcon(trayIcon)
			systray.SetTitle("FileSync")
			systray.SetTooltip("FileSync is running")
			openItem := systray.AddMenuItem("Open FileSync", "Show the FileSync window")
			systray.AddSeparator()
			quitItem := systray.AddMenuItem("Quit FileSync", "Stop FileSync and close the application")
			go func() {
				for {
					select {
					case <-openItem.ClickedCh:
						// Restore the app window without restarting local networking services.
						runtime.WindowUnminimise(app.ctx)
						runtime.WindowShow(app.ctx)
					case <-quitItem.ClickedCh:
						// Mark the deliberate quit so the Wails close callback does not hide the window again.
						app.allowApplicationQuit.Store(true)
						systray.Quit()
						runtime.Quit(app.ctx)
						return
					}
				}
			}()
		}, func() {})
	})
}
