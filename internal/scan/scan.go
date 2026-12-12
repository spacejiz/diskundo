// Package scan turns rules into measured removal candidates. It never
// modifies the filesystem.
package scan

import (
	"context"
	"fmt"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/spacejiz/diskundo/internal/fsutil"
	"github.com/spacejiz/diskundo/internal/plan"
	"github.com/spacejiz/diskundo/internal/rules"
	"github.com/spacejiz/diskundo/internal/safety"
)

// Options configures a clean scan.
type Options struct {
	Rules    []rules.Rule
	Home     string
	Guard    *safety.Guard
	Excluded func(string) bool
	Now      time.Time
}

// Result is the outcome of a scan.
type Result struct {
	Items   []plan.Item `json:"items"`
	Skipped []plan.Skip `json:"skipped"`
}

// Run expands every rule, filters candidates through the config excludes and
// the safety guard, then measures what is left in parallel.
func Run(ctx context.Context, o Options) (Result, error) {
	var res Result
	var claimed []string
	var items []*plan.Item
	minAge := map[*plan.Item]int{}

	for _, r := range o.Rules {
		paths, err := r.Expand(o.Home)
		if err != nil {
			return res, err
		}
		for _, p := range paths {
			if overlaps(p, claimed) {
				continue // an earlier rule already covers it
			}
			if o.Excluded != nil && o.Excluded(p) {
				res.Skipped = append(res.Skipped, plan.Skip{Path: p, Reason: "excluded in config"})
				continue
			}
			if err := o.Guard.Check(p, safety.ScopeDefault); err != nil {
				res.Skipped = append(res.Skipped, plan.Skip{Path: p, Reason: err.Error()})
				continue
			}
			claimed = append(claimed, p)
			it := &plan.Item{Path: p, Group: r.ID, Risk: string(r.Risk), Selected: r.Risk == rules.Safe}
			items = append(items, it)
			minAge[it] = r.MinAgeDays
		}
	}

	skips := Measure(ctx, items, func(it *plan.Item) string {
		if d := minAge[it]; d > 0 && it.Newest.After(o.Now.AddDate(0, 0, -d)) {
			return fmt.Sprintf("modified within the last %d days", d)
		}
		return ""
	})
	res.Skipped = append(res.Skipped, skips...)
	for _, it := range items {
		if it.Path != "" {
			res.Items = append(res.Items, *it)
		}
	}
	return res, ctx.Err()
}

// Measure fills in identity and size for each item in parallel. Items that
// cannot be measured, are empty, or are rejected by reject (if non-nil) get
// their Path cleared and are reported as skips.
func Measure(ctx context.Context, items []*plan.Item, reject func(*plan.Item) string) []plan.Skip {
	var (
		mu    sync.Mutex
		skips []plan.Skip
		wg    sync.WaitGroup
	)
	sem := make(chan struct{}, runtime.NumCPU())
	drop := func(it *plan.Item, reason string) {
		mu.Lock()
		if reason != "" {
			skips = append(skips, plan.Skip{Path: it.Path, Reason: reason})
		}
		mu.Unlock()
		it.Path = ""
	}
	for _, it := range items {
		if ctx.Err() != nil {
			drop(it, "")
			continue
		}
		wg.Add(1)
		sem <- struct{}{}
		go func(it *plan.Item) {
			defer wg.Done()
			defer func() { <-sem }()
			id, err := plan.Capture(it.Path)
			if err != nil {
				drop(it, err.Error())
				return
			}
			u, err := fsutil.DiskUsage(it.Path)
			if err != nil {
				drop(it, err.Error())
				return
			}
			it.ID, it.Bytes, it.Files, it.Newest = id, u.Bytes, u.Files, u.Newest
			if reject != nil {
				if why := reject(it); why != "" {
					drop(it, why)
					return
				}
			}
			if it.Bytes == 0 {
				drop(it, "")
			}
		}(it)
	}
	wg.Wait()
	return skips
}

func overlaps(p string, claimed []string) bool {
	lp := strings.ToLower(p)
	for _, c := range claimed {
		lc := strings.ToLower(c)
		if lp == lc || strings.HasPrefix(lp, lc+"/") || strings.HasPrefix(lc, lp+"/") {
			return true
		}
	}
	return false
}
