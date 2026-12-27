// Command lumi controls a running lumi-dock Hub or a local recording Agent.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"time"
)

const usage = `lumi <命令> [选项]   用 lumi <命令> --help 查看参数

  record          按名称或 ID 录制主屏 --devices windows,dev [--duration 30m]
  recordings      查询全部录制会话
  alias           设置设备别名 --device ID --name dev
  mcp             启动 MCP stdio 服务
  info            Hub 地址、版本与证书指纹
  login           远程控制台登录，等待 Hub 本机批准
  devices         设备、采集源、授权、在线状态与上传队列
  targets         归档目的地
  preview         获取一张预览图 --track DEVICE:SOURCE --out FILE
  preflight       检查选中的画面 --track DEVICE:SOURCE [--track ...]
  start           预检后开录 --track DEVICE:SOURCE [--name NAME] [--target ID]
  sessions        列出会话
  status          逐轨状态和全部标记 --session ID
  mark            添加外部标记 --session ID --label TEXT [--note TEXT]
  stop            停止指定会话 --session ID [--track-id ID]
  wait            等待归档 --session ID [--timeout 5m]
  pair-code       在 Hub 本机生成一次性配对信息（含敏感信息）
  discover        从本机录制端发现局域网 Hub
  pair            让本机录制端配对 --invite-stdin 或 --hub URL --code CODE --fingerprint SHA256
  local-status    查询本机录制端、授权和上传状态
  local-stop      本机紧急停止所有录制

默认输出 JSON。退出码 0 成功，1 请求失败，2 参数错误，3 未就绪或部分失败，4 超时。
连接参数可用环境变量 LUMI_HUB、LUMI_CA、LUMI_AGENT 设置。详见 docs/cli.md。`

type object = map[string]any
type problem struct {
	Exit    int    `json:"-"`
	Code    string `json:"code"`
	Message string `json:"message"`
}

func (p *problem) Error() string        { return p.Message }
func invalid(msg string) error          { return &problem{2, "invalid_arguments", msg} }
func incomplete(code, msg string) error { return &problem{3, code, msg} }

func main() {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
	exit := run(ctx, os.Args[1:], os.Stdin, os.Stdout, os.Stderr)
	cancel()
	os.Exit(exit)
}

func run(ctx context.Context, args []string, in io.Reader, out, diag io.Writer) int {
	if len(args) == 0 || args[0] == "--help" || args[0] == "-h" || args[0] == "help" {
		fmt.Fprintln(out, usage)
		return 0
	}
	if args[0] == "mcp" {
		return serveMCP(ctx, in, out)
	}
	if args[0] == "recordings" {
		args[0] = "sessions"
	}
	result, err := execute(ctx, args, in, out, diag)
	// A partial start still owns a real session. Always return its manifest.
	if result != nil {
		if e := json.NewEncoder(out).Encode(result); e != nil {
			err = e
		}
	}
	if err == nil {
		return 0
	}
	var p *problem
	if errors.Is(err, context.DeadlineExceeded) {
		p = &problem{4, "timeout", "操作超时，请先查询状态，勿直接重复开录"}
	} else if !errors.As(err, &p) {
		p = &problem{1, "request_failed", err.Error()}
	}
	json.NewEncoder(diag).Encode(p)
	return p.Exit
}

func env(key, fallback string) string {
	if s := os.Getenv(key); s != "" {
		return s
	}
	return fallback
}

func execute(ctx context.Context, args []string, in io.Reader, out, diag io.Writer) (any, error) {
	cmd := args[0]
	f := flag.NewFlagSet("lumi "+cmd, flag.ContinueOnError)
	f.SetOutput(io.Discard)
	timeout := 40 * time.Second
	if cmd == "wait" || cmd == "login" {
		timeout = 5 * time.Minute
	}
	f.DurationVar(&timeout, "timeout", timeout, "整个命令的时限")
	local := cmd == "local-status" || cmd == "local-stop" || cmd == "discover" || cmd == "pair"
	var address, ca string
	if local {
		f.StringVar(&address, "agent", env("LUMI_AGENT", "http://127.0.0.1:17443"), "本机录制端地址")
	} else {
		f.StringVar(&address, "hub", env("LUMI_HUB", "https://127.0.0.1:8443"), "Hub 地址")
		f.StringVar(&ca, "ca", os.Getenv("LUMI_CA"), "Hub CA 文件，本机自动读取桌面应用证书或 data/hub/certs/ca.crt")
	}
	var session, trackID, name, target, label, note, path, hubURL, code, fp string
	var stdin bool
	var tracks []string
	var duration time.Duration
	var devices, device string
	switch cmd {
	case "info", "devices", "targets", "sessions", "pair-code", "local-status", "local-stop", "discover":
	case "login":
		f.StringVar(&name, "name", "lumi-dock CLI", "管理员可见的客户端名称")
	case "pair":
		f.StringVar(&hubURL, "hub", os.Getenv("LUMI_HUB"), "Hub HTTPS 地址")
		f.StringVar(&code, "code", "", "6 位配对码")
		f.StringVar(&fp, "fingerprint", "", "从 Hub 本机获取的 TLS SHA-256 指纹")
		f.BoolVar(&stdin, "invite-stdin", false, "从标准输入读取可信的 pair-code JSON，包含 Hub 地址")
	case "alias":
		f.StringVar(&device, "device", "", "设备 ID")
		f.StringVar(&name, "name", "", "新名称")
	case "preflight", "start", "preview", "record":
		if cmd == "record" {
			f.StringVar(&devices, "devices", "", "逗号分隔的设备名或 ID，选择各自主屏")
		}
		f.Func("track", "DEVICE:SOURCE，开录与预检时可重复", func(s string) error { tracks = append(tracks, s); return nil })
		if cmd == "preview" {
			f.StringVar(&path, "out", "", "保存 JPEG 的新文件路径")
		} else {
			f.StringVar(&target, "target", "tgt_local_default", "归档目标 ID")
			if cmd == "start" || cmd == "record" {
				f.DurationVar(&duration, "duration", 0, "定时时长，例如 8s、30m，不填则手动停止")
				f.StringVar(&name, "name", "", "录制名称")
			}
		}
	case "status", "stop", "wait", "mark":
		f.StringVar(&session, "session", "", "会话 ID（必填）")
		if cmd == "stop" || cmd == "mark" {
			f.StringVar(&trackID, "track-id", "", "限定单路，不填则操作整个会话")
		}
		if cmd == "mark" {
			f.StringVar(&label, "label", "", "标记名称（必填）")
			f.StringVar(&note, "note", "", "备注")
		}
	default:
		return nil, invalid("未知命令，请运行 lumi --help")
	}
	if err := f.Parse(args[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			f.SetOutput(out)
			f.Usage()
			return nil, nil
		}
		return nil, invalid(err.Error())
	}
	if f.NArg() != 0 || timeout <= 0 {
		return nil, invalid("参数格式错误，使用 lumi " + cmd + " --help 查看用法")
	}
	set := make(map[string]bool)
	f.Visit(func(fl *flag.Flag) { set[fl.Name] = true })
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	c, err := newClient(address, ca, local, cmd == "login")
	if err != nil {
		return nil, err
	}
	defer c.http.CloseIdleConnections()
	switch cmd {
	case "info", "devices", "targets", "sessions":
		return c.raw(ctx, "/"+cmd, nil)
	case "pair-code":
		return c.raw(ctx, "/admin/pairing-code", object{})
	case "login":
		return c.login(ctx, name, diag)
	case "discover":
		return c.raw(ctx, "/discover", nil)
	case "local-stop":
		return c.raw(ctx, "/stop", object{})
	case "local-status":
		var state object
		if err := c.call(ctx, "/status", nil, &state); err != nil {
			return nil, err
		}
		if identity, ok := state["identity"].(object); ok {
			delete(identity, "deviceToken")
		}
		return state, nil
	case "pair":
		if stdin {
			if set["code"] || set["fingerprint"] || set["hub"] {
				return nil, invalid("--invite-stdin 请单独使用")
			}
			// stdin can stay open indefinitely when another process drives the CLI.
			type invitation struct{ HubURL, Code, HubFingerprint string }
			ready := make(chan invitation, 1)
			go func() {
				var invite invitation
				if json.NewDecoder(io.LimitReader(in, 8192)).Decode(&invite) == nil {
					ready <- invite
				}
				close(ready)
			}()
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case invite, ok := <-ready:
				if !ok {
					return nil, invalid("需要 pair-code 输出的 JSON")
				}
				hubURL, code, fp = invite.HubURL, invite.Code, invite.HubFingerprint
			}
		}
		return c.pair(ctx, hubURL, code, fp)
	case "alias":
		if !validID(device) || strings.TrimSpace(name) == "" {
			return nil, invalid("需要 --device ID 和 --name 新名称")
		}
		return c.raw(ctx, "/devices/"+device, rename{Name: name})
	case "preflight", "start", "preview", "record":
		if set["duration"] && (duration < time.Second || duration > 24*time.Hour) {
			return nil, invalid("时长范围 1s 到 24h")
		}
		if cmd == "record" && set["devices"] {
			if len(tracks) != 0 {
				return nil, invalid("--devices 与 --track 只能选一个")
			}
			tracks, err = c.resolve(ctx, devices)
			if err != nil {
				return nil, err
			}
		}
		return c.capture(ctx, cmd, tracks, target, name, path, duration)
	}
	if !validID(session) {
		return nil, invalid("需要有效的 --session ID")
	}
	// Explicit empty --track-id must never become a whole-session stop.
	if set["track-id"] && !validID(trackID) {
		return nil, invalid("无效的 --track-id")
	}
	if cmd == "mark" && strings.TrimSpace(label) == "" {
		return nil, invalid("需要 --label")
	}
	return c.session(ctx, cmd, session, trackID, label, note)
}
