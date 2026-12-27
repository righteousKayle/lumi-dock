<script setup lang="ts">
import { computed, onUnmounted, ref, watch } from 'vue'
import PreviewTile from '../components/PreviewTile.vue'
import TrackStatusBadge from '../components/TrackStatusBadge.vue'
import { useHubState } from '../composables/useHubState'
import { hubApi } from '../services/transport'
import type { PreflightResponse, StartTrackSelection } from '../types/protocol'

const {
  devices,
  targets,
  previewFrames,
  subscribedPreviews,
  activeRecordingSession,
  setPreviewSubscribed,
  showToast,
  refreshSnapshot,
} = useHubState()

const sessionName = ref('')
const selectedTargetId = ref('')
const selectedKeys = ref<string[]>([])
const preflightResult = ref<PreflightResponse | null>(null)
const busy = ref(false)
const quickMarkerText = ref('')
const quickMarkerNote = ref('')
const nowMs = ref(Date.now())

const clockTimer = window.setInterval(() => {
  nowMs.value = Date.now()
}, 1000)
onUnmounted(() => window.clearInterval(clockTimer))

watch(
  targets,
  (list) => {
    if (!selectedTargetId.value && list.length > 0) {
      selectedTargetId.value = list[0].targetId
    }
  },
  { immediate: true }
)

const selectedTarget = computed(() =>
  targets.value.find((t) => t.targetId === selectedTargetId.value) || null
)

const activeElapsedFormatted = computed(() => {
  const s = activeRecordingSession.value
  if (!s?.startedAtUtc) return '00:00:00'
  const sec = Math.max(0, Math.floor((nowMs.value - Date.parse(s.startedAtUtc)) / 1000))
  const h = String(Math.floor(sec / 3600)).padStart(2, '0')
  const m = String(Math.floor((sec % 3600) / 60)).padStart(2, '0')
  const ss = String(sec % 60).padStart(2, '0')
  return `${h}:${m}:${ss}`
})

function keyOf(deviceId: string, sourceId: string) {
  return `${deviceId}:${sourceId}`
}

function toggleSelect(deviceId: string, sourceId: string) {
  const k = keyOf(deviceId, sourceId)
  if (selectedKeys.value.includes(k)) {
    selectedKeys.value = selectedKeys.value.filter((x) => x !== k)
  } else {
    selectedKeys.value = [...selectedKeys.value, k]
  }
  preflightResult.value = null
}

function buildSelections(): StartTrackSelection[] {
  const out: StartTrackSelection[] = []
  for (const dev of devices.value) {
    for (const src of dev.sources) {
      if (selectedKeys.value.includes(keyOf(dev.deviceId, src.sourceId))) {
        out.push({
          deviceId: dev.deviceId,
          sourceId: src.sourceId,
          label: src.name,
        })
      }
    }
  }
  return out
}

async function togglePreview(deviceId: string, sourceId: string) {
  const k = keyOf(deviceId, sourceId)
  try {
    await setPreviewSubscribed(deviceId, sourceId, !subscribedPreviews[k])
  } catch (e) {
    showToast(e instanceof Error ? e.message : '预览切换失败', 'error')
  }
}

async function toggleAllPreviews(enable: boolean) {
  for (const dev of devices.value) {
    if (!dev.online) continue
    for (const src of dev.sources) {
      if (!src.allowPreview) continue
      await setPreviewSubscribed(dev.deviceId, src.sourceId, enable).catch(() => {})
    }
  }
}

async function runPreflight() {
  const tracks = buildSelections()
  if (!tracks.length) {
    showToast('请先勾选至少一路要录制的画面', 'error')
    return
  }
  if (!selectedTargetId.value) {
    showToast('请先选择归档目标', 'error')
    return
  }
  busy.value = true
  try {
    preflightResult.value = await hubApi.preflight(selectedTargetId.value, tracks)
    if (preflightResult.value.ready) {
      showToast('全部所选机位均已就绪，无资源冲突', 'success')
    } else {
      showToast('检测到冲突或未就绪机位，请查看检查结果', 'error')
    }
  } catch (e) {
    showToast(e instanceof Error ? e.message : '预检失败', 'error')
  } finally {
    busy.value = false
  }
}

async function startRecording() {
  const tracks = buildSelections()
  if (!tracks.length) {
    showToast('请先勾选至少一路要录制的画面', 'error')
    return
  }
  if (!selectedTargetId.value) {
    showToast('请先选择归档目标', 'error')
    return
  }
  busy.value = true
  try {
    const sess = await hubApi.startSession(sessionName.value.trim(), selectedTargetId.value, tracks)
    preflightResult.value = null
    sessionName.value = ''
    await refreshSnapshot()
    if (sess.summary.failedTracks > 0) {
      showToast(
        `已启动录制：${sess.summary.totalTracks - sess.summary.failedTracks} 路成功，${sess.summary.failedTracks} 路启动失败`,
        'error'
      )
    } else {
      showToast(`录制已开始（${sess.name}）`, 'success')
    }
  } catch (e) {
    showToast(e instanceof Error ? e.message : '开录失败', 'error')
  } finally {
    busy.value = false
  }
}

async function stopRecording(trackIds: string[] = []) {
  const s = activeRecordingSession.value
  if (!s) return
  busy.value = true
  try {
    await hubApi.stopSession(s.sessionId, trackIds)
    await refreshSnapshot()
    showToast(trackIds.length ? '已发送单路停止指令' : '已发送全部停止指令，正在收片归档', 'info')
  } catch (e) {
    showToast(e instanceof Error ? e.message : '停录失败', 'error')
  } finally {
    busy.value = false
  }
}

async function submitMarker(presetLabel?: string) {
  const s = activeRecordingSession.value
  if (!s) return
  const label = (presetLabel || quickMarkerText.value).trim() || '重点标记'
  try {
    await hubApi.addMarker(s.sessionId, label, quickMarkerNote.value.trim() || undefined)
    if (!presetLabel) {
      quickMarkerText.value = ''
      quickMarkerNote.value = ''
    }
    showToast(`已打点：${label}`, 'success')
  } catch (e) {
    showToast(e instanceof Error ? e.message : '打点失败', 'error')
  }
}
</script>

<template>
  <div class="space-y-5 pb-28">
    <!-- Active Recording Live Panel -->
    <section
      v-if="activeRecordingSession"
      class="rounded-2xl border border-red-500/40 bg-red-950/25 p-4 shadow-lg"
    >
      <div class="flex flex-wrap items-center justify-between gap-3">
        <div class="flex items-center gap-3">
          <span class="h-3 w-3 rounded-full bg-red-500 animate-rec-dot" />
          <div>
            <div class="flex items-center gap-2">
              <h2 class="text-base font-bold text-white">{{ activeRecordingSession.name }}</h2>
              <TrackStatusBadge kind="session" :status="activeRecordingSession.status" />
            </div>
            <div class="mt-0.5 text-xs text-slate-300">
              目标：{{ activeRecordingSession.archiveTarget.name }} · 已录时长
              <span class="font-mono font-semibold text-red-300 tabular-nums">{{ activeElapsedFormatted }}</span>
            </div>
          </div>
        </div>

        <button
          type="button"
          class="rounded-xl bg-red-600 px-4 py-2 text-sm font-semibold text-white shadow hover:bg-red-500 disabled:opacity-50"
          :disabled="busy"
          @click="stopRecording()"
        >
          停止全部机位
        </button>
      </div>

      <!-- Per-track live status rows -->
      <div class="mt-4 grid gap-2 sm:grid-cols-2">
        <div
          v-for="tr in activeRecordingSession.tracks"
          :key="tr.trackId"
          class="flex items-center justify-between gap-2 rounded-xl border border-slate-800 bg-slate-950/70 px-3 py-2.5"
        >
          <div class="min-w-0">
            <div class="truncate text-sm font-medium text-slate-100">
              {{ tr.label }}
              <span class="text-xs text-slate-400">({{ tr.deviceName }})</span>
            </div>
            <div v-if="tr.errorMessage" class="mt-0.5 text-xs text-rose-400">
              {{ tr.errorMessage }}
            </div>
            <div
              v-for="an in tr.anomalies"
              :key="an.anomalyId || an.startedAtUtc"
              class="mt-1 rounded bg-rose-500/15 px-2 py-0.5 text-[11px] text-rose-300"
            >
              ⚠ {{ an.message }}
            </div>
          </div>
          <div class="flex items-center gap-2">
            <TrackStatusBadge kind="recording" :status="tr.recordingStatus" />
            <button
              v-if="tr.recordingStatus === 'recording'"
              type="button"
              class="rounded-lg border border-slate-700 px-2 py-1 text-[11px] text-slate-300 hover:bg-slate-800"
              @click="stopRecording([tr.trackId])"
            >
              单停
            </button>
          </div>
        </div>
      </div>

      <!-- Quick Marker Bar -->
      <div class="mt-4 rounded-xl border border-slate-800 bg-slate-900/90 p-3">
        <div class="mb-2 flex flex-wrap items-center gap-2">
          <span class="text-xs font-semibold text-slate-300">随手打点</span>
          <button
            v-for="preset in ['重点', '异常', '切章节', '回看']"
            :key="preset"
            type="button"
            class="rounded-full border border-sky-500/30 bg-sky-500/10 px-2.5 py-1 text-xs font-medium text-sky-300 hover:bg-sky-500/20"
            @click="submitMarker(preset)"
          >
            + {{ preset }}
          </button>
        </div>
        <div class="flex flex-wrap gap-2">
          <input
            v-model="quickMarkerText"
            type="text"
            placeholder="自定义标记名称（如：第 87 回合 / 报错瞬间）"
            class="min-w-[180px] flex-1 rounded-xl border border-slate-700 bg-slate-950 px-3 py-2 text-sm text-white outline-none focus:border-sky-500"
            @keyup.enter="submitMarker()"
          />
          <input
            v-model="quickMarkerNote"
            type="text"
            placeholder="备注（可选）"
            class="w-40 rounded-xl border border-slate-700 bg-slate-950 px-3 py-2 text-sm text-white outline-none focus:border-sky-500"
            @keyup.enter="submitMarker()"
          />
          <button
            type="button"
            class="rounded-xl bg-sky-500 px-4 py-2 text-sm font-semibold text-slate-950 hover:bg-sky-400"
            @click="submitMarker()"
          >
            打标记
          </button>
        </div>
      </div>
    </section>

    <!-- Recording Config Bar -->
    <section class="rounded-2xl border border-slate-200 bg-white p-4 dark:border-slate-800 dark:bg-slate-900/70">
      <div class="grid gap-3 md:grid-cols-3">
        <div>
          <label class="mb-1 block text-xs font-medium text-slate-500 dark:text-slate-400">本次录制名称（可选）</label>
          <input
            v-model="sessionName"
            type="text"
            placeholder="留空自动生成，如 录制-001"
            class="w-full rounded-xl border border-slate-300 bg-slate-50 px-3 py-2 text-sm text-slate-900 outline-none focus:border-sky-500 dark:border-slate-700 dark:bg-slate-950 dark:text-white"
          />
        </div>
        <div>
          <label class="mb-1 block text-xs font-medium text-slate-500 dark:text-slate-400">归档目的地</label>
          <select
            v-model="selectedTargetId"
            class="w-full rounded-xl border border-slate-300 bg-slate-50 px-3 py-2 text-sm text-slate-900 outline-none focus:border-sky-500 dark:border-slate-700 dark:bg-slate-950 dark:text-white"
          >
            <option v-for="t in targets" :key="t.targetId" :value="t.targetId">
              {{ t.name }} ({{ t.kind === 'nas' ? 'NAS' : '本机' }}){{ t.available ? '' : ' [离线·暂存本地]' }}
            </option>
          </select>
          <p
            v-if="selectedTarget && !selectedTarget.available"
            class="mt-1 text-[11px] text-amber-500"
          >
            ⚠ 当前归档目标不可用（{{ selectedTarget.unavailableReason }}），仍可正常开录，原片保留在各设备本地，恢复后自动上传。
          </p>
        </div>
        <div class="flex flex-wrap items-end justify-end gap-2">
          <button
            type="button"
            class="rounded-xl border border-slate-300 px-3 py-2 text-xs font-medium text-slate-700 hover:bg-slate-100 dark:border-slate-700 dark:text-slate-200 dark:hover:bg-slate-800"
            @click="toggleAllPreviews(true)"
          >
            全部开预览
          </button>
          <button
            type="button"
            class="rounded-xl border border-slate-300 px-3 py-2 text-xs font-medium text-slate-700 hover:bg-slate-100 dark:border-slate-700 dark:text-slate-200 dark:hover:bg-slate-800"
            @click="toggleAllPreviews(false)"
          >
            关闭全部预览
          </button>
          <button
            type="button"
            class="rounded-xl border border-sky-500/40 bg-sky-500/10 px-3 py-2 text-xs font-semibold text-sky-600 hover:bg-sky-500/20 dark:text-sky-300"
            :disabled="busy || selectedKeys.length === 0"
            @click="runPreflight"
          >
            冲突与权限预检
          </button>
        </div>
      </div>

      <!-- Preflight results -->
      <div
        v-if="preflightResult"
        class="mt-3 rounded-xl border p-3 text-xs"
        :class="
          preflightResult.ready
            ? 'border-emerald-500/30 bg-emerald-500/10 text-emerald-300'
            : 'border-amber-500/40 bg-amber-500/10 text-amber-200'
        "
      >
        <div class="font-semibold">
          {{ preflightResult.ready ? '✓ 预检通过：所有选中机位均无冲突，可安全开录' : '⚠ 预检发现以下问题（开录前请确认或调整选择）：' }}
        </div>
        <ul class="mt-1.5 space-y-1">
          <li v-for="tr in preflightResult.tracks" :key="tr.deviceId + tr.sourceId">
            <span class="font-medium">{{ tr.deviceName }} / {{ tr.label || tr.sourceId }}</span>：
            <span v-if="tr.ready" class="text-emerald-400">就绪</span>
            <span v-else class="text-rose-300">{{ tr.errorMessage || tr.errorCode }}</span>
          </li>
        </ul>
      </div>
    </section>

    <!-- Device & Source Preview Grid -->
    <div v-if="devices.length === 0" class="rounded-2xl border border-dashed border-slate-700 p-10 text-center">
      <div class="text-base font-semibold text-slate-300">尚未连接录制设备</div>
      <p class="mt-1 text-sm text-slate-500">
        前往「设备与管理」页生成 6 位配对码，并在另一台电脑的 lumi-dock 中选择「加入已有设备组」。
      </p>
    </div>

    <section v-for="dev in devices" :key="dev.deviceId" class="space-y-3">
      <div class="flex flex-wrap items-center justify-between gap-2">
        <div class="flex items-center gap-2.5">
          <span
            class="h-2.5 w-2.5 rounded-full"
            :class="dev.online ? 'bg-emerald-400' : 'bg-slate-600'"
          />
          <h3 class="text-sm font-bold text-slate-900 dark:text-slate-100">{{ dev.displayName }}</h3>
          <span class="rounded-md bg-slate-200 px-2 py-0.5 text-[11px] text-slate-600 dark:bg-slate-800 dark:text-slate-400">
            {{ dev.os }} · {{ dev.engineKind }} · 并发上限 {{ dev.engineConcurrencyLimit }}
          </span>
          <span
            v-if="dev.unknownOwnership"
            class="rounded-md bg-amber-500/20 px-2 py-0.5 text-[11px] font-medium text-amber-300"
          >
            ⚠ 检测到归属未知的本机录像（Hub 不主动接管）
          </span>
        </div>
      </div>

      <div class="grid gap-4 sm:grid-cols-2 lg:grid-cols-3">
        <PreviewTile
          v-for="src in dev.sources"
          :key="src.sourceId"
          :device="dev"
          :source="src"
          :selected="selectedKeys.includes(keyOf(dev.deviceId, src.sourceId))"
          :preview-enabled="!!subscribedPreviews[keyOf(dev.deviceId, src.sourceId)]"
          :frame="previewFrames[keyOf(dev.deviceId, src.sourceId)]"
          :disabled="!!activeRecordingSession"
          @toggle-select="toggleSelect(dev.deviceId, src.sourceId)"
          @toggle-preview="togglePreview(dev.deviceId, src.sourceId)"
        />
      </div>
    </section>

    <!-- Mobile-first Sticky Bottom Recording Dock -->
    <div
      class="fixed inset-x-0 bottom-0 z-30 border-t border-slate-200/80 bg-white/95 px-4 py-3 backdrop-blur-md dark:border-slate-800 dark:bg-slate-950/95"
    >
      <div class="mx-auto flex max-w-6xl items-center justify-between gap-3">
        <div class="min-w-0 text-xs text-slate-600 dark:text-slate-300">
          <template v-if="activeRecordingSession">
            <span class="font-semibold text-red-400">● 录制中</span>
            <span class="ml-2 font-mono tabular-nums">{{ activeElapsedFormatted }}</span>
          </template>
          <template v-else>
            已选 <strong class="text-sky-500">{{ selectedKeys.length }}</strong> 路画面
            <span v-if="selectedTarget" class="hidden sm:inline"> → {{ selectedTarget.name }}</span>
          </template>
        </div>

        <div class="flex items-center gap-2">
          <template v-if="activeRecordingSession">
            <button
              type="button"
              class="rounded-xl border border-sky-500/40 bg-sky-500/15 px-4 py-2.5 text-sm font-semibold text-sky-400 hover:bg-sky-500/25"
              @click="submitMarker('重点时刻')"
            >
              + 随手打点
            </button>
            <button
              type="button"
              class="rounded-xl bg-red-600 px-5 py-2.5 text-sm font-bold text-white shadow-lg shadow-red-600/25 hover:bg-red-500 disabled:opacity-50"
              :disabled="busy"
              @click="stopRecording()"
            >
              停止录制
            </button>
          </template>
          <template v-else>
            <button
              type="button"
              class="rounded-xl bg-sky-500 px-6 py-2.5 text-sm font-bold text-slate-950 shadow-lg shadow-sky-500/25 hover:bg-sky-400 disabled:opacity-40"
              :disabled="busy || selectedKeys.length === 0"
              @click="startRecording"
            >
              {{ busy ? '正在启动...' : `开始录制 (${selectedKeys.length})` }}
            </button>
          </template>
        </div>
      </div>
    </div>
  </div>
</template>
