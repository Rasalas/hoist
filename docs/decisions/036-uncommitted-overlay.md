# 036. Recorded overlay of uncommitted uploads

**Status:** Accepted

## Context

`push -u`, explicit paths and range pushes over a dirty working tree upload content that is in no commit. The deploy marker only said `uncommitted: true`. A file that is not in git (a test script, a server-only config) stayed on the server unseen, and a tracked file uploaded with experimental edits kept them after the next normal push, because git did not change it in the range. The server silently differed from the commit the marker named. Owner decision 6 (filephase targets, 2026-12-10).

## Decision

- The marker records the overlay: `overlay` lists the paths, relative to the live root (the remote root on filephase targets), whose server content is in no commit, and `overlay_files` the SHA-256 and size hoist uploaded to each. `uncommitted` stays and is set while the overlay is not empty (and kept on markers from before this ADR that have no list).
- After every run that writes the marker, `deploy.Overlay.Next` computes the overlay from the previous one: a path the run uploaded, or found identical, is recorded when its content differs from HEAD (or HEAD does not have it) and dropped otherwise; a deleted path is dropped; every other path keeps its entry. Include files are left to the include manifest (ADR 029). A complete push writes HEAD with the overlay. A run that does not deploy the whole range (explicit paths, deselected files) rewrites the previous marker with the new overlay when that changed and keeps its commit, time and user. Without a previous marker nothing is recorded.
- The next push (ranges and `--all`, not explicit-path pushes) adds the recorded paths the plan does not cover (`Item.Overlay`):
  - a path tracked at HEAD is uploaded from git: the committed blob, written to a private temp folder when the working tree differs. With `-u` the working-tree file is uploaded instead. Selected by default; risky rules (ADR 033) apply.
  - a path not in git at HEAD becomes a delete under the note "uploaded uncommitted, not in git". It starts deselected even with `--delete`; `d` and folder toggles in the review leave it alone, only space on its own row selects it. The gate drops such deletes unless the confirmation is interactive.
  - a recorded path missing on the server is not offered and drops from the overlay.
  - Recorded paths that the ignore rules now exclude are listed as skipped and kept.
- A person who confirms a run without selecting such a delete leaves the file on the server on purpose: the path drops from the overlay and is not offered again. With only those rows left, confirming nothing ("Leave 2 files not in git on NAME and stop offering them?") writes just the marker, through the gate, with a backup that `hoist rollback` undoes. A cancelled or failed run changes nothing.
- `--yes` and `--apply` keep those paths in the overlay. Nobody looked at them, and dropping them would recreate the problem this ADR solves. They are offered on every push until a person reviews one.
- The drift check expects an overlay path to hold what hoist uploaded (`overlay_files`), not the base commit's content. Paths without a recorded file are not checked.
- When nothing runs but the inspection shows overlay paths that already hold the committed version or are gone, push records that in the marker without asking, as it records include files (`deploy.AuthorizeMeta`).
- `status` shows `deployed <commit> + N uncommitted files: a, b` (three names, then "and N more") on the target card and lists the overlay rows in its plan. `--json` gains `overlay` (rows with `"overlay": true`) and the marker's `overlay` and `overlay_files`.
- The overlay logic lives in `deploy.Overlay` and the marker fields in `meta`, so release targets can record the overlaid paths of a `-wip` release the same way (owner decision 4).

## Consequences

The server never differs from the marker's commit without the marker saying where. A push after `-u` takes more than the range: it restores committed versions and asks about files not in git, once. CI runs keep listing such files until someone reviews a push in a terminal. `hoist verify` reads the marker too: a file that differs from the commit but holds what `overlay_files` records is listed as "uploaded uncommitted, recorded" (JSON `overlay`, status `overlay`) and is not a mismatch; content that matches neither stays a mismatch. Old hoist versions ignore `overlay_files` and rewrite the marker without the overlay.
