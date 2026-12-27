package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/lumi-dock/lumi-dock/hub/internal/protocol"
)

type selection struct {
	DeviceID string `json:"deviceId"`
	SourceID string `json:"sourceId"`
}

func (c *client) capture(ctx context.Context, cmd string, specs []string, target, name, path string, duration time.Duration) (any, error) {
	if len(specs) == 0 {
		return nil, invalid("至少需要一路 --track DEVICE:SOURCE")
	}
	selected := make(map[selection]bool)
	tracks := make([]selection, 0, len(specs))
	for _, s := range specs {
		dev, src, _ := strings.Cut(s, ":")
		t := selection{dev, src}
		if !validID(dev) || !validID(src) || selected[t] {
			return nil, invalid("--track 格式应为 DEVICE:SOURCE，不能重复")
		}
		selected[t] = true
		tracks = append(tracks, t)
	}
	if cmd == "preview" {
		if len(tracks) != 1 || path == "" {
			return nil, invalid("预览需要一路 --track 和 --out 文件名")
		}
		return c.preview(ctx, tracks[0], path)
	}
	if !validID(target) {
		return nil, invalid("无效的 --target")
	}
	body := object{"targetId": target, "tracks": tracks}
	var raw json.RawMessage
	if err := c.call(ctx, "/sessions/preflight", body, &raw); err != nil {
		return nil, err
	}
	var check struct {
		Ready  bool `json:"ready"`
		Tracks []struct {
			selection
			Ready bool
		}
	}
	if err := json.Unmarshal(raw, &check); err != nil {
		return nil, err
	}
	for _, t := range check.Tracks {
		if t.Ready {
			delete(selected, t.selection)
		}
	}
	if !check.Ready || len(selected) > 0 || len(check.Tracks) != len(tracks) {
		return raw, incomplete("not_ready", "部分画面未就绪，未开录")
	}
	if cmd == "preflight" {
		return raw, nil
	}
	if duration > 0 {
		var info struct{ TimedRecording bool }
		if err := c.call(ctx, "/info", nil, &info); err != nil {
			return nil, err
		}
		if !info.TimedRecording {
			return nil, incomplete("unsupported_timer", "当前 Hub 不支持定时录制")
		}
		body["durationMs"] = duration.Milliseconds()
	}
	body["name"] = name
	var m protocol.SessionManifest
	if err := c.call(ctx, "/sessions", body, &m); err != nil {
		return nil, err
	}
	if m.SessionID == "" || len(m.Tracks) != len(tracks) {
		return m, incomplete("start_unconfirmed", "开录结果不完整，请查询 sessions")
	}
	for _, t := range m.Tracks {
		if t.RecordingStatus != "recording" {
			return m, incomplete("start_incomplete", "部分画面未确认开录，请保留 sessionId 并检查逐轨状态")
		}
	}
	return m, nil
}

type detail struct {
	Session protocol.SessionManifest `json:"session"`
	Markers json.RawMessage          `json:"markers"`
}

func (c *client) session(ctx context.Context, cmd, id, track, label, note string) (any, error) {
	path := "/sessions/" + id
	var d detail
	if cmd == "status" || cmd == "wait" || track != "" {
		if err := c.call(ctx, path, nil, &d); err != nil {
			return nil, err
		}
		if d.Session.SessionID != id {
			return nil, errors.New("Hub 返回的会话 ID 不一致")
		}
		if track != "" {
			found := false
			for _, t := range d.Session.Tracks {
				if t.TrackID == track {
					found = true
					break
				}
			}
			if !found {
				return nil, invalid("指定轨道不属于此会话")
			}
		}
	}
	switch cmd {
	case "status":
		return d, nil
	case "mark":
		body := object{"source": "external", "label": label, "note": note}
		if track != "" {
			body["trackId"] = track
		}
		return c.raw(ctx, path+"/markers", body)
	case "stop":
		ids := []string{}
		if track != "" {
			ids = append(ids, track)
		}
		var m protocol.SessionManifest
		if err := c.call(ctx, path+"/stop", object{"trackIds": ids, "reason": "user_requested"}, &m); err != nil {
			return nil, err
		}
		confirmed := false
		for _, t := range m.Tracks {
			if track != "" && track != t.TrackID {
				continue
			}
			switch t.RecordingStatus {
			case "ended", "early_stopped", "revoked", "local_stopped", "failed", "rejected":
				confirmed = true
			default:
				return m, incomplete("stop_pending", "停录尚未确认，请查询 status")
			}
		}
		if !confirmed || m.SessionID != id {
			return m, incomplete("stop_unconfirmed", "未找到停录结果，请查询 status")
		}
		return m, nil
	}
	return c.waitForArchive(ctx, path, d)
}

func (c *client) waitForArchive(ctx context.Context, path string, d detail) (any, error) {
	for {
		m := d.Session
		for _, t := range m.Tracks {
			if t.ArchiveStatus == "conflict" {
				return d, incomplete("archive_conflict", "存在归档冲突，请检查分段")
			}
		}
		switch m.Status {
		case "completed", "completed_with_issues", "failed":
			if m.Status == "completed" && m.Summary.TotalTracks > 0 && m.Summary.ArchivedTracks == m.Summary.TotalTracks {
				return d, nil
			}
			return d, incomplete("session_issues", "会话结束但有异常，请检查逐轨状态和归档数量")
		}
		if err := pause(ctx, time.Second); err != nil {
			return d, err
		}
		var next detail
		if err := c.call(ctx, path, nil, &next); err != nil {
			return d, err
		}
		if next.Session.SessionID != m.SessionID {
			return d, errors.New("Hub 返回的会话 ID 不一致")
		}
		d = next
	}
}

func (c *client) preview(ctx context.Context, t selection, path string) (any, error) {
	body := object{"deviceId": t.DeviceID, "sourceId": t.SourceID, "viewerId": protocol.NewID("cli")}
	defer func() {
		// A timed-out capture must still release its own subscription.
		cleanup, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_, _ = c.raw(cleanup, "/previews/unsubscribe", body)
	}()
	if _, err := c.raw(ctx, "/previews/subscribe", body); err != nil {
		return nil, err
	}
	for {
		res, err := c.request(ctx, "/previews/"+t.DeviceID+"/"+t.SourceID+"/latest.jpg", nil)
		if err != nil {
			return nil, err
		}
		if res.StatusCode == http.StatusNoContent {
			res.Body.Close()
			if err := pause(ctx, 250*time.Millisecond); err != nil {
				return nil, err
			}
			continue
		}
		defer res.Body.Close()
		if res.Header.Get("Content-Type") != "image/jpeg" {
			return nil, errors.New("预览不是 JPEG")
		}
		f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
		if err != nil {
			return nil, err
		}
		n, copyErr := io.Copy(f, res.Body)
		if err := errors.Join(copyErr, f.Close()); err != nil {
			os.Remove(path)
			return nil, err
		}
		return object{"path": path, "bytes": n, "capturedAtUtc": res.Header.Get("X-Captured-At-Utc")}, nil
	}
}

type rename struct {
	Name string `json:"displayName"`
}

func (c *client) resolve(ctx context.Context, names string) ([]string, error) {
	var devices []struct {
		DeviceID, DisplayName, EngineKind string
		Revoked, Online                   bool
		Sources                           []protocol.SourceInfo
	}
	if err := c.call(ctx, "/devices", nil, &devices); err != nil {
		return nil, err
	}
	var specs []string
	for _, part := range strings.Split(names, ",") {
		name := strings.TrimSpace(part)
		if name == "" {
			return nil, invalid("设备名不能为空")
		}
		match := -1
		for i, d := range devices {
			if !d.Revoked && (d.DeviceID == name || strings.EqualFold(d.DisplayName, name)) {
				if match >= 0 {
					return nil, invalid("设备名有歧义，请使用设备 ID：" + name)
				}
				match = i
			}
		}
		if match < 0 {
			return nil, invalid("未找到设备：" + name)
		}
		d := devices[match]
		if !d.Online {
			return nil, incomplete("offline", "设备离线："+name)
		}
		primary := "display_primary"
		if d.EngineKind == "mock" {
			primary = "src_mock_display_1"
		}
		found := false
		for _, s := range d.Sources {
			if s.SourceID == primary && s.AllowRecord {
				found = true
				break
			}
		}
		if !found {
			return nil, incomplete("not_authorized", "没有已授权的主屏，请检查本机权限或使用 --track："+name)
		}
		specs = append(specs, d.DeviceID+":"+primary)
	}
	return specs, nil
}
