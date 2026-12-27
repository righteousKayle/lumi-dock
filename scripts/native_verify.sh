#!/usr/bin/env bash
# Exercise the actual Linux installer on a fresh virtual screen only.
set -euo pipefail
cd "$(dirname "$0")/.."
work=$(mktemp -d)
trap 'if [[ -n ${app:-} ]]; then kill "$app" 2>/dev/null || true; fi
      if [[ -n ${xpid:-} ]]; then kill "$xpid" 2>/dev/null || true; fi
      rm -r -- "$work"' EXIT
dpkg-deb -x dist/lumi-dock_0.2.0_amd64.deb "$work/pkg"
export PATH="$work/pkg/opt/lumidock:$PATH" LUMI_HOME="$work/home"
unset DISPLAY WAYLAND_DISPLAY XAUTHORITY LUMI_HUB LUMI_AGENT LUMI_CA
python3 - <<'PY'
import socket
for port in (17442,17443,8443):
    with socket.socket() as s:
        s.bind(('127.0.0.1',port))
PY
Xvfb -displayfd 3 -screen 0 1280x720x24 -nolisten tcp -noreset 3>"$work/display" &
xpid=$!
for _ in {1..50}; do [[ -s $work/display ]] && break; sleep .1; done
number=$(cat "$work/display")
[[ $number =~ ^[0-9]+$ ]]
kill -0 "$xpid"
export DISPLAY=:$number
LumiDock --background &
app=$!
desktop=http://127.0.0.1:17442
post() {
 curl --noproxy '*' -fsS -H 'Content-Type: application/json' -d "$2" "$desktop/$1"
}
for _ in {1..50}; do
 if curl --noproxy '*' -fs "$desktop/desktop/config" >/dev/null; then break; fi
 sleep .1
done
kill -0 "$app"
post desktop/config '{"mode":"local","name":"virtual"}' >/dev/null
lumi local-status | python3 -c 'import json,sys
s=json.load(sys.stdin)["sources"]
assert len(s)==1 and not s[0]["allowRecord"] and not s[0]["allowPreview"]'
post local/sources/display_primary/permissions '{"allowRecord":true,"allowPreview":false,"refreshSnapshot":true}' >/dev/null
sleep 1
sid=$(lumi record --devices virtual --duration 4s | python3 -c 'import json,sys;print(json.load(sys.stdin)["sessionId"])')
lumi wait --session "$sid" --timeout 20s | python3 -c 'import json,sys
s=json.load(sys.stdin)["session"]
assert s["summary"]["archivedTracks"]==1 and s["tracks"][0]["segments"][0]["verified"]'
ffmpeg -v error -xerror -i "$LUMI_HOME"/archive/lumi-dock/*/track-01/001.mp4 -progress pipe:1 -f null - | grep -x 'frame=96'
post desktop/reset '{}' >/dev/null
lumi local-status | python3 -c 'import json,sys
s=json.load(sys.stdin)
assert not s["identity"].get("hubUrl") and not s["sources"][0]["allowRecord"]'
post desktop/quit '{}' >/dev/null
wait "$app"
app=
(sleep 2;echo q) | lumi-capture test "$work/synthetic.mp4" >/dev/null
ffmpeg -v error -xerror -i "$work/synthetic.mp4" -f null -
echo "Linux packaged capture, timed archive, permission reset and GStreamer test passed."
