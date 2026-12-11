package main

import (
	"encoding/json"
	"os"
	"path/filepath"
)

// openFilesPath mirrors configFilePath's directory (see config.go) but
// names its own file, since the open-file set and the lilypond version list
// are persisted independently.
func openFilesPath() (string, error) {
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "relily", "openfiles.json"), nil
}

// openFileEntry is one open file's saved state: which path, and the
// per-document settings (see lilypond.go) it had - not just the bare path,
// so reopening a file on launch restores its own lilypond version and
// output format instead of falling back to whatever the global default
// happens to be.
type openFileEntry struct {
	Path          string  `json:"path"`
	Lily          string  `json:"lily"`
	Format        string  `json:"format"`
	PublishTo     string  `json:"publishTo"`
	Zoom          int     `json:"zoom"`
	StretchToFit  bool    `json:"stretchToFit"`
	Paging        string  `json:"paging"`
	PageTurnAfter string  `json:"pageTurnAfter"`
	ScrollTop     float64 `json:"scrollTop"` // last-reported viewer scroll position, in CSS pixels - see score.scrollTop's own comment
	ScrollLeft    float64 `json:"scrollLeft"`
}

type openFilesState struct {
	Files []openFileEntry `json:"files"`
}

// loadOpenFiles returns the previously-open file set, or nil if there's no
// saved state yet (first run, the file was removed, or it's in the older
// bare-path-list format from before per-document settings existed - no
// migration, the file just gets rewritten in the new format the next time
// anything opens or closes).
func loadOpenFiles() []openFileEntry {
	path, err := openFilesPath()
	if err != nil {
		return nil
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var st openFilesState
	if err := json.Unmarshal(b, &st); err != nil {
		return nil
	}
	return st.Files
}

// saveOpenFiles persists the current open-file set (with each file's own
// settings), overwriting whatever was there before. Called on every
// open/close and every per-document settings change (see scoreSet and
// score in lilypond.go), not just at shutdown, so the saved state tracks
// reality even across a crash or kill, not just a clean exit.
func saveOpenFiles(entries []openFileEntry) error {
	path, err := openFilesPath()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	b, err := json.MarshalIndent(openFilesState{Files: entries}, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, b, 0o644)
}
