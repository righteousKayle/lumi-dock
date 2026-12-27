<script setup lang="ts">
import { ref } from 'vue'
import QrCode from '../components/QrCode.vue'
import { useHubState } from '../composables/useHubState'
import { hubApi } from '../services/transport'
import type { PairingCodeInfo, QRInviteInfo } from '../types/protocol'

const { devices, targets, consoleClients, isLocal, showToast, refreshSnapshot, refreshTargets } =
  useHubState()

const pairingCode = ref<PairingCodeInfo | null>(null)
const qrInvite = ref<QRInviteInfo | null>(null)
const renameDrafts = ref<Record<string, string>>({})

// New target form (Hub local only)
const newTargetName = ref('')
const newTargetKind = ref<'local' | 'nas'>('local')
const newTargetPath = ref('')
const newTargetSentinel = ref('')

async function genPairingCode() {
  try {
    pairingCode.value = await hubApi.createPairingCode()
  } catch (e) {
    showToast(e instanceof Error ? e.message : '生成配对码失败', 'error')
  }
}

async function genQrInvite() {
  try {
    qrInvite.value = await hubApi.createQrInvite('扫码移动控制台')
  } catch (e) {
    showToast(e instanceof Error ? e.message : '生成二维码失败', 'error')
  }
}

async function approveClient(clientId: string) {
  try {
    await hubApi.approveConsoleClient(clientId)
    await refreshSnapshot()
    showToast('已批准远程控制台访问', 'success')
  } catch (e) {
    showToast(e instanceof Error ? e.message : '批准失败', 'error')
  }
}

async function revokeClient(clientId: string) {
  try {
    await hubApi.revokeConsoleClient(clientId)
    await refreshSnapshot()
    showToast('已撤销远程控制台权限', 'info')
  } catch (e) {
    showToast(e instanceof Error ? e.message : '撤销失败', 'error')
  }
}

async function renameDev(deviceId: string) {
  const name = (renameDrafts.value[deviceId] || '').trim()
  if (!name) return
  try {
    await hubApi.renameDevice(deviceId, name)
    renameDrafts.value[deviceId] = ''
    await refreshSnapshot()
    showToast('设备名称已更新', 'success')
  } catch (e) {
    showToast(e instanceof Error ? e.message : '重命名失败', 'error')
  }
}

async function revokeDev(deviceId: string) {
  try {
    await hubApi.revokeDevice(deviceId)
    await refreshSnapshot()
    showToast('已撤销设备配对凭证', 'info')
  } catch (e) {
    showToast(e instanceof Error ? e.message : '撤销设备失败', 'error')
  }
}

async function saveTarget() {
  if (!newTargetName.value.trim() || !newTargetPath.value.trim()) {
    showToast('请填写目标名称和路径', 'error')
    return
  }
  try {
    await hubApi.upsertTarget({
      name: newTargetName.value.trim(),
      kind: newTargetKind.value,
      rootPath: newTargetPath.value.trim(),
      sentinelFile: newTargetSentinel.value.trim(),
    })
    newTargetName.value = ''
    newTargetPath.value = ''
    newTargetSentinel.value = ''
    await refreshTargets()
    showToast('归档目标已保存并同步给已连接的录制设备', 'success')
  } catch (e) {
    showToast(e instanceof Error ? e.message : '保存归档目标失败', 'error')
  }
}

async function removeTarget(targetId: string) {
  try {
    await hubApi.deleteTarget(targetId)
    await refreshTargets()
    showToast('已删除归档目标', 'info')
  } catch (e) {
    showToast(e instanceof Error ? e.message : '删除失败', 'error')
  }
}
</script>

<template>
  <div class="space-y-6">
    <!-- Hub-local Admin Section -->
    <section
      v-if="isLocal"
      class="grid gap-4 md:grid-cols-2"
    >
      <!-- Agent Pairing Code -->
      <div class="rounded-2xl border border-slate-200 bg-white p-4 dark:border-slate-800 dark:bg-slate-900/70">
        <div class="flex items-center justify-between gap-2">
          <div>
            <h2 class="text-sm font-bold text-slate-900 dark:text-white">添加录制设备（Agent 配对）</h2>
            <p class="text-xs text-slate-500">生成 5 分钟有效 6 位配对码，在录制机本机核对指纹后确认</p>
          </div>
          <button
            type="button"
            class="rounded-xl bg-sky-500 px-3.5 py-2 text-xs font-semibold text-slate-950 hover:bg-sky-400"
            @click="genPairingCode"
          >
            生成配对码
          </button>
        </div>

        <div v-if="pairingCode" class="mt-4 rounded-xl border border-sky-500/30 bg-sky-500/10 p-3.5">
          <div class="flex items-center justify-between">
            <span class="text-xs text-sky-300">6 位配对码</span>
            <span class="font-mono text-2xl font-bold tracking-widest text-white tabular-nums">
              {{ pairingCode.code }}
            </span>
          </div>
          <div class="mt-2 space-y-1 font-mono text-[11px] text-slate-300 break-all">
            <div>Hub 地址：{{ pairingCode.hubUrl }}</div>
            <div>TLS 指纹：{{ pairingCode.hubFingerprint || '明文 HTTP 模式' }}</div>
          </div>
          <div class="mt-2 rounded-lg bg-slate-950/90 p-2 font-mono text-[11px] text-sky-300 break-all">
            在另一台电脑打开 lumi-dock，选择「加入已有设备组」。选中上面的地址，输入配对码，核对指纹后确认。
          </div>
        </div>
      </div>

      <!-- Mobile Console QR Invite -->
      <div class="rounded-2xl border border-slate-200 bg-white p-4 dark:border-slate-800 dark:bg-slate-900/70">
        <div class="flex items-center justify-between gap-2">
          <div>
            <h2 class="text-sm font-bold text-slate-900 dark:text-white">手机浏览器一键扫码接入</h2>
            <p class="text-xs text-slate-500">离线生成一次性二维码，手机扫码即可自动获得控制台授权</p>
          </div>
          <button
            type="button"
            class="rounded-xl bg-emerald-500 px-3.5 py-2 text-xs font-semibold text-slate-950 hover:bg-emerald-400"
            @click="genQrInvite"
          >
            生成二维码
          </button>
        </div>

        <div v-if="qrInvite" class="mt-4 flex flex-wrap items-center gap-4">
          <QrCode :value="qrInvite.joinUrl" :size="150" />
          <div class="min-w-0 flex-1 space-y-1 text-xs text-slate-400">
            <div class="font-semibold text-emerald-400">一次性扫码链接（5 分钟有效）</div>
            <div class="font-mono text-[11px] break-all text-slate-300">{{ qrInvite.joinUrl }}</div>
            <div>如启用 HTTPS 离线模式，手机首次请先打开 Hub 的 HTTP 引导端口下载本地 CA。</div>
          </div>
        </div>
      </div>
    </section>

    <div
      v-else
      class="rounded-2xl border border-slate-800 bg-slate-900/60 p-4 text-xs text-slate-400"
    >
      提示：生成配对码、批准远程控制台及修改归档目录路径属于高权限操作，仅允许在 Hub 本机浏览器（<code class="text-sky-400">127.0.0.1</code>）执行。
    </div>

    <!-- Paired Devices -->
    <section class="rounded-2xl border border-slate-200 bg-white p-4 dark:border-slate-800 dark:bg-slate-900/70">
      <h2 class="mb-3 text-sm font-bold text-slate-900 dark:text-white">已配对录制设备 ({{ devices.length }})</h2>
      <div v-if="!devices.length" class="text-xs text-slate-500">暂无已配对设备</div>
      <div v-else class="space-y-3">
        <div
          v-for="dev in devices"
          :key="dev.deviceId"
          class="flex flex-wrap items-center justify-between gap-3 rounded-xl border border-slate-200 p-3 dark:border-slate-800 dark:bg-slate-950/60"
        >
          <div class="min-w-0">
            <div class="flex items-center gap-2">
              <span class="h-2.5 w-2.5 rounded-full" :class="dev.online ? 'bg-emerald-400' : 'bg-slate-600'" />
              <strong class="text-sm text-slate-900 dark:text-white">{{ dev.displayName }}</strong>
              <span class="font-mono text-xs text-slate-500">{{ dev.deviceId }}</span>
            </div>
            <div class="mt-1 text-xs text-slate-500">
              {{ dev.os }} · {{ dev.engineKind }} · 源数量 {{ dev.sources.length }} · 上传授权:
              {{ dev.allowUpload ? dev.allowedTargetIds.join(', ') : '已暂停' }} · 待传队列:
              {{ dev.pendingUploads.length }}
            </div>
          </div>

          <div class="flex flex-wrap items-center gap-2">
            <input
              v-model="renameDrafts[dev.deviceId]"
              type="text"
              placeholder="重命名设备..."
              class="w-32 rounded-lg border border-slate-700 bg-slate-950 px-2.5 py-1 text-xs text-white outline-none focus:border-sky-500"
            />
            <button
              type="button"
              class="rounded-lg border border-slate-700 px-2.5 py-1 text-xs text-slate-200 hover:bg-slate-800"
              @click="renameDev(dev.deviceId)"
            >
              改名
            </button>
            <button
              v-if="isLocal"
              type="button"
              class="rounded-lg bg-rose-500/15 px-2.5 py-1 text-xs font-medium text-rose-400 hover:bg-rose-500/25"
              @click="revokeDev(dev.deviceId)"
            >
              吊销配对
            </button>
          </div>
        </div>
      </div>
    </section>

    <!-- Mobile Console Approvals (Hub Local Only) -->
    <section
      v-if="isLocal"
      class="rounded-2xl border border-slate-200 bg-white p-4 dark:border-slate-800 dark:bg-slate-900/70"
    >
      <h2 class="mb-3 text-sm font-bold text-slate-900 dark:text-white">远程浏览器控制台授权审批</h2>
      <div v-if="!consoleClients.length" class="text-xs text-slate-500">暂无远程浏览器访问记录</div>
      <div v-else class="space-y-2">
        <div
          v-for="cli in consoleClients"
          :key="cli.clientId"
          class="flex flex-wrap items-center justify-between gap-2 rounded-xl border border-slate-800 bg-slate-950/60 px-3 py-2.5 text-xs"
        >
          <div>
            <strong class="text-slate-100">{{ cli.label }}</strong>
            <span class="ml-2 rounded bg-slate-800 px-1.5 py-0.5 font-mono text-sky-300">确认码 {{ cli.approvalCode }}</span>
            <span class="ml-2 text-slate-400">状态: {{ cli.status }}</span>
          </div>
          <div class="flex gap-2">
            <button
              v-if="cli.status === 'pending'"
              type="button"
              class="rounded-lg bg-emerald-500 px-3 py-1 font-semibold text-slate-950"
              @click="approveClient(cli.clientId)"
            >
              批准接入
            </button>
            <button
              v-if="cli.status !== 'revoked'"
              type="button"
              class="rounded-lg bg-rose-500/15 px-3 py-1 font-medium text-rose-400"
              @click="revokeClient(cli.clientId)"
            >
              撤销
            </button>
          </div>
        </div>
      </div>
    </section>

    <!-- Archive Targets Registry -->
    <section class="rounded-2xl border border-slate-200 bg-white p-4 dark:border-slate-800 dark:bg-slate-900/70">
      <h2 class="mb-3 text-sm font-bold text-slate-900 dark:text-white">已注册归档目的地</h2>
      <div class="space-y-2">
        <div
          v-for="t in targets"
          :key="t.targetId"
          class="flex flex-wrap items-center justify-between gap-2 rounded-xl border border-slate-800 bg-slate-950/60 px-3 py-2.5 text-xs"
        >
          <div>
            <strong class="text-slate-100">{{ t.name }}</strong>
            <span class="ml-2 font-mono text-slate-400">{{ t.targetId }}</span>
            <span
              class="ml-2 rounded-full px-2 py-0.5 text-[11px]"
              :class="t.available ? 'bg-emerald-500/15 text-emerald-400' : 'bg-amber-500/20 text-amber-300'"
            >
              {{ t.available ? '在线可用' : `不可用 (${t.unavailableReason})` }}
            </span>
            <div v-if="t.rootPath" class="mt-0.5 font-mono text-[11px] text-slate-500">
              路径: {{ t.rootPath }}<template v-if="t.sentinelFile"> · 挂载哨兵: {{ t.sentinelFile }}</template>
            </div>
          </div>
          <button
            v-if="isLocal && t.targetId !== 'tgt_local_default'"
            type="button"
            class="rounded-lg bg-rose-500/15 px-2.5 py-1 text-rose-400"
            @click="removeTarget(t.targetId)"
          >
            删除
          </button>
        </div>
      </div>

      <!-- Add Archive Target (Hub local only) -->
      <div v-if="isLocal" class="mt-4 grid gap-2 border-t border-slate-800 pt-4 sm:grid-cols-4">
        <input
          v-model="newTargetName"
          type="text"
          placeholder="目标名称（如：客厅 NAS）"
          class="rounded-xl border border-slate-700 bg-slate-950 px-3 py-2 text-xs text-white outline-none focus:border-sky-500"
        />
        <select
          v-model="newTargetKind"
          class="rounded-xl border border-slate-700 bg-slate-950 px-3 py-2 text-xs text-white outline-none focus:border-sky-500"
        >
          <option value="local">本机目录 (local)</option>
          <option value="nas">已挂载共享目录 (nas)</option>
        </select>
        <input
          v-model="newTargetPath"
          type="text"
          placeholder="Hub 本机路径（如 /mnt/nas/videos）"
          class="rounded-xl border border-slate-700 bg-slate-950 px-3 py-2 text-xs text-white outline-none focus:border-sky-500"
        />
        <div class="flex gap-2">
          <input
            v-model="newTargetSentinel"
            type="text"
            placeholder="哨兵文件(可选，防断挂)"
            class="min-w-0 flex-1 rounded-xl border border-slate-700 bg-slate-950 px-3 py-2 text-xs text-white outline-none focus:border-sky-500"
          />
          <button
            type="button"
            class="rounded-xl bg-sky-500 px-3.5 py-2 text-xs font-semibold text-slate-950"
            @click="saveTarget"
          >
            添加
          </button>
        </div>
      </div>
    </section>
  </div>
</template>
