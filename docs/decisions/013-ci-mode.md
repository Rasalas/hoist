# 013. Non-interactive CI mode with JSON output

**Status:** Accepted. The LIVE confirmation (`--confirm-host`) is superseded by [019](019-confirmation-and-plan-apply.md).

## Context

Teams want to deploy from GitHub Actions and GitLab CI without weakening the LIVE gate from ADR 005, and scripts need results they can parse rather than scrape.

## Decision

Without a terminal hoist never prompts. Secrets come from `env:` references. LIVE targets still need `--confirm-host <host>`; `--yes` alone is refused. Staging and dev accept `--yes`. A rejected password is asked for once more only in an interactive session.

`--json` on `status`, `push`, `rollback` and `verify` prints one JSON document on stdout and moves all human output to stderr. Every document has `schema` (currently 1) and `command`; run results add `result`, `exit_code`, `backup`, `marker_written`, `drift`, `identical`, `files`, `leftovers`, `cleaned`, `warnings`. Fields are only added under schema 1, never renamed or removed.

Exit codes: 0 success or nothing to do; 1 failure with the server unchanged or restored; 2 usage, config or missing confirmation; 3 drift or a verify mismatch; 4 server left inconsistent; 130 aborted.

`--since remote` makes CI deploys incremental without caching anything between jobs, as long as the job fetches full history.

## Consequences

CI logs show the human output on stderr while the JSON can be captured from stdout. Backups written in CI disappear with the runner unless the job keeps `.hoist/backups` as an artifact, so rollbacks from CI need that artifact.
