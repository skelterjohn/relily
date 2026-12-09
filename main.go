package main

import (
	"log"
	"runtime"

	"github.com/wailsapp/wails/v2"
	"github.com/wailsapp/wails/v2/pkg/options"
	"github.com/wailsapp/wails/v2/pkg/options/assetserver"
)

// relily is a single binary: the window, the HTTP handlers, the file
// watcher, and the embedded frontend (frontend/dist, embedded in server.go)
// all live in one process now. An earlier version split this into a thin
// Wails shell that spawned a separate server binary as a child process and
// reverse-proxied to it - useful for running the server standalone in a
// browser, but it meant two build artifacts to keep in sync, a
// subprocess-spawning dance, and a console-hiding workaround for the child
// process. Collapsing it into one binary removes all of that; setupApp's
// plain TCP listener (see setup.go) preserves the "also reachable from a
// regular browser tab" capability on its own.
func main() {
	mux := setupApp()

	app := NewApp()
	appOptions := &options.App{
		Title:  "relily",
		Width:  1100,
		Height: 850,
		AssetServer: &assetserver.Options{
			Handler: mux,
		},
		OnStartup: app.startup,
		Bind: []interface{}{
			app,
		},
	}

	// macOS's menu bar is a system-level fixture outside any window -
	// going frameless there would just throw away a real, properly-placed
	// title bar for no reason, so it gets the native menu (app.Menu())
	// instead. Windows/Linux have no menu bar unless a window supplies
	// one, and a native one there rendered in its own OS-chrome strip
	// that looked out of place next to this app's dark theme - so there,
	// no title bar at all; the frontend draws its own full-width menubar
	// instead (see App.jsx's .menubar), which doubles as the drag handle
	// via CSSDragProperty/CSSDragValue (values given explicitly here even
	// though they're also Wails' own defaults, so this doesn't silently
	// break if that ever changes upstream).
	if runtime.GOOS == "darwin" {
		appOptions.Menu = app.Menu()
	} else {
		appOptions.Frameless = true
		appOptions.CSSDragProperty = "--wails-draggable"
		appOptions.CSSDragValue = "drag"
	}

	if err := wails.Run(appOptions); err != nil {
		log.Fatal(err)
	}
}
