# 045. hoist pull and the pulled record

**Status:** Accepted

## Context

A change made directly on the server (a colleague's FileZilla save, a hot fix in `current/`) is drift: the next push stops with exit 3 until someone overwrites it with `--force` or copies it into the working tree by hand. Copying by hand loses either the local edits or the server's, and the next push still reports drift, because the server's content is not the base commit's. Owner decision, 2026-12-10.

## Decision

- **`hoist pull [paths]`** merges server changes into the working tree with `git merge-file`: the file at the deploy marker's commit is the base, the working-tree file "local", the server file "server", the base labelled `deployed <short>`. A clean merge rewrites the local file; a conflict writes git's markers and exits 3. Pull never writes to the server, so it takes neither the gate nor the deploy lock.
- **Which files.** Without paths, pull compares every tracked file of the marker's commit with the server the way `hoist verify` does (sizes, hash cache, content; `sha256sum -c` of `current/` on release targets, shared paths skipped) and handles those that differ, apart from overlay paths that still hold what hoist uploaded. That needs a marker whose commit is in the repository (exit 2 otherwise). With paths it handles exactly those; a file only on the server is written only when named. A shared path on a release target is exit 2 (it is edited with `hoist edit`).
- **No base.** Without a marker, for a path not in its commit, or for an overlay path (ADR 036) whose working-tree file no longer holds the uploaded content, the merge runs against an empty base: only the regions where the two sides differ become conflicts. An overlay path whose local file still holds the upload uses it as the base.
- **Not merged.** Files with NUL bytes (binary) or lines over 1000 bytes in a file of at least 1 KiB (minified) are listed and left alone (exit 3). `--theirs` writes the server version, `--ours` keeps the local one; both apply to every file of the run, so they are meant for a path. A file deleted locally and changed on the server is a conflict that `--theirs` or `--ours` resolves.
- **Local backup.** Before a local file is written, its previous content goes to `.hoist/pulls/<UTC time>-<target>/files/<path>` (folder 0700, files 0600, ignored by git); pull prints where.
- **The pulled record.** `.hoist/pulls/pulled.json` records per target and path the sha256 of the server content pull merged (also for conflicts, `--theirs` and `--ours`). The next push expects that content on the server: a server file holding it is not drift, one changed again is. The push uploads the working-tree file of every recorded path, also outside its range and before the overlay's committed version, so the merge reaches the server; its content is in no commit, so the marker lists it as uploaded uncommitted until it is committed (ADR 036). A recorded path deleted locally becomes a delete candidate. A record entry is dropped once a run uploaded or deleted that path, or when the inspection finds the server holding something else; a complete, non-partial release drops the whole record. On release targets the recorded hash is compared with the checksum of a hot edit in `current/`, and the merged files join the release from the working tree without `-u`.
- `--json` reports `command: "pull"`, `result` (`pulled`, `conflict`, `nothing`, `error`), `base`, `backup` and per file `status` (`merged`, `conflict`, `unmergeable`, `theirs`, `ours`, `added`, `same`, `pulled`, `unchanged`, `missing`).

## Consequences

Server edits become ordinary local changes that can be reviewed, committed and pushed. The base of a second pull before a push is still the deployed commit, so a new server change next to the first one conflicts even though the first was merged. The record lives in the project folder: a colleague's clone does not have it and sees drift until the merge is pushed.
