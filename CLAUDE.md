# hoist

Go CLI that deploys git-changed files to web servers reachable only over FTP, FTPS or SFTP (no SSH shell). Replaces "open file in VS Code, save, let the SFTP extension upload". User-facing docs: README.md. Vocabulary: GLOSSARY.md. Decisions: docs/decisions/.

## Layout

- Layers (ADR 022): `cmd` → `internal/app` → `internal/deploy` → `internal/meta` → `internal/remote`; `remote` does not import `config`. `internal/task` and `internal/build` sit beside `deploy` (deploy imports task).
- `cmd/` — Cobra commands built per run by `newRootCmd(rt)`; each is a constructor (`newPushCmd(c *cli)`) whose option struct embeds the use case's options. `RunE` only parses flags, builds the run with `c.app(presenter.Options{...})` (or `c.human()`), calls the use case and returns its error; `root.go` maps it to the exit status.
- `internal/config` — .hoist/config.toml (+ config.local.toml merged over it) and .vscode/sftp.json (JSONC, object/array, profiles).
- `internal/secret` — reference → plaintext → implicit credential store → prompt (ADR 002); `Store` is the macOS Keychain (`security`), the Windows Credential Manager or the Secret Service (go-keyring, no cgo), injected as `Runtime.SecretStore` (nil in tests and the demo).
- `internal/gitdiff`, `internal/ignore` — ranges, blobs at a commit, ignore rules.
- `internal/app` — use cases without Cobra, Lip Gloss or package variables (ADR 026, 028): one per command (`push.go`, `rollback.go`, …) on `App` (runtime, Output, Interactor, global flags). `events.go` is the event stream they emit, `report.go` the result documents, `errors.go` the exit codes. `plan.go` resolves the base, `run.go` wraps one inspect-and-execute run (`op`), `flow.go` runs plan → confirmation → execute → result for push, rollback, restore, edit and mark, `saved.go` stores and applies `--plan`/`--apply` plans (ADR 019). `Runtime` (streams, working dir, env, terminal detection, size, dialer, clock, prompts, temp dir), `Confirm` with the `Interactor`/`Reporter` interfaces, `PlanStore` (`.hoist/plans`).
- `internal/deploy` — plan (`Mapper`), case-only renames (`casepair.go`, ADR 032), risky files (`risky.go`, ADR 033), mass deletes (`massdelete.go`, ADR 047; `app/massdelete.go` sets the limits), the overlay of uncommitted uploads (`overlay.go`, ADR 036; `app/overlay.go` plans it), `Inspect` (drift + backup copies), `CompareIncludes` and the manifest update (`includes.go`), the gate in `gate.go` (`Prepare` → `Authorize` → `Execute`, ADR 024), the `Strategy` seam (`strategy.go`, ADR 027) with the two-phase engine `FilePhase` (`execute.go`, reconnect and retry in `retry.go`, ADR 031; `Hooks` run tasks around the swap, ADR 040; the re-check before the swap in `recheck.go`, ADR 046) and `Releases` (`releases.go`, ADR 039: release folders, `current` switch, shared links, checksums; `WholeRelease` tells the gate a run is not a selection), backups/rollback plans, `Verify`. `app.StrategyFor` picks a target's strategy.
- `internal/meta` — the server's `.hoist/` folder (ADR 023): deploy marker, include manifest and tree hashes (`includes.go`, ADR 029), `.htaccess`, temp and leftover names, `IsReserved`, `Store` (`ReadState`, `WriteMarker`, `WriteIncludes`, `RemoveMarker`, `CleanLeftovers`, the deploy lock in `lock.go`, ADR 030); `HashCache` is the project's `.hoist/cache/`.
- `internal/app/release.go` — push and rollback on release targets (`pushRelease`, `rollbackRelease`: source tree, build closure, tasks with their events and logs, the release plan card and result), the task hooks of filephase targets (`fileHooks`) and the tasks hoist runs itself (`internalTask`: doctor, `opcache.go`'s OPcache reset through `url`, ADR 042). `releasecmds.go` has what the other commands share on release targets (`needLive`, `fileSession` for single-file runs, ADR 044); `deploy/releaseclean.go` is clean and `--prune` there.
- `internal/app/taskrun.go` — `hoist task run` through the gate (`deploy.PrepareTask`, ADR 043). `internal/app/docroot.go` — `hoist docroot` and its rollback (`deploy/docroot.go`: temp link, folder renamed aside, ADR 041).
- `internal/task` — task specs, the built-in catalog, `Runner`, `Redactor`, `LocalExecutor` and `SSHExecutor` (script on stdin, never secrets on the command line), ADR 037. `internal/build` — the clean checkout (`git archive`), `-u` overlay, kept caches, ADR 038.
- `internal/app/lock.go` — the deploy lock a run holds (`lockRun`, renewal between steps, release on exit); `unlock.go` is `hoist unlock`.
- `internal/app/doctor.go` — `hoist doctor` and the probe after a push: HTTP only through `Runtime.HTTP`, only below the target's `url`, never following redirects (ADR 033).
- `internal/app/pull.go` — `hoist pull` (three-way merge into the working tree through `gitdiff.MergeFile`, `merge.go`); `pulled.go` the pulled record `.hoist/pulls/pulled.json` that push turns into `Spec.Pulled` (ADR 045).
- `internal/app/edit.go` — `hoist edit` and browse's `e` (ADR 016); `internal/editor` resolves `$VISUAL`/`$EDITOR`.
- `internal/snapshot` — snapshot store, manifest, parallel incremental copy (`Scan`, `Take`), archives; `app/backup.go` and `app/restore.go` drive it (ADR 017). Restore runs through `op` like a push.
- `internal/casefold` — local names for backup and snapshot copies: `files/<path>`, or `case/<sha256>` when paths differ only in case (ADR 025).
- `internal/remote` — FTP/FTPS, SFTP (pkg/sftp) and SSH behind `remote.Client`; `sshdial.go` is the one SSH login (~/.ssh/config, agent, ProxyJump, ADR 034), `shell.go` the `ShellClient` of protocol ssh (`Exec`, symlinks; `AsShell` looks through `Reconnecting` and `Wrapper`s) (every method takes a context), reached through `remote.Endpoint` and `remote.Dialer`; `Reconnecting` wraps every app connection (reads redial; the engine reconnects through `Redialer`); `ftplist.go` picks MLSD / `LIST -a` / `LIST` per connection (ADR 014); `remotetest` has an in-memory server (`ShellMem` adds symlinks and a `Run` hook; `Shell` answers the commands releases and tasks send), a fault injector, `testservers` the Docker setup.
- `internal/demo` — `hoist demo` (ADR 048): the folder-backed simulated server (`server.go`, links in `links.json`; `shell.go` simulates the commands releases and tasks send, `tasks.go` their output), the session that `HOIST_DEMO` names (`demo.Attach` makes its dialer the only one; `Allows` keeps commands inside the sample project), the scenarios (`scenarios.go`, sample projects in `site.go` and `laravel.go`, set up through the use cases by `build.go`) and the shell (`run.go`). `cmd/demo.go` guards every command in a demo shell.
- `internal/version` — the build's version, commit and date (release ldflags, else the module's build info; `version.Info.Release` marks release builds). `internal/realpath` — resolves the working folder and command-line paths, so a project reached through a symlink plans like the real folder.
- `internal/update` — `hoist update` (ADR 049): the GitHub release API and downloads over HTTPS only, `checksums.txt`, archive extraction, the same-folder replace (`.old` on Windows); `app/update.go` is the use case and the daily notice (`StartUpdateCheck`, cached in `update.json` in the user cache folder); `updatetest` fakes GitHub for tests through `Runtime.HTTP`.
- Releases of hoist (ADR 049): `make release` / `make release-dry` (`scripts/release.sh`, git-cliff with `cliff.toml`; never pushes), `.goreleaser.yaml` (archive names are read by `internal/update` and the installers), `install.sh` and `install.ps1` at the root (`scripts/test-install.sh` tests install.sh against a fake release), `.github/workflows/ci.yml` and `release.yml` (actions pinned to commit SHAs; check with actionlint).
- `internal/ftp` — fork of jlaffaye/ftp v0.2.4; only `hoist.go` is ours. Keep the other files identical to upstream.
- `internal/ui/presenter` — renders app events per audience (ADR 028): `human.go` (inline and plain), `json.go` (the `--json` schema and `--porcelain`), `interact.go` (inline review, line prompts, nobody).
- `internal/ui/theme` — every color, glyph and Lip Gloss style; each `Theme` has its own renderer. `internal/ui/view` — cards, plans, diffs and buttons as strings. `internal/ui/tui` — the live parts: `Live` (spinner/progress region), `RunReview` (confirmation), `RunPicker` (remote picker, ADR 020). No alternate screen (ADR 018).

## Conventions

- Styling comes only from `internal/ui/theme`; DESIGN.md is the visual spec. A screen change updates the goldens (`go test ./internal/ui/tui -run Golden -update`); render them with `scripts/gallery.sh` and look at the PNGs of the changed screens before committing.
- Text and JSON output of push, status and verify have golden files per audience in `cmd/testdata/audience` (`go test ./cmd -run Audience -update`); review the diff before committing.
- Use cases never print: they emit `app` events and ask the `Interactor`; the presenter decides glyphs, colors and streams (warnings and failures on stderr). Output goes to `Runtime.Stdout`/`Stderr` so tests capture it.
- Exit codes: 0 ok, 1 failure (server unchanged or restored), 2 config/range/missing confirmation, 3 drift or verify mismatch, 4 server inconsistent, 130 user abort (129/143 when SIGHUP/SIGTERM aborted it; every review, picker, prompt and live region ends like ctrl+c on a hangup or a terminal read error). Return `app.Usage`, `app.Failure` or `app.Silent` from use cases (`usageErr`/`usagef` for flag checks in cmd).
- `--json` output (`presenter.Schema = 1`): only add fields, never rename or remove them.
- Every server change goes through the gate: `deploy.Prepare*` backs up, `deploy.Authorize` checks selection, arming, drift and confirmation, `deploy.Execute` runs the sealed Approval once. Use cases confirm through `app.Confirm` with the run's Interactor; never call `remote.Client` write methods outside the engine. The one exception is the deploy lock (`App.lockRun`, `meta.Store` lock methods), which a run takes right after connecting and releases when it ends.
- Paths in the server's `.hoist/` and temp names come from `internal/meta`; skip them with `meta.IsReserved`.
- No package variables in `cmd/`, `internal/app` or `internal/ui/presenter`: per-run state lives on `cli`, `app.App` or the `app.Runtime`; paths on the command line resolve with `App.AbsPath`, the environment is read with `Runtime.Getenv`.
- Command tests get a fresh runtime per test from `testRuntime(t)`; `fakeServer` sets its dialer to a `remotetest.Mem` (see `cmd/deploy_cmd_test.go`), `editEnv` (`cmd/edit_cmd_test.go`) fakes a terminal, the editor and the prompts, `setenv` changes the runtime's environment. cmd tests run with `t.Parallel()`; never use `t.Setenv` or `os.Chdir` in them.
- Secrets reach disk only through the system's credential store (macOS Keychain via `security -i` on stdin, Windows Credential Manager, Secret Service). Tests never use the real store: leave `Runtime.SecretStore` nil or inject a fake. Never log, print or commit a password, host or user from a real sftp.json.
- Code comments: one or two lines, only what is not obvious.
- Sample data in tests, goldens, demos, docs and prototypes is invented (acme-shop, invoices, coupons); never take file names, commit hashes, hosts or users from real projects.
- Commit messages follow Conventional Commits (`feat:`, `fix:`, `docs:`, `test:`, `refactor:`, `chore:`, `!` for breaking changes); releases and the changelog are derived from them.
- Documentation in English.

## Safety for agents

- Never connect to a real server, including hosts found in any sftp.json. Test against the Docker servers in `testdata/servers/` or the reserved `*.invalid` hosts used in `cmd/cmd_test.go`.
- Set `HOIST_KNOWN_HOSTS` to a scratch file when running hoist by hand; otherwise it reads `~/.ssh/known_hosts` and writes `~/.config/hoist/known_hosts`. Set `HOIST_SSH_CONFIG=none` and unset `SSH_AUTH_SOCK`, or point them at scratch files, so `sftp`/`ssh` targets do not read your `~/.ssh/config` or use your agent. Always pass the Docker port explicitly.
- Do not choose "Save to the … Keychain/Credential Manager/Secret Service" in manual tests; use `env:` password references.

## Development

```bash
go test ./...                                  # unit tests, no network
go test -tags integration -p 1 ./...           # starts pure-ftpd (TLS + plain), ProFTPD, vsftpd and two OpenSSH servers in Docker
HOIST_KEEP_SERVERS=1 go test -tags integration -p 1 ./...   # leave containers up
docker compose -f testdata/servers/compose.yml down -v
make test                                      # go vet (both tag sets), gofmt, unit tests
make snapshot                                  # goreleaser: every release archive into dist/
make release-dry                               # the next version and its changelog; changes nothing
sh scripts/test-install.sh                     # install.sh against a fake release (python3)
```

Tests never reach GitHub: update tests fake it with `internal/update/updatetest`. `make release` needs git-cliff and goreleaser (`brew install git-cliff goreleaser`), commits `chore(release): vX.Y.Z` and tags after asking; pushing the tag starts the release workflow.

`-p 1` matters: each integration package starts and stops the same containers. `testservers.All` lists every server; integration tests loop over it with `testservers.Each`. Test credentials: user `hoist`, password `hoistpw`, ports 2121 (pure-ftpd, FTPS required), 2122 (pure-ftpd, plain FTP), 2123 (ProFTPD, FTPS required), 2124 (vsftpd, FTPS required), 2222 (SFTP only, no shell), 2223 (SSH with a shell, tar, coreutils, rsync, stub php/composer; `testservers.SSH`; `Server.Target` sets strategy filephase for the engine tests, `cmd/release_integration_test.go` deploys releases). vsftpd runs under xinetd because its standalone listener segfaults on the second TLS session.

To look at screens without a server, start `go run . demo <scenario> --fast --norc` in tmux (list: `go run . demo`) and type hoist commands into its shell, which runs this build as `hoist`; it connects only to its simulated server and removes its temp folder on `exit`. To drive the interactive parts non-interactively, run hoist inside `tmux new-session -d -x 100 -y 30` and use `send-keys` / `capture-pane`. Wait until the question is on screen before sending keys: keys typed earlier are discarded on purpose. Send text with `send-keys -l` (a bare `home` is the Home key).

FTP servers differ in how they show dotfiles (table in ADR 014): pure-ftpd and vsftpd have no MLSD here and need `LIST -a`; ProFTPD's MLSD shows them, but its `LIST -a` lists only a file named `-a` when one exists. pure-ftpd lists a missing directory as empty and splits `LIST -a <path with spaces>`, so the client changes into a directory before listing, and uses MLST, SIZE or CWD for single paths. TLS data connections must resume the control session (vsftpd, ProFTPD), which needs `ServerName` set in the TLS config.
