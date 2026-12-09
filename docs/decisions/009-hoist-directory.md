# 009. Project files live in .hoist/

**Status:** Accepted

## Context

Stage 2 adds per-developer overrides and local deploy backups next to the committed config. Three loose files in the project root (`hoist.toml`, an override file, a backup folder) clutter it and each needs its own ignore rule. DESIGN.md already sketched a `.hoist` name.

## Decision

`.hoist/config.toml` replaces `hoist.toml`. hoist does not read `hoist.toml` any more; there were no users to migrate. `.hoist/config.local.toml` is merged over it: tables merge key by key, arrays and values replace. It is read only together with `.hoist/config.toml`, never next to sftp.json. `.hoist/backups/` holds deploy backups. `hoist init` adds the local file and the backups folder to `.gitignore`, and `backups/` also gets its own `.gitignore` with `*`. `.hoist/` is a built-in ignore rule, so it is never uploaded, and the server-side `.hoist/` folder (deploy marker) is skipped by `verify --extra`.

## Consequences

One folder to commit, one to ignore partly. Old `hoist.toml` files are not found; hoist reports a missing config. Override errors name the merged source ("config.toml + config.local.toml") because the merged result is decoded once.
