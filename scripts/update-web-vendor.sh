#!/bin/sh
# Refresh the xterm.js files vendored into the web UI.
#
# The web UI has no build step: xterm.js and its fit and search addons are copied from the
# npm packages into internal/webui/static/vendor, together with their
# licenses, so "go build" and "go install" never need Node.
#
# Usage: scripts/update-web-vendor.sh [xterm-version] [addon-fit-version] [addon-search-version]
set -eu

XTERM_VERSION=${1:-6.0.0}
FIT_VERSION=${2:-0.11.0}
SEARCH_VERSION=${3:-0.16.0}
ROOT=$(cd "$(dirname "$0")/.." && pwd)
DEST="$ROOT/internal/webui/static/vendor"
WORK=$(mktemp -d)
trap 'rm -rf "$WORK"' EXIT

cd "$WORK"
npm pack --silent "@xterm/xterm@$XTERM_VERSION" "@xterm/addon-fit@$FIT_VERSION" "@xterm/addon-search@$SEARCH_VERSION" >/dev/null
mkdir xterm fit search
tar xzf xterm-xterm-"$XTERM_VERSION".tgz -C xterm
tar xzf xterm-addon-fit-"$FIT_VERSION".tgz -C fit
tar xzf xterm-addon-search-"$SEARCH_VERSION".tgz -C search

mkdir -p "$DEST"
cp xterm/package/lib/xterm.js xterm/package/css/xterm.css "$DEST/"
cp xterm/package/LICENSE "$DEST/LICENSE.xterm"
cp fit/package/lib/addon-fit.js "$DEST/"
cp fit/package/LICENSE "$DEST/LICENSE.addon-fit"
cp search/package/lib/addon-search.js "$DEST/"
cp search/package/LICENSE "$DEST/LICENSE.addon-search"
echo "vendored @xterm/xterm $XTERM_VERSION, @xterm/addon-fit $FIT_VERSION and @xterm/addon-search $SEARCH_VERSION into $DEST"
