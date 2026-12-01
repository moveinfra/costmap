#!/bin/sh
# Builds the Mac app of the open edition for a release and zips it for upload:
#   macapp/release-zip.sh VERSION [OUTDIR]   ->  OUTDIR/CostMap-VERSION-macOS.zip and .sha256
# Then: gh release upload vVERSION -R moveinfra/costmap OUTDIR/CostMap-VERSION-macOS.zip OUTDIR/CostMap-VERSION-macOS.zip.sha256
# and scripts/update-tap.sh VERSION TAPDIR (the formula installs this zip as the Mac app).
#
# The zip is made with ditto --norsrc: plain zip adds "._" metadata files into the app, and when they are unpacked
# with unzip (as Homebrew does) they break the app's signature.
set -eu
V=${1:?usage: release-zip.sh VERSION [OUTDIR]}
OUT=${2:-dist}
HERE=$(cd "$(dirname "$0")/.." && pwd)
WORK=$(mktemp -d)
trap 'rm -rf "$WORK"' EXIT
mkdir -p "$OUT"
cd "$HERE"
for a in arm64 amd64; do
  CGO_ENABLED=0 GOOS=darwin GOARCH=$a go build -trimpath -ldflags "-s -w -X main.version=$V" -o "$WORK/costmap-$a" ./cmd/costmap
done
lipo -create -output "$WORK/costmap" "$WORK/costmap-arm64" "$WORK/costmap-amd64"
UNIVERSAL=1 sh macapp/build.sh "$WORK/costmap" "$WORK" "$V"
"$WORK/CostMap.app/Contents/MacOS/costmap-cli" version | grep -q "$V" || { echo "costmap-cli does not report $V" >&2; exit 1; }
ZIP="$OUT/CostMap-$V-macOS.zip"
rm -f "$ZIP"
ditto -c -k --norsrc --keepParent "$WORK/CostMap.app" "$ZIP"
if unzip -l "$ZIP" | grep -q '/\._'; then echo "$ZIP contains ._ files" >&2; exit 1; fi
(cd "$OUT" && shasum -a 256 "$(basename "$ZIP")" > "$(basename "$ZIP").sha256")
echo "wrote $ZIP"
