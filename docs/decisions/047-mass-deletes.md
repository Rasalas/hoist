# 047. Unusually many deletes need an extra confirmation

**Status:** Accepted

## Context

A push deletes what git says is gone between the base and HEAD. When the base sits on the wrong branch or commit (an old marker, `--since` on a branch that never had half the site, a release built from an unrelated checkout), the plan lists hundreds of deletes. A person skims a long plan and presses enter; `--yes` and agents do not look at all. Drift does not catch it: the server still holds exactly what hoist put there. The backup makes it reversible, but the site is broken until someone notices.

## Decision

- A push counts its real deletes: the deletes that will run, minus the old name of a rename that is part of the run and minus case-only renames (ADR 032). On release targets these are the files of the live release that are absent from the new one; a file whose content a new file of the release has counts as moved, not lost, and build output (gitignored paths on a target with build tasks) never counts, because it is only known after the build.
- The run is over the limit with more than `max_deletes` deletes (default 50), or with more than `max_deletes_percent` percent (default 20) of the files the target holds and at least 10 deletes, so a small site can lose a few files without the extra step. A filephase target holds the deployable files of the deploy marker's commit plus the recorded include files; a release target the entries of the live release's checksum list. Without a known commit only `max_deletes` applies. Both keys are per target in config.toml and validated (`max_deletes` ≥ 0, `max_deletes_percent` 0–100); 0 turns a check off.
- The gate enforces it: `Check` refuses a selection over the limit with `MassDeleteError` unless `Request.AllowMassDelete` is set (`--allow-mass-delete`, `m` in the review, the line prompt's extra question, or a saved plan that recorded the flag). `--force` covers drift only and does not set it.
- The plan card shows a warning note with the count, the share and the top folders, and a muted note naming the usual cause. In the review the primary button is disabled until `m` confirms the deletes, the same extra step as `r` for risky files (ADR 033); a line prompt asks a question of its own first.
- Without a person (`--yes`, `--plan`, `--apply`, agents) the run is refused with exit 2 and a message that names the count, the folders and the usual cause, unless `--allow-mass-delete` is given. `--plan` records the flag, so `--apply` runs what was reviewed and the gate checks again.
- `--json` adds `mass_delete` (count, total, percent, folders, allowed) to the run document when a run is over the limit.

## Consequences

A base on the wrong commit stops before anything is deleted, also in CI, and the message points at the cause. Legitimate large clean-ups take one more key or one flag. The share is measured against the marker's commit, so a target deployed with explicit paths only, or without a marker, falls back to the count. Deletes of a run without `--delete` never count, because they do not run.
