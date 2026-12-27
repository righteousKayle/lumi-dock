#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")/../.."
make build-web
export MACOSX_DEPLOYMENT_TARGET=15.0
mkdir -p dist/build
root=$(mktemp -d dist/build/mac.XXXXXX)
app="$root/LumiDock.app"
bin="$app/Contents/MacOS"
mkdir -p "$bin"
# Keep personal checkout and Cargo registry paths out of public builds.
export RUSTFLAGS="${RUSTFLAGS:-} --remap-path-prefix=$HOME=/build"
export CARGO_PROFILE_RELEASE_STRIP=symbols
(cd agent && cargo build --release --locked --bin lumi-agent)
cp agent/target/release/lumi-agent "$bin/"
(cd hub && go build -trimpath -o "../$bin/LumiDock" ./cmd/lumidock &&
 go build -trimpath -o "../$bin/lumi-hub" ./cmd/lumi-hub &&
 go build -trimpath -o "../$bin/lumi" ./cmd/lumi)
swiftc -parse-as-library -O -target "$(uname -m)-apple-macosx15.0" packaging/macos/Capture.swift -o "$bin/lumi-capture"
cat > "$app/Contents/Info.plist" <<'PLIST'
<?xml version="1.0" encoding="UTF-8"?>
<plist version="1.0"><dict>
<key>CFBundleIdentifier</key><string>app.lumidock.desktop</string>
<key>CFBundleName</key><string>lumi-dock</string>
<key>CFBundleExecutable</key><string>LumiDock</string>
<key>CFBundleVersion</key><string>2</string>
<key>CFBundleShortVersionString</key><string>0.2.0</string>
<key>CFBundlePackageType</key><string>APPL</string>
<key>LSMinimumSystemVersion</key><string>15.0</string>
<key>NSLocalNetworkUsageDescription</key><string>发现和配对局域网内的录制设备。</string>
<key>NSBonjourServices</key><array><string>_lumidock._tcp</string></array>
</dict></plist>
PLIST
for exe in "$bin"/*; do codesign --force -s "${SIGN_IDENTITY:--}" "$exe"; done
codesign --force -s "${SIGN_IDENTITY:--}" "$app"
codesign --verify --deep --strict "$app"
ln -s /Applications "$root/Applications"
hdiutil create -ov -format UDZO -volname lumi-dock -srcfolder "$root" "dist/lumi-dock-0.2.0-mac-$(uname -m).dmg"
