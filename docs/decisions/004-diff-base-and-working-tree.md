# 004. Merge-base as diff base, working-tree content as payload

**Status:** Accepted; the default base is now the deploy marker when one exists, see [010](010-remote-deploy-marker.md)

## Context

hoist has no record of what is deployed. It needs a sensible default for "what changed" and has to decide whether to upload committed blobs or files on disk.

## Decision

The file list is `git diff --name-status -M` between the merge-base of REF (default origin/main, origin/master, main, master) and HEAD; `--since` also goes through merge-base so a diverged branch does not show its own changes inverted. Uncommitted and untracked files join the list only with `--uncommitted`. Uploads read the file from the working tree, like the VS Code extension; when a planned file has uncommitted edits, hoist says so.

## Consequences

On main with everything pushed, the default range is empty; use `--since <tag>` or paths. Recording the last deployed commit per target would remove that gap (open point).
