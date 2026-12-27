<script setup lang="ts">
import { onMounted, onUnmounted, ref } from 'vue'
import AuthGate from './components/AuthGate.vue'
import { useHubState } from './composables/useHubState'
import DevicesView from './views/DevicesView.vue'
import SessionsView from './views/SessionsView.vue'
import StudioView from './views/StudioView.vue'

const {
  auth,
  authLoading,
  sseConnected,
  isLocal,
  devices,
  sessions,
  activeRecordingSession,
  theme,
  toastMessage,
  toastKind,
  applyTheme,
  initAuthAndConnect,
  stopRealtime,
} = useHubState()

const desktop = location.host === '127.0.0.1:17442'
const activeTab = ref<'studio' | 'sessions' | 'devices'>('studio')

onMounted(() => {
  void initAuthAndConnect()
})

onUnmounted(() => {
  stopRealtime()
})
</script>

<template>
  <div v-if="authLoading" class="flex min-h-screen items-center justify-center bg-slate-950 text-sm text-slate-400">
    正在连接 lumi-dock Hub...
  </div>

  <AuthGate
    v-else-if="!auth?.authorized"
    @authorized="initAuthAndConnect"
  />

  <div
    v-else
    class="min-h-screen bg-slate-50 text-slate-900 transition-colors dark:bg-slate-950 dark:text-slate-100"
  >
    <!-- Top Header -->
    <header class="sticky top-0 z-20 border-b border-slate-200/80 bg-white/90 backdrop-blur-md dark:border-slate-800/80 dark:bg-slate-950/90">
      <div class="mx-auto flex max-w-6xl items-center justify-between gap-3 px-4 py-3">
        <div class="flex items-center gap-2.5">
          <div class="flex h-8 w-8 items-center justify-center rounded-lg bg-sky-500/20 font-bold text-sky-500">
            LD
          </div>
          <div>
            <div class="flex items-center gap-2">
              <span class="text-sm font-bold tracking-tight">lumi-dock</span>
              <span
                v-if="activeRecordingSession"
                class="inline-flex items-center gap-1 rounded-full bg-red-500/20 px-2 py-0.5 text-[11px] font-semibold text-red-400"
              >
                <span class="h-1.5 w-1.5 rounded-full bg-red-500 animate-rec-dot" /> REC
              </span>
            </div>
            <div class="flex items-center gap-1.5 text-[11px] text-slate-500">
              <span class="h-1.5 w-1.5 rounded-full" :class="sseConnected ? 'bg-emerald-400' : 'bg-amber-400'" />
              <span>{{ sseConnected ? '实时同步中' : '重连中...' }}</span>
              <span v-if="isLocal" class="text-sky-500">· 本机管理模式</span>
            </div>
          </div>
        </div>

        <a v-if="desktop" href="/setup" class="text-xs text-sky-500">本机设置</a>
        <!-- Navigation Tabs -->
        <nav class="flex items-center gap-1 rounded-xl bg-slate-100 p-1 dark:bg-slate-900">
          <button
            type="button"
            class="rounded-lg px-3 py-1.5 text-xs font-semibold transition"
            :class="
              activeTab === 'studio'
                ? 'bg-white text-slate-900 shadow-sm dark:bg-slate-800 dark:text-white'
                : 'text-slate-500 hover:text-slate-800 dark:text-slate-400 dark:hover:text-slate-200'
            "
            @click="activeTab = 'studio'"
          >
            录制台
          </button>
          <button
            type="button"
            class="rounded-lg px-3 py-1.5 text-xs font-semibold transition"
            :class="
              activeTab === 'sessions'
                ? 'bg-white text-slate-900 shadow-sm dark:bg-slate-800 dark:text-white'
                : 'text-slate-500 hover:text-slate-800 dark:text-slate-400 dark:hover:text-slate-200'
            "
            @click="activeTab = 'sessions'"
          >
            收片 ({{ sessions.length }})
          </button>
          <button
            type="button"
            class="rounded-lg px-3 py-1.5 text-xs font-semibold transition"
            :class="
              activeTab === 'devices'
                ? 'bg-white text-slate-900 shadow-sm dark:bg-slate-800 dark:text-white'
                : 'text-slate-500 hover:text-slate-800 dark:text-slate-400 dark:hover:text-slate-200'
            "
            @click="activeTab = 'devices'"
          >
            设备 ({{ devices.length }})
          </button>
        </nav>

        <button
          type="button"
          class="rounded-lg border border-slate-200 px-2.5 py-1.5 text-xs text-slate-600 hover:bg-slate-100 dark:border-slate-800 dark:text-slate-300 dark:hover:bg-slate-900"
          @click="applyTheme(theme === 'dark' ? 'light' : 'dark')"
        >
          {{ theme === 'dark' ? '浅色' : '暗色' }}
        </button>
      </div>
    </header>

    <!-- Main Content -->
    <div class="mx-auto max-w-6xl px-4 py-5">
      <StudioView v-if="activeTab === 'studio'" />
      <SessionsView v-else-if="activeTab === 'sessions'" />
      <DevicesView v-else />
    </div>

    <!-- Global Toast -->
    <Transition
      enter-active-class="transition duration-200 ease-out"
      enter-from-class="translate-y-2 opacity-0"
      leave-active-class="transition duration-150 ease-in"
      leave-to-class="translate-y-2 opacity-0"
    >
      <div
        v-if="toastMessage"
        class="fixed right-4 bottom-20 z-50 max-w-sm rounded-xl border px-4 py-2.5 text-xs font-medium shadow-2xl backdrop-blur-md"
        :class="
          toastKind === 'error'
            ? 'border-rose-500/40 bg-rose-950/90 text-rose-100'
            : toastKind === 'success'
              ? 'border-emerald-500/40 bg-emerald-950/90 text-emerald-100'
              : 'border-sky-500/40 bg-slate-900/95 text-slate-100'
        "
      >
        {{ toastMessage }}
      </div>
    </Transition>
  </div>
</template>
