// lumi-dock manages the local recording agent, optional Hub, and system tray.
// The control window is served only on loopback, including when the Hub is shared.
package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	_ "embed"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/energye/systray"
	"github.com/lumi-dock/lumi-dock/hub/internal/desktop"
)

const origin = "http://127.0.0.1:17442"
const local = "http://127.0.0.1:17443"
const hub = "https://127.0.0.1:8443"

//go:embed setup.html
var page []byte

type config struct {
	Mode string `json:"mode"`
	Name string `json:"name"`
	Auto bool   `json:"auto"`
}
type application struct {
	mu                 sync.Mutex
	dir, home, archive string
	config             config
	agent, server      *exec.Cmd
	proxy              http.Handler
	agentProxy         http.Handler
	hubClient          *http.Client
}
type state struct {
	Identity        struct{ HubURL string }
	ActiveRecording struct{ Tracks []json.RawMessage }
}

func request(client *http.Client, address string, body any, out any) error {
	method := "GET"
	var data io.Reader
	if body != nil {
		method = "POST"
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		data = bytes.NewReader(b)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, address, data)
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := client.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode >= 300 {
		return fmt.Errorf("请求失败 %s", res.Status)
	}
	if out != nil {
		return json.NewDecoder(res.Body).Decode(out)
	}
	return nil
}
func status() (state, error) {
	var s state
	err := request(http.DefaultClient, local+"/local/status", nil, &s)
	return s, err
}
func stop() {
	if err := request(http.DefaultClient, local+"/local/stop", struct{}{}, nil); err != nil {
		log.Print(err)
	}
}

func proxy(address string, transport http.RoundTripper) http.Handler {
	u, _ := url.Parse(address)
	return &httputil.ReverseProxy{Transport: transport, Rewrite: func(r *httputil.ProxyRequest) {
		r.SetURL(u)
		r.Out.Host = u.Host
		r.Out.Header.Del("Origin")
	}}
}
func (a *application) child(name string, args ...string) (*exec.Cmd, error) {
	cmd := exec.Command(filepath.Join(a.dir, name+extension), args...)
	cmd.Dir = a.home
	hideConsole(cmd)
	cmd.Stderr = log.Writer()
	cmd.Stdout = log.Writer()
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	go func() { log.Println(name, "stopped", cmd.Wait()) }()
	return cmd, nil
}
func (a *application) startAgent(name string) error {
	if a.agent != nil {
		return nil
	}
	if conn, e := net.DialTimeout("tcp", "127.0.0.1:17443", time.Second); e == nil {
		conn.Close()
		return errors.New("本机录制端口 17443 已被使用")
	}
	child, err := a.child("lumi-agent", "run", "--name", name, "--engine", "native", "--data-dir", filepath.Join(a.home, "agent"), "--recordings-dir", filepath.Join(a.home, "originals"))
	if err != nil {
		return err
	}
	a.agent = child
	for range 100 {
		if _, err := status(); err == nil {
			return nil
		}
		time.Sleep(75 * time.Millisecond)
	}
	return errors.New("录制端启动失败，请查看日志")
}
func (a *application) startHub(mode string) error {
	if a.server != nil {
		return nil
	}
	if conn, e := net.DialTimeout("tcp", "127.0.0.1:8443", time.Second); e == nil {
		conn.Close()
		return errors.New("端口 8443 已被使用")
	}
	args := []string{"--data-dir", filepath.Join(a.home, "hub"), "--default-target-dir", a.archive}
	if mode == "local" {
		args = append(args, "--addr", "127.0.0.1:8443", "--public-host", "127.0.0.1", "--no-mdns", "--http-onboarding-addr=")
	}
	child, err := a.child("lumi-hub", args...)
	if err != nil {
		return err
	}
	for range 100 {
		time.Sleep(75 * time.Millisecond)
		ca, err := os.ReadFile(filepath.Join(a.home, "hub", "certs", "ca.crt"))
		roots := x509.NewCertPool()
		if err != nil || !roots.AppendCertsFromPEM(ca) {
			continue
		}
		tr := &http.Transport{TLSClientConfig: &tls.Config{RootCAs: roots}}
		client := &http.Client{Transport: tr}
		if request(client, hub+"/api/v1/health", nil, nil) == nil {
			a.hubClient = client
			a.proxy = proxy(hub, tr)
			a.server = child
			return nil
		}
	}
	child.Process.Kill()
	return errors.New("控制中心启动失败，请查看日志")
}
func (a *application) configure(cfg config) error {
	if cfg.Mode != "local" && cfg.Mode != "hub" && cfg.Mode != "join" {
		return errors.New("请选择一种连接方式")
	}
	if a.config.Mode != "" && a.config.Mode != cfg.Mode {
		return errors.New("请先断开当前连接")
	}
	if strings.TrimSpace(cfg.Name) == "" {
		cfg.Name, _ = os.Hostname()
	}
	if err := a.startAgent(cfg.Name); err != nil {
		return err
	}
	if cfg.Mode != "join" {
		if err := a.startHub(cfg.Mode); err != nil {
			return err
		}
		s, err := status()
		if err != nil {
			return err
		}
		if s.Identity.HubURL == "" {
			var invite struct{ Code, HubFingerprint string }
			if err = request(a.hubClient, hub+"/api/v1/admin/pairing-code", struct{}{}, &invite); err != nil {
				return err
			}
			err = request(http.DefaultClient, local+"/local/pair/confirm", map[string]string{"hubUrl": hub, "pairingCode": invite.Code, "expectedFingerprint": invite.HubFingerprint, "displayName": cfg.Name}, nil)
			if err != nil {
				return err
			}
		}
	}
	if cfg.Auto != a.config.Auto {
		if err := autostart(cfg.Auto); err != nil {
			return err
		}
	}
	a.config = cfg
	data, _ := json.Marshal(cfg)
	return os.WriteFile(filepath.Join(a.home, "desktop.json"), data, 0600)
}

func (a *application) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	o := r.Header.Get("Origin")
	if "http://"+r.Host != origin || (o != "" && o != origin) || r.Header.Get("Sec-Fetch-Site") == "cross-site" {
		http.Error(w, "forbidden", 403)
		return
	}
	w.Header().Set("X-Frame-Options", "DENY")
	w.Header().Set("Cross-Origin-Resource-Policy", "same-origin")
	w.Header().Set("Cache-Control", "no-store")
	if strings.HasPrefix(r.URL.Path, "/local/") {
		a.agentProxy.ServeHTTP(w, r)
		return
	}
	if r.URL.Path == "/desktop/quit" && r.Method == "POST" {
		w.WriteHeader(http.StatusNoContent)
		go systray.Quit()
		return
	}
	a.mu.Lock()
	if r.URL.Path == "/desktop/config" {
		defer a.mu.Unlock()
		if r.Method == "POST" {
			var cfg config
			if json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&cfg) != nil {
				http.Error(w, "请求不正确", 400)
				return
			}
			if err := a.configure(cfg); err != nil {
				http.Error(w, err.Error(), 400)
				return
			}
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(a.config)
		return
	}
	if r.URL.Path == "/desktop/reset" && r.Method == "POST" {
		defer a.mu.Unlock()
		s, err := status()
		if err != nil || len(s.ActiveRecording.Tracks) > 0 {
			http.Error(w, "请先结束当前录制", 409)
			return
		}
		if a.server != nil {
			var sessions []struct{ Status string }
			if request(a.hubClient, hub+"/api/v1/sessions", nil, &sessions) != nil {
				http.Error(w, "无法检查会话", 409)
				return
			}
			for _, v := range sessions {
				switch v.Status {
				case "completed", "completed_with_issues", "failed":
				default:
					http.Error(w, "请先结束所有录制并收齐素材", 409)
					return
				}
			}
		}
		if err := request(http.DefaultClient, local+"/local/unpair", struct{}{}, nil); err != nil {
			http.Error(w, err.Error(), 409)
			return
		}
		if a.server != nil {
			a.server.Process.Kill()
			a.server = nil
			a.proxy = nil
		}
		a.config.Mode = ""
		os.Remove(filepath.Join(a.home, "desktop.json"))
		autostart(false)
		a.config.Auto = false
		w.WriteHeader(204)
		return
	}
	next := a.proxy
	a.mu.Unlock()
	if r.URL.Path == "/setup" || next == nil {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Write(page)
		return
	}
	next.ServeHTTP(w, r)
}

func openWindow(path string) {
	address := origin + path
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "windows":
		for _, env := range []string{"ProgramFiles(x86)", "ProgramFiles"} {
			edge := filepath.Join(os.Getenv(env), "Microsoft", "Edge", "Application", "msedge.exe")
			if _, err := os.Stat(edge); err == nil {
				cmd = exec.Command(edge, "--app="+address)
				break
			}
		}
		if cmd == nil {
			cmd = exec.Command("rundll32.exe", "url.dll,FileProtocolHandler", address)
		}
	case "darwin":
		cmd = exec.Command("open", address)
	default:
		cmd = exec.Command("xdg-open", address)
		for _, bin := range []string{"google-chrome", "chromium"} {
			if file, err := exec.LookPath(bin); err == nil {
				cmd = exec.Command(file, "--app="+address)
				break
			}
		}
	}
	go cmd.Run()
}

func main() {
	quiet := flag.Bool("background", false, "Start in system tray")
	flag.Parse()
	listener, err := net.Listen("tcp", "127.0.0.1:17442")
	if err != nil {
		if !*quiet {
			openWindow("/")
		}
		return
	}
	home := desktop.Home()
	if err = os.MkdirAll(home, 0700); err != nil {
		log.Fatal(err)
	}
	logFile, err := os.OpenFile(filepath.Join(home, "desktop.log"), os.O_APPEND|os.O_WRONLY|os.O_CREATE, 0600)
	if err != nil {
		log.Fatal(err)
	}
	defer logFile.Close()
	log.SetOutput(logFile)
	exe, _ := os.Executable()
	userHome, _ := os.UserHomeDir()
	archive := filepath.Join(userHome, "Videos", "LumiDock")
	if os.Getenv("LUMI_HOME") != "" {
		archive = filepath.Join(home, "archive")
	}
	a := &application{home: home, dir: filepath.Dir(exe), archive: archive, agentProxy: proxy(local, nil)}
	if raw, e := os.ReadFile(filepath.Join(home, "desktop.json")); e == nil {
		var cfg config
		if json.Unmarshal(raw, &cfg) == nil {
			if e := a.configure(cfg); e != nil {
				log.Print(e)
				*quiet = false
			}
		}
	}
	go http.Serve(listener, a)
	defer func() {
		listener.Close()
		a.mu.Lock()
		defer a.mu.Unlock()
		if a.agent != nil {
			stop()
			a.agent.Process.Kill()
		}
		if a.server != nil {
			a.server.Process.Kill()
		}
	}()
	if !*quiet {
		openWindow("/")
	}
	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer cancel()
	go func() { <-ctx.Done(); systray.Quit() }()
	systray.Run(func() {
		systray.SetIcon(icon(false))
		systray.SetTooltip("lumi-dock")
		systray.SetOnClick(func(systray.IMenu) { openWindow("/") })
		show := systray.AddMenuItem("打开 lumi-dock", "")
		show.Click(func() { openWindow("/") })
		systray.AddMenuItem("设备与本机权限", "").Click(func() { openWindow("/setup") })
		end := systray.AddMenuItem("停止本机录制", "")
		end.Click(stop)
		systray.AddSeparator()
		systray.AddMenuItem("退出 lumi-dock", "").Click(systray.Quit)
		go func() {
			active := false
			end.Disable()
			for ctx.Err() == nil {
				s, err := status()
				if err == nil && (len(s.ActiveRecording.Tracks) > 0) != active {
					active = !active
					systray.SetIcon(icon(active))
					if active {
						systray.SetTooltip("lumi-dock · 正在录制")
						show.SetTitle("● 正在录制 · 打开 lumi-dock")
						end.Enable()
					} else {
						systray.SetTooltip("lumi-dock")
						show.SetTitle("打开 lumi-dock")
						end.Disable()
					}
				}
				time.Sleep(time.Second)
			}
		}()
	}, func() {})
}
