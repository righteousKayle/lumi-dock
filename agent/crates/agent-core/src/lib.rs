pub mod engine;
pub mod local_api;
pub mod mdns;
pub mod protocol;
pub mod runtime;
pub mod store;
pub mod tls;
pub mod uploader;

#[cfg(test)]
mod tests {
    use crate::engine::mock::MockEngine;
    use crate::engine::CaptureEngine;
    use crate::protocol::{now_utc, CommandTrackSpec};
    use crate::store::AgentStore;
    use crate::uploader::is_target_allowed;
    use std::collections::HashMap;
    use std::time::Instant;
    use tempfile::tempdir;
    use tokio::sync::mpsc;

    #[tokio::test]
    async fn test_mock_engine_conflict_partial_failure_and_segments() {
        let dir = tempdir().unwrap();
        let (tx, _rx) = mpsc::unbounded_channel();
        let eng = MockEngine::new(dir.path().to_path_buf(), Instant::now(), tx, "TestPC");

        // Shared conflict group ("shared_enc_a") must be caught on prepare
        let conflict_specs = vec![
            CommandTrackSpec {
                track_id: "trk_1".into(),
                source_id: "src_mock_window_code".into(),
                label: "Code".into(),
            },
            CommandTrackSpec {
                track_id: "trk_2".into(),
                source_id: "src_mock_window_browser".into(),
                label: "Browser".into(),
            },
        ];
        let prep = eng.prepare_tracks(&conflict_specs, &HashMap::new()).await;
        assert_eq!(prep.len(), 2);
        assert_eq!(prep[0].error_code.as_deref(), Some("conflict_shared_encoder"));
        assert_eq!(prep[1].error_code.as_deref(), Some("conflict_shared_encoder"));

        // Inject single source failure; other track must still start independently!
        eng.mock_inject_fault("fail_source", Some("src_mock_window_code".into()), None)
            .await
            .unwrap();
        let mixed = vec![
            CommandTrackSpec {
                track_id: "trk_ok".into(),
                source_id: "src_mock_display_1".into(),
                label: "Display".into(),
            },
            CommandTrackSpec {
                track_id: "trk_fail".into(),
                source_id: "src_mock_window_code".into(),
                label: "Code".into(),
            },
        ];
        let started = eng
            .start_tracks("sess_1", "tgt_local", &mixed, &HashMap::new(), 0)
            .await;
        assert_eq!(started[0].status, "recording");
        assert_eq!(started[1].status, "failed");

        // Valid JPEG preview generated
        let img = eng.capture_preview("src_mock_display_1", 320, 70).await.unwrap();
        assert!(img.jpeg_bytes.starts_with(&[0xFF, 0xD8]));

        // Stop produces verifiable segment on disk
        let outcomes = eng.stop_tracks(Some("sess_1"), &[], "ended", None).await;
        assert_eq!(outcomes.len(), 1);
        assert_eq!(outcomes[0].segments.len(), 1);
        assert!(outcomes[0].segments[0].local_path.exists());
    }

    #[test]
    fn test_store_idempotency_and_target_whitelist() {
        let dir = tempdir().unwrap();
        let st = AgentStore::open(&dir.path().join("agent.db")).unwrap();
        let ident = st.load_or_init_identity("dev_1", "PC-1").unwrap();
        assert_eq!(ident.device_id, "dev_1");
        assert!(is_target_allowed(&ident.allowed_target_ids, "tgt_nas"));
        assert!(!is_target_allowed(&["tgt_local".to_string()], "tgt_nas"));

        let ack = crate::protocol::AgentCommandAck {
            command_id: "cmd_1".into(),
            session_id: "sess_1".into(),
            kind: "start".into(),
            duplicate: false,
            expired: false,
            handled_at_utc: now_utc(),
            monotonic_ms: 100,
            track_results: vec![],
        };
        st.save_command_ack(&ack).unwrap();
        let loaded = st.get_command_ack("sess_1", "cmd_1").unwrap().unwrap();
        assert_eq!(loaded.command_id, "cmd_1");
    }
}
