# 用 lumi 控制录制

`lumi` 是一次执行一条命令的控制工具。Hub 负责协调和收片，`lumi-agent` 在每台录制机上常驻。AI Agent 只需能在控制机上执行 `lumi`。已配对的设备可以直接从第二节开始。

## 1. 第一次连接

两台机器都安装 lumi-dock 并打开应用。控制机选择「创建控制中心」，设备名填 `dev`。在「设备」页生成配对码。Windows 选择「加入已有设备组」，设备名填 `windows`，选择控制中心或输入它显示的 HTTPS 地址，输入六位配对码并核对完整指纹。两台机器分别在「本机设置」授权主屏录制。预览可单独选择。配对信息保存在各自电脑，登录自启可选。

控制机上新开终端，运行以下命令。Windows 的默认命令路径是 `%LOCALAPPDATA%\Programs\LumiDock\lumi.exe`，Linux 是 `/usr/bin/lumi`，macOS 应用内为 `/Applications/LumiDock.app/Contents/MacOS/lumi`。

```sh
lumi devices
lumi record --devices windows,dev --duration 8s --name "双机演示"
lumi recordings
lumi wait --session <返回的sessionId> --timeout 1m
```

`record` 会先预检，成功开录后返回会话。各录制端独立计时，范围为 1 秒至 24 小时，如 `30m`。省略时长就需要手动 `lumi stop --session <id>`。只在本机需要紧急停止时用 `lumi local-stop`。名称有重复时请用设备 ID。可用 `lumi alias --device <id> --name windows` 修改控制中心显示名。要录制指定扩展屏时请使用 `--track`。

录制完成后，在控制机的「收片」页面播放，拖动时间轴或点击标记即可一起定位。断开配对会清除画面授权，需等待当前素材归档后操作。

### 连接 MCP 客户端

将下面的服务器配置加入支持 stdio 的客户端。应用需要保持运行。如果客户端无法找到 `lumi`，用上方绝对路径替换 `command`。

```json
{"mcpServers":{"lumidock":{"command":"lumi","args":["mcp"]}}}
```

提供 `lumi_devices`、`lumi_targets`、`lumi_sessions`、`lumi_status`、`lumi_record`、`lumi_mark`、`lumi_stop` 和 `lumi_wait`。工具 `lumi_record` 必须提供 `devices` 和 `duration`，例如 `{"devices":"windows,dev","duration":"30s"}`。不能通过 MCP 修改本机授权、配对或指定任意文件路径。仅给受信任的客户端配置此服务。

### 开发与脚本配对

用 `make build-cli` 可单独构建 CLI。开发模式下启动各组件的步骤见[开发指南](dev-guide.md)。若要脚本配对，在控制机使用 `lumi pair-code`，通过可信渠道把整行 JSON 交给录制机上的 `lumi pair --invite-stdin`。一次性配对码 5 分钟有效，包含敏感信息。普通桌面使用无需 SSH。用 `lumi local-status` 确认本机连接和授权，`lumi discover` 扫描局域网。

## 2. 给 AI Agent 的操作说明

> 在控制机使用 `lumi`，先读 `--help` 和本节。运行 `info`、`devices`、`targets`、`sessions`，确认用户指定的电脑和画面在线、获得授权、引擎类型正确，检查是否已有录制。只操作用户指定的画面和会话。有多个同名候选时列出候选供用户选择。仅在用户要求录制时执行 `record` 或 `start`。保存返回的 `sessionId` 和各路 `trackId`，逐路核对 `recordingStatus`。如果超时或部分失败，先查现有会话，不要直接重试开录。用户要求停录时，按保存的 ID 执行 `stop`，整场结束后用 `wait` 核对归档，报告成功路数、异常和相对路径。

**示例**　以下示例使用模拟源。原生主屏的画面 ID 是 `display_primary`。把以下 `dev_a` 和 `dev_b` 换成 `devices` 返回的 `deviceId`，画面 ID 来自各设备下的 `sources[].sourceId`。命令参数放在子命令后。仅在需要查看画面时执行 `preview`，它会在控制机创建一张 JPEG，不覆盖已有文件。

```sh
lumi devices
lumi targets
lumi sessions
A=dev_a:src_mock_display_1
B=dev_b:src_mock_display_1
mkdir -p ./previews
lumi preview --track "$A" --out ./previews/preview-a.jpg
lumi preflight --track "$A" --track "$B"
lumi start --name "双机演示" --track "$A" --track "$B" --target tgt_local_default
```

`start` 自动预检。预检未通过时不会创建会话。目标离线时遵循 Hub 的本地暂存策略，`ready` 只反映能否开录，需要即时收片时另查 `targetAvailable`。使用 NAS 前先在 Hub 本机网页的「设备」页添加已挂载目录。

从 `start` 结果读取真实的 `sessionId` 替换下面的示例值。录制时可以多次打点，`mark` 和 `stop` 都支持用 `--track-id` 限定一路。`stop` 省略轨道 ID 会停止指定会话的全部画面。

```sh
SID=sess_替换为实际ID
lumi status --session "$SID"
lumi mark --session "$SID" --label "第二章" --note "开始演示"
lumi stop --session "$SID"
lumi wait --session "$SID" --timeout 10m
```

`start` 和 `stop` 返回会话清单。`status` 和 `wait` 返回包含 `session` 与 `markers` 的对象。用 `session.summary.archivedTracks` 对照 `totalTracks`，每路文件见 `session.tracks[].segments[].relativePath`。远程控制端看不到 Hub 本机的绝对归档根路径。

## 3. 从另一台电脑控制

在 Hub 本机运行 CLI 无需登录。若 AI Agent 位于第三台电脑，只需 CLI 和从控制机可信复制的公开证书（应用配置目录中的 `hub/certs/ca.crt`，独立开发模式为 `data/hub/certs/ca.crt`），不要复制私钥。用实际主机地址与证书位置替换示例。

```sh
export LUMI_HUB=https://192.0.2.10:8443
export LUMI_CA="$HOME/lumi-hub-ca.crt"
lumi login --name "我的控制端"
lumi devices
```

`login` 在标准错误输出确认码并等待批准。在控制机本机打开「设备」，核对确认码后点「批准接入」。凭据保存在当前用户系统配置目录的 `lumi-dock` 子目录，按 Hub 地址隔离。后续终端保持相同的环境变量，或逐条传入 `--hub` 和 `--ca`。撤销授权请在控制机的「设备」页操作。远程浏览器控制权和录制设备配对是两项独立授权。

## 4. 自动化约定

除帮助以外，命令在标准输出写一条 JSON 结果，错误在标准错误输出 JSON，包含 `code` 和 `message`。非零退出时也要检查标准输出，尤其是部分开录成功时的会话 ID。

| 退出码 | 处理方式 |
| --- | --- |
| 0 | 请求成功。查询命令仍需检查返回的设备、会话状态 |
| 1 | 检查连接、证书、授权或服务端错误 |
| 2 | 参数错误，查看对应命令的 `--help` |
| 3 | 未就绪、部分失败、停录待确认或归档异常。检查结果与逐轨状态 |
| 4 | 超时，查询会话后再决定操作。等待超时不会停止录制或上传 |

普通命令默认时限 40 秒，`login` 和 `wait` 默认 5 分钟，可通过 `--timeout` 修改。预览结束时额外尝试解除订阅。运行 `make e2e-cli` 可用已有的 Hub 和 Agent 二进制，在临时目录和回环端口完成一次双机模拟测试。
