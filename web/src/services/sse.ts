import { getStoredToken } from './transport'

export interface SSEHandlers {
  onConnected?: (viewerId: string) => void
  onEvent: (event: string, data: unknown) => void
  onDisconnected?: () => void
}

export class HubSSEClient {
  private es: EventSource | null = null
  private viewerId: string
  private handlers: SSEHandlers
  private closed = false
  private reconnectTimer: number | null = null

  constructor(viewerId: string, handlers: SSEHandlers) {
    this.viewerId = viewerId
    this.handlers = handlers
  }

  start() {
    this.closed = false
    this.connect()
  }

  stop() {
    this.closed = true
    if (this.reconnectTimer !== null) {
      window.clearTimeout(this.reconnectTimer)
      this.reconnectTimer = null
    }
    if (this.es) {
      this.es.close()
      this.es = null
    }
  }

  private connect() {
    if (this.closed) return
    const qs = new URLSearchParams({ viewerId: this.viewerId })
    const tok = getStoredToken()
    if (tok) qs.set('token', tok)
    const es = new EventSource(`/api/v1/events?${qs.toString()}`, { withCredentials: true })
    this.es = es

    es.addEventListener('connected', (ev: MessageEvent) => {
      try {
        const parsed = JSON.parse(ev.data)
        this.handlers.onConnected?.(parsed.viewerId || this.viewerId)
      } catch {
        this.handlers.onConnected?.(this.viewerId)
      }
    })

    const eventNames = [
      'devices_updated',
      'session_updated',
      'targets_updated',
      'console_clients_updated',
      'marker_added',
      'anomaly',
      'preview_frame',
    ]
    for (const name of eventNames) {
      es.addEventListener(name, (ev: MessageEvent) => {
        try {
          this.handlers.onEvent(name, JSON.parse(ev.data))
        } catch {
          this.handlers.onEvent(name, ev.data)
        }
      })
    }

    es.onerror = () => {
      es.close()
      this.es = null
      this.handlers.onDisconnected?.()
      if (!this.closed) {
        this.reconnectTimer = window.setTimeout(() => this.connect(), 2000)
      }
    }
  }
}
