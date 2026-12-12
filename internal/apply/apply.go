// Package apply removes selected items, re-validating each one immediately
// before it is touched.
package apply

import (
	"context"
	"errors"

	"github.com/spacejiz/diskundo/internal/fsutil"
	"github.com/spacejiz/diskundo/internal/oplog"
	"github.com/spacejiz/diskundo/internal/plan"
	"github.com/spacejiz/diskundo/internal/quarantine"
	"github.com/spacejiz/diskundo/internal/safety"
)

// Executor carries out a removal.
type Executor struct {
	Guard     *safety.Guard
	Store     *quarantine.Store
	Log       *oplog.Logger
	Command   string // e.g. "clean", "purge", "uninstall Foo"
	Scope     safety.Scope
	Permanent bool // delete instead of quarantining
	// Before, if set, runs right before an item is removed (e.g. to unload a
	// LaunchAgent). Its error is ignored.
	Before func(plan.Item)
	// Required is how many leading items must succeed. If one of them fails,
	// nothing after it is touched (uninstall: no leftovers without the app).
	Required int
}

// Failure is an item that was not removed.
type Failure struct {
	Item plan.Item
	Err  error
}

// Report summarises a run.
type Report struct {
	Session  string // quarantine session id ("" when permanent or nothing moved)
	Done     []plan.Item
	Bytes    int64
	Failures []Failure
	Stopped  string // why the run ended early, if it did
}

// Run removes items in order.
func (e *Executor) Run(ctx context.Context, items []plan.Item) (Report, error) {
	var rep Report
	var sess *quarantine.Session
	defer func() {
		if sess != nil {
			_ = sess.Close()
		}
	}()

	requiredFailed := false
	for i, it := range items {
		if ctx.Err() != nil {
			rep.Stopped = "interrupted"
			break
		}
		if requiredFailed {
			rep.Stopped = "a required item could not be removed"
			break
		}
		fail := func(err error) {
			if i < e.Required {
				requiredFailed = true
			}
			rep.Failures = append(rep.Failures, Failure{Item: it, Err: err})
			e.Log.Record(oplog.Event{Command: e.Command, Action: "skip", Path: it.Path, Bytes: it.Bytes, Result: err.Error()})
		}
		// Re-check right before touching anything: rules, plan files and the
		// filesystem may all have changed since the scan.
		if err := e.Guard.Check(it.Path, e.Scope); err != nil {
			fail(err)
			continue
		}
		if err := it.ID.Verify(it.Path); err != nil {
			fail(err)
			continue
		}
		if e.Before != nil {
			e.Before(it)
		}
		if e.Permanent {
			err := fsutil.RemoveAllForce(it.Path)
			e.Log.Record(oplog.Event{Command: e.Command, Action: "delete", Path: it.Path, Bytes: it.Bytes, Result: result(err)})
			if err != nil {
				fail(err)
				continue
			}
		} else {
			if sess == nil {
				s, err := e.Store.Begin(e.Command)
				if err != nil {
					return rep, err
				}
				sess = s
				rep.Session = s.ID
			}
			err := sess.Move(it.Path, it.Bytes, it.Group)
			e.Log.Record(oplog.Event{Command: e.Command, Action: "quarantine", Path: it.Path, Bytes: it.Bytes, Session: sess.ID, Result: result(err)})
			if err != nil {
				if errors.Is(err, quarantine.ErrCrossDevice) {
					err = errors.New("on another volume; re-run with --permanent to delete it directly")
				}
				fail(err)
				continue
			}
		}
		rep.Done = append(rep.Done, it)
		rep.Bytes += it.Bytes
	}
	return rep, nil
}

func result(err error) string {
	if err != nil {
		return err.Error()
	}
	return "ok"
}
