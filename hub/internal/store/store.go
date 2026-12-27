package store

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/lumi-dock/lumi-dock/hub/internal/protocol"
	_ "modernc.org/sqlite"
)

type Store struct {
	db *sql.DB
}

func Open(dbPath string) (*Store, error) {
	if err := os.MkdirAll(filepath.Dir(dbPath), 0o755); err != nil {
		return nil, err
	}
	dsn := fmt.Sprintf("file:%s?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)&_pragma=foreign_keys(ON)", dbPath)
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1) // Serialize SQLite writes cleanly without SQLITE_BUSY under race detector
	s := &Store{db: db}
	if err := s.migrate(); err != nil {
		_ = db.Close()
		return nil, err
	}
	return s, nil
}

func (s *Store) Close() error {
	return s.db.Close()
}

func HashToken(token string) string {
	h := sha256.Sum256([]byte(token))
	return hex.EncodeToString(h[:])
}

func (s *Store) migrate() error {
	schema := `
CREATE TABLE IF NOT EXISTS hub_meta (
	key TEXT PRIMARY KEY,
	value TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS pairing_codes (
	code TEXT PRIMARY KEY,
	expires_at TEXT NOT NULL,
	used INTEGER NOT NULL DEFAULT 0,
	created_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS devices (
	device_id TEXT PRIMARY KEY,
	display_name TEXT NOT NULL,
	os TEXT NOT NULL DEFAULT '',
	agent_version TEXT NOT NULL DEFAULT '',
	token_hash TEXT NOT NULL,
	engine_kind TEXT NOT NULL DEFAULT 'mock',
	concurrency_limit INTEGER NOT NULL DEFAULT 1,
	sources_json TEXT NOT NULL DEFAULT '[]',
	allow_upload INTEGER NOT NULL DEFAULT 1,
	allowed_target_ids_json TEXT NOT NULL DEFAULT '["*"]',
	paired_at TEXT NOT NULL,
	last_seen_at TEXT NOT NULL,
	revoked INTEGER NOT NULL DEFAULT 0
);

CREATE TABLE IF NOT EXISTS console_clients (
	client_id TEXT PRIMARY KEY,
	label TEXT NOT NULL,
	user_agent TEXT NOT NULL DEFAULT '',
	status TEXT NOT NULL,
	approval_code TEXT NOT NULL,
	token_hash TEXT NOT NULL DEFAULT '',
	created_at TEXT NOT NULL,
	approved_at TEXT,
	last_seen_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS archive_targets (
	target_id TEXT PRIMARY KEY,
	name TEXT NOT NULL,
	kind TEXT NOT NULL,
	root_path TEXT NOT NULL,
	sentinel_file TEXT NOT NULL DEFAULT '',
	created_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS sessions (
	session_id TEXT PRIMARY KEY,
	name TEXT NOT NULL,
	dir_name TEXT NOT NULL,
	target_id TEXT NOT NULL,
	status TEXT NOT NULL,
	created_at TEXT NOT NULL,
	started_at TEXT,
	ended_at TEXT,
	stop_requested_at TEXT
);

CREATE TABLE IF NOT EXISTS tracks (
	track_id TEXT PRIMARY KEY,
	session_id TEXT NOT NULL,
	dir_name TEXT NOT NULL,
	device_id TEXT NOT NULL,
	device_name TEXT NOT NULL,
	source_id TEXT NOT NULL,
	source_name TEXT NOT NULL,
	label TEXT NOT NULL,
	recording_status TEXT NOT NULL,
	archive_status TEXT NOT NULL,
	error_code TEXT,
	error_message TEXT,
	command_issued_at TEXT,
	engine_confirmed_at TEXT,
	first_frame_at TEXT,
	first_frame_known INTEGER NOT NULL DEFAULT 0,
	stopped_at TEXT,
	monotonic_duration_ms INTEGER NOT NULL DEFAULT 0,
	expected_segment_count INTEGER,
	final_list_received INTEGER NOT NULL DEFAULT 0,
	FOREIGN KEY(session_id) REFERENCES sessions(session_id)
);

CREATE TABLE IF NOT EXISTS segments (
	session_id TEXT NOT NULL,
	track_id TEXT NOT NULL,
	segment_id TEXT NOT NULL,
	sequence INTEGER NOT NULL,
	ext TEXT NOT NULL,
	relative_path TEXT,
	size_bytes INTEGER NOT NULL,
	sha256 TEXT NOT NULL,
	verified INTEGER NOT NULL DEFAULT 0,
	verified_at TEXT,
	started_at TEXT,
	ended_at TEXT,
	duration_ms INTEGER NOT NULL DEFAULT 0,
	conflict_error TEXT,
	expected_by_final_list INTEGER NOT NULL DEFAULT 0,
	PRIMARY KEY(session_id, track_id, segment_id)
);

CREATE TABLE IF NOT EXISTS uploads (
	upload_id TEXT PRIMARY KEY,
	session_id TEXT NOT NULL,
	track_id TEXT NOT NULL,
	segment_id TEXT NOT NULL,
	sequence INTEGER NOT NULL,
	ext TEXT NOT NULL,
	size_bytes INTEGER NOT NULL,
	sha256 TEXT NOT NULL,
	temp_path TEXT NOT NULL,
	persisted_offset INTEGER NOT NULL DEFAULT 0,
	status TEXT NOT NULL,
	started_at TEXT,
	ended_at TEXT,
	duration_ms INTEGER NOT NULL DEFAULT 0,
	created_at TEXT NOT NULL,
	updated_at TEXT NOT NULL,
	UNIQUE(session_id, track_id, segment_id)
);

CREATE TABLE IF NOT EXISTS markers (
	marker_id TEXT PRIMARY KEY,
	session_id TEXT NOT NULL,
	relative_ms INTEGER NOT NULL,
	created_at TEXT NOT NULL,
	source TEXT NOT NULL,
	track_id TEXT,
	label TEXT NOT NULL,
	note TEXT,
	metadata_json TEXT
);

CREATE TABLE IF NOT EXISTS clock_samples (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	session_id TEXT NOT NULL,
	device_id TEXT NOT NULL,
	ping_id TEXT NOT NULL,
	phase TEXT NOT NULL,
	hub_send_utc TEXT NOT NULL,
	agent_recv_utc TEXT NOT NULL,
	agent_send_utc TEXT NOT NULL,
	hub_recv_utc TEXT NOT NULL,
	agent_recv_mono_ms INTEGER NOT NULL,
	rtt_ms REAL NOT NULL,
	offset_ms REAL NOT NULL
);

CREATE TABLE IF NOT EXISTS anomalies (
	anomaly_id TEXT PRIMARY KEY,
	session_id TEXT,
	device_id TEXT,
	track_id TEXT,
	source_id TEXT,
	code TEXT NOT NULL,
	severity TEXT NOT NULL,
	message TEXT NOT NULL,
	started_at TEXT NOT NULL,
	ended_at TEXT,
	details_json TEXT
);
`
	_, err := s.db.Exec(schema)
	return err
}

func (s *Store) GetOrCreateHubID() (string, error) {
	var id string
	err := s.db.QueryRow(`SELECT value FROM hub_meta WHERE key = 'hub_id'`).Scan(&id)
	if err == nil && id != "" {
		return id, nil
	}
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", err
	}
	id = protocol.NewID("hub")
	_, err = s.db.Exec(`INSERT OR REPLACE INTO hub_meta(key, value) VALUES('hub_id', ?)`, id)
	return id, err
}

// Pairing codes

type PairingCode struct {
	Code      string `json:"code"`
	ExpiresAt string `json:"expiresAtUtc"`
	Used      bool   `json:"used"`
	CreatedAt string `json:"createdAtUtc"`
}

func (s *Store) CreatePairingCode(code string, ttl time.Duration) (*PairingCode, error) {
	now := time.Now().UTC()
	pc := &PairingCode{
		Code:      code,
		ExpiresAt: now.Add(ttl).Format("2006-01-02T15:04:05.000Z"),
		Used:      false,
		CreatedAt: now.Format("2006-01-02T15:04:05.000Z"),
	}
	_, err := s.db.Exec(`INSERT OR REPLACE INTO pairing_codes(code, expires_at, used, created_at) VALUES(?, ?, 0, ?)`,
		pc.Code, pc.ExpiresAt, pc.CreatedAt)
	return pc, err
}

func (s *Store) ValidateAndConsumePairingCode(code string) (bool, error) {
	var expiresAt string
	var used int
	err := s.db.QueryRow(`SELECT expires_at, used FROM pairing_codes WHERE code = ?`, code).Scan(&expiresAt, &used)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if used != 0 {
		return false, nil
	}
	exp, err := protocol.ParseUTC(expiresAt)
	if err != nil || time.Now().UTC().After(exp) {
		return false, nil
	}
	_, err = s.db.Exec(`UPDATE pairing_codes SET used = 1 WHERE code = ?`, code)
	return err == nil, err
}

// Devices

type DeviceRecord struct {
	DeviceID         string                `json:"deviceId"`
	DisplayName      string                `json:"displayName"`
	OS               string                `json:"os"`
	AgentVersion     string                `json:"agentVersion"`
	TokenHash        string                `json:"-"`
	EngineKind       string                `json:"engineKind"`
	ConcurrencyLimit int                   `json:"engineConcurrencyLimit"`
	Sources          []protocol.SourceInfo `json:"sources"`
	AllowUpload      bool                  `json:"allowUpload"`
	AllowedTargetIDs []string              `json:"allowedTargetIds"`
	PairedAt         string                `json:"pairedAtUtc"`
	LastSeenAt       string                `json:"lastSeenAtUtc"`
	Revoked          bool                  `json:"revoked"`
}

func (s *Store) UpsertPairedDevice(d *DeviceRecord) error {
	srcJSON, _ := json.Marshal(d.Sources)
	if d.Sources == nil {
		srcJSON = []byte("[]")
	}
	tgtJSON, _ := json.Marshal(d.AllowedTargetIDs)
	if d.AllowedTargetIDs == nil {
		tgtJSON = []byte(`["*"]`)
	}
	_, err := s.db.Exec(`
		INSERT INTO devices(device_id, display_name, os, agent_version, token_hash, engine_kind, concurrency_limit, sources_json, allow_upload, allowed_target_ids_json, paired_at, last_seen_at, revoked)
		VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 0)
		ON CONFLICT(device_id) DO UPDATE SET
			display_name = excluded.display_name,
			os = excluded.os,
			agent_version = excluded.agent_version,
			token_hash = excluded.token_hash,
			engine_kind = excluded.engine_kind,
			concurrency_limit = excluded.concurrency_limit,
			sources_json = excluded.sources_json,
			allow_upload = excluded.allow_upload,
			allowed_target_ids_json = excluded.allowed_target_ids_json,
			last_seen_at = excluded.last_seen_at,
			revoked = 0
	`, d.DeviceID, d.DisplayName, d.OS, d.AgentVersion, d.TokenHash, d.EngineKind, d.ConcurrencyLimit, string(srcJSON), boolToInt(d.AllowUpload), string(tgtJSON), d.PairedAt, d.LastSeenAt)
	return err
}

func (s *Store) UpdateDeviceRuntime(deviceID, displayName, osName, agentVersion, engineKind string, concurrencyLimit int, sources []protocol.SourceInfo, allowUpload bool, allowedTargetIDs []string) error {
	srcJSON, _ := json.Marshal(sources)
	if sources == nil {
		srcJSON = []byte("[]")
	}
	tgtJSON, _ := json.Marshal(allowedTargetIDs)
	if allowedTargetIDs == nil {
		tgtJSON = []byte("[]")
	}
	_, err := s.db.Exec(`
		UPDATE devices SET
			display_name = CASE WHEN display_name = '' THEN ? ELSE display_name END,
			os = CASE WHEN ? != '' THEN ? ELSE os END,
			agent_version = CASE WHEN ? != '' THEN ? ELSE agent_version END,
			engine_kind = CASE WHEN ? != '' THEN ? ELSE engine_kind END,
			concurrency_limit = CASE WHEN ? > 0 THEN ? ELSE concurrency_limit END,
			sources_json = ?,
			allow_upload = ?,
			allowed_target_ids_json = ?,
			last_seen_at = ?
		WHERE device_id = ?
	`, displayName, osName, osName, agentVersion, agentVersion, engineKind, engineKind, concurrencyLimit, concurrencyLimit, string(srcJSON), boolToInt(allowUpload), string(tgtJSON), protocol.NowUTC(), deviceID)
	return err
}

func (s *Store) RenameDevice(deviceID, displayName string) error {
	_, err := s.db.Exec(`UPDATE devices SET display_name = ? WHERE device_id = ?`, displayName, deviceID)
	return err
}

func (s *Store) RevokeDevice(deviceID string) error {
	_, err := s.db.Exec(`UPDATE devices SET revoked = 1 WHERE device_id = ?`, deviceID)
	return err
}

func (s *Store) AuthenticateDevice(deviceID, token string) (*DeviceRecord, error) {
	d, err := s.GetDevice(deviceID)
	if err != nil || d == nil {
		return nil, err
	}
	if d.Revoked || d.TokenHash != HashToken(token) {
		return nil, nil
	}
	return d, nil
}

func (s *Store) GetDevice(deviceID string) (*DeviceRecord, error) {
	row := s.db.QueryRow(`SELECT device_id, display_name, os, agent_version, token_hash, engine_kind, concurrency_limit, sources_json, allow_upload, allowed_target_ids_json, paired_at, last_seen_at, revoked FROM devices WHERE device_id = ?`, deviceID)
	return scanDevice(row)
}

func (s *Store) ListDevices() ([]*DeviceRecord, error) {
	rows, err := s.db.Query(`SELECT device_id, display_name, os, agent_version, token_hash, engine_kind, concurrency_limit, sources_json, allow_upload, allowed_target_ids_json, paired_at, last_seen_at, revoked FROM devices WHERE revoked = 0 ORDER BY paired_at ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*DeviceRecord
	for rows.Next() {
		d, err := scanDevice(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

type scanner interface {
	Scan(dest ...any) error
}

func scanDevice(sc scanner) (*DeviceRecord, error) {
	var d DeviceRecord
	var srcJSON, tgtJSON string
	var allowUpload, revoked int
	err := sc.Scan(&d.DeviceID, &d.DisplayName, &d.OS, &d.AgentVersion, &d.TokenHash, &d.EngineKind, &d.ConcurrencyLimit, &srcJSON, &allowUpload, &tgtJSON, &d.PairedAt, &d.LastSeenAt, &revoked)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	_ = json.Unmarshal([]byte(srcJSON), &d.Sources)
	if d.Sources == nil {
		d.Sources = []protocol.SourceInfo{}
	}
	_ = json.Unmarshal([]byte(tgtJSON), &d.AllowedTargetIDs)
	if d.AllowedTargetIDs == nil {
		d.AllowedTargetIDs = []string{}
	}
	d.AllowUpload = allowUpload != 0
	d.Revoked = revoked != 0
	return &d, nil
}

// Console clients (mobile/remote browser authorization)

type ConsoleClient struct {
	ClientID     string  `json:"clientId"`
	Label        string  `json:"label"`
	UserAgent    string  `json:"userAgent"`
	Status       string  `json:"status"` // pending | approved | revoked
	ApprovalCode string  `json:"approvalCode"`
	TokenHash    string  `json:"-"`
	CreatedAt    string  `json:"createdAtUtc"`
	ApprovedAt   *string `json:"approvedAtUtc"`
	LastSeenAt   string  `json:"lastSeenAtUtc"`
}

func (s *Store) CreateConsoleClient(c *ConsoleClient) error {
	_, err := s.db.Exec(`
		INSERT INTO console_clients(client_id, label, user_agent, status, approval_code, token_hash, created_at, approved_at, last_seen_at)
		VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?)
	`, c.ClientID, c.Label, c.UserAgent, c.Status, c.ApprovalCode, c.TokenHash, c.CreatedAt, c.ApprovedAt, c.LastSeenAt)
	return err
}

func (s *Store) ApproveConsoleClient(clientID, tokenHash string) error {
	now := protocol.NowUTC()
	_, err := s.db.Exec(`UPDATE console_clients SET status = 'approved', token_hash = ?, approved_at = ?, last_seen_at = ? WHERE client_id = ? AND status != 'revoked'`, tokenHash, now, now, clientID)
	return err
}

func (s *Store) RevokeConsoleClient(clientID string) error {
	_, err := s.db.Exec(`UPDATE console_clients SET status = 'revoked', token_hash = '' WHERE client_id = ?`, clientID)
	return err
}

func (s *Store) GetConsoleClient(clientID string) (*ConsoleClient, error) {
	var c ConsoleClient
	var approvedAt sql.NullString
	err := s.db.QueryRow(`SELECT client_id, label, user_agent, status, approval_code, token_hash, created_at, approved_at, last_seen_at FROM console_clients WHERE client_id = ?`, clientID).
		Scan(&c.ClientID, &c.Label, &c.UserAgent, &c.Status, &c.ApprovalCode, &c.TokenHash, &c.CreatedAt, &approvedAt, &c.LastSeenAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if approvedAt.Valid {
		c.ApprovedAt = &approvedAt.String
	}
	return &c, nil
}

func (s *Store) AuthenticateConsoleToken(token string) (*ConsoleClient, error) {
	if token == "" {
		return nil, nil
	}
	hash := HashToken(token)
	var c ConsoleClient
	var approvedAt sql.NullString
	err := s.db.QueryRow(`SELECT client_id, label, user_agent, status, approval_code, token_hash, created_at, approved_at, last_seen_at FROM console_clients WHERE token_hash = ? AND status = 'approved'`, hash).
		Scan(&c.ClientID, &c.Label, &c.UserAgent, &c.Status, &c.ApprovalCode, &c.TokenHash, &c.CreatedAt, &approvedAt, &c.LastSeenAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if approvedAt.Valid {
		c.ApprovedAt = &approvedAt.String
	}
	_, _ = s.db.Exec(`UPDATE console_clients SET last_seen_at = ? WHERE client_id = ?`, protocol.NowUTC(), c.ClientID)
	return &c, nil
}

func (s *Store) ListConsoleClients() ([]*ConsoleClient, error) {
	rows, err := s.db.Query(`SELECT client_id, label, user_agent, status, approval_code, token_hash, created_at, approved_at, last_seen_at FROM console_clients ORDER BY created_at DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*ConsoleClient
	for rows.Next() {
		var c ConsoleClient
		var approvedAt sql.NullString
		if err := rows.Scan(&c.ClientID, &c.Label, &c.UserAgent, &c.Status, &c.ApprovalCode, &c.TokenHash, &c.CreatedAt, &approvedAt, &c.LastSeenAt); err != nil {
			return nil, err
		}
		if approvedAt.Valid {
			c.ApprovedAt = &approvedAt.String
		}
		out = append(out, &c)
	}
	return out, rows.Err()
}

// Archive Targets

type ArchiveTarget struct {
	TargetID     string `json:"targetId"`
	Name         string `json:"name"`
	Kind         string `json:"kind"` // local | nas
	RootPath     string `json:"rootPath"`
	SentinelFile string `json:"sentinelFile"`
	CreatedAt    string `json:"createdAtUtc"`
}

func (s *Store) UpsertArchiveTarget(t *ArchiveTarget) error {
	if t.CreatedAt == "" {
		t.CreatedAt = protocol.NowUTC()
	}
	_, err := s.db.Exec(`
		INSERT INTO archive_targets(target_id, name, kind, root_path, sentinel_file, created_at)
		VALUES(?, ?, ?, ?, ?, ?)
		ON CONFLICT(target_id) DO UPDATE SET
			name = excluded.name,
			kind = excluded.kind,
			root_path = excluded.root_path,
			sentinel_file = excluded.sentinel_file
	`, t.TargetID, t.Name, t.Kind, t.RootPath, t.SentinelFile, t.CreatedAt)
	return err
}

func (s *Store) DeleteArchiveTarget(targetID string) error {
	_, err := s.db.Exec(`DELETE FROM archive_targets WHERE target_id = ?`, targetID)
	return err
}

func (s *Store) GetArchiveTarget(targetID string) (*ArchiveTarget, error) {
	var t ArchiveTarget
	err := s.db.QueryRow(`SELECT target_id, name, kind, root_path, sentinel_file, created_at FROM archive_targets WHERE target_id = ?`, targetID).
		Scan(&t.TargetID, &t.Name, &t.Kind, &t.RootPath, &t.SentinelFile, &t.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return &t, err
}

func (s *Store) ListArchiveTargets() ([]*ArchiveTarget, error) {
	rows, err := s.db.Query(`SELECT target_id, name, kind, root_path, sentinel_file, created_at FROM archive_targets ORDER BY created_at ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*ArchiveTarget
	for rows.Next() {
		var t ArchiveTarget
		if err := rows.Scan(&t.TargetID, &t.Name, &t.Kind, &t.RootPath, &t.SentinelFile, &t.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, &t)
	}
	return out, rows.Err()
}

// Sessions & Tracks

type SessionRecord struct {
	SessionID       string  `json:"sessionId"`
	Name            string  `json:"name"`
	DirName         string  `json:"dirName"`
	TargetID        string  `json:"targetId"`
	Status          string  `json:"status"`
	CreatedAt       string  `json:"createdAtUtc"`
	StartedAt       *string `json:"startedAtUtc"`
	EndedAt         *string `json:"endedAtUtc"`
	StopRequestedAt *string `json:"stopRequestedAtUtc"`
}

type TrackRecord struct {
	TrackID              string  `json:"trackId"`
	SessionID            string  `json:"sessionId"`
	DirName              string  `json:"dirName"`
	DeviceID             string  `json:"deviceId"`
	DeviceName           string  `json:"deviceName"`
	SourceID             string  `json:"sourceId"`
	SourceName           string  `json:"sourceName"`
	Label                string  `json:"label"`
	RecordingStatus      string  `json:"recordingStatus"`
	ArchiveStatus        string  `json:"archiveStatus"`
	ErrorCode            *string `json:"errorCode"`
	ErrorMessage         *string `json:"errorMessage"`
	CommandIssuedAt      *string `json:"commandIssuedAtUtc"`
	EngineConfirmedAt    *string `json:"engineConfirmedAtUtc"`
	FirstFrameAt         *string `json:"firstFrameAtUtc"`
	FirstFrameKnown      bool    `json:"firstFrameKnown"`
	StoppedAt            *string `json:"stoppedAtUtc"`
	MonotonicDurationMs  int64   `json:"monotonicDurationMs"`
	ExpectedSegmentCount *int    `json:"expectedSegmentCount"`
	FinalListReceived    bool    `json:"finalListReceived"`
}

func (s *Store) CreateSession(sess *SessionRecord, tracks []*TrackRecord) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	_, err = tx.Exec(`INSERT INTO sessions(session_id, name, dir_name, target_id, status, created_at, started_at, ended_at, stop_requested_at) VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		sess.SessionID, sess.Name, sess.DirName, sess.TargetID, sess.Status, sess.CreatedAt, sess.StartedAt, sess.EndedAt, sess.StopRequestedAt)
	if err != nil {
		return err
	}
	for _, tr := range tracks {
		_, err = tx.Exec(`
			INSERT INTO tracks(track_id, session_id, dir_name, device_id, device_name, source_id, source_name, label, recording_status, archive_status, error_code, error_message, command_issued_at, engine_confirmed_at, first_frame_at, first_frame_known, stopped_at, monotonic_duration_ms, expected_segment_count, final_list_received)
			VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		`, tr.TrackID, tr.SessionID, tr.DirName, tr.DeviceID, tr.DeviceName, tr.SourceID, tr.SourceName, tr.Label, tr.RecordingStatus, tr.ArchiveStatus, tr.ErrorCode, tr.ErrorMessage, tr.CommandIssuedAt, tr.EngineConfirmedAt, tr.FirstFrameAt, boolToInt(tr.FirstFrameKnown), tr.StoppedAt, tr.MonotonicDurationMs, tr.ExpectedSegmentCount, boolToInt(tr.FinalListReceived))
		if err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *Store) UpdateSessionStatus(sessionID, status string, startedAt, endedAt, stopRequestedAt *string) error {
	_, err := s.db.Exec(`
		UPDATE sessions SET
			status = ?,
			started_at = COALESCE(?, started_at),
			ended_at = COALESCE(?, ended_at),
			stop_requested_at = COALESCE(?, stop_requested_at)
		WHERE session_id = ?
	`, status, startedAt, endedAt, stopRequestedAt, sessionID)
	return err
}

func (s *Store) GetSession(sessionID string) (*SessionRecord, error) {
	row := s.db.QueryRow(`SELECT session_id, name, dir_name, target_id, status, created_at, started_at, ended_at, stop_requested_at FROM sessions WHERE session_id = ?`, sessionID)
	return scanSession(row)
}

func (s *Store) ListSessions() ([]*SessionRecord, error) {
	rows, err := s.db.Query(`SELECT session_id, name, dir_name, target_id, status, created_at, started_at, ended_at, stop_requested_at FROM sessions ORDER BY created_at DESC LIMIT 100`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*SessionRecord
	for rows.Next() {
		sess, err := scanSession(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, sess)
	}
	return out, rows.Err()
}

func scanSession(sc scanner) (*SessionRecord, error) {
	var r SessionRecord
	var started, ended, stopReq sql.NullString
	err := sc.Scan(&r.SessionID, &r.Name, &r.DirName, &r.TargetID, &r.Status, &r.CreatedAt, &started, &ended, &stopReq)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if started.Valid {
		r.StartedAt = &started.String
	}
	if ended.Valid {
		r.EndedAt = &ended.String
	}
	if stopReq.Valid {
		r.StopRequestedAt = &stopReq.String
	}
	return &r, nil
}

func (s *Store) ListSessionTracks(sessionID string) ([]*TrackRecord, error) {
	rows, err := s.db.Query(`
		SELECT track_id, session_id, dir_name, device_id, device_name, source_id, source_name, label, recording_status, archive_status, error_code, error_message, command_issued_at, engine_confirmed_at, first_frame_at, first_frame_known, stopped_at, monotonic_duration_ms, expected_segment_count, final_list_received
		FROM tracks WHERE session_id = ? ORDER BY dir_name ASC
	`, sessionID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*TrackRecord
	for rows.Next() {
		tr, err := scanTrack(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, tr)
	}
	return out, rows.Err()
}

func (s *Store) GetTrack(trackID string) (*TrackRecord, error) {
	row := s.db.QueryRow(`
		SELECT track_id, session_id, dir_name, device_id, device_name, source_id, source_name, label, recording_status, archive_status, error_code, error_message, command_issued_at, engine_confirmed_at, first_frame_at, first_frame_known, stopped_at, monotonic_duration_ms, expected_segment_count, final_list_received
		FROM tracks WHERE track_id = ?
	`, trackID)
	return scanTrack(row)
}

func (s *Store) UpdateTrack(tr *TrackRecord) error {
	_, err := s.db.Exec(`
		UPDATE tracks SET
			recording_status = ?,
			archive_status = ?,
			error_code = ?,
			error_message = ?,
			command_issued_at = ?,
			engine_confirmed_at = ?,
			first_frame_at = ?,
			first_frame_known = ?,
			stopped_at = ?,
			monotonic_duration_ms = ?,
			expected_segment_count = ?,
			final_list_received = ?
		WHERE track_id = ?
	`, tr.RecordingStatus, tr.ArchiveStatus, tr.ErrorCode, tr.ErrorMessage, tr.CommandIssuedAt, tr.EngineConfirmedAt, tr.FirstFrameAt, boolToInt(tr.FirstFrameKnown), tr.StoppedAt, tr.MonotonicDurationMs, tr.ExpectedSegmentCount, boolToInt(tr.FinalListReceived), tr.TrackID)
	return err
}

func scanTrack(sc scanner) (*TrackRecord, error) {
	var t TrackRecord
	var errCode, errMsg, cmdIssued, engConf, ffAt, stopped sql.NullString
	var expCnt sql.NullInt64
	var ffKnown, finalRecv int
	err := sc.Scan(&t.TrackID, &t.SessionID, &t.DirName, &t.DeviceID, &t.DeviceName, &t.SourceID, &t.SourceName, &t.Label, &t.RecordingStatus, &t.ArchiveStatus, &errCode, &errMsg, &cmdIssued, &engConf, &ffAt, &ffKnown, &stopped, &t.MonotonicDurationMs, &expCnt, &finalRecv)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if errCode.Valid {
		t.ErrorCode = &errCode.String
	}
	if errMsg.Valid {
		t.ErrorMessage = &errMsg.String
	}
	if cmdIssued.Valid {
		t.CommandIssuedAt = &cmdIssued.String
	}
	if engConf.Valid {
		t.EngineConfirmedAt = &engConf.String
	}
	if ffAt.Valid {
		t.FirstFrameAt = &ffAt.String
	}
	if stopped.Valid {
		t.StoppedAt = &stopped.String
	}
	if expCnt.Valid {
		v := int(expCnt.Int64)
		t.ExpectedSegmentCount = &v
	}
	t.FirstFrameKnown = ffKnown != 0
	t.FinalListReceived = finalRecv != 0
	return &t, nil
}

// Segments

type SegmentRecord struct {
	SessionID           string  `json:"sessionId"`
	TrackID             string  `json:"trackId"`
	SegmentID           string  `json:"segmentId"`
	Sequence            int     `json:"sequence"`
	Ext                 string  `json:"ext"`
	RelativePath        *string `json:"relativePath"`
	SizeBytes           int64   `json:"sizeBytes"`
	SHA256              string  `json:"sha256"`
	Verified            bool    `json:"verified"`
	VerifiedAt          *string `json:"verifiedAtUtc"`
	StartedAt           *string `json:"startedAtUtc"`
	EndedAt             *string `json:"endedAtUtc"`
	DurationMs          int64   `json:"durationMs"`
	ConflictError       *string `json:"conflictError"`
	ExpectedByFinalList bool    `json:"expectedByFinalList"`
}

func (s *Store) UpsertSegmentMetadata(seg *SegmentRecord) error {
	_, err := s.db.Exec(`
		INSERT INTO segments(session_id, track_id, segment_id, sequence, ext, relative_path, size_bytes, sha256, verified, verified_at, started_at, ended_at, duration_ms, conflict_error, expected_by_final_list)
		VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(session_id, track_id, segment_id) DO UPDATE SET
			sequence = excluded.sequence,
			ext = CASE WHEN excluded.ext != '' THEN excluded.ext ELSE segments.ext END,
			started_at = COALESCE(excluded.started_at, segments.started_at),
			ended_at = COALESCE(excluded.ended_at, segments.ended_at),
			duration_ms = CASE WHEN excluded.duration_ms > 0 THEN excluded.duration_ms ELSE segments.duration_ms END,
			expected_by_final_list = CASE WHEN excluded.expected_by_final_list = 1 THEN 1 ELSE segments.expected_by_final_list END
	`, seg.SessionID, seg.TrackID, seg.SegmentID, seg.Sequence, seg.Ext, seg.RelativePath, seg.SizeBytes, seg.SHA256, boolToInt(seg.Verified), seg.VerifiedAt, seg.StartedAt, seg.EndedAt, seg.DurationMs, seg.ConflictError, boolToInt(seg.ExpectedByFinalList))
	return err
}

func (s *Store) MarkSegmentVerified(sessionID, trackID, segmentID, relPath string) error {
	now := protocol.NowUTC()
	_, err := s.db.Exec(`UPDATE segments SET verified = 1, verified_at = ?, relative_path = ?, conflict_error = NULL WHERE session_id = ? AND track_id = ? AND segment_id = ?`,
		now, relPath, sessionID, trackID, segmentID)
	return err
}

func (s *Store) MarkSegmentConflict(sessionID, trackID, segmentID, conflictErr string) error {
	_, err := s.db.Exec(`UPDATE segments SET conflict_error = ? WHERE session_id = ? AND track_id = ? AND segment_id = ?`,
		conflictErr, sessionID, trackID, segmentID)
	return err
}

func (s *Store) GetSegment(sessionID, trackID, segmentID string) (*SegmentRecord, error) {
	row := s.db.QueryRow(`SELECT session_id, track_id, segment_id, sequence, ext, relative_path, size_bytes, sha256, verified, verified_at, started_at, ended_at, duration_ms, conflict_error, expected_by_final_list FROM segments WHERE session_id = ? AND track_id = ? AND segment_id = ?`, sessionID, trackID, segmentID)
	return scanSegment(row)
}

func (s *Store) ListTrackSegments(sessionID, trackID string) ([]*SegmentRecord, error) {
	rows, err := s.db.Query(`SELECT session_id, track_id, segment_id, sequence, ext, relative_path, size_bytes, sha256, verified, verified_at, started_at, ended_at, duration_ms, conflict_error, expected_by_final_list FROM segments WHERE session_id = ? AND track_id = ? ORDER BY sequence ASC, segment_id ASC`, sessionID, trackID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*SegmentRecord
	for rows.Next() {
		seg, err := scanSegment(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, seg)
	}
	return out, rows.Err()
}

func scanSegment(sc scanner) (*SegmentRecord, error) {
	var seg SegmentRecord
	var relPath, verAt, stAt, enAt, confErr sql.NullString
	var verified, expFinal int
	err := sc.Scan(&seg.SessionID, &seg.TrackID, &seg.SegmentID, &seg.Sequence, &seg.Ext, &relPath, &seg.SizeBytes, &seg.SHA256, &verified, &verAt, &stAt, &enAt, &seg.DurationMs, &confErr, &expFinal)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if relPath.Valid {
		seg.RelativePath = &relPath.String
	}
	if verAt.Valid {
		seg.VerifiedAt = &verAt.String
	}
	if stAt.Valid {
		seg.StartedAt = &stAt.String
	}
	if enAt.Valid {
		seg.EndedAt = &enAt.String
	}
	if confErr.Valid {
		seg.ConflictError = &confErr.String
	}
	seg.Verified = verified != 0
	seg.ExpectedByFinalList = expFinal != 0
	return &seg, nil
}

// Uploads

type UploadRecord struct {
	UploadID        string
	SessionID       string
	TrackID         string
	SegmentID       string
	Sequence        int
	Ext             string
	SizeBytes       int64
	SHA256          string
	TempPath        string
	PersistedOffset int64
	Status          string
	StartedAt       *string
	EndedAt         *string
	DurationMs      int64
	CreatedAt       string
	UpdatedAt       string
}

func (s *Store) GetUploadBySegment(sessionID, trackID, segmentID string) (*UploadRecord, error) {
	row := s.db.QueryRow(`SELECT upload_id, session_id, track_id, segment_id, sequence, ext, size_bytes, sha256, temp_path, persisted_offset, status, started_at, ended_at, duration_ms, created_at, updated_at FROM uploads WHERE session_id = ? AND track_id = ? AND segment_id = ?`, sessionID, trackID, segmentID)
	return scanUpload(row)
}

func (s *Store) GetUpload(uploadID string) (*UploadRecord, error) {
	row := s.db.QueryRow(`SELECT upload_id, session_id, track_id, segment_id, sequence, ext, size_bytes, sha256, temp_path, persisted_offset, status, started_at, ended_at, duration_ms, created_at, updated_at FROM uploads WHERE upload_id = ?`, uploadID)
	return scanUpload(row)
}

func (s *Store) CreateUpload(u *UploadRecord) error {
	_, err := s.db.Exec(`
		INSERT INTO uploads(upload_id, session_id, track_id, segment_id, sequence, ext, size_bytes, sha256, temp_path, persisted_offset, status, started_at, ended_at, duration_ms, created_at, updated_at)
		VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`, u.UploadID, u.SessionID, u.TrackID, u.SegmentID, u.Sequence, u.Ext, u.SizeBytes, u.SHA256, u.TempPath, u.PersistedOffset, u.Status, u.StartedAt, u.EndedAt, u.DurationMs, u.CreatedAt, u.UpdatedAt)
	return err
}

func (s *Store) UpdateUploadProgress(uploadID string, offset int64, status string) error {
	_, err := s.db.Exec(`UPDATE uploads SET persisted_offset = ?, status = ?, updated_at = ? WHERE upload_id = ?`, offset, status, protocol.NowUTC(), uploadID)
	return err
}

func scanUpload(sc scanner) (*UploadRecord, error) {
	var u UploadRecord
	var st, en sql.NullString
	err := sc.Scan(&u.UploadID, &u.SessionID, &u.TrackID, &u.SegmentID, &u.Sequence, &u.Ext, &u.SizeBytes, &u.SHA256, &u.TempPath, &u.PersistedOffset, &u.Status, &st, &en, &u.DurationMs, &u.CreatedAt, &u.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if st.Valid {
		u.StartedAt = &st.String
	}
	if en.Valid {
		u.EndedAt = &en.String
	}
	return &u, nil
}

// Markers

func (s *Store) InsertMarker(sessionID string, m *protocol.MarkerRecord) error {
	var metaStr sql.NullString
	if m.Metadata != nil {
		b, _ := json.Marshal(m.Metadata)
		metaStr = sql.NullString{String: string(b), Valid: true}
	}
	_, err := s.db.Exec(`INSERT INTO markers(marker_id, session_id, relative_ms, created_at, source, track_id, label, note, metadata_json) VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		m.MarkerID, sessionID, m.RelativeMs, m.CreatedAtUTC, m.Source, m.TrackID, m.Label, m.Note, metaStr)
	return err
}

func (s *Store) ListMarkers(sessionID string) ([]protocol.MarkerRecord, error) {
	rows, err := s.db.Query(`SELECT marker_id, relative_ms, created_at, source, track_id, label, note, metadata_json FROM markers WHERE session_id = ? ORDER BY relative_ms ASC, created_at ASC`, sessionID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []protocol.MarkerRecord{}
	for rows.Next() {
		var m protocol.MarkerRecord
		var trackID, note, metaJSON sql.NullString
		if err := rows.Scan(&m.MarkerID, &m.RelativeMs, &m.CreatedAtUTC, &m.Source, &trackID, &m.Label, &note, &metaJSON); err != nil {
			return nil, err
		}
		if trackID.Valid {
			m.TrackID = &trackID.String
		}
		if note.Valid {
			m.Note = &note.String
		}
		if metaJSON.Valid && metaJSON.String != "" {
			var mp map[string]any
			if json.Unmarshal([]byte(metaJSON.String), &mp) == nil {
				m.Metadata = mp
			}
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// Clock samples

func (s *Store) InsertClockSample(sessionID, deviceID string, sample protocol.ClockSyncSample) error {
	_, err := s.db.Exec(`
		INSERT INTO clock_samples(session_id, device_id, ping_id, phase, hub_send_utc, agent_recv_utc, agent_send_utc, hub_recv_utc, agent_recv_mono_ms, rtt_ms, offset_ms)
		VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`, sessionID, deviceID, sample.PingID, sample.Phase, sample.HubSendUTC, sample.AgentRecvUTC, sample.AgentSendUTC, sample.HubRecvUTC, sample.AgentRecvMonoMs, sample.RTTMs, sample.OffsetMs)
	return err
}

func (s *Store) ListClockSamples(sessionID string) (map[string][]protocol.ClockSyncSample, error) {
	rows, err := s.db.Query(`
		SELECT device_id, ping_id, phase, hub_send_utc, agent_recv_utc, agent_send_utc, hub_recv_utc, agent_recv_mono_ms, rtt_ms, offset_ms
		FROM clock_samples WHERE session_id = ? ORDER BY id ASC
	`, sessionID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	res := map[string][]protocol.ClockSyncSample{}
	for rows.Next() {
		var devID string
		var cs protocol.ClockSyncSample
		if err := rows.Scan(&devID, &cs.PingID, &cs.Phase, &cs.HubSendUTC, &cs.AgentRecvUTC, &cs.AgentSendUTC, &cs.HubRecvUTC, &cs.AgentRecvMonoMs, &cs.RTTMs, &cs.OffsetMs); err != nil {
			return nil, err
		}
		res[devID] = append(res[devID], cs)
	}
	return res, rows.Err()
}

// Anomalies

func (s *Store) InsertAnomaly(sessionID *string, a *protocol.ManifestAnomaly) error {
	if a.AnomalyID == "" {
		a.AnomalyID = protocol.NewID("anom")
	}
	var detStr sql.NullString
	if a.Details != nil {
		b, _ := json.Marshal(a.Details)
		detStr = sql.NullString{String: string(b), Valid: true}
	}
	_, err := s.db.Exec(`
		INSERT INTO anomalies(anomaly_id, session_id, device_id, track_id, source_id, code, severity, message, started_at, ended_at, details_json)
		VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`, a.AnomalyID, sessionID, a.DeviceID, a.TrackID, a.SourceID, a.Code, a.Severity, a.Message, a.StartedAtUTC, a.EndedAtUTC, detStr)
	return err
}

func (s *Store) CloseOpenAnomalies(sessionID, deviceID, code, endedAt string) error {
	_, err := s.db.Exec(`UPDATE anomalies SET ended_at = ? WHERE session_id = ? AND device_id = ? AND code = ? AND ended_at IS NULL`, endedAt, sessionID, deviceID, code)
	return err
}

func (s *Store) ListSessionAnomalies(sessionID string) ([]protocol.ManifestAnomaly, error) {
	rows, err := s.db.Query(`SELECT anomaly_id, device_id, track_id, source_id, code, severity, message, started_at, ended_at, details_json FROM anomalies WHERE session_id = ? ORDER BY started_at ASC`, sessionID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []protocol.ManifestAnomaly{}
	for rows.Next() {
		var a protocol.ManifestAnomaly
		var devID, trackID, srcID, ended, detJSON sql.NullString
		if err := rows.Scan(&a.AnomalyID, &devID, &trackID, &srcID, &a.Code, &a.Severity, &a.Message, &a.StartedAtUTC, &ended, &detJSON); err != nil {
			return nil, err
		}
		if devID.Valid {
			a.DeviceID = &devID.String
		}
		if trackID.Valid {
			a.TrackID = &trackID.String
		}
		if srcID.Valid {
			a.SourceID = &srcID.String
		}
		if ended.Valid {
			a.EndedAtUTC = &ended.String
		}
		if detJSON.Valid && detJSON.String != "" {
			var mp map[string]any
			if json.Unmarshal([]byte(detJSON.String), &mp) == nil {
				a.Details = mp
			}
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}
