package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"slices"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spacejiz/diskundo/internal/fsutil"
	"github.com/spacejiz/diskundo/internal/oplog"
	"github.com/spacejiz/diskundo/internal/plan"
	"github.com/spacejiz/diskundo/internal/purge"
	"github.com/spacejiz/diskundo/internal/quarantine"
	"github.com/spacejiz/diskundo/internal/rules"
	"github.com/spacejiz/diskundo/internal/safety"
	"github.com/spacejiz/diskundo/internal/scan"
	"github.com/spacejiz/diskundo/internal/ui"
	"github.com/spacejiz/diskundo/internal/uninstall"
)

type scanResult = scan.Result

func scanRules(ctx context.Context, a *app, rs []rules.Rule) (scanResult, error) {
	return scan.Run(ctx, scan.Options{Rules: rs, Home: a.env.Home, Guard: a.guard, Excluded: a.cfg.Excluded, Now: time.Now()})
}

type group struct {
	rule  rules.Rule
	items []plan.Item
	bytes int64
}

func groupItems(items []plan.Item, rs []rules.Rule, includeReview bool) []group {
	var out []group
	for _, r := range rs {
		if r.Risk == rules.Review && !includeReview {
			continue
		}
		g := group{rule: r}
		for _, it := range items {
			if it.Group == r.ID {
				g.items = append(g.items, it)
				g.bytes += it.Bytes
			}
		}
		if len(g.items) > 0 {
			out = append(out, g)
		}
	}
	return out
}

func (a *app) printGroups(groups []group) {
	tw := tabwriter.NewWriter(a.ui.Out, 0, 0, 2, ' ', tabwriter.AlignRight)
	fmt.Fprintf(tw, "#\t\tSize\tItems\t \t\n")
	for i, g := range groups {
		risk := a.ui.Green("safe  ")
		if g.rule.Risk == rules.Review {
			risk = a.ui.Yellow("review")
		}
		fmt.Fprintf(tw, "%d\t%s\t%s\t%d\t %s\t\n", i+1, risk, ui.HumanBytes(g.bytes), len(g.items), g.rule.Name)
	}
	tw.Flush()
}

func printJSON(v any) error {
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

// ---------------------------------------------------------------- apply

func (a *app) cmdApply(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("apply", flag.ContinueOnError)
	yes := fs.Bool("yes", false, "do not ask for confirmation")
	permanent := fs.Bool("permanent", false, "delete immediately instead of quarantining (cannot be undone)")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return errors.New("usage: diskundo apply PLAN_FILE")
	}
	p, err := plan.Load(pos[0], time.Now())
	if err != nil {
		return err
	}
	scope := safety.ScopeDefault
	if p.Kind == "purge" {
		scope = safety.ScopeProjectArtifact
	}
	// A plan file is just JSON on disk. Re-derive that every entry is still
	// something the named rule or artifact kind would have produced, so an
	// edited plan cannot be used to remove arbitrary files.
	expanded := map[string][]string{}
	var items []plan.Item
	for _, it := range p.Items {
		ok := false
		switch p.Kind {
		case "clean":
			r, found := rules.ByID(a.rules, it.Group)
			if found && !slices.Contains(a.cfg.DisabledRules, r.ID) {
				if _, done := expanded[r.ID]; !done {
					expanded[r.ID], _ = r.Expand(a.env.Home)
				}
				ok = slices.Contains(expanded[r.ID], it.Path)
			}
		case "purge":
			k, _, found := purge.Match(it.Path)
			ok = found && k.Dir == it.Group
		}
		if !ok || a.cfg.Excluded(it.Path) {
			a.ui.Printf("%s %s: no longer matches its rule\n", a.ui.Yellow("skipped"), a.short(it.Path))
			continue
		}
		items = append(items, it)
	}
	return a.finish(ctx, p.Kind, items, *yes, *permanent, "", scope)
}

// ---------------------------------------------------------------- uninstall

func (a *app) cmdUninstall(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("uninstall", flag.ContinueOnError)
	keepData := fs.Bool("keep-data", false, "keep settings and documents (Application Support, Containers, Preferences)")
	yes := fs.Bool("yes", false, "do not ask for confirmation")
	dry := fs.Bool("dry-run", false, "only list what would be removed")
	list := fs.Bool("list", false, "list installed apps")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if *list {
		for _, ap := range uninstall.List(a.env.AppDirs) {
			a.ui.Printf("%-40s %s\n", ap.Name, a.ui.Dim(ap.BundleID))
		}
		return nil
	}
	if len(pos) == 0 {
		return errors.New(`usage: diskundo uninstall "App Name"`)
	}
	query := strings.Join(pos, " ")
	exact, suggestions := uninstall.Find(a.env.AppDirs, query)
	if len(exact) == 0 {
		msg := fmt.Sprintf("no app named %q", query)
		if len(suggestions) > 0 {
			var names []string
			for _, s := range suggestions {
				names = append(names, s.Name)
			}
			msg += "; did you mean: " + strings.Join(names, ", ")
		}
		return errors.New(msg)
	}
	target := exact[0]
	if len(exact) > 1 {
		for i, e := range exact {
			a.ui.Printf("%d  %s\n", i+1, e.Path)
		}
		ans, err := a.ui.Ask("Which one? ")
		if err != nil {
			return err
		}
		idx, err := ui.ParseSelection(ans, len(exact), nil)
		if err != nil || len(idx) != 1 {
			return errors.New("choose exactly one app")
		}
		target = exact[idx[0]-1]
	}
	if err := uninstall.CheckRemovable(target); err != nil {
		return fmt.Errorf("%s: %w", target.Name, err)
	}
	if uninstall.IsRunning(target) {
		return fmt.Errorf("%s is running; quit it first", target.Name)
	}
	if !*dry {
		a.expire()
	}

	cands := []*plan.Item{{Path: target.Path, Group: target.Name, Risk: "safe", Note: "app bundle", Selected: true}}
	for _, l := range uninstall.Leftovers(a.env.Home, target) {
		if *keepData && l.Data {
			continue
		}
		note := "matched by " + l.Reason
		if l.Data {
			note += ", settings/data"
		}
		cands = append(cands, &plan.Item{Path: l.Path, Group: target.Name, Risk: "safe", Note: note, Selected: true})
	}
	var items []*plan.Item
	var skips []plan.Skip
	for _, c := range cands {
		if err := a.guard.Check(c.Path, safety.ScopeDefault); err != nil {
			skips = append(skips, plan.Skip{Path: c.Path, Reason: err.Error()})
			continue
		}
		items = append(items, c)
	}
	skips = append(skips, scan.Measure(ctx, items, nil)...)

	a.ui.Printf("%s %s\n\n", a.ui.Bold(target.Name), a.ui.Dim(target.BundleID))
	var final []plan.Item
	var total int64
	for _, it := range items {
		if it.Path == "" {
			continue
		}
		a.ui.Printf("  %9s  %s %s\n", ui.HumanBytes(it.Bytes), a.short(it.Path), a.ui.Dim("("+it.Note+")"))
		final = append(final, *it)
		total += it.Bytes
	}
	for _, s := range skips {
		a.ui.Printf("  %s %s: %s\n", a.ui.Yellow("skip"), a.short(s.Path), s.Reason)
	}
	if len(final) == 0 || final[0].Path != target.Path {
		return errors.New("the app bundle itself cannot be removed safely; nothing was changed")
	}
	a.ui.Printf("\n  %s total\n", ui.HumanBytes(total))
	if *dry {
		return nil
	}
	if !*yes {
		ok, err := a.ui.Confirm(fmt.Sprintf("\nMove %s and %d related item(s) to quarantine?", target.Name, len(final)-1))
		if err != nil {
			return err
		}
		if !ok {
			return errAborted
		}
	}
	// The app bundle is item 0 and required: if it cannot be moved (e.g. macOS
	// App Management permission), its data is left alone too.
	return a.execute(ctx, "uninstall "+target.Name, final, false, safety.ScopeDefault, 1, func(it plan.Item) {
		uninstall.UnloadLaunchAgent(it.Path)
	})
}

// ---------------------------------------------------------------- restore / empty

func (a *app) listSessions() error {
	sessions, err := a.store.Sessions()
	if err != nil {
		return err
	}
	var live []*quarantine.Session
	for _, s := range sessions {
		if len(s.Live()) > 0 {
			live = append(live, s)
		}
	}
	if len(live) == 0 {
		a.ui.Printf("Quarantine is empty.\n")
		return nil
	}
	tw := tabwriter.NewWriter(a.ui.Out, 0, 0, 2, ' ', 0)
	fmt.Fprintf(tw, "SESSION\tCOMMAND\tITEMS\tSIZE\tDELETED FOR GOOD\n")
	var total int64
	for _, s := range live {
		left := time.Until(s.ExpiresAt(a.retention())).Round(time.Hour)
		fmt.Fprintf(tw, "%s\t%s\t%d\t%s\tin %s\n", s.ID, s.Command, len(s.Live()), ui.HumanBytes(s.Bytes()), humanDuration(left))
		total += s.Bytes()
	}
	tw.Flush()
	a.ui.Printf("\n%s held in quarantine. Undo with %s, free now with %s.\n", ui.HumanBytes(total), a.ui.Cyan("diskundo restore SESSION"), a.ui.Cyan("diskundo empty"))
	return nil
}

func humanDuration(d time.Duration) string {
	if d <= 0 {
		return "next run"
	}
	if d >= 48*time.Hour {
		return fmt.Sprintf("%d days", int(d.Hours()/24))
	}
	return fmt.Sprintf("%d hours", int(d.Hours()))
}

func (a *app) cmdRestore(_ context.Context, args []string) error {
	fs := flag.NewFlagSet("restore", flag.ContinueOnError)
	only := fs.String("path", "", "restore only this original path (or what is below it)")
	yes := fs.Bool("yes", false, "do not ask for confirmation")
	last := fs.Bool("last", false, "restore the most recent session")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	var sess *quarantine.Session
	switch {
	case *last:
		all, err := a.store.Sessions()
		if err != nil {
			return err
		}
		for _, s := range all {
			if len(s.Live()) > 0 {
				sess = s
				break
			}
		}
		if sess == nil {
			return errors.New("quarantine is empty")
		}
	case len(pos) == 1:
		if sess, err = a.store.Get(pos[0]); err != nil {
			return err
		}
	case len(pos) == 0:
		return a.listSessions()
	default:
		return errors.New("usage: diskundo restore [SESSION] [--path PATH]")
	}

	var match func(quarantine.Entry) bool
	if *only != "" {
		p, err := expandArg(*only, a.env.Home)
		if err != nil {
			return err
		}
		match = func(e quarantine.Entry) bool {
			return strings.EqualFold(e.Original, p) || strings.HasPrefix(strings.ToLower(e.Original), strings.ToLower(p)+"/")
		}
	}
	var n int
	var total int64
	for _, e := range sess.Live() {
		if match == nil || match(e) {
			n++
			total += e.Bytes
		}
	}
	if n == 0 {
		return errors.New("nothing to restore in that session")
	}
	if !*yes {
		ok, err := a.ui.Confirm(fmt.Sprintf("Restore %d item(s) (%s) from %s?", n, ui.HumanBytes(total), sess.ID))
		if err != nil {
			return err
		}
		if !ok {
			return errAborted
		}
	}
	busy.Store(true)
	res := sess.Restore(match)
	busy.Store(false)
	for _, e := range res.Restored {
		a.log.Record(oplog.Event{Command: "restore", Action: "restore", Path: e.Original, Bytes: e.Bytes, Session: sess.ID, Result: "ok"})
	}
	for p, err := range res.Failed {
		a.log.Record(oplog.Event{Command: "restore", Action: "restore", Path: p, Session: sess.ID, Result: err.Error()})
		a.ui.Printf("%s %s: %v\n", a.ui.Yellow("not restored"), a.short(p), err)
	}
	if len(sess.Live()) == 0 {
		_ = a.store.Delete(sess)
	}
	a.ui.Printf("%s Restored %d item(s).\n", a.ui.Green("✓"), len(res.Restored))
	if len(res.Failed) > 0 {
		return fmt.Errorf("%d item(s) could not be restored and are still in quarantine", len(res.Failed))
	}
	return nil
}

func expandArg(p, home string) (string, error) {
	if strings.HasPrefix(p, "~/") || p == "~" {
		return strings.Replace(p, "~", home, 1), nil
	}
	if !strings.HasPrefix(p, "/") {
		return "", fmt.Errorf("path %q must be absolute", p)
	}
	return p, nil
}

func (a *app) cmdEmpty(_ context.Context, args []string) error {
	fs := flag.NewFlagSet("empty", flag.ContinueOnError)
	yes := fs.Bool("yes", false, "do not ask for confirmation")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	var targets []*quarantine.Session
	if len(pos) == 1 {
		s, err := a.store.Get(pos[0])
		if err != nil {
			return err
		}
		targets = append(targets, s)
	} else if len(pos) == 0 {
		if targets, err = a.store.Sessions(); err != nil {
			return err
		}
	} else {
		return errors.New("usage: diskundo empty [SESSION]")
	}
	var total int64
	for _, s := range targets {
		total += s.Bytes()
	}
	if len(targets) == 0 {
		a.ui.Printf("Quarantine is empty.\n")
		return nil
	}
	if !*yes {
		ok, err := a.ui.Confirm(fmt.Sprintf("Permanently delete %s in %d quarantine session(s)? This cannot be undone.", ui.HumanBytes(total), len(targets)))
		if err != nil {
			return err
		}
		if !ok {
			return errAborted
		}
	}
	before := fsutil.FreeBytes(a.env.Home)
	busy.Store(true)
	defer busy.Store(false)
	var failed int
	for _, s := range targets {
		err := a.store.Delete(s)
		a.log.Record(oplog.Event{Command: "empty", Action: "empty", Session: s.ID, Bytes: s.Bytes(), Result: resultOf(err)})
		if err != nil {
			failed++
			a.ui.Printf("%s %s: %v\n", a.ui.Yellow("could not fully delete"), s.ID, err)
		}
	}
	grew := fsutil.FreeBytes(a.env.Home) - before
	a.ui.Printf("%s Emptied quarantine. Free space grew by %s.\n", a.ui.Green("✓"), ui.HumanBytes(max(grew, 0)))
	if grew < total/2 {
		a.ui.Printf("%s\n", a.ui.Dim("  If free space grew less than expected, APFS local Time Machine snapshots may still hold the data;\n  macOS releases them automatically (see: tmutil listlocalsnapshots /)."))
	}
	if failed > 0 {
		return fmt.Errorf("%d session(s) could not be fully deleted", failed)
	}
	return nil
}

func resultOf(err error) string {
	if err != nil {
		return err.Error()
	}
	return "ok"
}

// ---------------------------------------------------------------- rules / log

func (a *app) cmdRules(_ context.Context, args []string) error {
	fs := flag.NewFlagSet("rules", flag.ContinueOnError)
	asJSON := fs.Bool("json", false, "print as JSON")
	if _, err := parse(fs, args); err != nil {
		return err
	}
	if *asJSON {
		return printJSON(a.rules)
	}
	for _, r := range a.rules {
		risk := a.ui.Green("safe  ")
		if r.Risk == rules.Review {
			risk = a.ui.Yellow("review")
		}
		state := ""
		if slices.Contains(a.cfg.DisabledRules, r.ID) {
			state = a.ui.Red(" (disabled)")
		}
		a.ui.Printf("%s  %s%s  %s\n        %s\n", risk, a.ui.Bold(r.ID), state, r.Name, a.ui.Dim(r.Description))
		for _, p := range r.Paths {
			a.ui.Printf("        %s\n", a.ui.Dim("  "+p))
		}
	}
	a.ui.Printf("\nBuild artifacts found by purge: %s\n", strings.Join(purge.ArtifactNames(), ", "))
	return nil
}

func (a *app) cmdLog(_ context.Context, args []string) error {
	fs := flag.NewFlagSet("log", flag.ContinueOnError)
	n := fs.Int("n", 30, "number of entries")
	if _, err := parse(fs, args); err != nil {
		return err
	}
	evs, err := a.log.Tail(*n)
	if err != nil {
		return err
	}
	if len(evs) == 0 {
		a.ui.Printf("No operations logged yet.\n")
		return nil
	}
	for _, ev := range evs {
		res := a.ui.Green(ev.Result)
		if ev.Result != "ok" {
			res = a.ui.Yellow(ev.Result)
		}
		a.ui.Printf("%s  %-10s %-10s %9s  %s  %s\n", ev.Time.Local().Format("2006-01-02 15:04"), ev.Command, ev.Action, ui.HumanBytes(ev.Bytes), a.short(ev.Path), res)
	}
	a.ui.Printf("%s\n", a.ui.Dim(a.log.Path()))
	return nil
}
