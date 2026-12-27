"""Exercise the compiled CLI against an isolated HTTPS Hub and two mock Agents."""
import json
import os
import subprocess
import tempfile
from pathlib import Path

from e2e_verify import AGENT_BIN, HUB_BIN, ROOT, ProcManager, free_port, wait_until


def verify(tmp, pm):
    hub = f"127.0.0.1:{free_port()}"
    env = {**os.environ, "LUMI_HUB": "https://" + hub, "LUMI_CA": ""}
    pm.start("hub", [
        str(HUB_BIN), "--addr", hub, "--public-host", "127.0.0.1", "--no-mdns",
        "--http-onboarding-addr=", "--data-dir", str(tmp / "data/hub"),
        "--default-target-dir", str(tmp / "archive"),
    ], tmp / "hub.log")

    def cli(*args, invite=None, expect=0):
        p = subprocess.run([str(ROOT / "bin/lumi"), *args], cwd=tmp, env=env,
                           input=json.dumps(invite) if invite else "", text=True,
                           capture_output=True, timeout=35)
        assert p.returncode == expect, (args, p.returncode, p.stderr)
        assert "deviceToken" not in p.stdout
        if expect:
            assert json.loads(p.stderr)["code"]
        return json.loads(p.stdout) if p.stdout else None

    wait_until("hub", lambda: cli("info")["isLocal"])
    assert cli("targets")[0]["available"]
    for name in ("a", "b"):
        addr = f"127.0.0.1:{free_port()}"
        env["LUMI_AGENT"] = "http://" + addr
        pm.start(name, [
            str(AGENT_BIN), "run", "--engine", "mock", "--name", name, "--device-id", name,
            "--local-addr", addr, "--data-dir", str(tmp / name),
            "--recordings-dir", str(tmp / name / "originals"),
        ], tmp / (name + ".log"))
        wait_until(name, lambda: cli("local-status")["engineConnected"])
        invite = cli("pair-code")
        assert cli("pair", "--invite-stdin", invite=invite)["deviceId"] == name
        wait_until("connection", lambda: cli("local-status")["hubConnected"])

    assert len([d for d in cli("devices") if d["online"]]) == 2
    print("✓ TLS, pairing and device discovery")
    shot = tmp / "shot.jpg"
    cli("preview", "--track", "a:src_mock_display_1", "--out", str(shot))
    assert shot.read_bytes().startswith(b"\xff\xd8")
    clash = cli("start", "--track", "a:src_mock_window_code",
                "--track", "a:src_mock_window_browser", expect=3)
    assert not clash["ready"] and not cli("sessions")
    print("✓ JPEG preview and conflict rejection")
    tracks = ["--track", "a:src_mock_display_1", "--track", "b:src_mock_display_1"]
    assert cli("preflight", *tracks)["ready"]
    started = cli("start", "--name", "双机 CLI", *tracks)
    session = ["--session", started["sessionId"]]
    assert cli("mark", *session, "--label", "第一章")["source"] == "external"
    cli("stop", *session, "--track-id", "wrong", expect=2)
    first = started["tracks"][0]["trackId"]
    stopped = cli("stop", *session, "--track-id", first)
    assert sum(t["recordingStatus"] == "recording" for t in stopped["tracks"]) == 1
    assert cli("status", *session)["markers"]["markers"][0]["label"] == "第一章"
    cli("stop", *session)
    final = cli("wait", *session, "--timeout", "25s")
    assert final["session"]["summary"]["archivedTracks"] == 2
    assert len(list((tmp / "archive").rglob("*.mkv"))) == 2
    print("✓ start, marker, single-track stop, session stop and verified archive")
    cli("alias", "--device", "a", "--name", "dev")
    cli("alias", "--device", "b", "--name", "windows")
    cli("record", "--devices", "dev,windows", "--duration", "0s", expect=2)
    timed = cli("record", "--devices", "dev,windows", "--duration", "2s")
    final = cli("wait", "--session", timed["sessionId"], "--timeout", "20s")
    assert final["session"]["summary"]["archivedTracks"] == 2
    assert len(cli("recordings")) == 2
    print("✓ aliases and two autonomous stop timers after the CLI exits")


if __name__ == "__main__":
    with tempfile.TemporaryDirectory() as d:
        processes = ProcManager()
        try:
            verify(Path(d), processes)
        finally:
            processes.stop_all()
