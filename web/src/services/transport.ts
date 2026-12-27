import type {
  AuthMe,
  ConsoleClient,
  HubSnapshot,
  MarkerRecord,
  MarkersManifest,
  PairingCodeInfo,
  PreflightResponse,
  QRInviteInfo,
  SessionManifest,
  StartTrackSelection,
  TargetSummary,
} from '../types/protocol'

const TOKEN_STORAGE_KEY = 'lumidock_console_token'

export function getStoredToken(): string {
  try {
    return localStorage.getItem(TOKEN_STORAGE_KEY) || ''
  } catch {
    return ''
  }
}

export function setStoredToken(token: string) {
  try {
    if (token) {
      localStorage.setItem(TOKEN_STORAGE_KEY, token)
    } else {
      localStorage.removeItem(TOKEN_STORAGE_KEY)
    }
  } catch {
    // ignore storage restrictions
  }
}

/**
 * Decoupled local desktop Agent bridge abstraction.
 * Browser builds return isDesktop=false; future Tauri 2 builds inject Tauri invoke() calls here
 * without changing any Vue views or Hub transport logic.
 */
export interface LocalAgentBridge {
  readonly isDesktop: boolean
  localEmergencyStop(): Promise<void>
}

class BrowserLocalAgentBridge implements LocalAgentBridge {
  readonly isDesktop = false
  async localEmergencyStop(): Promise<void> {
    throw new Error('Browser console has no direct local Agent command channel')
  }
}

export const localAgentBridge: LocalAgentBridge = new BrowserLocalAgentBridge()

export class HubApiClient {
  private baseUrl: string

  constructor(baseUrl = '') {
    this.baseUrl = baseUrl.replace(/\/+$/, '')
  }

  private async request<T>(path: string, init: RequestInit = {}): Promise<T> {
    const headers = new Headers(init.headers)
    if (init.body && !headers.has('Content-Type')) {
      headers.set('Content-Type', 'application/json')
    }
    const tok = getStoredToken()
    if (tok && !headers.has('Authorization')) {
      headers.set('Authorization', `Bearer ${tok}`)
    }
    const res = await fetch(`${this.baseUrl}${path}`, {
      ...init,
      headers,
      credentials: 'include',
    })
    if (!res.ok) {
      let msg = `HTTP ${res.status}`
      try {
        const body = await res.json()
        if (body?.message) msg = body.message
        else if (body?.error) msg = body.error
      } catch {
        // ignore
      }
      throw new Error(msg)
    }
    if (res.status === 204) {
      return undefined as T
    }
    return (await res.json()) as T
  }

  getAuthMe() {
    return this.request<AuthMe>('/api/v1/auth/me')
  }

  requestConsoleAccess(label: string) {
    return this.request<ConsoleClient>('/api/v1/auth/request', {
      method: 'POST',
      body: JSON.stringify({ label }),
    })
  }

  pollConsoleAccess(clientId: string) {
    return this.request<{ status: string; token: string }>(
      `/api/v1/auth/poll?clientId=${encodeURIComponent(clientId)}`
    )
  }

  redeemQr(code: string) {
    return this.request<{ authorized: boolean; clientId: string; token: string }>(
      '/api/v1/auth/redeem-qr',
      {
        method: 'POST',
        body: JSON.stringify({ code }),
      }
    )
  }

  getSnapshot() {
    return this.request<HubSnapshot>('/api/v1/snapshot')
  }

  getTargets() {
    return this.request<TargetSummary[]>('/api/v1/targets')
  }

  renameDevice(deviceId: string, displayName: string) {
    return this.request<{ ok: boolean }>(`/api/v1/devices/${encodeURIComponent(deviceId)}`, {
      method: 'PATCH',
      body: JSON.stringify({ displayName }),
    })
  }

  subscribePreview(viewerId: string, deviceId: string, sourceId: string) {
    return this.request<{ subscribed: boolean }>('/api/v1/previews/subscribe', {
      method: 'POST',
      body: JSON.stringify({ viewerId, deviceId, sourceId }),
    })
  }

  unsubscribePreview(viewerId: string, deviceId?: string, sourceId?: string) {
    return this.request<{ subscribed: boolean }>('/api/v1/previews/unsubscribe', {
      method: 'POST',
      body: JSON.stringify({ viewerId, deviceId: deviceId || '', sourceId: sourceId || '' }),
    })
  }

  previewImageUrl(deviceId: string, sourceId: string, seq: number) {
    const tok = getStoredToken()
    const qs = new URLSearchParams({ seq: String(seq) })
    if (tok) qs.set('token', tok)
    return `${this.baseUrl}/api/v1/previews/${encodeURIComponent(deviceId)}/${encodeURIComponent(sourceId)}/latest.jpg?${qs.toString()}`
  }

  preflight(targetId: string, tracks: StartTrackSelection[]) {
    return this.request<PreflightResponse>('/api/v1/sessions/preflight', {
      method: 'POST',
      body: JSON.stringify({ targetId, tracks }),
    })
  }

  startSession(name: string, targetId: string, tracks: StartTrackSelection[]) {
    return this.request<SessionManifest>('/api/v1/sessions', {
      method: 'POST',
      body: JSON.stringify({ name, targetId, tracks }),
    })
  }

  getSession(sessionId: string) {
    return this.request<{ session: SessionManifest; markers: MarkersManifest }>(
      `/api/v1/sessions/${encodeURIComponent(sessionId)}`
    )
  }

  stopSession(sessionId: string, trackIds: string[] = [], reason = 'user_requested') {
    return this.request<SessionManifest>(`/api/v1/sessions/${encodeURIComponent(sessionId)}/stop`, {
      method: 'POST',
      body: JSON.stringify({ trackIds, reason }),
    })
  }

  addMarker(sessionId: string, label: string, note?: string, trackId?: string | null) {
    return this.request<MarkerRecord>(`/api/v1/sessions/${encodeURIComponent(sessionId)}/markers`, {
      method: 'POST',
      body: JSON.stringify({
        source: 'manual',
        label,
        note: note || null,
        trackId: trackId || null,
      }),
    })
  }

  // Hub local-only admin APIs (127.0.0.1)

  createPairingCode() {
    return this.request<PairingCodeInfo>('/api/v1/admin/pairing-code', { method: 'POST' })
  }

  createQrInvite(label = '手机浏览器') {
    return this.request<QRInviteInfo>('/api/v1/admin/qr-invite', {
      method: 'POST',
      body: JSON.stringify({ label }),
    })
  }

  listConsoleClients() {
    return this.request<ConsoleClient[]>('/api/v1/admin/clients')
  }

  approveConsoleClient(clientId: string) {
    return this.request<ConsoleClient>(`/api/v1/admin/clients/${encodeURIComponent(clientId)}/approve`, {
      method: 'POST',
    })
  }

  revokeConsoleClient(clientId: string) {
    return this.request<{ ok: boolean }>(`/api/v1/admin/clients/${encodeURIComponent(clientId)}/revoke`, {
      method: 'POST',
    })
  }

  upsertTarget(payload: {
    targetId?: string
    name: string
    kind: 'local' | 'nas'
    rootPath: string
    sentinelFile?: string
  }) {
    return this.request<{ target: TargetSummary; available: boolean; unavailableReason?: string }>(
      '/api/v1/admin/targets',
      {
        method: 'POST',
        body: JSON.stringify(payload),
      }
    )
  }

  deleteTarget(targetId: string) {
    return this.request<{ ok: boolean }>(`/api/v1/admin/targets/${encodeURIComponent(targetId)}`, {
      method: 'DELETE',
    })
  }

  revokeDevice(deviceId: string) {
    return this.request<{ ok: boolean }>(`/api/v1/admin/devices/${encodeURIComponent(deviceId)}/revoke`, {
      method: 'POST',
    })
  }
}

export const hubApi = new HubApiClient()
