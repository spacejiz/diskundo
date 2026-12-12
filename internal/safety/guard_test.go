package safety

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func setup(t *testing.T) (string, *Guard) {
	t.Helper()
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	apps := filepath.Join(home, "Apps")
	for _, d := range []string{
		"Library/Caches/com.example.app",
		"Library/Keychains/login",
		"Library/Mobile Documents/x",
		"Documents/proj/node_modules",
		"Documents/notes",
		"Pictures/Photos Library.photoslibrary/db",
		"code/repo/.git/objects",
		"code/repo/node_modules",
		"Apps/Foo.app/Contents",
		"Apps/readme",
		"real/cache",
	} {
		if err := os.MkdirAll(filepath.Join(home, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(filepath.Join(home, "real"), filepath.Join(home, "Library", "Linked")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(home, "Documents"), filepath.Join(home, "Library", "Caches", "evil")); err != nil {
		t.Fatal(err)
	}
	g, err := NewGuard(home, []string{apps}, nil, []string{"node_modules"})
	if err != nil {
		t.Fatal(err)
	}
	return home, g
}

func TestGuard(t *testing.T) {
	home, g := setup(t)
	j := func(p string) string { return filepath.Join(home, p) }
	cases := []struct {
		path  string
		scope Scope
		ok    bool
		why   string
	}{
		{j("Library/Caches/com.example.app"), ScopeDefault, true, ""},
		{home, ScopeDefault, false, "outside"},
		{j("Library"), ScopeDefault, false, "top-level"},
		{"/", ScopeDefault, false, "outside"},
		{"/System/Library", ScopeDefault, false, "outside"},
		{"relative/path", ScopeDefault, false, "absolute"},
		{home + "/Library/Caches/../Keychains", ScopeDefault, false, "normalized"},
		{j("Library/Keychains/login"), ScopeDefault, false, "protected"},
		{j("library/keychains/login"), ScopeDefault, false, "protected"}, // APFS is case-insensitive
		{j("Library/Mobile Documents/x"), ScopeDefault, false, "protected"},
		{j("Documents/notes"), ScopeDefault, false, "personal"},
		{j("Documents/notes"), ScopeProjectArtifact, false, "artifact"},
		{j("Documents/proj/node_modules"), ScopeDefault, false, "personal"},
		{j("Documents/proj/node_modules"), ScopeProjectArtifact, true, ""},
		{j("Pictures/Photos Library.photoslibrary/db"), ScopeDefault, false, "library"},
		{j("code/repo/.git/objects"), ScopeDefault, false, ".git"},
		{j("code/repo/node_modules"), ScopeProjectArtifact, true, ""},
		{j("Library/Linked"), ScopeDefault, false, "symbolic link"},
		{j("Library/Linked/cache"), ScopeDefault, false, "parent path"},
		{j("Library/Caches/evil"), ScopeDefault, false, "symbolic link"},
		{j("Apps/Foo.app"), ScopeDefault, true, ""},
		{j("Apps/readme"), ScopeDefault, false, ".app"},
		{j("Library/Caches/missing"), ScopeDefault, false, "stat"},
	}
	for _, c := range cases {
		err := g.Check(c.path, c.scope)
		if c.ok && err != nil {
			t.Errorf("Check(%q) = %v, want ok", c.path, err)
		}
		if !c.ok {
			if err == nil {
				t.Errorf("Check(%q) = ok, want refusal (%s)", c.path, c.why)
			} else if !strings.Contains(err.Error(), c.why) {
				t.Errorf("Check(%q) = %v, want reason containing %q", c.path, err, c.why)
			}
		}
	}
}

func TestGuardAncestorOfProtected(t *testing.T) {
	home, g := setup(t)
	// ~/Library/Mobile Documents is protected, so is anything that contains it.
	if err := g.Check(filepath.Join(home, "Library"), ScopeDefault); err == nil {
		t.Fatal("removing an ancestor of a protected path must be refused")
	}
}

func TestGuardExtraProtected(t *testing.T) {
	home, _ := setup(t)
	g, err := NewGuard(home, nil, []string{filepath.Join(home, "Library/Caches/com.example.app")}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := g.Check(filepath.Join(home, "Library/Caches/com.example.app"), ScopeDefault); err == nil {
		t.Fatal("user-protected path must be refused")
	}
}
