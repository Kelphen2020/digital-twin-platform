<script setup lang="ts">
import { computed, onMounted, ref, watch } from 'vue'
import { apiErrorMessage, fetchCameraOnvif, onvifProbe } from '../api'
import { useTwinStore } from '../store/twin'
import { pushToast } from '../store/ui'
import type { OnvifDeviceRecord, OnvifProbeResult } from '../types'

const props = defineProps<{ cameraId: string }>()
const emit = defineEmits<{ (e: 'applied'): void }>()

const { applyOnvifSource } = useTwinStore()

const endpoint = ref('http://192.168.1.100/onvif/device_service')
const username = ref('')
const password = ref('')
const probing = ref(false)
const applying = ref(false)
const error = ref('')
const result = ref<OnvifProbeResult | null>(null)
const profileToken = ref('')
const lastOnvif = ref<OnvifDeviceRecord | null>(null)

const selectedProfile = computed(
  () => result.value?.profiles.find((profile) => profile.token === profileToken.value) ?? null,
)
const canApply = computed(() => !!result.value && !!selectedProfile.value?.stream_uri && !applying.value)

async function loadLast(): Promise<void> {
  try {
    const response = await fetchCameraOnvif(props.cameraId)
    lastOnvif.value = response.item
  } catch {
    lastOnvif.value = null
  }
}

async function probe(): Promise<void> {
  error.value = ''
  result.value = null
  if (!endpoint.value.trim()) {
    error.value = '请填写 ONVIF 设备服务地址'
    return
  }
  probing.value = true
  try {
    const response = await onvifProbe({
      endpoint: endpoint.value.trim(),
      username: username.value,
      password: password.value,
    })
    result.value = response
    const first = response.profiles.find((profile) => profile.stream_uri) ?? response.profiles[0]
    profileToken.value = first?.token ?? ''
    const name = [response.device.manufacturer, response.device.model].filter(Boolean).join(' ') || '未知设备'
    pushToast(`ONVIF 探测成功：${name}`, 'success')
  } catch (err) {
    error.value = apiErrorMessage(err)
  } finally {
    probing.value = false
  }
}

async function apply(): Promise<void> {
  if (!result.value || !selectedProfile.value) return
  if (!selectedProfile.value.stream_uri) {
    error.value = '所选 profile 没有可用的 RTSP 地址'
    return
  }
  applying.value = true
  error.value = ''
  try {
    const outcome = await applyOnvifSource(props.cameraId, {
      endpoint: endpoint.value.trim(),
      username: username.value,
      password: password.value,
      profile_token: selectedProfile.value.token,
    })
    if (outcome.ok) {
      emit('applied')
      void loadLast()
    }
  } finally {
    applying.value = false
  }
}

onMounted(() => void loadLast())
watch(
  () => props.cameraId,
  () => {
    result.value = null
    error.value = ''
    void loadLast()
  },
)
</script>

<template>
  <div class="onvif-connect">
    <p class="onvif-title">ONVIF 接入（探测设备 → 选择 profile → 采纳为视频源）</p>
    <p v-if="lastOnvif" class="source-hint">
      上次 ONVIF 接入：{{ lastOnvif.manufacturer }} {{ lastOnvif.model }} · profile {{ lastOnvif.profile_name || lastOnvif.profile_token }}
      · {{ lastOnvif.endpoint }}
    </p>
    <div class="camera-edit-grid">
      <label class="onvif-endpoint">
        <span>设备服务地址</span>
        <input v-model="endpoint" type="text" placeholder="http://192.168.1.100/onvif/device_service" autocomplete="off" spellcheck="false" />
      </label>
      <label>
        <span>用户名</span>
        <input v-model="username" type="text" placeholder="admin" autocomplete="off" />
      </label>
      <label>
        <span>密码</span>
        <input v-model="password" type="password" placeholder="ONVIF 账号密码" autocomplete="new-password" />
      </label>
    </div>
    <div class="source-actions">
      <button class="ghost-btn" :disabled="probing" @click="probe">{{ probing ? '探测中…' : 'ONVIF 探测' }}</button>
      <button class="primary-btn" :disabled="!canApply" @click="apply">
        {{ applying ? '接入中…' : '接入所选 profile' }}
      </button>
    </div>
    <p v-if="error" class="form-error">{{ error }}</p>
    <div v-if="result" class="onvif-result">
      <p>
        <strong>{{ result.device.manufacturer }} {{ result.device.model }}</strong>
        · 固件 {{ result.device.firmware_version || '—' }} · SN {{ result.device.serial_number || '—' }}
      </p>
      <p class="source-hint">媒体服务：{{ result.media_xaddr || '—' }}</p>
      <label class="onvif-profile">
        <span>媒体 profile</span>
        <select v-model="profileToken">
          <option v-for="profile in result.profiles" :key="profile.token" :value="profile.token">
            {{ profile.name || profile.token }}（{{ profile.token }}）{{ profile.stream_uri ? ' · 可用' : ' · 无 RTSP' }}
          </option>
        </select>
      </label>
      <p class="source-hint">RTSP（已脱敏）：{{ selectedProfile?.stream_uri || '—' }}</p>
      <p class="source-hint">接入后使用上面的账号密码写入相机源（ffmpeg 拉流需要），状态与接口输出会脱敏。</p>
    </div>
  </div>
</template>
