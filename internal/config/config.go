// Package config loads ~/.config/diskundo/config.json.
package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/spacejiz/diskundo/internal/rules"
)

// Config is the user's configuration. Every field is optional.
type Config struct {
	// RetentionDays is how long quarantined files are kept before they are
	// deleted for good. Default 7.
	RetentionDays int `json:"retention_days"`
	// Exclude lists paths (with ~/ allowed) that are never offered for removal,
	// along with everything below them.
	Exclude []string `json:"exclude"`
	// Protect lists extra paths the safety guard must never remove.
	Protect []string `json:"protect"`
	// PurgeRoots are the folders `diskundo purge` searches by default.
	PurgeRoots []string `json:"purge_roots"`
	// DisabledRules are rule ids to skip.
	DisabledRules []string `json:"disabled_rules"`
	// ExtraRules are user-defined rules, validated like the built-in ones.
	ExtraRules []rules.Rule `json:"extra_rules"`
}

// Default returns the configuration used when no file exists.
func Default() *Config { return &Config{RetentionDays: 7} }

// Load reads the file at path. A missing file yields defaults. A file that
// exists but cannot be parsed is an error: diskundo never runs with a broken
// exclude list.
func Load(path, home string) (*Config, error) {
	c := Default()
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return c, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read config: %w", err)
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(c); err != nil {
		return nil, fmt.Errorf("config %s: %w", path, err)
	}
	if c.RetentionDays < 1 || c.RetentionDays > 365 {
		return nil, fmt.Errorf("config %s: retention_days must be between 1 and 365", path)
	}
	if err := rules.Validate(c.ExtraRules); err != nil {
		return nil, fmt.Errorf("config %s: extra_rules: %w", path, err)
	}
	for _, list := range []*[]string{&c.Exclude, &c.Protect, &c.PurgeRoots} {
		for i, p := range *list {
			x, err := ExpandHome(p, home)
			if err != nil {
				return nil, fmt.Errorf("config %s: %w", path, err)
			}
			(*list)[i] = x
		}
	}
	return c, nil
}

// ExpandHome turns "~/x" into an absolute path and rejects relative paths.
func ExpandHome(p, home string) (string, error) {
	if p == "~" {
		return home, nil
	}
	if strings.HasPrefix(p, "~/") {
		p = filepath.Join(home, p[2:])
	}
	if !filepath.IsAbs(p) {
		return "", fmt.Errorf("path %q must be absolute or start with ~/", p)
	}
	return filepath.Clean(p), nil
}

// Excluded reports whether p is, or is inside, an excluded path.
func (c *Config) Excluded(p string) bool {
	lp := strings.ToLower(p)
	for _, x := range c.Exclude {
		lx := strings.ToLower(x)
		if lp == lx || strings.HasPrefix(lp, lx+"/") {
			return true
		}
	}
	return false
}
