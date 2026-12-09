# 017. Snapshots of the server and restore

**Status:** Accepted

## Context

Backups (ADR 004) only hold the files one run changed. Before a risky change, or for sites edited by several people, users want a copy of the whole remote root and a way to put it back, without SSH. Hosting accounts often allow only a few FTP connections and report modification times only to the minute.

## Decision

`hoist backup [paths...]` writes a **snapshot** to `.hoist/snapshots/<UTC time>-<target>/`: the files under `files/` and a `manifest.json` (schema 1) with target, remote root, times, hoist version, the raw deploy marker at snapshot time, paths and excludes, and per file its path, size, modification time, permissions (when reported) and SHA-256. The folder is 0700, files 0600, and `.hoist/snapshots/.gitignore` ignores everything. `hoist init` adds `/.hoist/snapshots/` to the project's `.gitignore`. `--to DIR` stores snapshots elsewhere; `restore --from DIR` reads them from there.

- **What is copied:** everything below the root or the given paths, except directories named `.hoist`, hoist's temp files and symlinks (recorded under `skipped`, not followed). Project ignore rules do not apply; `--exclude` takes gitignore patterns relative to the remote root.
- **Incremental by default:** a file whose size and modification time match the previous folder snapshot of the same target and root is hard-linked from it, or copied when linking fails (another volume). `--full` downloads everything. The minute resolution of FTP `LIST` means a same-size change within the same minute can be missed; the help says so.
- **Parallel:** `--jobs N` (default 4, at most 32) opens N connections, each its own `remote.Client`. Extra connections reuse the first connection's secrets; if the server refuses them, hoist continues with fewer and warns.
- **Partial failure:** the snapshot is kept, `complete` is false, errors are listed, exit 1. ctrl+c stops after the files in flight (exit 130). Incomplete snapshots are never picked automatically by `restore` and do not count for `--prune`.
- `--archive` packs the finished snapshot into `<id>.tar.gz` (manifest first, so listings read only its head) and removes the folder. Restore unpacks it into a temporary private folder.
- `--list` and `--prune --keep N` manage snapshots. Pruning keeps the newest N complete, full snapshots of the target and everything newer than the oldest of them. Hard links make removing a base safe.

`hoist restore [snapshot-id] [paths...]` uses the newest complete snapshot when no id is given. If the first argument names a snapshot, it is the id; otherwise all arguments are paths.

- It compares sizes from directory listings, then the content of equal-sized files (`--fast`: sizes only), and plans uploads for missing and differing files.
- `--delete` turns server files that are not in the snapshot into delete candidates within the restored scope. Paths covered by the snapshot's or the restore's excludes, `.hoist/` and symlinks are never deleted. `--delete` is refused for incomplete snapshots.
- The run is a normal operation with kind `restore`: review or plain plan, the LIVE gate, `Inspect` backs up what it changes, `Execute` uploads in two phases. `hoist rollback` undoes it like a push.
- A full restore (no paths, no `--exclude`, a full snapshot, every upload selected) writes the snapshot's deploy marker back in `deployed.json`'s own layout, or removes the current marker when the snapshot had none. A partial restore leaves the marker alone.
- `--dry-run` connects, because the plan depends on the server, and changes nothing.
- `--json` exists for backup (including `--list` and `--prune`) and restore; restore uses push's document with `command: "restore"` and a new `snapshot` field.

## Consequences

The project folder can grow by a full copy of the site; incremental snapshots only cost the changed files. Snapshots contain the server's secrets, so they stay local and private like backups. The "backup" in `hoist backup` names the user's intent; in the code and docs the result is a snapshot, distinct from the per-run backups in `.hoist/backups`.
