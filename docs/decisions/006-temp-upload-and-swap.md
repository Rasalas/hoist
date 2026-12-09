# 006. Upload to a temp name, then rename into place

**Status:** Superseded by [011](011-two-phase-upload.md)

## Context

A PHP file half-written while a request hits it breaks the site. FTP servers differ in whether RNTO may overwrite an existing file.

## Decision

With `use_temp_file` (default on) hoist uploads to `.<name>.hoist-<rand>.tmp` in the same directory and renames it over the target (SFTP: `posix-rename` first). If the server refuses to overwrite, the old file is renamed aside, the new one moved in, and the old one restored if that fails. SFTP keeps the replaced file's permissions.

## Consequences

The swap is atomic where the server allows it. A crash between steps can leave a `.hoist-*.tmp` or `.bak` file behind.
