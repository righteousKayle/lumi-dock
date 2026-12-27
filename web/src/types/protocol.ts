export interface SourceInfo {
  sourceId: string
  name: string
  kind: 'display' | 'window' | 'scene' | 'composite' | 'mock' | string
  allowPreview: boolean
  allowRecord: boolean
  independentStop: boolean
  conflictGroup: string | null
  capabilities: string[]
  snapshotHash?: string | null
}

export interface ActiveTrackSnapshot {
  trackId: string
  sourceId: string
  status: string
  startedAtUtc: string | null
  monotonicElapsedMs: number
  bytesWritten: number
  currentSegmentSeq: number
}

export interface ActiveRecordingSnapshot {
  ownership: 'none' | 'lumi_dock' | 'external_unknown' | string
  sessionId: string | null
  targetId: string | null
  tracks: ActiveTrackSnapshot[]
}

export interface PendingUploadSummary {
  sessionId: string
  trackId: string
  segmentId: string
  filename: string
  sizeBytes: number
  sha256: string
  status: string
}

export interface DeviceView {
  deviceId: string
  displayName: string
  os: string
  agentVersion: string
  engineKind: string
  engineConcurrencyLimit: number
  sources: SourceInfo[]
  allowUpload: boolean
  allowedTargetIds: string[]
  pairedAtUtc: string
  lastSeenAtUtc: string
  revoked: boolean
  online: boolean
  connectedAtUtc: string | null
  activeRecording: ActiveRecordingSnapshot
  localDiskFreeBytes: number
  engineConnected: boolean
  previewActiveSources: string[]
  pendingUploads: PendingUploadSummary[]
  unknownOwnership: boolean
}

export interface TargetSummary {
  targetId: string
  name: string
  kind: 'local' | 'nas' | string
  available: boolean
  unavailableReason: string | null
  rootPath?: string
  sentinelFile?: string
}

export interface PreviewFrameMeta {
  deviceId: string
  sourceId: string
  capturedAtUtc: string
  receivedAtUtc: string
  width: number
  height: number
  seq: number
  mimeType: string
  cleared?: boolean
  reason?: string
}

export interface ClockSyncSample {
  pingId: string
  phase: string
  hubSendUtc: string
  agentRecvUtc: string
  agentSendUtc: string
  hubRecvUtc: string
  agentRecvMonoMs: number
  rttMs: number
  offsetMs: number
}

export interface DeviceClockSync {
  deviceId: string
  deviceName: string
  initialOffsetMs: number | null
  finalOffsetMs: number | null
  meanRttMs: number | null
  estimatedDriftMsPerHour: number | null
  samples: ClockSyncSample[]
}

export interface TrackTiming {
  commandIssuedAtUtc: string | null
  engineConfirmedAtUtc: string | null
  firstFrameAtUtc: string | null
  firstFrameKnown: boolean
  stoppedAtUtc: string | null
  monotonicDurationMs: number
}

export interface ManifestSegment {
  segmentId: string
  sequence: number
  relativePath: string | null
  sizeBytes: number
  sha256: string
  verified: boolean
  verifiedAtUtc: string | null
  startedAtUtc: string | null
  endedAtUtc: string | null
  durationMs: number
  conflictError: string | null
}

export interface ManifestAnomaly {
  anomalyId?: string
  deviceId?: string | null
  trackId?: string | null
  sourceId?: string | null
  code: string
  severity: 'info' | 'warning' | 'critical' | string
  message: string
  startedAtUtc: string
  endedAtUtc: string | null
  details?: Record<string, unknown>
}

export interface ManifestTrack {
  trackId: string
  dirName: string
  deviceId: string
  deviceName: string
  sourceId: string
  sourceName: string
  label: string
  recordingStatus: string
  archiveStatus: string
  errorCode: string | null
  errorMessage: string | null
  timing: TrackTiming
  expectedSegmentCount: number | null
  verifiedSegmentCount: number
  missingSegmentSequences: number[]
  segments: ManifestSegment[]
  anomalies: ManifestAnomaly[]
}

export interface SessionSummary {
  totalTracks: number
  finishedTracks: number
  failedTracks: number
  archivedTracks: number
  missingSegmentTracks: number
  noMediaTracks: number
}

export interface SessionManifest {
  schemaVersion: string
  sessionId: string
  name: string
  createdAtUtc: string
  startedAtUtc: string | null
  endedAtUtc: string | null
  status: string
  archiveTarget: {
    targetId: string
    name: string
    kind: string
  }
  summary: SessionSummary
  clockSync: DeviceClockSync[]
  tracks: ManifestTrack[]
  anomalies: ManifestAnomaly[]
}

export interface MarkerRecord {
  markerId: string
  relativeMs: number
  createdAtUtc: string
  source: 'manual' | 'external' | string
  trackId: string | null
  label: string
  note: string | null
  metadata: Record<string, unknown> | null
}

export interface MarkersManifest {
  schemaVersion: string
  sessionId: string
  sessionStartedAtUtc: string | null
  markers: MarkerRecord[]
}

export interface HubSnapshot {
  hubId: string
  serverTimeUtc: string
  isLocal: boolean
  devices: DeviceView[]
  targets: TargetSummary[]
  sessions: SessionManifest[]
  previews: PreviewFrameMeta[]
}

export interface AuthMe {
  authorized: boolean
  isLocal: boolean
  clientId?: string
  label?: string
}

export interface ConsoleClient {
  clientId: string
  label: string
  userAgent: string
  status: 'pending' | 'approved' | 'revoked' | string
  approvalCode: string
  createdAtUtc: string
  approvedAtUtc: string | null
  lastSeenAtUtc: string
}

export interface PairingCodeInfo {
  code: string
  expiresAtUtc: string
  hubId: string
  hubUrl: string
  hubFingerprint: string
  hubSas: string
}

export interface QRInviteInfo {
  code: string
  expiresAtUtc: string
  joinUrl: string
}

export interface StartTrackSelection {
  deviceId: string
  sourceId: string
  label: string
}

export interface PreflightTrackResult {
  deviceId: string
  deviceName: string
  sourceId: string
  label: string
  ready: boolean
  errorCode: string | null
  errorMessage: string | null
  conflictGroup: string | null
}

export interface PreflightResponse {
  ready: boolean
  targetAvailable: boolean
  targetUnavailableReason?: string
  tracks: PreflightTrackResult[]
}
