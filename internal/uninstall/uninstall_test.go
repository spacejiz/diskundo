package uninstall

import (
	"os"
	"path/filepath"
	"testing"
)

func TestCheckRemovable(t *testing.T) {
	ok := []App{{Name: "Slack", BundleID: "com.tinyspeck.slackmacgap"}, {Name: "Notepad++", BundleID: "org.notepad-plus_plus.app"}}
	bad := []App{
		{Name: "Safari", BundleID: "com.apple.Safari"},
		{Name: "x", BundleID: ""},
		{Name: "x", BundleID: "."},
		{Name: "x", BundleID: ".."},
		{Name: "x", BundleID: "com..x"},
		{Name: "x", BundleID: "com/x"},
		{Name: "x", BundleID: "com.*"},
		{Name: "x", BundleID: "nodots"},
		{Name: ".", BundleID: "com.x.y"},
		{Name: "..", BundleID: "com.x.y"},
		{Name: ".hidden", BundleID: "com.x.y"},
	}
	for _, a := range ok {
		if err := CheckRemovable(a); err != nil {
			t.Errorf("%+v: %v", a, err)
		}
	}
	for _, a := range bad {
		if CheckRemovable(a) == nil {
			t.Errorf("%+v should be refused", a)
		}
	}
}

func touch(t *testing.T, p string) {
	t.Helper()
	os.MkdirAll(filepath.Dir(p), 0o755)
	if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestLeftoversExactOnly(t *testing.T) {
	home := t.TempDir()
	lib := filepath.Join(home, "Library")
	for _, f := range []string{
		"Application Support/Notion/a",
		"Application Support/Notion Calendar/a", // different app, must not match
		"Caches/notion.id/a",
		"Preferences/notion.id.plist",
		"Preferences/notion.id.helper.plist", // different bundle, must not match
		"Group Containers/TEAM.notion.id/a",
		"Caches/other/a",
	} {
		touch(t, filepath.Join(lib, f))
	}
	got := map[string]bool{}
	for _, l := range Leftovers(home, App{Name: "Notion", BundleID: "notion.id"}) {
		rel, _ := filepath.Rel(lib, l.Path)
		got[rel] = true
	}
	want := []string{"Application Support/Notion", "Caches/notion.id", "Preferences/notion.id.plist", "Group Containers/TEAM.notion.id"}
	if len(got) != len(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	for _, w := range want {
		if !got[w] {
			t.Errorf("missing %s (got %v)", w, got)
		}
	}
}

// Names that would resolve to a category folder itself must never match it.
func TestLeftoversNeverReturnCategoryFolder(t *testing.T) {
	home := t.TempDir()
	lib := filepath.Join(home, "Library")
	touch(t, filepath.Join(lib, "Caches", "x", "a"))
	touch(t, filepath.Join(lib, "Logs", "x", "a"))
	for _, a := range []App{{Name: ".", BundleID: "."}, {Name: "..", BundleID: ".."}, {Name: "*", BundleID: "*"}} {
		if ls := Leftovers(home, a); len(ls) != 0 {
			t.Errorf("%+v matched %v", a, ls)
		}
	}
}
