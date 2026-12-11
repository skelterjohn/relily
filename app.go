package main

import (
	"context"
	goruntime "runtime"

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

// SelectLyFiles opens the native "choose files" dialog, letting the user
// multi-select, and returns the chosen absolute paths (empty if
// cancelled).
func (a *App) SelectLyFiles() ([]string, error) {
	return runtime.OpenMultipleFilesDialog(a.ctx, runtime.OpenDialogOptions{
		Title: "Open LilyPond files",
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

// SelectPublishDir opens the native "choose a folder" dialog for setting
// a file's publish destination.
func (a *App) SelectPublishDir() (string, error) {
	return runtime.OpenDirectoryDialog(a.ctx, runtime.OpenDialogOptions{
		Title: "Choose a publish destination",
	})
}

// Platform reports the OS the frontend is running on, so it can decide
// whether to draw its own full-width menubar (Windows/Linux - see
// main.go: Frameless there, since those platforms have no menu bar
// outside the window otherwise) or defer to the native one (macOS, where
// the menu bar is a system-level fixture independent of any window, and
// going frameless would just be throwing away the real title bar for no
// reason).
func (a *App) Platform() string {
	return goruntime.GOOS
}

// Menu builds the native "File" menu, used only on macOS (see main.go) -
// Windows/Linux get an in-app dropdown instead (see App.jsx's FileMenu),
// since a native menu there renders in its own OS-chrome strip that looked
// out of place next to this app's dark theme. Each item just emits a
// runtime event rather than implementing the action itself - "Open..."
// and "Close" need to run the *exact* same logic the in-app + button and
// a tab's x already do (native dialog, POST /api/open; POST /api/close
// against whichever file is focused), and that logic only exists in the
// frontend, which is also the only place that knows which tab is
// currently focused. The frontend listens for these via
// window.runtime.EventsOn (see App.jsx) regardless of platform - inert
// without a native menu to ever emit them.
func (a *App) Menu() *menu.Menu {
	appMenu := menu.NewMenu()
	appMenu.Append(menu.AppMenu())
	fileMenu := appMenu.AddSubmenu("File")
	fileMenu.AddText("Open...", keys.CmdOrCtrl("o"), func(_ *menu.CallbackData) {
		runtime.EventsEmit(a.ctx, "menu:open")
	})
	fileMenu.AddText("Close", keys.CmdOrCtrl("w"), func(_ *menu.CallbackData) {
		runtime.EventsEmit(a.ctx, "menu:close")
	})
	fileMenu.AddSeparator()
	fileMenu.AddText("Publish all", nil, func(_ *menu.CallbackData) {
		runtime.EventsEmit(a.ctx, "menu:publishAll")
	})
	fileMenu.AddSeparator()
	fileMenu.AddText("Defaults...", nil, func(_ *menu.CallbackData) {
		runtime.EventsEmit(a.ctx, "menu:defaults")
	})
	appMenu.Append(menu.EditMenu())

	// GitHub/"Report an issue..." open directly here since they don't touch
	// any frontend state (see App.jsx's HelpMenu, which does the same thing
	// on Windows/Linux) - only "About relily..." needs the event-emit
	// indirection, since that modal lives in React state.
	helpMenu := appMenu.AddSubmenu("Help")
	helpMenu.AddText("GitHub", nil, func(_ *menu.CallbackData) {
		runtime.BrowserOpenURL(a.ctx, "https://github.com/skelterjohn/relily")
	})
	helpMenu.AddText("Report an issue...", nil, func(_ *menu.CallbackData) {
		runtime.BrowserOpenURL(a.ctx, "https://github.com/skelterjohn/relily/issues")
	})
	helpMenu.AddSeparator()
	helpMenu.AddText("About relily...", nil, func(_ *menu.CallbackData) {
		runtime.EventsEmit(a.ctx, "menu:about")
	})
	return appMenu
}
