# 052. A temporary PHP agent runs tasks on FTP hosts

**Status:** Accepted (milestone 1; milestone 2 is not decided)

## Context

Many projects on FTP, FTPS or SFTP-only hosts are Laravel or other PHP apps. After an upload they need migrations, cache rebuilds, a queue restart or an OPcache reset, and hoist can run none of these there: tasks need a shell (ADR 037, 040, 043). People upload ad-hoc PHP scripts or call routes guarded by a secret. ADR 042 already uploaded a single-use script for the OPcache reset and requested it through `url`.

Shared hosts are uncontrolled: unknown PHP version, `disable_functions` often blocks `exec`/`proc_open`, `max_execution_time` can be 30 s, proxies cut long requests (502/504) or buffer whole responses, `.htaccess` may not apply (nginx), and the web root can differ from the FTP root. Anything placed in the web root is reachable by anyone.

The work is split in two milestones. Milestone 1 (this record) runs tasks. Milestone 2, a `strategy = "archive"` that uploads one delta ZIP and lets PHP unpack and swap it, is decided once milestone 1 is in use; its open points are listed at the end.

## Decision

### The agent

- `internal/agent` holds the script (`agent.php`, a template with the run's configuration baked in), the protocol and the client. `deploy.UploadAgent` writes it; the app layer (`app/agent.go`) starts, uses and stops it.
- A push on an FTP, FTPS or SFTP target with tasks starts one agent per run: after the re-check before the swap (`Hooks.Setup`), hoist uploads `hoist-agent-<32 hex>.php` into the web root over the run's connection and probes it. A probe that fails leaves the files unchanged (exit 1). The same agent serves `before_switch` and `after_switch` and is removed when the run ends. `hoist task run` starts it inside its approved run (`TaskRun.Setup`) the same way.
- The OPcache reset of ADR 042 moves onto the agent for every target that uses it through `url`. On SSH targets, whose other tasks still run over SSH, the reset starts a one-action agent of its own; on release targets PHP resolves `current` before `__DIR__`, so the script's path to `.hoist/` goes two folders further up. `meta.IsOpcacheScript` stays so leftovers of older versions are still found.
- Removal happens on every path (success, failure, timeout, ctrl+c, a lost connection): a final signed `shutdown` makes the script unlink itself and its files, then hoist removes the script, the key, sequence, status and temp files over the connection with `context.WithoutCancel` and a 30 s bound. A removal that fails is a warning naming the file and `hoist clean`.
- Nothing is written before the confirmation, not even for `--plan` (owner decision). The agent runs only inside an approved `Execute`; the gate, the deploy lock, backups, drift checks and the overlay stay as they are.
- The script expires 15 minutes after the last request it accepted: it compares the newer of its own and its sequence file's `filemtime` with its clock, and an expired script unlinks itself and its files and answers 404. Sliding from the last request, not from the upload, lets a run with many tasks keep one agent; a killed run's script still dies 15 minutes after its last request.
- It targets PHP 7.4 (owner decision) and needs no extension beyond the standard ones.

### Authentication and protocol

- Each agent gets a fresh 256-bit key. It is never stored in config, the credential store, logs or URLs. With a `public_dir`, the key sits in a file in the server's `.hoist/` outside the web root (the agent sets it to 0600 at the probe, since `remote.Client` has no chmod); without one it is embedded in the script, whose unguessable name lives only for the run.
- Every request is a `POST` with a JSON body of at most 64 KiB. Headers carry a sequence number, a random nonce and `HMAC-SHA256(key, "POST\n" + script name + "\n" + seq + "\n" + nonce + "\n" + hex(sha256(body)))`, checked with `hash_equals`. The agent keeps the last sequence number under `flock` in `.hoist/` and refuses anything not newer. Every failure before a request is authenticated, and every replay, answers a bare 404 with an empty body.
- The agent accepts no code and no shell commands from the request. The script carries the exact actions it may perform (the approved tasks: kind, artisan arguments or PHP file) and its path offsets to the project root and `.hoist/`; a request picks an action by index. Before acting it checks that the body and the server's `.hoist/lock.json` both carry this run's lock token (the token is baked in as well); a request without it, or after the lock moved on, is a bare 404. The deploy lock is renewed while the agent is in use.
- The first call is a `probe` (PHP version, SAPI, `disable_functions`, `max_execution_time`, OPcache state, `open_basedir`, `symlink`, whether `artisan` and a bootable Laravel app exist). If the answer is PHP source, a redirect, a 404, a 5xx or anything else that is not the agent, hoist removes the script and fails before running anything, naming `url` and `public_dir`; PHP source is never echoed. After the probe hoist checks over its own connection that the agent's sequence file appeared in `.hoist/`: PHP must run on the folder hoist uploads to, as a user that can write there.
- Responses stream NDJSON lines (`{"t":"line","s":…}`) and end with `{"t":"done","body":…,"mac":…}`; the result body (sequence, exit code, error, OPcache outcome, probe data) is signed with the key, so a proxy cannot forge a success. Output buffering and compression are turned off where PHP allows it (`zlib.output_compression`, `no-gzip`, `X-Accel-Buffering: no`). A proxy that buffers still delivers everything at the end. There is no separate progress event: tasks report through their output.
- `url` with plain `http://` works but the plan card warns that anyone on the way can read the requests and the output; integration tests run on loopback hosts.

### Tasks on FTP, FTPS and SFTP targets

- Targets of these protocols with `url` may declare hooks and use `hoist task run`. Without `url`, configs that need the agent are rejected (exit 2).
- Allowed there (owner decision): built-in tasks, `php = "path/in/project.php"` (a file returning `callable(array $ctx): int`; `$ctx` holds `root` and `env`) and `artisan = "command args"`. `run = "..."` is rejected (exit 2) even when `proc_open` is available. `composer:install` is rejected (exit 2) and points to running it locally and deploying `vendor/` with `include`. `php` and `artisan` tasks work on SSH targets too, as `php -r` and `php artisan` commands.
- Laravel built-ins (`laravel:migrate`, `laravel:optimize`, `laravel:cache:clear`, `laravel:queue:restart`, `laravel:storage:link`) and `artisan` tasks run in-process: `vendor/autoload.php`, `bootstrap/app.php`, the console kernel with `ArgvInput` (`--no-interaction` added) and an output object that echoes into a line-splitting output buffer. Before bootstrapping, `$_GET`, `$_POST`, `$_COOKIE`, `$_FILES`, `$_REQUEST` and the request's `$_SERVER` entries are cleared, `argv` is set and `APP_RUNNING_IN_CONSOLE=true`. This works when `exec`/`proc_open` are disabled. `laravel:storage:link` fails before bootstrapping when `symlink` is disabled; on agent targets it creates an absolute link, since `--relative` needs a Composer dev package.
- `task.PHPExecutor` sits beside `LocalExecutor` and `SSHExecutor`; the `Redactor`, task logs and events work unchanged on the agent's output. The task environment (`HOIST_COMMIT`, `HOIST_TARGET`, …) reaches the agent only in signed request bodies, never in URLs, headers, command lines or logs.
- No separate opt-in (owner decision): configuring a task that needs the agent is the consent. The plan card and the review say plainly that a temporary PHP script runs on the server, name its folder and `url`, and say that it is removed afterwards.
- Before a task the agent calls `ignore_user_abort(true)` and, where it is not disabled, `set_time_limit(0)`, and keeps the task's state, line count, last 40 lines and signed result in `.hoist/hoist-agent-<id>.status` (written through a temp file and a rename, at most once a second while output flows, and before the result is sent). A PHP fatal error or a time limit ends the task through a shutdown function with exit 255 and the error.
- When the HTTP request ends early (502/504, a timeout, a dropped connection), hoist says so in the task output and reads the status file over the run's FTP/SFTP connection every 2 s: lines it has not seen yet are shown, and a `done` result with a valid signature ends the task as reported. A task still `running` is awaited until the task's own `timeout`; a task that never shows up in the status file is given 1 minute. Then the outcome is unknown.

### Outcomes

| What happened | Server | Exit |
| --- | --- | --- |
| Config needs the agent but has no `url`, or uses `run =`/`composer:install` on FTP | unchanged | 2 |
| Probe fails (not PHP, PHP source, wrong `url`/`public_dir`, PHP cannot write `.hoist/`) before any task | unchanged | 1 |
| A `before_switch` task fails, or its outcome stays unknown | files unchanged | 1 |
| An `after_switch` task or `hoist task run` fails | live | 4 (as ADR 040/043) |
| The request broke off and the status file shows the result | as reported | 0 or 4 |
| The outcome of an `after_switch` task or `hoist task run` stays unknown | unknown | 4, saying so |
| ctrl+c | as above, agent removed | 130 |

An OPcache reset that is off or missing on the web server is a success with a note; a reset that `opcache.restrict_api` refuses is a failure.

### Leftovers

- `meta.AgentScript`/`meta.IsAgentScript` name the script and `meta.AgentFile` its key, sequence, status and temp files in `.hoist/`; they are reserved and leftovers (`meta.IsReserved`, `meta.IsLeftover`), so no command deploys, snapshots or backs them up.
- `hoist clean` removes leftover agent scripts and agent files (not while another run holds the lock), in the web root of flat and release targets. `hoist doctor` reports a leftover script in the web root as exposed, except the one its own run uses. `hoist unlock` names the files the run that held a stale lock left. A push lists leftovers it comes across like other leftovers; the web root is listed only when the push inspects it.

## Consequences

- PHP apps on shared hosting get migrations, cache rebuilds and the OPcache reset in the same reviewed, locked run as the upload.
- `url` must serve the web root that hoist deploys, and PHP must run there as a user that can write the files hoist uploads; hosts where PHP runs as another user than FTP fail at the probe.
- Without `public_dir` the status file lies in `.hoist/` under the web root. `.hoist/.htaccess` keeps it private on Apache; on nginx it is readable by anyone who guesses the 32-hex name while the run lasts. It holds the task's last output lines, never the key or the environment.
- Laravel commands run in the web SAPI, not the CLI, with the web server's PHP settings. Apps that check `runningInConsole()` get `true`; apps that read the request get an empty one. Tested with Laravel 8.83 on PHP 7.4.
- Aggressive WAFs may block POSTs to unknown `.php` files; probe failures show the HTTP status and the start of the body.
- Tests: unit tests run the script under `php -S` when PHP is installed (signature, replay, lock, expiry, size, streaming, fatal errors, recovery) and an in-process emulator (`agenttest`) for the commands. The integration tests deploy through FTPS and SFTP into folders that Apache serves with PHP 7.4 and a real Laravel 8 app, with a restricted PHP 8.3 (no shell functions, no `symlink`/`set_time_limit`, `open_basedir`, `opcache.restrict_api`) and with PHP turned off.

## Later: milestone 2 (not decided)

A `strategy = "archive"` for speed and a near-atomic switch: a delta ZIP of the approved uploads goes over FTP, the agent checks size, hash, entry limits and paths (no `..`, absolute paths, backslashes, symlink entries or symlinked parents), re-checks drift by hash, extracts into `.hoist/staging-<run>/` in time slices, copies the originals it replaces into `.hoist/rollback-<run>/`, renames into place with an append-only journal, and restores from the copies if the swap fails. Owner decisions so far: a host that cannot do it (no `ZipArchive`, PHP and FTP under different users, too little disk) fails with exit 2 instead of falling back silently; `Prepare` stays read-only over FTP (no agent before the confirmation); a local build (`composer install --no-dev`) for FTP targets comes with this milestone. The ownership check must run both ways (PHP changes an FTP file, FTP changes a PHP file) and refuse archive mode when either fails.
