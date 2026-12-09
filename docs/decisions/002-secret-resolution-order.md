# 002. Secret resolution order and Keychain writes

**Status:** Accepted

## Context

Passwords can live in the macOS Keychain, Proton Pass, environment variables or (legacy) sftp.json. A password typed at the prompt should be usable next time without the user editing config.

## Decision

Order: explicit reference in the config, then plaintext from sftp.json (with a warning), then the implicit Keychain item `hoist/<user>@<host>`, then an interactive prompt. A failing explicit reference falls through instead of aborting. Each secret is asked at most once per process. A prompted password is written to the Keychain only if the user opts in and only after the server accepted the login; the value goes to `security -i` on stdin so it never appears in a process list. `pass://` references are passed verbatim to `pass-cli item view`.

## Consequences

Storing once makes later runs silent without config changes. hoist never writes secrets anywhere except the Keychain. Rejected passwords are not re-prompted within the same run (see README open points).
