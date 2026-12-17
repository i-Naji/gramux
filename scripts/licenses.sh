#!/bin/sh
# Collects the licence texts of everything the release binaries contain in
# build/licenses, for the archives. It stops if a module has none.
set -eu
cd "$(dirname "$0")/.."
out=build/licenses
rm -rf "$out"
mkdir -p "$out/go"
: >build/modules
cp "$(go env GOROOT)/LICENSE" "$out/go/"

for os in linux darwin windows; do
	for arch in amd64 arm64; do
		CGO_ENABLED=0 GOOS=$os GOARCH=$arch go list -deps \
			-f '{{with .Module}}{{if not .Main}}{{.Path}} {{.Dir}}{{end}}{{end}}' ./cmd/gramux >>build/modules
	done
done
modules=$(sort -u build/modules)

echo "$modules" | while read -r path dir; do
	files=$(cd "$dir" && find . -name testdata -prune -o -type f \( -iname 'licen[sc]e*' -o -iname 'copying*' -o -iname 'notice*' -o -iname 'patents' \) ! -name '*.go' -print)
	if [ -z "$files" ]; then
		echo "no licence text in $path" >&2
		exit 1
	fi
	echo "$files" | while read -r file; do
		mkdir -p "$out/$path/$(dirname "$file")"
		cp "$dir/$file" "$out/$path/$file"
	done
done
chmod -R u+w "$out"
echo "licences of $(echo "$modules" | wc -l | tr -d ' ') modules in $out"
