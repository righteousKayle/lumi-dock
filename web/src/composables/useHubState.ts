import { computed, reactive, ref } from 'vue'
import { HubSSEClient } from '../services/sse'
import { hubApi, setStoredToken } from '../services/transport'
import type {
  AuthMe,
  ConsoleClient,
  DeviceView,
  ManifestAnomaly,
  PreviewFrameMeta,
  SessionManifest,
  TargetSummary,
} from '../types/protocol'

function makeViewerId(): string {
  return `view_${Math.random().toString(36).slice(2, 10)}${Date.now().toString(36)}`
}

const viewerId = makeViewerId()
const auth = ref<AuthMe | null>(null)
const authLoading = ref(true)
const sseConnected = ref(false)
const hubId = ref('')
const isLocal = ref(false)
const devices = ref<DeviceView[]>([])
const targets = ref<TargetSummary[]>([])
const sessions = ref<SessionManifest[]>([])
const consoleClients = ref<ConsoleClient[]>([])
const latestAnomalies = ref<ManifestAnomaly[]>([])
const toastMessage = ref<string | null>(null)
const toastKind = ref<'info' | 'error' | 'success'>('info')

// Map key: `${deviceId}:${sourceId}`
const previewFrames = reactive<Record<string, PreviewFrameMeta>>({})
const subscribedPreviews = reactive<Record<string, boolean>>({})

const theme = ref<'dark' | 'light'>(
  (typeof localStorage !== 'undefined' && localStorage.getItem('lumidock_theme') === 'light')
    ? 'light'
    : 'dark'
)

function applyTheme(t: 'dark' | 'light') {
  theme.value = t
  if (typeof document !== 'undefined') {
    document.documentElement.classList.toggle('dark', t === 'dark')
  }
  try {
    localStorage.setItem('lumidock_theme', t)
  } catch {
    // ignore
  }
}

applyTheme(theme.value)

let toastTimer: number | null = null
function showToast(msg: string, kind: 'info' | 'error' | 'success' = 'info') {
  toastMessage.value = msg
  toastKind.value = kind
  if (toastTimer !== null) window.clearTimeout(toastTimer)
  toastTimer = window.setTimeout(() => {
    toastMessage.value = null
  }, 4200)
}

let sseClient: HubSSEClient | null = null
let refreshInFlight = false
let refreshPending = false

async function refreshSnapshot() {
  if (refreshInFlight) {
    refreshPending = true
    return
  }
  refreshInFlight = true
  try {
    const snap = await hubApi.getSnapshot()
    hubId.value = snap.hubId
    isLocal.value = snap.isLocal
    devices.value = snap.devices || []
    targets.value = snap.targets || []
    sessions.value = snap.sessions || []
    for (const p of snap.previews || []) {
      previewFrames[`${p.deviceId}:${p.sourceId}`] = p
    }
    if (snap.isLocal) {
      hubApi
        .listConsoleClients()
        .then((c) => {
          consoleClients.value = c || []
        })
        .catch(() => {})
    }
  } catch (err) {
    if (err instanceof Error && err.message.includes('批准')) {
      auth.value = { authorized: false, isLocal: false }
      stopRealtime()
    }
  } finally {
    refreshInFlight = false
    if (refreshPending) {
      refreshPending = false
      void refreshSnapshot()
    }
  }
}

async function refreshTargets() {
  try {
    targets.value = await hubApi.getTargets()
  } catch {
    // ignore
  }
}

async function startRealtime() {
  stopRealtime()
  await refreshSnapshot()
  await refreshTargets()

  sseClient = new HubSSEClient(viewerId, {
    onConnected: () => {
      sseConnected.value = true
      void refreshSnapshot()
      // Re-subscribe previews that this browser wants open
      for (const key of Object.keys(subscribedPreviews)) {
        if (subscribedPreviews[key]) {
          const [devId, srcId] = key.split(':')
          void hubApi.subscribePreview(viewerId, devId, srcId).catch(() => {})
        }
      }
    },
    onDisconnected: () => {
      sseConnected.value = false
    },
    onEvent: (event, data) => {
      if (event === 'preview_frame') {
        const meta = data as PreviewFrameMeta
        const key = `${meta.deviceId}:${meta.sourceId}`
        if (meta.cleared) {
          delete previewFrames[key]
        } else {
          previewFrames[key] = meta
        }
        return
      }
      if (event === 'anomaly') {
        const anom = data as ManifestAnomaly
        latestAnomalies.value = [anom, ...latestAnomalies.value].slice(0, 20)
        if (anom.severity === 'critical') {
          showToast(anom.message, 'error')
        }
        void refreshSnapshot()
        return
      }
      if (event === 'targets_updated') {
        void refreshTargets()
        void refreshSnapshot()
        return
      }
      void refreshSnapshot()
    },
  })
  sseClient.start()
}

function stopRealtime() {
  if (sseClient) {
    sseClient.stop()
    sseClient = null
  }
  sseConnected.value = false
}

async function initAuthAndConnect() {
  authLoading.value = true
  try {
    // Check one-time QR token in URL (?qr=...)
    const params = new URLSearchParams(window.location.search)
    const qrCode = params.get('qr')
    if (qrCode) {
      try {
        const res = await hubApi.redeemQr(qrCode)
        if (res.token) setStoredToken(res.token)
        params.delete('qr')
        const cleanUrl = window.location.pathname + (params.toString() ? `?${params}` : '')
        window.history.replaceState({}, '', cleanUrl)
        showToast('已通过二维码完成控制台授权', 'success')
      } catch (e) {
        showToast(e instanceof Error ? e.message : '二维码授权失败', 'error')
      }
    }

    const me = await hubApi.getAuthMe()
    auth.value = me
    isLocal.value = me.isLocal
    if (me.authorized) {
      await startRealtime()
    }
  } finally {
    authLoading.value = false
  }
}

async function setPreviewSubscribed(deviceId: string, sourceId: string, enabled: boolean) {
  const key = `${deviceId}:${sourceId}`
  if (enabled) {
    subscribedPreviews[key] = true
    await hubApi.subscribePreview(viewerId, deviceId, sourceId)
  } else {
    delete subscribedPreviews[key]
    delete previewFrames[key]
    await hubApi.unsubscribePreview(viewerId, deviceId, sourceId)
  }
}

const activeRecordingSession = computed(() =>
  sessions.value.find((s) => s.status === 'recording' || s.status === 'stopping') || null
)

export function useHubState() {
  return {
    viewerId,
    auth,
    authLoading,
    sseConnected,
    hubId,
    isLocal,
    devices,
    targets,
    sessions,
    consoleClients,
    latestAnomalies,
    previewFrames,
    subscribedPreviews,
    activeRecordingSession,
    theme,
    toastMessage,
    toastKind,
    applyTheme,
    showToast,
    initAuthAndConnect,
    refreshSnapshot,
    refreshTargets,
    startRealtime,
    stopRealtime,
    setPreviewSubscribed,
  }
}
