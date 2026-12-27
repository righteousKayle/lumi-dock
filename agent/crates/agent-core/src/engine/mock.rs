use super::{
    validate_batch_conflicts, CaptureEngine, ClosedSegment, EngineAsyncEvent, EngineSource,
    PreviewImage, TrackStopOutcome,
};
use crate::protocol::{
    new_id, now_utc, ActiveRecordingSnapshot, ActiveTrackSnapshot, CommandTrackResult,
    CommandTrackSpec, SegmentDescriptor,
};
use async_trait::async_trait;
use image::{codecs::jpeg::JpegEncoder, Rgb, RgbImage};
use sha2::{Digest, Sha256};
use std::collections::{HashMap, HashSet};
use std::path::PathBuf;
use std::sync::atomic::{AtomicU64, Ordering};
use std::time::Instant;
use tokio::sync::{mpsc, Mutex};

struct ActiveMockTrack {
    session_id: String,
    target_id: String,
    track_id: String,
    source_id: String,
    started_at_utc: String,
    started_mono: Instant,
    segment_seq: i32,
    seg_started_at_utc: String,
    seg_started_mono: Instant,
    completed_segments: Vec<ClosedSegment>,
}

struct MockState {
    sources: Vec<EngineSource>,
    active_session_id: Option<String>,
    active_target_id: Option<String>,
    tracks: HashMap<String, ActiveMockTrack>,
    fail_sources: HashSet<String>,
    drifted_sources: HashSet<String>,
    external_unknown_recording: bool,
    segment_size_bytes: usize,
}

pub struct MockEngine {
    recordings_dir: PathBuf,
    boot_instant: Instant,
    preview_seq: AtomicU64,
    state: Mutex<MockState>,
    event_tx: mpsc::UnboundedSender<EngineAsyncEvent>,
}

impl MockEngine {
    pub fn new(
        recordings_dir: PathBuf,
        boot_instant: Instant,
        event_tx: mpsc::UnboundedSender<EngineAsyncEvent>,
        device_label: &str,
    ) -> Self {
        let _ = std::fs::create_dir_all(&recordings_dir);
        let sources = vec![
            EngineSource {
                source_id: "src_mock_display_1".into(),
                name: format!("{} · 主屏幕 1", device_label),
                kind: "display".into(),
                independent_stop: true,
                conflict_group: None,
                capabilities: vec!["record".into(), "preview".into(), "independent_stop".into()],
                snapshot_hash: Some("mock_snap_display_1".into()),
            },
            EngineSource {
                source_id: "src_mock_window_code".into(),
                name: format!("{} · 编辑器窗口", device_label),
                kind: "window".into(),
                independent_stop: true,
                conflict_group: Some("shared_enc_a".into()),
                capabilities: vec!["record".into(), "preview".into(), "independent_stop".into()],
                snapshot_hash: Some("mock_snap_window_code".into()),
            },
            EngineSource {
                source_id: "src_mock_window_browser".into(),
                name: format!("{} · 浏览器窗口", device_label),
                kind: "window".into(),
                independent_stop: true,
                conflict_group: Some("shared_enc_a".into()),
                capabilities: vec!["record".into(), "preview".into(), "independent_stop".into()],
                snapshot_hash: Some("mock_snap_window_browser".into()),
            },
            EngineSource {
                source_id: "src_mock_composite".into(),
                name: format!("{} · 合成画面", device_label),
                kind: "composite".into(),
                independent_stop: false,
                conflict_group: None,
                capabilities: vec!["record".into(), "preview".into()],
                snapshot_hash: Some("mock_snap_composite".into()),
            },
        ];

        Self {
            recordings_dir,
            boot_instant,
            preview_seq: AtomicU64::new(0),
            state: Mutex::new(MockState {
                sources,
                active_session_id: None,
                active_target_id: None,
                tracks: HashMap::new(),
                fail_sources: HashSet::new(),
                drifted_sources: HashSet::new(),
                external_unknown_recording: false,
                segment_size_bytes: 128 * 1024, // 128 KiB default realistic verifiable mock segment
            }),
            event_tx,
        }
    }

    fn write_mock_segment(
        &self,
        tr: &ActiveMockTrack,
        size_bytes: usize,
    ) -> Result<ClosedSegment, String> {
        let seg_dir = self.recordings_dir.join(&tr.session_id).join(&tr.track_id);
        std::fs::create_dir_all(&seg_dir).map_err(|e| e.to_string())?;
        let filename = format!("{:03}.mkv", tr.segment_seq);
        let path = seg_dir.join(&filename);
        let segment_id = new_id("seg");
        let ended_at = now_utc();
        let mono_start = tr.seg_started_mono.duration_since(self.boot_instant).as_millis() as i64;
        let mono_end = Instant::now().duration_since(self.boot_instant).as_millis() as i64;
        let duration_ms = (mono_end - mono_start).max(1);

        // Build deterministic verifiable binary payload with EBML-like magic + metadata header
        let header = format!(
            "LUMIDOCK-MOCK-MKV|sess={}|track={}|seg={}|seq={}|src={}|start={}|end={}\n",
            tr.session_id, tr.track_id, segment_id, tr.segment_seq, tr.source_id, tr.seg_started_at_utc, ended_at
        );
        let target_len = size_bytes.max(header.len() + 64);
        let mut data = Vec::with_capacity(target_len);
        data.extend_from_slice(&[0x1A, 0x45, 0xDF, 0xA3]); // Matroska EBML header bytes
        data.extend_from_slice(header.as_bytes());
        let mut seed: u8 = (tr.segment_seq as u8).wrapping_mul(31).wrapping_add(7);
        while data.len() < target_len {
            seed = seed.wrapping_mul(73).wrapping_add(19);
            data.push(seed);
        }
        std::fs::write(&path, &data).map_err(|e| e.to_string())?;

        let sha = hex::encode(Sha256::digest(&data));
        Ok(ClosedSegment {
            session_id: tr.session_id.clone(),
            track_id: tr.track_id.clone(),
            target_id: tr.target_id.clone(),
            local_path: path,
            descriptor: SegmentDescriptor {
                segment_id,
                sequence: tr.segment_seq,
                filename,
                ext: "mkv".into(),
                size_bytes: data.len() as i64,
                sha256: sha,
                started_at_utc: Some(tr.seg_started_at_utc.clone()),
                ended_at_utc: Some(ended_at),
                monotonic_start_ms: mono_start,
                monotonic_end_ms: mono_end,
                duration_ms,
            },
        })
    }
}

#[async_trait]
impl CaptureEngine for MockEngine {
    fn engine_kind(&self) -> &'static str {
        "mock"
    }

    fn concurrency_limit(&self) -> i32 {
        4
    }

    async fn is_connected(&self) -> bool {
        true
    }

    async fn list_sources(&self) -> Result<Vec<EngineSource>, String> {
        Ok(self.state.lock().await.sources.clone())
    }

    async fn prepare_tracks(
        &self,
        specs: &[CommandTrackSpec],
        authorized_snapshots: &HashMap<String, Option<String>>,
    ) -> Vec<CommandTrackResult> {
        let st = self.state.lock().await;
        if st.external_unknown_recording {
            return specs
                .iter()
                .map(|sp| CommandTrackResult {
                    track_id: sp.track_id.clone(),
                    source_id: sp.source_id.clone(),
                    status: "rejected".into(),
                    error_code: Some("external_recording_active".into()),
                    error_message: Some("检测到外部未知录制正在运行，请先在本机确认".into()),
                    conflict_group: None,
                    engine_confirmed_at_utc: None,
                    first_frame_at_utc: None,
                    first_frame_known: false,
                })
                .collect();
        }
        let conflicts = validate_batch_conflicts(&st.sources, specs, self.concurrency_limit());
        let src_map: HashMap<&str, &EngineSource> = st.sources.iter().map(|s| (s.source_id.as_str(), s)).collect();

        specs
            .iter()
            .map(|sp| {
                if let Some((code, msg, cg)) = conflicts.get(&sp.track_id) {
                    return CommandTrackResult {
                        track_id: sp.track_id.clone(),
                        source_id: sp.source_id.clone(),
                        status: "rejected".into(),
                        error_code: Some(code.clone()),
                        error_message: Some(msg.clone()),
                        conflict_group: cg.clone(),
                        engine_confirmed_at_utc: None,
                        first_frame_at_utc: None,
                        first_frame_known: false,
                    };
                }
                let Some(src) = src_map.get(sp.source_id.as_str()) else {
                    return CommandTrackResult {
                        track_id: sp.track_id.clone(),
                        source_id: sp.source_id.clone(),
                        status: "failed".into(),
                        error_code: Some("source_missing".into()),
                        error_message: Some("目标采集源不存在或已关闭".into()),
                        conflict_group: None,
                        engine_confirmed_at_utc: None,
                        first_frame_at_utc: None,
                        first_frame_known: false,
                    };
                };
                if st.fail_sources.contains(&sp.source_id) {
                    return CommandTrackResult {
                        track_id: sp.track_id.clone(),
                        source_id: sp.source_id.clone(),
                        status: "failed".into(),
                        error_code: Some("source_missing".into()),
                        error_message: Some("模拟故障：目标窗口已关闭".into()),
                        conflict_group: None,
                        engine_confirmed_at_utc: None,
                        first_frame_at_utc: None,
                        first_frame_known: false,
                    };
                }
                if st.drifted_sources.contains(&sp.source_id) {
                    return CommandTrackResult {
                        track_id: sp.track_id.clone(),
                        source_id: sp.source_id.clone(),
                        status: "rejected".into(),
                        error_code: Some("source_drift".into()),
                        error_message: Some("采集源当前快照偏离已授权状态，请重新确认授权".into()),
                        conflict_group: None,
                        engine_confirmed_at_utc: None,
                        first_frame_at_utc: None,
                        first_frame_known: false,
                    };
                }
                if let Some(Some(expected_hash)) = authorized_snapshots.get(&sp.source_id) {
                    if src.snapshot_hash.as_deref() != Some(expected_hash.as_str()) {
                        return CommandTrackResult {
                            track_id: sp.track_id.clone(),
                            source_id: sp.source_id.clone(),
                            status: "rejected".into(),
                            error_code: Some("source_drift".into()),
                            error_message: Some("采集源快照与授权时不一致，已拦截启动".into()),
                            conflict_group: None,
                            engine_confirmed_at_utc: None,
                            first_frame_at_utc: None,
                            first_frame_known: false,
                        };
                    }
                }
                CommandTrackResult {
                    track_id: sp.track_id.clone(),
                    source_id: sp.source_id.clone(),
                    status: "ready".into(),
                    error_code: None,
                    error_message: None,
                    conflict_group: src.conflict_group.clone(),
                    engine_confirmed_at_utc: None,
                    first_frame_at_utc: None,
                    first_frame_known: false,
                }
            })
            .collect()
    }

    async fn start_tracks(
        &self,
        session_id: &str,
        target_id: &str,
        specs: &[CommandTrackSpec],
        authorized_snapshots: &HashMap<String, Option<String>>,
        _duration_ms: u64,
    ) -> Vec<CommandTrackResult> {
        let pre = self.prepare_tracks(specs, authorized_snapshots).await;
        let mut st = self.state.lock().await;
        let mut results = Vec::with_capacity(specs.len());
        let mut any_started = false;

        for (sp, check) in specs.iter().zip(pre.into_iter()) {
            if check.status != "ready" {
                results.push(check);
                continue;
            }
            let now = now_utc();
            let mono = Instant::now();
            st.tracks.insert(
                sp.track_id.clone(),
                ActiveMockTrack {
                    session_id: session_id.to_string(),
                    target_id: target_id.to_string(),
                    track_id: sp.track_id.clone(),
                    source_id: sp.source_id.clone(),
                    started_at_utc: now.clone(),
                    started_mono: mono,
                    segment_seq: 1,
                    seg_started_at_utc: now.clone(),
                    seg_started_mono: mono,
                    completed_segments: vec![],
                },
            );
            any_started = true;
            results.push(CommandTrackResult {
                track_id: sp.track_id.clone(),
                source_id: sp.source_id.clone(),
                status: "recording".into(),
                error_code: None,
                error_message: None,
                conflict_group: check.conflict_group,
                engine_confirmed_at_utc: Some(now),
                first_frame_at_utc: None,
                first_frame_known: false,
            });
        }

        if any_started {
            st.active_session_id = Some(session_id.to_string());
            st.active_target_id = Some(target_id.to_string());
        }
        results
    }

    async fn stop_tracks(
        &self,
        session_id: Option<&str>,
        track_ids: &[String],
        terminal_status: &str,
        reason: Option<String>,
    ) -> Vec<TrackStopOutcome> {
        let mut st = self.state.lock().await;
        if let Some(req_sess) = session_id {
            if st.active_session_id.as_deref() != Some(req_sess) {
                return vec![];
            }
        }
        let target_ids: Vec<String> = if track_ids.is_empty() {
            st.tracks.keys().cloned().collect()
        } else {
            track_ids
                .iter()
                .filter(|id| st.tracks.contains_key(*id))
                .cloned()
                .collect()
        };

        let seg_size = st.segment_size_bytes;
        let mut outcomes = Vec::new();
        for tid in target_ids {
            if let Some(mut tr) = st.tracks.remove(&tid) {
                if let Ok(seg) = self.write_mock_segment(&tr, seg_size) {
                    tr.completed_segments.push(seg);
                }
                outcomes.push(TrackStopOutcome {
                    track_id: tr.track_id,
                    source_id: tr.source_id,
                    terminal_status: terminal_status.to_string(),
                    reason: reason.clone(),
                    segments: tr.completed_segments,
                });
            }
        }

        if st.tracks.is_empty() {
            st.active_session_id = None;
            st.active_target_id = None;
        }
        outcomes
    }

    async fn active_recording(&self) -> ActiveRecordingSnapshot {
        let st = self.state.lock().await;
        if st.external_unknown_recording {
            return ActiveRecordingSnapshot {
                ownership: "external_unknown".into(),
                session_id: None,
                target_id: None,
                tracks: vec![ActiveTrackSnapshot {
                    track_id: "external_unknown".into(),
                    source_id: "src_mock_display_1".into(),
                    status: "unknown".into(),
                    started_at_utc: None,
                    monotonic_elapsed_ms: 15000,
                    bytes_written: 0,
                    current_segment_seq: 1,
                }],
            };
        }
        if st.tracks.is_empty() {
            return ActiveRecordingSnapshot::default();
        }
        let tracks = st
            .tracks
            .values()
            .map(|tr| {
                let elapsed = tr.started_mono.elapsed().as_millis() as i64;
                ActiveTrackSnapshot {
                    track_id: tr.track_id.clone(),
                    source_id: tr.source_id.clone(),
                    status: "recording".into(),
                    started_at_utc: Some(tr.started_at_utc.clone()),
                    monotonic_elapsed_ms: elapsed,
                    bytes_written: (elapsed / 10).max(1024),
                    current_segment_seq: tr.segment_seq,
                }
            })
            .collect();
        ActiveRecordingSnapshot {
            ownership: "lumi_dock".into(),
            session_id: st.active_session_id.clone(),
            target_id: st.active_target_id.clone(),
            tracks,
        }
    }

    async fn capture_preview(&self, source_id: &str, max_width: u32, quality: u8) -> Result<PreviewImage, String> {
        let st = self.state.lock().await;
        if st.drifted_sources.contains(source_id) {
            return Err("source drifted; preview blocked".into());
        }
        let is_recording = st.tracks.values().any(|t| t.source_id == source_id);
        let idx = st
            .sources
            .iter()
            .position(|s| s.source_id == source_id)
            .ok_or_else(|| "source not found".to_string())?;
        drop(st);

        let seq = self.preview_seq.fetch_add(1, Ordering::Relaxed) + 1;
        let width = max_width.clamp(160, 640);
        let height = (width * 9) / 16;

        let palettes: [[u8; 3]; 4] = [
            [18, 52, 86],   // Deep slate blue
            [24, 72, 62],   // Emerald studio
            [68, 38, 86],   // Studio violet
            [82, 52, 24],   // Amber console
        ];
        let base = palettes[idx % palettes.len()];

        let mut img = RgbImage::new(width, height);
        let scan_x = ((seq * 19) % (width as u64)) as u32;
        for y in 0..height {
            for x in 0..width {
                let mut r = base[0].saturating_add(((x * 28) / width) as u8);
                let mut g = base[1].saturating_add(((y * 28) / height) as u8);
                let mut b = base[2].saturating_add((((x + y) * 20) / (width + height)) as u8);

                // Subtle grid lines
                if x % 40 == 0 || y % 40 == 0 {
                    r = r.saturating_add(16);
                    g = g.saturating_add(18);
                    b = b.saturating_add(22);
                }
                // Live moving time sweep bar
                if x >= scan_x && x < scan_x + 6 {
                    r = 56;
                    g = 189;
                    b = 248;
                }
                // Red REC indicator dot in top-right corner when recording
                if is_recording {
                    let dx = x as i32 - (width as i32 - 24);
                    let dy = y as i32 - 20;
                    if dx * dx + dy * dy <= 81 {
                        r = 239;
                        g = 68;
                        b = 68;
                    }
                }
                img.put_pixel(x, y, Rgb([r, g, b]));
            }
        }

        let mut buf = Vec::new();
        let mut enc = JpegEncoder::new_with_quality(&mut buf, quality.clamp(30, 95));
        enc.encode(img.as_raw(), width, height, image::ExtendedColorType::Rgb8)
            .map_err(|e| e.to_string())?;

        Ok(PreviewImage {
            width,
            height,
            jpeg_bytes: buf,
        })
    }

    async fn is_source_drifted(&self, source_id: &str) -> bool {
        self.state.lock().await.drifted_sources.contains(source_id)
    }

    async fn mock_inject_fault(
        &self,
        action: &str,
        target: Option<String>,
        size_bytes: Option<usize>,
    ) -> Result<String, String> {
        let mut st = self.state.lock().await;
        match action {
            "fail_source" => {
                let src = target.ok_or("sourceId required")?;
                st.fail_sources.insert(src.clone());
                Ok(format!("source {} will fail on start", src))
            }
            "clear_fail_source" => {
                if let Some(src) = target {
                    st.fail_sources.remove(&src);
                } else {
                    st.fail_sources.clear();
                }
                Ok("cleared fail sources".into())
            }
            "set_segment_size" => {
                let sz = size_bytes.ok_or("sizeBytes required")?;
                st.segment_size_bytes = sz;
                Ok(format!("mock segment size set to {} bytes", sz))
            }
            "segment_split" => {
                let tid = target
                    .or_else(|| st.tracks.keys().next().cloned())
                    .ok_or("no active track")?;
                let seg_size = st.segment_size_bytes;
                let tr = st.tracks.get_mut(&tid).ok_or("track not active")?;
                let seg = self.write_mock_segment(tr, seg_size)?;
                tr.completed_segments.push(seg.clone());
                tr.segment_seq += 1;
                tr.seg_started_at_utc = now_utc();
                tr.seg_started_mono = Instant::now();
                let _ = self.event_tx.send(EngineAsyncEvent::SegmentReady(seg));
                Ok(format!("split segment on track {}, now seq {}", tid, tr.segment_seq))
            }
            "early_stop" => {
                let tid = target
                    .or_else(|| st.tracks.keys().next().cloned())
                    .ok_or("no active track")?;
                let seg_size = st.segment_size_bytes;
                let mut tr = st.tracks.remove(&tid).ok_or("track not active")?;
                if let Ok(seg) = self.write_mock_segment(&tr, seg_size) {
                    tr.completed_segments.push(seg);
                }
                if st.tracks.is_empty() {
                    st.active_session_id = None;
                    st.active_target_id = None;
                }
                let outcome = TrackStopOutcome {
                    track_id: tr.track_id.clone(),
                    source_id: tr.source_id.clone(),
                    terminal_status: "aborted".into(),
                    reason: Some("模拟故障：单轨在录制中途异常中断".into()),
                    segments: tr.completed_segments,
                };
                let _ = self
                    .event_tx
                    .send(EngineAsyncEvent::TrackStoppedUnexpectedly(outcome));
                Ok(format!("triggered early stop on track {}", tid))
            }
            "source_drift" => {
                let src = target.unwrap_or_else(|| "src_mock_display_1".into());
                st.drifted_sources.insert(src.clone());
                let (sess_id, trk_id) = st
                    .tracks
                    .values()
                    .find(|t| t.source_id == src)
                    .map(|t| (Some(t.session_id.clone()), Some(t.track_id.clone())))
                    .unwrap_or((st.active_session_id.clone(), None));
                let mut details = HashMap::new();
                details.insert("simulated".into(), serde_json::json!(true));
                details.insert("sourceId".into(), serde_json::json!(src));
                let _ = self.event_tx.send(EngineAsyncEvent::SourceDrift {
                    session_id: sess_id,
                    track_id: trk_id,
                    source_id: src.clone(),
                    message: "模拟源漂移：当前采集画面偏离已授权快照，已立即阻断远程预览，保留本机录制".into(),
                    details,
                });
                Ok(format!("triggered source drift on {}", src))
            }
            "clear_drift" => {
                st.drifted_sources.clear();
                Ok("cleared drift state".into())
            }
            "set_external_unknown" => {
                let enable = target.as_deref() != Some("false");
                st.external_unknown_recording = enable;
                Ok(format!("external_unknown_recording={}", enable))
            }
            other => Err(format!("unknown fault action: {}", other)),
        }
    }
}
