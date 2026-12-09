package main

import (
	"context"

	"github.com/wailsapp/wails/v2/pkg/menu"
	"github.com/wailsapp/wails/v2/pkg/menu/keys"
	"github.com/wailsapp/wails/v2/pkg/runtime"
)

// App is bound to the frontend running inside the Wails window, giving it
// access to things a plain browser tab can't do - right now just the native
// file dialog, since a dropped/selected File object in a regular browser
// never exposes its absolute disk path.
type App struct {
	ctx context.Context
}

func NewApp() *App {
	return &App{}
}

func (a *App) startup(ctx context.Context) {
	a.ctx = ctx
}

// SelectLyFile opens the native "choose a file" dialog and returns the
// chosen absolute path, or "" if the user cancelled.
func (a *App) SelectLyFile() (string, error) {
	return runtime.OpenFileDialog(a.ctx, runtime.OpenDialogOptions{
		Title: "Open a LilyPond file",
		Filters: []runtime.FileFilter{
			{DisplayName: "LilyPond files (*.ly, *.ily)", Pattern: "*.ly;*.ily"},
			{DisplayName: "All files (*.*)", Pattern: "*.*"},
		},
	})
}

// SelectLilypondBinary opens the native "choose a file" dialog filtered for
// an executable, for adding a LilyPond install the version picker didn't
// auto-discover.
func (a *App) SelectLilypondBinary() (string, error) {
	return runtime.OpenFileDialog(a.ctx, runtime.OpenDialogOptions{
		Title: "Select a lilypond executable",
		Filters: []runtime.FileFilter{
			{DisplayName: "Programs (*.exe)", Pattern: "*.exe"},
			{DisplayName: "All files (*.*)", Pattern: "*.*"},
		},
	})
}

// Menu builds the native "File" menu. Each item just emits a runtime event
// rather than implementing the action itself - "Open..." and "Close" need
// to run the *exact* same logic the + button and a tab's × already do
// (native dialog, POST /api/open; POST /api/close against whichever file
// is focused), and that logic only exists in the frontend, which is also
// the only place that knows which tab is currently focused. The frontend
// listens for these via window.runtime.EventsOn (see App.jsx).
func (a *App) Menu() *menu.Menu {
	appMenu := menu.NewMenu()
	fileMenu := appMenu.AddSubmenu("File")
	fileMenu.AddText("Open...", keys.CmdOrCtrl("o"), func(_ *menu.CallbackData) {
		runtime.EventsEmit(a.ctx, "menu:open")
	})
	fileMenu.AddText("Close", keys.CmdOrCtrl("w"), func(_ *menu.CallbackData) {
		runtime.EventsEmit(a.ctx, "menu:close")
	})
	fileMenu.AddSeparator()
	fileMenu.AddText("Defaults...", nil, func(_ *menu.CallbackData) {
		runtime.EventsEmit(a.ctx, "menu:defaults")
	})
	return appMenu
}
