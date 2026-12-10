# 020. Remote folder picker; new folders go through the deploy engine

**Status:** Accepted

## Context

`hoist init` asked for `remote_root` as typed text, and `hoist edit` needed the exact remote path. Users had to know the server layout, often by opening another FTP client. Creating a missing folder needed one too.

## Decision

One inline picker (`tui.RunPicker`) serves three places: `hoist init` (choose the folder that matches the project), `hoist edit` without a path (choose a file) and `hoist browse` (navigate, `g` download, `e` edit). It lists one folder at a time, starts at the remote root (init: `/`, falling back to the login directory), and resolves a relative `remote_root` against the login directory (`remote.Home`).

`n` creates a folder after a Create / Cancel confirmation. It is a deploy run of its own: `deploy.InspectDirs` records every missing level, `Execute` creates them (`Job.Mkdirs`), and the manifest (kind `mkdir`) lists them as `created_dirs`. `hoist rollback` removes them again while they are empty and keeps any that hold files.

## Consequences

Nobody types a remote path in init or edit. Creating a folder leaves a backup entry like any other change to the server, so it shows up in `hoist rollback --list` and can be undone. Rolling back a folder that init chose as `remote_root` leaves the config pointing at a folder that no longer exists.
