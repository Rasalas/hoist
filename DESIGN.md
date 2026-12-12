# hoist — Terminal Design

How hoist looks and behaves in a terminal. The code that implements it lives in
`internal/ui/theme` (colors, glyphs, styles), `internal/ui/view` (cards, plans,
diffs and buttons as strings) and `internal/ui/tui` (the few live parts).
Decisions behind it: ADR 018 (inline output), ADR 019 (confirmation and
plan/apply), ADR 020 (remote folder picker), ADR 056 (the review is the plan
card).

The golden files in `internal/ui/tui/testdata/golden` show every screen state in
four variants (light, dark, NO_COLOR, plain) at 80 and 120 columns. They are the
reference for this document; the examples below are copied from them.

---

## 1. Principles

1. **Output stays in scrollback.** No alternate screen, ever. A command prints
   its header, the target, the plan and the result as normal lines. Only the
   part that waits for the user (or shows progress) is redrawn in place, at the
   bottom. A plan is on screen once: the card is the list a person selects in,
   and the same card stays behind with the decision (ADR 056). After a push the
   terminal holds a complete record: what was planned, what was chosen, what
   happened.
2. **The target comes first.** Every command that talks to a server prints the
   target card before anything else: environment badge, name, URL, config
   file, login and deploy marker. LIVE is red; staging and dev are orange.
3. **The plan reads like a diff.** `+`, `~`, `−`; muted folder, bright file
   name; added and removed line counts in two right-aligned columns.
4. **Confirming takes one key.** Focus starts on the primary button; enter
   runs it, esc cancels. Nobody types a host name. Keys typed before the
   question appeared are thrown away, so a stray enter cannot confirm.
5. **Every line fits.** Lines never exceed the terminal width. Long paths are
   cut in the middle of the folder part, notes wrap at word or part
   boundaries. The golden test fails when a line is wider than its width.
6. **Plain parity.** Piped output, `--plain`, `TERM=dumb` and `NO_COLOR` keep
   the same structure with ASCII glyphs (plain) or without colors (NO_COLOR),
   and the same safety rules: no terminal means no confirmation, so LIVE needs
   `--plan` and `--apply`.

---

## 2. Visual language

### 2.1 Colors

Defined once in `internal/ui/theme/palette.go` as light/dark pairs.
`HOIST_COLOR_SCHEME=light|dark` forces a pair, otherwise Lip Gloss picks by
the terminal background. Body text never sets a background, except on the row
under the cursor.

| Token | Light | Dark | Used for |
| :--- | :--- | :--- | :--- |
| `Primary` | `#0369A1` | `#38BDF8` | the `hoist` pill, plan card bar, focused button, folders, cursor, spinner |
| `OnPrimary` | `#FFFFFF` | `#082F49` | text on `Primary` |
| `Accent` | `#C2410C` | `#FB923C` | STAGING/DEV badge and target bar |
| `OnAccent` | `#FFFFFF` | `#1C1917` | text on `Accent` |
| `Danger` | `#B91C1C` | `#F87171` | LIVE badge and target bar, failures, removed lines, `−` |
| `OnDanger` | `#FFFFFF` | `#1F0A0A` | text on `Danger` |
| `Success` | `#047857` | `#34D399` | added lines, `+`, done cards, `✓` |
| `Warning` | `#B45309` | `#FBBF24` | `~`, drift, notices, `!` |
| `Info` | `#1D4ED8` | `#60A5FA` | renames |
| `Text` | `#18181B` | `#E6E9EF` | titles and file names |
| `Muted` | `#52525B` | `#8B93A7` | folders of paths, metadata, hints |
| `Subtle` | `#8A8A93` | `#5B6273` | separators, disabled rows and buttons |
| `Raised` / `OnRaised` | `#E4E4E7` / `#18181B` | `#2A2F3A` / `#E6E9EF` | unfocused buttons |
| `RowBg` | `#E9EEF4` | `#141A24` | background of the row under the cursor (256 colors and up) |
| `AddBg` / `DelBg` | `#DCFCE7` / `#FEE2E2` | `#0F2A1E` / `#2E1215` | backgrounds of diff lines |

The primary button is always `Primary`, also on LIVE targets. Red means "this
is the live server" or "this failed", never "press here".

**NO_COLOR** (present, even empty): no colors at all. Fills become reverse
video, folders are underlined, muted text is faint. **Plain** (`--plain`,
output not a terminal): no escape codes at all and ASCII glyphs.

### 2.2 Text and paths

| Role | Style |
| :--- | :--- |
| `hoist` | `Primary` pill; plain: `hoist` |
| command, titles, questions | bold `Text` |
| path folder / file name | `Muted` / `Text` (`public/css/` `app.css`) |
| counts and sizes | right-aligned columns: `+12`, `−3`, `17.8 KB` |
| key hints | key bold, description italic, both `Muted` |
| rows not taking part | `Subtle`, faint |

Sizes use `format.Size` (`900 B`, `17.8 KB`, `2.4 MB`), durations
`format.Duration` (`0.4s`, `2m10s`).

### 2.3 Cards

A card is a block with a thick left bar (`┃`, plain `|`) in a semantic color
and one space of padding. No boxes, no horizontal rules.

| Card | Bar | Content |
| :--- | :--- | :--- |
| target | `Danger` (LIVE) / `Accent` | badge, name, URL, config file; login and transport; deploy marker; warnings |
| plan | `Primary` | title and meta line, blank line, rows, notes |
| done | `Success` | result title, details, backup id |
| failure | `Danger` | bold red title, what happened, what to do |
| notice | `Warning` | something to know that did not stop the run |

Blocks are separated by one blank line. The interactive part has no bar; it is
indented two columns.

### 2.4 Glyphs

| Meaning | Unicode | ASCII |
| :--- | :--- | :--- |
| added / modified / removed / renamed | `+` `~` `−` `→` | `+` `~` `-` `>` |
| cursor | `›` | `>` |
| selected / not selected / partly (folders) | `✓` `·` `–` | `x` ` ` `-` |
| ok / failed / warning / info | `✓` `✗` `!` `·` | `ok` `x` `!` `-` |
| folder closed / open | `▸` `▾` | `>` `v` |
| separator | `·` | `\|` |
| card bar | `┃` | `\|` |
| progress | `█` `░` | `#` `-` |
| spinner | MiniDot braille | `\|/-` |
| up / down | `↑` `↓` | `^` `v` |

`HOIST_ASCII=1` or a non-UTF-8 locale switches to ASCII in a terminal too.

---

## 3. Anatomy of a command

```text
 hoist  push   acme-shop · production                                  header

┃  LIVE   production  ftps://deploy@acme-shop.invalid:21/httpdocs     target card
┃ ✓ signed in with Keychain · FTPS
┃ deployed 3f9c2a1 · 2026-12-08 09:14 UTC by alex from main

┃ Plan  3f9c2a1..8e41b07 · 4 commits · 6 files · 53.0 KB             live part:
┃                                                                     plan card
┃  ✓ ~ app/Http/Controllers/CheckoutController.php      +12   −3
┃  ✓ + app/Services/Payment/InvoiceExport.php          +184    0
┃  ✓ ~ public/css/app.css                               +27   −2
┃  ✓ ~ resources/views/checkout/summary.blade.php        +4   −4
┃  ✓ ~ routes/web.php                                    +1    0
┃  ✓ + vendor/acme/pay/src/Client.php               17.8 KB
┃
┃  · − public/js/legacy-checkout.js                       0  −40
┃      stays on the server unless deletes are armed (d, or --delete)

  Upload 6 files to production?  LIVE · 53.0 KB                       question
   › Upload      Cancel
  enter upload · ←→ buttons · ↑ files · esc cancel · d deletes
```

1. **Header**: `hoist` pill, command, then muted context (project folder and
   target). Printed before connecting.
2. **Spinner line** while connecting, reading the marker and checking the
   server (`⠹ Checking the server  12 of 40`). It is erased when the target
   card is printed. Password and host key questions pause it.
3. **Target card** (above).
4. **Plan card** (§4). When a person is asked, the live part draws it with a
   cursor column and checkboxes; otherwise it is printed without them.
5. **Question**, buttons and hint (§5), below the card. When the review ends,
   all of it is erased and the card is printed as the record: final selection,
   `23 of 24 files` in the meta line, no cursor.
6. **Progress** (live, erased when done):

   ```text
   ⠹ Uploading to temp names  3 of 6 · public/css/app.css
     ████████░░░░░░░░░░░░░░░░░░░░░░░░░░  13.2 KB of 53.0 KB · 4.4 KB/s · 9.0s left
     ctrl+c stop (before the swap nothing changes)
   ```

7. **Result card**:

   ```text
   ┃ Done · 6 uploaded (53.0 KB) in 2.4s
   ┃ ✓ deploy marker updated
   ┃ backup 20261210T091500Z-production · undo with hoist rollback
   ┃ 20261210T091500Z-production
   ```

   Failures say what state the server is in: unchanged, restored from the
   backup, or mixed (with the rollback command to run).

Cancelling leaves `Aborted; nothing changed.` (stderr) and exit 130. A closed
terminal (SIGHUP, or EOF/EIO while reading keys) and SIGTERM cancel the same
way, with exit 129 and 143.

---

## 4. The plan

- **Rows**: symbol, path (muted folder, bright name), then two columns: `+N`
  (green) and `−N` (red), right-aligned over all rows. Line counts compare the
  server copy (from the backup taken during the check) with the local file;
  offline commands compare the base commit. Files over 4 MB, binary files and
  include-pattern files show their size in the first column instead.
- **Renames**: `→ old/path → new/name`.
- **Deletes** follow the uploads after a blank line. Until deletes are armed
  (`d`, or `--delete`) they are muted and a note says they stay on the server.
  The delete of a case-only rename is on from the start and says so in muted
  text: `− Foo.php (old case of foo.php)`.
- **Risky files** get a warning-colored line below the row
  (`! risky: matches *.sql`, `! risky files below` on a folder) and a note
  under the plan. On LIVE they start deselected; `r` toggles them.
- **Many deletes** (ADR 047): when the deletes that will run pass the target's
  limit, a warning note counts them with the share of the target's files and
  the top folders (`! 63 deletes: 30 % of the 204 files, unusually many ·
  app/ 41, resources/ 22`), and a muted note asks whether the base is on the
  wrong branch or commit and says how to confirm them.
- **Drift**: a file that changed on the server since the base gets a warning
  line below it (`! changed on the server since 3f9c2a1`).
- **Conflict markers** (ADR 058): an upload with an unresolved conflict gets a
  failure-colored line below it (`! unresolved conflict markers, line 12`; a
  closed folder says `! unresolved conflict markers below`). It replaces the
  merged note below: nothing is merged yet.
- **Merged with the server**: an upload that `hoist pull` (or `p` in the
  review) merged with the server's change shows `(merged with the server)` in
  muted text after the path; below a row that `p` merged, a muted line reads
  `merged with the server's change; enter shows what came from the server`.
  After `hoist pull --ours` the row shows `(replaces the server's change)`.
- **Up to 20 rows** (the budget): every file with its full path, uploads, then
  deletes. No folder rows.
- **More rows in the review: a tree.** Folders first, then files. An open
  folder keeps its row with `▾`; its contents are indented by two and named
  relative to it. A chain of folders without files is one row
  (`vendor/acme/pay/src/Gateway/`), and a folder that holds one file is none,
  the file says `invoices/layout.md`. A folder row counts and sums what is
  selected below it (`16 of 17 files`). In a tree with both, `Deletes on the
  server` stands above the deletes.

  ```text
  ┃  ✓ ▸ docker/  8 files          0  −168
  ┃› – ▾ docs/  16 of 17 files     0  −208
  ┃  ✓   ▸ hosting/  3 files       0   −33
  ┃  –   ▸ todo/  5 of 6 files     0   −75
  ┃  ✓   − coupons.md              0    −7
  ┃  ✓   − invoices/layout.md      0    −7
  ┃  ✓ ▸ scripts/  7 files         0  −133
  ┃  ✓ − Dockerfile                0    −7
  ```

  hoist opens folders itself while the rows fit the budget: cheapest first,
  folders of the same size next to each other together or not at all.
- **More rows on a printed card** (no review): rows collapse by folder as
  before, `vendor/acme/pay/src/Gateway/  40 files  160 KB` rather than
  `vendor/`, and an expanded folder has no row of its own.
- **The record** of a review shows the folders as they were left. Below a
  closed folder that is partly selected it lists what was left out, or what
  was selected if that is less, up to ten rows.
- **Empty plan**: the card says why, e.g. `Nothing to hoist: no changes in
  origin/main..HEAD`.
- **Release plan** (ADR 039): title `Release` with the new release id; the
  rows compare HEAD with the live release, deletes included and never muted.
  Below the rows, one line per step with aligned muted labels: `Shared`,
  `Build`, `Before`, `After` (`After rollback` on a rollback), items joined by
  `·`. A destructive task is warning-colored with `! mutates database`.
  Filephase targets with tasks show `Before`/`After` the same way.

---

## 5. Confirmation

The plan card with the question, buttons and hint below it. It starts when the
plan is complete and drops every key that arrived before (input is flushed, and
keys in the first 150 ms are ignored).

| Key | Buttons focused | List focused |
| :--- | :--- | :--- |
| enter | run the focused button | open or close the folder; show or hide the diff of a file |
| space | run the focused button | select or deselect the row (folder: all files below) |
| y | run (primary) | — |
| esc | cancel | close the diff, then clear the filter, then back to the buttons |
| n q | cancel | — |
| → l | next button | open the folder |
| ← h | previous button | on a row in a folder: go to the folder; on an open folder: close it |
| tab | next button | — |
| ↑ k | into the list (last row) | up |
| ↓ j | — | down; past the last row back to the buttons |
| home | into the list (first row) | first row (also g) |
| end | — | last row (also G) |
| pgup pgdn | scroll the card | a page up or down |
| / | — | filter by path; enter keeps it, esc clears |
| d | arm or disarm deletes | same |
| r | select or deselect risky files (when there are any) | same |
| m | confirm unusually many deletes (when there are) | same |
| p | — | on a drifted upload: merge the server's change into the local file (push, filephase) |
| x | remove leftover temp files first (when there are any) | same |
| v | open or close every folder | same |
| alt key (`e`) | the alt button, e.g. "Edit again" in hoist edit | — |
| ctrl+c | abort (130) | abort |

- **The cursor** stays on the row a person chose, whatever opens, closes, gets
  filtered, arrives or resizes around it. If the row disappears, the cursor
  waits on the folder that hides it or on the next match and returns with the
  row. The row has a background as wide as the columns.
- **Hints** name the keys for the row under the cursor first: `enter open`,
  `enter close` or `enter diff`, `space select` or `deselect all`, `p pull`,
  `← to docs/`. A narrow terminal cuts the general ones at the end.
- **Scrolling**: the card is as tall as its content, at most the terminal
  minus one row. When it does not fit, the rows scroll and a line counts them
  (`3–8 of 19 lines`). Title, notes, release steps, question, buttons and hint
  stay. Steps and notes scroll with the rows when fewer than five rows would
  be left. While a folder's own row is scrolled away, the line under the title
  names it (`▾ app/Models/`).
- **Nothing to select** (`hoist edit`, `mark`, `unlock`, tasks): no cursor and
  no checkboxes, ↑ ↓ scroll the card.
- The question counts what is selected: `Upload 6 files to production?` with
  `LIVE · 53.0 KB` after it, or on its own line when it does not fit.
- **Blocked**: when a selected file changed on the server (and `--force` is
  not set) or nothing is selected, the primary button is disabled, focus moves
  to Cancel and the line says why (`1 selected file changed on the server —
  deselect, p on a row merges the server's change, or re-run with --force`;
  without `p`: `deselect, or re-run with --force`).
- **Conflict markers** block the same way and come before drift (`1 selected
  file has unresolved conflict markers`, then `resolve them and push again,
  deselect, or re-run with --allow-conflict-markers`). No key overrides them.
  In `hoist edit` the line names `e`, which opens the editor again.
- **Many deletes**: when the selected deletes pass the target's limit, the
  primary button is disabled the same way and the warning line repeats the
  count (`63 deletes: 30 % of the 204 files, unusually many — m confirms the
  deletes, d leaves them out`); the card's note asks whether the base is right.
  `m` is the extra step, like `r` for risky files: it confirms the deletes,
  moves focus to the primary button, and the question's meta adds
  `unusually many deletes confirmed`; `m` again takes it back. The hint lists
  `m many deletes` right after `esc cancel`, so a narrow bar keeps it. A line
  prompt asks `Delete 63 files (30 % of 204)? That is unusually many [y/N]`
  before its usual question. `--yes`, `--plan` and `--apply` need
  `--allow-mass-delete`; `--force` does not replace it.
- **p (pull)**: on a drifted upload row, `p` runs `hoist pull` for that file
  with the server copy the check backed up; a muted `merging with the server…`
  line shows meanwhile. A clean merge replaces the row (no drift, merged note,
  new counts) and `enter` shows the diff from the previous local file to the
  merge. A file that cannot be merged (binary, minified) keeps its drift and
  gets a warning line saying why. A conflict ends the review: nothing runs,
  the file holds the conflict markers, and the result card says to resolve
  them and push again, or to take one side (exit 3). When the review closes, a
  line below the card (`✓ Merged the server's change into <file> (in the
  working tree)`) says what `p` did, whether the run goes ahead or is cancelled. The hint lists `p pull`
  on a drifted row. Release targets and runs without a person (`--yes`, `--apply`, CI,
  agents) offer no `p`.
- Without a terminal for the live part but with a terminal on stdin, a line
  prompt `Upload 6 files to production? [y/N]` asks instead.
- Without any terminal nothing is asked: staging and dev need `--yes`, LIVE
  needs `--plan` and `--apply <id>` (ADR 019). `--yes` never confirms LIVE.
- **Whole release**: a release runs as one; there are no checkboxes, space, `d`
  and `r` do nothing and their hints are gone (`m` still confirms many deletes), ↑ still browses the rows and their diffs. The question
  names the release: `Deploy release 20261210T091500Z-8e41b07 to production?`.

### Tasks

While a task runs, the live part shows a spinner, `[i/n] name`, the elapsed
time once past a second, its last five lines muted and indented, and
`ctrl+c stop the task`. A finished task collapses into scrollback:
`✓ laravel:migrate  1.3s`; a failure prints `✗ name  error  2.1s` in the
failure color followed by its last 30 lines; `! name` for a failed
`on_failure = "warn"` task; `· name skipped` for tasks after a failure.
Release stages show their title and the release id while they run
(`Uploading the release  <id> · 3.2 MB packed`). hoist's own steps of a
release collapse into scrollback between the tasks, in the order they ran,
with their text muted so the tasks stand out:

```text
✓ composer:install  4.6s
✓ Uploaded 6 changed files (53.0 KB), copied 406 from the live release  1.2s
✓ Linked shared .env · storage/  0.1s
✓ laravel:migrate  1.3s
✓ Switched current to 20261210T091500Z-8e41b07  0.1s
✓ laravel:optimize  0.9s
✓ Removed 1 old release: 20261201T080000Z-1a2b3c4  0.3s
```

Plain output prints the same lines indented below each stage title; `--json`
lists them as `steps`. The result card names the release (`Release <id> is
live in 24.1s`) and `undo with hoist rollback <previous>`.

---

## 6. Remote folder picker

Used by `hoist init` (choose `remote_root`), `hoist edit` without a path
(choose a file) and `hoist browse`.

```text
  Choose the remote folder that matches this project
  /var/www
› ./  (this folder)
  acme-shop/             2026-12-08 09:14
  html/                  2026-12-08 10:14
  staging/               2026-12-08 11:14
  enter open · space select · ← up · / filter · n new folder · esc cancel
```

| Key | Action |
| :--- | :--- |
| ↑ ↓ pgup pgdn home end | move |
| enter → l | open the folder; on a file in file mode, pick it |
| ← backspace h | parent folder, cursor on the folder you came from |
| space s | pick the folder under the cursor (`./` is the current one) |
| / | filter this folder |
| n | new folder: name, then Create / Cancel; created through the deploy engine and backed up, so `hoist rollback` removes it while it is empty |
| g | (browse) download to a path you confirm |
| e | (browse) edit the file with `hoist edit` |
| R | reload |
| esc q | cancel (browse: quit) |

Folders first, then files, each sorted by name; sizes right-aligned, dates in
local time. Symlinks (release targets: `current`, shared links) end in a muted
`→ target`. Results of `n`, `g` and `e` stay above the final line
(`✓ Created /var/www/shop · hoist rollback … removes it while empty`, then
`Selected /var/www/shop`).

### Menu

`hoist demo` asks with a menu: one list, plain words on the left, the command
they run on the right in `Muted`.

```text
  What next?

› See what git and the server say now  hoist status
  Undo it                              hoist rollback
  Compare every file on the server     hoist verify
  Look around on the server            hoist browse

  Open a shell here
  Back to the list
  Leave

  compares git with the commit on the server
  enter run · ↑↓ choose · esc back to the list
```

↑ ↓ pgup pgdn home end move, enter chooses, esc and q go one step back and the
hint says where. The line above the hint belongs to the row under the cursor.
Groups have a heading in `Muted` and a blank line above it. A short terminal
first loses the blank lines, then the list scrolls and a line counts
`n–m of N lines`. After a conflict the rows above the last group are only the
ways out: `Take the server's version`, `Keep your version` and
`Resolve it in a shell`.
When both columns do not fit, the command moves to the line
below the list. The menu erases itself; the chosen command is printed as
`$ hoist push`, with its tip below.

---

## 7. Commands

| Command | Prints | Live part |
| :--- | :--- | :--- |
| push | header, target, plan, result | confirmation, progress |
| push --plan | header, target, plan, "Plan saved · id" card (with the apply command) | — |
| push --apply id | header, target, plan, result | progress |
| rollback | target, rollback plan (files and the marker change) | confirmation, progress |
| restore | target, restore plan (snapshot) | confirmation, progress |
| edit | target, edit card with the diff | Upload / Edit again / Cancel, progress |
| mark | target, verify result, mark card (marker change) | confirmation |
| verify | target, result card with each difference | spinner |
| status | target, plan (or offline plan) | spinner |
| backup | target, snapshot card | copying progress |
| clean | target, leftovers card | confirmation |
| task run | target, task card (command, destructive warning, timeout), task output, result | confirmation, task spinner |
| docroot | target, docroot card (link target, kept folder, entries no longer served), result | confirmation |
| init | questions, target, picker, "Wrote .hoist/config.toml" | picker |
| browse | target, picker | picker |
| demo | the command line, then that command's own output, its exit status when it failed | menu |

`--json` prints only the JSON document; all of the above goes away and warnings
go to stderr.

---

## 8. Plain output

Piped or `--plain`: same blocks, ASCII glyphs, no escape codes, one line per
finished file instead of progress bars:

```text
hoist push   acme-shop | production

| [LIVE]  production  ftps://deploy@acme-shop.invalid:21/httpdocs
| ok signed in with Keychain | FTPS

| 1 file changed on the server
| x index.php  changed on the server since the base
| nothing was changed; --show-diff shows the differences, --force overrides
```

Tasks print `==> [1/3] name`, their output indented four spaces, and
`    ok name  4.6s` or `    x name  exit status 1  2.1s` when they end.

Refusals go to stderr with what to run instead:

```text
x refusing to run hoist push on a LIVE target without a terminal to confirm on.
Save the plan and apply exactly that plan:
  hoist push --plan
  hoist push --apply <plan id>
```

---

## 9. Implementation

### 9.1 Packages

- `internal/ui/theme`: `Palette`, `Glyphs`, `Styles`, `Theme`, and
  `ApplyTextInput`, `ApplyPassword`, `NewSpinner` for Bubbles. Nothing else
  defines colors or glyphs.
- `internal/ui/view`: pure functions from data to strings: `Header`,
  `TargetCard`, `PlanCard`, `Message`, `DiffLines`, `Question`, `Buttons`,
  `Hint`, `ProgressBar`, `Parts` (wrapping), `Fit` (cutting).
- `internal/ui/tui`:
  - `Live`: a region of N lines redrawn in place for spinners and progress.
    It hides the cursor and turns off echo while it runs.
  - `RunReview`: the plan card a person selects in and confirms (a Bubble Tea
    program without alt screen). `review.go` has the keys and the selection,
    `list.go` the open folders, cursor and scrolling, `card.go` the drawing and
    the record.
  - `reflow`: what is erased when the terminal changes its size.
  - `RunPicker`: the remote picker.
  - `RunMenu`: a list to choose one row from, on the review's list.
  - `NewProgress`: deploy events to progress lines.
- `internal/ui/presenter`: turns the app's events into these blocks for each
  audience (inline, plain, `--json`, `--porcelain`) and runs the review and
  prompts; `internal/app/flow.go` connects plan, review and execution.

### 9.2 Styles (`theme.Styles`)

`Brand`, `Command`, `Title`, `Text`, `Muted`, `Subtle`; `BadgeLive`,
`BadgeStaging`; `CardLive`, `CardStaging`, `CardPlan`, `CardOK`, `CardFail`,
`CardWarn`; `PathDir`, `PathBase`, `Folder`; `SymAdd`, `SymMod`, `SymDel`,
`SymRename`, `NumAdd`, `NumDel`; `DiffAdd`, `DiffDel`, `DiffHunk`,
`DiffContext`; `ButtonFocus`, `ButtonIdle`, `ButtonOff`; `Cursor`, `RowFocus`,
`RowOff`; `Hint`, `HintKey`; `OK`, `Fail`, `Warn`, `Info`, `Spinner`.

### 9.3 Visual review

```bash
go test ./internal/ui/tui -run Golden -update   # rewrite the golden files
scripts/gallery.sh                              # PNGs + output/gallery/index.html (needs vhs)
scripts/gallery.sh push-                        # only screens starting with push-
```

Every screen change updates the goldens in the same commit; look at the
gallery PNGs of the changed screens before committing. Fixtures use example
data only (`*.invalid` hosts, 192.0.2.x addresses).
