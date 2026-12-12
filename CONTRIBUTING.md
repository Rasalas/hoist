# Contributing to hoist

Thanks for taking a look. Bug reports, fixes and small focused changes are welcome. For a larger change, open an issue first so we can agree on the approach; most behavior is pinned down in [docs/decisions](docs/decisions), and the words hoist uses are defined in [GLOSSARY.md](GLOSSARY.md).

## Build and test

You need Go (the version in `go.mod`) and git; the integration tests also need Docker.

```bash
make build                                     # ./hoist with version info (or: go build -o hoist .)
make test                                      # go vet (both tag sets), gofmt and the unit tests
go test -tags integration -p 1 ./...           # the integration suite against local Docker servers
HOIST_KEEP_SERVERS=1 go test -tags integration -p 1 ./...   # leave the containers running
docker compose -f testdata/servers/compose.yml down -v      # and remove them afterwards
```

`make test` must pass before every commit. The unit tests never use the network; tests that need a server use the in-memory server in `internal/remote/remotetest`.

The integration tests start pure-ftpd (TLS required and plain FTP), ProFTPD and vsftpd (TLS required), an SFTP-only OpenSSH server and an OpenSSH server with a shell from `testdata/servers/compose.yml`, run every server test against all of them and stop them again. `-p 1` keeps two packages from starting the same containers at once. Login: user `hoist`, password `hoistpw`; ports 2121 (pure-ftpd, FTPS), 2122 (pure-ftpd, plain FTP), 2123 (ProFTPD), 2124 (vsftpd), 2222 (SFTP only), 2223 (SSH with a shell).

## Trying hoist by hand

The quickest way is `go run . demo`: a menu of commands that run on a sample project and a simulated server, nothing on the network. `go run . demo shell` opens a shell there; `--scenario NAME` picks the sample project.

To try a real protocol, use the containers, never a real server:

```bash
docker compose -f testdata/servers/compose.yml up -d --build
mkdir -p /tmp/demo/.hoist && cd /tmp/demo && git init -q && echo '<?php echo 1;' > index.php && git add -A && git commit -qm init
cat > .hoist/config.toml <<'EOF'
[targets.demo]
env = "staging"
protocol = "sftp"            # or "ftps" with port 2121 and tls_verify = false, "ftp" with port 2122,
                             # or "ssh" with port 2223 and strategy = "filephase"
host = "localhost"
port = 2222
user = "hoist"
remote_root = "www/demo"
password = "env:HOIST_DEMO_PW"
EOF
export HOIST_DEMO_PW=hoistpw HOIST_KNOWN_HOSTS=/tmp/demo-known_hosts HOIST_SSH_CONFIG=none
unset SSH_AUTH_SOCK
hoist push --all --yes --trust-host-key
```

`HOIST_KNOWN_HOSTS`, `HOIST_SSH_CONFIG=none` and the unset agent keep the test from reading or writing your own `~/.ssh` files.

## Screens and images

- Styling lives in `internal/ui/theme`; [DESIGN.md](DESIGN.md) is the visual spec. A screen change updates the goldens with `go test ./internal/ui/tui -run Golden -update`; `scripts/gallery.sh` renders them to PNGs (needs [vhs](https://github.com/charmbracelet/vhs)) so you can look at them.
- The text and JSON output of push, status and verify has goldens in `cmd/testdata/audience` (`go test ./cmd -run Audience -update`). Review the diff before committing; `--json` fields are only ever added, never renamed or removed.
- `make screenshots` renders the images in `docs/images` from `hoist demo`. It needs tmux, [freeze](https://github.com/charmbracelet/freeze), rsvg-convert and ffmpeg (`brew install tmux charmbracelet/tap/freeze librsvg ffmpeg`; on Linux `apt install tmux librsvg2-bin ffmpeg` and `go install github.com/charmbracelet/freeze@v0.2.2`). Two runs produce the same files, so `git diff` shows only screens that really changed.
- `scripts/demo-gifs.sh` records the longer GIFs from `docs/demo/*.tape` with vhs into `output/demo/`.
- Sample data in tests, goldens, demos and docs is invented (acme-shop, invoices, coupons). Never copy file names, hosts, users or commit ids from a real project, and never commit anything from a real `sftp.json`.

## Commit messages

Commits follow [Conventional Commits](https://www.conventionalcommits.org/): `feat:`, `fix:`, `docs:`, `test:`, `refactor:`, `chore:`, with `!` for breaking changes (`feat!: …`). The changelog and the next version number are derived from them (`make release-dry` shows both), so the subject line should say what changed for a user. Keep each commit small and passing `make test`.
