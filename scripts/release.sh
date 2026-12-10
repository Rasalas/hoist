#!/bin/sh
# Prepare a release (ADR 049): the next version from the Conventional Commits
# since the last v* tag, CHANGELOG.md, a release commit and an annotated tag.
# Never pushes.
#   scripts/release.sh          # asks, then commits and tags
#   scripts/release.sh --dry    # prints the version and changelog only
set -eu
cd "$(dirname "$0")/.."

dry=false
[ "${1:-}" = "--dry" ] && dry=true

need() {
	command -v "$1" >/dev/null 2>&1 && return
	echo "$1 is not installed. Install it with: $2" >&2
	exit 1
}
need git-cliff "brew install git-cliff  (or: cargo install git-cliff)"
need goreleaser "brew install goreleaser  (or: go install github.com/goreleaser/goreleaser/v2@latest)"

last=$(git describe --tags --abbrev=0 --match 'v[0-9]*' 2>/dev/null || true)
next=$(git cliff --bumped-version 2>/dev/null)
case $next in
v[0-9]*.[0-9]*.[0-9]*) ;;
*)
	echo "git-cliff did not compute a version (got '$next')" >&2
	exit 1
	;;
esac
if [ "$next" = "$last" ]; then
	echo "No feat, fix or breaking commits since $last: nothing to release." >&2
	exit 1
fi

echo "Last release: ${last:-none}"
echo "Next release: $next"
echo
git cliff --unreleased --tag "$next" --strip header 2>/dev/null

if $dry; then
	goreleaser check >/dev/null 2>&1 || goreleaser check
	exit 0
fi

if [ -n "$(git status --porcelain)" ]; then
	echo "The working tree has changes; commit or stash them first." >&2
	exit 1
fi
branch=$(git symbolic-ref --short HEAD 2>/dev/null || true)
if [ "$branch" != main ]; then
	echo "Releases are made from main; this is ${branch:-a detached HEAD}." >&2
	exit 1
fi
goreleaser check

printf 'Write CHANGELOG.md, commit "chore(release): %s" and tag %s? [y/N] ' "$next" "$next"
read -r answer
case $answer in
y | Y | yes) ;;
*)
	echo "Nothing changed."
	exit 1
	;;
esac

git cliff --tag "$next" --output CHANGELOG.md 2>/dev/null
git add CHANGELOG.md
git commit -q -m "chore(release): $next"
git tag -a "$next" -m "hoist $next"
echo
echo "Tagged $next. Nothing was pushed; to publish the release:"
echo "  git push origin main $next"
