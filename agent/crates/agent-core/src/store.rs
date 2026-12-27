use crate::protocol::{now_utc, AgentCommandAck, PendingUploadSummary};
use rusqlite::{params, Connection, OptionalExtension};
use serde::{Deserialize, Serialize};
use std::path::Path;
use std::sync::Mutex;

#[derive(Debug, Clone, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct AgentIdentity {
    pub device_id: String,
    pub display_name: String,
    pub hub_url: Option<String>,
    pub hub_id: Option<String>,
    pub hub_fingerprint: Option<String>,
    pub device_token: Option<String>,
    pub allow_upload: bool,
    pub allowed_target_ids: Vec<String>,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct SourcePermission {
    pub source_id: String,
    pub allow_preview: bool,
    pub allow_record: bool,
    pub authorized_snapshot_hash: Option<String>,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct QueuedUpload {
    pub segment_id: String,
    pub session_id: String,
    pub track_id: String,
    pub target_id: String,
    pub sequence: i32,
    pub ext: String,
    pub local_path: String,
    pub size_bytes: i64,
    pub sha256: String,
    pub started_at_utc: Option<String>,
    pub ended_at_utc: Option<String>,
    pub duration_ms: i64,
    pub upload_id: Option<String>,
    pub persisted_offset: i64,
    pub status: String, // pending | uploading | verified | conflict | paused_unauthorized
    pub last_error: Option<String>,
    pub updated_at_utc: String,
}

pub struct AgentStore {
    conn: Mutex<Connection>,
}

impl AgentStore {
    pub fn open(db_path: &Path) -> Result<Self, String> {
        if let Some(parent) = db_path.parent() {
            std::fs::create_dir_all(parent).map_err(|e| e.to_string())?;
        }
        let conn = Connection::open(db_path).map_err(|e| e.to_string())?;
        conn.execute_batch(
            "
            PRAGMA journal_mode = WAL;
            PRAGMA busy_timeout = 5000;

            CREATE TABLE IF NOT EXISTS identity (
                id INTEGER PRIMARY KEY CHECK (id = 1),
                device_id TEXT NOT NULL,
                display_name TEXT NOT NULL,
                hub_url TEXT,
                hub_id TEXT,
                hub_fingerprint TEXT,
                device_token TEXT,
                allow_upload INTEGER NOT NULL DEFAULT 1,
                allowed_target_ids_json TEXT NOT NULL DEFAULT '[\"*\"]'
            );

            CREATE TABLE IF NOT EXISTS source_permissions (
                source_id TEXT PRIMARY KEY,
                allow_preview INTEGER NOT NULL DEFAULT 1,
                allow_record INTEGER NOT NULL DEFAULT 1,
                authorized_snapshot_hash TEXT
            );

            CREATE TABLE IF NOT EXISTS command_journal (
                session_id TEXT NOT NULL,
                command_id TEXT NOT NULL,
                ack_json TEXT NOT NULL,
                created_at TEXT NOT NULL,
                PRIMARY KEY (session_id, command_id)
            );

            CREATE TABLE IF NOT EXISTS upload_queue (
                segment_id TEXT PRIMARY KEY,
                session_id TEXT NOT NULL,
                track_id TEXT NOT NULL,
                target_id TEXT NOT NULL,
                sequence INTEGER NOT NULL,
                ext TEXT NOT NULL,
                local_path TEXT NOT NULL,
                size_bytes INTEGER NOT NULL,
                sha256 TEXT NOT NULL,
                started_at TEXT,
                ended_at TEXT,
                duration_ms INTEGER NOT NULL DEFAULT 0,
                upload_id TEXT,
                persisted_offset INTEGER NOT NULL DEFAULT 0,
                status TEXT NOT NULL DEFAULT 'pending',
                last_error TEXT,
                updated_at TEXT NOT NULL
            );

            CREATE TABLE IF NOT EXISTS unconfirmed_events (
                id INTEGER PRIMARY KEY AUTOINCREMENT,
                envelope_json TEXT NOT NULL,
                created_at TEXT NOT NULL
            );
            ",
        )
        .map_err(|e| e.to_string())?;

        Ok(Self {
            conn: Mutex::new(conn),
        })
    }

    pub fn load_or_init_identity(&self, default_device_id: &str, default_name: &str) -> Result<AgentIdentity, String> {
        let conn = self.conn.lock().unwrap();
        let existing: Option<AgentIdentity> = conn
            .query_row(
                "SELECT device_id, display_name, hub_url, hub_id, hub_fingerprint, device_token, allow_upload, allowed_target_ids_json FROM identity WHERE id = 1",
                [],
                |row| {
                    let tgt_json: String = row.get(7)?;
                    let targets: Vec<String> = serde_json::from_str(&tgt_json).unwrap_or_else(|_| vec!["*".into()]);
                    Ok(AgentIdentity {
                        device_id: row.get(0)?,
                        display_name: row.get(1)?,
                        hub_url: row.get(2)?,
                        hub_id: row.get(3)?,
                        hub_fingerprint: row.get(4)?,
                        device_token: row.get(5)?,
                        allow_upload: row.get::<_, i64>(6)? != 0,
                        allowed_target_ids: targets,
                    })
                },
            )
            .optional()
            .map_err(|e| e.to_string())?;

        if let Some(id) = existing {
            return Ok(id);
        }

        let ident = AgentIdentity {
            device_id: default_device_id.to_string(),
            display_name: default_name.to_string(),
            hub_url: None,
            hub_id: None,
            hub_fingerprint: None,
            device_token: None,
            allow_upload: true,
            allowed_target_ids: vec!["*".into()],
        };
        conn.execute(
            "INSERT INTO identity(id, device_id, display_name, allow_upload, allowed_target_ids_json) VALUES(1, ?, ?, 1, '[\"*\"]')",
            params![ident.device_id, ident.display_name],
        )
        .map_err(|e| e.to_string())?;
        Ok(ident)
    }

    pub fn save_identity(&self, ident: &AgentIdentity) -> Result<(), String> {
        let conn = self.conn.lock().unwrap();
        let tgt_json = serde_json::to_string(&ident.allowed_target_ids).unwrap_or_else(|_| "[]".into());
        conn.execute(
            "UPDATE identity SET device_id = ?, display_name = ?, hub_url = ?, hub_id = ?, hub_fingerprint = ?, device_token = ?, allow_upload = ?, allowed_target_ids_json = ? WHERE id = 1",
            params![
                ident.device_id,
                ident.display_name,
                ident.hub_url,
                ident.hub_id,
                ident.hub_fingerprint,
                ident.device_token,
                if ident.allow_upload { 1 } else { 0 },
                tgt_json
            ],
        )
        .map_err(|e| e.to_string())?;
        Ok(())
    }

    pub fn get_source_permission(&self, source_id: &str) -> Result<Option<SourcePermission>, String> {
        let conn = self.conn.lock().unwrap();
        conn.query_row(
            "SELECT source_id, allow_preview, allow_record, authorized_snapshot_hash FROM source_permissions WHERE source_id = ?",
            params![source_id],
            |row| {
                Ok(SourcePermission {
                    source_id: row.get(0)?,
                    allow_preview: row.get::<_, i64>(1)? != 0,
                    allow_record: row.get::<_, i64>(2)? != 0,
                    authorized_snapshot_hash: row.get(3)?,
                })
            },
        )
        .optional()
        .map_err(|e| e.to_string())
    }

    pub fn upsert_source_permission(&self, perm: &SourcePermission) -> Result<(), String> {
        let conn = self.conn.lock().unwrap();
        conn.execute(
            "INSERT INTO source_permissions(source_id, allow_preview, allow_record, authorized_snapshot_hash) VALUES(?, ?, ?, ?)
             ON CONFLICT(source_id) DO UPDATE SET
                allow_preview = excluded.allow_preview,
                allow_record = excluded.allow_record,
                authorized_snapshot_hash = COALESCE(excluded.authorized_snapshot_hash, source_permissions.authorized_snapshot_hash)",
            params![
                perm.source_id,
                if perm.allow_preview { 1 } else { 0 },
                if perm.allow_record { 1 } else { 0 },
                perm.authorized_snapshot_hash
            ],
        )
        .map_err(|e| e.to_string())?;
        Ok(())
    }

    pub fn clear_source_permissions(&self) -> Result<(), String> {
        self.conn.lock().unwrap().execute("DELETE FROM source_permissions", []).map_err(|e|e.to_string())?;
        Ok(())
    }

    pub fn list_source_permissions(&self) -> Result<Vec<SourcePermission>, String> {
        let conn = self.conn.lock().unwrap();
        let mut stmt = conn
            .prepare("SELECT source_id, allow_preview, allow_record, authorized_snapshot_hash FROM source_permissions")
            .map_err(|e| e.to_string())?;
        let rows = stmt
            .query_map([], |row| {
                Ok(SourcePermission {
                    source_id: row.get(0)?,
                    allow_preview: row.get::<_, i64>(1)? != 0,
                    allow_record: row.get::<_, i64>(2)? != 0,
                    authorized_snapshot_hash: row.get(3)?,
                })
            })
            .map_err(|e| e.to_string())?;
        let mut out = Vec::new();
        for r in rows {
            out.push(r.map_err(|e| e.to_string())?);
        }
        Ok(out)
    }

    // Command idempotency journal

    pub fn get_command_ack(&self, session_id: &str, command_id: &str) -> Result<Option<AgentCommandAck>, String> {
        let conn = self.conn.lock().unwrap();
        let raw: Option<String> = conn
            .query_row(
                "SELECT ack_json FROM command_journal WHERE session_id = ? AND command_id = ?",
                params![session_id, command_id],
                |row| row.get(0),
            )
            .optional()
            .map_err(|e| e.to_string())?;
        match raw {
            Some(s) => serde_json::from_str(&s).map(Some).map_err(|e| e.to_string()),
            None => Ok(None),
        }
    }

    pub fn save_command_ack(&self, ack: &AgentCommandAck) -> Result<(), String> {
        let conn = self.conn.lock().unwrap();
        let raw = serde_json::to_string(ack).map_err(|e| e.to_string())?;
        conn.execute(
            "INSERT OR REPLACE INTO command_journal(session_id, command_id, ack_json, created_at) VALUES(?, ?, ?, ?)",
            params![ack.session_id, ack.command_id, raw, now_utc()],
        )
        .map_err(|e| e.to_string())?;
        Ok(())
    }

    // Upload queue (local files preserved forever by default!)

    pub fn enqueue_upload(&self, item: &QueuedUpload) -> Result<(), String> {
        let conn = self.conn.lock().unwrap();
        conn.execute(
            "INSERT OR IGNORE INTO upload_queue(segment_id, session_id, track_id, target_id, sequence, ext, local_path, size_bytes, sha256, started_at, ended_at, duration_ms, upload_id, persisted_offset, status, last_error, updated_at)
             VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)",
            params![
                item.segment_id,
                item.session_id,
                item.track_id,
                item.target_id,
                item.sequence,
                item.ext,
                item.local_path,
                item.size_bytes,
                item.sha256,
                item.started_at_utc,
                item.ended_at_utc,
                item.duration_ms,
                item.upload_id,
                item.persisted_offset,
                item.status,
                item.last_error,
                item.updated_at_utc
            ],
        )
        .map_err(|e| e.to_string())?;
        Ok(())
    }

    pub fn update_upload_state(
        &self,
        segment_id: &str,
        upload_id: Option<&str>,
        persisted_offset: i64,
        status: &str,
        last_error: Option<&str>,
    ) -> Result<(), String> {
        let conn = self.conn.lock().unwrap();
        conn.execute(
            "UPDATE upload_queue SET upload_id = COALESCE(?, upload_id), persisted_offset = ?, status = ?, last_error = ?, updated_at = ? WHERE segment_id = ?",
            params![upload_id, persisted_offset, status, last_error, now_utc(), segment_id],
        )
        .map_err(|e| e.to_string())?;
        Ok(())
    }

    pub fn list_uploads(&self) -> Result<Vec<QueuedUpload>, String> {
        let conn = self.conn.lock().unwrap();
        let mut stmt = conn
            .prepare(
                "SELECT segment_id, session_id, track_id, target_id, sequence, ext, local_path, size_bytes, sha256, started_at, ended_at, duration_ms, upload_id, persisted_offset, status, last_error, updated_at
                 FROM upload_queue ORDER BY updated_at ASC",
            )
            .map_err(|e| e.to_string())?;
        let rows = stmt
            .query_map([], |row| {
                Ok(QueuedUpload {
                    segment_id: row.get(0)?,
                    session_id: row.get(1)?,
                    track_id: row.get(2)?,
                    target_id: row.get(3)?,
                    sequence: row.get(4)?,
                    ext: row.get(5)?,
                    local_path: row.get(6)?,
                    size_bytes: row.get(7)?,
                    sha256: row.get(8)?,
                    started_at_utc: row.get(9)?,
                    ended_at_utc: row.get(10)?,
                    duration_ms: row.get(11)?,
                    upload_id: row.get(12)?,
                    persisted_offset: row.get(13)?,
                    status: row.get(14)?,
                    last_error: row.get(15)?,
                    updated_at_utc: row.get(16)?,
                })
            })
            .map_err(|e| e.to_string())?;
        let mut out = Vec::new();
        for r in rows {
            out.push(r.map_err(|e| e.to_string())?);
        }
        Ok(out)
    }

    pub fn list_pending_upload_summaries(&self) -> Result<Vec<PendingUploadSummary>, String> {
        let all = self.list_uploads()?;
        Ok(all
            .into_iter()
            .filter(|u| u.status != "verified")
            .map(|u| PendingUploadSummary {
                session_id: u.session_id,
                track_id: u.track_id,
                segment_id: u.segment_id,
                filename: format!("{:03}.{}", u.sequence, u.ext),
                size_bytes: u.size_bytes,
                sha256: u.sha256,
                status: u.status,
            })
            .collect())
    }

    // Offline event buffer

    pub fn push_unconfirmed_event(&self, env_json: &str) -> Result<(), String> {
        let conn = self.conn.lock().unwrap();
        conn.execute(
            "INSERT INTO unconfirmed_events(envelope_json, created_at) VALUES(?, ?)",
            params![env_json, now_utc()],
        )
        .map_err(|e| e.to_string())?;
        Ok(())
    }

    pub fn drain_unconfirmed_events(&self) -> Result<Vec<serde_json::Value>, String> {
        let conn = self.conn.lock().unwrap();
        let mut stmt = conn
            .prepare("SELECT id, envelope_json FROM unconfirmed_events ORDER BY id ASC")
            .map_err(|e| e.to_string())?;
        let rows = stmt
            .query_map([], |row| Ok((row.get::<_, i64>(0)?, row.get::<_, String>(1)?)))
            .map_err(|e| e.to_string())?;
        let mut vals = Vec::new();
        let mut max_id = 0i64;
        for r in rows {
            let (id, raw) = r.map_err(|e| e.to_string())?;
            max_id = max_id.max(id);
            if let Ok(v) = serde_json::from_str::<serde_json::Value>(&raw) {
                vals.push(v);
            }
        }
        if max_id > 0 {
            let _ = conn.execute("DELETE FROM unconfirmed_events WHERE id <= ?", params![max_id]);
        }
        Ok(vals)
    }
}
