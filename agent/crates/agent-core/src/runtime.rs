use crate::engine::{CaptureEngine, ClosedSegment, EngineAsyncEvent, TrackStopOutcome};
use crate::protocol::*;
use crate::store::{AgentIdentity, AgentStore, QueuedUpload, SourcePermission};
use crate::tls::{build_http_client, build_ws_connector, derive_sas};
use crate::uploader::{is_target_allowed, Uploader};
use chrono::Utc;
use futures_util::{SinkExt, StreamExt};
use serde::{Deserialize, Serialize};
use std::collections::{HashMap, HashSet};
use std::sync::atomic::{AtomicBool, AtomicU64, Ordering};
use std::sync::Arc;
use std::time::{Duration, Instant};
use tokio::sync::{mpsc, Notify, RwLock};
use tokio_tungstenite::tungstenite::client::IntoClientRequest;
use tokio_tungstenite::tungstenite::http::HeaderValue;
use tokio_tungstenite::tungstenite::Message;
use tracing::{info, warn};

#[derive(Debug, Clone, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct PairPreviewInfo {
    pub hub_url: String,
    pub hub_id: String,
    pub hub_fingerprint: String,
    pub device_id: String,
    pub sas_code: String,
    pub insecure_http: bool,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct LocalAgentStatus {
    pub identity: AgentIdentity,
    pub engine_kind: String,
    pub engine_connected: bool,
    pub hub_connected: bool,
    pub upgrade_hint: Option<String>,
    pub sources: Vec<SourceInfo>,
    pub known_targets: Vec<TargetSummary>,
    pub active_recording: ActiveRecordingSnapshot,
    pub preview_active_sources: Vec<String>,
    pub uploads: Vec<QueuedUpload>,
    pub drifted_sources: Vec<String>,
}

pub struct AgentRuntime {
    pub store: Arc<AgentStore>,
    pub engine: Arc<dyn CaptureEngine>,
    pub uploader: Arc<Uploader>,
    boot_instant: Instant,
    hub_connected: AtomicBool,
    preview_seq: AtomicU64,
    reconnect_notify: Arc<Notify>,
    pairing: tokio::sync::Mutex<()>,

    control_tx: RwLock<Option<mpsc::UnboundedSender<String>>>,
    preview_subs: RwLock<HashMap<String, HubPreviewControl>>,
    known_targets: RwLock<Vec<TargetSummary>>,
    upgrade_hint: RwLock<Option<String>>,
    /// Tracks active session ID per track for async events
    track_sessions: RwLock<HashMap<String, (String, String)>>, // trackId -> (sessionId, targetId)
}

impl AgentRuntime {
    pub fn new(
        store: Arc<AgentStore>,
        engine: Arc<dyn CaptureEngine>,
        boot_instant: Instant,
        mut engine_events_rx: mpsc::UnboundedReceiver<EngineAsyncEvent>,
    ) -> Arc<Self> {
        let uploader = Uploader::new(store.clone());
        let rt = Arc::new(Self {
            store,
            engine,
            uploader: uploader.clone(),
            boot_instant,
            hub_connected: AtomicBool::new(false),
            preview_seq: AtomicU64::new(0),
            reconnect_notify: Arc::new(Notify::new()),
            pairing: tokio::sync::Mutex::new(()),
            control_tx: RwLock::new(None),
            preview_subs: RwLock::new(HashMap::new()),
            known_targets: RwLock::new(vec![]),
            upgrade_hint: RwLock::new(None),
            track_sessions: RwLock::new(HashMap::new()),
        });

        uploader.spawn_loop();

        // Spawn async engine event consumer
        let rt_ev = rt.clone();
        tokio::spawn(async move {
            while let Some(ev) = engine_events_rx.recv().await {
                rt_ev.handle_engine_async_event(ev).await;
            }
        });

        // Spawn Control WSS loop
        let rt_ctrl = rt.clone();
        tokio::spawn(async move {
            rt_ctrl.control_ws_loop().await;
        });

        // Spawn dedicated Preview WSS loop
        let rt_prev = rt.clone();
        tokio::spawn(async move {
            rt_prev.preview_ws_loop().await;
        });

        // Periodic state report heartbeat
        let rt_hb = rt.clone();
        tokio::spawn(async move {
            loop {
                tokio::time::sleep(Duration::from_secs(5)).await;
                if rt_hb.hub_connected.load(Ordering::SeqCst) {
                    rt_hb.send_state_report().await;
                }
            }
        });

        rt
    }

    pub fn mono_ms(&self) -> i64 {
        self.boot_instant.elapsed().as_millis() as i64
    }

    pub fn load_identity(&self) -> Result<AgentIdentity, String> {
        self.store.load_or_init_identity("dev_agent", "lumi-agent")
    }

    pub async fn build_source_infos(&self) -> Vec<SourceInfo> {
        let engine_sources = self.engine.list_sources().await.unwrap_or_default();
        let perms = self.store.list_source_permissions().unwrap_or_default();
        let perm_map: HashMap<String, SourcePermission> =
            perms.into_iter().map(|p| (p.source_id.clone(), p)).collect();

        let mut out = Vec::with_capacity(engine_sources.len());
        for src in engine_sources {
            let (allow_preview, allow_record) = if let Some(p) = perm_map.get(&src.source_id) {
                let same = self.engine.engine_kind() != "native" || p.authorized_snapshot_hash == src.snapshot_hash;
                (same && p.allow_preview && src.capabilities.iter().any(|v| v=="preview"), same && p.allow_record)
            } else {
                // Real sources require explicit permission on this computer.
                let allowed = self.engine.engine_kind() == "mock";
                let _ = self.store.upsert_source_permission(&SourcePermission {
                    source_id: src.source_id.clone(),
                    allow_preview: allowed,
                    allow_record: allowed,
                    authorized_snapshot_hash: src.snapshot_hash.clone(),
                });
                (allowed, allowed)
            };
            out.push(SourceInfo {
                source_id: src.source_id,
                name: src.name,
                kind: src.kind,
                allow_preview,
                allow_record,
                independent_stop: src.independent_stop,
                conflict_group: src.conflict_group,
                capabilities: src.capabilities,
                snapshot_hash: src.snapshot_hash,
            });
        }
        out
    }

    pub async fn local_status(&self) -> Result<LocalAgentStatus, String> {
        let mut identity = self.load_identity()?;
        identity.device_token = None;
        let sources = self.build_source_infos().await;
        let mut drifted = Vec::new();
        for s in &sources {
            if self.engine.is_source_drifted(&s.source_id).await {
                drifted.push(s.source_id.clone());
            }
        }
        let active_recording = self.engine.active_recording().await;
        let preview_active_sources: Vec<String> = self.preview_subs.read().await.keys().cloned().collect();
        let known_targets = self.known_targets.read().await.clone();
        let upgrade_hint = self.upgrade_hint.read().await.clone();
        let uploads = self.store.list_uploads().unwrap_or_default();

        Ok(LocalAgentStatus {
            identity,
            engine_kind: self.engine.engine_kind().to_string(),
            engine_connected: self.engine.is_connected().await,
            hub_connected: self.hub_connected.load(Ordering::SeqCst),
            upgrade_hint,
            sources,
            known_targets,
            active_recording,
            preview_active_sources,
            uploads,
            drifted_sources: drifted,
        })
    }

    // Pairing steps

    pub async fn preview_pair(&self, hub_url: &str) -> Result<PairPreviewInfo, String> {
        let ident = self.load_identity()?;
        let base = hub_url.trim_end_matches('/');
        let client = build_http_client(None).map_err(|e| e.to_string())?;
        let resp = client
            .get(format!("{}/api/v1/info", base))
            .send()
            .await
            .map_err(|e| format!("无法连接 Hub ({}): {}", base, e))?;
        if !resp.status().is_success() {
            return Err(format!("Hub /api/v1/info returned {}", resp.status()));
        }
        let info: serde_json::Value = resp.json().await.map_err(|e| e.to_string())?;
        let hub_id = info.get("hubId").and_then(|v| v.as_str()).unwrap_or("").to_string();
        let fp = info
            .get("hubFingerprint")
            .and_then(|v| v.as_str())
            .unwrap_or("")
            .to_string();
        let scheme = info.get("scheme").and_then(|v| v.as_str()).unwrap_or("https");
        let sas = derive_sas(&fp, &ident.device_id);
        Ok(PairPreviewInfo {
            hub_url: base.to_string(),
            hub_id,
            hub_fingerprint: fp,
            device_id: ident.device_id,
            sas_code: sas,
            insecure_http: scheme == "http",
        })
    }

    pub async fn confirm_pair(
        &self,
        hub_url: &str,
        pairing_code: &str,
        expected_fingerprint: Option<String>,
        display_name: Option<String>,
    ) -> Result<PairAgentResponse, String> {
        let _lock = self.pairing.lock().await;
        let mut ident = self.load_identity()?;
        if ident.hub_url.is_some() {
            return Err("请先在本机断开当前控制中心".into());
        }
        if let Some(name) = display_name {
            if !name.trim().is_empty() {
                ident.display_name = name.trim().to_string();
            }
        }
        let base = hub_url.trim_end_matches('/');
        if self.engine.engine_kind() == "native" && (!base.starts_with("https://") || expected_fingerprint.as_ref().is_none_or(|s|s.replace(':',"").len()!=64)) {
            return Err("请核对 HTTPS Hub 完整指纹".into());
        }
        let client = build_http_client(expected_fingerprint.clone()).map_err(|e| e.to_string())?;
        let req = PairAgentRequest {
            pairing_code: pairing_code.trim().to_string(),
            device_id: ident.device_id.clone(),
            display_name: ident.display_name.clone(),
            os: std::env::consts::OS.to_string(),
            engine_kind: self.engine.engine_kind().to_string(),
        };
        let resp = client
            .post(format!("{}/api/v1/pair", base))
            .json(&req)
            .send()
            .await
            .map_err(|e| format!("配对请求失败: {}", e))?;
        if !resp.status().is_success() {
            let txt = resp.text().await.unwrap_or_default();
            return Err(format!("配对被拒绝: {}", txt));
        }
        let paired: PairAgentResponse = resp.json().await.map_err(|e| e.to_string())?;
        if let Some(exp_fp) = &expected_fingerprint {
            let norm_exp = exp_fp.replace(':', "").to_lowercase();
            let norm_got = paired.hub_fingerprint.replace(':', "").to_lowercase();
            if !norm_exp.is_empty() && norm_exp != norm_got {
                return Err(format!(
                    "Hub 证书指纹不匹配：期望 {}，收到 {}",
                    norm_exp, norm_got
                ));
            }
        }

        ident.hub_url = Some(base.to_string());
        ident.hub_id = Some(paired.hub_id.clone());
        ident.hub_fingerprint = if paired.hub_fingerprint.is_empty() {
            None
        } else {
            Some(paired.hub_fingerprint.clone())
        };
        ident.device_token = Some(paired.device_token.clone());
        self.store.save_identity(&ident)?;

        // Trigger immediate WSS connect and uploader retry
        self.reconnect_notify.notify_waiters();
        self.uploader.kick();
        Ok(paired)
    }

    pub async fn unpair_hub(&self) -> Result<(), String> {
        let _lock = self.pairing.lock().await;
        let mut ident = self.load_identity()?;
        if !self.engine.active_recording().await.tracks.is_empty() || self.store.list_uploads()?.iter().any(|u| u.status!="verified") {
            return Err("请先停止录制并等待归档完成".into());
        }
        self.store.clear_source_permissions()?;
        ident.hub_url = None;
        ident.hub_id = None;
        ident.hub_fingerprint = None;
        ident.device_token = None;
        self.store.save_identity(&ident)?;
        self.preview_subs.write().await.clear();
        self.known_targets.write().await.clear();
        self.hub_connected.store(false, Ordering::SeqCst);
        self.reconnect_notify.notify_waiters();
        Ok(())
    }

    // Local source/upload permission changes & emergency local stop (ALWAYS works even offline!)

    pub async fn set_source_permissions(
        &self,
        source_id: &str,
        allow_preview: bool,
        allow_record: bool,
        refresh_snapshot: bool,
    ) -> Result<(), String> {
        let mut snap = None;
        if refresh_snapshot {
            if let Ok(list) = self.engine.list_sources().await {
                snap = list
                    .into_iter()
                    .find(|s| s.source_id == source_id)
                    .and_then(|s| s.snapshot_hash);
            }
        }
        self.store.upsert_source_permission(&SourcePermission {
            source_id: source_id.to_string(),
            allow_preview,
            allow_record,
            authorized_snapshot_hash: snap,
        })?;

        if !allow_preview {
            self.preview_subs.write().await.remove(source_id);
        }

        // If record permission revoked while this source is actively recording, stop immediately!
        if !allow_record {
            let active = self.engine.active_recording().await;
            let affected_tracks: Vec<String> = active
                .tracks
                .iter()
                .filter(|t| t.source_id == source_id)
                .map(|t| t.track_id.clone())
                .collect();
            if !affected_tracks.is_empty() {
                let outcomes = self
                    .engine
                    .stop_tracks(
                        active.session_id.as_deref(),
                        &affected_tracks,
                        "revoked",
                        Some("设备使用者在本机撤销了该源的录制授权".into()),
                    )
                    .await;
                self.finalize_stop_outcomes(active.session_id.as_deref(), outcomes, "revoked_stopped")
                    .await;
            }
        }

        self.send_state_report().await;
        Ok(())
    }

    pub async fn set_upload_policy(
        &self,
        allow_upload: bool,
        allowed_target_ids: Vec<String>,
    ) -> Result<(), String> {
        let mut ident = self.load_identity()?;
        ident.allow_upload = allow_upload;
        ident.allowed_target_ids = allowed_target_ids;
        self.store.save_identity(&ident)?;
        self.send_state_report().await;
        if allow_upload {
            self.uploader.kick();
        }
        Ok(())
    }

    /// Emergency local stop on the recording machine — works with zero network / Hub offline!
    pub async fn local_stop_all(&self) -> Result<usize, String> {
        let active = self.engine.active_recording().await;
        if active.tracks.is_empty() {
            return Ok(0);
        }
        let outcomes = self
            .engine
            .stop_tracks(
                active.session_id.as_deref(),
                &[],
                "ended",
                Some("本机使用者手动停止录制".into()),
            )
            .await;
        let count = outcomes.len();
        self.finalize_stop_outcomes(active.session_id.as_deref(), outcomes, "local_stopped")
            .await;
        self.send_state_report().await;
        Ok(count)
    }

    async fn finalize_stop_outcomes(
        &self,
        fallback_session_id: Option<&str>,
        outcomes: Vec<TrackStopOutcome>,
        track_event_kind: &str,
    ) {
        for out in outcomes {
            let sess_id = self
                .track_sessions
                .write()
                .await
                .remove(&out.track_id)
                .map(|(s, _)| s)
                .or_else(|| fallback_session_id.map(|s| s.to_string()))
                .unwrap_or_default();

            if !sess_id.is_empty() {
                let ev = AgentTrackEvent {
                    session_id: sess_id.clone(),
                    track_id: out.track_id.clone(),
                    source_id: out.source_id.clone(),
                    event: track_event_kind.to_string(),
                    occurred_at_utc: now_utc(),
                    monotonic_ms: self.mono_ms(),
                    monotonic_elapsed_ms: out
                        .segments
                        .iter()
                        .map(|s| s.descriptor.duration_ms)
                        .sum(),
                    bytes_written: out.segments.iter().map(|s| s.descriptor.size_bytes).sum(),
                    error_code: None,
                    error_message: out.reason.clone(),
                };
                self.send_or_buffer(TYPE_AGENT_TRACK_EVENT, &ev).await;
            }

            let mut descs = Vec::new();
            for seg in out.segments {
                self.enqueue_and_announce_segment(seg.clone()).await;
                descs.push(seg.descriptor);
            }

            if !sess_id.is_empty() {
                let final_list = AgentSegmentFinalList {
                    session_id: sess_id,
                    track_id: out.track_id,
                    terminal_status: out.terminal_status,
                    reason: out.reason,
                    segments: descs,
                };
                self.send_or_buffer(TYPE_AGENT_SEGMENT_FINAL_LIST, &final_list)
                    .await;
            }
        }
        self.uploader.kick();
    }

    async fn enqueue_and_announce_segment(&self, seg: ClosedSegment) {
        let q = QueuedUpload {
            segment_id: seg.descriptor.segment_id.clone(),
            session_id: seg.session_id.clone(),
            track_id: seg.track_id.clone(),
            target_id: seg.target_id.clone(),
            sequence: seg.descriptor.sequence,
            ext: seg.descriptor.ext.clone(),
            local_path: seg.local_path.to_string_lossy().to_string(),
            size_bytes: seg.descriptor.size_bytes,
            sha256: seg.descriptor.sha256.clone(),
            started_at_utc: seg.descriptor.started_at_utc.clone(),
            ended_at_utc: seg.descriptor.ended_at_utc.clone(),
            duration_ms: seg.descriptor.duration_ms,
            upload_id: None,
            persisted_offset: 0,
            status: "pending".into(),
            last_error: None,
            updated_at_utc: now_utc(),
        };
        let _ = self.store.enqueue_upload(&q);

        let ready = AgentSegmentReady {
            session_id: seg.session_id,
            track_id: seg.track_id,
            segment: seg.descriptor,
        };
        self.send_or_buffer(TYPE_AGENT_SEGMENT_READY, &ready).await;
    }

    async fn handle_engine_async_event(&self, ev: EngineAsyncEvent) {
        match ev {
            EngineAsyncEvent::SegmentReady(seg) => {
                self.enqueue_and_announce_segment(seg).await;
                self.uploader.kick();
            }
            EngineAsyncEvent::TrackStoppedUnexpectedly(out) => {
                let sess_id = self
                    .track_sessions
                    .read()
                    .await
                    .get(&out.track_id)
                    .map(|(s, _)| s.clone());
                self.finalize_stop_outcomes(sess_id.as_deref(), vec![out], "early_stop_error")
                    .await;
                self.send_state_report().await;
            }
            EngineAsyncEvent::SourceDrift {
                session_id,
                track_id,
                source_id,
                message,
                details,
            } => {
                // Immediately stop previewing drifted source while keeping local recording!
                self.preview_subs.write().await.remove(&source_id);
                let anom = AgentAnomaly {
                    session_id,
                    track_id,
                    source_id: Some(source_id),
                    code: "source_drift".into(),
                    severity: "critical".into(),
                    message,
                    started_at_utc: now_utc(),
                    ended_at_utc: None,
                    details: Some(details),
                };
                self.send_or_buffer(TYPE_AGENT_ANOMALY, &anom).await;
            }
        }
    }

    async fn send_or_buffer<T: Serialize>(&self, msg_type: &str, payload: &T) {
        let Ok(env) = Envelope::new(msg_type, payload) else {
            return;
        };
        let Ok(txt) = serde_json::to_string(&env) else {
            return;
        };
        let sent = if let Some(tx) = self.control_tx.read().await.as_ref() {
            tx.send(txt.clone()).is_ok()
        } else {
            false
        };
        if !sent {
            let _ = self.store.push_unconfirmed_event(&txt);
        }
    }

    async fn send_state_report(&self) {
        let Ok(ident) = self.load_identity() else {
            return;
        };
        let sources = self.build_source_infos().await;
        let active = self.engine.active_recording().await;
        let preview_active: Vec<String> = self.preview_subs.read().await.keys().cloned().collect();
        let pending = self.store.list_pending_upload_summaries().unwrap_or_default();
        let rep = AgentStateReport {
            device_id: ident.device_id,
            display_name: ident.display_name,
            sources,
            allow_upload: ident.allow_upload,
            allowed_target_ids: ident.allowed_target_ids,
            active_recording: active,
            local_disk_free_bytes: 50 * 1024 * 1024 * 1024, // placeholder free disk info
            engine_connected: self.engine.is_connected().await,
            preview_active_sources: preview_active,
            pending_uploads: pending,
        };
        if let Ok(env) = Envelope::new(TYPE_AGENT_STATE_REPORT, &rep) {
            if let Ok(txt) = serde_json::to_string(&env) {
                if let Some(tx) = self.control_tx.read().await.as_ref() {
                    let _ = tx.send(txt);
                }
            }
        }
    }

    // Control WSS loop

    async fn control_ws_loop(self: Arc<Self>) {
        loop {
            let ident = match self.load_identity() {
                Ok(i) => i,
                Err(_) => {
                    tokio::time::sleep(Duration::from_secs(2)).await;
                    continue;
                }
            };
            let (Some(hub_url), Some(token)) = (ident.hub_url.clone(), ident.device_token.clone()) else {
                self.hub_connected.store(false, Ordering::SeqCst);
                tokio::select! {
                    _ = self.reconnect_notify.notified() => {},
                    _ = tokio::time::sleep(Duration::from_secs(2)) => {},
                }
                continue;
            };

            match self.run_control_ws_once(&ident, &hub_url, &token).await {
                Ok(()) => warn!("[agent] control ws disconnected from {}", hub_url),
                Err(e) => warn!("[agent] control ws error ({}): {}", hub_url, e),
            }
            self.hub_connected.store(false, Ordering::SeqCst);
            *self.control_tx.write().await = None;

            tokio::select! {
                _ = self.reconnect_notify.notified() => {},
                _ = tokio::time::sleep(Duration::from_secs(2)) => {},
            }
        }
    }

    async fn run_control_ws_once(
        self: &Arc<Self>,
        ident: &AgentIdentity,
        hub_url: &str,
        token: &str,
    ) -> Result<(), String> {
        let ws_url = to_ws_url(hub_url, "/ws/agent/control")?;
        let mut req = ws_url.into_client_request().map_err(|e| e.to_string())?;
        req.headers_mut().insert(
            "X-Device-Id",
            HeaderValue::from_str(&ident.device_id).map_err(|e| e.to_string())?,
        );
        req.headers_mut().insert(
            "X-Device-Token",
            HeaderValue::from_str(token).map_err(|e| e.to_string())?,
        );

        let connector = build_ws_connector(ident.hub_fingerprint.clone());
        let (ws_stream, _) =
            tokio_tungstenite::connect_async_tls_with_config(req, None, false, Some(connector))
                .await
                .map_err(|e| format!("ws connect: {}", e))?;

        let (mut write, mut read) = ws_stream.split();

        // Send agent.hello with full current state + buffered unconfirmed events
        let sources = self.build_source_infos().await;
        let active = self.engine.active_recording().await;
        let pending = self.store.list_pending_upload_summaries().unwrap_or_default();
        let unconfirmed = self.store.drain_unconfirmed_events().unwrap_or_default();

        let hello = AgentHello {
            device_id: ident.device_id.clone(),
            display_name: ident.display_name.clone(),
            os: std::env::consts::OS.to_string(),
            agent_version: AGENT_VERSION.to_string(),
            supported_major_versions: vec![PROTOCOL_MAJOR],
            capabilities: vec![
                "control.v1".into(),
                "preview.jpeg.v1".into(),
                "upload.chunked.v1".into(),
                "clock.ntp4.v1".into(),
                "engine.multi_track".into(),
                "drift.detect.v1".into(),
            ],
            engine_kind: self.engine.engine_kind().to_string(),
            engine_concurrency_limit: self.engine.concurrency_limit(),
            sources,
            allow_upload: ident.allow_upload,
            allowed_target_ids: ident.allowed_target_ids.clone(),
            active_recording: active,
            pending_uploads: pending,
            unconfirmed_events: unconfirmed,
        };
        let hello_env = Envelope::new(TYPE_AGENT_HELLO, &hello).map_err(|e| e.to_string())?;
        write
            .send(Message::Text(
                serde_json::to_string(&hello_env)
                    .map_err(|e| e.to_string())?
                    .into(),
            ))
            .await
            .map_err(|e| e.to_string())?;

        // Await hub.hello_ack
        let ack_msg = read
            .next()
            .await
            .ok_or("hub closed before hello_ack")?
            .map_err(|e| e.to_string())?;
        let ack_txt = match ack_msg {
            Message::Text(t) => t.to_string(),
            _ => return Err("non-text hello_ack".into()),
        };
        let ack_env: Envelope = serde_json::from_str(&ack_txt).map_err(|e| e.to_string())?;
        if ack_env.msg_type != TYPE_HUB_HELLO_ACK {
            return Err(format!("expected hub.hello_ack, got {}", ack_env.msg_type));
        }
        let hello_ack: HubHelloAck =
            serde_json::from_value(ack_env.payload).map_err(|e| e.to_string())?;
        if !hello_ack.accepted {
            *self.upgrade_hint.write().await = hello_ack.upgrade_hint.clone();
            return Err(format!(
                "hub rejected protocol version: {:?}",
                hello_ack.upgrade_hint
            ));
        }
        *self.upgrade_hint.write().await = None;
        *self.known_targets.write().await = hello_ack.targets;

        let (out_tx, mut out_rx) = mpsc::unbounded_channel::<String>();
        *self.control_tx.write().await = Some(out_tx.clone());
        self.hub_connected.store(true, Ordering::SeqCst);
        self.uploader.kick();
        info!("[agent] connected to Hub {} (device={})", hello_ack.hub_id, ident.device_id);

        let writer = tokio::spawn(async move {
            while let Some(txt) = out_rx.recv().await {
                if write.send(Message::Text(txt.into())).await.is_err() {
                    break;
                }
            }
        });

        loop {
            let msg_res = tokio::select! {
                _ = self.reconnect_notify.notified() => break,
                Some(msg) = read.next() => msg,
                else => break,
            };
            let msg = match msg_res {
                Ok(m) => m,
                Err(_) => break,
            };
            if let Message::Text(txt) = msg {
                if let Ok(env) = serde_json::from_str::<Envelope>(&txt) {
                    self.handle_hub_envelope(env, &out_tx).await;
                }
            }
        }

        writer.abort();
        Ok(())
    }

    async fn handle_hub_envelope(self: &Arc<Self>, env: Envelope, out_tx: &mpsc::UnboundedSender<String>) {
        match env.msg_type.as_str() {
            TYPE_HUB_CLOCK_PING => {
                let recv_utc = now_utc();
                let recv_mono = self.mono_ms();
                if let Ok(ping) = serde_json::from_value::<HubClockPing>(env.payload) {
                    let pong = AgentClockPong {
                        ping_id: ping.ping_id,
                        session_id: ping.session_id,
                        phase: ping.phase,
                        hub_send_utc: ping.hub_send_utc,
                        agent_recv_utc: recv_utc,
                        agent_recv_mono_ms: recv_mono,
                        agent_send_utc: now_utc(),
                        agent_send_mono_ms: self.mono_ms(),
                    };
                    if let Ok(out_env) = Envelope::new(TYPE_AGENT_CLOCK_PONG, &pong) {
                        if let Ok(txt) = serde_json::to_string(&out_env) {
                            let _ = out_tx.send(txt);
                        }
                    }
                }
            }
            TYPE_HUB_TARGETS_SYNC => {
                if let Ok(sync) = serde_json::from_value::<HubTargetsSync>(env.payload) {
                    *self.known_targets.write().await = sync.targets;
                }
            }
            TYPE_HUB_PREVIEW_CONTROL => {
                if let Ok(ctrl) = serde_json::from_value::<HubPreviewControl>(env.payload) {
                    let mut subs = self.preview_subs.write().await;
                    if ctrl.subscribed {
                        subs.insert(ctrl.source_id.clone(), ctrl);
                    } else {
                        subs.remove(&ctrl.source_id);
                    }
                    drop(subs);
                    self.send_state_report().await;
                }
            }
            TYPE_HUB_COMMAND => {
                if let Ok(cmd) = serde_json::from_value::<HubCommand>(env.payload) {
                    let duration = cmd.duration_ms;
                    let ack = self.execute_hub_command(cmd).await;
                    if ack.kind == "start" && !ack.duplicate && (1000..=86_400_000).contains(&duration)
                        && ack.track_results.iter().any(|r| r.status=="recording") {
                        // Enforce the deadline locally, including while the Hub is offline.
                        let weak = Arc::downgrade(self);
                        let sid = ack.session_id.clone();
                        let elapsed = self.engine.active_recording().await.tracks.first()
                            .map_or(0, |t| t.monotonic_elapsed_ms.max(0) as u64);
                        let remaining = duration.saturating_sub(elapsed);
                        tokio::spawn(async move {
                            tokio::time::sleep(Duration::from_millis(remaining)).await;
                            if let Some(rt) = weak.upgrade() {
                                let stopped = rt.engine.stop_tracks(Some(&sid), &[], "ended", None).await;
                                rt.finalize_stop_outcomes(Some(&sid), stopped, "recording_stopped").await;
                                rt.send_state_report().await;
                            }
                        });
                    }
                    if let Ok(out_env) = Envelope::new(TYPE_AGENT_COMMAND_ACK, &ack) {
                        if let Ok(txt) = serde_json::to_string(&out_env) {
                            let _ = out_tx.send(txt);
                        }
                    }
                    self.send_state_report().await;
                }
            }
            _ => {}
        }
    }

    async fn execute_hub_command(&self, cmd: HubCommand) -> AgentCommandAck {
        // 1. Check idempotency journal for Start/Stop (sessionId + commandId)
        if cmd.kind != "prepare" {
            if let Ok(Some(mut cached)) = self.store.get_command_ack(&cmd.session_id, &cmd.command_id) {
                cached.duplicate = true;
                return cached;
            }
        }

        // 2. Check expiration for Start commands!
        if cmd.kind == "start" {
            if let Ok(exp) = parse_utc(&cmd.expires_at_utc) {
                if Utc::now() > exp {
                    let ack = AgentCommandAck {
                        command_id: cmd.command_id.clone(),
                        session_id: cmd.session_id.clone(),
                        kind: cmd.kind.clone(),
                        duplicate: false,
                        expired: true,
                        handled_at_utc: now_utc(),
                        monotonic_ms: self.mono_ms(),
                        track_results: cmd
                            .tracks
                            .iter()
                            .map(|t| CommandTrackResult {
                                track_id: t.track_id.clone(),
                                source_id: t.source_id.clone(),
                                status: "rejected".into(),
                                error_code: Some("command_expired".into()),
                                error_message: Some("开录命令已过期，被本机拒绝执行".into()),
                                conflict_group: None,
                                engine_confirmed_at_utc: None,
                                first_frame_at_utc: None,
                                first_frame_known: false,
                            })
                            .collect(),
                    };
                    let _ = self.store.save_command_ack(&ack);
                    return ack;
                }
            }
        }

        let ident = self.load_identity().unwrap_or(AgentIdentity {
            device_id: "dev".into(),
            display_name: "agent".into(),
            hub_url: None,
            hub_id: None,
            hub_fingerprint: None,
            device_token: None,
            allow_upload: true,
            allowed_target_ids: vec!["*".into()],
        });

        let perms = self.store.list_source_permissions().unwrap_or_default();
        let perm_map: HashMap<String, SourcePermission> =
            perms.into_iter().map(|p| (p.source_id.clone(), p)).collect();
        let snap_map: HashMap<String, Option<String>> = perm_map
            .iter()
            .map(|(k, v)| (k.clone(), v.authorized_snapshot_hash.clone()))
            .collect();

        match cmd.kind.as_str() {
            "prepare" | "start" => {
                // Separate locally-unauthorized tracks from authorized tracks
                let mut rejected: HashMap<String, CommandTrackResult> = HashMap::new();
                let mut permitted_specs: Vec<CommandTrackSpec> = Vec::new();

                let target_ok = is_target_allowed(&ident.allowed_target_ids, &cmd.target_id);
                for sp in &cmd.tracks {
                    if !target_ok {
                        rejected.insert(
                            sp.track_id.clone(),
                            CommandTrackResult {
                                track_id: sp.track_id.clone(),
                                source_id: sp.source_id.clone(),
                                status: "rejected".into(),
                                error_code: Some("target_not_allowed".into()),
                                error_message: Some(format!(
                                    "本机未授权将素材归档至目标 {}",
                                    cmd.target_id
                                )),
                                conflict_group: None,
                                engine_confirmed_at_utc: None,
                                first_frame_at_utc: None,
                                first_frame_known: false,
                            },
                        );
                        continue;
                    }
                    let allow_rec = perm_map
                        .get(&sp.source_id)
                        .map(|p| p.allow_record)
                        .unwrap_or(false);
                    if !allow_rec {
                        rejected.insert(
                            sp.track_id.clone(),
                            CommandTrackResult {
                                track_id: sp.track_id.clone(),
                                source_id: sp.source_id.clone(),
                                status: "rejected".into(),
                                error_code: Some("permission_denied".into()),
                                error_message: Some("本机未授权录制该采集源".into()),
                                conflict_group: None,
                                engine_confirmed_at_utc: None,
                                first_frame_at_utc: None,
                                first_frame_known: false,
                            },
                        );
                        continue;
                    }
                    permitted_specs.push(sp.clone());
                }

                let engine_res = if permitted_specs.is_empty() {
                    vec![]
                } else if cmd.kind == "prepare" {
                    self.engine.prepare_tracks(&permitted_specs, &snap_map).await
                } else {
                    let res = self
                        .engine
                        .start_tracks(&cmd.session_id, &cmd.target_id, &permitted_specs, &snap_map, cmd.duration_ms)
                        .await;
                    let mut map = self.track_sessions.write().await;
                    for r in &res {
                        if r.status == "recording" {
                            map.insert(
                                r.track_id.clone(),
                                (cmd.session_id.clone(), cmd.target_id.clone()),
                            );
                        }
                    }
                    res
                };

                let engine_by_id: HashMap<String, CommandTrackResult> = engine_res
                    .into_iter()
                    .map(|r| (r.track_id.clone(), r))
                    .collect();

                let mut merged = Vec::with_capacity(cmd.tracks.len());
                for sp in &cmd.tracks {
                    if let Some(r) = rejected.remove(&sp.track_id) {
                        merged.push(r);
                    } else if let Some(r) = engine_by_id.get(&sp.track_id) {
                        merged.push(r.clone());
                    }
                }

                let ack = AgentCommandAck {
                    command_id: cmd.command_id.clone(),
                    session_id: cmd.session_id.clone(),
                    kind: cmd.kind.clone(),
                    duplicate: false,
                    expired: false,
                    handled_at_utc: now_utc(),
                    monotonic_ms: self.mono_ms(),
                    track_results: merged,
                };
                if cmd.kind == "start" {
                    let _ = self.store.save_command_ack(&ack);
                }
                ack
            }
            "stop" => {
                let ids: Vec<String> = cmd.tracks.iter().map(|t| t.track_id.clone()).collect();
                let outcomes = self
                    .engine
                    .stop_tracks(
                        Some(&cmd.session_id),
                        &ids,
                        "ended",
                        if cmd.reason.is_empty() {
                            None
                        } else {
                            Some(cmd.reason.clone())
                        },
                    )
                    .await;
                let stopped_set: HashSet<String> =
                    outcomes.iter().map(|o| o.track_id.clone()).collect();
                self.finalize_stop_outcomes(Some(&cmd.session_id), outcomes, "recording_stopped")
                    .await;

                let results = cmd
                    .tracks
                    .iter()
                    .map(|sp| CommandTrackResult {
                        track_id: sp.track_id.clone(),
                        source_id: sp.source_id.clone(),
                        status: if stopped_set.contains(&sp.track_id) {
                            "stopped".into()
                        } else {
                            "stopped".into() // idempotent stop if already ended
                        },
                        error_code: None,
                        error_message: None,
                        conflict_group: None,
                        engine_confirmed_at_utc: Some(now_utc()),
                        first_frame_at_utc: None,
                        first_frame_known: false,
                    })
                    .collect();

                let ack = AgentCommandAck {
                    command_id: cmd.command_id.clone(),
                    session_id: cmd.session_id.clone(),
                    kind: cmd.kind.clone(),
                    duplicate: false,
                    expired: false,
                    handled_at_utc: now_utc(),
                    monotonic_ms: self.mono_ms(),
                    track_results: results,
                };
                let _ = self.store.save_command_ack(&ack);
                ack
            }
            _ => AgentCommandAck {
                command_id: cmd.command_id,
                session_id: cmd.session_id,
                kind: cmd.kind,
                duplicate: false,
                expired: false,
                handled_at_utc: now_utc(),
                monotonic_ms: self.mono_ms(),
                track_results: vec![],
            },
        }
    }

    // Dedicated Preview WSS loop (independent connection from control WSS!)

    async fn preview_ws_loop(self: Arc<Self>) {
        loop {
            // Only hold open preview WS when paired AND at least one source is subscribed
            if !self.hub_connected.load(Ordering::SeqCst) || self.preview_subs.read().await.is_empty() {
                tokio::time::sleep(Duration::from_millis(400)).await;
                continue;
            }
            let Ok(ident) = self.load_identity() else {
                tokio::time::sleep(Duration::from_secs(2)).await;
                continue;
            };
            let (Some(hub_url), Some(token)) = (ident.hub_url.clone(), ident.device_token.clone()) else {
                tokio::time::sleep(Duration::from_secs(2)).await;
                continue;
            };
            if let Err(e) = self.run_preview_ws_once(&ident, &hub_url, &token).await {
                warn!("[preview] ws error: {}", e);
                tokio::time::sleep(Duration::from_secs(2)).await;
            }
        }
    }

    async fn run_preview_ws_once(
        &self,
        ident: &AgentIdentity,
        hub_url: &str,
        token: &str,
    ) -> Result<(), String> {
        let ws_url = to_ws_url(hub_url, "/ws/agent/preview")?;
        let mut req = ws_url.into_client_request().map_err(|e| e.to_string())?;
        req.headers_mut().insert(
            "X-Device-Id",
            HeaderValue::from_str(&ident.device_id).map_err(|e| e.to_string())?,
        );
        req.headers_mut().insert(
            "X-Device-Token",
            HeaderValue::from_str(token).map_err(|e| e.to_string())?,
        );
        let connector = build_ws_connector(ident.hub_fingerprint.clone());
        let (ws_stream, _) =
            tokio_tungstenite::connect_async_tls_with_config(req, None, false, Some(connector))
                .await
                .map_err(|e| format!("preview ws connect: {}", e))?;

        let (mut write, _read) = ws_stream.split();
        info!("[preview] dedicated preview channel opened");

        loop {
            if !self.hub_connected.load(Ordering::SeqCst) {
                break;
            }
            let subs: Vec<HubPreviewControl> =
                self.preview_subs.read().await.values().cloned().collect();
            if subs.is_empty() {
                break;
            }

            let perm_map: HashMap<_,_> = self.build_source_infos().await.into_iter().map(|p| (p.source_id.clone(), p)).collect();

            for sub in subs {
                let allow_prev = perm_map
                    .get(&sub.source_id)
                    .map(|p| p.allow_preview)
                    .unwrap_or(false);
                if !allow_prev || self.engine.is_source_drifted(&sub.source_id).await {
                    continue;
                }
                let max_w = if sub.max_width > 0 { sub.max_width as u32 } else { 480 };
                let qual = if sub.jpeg_quality > 0 { sub.jpeg_quality as u8 } else { 70 };
                if let Ok(img) = self.engine.capture_preview(&sub.source_id, max_w, qual).await {
                    let seq = self.preview_seq.fetch_add(1, Ordering::Relaxed) + 1;
                    let hdr = PreviewFrameHeader {
                        source_id: sub.source_id.clone(),
                        captured_at_utc: now_utc(),
                        monotonic_ms: self.mono_ms(),
                        width: img.width,
                        height: img.height,
                        seq,
                        mime_type: "image/jpeg".into(),
                    };
                    if let Ok(bin) = encode_preview_frame(&hdr, &img.jpeg_bytes) {
                        if tokio::time::timeout(
                            Duration::from_secs(2),
                            write.send(Message::Binary(bin.into())),
                        )
                        .await
                        .is_err()
                        {
                            return Err("preview send congestion/closed".into());
                        }
                    }
                }
            }

            tokio::time::sleep(Duration::from_millis(900)).await;
        }
        Ok(())
    }
}

fn to_ws_url(http_url: &str, path: &str) -> Result<String, String> {
    let base = http_url.trim_end_matches('/');
    let ws_base = if let Some(rest) = base.strip_prefix("https://") {
        format!("wss://{}", rest)
    } else if let Some(rest) = base.strip_prefix("http://") {
        format!("ws://{}", rest)
    } else {
        return Err(format!("unsupported hub url scheme: {}", http_url));
    };
    Ok(format!("{}{}", ws_base, path))
}
