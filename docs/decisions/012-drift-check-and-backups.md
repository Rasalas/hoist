# 012. Check for server-side edits and back up before every change

**Status:** Accepted

## Context

Clients and hosting support edit files over FTP. A push that overwrites such a hotfix loses it silently, and without a copy of what was there before, a bad deploy can only be fixed by pushing again.

## Decision

Before a push or rollback changes anything, hoist downloads every remote file it will overwrite or delete into `.hoist/backups/<UTC timestamp>-<target>/files/` and compares it with the expected content: the file at the base commit for a push, the content the push wrote for a rollback. Files the plan adds that already exist on the server are compared as well. Size is only a pre-filter, content decides.

A mismatch is drift. The push stops before phase 1 with exit 3. The TUI marks the files and blocks confirmation, `v` shows a unified diff base → server. Plain output lists them, and `--show-diff` prints the diffs. `--force` overwrites anyway; there is no force key in the TUI. Files that already have the new content are dropped from the run. When no base commit is known (explicit paths without a usable marker, files deployed through `include`), only the backup happens and hoist says drift is not checked.

The backup's `manifest.json` records per file whether it existed, its size and SHA-256, the action (overwrite, create, delete), the new hash, created folders, the previous marker and the final state. `hoist rollback [id]` (default: newest completed push of the target that was not rolled back) plans the inverse from the manifest, refuses if the server's marker belongs to a later deploy, runs the same drift check against what the push wrote, and executes through the two-phase engine with its own backup. Backups of runs that changed nothing are deleted.

## Consequences

Every push downloads the files it replaces, which costs time on large changes but keeps a complete undo locally. Backups are per machine: a rollback works only where the push ran. Rolling back several deploys means running rollback repeatedly, newest first.
