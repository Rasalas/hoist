# 024. Every server change passes one gate: Prepare, Authorize, Execute

**Status:** Accepted

## Context

push, rollback, restore, edit and mark each applied the rules of ADRs 012 and 019 (deletes only when armed, drift stops the run, LIVE needs a person or a saved plan) in their own code, and the copies had drifted: restore armed deletes unconditionally, push read rollback's `--show-diff`, and `hoist clean` deleted files with direct `Remove` calls. `deploy.Execute` accepted any job, including one without an inspection.

## Decision

`internal/deploy` (gate.go) enforces the rules in one place:

- `Prepare` (and `PrepareDirs`, `PrepareLeftovers`) inspects the server and backs up what the run touches. Only these functions create a `Prepared`, whose fields are unexported.
- `Authorize(prepared, request)` checks that every selected item belongs to the prepared run, drops deletes unless armed, refuses drift unless forced (exit 3), re-validates a saved plan (exit 2 for the local side, 3 for the server), and checks the confirmation: a person in a terminal or a matching saved plan confirms any target, `--yes` only staging and dev. It returns a sealed `Approval`.
- `Execute(ctx, approval)` runs only a sealed Approval, with the client the run was prepared with, and only once. A zero, forged or reused Approval does nothing and returns an error.

The gate cannot see a person; `ConfirmInteractive` is what the Interactor reports (ADR 026). Everything that changes a server goes through the gate, including `hoist clean`, new folders from the picker and `hoist mark`. `hoist clean` gains `--plan` and `--apply`, and like every other command it no longer takes `--yes` for LIVE.

## Consequences

A new command cannot skip a check by forgetting it, and the engine always has its inspection. `hoist clean --yes` on a LIVE target without a terminal now exits 2 and asks for `--plan`/`--apply`. Commands that want new rules change the gate and its tests, not their own flow.
