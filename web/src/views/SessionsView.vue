<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import SyncPlayer from '../components/SyncPlayer.vue'
import TrackStatusBadge from '../components/TrackStatusBadge.vue'
import { useHubState } from '../composables/useHubState'
import { hubApi } from '../services/transport'
import type { MarkersManifest, SessionManifest } from '../types/protocol'

const { sessions, showToast } = useHubState()

const selectedId = ref('')
const detailSession = ref<SessionManifest | null>(null)
const detailMarkers = ref<MarkersManifest | null>(null)
const showRawJson = ref(false)
const newMarkerLabel = ref('')

watch(
  sessions,
  (list) => {
    if (!selectedId.value && list.length > 0) {
      selectedId.value = list[0].sessionId
    }
    if (selectedId.value) {
      void loadDetail(selectedId.value)
    }
  },
  { immediate: true }
)

watch(selectedId, (id) => {
  if (id) void loadDetail(id)
})

async function loadDetail(sessionId: string) {
  try {
    const res = await hubApi.getSession(sessionId)
    detailSession.value = res.session
    detailMarkers.value = res.markers
  } catch {
    // ignore
  }
}

async function addPostMarker() {
  if (!detailSession.value || !newMarkerLabel.value.trim()) return
  try {
    await hubApi.addMarker(detailSession.value.sessionId, newMarkerLabel.value.trim())
    newMarkerLabel.value = ''
    await loadDetail(detailSession.value.sessionId)
    showToast('已写入 markers.json', 'success')
  } catch (e) {
    showToast(e instanceof Error ? e.message : '添加标记失败', 'error')
  }
}

function formatBytes(n: number) {
  if (n < 1024) return `${n} B`
  if (n < 1024 * 1024) return `${(n / 1024).toFixed(1)} KB`
  return `${(n / (1024 * 1024)).toFixed(2)} MB`
}

function formatDuration(ms: number) {
  const sec = Math.max(0, Math.floor(ms / 1000))
  const m = String(Math.floor(sec / 60)).padStart(2, '0')
  const s = String(sec % 60).padStart(2, '0')
  return `${m}:${s}`
}

const summaryHeadline = computed(() => {
  const s = detailSession.value?.summary
  if (!s) return ''
  return `${s.finishedTracks} 路录完 · ${s.failedTracks} 路启动失败 · ${s.archivedTracks} 路已归档`
})
</script>

<template>
  <div class="grid gap-5 lg:grid-cols-12">
    <!-- Session List -->
    <aside class="space-y-2 lg:col-span-4">
      <h2 class="text-sm font-bold text-slate-400">录制会话列表</h2>
      <div
        v-if="sessions.length === 0"
        class="rounded-2xl border border-dashed border-slate-700 p-8 text-center text-sm text-slate-500"
      >
        还没有录制记录
      </div>
      <button
        v-for="s in sessions"
        :key="s.sessionId"
        type="button"
        class="w-full rounded-2xl border p-3.5 text-left transition"
        :class="
          selectedId === s.sessionId
            ? 'border-sky-500 bg-sky-500/10'
            : 'border-slate-200 bg-white hover:border-slate-400 dark:border-slate-800 dark:bg-slate-900/70 dark:hover:border-slate-700'
        "
        @click="selectedId = s.sessionId"
      >
        <div class="flex items-center justify-between gap-2">
          <span class="truncate text-sm font-semibold text-slate-900 dark:text-white">{{ s.name }}</span>
          <TrackStatusBadge kind="session" :status="s.status" />
        </div>
        <div class="mt-1.5 text-xs text-slate-500 dark:text-slate-400">
          {{ s.summary.finishedTracks }} 录完 / {{ s.summary.archivedTracks }} 已归档 / {{ s.summary.failedTracks }} 失败
        </div>
        <div class="mt-1 font-mono text-[11px] text-slate-500">
          {{ new Date(s.createdAtUtc).toLocaleString('zh-CN') }} · {{ s.archiveTarget.name }}
        </div>
      </button>
    </aside>

    <!-- Detail Panel -->
    <main v-if="detailSession" class="space-y-4 lg:col-span-8">
      <div class="rounded-2xl border border-slate-200 bg-white p-4 dark:border-slate-800 dark:bg-slate-900/70">
        <div class="flex flex-wrap items-start justify-between gap-3">
          <div>
            <div class="flex items-center gap-2">
              <h2 class="text-lg font-bold text-slate-900 dark:text-white">{{ detailSession.name }}</h2>
              <TrackStatusBadge kind="session" :status="detailSession.status" />
            </div>
            <p class="mt-1 text-sm font-medium text-sky-500">{{ summaryHeadline }}</p>
            <p class="mt-0.5 font-mono text-xs text-slate-500">
              ID: {{ detailSession.sessionId }} · 归档目标: {{ detailSession.archiveTarget.name }}
            </p>
          </div>
          <button
            type="button"
            class="rounded-xl border border-slate-700 px-3 py-1.5 text-xs text-slate-300 hover:bg-slate-800"
            @click="showRawJson = !showRawJson"
          >
            {{ showRawJson ? '隐藏清单 JSON' : '查看 session.json / markers.json' }}
          </button>
        </div>

        <!-- Session-level Anomalies -->
        <div v-if="detailSession.anomalies.length" class="mt-3 space-y-1.5">
          <div
            v-for="an in detailSession.anomalies"
            :key="an.anomalyId || an.startedAtUtc"
            class="rounded-xl border border-amber-500/30 bg-amber-500/10 px-3 py-2 text-xs text-amber-200"
          >
            <strong>[{{ an.code }}]</strong> {{ an.message }}
            <span class="ml-2 font-mono text-[11px] opacity-80">
              {{ an.startedAtUtc }}{{ an.endedAtUtc ? ` → ${an.endedAtUtc}` : ' (持续中)' }}
            </span>
          </div>
        </div>
      </div>

      <SyncPlayer v-if="detailSession.summary.archivedTracks" :key="detailSession.sessionId"
        :session="detailSession" :markers="detailMarkers?.markers || []" />
      <!-- Tracks & Segments Verification -->
      <div class="space-y-3">
        <h3 class="text-sm font-bold text-slate-400">逐轨录制与收片校验</h3>
        <div
          v-for="tr in detailSession.tracks"
          :key="tr.trackId"
          class="rounded-2xl border border-slate-200 bg-white p-4 dark:border-slate-800 dark:bg-slate-900/70"
        >
          <div class="flex flex-wrap items-center justify-between gap-2">
            <div>
              <div class="font-semibold text-slate-900 dark:text-white">
                {{ tr.dirName }} · {{ tr.label }}
                <span class="text-xs font-normal text-slate-400">({{ tr.deviceName }})</span>
              </div>
              <div class="mt-0.5 font-mono text-[11px] text-slate-500">
                trackId: {{ tr.trackId }} · 单调时长: {{ formatDuration(tr.timing.monotonicDurationMs) }} · 首帧时间:
                {{ tr.timing.firstFrameKnown ? tr.timing.firstFrameAtUtc : '未知 (unknown)' }}
              </div>
            </div>
            <div class="flex flex-wrap items-center gap-2">
              <TrackStatusBadge kind="recording" :status="tr.recordingStatus" />
              <TrackStatusBadge kind="archive" :status="tr.archiveStatus" />
            </div>
          </div>

          <p v-if="tr.errorMessage" class="mt-2 rounded-lg bg-rose-500/10 px-3 py-1.5 text-xs text-rose-400">
            原因：{{ tr.errorMessage }} ({{ tr.errorCode }})
          </p>

          <p
            v-if="tr.missingSegmentSequences.length"
            class="mt-2 rounded-lg bg-amber-500/10 px-3 py-1.5 text-xs text-amber-300"
          >
            还缺分段序号：{{ tr.missingSegmentSequences.map((n) => String(n).padStart(2, '0')).join('、') }}
            （已校验 {{ tr.verifiedSegmentCount }} / 预期 {{ tr.expectedSegmentCount }}）
          </p>

          <!-- Track Anomalies -->
          <div v-for="an in tr.anomalies" :key="an.anomalyId || an.startedAtUtc" class="mt-2 rounded-lg bg-rose-500/15 px-3 py-1.5 text-xs text-rose-300">
            ⚠ [{{ an.code }}] {{ an.message }} ({{ an.startedAtUtc }})
          </div>

          <!-- Segments Table -->
          <div v-if="tr.segments.length" class="mt-3 overflow-x-auto">
            <table class="w-full text-left text-xs">
              <thead class="border-b border-slate-800 text-slate-400">
                <tr>
                  <th class="py-1.5 pr-3">相对路径</th>
                  <th class="py-1.5 pr-3">大小</th>
                  <th class="py-1.5 pr-3">SHA-256</th>
                  <th class="py-1.5">校验</th>
                </tr>
              </thead>
              <tbody>
                <tr v-for="seg in tr.segments" :key="seg.segmentId" class="border-b border-slate-800/50">
                  <td class="py-2 pr-3 font-mono text-slate-200">
                    {{ seg.relativePath || `${tr.dirName}/${String(seg.sequence).padStart(3, '0')}` }}
                  </td>
                  <td class="py-2 pr-3 tabular-nums text-slate-400">{{ formatBytes(seg.sizeBytes) }}</td>
                  <td class="py-2 pr-3 font-mono text-slate-400">{{ seg.sha256.slice(0, 12) }}…</td>
                  <td class="py-2">
                    <span v-if="seg.conflictError" class="text-rose-400">冲突: {{ seg.conflictError }}</span>
                    <span v-else-if="seg.verified" class="text-emerald-400">✓ 已校验落盘</span>
                    <span v-else class="text-amber-400">待上传/校验</span>
                  </td>
                </tr>
              </tbody>
            </table>
          </div>
        </div>
      </div>

      <!-- Clock Sync Telemetry -->
      <div
        v-if="detailSession.clockSync.length"
        class="rounded-2xl border border-slate-200 bg-white p-4 dark:border-slate-800 dark:bg-slate-900/70"
      >
        <h3 class="mb-2 text-sm font-bold text-slate-400">时间偏差与漂移测量（NTP 四时间戳）</h3>
        <div class="overflow-x-auto">
          <table class="w-full text-left text-xs">
            <thead class="border-b border-slate-800 text-slate-400">
              <tr>
                <th class="py-1.5 pr-3">设备</th>
                <th class="py-1.5 pr-3">采样数</th>
                <th class="py-1.5 pr-3">初始偏差 (ms)</th>
                <th class="py-1.5 pr-3">结束偏差 (ms)</th>
                <th class="py-1.5 pr-3">平均 RTT (ms)</th>
                <th class="py-1.5">估算漂移 (ms/h)</th>
              </tr>
            </thead>
            <tbody>
              <tr v-for="cs in detailSession.clockSync" :key="cs.deviceId" class="border-b border-slate-800/50 font-mono tabular-nums">
                <td class="py-2 pr-3 font-sans">{{ cs.deviceName || cs.deviceId }}</td>
                <td class="py-2 pr-3">{{ cs.samples.length }}</td>
                <td class="py-2 pr-3">{{ cs.initialOffsetMs?.toFixed(2) ?? '—' }}</td>
                <td class="py-2 pr-3">{{ cs.finalOffsetMs?.toFixed(2) ?? '—' }}</td>
                <td class="py-2 pr-3">{{ cs.meanRttMs?.toFixed(2) ?? '—' }}</td>
                <td class="py-2">{{ cs.estimatedDriftMsPerHour?.toFixed(2) ?? '—' }}</td>
              </tr>
            </tbody>
          </table>
        </div>
      </div>

      <!-- Markers Timeline -->
      <div class="rounded-2xl border border-slate-200 bg-white p-4 dark:border-slate-800 dark:bg-slate-900/70">
        <div class="mb-3 flex flex-wrap items-center justify-between gap-2">
          <h3 class="text-sm font-bold text-slate-400">时间标记 (markers.json)</h3>
          <div class="flex gap-2">
            <input
              v-model="newMarkerLabel"
              type="text"
              placeholder="补录标记名称..."
              class="rounded-lg border border-slate-700 bg-slate-950 px-2.5 py-1 text-xs text-white outline-none focus:border-sky-500"
              @keyup.enter="addPostMarker"
            />
            <button
              type="button"
              class="rounded-lg bg-sky-500 px-3 py-1 text-xs font-semibold text-slate-950"
              @click="addPostMarker"
            >
              添加
            </button>
          </div>
        </div>
        <div v-if="!detailMarkers?.markers.length" class="text-xs text-slate-500">暂无时间标记</div>
        <ul v-else class="space-y-2">
          <li
            v-for="m in detailMarkers.markers"
            :key="m.markerId"
            class="flex items-center justify-between rounded-xl border border-slate-800/70 bg-slate-950/60 px-3 py-2 text-xs"
          >
            <div>
              <span class="mr-2 font-mono font-semibold text-sky-400 tabular-nums">+{{ formatDuration(m.relativeMs) }}</span>
              <strong class="text-slate-100">{{ m.label }}</strong>
              <span v-if="m.note" class="ml-2 text-slate-400">{{ m.note }}</span>
            </div>
            <span
              class="rounded-full px-2 py-0.5 text-[10px]"
              :class="m.source === 'external' ? 'bg-violet-500/20 text-violet-300' : 'bg-slate-700 text-slate-300'"
            >
              {{ m.source === 'external' ? '外部事件' : '手动' }}
            </span>
          </li>
        </ul>
      </div>

      <!-- Raw JSON Inspector -->
      <div v-if="showRawJson" class="grid gap-3 md:grid-cols-2">
        <pre class="max-h-96 overflow-auto rounded-2xl border border-slate-800 bg-slate-950 p-3 text-[11px] text-sky-200">{{ JSON.stringify(detailSession, null, 2) }}</pre>
        <pre class="max-h-96 overflow-auto rounded-2xl border border-slate-800 bg-slate-950 p-3 text-[11px] text-emerald-200">{{ JSON.stringify(detailMarkers, null, 2) }}</pre>
      </div>
    </main>
  </div>
</template>
