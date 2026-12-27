use crate::mdns::discover_hubs;
use crate::runtime::AgentRuntime;
use axum::extract::{Path, State};
use axum::http::StatusCode;
use axum::response::{Html, IntoResponse};
use axum::routing::{get, post};
use axum::{Json, Router};
use serde::Deserialize;
use std::net::SocketAddr;
use std::sync::Arc;
use std::time::Duration;
use tracing::info;

pub async fn serve_local_admin(addr: SocketAddr, runtime: Arc<AgentRuntime>) -> Result<(), String> {
    if !addr.ip().is_loopback() {
        return Err(format!(
            "local admin server MUST bind to loopback (127.0.0.1 or ::1), got {}",
            addr
        ));
    }

    let app = Router::new()
        .route("/", get(handle_index))
        .route("/local/status", get(handle_status))
        .route("/local/discover", get(handle_discover))
        .route("/local/pair/preview", post(handle_pair_preview))
        .route("/local/pair/confirm", post(handle_pair_confirm))
        .route("/local/unpair", post(handle_unpair))
        .route("/local/sources/{source_id}/permissions", post(handle_source_perms))
        .route("/local/upload-policy", post(handle_upload_policy))
        .route("/local/stop", post(handle_local_stop))
        .route("/local/mock/fault", post(handle_mock_fault))
        .route("/local/uploader/simulate-interrupt", post(handle_sim_interrupt))
        .layer(axum::middleware::from_fn(move |req: axum::extract::Request, next: axum::middleware::Next| async move {
            let host = req.headers().get("host").and_then(|v|v.to_str().ok()).unwrap_or("");
            if (host!=addr.to_string() && host!=format!("localhost:{}",addr.port()))
                || req.headers().get("origin").is_some_and(|v| v!=format!("http://{host}").as_str()) {
                return StatusCode::FORBIDDEN.into_response();
            }
            let mut res=next.run(req).await;
            res.headers_mut().insert("x-frame-options",axum::http::HeaderValue::from_static("DENY"));
            res
        }))
        .with_state(runtime);

    let listener = tokio::net::TcpListener::bind(addr)
        .await
        .map_err(|e| format!("bind local admin {}: {}", addr, e))?;
    info!("[local-ui] Agent local admin page ready at http://{}", addr);
    axum::serve(listener, app)
        .await
        .map_err(|e| format!("local admin serve error: {}", e))
}

async fn handle_index() -> Html<&'static str> {
    Html(LOCAL_ADMIN_HTML)
}

async fn handle_status(State(rt): State<Arc<AgentRuntime>>) -> impl IntoResponse {
    match rt.local_status().await {
        Ok(st) => (StatusCode::OK, Json(serde_json::to_value(st).unwrap())).into_response(),
        Err(e) => (StatusCode::INTERNAL_SERVER_ERROR, Json(serde_json::json!({ "error": e }))).into_response(),
    }
}

async fn handle_discover() -> impl IntoResponse {
    let hubs = tokio::task::spawn_blocking(|| discover_hubs(Duration::from_millis(1500)))
        .await
        .unwrap_or_default();
    Json(hubs)
}

#[derive(Deserialize)]
#[serde(rename_all = "camelCase")]
struct PairPreviewReq {
    hub_url: String,
}

async fn handle_pair_preview(
    State(rt): State<Arc<AgentRuntime>>,
    Json(req): Json<PairPreviewReq>,
) -> impl IntoResponse {
    match rt.preview_pair(&req.hub_url).await {
        Ok(info) => (StatusCode::OK, Json(serde_json::to_value(info).unwrap())).into_response(),
        Err(e) => (StatusCode::BAD_REQUEST, Json(serde_json::json!({ "error": e }))).into_response(),
    }
}

#[derive(Deserialize)]
#[serde(rename_all = "camelCase")]
struct PairConfirmReq {
    hub_url: String,
    pairing_code: String,
    expected_fingerprint: Option<String>,
    display_name: Option<String>,
}

async fn handle_pair_confirm(
    State(rt): State<Arc<AgentRuntime>>,
    Json(req): Json<PairConfirmReq>,
) -> impl IntoResponse {
    match rt
        .confirm_pair(
            &req.hub_url,
            &req.pairing_code,
            req.expected_fingerprint,
            req.display_name,
        )
        .await
    {
        Ok(res) => (StatusCode::OK, Json(serde_json::json!({"deviceId":res.device_id,"hubId":res.hub_id,"hubFingerprint":res.hub_fingerprint,"sasCode":res.sas_code}))).into_response(),
        Err(e) => (StatusCode::BAD_REQUEST, Json(serde_json::json!({ "error": e }))).into_response(),
    }
}

async fn handle_unpair(State(rt): State<Arc<AgentRuntime>>) -> impl IntoResponse {
    match rt.unpair_hub().await {
        Ok(()) => (StatusCode::OK, Json(serde_json::json!({ "ok": true }))).into_response(),
        Err(e) => (StatusCode::INTERNAL_SERVER_ERROR, Json(serde_json::json!({ "error": e }))).into_response(),
    }
}

#[derive(Deserialize)]
#[serde(rename_all = "camelCase")]
struct SourcePermReq {
    allow_preview: bool,
    allow_record: bool,
    #[serde(default)]
    refresh_snapshot: bool,
}

async fn handle_source_perms(
    State(rt): State<Arc<AgentRuntime>>,
    Path(source_id): Path<String>,
    Json(req): Json<SourcePermReq>,
) -> impl IntoResponse {
    match rt
        .set_source_permissions(&source_id, req.allow_preview, req.allow_record, req.refresh_snapshot)
        .await
    {
        Ok(()) => (StatusCode::OK, Json(serde_json::json!({ "ok": true }))).into_response(),
        Err(e) => (StatusCode::BAD_REQUEST, Json(serde_json::json!({ "error": e }))).into_response(),
    }
}

#[derive(Deserialize)]
#[serde(rename_all = "camelCase")]
struct UploadPolicyReq {
    allow_upload: bool,
    allowed_target_ids: Vec<String>,
}

async fn handle_upload_policy(
    State(rt): State<Arc<AgentRuntime>>,
    Json(req): Json<UploadPolicyReq>,
) -> impl IntoResponse {
    match rt.set_upload_policy(req.allow_upload, req.allowed_target_ids).await {
        Ok(()) => (StatusCode::OK, Json(serde_json::json!({ "ok": true }))).into_response(),
        Err(e) => (StatusCode::BAD_REQUEST, Json(serde_json::json!({ "error": e }))).into_response(),
    }
}

async fn handle_local_stop(State(rt): State<Arc<AgentRuntime>>) -> impl IntoResponse {
    match rt.local_stop_all().await {
        Ok(stopped) => (StatusCode::OK, Json(serde_json::json!({ "ok": true, "stoppedTracks": stopped }))).into_response(),
        Err(e) => (StatusCode::INTERNAL_SERVER_ERROR, Json(serde_json::json!({ "error": e }))).into_response(),
    }
}

#[derive(Deserialize)]
#[serde(rename_all = "camelCase")]
struct MockFaultReq {
    action: String,
    target: Option<String>,
    size_bytes: Option<usize>,
}

async fn handle_mock_fault(
    State(rt): State<Arc<AgentRuntime>>,
    Json(req): Json<MockFaultReq>,
) -> impl IntoResponse {
    match rt.engine.mock_inject_fault(&req.action, req.target, req.size_bytes).await {
        Ok(msg) => (StatusCode::OK, Json(serde_json::json!({ "ok": true, "message": msg }))).into_response(),
        Err(e) => (StatusCode::BAD_REQUEST, Json(serde_json::json!({ "error": e }))).into_response(),
    }
}

#[derive(Deserialize)]
#[serde(rename_all = "camelCase")]
struct SimInterruptReq {
    interrupt_after_bytes: i64,
    #[serde(default)]
    chunk_size_bytes: i64,
}

async fn handle_sim_interrupt(
    State(rt): State<Arc<AgentRuntime>>,
    Json(req): Json<SimInterruptReq>,
) -> impl IntoResponse {
    rt.uploader
        .set_simulate_interrupt_once(req.interrupt_after_bytes, req.chunk_size_bytes);
    (StatusCode::OK, Json(serde_json::json!({ "ok": true })))
}

const LOCAL_ADMIN_HTML: &str = r#"<!doctype html>
<html lang="zh-CN">
<head>
<meta charset="utf-8" />
<meta name="viewport" content="width=device-width,initial-scale=1" />
<title>lumi-agent 本机授权与录制控制</title>
<style>
  :root { color-scheme: dark; }
  body { font-family: -apple-system, BlinkMacSystemFont, "Segoe UI", sans-serif; background:#090d16; color:#e2e8f0; margin:0; padding:20px; }
  .wrap { max-width:860px; margin:0 auto; display:grid; gap:16px; }
  .card { background:#111827; border:1px solid #1f2937; border-radius:14px; padding:18px; }
  .rec-banner { background:#7f1d1d; border:1px solid #ef4444; display:flex; justify-content:space-between; align-items:center; gap:12px; }
  .row { display:flex; align-items:center; justify-content:space-between; gap:12px; flex-wrap:wrap; }
  .pill { padding:3px 10px; border-radius:999px; font-size:12px; font-weight:600; background:#1e293b; color:#94a3b8; }
  .pill.ok { background:#064e3b; color:#6ee7b7; }
  .pill.warn { background:#78350f; color:#fcd34d; }
  .pill.err { background:#7f1d1d; color:#fca5a5; }
  button { background:#38bdf8; color:#082f49; border:0; border-radius:9px; padding:8px 14px; font-weight:600; cursor:pointer; }
  button.danger { background:#ef4444; color:#fff; }
  button.secondary { background:#1e293b; color:#e2e8f0; border:1px solid #334155; }
  input { background:#0f172a; color:#f8fafc; border:1px solid #334155; border-radius:8px; padding:8px 10px; }
  table { width:100%; border-collapse:collapse; font-size:14px; }
  th, td { text-align:left; padding:8px; border-bottom:1px solid #1f2937; }
  code { font-size:12px; color:#7dd3fc; word-break:break-all; }
</style>
</head>
<body>
<div class="wrap">
  <div class="card row">
    <div>
      <h2 style="margin:0">lumi-agent 本机授权中心 (127.0.0.1)</h2>
      <div id="meta" style="font-size:13px;color:#94a3b8;margin-top:4px">加载中...</div>
    </div>
    <div id="badges" class="row"></div>
  </div>

  <div id="recBanner" class="card rec-banner" style="display:none">
    <div>
      <strong style="font-size:16px">● 本机正在录制中</strong>
      <div id="recDetail" style="font-size:13px;color:#fecaca;margin-top:4px"></div>
    </div>
    <button class="danger" onclick="localStop()">立即本机停止录制</button>
  </div>

  <div class="card">
    <div class="row" style="margin-bottom:10px">
      <h3 style="margin:0">Hub 配对与信任指纹</h3>
      <button class="secondary" onclick="discoverHubs()">扫描局域网 Hub (mDNS)</button>
    </div>
    <div id="hubStatus" style="margin-bottom:10px;font-size:14px"></div>
    <div id="discoveredList" style="margin-bottom:10px"></div>
    <div class="row">
      <input id="hubUrl" placeholder="Hub 地址，如 https://192.168.1.10:8443" style="flex:1;min-width:240px" />
      <input id="pairCode" placeholder="6 位配对码" style="width:120px" />
      <input id="devName" placeholder="设备显示名（可选）" style="width:160px" />
      <button class="secondary" onclick="previewPair()">1. 获取指纹核对码</button>
      <button onclick="confirmPair()">2. 确认配对</button>
    </div>
    <div id="pairPreview" style="margin-top:10px;font-size:13px;color:#93c5fd"></div>
  </div>

  <div class="card">
    <h3 style="margin:0 0 10px">本机采集源授权（随时可撤权）</h3>
    <table>
      <thead><tr><th>采集源</th><th>类型</th><th>预览授权</th><th>录制授权</th><th>状态</th></tr></thead>
      <tbody id="sourcesBody"></tbody>
    </table>
  </div>

  <div class="card">
    <h3 style="margin:0 0 10px">归档上传授权与白名单</h3>
    <div id="uploadPolicy"></div>
    <h4 style="margin:14px 0 8px">本机待传 / 已校验队列（默认永久保留本地原片）</h4>
    <table>
      <thead><tr><th>分段</th><th>大小</th><th>状态</th><th>本地文件</th></tr></thead>
      <tbody id="uploadsBody"></tbody>
    </table>
  </div>
</div>
<script>
function esc(val) {
  const node=document.createElement('span')
  node.textContent=String(val)
  return node.innerHTML.replaceAll('"','&quot;').replaceAll("'","&#39;")
}
let lastPreviewFp = null;
let currentState = null;

async function refresh() {
  const res = await fetch('/local/status');
  const st = await res.json();
  currentState = st;
  document.getElementById('meta').textContent = `设备 ID: ${st.identity.deviceId} · 名称: ${st.identity.displayName} · 引擎: ${st.engineKind}`;
  document.getElementById('badges').innerHTML = `
    <span class="pill ${st.hubConnected ? 'ok' : 'warn'}">${st.hubConnected ? 'Hub 已连接' : 'Hub 未连接'}</span>
    <span class="pill ${st.engineConnected ? 'ok' : 'err'}">${st.engineConnected ? '引擎就绪' : '引擎离线'}</span>
  `;

  const rec = st.activeRecording;
  const banner = document.getElementById('recBanner');
  if (rec && rec.tracks && rec.tracks.length > 0) {
    banner.style.display = 'flex';
    document.getElementById('recDetail').textContent = `归属: ${rec.ownership} · 会话: ${rec.sessionId || '未知'} · 活跃轨数: ${rec.tracks.length}`;
  } else {
    banner.style.display = 'none';
  }

  document.getElementById('hubStatus').innerHTML = st.identity.hubUrl
    ? `已配对 Hub: <code>${esc(st.identity.hubUrl)}</code> (指纹: <code>${esc(st.identity.hubFingerprint || '明文 HTTP 模式')}</code>) <button class="secondary" style="margin-left:8px" onclick="unpair()">解除配对</button>`
    : '尚未配对任何 Hub。';

  const tbody = document.getElementById('sourcesBody');
  tbody.innerHTML = st.sources.map(s => {
    const drifted = (st.driftedSources || []).includes(s.sourceId);
    return `<tr>
      <td><strong>${esc(s.name)}</strong><br><code>${esc(s.sourceId)}</code></td>
      <td>${esc(s.kind)}</td>
      <td><input type="checkbox" ${s.allowPreview ? 'checked' : ''} onchange="togglePerm(this.closest('tr').querySelector('code').textContent, this.checked, ${s.allowRecord})" /></td>
      <td><input type="checkbox" ${s.allowRecord ? 'checked' : ''} onchange="togglePerm(this.closest('tr').querySelector('code').textContent, ${s.allowPreview}, this.checked)" /></td>
      <td>${drifted ? '<span class="pill err">源漂移(预览已阻断)</span>' : '<span class="pill ok">正常</span>'}</td>
    </tr>`;
  }).join('');

  const allowed = new Set(st.identity.allowedTargetIds || []);
  const wildcard = allowed.has('*');
  let targetChecks = `<label><input type="checkbox" id="allowUp" ${st.identity.allowUpload ? 'checked' : ''} onchange="saveUploadPolicy()"> 允许向已配对 Hub 上传原片</label>
    <label style="margin-left:16px"><input type="checkbox" id="allowAllTargets" ${wildcard ? 'checked' : ''} onchange="saveUploadPolicy()"> 允许该 Hub 的全部归档目标 (*)</label>`;
  if (st.knownTargets && st.knownTargets.length > 0) {
    targetChecks += '<div style="margin-top:8px;display:flex;gap:12px;flex-wrap:wrap">' + st.knownTargets.map(t =>
      `<label><input type="checkbox" class="tgtCheck" value="${esc(t.targetId)}" ${(wildcard || allowed.has(t.targetId)) ? 'checked' : ''} ${wildcard ? 'disabled' : ''} onchange="saveUploadPolicy()"> ${esc(t.name)} (${esc(t.targetId)})</label>`
    ).join('') + '</div>';
  }
  document.getElementById('uploadPolicy').innerHTML = targetChecks;

  document.getElementById('uploadsBody').innerHTML = (st.uploads || []).map(u =>
    `<tr><td>${esc(u.segmentId)} (#${u.sequence})</td><td>${(u.sizeBytes/1024).toFixed(1)} KB</td><td><span class="pill ${u.status==='verified'?'ok':u.status==='conflict'?'err':'warn'}">${esc(u.status)}</span>${u.lastError?'<br><small>'+esc(u.lastError)+'</small>':''}</td><td><code>${esc(u.localPath)}</code></td></tr>`
  ).join('') || '<tr><td colspan="4" style="color:#64748b">暂无录制分段</td></tr>';
}

async function discoverHubs() {
  document.getElementById('discoveredList').textContent = '正在扫描 mDNS...';
  const res = await fetch('/local/discover');
  const hubs = await res.json();
  if (!hubs.length) {
    document.getElementById('discoveredList').textContent = '未发现局域网 Hub，可手动输入地址。';
    return;
  }
  document.getElementById('discoveredList').innerHTML = hubs.map(h =>
    `<button class="secondary" style="margin-right:8px" data-url="${esc(h.url)}" onclick="document.getElementById('hubUrl').value=this.dataset.url">使用 ${esc(h.url)}</button>`
  ).join('');
}

async function previewPair() {
  const hubUrl = document.getElementById('hubUrl').value.trim();
  const res = await fetch('/local/pair/preview', { method:'POST', headers:{'Content-Type':'application/json'}, body: JSON.stringify({ hubUrl }) });
  const data = await res.json();
  if (!res.ok) { alert(data.error); return; }
  lastPreviewFp = data.hubFingerprint || null;
  document.getElementById('pairPreview').innerHTML = `请核对 Hub 指纹与安全码 <strong>${esc(data.sasCode)}</strong> · 指纹: <code>${esc(data.hubFingerprint || '明文 HTTP 模式')}</code>`;
}

async function confirmPair() {
  const hubUrl = document.getElementById('hubUrl').value.trim();
  const pairingCode = document.getElementById('pairCode').value.trim();
  const displayName = document.getElementById('devName').value.trim() || null;
  const res = await fetch('/local/pair/confirm', { method:'POST', headers:{'Content-Type':'application/json'}, body: JSON.stringify({ hubUrl, pairingCode, expectedFingerprint: lastPreviewFp, displayName }) });
  const data = await res.json();
  if (!res.ok) { alert(data.error); return; }
  document.getElementById('pairPreview').textContent = `配对成功！安全核对码: ${esc(data.sasCode)}`;
  refresh();
}

async function unpair() {
  await fetch('/local/unpair', { method:'POST' });
  refresh();
}

async function togglePerm(sourceId, allowPreview, allowRecord) {
  await fetch(`/local/sources/${encodeURIComponent(sourceId)}/permissions`, {
    method:'POST', headers:{'Content-Type':'application/json'},
    body: JSON.stringify({ allowPreview, allowRecord, refreshSnapshot: true })
  });
  refresh();
}

async function saveUploadPolicy() {
  const allowUpload = document.getElementById('allowUp').checked;
  const allowAll = document.getElementById('allowAllTargets').checked;
  let allowedTargetIds = allowAll ? ['*'] : Array.from(document.querySelectorAll('.tgtCheck:checked')).map(el => el.value);
  await fetch('/local/upload-policy', {
    method:'POST', headers:{'Content-Type':'application/json'},
    body: JSON.stringify({ allowUpload, allowedTargetIds })
  });
  refresh();
}

async function localStop() {
  await fetch('/local/stop', { method:'POST' });
  refresh();
}

refresh();
setInterval(refresh, 2500);
</script>
</body>
</html>
"#;
