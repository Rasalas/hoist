# hoist

Go CLI that deploys git-changed files to web servers reachable only over FTP, FTPS or SFTP (no SSH shell). Replaces "open file in VS Code, save, let the SFTP extension upload". User-facing docs: README.md. Vocabulary: GLOSSARY.md. Decisions: docs/decisions/.

## Layout

- `cmd/` — Cobra commands; `session.go` loads config and dials, `screen.go` prints a command's blocks in order (header, target card, spinner), `flow.go` runs plan → confirmation → execute → result for push, rollback, restore, edit and mark.
- `internal/config` — .hoist/config.toml (+ config.local.toml merged over it) and .vscode/sftp.json (JSONC, object/array, profiles).
- `internal/secret` — reference → plaintext → implicit Keychain → prompt (ADR 002).
- `internal/gitdiff`, `internal/ignore` — ranges, blobs at a commit, ignore rules.
- `internal/deploy` — plan (`Mapper`), deploy marker, `Inspect` (drift + backup copies), `Execute` (two-phase engine, restore), backups/rollback plans, `Verify`.
- `cmd/plan.go` resolves the base, `cmd/run.go` wraps one inspect-and-execute run (`op`) shared by push, rollback, restore, edit, mark and new folders, `cmd/saved.go` stores and applies `--plan`/`--apply` plans (ADR 019), `cmd/jsonout.go` holds the `--json` schema.
- `cmd/edit.go` — `hoist edit` and browse's `e` (ADR 016); `internal/editor` resolves `$VISUAL`/`$EDITOR`.
- `internal/snapshot` — snapshot store, manifest, parallel incremental copy (`Scan`, `Take`), archives; `cmd/backup.go` and `cmd/restore.go` drive it (ADR 017). Restore runs through `op` like a push.
- `internal/remote` — FTP/FTPS and SFTP (pkg/sftp) behind `remote.Client`; `ftplist.go` picks MLSD / `LIST -a` / `LIST` per connection (ADR 014); `remotetest` has an in-memory server and a fault injector, `testservers` the Docker setup.
- `internal/ftp` — fork of jlaffaye/ftp v0.2.4; only `hoist.go` is ours. Keep the other files identical to upstream.
- `internal/ui/theme` — every color, glyph and Lip Gloss style. `internal/ui/view` — cards, plans, diffs and buttons as strings. `internal/ui/tui` — the live parts: `Live` (spinner/progress region), `RunReview` (confirmation), `RunPicker` (remote picker, ADR 020). No alternate screen (ADR 018).

## Conventions

- Styling comes only from `internal/ui/theme`; DESIGN.md is the visual spec. A screen change updates the goldens (`go test ./internal/ui/tui -run Golden -update`); render them with `scripts/gallery.sh` and look at the PNGs of the changed screens before committing.
- Line output goes through `term.W` / `term.E` so tests capture it; warnings go to stderr.
- Exit codes: 0 ok, 1 failure (server unchanged or restored), 2 config/range/missing confirmation, 3 drift or verify mismatch, 4 server inconsistent, 130 user abort. Return `usageErr`, `failure` or `silentExit` from commands.
- `--json` output (`jsonSchema = 1`): only add fields, never rename or remove them.
- Nothing may touch the server before `Inspect` has backed up what it will change; new remote operations go through `deploy.Execute`.
- Command tests swap `dialRemote` for a `remotetest.Mem`; see `cmd/deploy_cmd_test.go`. `editEnv` (`cmd/edit_cmd_test.go`) fakes a terminal, the editor and the prompts.
- Secrets reach disk only through the Keychain (`security -i` on stdin). Never log, print or commit a password, host or user from a real sftp.json.
- Code comments: one or two lines, only what is not obvious.
- Documentation in English.

## Safety for agents

- Never connect to a real server, including hosts found in any sftp.json. Test against the Docker servers in `testdata/servers/` or the reserved `*.invalid` hosts used in `cmd/cmd_test.go`.
- Set `HOIST_KNOWN_HOSTS` to a scratch file when running hoist by hand; otherwise it reads `~/.ssh/known_hosts` and writes `~/.config/hoist/known_hosts`.
- Do not choose "Save to macOS Keychain" in manual tests; use `env:` password references.

## Development

```bash
go test ./...                                  # unit tests, no network
go test -tags integration -p 1 ./...           # starts pure-ftpd (TLS + plain), ProFTPD, vsftpd and OpenSSH in Docker
HOIST_KEEP_SERVERS=1 go test -tags integration -p 1 ./...   # leave containers up
docker compose -f testdata/servers/compose.yml down -v
```

`-p 1` matters: each integration package starts and stops the same containers. `testservers.All` lists every server; integration tests loop over it with `testservers.Each`. Test credentials: user `hoist`, password `hoistpw`, ports 2121 (pure-ftpd, FTPS required), 2122 (pure-ftpd, plain FTP), 2123 (ProFTPD, FTPS required), 2124 (vsftpd, FTPS required), 2222 (SFTP only, no shell). vsftpd runs under xinetd because its standalone listener segfaults on the second TLS session.

To drive the interactive parts non-interactively, run hoist inside `tmux new-session -d -x 100 -y 30` and use `send-keys` / `capture-pane`. Wait until the question is on screen before sending keys: keys typed earlier are discarded on purpose. Send text with `send-keys -l` (a bare `home` is the Home key).

FTP servers differ in how they show dotfiles (table in ADR 014): pure-ftpd and vsftpd have no MLSD here and need `LIST -a`; ProFTPD's MLSD shows them, but its `LIST -a` lists only a file named `-a` when one exists. pure-ftpd lists a missing directory as empty and splits `LIST -a <path with spaces>`, so the client changes into a directory before listing, and uses MLST, SIZE or CWD for single paths. TLS data connections must resume the control session (vsftpd, ProFTPD), which needs `ServerName` set in the TLS config.
