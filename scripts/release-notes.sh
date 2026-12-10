#!/bin/sh
# Print one version's section of CHANGELOG.md, without its heading: the
# release notes GoReleaser publishes.
#   scripts/release-notes.sh v0.1.0
set -eu
version=${1#v}
awk -v v="$version" '
	/^## / { if (found) exit; if ($2 == v) { found = 1; next } }
	found && (started || NF) { started = 1; print }
	END { if (!found) exit 1 }
' "$(dirname "$0")/../CHANGELOG.md"
