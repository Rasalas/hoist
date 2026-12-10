# 015. Include files in range pushes

**Status:** Partly superseded by [029](029-include-manifest.md): include files are checked on every range push against a manifest on the server, `--with-includes` is a no-op, and recorded include files are drift-checked. The backup rules and the marker rule below still hold.

## Context

Include patterns (`vendor/`, `dist/`) deploy gitignored files. A range only contains what git tracks, so after `composer install` or a frontend build a normal `push` leaves stale files on the server without saying so. git has no history for these files, so they cannot be planned from a diff or drift-checked against a base.

## Decision

`push --with-includes`, or `include_with_ranges = true` on the target, adds include files to range pushes by comparing them with the server:

- One listing per folder gives the remote sizes. Missing files and files of a different size join the run.
- Files of equal size join as candidates unless `--fast`. The inspection downloads them anyway for the backup and drops those whose content is identical, so each such file is downloaded once. Saved copies of identical files are deleted from the backup folder right away.
- Include files are backed up and executed like any other upload but never drift-checked. They do not count towards a complete deploy: deselecting or skipping them never keeps the marker from moving, because the marker only describes the commit.
- Files that are part of the range already (a force-added file that is also ignored) are not added twice.

They appear as their own group: "INCLUDE FILES" in the review screen and plain output, `includes` in JSON, and `"include": true` on their `files` entries.

Without the option, push still compares sizes from the listings (no downloads) and prints a one-line hint, `include_changes` in JSON, when include files differ. `--dry-run` does not connect and therefore leaves include files out.

## Consequences

Pushes of projects with include patterns list the include folders on every run, even without the option. With large `vendor/` trees, `--with-includes` downloads every file whose size did not change; `--fast` trades that for a size-only comparison that misses same-size edits.
