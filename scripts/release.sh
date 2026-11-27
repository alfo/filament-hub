#!/bin/sh
# Builds a release directory Connect's `module add` installs:
#   bin/release/<version>/  module.yaml  openapi.json  filament-hub_<os>_<arch>  [ui/]  checksums.txt
# Usage: scripts/release.sh [platform ...]   (default: every platform in module.yaml)
set -eu
cd "$(dirname "$0")/.."
[ -d .core/sdk ] || { echo "no .core: run scripts/fetch-core.sh first" >&2; exit 1; }
VERSION=$(sed -n 's/^version: *//p' module.yaml)
OUT=bin/release/$VERSION
PLATFORMS=${*:-$(sed -n '/^platforms:/,/^[a-z]/s/^ *- *//p' module.yaml)}
rm -rf "$OUT"
mkdir -p "$OUT"
cp module.yaml openapi.json "$OUT"/
for p in $PLATFORMS; do
	os=${p%_*}; arch=${p#*_}
	CGO_ENABLED=0 GOOS=$os GOARCH=$arch go build -trimpath -ldflags "-s -w" -o "$OUT/filament-hub_$p" .
done
# The browser half: ui/dist/ui holds the entry module.yaml names (ui/index.js).
if [ -f ui/package.json ]; then
	(cd ui && CI=true pnpm install --frozen-lockfile >/dev/null && pnpm run build >/dev/null)
	cp -R ui/dist/ui "$OUT/ui"
fi
(cd "$OUT" && find . -type f ! -name checksums.txt | sed 's|^\./||' | LC_ALL=C sort | while IFS= read -r f; do shasum -a 256 "$f"; done > checksums.txt)
echo "$OUT"
