// Package env resolves the filesystem locations diskundo works with.
package env

import (
	"errors"
	"os"
	"path/filepath"
)

// Env holds every location diskundo reads or writes. Tests build one with
// ForHome so nothing touches the real home directory.
type Env struct {
	Home          string   // resolved home directory (no symlinks)
	AppDirs       []string // directories whose direct *.app children may be uninstalled
	ConfigDir     string   // ~/.config/diskundo
	DataDir       string   // ~/Library/Application Support/diskundo
	QuarantineDir string   // DataDir/quarantine
	LogDir        string   // ~/Library/Logs/diskundo
}

// Detect builds the Env for the current user.
func Detect() (*Env, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, err
	}
	e, err := ForHome(home)
	if err != nil {
		return nil, err
	}
	e.AppDirs = []string{"/Applications", filepath.Join(e.Home, "Applications")}
	return e, nil
}

// ForHome builds an Env rooted at home. AppDirs is left empty.
func ForHome(home string) (*Env, error) {
	if home == "" || !filepath.IsAbs(home) {
		return nil, errors.New("home directory must be an absolute path")
	}
	resolved, err := filepath.EvalSymlinks(home)
	if err != nil {
		return nil, err
	}
	if resolved == "/" {
		return nil, errors.New("refusing to run with / as the home directory")
	}
	data := filepath.Join(resolved, "Library", "Application Support", "diskundo")
	return &Env{
		Home:          resolved,
		ConfigDir:     filepath.Join(resolved, ".config", "diskundo"),
		DataDir:       data,
		QuarantineDir: filepath.Join(data, "quarantine"),
		LogDir:        filepath.Join(resolved, "Library", "Logs", "diskundo"),
	}, nil
}
