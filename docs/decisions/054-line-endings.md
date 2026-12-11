# 054. Line endings are not a difference

**Status:** Accepted

## Context

A `hoist verify` of a site that had been deployed from editors for years reported 268 of 597 files as different. 74 of them were the committed files with CRLF line endings: uploaded from a Windows working tree or by an FTP client, while git holds LF. The other 194 were the ones worth reading, and nothing told them apart.

The drift check had the same blind spot. It stopped a push for a server copy nobody had edited, and the diff that should have explained it showed every line as changed. Someone who sees that for 74 files uses `--force`, which also overrides the one file a colleague did edit. A working tree with `core.autocrlf=true` produces the case on its own: the push uploads CRLF, the next one compares that with the LF blob.

`hoist pull` merged such files, conflicted on every edit in them, and could turn an LF file into a CRLF one.

## Decision

**One definition**, in `internal/eol`: two contents are the same apart from line endings when both are text and equal after every CRLF became LF. It holds in both directions and for files that mix the two. Text is what git calls text for `autocrlf`: no NUL anywhere and at most one other control character per 128 printable ones; bytes above 0x7F count as printable, so Latin-1 and UTF-8 pass. Binary content never qualifies. A lone CR, trailing spaces, a byte order mark and a missing final newline are content and stay differences. Unlike git, a lone CR does not make a file binary: both sides must have it in the same place anyway.

hoist does not read `.gitattributes` or `core.autocrlf`. They say what git would write, not what is on the server, and an answer that depends on the machine would make CI and a laptop disagree. `.sh`, `.csv` or `.eml` files, where CRLF can matter to the program that reads them, get no exception either: verify lists them by name, and the next push that touches them uploads git's version.

**Tolerance needs the content.** Where hoist has the expected content at hand, it can prove that only line endings differ, and the difference is neither a mismatch nor drift. Where it has only a checksum, the check stays exact.

| Where | Other line endings | Why |
| --- | --- | --- |
| `verify`, `mark` | accepted, counted and listed apart | The expected content is in git. A marker next to such a file is true: the next push expects that commit and accepts the copy. |
| Drift check of `push`: uploads and deletes | accepted, with a note | The base is in git. The copy goes into the backup like every other, so a delete loses nothing either. |
| A server file that already holds the new content with other line endings | accepted, uploaded | Nothing of the server's is lost. It is not skipped as identical (see below). |
| Uncommitted uploads (ADR 036) | accepted while the working tree holds what was uploaded | Only then does hoist have the content; the marker records a checksum. |
| Pulled record (ADR 045) | accepted | `.hoist/pulls/server/` keeps the content. |
| Release targets: files edited in `current/` | accepted when git holds the content whose checksum the release recorded | A file the build or a task wrote is known by checksum only. |
| `edit` | accepted | The content the editor opened is at hand. |
| Include files, rollback ("as pushed") | exact | The manifests hold checksums. A false stop there is rare: hoist itself uploaded those bytes. |
| `restore` | exact | A snapshot promises the bytes it recorded, so a file that differs only in line endings is put back too. |
| Files identical to the upload (skipped) | exact | Skipping a CRLF copy would leave it there for good, and hoist would claim an upload it did not make. |
| Re-check before the swap (ADR 046), saved plans (ADR 019) | exact | They ask whether the server changed since hoist looked at it and since a person agreed, not whether the change matters. |

Backups and rollback do not change: the backup holds the original bytes and a rollback puts back exactly those.

**verify.** Files of another size are downloaded only when line endings can explain that size: with C CRLF and L LF endings in the expected text, between C bytes less and L bytes more. Others are different without a download. Release targets compare checksums first and download only the failed files whose size passes the same test. At most five files are listed by name, the rest as a count.

`--fast` still downloads nothing. A size that line endings would explain is reported as "different size, maybe only line endings" and stays a mismatch with exit 3, because the size proves nothing.

**JSON (schema 1, fields only added).** Such files leave `problems` and go to the new array `line_endings`, each with `status: "line-endings"`, `local_eol` and `remote_eol`. `result` is `match` and `exit_code` 0 when there is nothing else. An existing consumer therefore sees fewer problems and passes where it failed, which is the point: a CI job that gates on `exit_code` should not fail for this. The alternative, keeping them in `problems` with a new status, would have left `result` and `problems` contradicting each other, or the false alarm in place. A consumer that needs byte equality checks that `line_endings` is empty. A `--fast` problem carries `maybe_line_endings`. Run documents (`push`, `rollback`, …) list the paths of accepted copies in `line_endings`; they are not in `drift`.

**Diffs** in the review, in `--show-diff` and in the line counts compare text without its line endings. A diff between two styles starts with a line that names them ("line endings: CRLF before, LF after"), and a plan row whose only change is line endings says so.

**pull** leaves server copies alone that differ from the base only in line endings, and counts them. It merges the LF form of all three sides and writes the result with the local file's line endings; when the local file mixes them, each line keeps its own and added lines take the ending of the line before. So a CRLF server file with one edit changes one local line, and only lines both sides edited conflict. `--theirs` writes the server's content in the local file's style as well.

**get** keeps copying the server's bytes (ADR 051). It says when a local file differs only in line endings, and no longer calls a working tree that `autocrlf` checked out with CRLF unsaved work. It records nothing for the next push when the copy is the deployed content with other line endings, since that push accepts it anyway.

There is no switch. The strict reading is in the JSON, and nobody is asked to decide something before their first verify.

## Consequences

A verify of the site above lists the 194 files that need a look and a short note for the other 74. Pushes over such copies go ahead, and the server moves to git's line endings file by file as they are deployed; nothing converts the files no push touches. Someone who wants all of them converted runs `hoist push --all`, which uploads every file whose bytes differ.

verify downloads more than before: files that used to fail by size alone, up to the number with other line endings. Files whose size cannot be explained cost nothing.

A server edit that consists only of converting line endings is replaced without a stop. It is in the backup, and the plan names the file.
