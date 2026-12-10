# 041. Converting a fixed docroot into a link

**Status:** Accepted

## Context

Release targets serve `remote_root/current/public_dir`. Many hosting panels fix the web server's folder (`~/public_html`) and cannot point it elsewhere. ADR 035 added the `docroot` key for that folder; the owner decided hoist converts it once, through the gate with a backup, into a link to the web root, and never silently.

## Decision

- A command of its own, `hoist docroot`, not a step of the first push. The conversion changes what the web server serves for the whole site, once; it gets its own plan, confirmation and backup, and a push stays a push. It needs a live release, which a separate command can simply require (exit 2 before the first push). `hoist status` says when the docroot is still a folder, a missing folder or a link elsewhere.
- The plan shows the folder, the link target, where the folder goes, and the top-level entries of the folder the live release does not have (uploads, `.well-known/`): those are no longer served. LIVE rules as for a push: terminal confirmation, `--yes` only on staging and dev, `--plan`/`--apply`, which refuses when the docroot or the live release changed.
- Execution: the link is created under a temp name next to the docroot, the folder is renamed to `<docroot>.hoist-old-<id>` and the link is renamed into its place. A folder cannot be swapped for a link atomically, so for an instant between the two renames the docroot is missing; a failed second rename moves the folder back. The link is relative when the docroot and `remote_root` are both relative to the login folder or both absolute.
- The old folder is the backup: it stays on the server, unchanged. The local backup holds a manifest (`kind = "docroot"`) naming the docroot, the link and the folder. `hoist rollback <backup id>` moves the link away, renames the folder back and removes the link. `hoist clean` on the release target lists the folder as kept and removes it only with `--old-docroot`, a confirmed run under the LIVE rules that warns that rollback cannot put it back once removed (owner decision, 2026-12-10).
- A docroot that is already the right link is left alone (exit 0); a file or a link elsewhere is refused (exit 2).

## Consequences

No local copy of the old folder is made: it can be large (uploads), and renaming keeps it intact on the server. Files the site wrote into the old folder must move to shared paths before the conversion; the plan names them. After the conversion every push and release rollback changes what the docroot serves, through `current`.
