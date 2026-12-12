// Package rules defines what `diskundo clean` looks for.
//
// Rules are data (builtin.json), not code, so every target can be reviewed
// in one file and a pull request that adds a target is easy to audit.
package rules

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"fmt"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

//go:embed builtin.json
var builtinJSON []byte

// Risk tells the user how careful to be with a rule.
type Risk string

const (
	// Safe rules are selected by default: the data is regenerated automatically.
	Safe Risk = "safe"
	// Review rules are never selected by default: removing them has a cost
	// (re-download, lost debug symbols, ...).
	Review Risk = "review"
)

// Rule is one cleanup target.
type Rule struct {
	ID          string   `json:"id"`
	Name        string   `json:"name"`
	Category    string   `json:"category"`
	Risk        Risk     `json:"risk"`
	Description string   `json:"description"`
	Paths       []string `json:"paths"`             // globs relative to ~/
	Exclude     []string `json:"exclude,omitempty"` // globs matched against the base name
	MinAgeDays  int      `json:"min_age_days,omitempty"`
}

var idPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`)

// Builtin returns the embedded rule set.
func Builtin() ([]Rule, error) {
	return Parse(builtinJSON)
}

// Parse decodes and validates rules from JSON.
func Parse(b []byte) ([]Rule, error) {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	var rs []Rule
	if err := dec.Decode(&rs); err != nil {
		return nil, fmt.Errorf("parse rules: %w", err)
	}
	if err := Validate(rs); err != nil {
		return nil, err
	}
	return rs, nil
}

// Validate checks rules for structural mistakes that could widen their reach.
func Validate(rs []Rule) error {
	seen := map[string]bool{}
	for _, r := range rs {
		if !idPattern.MatchString(r.ID) {
			return fmt.Errorf("rule %q: invalid id", r.ID)
		}
		if seen[r.ID] {
			return fmt.Errorf("rule %q: duplicate id", r.ID)
		}
		seen[r.ID] = true
		if r.Name == "" {
			return fmt.Errorf("rule %q: missing name", r.ID)
		}
		if r.Risk != Safe && r.Risk != Review {
			return fmt.Errorf("rule %q: risk must be %q or %q", r.ID, Safe, Review)
		}
		if r.MinAgeDays < 0 {
			return fmt.Errorf("rule %q: min_age_days must be >= 0", r.ID)
		}
		if len(r.Paths) == 0 {
			return fmt.Errorf("rule %q: no paths", r.ID)
		}
		for _, p := range r.Paths {
			if err := validatePattern(p); err != nil {
				return fmt.Errorf("rule %q: %w", r.ID, err)
			}
		}
		for _, x := range r.Exclude {
			if _, err := filepath.Match(x, ""); err != nil || strings.Contains(x, "/") {
				return fmt.Errorf("rule %q: bad exclude pattern %q", r.ID, x)
			}
		}
	}
	return nil
}

func validatePattern(p string) error {
	if !strings.HasPrefix(p, "~/") {
		return fmt.Errorf("path %q must start with ~/", p)
	}
	rel := strings.TrimPrefix(p, "~/")
	if filepath.Clean(rel) != rel {
		return fmt.Errorf("path %q is not normalized", p)
	}
	parts := strings.Split(rel, "/")
	if len(parts) < 2 {
		return fmt.Errorf("path %q is too broad (needs at least two components)", p)
	}
	if strings.ContainsAny(parts[0], "*?[") {
		return fmt.Errorf("path %q has a wildcard in its first component", p)
	}
	for _, c := range parts {
		if c == ".." || c == "**" {
			return fmt.Errorf("path %q contains %q", p, c)
		}
	}
	if _, err := filepath.Match(rel, ""); err != nil {
		return fmt.Errorf("path %q: %w", p, err)
	}
	return nil
}

// Expand resolves the rule's globs under home, applies excludes and returns
// sorted, de-duplicated absolute paths that exist.
func (r Rule) Expand(home string) ([]string, error) {
	seen := map[string]bool{}
	var out []string
	for _, pat := range r.Paths {
		abs := filepath.Join(escapeGlob(home), strings.TrimPrefix(pat, "~/"))
		matches, err := filepath.Glob(abs)
		if err != nil {
			return nil, fmt.Errorf("rule %q: %w", r.ID, err)
		}
		for _, m := range matches {
			if seen[m] || r.excluded(filepath.Base(m)) {
				continue
			}
			seen[m] = true
			out = append(out, m)
		}
	}
	sort.Strings(out)
	return out, nil
}

// escapeGlob makes a literal path safe to prefix a glob pattern with.
func escapeGlob(p string) string {
	return strings.NewReplacer(`\`, `\\`, "*", `\*`, "?", `\?`, "[", `\[`).Replace(p)
}

func (r Rule) excluded(base string) bool {
	for _, x := range r.Exclude {
		if ok, _ := filepath.Match(x, base); ok {
			return true
		}
	}
	return false
}

// Select filters rules: disabled ids are dropped, and review rules are kept
// only if includeReview is set.
func Select(rs []Rule, disabled []string, includeReview bool) []Rule {
	off := map[string]bool{}
	for _, d := range disabled {
		off[d] = true
	}
	var out []Rule
	for _, r := range rs {
		if off[r.ID] || (r.Risk == Review && !includeReview) {
			continue
		}
		out = append(out, r)
	}
	return out
}

// ByID finds a rule.
func ByID(rs []Rule, id string) (Rule, bool) {
	for _, r := range rs {
		if r.ID == id {
			return r, true
		}
	}
	return Rule{}, false
}
