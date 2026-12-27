<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { loadWatermark, watermarkState } from '../store/watermark'
import { useAuthStore } from '../store/auth'

const { state: authState } = useAuthStore()
const now = ref(new Date())
let timer: number | null = null

// Only load watermark settings once a user is authenticated: the overlay is
// mounted with the app shell (including the login page), and an unauthenticated
// GET /api/settings/watermark would hit the 401 handler and log the user out.
watch(
  () => authState.user,
  (user) => { if (user) void loadWatermark() },
  { immediate: true },
)

onMounted(() => {
  timer = window.setInterval(() => { now.value = new Date() }, 1000)
})
onBeforeUnmount(() => {
  if (timer !== null) window.clearInterval(timer)
})

function pad(value: number): string {
  return String(value).padStart(2, '0')
}

const timeText = computed(() => {
  const d = now.value
  return `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())} ${pad(d.getHours())}:${pad(d.getMinutes())}:${pad(d.getSeconds())}`
})

const text = computed(() => {
  const tenant = authState.tenantId ?? 'default'
  const user = authState.user?.username ?? '匿名'
  const trace = watermarkState.trace || '—'
  let out = watermarkState.settings.text
    .replaceAll('{tenant}', tenant)
    .replaceAll('{user}', user)
    .replaceAll('{time}', timeText.value)
    .replaceAll('{trace}', trace)
  if (watermarkState.trace && !watermarkState.settings.text.includes('{trace}')) {
    out = `${out} · ${watermarkState.trace}`
  }
  return out
})
</script>

<template>
  <div v-if="watermarkState.settings.enabled && authState.user" class="watermark-layer" aria-hidden="true" data-watermark="p64">
    <span v-for="n in 20" :key="n" class="watermark-tile">{{ text }}</span>
  </div>
</template>
