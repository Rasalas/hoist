# 030. A deploy lock on the server

**Status:** Accepted

## Context

Two people (or a person and a CI job) can push to the same server at once. Each run inspects the server, backs up what it will replace and then swaps files in; a second run changing the server between another run's inspection and its swap defeats the drift check and leaves backups that do not describe what was replaced. FTP has no atomic create-if-absent, and hosts drop long sessions.

## Decision

- `internal/meta` owns `.hoist/lock.json`: a token, the owner (local user, the local machine's host name, pid), the operation, the target and `acquired_at`/`expires_at`. Locks expire 5 minutes after their last renewal.
- Acquiring reads the lock: one held by another run stops the command; an expired or damaged one is taken over with a warning. Otherwise hoist writes the lock to a temp name, renames it into place and reads it back; if the token read back is not its own, another run won and this one stops. This is best effort: two runs racing within one round trip can both believe they won.
- `push` (including `--apply`), `rollback`, `restore`, `mark`, `clean` and new folders from the picker take the lock right after connecting and hold it until they finish, so it covers inspection, review and execution. `hoist edit` takes it after the editor closes, around its re-check and upload. `--plan`, `--dry-run`, `status`, `verify`, `backup`, `ls` and `browse` do not lock; `status` and `--plan` show a lock someone else holds. Rolling back new folders does not lock: it only removes empty folders, and the lock's own `.hoist/` would keep a removed remote root from being empty. The picker in `hoist init` does not lock, because there is no remote root yet.
- The run renews the lock once half its time has passed, but only when the client is idle: between the inspection's files, between the engine's steps (`Spec.Between`) and during verify comparisons. While a person reviews the plan, a background renewal runs, since nothing else uses the connection then. A single transfer longer than 5 minutes can let the lock expire.
- The lock is released when the run ends, also after ctrl+c or an error, with a 5-second timeout that ignores the cancellation. If the lock created `.hoist/` and nothing else landed there, the folder is removed again.
- A held lock stops the command with exit 1 (the server is unchanged) and names who holds it, since when and for what; `--json` reports `result: "locked"` and `lock` (without the token). A separate exit code was not worth it: CI that wants to retry can read `result`.
- Lock writes are the only writes to the server outside the engine. They change no site file.
- `hoist unlock` shows the holder and removes the lock after a confirmation in a terminal, or with `--yes` on staging and dev. LIVE without a terminal is refused (exit 2): a plan would be stale before it is applied, and the lock expires on its own anyway. It removes the lock only if it is still the one it showed.

## Consequences

Concurrent deploys to one server no longer interleave in the common case, and a crashed run blocks others for at most 5 minutes, or until someone runs `hoist unlock`. Every locking run costs a few extra round trips (read, write, read back, release). Servers whose `.hoist/` had no `.htaccess` get one.
