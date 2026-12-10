# 019. One-key confirmation; plan and apply for unattended runs

**Status:** Accepted. Supersedes [005](005-live-by-default-confirmation.md) and the LIVE confirmation of [013](013-ci-mode.md).

## Context

ADR 005 made LIVE targets ask the user to type the host name, or pass `--confirm-host <host>` without a terminal. Typing the host became a reflex that checked nothing, and in CI and agent runs `--confirm-host` only proved that someone had copied the host into a script. It did not prove anyone had seen what would happen.

## Decision

Targets stay LIVE unless `env` says `staging` or `dev`.

**In a terminal:** the plan is printed, then the buttons appear with focus on the primary one (Upload, Roll back, Restore, Mark). Enter or `y` runs it; esc, `n` or `q` cancels; ↑ opens the file list. Keys typed before the question appeared are discarded (input is flushed and keys in the first 150 ms are ignored), so a stray enter from before cannot confirm. The primary button uses the brand color, never red. ctrl+c aborts every prompt with exit 130.

**Without a terminal:** staging and dev accept `--yes`. LIVE needs a saved plan: `--plan` checks the server, prints the plan and stores it under `.hoist/plans/<id>.json` (folder 0700, file 0600, gitignored, 24 hours). `--apply <id>` runs exactly that plan and refuses on any difference:

- exit 2 when the plan is unknown, expired, for another target or command, or the local side changed (other files, other content, HEAD moved);
- exit 3 when the server changed (a file's size or hash, or the deploy marker).

`--apply` takes no flags that would change the plan. push, rollback, restore and mark support plan/apply; edit does not (it needs an editor, so it needs a terminal). `--yes` on LIVE without a terminal is refused with exit 2 and says to use plan/apply. `--confirm-host` is removed: it exits 2 and explains plan/apply.

## Consequences

An unattended LIVE deploy is two steps, and the second one does only what the first printed, so a human, a reviewer or an agent can read the plan before it runs. CI scripts that used `--confirm-host` fail with exit 2 and an explanation until they switch to `--plan` and `--apply`. A plan id is a capability for 24 hours, which is why plans are owner-only and not committed. `--json` gains `plan` (for `--plan`) and `plan_id` (for `--apply`).
