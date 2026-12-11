# 050. Windows

**Status:** Accepted

## Context

A test on Windows 11 (Windows Terminal, PowerShell 7, Git for Windows) found what the Unix-only assumptions broke: file modes that mean nothing there, a POSIX `sh` that is not on PATH, `$EDITOR` values with backslashes, symlinks that need a privilege, and a console that does not hang up like a terminal. Owner decisions, 2026-12-11.

## Decision

- **Owner-only files.** Everything hoist keeps for the user alone (backups, snapshots, plans, pulls, the hash cache, task logs, edit and merge copies, `known_hosts`, the update cache, build work folders) is created through `internal/private`. On Unix that is 0700/0600 as before. On Windows it is a protected DACL that grants full access to the current user and SYSTEM, nobody else; folders pass it on to what is created inside. SYSTEM stays because backup, indexing and antivirus services run as SYSTEM. A folder hoist reuses (`.hoist/backups`, `snapshots`, `plans`, `pulls`, `cache`) is checked on every run and reset when it grants anyone else, like the `chmod 0700` on Unix. Volumes without permissions (FAT, exFAT) are left as they are.
- **Exec bits.** Windows keeps no exec bit. A release tar built there gives a file mode 0755 when git records it as executable (the index), and a file git does not track (build output) when it starts with `#!`, as Git Bash decides; everything else is 0644, as on Unix. Filephase uploads send no mode on any OS.
