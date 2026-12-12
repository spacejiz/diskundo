// Package plan holds scan results and the reviewable plan file format.
//
// A plan records not just paths but each target's identity (device + inode).
// When a plan is applied, every target is re-checked so a path that was
// swapped for something else between scan and apply is skipped.
package plan

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"syscall"
	"time"
)

// Version is the plan file format version.
const Version = 1

// MaxAge is how old a plan file may be before apply refuses it.
const MaxAge = 24 * time.Hour

// Identity pins a path to the exact filesystem object seen at scan time.
type Identity struct {
	Dev uint64 `json:"dev"`
	Ino uint64 `json:"ino"`
	Dir bool   `json:"dir"`
}

// Capture records the identity of p without following symlinks.
func Capture(p string) (Identity, error) {
	fi, err := os.Lstat(p)
	if err != nil {
		return Identity{}, err
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return Identity{}, errors.New("unsupported platform: no stat info")
	}
	return Identity{Dev: uint64(st.Dev), Ino: uint64(st.Ino), Dir: fi.IsDir()}, nil
}

// Verify fails if p is no longer the object captured in id.
func (id Identity) Verify(p string) error {
	now, err := Capture(p)
	if err != nil {
		return err
	}
	if now != id {
		return fmt.Errorf("%s changed since it was scanned", p)
	}
	return nil
}

// Item is one removal candidate.
type Item struct {
	Path     string    `json:"path"`
	Group    string    `json:"group"` // rule id, artifact kind or app name
	Risk     string    `json:"risk"`  // "safe" or "review"
	Bytes    int64     `json:"bytes"`
	Files    int       `json:"files"`
	Newest   time.Time `json:"newest"`
	Note     string    `json:"note,omitempty"`
	Selected bool      `json:"selected"`
	ID       Identity  `json:"identity"`
}

// Skip is a candidate that was not offered, with the reason.
type Skip struct {
	Path   string `json:"path"`
	Reason string `json:"reason"`
}

// Plan is what gets written by --plan and read by apply.
type Plan struct {
	Version int       `json:"version"`
	Kind    string    `json:"kind"` // "clean" or "purge"
	Created time.Time `json:"created"`
	Items   []Item    `json:"items"`
}

// Save writes p to path, readable only by the user.
func Save(path string, p *Plan) error {
	b, err := json.MarshalIndent(p, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(b, '\n'), 0o600)
}

// Load reads and validates a plan file.
func Load(path string, now time.Time) (*Plan, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var p Plan
	if err := json.Unmarshal(b, &p); err != nil {
		return nil, fmt.Errorf("parse plan: %w", err)
	}
	if p.Version != Version {
		return nil, fmt.Errorf("unsupported plan version %d", p.Version)
	}
	if p.Kind != "clean" && p.Kind != "purge" {
		return nil, fmt.Errorf("unknown plan kind %q", p.Kind)
	}
	if age := now.Sub(p.Created); age > MaxAge || age < -time.Minute {
		return nil, fmt.Errorf("plan was created %s ago; re-run the scan (max %s)", age.Round(time.Minute), MaxAge)
	}
	return &p, nil
}
