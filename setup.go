//go:build !bindings

package main

import (
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
)

// setupApp does the real startup work - resolving the active lilypond
// version, building the initial scores, starting the watcher, and opening a
// plain TCP listener alongside the handler the Wails window uses directly
// (so the app also stays reachable from a regular browser tab or Vite's dev
// proxy, not just the native window).
//
// Gated behind !bindings: `wails build` compiles and actually runs a
// "bindings"-tagged build just to reflect over main.go's Bind list (see
// setup_bindings.go) - a build machine without a LilyPond install would
// otherwise fail here (no lilypond found) before Wails ever got to that
// step, the same class of bug the old subprocess-spawning version of this
// app hit for the same reason.
func setupApp() http.Handler {
	port := flag.Int("port", 8787, "port to also serve plain HTTP on (for a browser tab, or Vite's dev proxy)")
	lilypondPath := flag.String("lilypond", "", "path to the lilypond binary (auto-detected if omitted)")
	flag.Parse()

	files := flag.Args()
	abs := make([]string, len(files))
	for i, f := range files {
		a, err := filepath.Abs(f)
		if err != nil {
			log.Fatalf("resolving %s: %v", f, err)
		}
		abs[i] = a
	}

	// No files on the command line (the common case once the app is
	// installed - it's launched by its shortcut/icon, not a terminal): fall
	// back to whatever was open last time, each with its own saved
	// lily/format (see openfiles.go) - restored onto the scores below once
	// they exist, not here (restoreOpenFiles only needs the path list).
	var restored []openFileEntry
	if len(abs) == 0 {
		restored = restoreOpenFiles()
		for _, e := range restored {
			abs = append(abs, e.Path)
		}
	}
	if len(abs) == 0 {
		log.Printf("no files given on startup; open one with the + button")
	}

	vc, err := newDocConfig(*lilypondPath)
	if err != nil {
		log.Fatalf("setting up lilypond versions: %v", err)
	}
	lily := vc.activePath()
	if lily == "" {
		log.Fatalf("no lilypond installation found or configured; pass -lilypond /path/to/lilypond")
	}
	log.Printf("using lilypond: %s", lily)

	scores := newScoreSet(docSettings{
		Lily:          lily,
		WantFormat:    vc.formatValue(),
		PublishTo:     vc.publishToValue(),
		Zoom:          vc.zoomValue(),
		StretchToFit:  vc.stretchToFitValue(),
		Paging:        vc.pagingValue(),
		PageTurnAfter: vc.pageTurnAfterValue(),
	}, abs)
	// Apply each restored file's own saved settings on top of the defaults
	// open() just seeded it with - only when restoring (not for files
	// passed as plain CLI args, which always start from the current
	// defaults).
	for _, e := range restored {
		sc, ok := scores.get(e.Path)
		if !ok {
			continue
		}
		if e.Lily != "" {
			sc.setLily(e.Lily)
		}
		if e.Format != "" {
			sc.setWantFormat(e.Format)
		}
		if e.PublishTo != "" {
			sc.setPublishTo(e.PublishTo)
		}
		if e.Zoom > 0 {
			sc.setZoom(e.Zoom)
		}
		sc.setStretchToFit(e.StretchToFit)
		if e.Paging != "" {
			sc.setPaging(e.Paging)
		}
		if e.PageTurnAfter != "" {
			sc.setPageTurnAfter(e.PageTurnAfter)
		}
		sc.setScrollPosition(e.ScrollTop, e.ScrollLeft)
	}
	srv := newServer(scores, vc)

	w, err := newWatcher(scores)
	if err != nil {
		log.Fatalf("starting watcher: %v", err)
	}
	srv.watchDir = w.watchDir
	scores.setWatchHook(w.watchDir)
	go w.run()

	go scores.buildAll()

	mux := srv.Mux()

	go func() {
		addr := fmt.Sprintf("localhost:%d", *port)
		log.Printf("also serving at http://%s", addr)
		if err := http.ListenAndServe(addr, mux); err != nil {
			log.Printf("plain http listener: %v", err)
		}
	}()

	return mux
}

// restoreOpenFiles loads the previously-open file set (see openfiles.go),
// dropping any that no longer exist on disk - e.g. moved or deleted since
// the app last ran.
func restoreOpenFiles() []openFileEntry {
	var out []openFileEntry
	for _, e := range loadOpenFiles() {
		if _, err := os.Stat(e.Path); err == nil {
			out = append(out, e)
		} else {
			log.Printf("skipping previously-open file that no longer exists: %s", e.Path)
		}
	}
	return out
}
