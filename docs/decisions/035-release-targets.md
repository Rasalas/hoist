# 035. Release targets: layout, configuration and metadata

**Status:** Accepted (configuration and metadata; the releases strategy and tasks follow)

## Context

Hosts with SSH access allow what FTP cannot: build a complete new version next to the live one and switch to it at once, then run commands such as migrations and cache warm-ups. Stage 3 adds this as a deploy strategy (ADR 027) on the `ssh` transport (ADR 034). It lands in parts; the first part fixes the server layout, the configuration and the metadata so later parts only add behaviour.

## Decision

### Layout

```text
<remote_root>/            meta root: .hoist/ stays here (ADR 023)
  .hoist/releases/<id>.json, <id>.sha256
  releases/<id>/          immutable release
  shared/                 shared paths, linked into each release
  current -> releases/<id>
```

`config.Target` names the folders: `MetaRoot` (the remote root), `LiveRoot` (the remote root, or `<remote_root>/current` on a release target), `SharedRoot` (`<remote_root>/shared`, empty otherwise) and `WebRoot` (`LiveRoot` plus `public_dir`). plan, verify, mark, edit and doctor use them; for every existing target they all equal the remote root. doctor walks the web root and fetches the marker only when `.hoist/` lies inside it.

### Configuration

- `protocol = "ssh"`: port 22 by default; `user` optional (`~/.ssh/config`, then the local login name).
- `strategy`: `auto` resolves to `releases` on `ssh` and to `filephase` elsewhere; `releases` requires `ssh`; `filephase` over `ssh` is allowed and uploads in place.
- Release-only keys, rejected on other targets: `shared` (relative, outside `.hoist/`, no overlaps, trailing `/` for folders), `keep_releases` (default 5, at least 1), `docroot` (owner decision: a fixed web folder outside `remote_root` that hoist later converts once into a link to the web root), `transfer` (`auto`, `tar`, `rsync`; rsync refused with a password), `[targets.X.build]` (`tasks`, `cache`, `include`, `env` with literals or secret references).
- `ssh`-only keys: `php`, `composer`, `opcache_reset`, `[targets.X.tasks]` (`before_switch`, `after_switch`, `after_rollback`).
- Top-level `[tasks.<name>]`: `run`, `where` (`remote` default, `local`), `timeout` (Go duration, default 10m), `on_failure` (`fail` default, `warn` only in after hooks), `destructive`. Names with `:` are reserved for built-ins (`config.Builtins`). Build tasks must run locally. A hook may not name a task twice or an unknown one. `opcache:reset` needs `opcache_reset` or `url` (owner decision: otherwise a single-use script in the web root fetched through `url`); `doctor` needs `url`.
- Until the releases strategy and the task runner exist, a target that resolves to releases, or that has `[targets.X.tasks]`, stops every command with exit 2 ("not implemented yet") instead of deploying without them.

### Metadata

See the section added with the metadata types below.

## Consequences

Existing targets behave as before. A config written for release targets is checked completely now, so typos surface before the strategy exists. `auto` on `ssh` means a plain `protocol = "ssh"` target is a release target; in-place SSH deploys must say `strategy = "filephase"`.
