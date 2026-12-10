# 028. Use cases report events; presenters render them

**Status:** Accepted

## Context

After ADR 026, commands still orchestrated their runs in `cmd` and drew their own output: each one built a screen, branched on `--json`, `--porcelain`, plain and inline, and wrote through `internal/term`, which held the theme, the width and the writers as globals. `--json` swapped the global writer to stderr. A new audience or a second front end (a UI, an agent) meant touching every command, and the cmd tests could not run in parallel.

## Decision

- Every command's orchestration is a use case in `internal/app` (`Push`, `Status`, `Verify`, `Mark`, `Rollback`, `Restore`, `Backup`, `Clean`, `Edit`, `Init`, `Ls`, `BrowseRemote`). It takes an options struct and returns an error whose exit code `app.ExitCode` gives (`app.ExitError`, `app.ErrCancelled`).
- A use case reports through one event stream, `app.Output.Emit`: `Header`, `Busy`/`Idle`, `Warn`, `Info`, `Pass`, `Fail`, `Line`, `Remark`, `TargetCard`, `PlanCard`, `Message`, `Diff`, `RunStart`/`RunStep`/`RunEnd`, `CopyProgress`, `Listing` and `Report`. Events carry English text and tones, never glyphs or colors; separators come from text segments the presenter joins. `Report` carries the result document (`RunReport`, `StatusReport`, `VerifyReport`, lists).
- It asks through `app.Interactor`: `Review`, `YesNo`, `Ask`, `Pick`, `Browse` and `Secrets`.
- `internal/ui/presenter` implements both per audience. `New(rt, Options)` returns the Output and Interactor of a run: inline (live region, `tui.RunReview`, `tui.RunPicker`), plain lines, `--json` (the schema 1 document on stdout, warnings and lines on stderr, cards dropped) and `--porcelain`. The JSON schema types live there. Interactors: the inline review on an interactive terminal, line prompts on another terminal, `app.Nobody` with `--json` or without one.
- `cmd` parses flags, creates the signal context, builds an `app.App` with `c.app(presenter.Options{...})`, calls the use case and maps the error to the exit status. `internal/term` is removed; each presenter owns a `theme.Theme` with its own Lip Gloss renderer.

## Consequences

Commands no longer branch per audience, and a new front end implements Output and Interactor instead of changing use cases. Output stays byte-identical, because the presenter reproduces each card from the same `internal/ui/view` functions. Nothing in a run is global, so the cmd tests run in parallel with their own environment (`Runtime.LookupEnv`) and temp folder (`Runtime.TempDir`). The event set is shaped by today's screens: a new kind of output means a new event type and a case in each presenter.
