# 051. Every sftp.json field accounted for, and hoist get

**Status:** Accepted

## Context

Most projects that would use hoist already have a `.vscode/sftp.json` for the VS Code SFTP extension (Natizyskunk/vscode-sftp, a fork of liximomo/vscode-sftp). hoist read a dozen of its fields and dropped the rest without a word, so a config that relied on `hop`, `agent`, `connectTimeout` or `interactiveAuth` failed in ways that did not point at the cause, and a config with `filePerm` deployed with other permissions than the extension would have set. The extension also has a Download command that copies server files into the workspace; hoist had only `hoist pull`, which merges and needs git.

The field list comes from the extension's JSON schemas (`schema/definitions.json`, `sftp.schema.json`, `ftp.schema.json`), its Joi validator (`src/modules/config.ts`, which also accepts `passive`) and its wiki; `hop` semantics from `src/core/remote-client/sshClient.ts` and the README's "Connection Hopping".

## Decision

### Every field is honored, ignored on purpose, or warned about

`internal/config/vsfields.go` lists every documented field with its handling:

| Handling | Fields |
| --- | --- |
| Honored | `name`, `context`, `protocol`, `host`, `port`, `username`, `password`, `remotePath`, `privateKeyPath`, `passphrase`, `secure`, `secureOptions.rejectUnauthorized`, `secureOptions.servername`, `ignore`, `ignoreFile`, `useTempFile`, `profiles`, `defaultProfile`, `connectTimeout`, `sshConfigPath`, `agent`, `interactiveAuth`, `hop` |
| Ignored on purpose (hoist replaces the workflow) | `uploadOnSave`, `watcher`, `downloadOnOpen`, `syncOption`, `remoteExplorer`, `openSsh`, `sshCustomParams`, `concurrency`, `limitOpenFilesOnRemote`, `remoteTimeOffsetInHours`, `passive` |
| Not honored, warned about on every run | `filePerm`, `dirPerm`, `algorithms`, `remote`, `secureOptions` keys other than the two above, `agent: "pageant"`; in a hop entry `remotePath`, `connectTimeout`, `sshConfigPath` |
| Unknown | anything else: a warning naming the key, with "did you mean" for a case-only typo |

- Ignored-on-purpose fields never warn on a run: nearly every sftp.json sets `uploadOnSave`. `hoist init --from-vscode` and `hoist doctor` (also in `--json` as `vscode_ignored`) list them with the reason.
- Only exact-case names are read. `encoding/json` matches struct fields regardless of case, so a stray `"remotepath"` would have replaced `remotePath`; the extension (JavaScript) ignores it, and so does hoist now, with a warning.
- `privateKeyPath`, `passphrase`, `agent`, `interactiveAuth` and `sshConfigPath` only apply to `sftp`, like in the extension; on FTP they warn instead of failing the config. `hop` on FTP is exit 2.
- `concurrency`: a push uploads over one connection in the order the two-phase swap needs; parallel uploads would not make it safer and the swap is what keeps the site consistent. `hoist backup --jobs` is the only parallel transfer. `limitOpenFilesOnRemote`: hoist holds one remote file open per connection. `remoteTimeOffsetInHours`: hoist compares sizes and content, never times (the extension has the option commented out itself). `passive`: the extension's FTP library only knows passive mode, and so does hoist. `openSsh`: the two-phase upload already renames into place, with `posix-rename` on OpenSSH.
- **filePerm and dirPerm are warned about, not honored, in this round.** Honoring them means a chmod per uploaded file and created folder inside the engine (never outside the gate), a `Chmod` on `remote.Client` for SFTP and `SITE CHMOD` for FTP, and backups and rollback that restore modes as well as content. Until then the warning says what happens instead: new files and folders get the server's default mode; on SFTP a replaced file keeps its mode.
- `algorithms`: Go's x/crypto offers modern algorithms only; a server that needs the old ones the extension lists refuses the login, which the warning predicts.

### Connection fields, also in config.toml

`connectTimeout` (milliseconds) becomes `connect_timeout` (a Go duration, as `timeout` of tasks, ADR 037), for every protocol; the default stays 20 s. `sshConfigPath` becomes `ssh_config` (absolute or `~/`), read instead of `~/.ssh/config`; `HOIST_SSH_CONFIG` still wins, so tests and agents keep their scratch file. `agent` becomes `agent`, the socket path that replaces `SSH_AUTH_SOCK` and IdentityAgent. **Pageant is not supported**: hoist speaks the OpenSSH agent protocol over a socket; `agent: "pageant"` warns and the login uses the default agent, and `agent = "pageant"` in config.toml is exit 2.

### hop

In sftp.json the top-level login is the **first** host and the last `hop` entry the **target**, the reverse of ProxyJump. hoist maps it onto `[[targets.X.jump]]` tables (first hop first), each with `host`, `port`, `user`, `password` (reference), `private_key`, `passphrase`, `agent` and `interactive_auth`; the last hop entry's login becomes the target's, `remotePath` stays the target's. Explicit jumps replace the ProxyJump of the ssh config; ~/.ssh/config still applies to each jump's name (HostName, IdentityFile, known hosts). Every hop gets its own host-key check, and its password goes through the same resolution and warnings as the target's (ADR 002), stored under `keychain:hoist/<user>@<host>`.

**A hop entry's `privateKeyPath` is refused (exit 2).** The extension reads that key from the previous host over SFTP. hoist never reads private keys from a server: that would make a jump host's file system part of the login's trust, and a key on a shared bastion is exactly what ProxyJump with a local key avoids. The error points to ProxyJump in `~/.ssh/config`.

When a login is rejected and someone can be asked, the secret asked last is the one asked again; logins run one after the other, so that is the one the server refused.

### interactiveAuth

`interactiveAuth: true` (`interactive_auth = true`) sends keyboard-interactive questions other than the password to the person through the same prompt as passwords, without the option to save (a second factor changes). Password questions still use the target's password resolution. The login timeout holds while the person answers. Without anyone to ask (`--json` without a terminal, CI) the login fails with the question named and "run hoist in a terminal"; nothing guesses.

**An array of predefined answers is honored from sftp.json with a plaintext warning**, like a plaintext password: the answers go to the questions in order before anyone is asked. `hoist init --from-vscode` never writes them: it sets `interactive_auth = true`, so hoist asks, and says that the answers stayed in sftp.json. config.toml has no field for answers; a static answer is a password and belongs in `password`.

### hoist get

`hoist get <paths...>` is the extension's Download: server files into the working tree as they are, no git, no merge.

- Paths are local, mapped like push maps them: local root to remote root; on a release target the live release, and `shared/` for shared paths, after `needLive`. A path outside the local root, under `.git`, `.vscode` or `.hoist`, or reserved on the server (`meta.IsReserved`) is exit 2, and so is a path the server does not have.
- A folder is walked with the target's ignore rules; a file named on the command line is downloaded even when they would skip it. Hoist's own server files and leftovers are skipped silently, links are skipped and listed (on a release target, the links into `shared/`).
- Everything is downloaded first into an owner-only staging folder under `.hoist/pulls/`. Only then does hoist know which local files it creates, overwrites or leaves because they already match, and the question names exactly that. The cost is that a large folder is downloaded before the question; the working tree is never half-written by a run the person then declines.
- **Content in no commit is protected.** A local file whose content differs from HEAD's (or any local file outside git) counts as unsaved. The person's yes to a question that says so overwrites it; without a person, `--yes` refuses (exit 2) unless `--overwrite` is given too. Every overwritten file's previous content is kept in `.hoist/pulls/<time>-<target>/files/`, like pull's backups.
- `get` only reads the server: no gate, no lock. It writes the working tree only after the confirmation, file by file; ctrl+c before that leaves it untouched (exit 130), during it leaves the written files written and reports the rest as `pending`.
- `--json` reports `command: "get"`, `result` (`downloaded`, `nothing`, `error`), per file `status` (`created`, `overwritten`, `same`, `pending`), `unsaved`, `backup`, `recorded`, plus `skipped` and `ignored`. It runs in `hoist demo` like every command inside the sample project.

### The pulled record after get

After `get`, the working tree holds the server's version as an uncommitted change. Without a record, committing it and pushing would stop on drift for every file whose server content is not the deployed commit's, although the person just took exactly that content. So **get records a written file in the pulled record (ADR 045) when the server content differs from what hoist expects there**: an existing record entry, else the overlay entry, else the file at the marker's commit (HEAD without a usable marker). Only paths push deploys are recorded (not ignored, not include-only, not shared). Files that match the deployed commit are not recorded: they are not drift, and recording them would make the next push upload and the record copy every file of a large folder download. The recorded content is kept in `.hoist/pulls/server/` as pull's base, which is correct: it is the common ancestor of any later local edit and server change. Without git nothing is recorded.

## Consequences

An existing sftp.json either works with hoist or says why not, field by field, and `hoist init --from-vscode` carries everything hoist honors into config.toml without a secret. Bastion setups written with `hop` work as long as their keys are local. `hoist get` gives extension users the Download they are used to, with a question in front of every overwrite and the next push aware of what they took. filePerm/dirPerm, `algorithms` and Pageant remain open; each is a warning until someone needs it.
