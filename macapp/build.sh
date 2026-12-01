#!/bin/sh
# Builds CostMap.app around a costmap binary.
#   macapp/build.sh <path to costmap binary> <output dir> [version]
# The app is signed ad hoc: it runs on the Mac that built it. Shipping it to others needs an Apple Developer ID
# signature and notarisation (see README.md in this folder).
set -eu
BIN=${1:?usage: build.sh <costmap binary> <output dir> [version]}
OUT=${2:?usage: build.sh <costmap binary> <output dir> [version]}
VERSION=${3:-0.1.0}
HERE=$(cd "$(dirname "$0")" && pwd)
APP="$OUT/CostMap.app"
WORK=$(mktemp -d)
trap 'rm -rf "$WORK"' EXIT

rm -rf "$APP"
mkdir -p "$APP/Contents/MacOS" "$APP/Contents/Resources"

# The window program, for both Apple silicon and Intel (UNIVERSAL=0 builds only this Mac's architecture).
if [ "${UNIVERSAL:-1}" = 1 ]; then
  for a in arm64 x86_64; do
    swiftc -O -target "$a-apple-macos13.0" -o "$WORK/CostMap-$a" "$HERE/main.swift" -framework Cocoa -framework WebKit
  done
  lipo -create -output "$APP/Contents/MacOS/CostMap" "$WORK/CostMap-arm64" "$WORK/CostMap-x86_64"
else
  swiftc -O -target "$(uname -m)-apple-macos13.0" -o "$APP/Contents/MacOS/CostMap" "$HERE/main.swift" \
    -framework Cocoa -framework WebKit
fi

# The CostMap program it starts. Not named "costmap": macOS file names ignore case, so it would replace "CostMap".
cp "$BIN" "$APP/Contents/MacOS/costmap-cli"
chmod 755 "$APP/Contents/MacOS/costmap-cli"

# Icon: drawn from icon.svg when an SVG renderer is available, else a plain generated one.
ICONSET="$WORK/CostMap.iconset"
mkdir -p "$ICONSET"
if command -v magick >/dev/null 2>&1; then
  for s in 16 32 64 128 256 512 1024; do
    magick -background none -density 384 "$HERE/icon.svg" -resize "${s}x${s}" "$WORK/icon_$s.png"
  done
  cp "$WORK/icon_16.png" "$ICONSET/icon_16x16.png";      cp "$WORK/icon_32.png" "$ICONSET/icon_16x16@2x.png"
  cp "$WORK/icon_32.png" "$ICONSET/icon_32x32.png";      cp "$WORK/icon_64.png" "$ICONSET/icon_32x32@2x.png"
  cp "$WORK/icon_128.png" "$ICONSET/icon_128x128.png";   cp "$WORK/icon_256.png" "$ICONSET/icon_128x128@2x.png"
  cp "$WORK/icon_256.png" "$ICONSET/icon_256x256.png";   cp "$WORK/icon_512.png" "$ICONSET/icon_256x256@2x.png"
  cp "$WORK/icon_512.png" "$ICONSET/icon_512x512.png";   cp "$WORK/icon_1024.png" "$ICONSET/icon_512x512@2x.png"
  iconutil -c icns -o "$APP/Contents/Resources/CostMap.icns" "$ICONSET"
fi

cat > "$APP/Contents/Info.plist" <<EOF
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>CFBundleName</key><string>CostMap</string>
  <key>CFBundleDisplayName</key><string>CostMap</string>
  <key>CFBundleIdentifier</key><string>eu.moveinfra.costmap</string>
  <key>CFBundleExecutable</key><string>CostMap</string>
  <key>CFBundleIconFile</key><string>CostMap</string>
  <key>CFBundlePackageType</key><string>APPL</string>
  <key>CFBundleShortVersionString</key><string>$VERSION</string>
  <key>CFBundleVersion</key><string>$VERSION</string>
  <key>LSMinimumSystemVersion</key><string>13.0</string>
  <key>LSApplicationCategoryType</key><string>public.app-category.developer-tools</string>
  <key>NSHighResolutionCapable</key><true/>
  <key>NSHumanReadableCopyright</key><string>CostMap by MoveInfra</string>
  <key>NSAppTransportSecurity</key><dict><key>NSAllowsLocalNetworking</key><true/></dict>
</dict>
</plist>
EOF

# Ad-hoc signature: inner program first, then the app.
codesign --force --sign - --timestamp=none "$APP/Contents/MacOS/costmap-cli"
codesign --force --sign - --timestamp=none "$APP"
codesign --verify --deep --strict "$APP"
echo "Built $APP"
