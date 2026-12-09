# 001. hoist.toml with secret references, sftp.json as fallback

**Status:** Accepted; file location superseded by [009](009-hoist-directory.md)

## Context

Client projects already carry `.vscode/sftp.json`, usually with a plaintext password. hoist needs its own config for things sftp.json cannot express (environment, TLS verification, local root naming), and it must not spread plaintext passwords further. DESIGN.md mentions `.hoist.yaml`; the brief asked for `hoist.toml`.

## Decision

hoist reads `hoist.toml` first and `.vscode/sftp.json` only when no hoist.toml exists, searching upward to the git root. In hoist.toml, `password` and `passphrase` accept only references (`keychain:`, `pass://`, `env:`); a plaintext value is a config error. `hoist init --from-vscode` converts sftp.json, replaces plaintext passwords with `keychain:hoist/<user>@<host>` and offers to move the value into the Keychain. TOML was chosen over YAML for its unambiguous typing, and its decoder reports unknown keys, which catches typos like `pasword`.

## Consequences

hoist.toml contains host and user names but no secrets, so it can be committed. Projects that keep using sftp.json still work, with a warning on every plaintext password use.
