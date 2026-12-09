package main

import (
	"embed"
	"encoding/json"
	"io/fs"
	"log"
	"net/http"
	"os"
	"path/filepath"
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
	versions *versionConfig
	watchDir func(string) error // set by main() once the watcher exists
}

func newServer(scores *scoreSet, versions *versionConfig) *server {
	return &server{scores: scores, versions: versions}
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
	mux.HandleFunc("/api/format", s.handleFormat)
	mux.HandleFunc("/api/lilypond", s.handleLilypondList)
	mux.HandleFunc("/api/lilypond/active", s.handleLilypondActive)
	mux.HandleFunc("/api/lilypond/add", s.handleLilypondAdd)
	return mux
}

type fileInfo struct {
	Path     string `json:"path"`
	Name     string `json:"name"`
	Pages    int    `json:"pages"`
	Error    string `json:"error,omitempty"`
	Building bool   `json:"building"`
	Format   string `json:"format"` // "svg" or "pdf" - whichever this file was last (or is currently being) built with
	Rev      int    `json:"rev"`    // bumped every build attempt, so the frontend can tell "a rebuild just finished" from "nothing changed" without diffing content
}

func (s *server) handleFiles(w http.ResponseWriter, r *http.Request) {
	out := []fileInfo{}
	for _, p := range s.scores.list() {
		sc, ok := s.scores.get(p)
		if !ok {
			continue
		}
		sc.mu.Lock()
		out = append(out, fileInfo{
			Path:     p,
			Name:     filepath.Base(p),
			Pages:    len(sc.pages),
			Error:    sc.lastErr,
			Building: sc.building,
			Format:   sc.format,
			Rev:      sc.rev,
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
// frontend points an <iframe> straight at this URL rather than fetching and
// re-rendering anything itself, since Chromium's built-in PDF viewer
// already does that well.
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

// switchFormatAndRebuild switches the output format new builds use, rebuilds
// every open file with it, and only then persists the choice - mirroring
// switchVersionAndRebuild below, for the same reason: the frontend polls
// /api/format and shows the requested format as merely pending until this
// finishes, rather than claiming it's active while open documents still
// reflect the previous format.
func (s *server) switchFormatAndRebuild(format string) {
	s.scores.setFormat(format)
	s.rebuildAll()
	if err := s.versions.setFormat(format); err != nil {
		log.Printf("saving output format: %v", err)
	}
}

func (s *server) handleFormat(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]string{"format": s.versions.formatValue()})
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req struct {
		Format string `json:"format"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || (req.Format != "svg" && req.Format != "pdf") {
		http.Error(w, "format must be \"svg\" or \"pdf\"", http.StatusBadRequest)
		return
	}
	w.WriteHeader(http.StatusNoContent)
	go s.switchFormatAndRebuild(req.Format)
}

type lilypondListResponse struct {
	Versions []lilypondVersion `json:"versions"`
	Active   string            `json:"active"`
}

func (s *server) handleLilypondList(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(lilypondListResponse{
		Versions: s.versions.list(),
		Active:   s.versions.activePath(),
	})
}

// rebuildAll rebuilds every open file concurrently - run in the background
// after switching versions, so a rebuild that takes several seconds (easily
// true for a multi-page score) doesn't leave the triggering request
// hanging. Concurrent, not sequential: a slow file would otherwise block
// every other open file from even starting its rebuild until its turn came
// up, which looked indistinguishable from the version switch not having
// taken effect at all.
func (s *server) rebuildAll() {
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

// switchVersionAndRebuild switches the lilypond binary builds run with,
// rebuilds every open file with it, and only then marks the version
// "active" - so the version picker never claims a version is active while
// open documents still reflect the previous one. The frontend polls
// /api/lilypond and shows the requested version as merely pending until
// this finishes and the active field actually changes.
func (s *server) switchVersionAndRebuild(path string) {
	s.scores.setLily(path)
	s.rebuildAll()
	if err := s.versions.setActive(path); err != nil {
		log.Printf("saving active lilypond version: %v", err)
	}
}

// handleLilypondActive kicks off switchVersionAndRebuild in the background,
// so a rebuild that takes several seconds (easily true for a multi-page
// score) doesn't leave the triggering request hanging.
func (s *server) handleLilypondActive(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req pathRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Path == "" {
		http.Error(w, "missing path", http.StatusBadRequest)
		return
	}
	w.WriteHeader(http.StatusNoContent)
	go s.switchVersionAndRebuild(req.Path)
}

// handleLilypondAdd registers a new lilypond binary (probing it to confirm
// it's actually runnable and to derive its version label), then switches to
// it the same way handleLilypondActive does.
func (s *server) handleLilypondAdd(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req pathRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || strings.TrimSpace(req.Path) == "" {
		http.Error(w, "missing path", http.StatusBadRequest)
		return
	}
	v, err := s.versions.add(req.Path)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(v)
	go s.switchVersionAndRebuild(v.Path)
}
