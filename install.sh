#!/bin/sh
# Installs the newest Gramux for macOS or Linux, or updates it:
#
#   curl -fsSL https://raw.githubusercontent.com/i-Naji/gramux/main/install.sh | sh
#
# It downloads the release from GitHub, checks its SHA-256 and puts gramux in
# ~/.local/bin. GRAMUX_INSTALL_DIR names another folder, GRAMUX_VERSION another
# version, such as 0.2.0.
set -eu

fail() {
	echo "gramux was not installed: $*" >&2
	exit 1
}

# Everything is in a function, so a download of this file that stops half way
# runs nothing.
main() {
	repo=https://github.com/i-Naji/gramux/releases
	dir=${GRAMUX_INSTALL_DIR:-$HOME/.local/bin}

	command -v curl >/dev/null || fail "it needs curl"
	case $(uname -s) in
	Darwin) os=darwin ;;
	Linux) os=linux ;;
	*) fail "there is no release for $(uname -s); see https://github.com/i-Naji/gramux#install" ;;
	esac
	case $(uname -m) in
	x86_64 | amd64) arch=amd64 ;;
	arm64 | aarch64) arch=arm64 ;;
	*) fail "there is no release for $(uname -m); see https://github.com/i-Naji/gramux#install" ;;
	esac

	version=${GRAMUX_VERSION:-}
	if [ -z "$version" ]; then
		latest=$(curl -fsSLo /dev/null -w '%{url_effective}' "$repo/latest") || fail "GitHub did not say which version is the newest"
		version=${latest##*/}
	fi
	version=${version#v}
	case $version in
	[0-9]*.[0-9]*.[0-9]*) ;;
	*) fail "\"$version\" is not a version" ;;
	esac

	archive=gramux_${version}_${os}_$arch.tar.gz
	tmp=$(mktemp -d)
	trap 'rm -rf "$tmp"' EXIT
	trap 'exit 1' HUP INT TERM
	echo "Downloading Gramux $version for $os/$arch"
	curl -fsSL -o "$tmp/$archive" "$repo/download/v$version/$archive" || fail "could not download $archive"
	curl -fsSL -o "$tmp/checksums.txt" "$repo/download/v$version/checksums.txt" || fail "could not download the checksums"

	want=$(awk -v f="$archive" '$2 == f {print $1}' "$tmp/checksums.txt")
	if command -v sha256sum >/dev/null; then
		got=$(sha256sum <"$tmp/$archive")
	else
		got=$(shasum -a 256 <"$tmp/$archive")
	fi
	[ -n "$want" ] && [ "$want" = "${got%% *}" ] || fail "the checksum of $archive is wrong"

	tar -xzf "$tmp/$archive" -C "$tmp" gramux
	mkdir -p "$dir"
	# The new file takes the name in one step, also while the old one runs.
	cp "$tmp/gramux" "$dir/.gramux.new"
	chmod 755 "$dir/.gramux.new"
	mv -f "$dir/.gramux.new" "$dir/gramux"
	echo "Installed $("$dir/gramux" version) in $dir"

	found=$(command -v gramux || true)
	if [ -z "$found" ]; then
		echo "Your shell does not look in $dir yet. Add this line to ~/.profile, or ~/.zprofile on macOS, and open a new terminal:"
		echo "  export PATH=\"$dir:\$PATH\""
	elif [ "$found" != "$dir/gramux" ]; then
		echo "But your shell runs another copy, $found. Remove that one, or put $dir first in your PATH."
	fi
	echo "Next: gramux demo to try it, or gramux setup. After an update: gramux service restart."
}

main
