# 052. A temporary PHP agent runs tasks on FTP hosts

**Status:** Proposed (milestone 1 is being built; this record becomes Accepted with it)

## Context

Many projects on FTP, FTPS or SFTP-only hosts are Laravel or other PHP apps. After an upload they need migrations, cache rebuilds, a queue restart or an OPcache reset, and hoist can run none of these there: tasks need a shell (ADR 037, 040, 043). People upload ad-hoc PHP scripts or call routes guarded by a secret. ADR 042 already uploads a single-use script for the OPcache reset and requests it through `url`.

Shared hosts are uncontrolled: unknown PHP version, `disable_functions` often blocks `exec`/`proc_open`, `max_execution_time` can be 30 s, proxies cut long requests (502/504) or buffer whole responses, `.htaccess` may not apply (nginx), and the web root can differ from the FTP root. Anything placed in the web root is reachable by anyone.

The work is split in two milestones. Milestone 1 (this record) runs tasks. Milestone 2, a `strategy = "archive"` that uploads one delta ZIP and lets PHP unpack and swap it, is decided once milestone 1 is in use; its open points are listed at the end.

## Decision

### The agent

- For each phase that needs PHP (a hook such as `after_switch`/`after_rollback`, a `hoist task run`, the OPcache reset), hoist uploads `hoist-agent-<32 hex>.php` into the target's web root (`WebRoot`) over the run's own connection, calls it over HTTP(S) below `url` through `Runtime.HTTP` without following redirects (ADR 033), and removes it on every path: success, failure, timeout and ctrl+c (`context.WithoutCancel`, bounded). A final `shutdown` call makes the script unlink itself as well.
- Nothing is written before the confirmation, not even for `--plan` (owner decision). The agent runs only inside an approved `Execute`; the gate, the deploy lock, backups, drift checks and the overlay stay as they are.
- The script expires 15 minutes after upload by its own clock (`filemtime(__FILE__)`): after that every request unlinks it and answers 404.
- It targets PHP 7.4 (owner decision) and needs no extension beyond the standard ones.
- The OPcache reset of ADR 042 moves onto the agent, so there is one mechanism. `meta.IsOpcacheScript` stays so leftovers of older versions are still found.

### Authentication and protocol

- Each agent gets a fresh 256-bit key. It is never stored in config, the credential store, logs or URLs. With a `public_dir`, the key sits in a 0600 file in the server's `.hoist/` outside the web root; without one it is embedded in the script, whose unguessable name lives for seconds.
- Every request is a `POST` with a bounded JSON body. Headers carry a monotonic sequence number, a random nonce and `HMAC-SHA256(key, method, seq, nonce, sha256(body))`, checked with `hash_equals`. The agent keeps the last sequence number under `flock` in `.hoist/` and refuses anything not newer. Every authentication, format or expiry failure answers a bare 404.
- The agent accepts no code and no shell commands from the request. The script is generated per run with the exact actions it may perform (the approved task list) and the path offset to the project root baked in; anything else is refused. Before acting it checks that the server's deploy lock carries this run's token.
- The first call is a `probe` (PHP version, SAPI, `disable_functions`, `max_execution_time`, OPcache state, `open_basedir`, whether `artisan` and `bootstrap/app.php` exist). If the response is PHP source, a redirect, a 404 or a 500, hoist removes the script and fails before running anything, naming `url`/`public_dir` as the likely cause.
- Responses stream NDJSON (`line`, `progress`, `done`) with output buffering and compression turned off where PHP allows it. A proxy that buffers still delivers everything at the end.
- `url` with plain `http://` works but the plan card warns, as it does for plain FTP; integration tests run on loopback hosts.

### Tasks on FTP, FTPS and SFTP targets

- Targets of these protocols with `url` may declare hooks and use `hoist task run`. Without `url`, configs that need the agent are rejected (exit 2) as today.
- Allowed there (owner decision): built-in tasks, `php = "path/in/project.php"` (a file returning `callable(array $ctx): int`) and `artisan = "command args"`. `run = "..."` is rejected (exit 2) even when `proc_open` is available. `composer:install` is rejected (exit 2) and points to `include` today, to a local build with milestone 2.
- Laravel built-ins (`laravel:migrate`, `laravel:optimize`, `laravel:cache:clear`, `laravel:queue:restart`, `laravel:storage:link`) and `artisan` tasks run in-process: bootstrap `bootstrap/app.php`, call the console kernel with an output object that streams lines. This works when `exec`/`proc_open` are disabled. Request globals are cleared before bootstrapping. `laravel:storage:link` fails clearly when `symlink` is disabled.
- `task.PHPExecutor` sits beside `LocalExecutor` and `SSHExecutor`; the `Redactor`, task logs and events work unchanged. Secrets reach the agent only in signed request bodies, never on a command line.
- No separate opt-in (owner decision): configuring a task that needs the agent is the consent. The plan card and the review state plainly that a temporary PHP script runs on the server.
- Before a long, non-resumable task the agent calls `set_time_limit` and `ignore_user_abort(true)` and keeps its status and output tail in a status file in `.hoist/`. When the HTTP request ends early (502/504, a dropped connection), hoist reads that file over the run's FTP/SFTP connection until the task finished or a grace period ran out, instead of guessing.

### Outcomes

| What happened | Server | Exit |
| --- | --- | --- |
| Config needs the agent but has no `url`, or uses `run =`/`composer:install` on FTP | unchanged | 2 |
| Probe fails (not PHP, wrong `url`, `open_basedir`) before any task | unchanged | 1 |
| A `before_switch` task fails | unchanged | 1 |
| An `after_switch` task or `hoist task run` fails | live | 4 (as ADR 040/043) |
| The request broke off and the status file shows the result | as reported | 0 or 4 |
| The outcome stays unknown after the grace period | unknown | 4, saying so |
| ctrl+c | as above, agent removed | 130 |

### Leftovers

- `meta.AgentScript`/`meta.IsAgentScript` name the script; it and the agent's files in `.hoist/` are reserved and leftovers (`meta.IsReserved`, `meta.IsLeftover`), so no command deploys, snapshots or reports them.
- `hoist clean` removes leftover agent scripts and agent files (not while another run holds the lock). `hoist doctor` reports a leftover script in the web root as exposed. `hoist unlock` mentions leftovers after releasing a stale lock. A push lists them like other leftovers.

## Consequences

- PHP apps on shared hosting get migrations, cache rebuilds and the OPcache reset in the same reviewed, locked run as the upload.
- `url` must serve the web root that hoist deploys, and PHP must run there.
- Laravel commands run in the web SAPI, not the CLI. Apps that check `runningInConsole()` or read the request may behave differently; the integration tests use a real minimal Laravel app where feasible.
- Aggressive WAFs may block POSTs to unknown `.php` files; failures show the HTTP status and the start of the body.

## Later: milestone 2 (not decided)

A `strategy = "archive"` for speed and a near-atomic switch: a delta ZIP of the approved uploads goes over FTP, the agent checks size, hash, entry limits and paths (no `..`, absolute paths, backslashes, symlink entries or symlinked parents), re-checks drift by hash, extracts into `.hoist/staging-<run>/` in time slices, copies the originals it replaces into `.hoist/rollback-<run>/`, renames into place with an append-only journal, and restores from the copies if the swap fails. Owner decisions so far: a host that cannot do it (no `ZipArchive`, PHP and FTP under different users, too little disk) fails with exit 2 instead of falling back silently; `Prepare` stays read-only over FTP (no agent before the confirmation); a local build (`composer install --no-dev`) for FTP targets comes with this milestone. The ownership check must run both ways (PHP changes an FTP file, FTP changes a PHP file) and refuse archive mode when either fails.
