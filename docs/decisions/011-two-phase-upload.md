# 011. Two-phase upload: stage everything, then swap

**Status:** Accepted. Extended by [031](031-reconnect-and-retry.md): lost connections are redialled, phase 1 uploads are repeated and phase 2 steps are checked before restoring.

## Context

ADR 006 made each file atomic but not the deploy. A connection drop after file 30 of 60 leaves a site with new templates and old classes. FTP and SFTP have no transactions, so the best hoist can do is shrink the window and be able to undo.

## Decision

Phase 1 uploads every file to `.<name>.hoist-<run id>.tmp` next to its target. Phase 2 starts only if all of them succeeded: it renames the temps over their targets in quick succession, then runs the deletes, then writes the deploy marker, then removes folders a rollback emptied. Rename uses replace semantics (SFTP `posix-rename`, otherwise rename aside to `.bak`, move in, remove the `.bak`).

- A failure or ctrl+c in phase 1 removes every temp file and every folder created for them; the live site never changed (state `unchanged`, exit 1).
- A failure in phase 2 restores every file swapped or deleted so far, in reverse order, from the backup (ADR 012) and removes newly created files (state `restored`, exit 1). Phase 2 ignores ctrl+c.
- If a restore step fails too, the state is `inconsistent` (exit 4) and hoist lists the files it could not restore.
- If only the marker write fails, the files stay live and hoist says the marker is stale (`marker-failed`, exit 1).

Leftover `.hoist-*.tmp`/`.bak` files from killed runs are detected next to the planned files at push start and offered for removal; `hoist clean` searches the whole remote root. With `use_temp_file = false` hoist uploads directly in phase 2 and still restores on failure.

## Consequences

The window in which the site mixes versions shrinks from the whole transfer to a burst of renames. Phase 1 needs the free space for a second copy of the changed files. Restores depend on the server still accepting writes after a failure; when it does not, the result is reported as inconsistent rather than hidden.
