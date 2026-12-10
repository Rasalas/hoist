# 042. opcache:reset through the site

**Status:** Accepted

## Context

`opcache_reset()` on the command line resets the CLI's cache, not PHP-FPM's. ADR 037 required `opcache_reset`, a command that reaches PHP-FPM (cachetool, a panel script). Shared hosting often has none. The owner chose: the explicit command if set, otherwise a single-use PHP script in the web root requested through `url`; neither is a config error.

## Decision

- Without `opcache_reset` and with `url`, hoist runs `opcache:reset` itself: it uploads `hoist-opcache-<32 hex>.php` to the web root (`WebRoot`), requests it once through `Runtime.HTTP` below `url`, without following redirects (ADR 033), and removes it on every path, also after a failure, a timeout or ctrl+c.
- The script checks a random 64-hex token with `hash_equals` against the `X-Hoist-Token` header (a header stays out of access logs), answers 404 otherwise, removes itself on the first valid call, and reports whether OPcache was reset, is off, or refused (`opcache.restrict_api`). Off counts as success; refused or any other answer fails the task.
- The upload and removal live in `internal/deploy` and run only inside an approved run's tasks. The name is a reserved leftover (`meta.IsOpcacheScript`, `meta.IsReserved`), so no command deploys, snapshots or reports it, and `hoist clean` removes a script a crashed run left.
- Neither `opcache_reset` nor `url`: config validation rejects tasks that use `opcache:reset`.

## Consequences

`url` must serve the web root the release (or the filephase target) deploys, and PHP must run there. A server that serves `.php` as text shows the token once; the script is gone right after, so the token is worthless.
