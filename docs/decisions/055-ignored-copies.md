# 055. Finding and removing files the target ignores

**Status:** Accepted

## Context

A team keeps internal documentation and its Docker setup in the repository, and the customer must not get them. They add `ignore = ["/docs/", "/docker/", "/Dockerfile"]` to the target, and from then on hoist uploads none of it. Earlier pushes already had. hoist left ignored paths out of `push`, `verify` and `verify --extra`, so nobody learned that the files were still on the LIVE server.

Removing them took a detour: take the pattern out, delete the files locally without committing, `hoist push -u --delete`, put everything back. One wrong step in that deletes something else on a LIVE server.

Ignore rules also protect files that live only on the server on purpose: `.env`, uploads, caches, logs. A command that deletes "what is ignored" would delete those.

## Decision

An **ignored copy** is a file on the server that git knows and that the target's own `ignore` patterns exclude.

**Find: `hoist verify --extra`** lists ignored copies next to the files that exist only on the server. It is read-only and the place people already look at to see what is on the server and should not be. The copies do not change `result` or the exit code. People also ignore a tracked file to keep the server's own version of it (`.htaccess`, a config file), and a CI job that runs `verify --extra` today must not fail tomorrow for that. The JSON has them in the new array `ignored`, each with `status: "ignored"`, and `gone: true` when HEAD no longer has the file. A job that wants to fail for them checks that the array is empty. verify compares neither content nor size of these files.

**Remove: `hoist clean --ignored [paths...]`.** `clean` is the command for removing from the server what hoist put there and what no longer belongs. The flag uses the word of the config key and of verify's output. Paths are relative to the remote root, like `clean`'s folder argument.

- A flag on `push` was the alternative. A push moves the server towards a commit and updates the deploy marker, this does neither. A push that can delete ignored files is also one typo away from the thing that must not happen.
- A new command would have been one more name for "remove things from the server".
- `git clean -X` removes ignored files git does *not* track. `--ignored` here means the opposite set, which is why the help text and the plan card say "from git".

Plain `clean` removes temp files without a backup, because they were never live. `clean --ignored` goes through the gate (ADR 024) like a push: plan card, review with single files to deselect, backup, deploy lock, re-check before the first delete (ADR 046), `--plan` and `--apply` on LIVE without a terminal, `--yes` on staging and dev only. The backup has the kind `clean`, and `hoist rollback` restores it. Rollback works from the manifest and applies no ignore rules, so it puts the files back byte for byte.

**Which files are candidates.** A path needs all of this:

- HEAD tracks it as a regular file. The index and the working tree do not matter, and neither do symlinks and submodules.
- It is below the local root, and the target's own `ignore` patterns match it. A file that `.gitignore` matches as well stays a candidate. One that only `.gitignore` matches never is.
- No `include` pattern names it, it is not one of hoist's reserved names and, on release targets, not below a shared path.

So `.env`, an upload in `docs/` or a log file is never proposed: git does not know it. The card says how many such files lie in the folders it listed, since the listings show them anyway.

**Files git had and no longer has.** A file that was deleted or renamed after it went live is still on the server, and no push removes it once its path is ignored. hoist finds such paths in the history of HEAD and of the deploy marker's commit. They are weaker candidates, because leaving git can also mean "this belongs to the server now". A `.env` that was committed by mistake once is the obvious case. Therefore hoist skips them when the ignore file matches them or the working tree still has them. The rest start deselected, marked "no longer in git", and run only when a person selects the row itself. A folder, `--yes` and `--apply` do not select them. The gate enforces this in the same place as for uncommitted uploads (ADR 036).

**Content check.** A copy is expected when its content is any version the path ever had in git, line endings aside (ADR 054), or what the marker records as uploaded uncommitted. Comparing with HEAD alone would be wrong: pushes stopped updating the copy when the pattern was added, so it usually holds an older version. Any other content is drift, with exit 3, `--show-diff` and `--force` as everywhere else. A person deselects the file, a script names the other paths. A shallow clone knows fewer versions and stops more often.

**Names that differ only in case.** hoist walks the server's listings from the remote root and takes names as listed, so `/Docs/a.md` in the patterns never finds `docs/a.md`. When hoist deploys a path that differs from a candidate only in case, both must be listed separately or the deployed one must not exist. Otherwise the server may keep one file under both names, and the candidate stays with a warning. Links are not followed.

**Empty folders** go when the removed files were all they held, as after include deletes (ADR 029). One exception: if a removed file is a placeholder (`.gitkeep`, `.keep`, `.gitignore`), the folder stays. Somebody wanted it to exist.

**Deploy marker.** Its commit does not move. Only a removed path that was listed as uploaded uncommitted leaves that list.

**Mass deletes.** The limits of ADR 047 apply. There the usual cause is a wrong base, here it is a pattern that matches too much.

**Saved plans** record HEAD and a digest of the ignore settings, including the ignore file. If either changed, `--apply` exits 2. A candidate that appeared or vanished on the server is a change there, exit 3.

**push does not mention ignored copies.** It lists only the folders its own files are in, and an ignored `docs/` is not among them. Saying something would cost extra round trips on every push, and saying something only when the folder happens to be listed would be unreliable.

**Release targets.** Each release is built without ignored files, and a push with only a new pattern already makes a new release. A release is never changed after it went live, its checksums and the rollback depend on that. `clean --ignored` therefore changes nothing there. It reads the releases' checksum lists, names the ignored files of the live release, says that the next `hoist push` leaves them out and exits 2. If only older releases hold some, it says so and exits 0. They are outside the web root and go with `keep_releases`, or sooner with `clean --prune`.

There is no new configuration key.

## Consequences

The README's detour is one command, and it can run on LIVE from a saved plan.

`verify --extra` lists a few more folders than before and reads the history below the local root once. A target without `ignore` patterns pays nothing.

A server file that is ignored to protect it and equals a version in git counts as a copy and starts selected. The plan names it, the backup has it, and a person or the reviewed plan decides. If it was adapted on the server, it is drift.

Files that a push uploaded uncommitted and that git never had are not candidates, even if hoist put them there. Neither are copies of symlinked files. Both remain manual work.

Rolling back an older push after a `clean --ignored` can bring back an ignored file that push had replaced. The rollback plan lists it.
