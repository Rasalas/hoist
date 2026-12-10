# 039. The releases strategy

**Status:** Accepted

## Context

ADR 035 fixed the layout and metadata of release targets. This records how a push and a rollback use it, and how the gate (ADR 024) handles a run that is a whole release rather than a selection of files.

## Decision

- Strategies may implement `deploy.WholeRelease`. For them the gate selects every upload and every delete (deletes are implied: files the live release has and the new one does not), skips the include manifest and never runs a marker-only job. The review shows the rows for browsing diffs but nothing toggles.
- Prepare probes the server once (`sha256sum` or `shasum -a 256`, `cp --reflink`, `tar`), reads `current` (a folder there is `CurrentDirError`, exit 2 with both ways out: a new docroot, or `strategy = "filephase"`), the live record and checksums, and checks the live files with `sha256sum -c`: a mismatch is a hot edit, downloaded into the backup and reported as drift. Missing shared files stop the run (exit 2, a setup step; hint `hoist edit <file> --from <local file>`); missing shared folders are seeded from the release. A marker that names another release than `current` is drift too.
- Execute: build → `cp -a --reflink=auto` of the live release into `releases/<id>.hoist-staging`, then remove changed, deleted and unrecorded files (runtime caches do not carry over) and stream the rest as tar.gz; the first release or a failed copy gets the full tree → shared links → checksums and record (state staging) → rename to `releases/<id>` → `before_switch` → `current` replaced through a temp link and `rename` → record active, previous retired → marker → `after_switch` → prune beyond `keep_releases`, never the live release.
- Before the switch every failure removes the new release and its records: the server is unchanged (exit 1, 130 when cancelled). A destructive task that ran before the failure is called out. After the switch a failed task stops the remaining ones and pruning, nothing rolls back: `task-failed`, exit 4.
- Releases with uncommitted files get a `-wip` id; the record and the marker list them. Replacing such a live release asks like drift (exit 3 without a person or `--force`).
- A rollback is server-first: it reads `current`, the records and checksums, so it needs no local backup. It switches to a given release id, else to the release the newest backup replaced, else to the live record's `previous`, else the newest older folder. The marker comes from the backup when it matches, else from the target's record. It runs `after_rollback`.
- Saved plans record the strategy, the release `current` pointed at, and a digest of `shared`, `keep_releases`, build settings (env names only) and the resolved tasks; `--apply` refuses a plan when any of them changed.
- While a shell connection builds and runs tasks, the deploy lock renews in the background (ADR 030); SFTP sessions are safe for concurrent requests.
- `status`, `verify`, `edit`, `browse`, `ls`, `backup`, `restore`, `clean`, `mark` and `doctor` refused release targets (exit 2) until ADR 044 taught them the layout.

## Consequences

A release goes live in one rename, and every release on the server can be checked against its own checksums. The copy-then-delta upload keeps second pushes small without hard links that a hot edit would corrupt across releases. Release ids sort by time only to the second; two pushes in the same second sort by commit, and a push whose id already exists on the server stops before staging (exit 1) instead of touching that release.
