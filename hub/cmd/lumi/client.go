package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/lumi-dock/lumi-dock/hub/internal/desktop"
)

var idPattern = regexp.MustCompile(`^[a-zA-Z0-9_-][a-zA-Z0-9_.-]*$`)

func validID(id string) bool { return idPattern.MatchString(id) }

type client struct {
	base, token, tokenPath string
	http                   *http.Client
}

func endpoint(addr string) (*url.URL, bool, error) {
	u, err := url.Parse(strings.TrimSuffix(addr, "/"))
	if err != nil || u.Hostname() == "" || u.User != nil || u.Path != "" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return nil, false, invalid("地址格式应为 https://主机:端口，不能包含路径、凭据或查询参数")
	}
	loopback := net.ParseIP(u.Hostname()).IsLoopback() || u.Hostname() == "localhost"
	if u.Scheme != "https" && !(loopback && u.Scheme == "http") {
		return nil, false, invalid("跨机连接请使用 HTTPS")
	}
	return u, loopback, nil
}

func newClient(addr, ca string, local, login bool) (*client, error) {
	u, loopback, err := endpoint(addr)
	if err != nil {
		return nil, err
	}
	// Direct connections only. Never send console credentials to the local Agent or across redirects.
	tr := &http.Transport{}
	c := &client{
		base: u.String(),
		http: &http.Client{
			Transport:     tr,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}
	if local {
		if !loopback || u.Scheme != "http" {
			return nil, invalid("--agent 仅支持本机 HTTP 回环地址")
		}
		c.base += "/local"
		return c, nil
	}
	if u.Scheme == "https" {
		if ca == "" && loopback {
			defaultCA := "data/hub/certs/ca.crt"
			installed := filepath.Join(desktop.Home(), "hub", "certs", "ca.crt")
			if _, err := os.Stat(installed); err == nil && u.Port() == "8443" {
				defaultCA = installed
			}
			if _, err := os.Stat(defaultCA); err == nil {
				ca = defaultCA
			}
		}
		if ca != "" {
			pem, err := os.ReadFile(ca)
			if err != nil {
				return nil, err
			}
			roots := x509.NewCertPool()
			if !roots.AppendCertsFromPEM(pem) {
				return nil, invalid("无法读取 Hub CA 证书")
			}
			tr.TLSClientConfig = &tls.Config{RootCAs: roots}
		}
	}
	if login && loopback {
		return nil, invalid("Hub 本机无需登录，远程登录请指定 --hub")
	}
	if !loopback {
		dir, err := os.UserConfigDir()
		if err != nil {
			return nil, err
		}
		c.tokenPath = filepath.Join(dir, "lumi-dock", fmt.Sprintf("%x.token", sha256.Sum256([]byte(c.base))))
		if !login {
			data, err := os.ReadFile(c.tokenPath)
			if err != nil && !errors.Is(err, os.ErrNotExist) {
				return nil, err
			}
			c.token = strings.TrimSpace(string(data))
		}
	}
	c.base += "/api/v1"
	return c, nil
}

func (c *client) request(ctx context.Context, path string, body any) (*http.Response, error) {
	method := http.MethodGet
	var reader io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		method = http.MethodPost
		if _, ok := body.(rename); ok {
			method = http.MethodPatch
		}
		reader = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, reader)
	if err != nil {
		return nil, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		defer resp.Body.Close()
		var e struct{ Code, Message, Error string }
		_ = json.NewDecoder(io.LimitReader(resp.Body, 65536)).Decode(&e)
		if e.Code == "" {
			e.Code = fmt.Sprintf("http_%d", resp.StatusCode)
		}
		if e.Message == "" {
			e.Message = e.Error
		}
		if e.Message == "" {
			e.Message = resp.Status
		}
		return nil, &problem{1, e.Code, e.Message}
	}
	return resp, nil
}

func (c *client) call(ctx context.Context, path string, body, dest any) error {
	resp, err := c.request(ctx, path, body)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	return json.NewDecoder(resp.Body).Decode(dest)
}

func (c *client) raw(ctx context.Context, path string, body any) (any, error) {
	var data json.RawMessage
	if err := c.call(ctx, path, body, &data); err != nil {
		return nil, err
	}
	return data, nil
}

func (c *client) pair(ctx context.Context, addr, code, fp string) (any, error) {
	u, _, err := endpoint(addr)
	if err != nil {
		return nil, err
	}
	fp = strings.ReplaceAll(fp, ":", "")
	decoded, err := hex.DecodeString(fp)
	if u.Scheme != "https" || err != nil || len(decoded) != 32 || !regexp.MustCompile(`^[0-9]{6}$`).MatchString(code) {
		return nil, invalid("配对需要 Hub HTTPS 地址、6 位配对码和完整的 TLS 指纹")
	}
	// The local Agent compares this pin in its TLS handshake before sending the code.
	var result struct {
		DeviceID       string `json:"deviceId"`
		HubID          string `json:"hubId"`
		HubFingerprint string `json:"hubFingerprint"`
		SASCode        string `json:"sasCode"`
	}
	err = c.call(ctx, "/pair/confirm", object{"hubUrl": u.String(), "pairingCode": code, "expectedFingerprint": fp}, &result)
	if err != nil {
		return nil, err
	}
	return result, nil
}

func (c *client) login(ctx context.Context, name string, diag io.Writer) (any, error) {
	var pending struct{ ClientID, ApprovalCode string }
	if err := c.call(ctx, "/auth/request", object{"label": name}, &pending); err != nil {
		return nil, err
	}
	if !validID(pending.ClientID) || pending.ApprovalCode == "" {
		return nil, errors.New("无效的控制台申请响应")
	}
	json.NewEncoder(diag).Encode(object{"status": "pending", "approvalCode": pending.ApprovalCode, "message": "请在 Hub 本机的设备页核对确认码并批准接入"})
	for {
		if err := pause(ctx, time.Second); err != nil {
			return nil, err
		}
		var r struct{ Status, Token string }
		if err := c.call(ctx, "/auth/poll?clientId="+pending.ClientID, nil, &r); err != nil {
			return nil, err
		}
		if r.Status == "pending" {
			continue
		}
		if r.Status != "approved" || r.Token == "" {
			return nil, errors.New("授权未完成，请重新申请")
		}
		dir := filepath.Dir(c.tokenPath)
		if err := os.MkdirAll(dir, 0700); err != nil {
			return nil, err
		}
		f, err := os.CreateTemp(dir, ".login-*")
		if err != nil {
			return nil, err
		}
		defer os.Remove(f.Name())
		_, writeErr := f.WriteString(r.Token)
		if err := errors.Join(writeErr, f.Close()); err != nil {
			return nil, err
		}
		if err := os.Rename(f.Name(), c.tokenPath); err != nil {
			return nil, err
		}
		return object{"clientId": pending.ClientID, "status": "approved"}, nil
	}
}

func pause(ctx context.Context, d time.Duration) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(d):
		return nil
	}
}
