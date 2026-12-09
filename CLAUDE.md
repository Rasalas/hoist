# hoist

Go CLI/TUI that deploys git-changed files to web servers reachable only over FTP, FTPS or SFTP (no SSH shell). Replaces "open file in VS Code, save, let the SFTP extension upload". User-facing docs: README.md. Vocabulary: GLOSSARY.md. Decisions: docs/decisions/.

## Layout

- `cmd/` — Cobra commands; `session.go` loads config and dials, `tui.go` bridges to the TUI.
- `internal/config` — .hoist/config.toml (+ config.local.toml merged over it) and .vscode/sftp.json (JSONC, object/array, profiles).
- `internal/secret` — reference → plaintext → implicit Keychain → prompt (ADR 002).
- `internal/gitdiff`, `internal/ignore` — ranges, blobs at a commit, ignore rules.
- `internal/deploy` — plan (`Mapper`), deploy marker, `Inspect` (drift + backup copies), `Execute` (two-phase engine, restore), backups/rollback plans, `Verify`.
- `cmd/plan.go` resolves the base, `cmd/run.go` wraps one inspect-and-execute run (`op`) shared by push and rollback, `cmd/jsonout.go` holds the `--json` schema.
- `internal/remote` — FTP/FTPS (jlaffaye/ftp) and SFTP (pkg/sftp) behind `remote.Client`; `remotetest` has an in-memory server and a fault injector, `testservers` the Docker setup.
- `internal/ui/theme` — every color, glyph and Lip Gloss style. `internal/ui/tui` — Bubble Tea screens.

## Conventions

- Styling comes only from `internal/ui/theme`; DESIGN.md is the visual spec.
- Line output goes through `term.W` / `term.E` so tests capture it; warnings go to stderr.
- Exit codes: 0 ok, 1 failure (server unchanged or restored), 2 config/range/missing confirmation, 3 drift or verify mismatch, 4 server inconsistent, 130 user abort. Return `usageErr`, `failure` or `silentExit` from commands.
- `--json` output (`jsonSchema = 1`): only add fields, never rename or remove them.
- Nothing may touch the server before `Inspect` has backed up what it will change; new remote operations go through `deploy.Execute`.
- Command tests swap `dialRemote` for a `remotetest.Mem`; see `cmd/deploy_cmd_test.go`.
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
go test -tags integration -p 1 ./...           # starts pure-ftpd (TLS + plain) and OpenSSH in Docker
HOIST_KEEP_SERVERS=1 go test -tags integration -p 1 ./...   # leave containers up
docker compose -f testdata/servers/compose.yml down -v
```

`-p 1` matters: each integration package starts and stops the same containers. The FTP test server is pure-ftpd because vsftpd 3.0.5 on Alpine segfaulted after TLS sessions. Test credentials: user `hoist`, password `hoistpw`, ports 2121 (FTPS required), 2122 (plain FTP), 2222 (SFTP only, no shell).

To drive the TUI non-interactively, run it inside `tmux new-session -d -x 100 -y 30` and use `send-keys` / `capture-pane`.

pure-ftpd hides dotfiles from MLSD/LIST unless asked, lists a missing directory as empty, and splits `LIST -a <path with spaces>`. The FTP client therefore changes into a directory and runs `LIST -a` there, and uses MLST or SIZE for single files.
