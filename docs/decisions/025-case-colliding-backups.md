# 025. Backups keep readable paths except for case collisions

**Status:** Accepted

## Context

Backups store each server file as `files/<path>`, so people can open them without hoist. macOS and Windows disks ignore letter case by default, while most web servers do not: backing up `Foo.php` and `foo.php` from one run wrote both into the same local file, and a rollback restored one file's content into both.

## Decision

Paths stay readable. Only a path whose case-folded, NFC-normalised form matches an earlier path of the same run (or a folder of it) is stored as `case/<sha256 of the path>`. The manifest already records the stored name per entry, so rollback needs no change.

Snapshots (`hoist backup`, ADR 017) follow the same rule, from `internal/casefold`, which both use: files are named in path order before they are copied, a colliding file goes to `case/<sha256>`, and its manifest entry records that name in `stored` (omitted for `files/<path>`). Restore, incremental linking and `--archive` read the name from the manifest.

## Consequences

Normal backups and snapshots look as before; a colliding file is still recoverable but needs the manifest to find. Snapshots taken before this change have no `stored` names and may hold one file's content for both paths.
