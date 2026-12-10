# 044. Commands on release targets

**Status:** Accepted

## Context

ADR 039 made push and rollback build and switch releases, and left the other commands refusing release targets. A release is immutable once live; what changes on the server between pushes is `shared/`.

## Decision

- `status` shows the live release, its record and the hook tasks; JSON adds `release`, `release_record` and `tasks`.
- `verify` checks the live release against the checksums recorded at push time with `sha256sum -c` on the server (no downloads), falling back to reading files; `--extra` skips shared and ignored paths.
- `mark` writes the marker naming the live release.
- `edit`, `browse` and `ls`: shared paths edit `shared/<path>` through the gate as single-file filephase runs; files inside a release are refused (exit 2). `hoist edit <path> --from <file>` starts the editor from a local file, also when the server file does not exist (a missing shared `.env`). browse and ls start at `remote_root` and show link targets.
- `backup` snapshots `shared/` and the marker, with the release id; `--with-release` adds the live release. `restore` writes only below `shared/`.
- `clean` removes staging folders, temp links, leftovers in `shared/` and `.hoist/` and OPcache scripts; the folder `hoist docroot` set aside only goes with `hoist docroot --remove-old` (ADR 041). `--prune` removes releases beyond `keep_releases`, never the live one.
- `doctor` walks the live web root. `init` offers `ssh`, accepts a `~/.ssh/config` alias without a user, skips the password question for key or agent logins and suggests shared paths and `public_dir` for Laravel and WordPress.
- Single-file runs on a release target use the filephase engine, so their backups roll back like filephase ones and run no release tasks.

## Consequences

Every command handles both strategies; `notOnReleases` is gone. Changes to release files go through a push.
