# 026. Runtime injection and one confirmation path for every audience

**Status:** Accepted; the output part is superseded by [028](028-use-cases-and-presenters.md)

## Context

Commands read flags, the terminal state, the `--json` writer, the dialer, the clock and the prompts from package variables, and each command branched on them: inline review, y/N prompt, `--json`, CI. Tests had to reset every variable and could not run in parallel; one command could read another's flags.

## Decision

- An `app.Runtime` carries what a run takes from its process: output streams, working directory, environment, whether stdin and stdout are terminals, the dialer, the clock and the prompts. `cmd.Execute` builds it from the process; tests build one per test.
- `newRootCmd(rt)` builds the command tree for each run. Every command is a constructor (`newPushCmd(c *cli)`) with its own option struct; the per-run `cli` holds the runtime, the global flags, the audience and the `--json` writer. Paths on the command line resolve against `Runtime.Dir`.
- `app.Confirm` decides how a prepared run gets its approval: `--yes` skips asking, otherwise the run's `Interactor` reviews (inline TUI) or asks (y/N prompt), and with `Nobody` (no terminal, `--json`) the gate refuses unless a saved plan confirmed the run. cmd picks the Interactor once per run; a `Reporter` shows forced drift and kept leftovers.
- `app.PlanStore` owns `.hoist/plans` with the runtime's clock.

Output still goes through `internal/term` and the screen in cmd. Moving plain, JSON and inline rendering into a presenter package and removing `internal/term` is the next stage, as is moving push, rollback and restore orchestration into `app`.

## Consequences

Commands no longer share flags, and adding an audience means a new Interactor, not a new branch in each command. cmd tests get a fresh command tree and runtime per run. They still cannot run in parallel while `internal/term` and the theme's color profile are global; the app and gate tests already do.
