# hoist

Deploy what changed in git to web servers you reach over FTP, FTPS, SFTP or SSH, after you have seen the plan.

<p align="center">
  <img src="docs/images/hero@2x.png" width="764" alt="hoist push: the target card marked LIVE, the plan of changed files with added and removed lines, and the Upload and Cancel buttons">
</p>

Try it first: `hoist demo` opens a menu of things to do and runs them on a sample project and a simulated server. It needs no server and no config, and nothing reaches the network.

Many sites live on shared hosting, where deploying means uploading files. If your routine was "open every changed file in the editor and hit save, so the SFTP extension uploads it", hoist does that job from git and does it carefully. It works out which files changed since the commit on the server, shows the target and the plan before it touches anything, checks that nobody edited those files on the server, backs up what it replaces, uploads in two phases so a dropped connection leaves the old site intact, and can roll back every push.

It reads `.hoist/config.toml`, or the `.vscode/sftp.json` you already have.

- **The plan as a diff.** Every push shows the files with their added and removed lines, the deletes and the target in big letters (LIVE in red), and waits for Upload or Cancel. `↑` goes into the list, `enter` shows a file's diff or opens a folder, `space` leaves it out. The same card stays in the terminal afterwards and shows what you decided.
- **Drift checks and `hoist pull`.** Before it uploads, hoist compares the server's copy of every file it will replace with the deployed commit. Someone fixed something on the server? The push stops instead of overwriting it. `p` in the review, or `hoist pull`, merges their change into your file.
- **Backups and rollback.** The server's originals go to `.hoist/backups/` before anything changes; `hoist rollback` puts them back. `hoist backup` and `hoist restore` copy the whole site.
- **vendor/ and dist/ too.** Folders your `.gitignore` excludes, such as Composer packages or built assets, deploy through `include` patterns. A manifest on the server records what hoist uploaded, so only changed files go up again.
- **SSH releases with tasks.** With shell access, every push becomes a release folder: a local build, `composer install`, migrations before the switch, cache tasks after it, one atomic switch of `current` and a rollback that switches back.
- **Safe for CI and AI agents.** Without a terminal hoist never asks. On a LIVE server, `--plan` saves exactly what will happen and `--apply <id>` runs only that plan, after a person has read it.

It also guards against the classic accidents: `.env` files and database dumps start deselected on LIVE, a push that would delete unusually many files needs an extra key, and a deploy lock keeps two people from pushing at once.

## Install

macOS and Linux:

```bash
curl -fsSL https://raw.githubusercontent.com/Rasalas/hoist/main/install.sh | sh
```

Windows (PowerShell):

```powershell
irm https://raw.githubusercontent.com/Rasalas/hoist/main/install.ps1 | iex
```

Both download the release archive for your system, check it against the release's `checksums.txt` and install without admin rights: `install.sh` into `~/.local/bin` (`--dir DIR` for another folder, `--version X.Y.Z` for an older release; pass them after `sh -s --`), `install.ps1` into `%LOCALAPPDATA%\Programs\hoist`, which it adds to your user PATH (`$env:HOIST_VERSION` and `$env:HOIST_INSTALL_DIR` choose the release and folder). They ask GitHub's API for the latest release without a token; if your network has used up its hourly limit, name the version.

With Go: `go install github.com/rasalas/hoist@latest`. Or download an archive from the [releases page](https://github.com/Rasalas/hoist/releases), or build from source: `go build -o hoist .`.

Optional tools: `security` (macOS Keychain, built in) and the Proton Pass CLI `pass-cli` for `pass://` references.

## Try it without a server

```bash
hoist demo                         # choose what to try from a menu
hoist demo push                    # or start with a command: any hoist command, with its flags
hoist demo shell                   # a shell in a sample project, for several commands in a row
```

`hoist demo` runs the real commands on a throwaway sample project (a small PHP shop, or a Laravel app for releases) and a simulated server in a temp folder. When a command has ended, it offers what makes sense next in the same project: after a push for example `hoist status`, `hoist rollback` or a shell there. Leaving deletes the folder.

- The words after `demo` are always a hoist command, or `shell`. hoist picks a sample project where the command has something to show; `--scenario NAME` picks another one, such as `hoist demo --scenario drift push` for a file someone edited on the server. `hoist demo --list` prints every command to try.
- The target is called `demo`, its host `demo.invalid`, and the target card says "demo server, simulated on this machine". Nothing reaches the network: in a demo hoist connects only to the simulated server, refuses any other target and refuses to run outside the sample project. Tasks print what composer and artisan would print; nothing runs.
- `--fast` drops the simulated latency, `--keep` keeps the folder and prints its path, `--norc` starts a bare bash without your rc files (recordings, agents). They come before the command: `hoist demo --fast push`. Without a terminal, `hoist demo <command>` runs the command and returns its exit status.

## Quick start

```bash
cd my-client-site
hoist init --from-vscode      # write .hoist/config.toml from .vscode/sftp.json, move the password to the credential store
hoist init                    # or: ask for the server, connect, pick the remote folder
hoist status                  # what changed since the deployed commit
hoist push --dry-run          # what would happen, without connecting
hoist push                    # check the server, review, confirm, upload
hoist verify                  # does the server match HEAD?
hoist rollback                # undo the last push
hoist mark                    # server deployed some other way? record HEAD after checking every file
```

Without `.hoist/config.toml`, hoist reads `.vscode/sftp.json` directly.

A push in the demo: the plan, a file's diff, Upload.

<p align="center">
  <img src="docs/images/push.gif" width="780" alt="Recording of hoist push in the demo: typing the command, the plan, opening the file list and a diff, then uploading">
</p>

```text
hoist push
 → base: the commit in the server's deploy marker
 → download and compare the files it will replace, back them up locally
 → print the target (LIVE sftp://deploy@ssh.example.com:22/var/www) and the plan, deletes off until armed
 → enter uploads, esc cancels
 → upload everything to temp names, rename them into place, then write the marker
```

## Configuration

`.hoist/config.toml` holds the targets and is meant to be committed: it contains host names and password references, never passwords. hoist searches the current directory and its parents up to the git root, preferring `.hoist/config.toml` over `.vscode/sftp.json`.

```text
.hoist/
  config.toml          committed
  config.local.toml    gitignored, merged over config.toml
  backups/             gitignored
  snapshots/           gitignored (hoist backup)
  plans/               gitignored (--plan), readable by you only
  cache/               gitignored local hash cache for include files, readable by you only
```

`.hoist/config.local.toml` holds personal overrides, such as another password reference or your own staging folder. Tables merge key by key; arrays and values replace. `hoist init` adds the private paths to `.gitignore`.

```toml
default = "production"

[targets.production]
protocol = "sftp"
host = "ssh.example.com"
user = "deploy"
remote_root = "/var/www/html"
password = "keychain:hoist/deploy@ssh.example.com"
include = ["/vendor/", "/public/build/"]

[targets.staging]
env = "staging"
protocol = "ftps"
host = "ftp.example.com"
user = "web123"
remote_root = "staging/httpdocs"
local_root = "public"
password = "pass://Clients/Example FTP/password"
ignore = ["/tests/", "/docs/"]
```

| Key | Default | Meaning |
| --- | --- | --- |
| `default` (top level) | — | Target used without `--target`. Not needed with a single target. |
| `env` | `live` | `live`, `staging` or `dev`. Controls the confirmation gate. |
| `protocol` | — | `sftp`, `ssh` (SFTP plus commands on the server; see [SSH targets](#ssh-targets)), `ftps` (explicit TLS, required), `ftps-implicit` (port 990) or `ftp` (tries TLS first, see below). |
| `host`, `user` | — | Required; on `ssh` targets `user` comes from `~/.ssh/config` or your login name when left out, and `host` may be an alias from that file. |
| `port` | 22 / 21 / 990 | |
| `remote_root` | login directory | Remote directory matching `local_root`. Relative paths start at the login directory. |
| `local_root` | project root | Local folder that maps to `remote_root` (`context` in sftp.json). |
| `password` | — | A reference, never the password itself: `keychain:<service>/<account>`, `pass://<vault>/<item>/<field>`, `env:VAR`. |
| `private_key` | — | SSH key file for `sftp` and `ssh`, `~` allowed. |
| `passphrase` | — | Reference for an encrypted key. |
| `ignore` | — | gitignore-style patterns relative to `local_root`. |
| `include` | — | gitignore-style patterns for files to deploy although the ignore file excludes them. |
| `include_with_ranges` | — | Accepted for older configs; range pushes check include files by default. |
| `risky` | — | gitignore-style patterns added to the list of risky files. |
| `allow_risky` | — | gitignore-style patterns for files that are never risky. |
| `allow_conflict_markers` | — | gitignore-style patterns for files that contain conflict markers on purpose, like a page about git. |
| `max_deletes` | `50` | A push that deletes more files needs `m` in the review or `--allow-mass-delete`; 0 turns the check off. |
| `max_deletes_percent` | `20` | The same for a share of the target's files (0–100, at least 10 deletes); 0 turns the check off. |
| `url` | — | The site's public address of the web root (`remote_root`, plus `public_dir`) (`https://example.com/shop`), for `hoist doctor`, the OPcache reset and tasks on FTP and SFTP hosts. |
| `public_dir` | — | The web folder inside the deployed files, e.g. `public` for Laravel. `hoist doctor` looks for risky files below it and fetches them relative to `url`; `.hoist/` then lies outside the web root and is not fetched. |
| `ignore_file` | `.gitignore` | Ignore file relative to the project root. |
| `use_temp_file` | `true` | Upload everything to temp names first, then rename (two-phase upload). |
| `strategy` | `auto` | How runs reach the server. `auto` picks it from the protocol: `filephase` (the two-phase file upload) for FTP and SFTP, `releases` for `ssh`. `filephase` also works over `ssh`. |
| `tls_verify` | `true` | Verify FTPS certificates. |
| `tls_server_name` | `host` | Name the FTPS certificate is checked against, when it differs from `host` (connecting by IP to a shared host whose certificate names the provider). `secureOptions.servername` in sftp.json. |
| `connect_timeout` | `20s` | How long connecting may take, as a duration (`"45s"`). `connectTimeout` (milliseconds) in sftp.json. |
| `ssh_config` | `~/.ssh/config` | The ssh config file of an `sftp` or `ssh` target (absolute or `~/`). `HOIST_SSH_CONFIG` wins over it. |
| `agent` | `SSH_AUTH_SOCK` | The SSH agent socket of an `sftp` or `ssh` target, instead of `SSH_AUTH_SOCK` and IdentityAgent. |
| `interactive_auth` | `false` | Ask you the server's keyboard-interactive questions other than the password, such as a one-time code. |
| `[[targets.X.jump]]` | — | Jump hosts logged in to before the target, first one first, each with `host`, `port`, `user`, `password` (reference), `private_key`, `passphrase`, `agent`, `interactive_auth`. They replace ProxyJump from the ssh config. |

Unknown keys are an error, so typos do not pass silently.

### Passwords

hoist looks for a password in this order and asks at most once per run (twice if the server rejected the first answer):

1. The `password` reference: `keychain:<service>/<account>` from the system's credential store, `pass://` via `pass-cli item view <uri>`, `env:` from the environment. If it fails, hoist continues with the next step.
2. A plaintext `password` from sftp.json, with a warning recommending `hoist init --from-vscode`.
3. The credential store's item `hoist/<user>@<host>`.
4. A prompt. hoist then asks whether to save it to the credential store; it stores it only after the server accepted the login, under the reference from step 1 if that was a `keychain:` reference, otherwise under step 3's name.

The credential store is the macOS Keychain (through `security`, the password on stdin), the Windows Credential Manager, or on Linux the Secret Service (GNOME Keyring, KWallet) over D-Bus. Without one, as on a headless Linux server, the prompt says the store is unavailable and offers no saving; use `env:` or `pass://` references there. hoist writes secrets nowhere except the credential store. To store one by hand:

```bash
security add-generic-password -U -s hoist -a deploy@ssh.example.com -w   # macOS
secret-tool store --label="hoist: deploy@ssh.example.com" service hoist username deploy@ssh.example.com   # Linux
cmdkey /generic:hoist:deploy@ssh.example.com /user:deploy@ssh.example.com /pass   # Windows
```

`pass://` references are passed to `pass-cli item view` unchanged, so use whatever form your `pass-cli` accepts (`pass-cli item view --help`).

### FTP and TLS

- `ftps`: explicit TLS (`AUTH TLS`) is required; the certificate is verified unless `tls_verify = false`.
- `ftp`: hoist still tries explicit TLS first. If the certificate does not verify, it continues over TLS without verification and warns; the warning names the host names the certificate was issued for. Only if the server refuses TLS does it fall back to plaintext, again with a warning. The password is requested only after TLS is up.
- `ftps-implicit`: TLS from the first byte, usually port 990.
- Shared hosts often issue the certificate for their own name (`ftp.provider.example`), while sftp.json connects by IP or by the customer's domain. Set `tls_server_name = "ftp.provider.example"`: hoist still connects to `host` but verifies the certificate against that name, and the connection counts as verified. When the certificate's chain is trusted for one of its names, hoist names it in the warning and, at a terminal (not with `--json` or `--yes`), asks whether to save it in the file that defines the target (`config.local.toml` when the target's host is set there) and reconnects verified. With only an sftp.json, add `"secureOptions": {"servername": "ftp.provider.example"}` there; `hoist init --from-vscode` carries it into `tls_server_name`.
- Listings must include dotfiles such as `.htaccess`. hoist uses MLSD when the server offers it and it shows them, otherwise `LIST -a`, otherwise plain `LIST` with a warning that dotfiles are missing. It decides once per connection (ADR 014).

### SFTP and SSH logins

`sftp` and `ssh` targets read `~/.ssh/config` like `ssh` does: `host` may be an alias, and HostName, User, Port, IdentityFile, IdentitiesOnly, IdentityAgent, ProxyJump (also several hops), UserKnownHostsFile and ServerAliveInterval apply. `port` and `user` in config.toml win over the file. ProxyCommand is not supported; use ProxyJump. `HOIST_SSH_CONFIG=<file>` reads another file, `HOIST_SSH_CONFIG=none` none.

A jump host that needs its own password, key or agent goes into `[[targets.X.jump]]` tables instead; every hop's host key is checked like the target's. With `interactive_auth = true`, questions such as "Verification code:" are asked in the terminal while the login waits; without a terminal (CI, `--json` in a script) the login fails and names the question.

```toml
[targets.production]
protocol = "sftp"
host = "app.internal.example.com"
user = "deploy"
remote_root = "/var/www/shop"
interactive_auth = true

[[targets.production.jump]]
host = "bastion.example.com"
user = "jump"
password = "keychain:hoist/jump@bastion.example.com"
```

Logins try, in this order: `private_key`, the keys in your SSH agent (`SSH_AUTH_SOCK` or IdentityAgent), your IdentityFiles (default `~/.ssh/id_ed25519`, `id_ecdsa`, `id_rsa`), then the password. The password is only resolved if the server asks for it. Encrypted IdentityFiles are used through the agent only. An agent that asks for approval (TouchID, Proton Pass) gets 90 seconds. A server with a low MaxAuthTries may disconnect ("too many authentication failures") before the right key or the password comes up; the login error then suggests `IdentitiesOnly yes` with an IdentityFile, or `IdentityAgent none`, for that host in `~/.ssh/config`.

### SFTP host keys

Host keys are checked against `~/.ssh/known_hosts` and `~/.config/hoist/known_hosts`. An unknown key is shown with its SHA-256 fingerprint and saved to hoist's file once you trust it (`--trust-host-key` in scripts). A changed key always aborts and names the file and line to fix. `HOIST_KNOWN_HOSTS=<file>` replaces both files.

### Coming from the VS Code SFTP extension

hoist reads the `.vscode/sftp.json` of the SFTP extensions (liximomo/vscode-sftp, Natizyskunk/vscode-sftp, sftp-neo) without changes: a single object or an array, `profiles` and `defaultProfile`, comments and trailing commas. Without `.hoist/config.toml`, every command uses it directly; `hoist init --from-vscode` writes the same targets to `.hoist/config.toml` and offers to move plaintext passwords into the credential store. The extension's Upload is `hoist push <file>`, Download is `hoist get <path>`, Sync is `hoist push`, the Remote Explorer is `hoist browse`.

Target names: the slugged `name` (or `default`), `config-N` for unnamed array entries, the profile name for profiles (`<entry>-<profile>` inside arrays). sftp.json targets are always LIVE. `hoist status` prints the selected name.

| Field | hoist |
| --- | --- |
| `name`, `context`, `protocol`, `host`, `port`, `username`, `remotePath`, `ignore`, `ignoreFile`, `useTempFile`, `profiles`, `defaultProfile` | Used as they are (`context` is `local_root`, `remotePath` is `remote_root`). |
| `password` | Used, with a warning on every run while it is plaintext. |
| `privateKeyPath`, `passphrase` (string or `true`), `agent`, `sshConfigPath`, `connectTimeout` | Used (sftp only, apart from `connectTimeout`). |
| `secure` (`true`, `"control"`, `"implicit"`), `secureOptions.rejectUnauthorized`, `secureOptions.servername` | Used for FTP over TLS. |
| `interactiveAuth` | `true`: hoist asks you the questions. An array of answers is used, with a plaintext warning; `init --from-vscode` writes `interactive_auth = true` instead. |
| `hop` | Used as jump hosts: the top-level login is the first host, the last `hop` entry the server. A `privateKeyPath` inside `hop` names a key on the previous host, which hoist never reads (exit 2): put those hosts into `~/.ssh/config` with ProxyJump and local keys. |
| `uploadOnSave`, `watcher`, `downloadOnOpen`, `syncOption`, `remoteExplorer`, `openSsh`, `sshCustomParams`, `concurrency`, `limitOpenFilesOnRemote`, `remoteTimeOffsetInHours`, `passive` | Ignored on purpose: hoist replaces these workflows or already behaves that way. `hoist init --from-vscode` and `hoist doctor` list them; runs do not warn. |
| `filePerm`, `dirPerm` | Not honored, with a warning: new files and folders get the server's default mode; on SFTP a replaced file keeps its mode. |
| `algorithms`, `remote`, other `secureOptions`, `agent: "pageant"` | Not honored, with a warning that says what happens instead. |
| anything else | A warning names the unknown field (a typo such as `remotepath` is not read as `remotePath`). |

To run hoist from VS Code, add tasks that run in the integrated terminal, where push asks before it changes the server. `.vscode/tasks.json`:

```jsonc
{
  "version": "2.0.0",
  "tasks": [
    { "label": "hoist: status", "type": "shell", "command": "hoist status", "problemMatcher": [] },
    {
      "label": "hoist: push", "type": "shell", "command": "hoist push", "problemMatcher": [],
      "presentation": { "reveal": "always", "focus": true, "panel": "dedicated" }
    },
    {
      "label": "hoist: push current file", "type": "shell", "command": "hoist push \"${relativeFile}\"", "problemMatcher": [],
      "presentation": { "reveal": "always", "focus": true, "panel": "dedicated" }
    },
    {
      "label": "hoist: edit current file", "type": "shell", "command": "hoist edit \"${relativeFile}\"", "problemMatcher": [],
      "presentation": { "reveal": "always", "focus": true, "panel": "dedicated" }
    }
  ]
}
```

`hoist edit` takes a path below the remote root, so the last task fits when the workspace folder is the local root (no `context`). Keyboard shortcuts in `keybindings.json` (Preferences: Open Keyboard Shortcuts (JSON)):

```jsonc
[
  { "key": "ctrl+alt+h p", "command": "workbench.action.tasks.runTask", "args": "hoist: push" },
  { "key": "ctrl+alt+h s", "command": "workbench.action.tasks.runTask", "args": "hoist: status" }
]
```

Set `uploadOnSave` to `false` (or remove it) once hoist deploys the project, so the extension and hoist do not both write to the server.

## Commands

| Command | What it does |
| --- | --- |
| `hoist status [--since REF \| --since-date DATE \| --all] [-u] [--offline] [--porcelain] [--json] [paths...]` | List added (A), modified (M), deleted (D) and renamed (R) files after ignore rules. |
| `hoist push [--since REF \| --since-date DATE \| --all] [-u] [--delete] [--no-includes] [--fast] [--allow-risky] [--allow-mass-delete] [--allow-conflict-markers] [--no-cache] [-n] [--yes] [--plan \| --apply ID] [--force] [--show-diff] [--clean] [--json] [paths...]` | Check the server, back up, upload. Deletes only with `--delete`. |
| `hoist verify [--since REF \| --since-date DATE] [--ref REF] [--extra] [--fast] [--jobs N] [--json] [paths...]` | Compare the server with the files of HEAD. |
| `hoist pull [--theirs \| --ours] [--json] [paths...]` | Merge changes made on the server into the working tree (three-way, against the deployed commit). |
| `hoist get <paths...> [--yes] [--overwrite] [--json]` | Download files or folders from the server into the working tree as they are. |
| `hoist rollback [backup-id] [--list] [-n] [--yes] [--plan \| --apply ID] [--force] [--show-diff] [--json]` | Restore the server from a backup. |
| `hoist mark [commit] [--yes] [--plan \| --apply ID] [--force] [--json]` | Write the deploy marker for a commit once every file of it matches the server. |
| `hoist backup [paths...] [--exclude PATTERN]... [--full] [--jobs N] [--archive] [--to DIR] [--with-release] [--list] [--prune --keep N] [--json]` | Copy the server into a local snapshot. |
| `hoist restore [snapshot-id] [paths...] [--delete] [--exclude PATTERN]... [--fast] [-n] [--yes] [--plan \| --apply ID] [--from DIR] [--json]` | Put the server back to a snapshot. |
| `hoist clean [remote-dir] [-n] [--yes] [--prune] [--plan \| --apply ID]` | Remove temp files that interrupted runs left on the server; `--prune` old releases. |
| `hoist clean --ignored [paths...] [-n] [--yes] [--plan \| --apply ID] [--force] [--show-diff] [--allow-mass-delete] [--json]` | Remove files from git that the target's `ignore` patterns exclude and an earlier push left on the server, with a backup. |
| `hoist unlock [--yes]` | Show who holds the deploy lock and remove it. |
| `hoist doctor [--json]` | Check over HTTP(S) that the site does not serve `.hoist/` or risky files on the server. Needs `url`. |
| `hoist ls [remote-path]` | List a remote directory (paths are relative to the remote root unless they start with `/`). |
| `hoist edit [remote-path] [--from FILE] [--max-size SIZE] [--yes] [--allow-conflict-markers]` | Edit one server file in your editor; uploads it with a backup after a diff and confirmation. Without a path, pick the file on the server. |
| `hoist browse [remote-path]` | Navigate the server: `g` downloads, `e` edits, `n` creates a folder. |
| `hoist task run <task> [--yes] [--plan \| --apply ID] [--json]` | Run one task on an `ssh` target outside a deploy. |
| `hoist docroot [--yes] [--plan \| --apply ID]` | Replace a fixed web folder (`docroot`) by a link to the live release, once. |
| `hoist docroot --remove-old [name] [--force]` | Delete the folder `hoist docroot` set aside, for good; a person types its name. |
| `hoist init [--from-vscode] [--host H] [--user U] [--protocol P] [--port N] [--remote-root DIR] [--name NAME] [--env ENV] [--password-ref REF] [--force]` | Create `.hoist/config.toml` (asking for the server and letting you pick the remote folder) and add the private files to `.gitignore`. |
| `hoist demo [--scenario NAME] [--fast] [--keep] [--norc] [command \| shell]` | Try hoist on a sample project and a simulated server: from a menu, starting with a command, or in a shell. `--list` prints what there is to try. |
| `hoist update [--check] [--version X]` | Replace hoist with the latest release (or X) after checking it against the release's checksums. |
| `hoist version` | Print the version, commit and build date (also `--version`). |

Global flags: `-t/--target NAME`, `-c/--config FILE`, `--plain`. Commands that connect over SFTP or SSH also take `--trust-host-key`.

### Examples

```bash
# Upload a single file, like saving it in VS Code
hoist push wp-content/themes/acme/functions.php

# Everything since the last release tag, including deletions, without a terminal
hoist push --since v2.3.0 --delete --plan        # prints the plan and its id
hoist push --apply 3f9c2a1b

# Everything committed since the 1st of November
hoist status --since-date 2026-11-01

# Staging target, no questions
hoist -t staging push --yes

# Someone edited the server: look at it, then overwrite deliberately
hoist push --show-diff
hoist push --force

# Work in progress, not committed yet
hoist push -u

# Someone edited the server: merge their change, then push both
hoist pull
hoist push

# Is everything there, and is there anything extra?
hoist verify --extra

# Fix the server's .htaccess with a backup and a diff
hoist edit .htaccess

# Edit a file you have to find first
hoist edit

# What is on the server?
hoist ls wp-content/plugins
hoist browse

# The server already has v2.3.0 but no marker
hoist mark v2.3.0
```

## How a push works

### Which files?

- **Base.** The range runs from a base commit to HEAD. hoist picks the base in this order:
  1. `--since REF` (any ref; `--since remote` means the deploy marker and fails if there is none),
  2. `--since-date DATE`, the last commit on the branch before DATE (`2026-11-01`, `"2 weeks ago"`); hoist prints which commit that was,
  3. the commit in the server's deploy marker, if there is one,
  4. the merge-base of HEAD with `origin/main`, `origin/master`, `main` or `master`.

  `--since some-branch` also goes through the merge-base, so a diverged branch does not show its own changes inverted. The marker and `--since-date` commits are used as they are.
- **Uncommitted files** are included only with `-u/--uncommitted` (staged, unstaged and untracked-but-not-ignored).
- **Content** is read from the working tree, like the VS Code extension. hoist warns when a planned file has uncommitted edits, and the deploy marker records every path uploaded with content that is in no commit (see [Uncommitted uploads](#uncommitted-uploads)).
- **Paths.** `hoist push style.css templates/` uploads exactly those files or directories (recursively, ignore rules applied). Combined with `--since`, `--since-date` or `-u`, paths narrow the git changes instead.
- **`--all`** uploads every deployable file below the local root. Files that are already identical on the server are skipped.
- **Ignore rules**, gitignore syntax: `.git`, `.vscode` and `.hoist` always; the ignore file (`.gitignore` by default, `ignore_file`/`ignoreFile` to change it); the target's `ignore` patterns, relative to its local root.

  Files that belong in the repository but not on the customer's server, such as internal documentation or the Docker setup, go there too:

  ```toml
  ignore = ["/docs/", "/docker/", "/compose.yml", "/README.md", "/AGENTS.md"]
  ```

  Name folders and files rather than a blanket `*.md`: that also hides Markdown the application reads at runtime, and neither `push` nor `verify` would tell you it is missing. **Ignoring a path does not remove copies that are already on the server.** No `push` deletes them, also not with `--all` or `--delete`. See [Ignored files still on the server](#ignored-files-still-on-the-server).
- **Include patterns** (`include = ["/vendor/", "/dist/", "/config.production.php"]`) deploy files the ignore file excludes, such as Composer dependencies or built assets. They apply to explicit paths, `--all` and `verify`. A range only contains files git tracks, so after a rebuild a plain `push` would leave a stale `dist/` on the server:
  - Every range push compares include files with the **include manifest** hoist keeps on the server (`.hoist/includes.json`: the SHA-256, size and server time of every include file it uploaded, and a hash per folder). Local hashes are cached in `.hoist/cache/`, so unchanged files are not read again. Folders whose hash matches the manifest are skipped without listing them; changed and new files are uploaded.
  - A file the manifest records is trusted only if its folder's listing (taken when something else in the folder changed) still shows the recorded size and time; otherwise its content is compared. If the server copy differs from what hoist uploaded, the push stops with drift (exit 3) like any other file.
  - Include files hoist uploaded that are gone locally become delete candidates (removed with `--delete`). Server files hoist did not upload are never proposed for deletion.
  - Folders those deletes leave empty (a removed Composer package) are removed with them; the plan names them. A folder that still holds anything else, such as a file hoist did not upload, stays. `hoist rollback` recreates the removed folders.
  - The first push without a manifest compares include files with the server's files once (sizes, then content; `--fast`: sizes only) and writes the manifest. If the server already has them all, hoist only writes the manifest.
  - `push --all` treats include files the same way: it compares them with the manifest (or with the server's files when there is none yet) and records them. With `--no-includes` it uploads them like other files without the comparison, and still records them.
  - `--no-includes` leaves include files out of range pushes. `--with-includes` and `include_with_ranges` from earlier versions are accepted and change nothing.
  - Include files are backed up like everything else, and leaving them out does not make a push partial.
  - The target's own `ignore` patterns still win over `include`.
- **Symbolic links**, sockets and other non-regular files are never uploaded; the plan lists them as skipped with the reason (`symbolic link`), and `--json` and `--porcelain` include them.
- **Renames** upload the new path; the old path becomes a remote delete candidate.
- **Case-only renames** (`Foo.php` → `foo.php`) remove the old name in the same run, without `--delete`: the plan lists it under the deletes as `(old case of foo.php)`, selected, and it is backed up like any delete. hoist also finds old names this way when you push explicit paths: a server file next to an upload whose name differs only in case and that the local tree no longer has. Before deleting, hoist checks that the server lists both names separately; a server that ignores case keeps the file. A plan that would leave two names differing only in case on the server gets a warning.

### The deploy marker

After a complete push hoist writes `.hoist/deployed.json` below the remote root, with the commit, branch, time (UTC), user, hoist version, target and backup id, plus `.hoist/.htaccess` denying web access to the folder. The marker is the last thing a push writes. Runs that upload include files also write `.hoist/includes.json` (see include patterns above).

A push is complete when it deploys a whole range without path restrictions and nothing was deselected, or with `--all`. Pushes of explicit paths never move the marker's commit, because the server would then claim a commit it only partly has.

`status` and `push` read the marker and use its commit as the base; the target card shows it as `deployed <commit>`, or `deployed <commit> + 2 uncommitted files: a.php, b.php`. `status --offline` skips the connection. When the marker names a commit your clone does not have (a shallow CI checkout, an unpushed commit from a colleague), hoist stops and asks for a full fetch or `--since`.

### Uncommitted uploads

When a push uploads content that is in no commit (`-u`, explicit paths, or planned files with uncommitted edits), the marker lists those paths (`overlay`) with the hash of what was uploaded. Explicit-path pushes keep the marker's commit and only add to the list. The next push takes care of them:

- A listed file that git tracks is uploaded again from git, in its committed version (the working-tree version with `-u`). The plan shows it as `(was uncommitted)`.
- A listed file that is not in git is offered as a delete under the note "uploaded uncommitted, not in git", deselected, also with `--delete`. Select it in the review (space on its row) to delete it. Confirming without selecting it leaves the file on the server and removes it from the list, so hoist does not ask again. Cancelling keeps it listed.
- `--yes` and `--apply` never delete such files and keep them listed: they come up again until a person reviews a push.
- A listed file that someone changed on the server since the upload stops the push with drift (exit 3), like any other file. One that is gone from the server just drops from the list.
- `hoist rollback` puts the previous list back with the previous marker.

### Checking the server before a push

Before anything changes, hoist downloads every server file the push will overwrite or delete and compares it with the same file at the base commit. Added files that already exist on the server are compared too. Size only decides quickly that something differs; otherwise the content decides.

- Files whose server copy differs (drift) stop the push with exit 3. In a terminal the plan marks them and Upload stays disabled until you deselect them (↑ into the list, `space`) or merge them with `p`; `enter` on a row shows its diff. Plain output lists them; `--show-diff` adds unified diffs.
- A server copy that differs from the base only in its line endings is not drift: an editor or FTP client converted it, nobody edited it. The push goes ahead and replaces it with what git has, the plan names the file, and the backup keeps the original bytes for a rollback. Diffs leave line endings out too and name them in their first line. Include files, and files a rollback puts back, are known by checksum only and have to match exactly.
- `--force` uploads anyway.
- Right before the swap hoist looks again: after every file is staged under a temp name (or the new release is complete), it lists each folder of the run once more, asks FTP servers for the exact time (`MLST` or `MDTM`) of files written within the last minutes, and downloads only files neither can prove unchanged; on release targets it runs the checksums of `current/` again and reads `current` again. A file someone saved on the server during the review stops the run with exit 3 before anything goes live; run the push again to see the change, or `hoist pull` to merge it.
- Files that already have the new content are left out of the run.
- With explicit paths and no usable marker there is no base to compare with. hoist says so and only takes the backup. Files deployed through `include` are compared with the include manifest instead; those it does not record are only backed up.

### Two-phase upload

1. Every file is uploaded to `.<name>.hoist-<run id>.tmp` next to its target. If any upload fails or you press ctrl+c, hoist deletes all temp files and the folders it created for them. The site never changed.
2. Only when all uploads succeeded, hoist renames the temp files over their targets one after another, then runs the deletes, then writes the deploy marker. ctrl+c does not interrupt this phase. If a rename or delete fails, hoist puts back every file it already replaced or deleted from the backup and removes the files it created.

If the connection drops, hoist reconnects with the same credentials. In phase 1 it uploads the file again (up to three times, after 2, 5 and 10 seconds). In phase 2 it never repeats a step blindly: it checks whether the rename or delete happened, runs it once more only if it did not, and otherwise puts files back as above. The result lists every reconnect as a warning.

If putting files back fails as well, hoist lists those files and exits with 4; the backup still has every original. If only the marker cannot be written, the new files stay live and hoist says the marker is stale.

Killed runs can leave `.hoist-*.tmp` or `.tmp.bak` files behind. `push` notices them next to the files it plans to upload and offers to remove them (`--clean` does it without asking); `hoist clean` searches the whole remote root and is confirmed like a push (`--yes` on staging and dev, `--plan` and `--apply` on LIVE without a terminal). With `use_temp_file = false` hoist uploads directly in phase 2 and still restores on failure.

### Backups and rollback

The downloaded originals go to `.hoist/backups/<UTC time>-<target>/` with a `manifest.json` that records, per file, whether it existed, its size and SHA-256, whether the push overwrote, created or deleted it, the hash it wrote, and the previous deploy marker. Backups of runs that changed nothing are removed again. The folder is gitignored. Backups can contain credentials (`.env`, config files), so hoist keeps the folder readable by your user only (0700, files 0600; on Windows an access list for your user and SYSTEM).

```bash
hoist rollback --list                 # all backups with state, commit and what undid what
hoist rollback                        # newest completed push or edit of the target that was not rolled back
hoist rollback 20261210T093000Z-production
```

A rollback puts the originals back, removes the files the push created (and folders that end up empty) and restores the previous marker. It goes through the same check, review and confirmation as a push: if the server's marker belongs to a later deploy, or a file changed since the push, it stops with exit 3 unless `--force`. The rollback takes its own backup, so it can be undone with `hoist rollback <its id>`. Running `hoist rollback` again walks further back.

Backups are local. A rollback works on the machine that pushed, or in CI only if the job kept `.hoist/backups` as an artifact. Such an artifact contains the replaced server files, including any credentials among them; keep its retention short and its access restricted.

### Pulling server changes

`hoist pull` brings changes someone made on the server into your local files instead of overwriting them. It merges each changed file with `git merge-file`: the file at the deployed commit (the deploy marker) is the base, your working-tree file one side, the server's file the other.

- Without paths it finds the tracked files whose server copy differs from the deployed commit, the way `hoist verify` compares them (on release targets through the checksums of `current/`). With paths it handles exactly those; a file that exists only on the server is written only when you name it.
- Line endings do not count: a server copy that differs only in them is left alone, and a merge keeps the line endings of your local file, whatever the server's are.
- A clean merge updates the local file. A conflict writes git's markers (`<<<<<<< local`, `>>>>>>> server`) into it and exits 3. There are three ways on:
  - resolve the markers in the file, then push;
  - `hoist pull --theirs <path>` takes the server's version;
  - `hoist pull --ours <path>` puts back your file from before the conflict.

  Both options keep the file they replace, and say where it is when you edited it after the conflict. Without paths they apply to every unresolved file, and take that side for any other file that changed on the server. Until then `hoist pull` says the file still has markers, and a [push refuses it](#conflict-markers).
- Before a local file is written, its previous content goes to `.hoist/pulls/<time>-<target>/files/`, readable by you only; pull prints the folder.
- Without a marker, for a file that was not in the deployed commit, or for a file uploaded uncommitted that you changed since, there is no common base: only the regions where both sides differ become conflicts.
- Binary and minified files are never merged and exit 3: `hoist pull --theirs <path>` takes the server's version, `--ours` keeps yours.
- hoist records the server content it merged (`.hoist/pulls/pulled.json`) and keeps a copy of it (`.hoist/pulls/server/`, readable by you only). The next push expects that content on the server instead of reporting drift and uploads your merged file, as uploaded uncommitted until you commit it. If the server changed again since the pull, the push reports drift as usual. A second pull before the push merges against the copy, not the deployed commit, so a new server change next to the first one merges cleanly. The record and the copy of a file are dropped once a push replaced it.
- `p` in the push review does the same for one drifted file on filephase targets: a clean merge clears the drift and the push uploads the merged file (`enter` shows what came from the server); a conflict stops the push with exit 3 and leaves the markers in the file. Runs without a person never merge on their own.
- Pull never changes the server and needs no lock.

### Downloading server files

`hoist get <paths...>` copies files or folders from the server into the working tree as they are, like the VS Code extension's Download; `hoist pull` is the merge. Paths are local paths, mapped to the server like a push maps them.

- A folder follows the target's ignore rules; a file you name is downloaded anyway. `.git`, `.vscode`, `.hoist`, hoist's files on the server and links are left alone.
- hoist downloads everything first, then shows which local files it creates and overwrites and asks. Files that already match are left as they are.
- Overwriting a file whose content is in no commit (or any file outside git) needs your yes to a question that says so, or `--yes --overwrite`; `--yes` alone refuses (exit 2). The previous local files go to `.hoist/pulls/<time>-<target>/files/`.
- When the server's version of a deployed file differs from the deployed commit, hoist records it in the pulled record (see above), so the next push expects it on the server instead of reporting drift.
- `get` never changes the server and needs no lock. On release targets it reads the live release, and `shared/` for shared paths.

### Marking a server that was deployed another way

A server uploaded by hand or by another tool has no marker, so `--since remote` has nothing to start from. `hoist mark` (or `hoist mark <commit>`) compares every file of the commit with the server, like `hoist verify`, and writes the marker only when all of them match. A mismatch lists the differences and exits 3. `--force` writes the marker anyway after confirmation; the marker then says `"mark": "forced"` and `hoist status` shows it. The marker write is backed up, so `hoist rollback` puts the previous marker back.

### Editing a server file

`hoist edit .htaccess` downloads one file, opens it in `$VISUAL`, `$EDITOR`, `code --wait` (when VS Code is on PATH) or `vi`, and once the editor closes shows a diff and asks before uploading. Paths are relative to the remote root unless they start with `/`. Without a path, hoist lets you pick the file on the server. In `hoist browse`, `e` does the same for the file under the cursor.

- The copy lives in a private temp folder (`hoist-edit-*`, readable by you only) that hoist removes when it exits, also after ctrl+c or an editor error.
- In the review, **Edit again** (`e`) reopens the editor with your edits; plain mode asks `[u]pload, [e]dit again or [q]uit`.
- Right before uploading, hoist downloads the file again. If someone changed it since you opened it, nothing is uploaded (exit 3): hoist shows their change and keeps your edited copy in the temp folder so you can merge it.
- The upload is backed up like a push (kind `edit` in `hoist rollback --list`), so `hoist rollback` undoes it. The deploy marker does not move.
- If git tracks the file, a later push of it would report drift. hoist says so and offers to write the new content into your working tree too.
- `--from FILE` starts the editor from a local file instead of the server copy, also when the server file does not exist yet: `hoist edit .env --from .env.example` creates a missing shared `.env` on a release target.
- On a release target, paths of shared files edit `shared/<path>`; files inside a release are refused (push a new release instead).
- Refused: directories, files that do not exist yet (without `--from`), binary files, files below `.hoist/`, and files above `--max-size` (default 5 MiB). hoist edit needs a terminal; there is no `--json` mode.

VS Code keeps a local history of every file it saves, including the temp copy. To keep server files (passwords in `wp-config.php`, for example) out of it, add this to your user settings:

```json
"workbench.localHistory.exclude": { "**/hoist-edit-*/**": true }
```

### Snapshots and restore

`hoist backup` copies every file below the remote root (or only the given paths) into `.hoist/snapshots/<UTC time>-<target>/`, with a `manifest.json` that records the deploy marker on the server and, per file, size, modification time, permissions and SHA-256. Use it before risky changes or as a regular copy of a site that others edit too.

```bash
hoist backup                                     # the whole remote root
hoist backup --exclude /wp-content/cache/ --exclude '*.log'
hoist backup --list
hoist backup --prune --keep 5                    # keep the newest 5 complete snapshots
hoist restore --dry-run                          # what would change (connects)
hoist restore                                    # newest complete snapshot
hoist restore 20261210T093000Z-production wp-content/themes
```

- **Incremental.** Files whose size and modification time match the previous snapshot are hard-linked from it, so each snapshot is complete but only changed files are downloaded. `--full` downloads everything. FTP servers that report times to the minute can hide a same-size change within that minute; `--full` rules that out.
- **What is left out:** `.hoist/` folders, temp files of interrupted runs, symlinks (listed in the manifest) and whatever `--exclude` matches. The project's ignore rules do not apply.
- **Parallel:** `--jobs N` connections (default 4). Lower it if the host limits connections; hoist continues with fewer if it has to.
- **Failures:** files that fail are listed, the snapshot is kept but marked incomplete, and hoist exits with 1. `restore` never picks an incomplete snapshot on its own.
- `--archive` stores the snapshot as `<id>.tar.gz`; `--to DIR` (and `restore --from DIR`) uses another folder. Snapshots hold the server's secrets: the folder is readable by you only and ignores itself in git.

`hoist restore` compares the snapshot with the server (sizes, then content; `--fast` for sizes only) and uploads what is missing or different. With `--delete`, server files that are not in the snapshot are deleted too, except excluded paths and `.hoist/`. It runs like a push: review, confirmation, a backup of everything it replaces, the two-phase upload, and `hoist rollback` to undo it. Restoring the whole snapshot also puts back its deploy marker (or removes the marker if the snapshot had none); restoring paths leaves the marker alone.

### Verify

`hoist verify` compares the server with the committed files at HEAD (`--ref` picks another commit) and lists files that are missing or differ. Before it starts it says what it compares and how, e.g. `Comparing 812 files of 1a2b3c4 by content (whole tree; --since for a range, --fast for sizes only)`. Sizes come from one directory listing per folder. Files of equal size, and of a size that other line endings would explain, are downloaded and compared by content unless `--fast`. Files deployed through `include` are compared with the working tree. A file the deploy marker records as uploaded uncommitted is expected to hold what hoist uploaded: it is listed as "uploaded uncommitted, recorded" and is not a mismatch.

- Without `--since` or paths it checks every file of the commit, which takes a while on FTP: each download needs its own data connection. `--since remote` checks only what changed since the last deploy.
- `--since REF` / `--since-date DATE` checks only the files changed in that range, including that deleted files are gone from the server.
- Paths limit the check to those files or folders.
- Text files that differ only in their line endings (CRLF on the server, LF in git, or the other way round) match. hoist counts them apart and names the first five: `All 597 files match; 74 of them with other line endings`. With `--json` they are in `line_endings`, not in `problems`. `--fast` downloads nothing, so it can only say "different size, maybe only line endings" and exits 3.
- `--extra` also lists files that only exist on the server. Ignored folders (uploads, cache) and `.hoist/` are skipped. Files from git that the target ignores but the server still has are listed too, as a note: they change neither the result nor the exit code (see [Ignored files still on the server](#ignored-files-still-on-the-server)).
- `--jobs N` lists and downloads over N connections at once (default 4). If the host allows fewer, hoist continues with what it got.
- Without a terminal (`--plain`, a pipe, a log), progress appears on stderr after two seconds, about every tenth of the files: `Comparing with the server  120 of 812`.

Exit code 0 means everything matches, 3 means hoist found a difference.

### Ignored files still on the server

Say the internal documentation and the Docker setup went live with earlier pushes, and the target ignores them now:

```toml
ignore = ["/docs/", "/docker/", "/Dockerfile"]
```

```bash
hoist verify --extra                    # lists what is still there, changes nothing
hoist clean --ignored                   # plan, review, backup, then the deletes
hoist clean --ignored docs              # only below docs/ on the server
hoist clean --ignored --plan            # LIVE without a terminal: save the plan,
hoist clean --apply 3f9c2a1b            # then run exactly that plan
hoist rollback                          # put the files back
```

- Only files that git tracks and that the target's own `ignore` patterns exclude are removed. A `.env`, an upload in `docs/` or a log file stays, because git does not know it. Files that only `.gitignore` excludes and files an `include` pattern names stay too.
- Each copy is compared with every version git ever had of the file. If none matches, somebody may have edited it on the server: the run stops with exit 3, `--show-diff` shows the edit, `--force` removes the file anyway. To leave it there, deselect it in the review or name the other paths.
- Files that were deleted or renamed in git after they went live are listed as "no longer in git" and start deselected. Only a person removes them, by selecting the row itself.
- Folders that end up empty are removed, unless a placeholder such as `.gitkeep` was in them. `hoist rollback` recreates them.
- The deploy marker keeps its commit, so the next `push` and `status` work as before. The limits for [unusually many deletes](#unusually-many-deletes) apply.
- `.htaccess` or a config file you ignore to protect the server's version is removed as well if it equals a version in git. Deselect it, or name the paths you mean.
- On release targets the command only reports: the next `hoist push` builds a release without the files.

### PHP OPcache

PHP keeps compiled scripts in OPcache and checks the files for changes only every `opcache.revalidate_freq` seconds (on some hosts never, with `opcache.validate_timestamps=0`). Right after a deploy the site can therefore run old code, or a mix of old and new files. hoist says so in a muted line after any run that uploaded `.php` files. If the host does not revalidate, add the `opcache:reset` task to `after_switch`. On `ssh` targets it runs the command in `opcache_reset`; without that command, and on FTP and SFTP targets, hoist resets OPcache through `url` with the temporary PHP script described in [Tasks on FTP and SFTP hosts](#tasks-on-ftp-and-sftp-hosts). A web server without OPcache is fine (a note); one that refuses the reset (`opcache.restrict_api`) fails the task.

## Safety

### Confirmation and safety

- Every target is **LIVE** unless `env = "staging"` or `env = "dev"`. sftp.json targets are always LIVE. The target card at the top of every command shows which one you are on, LIVE in red.
- In a terminal, `push`, `rollback`, `restore`, `edit`, `mark` and `clean` show the plan and ask below it with two buttons. **Upload** has the focus: `enter` or `y` runs it, `esc` or `n` cancels. Keys you typed before the question appeared are thrown away. `↑` goes into the list: `space` selects or deselects a file or folder, `enter` shows a file's diff or opens a folder, `←` goes back to the folder and closes it, `v` opens all of them, `/` filters, `d` arms remote deletes, `p` merges the server's change into a drifted file (`hoist pull` for that file), `esc` goes back. When you have decided, the card stays in the terminal with the final selection.
- Without a terminal (CI, pipes, `--json`), staging and dev accept `--yes`. LIVE needs a saved plan: `--plan` checks the server, prints the plan and saves it with an id; `--apply <id>` runs exactly that plan within 24 hours. It refuses with exit 2 if the plan is unknown or expired or your files changed, and with exit 3 if the server changed. `--yes` alone is refused on LIVE. `--confirm-host` no longer exists and exits 2.
- Risky files start deselected on LIVE (`r` in the review, or `--allow-risky`).
- Remote deletes need `--delete` (or `d` in the review); `hoist clean --ignored` and `restore --delete` delete as their purpose. Deleting a file that is already gone counts as success.
- Unusually many deletes need one more step: `m` in the review, or `--allow-mass-delete` (see [Unusually many deletes](#unusually-many-deletes)).
- A file with unresolved conflict markers is not uploaded (see [Conflict markers](#conflict-markers)).
- `--dry-run` never opens a connection, so it shows the plan against the merge-base or `--since`, not the marker.
- When the server rejects the password, hoist asks for it once more in an interactive session.
- `ctrl+c` during phase 1 stops and cleans up; press it twice to quit immediately.

### Risky files

Some files rarely belong on a web server and leak data when it serves them. hoist marks these in every plan (`! risky: matches *.sql`):

`*.sql`, `*.sqlite`, `*.sqlite3`, `.env*`, `*.log`, `*.bak`, `*~`, `*.zip`, `*.tar`, `*.tar.*`, `*.tgz`, `*.gz`, `phpinfo.php`, `tests/`, `docker-compose*.yml`, `docker-compose*.yaml`, `Dockerfile`, `.DS_Store`, `*.pem`, `id_*`

- On LIVE targets risky files start deselected. Only `r` in the review selects them (space on a risky file's own row selects that one); selecting or deselecting a folder never does. `--allow-risky` keeps them selected (with `--plan` it is saved in the plan). Leaving them out does not make a push partial: the deploy marker still moves on.
- On staging and dev they are only marked.
- A target's `risky` patterns add to the list, `allow_risky` patterns take files off it (`allow_risky = [".env.example"]`).
- Files deployed through `include` patterns (vendor/, dist/) are checked only against the target's own `risky` patterns: dependency trees are full of `tests/` folders and archives, and leaving parts of them out would break them.

With `url` set on the target, `hoist doctor` checks what the site serves: it reads the server, then fetches `<url>/.hoist/deployed.json`, `<url>/.hoist/includes.json` and every risky file it found there (up to 50). A file the site returns with its content is exposed (exit 3); 401, 403, 404, 410 and redirects count as protected; anything else, such as a front controller answering 200 with a page, is reported as unclear. hoist fetches only URLs below `url` and never follows redirects. After a push, hoist also checks `<url>/.hoist/deployed.json` once and warns if the site serves it.

### Unusually many deletes

A push that deletes unusually many files usually has its base on the wrong branch or commit. hoist counts the deletes that will run (renames and case-only renames do not count; on release targets, files of the live release that the new one lacks, minus files that only moved and build output) and stops when there are more than `max_deletes` (default 50) or more than `max_deletes_percent` percent (default 20, and at least 10 deletes) of the files on the target. The target's files are those of the deploy marker's commit plus recorded include files, or the live release. Set either key to 0 to turn that check off.

- The plan shows `! 63 deletes: 30 % of the 204 files, unusually many · app/ 41, resources/ 22`.
- In the review, Upload stays disabled until `m` confirms the deletes; `d` leaves them out instead. A line prompt asks once more.
- `--yes`, `--plan` and `--apply` refuse with exit 2 unless `--allow-mass-delete` is given (with `--plan` it is saved in the plan). `--force` does not replace it.

### Conflict markers

A push does not upload a file with an unresolved conflict: a complete block of `<<<<<<<`, `=======` and `>>>>>>>` lines as git writes it, whether it comes from `hoist pull`, a `git merge` or a commit. A Markdown heading underlined with `=======` is no conflict. Include files, the output of a release build and `hoist edit` are checked too.

- The plan shows `! unresolved conflict markers, line 12` below the file. In the review, Upload stays disabled until you deselect it; the push is then partial, so the next one plans the file again.
- `--yes`, `--plan` and `--apply` refuse with exit 2 and name each file with its first line. Resolve it and run the command again; nothing else is needed.
- A file that contains markers on purpose gets through with `--allow-conflict-markers` (with `--plan` it is saved in the plan), or for good with `allow_conflict_markers = ["/docs/git/"]` on the target. `--force` does not replace it.
- `hoist edit` offers the editor again; without the review it keeps your edited copy and says where.
- `rollback` and `restore` are not checked: they put back what the server had.

### The deploy lock

Runs that change the server hold a lock in `.hoist/lock.json` with your user name, your machine's name, the process id, the command and when it expires. `push` (also `--apply`), `rollback`, `restore`, `mark`, `clean`, `task run`, `docroot` and new folders take it right after connecting and keep it until they finish; `hoist edit` takes it once the editor has closed. A second run on the same server stops with exit 1 and says who holds the lock, since when and for what (`--json`: `"result": "locked"`); the server is unchanged.

- The lock expires 5 minutes after it was last renewed. Runs renew it as they go, including while you look at the review. A lock left by a killed run is taken over by the next run once it has expired, with a warning.
- `hoist status` and `--plan` show a lock someone else holds; read-only commands (`status`, `verify`, `backup`, `ls`, `browse`) never lock.
- `hoist unlock` shows the holder and removes the lock after you confirm (`--yes` on staging and dev). On a LIVE target without a terminal it refuses; wait for the lock to expire.
- The lock is best effort: FTP cannot create a file only if it does not exist, so hoist writes the lock, then reads it back to check it won.

### Exit codes

| Code | Meaning |
| --- | --- |
| 0 | Success, or nothing to do. |
| 1 | Transfer, connection or auth failure, or another run holds the deploy lock. The server is unchanged or was restored. For `backup`: the snapshot is incomplete. See [Network failures](#network-failures). |
| 2 | Config, git range, missing marker, missing confirmation, or files with unresolved conflict markers. |
| 3 | Drift found by push or rollback, a verify mismatch, a file that `hoist doctor` found exposed, or files `hoist pull` could not merge (conflict markers written, binary or minified). Nothing changed on the server. |
| 4 | The server is inconsistent: a failed run could not put every file back, or an `after_switch` task failed after the files went live. See the listed files, tasks and the backup. |
| 130 | Aborted by the user (ctrl+c, esc or n at a question). |
| 129, 143 | Aborted because the terminal closed (SIGHUP) or hoist was told to stop (SIGTERM). On Windows, closing the console window or tab is 129. Like 130, the run stopped where nothing had changed yet; a run that already changed the server keeps 1 or 4. |

### Network failures

Reads (listings, sizes, downloads) that fail on the network are tried again up to three more times, after 1, 3 and 8 seconds, on a fresh session when the old one is gone: a reset or dropped connection, a timeout, a data connection the server refused or could not open (FTP `425`, passive ports), an FTP `421`/`426`/`450`/`451`, or a local address that went away (`can't assign requested address`, after a network or VPN change). Wrong passwords, missing permission, missing files and certificate problems are not retried. `ctrl+c` ends the wait at once. An FTP transfer that sees no traffic for 60 seconds counts as stalled and is retried.

When it still fails, hoist says what it was doing and why it probably failed instead of printing Go's error:

```
✗ The connection to the server failed while downloading www/wp-content/themes/acme/style.css (tried 4 times)
  This computer could not use its local network address ("can't assign requested address"); this happens right after a network change, while a VPN connects or disconnects, or when the computer runs out of local ports.
  Nothing on the server was changed.
  Check the network connection, VPN and firewall, then run the command again.
```

`--json` keeps the original error in `error`. A push repeats uploads to temp names the same way (they are not live yet) and never repeats a rename or delete without checking first whether it already happened. If it fails before the swap, the card says the live site is unchanged and lists temp files it could not remove (`hoist clean` removes them); if it fails during the swap, it says which files were restored, or how many are new and how many were put back, with the `hoist rollback` command.

## SSH targets

`protocol = "ssh"` needs an account with shell access; an SFTP-only account fails with a hint to use `sftp`. It reads `~/.ssh/config` and your SSH agent (see [SFTP and SSH logins](#sftp-and-ssh-logins)).

With the default `strategy` such a target deploys release folders: every push uploads a new folder below `releases/`, links `shared/` paths into it and switches the `current` symlink at once. `strategy = "filephase"` uploads in place over `ssh` instead and runs the same `before_switch`/`after_switch` tasks around the swap. In place, `before_switch` still sees the old code, so built-in tasks (migrations, composer, caches) belong in `after_switch` there.

```toml
[targets.production]
protocol = "ssh"
host = "shop"                      # alias from ~/.ssh/config
remote_root = "app"                # holds releases/, shared/, current and .hoist/
shared = [".env", "storage/"]      # trailing / = folder
public_dir = "public"              # web root is app/current/public
docroot = "~/public_html"          # only if the hosting panel cannot point at it

[targets.production.build]
tasks = ["composer:install", "assets"]
include = ["/public/build/"]
env = { SENTRY_AUTH_TOKEN = "env:SENTRY_AUTH_TOKEN" }

[targets.production.tasks]
before_switch = ["laravel:migrate"]
after_switch = ["laravel:optimize", "opcache:reset"]

[tasks.assets]
run = "npm ci && npm run build"
where = "local"
```

| Key | Default | Meaning |
| --- | --- | --- |
| `shared` | — | Paths kept in `shared/` across releases and linked into each one; a trailing `/` marks a folder. Not inside `.hoist/`, no overlaps. |
| `keep_releases` | 5 | Releases kept on the server, the live one included; at least 1. |
| `docroot` | — | A fixed web folder (`~/public_html`) that hoist replaces once with a link to `current/<public_dir>`. Must lie outside `remote_root`. |
| `transfer` | `auto` | `auto`, `tar` (stream a tar.gz) or `rsync` (needs key or agent logins, not `password`). |
| `php`, `composer` | `php`, `composer` | How tasks call PHP and Composer on the server. |
| `opcache_reset` | — | A command that resets PHP-FPM's OPcache (`php -r` does not). Without it `opcache:reset` resets OPcache through `url` with a temporary PHP script; one of the two is required. |
| `[targets.<name>.build]` | — | `tasks` run locally with `sh -c` in a clean checkout of HEAD (on Windows the `sh` of Git for Windows); `cache` folders survive between builds; `include` patterns add gitignored build output; `env` holds literals or secret references. |
| `[targets.<name>.tasks]` | — | Task names for `before_switch`, `after_switch` and `after_rollback`. |
| `[tasks.<name>]` (top level) | — | One of `run` (shell command), `php` (a PHP file in the project, see below) or `artisan` (`"db:seed --class=CouponSeeder"`); `where` (`remote` or `local`; build tasks must be `local`), `timeout` (`10m`), `on_failure` (`fail`, or `warn` in after hooks only), `destructive` (changes data, e.g. a migration). |

Built-in tasks: `composer:install` (also in `build`), `laravel:migrate` (destructive), `laravel:optimize`, `laravel:cache:clear`, `laravel:storage:link`, `laravel:queue:restart`, `opcache:reset`, `doctor` (needs `url`). Names with `:` are reserved for them. Without `after_rollback`, a rollback runs the cache tasks of `after_switch` (`laravel:optimize`, `laravel:cache:clear`, `opcache:reset`).

### What a release push does

`hoist push` compares the committed HEAD with the checksums of the live release (`.hoist/releases/<id>.sha256`), so the plan lists what the new release changes, deletes included; the release always holds the whole tree, there is nothing to select. After you confirm:

1. `build` tasks run locally in a clean checkout of HEAD (`git archive`) in the user cache folder; `cache` folders and Composer/npm caches survive between builds (`--no-cache` starts without them). `env` secret references are resolved only now and masked in all output.
2. The live release is copied on the server (`cp -a --reflink=auto`) and only changed files are sent as a tar.gz; the first release, or a failed copy, gets everything.
3. `shared` paths are linked in; a missing shared folder is created from the release's copy, a missing shared file stops the push before anything is uploaded (create it with `hoist edit .env --from .env.example`).
4. `before_switch` tasks run in the new release folder. A failure removes the release: the server is unchanged (exit 1).
5. `current` is switched atomically, the release recorded as active and the deploy marker written.
6. `after_switch` tasks run. A failed task stops the remaining ones, the release stays live and nothing rolls back (exit 4); `hoist rollback` switches back.
7. Releases beyond `keep_releases` are removed.

`-u` adds the working tree on top of HEAD; such a release gets a `-wip` id and the marker lists the uncommitted files. The next push over it asks first (exit 3 without a terminal unless `--force`). Explicit paths make a partial release: the live release plus those files from the working tree, without a build. Files edited on the server since their release block the push like drift; `--force` replaces them. A folder at `current` (a site deployed in place) stops with exit 2: deploy releases to a new `remote_root` and set `docroot` to the old folder (see below), or keep `strategy = "filephase"`. `--dry-run` and `--since` do not apply; `--plan`/`--apply` work and refuse a plan when the live release or the release settings changed.

`hoist rollback` reads the server, so it works without a local backup: without an argument it switches back to the release before the live one, with a release id to that release. It restores the marker and runs `after_rollback`.

Task output shows as a spinner with the last lines; plain output prints `==> [1/3] name` and the lines indented. hoist's own steps (the upload into a copy of the live release, the shared links, the switch of `current`, removed old releases) print a line each between the tasks. Full logs (mode 0600) go to `tasks/<hook>.log` in the run's backup folder. `--json` gains `release`, `previous_release`, `tasks`, `pruned` and `steps`.

### Other commands on release targets

- `status` shows the live release, its tasks and the docroot; `verify` checks the live release against the checksums recorded at push time (`sha256sum -c` on the server, no downloads) and skips shared paths; `mark` records the live release in the marker.
- `edit`, `browse` and `ls` start at the remote root and show where links point; only shared files can be edited. `backup` copies `shared/` and the marker (`--with-release` adds the live release); `restore` writes only below `shared/`.
- `clean` removes staging folders, temp links and leftovers; `--prune` also removes releases beyond `keep_releases`. `clean --ignored` changes nothing: it names the ignored files a release still holds (exit 2 for the live one), and the next push builds a release without them. It never removes the folder `hoist docroot` set aside, only lists it as kept. `doctor` checks the live web root.

### Docroot

Where the hosting panel serves a fixed folder such as `~/public_html`, set `docroot` and run `hoist docroot` once after the first release is live. The plan shows what the folder holds that the release does not (uploads belong in `shared`). hoist creates a link to `current/<public_dir>` under a temp name, renames the folder to `public_html.hoist-old-<id>` and renames the link into place; for an instant between the two renames the folder is missing. The old folder stays on the server: `hoist rollback <backup id>` puts it back.

Once you no longer need it, `hoist docroot --remove-old` deletes it. After that the docroot change can no longer be rolled back, so hoist asks more than usual:

- It first compares the folder with the live release (by checksum on the server) and with `shared/`, and lists the files found nowhere else, per top folder with a few examples: typically years of uploads never moved to `shared/`. If there are any, it stops with exit 3; copy what you need to `shared/`, or pass `--force` to remove them too.
- You confirm by typing the folder's name. There is no `--yes`, `--plan` or `--apply`, and without a terminal it exits 2.
- The removal goes through the gate like every change and leaves a backup manifest that records it; `hoist rollback` of that manifest explains that it cannot be undone. With several folders set aside, name the one to remove: `hoist docroot --remove-old public_html.hoist-old-3f9c2a1b`.

### Running a task

`hoist task run laravel:migrate` runs one task on the server outside a deploy: in the live release on release targets, in the remote root on filephase targets over `ssh` and through the temporary PHP script on FTP and SFTP targets. It takes the deploy lock, shows a plan card (destructive tasks say so), is confirmed like a push (`--yes` on staging and dev, `--plan`/`--apply` on LIVE without a terminal), streams the output and logs it, secrets masked, to `.hoist/logs/`. A failed task exits with 4; what it changed stays.

## Tasks on FTP and SFTP hosts

FTP, FTPS and SFTP-only accounts have no shell, but the web server runs PHP. With `url` set, such a target can run tasks around a push and with `hoist task run`: after you confirm, hoist uploads a temporary script `hoist-agent-<random>.php` into the web root, requests it through `url` and removes it when the run ends, also after a failure or ctrl+c. The plan card says so before you confirm; `--plan` uploads nothing.

```toml
[targets.staging]
protocol = "ftps"
host = "ftp.acme-shop.example"
remote_root = "/acme-shop"
public_dir = "public"
url = "https://staging.acme-shop.example/"   # serves remote_root/public_dir

[targets.staging.tasks]
after_switch = ["laravel:migrate", "warm", "opcache:reset"]

[tasks.warm]
php = "deploy/warm.php"          # returns function (array $ctx): int

[tasks.seed]
artisan = "db:seed --class=CouponSeeder"
destructive = true
```

- Allowed there: the `laravel:*` built-ins, `opcache:reset`, `doctor`, `php = "..."` and `artisan = "..."`. `run = "..."` and `composer:install` need a shell and stop with exit 2; run `composer install` locally and deploy `vendor/` with `include`.
- A `php` task is a file in the project that returns a function. It gets `$ctx['root']` (the project folder on the server) and `$ctx['env']` (`HOIST_COMMIT`, `HOIST_TARGET`, …), prints its output and returns the exit code.
- Artisan commands run inside the web server's PHP, not the CLI: hoist boots the app's console kernel with an empty request. They work where `exec` and `proc_open` are disabled, but under the web server's `max_execution_time` where `set_time_limit` is disabled. `laravel:storage:link` needs `symlink`.
- The script accepts only signed requests from this run for the tasks you confirmed, while the run holds the deploy lock; anything else gets a bare 404. It needs PHP 7.4 or later, running as a user that can write the uploaded folders, and dies 15 minutes after its last request.
- First hoist checks that the script runs. If `url` answers with PHP source, a redirect or an error, nothing has changed yet: fix `url` or `public_dir` (exit 1).
- If a proxy cuts a long request (502, 504), hoist reads the task's result from a status file in `.hoist/` over its own connection. If the result never shows up, the run says the outcome is unknown and exits 4.
- A script a killed run left behind shows up in `hoist doctor` and `hoist unlock`; `hoist clean` removes it.

## Scripts, CI and AI agents

### Output modes

- In a terminal: colors; everything is printed into the normal scrollback and only the question or progress at the bottom is redrawn. Nothing switches to a full-screen view.
- Piped, `TERM=dumb` or `--plain`: plain lines without escape codes, ASCII symbols; prompts fall back to the terminal (`/dev/tty`) when one exists.
- `NO_COLOR` (even empty) removes colors but keeps bold/reverse. `HOIST_COLOR_SCHEME=light|dark` overrides detection. `HOIST_ASCII=1` forces ASCII symbols.
- `hoist status --json` adds `lock` (owner, operation, acquired and expiry time) while another run holds the deploy lock.
- `hoist status --porcelain` prints `KIND<TAB>PATH` (renames: `R<TAB>OLD<TAB>NEW`; skipped files: `!<TAB>PATH<TAB>REASON`, such as `symbolic link`).
- `--json` on `status`, `push`, `verify`, `pull`, `rollback`, `backup`, `restore`, `clean --ignored` and `doctor` prints one JSON document on stdout and moves everything else to stderr. Prompts are off. Every document has `schema` (currently 1) and `command`; push and rollback add `result` (`complete`, `unchanged`, `restored`, `inconsistent`, `marker-failed`, `task-failed`, `drift`, `conflict`, `nothing`, `locked`, `error`), `exit_code`, `backup`, `marker_written`, `drift`, `identical`, `files`, `leftovers`, `warnings`, `includes` (include files a range push uploads; their entries and those in `files` and `deletes` carry `"include": true`), `include_check` (`mode`: `manifest`, `compare` or `off`, `unchanged`, `folders_listed`, `tampered`), `includes_written`, `case_clashes`, `risky_left_out` (risky files left out on LIVE), `mass_delete` (when the deletes pass the target's limit: `count`, `total`, `percent`, `folders`, `allowed`), `conflicts` (`path` and `line` of uploads with unresolved conflict markers, also in status), `removed_dirs` (empty folders removed after deletes of include files or ignored copies), and on release targets `release`, `previous_release`, `tasks` (`name`, `hook`, `status`: `done`, `failed`, `warned` or `skipped`, `exit_code`, `took_ms`, `error`, `tail` with secrets masked, `destructive`), `pruned` and `steps` (`step`: `release`, `shared`, `switch` or `prune`, `release`, `items`, `files`, `bytes`, `kept`, `took_ms`); filephase runs with tasks add `tasks` too; uploads that are risky carry `risky` (the pattern); a delete that belongs to a case-only rename carries `case_of` (the new path); verify adds `result` (`match`, `mismatch`), `checked`, `problems`, `extra`, `overlay` (files holding what the marker records as uploaded uncommitted) and, with `--extra`, `ignored` (files from git the target ignores and the server still has, `status: "ignored"`, `gone: true` when HEAD no longer has them). clean --ignored uses push's document with `command: "clean"`; its `deletes` carry `"ignored": true` and, for files no longer in git, `"gone": true`. restore uses push's document with `command: "restore"` and `snapshot`; mark uses it with `command: "mark"`, `commit` and `verify` (verify's document); `--plan` sets `result` to `planned` and adds `plan` (`id`, `expires_at`, `path`), `--apply` adds `plan_id`; backup prints `result` (`complete`, `incomplete`, `interrupted`, `error`), `exit_code` and `snapshot`, `--list` prints `snapshots` and `--prune` prints `removed`; pull prints `result` (`pulled`, `conflict`, `nothing`, `error`), `exit_code`, `base` (the deployed commit), `backup` (the folder of the previous local files) and `files` (`path`, `status`: `merged`, `conflict`, `unmergeable`, `theirs`, `ours`, `added`, `same`, `pulled`, `unchanged` or `missing`, `conflicts`, `line` (where the first conflict marker is), `reason`, `server_sha256`, `backup`, `edited` when `--theirs` or `--ours` replaced a file edited after the conflict); uploads the pulled record adds to a push carry `"pulled": true` in its plan files; doctor prints `url`, `result` (`ok`, `exposed`, `error`), `exit_code`, `checks` (`path`, `url`, `status`, `result`: `protected`, `exposed` or `unclear`, `note`) and `unchecked`. New fields may appear; existing ones keep their names and meaning within a schema version.

### CI

hoist runs without a terminal. Put the password in a CI secret and reference it with `env:`; the marker on the server tells each job what to deploy, so nothing has to be cached between jobs. The job needs the full git history so the marker commit resolves.

```toml
# .hoist/config.toml
[targets.production]
protocol = "ftps"
host = "ftp.example.com"
user = "web123"
remote_root = "httpdocs"
password = "env:HOIST_PASSWORD"
include = ["/vendor/"]
```

Unattended runs on a LIVE target take two steps: `--plan` saves exactly what will happen, `--apply <id>` runs it and refuses if anything changed in between (exit 2 for your side, exit 3 for the server). Put the approval between the two. The apply job must see the same commit and the same built files (include patterns are compared by content), so build in the plan job and pass the workspace on, or build deterministically.

GitHub Actions, with the apply job waiting for a reviewer through a protected environment:

```yaml
jobs:
  plan:
    runs-on: ubuntu-latest
    outputs:
      plan_id: ${{ steps.plan.outputs.id }}
    steps:
      - uses: actions/checkout@v4
        with:
          fetch-depth: 0              # the marker commit must be in the clone
      - uses: actions/setup-go@v5
        with: { go-version: stable }
      - run: go install github.com/rasalas/hoist@latest
      - run: composer install --no-dev --optimize-autoloader
      - id: plan
        run: |
          hoist push --since remote --delete --plan --json > plan.json
          echo "id=$(jq -r .plan.id plan.json)" >> "$GITHUB_OUTPUT"
        env:
          HOIST_PASSWORD: ${{ secrets.HOIST_PASSWORD }}
      - uses: actions/upload-artifact@v4
        with:
          name: hoist-plan
          include-hidden-files: true
          path: |
            plan.json
            .hoist/plans/
            vendor/

  apply:
    needs: plan
    runs-on: ubuntu-latest
    environment: production           # required reviewers read plan.json first
    steps:
      - uses: actions/checkout@v4
        with:
          fetch-depth: 0
      - uses: actions/setup-go@v5
        with: { go-version: stable }
      - run: go install github.com/rasalas/hoist@latest
      - uses: actions/download-artifact@v4
        with: { name: hoist-plan }
      - run: hoist push --apply ${{ needs.plan.outputs.plan_id }} --json > hoist.json
        env:
          HOIST_PASSWORD: ${{ secrets.HOIST_PASSWORD }}
      - uses: actions/upload-artifact@v4
        if: always()
        with:
          name: hoist-backup
          include-hidden-files: true
          path: |
            hoist.json
            .hoist/backups/
```

GitLab CI, with a manual apply job:

```yaml
stages: [plan, deploy]

plan:
  stage: plan
  image: golang:1.27
  variables:
    GIT_DEPTH: 0                      # full history for the marker commit
  script:
    - apt-get update -qq && apt-get install -qq -y jq
    - go install github.com/rasalas/hoist@latest
    - hoist push --since remote --delete --plan --json > plan.json
    - echo "PLAN_ID=$(jq -r .plan.id plan.json)" > plan.env
  artifacts:
    paths: [plan.json, .hoist/plans/]
    reports:
      dotenv: plan.env
  rules:
    - if: $CI_COMMIT_BRANCH == "main"

deploy:
  stage: deploy
  image: golang:1.27
  needs: [plan]
  when: manual                        # someone reads plan.json, then starts this job
  variables:
    GIT_DEPTH: 0
  script:
    - go install github.com/rasalas/hoist@latest
    - hoist push --apply "$PLAN_ID" --json > hoist.json
  artifacts:
    when: always
    paths: [hoist.json, .hoist/backups/]
  rules:
    - if: $CI_COMMIT_BRANCH == "main"
```

`HOIST_PASSWORD` is a masked CI variable. A plan is valid for 24 hours. For the first deploy there is no marker yet, so `--since remote` stops with exit 2: run `hoist mark` once if the server already has a known commit, or deploy once with `--since <ref>`, `--since-date` or `--all`. Staging and dev targets can skip the plan and use `hoist push --since remote --yes`. SFTP in CI needs the host key, either in `known_hosts` or with `--trust-host-key` on the first run.

### Using hoist from an AI agent

An agent runs hoist without a terminal, so hoist never asks it anything: staging and dev need `--yes`, LIVE needs a plan that a person has seen. Give the agent this loop:

1. `hoist status --json` and `hoist verify --json` are read-only and safe to run at any time. `hoist pull --json` changes only local files (with a backup); run it when the person asks to take over server changes, and show them conflicts instead of resolving them silently.
2. `hoist push --plan --json` (or `rollback`, `restore`, `mark`) checks the server and saves the plan. Show the person the files, deletes and drift from that document, and the plan id.
3. Only after the person agrees: `hoist push --apply <id> --json`.
4. Exit 2 from `--apply` means your side changed (files, HEAD, config) or the plan expired: make a new plan and ask again. Exit 3 means the server changed since the plan, or files differ from what hoist expected: stop and show the person `--show-diff` output. Never add `--force` on your own. Exit 2 with "refusing to delete N files" means the plan deletes unusually many: show the person the deletes and the base; add `--allow-mass-delete` to the `--plan` only when they confirm it. `"result": "conflict"` means files still have conflict markers: show the person `conflicts`, and never add `--allow-conflict-markers` on your own.
5. Exit 4 means the server is in a mixed state: report the listed files and the backup id; `hoist rollback <id>` is the person's call.

`hoist edit` needs an editor and a terminal and refuses to run without one. `--confirm-host` is gone; `--yes` does not confirm LIVE targets. Plan ids let anyone with the project folder run that plan for 24 hours, so do not paste them anywhere public.

## Update

```bash
hoist update            # the latest release
hoist update --check    # only say whether there is one
hoist update --version 0.3.1
```

hoist update downloads the archive for your system from the GitHub release, checks its SHA-256 against the release's `checksums.txt` and swaps the binary in place. A hoist installed with Homebrew or `go install` is updated by that tool; hoist update prints the command. If the binary sits in a folder you cannot write, it says so instead of asking for sudo.

After a command in a terminal, a release build mentions a newer release at most once a day, on stderr. It never does in CI (`CI` set), with `--json` or `--porcelain`, without a terminal or in `hoist demo`; `HOIST_NO_UPDATE_CHECK=1` turns it off.

## Development

```bash
make test                                      # go vet, gofmt and the unit tests (no network)
go test -tags integration -p 1 ./...           # also FTP/FTPS/SFTP/SSH against local Docker containers
```

[CONTRIBUTING.md](CONTRIBUTING.md) covers the integration servers, trying hoist by hand against them, the screenshots and commit messages. Design decisions: [docs/decisions](docs/decisions). Vocabulary: [GLOSSARY.md](GLOSSARY.md). Security issues: [SECURITY.md](SECURITY.md).
