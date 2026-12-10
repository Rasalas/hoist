# 043. hoist task run

**Status:** Accepted

## Context

Tasks run around a deploy (ADR 037, 040). Operators also need them alone: a migration that failed after a push, a cache rebuild, an OPcache reset.

## Decision

- `hoist task run <name>` runs one built-in or `[tasks.NAME]` task on the server: on release targets in the live release (`releases/<current>`), on filephase targets over `ssh` in `remote_root`. Tasks with `where = "local"` are refused; FTP and SFTP targets are refused (no shell).
- It goes through the gate like a server change (`deploy.PrepareTask`, `Spec.Task`): deploy lock, a plan card with the command, LIVE confirmation rules, `--yes` for staging and dev, `--plan`/`--apply` (the plan records the task, a digest of its spec and the live release; a changed task is stale, exit 2, a new release is drift, exit 3). Destructive tasks say so in the card and the question.
- Output streams like a push's tasks and is logged, redacted, to `.hoist/logs/<id>/tasks/run.log` (0600, gitignored). Tasks get `HOIST_COMMIT`, `HOIST_BRANCH`, `HOIST_TARGET` and `HOIST_RELEASE_ID` of the live release or marker.
- A failure exits 4, whatever `on_failure` says; what the task changed stays. ctrl+c exits 130.

## Consequences

No backup is taken: a task changes things hoist does not track (databases, caches). The deploy lock keeps a task run and a push from overlapping.
