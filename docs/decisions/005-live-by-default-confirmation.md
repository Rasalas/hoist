# 005. Targets are LIVE unless marked otherwise

**Status:** Superseded by [019](019-confirmation-and-plan-apply.md)

## Context

Uploads overwrite client production files with no rollback. sftp.json has no notion of environment. The brief asked for `--yes` to skip confirmation; DESIGN.md requires typing the host name for production.

## Decision

Every target is LIVE unless `env = "staging"` or `"dev"`. LIVE needs the host name typed in the TUI or `--confirm-host <host>`; `--yes` alone is refused on LIVE (exit 2) and works for staging/dev. Remote deletes need `--delete` (or `d` in the TUI). `--dry-run` never connects.

## Consequences

Scripts deploying to production must name the host they expect, which also catches a wrong `--target`. This deviates from the brief's plain `--yes`; revisit if it proves too strict.
