# 038. Builds in a clean checkout

**Status:** Accepted

## Context

Building in the working tree deploys whatever happens to lie there: stale `vendor/`, dev dependencies, files nobody committed. A release should be reproducible from a commit.

## Decision

- `internal/build` extracts `git archive HEAD` into `<user cache>/hoist/<repo>-<hash>/work/<run>` (`HOIST_CACHE_DIR` overrides the cache folder; tests inject `Runtime.CacheDir`). With `-u` the target's uncommitted files are copied on top (deleted ones removed); the release id then ends in `-wip`.
- Build tasks run there after confirmation, through `Runtime.RunLocal`. `build.env` literals and secret references are resolved only then, added to the Redactor and passed as variables; they never reach disk. `COMPOSER_CACHE_DIR` and `npm_config_cache` point into the cache folder.
- `build.cache` folders (e.g. `node_modules`) are moved back in before the build and saved after it, per target; `--no-cache` drops them first.
- The release is the checkout after the build, selected with the target's `include` plus `build.include`. Without build tasks, include files come from the working tree, as on filephase targets.
- The plan shows source files compared with the live release; build output is only known after the build.
- The work folder is removed on every exit path, ctrl+c included; folders older than a day left by a crash are removed on the next build.

## Consequences

A build needs only git and the build tools, and what goes up is what the commit plus the build produce. The first build of a project downloads all dependencies; the caches make later ones fast. Partial releases (explicit paths) skip the build and keep the live release's build output.
