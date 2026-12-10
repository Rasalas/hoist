#!/bin/sh
# Install hoist from its GitHub releases (macOS and Linux; Windows: install.ps1).
#
#   curl -fsSL https://raw.githubusercontent.com/Rasalas/hoist/main/install.sh | sh
#   curl -fsSL https://raw.githubusercontent.com/Rasalas/hoist/main/install.sh | sh -s -- --version 0.3.1 --dir ~/bin
#
# Downloads the archive for this system, checks it against the release's
# checksums.txt and puts hoist into ~/.local/bin (or --dir). Never uses sudo.
set -eu

repo=Rasalas/hoist
# Overrides for tests (scripts/test-install.sh), not for normal use.
api=${HOIST_INSTALL_API:-https://api.github.com/repos/$repo}
download=${HOIST_INSTALL_DOWNLOAD:-https://github.com/$repo/releases/download}

version=
dir=${HOME:?}/.local/bin

die() {
	echo "install.sh: $*" >&2
	exit 1
}

usage() {
	cat <<EOF
Install hoist from https://github.com/$repo/releases.

  install.sh [--version X.Y.Z] [--dir DIR]

  --version  install this release instead of the latest
  --dir      install into DIR (default: ~/.local/bin)
EOF
}

while [ $# -gt 0 ]; do
	case $1 in
	--version)
		[ $# -ge 2 ] || die "--version needs a value"
		version=$2
		shift 2
		;;
	--version=*)
		version=${1#*=}
		shift
		;;
	--dir)
		[ $# -ge 2 ] || die "--dir needs a value"
		dir=$2
		shift 2
		;;
	--dir=*)
		dir=${1#*=}
		shift
		;;
	-h | --help)
		usage
		exit 0
		;;
	*) die "unknown option $1 (see --help)" ;;
	esac
done
version=${version#v}

case $(uname -s) in
Darwin) os=darwin ;;
Linux) os=linux ;;
MINGW* | MSYS* | CYGWIN*) die "on Windows, use install.ps1: irm https://raw.githubusercontent.com/$repo/main/install.ps1 | iex" ;;
*) die "no hoist release for $(uname -s); build it with: go install github.com/rasalas/hoist@latest" ;;
esac

case $(uname -m) in
x86_64 | amd64) arch=amd64 ;;
arm64 | aarch64) arch=arm64 ;;
*) die "no hoist release for $(uname -m); build it with: go install github.com/rasalas/hoist@latest" ;;
esac
# A shell under Rosetta reports x86_64 on Apple silicon.
if [ "$os" = darwin ] && [ "$arch" = amd64 ] && [ "$(sysctl -n sysctl.proc_translated 2>/dev/null || true)" = 1 ]; then
	arch=arm64
fi

proto='=https'
[ -z "${HOIST_INSTALL_API:-}${HOIST_INSTALL_DOWNLOAD:-}" ] || proto='=https,http'

# fetch URL FILE: download URL to FILE, keeping the body of an error response.
if command -v curl >/dev/null 2>&1; then
	fetch() { curl -sSL --proto "$proto" --proto-redir "$proto" -o "$2" -w '%{http_code}' "$1"; }
elif command -v wget >/dev/null 2>&1; then
	keep=
	wget --help 2>&1 | grep -q content-on-error && keep=--content-on-error
	fetch() {
		# shellcheck disable=SC2086 # $keep is one option or nothing
		if wget -q $keep -O "$2" "$1"; then echo 200; else echo error; fi
	}
else
	die "needs curl or wget"
fi

if command -v sha256sum >/dev/null 2>&1; then
	sha256() { sha256sum "$1" | cut -d' ' -f1; }
elif command -v shasum >/dev/null 2>&1; then
	sha256() { shasum -a 256 "$1" | cut -d' ' -f1; }
else
	die "needs sha256sum or shasum to check the download"
fi

tmp=$(mktemp -d 2>/dev/null || mktemp -d -t hoist-install)
trap 'rm -rf "$tmp"' EXIT INT TERM

if [ -z "$version" ]; then
	status=$(fetch "$api/releases/latest" "$tmp/latest.json" || true)
	if grep -qi "rate limit" "$tmp/latest.json" 2>/dev/null; then
		die "GitHub's API rate limit for your network is used up (unauthenticated requests are limited per hour).
Try again later, or name the release: install.sh --version X.Y.Z (see https://github.com/$repo/releases)"
	fi
	[ "$status" = 200 ] || die "could not ask GitHub for the latest release (HTTP $status)"
	version=$(sed -n 's/.*"tag_name"[[:space:]]*:[[:space:]]*"v\{0,1\}\([^"]*\)".*/\1/p' "$tmp/latest.json" | head -n 1)
	[ -n "$version" ] || die "no release found at https://github.com/$repo/releases"
fi

archive=hoist_${version}_${os}_${arch}.tar.gz
echo "Installing hoist $version ($os/$arch) into $dir"

status=$(fetch "$download/v$version/checksums.txt" "$tmp/checksums.txt" || true)
[ "$status" = 200 ] || die "release v$version not found (checksums.txt: HTTP $status)"
want=$(awk -v f="$archive" '$2 == f || $2 == "*" f { print $1 }' "$tmp/checksums.txt")
[ -n "$want" ] || die "release v$version has no $archive"

status=$(fetch "$download/v$version/$archive" "$tmp/$archive" || true)
[ "$status" = 200 ] || die "could not download $archive (HTTP $status)"
got=$(sha256 "$tmp/$archive")
[ "$got" = "$want" ] || die "$archive does not match its checksum in checksums.txt; nothing was installed"

mkdir -p "$tmp/x"
tar -xzf "$tmp/$archive" -C "$tmp/x" hoist || die "$archive holds no hoist binary"

mkdir -p "$dir" 2>/dev/null || die "cannot create $dir; choose another folder with --dir"
[ -w "$dir" ] || die "$dir is not writable; choose a folder you own with --dir (install.sh never uses sudo)"
cp "$tmp/x/hoist" "$dir/.hoist.new.$$"
chmod 755 "$dir/.hoist.new.$$"
mv -f "$dir/.hoist.new.$$" "$dir/hoist"
echo "Installed $("$dir/hoist" --version 2>/dev/null | head -n 1 || echo "hoist $version") at $dir/hoist"

case ":$PATH:" in
*":$dir:"*) ;;
*)
	echo
	echo "$dir is not on your PATH. Add it, for example:"
	case ${SHELL:-} in
	*/zsh) echo "  echo 'export PATH=\"$dir:\$PATH\"' >> ~/.zshrc" ;;
	*/fish) echo "  fish_add_path $dir" ;;
	*) echo "  echo 'export PATH=\"$dir:\$PATH\"' >> ~/.profile" ;;
	esac
	echo "then open a new terminal."
	;;
esac
