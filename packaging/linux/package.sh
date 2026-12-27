#!/usr/bin/env bash
set -euo pipefail
gcc -O2 -Wall ${GST_CFLAGS:-$(pkg-config --cflags gio-unix-2.0 gstreamer-1.0)} \
  packaging/linux/capture.c ${GST_LIBS:-$(pkg-config --libs gio-unix-2.0 gstreamer-1.0)} -o dist/linux/lumi-capture
root=$(mktemp -d dist/build/deb.XXXXXX)
mkdir -p "$root"/{DEBIAN,opt/lumidock,usr/bin,usr/share/applications,usr/share/icons/hicolor/scalable/apps}
cp dist/linux/{lumi,lumi-agent,lumi-hub,lumi-capture,LumiDock,ffmpeg,NOTICE.txt,COPYING.txt} "$root/opt/lumidock/"
chmod 755 "$root" "$root/opt/lumidock/"{lumi,lumi-agent,lumi-hub,lumi-capture,LumiDock,ffmpeg}
ln -s /opt/lumidock/lumi "$root/usr/bin/lumi"
ln -s /opt/lumidock/LumiDock "$root/usr/bin/lumidock"
cat > "$root/DEBIAN/control" <<CONTROL
Package: lumidock
Version: 0.2.0
Section: video
Priority: optional
Architecture: amd64
Installed-Size: $(du -sk "$root/opt" | cut -f1)
Depends: libc6 (>= 2.35), libgcc-s1, libglib2.0-0, libgstreamer1.0-0, gstreamer1.0-plugins-base, gstreamer1.0-plugins-good, gstreamer1.0-pipewire, xdg-desktop-portal, xdg-utils
Maintainer: lumi-dock developers <dev@lumidock.local>
Description: lumi-dock desktop recording and local multi-device control
 Includes the desktop app, screen capture agent, local hub and lumi CLI.
CONTROL
cat > "$root/usr/share/applications/lumidock.desktop" <<'DESKTOP'
[Desktop Entry]
Type=Application
Name=lumi-dock
Exec=/opt/lumidock/LumiDock
Icon=lumidock
Terminal=false
Categories=AudioVideo;Recorder;
DESKTOP
cat > "$root/usr/share/icons/hicolor/scalable/apps/lumidock.svg" <<'SVG'
<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 64 64"><circle cx="32" cy="32" r="31" fill="#27c1eb"/><path d="M21 15v30h24" stroke="white" fill="none" stroke-width="8"/></svg>
SVG
dpkg-deb -Zgzip -z6 --root-owner-group --build "$root" dist/lumi-dock_0.2.0_amd64.deb
