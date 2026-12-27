<script setup lang="ts">
import { computed, onUnmounted, ref } from 'vue'
import { hubApi } from '../services/transport'
import type { DeviceView, PreviewFrameMeta, SourceInfo } from '../types/protocol'

const props = defineProps<{
  device: DeviceView
  source: SourceInfo
  selected: boolean
  previewEnabled: boolean
  frame: PreviewFrameMeta | undefined
  disabled?: boolean
}>()

const emit = defineEmits<{
  (e: 'toggle-select'): void
  (e: 'toggle-preview'): void
}>()

const zoomed = ref(false)
const nowTick = ref(Date.now())
const timer = window.setInterval(() => {
  nowTick.value = Date.now()
}, 1000)
onUnmounted(() => window.clearInterval(timer))

const imgUrl = computed(() => {
  if (!props.previewEnabled || !props.frame || props.frame.cleared) return ''
  return hubApi.previewImageUrl(props.device.deviceId, props.source.sourceId, props.frame.seq)
})

const ageSeconds = computed(() => {
  if (!props.frame?.capturedAtUtc) return null
  const ms = nowTick.value - Date.parse(props.frame.capturedAtUtc)
  return Math.max(0, Math.floor(ms / 1000))
})

const isStale = computed(() => ageSeconds.value !== null && ageSeconds.value > 5)

const capturedLabel = computed(() => {
  if (!props.frame?.capturedAtUtc) return ''
  const d = new Date(props.frame.capturedAtUtc)
  return d.toLocaleTimeString('zh-CN', { hour12: false })
})
</script>

<template>
  <div
    class="group relative flex flex-col overflow-hidden rounded-2xl border transition-all"
    :class="[
      selected
        ? 'border-sky-500 bg-sky-500/5 ring-1 ring-sky-500/40'
        : 'border-slate-200 bg-white dark:border-slate-800 dark:bg-slate-900/80',
      !device.online || !source.allowRecord ? 'opacity-75' : ''
    ]"
  >
    <!-- Preview Area -->
    <div
      class="relative aspect-video w-full overflow-hidden bg-slate-900 select-none"
      :class="imgUrl ? 'cursor-zoom-in' : ''"
      @click="imgUrl && (zoomed = true)"
    >
      <img
        v-if="imgUrl"
        :src="imgUrl"
        :alt="source.name"
        class="h-full w-full object-cover"
      />
      <div
        v-else
        class="flex h-full w-full flex-col items-center justify-center gap-1.5 px-4 text-center text-xs text-slate-400"
      >
        <span v-if="!device.online">设备离线</span>
        <span v-else-if="!source.allowPreview">本机未授权预览</span>
        <span v-else-if="!previewEnabled">预览已关闭（不影响录制画质）</span>
        <span v-else>等待缩略图帧...</span>
      </div>

      <!-- Top Overlay Badges -->
      <div class="pointer-events-none absolute inset-x-2 top-2 flex items-center justify-between gap-2">
        <span class="rounded-md bg-black/65 px-2 py-0.5 text-[11px] font-medium text-slate-100 backdrop-blur-sm">
          {{ source.kind }}
        </span>
        <span
          v-if="frame && previewEnabled"
          class="rounded-md px-2 py-0.5 text-[11px] font-mono tabular-nums backdrop-blur-sm"
          :class="isStale ? 'bg-amber-600/85 text-white' : 'bg-black/65 text-slate-200'"
        >
          {{ capturedLabel }}<template v-if="isStale"> · 已过期 {{ ageSeconds }}s</template>
        </span>
      </div>

      <!-- Bottom Quick Preview Switch -->
      <button
        v-if="device.online && source.allowPreview"
        type="button"
        class="absolute right-2 bottom-2 rounded-lg bg-black/70 px-2.5 py-1 text-[11px] font-medium text-slate-100 backdrop-blur-sm hover:bg-black/90"
        @click.stop="emit('toggle-preview')"
      >
        {{ previewEnabled ? '关闭预览' : '开启预览' }}
      </button>
    </div>

    <!-- Footer Controls -->
    <div class="flex items-start justify-between gap-3 p-3">
      <label class="flex flex-1 cursor-pointer items-start gap-2.5">
        <input
          type="checkbox"
          class="mt-0.5 h-4 w-4 rounded border-slate-600 accent-sky-500"
          :checked="selected"
          :disabled="disabled || !device.online || !source.allowRecord"
          @change="emit('toggle-select')"
        />
        <div class="min-w-0">
          <div class="truncate text-sm font-semibold text-slate-900 dark:text-slate-100">
            {{ source.name }}
          </div>
          <div class="mt-0.5 flex flex-wrap items-center gap-1.5 text-[11px] text-slate-500 dark:text-slate-400">
            <span>{{ device.displayName }}</span>
            <span
              v-if="source.conflictGroup"
              class="rounded bg-amber-500/15 px-1.5 py-0.5 text-amber-600 dark:text-amber-400"
              title="同一冲突组内的多个画面无法同时独立录制"
            >
              资源组: {{ source.conflictGroup }}
            </span>
            <span
              v-if="!source.allowRecord"
              class="rounded bg-rose-500/15 px-1.5 py-0.5 text-rose-500"
            >
              未授权录制
            </span>
          </div>
        </div>
      </label>
    </div>

    <!-- Fullscreen Zoom Inspection Modal -->
    <Teleport to="body">
      <div
        v-if="zoomed && imgUrl"
        class="fixed inset-0 z-50 flex flex-col items-center justify-center bg-black/90 p-4 backdrop-blur-sm"
        @click="zoomed = false"
      >
        <div class="mb-3 flex w-full max-w-4xl items-center justify-between text-sm text-slate-200">
          <div>
            <strong>{{ device.displayName }}</strong> · {{ source.name }}
            <span class="ml-2 font-mono text-xs text-slate-400">{{ capturedLabel }}</span>
          </div>
          <button
            type="button"
            class="rounded-lg bg-slate-800 px-3 py-1.5 text-xs font-medium text-white hover:bg-slate-700"
            @click.stop="zoomed = false"
          >
            关闭放大
          </button>
        </div>
        <img
          :src="imgUrl"
          :alt="source.name"
          class="max-h-[82vh] max-w-full rounded-xl border border-slate-700 object-contain shadow-2xl"
          @click.stop
        />
      </div>
    </Teleport>
  </div>
</template>
