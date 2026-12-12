// Command diskundo reclaims disk space on macOS without ever deleting
// something you cannot get back.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/spacejiz/diskundo/internal/apply"
	"github.com/spacejiz/diskundo/internal/config"
	"github.com/spacejiz/diskundo/internal/env"
	"github.com/spacejiz/diskundo/internal/fsutil"
	"github.com/spacejiz/diskundo/internal/oplog"
	"github.com/spacejiz/diskundo/internal/plan"
	"github.com/spacejiz/diskundo/internal/purge"
	"github.com/spacejiz/diskundo/internal/quarantine"
	"github.com/spacejiz/diskundo/internal/rules"
	"github.com/spacejiz/diskundo/internal/safety"
	"github.com/spacejiz/diskundo/internal/ui"
)

// version is set at build time with -ldflags "-X main.version=...".
var version = "dev"

var errAborted = errors.New("aborted, nothing was changed")

// busy is set while files are being moved or deleted. Ctrl+C then stops
// after the current item instead of killing the process mid-operation.
var busy atomic.Bool

// Commands that change files take an exclusive lock.
var mutating = map[string]bool{"clean": true, "purge": true, "uninstall": true, "apply": true, "restore": true, "empty": true}

const usage = `diskundo - reclaim disk space on macOS, safely and reversibly

Usage:
  diskundo scan    [--all] [--json]           Show what clean would remove (read-only)
  diskundo clean   [--all] [--yes] [--plan FILE] [--permanent]
                                            Move caches, logs and dev caches to quarantine
  diskundo purge   [DIR...] [--yes] [--include-recent] [--plan FILE] [--dry-run] [--json]
                                            Remove rebuildable build artifacts (node_modules, target, ...)
  diskundo uninstall APP [--keep-data] [--yes] [--dry-run]
                                            Remove an app and the files it left behind
  diskundo uninstall --list                   List installed apps
  diskundo apply FILE [--yes] [--permanent]   Carry out a reviewed plan file
  diskundo restore [SESSION] [--path PATH] [--yes]
                                            List quarantine sessions, or undo one
  diskundo empty   [SESSION] [--yes]          Free quarantined space now (cannot be undone)
  diskundo rules   [--json]                   List cleanup rules
  diskundo log     [-n N]                     Show the operations log
  diskundo version

Nothing is deleted outright: removed files go to a quarantine and are deleted
for good after the retention period (default 7 days), or when you run
"diskundo empty". Run "diskundo restore" to undo.

Config: ~/.config/diskundo/config.json`

func main() {
	os.Exit(run(os.Args[1:]))
}

func run(args []string) int {
	if len(args) == 0 {
		fmt.Println(usage)
		return 2
	}
	cmd, rest := args[0], args[1:]
	switch cmd {
	case "-h", "--help", "help":
		fmt.Println(usage)
		return 0
	case "version", "--version", "-v":
		fmt.Println("diskundo", version)
		return 0
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sigs := make(chan os.Signal, 2)
	signal.Notify(sigs, os.Interrupt, syscall.SIGTERM)
	go func() {
		<-sigs
		if busy.Load() {
			fmt.Fprintln(os.Stderr, "\nStopping after the current item… (press Ctrl+C again to force)")
			cancel()
			<-sigs
		}
		fmt.Fprintln(os.Stderr)
		os.Exit(130)
	}()

	a, err := newApp()
	if err != nil {
		fmt.Fprintln(os.Stderr, "diskundo:", err)
		return 1
	}
	handlers := map[string]func(context.Context, []string) error{
		"scan":      func(c context.Context, r []string) error { return a.cmdClean(c, r, true) },
		"clean":     func(c context.Context, r []string) error { return a.cmdClean(c, r, false) },
		"purge":     a.cmdPurge,
		"uninstall": a.cmdUninstall,
		"apply":     a.cmdApply,
		"restore":   a.cmdRestore,
		"empty":     a.cmdEmpty,
		"rules":     a.cmdRules,
		"log":       a.cmdLog,
	}
	h, ok := handlers[cmd]
	if !ok {
		fmt.Fprintf(os.Stderr, "diskundo: unknown command %q\n\n%s\n", cmd, usage)
		return 2
	}
	if mutating[cmd] {
		unlock, err := a.lock()
		if err != nil {
			fmt.Fprintln(os.Stderr, "diskundo:", err)
			return 1
		}
		defer unlock()
	}
	if err := h(ctx, rest); err != nil {
		if errors.Is(err, errAborted) {
			fmt.Println(err)
			return 1
		}
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		fmt.Fprintln(os.Stderr, "diskundo:", err)
		return 1
	}
	return 0
}

type app struct {
	env   *env.Env
	cfg   *config.Config
	guard *safety.Guard
	store *quarantine.Store
	log   *oplog.Logger
	ui    *ui.UI
	rules []rules.Rule
}

func newApp() (*app, error) {
	if os.Geteuid() == 0 {
		return nil, errors.New("do not run diskundo as root; it only cleans your own files")
	}
	e, err := env.Detect()
	if err != nil {
		return nil, err
	}
	cfg, err := config.Load(filepath.Join(e.ConfigDir, "config.json"), e.Home)
	if err != nil {
		return nil, err
	}
	// diskundo's own data (quarantine, logs, config) is never a removal target.
	protect := append([]string{e.DataDir, e.LogDir, e.ConfigDir}, cfg.Protect...)
	g, err := safety.NewGuard(e.Home, e.AppDirs, protect, purge.ArtifactNames())
	if err != nil {
		return nil, err
	}
	rs, err := rules.Builtin()
	if err != nil {
		return nil, err
	}
	rs = append(rs, cfg.ExtraRules...)
	if err := rules.Validate(rs); err != nil {
		return nil, err
	}
	store := quarantine.New(e.QuarantineDir)
	store.ExcludeFromBackup = true
	return &app{env: e, cfg: cfg, guard: g, store: store, log: oplog.New(e.LogDir), ui: ui.New(), rules: rs}, nil
}

// lock takes an exclusive, non-blocking lock so two diskundo processes never
// move, restore or empty the same files at the same time.
func (a *app) lock() (func(), error) {
	if err := os.MkdirAll(a.env.DataDir, 0o700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(filepath.Join(a.env.DataDir, "diskundo.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		return nil, errors.New("another diskundo is already running; try again when it has finished")
	}
	return func() {
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		f.Close()
	}, nil
}

func (a *app) retention() time.Duration { return time.Duration(a.cfg.RetentionDays) * 24 * time.Hour }

// expire silently frees sessions past their retention.
func (a *app) expire() {
	freed, n, err := a.store.Expire(a.retention())
	if err != nil {
		a.ui.Printf("%s could not expire old quarantine sessions: %v\n", a.ui.Yellow("!"), err)
		return
	}
	if n > 0 {
		a.log.Record(oplog.Event{Command: "expire", Action: "empty", Bytes: freed, Result: "ok"})
		a.ui.Printf("%s Freed %s from %d expired quarantine session(s).\n", a.ui.Dim("·"), ui.HumanBytes(freed), n)
	}
}

// parse handles flags placed before or after positional arguments.
func parse(fs *flag.FlagSet, args []string) ([]string, error) {
	var pos []string
	for {
		if err := fs.Parse(args); err != nil {
			return nil, err
		}
		args = fs.Args()
		if len(args) == 0 {
			return pos, nil
		}
		if args[0] == "--" {
			return append(pos, args[1:]...), nil
		}
		pos = append(pos, args[0])
		args = args[1:]
	}
}

// ---------------------------------------------------------------- clean

func (a *app) cmdClean(ctx context.Context, args []string, readOnly bool) error {
	name := "clean"
	if readOnly {
		name = "scan"
	}
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	all := fs.Bool("all", false, "also offer review-level rules (not selected by default)")
	yes := fs.Bool("yes", false, "accept the default selection without prompting")
	planOut := fs.String("plan", "", "write the selection to a plan file instead of applying it")
	permanent := fs.Bool("permanent", false, "delete immediately instead of quarantining (cannot be undone)")
	asJSON := fs.Bool("json", false, "print the scan as JSON (scan only)")
	dry := fs.Bool("dry-run", false, "same as scan")
	if _, err := parse(fs, args); err != nil {
		return err
	}
	readOnly = readOnly || *dry

	selected := rules.Select(a.rules, a.cfg.DisabledRules, true)
	if !readOnly {
		a.expire()
	}
	fmt.Fprintln(os.Stderr, a.ui.Dim("Scanning…"))
	res, err := scanRules(ctx, a, selected)
	if err != nil {
		return err
	}
	groups := groupItems(res.Items, selected, *all || readOnly)

	if *asJSON {
		return printJSON(res)
	}
	if len(groups) == 0 {
		a.ui.Printf("Nothing to clean.\n")
		return nil
	}
	a.printGroups(groups)
	a.printSkips(res.Skipped)
	if readOnly {
		var safe int64
		for _, g := range groups {
			if g.rule.Risk == rules.Safe {
				safe += g.bytes
			}
		}
		a.ui.Printf("\n%s can be reclaimed by %s (safe rules only). Add %s for review-level rules.\n",
			a.ui.Bold(ui.HumanBytes(safe)), a.ui.Cyan("diskundo clean"), a.ui.Cyan("--all"))
		return nil
	}

	var def []int
	for i, g := range groups {
		if g.rule.Risk == rules.Safe {
			def = append(def, i+1)
		}
	}
	pick := def
	if !*yes {
		ans, err := a.ui.Ask(fmt.Sprintf("\nSelect groups [default %s] (e.g. 1,3-4, all, none): ", ui.FormatSelection(def)))
		if err != nil {
			return err
		}
		if pick, err = ui.ParseSelection(ans, len(groups), def); err != nil {
			return err
		}
	}
	var items []plan.Item
	for _, i := range pick {
		items = append(items, groups[i-1].items...)
	}
	return a.finish(ctx, "clean", items, *yes, *permanent, *planOut, safety.ScopeDefault)
}

// ---------------------------------------------------------------- purge

func (a *app) cmdPurge(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("purge", flag.ContinueOnError)
	yes := fs.Bool("yes", false, "accept the default selection without prompting")
	includeRecent := fs.Bool("include-recent", false, "also pre-select artifacts changed in the last 7 days")
	depth := fs.Int("depth", 8, "maximum folder depth to search")
	planOut := fs.String("plan", "", "write the selection to a plan file instead of applying it")
	permanent := fs.Bool("permanent", false, "delete immediately instead of quarantining (cannot be undone)")
	dry := fs.Bool("dry-run", false, "only list what would be removed")
	asJSON := fs.Bool("json", false, "print findings as JSON (implies --dry-run)")
	roots, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(roots) == 0 {
		roots = a.cfg.PurgeRoots
	}
	if len(roots) == 0 {
		roots = purge.DefaultRoots(a.env.Home)
	}
	if len(roots) == 0 {
		return errors.New("no project folders found; pass one, e.g. diskundo purge ~/code, or set purge_roots in the config")
	}
	for i, r := range roots {
		if roots[i], err = config.ExpandHome(r, a.env.Home); err != nil {
			if abs, aerr := filepath.Abs(r); aerr == nil {
				roots[i] = abs
			} else {
				return err
			}
		}
	}
	if !*dry && !*asJSON {
		a.expire()
	}
	if !*asJSON {
		fmt.Fprintln(os.Stderr, a.ui.Dim("Searching "+strings.Join(roots, ", ")))
	}
	items, skips := purge.Find(ctx, purge.Options{
		Roots: roots, MaxDepth: *depth, Guard: a.guard, Excluded: a.cfg.Excluded,
		Now: time.Now(), IncludeRecent: *includeRecent,
	})
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if *asJSON {
		return printJSON(scanResult{Items: items, Skipped: skips})
	}
	if len(items) == 0 {
		a.ui.Printf("No build artifacts found.\n")
		a.printSkips(skips)
		return nil
	}
	var def []int
	var total int64
	for i, it := range items {
		mark := "  "
		if it.Selected {
			mark = a.ui.Green("● ")
			def = append(def, i+1)
		}
		risk := ""
		if it.Risk == string(rules.Review) {
			risk = a.ui.Yellow(" [review]")
		}
		a.ui.Printf("%s%3d  %9s  %s%s %s\n", mark, i+1, ui.HumanBytes(it.Bytes), a.short(it.Path), risk, a.ui.Dim("("+it.Note+")"))
		total += it.Bytes
	}
	a.ui.Printf("\n%d artifacts, %s total. %s = selected by default.\n", len(items), ui.HumanBytes(total), a.ui.Green("●"))
	a.printSkips(skips)
	if *dry {
		return nil
	}
	pick := def
	if !*yes {
		ans, err := a.ui.Ask(fmt.Sprintf("\nSelect artifacts [default %s] (e.g. 1,3-4, all, none): ", ui.FormatSelection(def)))
		if err != nil {
			return err
		}
		if pick, err = ui.ParseSelection(ans, len(items), def); err != nil {
			return err
		}
	}
	var chosen []plan.Item
	for _, i := range pick {
		chosen = append(chosen, items[i-1])
	}
	return a.finish(ctx, "purge", chosen, *yes, *permanent, *planOut, safety.ScopeProjectArtifact)
}

// ---------------------------------------------------------------- shared

// finish writes a plan file or confirms and applies the selection.
func (a *app) finish(ctx context.Context, kind string, items []plan.Item, yes, permanent bool, planOut string, scope safety.Scope) error {
	if len(items) == 0 {
		return errAborted
	}
	var total int64
	for _, it := range items {
		total += it.Bytes
	}
	if planOut != "" {
		p := &plan.Plan{Version: plan.Version, Kind: kind, Created: time.Now(), Items: items}
		if err := plan.Save(planOut, p); err != nil {
			return err
		}
		a.ui.Printf("Wrote %d items (%s) to %s. Review it, then run: diskundo apply %s\n", len(items), ui.HumanBytes(total), planOut, planOut)
		return nil
	}
	verb := "Move %d items (%s) to quarantine?"
	if permanent {
		verb = a.ui.Red("Permanently delete") + " %d items (%s)? This cannot be undone."
	}
	if !yes {
		ok, err := a.ui.Confirm("\n" + fmt.Sprintf(verb, len(items), ui.HumanBytes(total)))
		if err != nil {
			return err
		}
		if !ok {
			return errAborted
		}
	}
	return a.execute(ctx, kind, items, permanent, scope, 0, nil)
}

func (a *app) execute(ctx context.Context, command string, items []plan.Item, permanent bool, scope safety.Scope, required int, before func(plan.Item)) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	freeBefore := fsutil.FreeBytes(a.env.Home)
	ex := &apply.Executor{Guard: a.guard, Store: a.store, Log: a.log, Command: command, Scope: scope, Permanent: permanent, Before: before, Required: required}
	busy.Store(true)
	rep, err := ex.Run(ctx, items)
	busy.Store(false)
	if err != nil {
		return err
	}
	for _, f := range rep.Failures {
		a.ui.Printf("%s %s: %v\n", a.ui.Yellow("skipped"), a.short(f.Item.Path), f.Err)
	}
	if rep.Stopped != "" {
		a.ui.Printf("%s stopped early: %s; %d item(s) were not touched.\n", a.ui.Yellow("!"), rep.Stopped, len(items)-len(rep.Done)-len(rep.Failures))
	}
	if len(rep.Done) == 0 {
		return errors.New("nothing was removed")
	}
	if permanent {
		freed := fsutil.FreeBytes(a.env.Home) - freeBefore
		a.ui.Printf("\n%s Deleted %d items (%s). Free space grew by %s.\n", a.ui.Green("✓"), len(rep.Done), ui.HumanBytes(rep.Bytes), ui.HumanBytes(max(freed, 0)))
		return nil
	}
	a.ui.Printf("\n%s Moved %d items (%s) to quarantine session %s.\n", a.ui.Green("✓"), len(rep.Done), ui.HumanBytes(rep.Bytes), a.ui.Bold(rep.Session))
	a.ui.Printf("  Undo:        %s\n", a.ui.Cyan("diskundo restore "+rep.Session))
	a.ui.Printf("  Free it now: %s   (otherwise freed automatically after %d days)\n", a.ui.Cyan("diskundo empty"), a.cfg.RetentionDays)
	return nil
}

func (a *app) short(p string) string {
	if strings.HasPrefix(p, a.env.Home+"/") {
		return "~" + p[len(a.env.Home):]
	}
	return p
}

func (a *app) printSkips(skips []plan.Skip) {
	if len(skips) == 0 {
		return
	}
	a.ui.Printf("%s\n", a.ui.Dim(fmt.Sprintf("%d location(s) skipped for safety or by config (use --json to see why).", len(skips))))
}
