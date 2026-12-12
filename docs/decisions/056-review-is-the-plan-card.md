# 056. The review is the plan card

**Status:** Accepted. Replaces the part of ADR 018 that printed the plan card before the review, and how ADR 050 handles rows of an inline screen when the terminal's size changes.

## Context

hoist printed the plan card into the scrollback and then drew the review below it. With `↑` a second list of the same files appeared under the card, indented differently, with a title of its own and with the checkboxes the card did not have. The card above could not change any more: after a person had deselected a file, the scrollback still said "24 files".

Opening a folder in the list replaced its row with its files. Nothing on screen said which folder they came from, the key that closed it again worked only on rows inside it, and the cursor landed on a row the person had not chosen.

## Decision

**One card.** When a person will be asked, the plan card is not printed. `tui.RunReview` draws it, with a cursor column and checkboxes, and the question, buttons and hint below it. At the end, confirmed or cancelled, the review erases itself and the presenter prints the card once more with the final selection. That is the record: deselected rows are faint with an empty checkbox, the meta line reads `23 of 24 files`, and the notes are the ones for this selection. The question and buttons leave nothing behind, the result card below says what happened.

`PlanCard.Asks` tells the presenter that a review follows. Only the inline audience skips the card for it. Plain output, pipes, `--json`, `--porcelain`, line prompts, `--dry-run` and `--plan` print what they printed before.

`Review.Card` returns the plan for a selection, so counts and notes come from the use case and not from the screen.

**The list.** A plan of at most 20 rows (the budget) lists every file with its full path and has no folder rows. A larger one is a tree: folders first, an open folder keeps its row with `▾`, its contents are indented below it and named relative to it. A folder that holds one file is never a row, the file's name carries the path. hoist opens folders itself, cheapest first, until the budget is used. Neighbors of the same size open together or not at all, otherwise `de/` would be open and `fr/` closed for no visible reason.

**The cursor** stays on the row a person chose. Opening, closing, toggling, filtering, a diff that arrives and a resize never move it to an unrelated row. When its row disappears (a filter, a closed folder) it waits on the folder that hides the row, or on the next match, and goes back when the row does. `←` on a row inside a folder goes to the folder's row, `←` on an open folder closes it.

**Closed folders in the record.** A closed folder that is partly selected would hide which files were left out. The record lists the rows that differ below it, up to ten, then `… n more`.

**Height.** The frame always leaves one row of the terminal free, so drawing it never scrolls. Title, question, buttons and hint always show. The rows scroll, and notes and release steps stay below them. They scroll along with the rows only when fewer than five rows would be left.

**Resizing.** Terminals move lines into the scrollback that a program can no longer reach, so two more rules apply (`tui/reflow.go`):

- Before a narrower terminal's screen is cleared (ADR 050), hoist erases the rows that must belong to the old frame: the lines it drew, plus the rows they need at least at the new width. That is a lower bound, so it never erases other output. What is above it goes to the scrollback with the clear as before.
- A terminal that gets shorter than the frame pushes the frame's top rows up, and most terminals bring them back when it grows. hoist counts those rows and erases them when they return.

Each row is erased as a whole before it is drawn. tmux otherwise remembers how wide the row once was and wraps it at that width.

**Alternatives.**

- The alternate screen would avoid every scrollback question. ADR 018 rules it out, and the card would have to be printed afterwards anyway.
- Printing the card and drawing only checkboxes next to it needs to move the cursor into lines that may have scrolled away.
- Printing one summary line before the review and the card after it would hide the notes and steps that a person has to read before deciding.

## Consequences

What a person saw and what the terminal keeps are the same card, and it shows the decision. `v` opens or closes every folder in place. It used to print a second, complete card. With everything open, the record holds every file.

If hoist is killed (SIGKILL) during a review, no record stays. SIGHUP and SIGTERM end the review like cancel, with the record.

When the terminal becomes shorter than the frame and stays so until the decision, the rows it pushed up remain in the scrollback above the record. A window edge dragged quickly can leave a title line, because the terminal may change again while hoist redraws. No inline program can reach those lines.
