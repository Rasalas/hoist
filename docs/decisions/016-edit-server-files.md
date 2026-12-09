# 016. Editing a single server file

**Status:** Accepted

## Context

Some server files are not in git or differ per server: `.htaccess`, `wp-config.php`, a `.user.ini`. Without SSH, people open them through an FTP client or VS Code's SFTP extension, change them and save, with no backup and no check whether someone else changed the file meanwhile. hoist already has the pieces for a safe change (Inspect backs up and checks, Execute uploads to a temp name and renames).

## Decision

`hoist edit <remote-path>` downloads one file, opens it in the user's editor and uploads the result through `Inspect` and `Execute`:

- Paths are relative to the remote root unless they start with `/`. Files outside the root are allowed; the manifest records their absolute path, which `remote.Join` keeps as it is.
- Refused with exit 2: directories, files that do not exist (no `--new` yet), files below `.hoist/`, files above `--max-size` (5 MiB), and binary files (a NUL byte in the first 8 KiB). Ignore rules do not apply; editing an ignored file is the common case.
- The file goes to a private `os.MkdirTemp` folder (`hoist-edit-*`, 0700, file 0600) under its own name, so the editor picks the right syntax. The folder is removed on every exit path, including ctrl+c, SIGTERM, SIGHUP and editor failures. The only exception is drift, below.
- Editor: `$VISUAL`, `$EDITOR`, `code --wait` when VS Code is on PATH, else `vi`, split like a shell would split it. hoist needs a terminal (exit 2 otherwise) and has no `--json` mode.
- Unchanged content ends with "No changes", exit 0. Otherwise hoist shows a unified diff and uses push's confirmation gate. In the TUI the diff sits below the single upload row, and `e` reopens the editor with the edited copy. Plain mode asks `[u]pload, [e]dit again or [q]uit`.
- The base for the drift check is the content hoist downloaded before the editor opened. Inspect downloads the file again right before the upload; if it changed, nothing is uploaded, hoist exits 3, shows how the server copy differs from the version that was edited, and keeps the edited copy in the temp folder. If the server already has the edited content, nothing is uploaded.
- The backup manifest has kind `edit`. The deploy marker does not move, but the manifest stores it, so `hoist rollback` treats an edit like a push. It refuses when a later deploy changed the marker, and `hoist rollback` without an id picks the newest edit or push.
- If the file maps to a git-tracked file below the local root, hoist warns that a push of it will report drift. After the upload it offers to write the new content into the working tree (default no).
- `hoist browse` runs the same flow with `e`: the TUI is suspended (`tea.Exec`), the plain flow runs in the terminal, and the browser comes back with the entry reloaded.

## Consequences

Server-only edits are backed up and undoable like pushes. The temp copy and editor caches (swap files, VS Code's local history) are outside hoist's control. The README tells VS Code users to exclude `hoist-edit-*` from local history.

Creating new files and editing several files at once are left out.
