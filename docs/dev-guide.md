# LumiDock 桌面端构建与开发

常规安装和配对见 [README](../README.md)。以下工具只供开发和打包使用。

## 构建桌面安装包

在 Linux x86-64 上先安装下方通用工具链，以及 Python 3、pip、unzip、common-licenses 所在的 base-files。编码器来自锁定 SHA-256 的 imageio-ffmpeg 0.8.2 归档，仅提取独立的 FFmpeg 和许可文本。构建输出在 `dist/`。

- `make package-linux` 使用 gcc、dpkg-deb、pkg-config、libglib2.0-dev、libgstreamer1.0-dev。在 Ubuntu 22.04 上构建可保持 glibc 2.35 兼容。Wayland 的系统组件由 apt 解析。
- `make package-windows` 使用 NSIS、MinGW-w64 和 `rustup target add x86_64-pc-windows-gnu`。运行安装包时用当前用户注册开始菜单、桌面快捷方式和 CLI，卸载保留用户数据。参数 `/S /EXTRACT /D=C:\临时目录` 仅解包。
- `make package-macos` 需要 macOS 15+ 和 Xcode 16+，按本机架构生成 DMG。默认使用临时签名，可设置 `SIGN_IDENTITY`。尚未完成实机构建和公证。

运行 `dist/linux/LumiDock`，按需用 `LUMI_HOME` 指向独立的测试目录。未指定时配置目录为 Linux 的 `~/.config/lumi-dock`、Windows 的 `%APPDATA%\lumi-dock`、macOS 的 `~/Library/Application Support/lumi-dock`。桌面应用仅在本机监听 17442 和 17443。控制中心使用 8443，另有 8080 用于证书引导。控制机和录制机必须在可相互访问的网络上。

`make test` 运行 Go 竞态测试、Rust 测试和前端检查。`make e2e` 使用模拟源验证跨进程控制和故障恢复。原生采集是默认引擎，独立构建的 `bin/lumi-agent` 要与同目录的采集组件配套。开发时请显式指定 `--engine mock` 运行合成测试。

## 组件

- `protocol/v1/`：控制协议、预览帧、分块上传与清单的 JSON Schema 与 Go/Rust 双向样例。
- `hub/`：Go 协调端（纯 Go SQLite、内置本地 Root CA + HTTPS/WSS + HTTP 证书引导页 + `--insecure-http` 模式、mDNS 广播、预览中继、分块续传校验、原子清单生成、`go:embed` 嵌入前端）。
- `agent/`：Rust 录制端工作区（`agent-core` 无 Tauri 依赖 + `lumi-agent` 独立守护进程，内嵌 SQLite、原生采集、Mock 多轨/故障引擎、OBS WebSocket 5.x 适配器、源漂移检测、分块续传队列、`127.0.0.1` 本机授权与急停页）。
- `web/`：Vue 3 + TypeScript + Vite + Tailwind CSS 移动端优先暗色控制台。
- `scripts/e2e_verify.sh`：真实多进程（1 Hub + 2 Agent）端到端与故障恢复自动演练。
- `hub/cmd/lumi/`：独立控制工具，支持配对、预览、批量启停、打点和归档查询。详见 [CLI 与 AI Agent 操作说明](cli.md)。

## 环境要求

- Go 1.26+（构建会自动拉取所需工具链与纯 Go 依赖，无需 CGO）
- Rust stable（`cargo` / `rustc`）与 C 编译器（仅用于内嵌编译 `libsqlite3-sys`）
- Node.js 22+ 与 pnpm 10+

## 快速构建

```bash
# 构建前端产物（自动嵌入 Go Hub）、bin/lumi-hub、bin/lumi-agent 与 bin/lumi
make build
```

## 本地启动（Mock 引擎快速体验）

### 1. 启动 Hub（默认启用内置本地 CA 的 HTTPS/WSS）

```bash
./bin/lumi-hub \
  --addr 0.0.0.0:8443 \
  --http-onboarding-addr 0.0.0.0:8080 \
  --data-dir ./data/hub \
  --default-target-dir ./recordings
```

- Hub 本机管理台：`https://127.0.0.1:8443`（本机回环自动具备管理员权限，可生成配对码、审批手机浏览器、管理归档目录）
- 手机离线安装 CA 引导页：`http://<Hub局域网IP>:8080`
- 如需免装证书快速在局域网试跑，可追加 `--insecure-http`（明文 HTTP/WS，认证与授权边界不变）。

### 2. 启动录制端 Agent（Mock 引擎）

```bash
./bin/lumi-agent run \
  --engine mock \
  --name "办公机-Linux" \
  --local-addr 127.0.0.1:17443 \
  --data-dir ./data/agent-1 \
  --recordings-dir ./data/agent-1/recordings
```

打开本机浏览器访问 `http://127.0.0.1:17443`：
1. 在 Hub 本机控制台「设备与管理」页点击**生成配对码**。
2. 在 Agent 本机管理页扫描 mDNS 或输入 Hub 地址与 6 位配对码，先点**获取指纹核对码**核对一致后点击**确认配对**。
3. 随时可在此页面单独开关每个采集源的「预览 / 录制」授权、配置允许上传的 `targetId` 白名单，或点击**立即本机停止录制**（即使 Hub 离线也有效）。

### 3. 可选接入 OBS Studio（OBS WebSocket 5.x）

在 OBS Studio 中启用「工具 → WebSocket 服务器设置」（默认 `ws://127.0.0.1:4455`），然后启动 Agent：

```bash
./bin/lumi-agent run \
  --engine obs \
  --obs-url ws://127.0.0.1:4455 \
  --obs-password "你的本机OBS密码" \
  --name "录制机-OBS" \
  --local-addr 127.0.0.1:17443 \
  --data-dir ./data/agent-obs
```

OBS 凭据仅保留在录制机本机，不上传到 Hub。若录制前或录制中在 OBS 切换了场景或增删了场景项：
- **开录前**：Agent 拦截启动并返回 `source_drift`。
- **录制中**：Agent 立即阻断远程预览、推送 `source_drift` 告警并在 `session.json` 记录异常区间，同时保留本机原片录制交由用户决定是否停止或撤权。

## 外部脚本写入时间标记示例

`POST /api/v1/sessions/{sessionId}/markers` 已预留 `external` 来源给脚本或 AI Agent 使用：

```bash
curl -k -X POST https://127.0.0.1:8443/api/v1/sessions/<sessionId>/markers \
  -H 'Content-Type: application/json' \
  -d '{
    "source": "external",
    "label": "chapter-2",
    "note": "演示工具自动打点",
    "metadata": { "tool": "slide-runner", "slide": 12 }
  }'
```

## 运行全部测试与端到端演练

```bash
# 运行 Go (-race)、Rust (workspace) 单元测试与 Vue TypeScript 类型检查
make test

# 运行真实多进程（1 Hub + 2 Agent）8 项故障恢复端到端演练
bash scripts/e2e_verify.sh
```

## 安装包回归检查

- Linux 在带桌面会话、Xvfb、curl 和 Python 3 的构建机上运行 `bash scripts/native_verify.sh`。脚本解包 deb，启动临时虚拟显示器，检查默认拒绝、显式授权、4 秒定时、96 帧解码、断开后撤权和 GStreamer 合成源。测试时需要本机应用端口空闲。
- Windows 在支持 Media Foundation 硬件编码的机器上运行 `scripts/verify-mf.ps1 -FFmpeg 路径`。脚本生成 8 秒合成视频，验证 192 帧可完整解码，无需桌面授权。部分硬件编码器到首包才产生 SPS/PPS，因此编码时使用 `delay_moov`。传输校验和视频解码需要分别检查。
