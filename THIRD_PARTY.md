# 第三方组件

项目的 [MIT 许可证](LICENSE) 适用于 lumi-dock 自有源码和文档。第三方组件沿用各自的许可证。源码仓库不附带录屏程序二进制、真实配置或录制文件。

## 依赖清单

- [Rust 工作区](agent/Cargo.lock) 使用 Cargo 锁定版本。可在 `agent` 中运行 `cargo metadata --locked --format-version 1` 查看包元数据。
- [Go 模块](hub/go.mod) 在 [go.sum](hub/go.sum) 中记录校验值。在 `hub` 中运行 `go list -m all` 可列出依赖。
- [Web 依赖](web/package.json) 由 [pnpm 锁文件](web/pnpm-lock.yaml) 固定。在 `web` 中运行 `pnpm licenses list` 可查看许可信息。

## FFmpeg 与平台组件

Linux 和 Windows 打包脚本从 [imageio-ffmpeg 0.8.2](https://pypi.org/project/imageio-ffmpeg/0.8.2/) 获取独立的 FFmpeg 可执行文件。脚本校验 wheel 的 SHA-256，在包内附带 GNU GPL v3 和 imageio-ffmpeg 的许可文本。可对照[上游文件清单](https://github.com/imageio/imageio-ffmpeg/blob/v0.8.2/tools/ffmpeg-sources.json)核实版本和来源。

| 平台 | 上游构建 | FFmpeg 源码 |
| --- | --- | --- |
| Windows x64 | [Gyan essentials 9.0.2](https://github.com/GyanD/codexffmpeg/releases/tag/9.0.2) | [946fcce07b](https://github.com/FFmpeg/FFmpeg/tree/946fcce07b6dcd0331c8cc609192aeff5e1924f8) |
| Linux x64 | [BtbN GPL 9.0](https://github.com/BtbN/FFmpeg-Builds/releases/tag/autobuild-2026-09-30-13-08) | [2a571b6068](https://github.com/FFmpeg/FFmpeg/tree/2a571b606854520cf89804d8030c8b328e621689) |

Wayland 通过系统桌面门户、PipeWire 和 GStreamer 采集。macOS 使用系统 ScreenCaptureKit。分发自行编译的安装包前，请按实际包含的二进制、库和插件检查许可、版权声明、对应源码和构建信息，尤其是与上述固定版本不同的构建。
