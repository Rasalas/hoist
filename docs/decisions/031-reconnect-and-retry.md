# 031. Reconnect and retry during a run

**Status:** Accepted. Extended by [053](053-network-failures-and-verify-speed.md): reads retry every transient network error with backoff, the engine finds the reconnecting client behind the app's wrapper, and failures are explained.

## Context

Shared hosts drop sessions: idle timeouts, connection limits, a flaky line. Before this, a lost connection anywhere in a run ended it: in phase 1 the run was thrown away (the site unchanged, but the whole upload lost), in phase 2 hoist tried to restore over the dead connection and usually ended `inconsistent` (exit 4). Only browse redialled, and only for reads.

## Decision

- Every connection a command opens is wrapped in `remote.Reconnecting`: `List`, `Stat` and `Download` redial once when the session is gone and nothing was read yet. Writes are never repeated by the wrapper; the engine decides which writes are safe to repeat and redials through `remote.Redialer`. Redialling reuses the target's dialer, so secrets resolved at the start are not asked for again.
- Phase 1 repeats an upload that lost its connection: it waits (2 s, 5 s, 10 s), redials and uploads the file again from the start, reopening the local file. Temp names are not live, so repeating is safe. After the last attempt the run stops as before (`unchanged`); if the temp files cannot be removed over the dead connection, hoist redials once to remove them and otherwise says `hoist clean` removes them.
- Phase 2 never repeats a step blindly. After a lost connection it redials (with the same waits) and checks where the step stands:
  - a rename: the temp file still there means the rename did not run, so it runs once more; the temp file gone and the target holding exactly the uploaded content (sha256) means it did; anything else fails the step;
  - a delete: the file gone means it ran; still there means it runs once more;
  - the deploy marker: written through a temp name, so it is written again;
  - a direct upload (`use_temp_file = false`) is not repeated; the step fails.
  A failed step goes to the restore path of ADR 011, which now runs over the new session instead of the dead one. If redialling fails, the restore fails too and the result is `inconsistent` as before.
- Each recovery adds a warning to the result, so the run says what happened.

## Consequences

A dropped session costs a few seconds instead of a whole run, and phase 2 losses end `restored` or complete instead of `inconsistent`. A run that keeps losing its connection takes up to about 17 seconds longer per file before it gives up. The engine's tests inject lost connections (`deploy/retry_test.go`) and the integration suite kills server sessions mid-upload and mid-rename on every Docker server.
