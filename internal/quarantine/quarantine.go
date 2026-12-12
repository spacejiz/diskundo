// Package quarantine moves removed files aside instead of deleting them, so
// every diskundo operation can be undone until the retention period ends.
//
// Each run gets a session directory with an append-only journal. An entry is
// journaled *before* its file is moved, so a crash mid-move never leaves a
// file in quarantine that the journal does not know about.
package quarantine

import (
	"bufio"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/spacejiz/diskundo/internal/fsutil"
)

// ErrCrossDevice means the file lives on another volume and cannot be moved
// into quarantine with a rename.
var ErrCrossDevice = errors.New("file is on a different volume than the quarantine")

const journalName = "journal.jsonl"

// Store is the quarantine root.
type Store struct {
	Root string
	Now  func() time.Time
	// ExcludeFromBackup asks Time Machine to skip the quarantine (best effort).
	ExcludeFromBackup bool
}

// New returns a store rooted at root.
func New(root string) *Store { return &Store{Root: root, Now: time.Now} }

// Entry is one quarantined file or directory.
type Entry struct {
	N        int       `json:"n"`
	Original string    `json:"original"`
	Stored   string    `json:"stored"` // name inside the session's items dir
	Bytes    int64     `json:"bytes"`
	Group    string    `json:"group"`
	At       time.Time `json:"at"`
	State    string    `json:"-"` // pending, stored, restored
}

// Session is one diskundo run.
type Session struct {
	ID      string
	Command string
	Created time.Time
	Entries []Entry
	Dir     string

	mu      sync.Mutex
	journal *os.File
}

type record struct {
	Op      string    `json:"op"`
	ID      string    `json:"id,omitempty"`
	Command string    `json:"command,omitempty"`
	Created time.Time `json:"created,omitempty"`
	Entry   *Entry    `json:"entry,omitempty"`
	N       int       `json:"n,omitempty"`
}

func (s *Store) ensureRoot() error {
	if err := os.MkdirAll(s.Root, 0o700); err != nil {
		return err
	}
	marker := filepath.Join(s.Root, ".metadata_never_index")
	if _, err := os.Stat(marker); errors.Is(err, fs.ErrNotExist) {
		_ = os.WriteFile(marker, nil, 0o600)
		if s.ExcludeFromBackup {
			_ = exec.Command("tmutil", "addexclusion", s.Root).Run()
		}
	}
	return nil
}

// Begin starts a new session.
func (s *Store) Begin(command string) (*Session, error) {
	if err := s.ensureRoot(); err != nil {
		return nil, err
	}
	now := s.Now()
	var rnd [3]byte
	_, _ = rand.Read(rnd[:])
	id := now.Format("20060102-150405") + "-" + hex.EncodeToString(rnd[:])
	dir := filepath.Join(s.Root, id)
	if err := os.MkdirAll(filepath.Join(dir, "items"), 0o700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(filepath.Join(dir, journalName), os.O_CREATE|os.O_WRONLY|os.O_APPEND|os.O_EXCL, 0o600)
	if err != nil {
		return nil, err
	}
	sess := &Session{ID: id, Command: command, Created: now, Dir: dir, journal: f}
	if err := sess.write(record{Op: "session", ID: id, Command: command, Created: now}); err != nil {
		f.Close()
		return nil, err
	}
	return sess, nil
}

func (s *Session) write(r record) error {
	if s.journal == nil {
		f, err := os.OpenFile(filepath.Join(s.Dir, journalName), os.O_WRONLY|os.O_APPEND, 0o600)
		if err != nil {
			return err
		}
		s.journal = f
	}
	b, err := json.Marshal(r)
	if err != nil {
		return err
	}
	if _, err := s.journal.Write(append(b, '\n')); err != nil {
		return err
	}
	return s.journal.Sync()
}

// Close releases the journal file.
func (s *Session) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.journal == nil {
		return nil
	}
	err := s.journal.Close()
	s.journal = nil
	return err
}

// Move renames orig into the session. It is journaled first.
func (s *Session) Move(orig string, bytes int64, group string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := len(s.Entries) + 1
	e := Entry{N: n, Original: orig, Stored: fmt.Sprintf("%05d-%s", n, safeName(filepath.Base(orig))), Bytes: bytes, Group: group, At: time.Now()}
	if err := s.write(record{Op: "move", Entry: &e}); err != nil {
		return fmt.Errorf("journal: %w", err)
	}
	if err := os.Rename(orig, filepath.Join(s.Dir, "items", e.Stored)); err != nil {
		_ = s.write(record{Op: "abort", N: n})
		if errors.Is(err, syscall.EXDEV) {
			return ErrCrossDevice
		}
		return err
	}
	if err := s.write(record{Op: "moved", N: n}); err != nil {
		return fmt.Errorf("journal: %w", err)
	}
	e.State = "stored"
	s.Entries = append(s.Entries, e)
	return nil
}

func safeName(s string) string {
	s = strings.Map(func(r rune) rune {
		if r == '/' || r < 0x20 {
			return '_'
		}
		return r
	}, s)
	if len(s) > 80 {
		s = s[:80]
	}
	return s
}

// Bytes is the total size of entries still in quarantine.
func (s *Session) Bytes() int64 {
	var n int64
	for _, e := range s.Entries {
		if e.State == "stored" {
			n += e.Bytes
		}
	}
	return n
}

// Live returns entries still in quarantine.
func (s *Session) Live() []Entry {
	var out []Entry
	for _, e := range s.Entries {
		if e.State == "stored" {
			out = append(out, e)
		}
	}
	return out
}

// Sessions loads every session, newest first.
func (s *Store) Sessions() ([]*Session, error) {
	des, err := os.ReadDir(s.Root)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []*Session
	for _, d := range des {
		if !d.IsDir() {
			continue
		}
		sess, err := s.load(d.Name())
		if err != nil {
			continue
		}
		out = append(out, sess)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Created.After(out[j].Created) })
	return out, nil
}

// Get loads one session by id or unique id prefix.
func (s *Store) Get(id string) (*Session, error) {
	all, err := s.Sessions()
	if err != nil {
		return nil, err
	}
	var hit *Session
	for _, sess := range all {
		if sess.ID == id {
			return sess, nil
		}
		if strings.HasPrefix(sess.ID, id) {
			if hit != nil {
				return nil, fmt.Errorf("session id %q is ambiguous", id)
			}
			hit = sess
		}
	}
	if hit == nil {
		return nil, fmt.Errorf("no quarantine session %q", id)
	}
	return hit, nil
}

func (s *Store) load(id string) (*Session, error) {
	dir := filepath.Join(s.Root, id)
	f, err := os.Open(filepath.Join(dir, journalName))
	if err != nil {
		return nil, err
	}
	defer f.Close()
	sess := &Session{Dir: dir}
	byN := map[int]*Entry{}
	var order []int
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), 4*1024*1024)
	for sc.Scan() {
		var r record
		if json.Unmarshal(sc.Bytes(), &r) != nil {
			continue // a torn last line after a crash
		}
		switch r.Op {
		case "session":
			sess.ID, sess.Command, sess.Created = r.ID, r.Command, r.Created
		case "move":
			if r.Entry != nil {
				e := *r.Entry
				e.State = "pending"
				byN[e.N] = &e
				order = append(order, e.N)
			}
		case "moved":
			if e := byN[r.N]; e != nil {
				e.State = "stored"
			}
		case "abort":
			delete(byN, r.N)
		case "restored", "purged":
			if e := byN[r.N]; e != nil {
				e.State = r.Op
			}
		}
	}
	if sess.ID != id {
		return nil, fmt.Errorf("session %s: journal header mismatch", id)
	}
	for _, n := range order {
		e := byN[n]
		if e == nil {
			continue
		}
		if e.State == "pending" {
			// Crashed between journaling and confirming: trust the disk.
			if _, err := os.Lstat(sess.storedPath(*e)); err == nil {
				e.State = "stored"
			} else {
				continue
			}
		}
		sess.Entries = append(sess.Entries, *e)
	}
	return sess, nil
}

func (s *Session) storedPath(e Entry) string {
	return filepath.Join(s.Dir, "items", filepath.Base(e.Stored))
}

// RestoreResult reports what Restore did.
type RestoreResult struct {
	Restored []Entry
	Failed   map[string]error // original path -> reason
}

// Restore moves matching entries back to their original location. An entry
// whose original path is occupied again is left in quarantine.
func (s *Session) Restore(match func(Entry) bool) RestoreResult {
	res := RestoreResult{Failed: map[string]error{}}
	for i, e := range s.Entries {
		if e.State != "stored" || (match != nil && !match(e)) {
			continue
		}
		if !filepath.IsAbs(e.Original) || filepath.Clean(e.Original) != e.Original {
			res.Failed[e.Original] = errors.New("journal has an invalid original path")
			continue
		}
		if _, err := os.Lstat(e.Original); err == nil {
			res.Failed[e.Original] = errors.New("something already exists at the original path")
			continue
		}
		if err := os.MkdirAll(filepath.Dir(e.Original), 0o755); err != nil {
			res.Failed[e.Original] = err
			continue
		}
		if err := os.Rename(s.storedPath(e), e.Original); err != nil {
			res.Failed[e.Original] = err
			continue
		}
		s.mu.Lock()
		_ = s.write(record{Op: "restored", N: e.N})
		s.mu.Unlock()
		s.Entries[i].State = "restored"
		res.Restored = append(res.Restored, s.Entries[i])
	}
	_ = s.Close()
	return res
}

// Delete permanently removes the session and everything in it.
func (s *Store) Delete(sess *Session) error {
	_ = sess.Close()
	root := filepath.Clean(s.Root)
	if filepath.Dir(sess.Dir) != root || filepath.Base(sess.Dir) != sess.ID {
		return fmt.Errorf("refusing to delete %s: not a session directory", sess.Dir)
	}
	return fsutil.RemoveAllForce(sess.Dir)
}

// Expire deletes sessions older than retention and reports bytes freed.
func (s *Store) Expire(retention time.Duration) (int64, int, error) {
	all, err := s.Sessions()
	if err != nil {
		return 0, 0, err
	}
	var freed int64
	var n int
	cutoff := s.Now().Add(-retention)
	for _, sess := range all {
		if sess.Created.After(cutoff) {
			continue
		}
		b := sess.Bytes()
		if err := s.Delete(sess); err != nil {
			return freed, n, err
		}
		freed += b
		n++
	}
	return freed, n, nil
}

// ExpiresAt is when a session will be deleted automatically.
func (s *Session) ExpiresAt(retention time.Duration) time.Time { return s.Created.Add(retention) }
