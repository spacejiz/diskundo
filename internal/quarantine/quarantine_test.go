package quarantine

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func write(t *testing.T, p, s string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(s), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestMoveAndRestore(t *testing.T) {
	dir := t.TempDir()
	st := New(filepath.Join(dir, "q"))
	a := filepath.Join(dir, "cache", "a", "file.txt")
	b := filepath.Join(dir, "cache", "b")
	write(t, a, "hello")
	write(t, filepath.Join(b, "x"), "x")

	sess, err := st.Begin("clean")
	if err != nil {
		t.Fatal(err)
	}
	if err := sess.Move(filepath.Dir(a), 5, "r"); err != nil {
		t.Fatal(err)
	}
	if err := sess.Move(b, 1, "r"); err != nil {
		t.Fatal(err)
	}
	sess.Close()
	if _, err := os.Stat(a); !os.IsNotExist(err) {
		t.Fatal("original should be gone after move")
	}

	loaded, err := st.Get(sess.ID[:15])
	if err != nil {
		t.Fatal(err)
	}
	if len(loaded.Live()) != 2 || loaded.Bytes() != 6 {
		t.Fatalf("loaded %d entries / %d bytes", len(loaded.Live()), loaded.Bytes())
	}

	// Restore only one, then the other.
	res := loaded.Restore(func(e Entry) bool { return e.Original == b })
	if len(res.Restored) != 1 {
		t.Fatalf("restored %d, want 1 (%v)", len(res.Restored), res.Failed)
	}
	again, _ := st.Get(sess.ID)
	if len(again.Live()) != 1 {
		t.Fatalf("after partial restore %d live, want 1", len(again.Live()))
	}
	again.Restore(nil)
	if got, _ := os.ReadFile(a); string(got) != "hello" {
		t.Fatalf("restored content %q", got)
	}
}

func TestRestoreDoesNotOverwrite(t *testing.T) {
	dir := t.TempDir()
	st := New(filepath.Join(dir, "q"))
	p := filepath.Join(dir, "c", "f")
	write(t, p, "old")
	sess, _ := st.Begin("clean")
	if err := sess.Move(p, 3, "r"); err != nil {
		t.Fatal(err)
	}
	write(t, p, "new")
	res := sess.Restore(nil)
	if len(res.Failed) != 1 {
		t.Fatal("restore over an existing file must fail")
	}
	if got, _ := os.ReadFile(p); string(got) != "new" {
		t.Fatal("existing file was overwritten")
	}
}

func TestCrashBetweenJournalAndRename(t *testing.T) {
	dir := t.TempDir()
	st := New(filepath.Join(dir, "q"))
	sess, _ := st.Begin("clean")
	// Simulate: "move" journaled, rename done, process died before "moved".
	p := filepath.Join(dir, "c", "f")
	write(t, p, "data")
	e := Entry{N: 1, Original: p, Stored: "00001-f", Bytes: 4}
	if err := sess.write(record{Op: "move", Entry: &e}); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(p, filepath.Join(sess.Dir, "items", e.Stored)); err != nil {
		t.Fatal(err)
	}
	// And a second entry that was journaled but never renamed.
	e2 := Entry{N: 2, Original: filepath.Join(dir, "c", "g"), Stored: "00002-g"}
	sess.write(record{Op: "move", Entry: &e2})
	sess.Close()

	loaded, err := st.Get(sess.ID)
	if err != nil {
		t.Fatal(err)
	}
	if live := loaded.Live(); len(live) != 1 || live[0].Original != p {
		t.Fatalf("recovered entries = %+v, want just %s", live, p)
	}
}

func TestExpire(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 1, 10, 0, 0, 0, 0, time.UTC)
	st := &Store{Root: filepath.Join(dir, "q"), Now: func() time.Time { return now.AddDate(0, 0, -8) }}
	p := filepath.Join(dir, "c", "f")
	write(t, p, "data")
	old, _ := st.Begin("clean")
	old.Move(p, 4, "r")
	old.Close()

	st.Now = func() time.Time { return now }
	q := filepath.Join(dir, "c", "g")
	write(t, q, "data")
	fresh, _ := st.Begin("clean")
	fresh.Move(q, 4, "r")
	fresh.Close()

	freed, n, err := st.Expire(7 * 24 * time.Hour)
	if err != nil || n != 1 || freed != 4 {
		t.Fatalf("Expire = %d, %d, %v; want 4 bytes from 1 session", freed, n, err)
	}
	all, _ := st.Sessions()
	if len(all) != 1 || all[0].ID != fresh.ID {
		t.Fatal("the fresh session must survive")
	}
}

func TestDeleteReadOnlyTree(t *testing.T) {
	// Go's module cache is read-only; emptying quarantine must still work.
	dir := t.TempDir()
	st := New(filepath.Join(dir, "q"))
	mod := filepath.Join(dir, "go", "pkg", "mod")
	write(t, filepath.Join(mod, "x@v1", "a.go"), "package x")
	os.Chmod(filepath.Join(mod, "x@v1"), 0o555)
	sess, _ := st.Begin("clean")
	if err := sess.Move(mod, 1, "go"); err != nil {
		t.Fatal(err)
	}
	if err := st.Delete(sess); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(sess.Dir); !os.IsNotExist(err) {
		t.Fatal("session dir should be gone")
	}
}
