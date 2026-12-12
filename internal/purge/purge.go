// Package purge finds rebuildable build artifacts inside project folders.
//
// A directory only counts as an artifact when its name is known AND the
// project manifest that produces it sits next to it (node_modules needs a
// package.json, target needs Cargo.toml or pom.xml, ...). A folder that just
// happens to be called "build" is never touched.
package purge

import (
	"bytes"
	"context"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/spacejiz/diskundo/internal/plan"
	"github.com/spacejiz/diskundo/internal/rules"
	"github.com/spacejiz/diskundo/internal/safety"
	"github.com/spacejiz/diskundo/internal/scan"
)

// Kind is one artifact type.
type Kind struct {
	Dir     string
	Markers []string // any one must exist in the parent directory
	Risk    rules.Risk
}

var gradle = []string{"build.gradle", "build.gradle.kts", "settings.gradle", "settings.gradle.kts"}
var js = []string{"package.json"}

// Kinds is the artifact catalogue.
var Kinds = []Kind{
	{"node_modules", js, rules.Safe},
	{".next", js, rules.Safe},
	{".nuxt", js, rules.Safe},
	{".svelte-kit", js, rules.Safe},
	{".turbo", js, rules.Safe},
	{".parcel-cache", js, rules.Safe},
	{".angular", js, rules.Safe},
	{"dist", js, rules.Review},
	{"target", []string{"Cargo.toml", "pom.xml"}, rules.Safe},
	{".build", []string{"Package.swift"}, rules.Safe},
	{"Pods", []string{"Podfile"}, rules.Safe},
	{"build", gradle, rules.Safe},
	{".gradle", gradle, rules.Safe},
	{".dart_tool", []string{"pubspec.yaml"}, rules.Safe},
	{"build", []string{"pubspec.yaml"}, rules.Safe},
	{".venv", []string{"pyproject.toml", "requirements.txt", "setup.py", "Pipfile"}, rules.Review},
	{"venv", []string{"pyproject.toml", "requirements.txt", "setup.py", "Pipfile"}, rules.Review},
	{".tox", []string{"tox.ini", "pyproject.toml"}, rules.Safe},
	{"vendor", []string{"composer.json"}, rules.Review},
	{"_build", []string{"mix.exs"}, rules.Safe},
	{"deps", []string{"mix.exs"}, rules.Review},
	{".zig-cache", []string{"build.zig"}, rules.Safe},
	{"zig-out", []string{"build.zig"}, rules.Safe},
	{"cmake-build-debug", []string{"CMakeLists.txt"}, rules.Safe},
	{"cmake-build-release", []string{"CMakeLists.txt"}, rules.Safe},
}

// ArtifactNames lists every directory name purge can remove.
func ArtifactNames() []string {
	seen := map[string]bool{}
	var out []string
	for _, k := range Kinds {
		if !seen[k.Dir] {
			seen[k.Dir] = true
			out = append(out, k.Dir)
		}
	}
	return out
}

// Directories never descended into while searching.
var skipDirs = map[string]bool{".git": true, ".hg": true, ".svn": true, ".Trash": true, "Library": true}

// Options configures a search.
type Options struct {
	Roots         []string
	MaxDepth      int
	Guard         *safety.Guard
	Excluded      func(string) bool
	Now           time.Time
	RecentDays    int  // artifacts changed within this many days are not pre-selected
	IncludeRecent bool // pre-select recent artifacts anyway
}

// Match returns the artifact kind for dir, if dir is an artifact.
func Match(dir string) (Kind, string, bool) {
	name, parent := filepath.Base(dir), filepath.Dir(dir)
	for _, k := range Kinds {
		if k.Dir != name {
			continue
		}
		for _, m := range k.Markers {
			if fi, err := os.Lstat(filepath.Join(parent, m)); err == nil && fi.Mode().IsRegular() {
				return k, m, true
			}
		}
	}
	return Kind{}, "", false
}

// Find searches the roots and returns measured candidates.
func Find(ctx context.Context, o Options) ([]plan.Item, []plan.Skip) {
	names := map[string]bool{}
	for _, n := range ArtifactNames() {
		names[n] = true
	}
	if o.MaxDepth <= 0 {
		o.MaxDepth = 8
	}
	var items []*plan.Item
	var skips []plan.Skip
	seen := map[string]bool{}

	for _, root := range o.Roots {
		r, err := filepath.EvalSymlinks(root)
		if err != nil {
			skips = append(skips, plan.Skip{Path: root, Reason: err.Error()})
			continue
		}
		base := strings.Count(r, string(filepath.Separator))
		_ = filepath.WalkDir(r, func(p string, d fs.DirEntry, err error) error {
			if ctx.Err() != nil {
				return fs.SkipAll
			}
			if err != nil {
				if d != nil && d.IsDir() {
					return fs.SkipDir
				}
				return nil
			}
			if !d.IsDir() || p == r { // symlinks report !IsDir and are never followed
				return nil
			}
			name := d.Name()
			if skipDirs[name] {
				return fs.SkipDir
			}
			if strings.Count(p, string(filepath.Separator))-base > o.MaxDepth {
				return fs.SkipDir
			}
			if !names[name] {
				return nil
			}
			k, marker, ok := Match(p)
			if !ok {
				return nil
			}
			if seen[p] {
				return fs.SkipDir
			}
			seen[p] = true
			guardErr := o.Guard.Check(p, safety.ScopeProjectArtifact)
			switch {
			case o.Excluded != nil && o.Excluded(p):
				skips = append(skips, plan.Skip{Path: p, Reason: "excluded in config"})
			case guardErr != nil:
				skips = append(skips, plan.Skip{Path: p, Reason: guardErr.Error()})
			case gitTracked(p):
				skips = append(skips, plan.Skip{Path: p, Reason: "contains files tracked by git"})
			default:
				items = append(items, &plan.Item{Path: p, Group: k.Dir, Risk: string(k.Risk), Note: "next to " + marker})
			}
			return fs.SkipDir
		})
	}

	recentDays := o.RecentDays
	if recentDays <= 0 {
		recentDays = 7
	}
	cutoff := o.Now.AddDate(0, 0, -recentDays)
	skips = append(skips, scan.Measure(ctx, items, nil)...)
	var out []plan.Item
	for _, it := range items {
		if it.Path == "" {
			continue
		}
		recent := it.Newest.After(cutoff)
		if recent {
			it.Note += ", changed recently"
		}
		it.Selected = it.Risk == string(rules.Safe) && (!recent || o.IncludeRecent)
		out = append(out, *it)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Bytes > out[j].Bytes })
	return out, skips
}

// gitTracked reports whether git tracks anything inside dir. The repository
// being scanned may be untrusted, so its config must not be able to run
// programs (core.fsmonitor) while we ask.
func gitTracked(dir string) bool {
	cmd := exec.Command("git",
		"-c", "core.fsmonitor=false",
		"-c", "core.hooksPath=/dev/null",
		"-C", filepath.Dir(dir),
		"ls-files", "--", filepath.Base(dir))
	cmd.Env = append(os.Environ(), "GIT_OPTIONAL_LOCKS=0", "GIT_CONFIG_NOSYSTEM=1")
	out, err := cmd.Output()
	return err == nil && len(bytes.TrimSpace(out)) > 0
}

// DefaultRoots returns common project folders that exist under home.
func DefaultRoots(home string) []string {
	var out []string
	for _, rel := range []string{"work", "Projects", "projects", "Developer", "dev", "code", "src", "repos", "workspace", "Documents/GitHub", "Documents/Projects"} {
		p := filepath.Join(home, rel)
		if fi, err := os.Stat(p); err == nil && fi.IsDir() {
			dup := false
			for _, o := range out {
				if strings.EqualFold(o, p) {
					dup = true
				}
			}
			if !dup {
				out = append(out, p)
			}
		}
	}
	return out
}
