package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"go/version"
	"html"
	"log"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gorilla/websocket"
	"github.com/lumi-dock/lumi-dock/hub/internal/archive"
	"github.com/lumi-dock/lumi-dock/hub/internal/hub"
	"github.com/lumi-dock/lumi-dock/hub/internal/protocol"
	"github.com/lumi-dock/lumi-dock/hub/internal/store"
	"github.com/lumi-dock/lumi-dock/hub/internal/tlsutil"
	"github.com/lumi-dock/lumi-dock/hub/internal/webui"
)

const consoleCookieName = "lumidock_console_token"

type Server struct {
	Coord      *hub.Coordinator
	TLSBundle  *tlsutil.Bundle
	Insecure   bool
	HTTPSURL   string
	WebDir     string
	wsUpgrader websocket.Upgrader
}

func NewServer(coord *hub.Coordinator, tlsBundle *tlsutil.Bundle, insecure bool, httpsURL, webDir string) *Server {
	return &Server{
		Coord:     coord,
		TLSBundle: tlsBundle,
		Insecure:  insecure,
		HTTPSURL:  httpsURL,
		WebDir:    webDir,
		wsUpgrader: websocket.Upgrader{
			ReadBufferSize:  64 * 1024,
			WriteBufferSize: 64 * 1024,
			CheckOrigin:     func(r *http.Request) bool { return true },
		},
	}
}

func (s *Server) MainHandler() http.Handler {
	mux := http.NewServeMux()

	// Public / onboarding endpoints
	mux.HandleFunc("GET /api/v1/health", s.handleHealth)
	mux.HandleFunc("GET /api/v1/info", s.handleHubInfo)
	mux.HandleFunc("GET /ca.crt", s.handleDownloadCA)

	// Agent pairing & authenticated agent connections
	mux.HandleFunc("POST /api/v1/pair", s.handlePairAgent)
	mux.HandleFunc("GET /ws/agent/control", s.handleAgentControlWS)
	mux.HandleFunc("GET /ws/agent/preview", s.handleAgentPreviewWS)

	// Agent resumable chunked upload endpoints
	mux.HandleFunc("POST /api/v1/uploads/init", s.handleUploadInit)
	mux.HandleFunc("PATCH /api/v1/uploads/{uploadId}", s.handleUploadChunk)
	mux.HandleFunc("POST /api/v1/uploads/{uploadId}/complete", s.handleUploadComplete)

	// Console authentication (public request/poll/redeem + status check)
	mux.HandleFunc("GET /api/v1/auth/me", s.handleAuthMe)
	mux.HandleFunc("POST /api/v1/auth/request", s.handleConsoleAuthRequest)
	mux.HandleFunc("GET /api/v1/auth/poll", s.handleConsoleAuthPoll)
	mux.HandleFunc("POST /api/v1/auth/redeem-qr", s.handleRedeemQR)

	// Hub-local admin endpoints (ONLY loopback 127.0.0.1 / ::1)
	mux.HandleFunc("POST /api/v1/admin/pairing-code", s.requireLocal(s.handleCreatePairingCode))
	mux.HandleFunc("POST /api/v1/admin/qr-invite", s.requireLocal(s.handleCreateQRInvite))
	mux.HandleFunc("GET /api/v1/admin/clients", s.requireLocal(s.handleListConsoleClients))
	mux.HandleFunc("POST /api/v1/admin/clients/{clientId}/approve", s.requireLocal(s.handleApproveConsoleClient))
	mux.HandleFunc("POST /api/v1/admin/clients/{clientId}/revoke", s.requireLocal(s.handleRevokeConsoleClient))
	mux.HandleFunc("POST /api/v1/admin/targets", s.requireLocal(s.handleUpsertTarget))
	mux.HandleFunc("DELETE /api/v1/admin/targets/{targetId}", s.requireLocal(s.handleDeleteTarget))
	mux.HandleFunc("POST /api/v1/admin/devices/{deviceId}/revoke", s.requireLocal(s.handleRevokeDevice))
	mux.HandleFunc("POST /api/v1/admin/devices/{deviceId}/raw-command", s.requireLocal(s.handleRawCommand))

	// Console authenticated endpoints (loopback auto-trusted OR approved mobile token/cookie)
	mux.HandleFunc("GET /api/v1/events", s.requireConsole(s.handleSSE))
	mux.HandleFunc("GET /api/v1/snapshot", s.requireConsole(s.handleSnapshot))
	mux.HandleFunc("GET /api/v1/devices", s.requireConsole(s.handleListDevices))
	mux.HandleFunc("PATCH /api/v1/devices/{deviceId}", s.requireConsole(s.handleRenameDevice))
	mux.HandleFunc("GET /api/v1/targets", s.requireConsole(s.handleListTargets))

	// Preview subscribe/unsubscribe & latest JPEG fetch
	mux.HandleFunc("POST /api/v1/previews/subscribe", s.requireConsole(s.handlePreviewSubscribe))
	mux.HandleFunc("POST /api/v1/previews/unsubscribe", s.requireConsole(s.handlePreviewUnsubscribe))
	mux.HandleFunc("GET /api/v1/previews/{deviceId}/{sourceId}/latest.jpg", s.requireConsole(s.handlePreviewLatest))

	// Session orchestration & markers
	mux.HandleFunc("POST /api/v1/sessions/preflight", s.requireConsole(s.handlePreflight))
	mux.HandleFunc("GET /api/v1/sessions", s.requireConsole(s.handleListSessions))
	mux.HandleFunc("POST /api/v1/sessions", s.requireConsole(s.handleStartSession))
	mux.HandleFunc("GET /api/v1/sessions/{sessionId}", s.requireConsole(s.handleGetSession))
	mux.HandleFunc("POST /api/v1/sessions/{sessionId}/stop", s.requireConsole(s.handleStopSession))
	mux.HandleFunc("POST /api/v1/sessions/{sessionId}/markers", s.requireConsole(s.handleAddMarker))
	mux.HandleFunc("GET /api/v1/sessions/{sessionId}/markers", s.requireConsole(s.handleGetMarkers))

	mux.HandleFunc("GET /api/v1/sessions/{sessionId}/tracks/{trackId}/media/{segmentId}", s.requireConsole(s.handleMedia))

	// Static Vue 3 SPA console
	mux.Handle("/", webui.Handler(s.WebDir))

	return withCORS(mux)
}

// OnboardingHTTPHandler serves the lightweight plain-HTTP CA installation & HTTPS redirect page for mobile browsers on an offline LAN.
func (s *Server) OnboardingHTTPHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /ca.crt", s.handleDownloadCA)
	mux.HandleFunc("GET /api/v1/health", s.handleHealth)
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		fp := ""
		if s.TLSBundle != nil {
			fp = tlsutil.FormatFingerprint(s.TLSBundle.CAFingerprint)
		}
		targetURL := s.HTTPSURL
		if targetURL == "" {
			targetURL = "https://" + r.Host
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprintf(w, `<!doctype html>
<html lang="zh-CN">
<head>
<meta charset="utf-8" />
<meta name="viewport" content="width=device-width,initial-scale=1" />
<title>lumi-dock 离线局域网证书引导</title>
<style>
  body { font-family: -apple-system, BlinkMacSystemFont, "Segoe UI", sans-serif; background:#0f172a; color:#e2e8f0; margin:0; padding:24px; line-height:1.6; }
  .card { max-width:520px; margin:0 auto; background:#1e293b; border:1px solid #334155; border-radius:16px; padding:24px; }
  h1 { margin:0 0 8px; font-size:22px; }
  .muted { color:#94a3b8; font-size:14px; }
  .btn { display:block; text-align:center; padding:14px 18px; border-radius:12px; font-weight:600; text-decoration:none; margin:14px 0; }
  .primary { background:#38bdf8; color:#0f172a; }
  .secondary { background:#334155; color:#f8fafc; }
  code { display:block; background:#0f172a; padding:10px; border-radius:8px; font-size:12px; word-break:break-all; color:#7dd3fc; }
  ol { padding-left:20px; font-size:14px; color:#cbd5e1; }
</style>
</head>
<body>
<div class="card">
  <h1>lumi-dock 本地安全连接</h1>
  <p class="muted">离线局域网首次使用手机浏览器访问 HTTPS 控制台时，建议安装本 Hub 的本地根证书（仅此设备局域网有效）。</p>
  <a class="btn primary" href="/ca.crt">1. 下载本机根证书 (lumi-dock-ca.crt)</a>
  <ol>
    <li><strong>iOS</strong>：下载描述文件 → 设置 → 已下载描述文件 → 安装 → 设置 → 通用 → 关于本机 → 证书信任设置 → 启用完全信任。</li>
    <li><strong>Android</strong>：设置 → 安全 → 加密与凭据 → 安装证书 → CA 证书，选择刚下载的 <code>lumi-dock-ca.crt</code>。</li>
  </ol>
  <p class="muted">CA 指纹（SHA-256）：</p>
  <code>%s</code>
  <a class="btn secondary" href="%s">2. 前往 HTTPS 控制台 →</a>
</div>
</body>
</html>`, html.EscapeString(fp), html.EscapeString(targetURL))
	})
	return mux
}

func withCORS(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Native clients do not send Origin. Browser controls must be same-origin.
		scheme := "http"
		if r.TLS != nil {
			scheme = "https"
		}
		origin := r.Header.Get("Origin")
		host, _, _ := net.SplitHostPort(r.Host)
		if (origin != "" && origin != scheme+"://"+r.Host) || (isLoopbackRequest(r) && host != "localhost" && !net.ParseIP(host).IsLoopback()) {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		w.Header().Set("Cross-Origin-Resource-Policy", "same-origin")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Referrer-Policy", "no-referrer")
		next.ServeHTTP(w, r)
	})
}

func isLoopbackRequest(r *http.Request) bool {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	ip := net.ParseIP(strings.Trim(host, "[]"))
	return ip != nil && ip.IsLoopback()
}

func (s *Server) extractConsoleToken(r *http.Request) string {
	if auth := r.Header.Get("Authorization"); strings.HasPrefix(auth, "Bearer ") {
		return strings.TrimSpace(strings.TrimPrefix(auth, "Bearer "))
	}
	if ck, err := r.Cookie(consoleCookieName); err == nil && ck.Value != "" {
		return ck.Value
	}
	if q := r.URL.Query().Get("token"); q != "" {
		return q
	}
	return ""
}

func (s *Server) requireLocal(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !isLoopbackRequest(r) {
			writeError(w, http.StatusForbidden, "local_only", "此管理操作仅允许在 Hub 本机（127.0.0.1）执行")
			return
		}
		next(w, r)
	}
}

func (s *Server) requireConsole(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if isLoopbackRequest(r) {
			next(w, r)
			return
		}
		tok := s.extractConsoleToken(r)
		client, err := s.Coord.Store.AuthenticateConsoleToken(tok)
		if err != nil || client == nil {
			writeError(w, http.StatusUnauthorized, "console_unauthorized", "需要经过 Hub 本机批准后才能访问控制台")
			return
		}
		next(w, r)
	}
}

func (s *Server) authenticateAgentRequest(r *http.Request) (*store.DeviceRecord, error) {
	deviceID := r.Header.Get("X-Device-Id")
	token := r.Header.Get("X-Device-Token")
	if deviceID == "" {
		deviceID = r.URL.Query().Get("deviceId")
	}
	if token == "" {
		if auth := r.Header.Get("Authorization"); strings.HasPrefix(auth, "Bearer ") {
			token = strings.TrimSpace(strings.TrimPrefix(auth, "Bearer "))
		}
	}
	if token == "" {
		token = r.URL.Query().Get("token")
	}
	if deviceID == "" || token == "" {
		return nil, errors.New("missing agent credentials")
	}
	dev, err := s.Coord.Store.AuthenticateDevice(deviceID, token)
	if err != nil || dev == nil {
		return nil, errors.New("invalid or revoked device credentials")
	}
	return dev, nil
}

// Handlers

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":             true,
		"hubId":          s.Coord.HubID,
		"hubVersion":     hub.HubVersion,
		"protocolMajor":  protocol.ProtocolMajor,
		"insecureHttp":   s.Insecure,
		"serverTimeUtc":  protocol.NowUTC(),
		"hubFingerprint": s.Coord.ServerFingerprint,
	})
}

func (s *Server) handleHubInfo(w http.ResponseWriter, r *http.Request) {
	caFP := ""
	if s.TLSBundle != nil {
		caFP = s.TLSBundle.CAFingerprint
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"timedRecording": true,
		"hubId":          s.Coord.HubID,
		"hubVersion":     hub.HubVersion,
		"protocolMajor":  protocol.ProtocolMajor,
		"scheme":         s.Coord.Scheme,
		"publicUrl":      s.Coord.PublicURL,
		"hubFingerprint": s.Coord.ServerFingerprint,
		"caFingerprint":  caFP,
		"isLocal":        isLoopbackRequest(r),
	})
}

func (s *Server) handleDownloadCA(w http.ResponseWriter, r *http.Request) {
	if s.TLSBundle == nil || len(s.TLSBundle.CACertPEM) == 0 {
		writeError(w, http.StatusNotFound, "tls_disabled", "当前以明文模式运行，未生成本地 CA")
		return
	}
	w.Header().Set("Content-Type", "application/x-x509-ca-cert")
	w.Header().Set("Content-Disposition", `attachment; filename="lumi-dock-ca.crt"`)
	_, _ = w.Write(s.TLSBundle.CACertPEM)
}

func (s *Server) handlePairAgent(w http.ResponseWriter, r *http.Request) {
	var req hub.PairAgentRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "bad_json", err.Error())
		return
	}
	resp, err := s.Coord.PairAgent(req)
	if err != nil {
		writeError(w, http.StatusForbidden, "pair_failed", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleAgentControlWS(w http.ResponseWriter, r *http.Request) {
	dev, err := s.authenticateAgentRequest(r)
	if err != nil {
		writeError(w, http.StatusUnauthorized, "unauthorized", err.Error())
		return
	}
	ws, err := s.wsUpgrader.Upgrade(w, r, nil)
	if err != nil {
		log.Printf("[api] ws upgrade control failed: %v", err)
		return
	}
	s.Coord.HandleAgentControlWS(dev, ws)
}

func (s *Server) handleAgentPreviewWS(w http.ResponseWriter, r *http.Request) {
	dev, err := s.authenticateAgentRequest(r)
	if err != nil {
		writeError(w, http.StatusUnauthorized, "unauthorized", err.Error())
		return
	}
	ws, err := s.wsUpgrader.Upgrade(w, r, nil)
	if err != nil {
		log.Printf("[api] ws upgrade preview failed: %v", err)
		return
	}
	defer ws.Close()

	for {
		_ = ws.SetReadDeadline(time.Now().Add(90 * time.Second))
		mt, data, err := ws.ReadMessage()
		if err != nil {
			return
		}
		if mt != websocket.BinaryMessage {
			continue
		}
		hdr, img, err := protocol.DecodePreviewFrame(data)
		if err != nil {
			continue
		}
		s.Coord.Preview.PutFrame(dev.DeviceID, hdr, img)
	}
}

// Chunked Uploads

func (s *Server) handleUploadInit(w http.ResponseWriter, r *http.Request) {
	dev, err := s.authenticateAgentRequest(r)
	if err != nil {
		writeError(w, http.StatusUnauthorized, "unauthorized", err.Error())
		return
	}
	var req protocol.UploadInitRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "bad_json", err.Error())
		return
	}
	// Verify track belongs to this authenticated device
	tr, _ := s.Coord.Store.GetTrack(req.TrackID)
	if tr == nil || tr.DeviceID != dev.DeviceID {
		writeError(w, http.StatusForbidden, "track_device_mismatch", "track does not belong to authenticated device")
		return
	}
	resp, err := s.Coord.Archive.InitUpload(req)
	if err != nil {
		writeError(w, http.StatusBadRequest, "upload_init_failed", err.Error())
		return
	}
	status := http.StatusOK
	if resp.Status == "conflict" {
		status = http.StatusConflict
	} else if resp.Status == "target_unavailable" {
		status = http.StatusServiceUnavailable
	}
	writeJSON(w, status, resp)
}

func (s *Server) handleUploadChunk(w http.ResponseWriter, r *http.Request) {
	if _, err := s.authenticateAgentRequest(r); err != nil {
		writeError(w, http.StatusUnauthorized, "unauthorized", err.Error())
		return
	}
	uploadID := r.PathValue("uploadId")
	offStr := r.Header.Get("X-Upload-Offset")
	if offStr == "" {
		offStr = r.URL.Query().Get("offset")
	}
	offset, err := strconv.ParseInt(offStr, 10, 64)
	if err != nil || offset < 0 {
		writeError(w, http.StatusBadRequest, "bad_offset", "invalid X-Upload-Offset")
		return
	}
	resp, err := s.Coord.Archive.WriteChunk(uploadID, offset, r.Body)
	if errors.Is(err, archive.ErrOffsetMismatch) {
		writeJSON(w, http.StatusConflict, resp)
		return
	}
	if errors.Is(err, archive.ErrTargetUnavailable) {
		writeError(w, http.StatusServiceUnavailable, "target_unavailable", err.Error())
		return
	}
	if errors.Is(err, archive.ErrUploadNotFound) {
		writeError(w, http.StatusNotFound, "not_found", err.Error())
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "chunk_write_failed", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleUploadComplete(w http.ResponseWriter, r *http.Request) {
	if _, err := s.authenticateAgentRequest(r); err != nil {
		writeError(w, http.StatusUnauthorized, "unauthorized", err.Error())
		return
	}
	uploadID := r.PathValue("uploadId")
	resp, err := s.Coord.Archive.CompleteUpload(uploadID)
	if errors.Is(err, archive.ErrUploadNotFound) {
		writeError(w, http.StatusNotFound, "not_found", err.Error())
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "upload_complete_failed", err.Error())
		return
	}
	status := http.StatusOK
	switch resp.Status {
	case "conflict":
		status = http.StatusConflict
	case "checksum_mismatch":
		status = http.StatusUnprocessableEntity
	case "target_unavailable":
		status = http.StatusServiceUnavailable
	}
	writeJSON(w, status, resp)
}

// Console Auth

func (s *Server) handleAuthMe(w http.ResponseWriter, r *http.Request) {
	if isLoopbackRequest(r) {
		writeJSON(w, http.StatusOK, map[string]any{
			"authorized": true,
			"isLocal":    true,
			"clientId":   "local_hub_admin",
			"label":      "Hub 本机控制台",
		})
		return
	}
	tok := s.extractConsoleToken(r)
	client, _ := s.Coord.Store.AuthenticateConsoleToken(tok)
	if client == nil {
		writeJSON(w, http.StatusOK, map[string]any{
			"authorized": false,
			"isLocal":    false,
		})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"authorized": true,
		"isLocal":    false,
		"clientId":   client.ClientID,
		"label":      client.Label,
	})
}

func (s *Server) handleConsoleAuthRequest(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Label string `json:"label"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	client, err := s.Coord.RequestConsoleAccess(body.Label, r.UserAgent())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "auth_request_failed", err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, client)
}

func (s *Server) handleConsoleAuthPoll(w http.ResponseWriter, r *http.Request) {
	clientID := r.URL.Query().Get("clientId")
	if clientID == "" {
		writeError(w, http.StatusBadRequest, "missing_client_id", "clientId required")
		return
	}
	status, rawToken, err := s.Coord.PollConsoleApproval(clientID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "poll_failed", err.Error())
		return
	}
	if status == "approved" && rawToken != "" {
		s.setConsoleCookie(w, rawToken)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status": status,
		"token":  rawToken,
	})
}

func (s *Server) handleRedeemQR(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Code string `json:"code"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Code == "" {
		writeError(w, http.StatusBadRequest, "bad_request", "code required")
		return
	}
	clientID, rawToken, ok := s.Coord.RedeemOneTimeQRToken(body.Code)
	if !ok {
		writeError(w, http.StatusForbidden, "invalid_qr", "二维码授权码无效或已过期")
		return
	}
	s.setConsoleCookie(w, rawToken)
	writeJSON(w, http.StatusOK, map[string]any{
		"authorized": true,
		"clientId":   clientID,
		"token":      rawToken,
	})
}

func (s *Server) setConsoleCookie(w http.ResponseWriter, rawToken string) {
	http.SetCookie(w, &http.Cookie{
		Name:     consoleCookieName,
		Value:    rawToken,
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   !s.Insecure,
		MaxAge:   30 * 24 * 3600,
	})
}

// Local-only Admin Endpoints

func (s *Server) handleCreatePairingCode(w http.ResponseWriter, r *http.Request) {
	info, err := s.Coord.CreatePairingCode()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "pairing_code_failed", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, info)
}

func (s *Server) handleCreateQRInvite(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Label string `json:"label"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	code, exp, err := s.Coord.CreateOneTimeQRToken(body.Label)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "qr_failed", err.Error())
		return
	}
	joinURL := fmt.Sprintf("%s/?qr=%s", strings.TrimRight(s.Coord.PublicURL, "/"), code)
	writeJSON(w, http.StatusOK, map[string]any{
		"code":         code,
		"expiresAtUtc": exp,
		"joinUrl":      joinURL,
	})
}

func (s *Server) handleListConsoleClients(w http.ResponseWriter, r *http.Request) {
	clients, err := s.Coord.Store.ListConsoleClients()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "list_failed", err.Error())
		return
	}
	if clients == nil {
		clients = []*store.ConsoleClient{}
	}
	writeJSON(w, http.StatusOK, clients)
}

func (s *Server) handleApproveConsoleClient(w http.ResponseWriter, r *http.Request) {
	clientID := r.PathValue("clientId")
	updated, err := s.Coord.ApproveConsoleClient(clientID)
	if err != nil {
		writeError(w, http.StatusNotFound, "approve_failed", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, updated)
}

func (s *Server) handleRevokeConsoleClient(w http.ResponseWriter, r *http.Request) {
	clientID := r.PathValue("clientId")
	if err := s.Coord.RevokeConsoleClient(clientID); err != nil {
		writeError(w, http.StatusInternalServerError, "revoke_failed", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleUpsertTarget(w http.ResponseWriter, r *http.Request) {
	var body struct {
		TargetID     string `json:"targetId"`
		Name         string `json:"name"`
		Kind         string `json:"kind"`
		RootPath     string `json:"rootPath"`
		SentinelFile string `json:"sentinelFile"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "bad_json", err.Error())
		return
	}
	if body.RootPath == "" || body.Name == "" {
		writeError(w, http.StatusBadRequest, "missing_fields", "name and rootPath are required")
		return
	}
	if body.TargetID == "" {
		body.TargetID = protocol.NewID("tgt")
	}
	if body.Kind != "nas" {
		body.Kind = "local"
	}
	t := &store.ArchiveTarget{
		TargetID:     body.TargetID,
		Name:         body.Name,
		Kind:         body.Kind,
		RootPath:     body.RootPath,
		SentinelFile: body.SentinelFile,
	}
	if err := s.Coord.UpsertTarget(t); err != nil {
		writeError(w, http.StatusInternalServerError, "target_save_failed", err.Error())
		return
	}
	avail, reason := s.Coord.Archive.CheckTarget(t)
	writeJSON(w, http.StatusOK, map[string]any{
		"target":            t,
		"available":         avail,
		"unavailableReason": reason,
	})
}

func (s *Server) handleDeleteTarget(w http.ResponseWriter, r *http.Request) {
	targetID := r.PathValue("targetId")
	if err := s.Coord.DeleteTarget(targetID); err != nil {
		writeError(w, http.StatusInternalServerError, "delete_failed", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleRevokeDevice(w http.ResponseWriter, r *http.Request) {
	deviceID := r.PathValue("deviceId")
	if err := s.Coord.RevokeDevice(deviceID); err != nil {
		writeError(w, http.StatusInternalServerError, "revoke_failed", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleRawCommand(w http.ResponseWriter, r *http.Request) {
	deviceID := r.PathValue("deviceId")
	var cmd protocol.HubCommand
	if err := json.NewDecoder(r.Body).Decode(&cmd); err != nil {
		writeError(w, http.StatusBadRequest, "bad_json", err.Error())
		return
	}
	ack, err := s.Coord.SendRawCommand(deviceID, cmd)
	if err != nil {
		writeError(w, http.StatusBadGateway, "cmd_failed", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, ack)
}

// Console Authenticated Endpoints

func (s *Server) handleSSE(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeError(w, http.StatusInternalServerError, "no_flusher", "streaming unsupported")
		return
	}
	viewerID := r.URL.Query().Get("viewerId")
	if viewerID == "" {
		viewerID = protocol.NewID("view")
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")

	ch := s.Coord.AddSSESubscriber(viewerID)
	defer s.Coord.RemoveSSESubscriber(viewerID)

	// Send initial connected event with viewerId
	initBytes, _ := json.Marshal(map[string]any{"viewerId": viewerID, "serverTimeUtc": protocol.NowUTC()})
	fmt.Fprintf(w, "event: connected\ndata: %s\n\n", initBytes)
	flusher.Flush()

	pingTicker := time.NewTicker(20 * time.Second)
	defer pingTicker.Stop()

	for {
		select {
		case <-r.Context().Done():
			return
		case <-pingTicker.C:
			fmt.Fprintf(w, ": ping %s\n\n", protocol.NowUTC())
			flusher.Flush()
		case ev, open := <-ch:
			if !open {
				return
			}
			b, err := json.Marshal(ev.Data)
			if err != nil {
				continue
			}
			fmt.Fprintf(w, "event: %s\ndata: %s\n\n", ev.Event, b)
			flusher.Flush()
		}
	}
}

func (s *Server) handleSnapshot(w http.ResponseWriter, r *http.Request) {
	devices, err := s.Coord.ListDeviceViews()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "snapshot_failed", err.Error())
		return
	}
	targets, err := s.Coord.Archive.ListTargetSummaries()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "snapshot_failed", err.Error())
		return
	}
	sessRecs, err := s.Coord.Store.ListSessions()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "snapshot_failed", err.Error())
		return
	}
	manifests := make([]*protocol.SessionManifest, 0, len(sessRecs))
	for _, sr := range sessRecs {
		if m, _, err := s.Coord.Archive.BuildSessionManifest(sr.SessionID); err == nil && m != nil {
			manifests = append(manifests, m)
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"hubId":         s.Coord.HubID,
		"serverTimeUtc": protocol.NowUTC(),
		"isLocal":       isLoopbackRequest(r),
		"devices":       devices,
		"targets":       targets,
		"sessions":      manifests,
		"previews":      s.Coord.Preview.ListLatestMeta(),
	})
}

func (s *Server) handleListDevices(w http.ResponseWriter, r *http.Request) {
	devices, err := s.Coord.ListDeviceViews()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "devices_failed", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, devices)
}

func (s *Server) handleRenameDevice(w http.ResponseWriter, r *http.Request) {
	deviceID := r.PathValue("deviceId")
	var body struct {
		DisplayName string `json:"displayName"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil || strings.TrimSpace(body.DisplayName) == "" {
		writeError(w, http.StatusBadRequest, "bad_request", "displayName required")
		return
	}
	if err := s.Coord.Store.RenameDevice(deviceID, strings.TrimSpace(body.DisplayName)); err != nil {
		writeError(w, http.StatusInternalServerError, "rename_failed", err.Error())
		return
	}
	s.Coord.Broadcast("devices_updated", map[string]string{"deviceId": deviceID})
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleListTargets(w http.ResponseWriter, r *http.Request) {
	// Never leak raw disk paths to remote browsers; only include rootPath for Hub loopback!
	summaries, err := s.Coord.Archive.ListTargetSummaries()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "targets_failed", err.Error())
		return
	}
	if !isLoopbackRequest(r) {
		writeJSON(w, http.StatusOK, summaries)
		return
	}
	rawTargets, _ := s.Coord.Store.ListArchiveTargets()
	byID := map[string]*store.ArchiveTarget{}
	for _, t := range rawTargets {
		byID[t.TargetID] = t
	}
	enriched := make([]map[string]any, 0, len(summaries))
	for _, sum := range summaries {
		item := map[string]any{
			"targetId":          sum.TargetID,
			"name":              sum.Name,
			"kind":              sum.Kind,
			"available":         sum.Available,
			"unavailableReason": sum.UnavailableReason,
		}
		if raw := byID[sum.TargetID]; raw != nil {
			item["rootPath"] = raw.RootPath
			item["sentinelFile"] = raw.SentinelFile
		}
		enriched = append(enriched, item)
	}
	writeJSON(w, http.StatusOK, enriched)
}

// Preview handlers

func (s *Server) handlePreviewSubscribe(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ViewerID string `json:"viewerId"`
		DeviceID string `json:"deviceId"`
		SourceID string `json:"sourceId"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.ViewerID == "" || body.DeviceID == "" || body.SourceID == "" {
		writeError(w, http.StatusBadRequest, "bad_request", "viewerId, deviceId, sourceId required")
		return
	}
	s.Coord.Preview.Subscribe(body.ViewerID, body.DeviceID, body.SourceID)
	writeJSON(w, http.StatusOK, map[string]any{"subscribed": true})
}

func (s *Server) handlePreviewUnsubscribe(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ViewerID string `json:"viewerId"`
		DeviceID string `json:"deviceId"`
		SourceID string `json:"sourceId"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.ViewerID == "" {
		writeError(w, http.StatusBadRequest, "bad_request", "viewerId required")
		return
	}
	if body.DeviceID == "" || body.SourceID == "" {
		s.Coord.Preview.UnsubscribeViewer(body.ViewerID)
	} else {
		s.Coord.Preview.Unsubscribe(body.ViewerID, body.DeviceID, body.SourceID)
	}
	writeJSON(w, http.StatusOK, map[string]any{"subscribed": false})
}

func (s *Server) handlePreviewLatest(w http.ResponseWriter, r *http.Request) {
	deviceID := r.PathValue("deviceId")
	sourceID := r.PathValue("sourceId")
	f := s.Coord.Preview.GetLatest(deviceID, sourceID)
	if f == nil {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	w.Header().Set("Content-Type", f.Header.MimeType)
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Captured-At-Utc", f.Header.CapturedAtUTC)
	w.Header().Set("X-Frame-Seq", strconv.FormatUint(f.Header.Seq, 10))
	_, _ = w.Write(f.Data)
}

// Session & Marker handlers

func (s *Server) handlePreflight(w http.ResponseWriter, r *http.Request) {
	var body struct {
		TargetID string                  `json:"targetId"`
		Tracks   []hub.StartTrackRequest `json:"tracks"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "bad_json", err.Error())
		return
	}
	resp, err := s.Coord.PreflightSession(body.TargetID, body.Tracks)
	if err != nil {
		writeError(w, http.StatusBadRequest, "preflight_failed", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleListSessions(w http.ResponseWriter, r *http.Request) {
	recs, err := s.Coord.Store.ListSessions()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "list_sessions_failed", err.Error())
		return
	}
	out := make([]*protocol.SessionManifest, 0, len(recs))
	for _, sr := range recs {
		if m, _, err := s.Coord.Archive.BuildSessionManifest(sr.SessionID); err == nil && m != nil {
			out = append(out, m)
		}
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) handleStartSession(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Name         string                  `json:"name"`
		TargetID     string                  `json:"targetId"`
		Tracks       []hub.StartTrackRequest `json:"tracks"`
		DurationMs   int64                   `json:"durationMs"`
		CommandID    string                  `json:"commandId,omitempty"`
		ExpiresAtUTC *string                 `json:"expiresAtUtc,omitempty"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "bad_json", err.Error())
		return
	}
	if body.DurationMs != 0 {
		if body.DurationMs < 1000 || body.DurationMs > 86400000 {
			writeError(w, 400, "invalid_duration", "定时录制范围为 1 秒至 24 小时")
			return
		}
		for _, t := range body.Tracks {
			d, _ := s.Coord.Store.GetDevice(t.DeviceID)
			if d == nil || version.Compare("go"+d.AgentVersion, "go0.2.0") < 0 {
				writeError(w, 400, "unsupported_timer", "请更新录制端后使用定时录制")
				return
			}
		}
	}
	manifest, err := s.Coord.StartSession(body.Name, body.TargetID, body.Tracks, body.CommandID, body.ExpiresAtUTC, body.DurationMs)
	if err != nil {
		writeError(w, http.StatusBadRequest, "start_session_failed", err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, manifest)
}

func (s *Server) handleGetSession(w http.ResponseWriter, r *http.Request) {
	sessionID := r.PathValue("sessionId")
	manifest, markers, err := s.Coord.Archive.BuildSessionManifest(sessionID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "get_session_failed", err.Error())
		return
	}
	if manifest == nil {
		writeError(w, http.StatusNotFound, "not_found", "session not found")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"session": manifest,
		"markers": markers,
	})
}

func (s *Server) handleStopSession(w http.ResponseWriter, r *http.Request) {
	sessionID := r.PathValue("sessionId")
	var body struct {
		TrackIDs []string `json:"trackIds"`
		Reason   string   `json:"reason"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	manifest, err := s.Coord.StopSession(sessionID, body.TrackIDs, body.Reason)
	if err != nil {
		writeError(w, http.StatusBadRequest, "stop_failed", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, manifest)
}

func (s *Server) handleAddMarker(w http.ResponseWriter, r *http.Request) {
	sessionID := r.PathValue("sessionId")
	var body struct {
		Source   string         `json:"source"`
		TrackID  *string        `json:"trackId"`
		Label    string         `json:"label"`
		Note     *string        `json:"note"`
		Metadata map[string]any `json:"metadata"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "bad_json", err.Error())
		return
	}
	m, err := s.Coord.AddMarker(sessionID, body.Source, body.TrackID, body.Label, body.Note, body.Metadata)
	if err != nil {
		writeError(w, http.StatusBadRequest, "marker_failed", err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, m)
}

func (s *Server) handleGetMarkers(w http.ResponseWriter, r *http.Request) {
	sessionID := r.PathValue("sessionId")
	_, markers, err := s.Coord.Archive.BuildSessionManifest(sessionID)
	if err != nil || markers == nil {
		writeError(w, http.StatusNotFound, "not_found", "session not found")
		return
	}
	writeJSON(w, http.StatusOK, markers)
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, code, msg string) {
	writeJSON(w, status, map[string]string{
		"code":    code,
		"message": msg,
	})
}
