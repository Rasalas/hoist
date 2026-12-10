# 034. SSH transport: ~/.ssh/config, agent and a shell client

**Status:** Accepted

## Context

Stage 3 deploys release folders and runs tasks (composer, migrations) over SSH. That needs commands on the server, not only SFTP, and logins the way `ssh` does them: host aliases, ProxyJump, keys in an agent (often one that asks for a touch or an approval, such as Proton Pass or a TouchID agent). The SFTP code so far knew a private key and a password only. Some hosting accounts allow SFTP but no shell.

## Decision

- One SSH dialer (`internal/remote/sshdial.go`) serves `sftp` and the new protocol `ssh`. Pure Go: `x/crypto/ssh` and `pkg/sftp`, no `ssh` binary and no ControlMaster.
- `~/.ssh/config` is read with `github.com/kevinburke/ssh_config` for HostName, User, Port, IdentityFile, IdentitiesOnly, IdentityAgent, ProxyJump, UserKnownHostsFile and ServerAliveInterval/CountMax. The target's `host` is the lookup key; an explicit `port` or `user` in config.toml wins. A file the library cannot parse (e.g. `Match exec`) is skipped with a warning. `ProxyCommand` is refused with a hint to use ProxyJump instead of being ignored, since ignoring it would connect somewhere else. `HOIST_SSH_CONFIG=<file>` replaces the file, `none` turns it off (tests set it).
- ProxyJump hops are dialled in process, each with its own `~/.ssh/config` entry, host key check and public keys; the target's password is never offered to a hop.
- Public keys are offered in one round, in this order: the target's `private_key`, the agent's keys, then the IdentityFiles (default `~/.ssh/id_ed25519`, `id_ecdsa`, `id_rsa`). Password and keyboard-interactive come last, and the password is still resolved only when the server asks. The agent socket is IdentityAgent (`none`, `~`, `$VAR`) or `SSH_AUTH_SOCK`, read through `Options.Getenv`. With IdentitiesOnly, the agent offers only keys whose public half matches an IdentityFile (`<file>.pub` or the key itself). Encrypted IdentityFiles are skipped and named in the login error; they work through the agent.
- Connecting has `Options.Timeout` (20 s); the SSH login gets `Options.AuthTimeout` (90 s) when an agent is in play, since its approval prompt can take a while.
- Host keys use the existing `remote.HostKeys` rules for every hop. UserKnownHostsFile replaces `~/.ssh/known_hosts` as a read source unless `HOIST_KNOWN_HOSTS` is set.
- Protocol `ssh` returns a `remote.ShellClient`: the `Client` methods over SFTP plus `Exec` (exit code, streaming stdin/stdout/stderr, ctx cancel kills the session), `Symlink`, `ReadLink` and `PosixRename`, all over one connection. `remote.AsShell` finds it through `Reconnecting`; only `ReadLink` redials there. Dialing probes the shell with an `echo`; an SFTP-only account fails with "use protocol = \"sftp\"".
- `remotetest.ShellMem` is Mem with symlinks and a pluggable `Run` for commands. Unit tests run an in-process SSH server with an `agent.NewKeyring()` on a temp socket; the Docker server on port 2223 has a shell, the one on 2222 stays SFTP-only.

## Consequences

`sftp` targets now follow `~/.ssh/config` and use the agent too, like `sftp(1)` does. A target that used to log in with a password tries the agent's keys first; a server with a low MaxAuthTries can then disconnect before the password, which IdentitiesOnly or `IdentityAgent none` for that host fixes. The login error says so when the server reports too many authentication failures or a login fails after agent keys were offered. `ExecOptions.Env` travels on the command line, so it must not carry secrets. Windows agent pipes are not supported yet.
