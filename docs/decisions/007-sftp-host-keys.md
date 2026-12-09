# 007. SFTP host keys: known_hosts with trust on first use

**Status:** Accepted

## Context

The VS Code extension does not verify host keys. hoist talks to production servers with passwords, so a man-in-the-middle would capture them.

## Decision

hoist verifies against `~/.ssh/known_hosts` and its own `~/.config/hoist/known_hosts`. Unknown keys are shown with their SHA-256 fingerprint and saved only after confirmation (`--trust-host-key` for scripts). A changed key is always a hard error with the file and line to fix. `HOIST_KNOWN_HOSTS` replaces both files (used by tests).

## Consequences

First connections ask one extra question. hoist never writes to `~/.ssh/known_hosts`.
