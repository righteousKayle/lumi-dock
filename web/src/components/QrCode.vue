<script setup lang="ts">
import { ref, watch } from 'vue'
import QRCode from 'qrcode'

const props = defineProps<{
  value: string
  size?: number
}>()

const svgHtml = ref('')

watch(
  () => props.value,
  async (val) => {
    if (!val) {
      svgHtml.value = ''
      return
    }
    try {
      svgHtml.value = await QRCode.toString(val, {
        type: 'svg',
        margin: 1,
        width: props.size || 180,
        color: { dark: '#0f172a', light: '#ffffff' },
      })
    } catch {
      svgHtml.value = ''
    }
  },
  { immediate: true }
)
</script>

<template>
  <div
    v-if="svgHtml"
    class="inline-block rounded-xl bg-white p-2 shadow-sm"
    v-html="svgHtml"
  />
</template>
