package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"sync"
	"time"
)

// This file holds relily's one persisted app-wide config file
// (%AppData%\relily\config.json, see configFilePath) - known LilyPond
// installs and which one is active, plus the shared defaults a newly-opened
// file's own settings start from (format, publish destination, zoom, ...;
// see docSettings in lilypond.go). Named for that broader scope, not just
// the LilyPond-version tracking it started out as.

// lilypondVersion is one known LilyPond install.
type lilypondVersion struct {
	Label string `json:"label"`
	Path  string `json:"path"`
}

// docConfig is the persisted (and live) set of known LilyPond installs,
// plus which one is active. Persisted to a JSON file so manually-added
// versions and the active choice survive a restart.
type docConfig struct {
	mu            sync.Mutex
	path          string
	Versions      []lilypondVersion `json:"versions"`
	Active        string            `json:"active"`
	Format        string            `json:"format"`    // "svg" or "pdf" - output format, persisted alongside version choice
	PublishTo     string            `json:"publishTo"` // default "publish to" folder for newly-opened files (see score.publishTo)
	Zoom          int               `json:"zoom"`      // default zoom percentage for newly-opened files (see docSettings.Zoom); 0 means unset, normalized to 100 by zoomValue()
	StretchToFit  bool              `json:"stretchToFit"`
	Paging        string            `json:"paging"`        // default paging for newly-opened files (see docSettings.Paging); "" means unset, normalized to "vertical" by pagingValue()
	PageTurnAfter string            `json:"pageTurnAfter"` // "" means unset, normalized to "odd" by pageTurnAfterValue()
}

func configFilePath() (string, error) {
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "relily", "config.json"), nil
}

// newDocConfig loads the persisted config (if any), auto-discovers
// installs if none are known yet, and resolves which one is active -
// explicit always wins and is added to the list if it wasn't already there.
func newDocConfig(explicit string) (*docConfig, error) {
	path, err := configFilePath()
	if err != nil {
		return nil, err
	}
	vc := &docConfig{path: path}
	if b, err := os.ReadFile(path); err == nil {
		_ = json.Unmarshal(b, vc) // best effort; fall through to discovery if empty/malformed
	}

	if len(vc.Versions) == 0 {
		vc.Versions = discoverLilypondVersions()
	}

	if explicit != "" {
		if _, err := vc.add(explicit); err != nil {
			return nil, fmt.Errorf("the -lilypond path doesn't look like a working lilypond binary: %w", err)
		}
		vc.Active = explicit
	}

	if vc.Active == "" || !vc.has(vc.Active) {
		if len(vc.Versions) > 0 {
			vc.Active = highestByPath(vc.Versions)
		}
	}

	if vc.Format != "pdf" {
		vc.Format = "svg"
	}

	if err := vc.save(); err != nil {
		return nil, err
	}
	return vc, nil
}

func (vc *docConfig) has(path string) bool {
	for _, v := range vc.Versions {
		if v.Path == path {
			return true
		}
	}
	return false
}

func (vc *docConfig) save() error {
	vc.mu.Lock()
	defer vc.mu.Unlock()
	b, err := json.MarshalIndent(vc, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(vc.path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(vc.path, b, 0o644)
}

func (vc *docConfig) list() []lilypondVersion {
	vc.mu.Lock()
	defer vc.mu.Unlock()
	out := make([]lilypondVersion, len(vc.Versions))
	copy(out, vc.Versions)
	return out
}

func (vc *docConfig) activePath() string {
	vc.mu.Lock()
	defer vc.mu.Unlock()
	return vc.Active
}

// setActive marks path as active. It does not validate that path is known -
// callers that got the path from add() or the discovered/known list are
// already covered.
func (vc *docConfig) setActive(path string) error {
	vc.mu.Lock()
	vc.Active = path
	vc.mu.Unlock()
	return vc.save()
}

func (vc *docConfig) formatValue() string {
	vc.mu.Lock()
	defer vc.mu.Unlock()
	return vc.Format
}

func (vc *docConfig) setFormat(format string) error {
	vc.mu.Lock()
	vc.Format = format
	vc.mu.Unlock()
	return vc.save()
}

func (vc *docConfig) publishToValue() string {
	vc.mu.Lock()
	defer vc.mu.Unlock()
	return vc.PublishTo
}

func (vc *docConfig) setPublishTo(path string) error {
	vc.mu.Lock()
	vc.PublishTo = path
	vc.mu.Unlock()
	return vc.save()
}

// zoomValue normalizes an unset (zero-value) zoom to 100 - see
// docSettings.Zoom's own comment.
func (vc *docConfig) zoomValue() int {
	vc.mu.Lock()
	defer vc.mu.Unlock()
	if vc.Zoom <= 0 {
		return 100
	}
	return vc.Zoom
}

func (vc *docConfig) setZoom(percent int) error {
	vc.mu.Lock()
	vc.Zoom = percent
	vc.mu.Unlock()
	return vc.save()
}

func (vc *docConfig) stretchToFitValue() bool {
	vc.mu.Lock()
	defer vc.mu.Unlock()
	return vc.StretchToFit
}

func (vc *docConfig) setStretchToFit(stretch bool) error {
	vc.mu.Lock()
	vc.StretchToFit = stretch
	vc.mu.Unlock()
	return vc.save()
}

func (vc *docConfig) pagingValue() string {
	vc.mu.Lock()
	defer vc.mu.Unlock()
	if vc.Paging == "" {
		return "vertical"
	}
	return vc.Paging
}

func (vc *docConfig) setPaging(paging string) error {
	vc.mu.Lock()
	vc.Paging = paging
	vc.mu.Unlock()
	return vc.save()
}

func (vc *docConfig) pageTurnAfterValue() string {
	vc.mu.Lock()
	defer vc.mu.Unlock()
	if vc.PageTurnAfter == "" {
		return "odd"
	}
	return vc.PageTurnAfter
}

func (vc *docConfig) setPageTurnAfter(after string) error {
	vc.mu.Lock()
	vc.PageTurnAfter = after
	vc.mu.Unlock()
	return vc.save()
}

// add registers path as a known version, probing it to derive a label.
// Updates the label in place if path was already known. Returns an error
// without modifying anything if path isn't a runnable lilypond binary.
func (vc *docConfig) add(path string) (lilypondVersion, error) {
	label, err := probeLilypondVersion(path)
	if err != nil {
		return lilypondVersion{}, err
	}
	v := lilypondVersion{Label: label, Path: path}

	vc.mu.Lock()
	found := false
	for i, existing := range vc.Versions {
		if existing.Path == path {
			vc.Versions[i] = v
			found = true
			break
		}
	}
	if !found {
		vc.Versions = append(vc.Versions, v)
	}
	vc.mu.Unlock()

	if err := vc.save(); err != nil {
		return v, err
	}
	return v, nil
}

var lilypondVersionRe = regexp.MustCompile(`LilyPond (\S+)`)

// probeLilypondVersion runs "<path> --version" to confirm it's a working
// lilypond binary and read its version off stdout. Bounded by a timeout:
// pointed at an arbitrary GUI program (e.g. a user fat-fingering "Find
// another" at the wrong .exe) --version is often not a recognized flag, and
// the program just sits there with a window open instead of exiting.
func probeLilypondVersion(path string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, path, "--version")
	hideWindow(cmd)
	out, err := cmd.Output()
	if ctx.Err() == context.DeadlineExceeded {
		return "", fmt.Errorf("%s didn't respond to --version within 5s - is it actually lilypond?", path)
	}
	if err != nil {
		return "", fmt.Errorf("%s --version failed: %w", path, err)
	}
	m := lilypondVersionRe.FindSubmatch(out)
	if m == nil {
		return "", fmt.Errorf("couldn't find a version number in %s --version output", path)
	}
	return "LilyPond " + string(m[1]), nil
}

// discoverLilypondVersions finds installs via PATH and, on Windows, the
// well-known versioned install directories (each major LilyPond installer
// puts itself in its own lilypond-<version> directory rather than
// overwriting prior installs, which is what makes several versions
// coexisting on one machine completely normal rather than an edge case).
func discoverLilypondVersions() []lilypondVersion {
	var candidates []string
	if p, err := exec.LookPath("lilypond"); err == nil {
		candidates = append(candidates, p)
	}

	patterns := []string{
		`C:\Program Files\lilypond-*\bin\lilypond.exe`,
		`C:\Program Files (x86)\lilypond-*\bin\lilypond.exe`,
	}
	for _, pat := range patterns {
		matches, _ := filepath.Glob(pat)
		candidates = append(candidates, matches...)
	}

	var out []lilypondVersion
	for _, p := range candidates {
		label, err := probeLilypondVersion(p)
		if err != nil {
			continue
		}
		out = append(out, lilypondVersion{Label: label, Path: p})
	}
	return out
}

// highestByPath picks the lexically-last path as a stand-in for "newest".
// Works for same-width version numbers (2.20 vs 2.26) but not across width
// changes (2.4 vs 2.26) - an acceptable rough default since the user can
// always switch explicitly.
func highestByPath(versions []lilypondVersion) string {
	paths := make([]string, len(versions))
	for i, v := range versions {
		paths[i] = v.Path
	}
	sort.Strings(paths)
	return paths[len(paths)-1]
}
