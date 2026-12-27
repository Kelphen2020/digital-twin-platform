<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, reactive, ref } from 'vue'
import {
  apiErrorMessage,
  deleteGB28181Device,
  fetchGB28181Devices,
  fetchGB28181Streams,
  fetchInferenceStatus,
  onvifDiscover,
  probeInferenceProvider,
} from '../api'
import { useAuthStore } from '../store/auth'
import { useTwinStore } from '../store/twin'
import { pushToast } from '../store/ui'
import type { DiscoveredOnvifDevice, GB28181Device, GB28181Stream, InferenceStatusResponse } from '../types'

const { state, importGB28181Source } = useTwinStore()
const { state: authState, can } = useAuthStore()
const canEdit = computed(() => can('camera:update'))
const isAdmin = computed(() => authState.user?.role === 'admin')

// ---- P57: AI inference service status ----
const inference = ref<InferenceStatusResponse | null>(null)
const inferenceError = ref('')
const inferenceLoading = ref(false)
const probingInference = ref(false)
let inferenceTimer: number | null = null

async function loadInference(): Promise<void> {
  inferenceLoading.value = true
  try {
    inference.value = await fetchInferenceStatus()
    inferenceError.value = ''
  } catch (error) {
    inferenceError.value = apiErrorMessage(error)
  } finally {
    inferenceLoading.value = false
  }
}

async function probeInference(): Promise<void> {
  probingInference.value = true
  try {
    await probeInferenceProvider()
    pushToast('已探测外部推理 provider', 'info')
    await loadInference()
  } catch (error) {
    pushToast(apiErrorMessage(error), 'error')
  } finally {
    probingInference.value = false
  }
}

// ---- ONVIF discovery ----
const discovering = ref(false)
const discovered = ref<DiscoveredOnvifDevice[]>([])
const discoveryError = ref('')
const discoveryDone = ref(false)

async function discover(): Promise<void> {
  discoveryError.value = ''
  discovering.value = true
  try {
    const result = await onvifDiscover(2)
    discovered.value = result.items
    discoveryDone.value = true
    pushToast(result.items.length > 0 ? `发现 ${result.items.length} 台 ONVIF 设备` : '未发现 ONVIF 设备（检查是否同网段/组播可达）', 'info')
  } catch (error) {
    discoveryError.value = apiErrorMessage(error)
  } finally {
    discovering.value = false
  }
}

// ---- GB28181 gateway streams ----
const gbStreams = ref<GB28181Stream[]>([])
const gbDevices = ref<GB28181Device[]>([])
const gbError = ref('')
const gbLoading = ref(false)
const importingKey = ref('')
const cameraPick = reactive<Record<string, string>>({})

const streamKey = (stream: GB28181Stream): string => `${stream.app}/${stream.stream}`

async function loadGB(): Promise<void> {
  gbError.value = ''
  gbLoading.value = true
  try {
    const [streams, devices] = await Promise.all([fetchGB28181Streams(), fetchGB28181Devices()])
    gbStreams.value = streams.items ?? []
    gbDevices.value = devices.items ?? []
  } catch (error) {
    gbStreams.value = []
    gbError.value = apiErrorMessage(error)
    try {
      const devices = await fetchGB28181Devices()
      gbDevices.value = devices.items ?? []
    } catch {
      gbDevices.value = []
    }
  } finally {
    gbLoading.value = false
  }
}

async function bind(stream: GB28181Stream): Promise<void> {
  if (!canEdit.value) return
  const key = streamKey(stream)
  const cameraId = cameraPick[key] ?? ''
  if (!cameraId) {
    pushToast('请先选择要绑定的相机', 'warning')
    return
  }
  importingKey.value = key
  try {
    const ok = await importGB28181Source({ camera_id: cameraId, app: stream.app, stream: stream.stream })
    if (ok) await loadGB()
  } finally {
    importingKey.value = ''
  }
}

async function removeBinding(device: GB28181Device): Promise<void> {
  if (!canEdit.value) return
  try {
    await deleteGB28181Device(device.id)
    pushToast('GB28181 绑定已删除（相机当前视频源不受影响）', 'success')
    await loadGB()
  } catch (error) {
    pushToast(apiErrorMessage(error), 'error')
  }
}

onMounted(() => {
  void loadGB()
  void loadInference()
  inferenceTimer = window.setInterval(() => void loadInference(), 5000)
})

onBeforeUnmount(() => {
  if (inferenceTimer !== null) window.clearInterval(inferenceTimer)
})
</script>

<template>
  <section class="integration-panel">
    <header class="wall-head">
      <div>
        <h2>设备接入</h2>
        <p class="wall-sub">ONVIF 局域网发现 · GB28181 外部媒体网关流绑定</p>
      </div>
    </header>

    <details class="wall-config" open>
      <summary>AI 推理服务（心跳 + 外部 provider 健康）</summary>
      <div class="source-actions">
        <button class="ghost-btn" :disabled="inferenceLoading" @click="loadInference">
          {{ inferenceLoading ? '刷新中…' : '刷新状态' }}
        </button>
        <button
          class="ghost-btn"
          :disabled="!isAdmin || probingInference || !inference?.provider_configured"
          @click="probeInference"
        >
          {{ probingInference ? '探测中…' : '探测外部推理 provider' }}
        </button>
        <span class="wall-pageinfo">心跳超过 {{ inference?.stale_after_seconds ?? 30 }}s 未更新判定离线</span>
      </div>
      <p v-if="inferenceError" class="form-error">{{ inferenceError }}</p>
      <div v-if="inference" class="infer-card">
        <template v-if="inference.heartbeat_present && inference.heartbeat">
          <div class="infer-row">
            <span class="infer-dot" :class="{ stale: inference.heartbeat.stale }" />
            <strong>{{ inference.heartbeat.service }}</strong>
            <span class="wall-pageinfo">
              {{ inference.heartbeat.version || '—' }} ·
              {{ inference.heartbeat.stale ? '心跳超时' : '在线' }} ·
              {{ inference.heartbeat.age_seconds?.toFixed(1) }}s 前
            </span>
          </div>
          <p class="wall-hint">
            后端 {{ inference.heartbeat.backend }} · 模型 {{ inference.heartbeat.model || '—' }} · 相机
            {{ (inference.heartbeat.cameras ?? []).join(', ') || '—' }}
          </p>
          <p class="wall-hint">
            帧 {{ inference.heartbeat.frames_total }} · 检测 {{ inference.heartbeat.detections_total }} ·
            入库批次 {{ inference.heartbeat.ingested_total }} · 平均检测
            {{ (inference.heartbeat.avg_detect_ms ?? 0).toFixed(1) }}ms · 周期
            {{ (inference.heartbeat.avg_cycle_ms ?? 0).toFixed(0) }}ms
          </p>
          <p v-if="inference.heartbeat.last_error" class="form-error">最近错误：{{ inference.heartbeat.last_error }}</p>
        </template>
        <p v-else class="wall-hint">
          尚未收到推理服务心跳。启动：
          <code>python3 services/inference/infer_service.py --api http://127.0.0.1:8080</code>
        </p>
        <p v-if="inference.provider_configured && inference.provider" class="wall-hint">
          外部 provider：{{ inference.provider.reachable ? '可达' : '不可达' }} ·
          {{ inference.provider.service || inference.provider.endpoint }} ·
          {{ inference.provider.backend || '—' }}/{{ inference.provider.model || '—' }} ·
          {{ inference.provider.latency_ms }}ms
        </p>
        <p v-if="inference.provider_configured && inference.provider?.error" class="form-error">{{ inference.provider.error }}</p>
        <p v-if="!inference.provider_configured" class="wall-hint">
          未配置 INFERENCE_PROVIDER_URL（对外部 provider 的 /health 健康探测；心跳上报不需要它）。
        </p>
      </div>
    </details>

    <details class="wall-config" open>
      <summary>ONVIF 设备发现（WS-Discovery，2s）</summary>
      <div class="source-actions">
        <button class="primary-btn" :disabled="discovering" @click="discover">
          {{ discovering ? '扫描中…' : '扫描 ONVIF 设备' }}
        </button>
        <span class="wall-pageinfo">扫描到地址后，到「相机详情 → 视频接入 → ONVIF 探测」填写地址与账号</span>
      </div>
      <p v-if="discoveryError" class="form-error">{{ discoveryError }}</p>
      <p v-else-if="discoveryDone && discovered.length === 0" class="wall-hint">
        未发现设备。请确认相机与服务器同网段、UDP 3702 组播可达（部分交换机/防火墙会拦截 WS-Discovery）。
      </p>
      <ul v-if="discovered.length > 0" class="adapter-list">
        <li v-for="device in discovered" :key="device.endpoint">
          <div>
            <strong class="mono">{{ device.endpoint }}</strong>
            <p class="wall-hint">{{ device.scopes || '（无 scopes）' }}</p>
          </div>
          <span class="adapter-count">{{ device.xaddrs.length }} 地址</span>
        </li>
      </ul>
    </details>

    <details class="wall-config" open>
      <summary>GB28181 / 媒体网关流（ZLMediaKit HTTP API）</summary>
      <div class="source-actions">
        <button class="ghost-btn" :disabled="gbLoading" @click="loadGB">{{ gbLoading ? '刷新中…' : '刷新流与绑定' }}</button>
        <span class="wall-pageinfo">需配置 GB28181_MEDIA_API / GB28181_RTSP_BASE</span>
      </div>
      <p v-if="gbError" class="wall-hint gb-hint">
        {{ gbError }}<br />
        未配置时属正常：GB28181 信令/目录由外部 WVP-GB28181-pro 或等效平台负责，ZLMediaKit 暴露流后在此绑定。
      </p>
      <p v-else-if="!gbLoading && gbStreams.length === 0" class="wall-hint">
        网关已连接，但当前没有直播流。请先在 GB28181 上级平台对设备发起点播（invite）。
      </p>
      <ul v-if="gbStreams.length > 0" class="adapter-list">
        <li v-for="stream in gbStreams" :key="streamKey(stream)">
          <div class="adapter-main">
            <strong class="mono">{{ stream.app }} / {{ stream.stream }}</strong>
            <p class="wall-hint">
              {{ stream.device_id ? `设备 ${stream.device_id} · 通道 ${stream.channel_id}` : '未识别到 GB28181 编号' }}
              · 观看 {{ stream.reader_count ?? 0 }} 路
            </p>
            <p class="wall-hint mono">{{ stream.rtsp_url || '（未配置 RTSP base）' }}</p>
          </div>
          <div class="adapter-bind">
            <select v-model="cameraPick[streamKey(stream)]" :disabled="!canEdit">
              <option value="">选择相机…</option>
              <option v-for="camera in state.cameras" :key="camera.id" :value="camera.id">
                {{ camera.code }} · {{ camera.name }}
              </option>
            </select>
            <button
              class="primary-btn"
              :disabled="!canEdit || importingKey === streamKey(stream) || !cameraPick[streamKey(stream)]"
              @click="bind(stream)"
            >
              {{ importingKey === streamKey(stream) ? '绑定中…' : '绑定并开流' }}
            </button>
          </div>
        </li>
      </ul>

      <h3 class="adapter-subhead">已绑定（{{ gbDevices.length }}）</h3>
      <ul v-if="gbDevices.length > 0" class="adapter-list">
        <li v-for="device in gbDevices" :key="device.id">
          <div>
            <strong>{{ device.camera_code || device.camera_id }}</strong>
            <p class="wall-hint mono">{{ device.app }} / {{ device.stream }} · {{ device.device_id || '—' }}</p>
          </div>
          <button class="ghost-btn" :disabled="!canEdit" @click="removeBinding(device)">删除绑定</button>
        </li>
      </ul>
      <p v-else class="wall-hint">暂无绑定。</p>
      <p class="wall-hint">
        绑定时使用网关的 RTSP 地址作为相机视频源，随后由 ffmpeg 网关重发布为 HLS，并可继续用于分屏、录像与回放。
      </p>
    </details>
  </section>
</template>
