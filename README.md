# diskundo

**Reclaim disk space on macOS without deleting anything you can't get back.**

[한국어 README](README.ko.md)

```
$ diskundo clean
Scanning…
  #              Size  Items
  1  safe      4.0 GB     17   App caches
  2  safe    244.1 MB     28   App logs and crash reports
  3  safe      3.4 GB      3   npm cache
  4  safe    543.9 MB      5   VS Code / Cursor caches

Select groups [default 1-4] (e.g. 1,3-4, all, none):
Move 53 items (8.2 GB) to quarantine? [y/N] y

✓ Moved 53 items (8.2 GB) to quarantine session 20261212-153000-a1b2c3.
  Undo:        diskundo restore 20261212-153000-a1b2c3
  Free it now: diskundo empty   (otherwise freed automatically after 7 days)
```

Most cleaners run `rm -rf` on a long list of paths and hope for the best.
diskundo is built around one rule: **every removal can be undone**, and every
path is checked again right before it is touched.

## Features

| Command | What it does |
|---|---|
| `diskundo scan` | Read-only report of what `clean` would remove |
| `diskundo clean` | App caches, logs, Xcode DerivedData, npm/cargo/pip caches, editor & browser code caches |
| `diskundo purge [DIR…]` | Rebuildable build artifacts: `node_modules`, `target`, `.build`, `Pods`, `.gradle`, `.next`, … |
| `diskundo uninstall APP` | Removes an app **and** what it left in `~/Library` (exact bundle-id / name matches only) |
| `diskundo restore` | Lists quarantine sessions and undoes any of them, fully or per path |
| `diskundo empty` | Frees quarantined space now |
| `diskundo apply PLAN` | Carries out a plan file written with `--plan` after you reviewed it |
| `diskundo rules` / `diskundo log` | Shows every rule / the audit log |

## How it is safer

| | Typical cleaners | diskundo |
|---|---|---|
| Deleting | `rm -rf` | Moved to a quarantine (same volume, instant `rename`). Deleted after 7 days or on `diskundo empty`. `--permanent` exists but is never the default |
| Undo | — | `diskundo restore SESSION [--path P]` |
| Crash mid-run | Partial state | Journal is written **before** each move; a crash never loses track of a file |
| Scan → delete gap (TOCTOU) | Path re-used blindly | Device+inode pinned at scan time; items that were swapped, replaced by a symlink, or moved are skipped |
| Path checks | Prefix strings | Case-insensitive (APFS!) checks, no symlinks anywhere in the parent path, no mount points, never `~` or a top-level entry, never `.git`, never inside `~/Documents` `~/Desktop` `~/Pictures`…, never credentials (`~/.ssh`, Keychains, iCloud Drive, Mail, Messages, Photos libraries) |
| Rules | Scattered through scripts | One reviewable data file ([`builtin.json`](internal/rules/builtin.json)), validated: no `~/*`, no `..`, no `**` |
| Risky targets | Selected by default | `review` rules (Go module cache, Gradle, device support files, old installers…) are opt-in (`--all`) |
| Build artifacts | Matched by name | `node_modules` only next to `package.json`, `target` only next to `Cargo.toml`/`pom.xml`… Skips git-tracked dirs (with `core.fsmonitor` disabled so a hostile repo can't run code). Recently changed artifacts are not pre-selected |
| Uninstall | Fuzzy name search | Exact bundle id / name only; refuses Apple apps and running apps; unloads LaunchAgents first |
| Privileges | Asks for `sudo` | Refuses to run as root. Never asks for a password |
| Plan files | — | `--plan` writes a JSON plan to review; `apply` re-checks that every entry still matches its rule, so an edited plan can't target arbitrary files |
| Supply chain | `curl \| bash`, many deps | **Zero third-party dependencies** (Go standard library only), signed build provenance on releases |
| Audit | — | JSON-lines log at `~/Library/Logs/diskundo/operations.log` (`diskundo log`) |
| Backups | — | Quarantine is excluded from Time Machine and Spotlight |

## Install

```bash
# From source (Go 1.23+)
go install github.com/spacejiz/diskundo/cmd/diskundo@latest

# Or download a release and verify it was built by this repo's CI
gh release download --repo spacejiz/diskundo --pattern '*darwin_arm64*'
gh attestation verify diskundo_*_darwin_arm64.tar.gz --repo spacejiz/diskundo
```

A Homebrew tap is planned.

## Usage

```bash
diskundo scan                    # what would be cleaned (read-only)
diskundo scan --all --json       # include review-level rules, machine readable
diskundo clean                   # interactive; safe rules preselected
diskundo clean --all             # also offer review-level rules
diskundo clean --plan plan.json  # write a plan, review it, then:
diskundo apply plan.json

diskundo purge                   # searches ~/work, ~/Projects, ~/Developer, ~/code, …
diskundo purge ~/src --dry-run

diskundo uninstall "Visual Studio Code" --dry-run
diskundo uninstall Slack --keep-data

diskundo restore                 # list sessions
diskundo restore --last          # undo the last run
diskundo restore 20261212 --path ~/work/app/node_modules
diskundo empty                   # free the space now
```

`--yes` accepts the default selection without prompts (for scripts). Without
a terminal and without `--yes`, diskundo refuses to do anything.

## Configuration

`~/.config/diskundo/config.json` (optional). If it exists but is invalid, diskundo
stops instead of running without your excludes.

```json
{
  "retention_days": 7,
  "exclude": ["~/Library/Caches/com.spotify.client"],
  "protect": ["~/work/important-project"],
  "purge_roots": ["~/work", "~/oss"],
  "disabled_rules": ["user-logs"],
  "extra_rules": [
    {
      "id": "my-tool-cache",
      "name": "My tool cache",
      "risk": "safe",
      "description": "Cache of my-tool",
      "paths": ["~/.my-tool/cache"]
    }
  ]
}
```

## Notes

- **Full Disk Access is not required.** Folders macOS doesn't let your
  terminal read are skipped. The first scan may wait for a one-time macOS
  privacy prompt (e.g. access to Downloads).
- **Why isn't space freed immediately?** Quarantined files still occupy the
  disk until `diskundo empty` or expiry. That is the price of undo. Use
  `--permanent` if you really want immediate deletion.
- APFS local Time Machine snapshots can keep deleted data on disk for a while;
  macOS releases them automatically when space is needed.

## Development

```bash
make test     # go vet + go test -race
make build    # ./bin/diskundo
```

Tests run against a throw-away fake home directory and check, among other
things, that personal files survive a clean, that a directory swapped after a
scan is skipped, that a crash between journaling and moving is recovered, and
that git-tracked `node_modules` are left alone.

New cleanup targets go in [`internal/rules/builtin.json`](internal/rules/builtin.json).
Please say in the PR what regenerates the data and why it is `safe` or `review`.

## Acknowledgements

Inspired by [Mole](https://github.com/tw93/Mole). diskundo is an independent
implementation and shares no code with it.

## License

[MIT](LICENSE). Release binaries include the Go standard library; see
[THIRD_PARTY_NOTICES.md](THIRD_PARTY_NOTICES.md).

This software is provided "as is", without warranty of any kind. Use
`diskundo scan` / `--dry-run` first and keep backups of anything important.
