#!/usr/bin/env bash
# Record the README GIFs (docs/demo/*.tape) with vhs into output/demo/.
# Builds hoist from this checkout; the tapes run hoist demo, so no server is needed.
#   scripts/demo-gifs.sh          # every tape
#   scripts/demo-gifs.sh drift    # docs/demo/drift.tape only
set -euo pipefail
cd "$(dirname "$0")/.."
command -v vhs >/dev/null || { echo "vhs is not installed (brew install vhs)" >&2; exit 1; }
bin=$(mktemp -d)
trap 'rm -rf "$bin"' EXIT
go build -o "$bin/hoist" .
mkdir -p output/demo
export PATH="$bin:$PATH" HOIST_SSH_CONFIG=none HOIST_KNOWN_HOSTS="$bin/known_hosts"
unset SSH_AUTH_SOCK
for tape in docs/demo/${1:-*}.tape; do
  echo "recording $tape" >&2
  vhs "$tape"
done
