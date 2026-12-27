use super::{
    CaptureEngine, ClosedSegment, EngineAsyncEvent, EngineSource, PreviewImage, TrackStopOutcome,
};
use crate::protocol::{
    new_id, now_utc, ActiveRecordingSnapshot, ActiveTrackSnapshot, CommandTrackResult,
    CommandTrackSpec, SegmentDescriptor,
};
use async_trait::async_trait;
use base64::Engine as _;
use futures_util::{SinkExt, StreamExt};
use serde_json::{json, Value};
use sha2::{Digest, Sha256};
use std::collections::{HashMap, HashSet};
use std::path::{Path, PathBuf};
use std::sync::Arc;
use std::time::{Duration, Instant};
use tokio::sync::{mpsc, oneshot, Mutex};
use tokio_tungstenite::tungstenite::Message;
use tracing::{info, warn};

struct ActiveObsTrack {
    session_id: String,
    target_id: String,
    track_id: String,
    source_id: String,
    scene_name: String,
    expected_snapshot_hash: String,
    started_at_utc: String,
    started_mono: Instant,
}

struct ObsInner {
    connected: bool,
    tx: Option<mpsc::UnboundedSender<String>>,
    pending: HashMap<String, oneshot::Sender<Value>>,
    active_track: Option<ActiveObsTrack>,
    drifted_sources: HashSet<String>,
    cached_sources: Vec<EngineSource>,
    external_unknown_recording: bool,
}

pub struct ObsWs5Engine {
    ws_url: String,
    password: String,
    boot_instant: Instant,
    inner: Arc<Mutex<ObsInner>>,
    event_tx: mpsc::UnboundedSender<EngineAsyncEvent>,
}

impl ObsWs5Engine {
    pub fn new(
        ws_url: String,
        password: String,
        boot_instant: Instant,
        event_tx: mpsc::UnboundedSender<EngineAsyncEvent>,
    ) -> Arc<Self> {
        let eng = Arc::new(Self {
            ws_url,
            password,
            boot_instant,
            inner: Arc::new(Mutex::new(ObsInner {
                connected: false,
                tx: None,
                pending: HashMap::new(),
                active_track: None,
                drifted_sources: HashSet::new(),
                cached_sources: vec![],
                external_unknown_recording: false,
            })),
            event_tx,
        });
        let bg = eng.clone();
        tokio::spawn(async move {
            bg.connection_loop().await;
        });
        let drift_bg = eng.clone();
        tokio::spawn(async move {
            drift_bg.drift_poll_loop().await;
        });
        eng
    }

    async fn connection_loop(self: Arc<Self>) {
        loop {
            match self.connect_once().await {
                Ok(()) => warn!("[obs] disconnected from {}", self.ws_url),
                Err(e) => warn!("[obs] connection error ({}): {}", self.ws_url, e),
            }
            {
                let mut inner = self.inner.lock().await;
                inner.connected = false;
                inner.tx = None;
                inner.pending.clear();
            }
            tokio::time::sleep(Duration::from_secs(3)).await;
        }
    }

    async fn connect_once(&self) -> Result<(), String> {
        let (ws_stream, _) = tokio_tungstenite::connect_async(&self.ws_url)
            .await
            .map_err(|e| format!("dial obs ws: {}", e))?;
        let (mut write, mut read) = ws_stream.split();

        // Wait for Op 0 Hello
        let hello_msg = read
            .next()
            .await
            .ok_or("obs closed before hello")?
            .map_err(|e| e.to_string())?;
        let hello_val: Value = match hello_msg {
            Message::Text(t) => serde_json::from_str(&t).map_err(|e| e.to_string())?,
            _ => return Err("unexpected non-text hello from obs".into()),
        };
        if hello_val.get("op").and_then(|v| v.as_i64()) != Some(0) {
            return Err("expected Op 0 Hello from OBS WebSocket 5.x".into());
        }

        let mut identify_d = json!({
            "rpcVersion": 1,
            "eventSubscriptions": 1 | 4 | 64 | 128 // General + Scenes + Outputs + SceneItems
        });

        if let Some(auth) = hello_val.pointer("/d/authentication") {
            let challenge = auth.get("challenge").and_then(|v| v.as_str()).unwrap_or("");
            let salt = auth.get("salt").and_then(|v| v.as_str()).unwrap_or("");
            let auth_str = compute_obs_v5_auth(&self.password, salt, challenge);
            identify_d["authentication"] = Value::String(auth_str);
        }

        let identify = json!({ "op": 1, "d": identify_d });
        write
            .send(Message::Text(identify.to_string().into()))
            .await
            .map_err(|e| e.to_string())?;

        // Wait for Op 2 Identified
        let id_msg = read
            .next()
            .await
            .ok_or("obs closed before identified")?
            .map_err(|e| e.to_string())?;
        let id_val: Value = match id_msg {
            Message::Text(t) => serde_json::from_str(&t).map_err(|e| e.to_string())?,
            _ => return Err("unexpected non-text identified from obs".into()),
        };
        if id_val.get("op").and_then(|v| v.as_i64()) != Some(2) {
            return Err(format!("obs authentication failed: {}", id_val));
        }

        let (out_tx, mut out_rx) = mpsc::unbounded_channel::<String>();
        {
            let mut inner = self.inner.lock().await;
            inner.connected = true;
            inner.tx = Some(out_tx);
        }
        info!("[obs] connected & identified with OBS WebSocket 5.x at {}", self.ws_url);

        // Writer task
        let writer = tokio::spawn(async move {
            while let Some(txt) = out_rx.recv().await {
                if write.send(Message::Text(txt.into())).await.is_err() {
                    break;
                }
            }
        });

        // Initial check for external recording & scenes
        let _ = self.refresh_sources_and_status().await;

        while let Some(msg_res) = read.next().await {
            let msg = match msg_res {
                Ok(m) => m,
                Err(_) => break,
            };
            let Message::Text(txt) = msg else { continue };
            let Ok(val) = serde_json::from_str::<Value>(&txt) else {
                continue;
            };
            match val.get("op").and_then(|v| v.as_i64()) {
                Some(7) => {
                    // RequestResponse
                    if let Some(req_id) = val.pointer("/d/requestId").and_then(|v| v.as_str()) {
                        let tx = self.inner.lock().await.pending.remove(req_id);
                        if let Some(tx) = tx {
                            let _ = tx.send(val["d"].clone());
                        }
                    }
                }
                Some(5) => {
                    // Event (scene switch, scene item change, output state change)
                    let ev_type = val
                        .pointer("/d/eventType")
                        .and_then(|v| v.as_str())
                        .unwrap_or("");
                    if matches!(
                        ev_type,
                        "CurrentProgramSceneChanged"
                            | "SceneItemCreated"
                            | "SceneItemRemoved"
                            | "SceneItemEnableStateChanged"
                    ) {
                        let _ = self.check_drift_now(Some(ev_type)).await;
                    } else if ev_type == "RecordStateChanged" {
                        let active = val
                            .pointer("/d/eventData/outputActive")
                            .and_then(|v| v.as_bool())
                            .unwrap_or(false);
                        let state = val
                            .pointer("/d/eventData/outputState")
                            .and_then(|v| v.as_str())
                            .unwrap_or("");
                        if !active && state == "OBS_WEBSOCKET_OUTPUT_STOPPED" {
                            let output_path = val
                                .pointer("/d/eventData/outputPath")
                                .and_then(|v| v.as_str())
                                .map(|s| s.to_string());
                            self.handle_unexpected_stop(output_path).await;
                        }
                    }
                }
                _ => {}
            }
        }

        writer.abort();
        Ok(())
    }

    async fn call_obs(&self, request_type: &str, request_data: Option<Value>) -> Result<Value, String> {
        let req_id = new_id("obs");
        let (resp_tx, resp_rx) = oneshot::channel();
        let tx = {
            let mut inner = self.inner.lock().await;
            if !inner.connected {
                return Err("OBS WebSocket 5.x 未连接".into());
            }
            inner.pending.insert(req_id.clone(), resp_tx);
            inner.tx.clone().ok_or("OBS writer closed")?
        };

        let mut d = json!({
            "requestType": request_type,
            "requestId": req_id
        });
        if let Some(data) = request_data {
            d["requestData"] = data;
        }
        let msg = json!({ "op": 6, "d": d }).to_string();
        tx.send(msg).map_err(|e| e.to_string())?;

        let resp = tokio::time::timeout(Duration::from_secs(8), resp_rx)
            .await
            .map_err(|_| format!("OBS request {} timed out", request_type))?
            .map_err(|_| "OBS response channel dropped".to_string())?;

        let ok = resp
            .pointer("/requestStatus/result")
            .and_then(|v| v.as_bool())
            .unwrap_or(false);
        if !ok {
            let comment = resp
                .pointer("/requestStatus/comment")
                .and_then(|v| v.as_str())
                .unwrap_or("unknown OBS error");
            return Err(format!("OBS {} failed: {}", request_type, comment));
        }
        Ok(resp.get("responseData").cloned().unwrap_or(json!({})))
    }

    async fn compute_scene_snapshot(&self, scene_name: &str) -> Result<String, String> {
        let items_resp = self
            .call_obs("GetSceneItemList", Some(json!({ "sceneName": scene_name })))
            .await?;
        let mut entries: Vec<String> = items_resp
            .get("sceneItems")
            .and_then(|v| v.as_array())
            .map(|arr| {
                arr.iter()
                    .map(|it| {
                        let name = it.get("sourceName").and_then(|v| v.as_str()).unwrap_or("");
                        let enabled = it
                            .get("sceneItemEnabled")
                            .and_then(|v| v.as_bool())
                            .unwrap_or(false);
                        format!("{}={}", name, enabled)
                    })
                    .collect()
            })
            .unwrap_or_default();
        entries.sort();
        let raw = format!("scene:{}|items:{}", scene_name, entries.join(","));
        Ok(hex::encode(Sha256::digest(raw.as_bytes())))
    }

    async fn refresh_sources_and_status(&self) -> Result<Vec<EngineSource>, String> {
        let scene_list = self.call_obs("GetSceneList", None).await?;
        let scenes = scene_list
            .get("scenes")
            .and_then(|v| v.as_array())
            .cloned()
            .unwrap_or_default();

        let mut sources = Vec::new();
        for sc in scenes {
            let Some(scene_name) = sc.get("sceneName").and_then(|v| v.as_str()) else {
                continue;
            };
            let snap = self.compute_scene_snapshot(scene_name).await.ok();
            sources.push(EngineSource {
                source_id: format!("src_obs_{}", sanitize_source_slug(scene_name)),
                name: format!("OBS 场景 · {}", scene_name),
                kind: "scene".into(),
                independent_stop: false,
                conflict_group: Some("obs_global_output".into()),
                capabilities: vec!["record".into(), "preview".into()],
                snapshot_hash: snap,
            });
        }

        // Check if OBS is currently recording externally
        let rec_status = self.call_obs("GetRecordStatus", None).await.ok();
        let output_active = rec_status
            .as_ref()
            .and_then(|v| v.get("outputActive"))
            .and_then(|v| v.as_bool())
            .unwrap_or(false);

        let mut inner = self.inner.lock().await;
        inner.cached_sources = sources.clone();
        inner.external_unknown_recording = output_active && inner.active_track.is_none();
        Ok(sources)
    }

    async fn drift_poll_loop(self: Arc<Self>) {
        loop {
            tokio::time::sleep(Duration::from_secs(2)).await;
            let has_active = {
                let inner = self.inner.lock().await;
                inner.connected && inner.active_track.is_some()
            };
            if has_active {
                let _ = self.check_drift_now(None).await;
            }
        }
    }

    async fn check_drift_now(&self, trigger: Option<&str>) -> Result<(), String> {
        let active_info = {
            let inner = self.inner.lock().await;
            inner.active_track.as_ref().map(|t| {
                (
                    t.session_id.clone(),
                    t.track_id.clone(),
                    t.source_id.clone(),
                    t.scene_name.clone(),
                    t.expected_snapshot_hash.clone(),
                )
            })
        };
        let Some((sess_id, track_id, source_id, expected_scene, expected_hash)) = active_info else {
            return Ok(());
        };

        let cur = self.call_obs("GetCurrentProgramScene", None).await?;
        let actual_scene = cur
            .get("currentProgramSceneName")
            .and_then(|v| v.as_str())
            .unwrap_or("")
            .to_string();

        let actual_hash = self.compute_scene_snapshot(&actual_scene).await.unwrap_or_default();
        let drifted = actual_scene != expected_scene || actual_hash != expected_hash;

        if drifted {
            let mut inner = self.inner.lock().await;
            let newly_drifted = inner.drifted_sources.insert(source_id.clone());
            drop(inner);
            if newly_drifted {
                let mut details = HashMap::new();
                details.insert("expectedScene".into(), json!(expected_scene));
                details.insert("actualScene".into(), json!(actual_scene));
                details.insert("expectedSnapshotHash".into(), json!(expected_hash));
                details.insert("actualSnapshotHash".into(), json!(actual_hash));
                if let Some(tr) = trigger {
                    details.insert("obsEvent".into(), json!(tr));
                }
                let _ = self.event_tx.send(EngineAsyncEvent::SourceDrift {
                    session_id: Some(sess_id),
                    track_id: Some(track_id),
                    source_id,
                    message: format!(
                        "OBS 当前场景/源项偏离授权快照（期望场景 {}，当前 {}），已立即阻断远程预览，保留本机录制",
                        expected_scene, actual_scene
                    ),
                    details,
                });
            }
        }
        Ok(())
    }

    async fn handle_unexpected_stop(&self, output_path: Option<String>) {
        let taken = {
            let mut inner = self.inner.lock().await;
            inner.active_track.take()
        };
        let Some(tr) = taken else { return };
        let mut segments = Vec::new();
        if let Some(path_str) = output_path {
            if let Ok(seg) = finalize_obs_file(
                Path::new(&path_str),
                &tr.session_id,
                &tr.track_id,
                &tr.target_id,
                &tr.started_at_utc,
                tr.started_mono,
                self.boot_instant,
            )
            .await
            {
                segments.push(seg);
            }
        }
        let _ = self.event_tx.send(EngineAsyncEvent::TrackStoppedUnexpectedly(
            TrackStopOutcome {
                track_id: tr.track_id,
                source_id: tr.source_id,
                terminal_status: "aborted".into(),
                reason: Some("OBS 录制在外部被提前停止".into()),
                segments,
            },
        ));
    }

    fn scene_name_for_source<'a>(sources: &'a [EngineSource], source_id: &str) -> Option<String> {
        sources
            .iter()
            .find(|s| s.source_id == source_id)
            .map(|s| s.name.trim_start_matches("OBS 场景 · ").to_string())
    }
}

#[async_trait]
impl CaptureEngine for ObsWs5Engine {
    fn engine_kind(&self) -> &'static str {
        "obs_ws5"
    }

    fn concurrency_limit(&self) -> i32 {
        1
    }

    async fn is_connected(&self) -> bool {
        self.inner.lock().await.connected
    }

    async fn list_sources(&self) -> Result<Vec<EngineSource>, String> {
        if self.inner.lock().await.connected {
            if let Ok(list) = self.refresh_sources_and_status().await {
                return Ok(list);
            }
        }
        Ok(self.inner.lock().await.cached_sources.clone())
    }

    async fn prepare_tracks(
        &self,
        specs: &[CommandTrackSpec],
        authorized_snapshots: &HashMap<String, Option<String>>,
    ) -> Vec<CommandTrackResult> {
        if !self.is_connected().await {
            return specs
                .iter()
                .map(|sp| CommandTrackResult {
                    track_id: sp.track_id.clone(),
                    source_id: sp.source_id.clone(),
                    status: "failed".into(),
                    error_code: Some("obs_disconnected".into()),
                    error_message: Some("未连接到本机 OBS WebSocket 5.x".into()),
                    conflict_group: None,
                    engine_confirmed_at_utc: None,
                    first_frame_at_utc: None,
                    first_frame_known: false,
                })
                .collect();
        }
        let sources = self.list_sources().await.unwrap_or_default();
        if specs.len() > 1 {
            return specs
                .iter()
                .map(|sp| CommandTrackResult {
                    track_id: sp.track_id.clone(),
                    source_id: sp.source_id.clone(),
                    status: "rejected".into(),
                    error_code: Some("conflict_shared_encoder".into()),
                    error_message: Some("OBS 单实例首版仅支持同时录制 1 路输出，请改选单一路场景".into()),
                    conflict_group: Some("obs_global_output".into()),
                    engine_confirmed_at_utc: None,
                    first_frame_at_utc: None,
                    first_frame_known: false,
                })
                .collect();
        }

        let rec_status = self.call_obs("GetRecordStatus", None).await.ok();
        let obs_busy = rec_status
            .as_ref()
            .and_then(|v| v.get("outputActive"))
            .and_then(|v| v.as_bool())
            .unwrap_or(false);
        let cur_scene = self
            .call_obs("GetCurrentProgramScene", None)
            .await
            .ok()
            .and_then(|v| v.get("currentProgramSceneName").and_then(|s| s.as_str()).map(|s| s.to_string()));

        specs
            .iter()
            .map(|sp| {
                if obs_busy {
                    return CommandTrackResult {
                        track_id: sp.track_id.clone(),
                        source_id: sp.source_id.clone(),
                        status: "rejected".into(),
                        error_code: Some("external_recording_active".into()),
                        error_message: Some("OBS 当前已在录制中，Hub 拒绝接管外部录像".into()),
                        conflict_group: Some("obs_global_output".into()),
                        engine_confirmed_at_utc: None,
                        first_frame_at_utc: None,
                        first_frame_known: false,
                    };
                }
                let Some(scene_name) = Self::scene_name_for_source(&sources, &sp.source_id) else {
                    return CommandTrackResult {
                        track_id: sp.track_id.clone(),
                        source_id: sp.source_id.clone(),
                        status: "failed".into(),
                        error_code: Some("source_missing".into()),
                        error_message: Some("OBS 中未找到已授权场景".into()),
                        conflict_group: None,
                        engine_confirmed_at_utc: None,
                        first_frame_at_utc: None,
                        first_frame_known: false,
                    };
                };
                if cur_scene.as_deref() != Some(scene_name.as_str()) {
                    return CommandTrackResult {
                        track_id: sp.track_id.clone(),
                        source_id: sp.source_id.clone(),
                        status: "rejected".into(),
                        error_code: Some("source_drift".into()),
                        error_message: Some(format!(
                            "OBS 当前场景（{}）与选定授权场景（{}）不一致，已拦截开录",
                            cur_scene.as_deref().unwrap_or("未知"),
                            scene_name
                        )),
                        conflict_group: None,
                        engine_confirmed_at_utc: None,
                        first_frame_at_utc: None,
                        first_frame_known: false,
                    };
                }
                if let Some(Some(expected_hash)) = authorized_snapshots.get(&sp.source_id) {
                    let current_hash = sources
                        .iter()
                        .find(|s| s.source_id == sp.source_id)
                        .and_then(|s| s.snapshot_hash.as_deref());
                    if current_hash != Some(expected_hash.as_str()) {
                        return CommandTrackResult {
                            track_id: sp.track_id.clone(),
                            source_id: sp.source_id.clone(),
                            status: "rejected".into(),
                            error_code: Some("source_drift".into()),
                            error_message: Some("OBS 场景内源项已变更，偏离授权快照，请在本机重新授权后再录".into()),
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
                    conflict_group: Some("obs_global_output".into()),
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
        if pre.iter().any(|r| r.status != "ready") || specs.is_empty() {
            return pre;
        }
        let sp = &specs[0];
        let sources = self.list_sources().await.unwrap_or_default();
        let scene_name = Self::scene_name_for_source(&sources, &sp.source_id).unwrap_or_default();
        let snap = self.compute_scene_snapshot(&scene_name).await.unwrap_or_default();

        if let Err(e) = self.call_obs("StartRecord", None).await {
            return vec![CommandTrackResult {
                track_id: sp.track_id.clone(),
                source_id: sp.source_id.clone(),
                status: "failed".into(),
                error_code: Some("obs_start_failed".into()),
                error_message: Some(e),
                conflict_group: Some("obs_global_output".into()),
                engine_confirmed_at_utc: None,
                first_frame_at_utc: None,
                first_frame_known: false,
            }];
        }

        let now = now_utc();
        let mut inner = self.inner.lock().await;
        inner.drifted_sources.remove(&sp.source_id);
        inner.active_track = Some(ActiveObsTrack {
            session_id: session_id.to_string(),
            target_id: target_id.to_string(),
            track_id: sp.track_id.clone(),
            source_id: sp.source_id.clone(),
            scene_name,
            expected_snapshot_hash: snap,
            started_at_utc: now.clone(),
            started_mono: Instant::now(),
        });

        vec![CommandTrackResult {
            track_id: sp.track_id.clone(),
            source_id: sp.source_id.clone(),
            status: "recording".into(),
            error_code: None,
            error_message: None,
            conflict_group: Some("obs_global_output".into()),
            engine_confirmed_at_utc: Some(now),
            first_frame_at_utc: None,
            first_frame_known: false,
        }]
    }

    async fn stop_tracks(
        &self,
        session_id: Option<&str>,
        track_ids: &[String],
        terminal_status: &str,
        reason: Option<String>,
    ) -> Vec<TrackStopOutcome> {
        let taken = {
            let mut inner = self.inner.lock().await;
            let matches = inner.active_track.as_ref().is_some_and(|t| {
                session_id.map_or(true, |s| s == t.session_id)
                    && (track_ids.is_empty() || track_ids.iter().any(|id| id == &t.track_id))
            });
            if matches {
                inner.active_track.take()
            } else {
                None
            }
        };

        let Some(tr) = taken else { return vec![] };
        let resp = self.call_obs("StopRecord", None).await;
        let mut segments = Vec::new();
        if let Ok(data) = resp {
            if let Some(output_path) = data.get("outputPath").and_then(|v| v.as_str()) {
                if let Ok(seg) = finalize_obs_file(
                    Path::new(output_path),
                    &tr.session_id,
                    &tr.track_id,
                    &tr.target_id,
                    &tr.started_at_utc,
                    tr.started_mono,
                    self.boot_instant,
                )
                .await
                {
                    segments.push(seg);
                }
            }
        }
        vec![TrackStopOutcome {
            track_id: tr.track_id,
            source_id: tr.source_id,
            terminal_status: terminal_status.to_string(),
            reason,
            segments,
        }]
    }

    async fn active_recording(&self) -> ActiveRecordingSnapshot {
        let inner = self.inner.lock().await;
        if let Some(tr) = &inner.active_track {
            return ActiveRecordingSnapshot {
                ownership: "lumi_dock".into(),
                session_id: Some(tr.session_id.clone()),
                target_id: Some(tr.target_id.clone()),
                tracks: vec![ActiveTrackSnapshot {
                    track_id: tr.track_id.clone(),
                    source_id: tr.source_id.clone(),
                    status: "recording".into(),
                    started_at_utc: Some(tr.started_at_utc.clone()),
                    monotonic_elapsed_ms: tr.started_mono.elapsed().as_millis() as i64,
                    bytes_written: 0,
                    current_segment_seq: 1,
                }],
            };
        }
        if inner.external_unknown_recording {
            return ActiveRecordingSnapshot {
                ownership: "external_unknown".into(),
                session_id: None,
                target_id: None,
                tracks: vec![ActiveTrackSnapshot {
                    track_id: "external_unknown".into(),
                    source_id: "obs_external".into(),
                    status: "unknown".into(),
                    started_at_utc: None,
                    monotonic_elapsed_ms: 0,
                    bytes_written: 0,
                    current_segment_seq: 1,
                }],
            };
        }
        ActiveRecordingSnapshot::default()
    }

    async fn capture_preview(&self, source_id: &str, max_width: u32, quality: u8) -> Result<PreviewImage, String> {
        let (drifted, sources) = {
            let inner = self.inner.lock().await;
            (inner.drifted_sources.contains(source_id), inner.cached_sources.clone())
        };
        if drifted {
            return Err("OBS source drifted; preview blocked".into());
        }
        let scene_name = Self::scene_name_for_source(&sources, source_id)
            .ok_or_else(|| "OBS scene not found".to_string())?;
        let resp = self
            .call_obs(
                "GetSourceScreenshot",
                Some(json!({
                    "sourceName": scene_name,
                    "imageFormat": "jpg",
                    "imageWidth": max_width.clamp(160, 640),
                    "imageCompressionQuality": quality.clamp(20, 95)
                })),
            )
            .await?;

        let data_url = resp
            .get("imageData")
            .and_then(|v| v.as_str())
            .ok_or("missing imageData in OBS screenshot response")?;
        let b64 = data_url.split(',').nth(1).unwrap_or(data_url);
        let jpeg_bytes = base64::engine::general_purpose::STANDARD
            .decode(b64)
            .map_err(|e| format!("decode OBS screenshot base64: {}", e))?;

        let width = max_width.clamp(160, 640);
        let height = (width * 9) / 16;
        Ok(PreviewImage {
            width,
            height,
            jpeg_bytes,
        })
    }

    async fn is_source_drifted(&self, source_id: &str) -> bool {
        self.inner.lock().await.drifted_sources.contains(source_id)
    }
}

fn compute_obs_v5_auth(password: &str, salt: &str, challenge: &str) -> String {
    let secret_hash = Sha256::digest(format!("{}{}", password, salt).as_bytes());
    let secret_b64 = base64::engine::general_purpose::STANDARD.encode(secret_hash);
    let auth_hash = Sha256::digest(format!("{}{}", secret_b64, challenge).as_bytes());
    base64::engine::general_purpose::STANDARD.encode(auth_hash)
}

fn sanitize_source_slug(name: &str) -> String {
    let mut s: String = name
        .chars()
        .map(|c| if c.is_ascii_alphanumeric() { c.to_ascii_lowercase() } else { '_' })
        .collect();
    if s.trim_matches('_').is_empty() {
        let h = hex::encode(Sha256::digest(name.as_bytes()));
        s = h[..10].to_string();
    }
    s
}

async fn finalize_obs_file(
    path: &Path,
    session_id: &str,
    track_id: &str,
    target_id: &str,
    started_at_utc: &str,
    started_mono: Instant,
    boot_instant: Instant,
) -> Result<ClosedSegment, String> {
    // Wait briefly until OBS finishes flushing & closing the file (size stabilizes)
    let mut last_size = 0u64;
    let mut stable_ticks = 0u8;
    for _ in 0..30 {
        if let Ok(meta) = tokio::fs::metadata(path).await {
            let sz = meta.len();
            if sz > 0 && sz == last_size {
                stable_ticks += 1;
                if stable_ticks >= 2 {
                    break;
                }
            } else {
                last_size = sz;
                stable_ticks = 0;
            }
        }
        tokio::time::sleep(Duration::from_millis(200)).await;
    }

    let bytes = tokio::fs::read(path)
        .await
        .map_err(|e| format!("read OBS output {:?}: {}", path, e))?;
    let sha = hex::encode(Sha256::digest(&bytes));
    let ext = path
        .extension()
        .and_then(|s| s.to_str())
        .unwrap_or("mkv")
        .to_lowercase();
    let ended_at = now_utc();
    let mono_start = started_mono.duration_since(boot_instant).as_millis() as i64;
    let mono_end = Instant::now().duration_since(boot_instant).as_millis() as i64;

    Ok(ClosedSegment {
        session_id: session_id.to_string(),
        track_id: track_id.to_string(),
        target_id: target_id.to_string(),
        local_path: PathBuf::from(path),
        descriptor: SegmentDescriptor {
            segment_id: new_id("seg"),
            sequence: 1,
            filename: format!("001.{}", ext),
            ext,
            size_bytes: bytes.len() as i64,
            sha256: sha,
            started_at_utc: Some(started_at_utc.to_string()),
            ended_at_utc: Some(ended_at),
            monotonic_start_ms: mono_start,
            monotonic_end_ms: mono_end,
            duration_ms: (mono_end - mono_start).max(1),
        },
    })
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn test_obs_v5_auth_vector() {
        // Official OBS WebSocket 5.x spec auth derivation sanity test
        let out = compute_obs_v5_auth("supersecretpassword", "lM1GncleQOaCu9lT1yeUZhFYnqhsLLP1G5lAGo3ixaI=", "+IxH4CnCiqpX1rM9scsNynZzbOe4KhDeYcTNS3PDaeY=");
        assert_eq!(out, "1Ct943GAT+6YQUUX47Ia/ncufilbe6+oD6lY+5kaCu4=");
    }
}
