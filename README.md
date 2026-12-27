# lumi-dock

lumi-dock 是一个局域网多机录屏工具。用一台电脑控制多台电脑的录制，每台先把原片保存在本机，再将素材传到控制中心统一校验、归档和回放。网页、命令行和 MCP 共用同一个控制中心。

## 下载 v0.2.0

[Windows x64 安装包](https://github.com/righteousKayle/lumi-dock/releases/download/v0.2.0/lumi-dock-0.2.0-windows-x64.exe) · [Ubuntu x64 安装包](https://github.com/righteousKayle/lumi-dock/releases/download/v0.2.0/lumi-dock_0.2.0_amd64.deb) · [macOS Apple Silicon 安装包](https://github.com/righteousKayle/lumi-dock/releases/download/v0.2.0/lumi-dock-0.2.0-mac-arm64.dmg) · [发布说明与校验文件](https://github.com/righteousKayle/lumi-dock/releases/tag/v0.2.0)

当前为未签名开发版。 [双机交互图](docs/lumidock-flow.png)使用演示配对信息和合成视频。

[构建指南](docs/dev-guide.md) · [CLI 与 MCP](docs/cli.md) · [架构设计](docs/architecture.md) · [协议与样例](protocol/README.md) · [安全与隐私](SECURITY.md)

## 在一台电脑上试跑

准备 Go 1.26+、Rust stable、C 编译器、Node.js 22+、pnpm、Make 和 Python 3。在 Linux 或 macOS 上运行以下命令。

```sh
git clone https://github.com/righteousKayle/lumi-dock.git
cd lumi-dock
make e2e
```

测试会在临时目录启动一个控制中心和两个模拟录制端，验证配对、预览、定时停录、断线恢复和归档。它只使用合成数据，无需授权真实屏幕。若要手动操作网页，可按[本机模拟步骤](docs/dev-guide.md#本地启动)分别启动各组件。

## 构建桌面应用

| 目标平台 | 构建命令 | 采集范围与验证情况 |
| --- | --- | --- |
| Windows x64 | 在 Linux x64 上运行 `make package-windows` | Windows Graphics Capture 主屏录制，支持 GDI 回退。完成过双机实录，封装修正后用合成视频验证 |
| Ubuntu x64 | 在 Linux x64 上运行 `make package-linux` | X11 可选主屏或扩展屏，已实录。Wayland 需系统选屏，合成源已验证，真实门户待测，暂不支持独立预览 |
| macOS 15+ | 在 Mac 上运行 `make package-macos` | ScreenCaptureKit 主屏采集，构建、系统授权及公证待验证 |

各平台工具链和依赖见[构建指南](docs/dev-guide.md)。产物在 `dist/`。桌面应用包括录制端、控制中心、托盘和 CLI，使用系统浏览器显示控制台。Windows 和 Linux 安装包包含 FFmpeg，Ubuntu 的系统组件由包管理器处理。日常使用无需配置 SSH 或 OBS。

## 连接两台电脑

1. **控制机**选择「创建控制中心」，打开录制台，在「设备」页生成六位配对码。
2. **另一台电脑**选择「加入已有设备组」，选择控制中心或填写它显示的 HTTPS 地址。输入配对码，核对完整 TLS 指纹后确认。
3. **每台要录制的电脑**在「本机设置」中勾选允许录制的屏幕。预览和录制默认关闭，可分别授权。配对会保留，登录自动启动可选。
4. **控制机**在录制台选中画面并开录，或在终端按设备名操作。以下命令假设两台设备分别命名为 `dev` 和 `windows`，可替换成自己的设备名或 ID。

```sh
lumi devices
lumi record --devices windows,dev --duration 8s
lumi recordings
```

定时录制由各台电脑独立计时。关闭控制窗口不会停录，可在录制端托盘紧急停止。只录本机时，首次启动选择「仅本机录制」即可。

## 收片和回放

在「收片」中检查每路归档状态，点击标记或拖动时间轴可一起定位。原生引擎每台同时录一块屏幕，输出无音频 MP4。回放根据启动时间和设备时钟估算对齐，长时间漂移尚未验证。

默认归档目录为控制机用户目录下的 `Videos/LumiDock`，也可改用已挂载的 NAS。每次录制生成 `session.json`、`markers.json` 和逐轨媒体目录。各设备的原片在应用配置目录的 `originals` 下保留。

## 后续计划

- **实机验证**　补充 macOS 和 Wayland 测试，记录长时间录制的时钟漂移，并验证控制端断线、单路中断和 NAS 恢复。
- **布局与剪辑**　探索多画面布局、画中画、按标记剪辑和导出，保留每路原片。
- **自动化**　现有接口可接收外部标记。后续考虑可选的字幕与章节生成，启用前明确发送的数据和目的地。

## 参与和许可

欢迎按[贡献指南](CONTRIBUTING.md)提交问题和改进。安全问题请[私下报告](SECURITY.md)。lumi-dock 自有代码采用 [MIT 许可证](LICENSE)，依赖和外部采集组件见[第三方说明](THIRD_PARTY.md)。
