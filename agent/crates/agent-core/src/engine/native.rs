//! Bundled screen capture. Only the selected monitor is passed to the encoder.
//! A successful spawn alone is not proof that the capture device is usable.
use super::*;
use crate::protocol::{new_id, now_utc, ActiveTrackSnapshot};
use sha2::{Digest, Sha256};
use std::{
    path::Path,
    process::Stdio,
    sync::Arc,
    time::{Duration, Instant},
};
use tokio::{
    io::{AsyncBufReadExt, AsyncReadExt, AsyncWriteExt, BufReader},
    process::{Child, Command},
    sync::{mpsc, Mutex},
    time::timeout,
};

#[derive(Clone)]
struct Screen {
    id: String,
    name: String,
    signature: String,
    input: Vec<String>,
    fallback: Vec<String>,
    helper: bool,
}

#[cfg(target_os = "linux")]
fn screens() -> Result<Vec<Screen>, String> {
    use x11rb::{connection::Connection, protocol::randr::ConnectionExt};
    if std::env::var_os("WAYLAND_DISPLAY").is_some() {
        return Ok(vec![Screen {
            id: "display_primary".into(),
            name: "系统授权的屏幕 · PipeWire".into(),
            signature: "portal".into(),
            input: vec![],
            fallback: vec![],
            helper: true,
        }]);
    }
    let (c, index) = x11rb::connect(None).map_err(|e| e.to_string())?;
    let root = c.setup().roots[index].root;
    let mut monitors = c
        .randr_get_monitors(root, true)
        .map_err(|e| e.to_string())?
        .reply()
        .map_err(|e| e.to_string())?
        .monitors;
    monitors.sort_by_key(|m| !m.primary);
    let display = std::env::var("DISPLAY").map_err(|e| e.to_string())?;
    Ok(monitors
        .into_iter()
        .enumerate()
        .map(|(i, m)| {
            let size = format!("{}x{}", m.width, m.height);
            let input = vec![
                "-f".into(),
                "x11grab".into(),
                "-framerate".into(),
                "24".into(),
                "-video_size".into(),
                size.clone(),
                "-i".into(),
                format!("{}+{},{}", display, m.x, m.y),
            ];
            Screen {
                id: if i == 0 {
                    "display_primary".into()
                } else {
                    format!("display_{}", m.name)
                },
                name: format!("{} · {}", if i == 0 { "主屏幕" } else { "扩展屏幕" }, size),
                signature: format!("x11-{}-{}-{}-{}", m.name, m.x, m.y, size),
                input,
                fallback: vec![],
                helper: false,
            }
        })
        .collect())
}

#[cfg(windows)]
fn screens() -> Result<Vec<Screen>, String> {
    use windows_sys::Win32::{
        Foundation::POINT,
        Graphics::Gdi::{MonitorFromPoint, MONITOR_DEFAULTTOPRIMARY},
        UI::{
            HiDpi::{SetThreadDpiAwarenessContext, DPI_AWARENESS_CONTEXT_PER_MONITOR_AWARE_V2},
            WindowsAndMessaging::{GetSystemMetrics, SM_CXSCREEN, SM_CYSCREEN},
        },
    };
    let (w, h, monitor) = unsafe {
        let prev = SetThreadDpiAwarenessContext(DPI_AWARENESS_CONTEXT_PER_MONITOR_AWARE_V2);
        let dims = (
            GetSystemMetrics(SM_CXSCREEN),
            GetSystemMetrics(SM_CYSCREEN),
            MonitorFromPoint(POINT { x: 0, y: 0 }, MONITOR_DEFAULTTOPRIMARY) as usize,
        );
        if !prev.is_null() {
            SetThreadDpiAwarenessContext(prev);
        }
        dims
    };
    if w <= 0 || h <= 0 || monitor == 0 {
        return Err("找不到交互桌面".into());
    }
    let size = format!("{w}x{h}");
    // Windows Graphics Capture; keep the OS border visible. Use the same primary
    // rectangle for legacy GDI fallback on systems without WGC.
    let input=vec!["-filter_complex".into(),format!("gfxcapture=hmonitor={monitor}:max_framerate=24:display_border=1,hwdownload,format=bgra,setpts=PTS-STARTPTS")];
    let fallback = vec![
        "-f".into(),
        "gdigrab".into(),
        "-framerate".into(),
        "24".into(),
        "-offset_x".into(),
        "0".into(),
        "-offset_y".into(),
        "0".into(),
        "-video_size".into(),
        size.clone(),
        "-i".into(),
        "desktop".into(),
    ];
    Ok(vec![Screen {
        id: "display_primary".into(),
        name: format!("主屏幕 · {size}"),
        signature: format!("win-{monitor}-{size}"),
        input,
        fallback,
        helper: false,
    }])
}

#[cfg(target_os = "macos")]
fn screens() -> Result<Vec<Screen>, String> {
    Ok(vec![Screen {
        id: "display_primary".into(),
        name: "主屏幕 · ScreenCaptureKit".into(),
        signature: "mac-primary".into(),
        input: vec![],
        fallback: vec![],
        helper: true,
    }])
}

fn binary(name: &str) -> PathBuf {
    std::env::current_exe()
        .expect("agent executable")
        .with_file_name(format!("{}{}", name, std::env::consts::EXE_SUFFIX))
}
fn process(name: &str) -> Command {
    let mut p = Command::new(binary(name));
    #[cfg(windows)]
    p.creation_flags(0x08000000);
    p.kill_on_drop(true);
    p
}
fn encoder(screen: &Screen, compat: bool, preview: Option<u32>) -> Command {
    if screen.helper {
        let mut cmd = process("lumi-capture");
        if let Some(w) = preview {
            cmd.args(["preview", &w.to_string()]);
        } else {
            cmd.arg("record");
        }
        return cmd;
    }
    let mut cmd = process("ffmpeg");
    cmd.args(["-hide_banner", "-loglevel", "error", "-n"]);
    let wgc = cfg!(windows) && !compat;
    let mut vf = if let Some(w) = preview {
        format!("scale={w}:-2")
    } else {
        "scale='min(1920,iw)':-2:flags=fast_bilinear,format=yuv420p".into()
    };
    let mut codec = vec![
        "-c:v",
        "libx264",
        "-preset",
        "veryfast",
        "-tune",
        "zerolatency",
        "-crf",
        "19",
        "-threads",
        "6",
    ];
    if !compat && preview.is_none() {
        if cfg!(windows) {
            vf.push_str(",format=nv12");
            codec = vec!["-c:v", "h264_mf", "-hw_encoding", "1", "-b:v", "8M"];
        } else if Path::new("/dev/nvidia0").exists() {
            codec = vec!["-c:v", "h264_nvenc", "-b:v", "8M"];
        } else if Path::new("/dev/dri/renderD128").exists() {
            cmd.args(["-vaapi_device", "/dev/dri/renderD128"]);
            vf.push_str(",format=nv12,hwupload");
            codec = vec!["-c:v", "h264_vaapi", "-b:v", "8M"];
        }
    }
    if wgc {
        cmd.arg(&screen.input[0])
            .arg(format!("{},{}", screen.input[1], vf));
    } else {
        cmd.args(if compat && !screen.fallback.is_empty() {
            &screen.fallback
        } else {
            &screen.input
        })
        .args(["-vf", &vf]);
    }
    cmd.arg("-an");
    if preview.is_some() {
        cmd.args([
            "-frames:v",
            "1",
            "-c:v",
            "mjpeg",
            "-q:v",
            "5",
            "-f",
            "image2pipe",
            "pipe:1",
        ]);
    } else {
        cmd.args(codec).args([
            "-r",
            "24",
            "-g",
            "48",
            "-movflags",
            "+frag_keyframe+delay_moov+default_base_moof",
            "-stats_period",
            "0.15",
            "-progress",
            "pipe:1",
        ]);
    }
    cmd
}

struct Recording {
    child: Child,
    session: String,
    target: String,
    track: String,
    source: String,
    signature: String,
    path: PathBuf,
    utc: String,
    start: Instant,
    limit_ms: u64,
    bounded: bool,
}
pub struct NativeEngine {
    dir: PathBuf,
    boot: Instant,
    active: Mutex<Option<Recording>>,
}

impl NativeEngine {
    pub fn new(
        dir: PathBuf,
        boot: Instant,
        tx: mpsc::UnboundedSender<EngineAsyncEvent>,
    ) -> Arc<Self> {
        let engine = Arc::new(Self {
            dir,
            boot,
            active: Mutex::new(None),
        });
        let weak = Arc::downgrade(&engine);
        tokio::spawn(async move {
            loop {
                tokio::time::sleep(Duration::from_millis(800)).await;
                let Some(e) = weak.upgrade() else { break };
                let mut guard = e.active.lock().await;
                let Some(rec) = guard.as_mut() else { continue };
                let same = screens().is_ok_and(|v| {
                    v.iter()
                        .any(|s| s.id == rec.source && s.signature == rec.signature)
                });
                let exit = rec.child.try_wait();
                // A bounded encoder may finish before the local stop timer fires.
                if matches!(&exit, Ok(Some(code)) if code.success())
                    && rec.limit_ms > 0
                    && rec.start.elapsed().as_millis() + 250 >= rec.limit_ms as u128
                {
                    continue;
                }
                if !same || !matches!(exit, Ok(None)) {
                    let r = guard.take().unwrap();
                    let out = e
                        .finish(
                            r,
                            "early_stopped",
                            Some("显示器变更或编码器意外退出".into()),
                        )
                        .await;
                    let _ = tx.send(EngineAsyncEvent::TrackStoppedUnexpectedly(out));
                }
            }
        });
        engine
    }
    async fn launch(
        &self,
        s: &Screen,
        session: &str,
        target: &str,
        sp: &CommandTrackSpec,
        duration_ms: u64,
    ) -> Result<Recording, String> {
        // Never use remote IDs as filesystem paths.
        let dir = self.dir.join(new_id("take"));
        tokio::fs::create_dir_all(&dir)
            .await
            .map_err(|e| e.to_string())?;
        let mut last = String::new();
        // Our bundled NVENC API requires driver 610+. Avoid opening the
        // screen twice and delaying start on older Linux drivers.
        let software_only = cfg!(target_os = "linux")
            && !s.helper
            && std::fs::read_to_string("/sys/module/nvidia/version")
                .ok()
                .and_then(|v| v.split('.').next()?.parse::<u32>().ok())
                .is_some_and(|n| n < 610);
        for compat in [false, true] {
            if software_only && !compat {
                continue;
            }
            if s.helper && compat {
                break;
            }
            let path = dir.join(if compat { "compat.mp4" } else { "screen.mp4" });
            let mut cmd = encoder(s, compat, None);
            if !s.helper && duration_ms > 0 {
                cmd.args(["-t", &format!("{:.3}", duration_ms as f64 / 1000.)]);
            }
            let log =
                std::fs::File::create(path.with_extension("log")).map_err(|e| e.to_string())?;
            let utc = now_utc();
            let start = Instant::now();
            let mut child = cmd
                .arg(&path)
                .stdin(Stdio::piped())
                .stdout(Stdio::piped())
                .stderr(log)
                .spawn()
                .map_err(|e| e.to_string())?;
            let mut lines = BufReader::new(child.stdout.take().unwrap()).lines();
            let limit = if s.helper { 25 } else { 3 };
            let ready = timeout(Duration::from_secs(limit), async {
                while let Ok(Some(line)) = lines.next_line().await {
                    if line
                        .strip_prefix("frame=")
                        .and_then(|n| n.trim().parse::<u64>().ok())
                        .is_some_and(|n| n > 0)
                    {
                        return true;
                    }
                }
                false
            })
            .await
            .unwrap_or(false);
            if ready && matches!(child.try_wait(), Ok(None)) {
                tokio::spawn(async move { while let Ok(Some(_)) = lines.next_line().await {} });
                tracing::info!("native capture ready: {} compatibility={}", s.id, compat);
                return Ok(Recording {
                    child,
                    session: session.into(),
                    target: target.into(),
                    track: sp.track_id.clone(),
                    source: sp.source_id.clone(),
                    signature: s.signature.clone(),
                    path,
                    utc: if s.helper { now_utc() } else { utc },
                    start: if s.helper { Instant::now() } else { start },
                    limit_ms: duration_ms,
                    bounded: !s.helper && duration_ms > 0,
                });
            }
            let _ = child.kill().await;
            last = std::fs::read_to_string(path.with_extension("log")).unwrap_or_default();
            tracing::warn!("capture failed: {}", last);
        }
        Err(format!(
            "无法取得首帧，请检查系统录屏权限。{}",
            last.chars().take(240).collect::<String>()
        ))
    }
    async fn finish(
        &self,
        mut r: Recording,
        status: &str,
        reason: Option<String>,
    ) -> TrackStopOutcome {
        let end = Instant::now();
        let mut out = TrackStopOutcome {
            track_id: r.track.clone(),
            source_id: r.source.clone(),
            terminal_status: status.into(),
            reason,
            segments: vec![],
        };
        // Let -t close the last packet. Never wait on manual stop or revocation.
        if status == "ended"
            && r.bounded
            && end.duration_since(r.start).as_millis() >= r.limit_ms as u128
        {
            let _ = timeout(Duration::from_millis(250), r.child.wait()).await;
        }
        if let Some(mut stdin) = r.child.stdin.take() {
            let _ = stdin.write_all(b"q\n").await;
        }
        let ok = matches!(timeout(Duration::from_secs(5),r.child.wait()).await,Ok(Ok(code)) if code.success());
        if !ok {
            let _ = r.child.kill().await;
            out.terminal_status = "failed".into();
            out.reason = Some("编码器未正常结束，原始文件保留在本机".into());
            return out;
        }
        // In particular, hardware MFTs may emit SPS/PPS only with the first
        // packet. A non-empty file and a zero exit code do not ensure playback.
        if !cfg!(target_os = "macos") && !decodable(&r.path).await {
            out.terminal_status = "failed".into();
            out.reason = Some("无法解码首帧，原始文件保留在本机".into());
            return out;
        }
        match hash_video(&r.path).await {
            Ok((size, sha256)) if size > 0 => {
                let elapsed = end.duration_since(r.start).as_millis() as i64;
                let duration_ms = if r.limit_ms > 0 {
                    elapsed.min(r.limit_ms as i64)
                } else {
                    elapsed
                };
                let mono = r.start.duration_since(self.boot).as_millis() as i64;
                out.segments.push(ClosedSegment {
                    session_id: r.session,
                    track_id: r.track,
                    target_id: r.target,
                    local_path: r.path,
                    descriptor: SegmentDescriptor {
                        segment_id: new_id("seg"),
                        sequence: 1,
                        filename: "001.mp4".into(),
                        ext: "mp4".into(),
                        size_bytes: size,
                        sha256,
                        started_at_utc: Some(r.utc),
                        ended_at_utc: Some(now_utc()),
                        monotonic_start_ms: mono,
                        monotonic_end_ms: mono + duration_ms,
                        duration_ms,
                    },
                });
            }
            _ => {
                out.terminal_status = "failed".into();
                out.reason = Some("录制文件为空或不可读".into());
            }
        }
        out
    }
}
async fn decodable(path: &Path) -> bool {
    let mut ff = process("ffmpeg");
    ff.stdin(Stdio::null())
        .args(["-v", "error", "-xerror", "-i"])
        .arg(path)
        .args([
            "-map",
            "0:v:0",
            "-frames:v",
            "1",
            "-an",
            "-vf",
            "scale=2:2",
            "-pix_fmt",
            "rgb24",
            "-f",
            "rawvideo",
            "pipe:1",
        ]);
    matches!(timeout(Duration::from_secs(5),ff.output()).await, Ok(Ok(o)) if o.status.success() && o.stdout.len()==12)
}

async fn hash_video(path: &Path) -> std::io::Result<(i64, String)> {
    let mut file = tokio::fs::File::open(path).await?;
    let mut block = vec![0; 1024 * 1024];
    let mut hash = Sha256::new();
    let mut size = 0;
    loop {
        let count = file.read(&mut block).await?;
        if count == 0 {
            break;
        }
        hash.update(&block[..count]);
        size += count as i64;
    }
    Ok((size, hex::encode(hash.finalize())))
}

#[async_trait]
impl CaptureEngine for NativeEngine {
    fn engine_kind(&self) -> &'static str {
        "native"
    }
    fn concurrency_limit(&self) -> i32 {
        1
    }
    async fn is_connected(&self) -> bool {
        screens().is_ok_and(|v| {
            v.first()
                .is_some_and(|s| binary(if s.helper { "lumi-capture" } else { "ffmpeg" }).is_file())
        })
    }
    async fn list_sources(&self) -> Result<Vec<EngineSource>, String> {
        Ok(screens()?
            .into_iter()
            .map(|s| EngineSource {
                source_id: s.id,
                name: s.name,
                kind: "display".into(),
                independent_stop: true,
                conflict_group: Some("display".into()),
                capabilities: if s.helper && cfg!(target_os = "linux") {
                    vec!["record".into()]
                } else {
                    vec!["record".into(), "preview".into()]
                },
                snapshot_hash: Some(s.signature),
            })
            .collect())
    }
    async fn prepare_tracks(
        &self,
        specs: &[CommandTrackSpec],
        grants: &HashMap<String, Option<String>>,
    ) -> Vec<CommandTrackResult> {
        let busy = self.active.lock().await.is_some();
        let available = self.is_connected().await;
        let sources = self.list_sources().await.unwrap_or_default();
        specs
            .iter()
            .map(|sp| {
                let src = sources.iter().find(|s| s.source_id == sp.source_id);
                let err = if busy || specs.len() != 1 {
                    Some(("busy", "本机只支持同时录制一块屏幕"))
                } else if !available || src.is_none() {
                    Some(("unavailable", "找不到屏幕或内置采集组件"))
                } else if grants.get(&sp.source_id) != src.map(|s| &s.snapshot_hash) {
                    Some(("source_changed", "屏幕已变更，请在本机重新授权"))
                } else {
                    None
                };
                CommandTrackResult {
                    track_id: sp.track_id.clone(),
                    source_id: sp.source_id.clone(),
                    status: if err.is_some() { "rejected" } else { "ready" }.into(),
                    error_code: err.map(|e| e.0.into()),
                    error_message: err.map(|e| e.1.into()),
                    conflict_group: Some("display".into()),
                    engine_confirmed_at_utc: None,
                    first_frame_at_utc: None,
                    first_frame_known: false,
                }
            })
            .collect()
    }
    async fn start_tracks(
        &self,
        session: &str,
        target: &str,
        specs: &[CommandTrackSpec],
        grants: &HashMap<String, Option<String>>,
        duration_ms: u64,
    ) -> Vec<CommandTrackResult> {
        let mut res = self.prepare_tracks(specs, grants).await;
        if res.len() != 1 || res[0].status != "ready" {
            return res;
        }
        let mut guard = self.active.lock().await;
        let sp = &specs[0];
        let s = screens().unwrap_or_default().into_iter().find(|s| {
            s.id == sp.source_id && grants.get(&s.id).and_then(Option::as_ref) == Some(&s.signature)
        });
        let r = match s {
            Some(s) if guard.is_none() => self.launch(&s, session, target, sp, duration_ms).await,
            _ => Err("屏幕变更或正在录制".into()),
        };
        match r {
            Ok(rec) => {
                res[0].status = "recording".into();
                res[0].engine_confirmed_at_utc = Some(now_utc());
                *guard = Some(rec);
            }
            Err(e) => {
                res[0].status = "failed".into();
                res[0].error_code = Some("capture_failed".into());
                res[0].error_message = Some(e);
            }
        }
        res
    }
    async fn stop_tracks(
        &self,
        session: Option<&str>,
        ids: &[String],
        status: &str,
        reason: Option<String>,
    ) -> Vec<TrackStopOutcome> {
        let mut guard = self.active.lock().await;
        if guard.as_ref().is_some_and(|r| {
            session.is_none_or(|s| s == r.session) && (ids.is_empty() || ids.contains(&r.track))
        }) {
            let rec = guard.take().unwrap();
            return vec![self.finish(rec, status, reason).await];
        }
        vec![]
    }
    async fn active_recording(&self) -> ActiveRecordingSnapshot {
        let guard = self.active.lock().await;
        let Some(r) = guard.as_ref() else {
            return Default::default();
        };
        ActiveRecordingSnapshot {
            ownership: "lumi_dock".into(),
            session_id: Some(r.session.clone()),
            target_id: Some(r.target.clone()),
            tracks: vec![ActiveTrackSnapshot {
                track_id: r.track.clone(),
                source_id: r.source.clone(),
                status: "recording".into(),
                started_at_utc: Some(r.utc.clone()),
                monotonic_elapsed_ms: r.start.elapsed().as_millis() as i64,
                bytes_written: std::fs::metadata(&r.path)
                    .map(|m| m.len() as i64)
                    .unwrap_or_default(),
                current_segment_seq: 1,
            }],
        }
    }
    async fn capture_preview(&self, id: &str, width: u32, _: u8) -> Result<PreviewImage, String> {
        let s = screens()?
            .into_iter()
            .find(|s| s.id == id)
            .ok_or("画面不存在")?;
        if s.helper && cfg!(target_os = "linux") {
            return Err("Wayland 不支持独立预览".into());
        }
        for compat in [false, true] {
            if compat && s.fallback.is_empty() {
                break;
            }
            let mut cmd = encoder(&s, compat, Some(width.clamp(160, 1280)));
            cmd.stdin(Stdio::null());
            if let Ok(Ok(output)) = timeout(Duration::from_secs(3), cmd.output()).await {
                if let Ok(img) = image::load_from_memory(&output.stdout) {
                    return Ok(PreviewImage {
                        width: img.width(),
                        height: img.height(),
                        jpeg_bytes: output.stdout,
                    });
                }
            }
        }
        Err("无法预览".into())
    }
    async fn is_source_drifted(&self, id: &str) -> bool {
        !screens().is_ok_and(|v| v.iter().any(|s| s.id == id))
    }
}
