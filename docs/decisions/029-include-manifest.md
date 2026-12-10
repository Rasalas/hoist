# 029. An include manifest on the server; include files checked on every push

**Status:** Accepted. Supersedes the comparison and the opt-in of [015](015-include-files-in-range-pushes.md).

## Context

ADR 015 compared include files (`vendor/`, `dist/`) with the server by listing every include folder and downloading every file whose size had not changed. For a large `vendor/` tree that took minutes, so it was opt-in (`--with-includes`), and pushes without it left stale include files on the server with only a hint.

## Decision

- After a run that touches include files, the engine writes `.hoist/includes.json` through `internal/meta`, at the end of phase 2 before the marker: per file (path below the remote root) the SHA-256 and size of what it uploaded and the server's modification time from one listing per folder, and per folder a tree hash over its children's names and hashes. Files the inspection found identical are recorded too. Paths the run deletes are dropped. A run that touches a recorded path for another reason (rollback, restore, edit) updates its entry, so the manifest always describes what hoist last left on the server.
- The old manifest is removed before the first rename and written again only after the swap, so a run killed in phase 2 leaves no manifest rather than a wrong one. A restored run puts the old one back. A failed write is a warning; the next push falls back to comparing.
- Range pushes check include files by default, and so does `push --all`: it takes the include files out of its plan, runs them through the same check and records the manifest. With `--no-includes`, `--all` uploads them like other files (compared by content during the inspection) and still records them. With a manifest the comparison is local: local hashes come from a cache in `.hoist/cache/` (owner-only, gitignored, keyed by path, size and modification time), a folder whose tree hash equals the manifest's is skipped without listing it, and in other folders files that differ from the manifest join the run. Files that match it are trusted only if the folder's listing shows the recorded size and a time no later than recorded (plus a minute for servers that list minutes); otherwise they join the run and the inspection compares them by content.
- Include files the manifest records are drift-checked against it: if the server copy differs from what hoist uploaded, the push stops with exit 3 unless `--force`. Files it does not record are still not drift-checked.
- Recorded files that are gone locally become delete candidates, removed only when deletes are armed. Server files hoist did not upload are never proposed for deletion.
- Folders the selected include deletes leave empty are removed after the deletes, deepest first. The gate decides which (`Checked.PruneDirs`) from the inspection's listings: a folder below the remote root, above an include delete, whose listing holds nothing but selected include deletes, leftovers that `--clean` removes and folders removed the same way. A folder with any other entry, or one an upload or a new folder of the run lands in, stays, and so do the folders above it. The plan names the folders; a folder that is not empty after all (something appeared since the inspection) stays with a warning. Deletes from git never remove folders: nothing proves hoist put everything there. The backup manifest records the removed folders (`removed_dirs`), and a rollback recreates them, also those it puts no file back into.
- Without a manifest (the first push, or a damaged one, which is reported), push compares include files with the server's files as ADR 015 did (`--fast`: sizes only) and the run records the manifest. If the server already has every file, push records the manifest without asking: the run changes no site file (`deploy.AuthorizeMeta`). `--plan` never writes it.
- `--no-includes` turns the check off. `--with-includes` and `include_with_ranges` are accepted and do nothing.
- A saved plan records the manifest's hash; `--apply` refuses with exit 3 when it changed, because the manifest decides which include files are candidates.

`--json` gains `include_check` (`mode`: `manifest`, `compare` or `off`, `unchanged`, `folders_listed`, `tampered`, `manifest_error`), `includes_written`, and `"include": true` on entries of `includes` and `deletes`. `include_changes` is no longer set.

## Consequences

A second push of an unchanged `vendor/` costs one download of the manifest and local hashing of changed files only. Edits on the server inside a folder whose local files did not change are not noticed until something in that folder changes locally or a verify runs. An edit on the server within the minute after hoist's upload that keeps the size is not noticed either. The manifest grows with the number of include files (about 150 bytes each) and is downloaded on every push.
