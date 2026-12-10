# 035. Release targets: layout, configuration and metadata

**Status:** Accepted (configuration and metadata; the strategy is ADR 039, tasks ADR 037, builds ADR 038)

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
- Until the releases strategy and the task runner existed, release targets and targets with tasks stopped with exit 2. ADR 039 and 040 replace that stop; ADR 044 makes the other commands handle the layout. `docroot` is converted by `hoist docroot` (ADR 041).

### Metadata

`internal/meta` owns every name below: the layout constants (`releases`, `current`, `shared`; config keeps private copies because meta's integration tests import config, and a test keeps them equal), `ReleasePath`, `StagingPath` (`releases/<id>.hoist-staging`), `CurrentPath` and `CurrentTempPath` (`.current.hoist-<run>.tmp`, an ordinary leftover name).

- Release id: `20261210T091500Z-8e41b07` (UTC creation time, short commit), `-wip` when working-tree changes were overlaid (owner decision 4). `NewReleaseID`, `IsReleaseID`, `ReleaseTime`.
- `.hoist/releases/<id>.json` is a `ReleaseRecord`: schema, id, state (`staging`, `active`, `retired`), commit, branch, `uncommitted` and `overlay` (the overlaid paths), `base` (the release a partial push copied), `previous`, created/activated time, user, hoist version, target, backup id. `Store.ReadRelease`, `WriteRelease`, `ListReleases`, `RemoveRelease`.
- `.hoist/releases/<id>.sha256` holds the sha256 of each file of the release in `sha256sum -c` format (GNU escaping for `\` and newlines), for drift checks against the live release instead of the commit alone. `FormatSums`, `ParseSums`, `Store.WriteReleaseSums`, `ReadReleaseSums`.
- The deploy marker gains `release` and `overlay`; `uncommitted` keeps its meaning. All fields are additive and left out when empty, so markers of other targets do not change.
- Staging folders count as reserved (`IsStaging`, `IsReserved`), and `FindReleaseLeftovers` lists them together with temp `current` links for `hoist clean`.

The owner's "dirty" flag is the existing `uncommitted` field, in the marker and the record alike.

## Consequences

Existing targets behave as before. A config written for release targets is checked completely now, so typos surface before the strategy exists. `auto` on `ssh` means a plain `protocol = "ssh"` target is a release target; in-place SSH deploys must say `strategy = "filephase"`.
