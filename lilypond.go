package main

import (
	"bytes"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// score tracks one watched .ly file and the SVG page(s) built from it.
//
// Two mutexes, deliberately: buildMu serializes actual lilypond invocations
// for this score (held for the full multi-second build) and is never
// touched by status reads; mu guards the small pages/lastErr/building
// fields below and is only ever held briefly. A single mutex held for the
// whole build would mean a status read (e.g. the /api/files poll) blocks
// for however long the build takes - making it impossible to report
// "still building" promptly, which is the whole point of the flag.
type score struct {
	buildMu sync.Mutex

	mu       sync.Mutex
	path     string // absolute path to the .ly file
	dir      string
	base     string // filename without extension
	pages    []string
	lastErr  string
	building bool
	cmd      string        // the exact command line run for the current/most recent build (see build), shown above the log in the frontend's modal
	log      []byte        // lilypond's stdout+stderr, growing live during a build (see liveLogWriter)
	buildAt  time.Time     // when the in-progress (or most recent) build started
	buildFor time.Duration // wall time of the most recently *finished* build; meaningless while building
	includes []string      // absolute paths this score \includes, transitively (see includes.go)
	settings docSettings   // this file's own lily/wantFormat/publishTo - see docSettings
	format   string        // "svg" or "pdf" - whichever format this score was *last built* with; what the frontend actually renders by (see fileInfo.Format), kept distinct from settings.WantFormat so a switch doesn't flip the viewer to a format with no output yet
	pdfPath  string        // set when format == "pdf" and the build succeeded; empty otherwise
	rev      int           // incremented after every build attempt, so the frontend can tell a finished rebuild from a no-op poll without comparing content

	// scrollTop/scrollLeft are the viewer's last-known scroll position for
	// this file, in CSS pixels - purely ambient state the frontend reports
	// on every scroll (debounced - see App.jsx) and restores from on
	// reopening, persisted the same way as everything in docSettings
	// (openFileEntry, see persistOpenFiles) but deliberately kept outside
	// that struct: docSettings is specifically the set of fields that have
	// a shared *default* new files start from and that "Apply to all open
	// files" pushes onto every open one (see docSettings' own comment) -
	// neither makes sense for a scroll position, which is meaningless
	// except as "wherever this one file's viewer happened to be."
	scrollTop  float64
	scrollLeft float64
}

// docSettings bundles the per-document settings that also have a shared
// default new files start from - currently LilyPond version, output
// format, and publish destination. Kept as one struct, copied wholesale
// (see score.applySettings and scoreSet.defaultsValue) rather than as
// separate fields each threaded through by hand - specifically so adding
// a new setting here is *all* it takes for "Apply to all open files"
// (server.applyDefaultsToAll) to start covering it too. That's the
// direct fix for a real bug: publishTo was added as a per-doc setting
// after the fact, and applyDefaultsToAll - which at the time enumerated
// fields one by one - was simply never updated to include it, so
// applying defaults silently skipped it.
type docSettings struct {
	Lily       string // path to the lilypond binary this file builds with
	WantFormat string // "svg" or "pdf" - the format this file's *next* build should use; may briefly lag score.format while a switch is rebuilding
	PublishTo  string // destination folder for this file's "publish now" (see score.publish)

	// Zoom/StretchToFit are purely a view setting - they don't affect what
	// lilypond builds, only how the frontend displays the result - but
	// live here anyway rather than as separate client-only state, so they
	// get the same per-doc + shared-default + persisted-across-restarts
	// treatment as everything else, for free.
	Zoom         int  // percentage; the Go zero value (0, "never configured") is normalized to 100 wherever this is read, same effect as an explicit 100
	StretchToFit bool // ignore Zoom, stretch each page to fill the viewer's width instead

	// Paging/PageTurnAfter are the same kind of pure view setting -
	// https://github.com/skelterjohn/relily/issues/1.
	Paging string // "vertical" (the Go zero value "" is normalized to this) or "horizontal" - pages stacked top-down vs laid out left-to-right
	// PageTurnAfter only matters when Paging == "horizontal" - which
	// pages are paired into a "spread," indicated with extra spacing
	// after the page ending each one rather than uniform gaps:
	// "odd" (zero value "" normalized to this) turns after 1, 3, 5, ... -
	// a lone page 1 (like a cover/title page), then pairs 2-3, 4-5, ...
	// "even" turns after 2, 4, 6, ... - pairs from the start: 1-2, 3-4, ...
	PageTurnAfter string
}

// setLily changes which lilypond binary this one file builds with. Unlike
// format (see setWantFormat), there's no rendering-mode implication to a
// switch, so there's no need to defer what's reported until a rebuild
// actually finishes - the frontend's per-document menu can just show the
// selection immediately.
func (s *score) setLily(path string) {
	s.mu.Lock()
	s.settings.Lily = path
	s.mu.Unlock()
}

func (s *score) lilyValue() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.settings.Lily
}

// setWantFormat changes the format this file's *next* build will use.
// Doesn't rebuild anything itself - see server.switchFormatAndRebuild.
func (s *score) setWantFormat(format string) {
	s.mu.Lock()
	s.settings.WantFormat = format
	s.mu.Unlock()
}

func (s *score) wantFormatValue() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.settings.WantFormat
}

func (s *score) setPublishTo(dir string) {
	s.mu.Lock()
	s.settings.PublishTo = dir
	s.mu.Unlock()
}

func (s *score) publishToValue() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.settings.PublishTo
}

func (s *score) setZoom(percent int) {
	s.mu.Lock()
	s.settings.Zoom = percent
	s.mu.Unlock()
}

// zoomValue normalizes an unset (zero-value) zoom to 100 - see
// docSettings.Zoom's own comment.
func (s *score) zoomValue() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.settings.Zoom <= 0 {
		return 100
	}
	return s.settings.Zoom
}

func (s *score) setStretchToFit(stretch bool) {
	s.mu.Lock()
	s.settings.StretchToFit = stretch
	s.mu.Unlock()
}

func (s *score) stretchToFitValue() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.settings.StretchToFit
}

func (s *score) setPaging(paging string) {
	s.mu.Lock()
	s.settings.Paging = paging
	s.mu.Unlock()
}

// pagingValue normalizes an unset (empty) paging to "vertical" - see
// docSettings.Paging's own comment.
func (s *score) pagingValue() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.settings.Paging == "" {
		return "vertical"
	}
	return s.settings.Paging
}

func (s *score) setPageTurnAfter(after string) {
	s.mu.Lock()
	s.settings.PageTurnAfter = after
	s.mu.Unlock()
}

// pageTurnAfterValue normalizes an unset (empty) value to "odd" - see
// docSettings.PageTurnAfter's own comment.
func (s *score) pageTurnAfterValue() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.settings.PageTurnAfter == "" {
		return "odd"
	}
	return s.settings.PageTurnAfter
}

// setScrollPosition/scrollPositionValue - see scrollTop/scrollLeft's own
// comment on the score struct for why these live outside docSettings/
// applySettings despite otherwise following the exact same
// getter+setter+persist pattern as every field that does.
func (s *score) setScrollPosition(top, left float64) {
	s.mu.Lock()
	s.scrollTop = top
	s.scrollLeft = left
	s.mu.Unlock()
}

func (s *score) scrollPositionValue() (top, left float64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.scrollTop, s.scrollLeft
}

// applySettings overwrites every default-backed setting on this file at
// once (see docSettings) - used by server.applyDefaultsToAll ("Apply to
// all open files") so that call site never needs its own line per field.
func (s *score) applySettings(ds docSettings) {
	s.mu.Lock()
	s.settings = ds
	s.mu.Unlock()
}

// publish copies this file's most recently rendered output - whichever
// format it's currently set to, SVG's page files or the one PDF (see the
// comment on scoreSet.build for why SVG alone can mean several files) -
// into its configured publishTo folder, creating it if it doesn't exist
// yet. Deliberately doesn't rebuild first: it publishes whatever's
// already on screen, so the usual watcher-triggered rebuild from saving
// the source file is what keeps that current, not this - except for PDF,
// which does need its own dedicated rebuild; see publishPDF for why.
func (s *score) publish() error {
	s.mu.Lock()
	dir := s.settings.PublishTo
	format := s.format
	lastErr := s.lastErr
	pages := append([]string(nil), s.pages...)
	pdfPath := s.pdfPath
	lily := s.settings.Lily
	s.mu.Unlock()

	if dir == "" {
		return fmt.Errorf("set a publish destination first")
	}
	if lastErr != "" {
		return fmt.Errorf("fix the build error before publishing")
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("creating publish folder: %w", err)
	}

	if format == "pdf" {
		if pdfPath == "" {
			return fmt.Errorf("nothing rendered yet")
		}
		return s.publishPDF(lily, dir)
	}
	if len(pages) == 0 {
		return fmt.Errorf("nothing rendered yet")
	}
	for _, p := range pages {
		if err := copyFile(p, filepath.Join(dir, filepath.Base(p))); err != nil {
			return err
		}
	}
	return nil
}

// publishPDF builds a dedicated, clean copy straight into dir rather than
// copying score.pdfPath (the in-app preview's own PDF, built with
// -dpoint-and-click - see scoreSet.build): a published, shared copy
// shouldn't carry a clickable link back to this absolute local .ly path,
// but the preview build keeps that link on purpose (useful outside this
// app, in a point-and-click-aware PDF viewer), so stripping it there
// isn't an option. buildMu is the same lock scoreSet.build holds for the
// *preview* build of this same score - serializing against that matters
// here too, since both invoke lilypond against the same source/includes
// at once otherwise; writing to dir (never s.dir, the preview build's
// own output location) means the two still can't collide on output
// files even without it, but the lock is cheap insurance regardless.
func (s *score) publishPDF(lily, dir string) error {
	s.buildMu.Lock()
	defer s.buildMu.Unlock()

	out := filepath.Join(dir, s.base)
	cmd := exec.Command(lily, "-dno-point-and-click", "-o", out, s.path)
	cmd.Dir = s.dir
	hideWindow(cmd)
	var log bytes.Buffer
	cmd.Stdout = &log
	cmd.Stderr = &log
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("building publish copy: %w\n%s", err, log.String())
	}
	return nil
}

func copyFile(src, dst string) error {
	b, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	return os.WriteFile(dst, b, 0o644)
}

// scoreSet is the live set of watched files. It starts from the command-line
// arguments but can grow and shrink at runtime via open()/close(), called
// from the /api/open and /api/close handlers. defaults seeds a
// newly-opened file's own settings (see open) - from there on, each
// field is per-document (see score.settings), not shared across every
// open file, unless explicitly pushed via applyDefaultsToAll.
type scoreSet struct {
	mu        sync.RWMutex
	defaults  docSettings // see docSettings
	scores    map[string]*score
	order     []string           // display/open order
	watchHook func(string) error // set by main() once the watcher exists; lets build() start watching a newly-discovered \include's directory
}

// newScoreSet takes the shared defaults as one docSettings (rather than a
// growing list of positional strings/bools) specifically so adding a new
// setting never needs a signature change here or at its one call site
// (see setup.go) - same reasoning as docSettings' own comment.
func newScoreSet(defaults docSettings, paths []string) *scoreSet {
	ss := &scoreSet{defaults: defaults, scores: map[string]*score{}}
	for _, p := range paths {
		ss.open(p)
	}
	return ss
}

// setDefaultLily/setDefaultFormat/setDefaultPublishTo change what a
// *newly-opened* file's settings start from (see the "File >
// Defaults..." menu) - already-open files are untouched; see
// server.applyDefaultsToAll for pushing the current defaults onto them
// explicitly (via defaultsValue + score.applySettings, not these).
func (ss *scoreSet) setDefaultLily(path string) {
	ss.mu.Lock()
	ss.defaults.Lily = path
	ss.mu.Unlock()
}

func (ss *scoreSet) defaultLilyValue() string {
	ss.mu.RLock()
	defer ss.mu.RUnlock()
	return ss.defaults.Lily
}

func (ss *scoreSet) setDefaultFormat(format string) {
	ss.mu.Lock()
	ss.defaults.WantFormat = format
	ss.mu.Unlock()
}

func (ss *scoreSet) defaultFormatValue() string {
	ss.mu.RLock()
	defer ss.mu.RUnlock()
	return ss.defaults.WantFormat
}

func (ss *scoreSet) setDefaultPublishTo(dir string) {
	ss.mu.Lock()
	ss.defaults.PublishTo = dir
	ss.mu.Unlock()
}

func (ss *scoreSet) defaultPublishToValue() string {
	ss.mu.RLock()
	defer ss.mu.RUnlock()
	return ss.defaults.PublishTo
}

func (ss *scoreSet) setDefaultZoom(percent int) {
	ss.mu.Lock()
	ss.defaults.Zoom = percent
	ss.mu.Unlock()
}

func (ss *scoreSet) defaultZoomValue() int {
	ss.mu.RLock()
	defer ss.mu.RUnlock()
	if ss.defaults.Zoom <= 0 {
		return 100
	}
	return ss.defaults.Zoom
}

func (ss *scoreSet) setDefaultStretchToFit(stretch bool) {
	ss.mu.Lock()
	ss.defaults.StretchToFit = stretch
	ss.mu.Unlock()
}

func (ss *scoreSet) defaultStretchToFitValue() bool {
	ss.mu.RLock()
	defer ss.mu.RUnlock()
	return ss.defaults.StretchToFit
}

func (ss *scoreSet) setDefaultPaging(paging string) {
	ss.mu.Lock()
	ss.defaults.Paging = paging
	ss.mu.Unlock()
}

func (ss *scoreSet) defaultPagingValue() string {
	ss.mu.RLock()
	defer ss.mu.RUnlock()
	if ss.defaults.Paging == "" {
		return "vertical"
	}
	return ss.defaults.Paging
}

func (ss *scoreSet) setDefaultPageTurnAfter(after string) {
	ss.mu.Lock()
	ss.defaults.PageTurnAfter = after
	ss.mu.Unlock()
}

func (ss *scoreSet) defaultPageTurnAfterValue() string {
	ss.mu.RLock()
	defer ss.mu.RUnlock()
	if ss.defaults.PageTurnAfter == "" {
		return "odd"
	}
	return ss.defaults.PageTurnAfter
}

// defaultsValue returns the whole shared-defaults blob at once - used by
// server.applyDefaultsToAll ("Apply to all open files") to push every
// default field onto every open file's settings in one copy, via
// score.applySettings, rather than one field at a time (see docSettings'
// own comment for why that distinction is the point).
func (ss *scoreSet) defaultsValue() docSettings {
	ss.mu.RLock()
	defer ss.mu.RUnlock()
	return ss.defaults
}

// setWatchHook wires up the function build() calls to start watching a
// newly-discovered \include's directory. Set once, after the watcher
// exists (see setup.go) - build() tolerates it being nil for calls that
// might happen before then.
func (ss *scoreSet) setWatchHook(hook func(string) error) {
	ss.mu.Lock()
	ss.watchHook = hook
	ss.mu.Unlock()
}

// persistOpenFiles snapshots every open score's path plus its own
// lily/wantFormat and writes it out (see openfiles.go). Called after open,
// close, or any per-document settings change - not just at shutdown - so
// a crash or kill doesn't lose track of what was open or how each file was
// configured.
func (ss *scoreSet) persistOpenFiles() {
	ss.mu.RLock()
	order := append([]string(nil), ss.order...)
	scores := make(map[string]*score, len(order))
	for p, s := range ss.scores {
		scores[p] = s
	}
	ss.mu.RUnlock()

	entries := make([]openFileEntry, 0, len(order))
	for _, p := range order {
		s, ok := scores[p]
		if !ok {
			continue
		}
		s.mu.Lock()
		entries = append(entries, openFileEntry{
			Path:          p,
			Lily:          s.settings.Lily,
			Format:        s.settings.WantFormat,
			PublishTo:     s.settings.PublishTo,
			Zoom:          s.settings.Zoom,
			StretchToFit:  s.settings.StretchToFit,
			Paging:        s.settings.Paging,
			PageTurnAfter: s.settings.PageTurnAfter,
			ScrollTop:     s.scrollTop,
			ScrollLeft:    s.scrollLeft,
		})
		s.mu.Unlock()
	}

	if err := saveOpenFiles(entries); err != nil {
		log.Printf("saving open files: %v", err)
	}
}

// scoresAffectedBy returns the open top-level score paths that should be
// rebuilt because path changed on disk - either path is that score
// itself, or path is one of its (transitively) \included files (see
// includes.go). Used by the watcher, which otherwise only knows a file
// changed, not which score(s) that implicates.
func (ss *scoreSet) scoresAffectedBy(path string) []string {
	ss.mu.RLock()
	defer ss.mu.RUnlock()
	var out []string
	for p, s := range ss.scores {
		if p == path {
			out = append(out, p)
			continue
		}
		s.mu.Lock()
		for _, inc := range s.includes {
			if inc == path {
				out = append(out, p)
				break
			}
		}
		s.mu.Unlock()
	}
	return out
}

// open adds path to the set if it isn't already there. Returns true if it
// was actually added (false if it was already open). Persists the new open
// set immediately (see persistOpenFiles) rather than waiting for close or
// shutdown, so a crash or kill doesn't lose track of what was open.
func (ss *scoreSet) open(path string) bool {
	ss.mu.Lock()
	if _, exists := ss.scores[path]; exists {
		ss.mu.Unlock()
		return false
	}
	dir := filepath.Dir(path)
	base := strings.TrimSuffix(filepath.Base(path), filepath.Ext(path))
	ss.scores[path] = &score{
		path:     path,
		dir:      dir,
		base:     base,
		settings: ss.defaults,
	}
	ss.order = append(ss.order, path)
	ss.mu.Unlock()

	ss.persistOpenFiles()
	return true
}

// close removes path from the set, deletes its generated SVG pages, and
// persists the resulting open set (see open, and persistOpenFiles).
func (ss *scoreSet) close(path string) {
	ss.mu.Lock()
	s, ok := ss.scores[path]
	if !ok {
		ss.mu.Unlock()
		return
	}
	delete(ss.scores, path)
	for i, p := range ss.order {
		if p == path {
			ss.order = append(ss.order[:i], ss.order[i+1:]...)
			break
		}
	}
	ss.mu.Unlock()

	ss.persistOpenFiles()

	// buildMu, not mu: wait for any in-flight build of this score to finish
	// before deleting its output files out from under it.
	s.buildMu.Lock()
	s.cleanOutputs()
	s.buildMu.Unlock()
}

// list returns a snapshot of the currently open paths, in open order.
func (ss *scoreSet) list() []string {
	ss.mu.RLock()
	defer ss.mu.RUnlock()
	out := make([]string, len(ss.order))
	copy(out, ss.order)
	return out
}

// reorder replaces the display/open order wholesale - used when the user
// drags a tab to a new position. newOrder must be some permutation of the
// currently open paths; anything else is rejected rather than guessed at
// (e.g. silently dropping an unrecognized path), since a mismatch here
// means the frontend's own idea of what's open is already stale.
func (ss *scoreSet) reorder(newOrder []string) error {
	ss.mu.Lock()
	if len(newOrder) != len(ss.order) {
		ss.mu.Unlock()
		return fmt.Errorf("order has %d paths, expected %d", len(newOrder), len(ss.order))
	}
	for _, p := range newOrder {
		if _, ok := ss.scores[p]; !ok {
			ss.mu.Unlock()
			return fmt.Errorf("not an open file: %s", p)
		}
	}
	ss.order = append([]string(nil), newOrder...)
	ss.mu.Unlock()

	ss.persistOpenFiles()
	return nil
}

func (ss *scoreSet) get(path string) (*score, bool) {
	ss.mu.RLock()
	defer ss.mu.RUnlock()
	s, ok := ss.scores[path]
	return s, ok
}

// buildAll builds every file concurrently rather than one at a time, so a
// slow score (e.g. a large multi-page one) doesn't hold up every other
// file's initial build at startup.
func (ss *scoreSet) buildAll() {
	var wg sync.WaitGroup
	for _, p := range ss.list() {
		wg.Add(1)
		go func(p string) {
			defer wg.Done()
			ss.build(p)
		}(p)
	}
	wg.Wait()
}

func (ss *scoreSet) build(path string) {
	s, ok := ss.get(path)
	if !ok {
		return
	}
	s.mu.Lock()
	lily := s.settings.Lily
	format := s.settings.WantFormat
	s.mu.Unlock()

	// buildMu serializes concurrent build() calls for this score (e.g. a
	// watcher-triggered rebuild landing at the same moment as a version
	// switch) - two lilypond processes writing the same -o target at once
	// would corrupt the output.
	s.buildMu.Lock()
	defer s.buildMu.Unlock()

	s.mu.Lock()
	s.building = true
	s.log = nil
	s.buildAt = time.Now()
	s.mu.Unlock()

	s.cleanOutputs() // reads only s.dir/s.base, which never change after construction - safe unlocked

	// Re-parse \includes on every build, not just the first - they're
	// ordinary edits a watched file can gain or lose. Resolved and watched
	// before invoking lilypond so a save landing mid-build is still caught
	// by the time this build finishes.
	includes := collectIncludes(s.path)
	s.mu.Lock()
	s.includes = includes
	s.mu.Unlock()
	ss.mu.RLock()
	hook := ss.watchHook
	ss.mu.RUnlock()
	if hook != nil {
		for _, d := range dirsOf(includes) {
			if err := hook(d); err != nil {
				log.Printf("watch %s: %v", d, err)
			}
		}
	}

	var args []string
	if format == "pdf" {
		// Default backend: no \include'd \book/\bookpart splitting assumed,
		// so even a multi-\score file (e.g. two pieces in one .ly) still
		// lands in a single "<base>.pdf" - confirmed against a real
		// multi-score file; LilyPond concatenates them into one PDF rather
		// than numbering separate outputs the way it does for SVG pages.
		//
		// -dpoint-and-click: this *is* the in-app preview build (this is
		// the one PDF PdfPanel reads), kept clickable-source-link-enabled
		// on purpose - useful if that same file is later opened in a
		// point-and-click-aware PDF viewer outside this app, even though
		// relily's own preview doesn't use it itself (PdfPanel rasterizes
		// each page onto a <canvas>, dropping the annotation layer
		// entirely - see its own comment). Explicit rather than relying
		// on whatever a given LilyPond version currently defaults to.
		// Publishing is a *separate*, dedicated build without this flag
		// (see score.publishPDF) - those clickable links point at this
		// absolute local .ly path, not something to hand someone else.
		args = []string{"-dpoint-and-click", "-o", s.base, s.path}
	} else {
		args = []string{"-dbackend=svg", "-dpoint-and-click", "-o", s.base, s.path}
	}
	cmd := exec.Command(lily, args...)
	cmd.Dir = s.dir
	hideWindow(cmd)

	s.mu.Lock()
	s.cmd = commandLine(lily, args)
	s.mu.Unlock()

	w := &liveLogWriter{s: s}
	cmd.Stdout = w
	cmd.Stderr = w
	err := cmd.Run() // the slow part - deliberately not holding s.mu here; output streams in via w as it's produced

	s.mu.Lock()
	s.building = false
	s.buildFor = time.Since(s.buildAt)
	s.format = format
	s.rev++
	if err != nil {
		s.lastErr = string(s.log)
		s.pages = nil
		s.pdfPath = ""
	} else {
		s.lastErr = ""
		if format == "pdf" {
			s.pages = nil
			s.pdfPath = filepath.Join(s.dir, s.base+".pdf")
		} else {
			s.pdfPath = ""
			s.pages = s.collectPages()
		}
	}
	s.mu.Unlock()
}

// commandLine renders a command for display (see /api/log in server.go),
// quoting any argument that contains a space (paths most commonly) so it
// reads as the single shell-ish token it actually is instead of looking
// like two arguments.
func commandLine(bin string, args []string) string {
	parts := make([]string, 0, len(args)+1)
	for _, a := range append([]string{bin}, args...) {
		if strings.ContainsAny(a, " \t") {
			parts = append(parts, `"`+a+`"`)
		} else {
			parts = append(parts, a)
		}
	}
	return strings.Join(parts, " ")
}

// liveLogWriter appends everything lilypond writes to s.log as it's
// written, under s.mu, rather than buffering it all up for a single
// CombinedOutput() at the end - so a terminal-output viewer (see /api/log
// in server.go) can show the build in progress instead of a wall of text
// after the fact.
type liveLogWriter struct {
	s *score
}

func (w *liveLogWriter) Write(p []byte) (int, error) {
	w.s.mu.Lock()
	w.s.log = append(w.s.log, p...)
	w.s.mu.Unlock()
	return len(p), nil
}

func (s *score) cleanOutputs() {
	os.Remove(filepath.Join(s.dir, s.base+".svg"))
	os.Remove(filepath.Join(s.dir, s.base+".pdf"))
	candidates, _ := filepath.Glob(filepath.Join(s.dir, s.base+"-*.svg"))
	for _, f := range candidates {
		if pageNumRe.MatchString(filepath.Base(f)) {
			os.Remove(f)
		}
	}
}

// LilyPond's SVG backend names a single-page score "<base>.svg", and a
// multi-page score "<base>-1.svg", "<base>-2.svg", etc. (not "-pageN.svg",
// despite what the docs' phrasing might suggest).
var pageNumRe = regexp.MustCompile(`-(\d+)\.svg$`)

func (s *score) collectPages() []string {
	var pages []string
	single := filepath.Join(s.dir, s.base+".svg")
	if _, err := os.Stat(single); err == nil {
		pages = append(pages, single)
	}
	candidates, _ := filepath.Glob(filepath.Join(s.dir, s.base+"-*.svg"))
	var multi []string
	for _, f := range candidates {
		if pageNumRe.MatchString(filepath.Base(f)) {
			multi = append(multi, f)
		}
	}
	sort.Slice(multi, func(i, j int) bool {
		return pageNum(multi[i]) < pageNum(multi[j])
	})
	pages = append(pages, multi...)
	return pages
}

func pageNum(p string) int {
	m := pageNumRe.FindStringSubmatch(p)
	if m == nil {
		return 0
	}
	n, _ := strconv.Atoi(m[1])
	return n
}
