<script setup lang="ts">
import { onUnmounted, ref } from 'vue'
import { hubApi, setStoredToken } from '../services/transport'

const emit = defineEmits<{
  (e: 'authorized'): void
}>()

const label = ref('我的手机浏览器')
const pendingClientId = ref('')
const approvalCode = ref('')
const statusText = ref('')
const errorText = ref('')
const submitting = ref(false)
let pollTimer: number | null = null

async function submitRequest() {
  errorText.value = ''
  submitting.value = true
  try {
    const cli = await hubApi.requestConsoleAccess(label.value.trim() || '移动控制台')
    pendingClientId.value = cli.clientId
    approvalCode.value = cli.approvalCode
    statusText.value = '等待 Hub 本机管理员批准...'
    startPolling()
  } catch (e) {
    errorText.value = e instanceof Error ? e.message : '发起访问申请失败'
  } finally {
    submitting.value = false
  }
}

function startPolling() {
  stopPolling()
  pollTimer = window.setInterval(async () => {
    if (!pendingClientId.value) return
    try {
      const res = await hubApi.pollConsoleAccess(pendingClientId.value)
      if (res.status === 'approved' && res.token) {
        stopPolling()
        setStoredToken(res.token)
        emit('authorized')
      } else if (res.status === 'revoked') {
        stopPolling()
        errorText.value = '访问申请已被 Hub 拒绝或撤销，请重新申请。'
        pendingClientId.value = ''
      }
    } catch {
      // keep polling
    }
  }, 1500)
}

function stopPolling() {
  if (pollTimer !== null) {
    window.clearInterval(pollTimer)
    pollTimer = null
  }
}

onUnmounted(stopPolling)
</script>

<template>
  <div class="flex min-h-screen items-center justify-center bg-slate-950 p-5 text-slate-100">
    <div class="w-full max-w-md rounded-2xl border border-slate-800 bg-slate-900 p-6 shadow-2xl">
      <div class="mb-4 flex items-center gap-3">
        <div class="flex h-10 w-10 items-center justify-center rounded-xl bg-sky-500/20 text-sky-400 font-bold">
          LD
        </div>
        <div>
          <h1 class="text-lg font-bold">lumi-dock 控制台接入授权</h1>
          <p class="text-xs text-slate-400">远程浏览器需在 Hub 本机确认后才能查看预览或控制录制</p>
        </div>
      </div>

      <div v-if="!pendingClientId" class="space-y-4">
        <div>
          <label class="mb-1.5 block text-xs font-medium text-slate-300">给这台控制设备起个名字</label>
          <input
            v-model="label"
            type="text"
            class="w-full rounded-xl border border-slate-700 bg-slate-950 px-3.5 py-2.5 text-sm text-white outline-none focus:border-sky-500"
            placeholder="例如：iPhone 15 / 客厅 iPad"
          />
        </div>
        <button
          type="button"
          class="w-full rounded-xl bg-sky-500 py-3 text-sm font-semibold text-slate-950 transition hover:bg-sky-400 disabled:opacity-50"
          :disabled="submitting"
          @click="submitRequest"
        >
          {{ submitting ? '提交中...' : '申请控制台访问权限' }}
        </button>
        <p class="text-center text-xs text-slate-500">
          也可以在 Hub 本机「设备与管理」页生成一次性二维码直接扫码接入。
        </p>
      </div>

      <div v-else class="space-y-4 text-center">
        <div class="rounded-xl border border-sky-500/30 bg-sky-500/10 p-4">
          <div class="text-xs text-sky-300">请在 Hub 本机控制台核对此确认码并点击「批准」</div>
          <div class="mt-2 font-mono text-4xl font-bold tracking-widest text-white tabular-nums">
            {{ approvalCode }}
          </div>
        </div>
        <p class="text-xs text-slate-400">{{ statusText }}</p>
      </div>

      <p v-if="errorText" class="mt-4 rounded-lg bg-rose-500/15 p-3 text-xs text-rose-300">
        {{ errorText }}
      </p>
    </div>
  </div>
</template>
