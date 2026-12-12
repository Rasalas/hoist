# hoist

Deploying changed files from a git working tree to a web server reachable over FTP, FTPS, SFTP or SSH.

## Language

**Target**:
One named deploy destination: protocol, server, login and remote root.
_Avoid_: profile, server, site (sftp.json "profiles" become targets)

**Ignored field**:
An sftp.json field for a workflow hoist replaces (`uploadOnSave`, `watcher`, `concurrency`, …): read without a warning, listed by `hoist init --from-vscode` and `hoist doctor`. A field that would change how hoist connects or what reaches the server and that hoist does not honor (`filePerm`, `algorithms`) warns on every run instead.
_Avoid_: unsupported field

**LIVE target**:
A target that is not marked staging or dev. Changes to it are confirmed in a terminal, or run from a saved plan with `--apply`; `--yes` never confirms them.
_Avoid_: production, prod

**Remote root**:
The directory on the server that corresponds to the local root.
_Avoid_: remote path, webroot

**Local root**:
The folder in the project whose contents map onto the remote root.
_Avoid_: context

**Range**:
The git comparison a plan is built from: from the base up to HEAD.
_Avoid_: diff, since

**Base**:
The commit the server is assumed to have before a push: the deploy marker's commit, a ref given with `--since`, the last commit before a `--since-date`, or the merge-base with the default branch.
_Avoid_: from-commit, last deploy

**Plan**:
The uploads and delete candidates derived from a range or from explicit paths, after ignore rules.
_Avoid_: changeset

**Saved plan**:
A plan stored by `--plan` under `.hoist/plans/` together with the local content and the server state it was checked against. It expires after 24 hours.
_Avoid_: dry run (a dry run saves nothing and does not connect)

**Plan id**:
The 8-character hex name of a saved plan, e.g. `3f9c2a1b`. Owner-only and never committed, because it lets anyone run that plan.
_Avoid_: token, ticket

**Apply**:
Running a saved plan with `--apply <plan id>`: exactly the plan, refused (exit 2 or 3) if the files, the server or the deploy marker differ from when it was saved.
_Avoid_: execute, replay

**Approval**:
What lets one checked run change the server, once: a person confirming in a terminal, `--yes` on a staging or dev target, or a saved plan that still matches. Every change to a server, including removing leftovers and creating folders, needs one.
_Avoid_: confirmation token, permission

**Include pattern**:
A target pattern that deploys files the ignore file excludes, such as built assets or `vendor/`; git has no history for them, so range pushes compare them with the include manifest instead.
_Avoid_: whitelist, force-add

**Include file**:
A file deployed only because of an include pattern. Backed up like any other file; drift-checked only against the include manifest.
_Avoid_: vendored file, build artifact

**Include manifest**:
`.hoist/includes.json` on the server: the hash, size and server time of every include file hoist left there, and a tree hash per folder. Range pushes compare include files with it instead of with the server's files.
_Avoid_: index, lock file

**Tree hash**:
The hash of a folder in the include manifest, over its children's names and hashes; equal tree hashes let a push skip the folder without listing it.

**Hash cache**:
`.hoist/cache/` in the project: local file hashes keyed by path, size and modification time, so unchanged files are not hashed again.

**Delete candidate**:
A remote file whose local counterpart was deleted or renamed away; removed only when deletes are armed.
_Avoid_: orphan

**Case pair**:
The delete of a path that a case-only rename replaced (`Foo.php` → `foo.php`); it runs with its upload whether deletes are armed or not.

**Risky file**:
A file that rarely belongs on a web server (dumps, `.env`, archives, keys, `tests/`); marked in every plan and left out on LIVE unless chosen.

**Armed**:
The state in which delete candidates will actually be removed from the server.

**Mass delete**:
A push whose real deletes (no renames, no case pairs, no moved files or build output on releases) pass the target's `max_deletes` or `max_deletes_percent`; it needs `m` in the review or `--allow-mass-delete` (ADR 047).
_Avoid_: bulk delete

**Ignored copy**:
A file on the server that git knows and the target's own `ignore` patterns exclude, left there by an earlier push (ADR 055). `hoist verify --extra` lists it, `hoist clean --ignored` removes it with a backup. A file only the ignore file excludes, or one git never had, is not one. A copy whose path HEAD no longer has is "gone" and runs only when a person selects it.
_Avoid_: leftover (a temp file), extra file (git does not know it)

## Deploying

**Deploy lock**:
`.hoist/lock.json` on the server: which run (user, machine, pid, command) is changing the server, until when. Expires 5 minutes after its last renewal; `hoist unlock` removes it.
_Avoid_: mutex, lease

**Jump host**:
A server the SSH login passes through on its way to the target: ProxyJump from the ssh config, or the target's `jump` tables (sftp.json `hop`), each with its own login and checked host key.
_Avoid_: bastion, hop, proxy

**Deploy marker**:
The file on the server that records which commit was last deployed completely, by whom and when.
_Avoid_: stamp, revision file, lock

**Overlay**:
The paths the deploy marker records as uploaded with content that is in no commit, with what was uploaded. The next push uploads the tracked ones again from git and offers the others as deletes a person must select.
_Avoid_: dirty files, extras

**Complete deploy**:
A push that brought the server to HEAD: every planned upload of an unrestricted range, or `--all`. Only a complete deploy moves the deploy marker's commit; other runs may update its overlay.
_Avoid_: full deploy

**Drift**:
A server file whose content differs from what hoist expected before changing it: edited on the server since the base, or added locally while it already exists remotely. Other line endings are not drift.
_Avoid_: conflict, divergence

**Other line endings**:
Two text contents that are equal once every CRLF is an LF. hoist treats them as the same file where it knows the expected content, and names them apart. Lone CRs, trailing spaces, a byte order mark and a missing final newline are real differences; binary files never qualify.
_Avoid_: whitespace changes, EOL drift

**Pull**:
Merging changes made on the server into the working tree with `hoist pull`: a three-way merge against the deployed commit (or the server copy an earlier pull merged), conflict markers when both sides changed the same lines. It never changes the server.
_Avoid_: download, sync

**Unresolved file**:
A file with a complete block of conflict markers as git writes them, from a pull, a merge or a commit. A push refuses it until the markers are gone; `hoist pull --theirs` or `--ours` ends a conflict that pull left.
_Avoid_: conflicted file, broken merge

**Get**:
Downloading server files or folders into the working tree as they are with `hoist get`, after a confirmation that names the local files it overwrites. It never changes the server.
_Avoid_: pull, sync, fetch

**Pulled record**:
The local list (`.hoist/pulls/pulled.json`) of the server content pull merged or get downloaded, per target and path, with a copy of that content in `.hoist/pulls/server/`. The next push expects that content on the server instead of reporting drift; the next pull merges against the copy. For an unresolved file it also names the local file from before the pull. An entry and its copy are dropped once a push replaced the file or found the server changed again.
_Avoid_: merge state

**Re-check**:
The second look at the server right before the swap: one listing per folder of the run, exact times (`MLST`, `MDTM`) of recent files on FTP (or the release checksums and `current`), compared with the inspection. A change stops the run before anything goes live (exit 3).
_Avoid_: second drift check

**Backup**:
The local copy of every server file a run replaced or deleted, with a manifest of what the run did.
_Avoid_: archive. Not the same as a snapshot, although `hoist backup` takes snapshots.

**Snapshot**:
A local copy of all files below the remote root (or chosen paths) at one moment, taken with `hoist backup`, with the deploy marker of that moment. Unchanged files are hard links into the previous snapshot. Incomplete when files failed to copy.
_Avoid_: full backup, mirror, dump

**Restore**:
A run that uploads the files of a snapshot that are missing or different on the server, optionally deleting files the snapshot does not have. It is backed up and can be rolled back like a push.
_Avoid_: recover, revert

**Edit**:
A change to one server file made with `hoist edit`: downloaded, changed in the user's editor, checked for drift against the downloaded version and uploaded with a backup. It never moves the deploy marker.
_Avoid_: hotfix, remote save

**Rollback**:
A run that restores a backup: original files back, created files removed, previous deploy marker restored.
_Avoid_: revert, undo deploy

**Deploy strategy**:
How a run reaches the server once the gate approved it (ADR 027): **filephase**, the two-phase upload below, or **releases** on `ssh` targets. The target key `strategy` can name one, otherwise the protocol decides.
_Avoid_: driver, backend, mode

**Release target**:
An `ssh` target whose strategy is releases: each push builds a new **release** folder below `releases/` and switches the `current` symlink to it (ADR 035).
_Avoid_: atomic target, capistrano target

**Release**:
One immutable folder `releases/<id>/` on a release target, with a record in `.hoist/releases/<id>.json`. The id is the UTC time and the short commit, `20261210T091500Z-8e41b07`, with `-wip` when uncommitted changes were overlaid.
_Avoid_: version, build, deployment

**Version** (of hoist):
A tag `vX.Y.Z` and what the release workflow builds from it: an archive per system and `checksums.txt` on GitHub (ADR 049). `hoist update` and the installers fetch versions. Only GitHub calls this a release; in hoist a release is a folder on a release target.
_Avoid_: release (for hoist's own builds)

**Live root**:
The folder holding the deployed files: the remote root, or `current` on a release target. The server's `.hoist/` stays in the remote root (the **meta root**).
_Avoid_: docroot (that is the web root)

**Web root**:
The folder the web server serves: the live root plus `public_dir`.
_Avoid_: document root, public folder

**Shared path**:
A file or folder kept in `shared/` on a release target and linked into every release, such as `.env` or `storage/`.
_Avoid_: persistent file, linked file

**Docroot**:
A fixed web folder outside the remote root (`~/public_html`) that `hoist docroot` replaces once with a link to the web root of the live release; the old folder is kept next to it as `<docroot>.hoist-old-<id>` until `hoist docroot --remove-old` deletes it (ADR 041).
_Avoid_: web root (that is inside the release)

**Task run**:
One task run on its own with `hoist task run`, outside a deploy, through the gate (ADR 043).
_Avoid_: one-off command, exec

**Task**:
A command a hook runs: a built-in such as `composer:install`, or one defined under `[tasks.<name>]` (`run`, `php` or `artisan`), locally or on the server.
_Avoid_: job, script, step

**PHP agent**:
The temporary script `hoist-agent-<id>.php` that a run uploads into the web root of an FTP, FTPS or SFTP target and requests through `url` to run its tasks and the OPcache reset; it accepts only signed requests for the confirmed tasks and is removed when the run ends (ADR 052).
_Avoid_: helper script, worker, endpoint

**Hook**:
A point in a release push where tasks run: `build` (locally, before upload), `before_switch`, `after_switch` and `after_rollback`. Filephase targets over `ssh` run `before_switch` between the two phases and `after_switch` after the marker (ADR 040).
_Avoid_: event, stage

**Build**:
The `build` hook of a release push: local tasks in a clean checkout of HEAD (plus the working tree with `-u`) in the user cache folder, whose output becomes the release (ADR 038).
_Avoid_: compile step, CI build

**Switch**:
Pointing `current` at another release in one rename. Before it, a failure leaves the live release untouched; after it, the new release is live whatever the remaining tasks do.
_Avoid_: activate, flip, cut-over

**Partial release**:
A release made from the live one plus explicit paths from the working tree, without a build.
_Avoid_: hotfix release, patch release

**Hot edit**:
A file in the live release that differs from the release's recorded checksum: someone changed it on the server. It blocks the next push like drift.
_Avoid_: server change (that is drift on filephase targets)

**Staging (phase 1)**:
Uploading every file of a run under a temporary name next to its target, without touching live files.
_Avoid_: pre-upload. Not the same as a staging target.

**Swap (phase 2)**:
Renaming the staged files over their targets, followed by the deletes and the deploy marker.
_Avoid_: commit, activate

**Leftover**:
A temporary or `.bak` file an interrupted run left on the server, or an OPcache reset script (`hoist-opcache-<id>.php`, ADR 042).
_Avoid_: junk, orphan

**Mark**:
Writing the deploy marker for a commit without uploading, after a verify found every file of that commit on the server (`hoist mark`). A forced mark skips the match and says so in the marker.
_Avoid_: tag, adopt

**Picker**:
The inline navigator of remote folders and files used by `hoist init`, `hoist edit` without a path and `hoist browse`. Folders it creates are backed up and can be rolled back.
_Avoid_: file dialog, browser (for the picker alone)

**Verify**:
Comparing the server with the files of a commit without changing anything.
_Avoid_: check, audit

**Transient network error**:
A network failure that may be gone on the next attempt: a reset or dropped connection, a timeout, a data connection that could not be opened, a local address that went away, FTP 421/425/426/450/451. Reads retry it with backoff; login, permission, missing files and certificate errors are not transient (ADR 053).
_Avoid_: flaky error, glitch

**Demo**:
A throwaway sample project and a simulated server in one temp folder, made by `hoist demo`, which runs commands there from a menu or opens a shell. hoist in a demo connects only to the demo's server (`demo.invalid`) and runs only inside the sample project (ADR 048, 057).
_Avoid_: sandbox, playground, mock server

**Scenario**:
The starting state of a demo: the project's history and the server's files, prepared so one screen (drift, a long plan, a failing task) appears on the first command. Named only with `--scenario`.
_Avoid_: fixture, example

## Output

**Audience**:
Who reads a command's output: a person at a terminal (inline, with the live region and review screen), a log or pipe (plain lines), a script (`--json`), or `git status`-style tooling (`--porcelain`). The commands are the same for every audience; only the presenter differs.
_Avoid_: mode, output format

**Presenter**:
The part that turns a command's events and result into what its audience sees, and answers its questions (review, yes/no, picker) or refuses them when nobody can.
_Avoid_: renderer, printer
