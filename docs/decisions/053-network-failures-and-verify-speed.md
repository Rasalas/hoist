# 053. Network failures, verify speed and the TLS server name

**Status:** Accepted

## Context

The first real deploy with hoist 0.1.0 (Pure-FTPd, explicit TLS) showed three problems.

- `hoist verify` without `--since`, in `--plain` mode behind a pipe, ran for over two minutes without output and was aborted. It checks the whole tree of the deployed commit: sizes from one listing per folder, then a download of every file of equal size, one at a time over one connection. Each FTP download costs several round trips (PASV, the data connection, its TLS handshake, RETR, the final reply). Its progress was a `Busy` event, which only the animated live region shows.
- A verify ended with a raw Go error: `read tcp …: read: can't assign requested address` (EADDRNOTAVAIL, caused by the user's machine). `remote.Reconnecting` (ADR 031) redialled once for a dropped session only: timeouts, unavailable local addresses, refused data connections and FTP `425` were not retried, there was no backoff, and the error reached the user as it was. FTP connections had no deadline after the login, so a stalled transfer could hang for good.
- The warning that suggests `tls_server_name` when the certificate names another host helped, but the user had to edit the config by hand.

Checking the push path for the same failures found that ADR 031's retries never ran in real pushes: the engine looked for `remote.Redialer` on its client, and the app hands it a wrapper that hid `Reconnect`. The card of a failed phase 1 also always said the temp files were removed, even when it could not remove them.

## Decision

**Progress without a terminal.** `Busy` carries `Done` and `Total`. Without a live region the human presenter prints counted progress on stderr: nothing for the first two seconds, then a line per tenth done or every ten seconds. `--json` and `--porcelain` output stays as it is.

**What verify compares.** Before comparing, verify and mark print one line with the number of files, the commit or range, and how: by content, by size only or by checksum on the server; for the whole tree it names `--since` and `--fast`. The result card keeps saying "sizes only" when only sizes were compared.

**Parallel compare.** `deploy.Verify` lists folders and downloads equal-size files over `--jobs` connections (default 4, like `hoist backup`), opened on demand, reused for both steps and wrapped in `Reconnecting`. When the server refuses more connections, it continues with fewer. Only the main connection renews the deploy lock (mark, restore), between its own steps. pull and restore compare the same way. With 400 files and every byte from the server delayed by 20 ms, four connections are 3.7 times as fast as one on all Docker servers (FTPS one connection 57 s, four 15 s; plain FTP 28 s and 7.6 s; SFTP 37 s and 10 s).

Rejected for now:
- Server-side hashes (`HASH`, `XSHA256`): none of the Docker servers offers them (pure-ftpd never does; ProFTPD only with mod_digest), and the host that prompted this runs pure-ftpd. Release targets already compare with `sha256sum` on the server (ADR 039).
- Reusing a cache of remote hashes keyed by size and modification time: verify would then claim content it did not read. The hash cache stays for local files.

**Transient network errors.** `remote.Transient` decides what may go away on the next attempt: lost, reset or aborted connections, timeouts, refused connections, EADDRNOTAVAIL, unreachable networks, temporary DNS failures, and the FTP replies 421, 425, 426, 450 and 451. Login failures, permission, missing files, other FTP 5xx replies, SFTP status errors, TLS certificate errors and changed host keys are not transient.

**Retries on reads.** `Reconnecting` retries `List`, `Stat`, `ModTime` and `Download` up to three more times, after 1, 3 and 8 seconds. It redials unless the FTP control connection still answered (an FTP reply, or a data connection that could not be dialled). A download that already wrote bytes starts over only when its writer can (a hash, a buffer, a file). Cancellation ends a wait at once and is never retried; the run ends with 130 as before. A failure that stays, and any transient failure of a write, becomes a `remote.NetError` naming the call, the path and the number of attempts. Writes are still never repeated by the wrapper.

**Stalls.** Every FTP control and data connection gets a fresh deadline of 60 seconds before each read and write after the login, so a stalled transfer fails and is retried instead of hanging. SFTP and SSH keep their keepalives.

**Messages.** A run that ends in a network failure prints what failed and where ("The connection to the server failed while downloading www/index.php (tried 4 times)"), the likely cause in words (the local address went away after a network or VPN change; the server refused the data connection, FTP passive mode; the server stopped answering; the connection was closed in between), "Nothing on the server was changed." when only reads failed, and what to check. The raw error stays in the `error` field of `--json`; hoist has no verbose flag.

**push.** The engine finds `Reconnect` through wrappers (`remote.AsRedialer`), so ADR 031 holds in real runs. Phase 1 retries every transient error, not only a lost connection, since repeating an upload to a temp name is safe; the warning that it uploaded again appears only when the repeat succeeded. The phase-2 checks of ADR 031 (rename, delete, marker, folders) run after any transient error; nothing in phase 2 is repeated without checking. The result card explains a network failure like the read commands do, says the live site is unchanged after a phase-1 failure, and lists the temp files it could not remove (also in `--json` `leftovers`) with `hoist clean` instead of claiming they were removed. After a failed swap it says the swapped files were restored; a mixed state says how many files are back and how many are new or partly written, and names `hoist rollback <id>`.

**tls_server_name.** When the certificate is not issued for the host, hoist looks for a name it covers whose chain verifies (wildcards name no host and are not offered). Only such a name is suggested in the warning. In an interactive run without `--json` and `--yes`, hoist asks whether to save it; on a yes it writes `tls_server_name` into the file whose target table sets the host (config.local.toml first), else the file that defines the target, keeping the rest of the file as written, and reconnects verified. Nothing is written without a yes. A project with only an sftp.json is told the matching `secureOptions.servername`, which hoist already honors and `hoist init --from-vscode` carries into `tls_server_name`.

**Tests.** `remote.Options.NetDial` replaces the TCP dial of FTP control and data connections and of the first SSH hop. The integration suite uses it to refuse a data connection once, cut one mid-transfer, reset the control connection between files and check that a missing file is not retried, on every FTP server and SFTP, and to delay the server's bytes for the timing test.

## Consequences

A whole-tree verify over a real network takes about a quarter of the time with the default four connections, shows that it is working in logs and pipes, and says up front what it checks. Hosts that allow fewer connections per address get a muted note and the run continues with fewer. A network hiccup costs a few seconds instead of a run; a failure that stays takes up to about 12 seconds longer per call before it is reported, and the report says what to look at. A connection that stalls is given up after 60 seconds without traffic. Real pushes now get the retries ADR 031 described. The verify and push output changed (a scope line, progress lines on stderr, new failure cards); the `--json` schema only gained `leftovers` entries for temp files of the failed run.
