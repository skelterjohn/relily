package main

import (
	"encoding/json"
	"os"
	"path/filepath"
)

// openFilesPath mirrors configFilePath's directory (see versions.go) but
// names its own file, since the open-file set and the lilypond version list
// are persisted independently.
func openFilesPath() (string, error) {
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "relily", "openfiles.json"), nil
}

type openFilesState struct {
	Files []string `json:"files"`
}

// loadOpenFiles returns the previously-open file set, or nil if there's no
// saved state yet (first run, or the file was removed).
func loadOpenFiles() []string {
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

// saveOpenFiles persists the current open-file set, overwriting whatever was
// there before. Called on every open/close (see scoreSet in lilypond.go),
// not just at shutdown, so the saved state tracks reality even across a
// crash or kill, not just a clean exit.
func saveOpenFiles(files []string) error {
	path, err := openFilesPath()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	b, err := json.MarshalIndent(openFilesState{Files: files}, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, b, 0o644)
}
