#!/usr/bin/env bash
# Linux x64 build host for Windows x64 and Debian/Ubuntu x64.
set -euo pipefail
cd "$(dirname "$0")/.."
os=${1:?specify windows or linux}
case "$os" in
 windows) target=x86_64-pc-windows-gnu; ext=.exe; gui=-H=windowsgui;;
 linux) target=; ext=; gui=;;
 *) exit 2;;
esac
make build-web
bash packaging/bundle-encoder.sh "$os"
# Keep personal checkout and Cargo registry paths out of public builds.
export RUSTFLAGS="${RUSTFLAGS:-} --remap-path-prefix=$HOME=/build"
export CARGO_PROFILE_RELEASE_STRIP=symbols
(cd agent && cargo build --release --locked ${target:+--target="$target"} --bin lumi-agent)
cp "agent/target/${target:+$target/}release/lumi-agent$ext" "dist/$os/"
(
  cd hub
  export GOOS="$os" GOARCH=amd64 CGO_ENABLED=0
  go build -trimpath -ldflags "-s -w $gui" -o "../dist/$os/LumiDock$ext" ./cmd/lumidock
  for cmd in lumi lumi-hub; do
    go build -trimpath -ldflags="-s -w" -o "../dist/$os/$cmd$ext" "./cmd/$cmd"
  done
)
if [[ $os == windows ]]; then
  makensis -V2 packaging/windows.nsi
else
  bash packaging/linux/package.sh
fi
