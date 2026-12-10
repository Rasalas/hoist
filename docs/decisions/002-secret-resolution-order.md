# 002. Secret resolution order and credential store writes

**Status:** Accepted

## Context

Passwords can live in the macOS Keychain, Proton Pass, environment variables or (legacy) sftp.json. A password typed at the prompt should be usable next time without the user editing config.

## Decision

Order: explicit reference in the config, then plaintext from sftp.json (with a warning), then the implicit Keychain item `hoist/<user>@<host>`, then an interactive prompt. A failing explicit reference falls through instead of aborting. Each secret is asked at most once per process. A prompted password is written to the Keychain only if the user opts in and only after the server accepted the login; the value goes to `security -i` on stdin so it never appears in a process list. `pass://` references are passed verbatim to `pass-cli item view`.

## Consequences

Storing once makes later runs silent without config changes. hoist never writes secrets anywhere except the Keychain. Rejected passwords are not re-prompted within the same run (see README open points).

## Amendment: Windows and Linux (2026-12)

The implicit store is the operating system's credential store, not only the macOS Keychain. `keychain:<service>/<account>` references and the implicit item `hoist/<user>@<host>` map to:

- **macOS:** the Keychain through `security`, unchanged; a saved value still goes to `security -i` on stdin.
- **Windows:** the Credential Manager (generic credential `<service>:<account>`).
- **Linux and the BSDs:** the Secret Service over D-Bus (GNOME Keyring, KWallet).

Windows and Linux go through `github.com/zalando/go-keyring`, which needs no cgo, so release builds stay `CGO_ENABLED=0`. Its macOS backend passes the password on the command line, so hoist keeps its own `security -i` path there.

When the store cannot be reached (a headless Linux without a D-Bus session or Secret Service), the implicit lookup reports it as unavailable in the prompt, and the prompt offers no saving; `env:`, `pass://` and the prompt work as before. Secrets never fall back to a file.

The store is injected (`app.Runtime.SecretStore`, `secret.Store`): the process gets the platform's, tests and the demo get none, so no test reads or writes a real store.
