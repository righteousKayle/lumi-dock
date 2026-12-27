use chrono::{DateTime, Utc};
use serde::{Deserialize, Serialize};
use serde_json::Value;
use std::collections::HashMap;
use uuid::Uuid;

pub const PROTOCOL_MAJOR: i32 = 1;
pub const PROTOCOL_MINOR: i32 = 0;
pub const AGENT_VERSION: &str = "0.2.0";

pub const TYPE_AGENT_HELLO: &str = "agent.hello";
pub const TYPE_HUB_HELLO_ACK: &str = "hub.hello_ack";
pub const TYPE_AGENT_STATE_REPORT: &str = "agent.state_report";
pub const TYPE_HUB_COMMAND: &str = "hub.command";
pub const TYPE_AGENT_COMMAND_ACK: &str = "agent.command_ack";
pub const TYPE_AGENT_TRACK_EVENT: &str = "agent.track_event";
pub const TYPE_AGENT_SEGMENT_READY: &str = "agent.segment_ready";
pub const TYPE_AGENT_SEGMENT_FINAL_LIST: &str = "agent.segment_final_list";
pub const TYPE_AGENT_ANOMALY: &str = "agent.anomaly";
pub const TYPE_HUB_PREVIEW_CONTROL: &str = "hub.preview_control";
pub const TYPE_HUB_CLOCK_PING: &str = "hub.clock_ping";
pub const TYPE_AGENT_CLOCK_PONG: &str = "agent.clock_pong";
pub const TYPE_HUB_TARGETS_SYNC: &str = "hub.targets_sync";
pub const TYPE_HUB_ERROR: &str = "hub.error";

pub fn now_utc() -> String {
    Utc::now().format("%Y-%m-%dT%H:%M:%S%.3fZ").to_string()
}

pub fn parse_utc(s: &str) -> Result<DateTime<Utc>, chrono::ParseError> {
    DateTime::parse_from_rfc3339(s).map(|dt| dt.with_timezone(&Utc))
}

pub fn new_id(prefix: &str) -> String {
    let raw = Uuid::new_v4().simple().to_string();
    format!("{}_{}", prefix, &raw[..16])
}

#[derive(Debug, Clone, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct Envelope {
    pub protocol_major: i32,
    pub protocol_minor: i32,
    #[serde(rename = "type")]
    pub msg_type: String,
    pub message_id: String,
    pub sent_at_utc: String,
    pub payload: Value,
}

impl Envelope {
    pub fn new<T: Serialize>(msg_type: &str, payload: &T) -> serde_json::Result<Self> {
        Ok(Self {
            protocol_major: PROTOCOL_MAJOR,
            protocol_minor: PROTOCOL_MINOR,
            msg_type: msg_type.to_string(),
            message_id: new_id("msg"),
            sent_at_utc: now_utc(),
            payload: serde_json::to_value(payload)?,
        })
    }
}

#[derive(Debug, Clone, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct SourceInfo {
    pub source_id: String,
    pub name: String,
    pub kind: String,
    pub allow_preview: bool,
    pub allow_record: bool,
    pub independent_stop: bool,
    pub conflict_group: Option<String>,
    pub capabilities: Vec<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub snapshot_hash: Option<String>,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct ActiveTrackSnapshot {
    pub track_id: String,
    pub source_id: String,
    pub status: String,
    pub started_at_utc: Option<String>,
    pub monotonic_elapsed_ms: i64,
    pub bytes_written: i64,
    pub current_segment_seq: i32,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct ActiveRecordingSnapshot {
    pub ownership: String, // none | lumi_dock | external_unknown
    pub session_id: Option<String>,
    pub target_id: Option<String>,
    pub tracks: Vec<ActiveTrackSnapshot>,
}

impl Default for ActiveRecordingSnapshot {
    fn default() -> Self {
        Self {
            ownership: "none".to_string(),
            session_id: None,
            target_id: None,
            tracks: vec![],
        }
    }
}

#[derive(Debug, Clone, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct PendingUploadSummary {
    pub session_id: String,
    pub track_id: String,
    pub segment_id: String,
    pub filename: String,
    pub size_bytes: i64,
    pub sha256: String,
    pub status: String,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct TargetSummary {
    pub target_id: String,
    pub name: String,
    pub kind: String,
    pub available: bool,
    pub unavailable_reason: Option<String>,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct ReconcileAction {
    pub action: String,
    pub session_id: Option<String>,
    pub reason: String,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct AgentHello {
    pub device_id: String,
    pub display_name: String,
    pub os: String,
    pub agent_version: String,
    pub supported_major_versions: Vec<i32>,
    pub capabilities: Vec<String>,
    pub engine_kind: String,
    pub engine_concurrency_limit: i32,
    pub sources: Vec<SourceInfo>,
    pub allow_upload: bool,
    pub allowed_target_ids: Vec<String>,
    pub active_recording: ActiveRecordingSnapshot,
    pub pending_uploads: Vec<PendingUploadSummary>,
    pub unconfirmed_events: Vec<Value>,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct HubHelloAck {
    pub accepted: bool,
    pub negotiated_major: i32,
    pub negotiated_capabilities: Vec<String>,
    pub hub_version: String,
    pub hub_id: String,
    pub upgrade_hint: Option<String>,
    pub targets: Vec<TargetSummary>,
    pub reconcile_actions: Vec<ReconcileAction>,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct AgentStateReport {
    pub device_id: String,
    pub display_name: String,
    pub sources: Vec<SourceInfo>,
    pub allow_upload: bool,
    pub allowed_target_ids: Vec<String>,
    pub active_recording: ActiveRecordingSnapshot,
    pub local_disk_free_bytes: i64,
    pub engine_connected: bool,
    pub preview_active_sources: Vec<String>,
    #[serde(default)]
    pub pending_uploads: Vec<PendingUploadSummary>,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct CommandTrackSpec {
    pub track_id: String,
    pub source_id: String,
    #[serde(default)]
    pub label: String,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct HubCommand {
    #[serde(default)]
    pub duration_ms: u64,
    pub command_id: String,
    pub session_id: String,
    pub kind: String,
    pub issued_at_utc: String,
    pub expires_at_utc: String,
    #[serde(default)]
    pub target_id: String,
    pub tracks: Vec<CommandTrackSpec>,
    #[serde(default)]
    pub reason: String,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct CommandTrackResult {
    pub track_id: String,
    pub source_id: String,
    pub status: String,
    pub error_code: Option<String>,
    pub error_message: Option<String>,
    pub conflict_group: Option<String>,
    pub engine_confirmed_at_utc: Option<String>,
    pub first_frame_at_utc: Option<String>,
    pub first_frame_known: bool,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct AgentCommandAck {
    pub command_id: String,
    pub session_id: String,
    pub kind: String,
    pub duplicate: bool,
    pub expired: bool,
    pub handled_at_utc: String,
    pub monotonic_ms: i64,
    pub track_results: Vec<CommandTrackResult>,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct AgentTrackEvent {
    pub session_id: String,
    pub track_id: String,
    pub source_id: String,
    pub event: String,
    pub occurred_at_utc: String,
    pub monotonic_ms: i64,
    pub monotonic_elapsed_ms: i64,
    pub bytes_written: i64,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub error_code: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub error_message: Option<String>,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct SegmentDescriptor {
    pub segment_id: String,
    pub sequence: i32,
    #[serde(default)]
    pub filename: String,
    pub ext: String,
    pub size_bytes: i64,
    pub sha256: String,
    #[serde(default)]
    pub started_at_utc: Option<String>,
    #[serde(default)]
    pub ended_at_utc: Option<String>,
    #[serde(default)]
    pub monotonic_start_ms: i64,
    #[serde(default)]
    pub monotonic_end_ms: i64,
    #[serde(default)]
    pub duration_ms: i64,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct AgentSegmentReady {
    pub session_id: String,
    pub track_id: String,
    #[serde(flatten)]
    pub segment: SegmentDescriptor,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct AgentSegmentFinalList {
    pub session_id: String,
    pub track_id: String,
    pub terminal_status: String,
    pub reason: Option<String>,
    pub segments: Vec<SegmentDescriptor>,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct AgentAnomaly {
    pub session_id: Option<String>,
    pub track_id: Option<String>,
    pub source_id: Option<String>,
    pub code: String,
    pub severity: String,
    pub message: String,
    pub started_at_utc: String,
    pub ended_at_utc: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub details: Option<HashMap<String, Value>>,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct HubPreviewControl {
    pub source_id: String,
    pub subscribed: bool,
    pub fps: i32,
    pub max_width: i32,
    pub jpeg_quality: i32,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct HubClockPing {
    pub ping_id: String,
    pub session_id: Option<String>,
    pub phase: String,
    pub hub_send_utc: String,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct AgentClockPong {
    pub ping_id: String,
    pub session_id: Option<String>,
    pub phase: String,
    pub hub_send_utc: String,
    pub agent_recv_utc: String,
    pub agent_recv_mono_ms: i64,
    pub agent_send_utc: String,
    pub agent_send_mono_ms: i64,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct HubTargetsSync {
    pub targets: Vec<TargetSummary>,
}

#[derive(Debug, Clone, Serialize, Deserialize, PartialEq, Eq)]
#[serde(rename_all = "camelCase")]
pub struct PreviewFrameHeader {
    pub source_id: String,
    pub captured_at_utc: String,
    pub monotonic_ms: i64,
    pub width: u32,
    pub height: u32,
    pub seq: u64,
    pub mime_type: String,
}

pub fn encode_preview_frame(header: &PreviewFrameHeader, image_bytes: &[u8]) -> serde_json::Result<Vec<u8>> {
    let hdr_bytes = serde_json::to_vec(header)?;
    let hdr_len = (hdr_bytes.len() as u32).to_be_bytes();
    let mut out = Vec::with_capacity(4 + hdr_bytes.len() + image_bytes.len());
    out.extend_from_slice(&hdr_len);
    out.extend_from_slice(&hdr_bytes);
    out.extend_from_slice(image_bytes);
    Ok(out)
}

pub fn decode_preview_frame(data: &[u8]) -> Result<(PreviewFrameHeader, Vec<u8>), String> {
    if data.len() < 4 {
        return Err("preview frame too short".into());
    }
    let hdr_len = u32::from_be_bytes([data[0], data[1], data[2], data[3]]) as usize;
    if hdr_len == 0 || 4 + hdr_len > data.len() {
        return Err(format!("invalid preview frame header length {}", hdr_len));
    }
    let hdr: PreviewFrameHeader = serde_json::from_slice(&data[4..4 + hdr_len])
        .map_err(|e| format!("decode preview header: {}", e))?;
    Ok((hdr, data[4 + hdr_len..].to_vec()))
}

// Upload API types

#[derive(Debug, Clone, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct UploadInitRequest {
    pub session_id: String,
    pub track_id: String,
    pub segment_id: String,
    pub sequence: i32,
    pub ext: String,
    pub size_bytes: i64,
    pub sha256: String,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub started_at_utc: Option<String>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub ended_at_utc: Option<String>,
    pub duration_ms: i64,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct UploadInitResponse {
    pub upload_id: String,
    pub status: String,
    pub persisted_offset: i64,
    pub chunk_size_bytes: i64,
    pub relative_path: Option<String>,
    pub error: Option<String>,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct UploadChunkResponse {
    pub upload_id: String,
    pub persisted_offset: i64,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct UploadCompleteResponse {
    pub upload_id: String,
    pub status: String,
    pub verified: bool,
    pub relative_path: Option<String>,
    pub sha256: Option<String>,
    pub error: Option<String>,
}

// Pair API types

#[derive(Debug, Clone, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct PairAgentRequest {
    pub pairing_code: String,
    pub device_id: String,
    pub display_name: String,
    pub os: String,
    pub engine_kind: String,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct PairAgentResponse {
    pub device_id: String,
    pub device_token: String,
    pub hub_id: String,
    pub hub_fingerprint: String,
    pub sas_code: String,
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::path::PathBuf;

    fn read_fixture(name: &str) -> String {
        let path = PathBuf::from(env!("CARGO_MANIFEST_DIR"))
            .join("../../../protocol/v1/fixtures")
            .join(name);
        std::fs::read_to_string(&path).unwrap_or_else(|e| panic!("read {:?}: {}", path, e))
    }

    #[test]
    fn test_cross_language_fixtures() {
        let env: Envelope = serde_json::from_str(&read_fixture("agent_hello.json")).unwrap();
        assert_eq!(env.msg_type, TYPE_AGENT_HELLO);
        let hello: AgentHello = serde_json::from_value(env.payload).unwrap();
        assert_eq!(hello.device_id, "dev_win_game_01");
        assert_eq!(hello.sources.len(), 2);

        // Forward compatibility with extra unknown fields
        let env_extra: Envelope = serde_json::from_str(&read_fixture("agent_hello_extra_fields.json")).unwrap();
        let hello_extra: AgentHello = serde_json::from_value(env_extra.payload).unwrap();
        assert_eq!(hello_extra.active_recording.ownership, "external_unknown");

        // Hub hello ack & incompatible ack
        let env_ack: Envelope = serde_json::from_str(&read_fixture("hub_hello_ack.json")).unwrap();
        let ack: HubHelloAck = serde_json::from_value(env_ack.payload).unwrap();
        assert!(ack.accepted);
        assert_eq!(ack.targets.len(), 2);

        let env_inc: Envelope = serde_json::from_str(&read_fixture("hub_hello_ack_incompatible.json")).unwrap();
        let inc: HubHelloAck = serde_json::from_value(env_inc.payload).unwrap();
        assert!(!inc.accepted);
        assert!(inc.upgrade_hint.is_some());

        // Start & stop commands from Go -> Rust
        for fname in ["hub_command_start.json", "hub_command_stop.json"] {
            let e: Envelope = serde_json::from_str(&read_fixture(fname)).unwrap();
            let cmd: HubCommand = serde_json::from_value(e.payload).unwrap();
            assert!(!cmd.command_id.is_empty());
            assert!(!cmd.session_id.is_empty());
        }

        // Partial failure ack, segment ready, final list, anomaly, clock ping/pong
        let e: Envelope = serde_json::from_str(&read_fixture("agent_command_ack_partial_failure.json")).unwrap();
        let cack: AgentCommandAck = serde_json::from_value(e.payload).unwrap();
        assert_eq!(cack.track_results.len(), 2);
        assert_eq!(cack.track_results[1].status, "failed");

        let e: Envelope = serde_json::from_str(&read_fixture("agent_segment_ready.json")).unwrap();
        let sr: AgentSegmentReady = serde_json::from_value(e.payload).unwrap();
        assert_eq!(sr.segment.segment_id, "seg_01");

        let e: Envelope = serde_json::from_str(&read_fixture("agent_segment_final_list.json")).unwrap();
        let fl: AgentSegmentFinalList = serde_json::from_value(e.payload).unwrap();
        assert_eq!(fl.segments.len(), 2);

        let e: Envelope = serde_json::from_str(&read_fixture("agent_anomaly_drift.json")).unwrap();
        let an: AgentAnomaly = serde_json::from_value(e.payload).unwrap();
        assert_eq!(an.code, "source_drift");

        let e: Envelope = serde_json::from_str(&read_fixture("hub_clock_ping.json")).unwrap();
        let ping: HubClockPing = serde_json::from_value(e.payload).unwrap();
        assert_eq!(ping.ping_id, "clk_001");

        let e: Envelope = serde_json::from_str(&read_fixture("agent_clock_pong.json")).unwrap();
        let pong: AgentClockPong = serde_json::from_value(e.payload).unwrap();
        assert_eq!(pong.agent_recv_mono_ms, 900007);
    }

    #[test]
    fn test_preview_frame_codec() {
        let hdr = PreviewFrameHeader {
            source_id: "src_1".into(),
            captured_at_utc: now_utc(),
            monotonic_ms: 1234,
            width: 320,
            height: 180,
            seq: 5,
            mime_type: "image/jpeg".into(),
        };
        let bytes = vec![0xFF, 0xD8, 0xFF, 0xD9];
        let encoded = encode_preview_frame(&hdr, &bytes).unwrap();
        let (dec_hdr, dec_bytes) = decode_preview_frame(&encoded).unwrap();
        assert_eq!(dec_hdr, hdr);
        assert_eq!(dec_bytes, bytes);
    }
}
