#!/bin/sh
# Test install.sh against a fake release served from a temp folder; nothing
# reaches GitHub. Needs python3 for the HTTP server.
#   sh scripts/test-install.sh
set -eu
root=$(cd "$(dirname "$0")/.." && pwd)
work=$(mktemp -d 2>/dev/null || mktemp -d -t hoist-install-test)
pid=
cleanup() {
	[ -z "$pid" ] || kill "$pid" 2>/dev/null || true
	rm -rf "$work"
}
trap cleanup EXIT INT TERM

fail() {
	echo "FAIL: $*" >&2
	exit 1
}

case $(uname -s) in Darwin) os=darwin ;; *) os=linux ;; esac
case $(uname -m) in x86_64 | amd64) arch=amd64 ;; *) arch=arm64 ;; esac
if [ "$os" = darwin ] && [ "$(sysctl -n sysctl.proc_translated 2>/dev/null || true)" = 1 ]; then
	arch=arm64
fi
if command -v sha256sum >/dev/null 2>&1; then
	sha() { sha256sum "$1" | cut -d' ' -f1; }
else
	sha() { shasum -a 256 "$1" | cut -d' ' -f1; }
fi

# release VERSION: a fake hoist that prints its version, packed like GoReleaser does.
release() {
	d=$work/www/download/v$1
	mkdir -p "$d" "$work/pack"
	printf '#!/bin/sh\necho "hoist %s"\n' "$1" >"$work/pack/hoist"
	chmod 755 "$work/pack/hoist"
	echo readme >"$work/pack/README.md"
	a=hoist_$1_${os}_$arch.tar.gz
	tar -czf "$d/$a" -C "$work/pack" README.md hoist
	printf '%s  %s\n%s  hoist_%s_windows_amd64.zip\n' "$(sha "$d/$a")" "$a" "$(sha "$d/$a")" "$1" >"$d/checksums.txt"
}

mkdir -p "$work/www/api/releases"
release 0.9.0
release 0.8.0
echo '{"url":"x","tag_name": "v0.9.0","name":"hoist 0.9.0"}' >"$work/www/api/releases/latest"

python3 -u -m http.server 0 --bind 127.0.0.1 --directory "$work/www" >"$work/server.log" 2>&1 &
pid=$!
port=
i=0
while [ -z "$port" ] && [ $i -lt 50 ]; do
	port=$(sed -n 's/.*port \([0-9][0-9]*\).*/\1/p' "$work/server.log" | head -n 1)
	i=$((i + 1))
	sleep 0.1
done
[ -n "$port" ] || fail "the test HTTP server did not start: $(cat "$work/server.log")"

export HOIST_INSTALL_API="http://127.0.0.1:$port/api"
export HOIST_INSTALL_DOWNLOAD="http://127.0.0.1:$port/download"
install() { PATH=/usr/bin:/bin sh "$root/install.sh" "$@"; }

# The latest release, into a new folder, with a PATH hint.
out=$(install --dir "$work/bin" 2>&1) || fail "latest: $out"
[ "$("$work/bin/hoist")" = "hoist 0.9.0" ] || fail "latest installed $("$work/bin/hoist")"
echo "$out" | grep -q "is not on your PATH" || fail "no PATH hint: $out"
echo "ok   latest release"

# A pinned version replaces it.
out=$(install --version v0.8.0 --dir "$work/bin" 2>&1) || fail "--version: $out"
[ "$("$work/bin/hoist")" = "hoist 0.8.0" ] || fail "--version installed $("$work/bin/hoist")"
echo "ok   --version"

# No PATH hint when the folder is on PATH.
out=$(PATH="$work/bin:/usr/bin:/bin" sh "$root/install.sh" --dir "$work/bin" 2>&1) || fail "on PATH: $out"
echo "$out" | grep -q "is not on your PATH" && fail "PATH hint although on PATH: $out"
echo "ok   no PATH hint"

# A tampered archive is refused and the installed binary stays.
a=$work/www/download/v0.9.0/hoist_0.9.0_${os}_$arch.tar.gz
cp "$a" "$work/good.tar.gz"
echo junk >>"$a"
if out=$(install --dir "$work/bin" 2>&1); then fail "tampered archive installed: $out"; fi
echo "$out" | grep -q "does not match its checksum" || fail "tampered: $out"
[ "$("$work/bin/hoist")" = "hoist 0.9.0" ] || fail "tampered archive replaced the binary"
cp "$work/good.tar.gz" "$a"
echo "ok   checksum mismatch"

# A release that does not exist.
if out=$(install --version 9.9.9 --dir "$work/bin" 2>&1); then fail "missing release installed: $out"; fi
echo "$out" | grep -q "release v9.9.9 not found" || fail "missing release: $out"
echo "ok   missing release"

# GitHub's rate limit.
echo '{"message":"API rate limit exceeded for 192.0.2.1.","documentation_url":"x"}' >"$work/www/api/releases/latest"
if out=$(install --dir "$work/bin" 2>&1); then fail "rate limit installed: $out"; fi
echo "$out" | grep -q "rate limit" || fail "rate limit: $out"
echo "ok   rate limit"

# A folder that cannot be written.
if [ "$(id -u)" != 0 ]; then
	mkdir -p "$work/ro"
	chmod 555 "$work/ro"
	if out=$(install --version 0.9.0 --dir "$work/ro" 2>&1); then fail "read-only folder: $out"; fi
	echo "$out" | grep -q "not writable" || fail "read-only: $out"
	chmod 755 "$work/ro"
	echo "ok   read-only folder"
fi

echo "install.sh: all tests passed"
