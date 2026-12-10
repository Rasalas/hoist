# 037. Tasks: specs, executors and redaction

**Status:** Accepted

## Context

Release targets (ADR 035) need commands around the upload: Composer and npm before it, migrations before the switch, cache rebuilds and an OPcache reset after it. Shared hosting adds two constraints: other accounts can read a process's command line, and task output can echo secrets from `.env` or build variables.

## Decision

- `internal/task` resolves a hook's task names (built-ins from `config.Builtins`, or `[tasks.<name>]`) into `Spec`s: name, hook, command, local or remote, timeout (10m), `on_failure` (`fail`, or `warn` in after hooks), `destructive`, environment. The catalog's commands use the target's `php` and `composer`; a test keeps the catalog equal to `config.Builtins`.
- `Runner.RunAll` runs the specs in order and stops at the first failure; the rest are `skipped`. A `warn` task that fails is `warned` and the run goes on. Each `Result` keeps the exit code, duration, error and the last 40 lines.
- `SSHExecutor` sends one command line, `sh -s`, and the script on stdin: exports, `cd`, then `exec sh -c '<command>' </dev/null 2>&1`. Variables and secrets never appear in `ps`. `LocalExecutor` runs `sh -c` in its own process group, killed (TERM, then KILL after 5s) when the context ends.
- A `Redactor` masks every secret value hoist resolved (longest first, `********`) in live output, result tails, JSON and logs.
- Use cases emit `TaskStart`, `TaskOutput` and `TaskEnd`; the presenter shows a spinner with the last five lines inline, one line per finished task (a failure keeps its last 30 lines in scrollback), and `==> [i/n] name` with indented lines in plain output. Full logs go to `tasks/<hook>.log` (0600) in the run's backup folder.
- `doctor` runs inside hoist (ADR 033's checks against `url`). `opcache:reset` runs `opcache_reset` on the server; the HTTP fallback through `url` is left for later, so config validation requires `opcache_reset` for it.
- Without `after_rollback`, a rollback runs the non-destructive cache tasks of `after_switch`.

## Consequences

Tasks behave the same locally and over SSH, and the shared-hosting process list shows only `sh -s`. A task that prints a secret hoist did not resolve itself (a value read from `.env` on the server) is not masked.
