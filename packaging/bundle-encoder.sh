#!/usr/bin/env bash
# Runs on a build host only. Ship the executable, never the Python runtime.
set -euo pipefail
case "$1" in
  windows) platform=win_amd64; suffix=.exe; digest=c5d528e1daa9c17c71d7a600c31e1a0983ca739a20dd014159b2b7431b0b1ea7;;
  linux) platform=manylinux_2_28_x86_64; suffix=; digest=4749aa8d7c46c0c194373e97d0dba0b8cee66cd1c4fcea84a91ac37d46f79dc1;;
  *) exit 2;;
esac
dest=dist/$1
mkdir -p dist/build "$dest"
file=dist/build/imageio_ffmpeg-0.8.2-py3-none-$platform.whl
if [[ ! -f "$file" ]]; then
  python3 -m pip download --only-binary=:all: --no-deps --platform "$platform" --dest dist/build imageio-ffmpeg==0.8.2
fi
echo "$digest  $file" | sha256sum -c -
unzip -p "$file" 'imageio_ffmpeg/binaries/ffmpeg-*' > "$dest/ffmpeg$suffix"
chmod 755 "$dest/ffmpeg$suffix"
cp /usr/share/common-licenses/GPL-3 "$dest/COPYING.txt"
{
  echo 'lumi-dock uses the separate FFmpeg executable (9.0.2, GPL v3 or later).'
  echo 'FFmpeg project and sources https://ffmpeg.org/download.html'
  echo 'Binary distribution https://pypi.org/project/imageio-ffmpeg/0.8.2/'
  echo "$digest  ${file##*/}"
  unzip -p "$file" '*/licenses/LICENSE'
} > "$dest/NOTICE.txt"
