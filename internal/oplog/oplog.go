// Package oplog appends an audit trail of every change diskundo makes.
package oplog

import (
	"bufio"
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// Event is one line in the log.
type Event struct {
	Time    time.Time `json:"time"`
	Command string    `json:"command"`
	Action  string    `json:"action"` // quarantine, delete, restore, empty, skip
	Path    string    `json:"path,omitempty"`
	Bytes   int64     `json:"bytes,omitempty"`
	Session string    `json:"session,omitempty"`
	Result  string    `json:"result"` // ok or an error message
}

// Logger writes JSON lines. Logging failures never stop an operation.
type Logger struct {
	path string
	mu   sync.Mutex
}

// New returns a logger writing to dir/operations.log. Setting the
// DISKUNDO_NO_LOG environment variable disables logging.
func New(dir string) *Logger {
	if os.Getenv("DISKUNDO_NO_LOG") != "" {
		return &Logger{}
	}
	return &Logger{path: filepath.Join(dir, "operations.log")}
}

// Path returns the log file location ("" when disabled).
func (l *Logger) Path() string { return l.path }

// Record appends ev.
func (l *Logger) Record(ev Event) {
	if l == nil || l.path == "" {
		return
	}
	if ev.Time.IsZero() {
		ev.Time = time.Now()
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if err := os.MkdirAll(filepath.Dir(l.path), 0o700); err != nil {
		return
	}
	f, err := os.OpenFile(l.path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return
	}
	defer f.Close()
	b, _ := json.Marshal(ev)
	_, _ = f.Write(append(b, '\n'))
}

// Tail returns the last n events.
func (l *Logger) Tail(n int) ([]Event, error) {
	if l.path == "" {
		return nil, nil
	}
	f, err := os.Open(l.path)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var all []Event
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		var ev Event
		if json.Unmarshal(sc.Bytes(), &ev) == nil {
			all = append(all, ev)
		}
	}
	if len(all) > n {
		all = all[len(all)-n:]
	}
	return all, sc.Err()
}
