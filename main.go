package main

import (
	"log"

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
	err := wails.Run(&options.App{
		Title:  "relily",
		Width:  1100,
		Height: 850,
		AssetServer: &assetserver.Options{
			Handler: mux,
		},
		// No native title bar - the frontend draws its own full-width
		// menubar instead (see App.jsx's .menubar), which doubles as the
		// drag handle via the CSSDragProperty/CSSDragValue below (their
		// values here are also Wails' own defaults - spelled out so this
		// doesn't silently break if that ever changes upstream).
		Frameless:       true,
		CSSDragProperty: "--wails-draggable",
		CSSDragValue:    "drag",
		OnStartup:       app.startup,
		Bind: []interface{}{
			app,
		},
	})
	if err != nil {
		log.Fatal(err)
	}
}
