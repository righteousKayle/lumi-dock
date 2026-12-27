package hub

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math/big"
	"sync"
	"time"

	"github.com/gorilla/websocket"
	"github.com/lumi-dock/lumi-dock/hub/internal/archive"
	"github.com/lumi-dock/lumi-dock/hub/internal/preview"
	"github.com/lumi-dock/lumi-dock/hub/internal/protocol"
	"github.com/lumi-dock/lumi-dock/hub/internal/store"
	"github.com/lumi-dock/lumi-dock/hub/internal/tlsutil"
)

const HubVersion = "0.2.0"

type SSEEvent struct {
	Event string `json:"event"`
	Data  any    `json:"data"`
}

type agentConn struct {
	deviceID string
	ws       *websocket.Conn
	writeMu  sync.Mutex

	mu                   sync.RWMutex
	connectedAt          string
	lastSeenAt           string
	negotiatedMajor      int
	capabilities         []string
	activeRecording      protocol.ActiveRecordingSnapshot
	localDiskFreeBytes   int64
	engineConnected      bool
	previewActiveSources []string
	pendingUploads       []protocol.PendingUploadSummary
	unknownOwnership     bool
}

func (a *agentConn) send(env *protocol.Envelope) error {
	a.writeMu.Lock()
	defer a.writeMu.Unlock()
	_ = a.ws.SetWriteDeadline(time.Now().Add(10 * time.Second))
	return a.ws.WriteJSON(env)
}

type pendingCommand struct {
	ch chan protocol.AgentCommandAck
}

type DeviceView struct {
	*store.DeviceRecord
	Online               bool                             `json:"online"`
	ConnectedAtUTC       *string                          `json:"connectedAtUtc"`
	ActiveRecording      protocol.ActiveRecordingSnapshot `json:"activeRecording"`
	LocalDiskFreeBytes   int64                            `json:"localDiskFreeBytes"`
	EngineConnected      bool                             `json:"engineConnected"`
	PreviewActiveSources []string                         `json:"previewActiveSources"`
	PendingUploads       []protocol.PendingUploadSummary  `json:"pendingUploads"`
	UnknownOwnership     bool                             `json:"unknownOwnership"`
}

type StartTrackRequest struct {
	DeviceID string `json:"deviceId"`
	SourceID string `json:"sourceId"`
	Label    string `json:"label"`
}

type PreflightTrackResult struct {
	DeviceID      string  `json:"deviceId"`
	DeviceName    string  `json:"deviceName"`
	SourceID      string  `json:"sourceId"`
	Label         string  `json:"label"`
	Ready         bool    `json:"ready"`
	ErrorCode     *string `json:"errorCode"`
	ErrorMessage  *string `json:"errorMessage"`
	ConflictGroup *string `json:"conflictGroup"`
}

type PreflightResponse struct {
	Ready                bool                   `json:"ready"`
	TargetAvailable      bool                   `json:"targetAvailable"`
	TargetUnavailableMsg string                 `json:"targetUnavailableReason,omitempty"`
	Tracks               []PreflightTrackResult `json:"tracks"`
}

type Coordinator struct {
	HubID             string
	Store             *store.Store
	Archive           *archive.Manager
	Preview           *preview.Broker
	ServerFingerprint string
	Scheme            string
	PublicURL         string
	ClockSyncInterval time.Duration

	mu              sync.RWMutex
	agents          map[string]*agentConn
	pendingCmds     map[[2]string]*pendingCommand
	sseSubs         map[string]chan SSEEvent
	claimableTokens map[string]claimableToken // clientId -> raw token waiting for first poll
	qrTokens        map[string]qrTokenEntry   // one-time qr code -> approved console raw token

	stopCh chan struct{}
}

type claimableToken struct {
	rawToken  string
	expiresAt time.Time
}

type qrTokenEntry struct {
	clientID  string
	rawToken  string
	expiresAt time.Time
}

func NewCoordinator(st *store.Store, serverFP, scheme, publicURL string, clockSyncInterval time.Duration) (*Coordinator, error) {
	hubID, err := st.GetOrCreateHubID()
	if err != nil {
		return nil, err
	}
	if clockSyncInterval <= 0 {
		clockSyncInterval = 60 * time.Second
	}

	c := &Coordinator{
		HubID:             hubID,
		Store:             st,
		ServerFingerprint: serverFP,
		Scheme:            scheme,
		PublicURL:         publicURL,
		ClockSyncInterval: clockSyncInterval,
		agents:            make(map[string]*agentConn),
		pendingCmds:       make(map[[2]string]*pendingCommand),
		sseSubs:           make(map[string]chan SSEEvent),
		claimableTokens:   make(map[string]claimableToken),
		qrTokens:          make(map[string]qrTokenEntry),
		stopCh:            make(chan struct{}),
	}

	c.Archive = archive.NewManager(st, func(sessionID string) {
		c.Broadcast("session_updated", map[string]string{"sessionId": sessionID})
	})

	c.Preview = preview.NewBroker(
		func(deviceID, sourceID string, subscribed bool) {
			c.sendPreviewControl(deviceID, sourceID, subscribed)
		},
		func(meta preview.FrameMeta) {
			c.Broadcast("preview_frame", meta)
		},
	)

	go c.clockSyncLoop()
	return c, nil
}

func (c *Coordinator) Close() {
	select {
	case <-c.stopCh:
	default:
		close(c.stopCh)
	}
	c.mu.Lock()
	for _, a := range c.agents {
		_ = a.ws.Close()
	}
	c.mu.Unlock()
}

// SSE pub-sub

func (c *Coordinator) AddSSESubscriber(viewerID string) chan SSEEvent {
	ch := make(chan SSEEvent, 64)
	c.mu.Lock()
	c.sseSubs[viewerID] = ch
	c.mu.Unlock()
	return ch
}

func (c *Coordinator) RemoveSSESubscriber(viewerID string) {
	c.mu.Lock()
	if ch, ok := c.sseSubs[viewerID]; ok {
		delete(c.sseSubs, viewerID)
		close(ch)
	}
	c.mu.Unlock()
	c.Preview.UnsubscribeViewer(viewerID)
}

func (c *Coordinator) Broadcast(event string, data any) {
	ev := SSEEvent{Event: event, Data: data}
	c.mu.RLock()
	for _, ch := range c.sseSubs {
		select {
		case ch <- ev:
		default:
			// Drop if slow consumer; browser can re-fetch snapshot
		}
	}
	c.mu.RUnlock()
}

// Pairing & Auth

func randomDigits(n int) string {
	out := make([]byte, n)
	for i := 0; i < n; i++ {
		num, _ := rand.Int(rand.Reader, big.NewInt(10))
		out[i] = byte('0' + num.Int64())
	}
	return string(out)
}

func randomToken(bytesLen int) string {
	b := make([]byte, bytesLen)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

type PairingCodeInfo struct {
	Code           string `json:"code"`
	ExpiresAtUTC   string `json:"expiresAtUtc"`
	HubID          string `json:"hubId"`
	HubURL         string `json:"hubUrl"`
	HubFingerprint string `json:"hubFingerprint"`
	HubSAS         string `json:"hubSas"`
}

func (c *Coordinator) CreatePairingCode() (*PairingCodeInfo, error) {
	code := randomDigits(6)
	pc, err := c.Store.CreatePairingCode(code, 5*time.Minute)
	if err != nil {
		return nil, err
	}
	return &PairingCodeInfo{
		Code:           pc.Code,
		ExpiresAtUTC:   pc.ExpiresAt,
		HubID:          c.HubID,
		HubURL:         c.PublicURL,
		HubFingerprint: c.ServerFingerprint,
		HubSAS:         tlsutil.DeriveSAS(c.ServerFingerprint, "hub"),
	}, nil
}

type PairAgentRequest struct {
	PairingCode string `json:"pairingCode"`
	DeviceID    string `json:"deviceId"`
	DisplayName string `json:"displayName"`
	OS          string `json:"os"`
	EngineKind  string `json:"engineKind"`
}

type PairAgentResponse struct {
	DeviceID       string `json:"deviceId"`
	DeviceToken    string `json:"deviceToken"`
	HubID          string `json:"hubId"`
	HubFingerprint string `json:"hubFingerprint"`
	SASCode        string `json:"sasCode"`
}

func (c *Coordinator) PairAgent(req PairAgentRequest) (*PairAgentResponse, error) {
	ok, err := c.Store.ValidateAndConsumePairingCode(req.PairingCode)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, errors.New("invalid or expired pairing code")
	}
	if req.DeviceID == "" {
		req.DeviceID = protocol.NewID("dev")
	}
	if req.DisplayName == "" {
		req.DisplayName = req.DeviceID
	}
	rawToken := randomToken(32)
	now := protocol.NowUTC()
	rec := &store.DeviceRecord{
		DeviceID:         req.DeviceID,
		DisplayName:      req.DisplayName,
		OS:               req.OS,
		TokenHash:        store.HashToken(rawToken),
		EngineKind:       req.EngineKind,
		ConcurrencyLimit: 1,
		Sources:          []protocol.SourceInfo{},
		AllowUpload:      true,
		AllowedTargetIDs: []string{"*"},
		PairedAt:         now,
		LastSeenAt:       now,
	}
	if err := c.Store.UpsertPairedDevice(rec); err != nil {
		return nil, err
	}
	c.Broadcast("devices_updated", map[string]string{"deviceId": req.DeviceID})
	return &PairAgentResponse{
		DeviceID:       req.DeviceID,
		DeviceToken:    rawToken,
		HubID:          c.HubID,
		HubFingerprint: c.ServerFingerprint,
		SASCode:        tlsutil.DeriveSAS(c.ServerFingerprint, req.DeviceID),
	}, nil
}

func (c *Coordinator) RevokeDevice(deviceID string) error {
	if err := c.Store.RevokeDevice(deviceID); err != nil {
		return err
	}
	c.mu.Lock()
	if ac, ok := c.agents[deviceID]; ok {
		delete(c.agents, deviceID)
		_ = ac.ws.Close()
	}
	c.mu.Unlock()
	c.Preview.ClearDevice(deviceID, "device_revoked")
	c.Broadcast("devices_updated", map[string]string{"deviceId": deviceID})
	return nil
}

// Mobile / remote console client auth

func (c *Coordinator) RequestConsoleAccess(label, userAgent string) (*store.ConsoleClient, error) {
	if label == "" {
		label = "移动浏览器"
	}
	now := protocol.NowUTC()
	client := &store.ConsoleClient{
		ClientID:     protocol.NewID("cli"),
		Label:        label,
		UserAgent:    userAgent,
		Status:       "pending",
		ApprovalCode: randomDigits(6),
		CreatedAt:    now,
		LastSeenAt:   now,
	}
	if err := c.Store.CreateConsoleClient(client); err != nil {
		return nil, err
	}
	c.Broadcast("console_clients_updated", map[string]string{"clientId": client.ClientID})
	return client, nil
}

func (c *Coordinator) ApproveConsoleClient(clientID string) (*store.ConsoleClient, error) {
	client, err := c.Store.GetConsoleClient(clientID)
	if err != nil || client == nil {
		return nil, errors.New("console client not found")
	}
	rawToken := randomToken(32)
	if err := c.Store.ApproveConsoleClient(clientID, store.HashToken(rawToken)); err != nil {
		return nil, err
	}
	c.mu.Lock()
	c.claimableTokens[clientID] = claimableToken{
		rawToken:  rawToken,
		expiresAt: time.Now().Add(5 * time.Minute),
	}
	c.mu.Unlock()
	updated, _ := c.Store.GetConsoleClient(clientID)
	c.Broadcast("console_clients_updated", map[string]string{"clientId": clientID})
	return updated, nil
}

func (c *Coordinator) PollConsoleApproval(clientID string) (status string, token string, err error) {
	client, err := c.Store.GetConsoleClient(clientID)
	if err != nil || client == nil {
		return "not_found", "", nil
	}
	if client.Status != "approved" {
		return client.Status, "", nil
	}
	c.mu.Lock()
	ct, ok := c.claimableTokens[clientID]
	if ok {
		delete(c.claimableTokens, clientID)
	}
	c.mu.Unlock()
	if ok && time.Now().Before(ct.expiresAt) {
		return "approved", ct.rawToken, nil
	}
	return "approved_claimed", "", nil
}

func (c *Coordinator) CreateOneTimeQRToken(label string) (code string, expiresAt string, err error) {
	if label == "" {
		label = "扫码控制台"
	}
	now := protocol.NowUTC()
	clientID := protocol.NewID("cli")
	rawToken := randomToken(32)
	approvedAt := now
	client := &store.ConsoleClient{
		ClientID:     clientID,
		Label:        label,
		UserAgent:    "qr-invite",
		Status:       "approved",
		ApprovalCode: randomDigits(6),
		TokenHash:    store.HashToken(rawToken),
		CreatedAt:    now,
		ApprovedAt:   &approvedAt,
		LastSeenAt:   now,
	}
	if err := c.Store.CreateConsoleClient(client); err != nil {
		return "", "", err
	}
	qrCode := randomToken(16)
	exp := time.Now().UTC().Add(5 * time.Minute)
	c.mu.Lock()
	c.qrTokens[qrCode] = qrTokenEntry{clientID: clientID, rawToken: rawToken, expiresAt: exp}
	c.mu.Unlock()
	c.Broadcast("console_clients_updated", map[string]string{"clientId": clientID})
	return qrCode, exp.Format("2006-01-02T15:04:05.000Z"), nil
}

func (c *Coordinator) RedeemOneTimeQRToken(qrCode string) (clientID, rawToken string, ok bool) {
	c.mu.Lock()
	entry, exists := c.qrTokens[qrCode]
	if exists {
		delete(c.qrTokens, qrCode)
	}
	c.mu.Unlock()
	if !exists || time.Now().UTC().After(entry.expiresAt) {
		return "", "", false
	}
	return entry.clientID, entry.rawToken, true
}

func (c *Coordinator) RevokeConsoleClient(clientID string) error {
	c.mu.Lock()
	delete(c.claimableTokens, clientID)
	c.mu.Unlock()
	if err := c.Store.RevokeConsoleClient(clientID); err != nil {
		return err
	}
	c.Broadcast("console_clients_updated", map[string]string{"clientId": clientID})
	return nil
}

// Target management

func (c *Coordinator) UpsertTarget(t *store.ArchiveTarget) error {
	if err := c.Store.UpsertArchiveTarget(t); err != nil {
		return err
	}
	c.syncTargetsToAllAgents()
	c.Broadcast("targets_updated", map[string]string{"targetId": t.TargetID})
	return nil
}

func (c *Coordinator) DeleteTarget(targetID string) error {
	if err := c.Store.DeleteArchiveTarget(targetID); err != nil {
		return err
	}
	c.syncTargetsToAllAgents()
	c.Broadcast("targets_updated", map[string]string{"targetId": targetID})
	return nil
}

func (c *Coordinator) syncTargetsToAllAgents() {
	summaries, err := c.Archive.ListTargetSummaries()
	if err != nil {
		return
	}
	env, err := protocol.NewEnvelope(protocol.TypeHubTargetsSync, protocol.HubTargetsSync{Targets: summaries})
	if err != nil {
		return
	}
	c.mu.RLock()
	conns := make([]*agentConn, 0, len(c.agents))
	for _, ac := range c.agents {
		conns = append(conns, ac)
	}
	c.mu.RUnlock()
	for _, ac := range conns {
		_ = ac.send(env)
	}
}

// Agent WSS connection lifecycle

func (c *Coordinator) HandleAgentControlWS(device *store.DeviceRecord, ws *websocket.Conn) {
	defer ws.Close()
	_ = ws.SetReadDeadline(time.Now().Add(20 * time.Second))

	// First message MUST be agent.hello
	var env protocol.Envelope
	if err := ws.ReadJSON(&env); err != nil {
		log.Printf("[hub] agent %s failed reading hello: %v", device.DeviceID, err)
		return
	}
	if env.Type != protocol.TypeAgentHello {
		errEnv, _ := protocol.NewEnvelope(protocol.TypeHubError, protocol.HubError{Code: "expected_hello", Message: "first message must be agent.hello"})
		_ = ws.WriteJSON(errEnv)
		return
	}
	var hello protocol.AgentHello
	if err := json.Unmarshal(env.Payload, &hello); err != nil {
		log.Printf("[hub] agent %s invalid hello payload: %v", device.DeviceID, err)
		return
	}

	// Negotiate protocol major version
	supported := false
	for _, v := range hello.SupportedMajorVersions {
		if v == protocol.ProtocolMajor {
			supported = true
			break
		}
	}
	if !supported {
		hint := fmt.Sprintf("Hub requires protocol major version %d; please upgrade agent. Local recording and stop remain available.", protocol.ProtocolMajor)
		ackEnv, _ := protocol.NewEnvelope(protocol.TypeHubHelloAck, protocol.HubHelloAck{
			Accepted:               false,
			NegotiatedMajor:        0,
			NegotiatedCapabilities: []string{},
			HubVersion:             HubVersion,
			HubID:                  c.HubID,
			UpgradeHint:            &hint,
			Targets:                []protocol.TargetSummary{},
			ReconcileActions:       []protocol.ReconcileAction{},
		})
		_ = ws.WriteJSON(ackEnv)
		return
	}

	// Persist latest device metadata
	_ = c.Store.UpdateDeviceRuntime(device.DeviceID, hello.DisplayName, hello.OS, hello.AgentVersion, hello.EngineKind, hello.EngineConcurrencyLimit, hello.Sources, hello.AllowUpload, hello.AllowedTargetIDs)

	now := protocol.NowUTC()
	ac := &agentConn{
		deviceID:        device.DeviceID,
		ws:              ws,
		connectedAt:     now,
		lastSeenAt:      now,
		negotiatedMajor: protocol.ProtocolMajor,
		capabilities:    hello.Capabilities,
		activeRecording: hello.ActiveRecording,
		engineConnected: true,
		pendingUploads:  hello.PendingUploads,
	}

	// Reconcile before accepting new commands
	reconcileActions, deferredStopSessID := c.reconcileOnAgentHello(device.DeviceID, ac, hello)

	targets, _ := c.Archive.ListTargetSummaries()
	ackEnv, _ := protocol.NewEnvelope(protocol.TypeHubHelloAck, protocol.HubHelloAck{
		Accepted:               true,
		NegotiatedMajor:        protocol.ProtocolMajor,
		NegotiatedCapabilities: intersectCaps(hello.Capabilities, []string{"control.v1", "preview.jpeg.v1", "upload.chunked.v1", "clock.ntp4.v1", "engine.multi_track", "engine.obs_ws5", "drift.detect.v1"}),
		HubVersion:             HubVersion,
		HubID:                  c.HubID,
		Targets:                targets,
		ReconcileActions:       reconcileActions,
	})
	if err := ac.send(ackEnv); err != nil {
		return
	}

	// Register live connection (replacing any stale previous connection)
	c.mu.Lock()
	if prev, exists := c.agents[device.DeviceID]; exists {
		_ = prev.ws.Close()
	}
	c.agents[device.DeviceID] = ac
	c.mu.Unlock()

	defer func() {
		c.mu.Lock()
		if cur, ok := c.agents[device.DeviceID]; ok && cur == ac {
			delete(c.agents, device.DeviceID)
		}
		c.mu.Unlock()
		c.onAgentDisconnected(device.DeviceID)
	}()

	c.Broadcast("devices_updated", map[string]string{"deviceId": device.DeviceID})

	// Re-apply active preview subscriptions for this device if viewers are already watching
	for _, srcID := range c.Preview.ActiveSourcesForDevice(device.DeviceID) {
		c.sendPreviewControl(device.DeviceID, srcID, true)
	}

	// If reconciliation discovered an active recording belonging to a session already requested to stop, send Stop now!
	if deferredStopSessID != "" {
		go func(sessID string) {
			_, _ = c.StopSession(sessID, nil, "reconcile_stop_after_reconnect")
		}(deferredStopSessID)
	}

	// Read loop
	for {
		_ = ws.SetReadDeadline(time.Now().Add(90 * time.Second))
		var msg protocol.Envelope
		if err := ws.ReadJSON(&msg); err != nil {
			log.Printf("[hub] agent %s control ws closed: %v", device.DeviceID, err)
			return
		}
		ac.mu.Lock()
		ac.lastSeenAt = protocol.NowUTC()
		ac.mu.Unlock()

		c.handleAgentMessage(device.DeviceID, ac, msg)
	}
}

func (c *Coordinator) reconcileOnAgentHello(deviceID string, ac *agentConn, hello protocol.AgentHello) ([]protocol.ReconcileAction, string) {
	actions := []protocol.ReconcileAction{}
	deferredStopSessID := ""
	now := protocol.NowUTC()

	// Replay any unconfirmed events buffered by Agent while offline
	for _, rawEv := range hello.UnconfirmedEvents {
		var inner protocol.Envelope
		if json.Unmarshal(rawEv, &inner) == nil && inner.Type != "" {
			c.handleAgentMessage(deviceID, ac, inner)
		}
	}

	// Case 1: External unknown recording detected on device (e.g. user manually started OBS)
	if hello.ActiveRecording.Ownership == "external_unknown" {
		ac.mu.Lock()
		ac.unknownOwnership = true
		ac.mu.Unlock()
		devID := deviceID
		_ = c.Store.InsertAnomaly(nil, &protocol.ManifestAnomaly{
			DeviceID:     &devID,
			Code:         "unknown_ownership",
			Severity:     "warning",
			Message:      "检测到设备正在进行无法确认归属的录制，Hub 不主动接管，请在本机确认",
			StartedAtUTC: now,
		})
		actions = append(actions, protocol.ReconcileAction{
			Action: "confirm_local_ownership",
			Reason: "Active recording ownership is external_unknown; Hub will not hijack.",
		})
		return actions, ""
	}

	// Case 2: Agent reports an active lumi-dock recording
	if hello.ActiveRecording.Ownership == "lumi_dock" && hello.ActiveRecording.SessionID != nil && *hello.ActiveRecording.SessionID != "" {
		sessID := *hello.ActiveRecording.SessionID
		sess, _ := c.Store.GetSession(sessID)
		if sess != nil {
			_ = c.Store.CloseOpenAnomalies(sessID, deviceID, "agent_disconnected", now)
			if sess.StopRequestedAt != nil || sess.Status == "stopping" || sess.Status == "archiving" || sess.Status == "completed" || sess.Status == "completed_with_issues" || sess.Status == "failed" {
				// Session was stopped while Agent was offline -> re-send Stop for THIS session only
				actions = append(actions, protocol.ReconcileAction{
					Action:    "stop_session",
					SessionID: &sessID,
					Reason:    "Session stop was requested while agent was disconnected.",
				})
				deferredStopSessID = sessID
			} else {
				// Still actively recording -> reconcile track status from Agent truth
				tracks, _ := c.Store.ListSessionTracks(sessID)
				activeByID := map[string]protocol.ActiveTrackSnapshot{}
				for _, at := range hello.ActiveRecording.Tracks {
					activeByID[at.TrackID] = at
				}
				for _, tr := range tracks {
					if tr.DeviceID != deviceID {
						continue
					}
					if at, ok := activeByID[tr.TrackID]; ok {
						tr.RecordingStatus = "recording"
						if at.MonotonicElapsedMs > tr.MonotonicDurationMs {
							tr.MonotonicDurationMs = at.MonotonicElapsedMs
						}
						_ = c.Store.UpdateTrack(tr)
					} else if tr.RecordingStatus == "recording" || tr.RecordingStatus == "unknown" {
						tr.RecordingStatus = "early_stopped"
						_ = c.Store.UpdateTrack(tr)
					}
				}
				_ = c.Archive.RecomputeSessionAndWriteManifests(sessID)
				c.Broadcast("session_updated", map[string]string{"sessionId": sessID})
				actions = append(actions, protocol.ReconcileAction{
					Action:    "keep_recording",
					SessionID: &sessID,
					Reason:    "Reconciled active recording after reconnect.",
				})
			}
		}
		return actions, deferredStopSessID
	}

	// Case 3: Agent is NOT recording, check if any session tracks for this device were stuck in unknown/stop_pending/recording
	sessions, _ := c.Store.ListSessions()
	for _, sess := range sessions {
		if sess.Status != "recording" && sess.Status != "stopping" {
			continue
		}
		tracks, _ := c.Store.ListSessionTracks(sess.SessionID)
		changed := false
		for _, tr := range tracks {
			if tr.DeviceID != deviceID {
				continue
			}
			if tr.RecordingStatus == "recording" || tr.RecordingStatus == "unknown" || tr.RecordingStatus == "stop_pending" {
				_ = c.Store.CloseOpenAnomalies(sess.SessionID, deviceID, "agent_disconnected", now)
				if sess.StopRequestedAt != nil {
					tr.RecordingStatus = "ended"
				} else {
					tr.RecordingStatus = "early_stopped"
				}
				if tr.StoppedAt == nil {
					tr.StoppedAt = &now
				}
				_ = c.Store.UpdateTrack(tr)
				changed = true
			}
		}
		if changed {
			_ = c.Archive.RecomputeSessionAndWriteManifests(sess.SessionID)
			c.Broadcast("session_updated", map[string]string{"sessionId": sess.SessionID})
		}
	}

	return actions, ""
}

func (c *Coordinator) onAgentDisconnected(deviceID string) {
	c.Preview.ClearDevice(deviceID, "agent_disconnected")
	now := protocol.NowUTC()
	sessions, _ := c.Store.ListSessions()
	for _, sess := range sessions {
		if sess.Status != "recording" && sess.Status != "stopping" {
			continue
		}
		tracks, _ := c.Store.ListSessionTracks(sess.SessionID)
		changed := false
		for _, tr := range tracks {
			if tr.DeviceID != deviceID {
				continue
			}
			if tr.RecordingStatus == "recording" {
				if sess.StopRequestedAt != nil {
					tr.RecordingStatus = "stop_pending"
				} else {
					tr.RecordingStatus = "unknown"
				}
				_ = c.Store.UpdateTrack(tr)
				changed = true
			}
		}
		if changed {
			devID := deviceID
			sID := sess.SessionID
			_ = c.Store.InsertAnomaly(&sID, &protocol.ManifestAnomaly{
				DeviceID:     &devID,
				Code:         "agent_disconnected",
				Severity:     "warning",
				Message:      "设备与 Hub 失联，失联期间状态记为未知；设备继续本地录制",
				StartedAtUTC: now,
			})
			_ = c.Archive.RecomputeSessionAndWriteManifests(sess.SessionID)
			c.Broadcast("session_updated", map[string]string{"sessionId": sess.SessionID})
		}
	}
	c.Broadcast("devices_updated", map[string]string{"deviceId": deviceID})
}

func (c *Coordinator) handleAgentMessage(deviceID string, ac *agentConn, env protocol.Envelope) {
	switch env.Type {
	case protocol.TypeAgentStateReport:
		var rep protocol.AgentStateReport
		if err := json.Unmarshal(env.Payload, &rep); err != nil {
			return
		}
		// Clear preview cache for any source whose allowPreview was turned off
		for _, src := range rep.Sources {
			if !src.AllowPreview {
				c.Preview.ClearSource(deviceID, src.SourceID, "preview_revoked")
			}
		}
		_ = c.Store.UpdateDeviceRuntime(deviceID, rep.DisplayName, "", "", "", 0, rep.Sources, rep.AllowUpload, rep.AllowedTargetIDs)
		ac.mu.Lock()
		ac.activeRecording = rep.ActiveRecording
		ac.localDiskFreeBytes = rep.LocalDiskFreeBytes
		ac.engineConnected = rep.EngineConnected
		ac.previewActiveSources = rep.PreviewActiveSources
		ac.pendingUploads = rep.PendingUploads
		ac.unknownOwnership = rep.ActiveRecording.Ownership == "external_unknown"
		ac.mu.Unlock()

		// Update live track durations from heartbeat
		if rep.ActiveRecording.SessionID != nil && *rep.ActiveRecording.SessionID != "" {
			for _, at := range rep.ActiveRecording.Tracks {
				if tr, _ := c.Store.GetTrack(at.TrackID); tr != nil && at.MonotonicElapsedMs > tr.MonotonicDurationMs {
					tr.MonotonicDurationMs = at.MonotonicElapsedMs
					_ = c.Store.UpdateTrack(tr)
				}
			}
		}
		c.Broadcast("devices_updated", map[string]string{"deviceId": deviceID})

	case protocol.TypeAgentCommandAck:
		var ack protocol.AgentCommandAck
		if err := json.Unmarshal(env.Payload, &ack); err != nil {
			return
		}
		c.applyCommandAck(deviceID, ack)
		c.mu.RLock()
		pc := c.pendingCmds[[2]string{deviceID, ack.CommandID}]
		c.mu.RUnlock()
		if pc != nil {
			select {
			case pc.ch <- ack:
			default:
			}
		}

	case protocol.TypeAgentTrackEvent:
		var ev protocol.AgentTrackEvent
		if err := json.Unmarshal(env.Payload, &ev); err != nil {
			return
		}
		c.applyTrackEvent(deviceID, ev)

	case protocol.TypeAgentSegmentReady:
		var sr protocol.AgentSegmentReady
		if err := json.Unmarshal(env.Payload, &sr); err != nil {
			return
		}
		_ = c.Store.UpsertSegmentMetadata(&store.SegmentRecord{
			SessionID:  sr.SessionID,
			TrackID:    sr.TrackID,
			SegmentID:  sr.SegmentID,
			Sequence:   sr.Sequence,
			Ext:        sr.Ext,
			SizeBytes:  sr.SizeBytes,
			SHA256:     sr.SHA256,
			StartedAt:  sr.StartedAtUTC,
			EndedAt:    sr.EndedAtUTC,
			DurationMs: sr.DurationMs,
		})
		_ = c.Archive.RecomputeSessionAndWriteManifests(sr.SessionID)
		c.Broadcast("session_updated", map[string]string{"sessionId": sr.SessionID})

	case protocol.TypeAgentSegmentFinalList:
		var fl protocol.AgentSegmentFinalList
		if err := json.Unmarshal(env.Payload, &fl); err != nil {
			return
		}
		c.applySegmentFinalList(fl)

	case protocol.TypeAgentAnomaly:
		var an protocol.AgentAnomaly
		if err := json.Unmarshal(env.Payload, &an); err != nil {
			return
		}
		// If source_drift occurs, immediately clear preview cache for that source!
		if an.Code == "source_drift" && an.SourceID != nil {
			c.Preview.ClearSource(deviceID, *an.SourceID, "source_drift")
		}
		devID := deviceID
		ma := &protocol.ManifestAnomaly{
			DeviceID:     &devID,
			TrackID:      an.TrackID,
			SourceID:     an.SourceID,
			Code:         an.Code,
			Severity:     an.Severity,
			Message:      an.Message,
			StartedAtUTC: an.StartedAtUTC,
			EndedAtUTC:   an.EndedAtUTC,
			Details:      an.Details,
		}
		_ = c.Store.InsertAnomaly(an.SessionID, ma)
		if an.SessionID != nil && *an.SessionID != "" {
			_ = c.Archive.RecomputeSessionAndWriteManifests(*an.SessionID)
			c.Broadcast("session_updated", map[string]string{"sessionId": *an.SessionID})
		}
		c.Broadcast("anomaly", ma)

	case protocol.TypeAgentClockPong:
		var pong protocol.AgentClockPong
		if err := json.Unmarshal(env.Payload, &pong); err != nil {
			return
		}
		c.recordClockPong(deviceID, pong)
	}
}

func (c *Coordinator) applyCommandAck(deviceID string, ack protocol.AgentCommandAck) {
	if ack.Kind == "prepare" {
		return
	}
	sess, _ := c.Store.GetSession(ack.SessionID)
	if sess == nil {
		return
	}
	now := protocol.NowUTC()
	for _, res := range ack.TrackResults {
		tr, _ := c.Store.GetTrack(res.TrackID)
		if tr == nil {
			continue
		}
		switch ack.Kind {
		case "start":
			if ack.Expired {
				tr.RecordingStatus = "rejected"
				code := "command_expired"
				msg := "开录命令已过期被拒绝"
				tr.ErrorCode = &code
				tr.ErrorMessage = &msg
				tr.ArchiveStatus = "no_media"
			} else if res.Status == "recording" {
				tr.RecordingStatus = "recording"
				tr.EngineConfirmedAt = res.EngineConfirmedUTC
				tr.FirstFrameAt = res.FirstFrameAtUTC
				tr.FirstFrameKnown = res.FirstFrameKnown
				tr.ErrorCode = nil
				tr.ErrorMessage = nil
			} else {
				tr.RecordingStatus = res.Status
				if tr.RecordingStatus == "" {
					tr.RecordingStatus = "failed"
				}
				tr.ErrorCode = res.ErrorCode
				tr.ErrorMessage = res.ErrorMessage
				tr.ArchiveStatus = "no_media"
			}
		case "stop":
			if res.Status == "stopped" {
				if tr.RecordingStatus == "recording" || tr.RecordingStatus == "stopping" || tr.RecordingStatus == "stop_pending" || tr.RecordingStatus == "unknown" {
					tr.RecordingStatus = "ended"
				}
				if tr.StoppedAt == nil {
					tr.StoppedAt = &now
				}
			}
		}
		_ = c.Store.UpdateTrack(tr)
	}
	_ = c.Archive.RecomputeSessionAndWriteManifests(ack.SessionID)
	c.Broadcast("session_updated", map[string]string{"sessionId": ack.SessionID})
}

func (c *Coordinator) applyTrackEvent(deviceID string, ev protocol.AgentTrackEvent) {
	tr, _ := c.Store.GetTrack(ev.TrackID)
	if tr == nil {
		return
	}
	if ev.MonotonicElapsedMs > tr.MonotonicDurationMs {
		tr.MonotonicDurationMs = ev.MonotonicElapsedMs
	}
	switch ev.Event {
	case "recording_started":
		tr.RecordingStatus = "recording"
	case "recording_stopped":
		tr.RecordingStatus = "ended"
		tr.StoppedAt = &ev.OccurredAtUTC
	case "local_stopped":
		tr.RecordingStatus = "local_stopped"
		tr.StoppedAt = &ev.OccurredAtUTC
		devID := deviceID
		tID := ev.TrackID
		sID := ev.SessionID
		_ = c.Store.InsertAnomaly(&sID, &protocol.ManifestAnomaly{
			DeviceID:     &devID,
			TrackID:      &tID,
			SourceID:     &ev.SourceID,
			Code:         "local_stop",
			Severity:     "info",
			Message:      "录制设备使用者在本机提前停止了录制",
			StartedAtUTC: ev.OccurredAtUTC,
			EndedAtUTC:   &ev.OccurredAtUTC,
		})
	case "revoked_stopped":
		tr.RecordingStatus = "revoked"
		tr.StoppedAt = &ev.OccurredAtUTC
		tr.ErrorCode = ev.ErrorCode
		tr.ErrorMessage = ev.ErrorMessage
		c.Preview.ClearSource(deviceID, ev.SourceID, "revoked")
		devID := deviceID
		tID := ev.TrackID
		sID := ev.SessionID
		_ = c.Store.InsertAnomaly(&sID, &protocol.ManifestAnomaly{
			DeviceID:     &devID,
			TrackID:      &tID,
			SourceID:     &ev.SourceID,
			Code:         "local_revoke",
			Severity:     "warning",
			Message:      "设备使用者撤销了本机录制授权，轨道已立即停止",
			StartedAtUTC: ev.OccurredAtUTC,
			EndedAtUTC:   &ev.OccurredAtUTC,
		})
	case "early_stop_error":
		tr.RecordingStatus = "early_stopped"
		tr.StoppedAt = &ev.OccurredAtUTC
		tr.ErrorCode = ev.ErrorCode
		tr.ErrorMessage = ev.ErrorMessage
		devID := deviceID
		tID := ev.TrackID
		sID := ev.SessionID
		msg := "轨道在录制中途异常中断"
		if ev.ErrorMessage != nil && *ev.ErrorMessage != "" {
			msg = *ev.ErrorMessage
		}
		_ = c.Store.InsertAnomaly(&sID, &protocol.ManifestAnomaly{
			DeviceID:     &devID,
			TrackID:      &tID,
			SourceID:     &ev.SourceID,
			Code:         "early_stop_error",
			Severity:     "critical",
			Message:      msg,
			StartedAtUTC: ev.OccurredAtUTC,
			EndedAtUTC:   &ev.OccurredAtUTC,
		})
	}
	_ = c.Store.UpdateTrack(tr)
	_ = c.Archive.RecomputeSessionAndWriteManifests(ev.SessionID)
	c.Broadcast("session_updated", map[string]string{"sessionId": ev.SessionID})
}

func (c *Coordinator) applySegmentFinalList(fl protocol.AgentSegmentFinalList) {
	tr, _ := c.Store.GetTrack(fl.TrackID)
	if tr == nil {
		return
	}
	count := len(fl.Segments)
	tr.ExpectedSegmentCount = &count
	tr.FinalListReceived = true
	if fl.TerminalStatus == "failed" && tr.RecordingStatus != "failed" {
		tr.RecordingStatus = "failed"
	} else if fl.TerminalStatus == "revoked" {
		tr.RecordingStatus = "revoked"
	} else if fl.TerminalStatus == "aborted" {
		tr.RecordingStatus = "early_stopped"
	} else if tr.RecordingStatus == "recording" || tr.RecordingStatus == "stopping" || tr.RecordingStatus == "stop_pending" || tr.RecordingStatus == "unknown" {
		tr.RecordingStatus = "ended"
	}
	if fl.Reason != nil && *fl.Reason != "" && tr.ErrorMessage == nil {
		tr.ErrorMessage = fl.Reason
	}
	if tr.StoppedAt == nil {
		now := protocol.NowUTC()
		tr.StoppedAt = &now
	}
	_ = c.Store.UpdateTrack(tr)

	for _, seg := range fl.Segments {
		_ = c.Store.UpsertSegmentMetadata(&store.SegmentRecord{
			SessionID:           fl.SessionID,
			TrackID:             fl.TrackID,
			SegmentID:           seg.SegmentID,
			Sequence:            seg.Sequence,
			Ext:                 seg.Ext,
			SizeBytes:           seg.SizeBytes,
			SHA256:              seg.SHA256,
			StartedAt:           seg.StartedAtUTC,
			EndedAt:             seg.EndedAtUTC,
			DurationMs:          seg.DurationMs,
			ExpectedByFinalList: true,
		})
	}
	_ = c.Archive.RecomputeSessionAndWriteManifests(fl.SessionID)
	c.Broadcast("session_updated", map[string]string{"sessionId": fl.SessionID})
}

// Clock sync

func (c *Coordinator) sendClockPing(deviceID string, sessionID *string, phase string) {
	c.mu.RLock()
	ac := c.agents[deviceID]
	c.mu.RUnlock()
	if ac == nil {
		return
	}
	env, err := protocol.NewEnvelope(protocol.TypeHubClockPing, protocol.HubClockPing{
		PingID:     protocol.NewID("clk"),
		SessionID:  sessionID,
		Phase:      phase,
		HubSendUTC: protocol.NowUTC(),
	})
	if err != nil {
		return
	}
	_ = ac.send(env)
}

func (c *Coordinator) recordClockPong(deviceID string, pong protocol.AgentClockPong) {
	if pong.SessionID == nil || *pong.SessionID == "" {
		return
	}
	hubRecv := time.Now().UTC()
	t0, err0 := protocol.ParseUTC(pong.HubSendUTC)
	t1, err1 := protocol.ParseUTC(pong.AgentRecvUTC)
	t2, err2 := protocol.ParseUTC(pong.AgentSendUTC)
	if err0 != nil || err1 != nil || err2 != nil {
		return
	}
	t3 := hubRecv
	rttMs := float64((t3.Sub(t0) - t2.Sub(t1)).Microseconds()) / 1000.0
	if rttMs < 0 {
		rttMs = 0
	}
	offsetMs := float64((t1.Sub(t0) + t2.Sub(t3)).Microseconds()) / 2000.0

	sample := protocol.ClockSyncSample{
		PingID:          pong.PingID,
		Phase:           pong.Phase,
		HubSendUTC:      pong.HubSendUTC,
		AgentRecvUTC:    pong.AgentRecvUTC,
		AgentSendUTC:    pong.AgentSendUTC,
		HubRecvUTC:      hubRecv.Format("2006-01-02T15:04:05.000Z"),
		AgentRecvMonoMs: pong.AgentRecvMonoMs,
		RTTMs:           rttMs,
		OffsetMs:        offsetMs,
	}
	_ = c.Store.InsertClockSample(*pong.SessionID, deviceID, sample)
	_ = c.Archive.RecomputeSessionAndWriteManifests(*pong.SessionID)
}

func (c *Coordinator) clockSyncLoop() {
	ticker := time.NewTicker(c.ClockSyncInterval)
	defer ticker.Stop()
	for {
		select {
		case <-c.stopCh:
			return
		case <-ticker.C:
			sessions, err := c.Store.ListSessions()
			if err != nil {
				continue
			}
			for _, sess := range sessions {
				if sess.Status != "recording" {
					continue
				}
				tracks, _ := c.Store.ListSessionTracks(sess.SessionID)
				seen := map[string]bool{}
				for _, tr := range tracks {
					if !seen[tr.DeviceID] && tr.RecordingStatus == "recording" {
						seen[tr.DeviceID] = true
						sID := sess.SessionID
						c.sendClockPing(tr.DeviceID, &sID, "during")
					}
				}
			}
		}
	}
}

// Preview control

func (c *Coordinator) sendPreviewControl(deviceID, sourceID string, subscribed bool) {
	c.mu.RLock()
	ac := c.agents[deviceID]
	c.mu.RUnlock()
	if ac == nil {
		return
	}
	env, err := protocol.NewEnvelope(protocol.TypeHubPreviewControl, protocol.HubPreviewControl{
		SourceID:    sourceID,
		Subscribed:  subscribed,
		FPS:         1,
		MaxWidth:    640,
		JPEGQuality: 72,
	})
	if err != nil {
		return
	}
	_ = ac.send(env)
}

// Command dispatch helper

func (c *Coordinator) sendCommandWaitAck(deviceID string, cmd protocol.HubCommand, timeout time.Duration) (*protocol.AgentCommandAck, error) {
	c.mu.RLock()
	ac := c.agents[deviceID]
	c.mu.RUnlock()
	if ac == nil {
		return nil, errors.New("device offline")
	}
	pc := &pendingCommand{ch: make(chan protocol.AgentCommandAck, 1)}
	c.mu.Lock()
	c.pendingCmds[[2]string{deviceID, cmd.CommandID}] = pc
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		delete(c.pendingCmds, [2]string{deviceID, cmd.CommandID})
		c.mu.Unlock()
	}()

	env, err := protocol.NewEnvelope(protocol.TypeHubCommand, cmd)
	if err != nil {
		return nil, err
	}
	if err := ac.send(env); err != nil {
		return nil, err
	}
	select {
	case ack := <-pc.ch:
		return &ack, nil
	case <-time.After(timeout):
		return nil, errors.New("command ack timeout")
	}
}

// Public session operations

func (c *Coordinator) ListDeviceViews() ([]DeviceView, error) {
	recs, err := c.Store.ListDevices()
	if err != nil {
		return nil, err
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	out := make([]DeviceView, 0, len(recs))
	for _, r := range recs {
		dv := DeviceView{
			DeviceRecord: r,
			ActiveRecording: protocol.ActiveRecordingSnapshot{
				Ownership: "none",
				Tracks:    []protocol.ActiveTrackSnapshot{},
			},
			PreviewActiveSources: []string{},
			PendingUploads:       []protocol.PendingUploadSummary{},
		}
		if ac, ok := c.agents[r.DeviceID]; ok {
			ac.mu.RLock()
			dv.Online = true
			connAt := ac.connectedAt
			dv.ConnectedAtUTC = &connAt
			dv.ActiveRecording = ac.activeRecording
			dv.LocalDiskFreeBytes = ac.localDiskFreeBytes
			dv.EngineConnected = ac.engineConnected
			dv.PreviewActiveSources = append([]string{}, ac.previewActiveSources...)
			dv.PendingUploads = append([]protocol.PendingUploadSummary{}, ac.pendingUploads...)
			dv.UnknownOwnership = ac.unknownOwnership
			ac.mu.RUnlock()
		}
		out = append(out, dv)
	}
	return out, nil
}

func (c *Coordinator) PreflightSession(targetID string, tracks []StartTrackRequest) (*PreflightResponse, error) {
	if len(tracks) == 0 {
		return nil, errors.New("at least one track is required")
	}
	target, err := c.Store.GetArchiveTarget(targetID)
	if err != nil || target == nil {
		return nil, errors.New("archive target not found")
	}
	targetAvail, targetReason := c.Archive.CheckTarget(target)

	// Group tracks by device
	byDev := map[string][]protocol.CommandTrackSpec{}
	devNames := map[string]string{}
	trackMeta := map[string]StartTrackRequest{}
	for i, t := range tracks {
		tmpID := fmt.Sprintf("preflight_%02d", i+1)
		dev, _ := c.Store.GetDevice(t.DeviceID)
		if dev != nil {
			devNames[t.DeviceID] = dev.DisplayName
		} else {
			devNames[t.DeviceID] = t.DeviceID
		}
		byDev[t.DeviceID] = append(byDev[t.DeviceID], protocol.CommandTrackSpec{
			TrackID:  tmpID,
			SourceID: t.SourceID,
			Label:    t.Label,
		})
		trackMeta[tmpID] = t
	}

	now := time.Now().UTC()
	var wg sync.WaitGroup
	var resMu sync.Mutex
	results := make([]PreflightTrackResult, 0, len(tracks))
	allReady := true

	for devID, specs := range byDev {
		wg.Add(1)
		go func(deviceID string, devSpecs []protocol.CommandTrackSpec) {
			defer wg.Done()
			cmd := protocol.HubCommand{
				CommandID:    protocol.NewID("cmd"),
				SessionID:    "preflight",
				Kind:         "prepare",
				IssuedAtUTC:  now.Format("2006-01-02T15:04:05.000Z"),
				ExpiresAtUTC: now.Add(15 * time.Second).Format("2006-01-02T15:04:05.000Z"),
				TargetID:     targetID,
				Tracks:       devSpecs,
			}
			ack, err := c.sendCommandWaitAck(deviceID, cmd, 5*time.Second)
			resMu.Lock()
			defer resMu.Unlock()
			if err != nil {
				allReady = false
				code := "device_unreachable"
				msg := err.Error()
				for _, sp := range devSpecs {
					meta := trackMeta[sp.TrackID]
					results = append(results, PreflightTrackResult{
						DeviceID:     deviceID,
						DeviceName:   devNames[deviceID],
						SourceID:     meta.SourceID,
						Label:        meta.Label,
						Ready:        false,
						ErrorCode:    &code,
						ErrorMessage: &msg,
					})
				}
				return
			}
			for _, tr := range ack.TrackResults {
				meta := trackMeta[tr.TrackID]
				ready := tr.Status == "ready"
				if !ready {
					allReady = false
				}
				results = append(results, PreflightTrackResult{
					DeviceID:      deviceID,
					DeviceName:    devNames[deviceID],
					SourceID:      tr.SourceID,
					Label:         meta.Label,
					Ready:         ready,
					ErrorCode:     tr.ErrorCode,
					ErrorMessage:  tr.ErrorMessage,
					ConflictGroup: tr.ConflictGroup,
				})
			}
		}(devID, specs)
	}
	wg.Wait()

	return &PreflightResponse{
		Ready:                allReady,
		TargetAvailable:      targetAvail,
		TargetUnavailableMsg: targetReason,
		Tracks:               results,
	}, nil
}

func (c *Coordinator) StartSession(name, targetID string, tracks []StartTrackRequest, customCommandID string, customExpiresAt *string, durationMs int64) (*protocol.SessionManifest, error) {
	if len(tracks) == 0 {
		return nil, errors.New("at least one track is required")
	}
	target, err := c.Store.GetArchiveTarget(targetID)
	if err != nil || target == nil {
		return nil, errors.New("archive target not found")
	}

	now := time.Now().UTC()
	nowStr := now.Format("2006-01-02T15:04:05.000Z")
	sessionID := protocol.NewID("sess")
	if name == "" {
		name = "录制-" + now.Format("150405")
	}
	dirName := fmt.Sprintf("%s-%s", now.Format("20060102-150405"), archive.SanitizeDirComponent(name, sessionID)+"-"+sessionID[len(sessionID)-6:])

	sessRec := &store.SessionRecord{
		SessionID: sessionID,
		Name:      name,
		DirName:   dirName,
		TargetID:  targetID,
		Status:    "recording",
		CreatedAt: nowStr,
		StartedAt: &nowStr,
	}

	trackRecs := make([]*store.TrackRecord, 0, len(tracks))
	byDev := map[string][]protocol.CommandTrackSpec{}
	for i, req := range tracks {
		dev, _ := c.Store.GetDevice(req.DeviceID)
		devName := req.DeviceID
		srcName := req.SourceID
		if dev != nil {
			devName = dev.DisplayName
			for _, s := range dev.Sources {
				if s.SourceID == req.SourceID {
					srcName = s.Name
					break
				}
			}
		}
		label := req.Label
		if label == "" {
			label = srcName
		}
		trID := protocol.NewID("trk")
		cmdIssued := nowStr
		trackRecs = append(trackRecs, &store.TrackRecord{
			TrackID:         trID,
			SessionID:       sessionID,
			DirName:         fmt.Sprintf("track-%02d", i+1),
			DeviceID:        req.DeviceID,
			DeviceName:      devName,
			SourceID:        req.SourceID,
			SourceName:      srcName,
			Label:           label,
			RecordingStatus: "preparing",
			ArchiveStatus:   "pending",
			CommandIssuedAt: &cmdIssued,
		})
		byDev[req.DeviceID] = append(byDev[req.DeviceID], protocol.CommandTrackSpec{
			TrackID:  trID,
			SourceID: req.SourceID,
			Label:    label,
		})
	}

	if err := c.Store.CreateSession(sessRec, trackRecs); err != nil {
		return nil, err
	}

	// Warn if target is currently offline (do NOT block recording!)
	if avail, reason := c.Archive.CheckTarget(target); !avail {
		sID := sessionID
		_ = c.Store.InsertAnomaly(&sID, &protocol.ManifestAnomaly{
			Code:         "target_offline_at_start",
			Severity:     "warning",
			Message:      fmt.Sprintf("归档目标当前不可用（%s），原片将暂存录制设备本地待恢复后自动上传", reason),
			StartedAtUTC: nowStr,
		})
	}

	// Pre-recording NTP clock sync per participating device
	for devID := range byDev {
		sID := sessionID
		c.sendClockPing(devID, &sID, "pre")
	}

	expiresStr := now.Add(30 * time.Second).Format("2006-01-02T15:04:05.000Z")
	if customExpiresAt != nil && *customExpiresAt != "" {
		expiresStr = *customExpiresAt
	}

	// Parallel Start dispatch grouped by device
	var wg sync.WaitGroup
	for devID, specs := range byDev {
		wg.Add(1)
		go func(deviceID string, devSpecs []protocol.CommandTrackSpec) {
			defer wg.Done()
			cmdID := customCommandID
			if cmdID == "" {
				cmdID = protocol.NewID("cmd")
			}
			cmd := protocol.HubCommand{
				CommandID:    cmdID,
				SessionID:    sessionID,
				Kind:         "start",
				DurationMs:   durationMs,
				IssuedAtUTC:  nowStr,
				ExpiresAtUTC: expiresStr,
				TargetID:     targetID,
				Tracks:       devSpecs,
				Reason:       "user_requested",
			}
			if _, err := c.sendCommandWaitAck(deviceID, cmd, 32*time.Second); err != nil {
				// Mark device's tracks failed (other devices continue!)
				code := "start_dispatch_failed"
				msg := err.Error()
				for _, sp := range devSpecs {
					if tr, _ := c.Store.GetTrack(sp.TrackID); tr != nil && tr.RecordingStatus == "preparing" {
						tr.RecordingStatus = "failed"
						tr.ArchiveStatus = "no_media"
						tr.ErrorCode = &code
						tr.ErrorMessage = &msg
						_ = c.Store.UpdateTrack(tr)
					}
				}
			}
		}(devID, specs)
	}
	wg.Wait()

	_ = c.Archive.RecomputeSessionAndWriteManifests(sessionID)
	c.Broadcast("session_updated", map[string]string{"sessionId": sessionID})
	manifest, _, err := c.Archive.BuildSessionManifest(sessionID)
	return manifest, err
}

// ReplayCommand sends an explicit command (used by E2E tests for duplicate/expired Start verification)
func (c *Coordinator) SendRawCommand(deviceID string, cmd protocol.HubCommand) (*protocol.AgentCommandAck, error) {
	return c.sendCommandWaitAck(deviceID, cmd, 5*time.Second)
}

func (c *Coordinator) StopSession(sessionID string, trackIDs []string, reason string) (*protocol.SessionManifest, error) {
	sess, err := c.Store.GetSession(sessionID)
	if err != nil || sess == nil {
		return nil, errors.New("session not found")
	}
	now := time.Now().UTC()
	nowStr := now.Format("2006-01-02T15:04:05.000Z")
	if reason == "" {
		reason = "user_requested"
	}

	// Full session stop records stopRequestedAt immediately
	if len(trackIDs) == 0 {
		_ = c.Store.UpdateSessionStatus(sessionID, "stopping", nil, nil, &nowStr)
	}

	filter := map[string]bool{}
	for _, id := range trackIDs {
		filter[id] = true
	}

	tracks, err := c.Store.ListSessionTracks(sessionID)
	if err != nil {
		return nil, err
	}

	byDev := map[string][]protocol.CommandTrackSpec{}
	for _, tr := range tracks {
		if len(filter) > 0 && !filter[tr.TrackID] {
			continue
		}
		if tr.RecordingStatus == "recording" || tr.RecordingStatus == "preparing" || tr.RecordingStatus == "unknown" || tr.RecordingStatus == "stop_pending" || tr.RecordingStatus == "stopping" {
			byDev[tr.DeviceID] = append(byDev[tr.DeviceID], protocol.CommandTrackSpec{
				TrackID:  tr.TrackID,
				SourceID: tr.SourceID,
				Label:    tr.Label,
			})
		}
	}

	var wg sync.WaitGroup
	for devID, specs := range byDev {
		wg.Add(1)
		go func(deviceID string, devSpecs []protocol.CommandTrackSpec) {
			defer wg.Done()
			// Post-recording NTP clock sync
			sID := sessionID
			c.sendClockPing(deviceID, &sID, "post")

			cmd := protocol.HubCommand{
				CommandID:    protocol.NewID("cmd"),
				SessionID:    sessionID,
				Kind:         "stop",
				IssuedAtUTC:  nowStr,
				ExpiresAtUTC: now.Add(5 * time.Minute).Format("2006-01-02T15:04:05.000Z"),
				TargetID:     sess.TargetID,
				Tracks:       devSpecs,
				Reason:       reason,
			}
			if _, err := c.sendCommandWaitAck(deviceID, cmd, 8*time.Second); err != nil {
				// Device offline -> mark stop_pending so reconnect reconciler re-sends Stop
				for _, sp := range devSpecs {
					if tr, _ := c.Store.GetTrack(sp.TrackID); tr != nil && tr.RecordingStatus != "ended" {
						tr.RecordingStatus = "stop_pending"
						_ = c.Store.UpdateTrack(tr)
					}
				}
			}
		}(devID, specs)
	}
	wg.Wait()

	_ = c.Archive.RecomputeSessionAndWriteManifests(sessionID)
	c.Broadcast("session_updated", map[string]string{"sessionId": sessionID})
	manifest, _, err := c.Archive.BuildSessionManifest(sessionID)
	return manifest, err
}

func (c *Coordinator) AddMarker(sessionID, source string, trackID *string, label string, note *string, metadata map[string]any) (*protocol.MarkerRecord, error) {
	sess, err := c.Store.GetSession(sessionID)
	if err != nil || sess == nil {
		return nil, errors.New("session not found")
	}
	if source != "external" {
		source = "manual"
	}
	if label == "" {
		label = "标记"
	}
	now := time.Now().UTC()
	var relMs int64
	if sess.StartedAt != nil {
		if st, err := protocol.ParseUTC(*sess.StartedAt); err == nil {
			relMs = now.Sub(st).Milliseconds()
			if relMs < 0 {
				relMs = 0
			}
		}
	}
	m := &protocol.MarkerRecord{
		MarkerID:     protocol.NewID("mrk"),
		RelativeMs:   relMs,
		CreatedAtUTC: now.Format("2006-01-02T15:04:05.000Z"),
		Source:       source,
		TrackID:      trackID,
		Label:        label,
		Note:         note,
		Metadata:     metadata,
	}
	if err := c.Store.InsertMarker(sessionID, m); err != nil {
		return nil, err
	}
	_ = c.Archive.RecomputeSessionAndWriteManifests(sessionID)
	c.Broadcast("marker_added", map[string]any{"sessionId": sessionID, "marker": m})
	return m, nil
}

func intersectCaps(a, b []string) []string {
	set := map[string]bool{}
	for _, x := range b {
		set[x] = true
	}
	var out []string
	for _, x := range a {
		if set[x] {
			out = append(out, x)
		}
	}
	return out
}
