<script setup lang="ts">
import { computed } from 'vue'

const props = defineProps<{
  kind: 'recording' | 'archive' | 'session'
  status: string
}>()

const meta = computed(() => {
  const s = props.status
  if (props.kind === 'recording') {
    switch (s) {
      case 'recording':
        return { label: '录制中', cls: 'bg-red-500/15 text-red-400 border-red-500/30', dot: true }
      case 'preparing':
        return { label: '准备中', cls: 'bg-sky-500/15 text-sky-400 border-sky-500/30', dot: false }
      case 'stopping':
        return { label: '停止中', cls: 'bg-amber-500/15 text-amber-400 border-amber-500/30', dot: false }
      case 'stop_pending':
        return { label: '停止待确认', cls: 'bg-amber-500/20 text-amber-300 border-amber-500/40', dot: false }
      case 'unknown':
        return { label: '失联·未知', cls: 'bg-orange-500/20 text-orange-300 border-orange-500/40', dot: false }
      case 'ended':
        return { label: '已录完', cls: 'bg-emerald-500/15 text-emerald-400 border-emerald-500/30', dot: false }
      case 'local_stopped':
        return { label: '本机提前停止', cls: 'bg-amber-500/15 text-amber-300 border-amber-500/30', dot: false }
      case 'early_stopped':
        return { label: '中途异常中断', cls: 'bg-rose-500/20 text-rose-300 border-rose-500/40', dot: false }
      case 'revoked':
        return { label: '已撤权停止', cls: 'bg-rose-500/20 text-rose-300 border-rose-500/40', dot: false }
      case 'failed':
      case 'rejected':
        return { label: '启动失败', cls: 'bg-rose-500/20 text-rose-400 border-rose-500/40', dot: false }
      default:
        return { label: s, cls: 'bg-slate-700/40 text-slate-300 border-slate-600/40', dot: false }
    }
  }
  if (props.kind === 'archive') {
    switch (s) {
      case 'archived':
        return { label: '已归档', cls: 'bg-emerald-500/20 text-emerald-300 border-emerald-500/40', dot: false }
      case 'missing_segments':
        return { label: '缺段待传', cls: 'bg-amber-500/20 text-amber-300 border-amber-500/40', dot: false }
      case 'awaiting_final_list':
        return { label: '待确认清单', cls: 'bg-sky-500/15 text-sky-300 border-sky-500/30', dot: false }
      case 'no_media':
        return { label: '无素材', cls: 'bg-slate-500/20 text-slate-400 border-slate-500/30', dot: false }
      case 'conflict':
        return { label: '文件冲突', cls: 'bg-rose-500/25 text-rose-300 border-rose-500/50', dot: false }
      case 'pending':
        return { label: '待收片', cls: 'bg-slate-600/20 text-slate-400 border-slate-600/30', dot: false }
      default:
        return { label: s, cls: 'bg-slate-700/40 text-slate-300 border-slate-600/40', dot: false }
    }
  }
  switch (s) {
    case 'recording':
      return { label: '录制中', cls: 'bg-red-500/20 text-red-400 border-red-500/40', dot: true }
    case 'stopping':
      return { label: '正在停录', cls: 'bg-amber-500/20 text-amber-300 border-amber-500/40', dot: false }
    case 'archiving':
      return { label: '归档中', cls: 'bg-sky-500/20 text-sky-300 border-sky-500/40', dot: false }
    case 'completed':
      return { label: '已全部归档', cls: 'bg-emerald-500/20 text-emerald-300 border-emerald-500/40', dot: false }
    case 'completed_with_issues':
      return { label: '归档完成(含异常)', cls: 'bg-amber-500/20 text-amber-300 border-amber-500/40', dot: false }
    case 'failed':
      return { label: '失败', cls: 'bg-rose-500/20 text-rose-400 border-rose-500/40', dot: false }
    default:
      return { label: s, cls: 'bg-slate-700/40 text-slate-300 border-slate-600/40', dot: false }
  }
})
</script>

<template>
  <span
    class="inline-flex items-center gap-1.5 rounded-full border px-2.5 py-0.5 text-xs font-medium whitespace-nowrap"
    :class="meta.cls"
  >
    <span v-if="meta.dot" class="h-2 w-2 rounded-full bg-red-500 animate-rec-dot" />
    {{ meta.label }}
  </span>
</template>
