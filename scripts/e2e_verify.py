#!/usr/bin/env python3
"""
Real multi-process E2E & fault-recovery verification for lumi-dock:
Runs 1x Go lumi-hub (HTTPS/WSS with auto-generated local CA + HTTP onboarding)
and 2x Rust lumi-agent processes (Mock engine), verifying every scenario from
README.md and docs/architecture.md.
"""

import hashlib
import json
import os
import shutil
import signal
import socket
import ssl
import subprocess
import sys
import tempfile
import time
import sqlite3
import urllib.error
import urllib.request
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent
HUB_BIN = ROOT / "bin" / "lumi-hub"
AGENT_BIN = ROOT / "bin" / "lumi-agent"


def free_port() -> int:
    with socket.socket(socket.AF_INET, socket.SOCK_STREAM) as s:
        s.bind(("127.0.0.1", 0))
        return s.getsockname()[1]


def http_req(url: str, method: str = "GET", body=None, headers=None, ctx=None):
    hdrs = dict(headers or {})
    data = None
    if body is not None:
        if isinstance(body, (dict, list)):
            data = json.dumps(body).encode("utf-8")
            hdrs.setdefault("Content-Type", "application/json")
        elif isinstance(body, bytes):
            data = body
        else:
            data = str(body).encode("utf-8")
    req = urllib.request.Request(url, data=data, headers=hdrs, method=method)
    try:
        with urllib.request.urlopen(req, context=ctx, timeout=15) as resp:
            raw = resp.read()
            return resp.status, dict(resp.headers), raw
    except urllib.error.HTTPError as e:
        return e.code, dict(e.headers), e.read()


def json_req(url: str, method: str = "GET", body=None, headers=None, ctx=None):
    status, hdrs, raw = http_req(url, method, body, headers, ctx)
    parsed = json.loads(raw.decode("utf-8")) if raw else None
    return status, hdrs, parsed


def wait_until(desc: str, fn, timeout: float = 20.0, interval: float = 0.25):
    deadline = time.time() + timeout
    last_err = None
    while time.time() < deadline:
        try:
            val = fn()
            if val:
                return val
        except Exception as e:
            last_err = e
        time.sleep(interval)
    raise AssertionError(f"Timeout waiting for: {desc} (last_err={last_err})")


def sha256_file(path: Path) -> str:
    h = hashlib.sha256()
    with open(path, "rb") as f:
        for chunk in iter(lambda: f.read(65536), b""):
            h.update(chunk)
    return h.hexdigest()


class ProcManager:
    def __init__(self):
        self.procs = []

    def start(self, name: str, cmd: list[str], log_path: Path):
        lf = open(log_path, "ab")
        p = subprocess.Popen(cmd, stdout=lf, stderr=subprocess.STDOUT)
        self.procs.append((name, p, lf))
        return p

    def kill_proc(self, p: subprocess.Popen):
        if p.poll() is None:
            p.send_signal(signal.SIGKILL)
            p.wait(timeout=5)

    def stop_all(self):
        for _, p, lf in self.procs:
            if p.poll() is None:
                p.terminate()
                try:
                    p.wait(timeout=5)
                except subprocess.TimeoutExpired:
                    p.kill()
            lf.close()


def main():
    assert HUB_BIN.exists(), f"missing {HUB_BIN}"
    assert AGENT_BIN.exists(), f"missing {AGENT_BIN}"

    tmp = Path(tempfile.mkdtemp(prefix="lumidock-e2e-"))
    pm = ProcManager()
    print(f"[e2e] workspace: {tmp}")

    hub_port = free_port()
    onboard_port = free_port()
    agent_a_port = free_port()
    agent_b_port = free_port()

    hub_data = tmp / "hub-data"
    local_rec_dir = tmp / "hub-archive-local"
    nas_mount_dir = tmp / "hub-archive-nas"
    nas_mount_dir.mkdir(parents=True)
    agent_a_dir = tmp / "agent-a"
    agent_b_dir = tmp / "agent-b"

    hub_url = f"https://127.0.0.1:{hub_port}"
    onboard_url = f"http://127.0.0.1:{onboard_port}"
    agent_a_url = f"http://127.0.0.1:{agent_a_port}"
    agent_b_url = f"http://127.0.0.1:{agent_b_port}"

    hub_cmd = [
        str(HUB_BIN),
        "--addr", f"127.0.0.1:{hub_port}",
        "--http-onboarding-addr", f"127.0.0.1:{onboard_port}",
        "--data-dir", str(hub_data),
        "--default-target-dir", str(local_rec_dir),
        "--public-host", "127.0.0.1",
        "--no-mdns",
        "--clock-sync-interval", "2s",
    ]

    try:
        # 1. Start Go Hub (HTTPS + Local CA + HTTP Onboarding)
        print("[1/8] Starting lumi-hub (HTTPS/WSS + Local CA + HTTP Onboarding)...")
        hub_proc = pm.start("hub", hub_cmd, tmp / "hub.log")

        # Download CA cert from plain-HTTP onboarding endpoint and build verified SSL context!
        def fetch_ca():
            st, _, raw = http_req(f"{onboard_url}/ca.crt")
            return raw if st == 200 and b"BEGIN CERTIFICATE" in raw else None

        ca_pem = wait_until("HTTP onboarding /ca.crt", fetch_ca)
        ca_file = tmp / "hub-ca.crt"
        ca_file.write_bytes(ca_pem)
        tls_ctx = ssl.create_default_context(cafile=str(ca_file))

        # Verify onboarding HTML page & embedded Vue SPA over verified HTTPS
        st, _, html = http_req(f"{onboard_url}/")
        assert st == 200 and b"lumi-dock" in html, "onboarding HTML failed"

        st, _, spa = http_req(f"{hub_url}/", ctx=tls_ctx)
        assert st == 200 and b"<div id=\"app\">" in spa, "embedded Vue 3 SPA failed over HTTPS"

        st, _, health = json_req(f"{hub_url}/api/v1/health", ctx=tls_ctx)
        assert st == 200 and health["ok"] and len(health["hubFingerprint"]) == 64
        hub_fp = health["hubFingerprint"]
        print(f"      ✓ Hub HTTPS verified via local CA (fp={hub_fp[:16]}...)")

        # 2. Start 2x Rust Agents and perform 2-step SAS pairing with pinned TLS fingerprint
        print("[2/8] Starting 2x lumi-agent and verifying 2-step pinned-TLS pairing + Mobile Auth...")
        pm.start(
            "agent-a",
            [
                str(AGENT_BIN), "run",
                "--engine", "mock",
                "--name", "Device-A-Linux",
                "--device-id", "dev_e2e_a",
                "--local-addr", f"127.0.0.1:{agent_a_port}",
                "--data-dir", str(agent_a_dir),
                "--recordings-dir", str(agent_a_dir / "recordings"),
            ],
            tmp / "agent-a.log",
        )
        pm.start(
            "agent-b",
            [
                str(AGENT_BIN), "run",
                "--engine", "mock",
                "--name", "Device-B-Mac",
                "--device-id", "dev_e2e_b",
                "--local-addr", f"127.0.0.1:{agent_b_port}",
                "--data-dir", str(agent_b_dir),
                "--recordings-dir", str(agent_b_dir / "recordings"),
            ],
            tmp / "agent-b.log",
        )

        wait_until("agent-a local API", lambda: http_req(f"{agent_a_url}/local/status")[0] == 200)
        wait_until("agent-b local API", lambda: http_req(f"{agent_b_url}/local/status")[0] == 200)

        # Pair Agent A via 2-step preview + confirm (with fingerprint verification)
        st, _, pc_a = json_req(f"{hub_url}/api/v1/admin/pairing-code", "POST", ctx=tls_ctx)
        assert st == 200 and len(pc_a["code"]) == 6
        st, _, prev_a = json_req(f"{agent_a_url}/local/pair/preview", "POST", {"hubUrl": hub_url})
        assert st == 200 and prev_a["hubFingerprint"] == hub_fp and len(prev_a["sasCode"]) == 6
        st, _, conf_a = json_req(
            f"{agent_a_url}/local/pair/confirm",
            "POST",
            {
                "hubUrl": hub_url,
                "pairingCode": pc_a["code"],
                "expectedFingerprint": prev_a["hubFingerprint"],
                "displayName": "Device-A-Linux",
            },
        )
        assert st == 200 and conf_a["sasCode"] == prev_a["sasCode"]
        assert "deviceToken" not in conf_a
        with sqlite3.connect(agent_a_dir / "agent.db") as db:
            device_token = db.execute("SELECT device_token FROM identity").fetchone()[0]

        # Pair Agent B
        st, _, pc_b = json_req(f"{hub_url}/api/v1/admin/pairing-code", "POST", ctx=tls_ctx)
        assert st == 200
        st, _, conf_b = json_req(
            f"{agent_b_url}/local/pair/confirm",
            "POST",
            {
                "hubUrl": hub_url,
                "pairingCode": pc_b["code"],
                "expectedFingerprint": hub_fp,
                "displayName": "Device-B-Mac",
            },
        )
        assert st == 200

        # Wait until Hub sees both devices online over pinned WSS
        def both_online():
            _, _, devs = json_req(f"{hub_url}/api/v1/devices", ctx=tls_ctx)
            online_ids = {d["deviceId"] for d in devs if d["online"] and len(d["sources"]) >= 3}
            return online_ids == {"dev_e2e_a", "dev_e2e_b"}

        wait_until("both agents connected over WSS", both_online)

        # Test Mobile Console access request -> approve -> poll token + QR redeem flow
        st, _, cli = json_req(f"{hub_url}/api/v1/auth/request", "POST", {"label": "Test Phone"}, ctx=tls_ctx)
        assert st == 201 and cli["status"] == "pending" and len(cli["approvalCode"]) == 6
        st, _, _ = json_req(f"{hub_url}/api/v1/admin/clients/{cli['clientId']}/approve", "POST", ctx=tls_ctx)
        assert st == 200
        st, _, poll = json_req(f"{hub_url}/api/v1/auth/poll?clientId={cli['clientId']}", ctx=tls_ctx)
        assert st == 200 and poll["status"] == "approved" and len(poll["token"]) > 16

        st, _, qr = json_req(f"{hub_url}/api/v1/admin/qr-invite", "POST", {"label": "QR Phone"}, ctx=tls_ctx)
        assert st == 200 and qr["code"]
        st, _, redeemed = json_req(f"{hub_url}/api/v1/auth/redeem-qr", "POST", {"code": qr["code"]}, ctx=tls_ctx)
        assert st == 200 and redeemed["authorized"]
        print("      ✓ Both Agents paired with pinned TLS + Mobile approval & QR redeem verified")

        # 3. Preview subscribe -> live JPEG -> revoke preview clears cache -> unsubscribe stops stream
        print("[3/8] Verifying independent preview WSS, live JPEG, revoke clear & unsubscribe...")
        viewer_id = "view_e2e_01"
        st, _, _ = json_req(
            f"{hub_url}/api/v1/previews/subscribe",
            "POST",
            {"viewerId": viewer_id, "deviceId": "dev_e2e_a", "sourceId": "src_mock_display_1"},
            ctx=tls_ctx,
        )
        assert st == 200

        def has_jpeg():
            s, h, raw = http_req(
                f"{hub_url}/api/v1/previews/dev_e2e_a/src_mock_display_1/latest.jpg",
                ctx=tls_ctx,
            )
            return (s == 200 and raw.startswith(b"\xff\xd8") and raw.endswith(b"\xff\xd9") and "X-Captured-At-Utc" in h)

        wait_until("live preview JPEG from Agent A", has_jpeg)

        # Revoke preview locally on Agent A -> Hub cache MUST clear immediately
        st, _, _ = json_req(
            f"{agent_a_url}/local/sources/src_mock_display_1/permissions",
            "POST",
            {"allowPreview": False, "allowRecord": True},
        )
        assert st == 200
        wait_until(
            "preview cache cleared on revoke",
            lambda: http_req(f"{hub_url}/api/v1/previews/dev_e2e_a/src_mock_display_1/latest.jpg", ctx=tls_ctx)[0] == 204,
        )

        # Re-enable preview and verify unsubscribe clears cache
        json_req(
            f"{agent_a_url}/local/sources/src_mock_display_1/permissions",
            "POST",
            {"allowPreview": True, "allowRecord": True},
        )
        json_req(
            f"{hub_url}/api/v1/previews/unsubscribe",
            "POST",
            {"viewerId": viewer_id, "deviceId": "dev_e2e_a", "sourceId": "src_mock_display_1"},
            ctx=tls_ctx,
        )
        assert http_req(f"{hub_url}/api/v1/previews/dev_e2e_a/src_mock_display_1/latest.jpg", ctx=tls_ctx)[0] == 204
        print("      ✓ Preview JPEG stream, local revoke clear, and unsubscribe verified")

        # 4. Preflight conflict check + Partial start failure isolation
        print("[4/8] Verifying whole-batch conflict preflight & single-track start failure isolation...")
        st, _, pre = json_req(
            f"{hub_url}/api/v1/sessions/preflight",
            "POST",
            {
                "targetId": "tgt_local_default",
                "tracks": [
                    {"deviceId": "dev_e2e_a", "sourceId": "src_mock_window_code", "label": "Code"},
                    {"deviceId": "dev_e2e_a", "sourceId": "src_mock_window_browser", "label": "Browser"},
                ],
            },
            ctx=tls_ctx,
        )
        assert st == 200 and not pre["ready"]
        assert all(t["errorCode"] == "conflict_shared_encoder" for t in pre["tracks"])

        # Configure Agent A: 256KB segments + inject failure on window_code + mid-upload drop at 64KB
        json_req(f"{agent_a_url}/local/mock/fault", "POST", {"action": "set_segment_size", "sizeBytes": 262144})
        json_req(f"{agent_a_url}/local/mock/fault", "POST", {"action": "fail_source", "target": "src_mock_window_code"})
        json_req(
            f"{agent_a_url}/local/uploader/simulate-interrupt",
            "POST",
            {"interruptAfterBytes": 65536, "chunkSizeBytes": 65536},
        )

        # Start 3-track session (A display_1 succeeds, A window_code fails, B display_1 succeeds)
        start_cmd_id = "cmd_e2e_idempotent_001"
        st, _, sess = json_req(
            f"{hub_url}/api/v1/sessions",
            "POST",
            {
                "name": "E2E-双机故障演练",
                "targetId": "tgt_local_default",
                "commandId": start_cmd_id,
                "tracks": [
                    {"deviceId": "dev_e2e_a", "sourceId": "src_mock_display_1", "label": "A-主屏"},
                    {"deviceId": "dev_e2e_a", "sourceId": "src_mock_window_code", "label": "A-故障窗口"},
                    {"deviceId": "dev_e2e_b", "sourceId": "src_mock_display_1", "label": "B-主屏"},
                ],
            },
            ctx=tls_ctx,
        )
        assert st == 201
        sess_id = sess["sessionId"]
        tracks_by_label = {t["label"]: t for t in sess["tracks"]}
        assert tracks_by_label["A-主屏"]["recordingStatus"] == "recording"
        assert tracks_by_label["A-故障窗口"]["recordingStatus"] == "failed"
        assert tracks_by_label["B-主屏"]["recordingStatus"] == "recording"
        print(f"      ✓ Session {sess_id} started: 2 recording, 1 isolated failure")

        # 5. Markers (manual + external), duplicate/expired Start, segment split, source drift
        print("[5/8] Verifying markers, idempotent/expired commands, segment split & source drift...")
        st, _, m1 = json_req(
            f"{hub_url}/api/v1/sessions/{sess_id}/markers",
            "POST",
            {"source": "manual", "label": "手动重点", "note": "检查画面"},
            ctx=tls_ctx,
        )
        assert st == 201 and m1["source"] == "manual"
        st, _, m2 = json_req(
            f"{hub_url}/api/v1/sessions/{sess_id}/markers",
            "POST",
            {
                "source": "external",
                "trackId": tracks_by_label["A-主屏"]["trackId"],
                "label": "turn-87",
                "metadata": {"tool": "e2e-harness", "turn": 87},
            },
            ctx=tls_ctx,
        )
        assert st == 201 and m2["source"] == "external"

        # Duplicate Start command idempotency
        st, _, dup_ack = json_req(
            f"{hub_url}/api/v1/admin/devices/dev_e2e_a/raw-command",
            "POST",
            {
                "commandId": start_cmd_id,
                "sessionId": sess_id,
                "kind": "start",
                "issuedAtUtc": "2026-12-23T00:00:00.000Z",
                "expiresAtUtc": "2099-01-01T00:00:00.000Z",
                "targetId": "tgt_local_default",
                "tracks": [{"trackId": tracks_by_label["A-主屏"]["trackId"], "sourceId": "src_mock_display_1"}],
            },
            ctx=tls_ctx,
        )
        assert st == 200 and dup_ack["duplicate"] is True

        # Expired Start command rejection
        st, _, exp_ack = json_req(
            f"{hub_url}/api/v1/admin/devices/dev_e2e_a/raw-command",
            "POST",
            {
                "commandId": "cmd_expired_test",
                "sessionId": "sess_expired_test",
                "kind": "start",
                "issuedAtUtc": "2020-01-01T00:00:00.000Z",
                "expiresAtUtc": "2020-01-01T00:00:10.000Z",
                "targetId": "tgt_local_default",
                "tracks": [{"trackId": "trk_exp", "sourceId": "src_mock_display_1"}],
            },
            ctx=tls_ctx,
        )
        assert st == 200 and exp_ack["expired"] is True and exp_ack["trackResults"][0]["errorCode"] == "command_expired"

        # Trigger segment split on Agent A (produces 001.mkv while continuing 002.mkv)
        st, _, _ = json_req(
            f"{agent_a_url}/local/mock/fault",
            "POST",
            {"action": "segment_split", "target": tracks_by_label["A-主屏"]["trackId"]},
        )
        assert st == 200

        # Trigger source drift on Agent A (blocks preview + logs critical anomaly, recording keeps running!)
        st, _, _ = json_req(
            f"{agent_a_url}/local/mock/fault",
            "POST",
            {"action": "source_drift", "target": "src_mock_display_1"},
        )
        assert st == 200
        # Let during-recording clock sync tick at least once (interval is 2s)
        time.sleep(2.5)
        print("      ✓ Markers, duplicate/expired command guards, segment split & drift verified")

        # 6. Hub CRASH & RESTART during active recording!
        print("[6/8] Simulating Hub crash (SIGKILL) & restart during active recording...")
        pm.kill_proc(hub_proc)
        time.sleep(0.5)

        # Verify both Agents are STILL recording locally while Hub is dead!
        _, _, st_a = json_req(f"{agent_a_url}/local/status")
        _, _, st_b = json_req(f"{agent_b_url}/local/status")
        assert st_a["activeRecording"]["ownership"] == "lumi_dock" and len(st_a["activeRecording"]["tracks"]) == 1
        assert st_b["activeRecording"]["ownership"] == "lumi_dock" and len(st_b["activeRecording"]["tracks"]) == 1

        # Restart Hub with same data-dir
        hub_proc = pm.start("hub-restarted", hub_cmd, tmp / "hub-restarted.log")
        wait_until("restarted hub healthy", lambda: http_req(f"{hub_url}/api/v1/health", ctx=tls_ctx)[0] == 200)
        wait_until("both agents reconnected & reconciled", both_online)

        # Verify Hub reconciled both active tracks back to recording!
        _, _, detail_after_restart = json_req(f"{hub_url}/api/v1/sessions/{sess_id}", ctx=tls_ctx)
        reconciled_tracks = {t["label"]: t for t in detail_after_restart["session"]["tracks"]}
        assert reconciled_tracks["A-主屏"]["recordingStatus"] == "recording"
        assert reconciled_tracks["B-主屏"]["recordingStatus"] == "recording"

        # Stop recording cleanly -> triggers final segments + resumable chunked upload (with simulated mid-upload drop on A!)
        st, _, _ = json_req(f"{hub_url}/api/v1/sessions/{sess_id}/stop", "POST", {}, ctx=tls_ctx)
        assert st == 200
        print("      ✓ Hub crash/restart survived with zero recording interruption & clean reconcile")

        # 7. Verify resumed chunked upload, SHA-256 verification, manifests, preserved local originals & conflict protection
        print("[7/8] Verifying resumed chunked archive, SHA-256, manifests, local retention & conflict guard...")

        def session_archived():
            _, _, d = json_req(f"{hub_url}/api/v1/sessions/{sess_id}", ctx=tls_ctx)
            s = d["session"]
            return s["summary"]["archivedTracks"] == 2 and s["status"] == "completed_with_issues"

        wait_until("2 tracks archived after mid-transfer resume", session_archived, timeout=25.0)

        _, _, final_detail = json_req(f"{hub_url}/api/v1/sessions/{sess_id}", ctx=tls_ctx)
        sm = final_detail["session"]
        mm = final_detail["markers"]

        assert sm["summary"]["finishedTracks"] == 2
        assert sm["summary"]["failedTracks"] == 1
        assert sm["summary"]["archivedTracks"] == 2
        assert len(mm["markers"]) == 2
        assert len(sm["clockSync"]) == 2
        assert all(len(cs["samples"]) >= 2 for cs in sm["clockSync"])

        tr_a = next(t for t in sm["tracks"] if t["label"] == "A-主屏")
        assert len(tr_a["segments"]) == 2, f"expected 2 split segments on A, got {len(tr_a['segments'])}"
        assert any(an["code"] == "source_drift" for an in tr_a["anomalies"]), "missing source_drift anomaly"

        # Verify files on Hub archive disk match SHA-256 and session.json/markers.json are valid offline!
        proj_dirs = list((local_rec_dir / "lumi-dock").iterdir())
        assert len(proj_dirs) == 1
        proj_dir = proj_dirs[0]
        disk_session = json.loads((proj_dir / "session.json").read_text("utf-8"))
        disk_markers = json.loads((proj_dir / "markers.json").read_text("utf-8"))
        assert disk_session["sessionId"] == sess_id and len(disk_markers["markers"]) == 2
        for tr in disk_session["tracks"]:
            for seg in tr["segments"]:
                fpath = proj_dir / seg["relativePath"]
                assert fpath.exists(), f"archived segment missing: {fpath}"
                assert sha256_file(fpath) == seg["sha256"], f"sha256 mismatch on disk for {fpath}"

        # Verify Agent local originals were NOT deleted after verification!
        _, _, st_a_done = json_req(f"{agent_a_url}/local/status")
        assert len(st_a_done["uploads"]) == 2
        for u in st_a_done["uploads"]:
            assert u["status"] == "verified"
            assert Path(u["localPath"]).exists(), f"local original must be preserved: {u['localPath']}"

        # Verify conflict protection: attempting init with same segmentId but DIFFERENT sha256 returns 409 and preserves file
        seg0 = tr_a["segments"][0]
        st_conf, _, conf_body = json_req(
            f"{hub_url}/api/v1/uploads/init",
            "POST",
            {
                "sessionId": sess_id,
                "trackId": tr_a["trackId"],
                "segmentId": seg0["segmentId"],
                "sequence": seg0["sequence"],
                "ext": "mkv",
                "sizeBytes": seg0["sizeBytes"],
                "sha256": "f" * 64,
            },
            headers={"X-Device-Id": "dev_e2e_a", "X-Device-Token": device_token},
            ctx=tls_ctx,
        )
        assert st_conf == 409 and conf_body["status"] == "conflict"
        assert sha256_file(proj_dir / seg0["relativePath"]) == seg0["sha256"]
        print("      ✓ Resumed upload, SHA-256, offline manifests, local originals & conflict guard verified")

        # 8. NAS sentinel unmount protection + Offline local emergency stop on Agent B
        print("[8/8] Verifying NAS sentinel unmount protection & offline Agent local emergency stop...")
        json_req(f"{agent_a_url}/local/mock/fault", "POST", {"action": "clear_drift"})
        st, _, _ = json_req(
            f"{hub_url}/api/v1/admin/targets",
            "POST",
            {
                "targetId": "tgt_nas_e2e",
                "name": "E2E NAS",
                "kind": "nas",
                "rootPath": str(nas_mount_dir),
                "sentinelFile": ".nas-mounted",
            },
            ctx=tls_ctx,
        )
        assert st == 200

        # Start recording to unmounted NAS target (must still allow recording!)
        st, _, nas_sess = json_req(
            f"{hub_url}/api/v1/sessions",
            "POST",
            {
                "name": "NAS-断挂与本机急停演练",
                "targetId": "tgt_nas_e2e",
                "tracks": [{"deviceId": "dev_e2e_b", "sourceId": "src_mock_display_1", "label": "B-NAS测试"}],
            },
            ctx=tls_ctx,
        )
        assert st == 201
        nas_sess_id = nas_sess["sessionId"]

        # Kill Hub -> user presses LOCAL EMERGENCY STOP on Agent B (127.0.0.1) while Hub is offline!
        pm.kill_proc(hub_proc)
        time.sleep(0.3)
        st, _, stop_res = json_req(f"{agent_b_url}/local/stop", "POST")
        assert st == 200 and stop_res["stoppedTracks"] == 1

        # Verify nothing written to unmounted NAS directory!
        assert not (nas_mount_dir / "lumi-dock").exists(), "must not write into unmounted NAS directory"

        # Restart Hub (still unmounted) -> Agent B reconnects & replays buffered local_stopped + final list
        hub_proc = pm.start("hub-nas-restart", hub_cmd, tmp / "hub-nas.log")
        wait_until("hub up for NAS test", lambda: http_req(f"{hub_url}/api/v1/health", ctx=tls_ctx)[0] == 200)
        wait_until(
            "Agent B replayed offline local_stop",
            lambda: json_req(f"{hub_url}/api/v1/sessions/{nas_sess_id}", ctx=tls_ctx)[2]["session"]["tracks"][0]["recordingStatus"] == "local_stopped",
        )
        assert not (nas_mount_dir / "lumi-dock").exists(), "still unmounted; must remain untouched"

        # Mount NAS (create sentinel) -> Agent B automatically uploads & verifies segment into NAS!
        (nas_mount_dir / ".nas-mounted").write_text("mounted\n", encoding="utf-8")
        wait_until(
            "NAS archive completed after mount restored",
            lambda: json_req(f"{hub_url}/api/v1/sessions/{nas_sess_id}", ctx=tls_ctx)[2]["session"]["summary"]["archivedTracks"] == 1,
            timeout=20.0,
        )
        nas_projects = list((nas_mount_dir / "lumi-dock").iterdir())
        assert len(nas_projects) == 1 and (nas_projects[0] / "session.json").exists()
        print("      ✓ NAS sentinel protection + offline local stop + auto-recovery upload verified")

        print("\n============================================================")
        print("ALL 8 E2E & FAULT-RECOVERY SCENARIOS PASSED!")
        print("============================================================")
    except Exception:
        print("\n[e2e] FAILED! Dumping recent logs for diagnostics:", file=sys.stderr)
        for lp in sorted(tmp.glob("*.log")):
            print(f"--- {lp.name} ---", file=sys.stderr)
            print(lp.read_text(errors="replace")[-2500:], file=sys.stderr)
        raise
    finally:
        pm.stop_all()
        shutil.rmtree(tmp, ignore_errors=True)


if __name__ == "__main__":
    main()
