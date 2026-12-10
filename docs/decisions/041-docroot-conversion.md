# 041. Converting a fixed docroot into a link

**Status:** Accepted

## Context

Release targets serve `remote_root/current/public_dir`. Many hosting panels fix the web server's folder (`~/public_html`) and cannot point it elsewhere. ADR 035 added the `docroot` key for that folder; the owner decided hoist converts it once, through the gate with a backup, into a link to the web root, and never silently.

## Decision

- A command of its own, `hoist docroot`, not a step of the first push. The conversion changes what the web server serves for the whole site, once; it gets its own plan, confirmation and backup, and a push stays a push. It needs a live release, which a separate command can simply require (exit 2 before the first push). `hoist status` says when the docroot is still a folder, a missing folder or a link elsewhere.
- The plan shows the folder, the link target, where the folder goes, and the top-level entries of the folder the live release does not have (uploads, `.well-known/`): those are no longer served. LIVE rules as for a push: terminal confirmation, `--yes` only on staging and dev, `--plan`/`--apply`, which refuses when the docroot or the live release changed.
- Execution: the link is created under a temp name next to the docroot, the folder is renamed to `<docroot>.hoist-old-<id>` and the link is renamed into its place. A folder cannot be swapped for a link atomically, so for an instant between the two renames the docroot is missing; a failed second rename moves the folder back. The link is relative when the docroot and `remote_root` are both relative to the login folder or both absolute.
- The old folder is the backup: it stays on the server, unchanged. The local backup holds a manifest (`kind = "docroot"`) naming the docroot, the link and the folder. `hoist rollback <backup id>` moves the link away, renames the folder back and removes the link. `hoist clean` never removes the folder; it lists it as kept and names `hoist docroot --remove-old`.
- **Removing the old folder** (owner decision, 2026-12-10, replacing `hoist clean --old-docroot`). `hoist docroot --remove-old [name]` deletes it for good, after which the docroot change cannot be rolled back; the plan says so and names the docroot backups it makes useless. It needs the docroot to be the link to the live release. Because nothing can undo it, it asks more than any other command:
  - **Loss check first.** Every file of the folder (hoist's own skipped) is looked up as `<public_dir>/<path>` in the live release and below `shared/`. Release files are compared by checksum on the server (`sha256sum -c` against the release's checksum list, run in the folder), by size when the server has no checksum tool or the release no list; shared files by size. Files found nowhere and files with other content are listed with counts per top folder and a few examples; any of them stop the run with exit 3 unless `--force`.
  - **People only.** No `--yes`, `--plan` or `--apply` (exit 2), and no run without a terminal (exit 2). The gate approves the removal only with an interactive confirmation.
  - **Typed confirmation.** The person types the folder's name at a line prompt; the buttons are not offered. A wrong name exits 2, an empty answer or ctrl+c 130. `--force` does not skip it.
  - Execution renames the folder to a leftover name and removes that, so a partial removal never looks like the folder rollback would move back; `hoist clean` removes a remainder. A manifest of kind `docroot-removal` records the folder; `hoist rollback` of it exits 2.
- A docroot that is already the right link is left alone (exit 0); a file or a link elsewhere is refused (exit 2).

## Consequences

No local copy of the old folder is made: it can be large (uploads), and renaming keeps it intact on the server. Removing it is the one step that cannot be undone, so it is the one that needs a person and a typed name; uploads left in it are found before they are lost. Files the site wrote into the old folder must move to shared paths before the conversion; the plan names them. After the conversion every push and release rollback changes what the docroot serves, through `current`.
