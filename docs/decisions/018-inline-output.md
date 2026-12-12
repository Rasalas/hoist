# 018. Inline output instead of a full-screen TUI

**Status:** Accepted. Since ADR 056 the confirmation draws the plan card itself.

## Context

push, edit, browse and backup ran full-screen Bubble Tea programs on the alternate screen. When they ended, the terminal showed nothing of what had happened: not the plan, not what was chosen, not the backup id needed to undo it. Every command also had two implementations (TUI and plain lines) that drifted apart.

## Decision

No command uses the alternate screen. Every command prints its header, target card, plan and result as ordinary lines into scrollback. Only the part that waits for the user or shows progress is redrawn in place at the bottom, and its final state stays on screen:

- `tui.Live` redraws a few lines for spinners and progress (cursor hidden, echo off while it runs).
- `tui.RunReview` (confirmation) and `tui.RunPicker` (remote folders and files) are small inline Bubble Tea programs, one per question.
- Cards, plans, diffs and buttons are plain functions in `internal/ui/view` that return strings, used the same way in a terminal, with `NO_COLOR` and in plain output.

The design is in DESIGN.md. Golden files in `internal/ui/tui/testdata/golden` hold every screen state in light, dark, NO_COLOR and plain at 80 and 120 columns; the test fails when a line is wider than its terminal. `scripts/gallery.sh` renders them to PNGs for review.

## Consequences

After any command the terminal holds a full record, and copy-paste works on it. Plain and interactive output share their layout and most of their code. The remote browser loses its preview pane: it is a navigator that downloads and opens files in `hoist edit`. Inline programs must keep their height below the terminal's, so long lists scroll inside a fixed-height region.
