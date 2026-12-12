package apply

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/spacejiz/diskundo/internal/env"
	"github.com/spacejiz/diskundo/internal/oplog"
	"github.com/spacejiz/diskundo/internal/plan"
	"github.com/spacejiz/diskundo/internal/quarantine"
	"github.com/spacejiz/diskundo/internal/rules"
	"github.com/spacejiz/diskundo/internal/safety"
	"github.com/spacejiz/diskundo/internal/scan"
)

// End to end on a fake home: scan with the real builtin rules, apply, make
// sure personal files survive, then restore everything.
func TestCleanRoundTripOnFakeHome(t *testing.T) {
	e, err := env.ForHome(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	h := e.Home
	files := map[string]string{
		"Library/Caches/com.example.app/blob":          "cache",
		"Library/Caches/com.apple.Safari/blob":         "apple",
		"Library/Logs/SomeApp/app.log":                 "log",
		"Library/Developer/Xcode/DerivedData/X/b":      "build",
		".npm/_cacache/index":                          "npm",
		"Documents/thesis.docx":                        "precious",
		"Library/Keychains/login.keychain-db":          "secret",
		"Library/Application Support/Code/User/s.json": "settings",
	}
	for rel, body := range files {
		p := filepath.Join(h, rel)
		os.MkdirAll(filepath.Dir(p), 0o755)
		os.WriteFile(p, []byte(body), 0o644)
	}
	rs, _ := rules.Builtin()
	g, _ := safety.NewGuard(h, nil, nil, nil)
	res, err := scan.Run(context.Background(), scan.Options{Rules: rules.Select(rs, nil, false), Home: h, Guard: g, Now: time.Now()})
	if err != nil {
		t.Fatal(err)
	}
	var selected []plan.Item
	for _, it := range res.Items {
		if it.Selected {
			selected = append(selected, it)
		}
	}
	if len(selected) != 4 {
		t.Fatalf("selected %d items, want 4: %+v", len(selected), selected)
	}
	store := quarantine.New(e.QuarantineDir)
	ex := &Executor{Guard: g, Store: store, Log: oplog.New(e.LogDir), Command: "clean"}
	rep, err := ex.Run(context.Background(), selected)
	if err != nil || len(rep.Failures) != 0 {
		t.Fatalf("run: %v %+v", err, rep.Failures)
	}
	for _, keep := range []string{"Documents/thesis.docx", "Library/Keychains/login.keychain-db", "Library/Caches/com.apple.Safari/blob", "Library/Application Support/Code/User/s.json"} {
		if _, err := os.Stat(filepath.Join(h, keep)); err != nil {
			t.Errorf("%s must not be touched: %v", keep, err)
		}
	}
	if _, err := os.Stat(filepath.Join(h, "Library/Caches/com.example.app")); !os.IsNotExist(err) {
		t.Error("cache should have been moved")
	}

	sess, err := store.Get(rep.Session)
	if err != nil {
		t.Fatal(err)
	}
	if r := sess.Restore(nil); len(r.Failed) != 0 {
		t.Fatal(r.Failed)
	}
	for rel, body := range files {
		if got, err := os.ReadFile(filepath.Join(h, rel)); err != nil || string(got) != body {
			t.Errorf("%s after restore: %q %v", rel, got, err)
		}
	}
}

// If a scanned directory is replaced (e.g. by a symlink to ~/Documents)
// between scan and apply, the item must be skipped.
func TestSwapBetweenScanAndApply(t *testing.T) {
	e, _ := env.ForHome(t.TempDir())
	h := e.Home
	target := filepath.Join(h, "Library/Caches/com.example.app")
	os.MkdirAll(target, 0o755)
	os.WriteFile(filepath.Join(target, "f"), []byte("x"), 0o644)
	os.MkdirAll(filepath.Join(h, "Library/Caches/other"), 0o755)
	g, _ := safety.NewGuard(h, nil, nil, nil)
	id, _ := plan.Capture(target)
	item := plan.Item{Path: target, ID: id, Bytes: 1}

	// Swap: same path, different directory.
	os.RemoveAll(target)
	os.Rename(filepath.Join(h, "Library/Caches/other"), target)

	ex := &Executor{Guard: g, Store: quarantine.New(e.QuarantineDir), Log: oplog.New(e.LogDir), Command: "clean"}
	rep, _ := ex.Run(context.Background(), []plan.Item{item})
	if len(rep.Done) != 0 || len(rep.Failures) != 1 {
		t.Fatalf("swapped directory must be skipped, report: %+v", rep)
	}

	// Replace with a symlink: the guard refuses it.
	os.RemoveAll(target)
	os.Symlink(filepath.Join(h, "Documents"), target)
	rep, _ = ex.Run(context.Background(), []plan.Item{item})
	if len(rep.Done) != 0 {
		t.Fatal("symlink must never be removed")
	}
}

func TestRequiredItemFailureStopsRun(t *testing.T) {
	e, _ := env.ForHome(t.TempDir())
	h := e.Home
	leftover := filepath.Join(h, "Library/Caches/com.example.app")
	os.MkdirAll(leftover, 0o755)
	os.WriteFile(filepath.Join(leftover, "f"), []byte("x"), 0o644)
	id, _ := plan.Capture(leftover)
	g, _ := safety.NewGuard(h, nil, nil, nil)
	ex := &Executor{Guard: g, Store: quarantine.New(e.QuarantineDir), Log: oplog.New(e.LogDir), Command: "uninstall", Required: 1}
	missingApp := plan.Item{Path: filepath.Join(h, "Library/Caches/gone")}
	rep, _ := ex.Run(context.Background(), []plan.Item{missingApp, {Path: leftover, ID: id}})
	if len(rep.Done) != 0 || rep.Stopped == "" {
		t.Fatalf("leftovers must not be removed when the app could not be: %+v", rep)
	}
	if _, err := os.Stat(leftover); err != nil {
		t.Fatal("leftover was touched")
	}
}

func TestCancelledRunTouchesNothing(t *testing.T) {
	e, _ := env.ForHome(t.TempDir())
	h := e.Home
	p := filepath.Join(h, "Library/Caches/com.example.app")
	os.MkdirAll(p, 0o755)
	id, _ := plan.Capture(p)
	g, _ := safety.NewGuard(h, nil, nil, nil)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	ex := &Executor{Guard: g, Store: quarantine.New(e.QuarantineDir), Log: oplog.New(e.LogDir), Command: "clean"}
	rep, _ := ex.Run(ctx, []plan.Item{{Path: p, ID: id}})
	if len(rep.Done) != 0 || rep.Stopped != "interrupted" {
		t.Fatalf("cancelled run must stop: %+v", rep)
	}
}
