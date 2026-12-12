# Security

diskundo removes files, so a bug that makes it remove the wrong thing is treated
as a security issue.

## Reporting

Please use GitHub's private vulnerability reporting
(Security → Report a vulnerability) instead of a public issue.

## Threat model

In scope:

- A rule, plan file, config file or app name that causes removal outside the
  intended target.
- Races between scan and removal (symlink or directory swaps).
- Hostile content in scanned folders (e.g. a repository whose git config tries
  to run code when diskundo inspects it).
- Loss of quarantined data before the retention period ends.

Out of scope: an attacker who can already write to your home directory as you.

## Design

1. **Guard** (`internal/safety`): every removal is re-validated immediately
   before it happens: absolute and normalized path, case-insensitive
   protected-path checks, no symlink in the target or its parents, no mount
   points, no `.git`, nothing in personal folders except known build artifacts.
2. **Identity pinning** (`internal/plan`): device + inode recorded at scan
   time must still match at removal time.
3. **Quarantine** (`internal/quarantine`): removal is a `rename` into a
   journaled session directory. The journal entry is written and fsynced before
   the move.
4. **Plan re-derivation** (`cmd/diskundo apply`): each entry in a plan file must
   still be produced by the rule or artifact kind it names.
5. **No privilege**: diskundo refuses to run as root and never calls `sudo`.
6. **No dependencies**: only the Go standard library.
