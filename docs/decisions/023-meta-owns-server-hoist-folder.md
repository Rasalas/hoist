# 023. internal/meta owns the server's .hoist/ folder

**Status:** Accepted

## Context

The deploy marker, the `.htaccess` that protects it, the temp names of the two-phase upload and the rules for skipping `.hoist/` were spread over deploy, remote, snapshot, verify and edit. Each copy differed slightly: edit refused `.hoist/` paths but not temp files, verify and snapshot skipped them by their own tests. Lock and include files are planned for the same folder.

## Decision

`internal/meta` is the only package that knows the layout. It defines the marker and its encoding, temp and move-aside names (`.NAME.hoist-ID.tmp`, `.tmp.bak`), leftover detection, and `IsReserved`, which every command uses to keep its hands off these paths. `meta.Store` reads the folder once (`ReadState` lists `.hoist/` and reads the marker) and writes through `WriteMarker`, `RemoveMarker` and `CleanLeftovers`; the marker is written through a temp name like every other file. `includes.json` and `lock.json` will be added here as further fields of `State` and methods of `Store`.

## Consequences

A rule about the server folder changes in one place. `hoist edit` now also refuses temp files of interrupted runs and points to `hoist clean`. `ReadState` lists the folder instead of statting the marker, which costs one listing on servers that have none.
