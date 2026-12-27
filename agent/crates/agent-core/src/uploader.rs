use crate::protocol::{
    UploadChunkResponse, UploadCompleteResponse, UploadInitRequest, UploadInitResponse,
};
use crate::store::{AgentIdentity, AgentStore, QueuedUpload};
use crate::tls::build_http_client;
use std::sync::atomic::{AtomicI64, Ordering};
use std::sync::Arc;
use std::time::Duration;
use tokio::io::{AsyncReadExt, AsyncSeekExt};
use tokio::sync::{Notify, Semaphore};
use tracing::{info, warn};

pub fn is_target_allowed(allowed_target_ids: &[String], target_id: &str) -> bool {
    if target_id.is_empty() {
        return true;
    }
    allowed_target_ids
        .iter()
        .any(|t| t == "*" || t == target_id)
}

pub struct Uploader {
    store: Arc<AgentStore>,
    notify: Arc<Notify>,
    concurrency: Arc<Semaphore>,
    /// Optional E2E test hook: if > 0, aborts upload once after writing this many bytes to simulate network drop mid-transfer.
    simulate_interrupt_after_bytes: AtomicI64,
    chunk_size_override: AtomicI64,
}

impl Uploader {
    pub fn new(store: Arc<AgentStore>) -> Arc<Self> {
        Arc::new(Self {
            store,
            notify: Arc::new(Notify::new()),
            concurrency: Arc::new(Semaphore::new(2)),
            simulate_interrupt_after_bytes: AtomicI64::new(0),
            chunk_size_override: AtomicI64::new(0),
        })
    }

    pub fn kick(&self) {
        self.notify.notify_one();
    }

    pub fn set_simulate_interrupt_once(&self, bytes: i64, chunk_size: i64) {
        self.simulate_interrupt_after_bytes.store(bytes, Ordering::SeqCst);
        self.chunk_size_override.store(chunk_size, Ordering::SeqCst);
    }

    pub fn spawn_loop(self: Arc<Self>) {
        tokio::spawn(async move {
            loop {
                self.process_pending_once().await;
                tokio::select! {
                    _ = self.notify.notified() => {},
                    _ = tokio::time::sleep(Duration::from_secs(3)) => {},
                }
            }
        });
    }

    async fn process_pending_once(self: &Arc<Self>) {
        let Ok(ident) = self.store.load_or_init_identity("dev_tmp", "agent") else {
            return;
        };
        if ident.hub_url.is_none() || ident.device_token.is_none() {
            return;
        }
        let Ok(items) = self.store.list_uploads() else {
            return;
        };
        let mut handles = Vec::new();
        for item in items {
            if item.status == "verified" || item.status == "conflict" {
                continue;
            }
            if !ident.allow_upload || !is_target_allowed(&ident.allowed_target_ids, &item.target_id) {
                let _ = self.store.update_upload_state(
                    &item.segment_id,
                    item.upload_id.as_deref(),
                    item.persisted_offset,
                    "paused_unauthorized",
                    Some("本机未授权向该归档目标上传"),
                );
                continue;
            }
            let Ok(permit) = self.concurrency.clone().try_acquire_owned() else {
                break;
            };
            let me = self.clone();
            let id_clone = ident.clone();
            handles.push(tokio::spawn(async move {
                let _permit = permit;
                if let Err(e) = me.upload_one(&id_clone, item).await {
                    warn!("[uploader] upload attempt failed: {}", e);
                }
            }));
        }
        for h in handles {
            let _ = h.await;
        }
    }

    async fn upload_one(&self, ident: &AgentIdentity, item: QueuedUpload) -> Result<(), String> {
        let hub_url = ident
            .hub_url
            .as_deref()
            .ok_or("hub_url missing")?
            .trim_end_matches('/');
        let token = ident.device_token.as_deref().ok_or("device_token missing")?;
        let client = build_http_client(ident.hub_fingerprint.clone()).map_err(|e| e.to_string())?;

        let init_req = UploadInitRequest {
            session_id: item.session_id.clone(),
            track_id: item.track_id.clone(),
            segment_id: item.segment_id.clone(),
            sequence: item.sequence,
            ext: item.ext.clone(),
            size_bytes: item.size_bytes,
            sha256: item.sha256.clone(),
            started_at_utc: item.started_at_utc.clone(),
            ended_at_utc: item.ended_at_utc.clone(),
            duration_ms: item.duration_ms,
        };

        let init_http = client
            .post(format!("{}/api/v1/uploads/init", hub_url))
            .header("X-Device-Id", &ident.device_id)
            .header("X-Device-Token", token)
            .json(&init_req)
            .send()
            .await
            .map_err(|e| format!("init request: {}", e))?;

        let init_status_code = init_http.status();
        let init_resp: UploadInitResponse = init_http
            .json()
            .await
            .map_err(|e| format!("decode init response (status {}): {}", init_status_code, e))?;

        match init_resp.status.as_str() {
            "already_verified" => {
                let _ = self.store.update_upload_state(
                    &item.segment_id,
                    Some(&init_resp.upload_id),
                    item.size_bytes,
                    "verified",
                    None,
                );
                return Ok(());
            }
            "conflict" => {
                let _ = self.store.update_upload_state(
                    &item.segment_id,
                    Some(&init_resp.upload_id),
                    init_resp.persisted_offset,
                    "conflict",
                    init_resp.error.as_deref(),
                );
                return Ok(());
            }
            "target_unavailable" => {
                let _ = self.store.update_upload_state(
                    &item.segment_id,
                    None,
                    item.persisted_offset,
                    "pending",
                    init_resp.error.as_deref().or(Some("归档目标暂不可用")),
                );
                return Err(format!("archive target unavailable: {:?}", init_resp.error));
            }
            _ => {}
        }

        let upload_id = init_resp.upload_id.clone();
        let mut offset = init_resp.persisted_offset;
        let mut chunk_size = init_resp.chunk_size_bytes.max(64 * 1024) as usize;
        let override_cs = self.chunk_size_override.load(Ordering::SeqCst);
        if override_cs > 0 {
            chunk_size = override_cs as usize;
        }

        let _ = self.store.update_upload_state(
            &item.segment_id,
            Some(&upload_id),
            offset,
            "uploading",
            None,
        );

        let mut file = tokio::fs::File::open(&item.local_path)
            .await
            .map_err(|e| format!("open local segment {}: {}", item.local_path, e))?;
        file.seek(std::io::SeekFrom::Start(offset as u64))
            .await
            .map_err(|e| e.to_string())?;

        let mut buf = vec![0u8; chunk_size];
        while offset < item.size_bytes {
            // Re-check local upload authorization before each chunk!
            if let Ok(latest_ident) = self.store.load_or_init_identity(&ident.device_id, &ident.display_name) {
                if !latest_ident.allow_upload || !is_target_allowed(&latest_ident.allowed_target_ids, &item.target_id) {
                    let _ = self.store.update_upload_state(
                        &item.segment_id,
                        Some(&upload_id),
                        offset,
                        "paused_unauthorized",
                        Some("上传授权已撤销，已保留本地原片"),
                    );
                    return Ok(());
                }
            }

            let n = file.read(&mut buf).await.map_err(|e| e.to_string())?;
            if n == 0 {
                break;
            }
            let patch_resp = client
                .patch(format!("{}/api/v1/uploads/{}", hub_url, upload_id))
                .header("X-Device-Id", &ident.device_id)
                .header("X-Device-Token", token)
                .header("X-Upload-Offset", offset.to_string())
                .body(buf[..n].to_vec())
                .send()
                .await
                .map_err(|e| format!("chunk patch: {}", e))?;

            if !patch_resp.status().is_success() {
                let code = patch_resp.status();
                let txt = patch_resp.text().await.unwrap_or_default();
                let _ = self.store.update_upload_state(
                    &item.segment_id,
                    Some(&upload_id),
                    offset,
                    "pending",
                    Some(&format!("HTTP {}: {}", code, txt)),
                );
                return Err(format!("chunk patch HTTP {}: {}", code, txt));
            }
            let chunk_res: UploadChunkResponse = patch_resp.json().await.map_err(|e| e.to_string())?;
            offset = chunk_res.persisted_offset;
            let _ = self.store.update_upload_state(
                &item.segment_id,
                Some(&upload_id),
                offset,
                "uploading",
                None,
            );

            // E2E fault simulation: interrupt transfer mid-flight once after persisting partial offset
            let sim_limit = self.simulate_interrupt_after_bytes.load(Ordering::SeqCst);
            if sim_limit > 0 && offset >= sim_limit && offset < item.size_bytes {
                self.simulate_interrupt_after_bytes.store(0, Ordering::SeqCst);
                let _ = self.store.update_upload_state(
                    &item.segment_id,
                    Some(&upload_id),
                    offset,
                    "pending",
                    Some("simulated mid-transfer interruption"),
                );
                info!("[uploader] simulated mid-transfer drop at offset {}/{}", offset, item.size_bytes);
                return Err("simulated mid-transfer interruption".into());
            }
        }

        // Finalize & SHA-256 verify on Hub
        let comp_http = client
            .post(format!("{}/api/v1/uploads/{}/complete", hub_url, upload_id))
            .header("X-Device-Id", &ident.device_id)
            .header("X-Device-Token", token)
            .send()
            .await
            .map_err(|e| format!("complete upload: {}", e))?;

        let comp: UploadCompleteResponse = comp_http.json().await.map_err(|e| e.to_string())?;
        if comp.verified {
            let _ = self.store.update_upload_state(
                &item.segment_id,
                Some(&upload_id),
                item.size_bytes,
                "verified",
                None,
            );
            info!(
                "[uploader] verified segment {} -> {:?} (local original preserved at {})",
                item.segment_id, comp.relative_path, item.local_path
            );
        } else if comp.status == "conflict" {
            let _ = self.store.update_upload_state(
                &item.segment_id,
                Some(&upload_id),
                offset,
                "conflict",
                comp.error.as_deref(),
            );
        } else {
            let _ = self.store.update_upload_state(
                &item.segment_id,
                Some(&upload_id),
                0,
                "pending",
                comp.error.as_deref(),
            );
            return Err(format!("complete failed: {} ({:?})", comp.status, comp.error));
        }

        Ok(())
    }
}
