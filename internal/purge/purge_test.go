package purge

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/spacejiz/diskundo/internal/safety"
)

func mk(t *testing.T, root string, files ...string) {
	t.Helper()
	for _, f := range files {
		p := filepath.Join(root, f)
		os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, []byte("data-data-data"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func TestFind(t *testing.T) {
	home, _ := filepath.EvalSymlinks(t.TempDir())
	code := filepath.Join(home, "code")
	mk(t, code,
		"web/package.json", "web/node_modules/react/index.js", "web/node_modules/a/node_modules/b/x.js",
		"rust/Cargo.toml", "rust/target/debug/bin",
		"notes/build/important.txt",                 // "build" without a manifest: never touched
		"docs/target/report.pdf",                    // "target" without Cargo.toml/pom.xml
		"site/package.json", "site/dist/index.html", // dist is review-level
	)
	// A symlinked node_modules is never followed or removed.
	mk(t, home, "elsewhere/keep.txt")
	mk(t, code, "linked/package.json")
	os.Symlink(filepath.Join(home, "elsewhere"), filepath.Join(code, "linked", "node_modules"))

	g, _ := safety.NewGuard(home, nil, nil, ArtifactNames())
	// Pretend everything is old so it is pre-selected.
	items, _ := Find(context.Background(), Options{Roots: []string{code}, Guard: g, Now: time.Now().AddDate(1, 0, 0)})

	got := map[string]bool{}
	for _, it := range items {
		rel, _ := filepath.Rel(code, it.Path)
		got[rel] = it.Selected
	}
	want := map[string]bool{"web/node_modules": true, "rust/target": true, "site/dist": false}
	if len(got) != len(want) {
		t.Fatalf("found %v, want %v", got, want)
	}
	for k, sel := range want {
		if s, ok := got[k]; !ok || s != sel {
			t.Errorf("%s: found=%v selected=%v, want selected=%v", k, ok, s, sel)
		}
	}
}

func TestFindSkipsGitTracked(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	home, _ := filepath.EvalSymlinks(t.TempDir())
	repo := filepath.Join(home, "code", "vendored")
	mk(t, repo, "package.json", "node_modules/pkg/index.js")
	run := func(args ...string) {
		cmd := exec.Command("git", append([]string{"-C", repo}, args...)...)
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	run("init", "-q")
	run("add", "-A")
	run("commit", "-qm", "vendored deps")

	g, _ := safety.NewGuard(home, nil, nil, ArtifactNames())
	items, skips := Find(context.Background(), Options{Roots: []string{filepath.Join(home, "code")}, Guard: g, Now: time.Now()})
	if len(items) != 0 {
		t.Fatalf("git-tracked node_modules must be skipped, got %v", items)
	}
	if len(skips) != 1 {
		t.Fatalf("want one skip, got %v", skips)
	}
}

func TestRecentNotPreselected(t *testing.T) {
	home, _ := filepath.EvalSymlinks(t.TempDir())
	mk(t, home, "code/app/package.json", "code/app/node_modules/x/i.js")
	g, _ := safety.NewGuard(home, nil, nil, ArtifactNames())
	items, _ := Find(context.Background(), Options{Roots: []string{filepath.Join(home, "code")}, Guard: g, Now: time.Now()})
	if len(items) != 1 || items[0].Selected {
		t.Fatalf("a just-modified artifact must be listed but not selected: %+v", items)
	}
}
