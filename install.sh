#!/bin/sh
# Install recado: curl -fsSL https://recado.vieitesss.eu/install | sh
#
# RECADO_VERSION       release tag to install (default: the latest release)
# RECADO_INSTALL_DIR   where the binary goes (default: ~/.local/bin)
# RECADO_INSTALL_NAME  name to install as (default: recado)
# RECADO_DOWNLOAD_URL  directory holding the release assets (default: GitHub)
#
# Everything runs from main, called on the last line, so a truncated download
# of this script does nothing.

set -eu

repo="https://github.com/vieitesss/recado"

fail() {
	echo "recado install: $*" >&2
	exit 1
}

platform() {
	case "$(uname -s)" in
	Darwin) os=darwin ;;
	Linux) os=linux ;;
	*) fail "unsupported OS $(uname -s): recado runs on macOS and Linux (Windows via WSL)" ;;
	esac
	case "$(uname -m)" in
	x86_64 | amd64) arch=amd64 ;;
	arm64 | aarch64) arch=arm64 ;;
	*) fail "unsupported architecture $(uname -m): recado ships amd64 and arm64" ;;
	esac
	echo "${os}_${arch}"
}

download() { # URL FILE
	if command -v curl >/dev/null 2>&1; then
		curl -fsSL "$1" -o "$2"
	elif command -v wget >/dev/null 2>&1; then
		wget -q "$1" -O "$2"
	else
		fail "need curl or wget"
	fi
}

sha256() { # FILE
	if command -v sha256sum >/dev/null 2>&1; then
		sha256sum "$1" | cut -d' ' -f1
	elif command -v shasum >/dev/null 2>&1; then
		shasum -a 256 "$1" | cut -d' ' -f1
	else
		fail "need sha256sum or shasum to verify the download"
	fi
}

main() {
	if [ -n "${RECADO_DOWNLOAD_URL:-}" ]; then
		base="$RECADO_DOWNLOAD_URL"
	elif [ -n "${RECADO_VERSION:-}" ]; then
		base="$repo/releases/download/$RECADO_VERSION"
	else
		base="$repo/releases/latest/download"
	fi
	dir="${RECADO_INSTALL_DIR:-$HOME/.local/bin}"
	name="${RECADO_INSTALL_NAME:-recado}"
	case "$name" in
	*/* | . | ..) fail "invalid RECADO_INSTALL_NAME '$name': must be a plain file name, not a path" ;;
	esac
	archive="recado_$(platform).tar.gz"

	tmp=""
	stage=""
	cleanup() {
		if [ -n "$stage" ]; then
			rm -f "$stage" || :
		fi
		if [ -n "$tmp" ]; then
			rm -rf "$tmp" || :
		fi
		stage=""
		tmp=""
	}
	trap cleanup EXIT
	trap 'cleanup; exit 130' INT
	trap 'cleanup; exit 143' TERM
	trap 'cleanup; exit 129' HUP
	tmp="$(mktemp -d)"

	download "$base/$archive" "$tmp/$archive" || fail "download failed: $base/$archive"
	download "$base/checksums.txt" "$tmp/checksums.txt" || fail "download failed: $base/checksums.txt"

	want="$(awk -v f="$archive" '$2 == f { print $1 }' "$tmp/checksums.txt")"
	[ -n "$want" ] || fail "$archive is not listed in checksums.txt"
	[ "$(sha256 "$tmp/$archive")" = "$want" ] || fail "checksum mismatch for $archive"

	tar -xzf "$tmp/$archive" -C "$tmp" recado
	mkdir -p "$dir"
	[ ! -d "$dir/$name" ] || fail "$dir/$name is a directory"
	# Move a copy into place: writing over a running binary fails on Linux and
	# can get the process killed on macOS. Stage in the install dir under a
	# name of its own so the final rename stays on one file system and two
	# installs at once don't take each other's file.
	stage="$(mktemp "$dir/.$name.XXXXXX")" || fail "cannot create a staging file in $dir"
	cp "$tmp/recado" "$stage"
	chmod 755 "$stage"
	version="$("$stage" --version)" || fail "downloaded binary did not run"
	mv -f "$stage" "$dir/$name"
	stage=""

	echo "installed $version to $dir/$name"
	case ":$PATH:" in
	*":$dir:"*) ;;
	*) echo "note: $dir is not on PATH; add it to your shell profile" ;;
	esac
	# recado update sets RECADO_UPDATING and runs setup itself.
	[ -n "${RECADO_UPDATING:-}" ] || echo "next: run 'recado skill setup' to install the skill and harness shims"
}

main "$@"
