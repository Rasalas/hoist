# 003. Plain "ftp" targets try TLS first

**Status:** Accepted

## Context

Most sftp.json files say `protocol: ftp` even when the host supports explicit FTPS. Shared hosts often present a certificate for the provider's name, not the customer's domain.

## Decision

For `protocol = "ftp"` hoist tries explicit TLS with certificate verification, then explicit TLS without verification (warning), then plaintext (warning) only if the server refuses `AUTH TLS`. The TLS handshake is forced with `NOOP` before the password is requested. `ftps` and `ftps-implicit` never fall back; they verify unless `tls_verify = false`.

## Consequences

Encrypted-but-unverified beats plaintext for passive eavesdroppers but not for an active attacker; the warning says so. Users who need strict verification set `protocol = "ftps"`.
