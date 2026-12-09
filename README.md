# hoist

Deploy the files that changed in git to a web server you can only reach over FTP, FTPS or SFTP.

hoist replaces the "open every changed file in VS Code and hit save so the SFTP extension uploads it" routine. It reads your existing `.vscode/sftp.json` (or its own `hoist.toml`), lists what changed since a git ref, shows the target in big letters, asks before touching the server, and uploads safely. It can also browse the remote side and download files.

```text
hoist push
 → review: 5 files, 2 remote deletes (off), target LIVE sftp://deploy@ftp.example.com:22/var/www
 → type the host name to confirm
 → upload with temp file + rename, per-file results, exit 1 on any failure
```

## Install

```bash
go install github.com/rasalas/hoist@latest
```

Or build from source: `go build -o hoist .`. Release binaries for macOS, Linux and Windows are built by goreleaser on tags.

Optional tools: `security` (macOS Keychain, built in) and the Proton Pass CLI `pass-cli` for `pass://` references.

## Quick start

```bash
cd my-client-site
hoist init --from-vscode      # convert .vscode/sftp.json, offer to move the password into the Keychain
hoist status                  # what changed since origin/main (or origin/master)
hoist push --dry-run          # what would happen, without connecting
hoist push                    # review, confirm, upload
```

Without a `hoist.toml`, hoist reads `.vscode/sftp.json` directly.

## Commands

| Command | What it does |
| --- | --- |
| `hoist status [--since REF] [-u] [--porcelain] [paths...]` | List added (A), modified (M), deleted (D) and renamed (R) files after ignore rules. |
| `hoist push [--since REF] [-u] [--delete] [-n] [--yes] [--confirm-host HOST] [paths...]` | Upload the changes. Deletes only with `--delete`. |
| `hoist ls [remote-path]` | List a remote directory (paths are relative to the remote root unless they start with `/`). |
| `hoist browse [remote-path]` | TUI: remote tree, text preview, download to a local path. |
| `hoist init [--from-vscode]` | Create `hoist.toml`. |

Global flags: `-t/--target NAME`, `-c/--config FILE`, `--plain`. SFTP commands also take `--trust-host-key`.

### Which files?

- **Range.** The default REF is `origin/main`, then `origin/master`, `main`, `master`. hoist compares the merge-base of REF and HEAD with HEAD, so `--since some-branch` never shows that branch's own changes. `--since v1.4.0` works with any ref.
- **Uncommitted files** are included only with `-u/--uncommitted` (staged, unstaged and untracked-but-not-ignored).
- **Content** is read from the working tree, like the VS Code extension. hoist warns when a planned file has uncommitted edits.
- **Paths.** `hoist push style.css templates/` uploads exactly those files or directories (recursively, ignore rules applied). Combined with `--since` or `-u`, paths narrow the git changes instead.
- **Ignore rules**, gitignore syntax: `.git`, `.vscode` and `hoist.toml` always; the ignore file (`.gitignore` by default, `ignore_file`/`ignoreFile` to change it); the target's `ignore` patterns, relative to its local root.
- **Renames** upload the new path; the old path becomes a remote delete candidate.

### Confirmation and safety

- Every target is **LIVE** unless `env = "staging"` or `env = "dev"`. sftp.json targets are always LIVE.
- In a terminal, `push` opens a review screen: toggle files with `space`, arm remote deletes with `d`, confirm with `enter`. LIVE targets require typing the host name; staging/dev targets require moving focus from **Cancel** to **Upload**.
- Without a terminal (CI, pipes), LIVE needs `--confirm-host <host>`; `--yes` alone is refused. Staging/dev accept `--yes`.
- Remote deletes need `--delete` (or `d` in the TUI). Deleting a file that is already gone counts as success.
- `--dry-run` never opens a connection.
- Uploads go to `.<name>.hoist-<random>.tmp` and are renamed into place (see `use_temp_file`).
- `ctrl+c` during an upload stops after the current file; press it twice to quit immediately.

Exit codes: `0` success or nothing to do, `1` transfer, connection or auth failure (including partial failure), `2` config, git range or missing confirmation, `130` aborted.

## Configuration

`hoist.toml` lives in the project root. hoist searches the current directory and its parents up to the git root, preferring `hoist.toml` over `.vscode/sftp.json`.

```toml
default = "production"

[targets.production]
protocol = "sftp"
host = "ssh.example.com"
user = "deploy"
remote_root = "/var/www/html"
password = "keychain:hoist/deploy@ssh.example.com"

[targets.staging]
env = "staging"
protocol = "ftps"
host = "ftp.example.com"
user = "web123"
remote_root = "staging/httpdocs"
local_root = "public"
password = "pass://Clients/Example FTP/password"
ignore = ["/tests", "*.md"]
```

| Key | Default | Meaning |
| --- | --- | --- |
| `default` (top level) | — | Target used without `--target`. Not needed with a single target. |
| `env` | `live` | `live`, `staging` or `dev`. Controls the confirmation gate. |
| `protocol` | — | `sftp`, `ftps` (explicit TLS, required), `ftps-implicit` (port 990) or `ftp` (tries TLS first, see below). |
| `host`, `user` | — | Required. |
| `port` | 22 / 21 / 990 | |
| `remote_root` | login directory | Remote directory matching `local_root`. Relative paths start at the login directory. |
| `local_root` | project root | Local folder that maps to `remote_root` (`context` in sftp.json). |
| `password` | — | A reference, never the password itself: `keychain:<service>/<account>`, `pass://<vault>/<item>/<field>`, `env:VAR`. |
| `private_key` | — | SFTP key file, `~` allowed. |
| `passphrase` | — | Reference for an encrypted key. |
| `ignore` | — | gitignore-style patterns relative to `local_root`. |
| `ignore_file` | `.gitignore` | Ignore file relative to the project root. |
| `use_temp_file` | `true` | Upload to a temp name, then rename. |
| `tls_verify` | `true` | Verify FTPS certificates. |

Unknown keys are an error, so typos do not pass silently.

### Passwords

hoist looks for a password in this order and asks at most once per run:

1. The `password` reference: `keychain:` via macOS `security`, `pass://` via `pass-cli item view <uri>`, `env:` from the environment. If it fails, hoist continues with the next step.
2. A plaintext `password` from sftp.json, with a warning recommending `hoist init --from-vscode`.
3. The Keychain item `hoist/<user>@<host>`.
4. A prompt (a modal in the TUI). On macOS you can tick "Save to macOS Keychain"; hoist stores it only after the server accepted the login, under the reference from step 1 if that was a `keychain:` reference, otherwise under step 3's name.

hoist writes secrets nowhere except the Keychain. To store one by hand:

```bash
security add-generic-password -U -s hoist -a deploy@ssh.example.com -w
```

`pass://` references are passed to `pass-cli item view` unchanged, so use whatever form your `pass-cli` accepts (`pass-cli item view --help`).

### FTP and TLS

- `ftps`: explicit TLS (`AUTH TLS`) is required; the certificate is verified unless `tls_verify = false`.
- `ftp`: hoist still tries explicit TLS first. If the certificate does not verify, it continues over TLS without verification and warns. Only if the server refuses TLS does it fall back to plaintext, again with a warning. The password is requested only after TLS is up.
- `ftps-implicit`: TLS from the first byte, usually port 990.

### SFTP host keys

Host keys are checked against `~/.ssh/known_hosts` and `~/.config/hoist/known_hosts`. An unknown key is shown with its SHA-256 fingerprint and saved to hoist's file once you trust it (`--trust-host-key` in scripts). A changed key always aborts and names the file and line to fix. `HOIST_KNOWN_HOSTS=<file>` replaces both files.

Authentication tries the private key (if configured), then password and keyboard-interactive. The password is only resolved if the server asks for it.

### Using .vscode/sftp.json directly

Supported fields from the Natizyskunk/sftp-neo extensions: a single object or an array, `name`, `context`, `protocol`, `host`, `port`, `username`, `password`, `privateKeyPath`, `passphrase` (string or `true`), `remotePath`, `secure` (`true`, `"control"`, `"implicit"`), `secureOptions.rejectUnauthorized`, `ignore`, `ignoreFile`, `useTempFile`, `profiles` and `defaultProfile`. Comments and trailing commas are fine. `uploadOnSave` is ignored.

Target names: the slugged `name` (or `default`), `config-N` for unnamed array entries, the profile name for profiles (`<entry>-<profile>` inside arrays). `hoist status` prints the selected name.

## Output modes

- In a terminal: colors and the TUI.
- Piped, `TERM=dumb` or `--plain`: plain lines without escape codes, ASCII symbols; prompts fall back to the terminal (`/dev/tty`) when one exists.
- `NO_COLOR` (even empty) removes colors but keeps bold/reverse. `HOIST_COLOR_SCHEME=light|dark` overrides detection. `HOIST_ASCII=1` forces ASCII symbols.
- `hoist status --porcelain` prints `KIND<TAB>PATH` (renames: `R<TAB>OLD<TAB>NEW`).

## Examples

```bash
# Upload a single file, like saving it in VS Code
hoist push wp-content/themes/acme/functions.php

# Everything since the last release tag, including deletions, from CI
hoist push --since v2.3.0 --delete --confirm-host ssh.example.com

# Staging target, no questions
hoist -t staging push --yes

# Work in progress, not committed yet
hoist push -u

# What is on the server?
hoist ls wp-content/plugins
hoist browse
```

## Development

```bash
go test ./...                                  # unit tests
go test -tags integration ./internal/remote/   # FTP/FTPS/SFTP against local Docker containers
```

The integration tests start pure-ftpd (TLS required and plain) and an SFTP-only OpenSSH server from `testdata/servers/compose.yml` and tear them down afterwards (`HOIST_KEEP_SERVERS=1` keeps them). Tests never contact real servers.

Design decisions: [docs/decisions](docs/decisions).
