#!/bin/sh
# package.sh VERSION GOOS GOARCH builds benchhub for one platform and packs
# it as a release archive in dist/ (or $DIST):
#
#   benchhub-VERSION-windows-ARCH.zip      benchhub.exe, LICENSE, READMEs
#   benchhub-VERSION-OS-ARCH.tar.gz        benchhub, LICENSE, READMEs
#
# The files sit at the top of the archive, so unpacking into a folder puts
# benchhub.yaml and logs/ next to the program. benchhub's own updater looks
# for these names; change them only together with internal/update.
#
# CGO_ENABLED comes from the environment: 0 for Windows and Linux, 1 for
# macOS, where the serial port library needs cgo.
set -eu

if [ $# -ne 3 ]; then
	echo "usage: $0 VERSION GOOS GOARCH" >&2
	exit 2
fi
version=$1
goos=$2
goarch=$3
dist=${DIST:-dist}

name="benchhub-$version-$goos-$goarch"
exe=benchhub
if [ "$goos" = windows ]; then
	exe=benchhub.exe
fi

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
mkdir -p "$dist"
dist=$(cd "$dist" && pwd)

GOOS=$goos GOARCH=$goarch go build -trimpath \
	-ldflags "-s -w -X main.version=$version" \
	-o "$work/$exe" ./cmd/benchhub
cp LICENSE README.md README.zh-CN.md "$work/"

if [ "$goos" = windows ]; then
	out="$dist/$name.zip"
	rm -f "$out"
	(cd "$work" && zip -q -X "$out" "$exe" LICENSE README.md README.zh-CN.md)
else
	out="$dist/$name.tar.gz"
	tar -C "$work" -czf "$out" "$exe" LICENSE README.md README.zh-CN.md
fi
echo "$out"
