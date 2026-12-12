package rules

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestBuiltinIsValid(t *testing.T) {
	rs, err := Builtin()
	if err != nil {
		t.Fatal(err)
	}
	if len(rs) < 10 {
		t.Fatalf("expected the full builtin set, got %d rules", len(rs))
	}
	for _, r := range rs {
		if r.Description == "" {
			t.Errorf("rule %s has no description", r.ID)
		}
	}
}

// No builtin pattern may reach into folders that hold personal data or
// credentials, even before the safety guard runs.
func TestBuiltinStaysOutOfPersonalFolders(t *testing.T) {
	rs, _ := Builtin()
	forbidden := []string{"~/Documents", "~/Desktop", "~/Pictures", "~/Movies", "~/Music", "~/.ssh",
		"~/Library/Keychains", "~/Library/Mobile Documents", "~/Library/Mail", "~/Library/Messages"}
	for _, r := range rs {
		for _, p := range r.Paths {
			for _, f := range forbidden {
				if strings.HasPrefix(strings.ToLower(p), strings.ToLower(f)) {
					t.Errorf("rule %s pattern %q reaches into %s", r.ID, p, f)
				}
			}
		}
	}
}

func TestValidateRejectsBroadPatterns(t *testing.T) {
	bad := []string{"~/*", "~/Library", "/tmp/x", "~/../etc/x", "~/*/Caches", "~/Library/**/x", "~/Library/./Caches"}
	for _, p := range bad {
		err := Validate([]Rule{{ID: "x", Name: "x", Risk: Safe, Paths: []string{p}}})
		if err == nil {
			t.Errorf("pattern %q should be rejected", p)
		}
	}
}

func TestValidateRejectsDuplicatesAndBadRisk(t *testing.T) {
	ok := Rule{ID: "a", Name: "a", Risk: Safe, Paths: []string{"~/Library/Caches/*"}}
	if err := Validate([]Rule{ok, ok}); err == nil {
		t.Error("duplicate ids should be rejected")
	}
	bad := ok
	bad.Risk = "yolo"
	if err := Validate([]Rule{bad}); err == nil {
		t.Error("unknown risk should be rejected")
	}
}

func TestParseRejectsUnknownFields(t *testing.T) {
	if _, err := Parse([]byte(`[{"id":"a","name":"a","risk":"safe","paths":["~/a/b"],"recursive":true}]`)); err == nil {
		t.Error("unknown fields should be rejected")
	}
}

func TestExpandAppliesExcludes(t *testing.T) {
	home := t.TempDir()
	for _, d := range []string{"Library/Caches/com.apple.Safari", "Library/Caches/com.foo", "Library/Caches/diskundo"} {
		os.MkdirAll(filepath.Join(home, d), 0o755)
	}
	r := Rule{ID: "c", Paths: []string{"~/Library/Caches/*"}, Exclude: []string{"com.apple.*", "diskundo"}}
	got, err := r.Expand(home)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || filepath.Base(got[0]) != "com.foo" {
		t.Fatalf("Expand = %v, want only com.foo", got)
	}
}

func TestExpandEscapesHome(t *testing.T) {
	// A home path containing glob characters must be taken literally.
	base := t.TempDir()
	home := filepath.Join(base, "us[e]r")
	other := filepath.Join(base, "user")
	os.MkdirAll(filepath.Join(home, "Library/Caches/a"), 0o755)
	os.MkdirAll(filepath.Join(other, "Library/Caches/b"), 0o755)
	r := Rule{ID: "c", Paths: []string{"~/Library/Caches/*"}}
	got, _ := r.Expand(home)
	if len(got) != 1 || filepath.Base(got[0]) != "a" {
		t.Fatalf("Expand = %v, want only %s/Library/Caches/a", got, home)
	}
}
