# 014. Pick the FTP listing command per connection

**Status:** Accepted

## Context

hoist must see dotfiles (`.htaccess`, `.hoist/deployed.json`, its own temp files) in directory listings. FTP servers disagree on how to show them. In the test containers:

| Server | MLSD | `LIST` | `LIST -a` |
| --- | --- | --- | --- |
| pure-ftpd 1.0 (Alpine) | not implemented | hides dotfiles | shows them, plus `.` and `..` |
| ProFTPD 1.3.8 (Debian) | shows dotfiles | hides dotfiles | shows them, but lists only the file `-a` if one exists |
| vsftpd 3.0.3 (Debian) | not implemented | hides dotfiles | shows them, plus `.` and `..` |

Other builds of pure-ftpd implement MLSD and hide dotfiles there; IIS answers LIST in DOS format. jlaffaye/ftp fixes the listing command when the connection is dialed (MLSD whenever FEAT lists MLST, otherwise `LIST` or `LIST -a`), so hoist could not try one and fall back to another.

## Decision

hoist carries a fork of jlaffaye/ftp v0.2.4 in `internal/ftp` (ISC licence kept). The only addition, `hoist.go`, exposes raw listing commands, FEAT lookups and the line parsers. `go install …@latest` ignores `replace` directives, so a vendored package is the only way to ship the change.

Each connection decides once, in `internal/remote/ftplist.go`:

1. If FEAT lists MLST, run MLSD. A dotfile in the result settles on MLSD. Otherwise also run `LIST -a`: if that shows dotfiles MLSD left out, the connection switches to `LIST -a`.
2. Without MLSD, `LIST -a` is used when it works. Entries `.` and `..` prove the flag was understood.
3. `LIST -a` counts as broken when the server refuses it (4xx/5xx other than 421/425/426), or returns nothing or only a file named `-a` while plain `LIST` shows more. Then MLSD is used if available, otherwise plain `LIST`.

Until a directory containing a dotfile settles the question, listings may cost two commands. Listings always run after `CWD` into the folder (servers split `LIST -a <path>` at spaces and list missing folders as empty), and Unix as well as DOS/IIS lines are parsed. `Stat` uses MLST, then SIZE, then `CWD` to recognise folders; a 550 on delete is checked with the same probes, because vsftpd says "Delete operation failed." for missing files too.

The integration tests run the same client, deploy and command tests against pure-ftpd (TLS and plain), ProFTPD and vsftpd. vsftpd runs under xinetd: its standalone listener segfaults on the second TLS session in both the Debian and the Alpine package.

## Consequences

Dotfiles appear on every server tested, including the ProFTPD case where `-a` would be read as a file name. Upstream fixes to jlaffaye/ftp have to be copied by hand. LIST times have minute precision and are read as UTC; MLSD times are exact. Where a check needs a file's exact time (ADR 046), hoist asks `MLST` when FEAT lists it, `MDTM` otherwise: ProFTPD lists both, vsftpd lists `MDTM`, and this pure-ftpd build implements no FEAT at all but answers `MDTM`.
