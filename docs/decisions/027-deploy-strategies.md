# 027. Deploy strategies behind the gate

**Status:** Accepted

## Context

Every run reaches the server the same way: the two-phase file upload of ADR 011. Planned targets work differently: SSH release folders switch a symlink, a ZIP with a PHP helper unpacks on the server. Neither fits the file engine, and bolting them onto push or the engine would tangle both with every check the gate makes (ADR 024).

## Decision

`deploy.Strategy` is the seam: `Prepare` inspects the server and backs up what a run touches, `Execute` runs an approved job, `PlanRollback` turns a backup the strategy made into the run that undoes it. Today's engine is `deploy.FilePhase` (name `filephase`).

- The gate stays in front. `deploy.Prepare` inspects through `Spec.Strategy`; `deploy.Execute` builds a `Job` from a sealed Approval and hands it to the run's strategy. A `Job` built anywhere else is not `Approved()`, and strategies refuse it. Folders from the picker and `hoist clean` are plain file operations and always use FilePhase.
- `app.StrategyFor` picks the strategy of a target from its protocol; the target key `strategy` (`auto`, `filephase`) overrides it. Config rejects unknown names (exit 2).
- A backup records the strategy that made it in the manifest's `strategy` field, left out for filephase so existing backups and `rollback --list --json` stay as they were. `app.RollbackStrategy` picks the undo by that name and refuses backups of strategies it does not know.

## Consequences

A new strategy is a type implementing three methods plus a name in config and `app.StrategyFor`; push, rollback and the confirmation flow do not change. Strategies in other packages can use `deploy.Inspect` and the exported `Job` fields but cannot make the gate approve anything. Before/after tasks (a uniform task runner) are not part of the seam yet.
