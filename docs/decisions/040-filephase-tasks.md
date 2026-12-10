# 040. Tasks on filephase targets over SSH

**Status:** Accepted

## Context

`strategy = "filephase"` over `ssh` deploys in place (ADR 035) but has a shell, so the same tasks are useful there: migrations, cache rebuilds, OPcache. There is no release folder and no switch.

## Decision

- `before_switch` runs after phase 1 (every file staged under a temp name) and before phase 2. A failure or ctrl+c removes the temp files: the server is unchanged (exit 1/130).
- `after_switch` runs after the marker is written. A failure stops the remaining tasks; the files stay live (`task-failed`, exit 4) and the backup undoes them.
- `after_rollback` (or its default from ADR 037) runs after a rollback.
- Tasks run in the remote root with `HOIST_COMMIT`, `HOIST_BRANCH` and `HOIST_TARGET`; `HOIST_RELEASE_ID` is empty. `build` does not apply (config rejects it).
- The engine takes them as `deploy.Hooks` on the spec; the plan card lists them like a release's.

## Consequences

Before the swap the new files exist only under temp names, so `before_switch` sees the old code: config refuses built-in tasks there (migrations, composer, caches belong in `after_switch`); it is for custom tasks such as a maintenance switch. A push with nothing to upload runs no tasks.
