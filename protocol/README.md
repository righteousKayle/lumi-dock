# lumi-dock Protocol v1

本目录是 Go Hub 与 Rust Agent 之间控制协议、预览帧头、分块上传接口与离线项目清单的单一事实来源（Single Source of Truth）。

## 目录结构

- `v1/schemas/`：JSON Schema (Draft 2020-12) 定义
  - `control-envelope.schema.json`：`/ws/agent/control` 双向控制消息信封及全部消息载荷
  - `preview-frame.schema.json`：`/ws/agent/preview` 二进制帧的 UTF-8 JSON 头定义（格式：`[4字节大端头长度][JSON 头][原始图像字节]`）
  - `upload-api.schema.json`：`/api/v1/uploads/*` 分块续传与 SHA-256 原子发布接口契约
  - `session-manifest.schema.json`：项目目录下 `session.json` 格式
  - `markers-manifest.schema.json`：项目目录下 `markers.json` 格式
- `v1/fixtures/`：Go 与 Rust 单元测试共用的一组标准与边界消息样例，覆盖：
  - 协议主版本与能力协商（成功 / 主版本不兼容提示升级）
  - 向前兼容（包含未知可选字段的解析）
  - 准备、启停、重复命令、部分轨道启动失败、并发冲突
  - 分段就绪、最终分段清单、源漂移异常、NTP 四时间戳时钟同步
  - `session.json` 与 `markers.json` 清单样例

## 兼容性规则

1. 主版本（`protocolMajor`）必须存在交集，否则 Hub 返回 `accepted: false` 与 `upgradeHint`，Agent 保留本机录制与停止能力。
2. 所有解析端必须忽略未知可选字段，确保次版本增量演进不破坏旧端。
3. 同一 `sessionId + commandId` 的控制命令必须在 Agent 侧幂等执行并返回已持久化结果；超过 `expiresAtUtc` 的 `start` 命令必须拒绝。
