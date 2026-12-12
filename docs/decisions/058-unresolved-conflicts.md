# 058. Unresolved conflict markers stop a push

**Status:** Accepted

## Context

`hoist pull` writes git's conflict markers into a file and records the server's version as seen (ADR 045). The next push then took the file for a finished merge: its row read "merged with the server", it started selected, and on LIVE one enter uploaded `<<<<<<< local` to the site. `--yes` on staging and `--plan`/`--apply` did it without anybody looking. A file committed with markers took the same way.

The way out did not work either. The conflict card advised `--theirs` or `--ours`, but a second pull answered "Nothing to pull", because the record said this server version had been pulled already.

## Decision

**What counts.** A complete conflict block as git writes it: a line starting with `<<<<<<< `, then `=======`, then a line starting with `>>>>>>> `, seven characters each at the start of a line, with an optional `|||||||` base between the first two. A Markdown heading underlined with `=======`, a single marker line or an indented example does not count. Files with a NUL byte in their first 8000 bytes are binary and not checked.

**A block like drift, not a rule like risky files.** Risky files are left out on LIVE and the push goes on without them (ADR 033), because they rarely belong on the server at all. A file with conflict markers does belong there, resolved. Leaving it out by itself would put half a change live, in CI without anyone noticing. So the push stops:

- In the review the row says `unresolved conflict markers, line 12`, the file stays selected and the primary button is off. A person deselects the file or leaves and resolves it.
- `--yes`, `--plan` and `--apply` refuse with exit 2, name every file with its first line, and say what to do. It is 2 and not 3, because the fault is in the local files and a retry helps once they are resolved; 3 says the server is not what hoist expected. The JSON result is `conflict`.
- The gate enforces it (`Spec.Conflicts`, `ConflictError`), before it looks at drift, so every way content reaches the server passes it: ranges, `-u`, explicit paths, pulled files, include files, `p` in the review, saved plans and `hoist edit`. A plan saved by an older hoist is checked when it is applied.
- Release targets check the files of the commit at the gate and what the build wrote when hoist reads the finished tree, before the first upload.

**Who gets through.** `--allow-conflict-markers` lets every file of the run through and is recorded in a saved plan. `allow_conflict_markers` in the config takes gitignore-style patterns for files that contain markers on purpose, such as a page about git. `--force` covers drift only. The review has no key for it: the choice there is between deselecting and resolving, and someone who means it can say so once on the command line or for good in the config.

**The deploy marker.** A deselected file makes the push partial, so the marker stays and the next push plans the file again. A file that is only in the pulled record is outside the range, so the marker moves as it does for other such files; the record keeps the file due, and the next push stops at it.

**What is read.** The inspection hashes each planned file anyway and the search runs on the same bytes. Only files the server does not have are read once more. Files that are identical on the server are no uploads and are not checked.

**Not checked: rollback and restore.** They put back what the server had.

**`hoist pull --theirs` and `--ours` settle a conflict.** The pulled record keeps two more fields for a conflict: `marked`, the checksum of the file with the markers as pull wrote it, and `ours`, where the backup of the local file from before the pull is.

- "Theirs" is what the server has now. "Ours" is the local file from before the pull that wrote the markers, not the file with the markers.
- Both work with and without paths. A file pull merged or a person resolved stays as it is; `hoist get` is the command that takes the server's version over it.
- The replaced file is backed up as always. When its checksum is not `marked`, someone worked on it after the conflict, and pull says where that version is.
- After `--ours` the row of the next push says `(replaces the server's change)`, not "merged with the server" (`kept` in the record).
- When the backup of "ours" is gone, or the markers come from a `git merge`, pull says so and changes nothing.
- A plain `hoist pull` on such a file reports `still has conflict markers` (exit 3) and writes nothing. Merging again would nest the markers.

`hoist status` shows the line in the file's row and names unresolved files that are only in the pulled record.

`--json` adds `conflicts` (`path`, `line`) to the documents of status and push, and `line` and `edited` to the files of pull.

## Consequences

A conflict has to be ended by a person, and each way to end it is a command or an edit. A push in CI that worked because nobody noticed committed markers now fails with exit 2. A project with documentation about git needs one config line.

The check sees what was on disk during the inspection. A file that changes between then and the upload is not searched again.

`marked` and `ours` live in the project folder like the rest of the record. A colleague who gets the file with the markers through git can resolve it by hand or take `--theirs`, but has no `--ours`.
