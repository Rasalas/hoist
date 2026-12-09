# 010. A deploy marker on the server records the deployed commit

**Status:** Accepted

## Context

ADR 004 guesses the base from the merge-base with origin/main. That is wrong as soon as someone deploys a feature branch, deploys twice from main, or runs hoist in CI where the last deploy is not a git ref. The server is the only place every deployer shares.

## Decision

After a complete push hoist writes `.hoist/deployed.json` below the remote root: schema, commit, branch, UTC time, local user (CI actor in CI), hoist version, target, whether uncommitted edits were uploaded, and the backup id. It also writes `.hoist/.htaccess` denying all access (Apache 2.2 and 2.4 syntax). The marker is the last write of a run.

"Complete" means a range push with no path restriction in which every planned upload was deployed or already identical, or `--all`. Explicit paths and deselected files never update the marker, because the server would then claim a commit it does not fully have.

When a marker exists, `status` and `push` use its commit as the base (exact, no merge-base) and show it in the banner. `--since remote` requires the marker and stops when it is missing or its commit is not in the local repository; it asks for `--since`/`--since-date` or a full fetch. Without a marker the merge-base default stays. `--since-date DATE` uses `git rev-list -1 --before=DATE HEAD` and prints the resolved commit.

## Consequences

`status` now connects to read the marker; `--offline` skips that and `--dry-run` stays offline. Servers without Apache still serve `.hoist/deployed.json` if the remote root is the web root; it contains no secrets, only commit and user names. Shallow CI clones need full history for the marker commit to resolve.
