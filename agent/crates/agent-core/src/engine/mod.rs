pub mod native;
pub mod mock;
pub mod obs;

use crate::protocol::{ActiveRecordingSnapshot, CommandTrackResult, CommandTrackSpec, SegmentDescriptor};
use async_trait::async_trait;
use serde::{Deserialize, Serialize};
use std::collections::HashMap;
use std::path::PathBuf;

#[derive(Debug, Clone, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct EngineSource {
    pub source_id: String,
    pub name: String,
    pub kind: String, // display | window | scene | composite | mock
    pub independent_stop: bool,
    pub conflict_group: Option<String>,
    pub capabilities: Vec<String>,
    pub snapshot_hash: Option<String>,
}

#[derive(Debug, Clone)]
pub struct ClosedSegment {
    pub session_id: String,
    pub track_id: String,
    pub target_id: String,
    pub local_path: PathBuf,
    pub descriptor: SegmentDescriptor,
}

#[derive(Debug, Clone)]
pub struct TrackStopOutcome {
    pub track_id: String,
    pub source_id: String,
    pub terminal_status: String, // ended | failed | aborted | revoked
    pub reason: Option<String>,
    pub segments: Vec<ClosedSegment>,
}

#[derive(Debug, Clone)]
pub enum EngineAsyncEvent {
    SegmentReady(ClosedSegment),
    TrackStoppedUnexpectedly(TrackStopOutcome),
    SourceDrift {
        session_id: Option<String>,
        track_id: Option<String>,
        source_id: String,
        message: String,
        details: HashMap<String, serde_json::Value>,
    },
}

#[derive(Debug, Clone)]
pub struct PreviewImage {
    pub width: u32,
    pub height: u32,
    pub jpeg_bytes: Vec<u8>,
}

#[derive(Debug, Clone, Default, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct MockFaultConfig {
    pub fail_sources: Vec<String>,
    pub segment_size_bytes: Option<usize>,
}

#[async_trait]
pub trait CaptureEngine: Send + Sync {
    fn engine_kind(&self) -> &'static str;
    fn concurrency_limit(&self) -> i32;
    async fn is_connected(&self) -> bool;
    async fn list_sources(&self) -> Result<Vec<EngineSource>, String>;

    /// Whole-batch validation before starting: checks source existence, authorized snapshot match, and shared conflict groups/concurrency limit.
    async fn prepare_tracks(
        &self,
        specs: &[CommandTrackSpec],
        authorized_snapshots: &HashMap<String, Option<String>>,
    ) -> Vec<CommandTrackResult>;

    /// Starts tracks independently (single track failure must NOT roll back other valid tracks).
    async fn start_tracks(
        &self,
        session_id: &str,
        target_id: &str,
        specs: &[CommandTrackSpec],
        authorized_snapshots: &HashMap<String, Option<String>>,
        duration_ms: u64,
    ) -> Vec<CommandTrackResult>;

    /// Stops specific trackIds (or all active session tracks if `track_ids` is empty) and waits for segment files to close & hash.
    async fn stop_tracks(
        &self,
        session_id: Option<&str>,
        track_ids: &[String],
        terminal_status: &str,
        reason: Option<String>,
    ) -> Vec<TrackStopOutcome>;

    async fn active_recording(&self) -> ActiveRecordingSnapshot;

    /// Grab a single JPEG preview thumbnail for an authorized, non-drifted source.
    async fn capture_preview(&self, source_id: &str, max_width: u32, quality: u8) -> Result<PreviewImage, String>;

    /// Check if a source is currently in drift (blocks preview).
    async fn is_source_drifted(&self, source_id: &str) -> bool;

    /// Fault-injection hooks for Mock engine (no-op on real engines).
    async fn mock_inject_fault(&self, _action: &str, _target: Option<String>, _size_bytes: Option<usize>) -> Result<String, String> {
        Err("fault injection is only supported by mock engine".into())
    }
}

pub fn validate_batch_conflicts(
    sources: &[EngineSource],
    specs: &[CommandTrackSpec],
    concurrency_limit: i32,
) -> HashMap<String, (String, String, Option<String>)> {
    let mut errors = HashMap::new();
    let by_id: HashMap<&str, &EngineSource> = sources.iter().map(|s| (s.source_id.as_str(), s)).collect();

    if specs.len() as i32 > concurrency_limit {
        for sp in specs {
            errors.insert(
                sp.track_id.clone(),
                (
                    "concurrency_limit_exceeded".to_string(),
                    format!("本机引擎最多同时录制 {} 路，当前选择了 {} 路", concurrency_limit, specs.len()),
                    Some("engine_limit".to_string()),
                ),
            );
        }
        return errors;
    }

    let mut group_counts: HashMap<String, Vec<&CommandTrackSpec>> = HashMap::new();
    for sp in specs {
        if let Some(src) = by_id.get(sp.source_id.as_str()) {
            if let Some(cg) = &src.conflict_group {
                group_counts.entry(cg.clone()).or_default().push(sp);
            }
        }
    }
    for (cg, group_specs) in group_counts {
        if group_specs.len() > 1 {
            for sp in group_specs {
                errors.insert(
                    sp.track_id.clone(),
                    (
                        "conflict_shared_encoder".to_string(),
                        format!("多个采集源争用同一编码资源组 ({})，请改选其中一路或使用合成源", cg),
                        Some(cg.clone()),
                    ),
                );
            }
        }
    }

    errors
}
