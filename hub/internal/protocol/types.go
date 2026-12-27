package protocol

import (
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

const (
	ProtocolMajor = 1
	ProtocolMinor = 0
	SchemaVersion = "1.0"
)

const (
	TypeAgentHello            = "agent.hello"
	TypeHubHelloAck           = "hub.hello_ack"
	TypeAgentStateReport      = "agent.state_report"
	TypeHubCommand            = "hub.command"
	TypeAgentCommandAck       = "agent.command_ack"
	TypeAgentTrackEvent       = "agent.track_event"
	TypeAgentSegmentReady     = "agent.segment_ready"
	TypeAgentSegmentFinalList = "agent.segment_final_list"
	TypeAgentAnomaly          = "agent.anomaly"
	TypeHubPreviewControl     = "hub.preview_control"
	TypeHubClockPing          = "hub.clock_ping"
	TypeAgentClockPong        = "agent.clock_pong"
	TypeHubTargetsSync        = "hub.targets_sync"
	TypeHubError              = "hub.error"
)

func NowUTC() string {
	return time.Now().UTC().Format("2006-01-02T15:04:05.000Z")
}

func ParseUTC(s string) (time.Time, error) {
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		return time.Time{}, err
	}
	return t.UTC(), nil
}

func NewID(prefix string) string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return fmt.Sprintf("%s_%s", prefix, hex.EncodeToString(b[:]))
}

type Envelope struct {
	ProtocolMajor int             `json:"protocolMajor"`
	ProtocolMinor int             `json:"protocolMinor"`
	Type          string          `json:"type"`
	MessageID     string          `json:"messageId"`
	SentAtUTC     string          `json:"sentAtUtc"`
	Payload       json.RawMessage `json:"payload"`
}

func NewEnvelope(msgType string, payload any) (*Envelope, error) {
	raw, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	return &Envelope{
		ProtocolMajor: ProtocolMajor,
		ProtocolMinor: ProtocolMinor,
		Type:          msgType,
		MessageID:     NewID("msg"),
		SentAtUTC:     NowUTC(),
		Payload:       raw,
	}, nil
}

type SourceInfo struct {
	SourceID        string   `json:"sourceId"`
	Name            string   `json:"name"`
	Kind            string   `json:"kind"`
	AllowPreview    bool     `json:"allowPreview"`
	AllowRecord     bool     `json:"allowRecord"`
	IndependentStop bool     `json:"independentStop"`
	ConflictGroup   *string  `json:"conflictGroup"`
	Capabilities    []string `json:"capabilities"`
	SnapshotHash    *string  `json:"snapshotHash,omitempty"`
}

type ActiveTrackSnapshot struct {
	TrackID            string  `json:"trackId"`
	SourceID           string  `json:"sourceId"`
	Status             string  `json:"status"`
	StartedAtUTC       *string `json:"startedAtUtc"`
	MonotonicElapsedMs int64   `json:"monotonicElapsedMs"`
	BytesWritten       int64   `json:"bytesWritten"`
	CurrentSegmentSeq  int     `json:"currentSegmentSeq"`
}

type ActiveRecordingSnapshot struct {
	Ownership string                `json:"ownership"` // none | lumi_dock | external_unknown
	SessionID *string               `json:"sessionId"`
	TargetID  *string               `json:"targetId"`
	Tracks    []ActiveTrackSnapshot `json:"tracks"`
}

type PendingUploadSummary struct {
	SessionID string `json:"sessionId"`
	TrackID   string `json:"trackId"`
	SegmentID string `json:"segmentId"`
	Filename  string `json:"filename"`
	SizeBytes int64  `json:"sizeBytes"`
	SHA256    string `json:"sha256"`
	Status    string `json:"status"`
}

type TargetSummary struct {
	TargetID          string  `json:"targetId"`
	Name              string  `json:"name"`
	Kind              string  `json:"kind"` // local | nas
	Available         bool    `json:"available"`
	UnavailableReason *string `json:"unavailableReason"`
}

type ReconcileAction struct {
	Action    string  `json:"action"` // keep_recording | stop_session | confirm_local_ownership
	SessionID *string `json:"sessionId"`
	Reason    string  `json:"reason"`
}

type AgentHello struct {
	DeviceID               string                  `json:"deviceId"`
	DisplayName            string                  `json:"displayName"`
	OS                     string                  `json:"os"`
	AgentVersion           string                  `json:"agentVersion"`
	SupportedMajorVersions []int                   `json:"supportedMajorVersions"`
	Capabilities           []string                `json:"capabilities"`
	EngineKind             string                  `json:"engineKind"`
	EngineConcurrencyLimit int                     `json:"engineConcurrencyLimit"`
	Sources                []SourceInfo            `json:"sources"`
	AllowUpload            bool                    `json:"allowUpload"`
	AllowedTargetIDs       []string                `json:"allowedTargetIds"`
	ActiveRecording        ActiveRecordingSnapshot `json:"activeRecording"`
	PendingUploads         []PendingUploadSummary  `json:"pendingUploads"`
	UnconfirmedEvents      []json.RawMessage       `json:"unconfirmedEvents"`
}

type HubHelloAck struct {
	Accepted               bool              `json:"accepted"`
	NegotiatedMajor        int               `json:"negotiatedMajor"`
	NegotiatedCapabilities []string          `json:"negotiatedCapabilities"`
	HubVersion             string            `json:"hubVersion"`
	HubID                  string            `json:"hubId"`
	UpgradeHint            *string           `json:"upgradeHint"`
	Targets                []TargetSummary   `json:"targets"`
	ReconcileActions       []ReconcileAction `json:"reconcileActions"`
}

type AgentStateReport struct {
	DeviceID             string                  `json:"deviceId"`
	DisplayName          string                  `json:"displayName"`
	Sources              []SourceInfo            `json:"sources"`
	AllowUpload          bool                    `json:"allowUpload"`
	AllowedTargetIDs     []string                `json:"allowedTargetIds"`
	ActiveRecording      ActiveRecordingSnapshot `json:"activeRecording"`
	LocalDiskFreeBytes   int64                   `json:"localDiskFreeBytes"`
	EngineConnected      bool                    `json:"engineConnected"`
	PreviewActiveSources []string                `json:"previewActiveSources"`
	PendingUploads       []PendingUploadSummary  `json:"pendingUploads,omitempty"`
}

type CommandTrackSpec struct {
	TrackID  string `json:"trackId"`
	SourceID string `json:"sourceId"`
	Label    string `json:"label,omitempty"`
}

type HubCommand struct {
	DurationMs   int64              `json:"durationMs,omitempty"`
	CommandID    string             `json:"commandId"`
	SessionID    string             `json:"sessionId"`
	Kind         string             `json:"kind"` // prepare | start | stop
	IssuedAtUTC  string             `json:"issuedAtUtc"`
	ExpiresAtUTC string             `json:"expiresAtUtc"`
	TargetID     string             `json:"targetId,omitempty"`
	Tracks       []CommandTrackSpec `json:"tracks"`
	Reason       string             `json:"reason,omitempty"`
}

type CommandTrackResult struct {
	TrackID            string  `json:"trackId"`
	SourceID           string  `json:"sourceId"`
	Status             string  `json:"status"` // ready | recording | stopped | failed | rejected
	ErrorCode          *string `json:"errorCode"`
	ErrorMessage       *string `json:"errorMessage"`
	ConflictGroup      *string `json:"conflictGroup"`
	EngineConfirmedUTC *string `json:"engineConfirmedAtUtc"`
	FirstFrameAtUTC    *string `json:"firstFrameAtUtc"`
	FirstFrameKnown    bool    `json:"firstFrameKnown"`
}

type AgentCommandAck struct {
	CommandID    string               `json:"commandId"`
	SessionID    string               `json:"sessionId"`
	Kind         string               `json:"kind"`
	Duplicate    bool                 `json:"duplicate"`
	Expired      bool                 `json:"expired"`
	HandledAtUTC string               `json:"handledAtUtc"`
	MonotonicMs  int64                `json:"monotonicMs"`
	TrackResults []CommandTrackResult `json:"trackResults"`
}

type AgentTrackEvent struct {
	SessionID          string  `json:"sessionId"`
	TrackID            string  `json:"trackId"`
	SourceID           string  `json:"sourceId"`
	Event              string  `json:"event"` // recording_started | recording_stopped | local_stopped | early_stop_error | revoked_stopped | segment_split | unknown_ownership_detected | heartbeat_metrics
	OccurredAtUTC      string  `json:"occurredAtUtc"`
	MonotonicMs        int64   `json:"monotonicMs"`
	MonotonicElapsedMs int64   `json:"monotonicElapsedMs"`
	BytesWritten       int64   `json:"bytesWritten"`
	ErrorCode          *string `json:"errorCode,omitempty"`
	ErrorMessage       *string `json:"errorMessage,omitempty"`
}

type SegmentDescriptor struct {
	SegmentID        string  `json:"segmentId"`
	Sequence         int     `json:"sequence"`
	Filename         string  `json:"filename,omitempty"`
	Ext              string  `json:"ext"`
	SizeBytes        int64   `json:"sizeBytes"`
	SHA256           string  `json:"sha256"`
	StartedAtUTC     *string `json:"startedAtUtc,omitempty"`
	EndedAtUTC       *string `json:"endedAtUtc,omitempty"`
	MonotonicStartMs int64   `json:"monotonicStartMs,omitempty"`
	MonotonicEndMs   int64   `json:"monotonicEndMs,omitempty"`
	DurationMs       int64   `json:"durationMs,omitempty"`
}

type AgentSegmentReady struct {
	SessionID string `json:"sessionId"`
	TrackID   string `json:"trackId"`
	SegmentDescriptor
}

type AgentSegmentFinalList struct {
	SessionID      string              `json:"sessionId"`
	TrackID        string              `json:"trackId"`
	TerminalStatus string              `json:"terminalStatus"` // ended | failed | aborted | revoked
	Reason         *string             `json:"reason"`
	Segments       []SegmentDescriptor `json:"segments"`
}

type AgentAnomaly struct {
	SessionID    *string        `json:"sessionId"`
	TrackID      *string        `json:"trackId"`
	SourceID     *string        `json:"sourceId"`
	Code         string         `json:"code"`
	Severity     string         `json:"severity"` // info | warning | critical
	Message      string         `json:"message"`
	StartedAtUTC string         `json:"startedAtUtc"`
	EndedAtUTC   *string        `json:"endedAtUtc"`
	Details      map[string]any `json:"details,omitempty"`
}

type HubPreviewControl struct {
	SourceID    string `json:"sourceId"`
	Subscribed  bool   `json:"subscribed"`
	FPS         int    `json:"fps"`
	MaxWidth    int    `json:"maxWidth"`
	JPEGQuality int    `json:"jpegQuality"`
}

type HubClockPing struct {
	PingID     string  `json:"pingId"`
	SessionID  *string `json:"sessionId"`
	Phase      string  `json:"phase"` // pre | during | post
	HubSendUTC string  `json:"hubSendUtc"`
}

type AgentClockPong struct {
	PingID          string  `json:"pingId"`
	SessionID       *string `json:"sessionId"`
	Phase           string  `json:"phase"`
	HubSendUTC      string  `json:"hubSendUtc"`
	AgentRecvUTC    string  `json:"agentRecvUtc"`
	AgentRecvMonoMs int64   `json:"agentRecvMonoMs"`
	AgentSendUTC    string  `json:"agentSendUtc"`
	AgentSendMonoMs int64   `json:"agentSendMonoMs"`
}

type HubTargetsSync struct {
	Targets []TargetSummary `json:"targets"`
}

type HubError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// Preview binary frame codec: [4-byte big-endian header len][UTF-8 JSON header][image bytes]

type PreviewFrameHeader struct {
	SourceID      string `json:"sourceId"`
	CapturedAtUTC string `json:"capturedAtUtc"`
	MonotonicMs   int64  `json:"monotonicMs"`
	Width         int    `json:"width"`
	Height        int    `json:"height"`
	Seq           uint64 `json:"seq"`
	MimeType      string `json:"mimeType"`
}

func EncodePreviewFrame(header PreviewFrameHeader, imageBytes []byte) ([]byte, error) {
	hdrJSON, err := json.Marshal(header)
	if err != nil {
		return nil, err
	}
	buf := make([]byte, 4+len(hdrJSON)+len(imageBytes))
	binary.BigEndian.PutUint32(buf[:4], uint32(len(hdrJSON)))
	copy(buf[4:4+len(hdrJSON)], hdrJSON)
	copy(buf[4+len(hdrJSON):], imageBytes)
	return buf, nil
}

func DecodePreviewFrame(data []byte) (PreviewFrameHeader, []byte, error) {
	var hdr PreviewFrameHeader
	if len(data) < 4 {
		return hdr, nil, errors.New("preview frame too short")
	}
	hdrLen := binary.BigEndian.Uint32(data[:4])
	if int(4+hdrLen) > len(data) || hdrLen == 0 || hdrLen > 64*1024 {
		return hdr, nil, fmt.Errorf("invalid preview frame header length: %d", hdrLen)
	}
	if err := json.Unmarshal(data[4:4+hdrLen], &hdr); err != nil {
		return hdr, nil, err
	}
	img := make([]byte, len(data)-int(4+hdrLen))
	copy(img, data[4+hdrLen:])
	return hdr, img, nil
}

// Upload API types

type UploadInitRequest struct {
	SessionID    string  `json:"sessionId"`
	TrackID      string  `json:"trackId"`
	SegmentID    string  `json:"segmentId"`
	Sequence     int     `json:"sequence"`
	Ext          string  `json:"ext"`
	SizeBytes    int64   `json:"sizeBytes"`
	SHA256       string  `json:"sha256"`
	StartedAtUTC *string `json:"startedAtUtc,omitempty"`
	EndedAtUTC   *string `json:"endedAtUtc,omitempty"`
	DurationMs   int64   `json:"durationMs,omitempty"`
}

type UploadInitResponse struct {
	UploadID        string  `json:"uploadId"`
	Status          string  `json:"status"` // in_progress | already_verified | conflict | target_unavailable
	PersistedOffset int64   `json:"persistedOffset"`
	ChunkSizeBytes  int64   `json:"chunkSizeBytes"`
	RelativePath    *string `json:"relativePath,omitempty"`
	Error           *string `json:"error,omitempty"`
}

type UploadChunkResponse struct {
	UploadID        string `json:"uploadId"`
	PersistedOffset int64  `json:"persistedOffset"`
}

type UploadCompleteResponse struct {
	UploadID     string  `json:"uploadId"`
	Status       string  `json:"status"` // verified | already_verified | checksum_mismatch | conflict | target_unavailable
	Verified     bool    `json:"verified"`
	RelativePath *string `json:"relativePath,omitempty"`
	SHA256       *string `json:"sha256,omitempty"`
	Error        *string `json:"error,omitempty"`
}

// Manifest types (session.json & markers.json)

type ManifestArchiveTarget struct {
	TargetID string `json:"targetId"`
	Name     string `json:"name"`
	Kind     string `json:"kind"`
}

type SessionSummary struct {
	TotalTracks          int `json:"totalTracks"`
	FinishedTracks       int `json:"finishedTracks"`
	FailedTracks         int `json:"failedTracks"`
	ArchivedTracks       int `json:"archivedTracks"`
	MissingSegmentTracks int `json:"missingSegmentTracks"`
	NoMediaTracks        int `json:"noMediaTracks"`
}

type ClockSyncSample struct {
	PingID          string  `json:"pingId"`
	Phase           string  `json:"phase"`
	HubSendUTC      string  `json:"hubSendUtc"`
	AgentRecvUTC    string  `json:"agentRecvUtc"`
	AgentSendUTC    string  `json:"agentSendUtc"`
	HubRecvUTC      string  `json:"hubRecvUtc"`
	AgentRecvMonoMs int64   `json:"agentRecvMonoMs"`
	RTTMs           float64 `json:"rttMs"`
	OffsetMs        float64 `json:"offsetMs"`
}

type DeviceClockSync struct {
	DeviceID                string            `json:"deviceId"`
	DeviceName              string            `json:"deviceName"`
	InitialOffsetMs         *float64          `json:"initialOffsetMs"`
	FinalOffsetMs           *float64          `json:"finalOffsetMs"`
	MeanRTTMs               *float64          `json:"meanRttMs"`
	EstimatedDriftMsPerHour *float64          `json:"estimatedDriftMsPerHour"`
	Samples                 []ClockSyncSample `json:"samples"`
}

type TrackTiming struct {
	CommandIssuedAtUTC   *string `json:"commandIssuedAtUtc"`
	EngineConfirmedAtUTC *string `json:"engineConfirmedAtUtc"`
	FirstFrameAtUTC      *string `json:"firstFrameAtUtc"`
	FirstFrameKnown      bool    `json:"firstFrameKnown"`
	StoppedAtUTC         *string `json:"stoppedAtUtc"`
	MonotonicDurationMs  int64   `json:"monotonicDurationMs"`
}

type ManifestSegment struct {
	SegmentID     string  `json:"segmentId"`
	Sequence      int     `json:"sequence"`
	RelativePath  *string `json:"relativePath"`
	SizeBytes     int64   `json:"sizeBytes"`
	SHA256        string  `json:"sha256"`
	Verified      bool    `json:"verified"`
	VerifiedAtUTC *string `json:"verifiedAtUtc"`
	StartedAtUTC  *string `json:"startedAtUtc"`
	EndedAtUTC    *string `json:"endedAtUtc"`
	DurationMs    int64   `json:"durationMs"`
	ConflictError *string `json:"conflictError"`
}

type ManifestAnomaly struct {
	AnomalyID    string         `json:"anomalyId,omitempty"`
	DeviceID     *string        `json:"deviceId,omitempty"`
	TrackID      *string        `json:"trackId,omitempty"`
	SourceID     *string        `json:"sourceId,omitempty"`
	Code         string         `json:"code"`
	Severity     string         `json:"severity"`
	Message      string         `json:"message"`
	StartedAtUTC string         `json:"startedAtUtc"`
	EndedAtUTC   *string        `json:"endedAtUtc"`
	Details      map[string]any `json:"details,omitempty"`
}

type ManifestTrack struct {
	TrackID                 string            `json:"trackId"`
	DirName                 string            `json:"dirName"`
	DeviceID                string            `json:"deviceId"`
	DeviceName              string            `json:"deviceName"`
	SourceID                string            `json:"sourceId"`
	SourceName              string            `json:"sourceName"`
	Label                   string            `json:"label"`
	RecordingStatus         string            `json:"recordingStatus"`
	ArchiveStatus           string            `json:"archiveStatus"` // pending | awaiting_final_list | archiving | missing_segments | archived | no_media | conflict
	ErrorCode               *string           `json:"errorCode"`
	ErrorMessage            *string           `json:"errorMessage"`
	Timing                  TrackTiming       `json:"timing"`
	ExpectedSegmentCount    *int              `json:"expectedSegmentCount"`
	VerifiedSegmentCount    int               `json:"verifiedSegmentCount"`
	MissingSegmentSequences []int             `json:"missingSegmentSequences"`
	Segments                []ManifestSegment `json:"segments"`
	Anomalies               []ManifestAnomaly `json:"anomalies"`
}

type SessionManifest struct {
	SchemaVersion string                `json:"schemaVersion"`
	SessionID     string                `json:"sessionId"`
	Name          string                `json:"name"`
	CreatedAtUTC  string                `json:"createdAtUtc"`
	StartedAtUTC  *string               `json:"startedAtUtc"`
	EndedAtUTC    *string               `json:"endedAtUtc"`
	Status        string                `json:"status"`
	ArchiveTarget ManifestArchiveTarget `json:"archiveTarget"`
	Summary       SessionSummary        `json:"summary"`
	ClockSync     []DeviceClockSync     `json:"clockSync"`
	Tracks        []ManifestTrack       `json:"tracks"`
	Anomalies     []ManifestAnomaly     `json:"anomalies"`
}

type MarkerRecord struct {
	MarkerID     string         `json:"markerId"`
	RelativeMs   int64          `json:"relativeMs"`
	CreatedAtUTC string         `json:"createdAtUtc"`
	Source       string         `json:"source"` // manual | external
	TrackID      *string        `json:"trackId"`
	Label        string         `json:"label"`
	Note         *string        `json:"note"`
	Metadata     map[string]any `json:"metadata"`
}

type MarkersManifest struct {
	SchemaVersion       string         `json:"schemaVersion"`
	SessionID           string         `json:"sessionId"`
	SessionStartedAtUTC *string        `json:"sessionStartedAtUtc"`
	Markers             []MarkerRecord `json:"markers"`
}
