package main

import (
	"embed"
	"encoding/json"
	"io"
	"io/fs"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
)

// The frontend is a Vite + React app; `npm run build` in frontend/ must
// have been run before `go build`/`go run`, since go:embed needs these
// files to exist at Go build time (see README.md).
//
//go:embed frontend/dist
var distFS embed.FS

// server exposes the current build state over HTTP. The frontend polls
// /api/files rather than being pushed notifications over a persistent
// connection (an earlier SSE-based version of this kept producing delivery
// issues under concurrent rebuilds - buffer overflows, and failures that
// were hard to reproduce outside the real Wails webview) - polling is
// trivially robust and just as responsive at this scale.
type server struct {
	scores   *scoreSet
	config   *docConfig
	watchDir func(string) error // set by main() once the watcher exists
}

func newServer(scores *scoreSet, config *docConfig) *server {
	return &server{scores: scores, config: config}
}

// Mux builds the handler once - used both as the Wails window's
// AssetServer.Handler (in-process, no network hop) and as a plain
// http.ListenAndServe target so the app stays reachable from a regular
// browser tab or Vite's dev proxy, not just the native window.
func (s *server) Mux() http.Handler {
	dist, err := fs.Sub(distFS, "frontend/dist")
	if err != nil {
		log.Fatalf("frontend build not found (did you run `npm run build` in frontend/?): %v", err)
	}

	mux := http.NewServeMux()
	mux.Handle("/", http.FileServerFS(dist))
	mux.HandleFunc("/api/files", s.handleFiles)
	mux.HandleFunc("/api/svg", s.handleSVG)
	mux.HandleFunc("/api/pdf", s.handlePDF)
	mux.HandleFunc("/api/log", s.handleLog)
	mux.HandleFunc("/api/open", s.handleOpen)
	mux.HandleFunc("/api/close", s.handleClose)
	mux.HandleFunc("/api/reorder", s.handleReorder)
	mux.HandleFunc("/api/format", s.handleFormat)
	mux.HandleFunc("/api/lilypond", s.handleLilypondList)
	mux.HandleFunc("/api/lilypond/active", s.handleLilypondActive)
	mux.HandleFunc("/api/lilypond/add", s.handleLilypondAdd)
	mux.HandleFunc("/api/defaults/apply-all", s.handleDefaultsApplyAll)
	mux.HandleFunc("/api/publish", s.handlePublishPath)
	mux.HandleFunc("/api/publish/run", s.handlePublishRun)
	mux.HandleFunc("/api/publish/all", s.handlePublishAll)
	mux.HandleFunc("/api/zoom", s.handleZoom)
	mux.HandleFunc("/api/paging", s.handlePaging)
	mux.HandleFunc("/api/scroll", s.handleScroll)
	mux.HandleFunc("/debug/goroutines", handleDebugGoroutines)
	mux.HandleFunc("/debug/log", handleDebugLog)
	return mux
}

// handleDebugGoroutines dumps every goroutine's stack. Diagnostic aid,
// kept around rather than removed after use: goroutines each run
// independently, so even if e.g. a request handler's own goroutine is
// deadlocked forever on a mutex, this endpoint's own handler is
// unaffected and still answers normally - useful for telling a Go-side
// deadlock apart from a frontend/JS one the next time something looks
// hung (as it did for a reported permanent hang on closing a PDF doc,
// which this ruled out as a backend issue - see destroyPdfDoc in
// App.jsx for where that one actually was).
func handleDebugGoroutines(w http.ResponseWriter, r *http.Request) {
	buf := make([]byte, 1<<20)
	n := runtime.Stack(buf, true)
	w.Header().Set("Content-Type", "text/plain")
	w.Write(buf[:n])
}

// handleDebugLog is a stand-in for devtools console access, which has
// been unreachable so far in this environment (WebView2's remote-debugging
// flags haven't taken effect). The frontend's console.log/warn/error are
// mirrored here (see consoleBridge.js) so frontend output still shows up
// somewhere readable - this process' own stdout - rather than a devtools
// console nobody can open.
func handleDebugLog(w http.ResponseWriter, r *http.Request) {
	b, _ := io.ReadAll(r.Body)
	log.Printf("[frontend] %s", b)
	w.WriteHeader(http.StatusNoContent)
}

type fileInfo struct {
	Path          string  `json:"path"`
	Name          string  `json:"name"`
	Pages         int     `json:"pages"`
	Error         string  `json:"error,omitempty"`
	Building      bool    `json:"building"`
	Format        string  `json:"format"` // "svg" or "pdf" - whichever this file was last (or is currently being) built with
	Rev           int     `json:"rev"`    // bumped every build attempt, so the frontend can tell "a rebuild just finished" from "nothing changed" without diffing content
	Zoom          int     `json:"zoom"`   // percentage; always normalized (never the raw 0 "unset" value - see score.zoomValue), so the frontend never needs its own default
	StretchToFit  bool    `json:"stretchToFit"`
	Paging        string  `json:"paging"`        // "vertical" or "horizontal"; always normalized (never "" - see score.pagingValue)
	PageTurnAfter string  `json:"pageTurnAfter"` // "odd" or "even"; always normalized (never "" - see score.pageTurnAfterValue)
	ScrollTop     float64 `json:"scrollTop"`     // last-reported viewer scroll position, in CSS pixels - see score.scrollTop's own comment for why this isn't part of the zoom/paging/... block above
	ScrollLeft    float64 `json:"scrollLeft"`
}

func (s *server) handleFiles(w http.ResponseWriter, r *http.Request) {
	out := []fileInfo{}
	for _, p := range s.scores.list() {
		sc, ok := s.scores.get(p)
		if !ok {
			continue
		}
		sc.mu.Lock()
		zoom := sc.settings.Zoom
		if zoom <= 0 {
			zoom = 100
		}
		paging := sc.settings.Paging
		if paging == "" {
			paging = "vertical"
		}
		pageTurnAfter := sc.settings.PageTurnAfter
		if pageTurnAfter == "" {
			pageTurnAfter = "odd"
		}
		out = append(out, fileInfo{
			Path:          p,
			Name:          filepath.Base(p),
			Pages:         len(sc.pages),
			Error:         sc.lastErr,
			Building:      sc.building,
			Format:        sc.format,
			Rev:           sc.rev,
			Zoom:          zoom,
			StretchToFit:  sc.settings.StretchToFit,
			Paging:        paging,
			PageTurnAfter: pageTurnAfter,
			ScrollTop:     sc.scrollTop,
			ScrollLeft:    sc.scrollLeft,
		})
		sc.mu.Unlock()
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(out)
}

func (s *server) handleSVG(w http.ResponseWriter, r *http.Request) {
	path := r.URL.Query().Get("path")
	page := 0
	if pq := r.URL.Query().Get("page"); pq != "" {
		if n, err := strconv.Atoi(pq); err == nil {
			page = n
		}
	}
	sc, ok := s.scores.get(path)
	if !ok {
		http.Error(w, "unknown file", http.StatusNotFound)
		return
	}
	sc.mu.Lock()
	defer sc.mu.Unlock()
	if page < 0 || page >= len(sc.pages) {
		http.Error(w, "no such page", http.StatusNotFound)
		return
	}
	b, err := os.ReadFile(sc.pages[page])
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "image/svg+xml")
	w.Write(b)
}

// handlePDF serves the whole generated PDF for path as one blob - unlike
// SVG there's no per-page split to care about (see the comment in
// scoreSet.build): a multi-\score file still lands in a single PDF. The
// frontend (see PdfPanel in App.jsx) fetches this with pdf.js and renders
// each page onto its own <canvas> itself, rather than just pointing an
// <iframe> at it for Chromium's own built-in viewer to handle - that
// worked, but being opaque meant no control over page layout at all.
func (s *server) handlePDF(w http.ResponseWriter, r *http.Request) {
	path := r.URL.Query().Get("path")
	sc, ok := s.scores.get(path)
	if !ok {
		http.Error(w, "unknown file", http.StatusNotFound)
		return
	}
	sc.mu.Lock()
	pdfPath := sc.pdfPath
	sc.mu.Unlock()
	if pdfPath == "" {
		http.Error(w, "no pdf available for this file", http.StatusNotFound)
		return
	}
	b, err := os.ReadFile(pdfPath)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/pdf")
	w.Write(b)
}

// handleLog returns the lilypond output captured so far for path - whatever
// liveLogWriter (see lilypond.go) has appended, mid-build or final. The
// frontend's terminal-output modal polls this while the file is building
// (per /api/files' building flag) and stops once it isn't.
func (s *server) handleLog(w http.ResponseWriter, r *http.Request) {
	path := r.URL.Query().Get("path")
	sc, ok := s.scores.get(path)
	if !ok {
		http.Error(w, "unknown file", http.StatusNotFound)
		return
	}
	sc.mu.Lock()
	cmdLine := sc.cmd
	logText := string(sc.log)
	building := sc.building
	// While building, the duration is "so far" (ticks up each poll); once
	// done, it's the fixed wall time the finished build actually took.
	elapsed := sc.buildFor
	if building {
		elapsed = time.Since(sc.buildAt)
	}
	sc.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]any{
		"cmd":            cmdLine,
		"log":            logText,
		"building":       building,
		"elapsedSeconds": elapsed.Seconds(),
	})
}

type pathRequest struct {
	Path string `json:"path"`
}

func (s *server) handleOpen(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req pathRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || strings.TrimSpace(req.Path) == "" {
		http.Error(w, "missing path", http.StatusBadRequest)
		return
	}
	abs, err := filepath.Abs(req.Path)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	st, err := os.Stat(abs)
	if err != nil {
		http.Error(w, "file not found: "+abs, http.StatusNotFound)
		return
	}
	if st.IsDir() {
		http.Error(w, "not a file: "+abs, http.StatusBadRequest)
		return
	}

	isNew := s.scores.open(abs)
	if isNew && s.watchDir != nil {
		if err := s.watchDir(filepath.Dir(abs)); err != nil {
			log.Printf("watch %s: %v", filepath.Dir(abs), err)
		}
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]string{"path": abs})

	if isNew {
		go s.scores.build(abs)
	}
}

func (s *server) handleClose(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req pathRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Path == "" {
		http.Error(w, "missing path", http.StatusBadRequest)
		return
	}
	s.scores.close(req.Path)
	w.WriteHeader(http.StatusNoContent)
}

// handleReorder applies a drag-to-reorder of the tab strip (see
// draggedPath/handleTabDrop in App.jsx). The frontend sends its whole new
// order each time rather than a from/to index pair - simpler on both ends,
// and avoids any question of whose index numbering (this request's, or
// whatever the next /api/files poll returns) is authoritative.
func (s *server) handleReorder(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req struct {
		Order []string `json:"order"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	if err := s.scores.reorder(req.Order); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// switchFormatAndRebuild switches the output format *one* file builds with
// and rebuilds just that file. Doesn't touch the shared default - that's
// only ever changed explicitly, via setDefaultFormat (see the "File >
// Defaults..." menu), not as a side effect of a per-document switch.
func (s *server) switchFormatAndRebuild(file, format string) {
	sc, ok := s.scores.get(file)
	if !ok {
		return
	}
	sc.setWantFormat(format)
	s.scores.persistOpenFiles()
	s.scores.build(file)
}

// setDefaultFormat changes what a *newly-opened* file's format starts
// from, and persists it - doesn't touch any already-open file (see
// handleDefaultsApplyAll for pushing it onto them explicitly).
func (s *server) setDefaultFormat(format string) {
	s.scores.setDefaultFormat(format)
	if err := s.config.setFormat(format); err != nil {
		log.Printf("saving default output format: %v", err)
	}
}

// handleFormat serves both the per-document hamburger menu and the
// Defaults dialog with the same endpoint, toggling on whether a file is
// named - GET without ?file= reports the shared default instead of one
// file's setting; POST without "file" in the body sets that default
// instead of switching one file. This is what lets the frontend reuse one
// component for both (see SettingsFields in App.jsx).
func (s *server) handleFormat(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet {
		file := r.URL.Query().Get("file")
		format := s.scores.defaultFormatValue()
		if file != "" {
			if sc, ok := s.scores.get(file); ok {
				format = sc.wantFormatValue()
			}
		}
		if format == "" {
			format = "svg"
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]string{"format": format})
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req struct {
		File   string `json:"file"`
		Format string `json:"format"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || (req.Format != "svg" && req.Format != "pdf") {
		http.Error(w, "need a format of \"svg\" or \"pdf\"", http.StatusBadRequest)
		return
	}
	w.WriteHeader(http.StatusNoContent)
	if req.File == "" {
		go s.setDefaultFormat(req.Format)
	} else {
		go s.switchFormatAndRebuild(req.File, req.Format)
	}
}

// handlePublishPath is dual-mode like handleFormat/handleLilypondList: GET
// without ?file= reports the shared default destination, POST without
// "file" in the body sets it; naming a file reads/writes that one
// document's own destination instead. Unlike format/lily, setting this
// doesn't rebuild or even touch anything about the current render - it's
// just where a later "publish now" (see handlePublishRun) will copy to.
func (s *server) handlePublishPath(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet {
		file := r.URL.Query().Get("file")
		path := s.scores.defaultPublishToValue()
		if file != "" {
			if sc, ok := s.scores.get(file); ok {
				path = sc.publishToValue()
			}
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]string{"path": path})
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req struct {
		File string `json:"file"`
		Path string `json:"path"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	if req.File == "" {
		s.scores.setDefaultPublishTo(req.Path)
		if err := s.config.setPublishTo(req.Path); err != nil {
			log.Printf("saving default publish destination: %v", err)
		}
		w.WriteHeader(http.StatusNoContent)
		return
	}
	sc, ok := s.scores.get(req.File)
	if !ok {
		http.Error(w, "unknown file", http.StatusNotFound)
		return
	}
	sc.setPublishTo(req.Path)
	s.scores.persistOpenFiles()
	w.WriteHeader(http.StatusNoContent)
}

// handleZoom is the same dual-mode GET/POST pattern as the others above -
// without ?file= reads/writes the shared default, naming a file
// reads/writes that one document's own setting instead. Like publishTo,
// zoom/stretchToFit are pure view state: setting them doesn't rebuild or
// touch the render at all, just what's reported back on the next
// /api/files poll (see fileInfo.Zoom/StretchToFit), which is what the
// frontend actually draws by.
func (s *server) handleZoom(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet {
		file := r.URL.Query().Get("file")
		zoom := s.scores.defaultZoomValue()
		stretch := s.scores.defaultStretchToFitValue()
		if file != "" {
			if sc, ok := s.scores.get(file); ok {
				zoom = sc.zoomValue()
				stretch = sc.stretchToFitValue()
			}
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{"zoom": zoom, "stretchToFit": stretch})
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req struct {
		File         string `json:"file"`
		Zoom         int    `json:"zoom"`
		StretchToFit bool   `json:"stretchToFit"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	if req.File == "" {
		s.scores.setDefaultZoom(req.Zoom)
		s.scores.setDefaultStretchToFit(req.StretchToFit)
		if err := s.config.setZoom(req.Zoom); err != nil {
			log.Printf("saving default zoom: %v", err)
		}
		if err := s.config.setStretchToFit(req.StretchToFit); err != nil {
			log.Printf("saving default stretch-to-fit: %v", err)
		}
		w.WriteHeader(http.StatusNoContent)
		return
	}
	sc, ok := s.scores.get(req.File)
	if !ok {
		http.Error(w, "unknown file", http.StatusNotFound)
		return
	}
	sc.setZoom(req.Zoom)
	sc.setStretchToFit(req.StretchToFit)
	s.scores.persistOpenFiles()
	w.WriteHeader(http.StatusNoContent)
}

// handlePaging is the same dual-mode GET/POST pattern as handleZoom -
// see https://github.com/skelterjohn/relily/issues/1. Pure view state
// like zoom/publishTo: setting it doesn't rebuild or touch the render,
// just what the next /api/files poll reports back (fileInfo.Paging/
// PageTurnAfter), which is what the frontend actually lays pages out by.
func (s *server) handlePaging(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet {
		file := r.URL.Query().Get("file")
		paging := s.scores.defaultPagingValue()
		turnAfter := s.scores.defaultPageTurnAfterValue()
		if file != "" {
			if sc, ok := s.scores.get(file); ok {
				paging = sc.pagingValue()
				turnAfter = sc.pageTurnAfterValue()
			}
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{"paging": paging, "pageTurnAfter": turnAfter})
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req struct {
		File          string `json:"file"`
		Paging        string `json:"paging"`
		PageTurnAfter string `json:"pageTurnAfter"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	if req.File == "" {
		s.scores.setDefaultPaging(req.Paging)
		s.scores.setDefaultPageTurnAfter(req.PageTurnAfter)
		if err := s.config.setPaging(req.Paging); err != nil {
			log.Printf("saving default paging: %v", err)
		}
		if err := s.config.setPageTurnAfter(req.PageTurnAfter); err != nil {
			log.Printf("saving default page-turn-after: %v", err)
		}
		w.WriteHeader(http.StatusNoContent)
		return
	}
	sc, ok := s.scores.get(req.File)
	if !ok {
		http.Error(w, "unknown file", http.StatusNotFound)
		return
	}
	sc.setPaging(req.Paging)
	sc.setPageTurnAfter(req.PageTurnAfter)
	s.scores.persistOpenFiles()
	w.WriteHeader(http.StatusNoContent)
}

// handleScroll is POST-only, unlike the dual-mode GET/POST handlers above
// - there's no per-file GET needed since the current value already rides
// along on every /api/files poll (fileInfo.ScrollTop/ScrollLeft), and no
// shared-default mode since a scroll position only ever means anything
// for one specific file (see score.scrollTop's own comment). The
// frontend debounces its own calls here (App.jsx) rather than posting on
// every single scroll event, so persistOpenFiles below - a full rewrite
// of openfiles.json - isn't firing anywhere near that often in practice.
func (s *server) handleScroll(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req struct {
		File string  `json:"file"`
		Top  float64 `json:"scrollTop"`
		Left float64 `json:"scrollLeft"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	sc, ok := s.scores.get(req.File)
	if !ok {
		http.Error(w, "unknown file", http.StatusNotFound)
		return
	}
	sc.setScrollPosition(req.Top, req.Left)
	s.scores.persistOpenFiles()
	w.WriteHeader(http.StatusNoContent)
}

// handlePublishRun is the explicit "publish now" action - it does not run
// as a side effect of rebuilding or switching settings, only when asked.
func (s *server) handlePublishRun(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req struct {
		File string `json:"file"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.File == "" {
		http.Error(w, "need a file", http.StatusBadRequest)
		return
	}
	sc, ok := s.scores.get(req.File)
	if !ok {
		http.Error(w, "unknown file", http.StatusNotFound)
		return
	}
	if err := sc.publish(); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// handlePublishAll is "Publish all" (the File menu, and
// its native-macOS-menu equivalent - see app.go's Menu). Runs every open
// file's publish() concurrently, same reasoning as
// applyDefaultsToAll's rebuild loop: a PDF-format file's publish is now
// its own dedicated lilypond invocation (score.publishPDF), so one at a
// time would make this take as long as the slowest file times however
// many are open. Unlike applyDefaultsToAll this is synchronous rather
// than fire-and-forget - there's no ongoing "still publishing" status
// field for the frontend to poll the way `building` covers a rebuild,
// so whatever went wrong per file has to ride back on this response
// instead for the caller to show.
func (s *server) handlePublishAll(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	type failure struct {
		File  string `json:"file"`
		Error string `json:"error"`
	}
	var mu sync.Mutex
	var failures []failure
	var wg sync.WaitGroup
	for _, p := range s.scores.list() {
		sc, ok := s.scores.get(p)
		if !ok {
			continue
		}
		wg.Add(1)
		go func(p string, sc *score) {
			defer wg.Done()
			if err := sc.publish(); err != nil {
				mu.Lock()
				failures = append(failures, failure{File: p, Error: err.Error()})
				mu.Unlock()
			}
		}(p, sc)
	}
	wg.Wait()
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]any{"failures": failures})
}

type lilypondListResponse struct {
	Versions []lilypondVersion `json:"versions"`
	Active   string            `json:"active"` // the named file's current lilypond binary, or the shared default if no file was named
}

// handleLilypondList mirrors handleFormat's dual mode: the known-installs
// list is always shared, but "active" is either the named file's own
// setting or (no ?file=) the shared default.
func (s *server) handleLilypondList(w http.ResponseWriter, r *http.Request) {
	file := r.URL.Query().Get("file")
	active := s.scores.defaultLilyValue()
	if file != "" {
		if sc, ok := s.scores.get(file); ok {
			active = sc.lilyValue()
		}
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(lilypondListResponse{
		Versions: s.config.list(),
		Active:   active,
	})
}

// switchVersionAndRebuild switches the lilypond binary *one* file builds
// with and rebuilds just that file. Doesn't touch the shared default -
// see setDefaultLily for that, same split as switchFormatAndRebuild /
// setDefaultFormat above.
func (s *server) switchVersionAndRebuild(file, lilyPath string) {
	sc, ok := s.scores.get(file)
	if !ok {
		return
	}
	sc.setLily(lilyPath)
	s.scores.persistOpenFiles()
	s.scores.build(file)
}

// setDefaultLily changes what a *newly-opened* file's lilypond binary
// starts from, and persists it. Unlike format, there's no rendering-mode
// implication to a version switch, so (as with the per-document case)
// there's no need to defer anything - this takes effect for the next
// open immediately.
func (s *server) setDefaultLily(path string) {
	s.scores.setDefaultLily(path)
	if err := s.config.setActive(path); err != nil {
		log.Printf("saving default lilypond version: %v", err)
	}
}

// handleLilypondActive is per-document/defaults dual-mode like
// handleFormat: {file, path} switches that one file, {path} alone (no
// file) sets the shared default. Runs in the background either way, so a
// rebuild that takes several seconds (easily true for a multi-page score)
// doesn't leave the triggering request hanging.
func (s *server) handleLilypondActive(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req struct {
		File string `json:"file"`
		Path string `json:"path"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Path == "" {
		http.Error(w, "need a lilypond path", http.StatusBadRequest)
		return
	}
	w.WriteHeader(http.StatusNoContent)
	if req.File == "" {
		go s.setDefaultLily(req.Path)
	} else {
		go s.switchVersionAndRebuild(req.File, req.Path)
	}
}

// handleLilypondAdd registers a new lilypond binary (probing it to confirm
// it's actually runnable and to derive its version label) - added to the
// shared known-installs list, so it shows up as an option everywhere, not
// just where it was found - then applies it the same dual-mode way
// handleLilypondActive does: to one file if named, to the shared default
// otherwise.
func (s *server) handleLilypondAdd(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req struct {
		File string `json:"file"`
		Path string `json:"path"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || strings.TrimSpace(req.Path) == "" {
		http.Error(w, "need a lilypond path", http.StatusBadRequest)
		return
	}
	v, err := s.config.add(req.Path)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(v)
	if req.File == "" {
		go s.setDefaultLily(v.Path)
	} else {
		go s.switchVersionAndRebuild(req.File, v.Path)
	}
}

// handleDefaultsApplyAll pushes the current defaults onto every
// *currently open* file (files aren't open don't exist as scores, so
// there's nothing to apply to - this only ever touches what's actually
// open right now), then rebuilds all of them concurrently.
func (s *server) handleDefaultsApplyAll(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	w.WriteHeader(http.StatusNoContent)
	go s.applyDefaultsToAll()
}

func (s *server) applyDefaultsToAll() {
	// The whole defaults blob, copied onto each file's settings in one
	// shot (see docSettings/score.applySettings) - not one field at a
	// time. Enumerating fields here by hand is exactly what let publishTo
	// silently fall through the cracks when it was added as a per-doc
	// setting after this function was first written: a new field in
	// docSettings now reaches this loop automatically, with nothing here
	// needing to change.
	defaults := s.scores.defaultsValue()
	for _, p := range s.scores.list() {
		if sc, ok := s.scores.get(p); ok {
			sc.applySettings(defaults)
		}
	}
	s.scores.persistOpenFiles()

	var wg sync.WaitGroup
	for _, p := range s.scores.list() {
		wg.Add(1)
		go func(p string) {
			defer wg.Done()
			s.scores.build(p)
		}(p)
	}
	wg.Wait()
}
