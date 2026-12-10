# 021. hoist mark records a deploy after a full verify

**Status:** Accepted

## Context

`--since remote` needs a deploy marker. Servers that were deployed by other means (an FTP client, the VS Code extension, a previous tool) have none, so the first hoist deploy needs `--since <ref>` or `--all`, and guessing the ref wrong silently skips files.

## Decision

`hoist mark [commit]` (default HEAD) compares every file of the commit with the server, as `hoist verify` does, and writes the deploy marker only if all of them match; a mismatch exits 3 and writes nothing. `--force` writes it anyway after confirmation and the marker says `"mark": "forced"`; a verified one says `"mark": "verified"`.

The marker write is a deploy run of kind `mark` with its own backup, so `hoist rollback` restores the previous marker. Confirmation and `--plan`/`--apply` work as for push (ADR 019).

## Consequences

A server can be brought under `--since remote` without uploading anything, and the marker is only trusted when the server really has that commit. `--force` exists for servers that are known to differ in harmless ways; `hoist status` shows such markers as "marked with --force".
