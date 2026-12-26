#!/bin/sh
# Refresh the xterm.js files and the symbol font vendored into the web UI.
#
# The web UI has no build step: xterm.js and its fit and search addons are copied from the
# npm packages into internal/webui/static/vendor, together with their
# licenses, so "go build" and "go install" never need Node.
#
# The font has the symbols that shell prompts use (Powerline, Nerd Fonts)
# and no system font has. It is the symbols-only font of Nerd Fonts without
# its two glyph sets under the SIL OFL, as WOFF2. That takes pyftsubset:
# pip install fonttools brotli
#
# Usage: scripts/update-web-vendor.sh [xterm-version] [addon-fit-version] [addon-search-version] [nerd-fonts-version]
set -eu

XTERM_VERSION=${1:-6.0.0}
FIT_VERSION=${2:-0.11.0}
SEARCH_VERSION=${3:-0.16.0}
SYMBOLS_VERSION=${4:-3.5.1}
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

RELEASE=https://github.com/ryanoasis/nerd-fonts/releases/download/v$SYMBOLS_VERSION
curl -fsSLO "$RELEASE/NerdFontsSymbolsOnly.tar.xz"
curl -fsSL "$RELEASE/SHA-256.txt" | grep ' NerdFontsSymbolsOnly.tar.xz$' | sha256sum -c - >/dev/null
mkdir symbols
tar xJf NerdFontsSymbolsOnly.tar.xz -C symbols
# Without Pomicons (E000-E00A) and Weather Icons (E300-E3E3). The ranges are
# those of @font-face in app.css.
pyftsubset symbols/SymbolsNerdFontMono-Regular.ttf --flavor=woff2 --no-hinting --layout-features='' \
  --unicodes=23FB-23FE,2B58,E0A0-E2FF,E400-F8FF,F0001-F1AF0 --output-file="$DEST/symbols.woff2" 2>/dev/null
{
  cat symbols/LICENSE
  printf '\nThe glyphs come from these projects:\n\n'
  grep -E '^\| .*https://' symbols/README.md | grep -v 'OFL 1.1'
} >"$DEST/LICENSE.symbols"

echo "vendored @xterm/xterm $XTERM_VERSION, @xterm/addon-fit $FIT_VERSION, @xterm/addon-search $SEARCH_VERSION and the symbols of Nerd Fonts $SYMBOLS_VERSION into $DEST"
