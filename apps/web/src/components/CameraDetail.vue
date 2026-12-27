<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, reactive, ref, watch } from 'vue'
import { apiErrorMessage, fetchMediaStatus, probeMediaSource } from '../api'
import { CAMERA_STATUS_COLORS, CAMERA_STATUS_LABELS, formatArea, formatDateTime } from '../labels'
import { useAuthStore } from '../store/auth'
import { useTwinStore } from '../store/twin'
import { pushToast } from '../store/ui'
import type { CameraSourceProtocol, CameraStatus, MediaProbeResult, MediaStatusItem } from '../types'
import CalibrationDialog from './CalibrationDialog.vue'
import CameraRulesPanel from './CameraRulesPanel.vue'
import CameraVideo from './CameraVideo.vue'
import OnvifConnect from './OnvifConnect.vue'
import RecordingPlayer from './RecordingPlayer.vue'

const {
  selectedCamera,
  focusCamera,
  clearSelection,
  updateCameraInfo,
  updateCameraSource,
  clearCameraSource,
  restartCameraSource,
  setCameraRecording,
} = useTwinStore()
const { state: authState, can, isCameraOutOfScope } = useAuthStore()

const showCalibration = ref(false)
const showRules = ref(false)
const savingCamera = ref(false)

// ---- P53：视频接入（媒体网关） ----
const sourceProtocol = ref<CameraSourceProtocol>('rtsp')
const sourceUrl = ref('')
const savingSource = ref(false)
const sourceError = ref('')
const recordingSaving = ref(false)
const showRecording = ref(false)
const probing = ref(false)
const probeResult = ref<MediaProbeResult | null>(null)
const mediaItem = ref<MediaStatusItem | null>(null)
const ffmpegAvailable = ref<boolean | null>(null)
/** P53：保存/重启源后递增，驱动播放器重新挂载 hls.js。 */
const playerEpoch = ref(0)
let mediaTimer: number | null = null

const sourceProtocolOptions: { value: CameraSourceProtocol; label: string }[] = [
  { value: 'rtsp', label: 'RTSP 摄像机' },
  { value: 'hls', label: 'HLS 地址' },
  { value: 'file', label: '本地文件（循环播放）' },
  { value: 'test', label: '测试源（testsrc2）' },
]

const sourcePlaceholder = computed(() => {
  switch (sourceProtocol.value) {
    case 'rtsp':
      return 'rtsp://user:pass@192.168.1.100:554/stream1'
    case 'hls':
      return 'https://media.example.com/live/cam1.m3u8'
    case 'file':
      return '/path/to/video.mp4'
    default:
      return 'testsrc2（自动生成测试画面）'
  }
})

const MEDIA_STATE_LABELS: Record<string, string> = {
  idle: '未接入',
  starting: '启动中…',
  live: '直播中',
  error: '异常',
  stopped: '已停止',
}

const mediaStateLabel = computed(() => MEDIA_STATE_LABELS[mediaItem.value?.state ?? 'idle'] ?? mediaItem.value?.state ?? '未接入')

function syncSourceForm(): void {
  const camera = selectedCamera.value
  if (!camera) return
  const protocol = (camera.source_protocol || 'rtsp') as CameraSourceProtocol
  sourceProtocol.value = protocol
  sourceUrl.value = protocol === 'test' ? '' : camera.source_url || ''
}

async function loadMediaStatus(): Promise<void> {
  const camera = selectedCamera.value
  if (!camera) return
  try {
    const result = await fetchMediaStatus()
    ffmpegAvailable.value = result.ffmpeg_available
    mediaItem.value = result.items.find((item) => item.camera_id === camera.id) ?? null
  } catch {
    // 状态轮询失败不打断详情面板；下一轮会重试
  }
}

/** 等媒体网关重新出流（或失败）后再让播放器重连，避免重建窗口内的 404。 */
async function waitForMediaAndRefresh(attempts = 16): Promise<void> {
  for (let i = 0; i < attempts; i += 1) {
    await new Promise((resolve) => window.setTimeout(resolve, 500))
    await loadMediaStatus()
    const state = mediaItem.value?.state
    if (state === 'live' || state === 'error') break
  }
  playerEpoch.value += 1
}

async function toggleRecording(): Promise<void> {
  const camera = selectedCamera.value
  if (!camera) return
  recordingSaving.value = true
  try {
    const result = await setCameraRecording(camera.id, !camera.record_enabled)
    if (result.ok) void loadMediaStatus()
  } finally {
    recordingSaving.value = false
  }
}

async function probeSource(): Promise<void> {
  sourceError.value = ''
  probeResult.value = null
  probing.value = true
  try {
    probeResult.value = await probeMediaSource({
      source_protocol: sourceProtocol.value,
      source_url: sourceUrl.value.trim(),
    })
  } catch (error) {
    sourceError.value = apiErrorMessage(error)
  } finally {
    probing.value = false
  }
}

async function saveSource(): Promise<void> {
  const camera = selectedCamera.value
  if (!camera) return
  sourceError.value = ''
  const url = sourceProtocol.value === 'test' ? '' : sourceUrl.value.trim()
  if (sourceProtocol.value !== 'test' && url === '') {
    sourceError.value = '请填写源地址'
    return
  }
  savingSource.value = true
  try {
    const result = await updateCameraSource(camera.id, {
      source_protocol: sourceProtocol.value,
      source_url: url,
    })
    if (result.ok) {
      probeResult.value = null
      void waitForMediaAndRefresh()
    }
  } finally {
    savingSource.value = false
  }
}

async function clearSource(): Promise<void> {
  const camera = selectedCamera.value
  if (!camera) return
  sourceError.value = ''
  const ok = await clearCameraSource(camera.id)
  if (ok) {
    sourceUrl.value = ''
    probeResult.value = null
    void loadMediaStatus()
  }
}

async function restartSource(): Promise<void> {
  const camera = selectedCamera.value
  if (!camera) return
  sourceError.value = ''
  const ok = await restartCameraSource(camera.id)
  if (ok) void waitForMediaAndRefresh()
}

const editForm = reactive({
  status: 'online' as CameraStatus,
  x: 0,
  y: 0,
  z: 0,
  heading: 0,
})

const canCalibrate = computed(() => can('camera:calibration'))
const canEdit = computed(() => can('camera:update') && !!selectedCamera.value)
const outOfScope = computed(() => !!selectedCamera.value && isCameraOutOfScope(selectedCamera.value))
const isViewer = computed(() => authState.user?.role === 'viewer')

const cameraStatusOptions: { value: CameraStatus; label: string }[] = [
  { value: 'online', label: CAMERA_STATUS_LABELS.online },
  { value: 'degraded', label: CAMERA_STATUS_LABELS.degraded },
  { value: 'offline', label: CAMERA_STATUS_LABELS.offline },
]

const coordinateText = computed(() => {
  const camera = selectedCamera.value
  if (!camera) return ''
  return `E ${camera.x.toFixed(1)} · N ${camera.y.toFixed(1)} · U ${camera.z.toFixed(1)} m`
})

const calibrationText = computed(() => {
  const calibration = selectedCamera.value?.calibration
  if (!calibration) return '未标定'
  return `已标定 · RMSE ${calibration.rmse.toFixed(2)} m · ${calibration.points_count} 点`
})

function syncEditForm(): void {
  const camera = selectedCamera.value
  if (!camera) return
  editForm.status = camera.status
  editForm.x = camera.x
  editForm.y = camera.y
  editForm.z = camera.z
  editForm.heading = camera.heading
}

// 相机切换/服务端数据变化（含 camera_status 推送）时同步编辑表单
watch(() => selectedCamera.value, syncEditForm, { deep: true, immediate: true })
watch(
  () => [selectedCamera.value?.id, selectedCamera.value?.source_url, selectedCamera.value?.source_protocol],
  () => {
    syncSourceForm()
    probeResult.value = null
    sourceError.value = ''
    void loadMediaStatus()
  },
  { immediate: true },
)

onMounted(() => {
  void loadMediaStatus()
  mediaTimer = window.setInterval(() => void loadMediaStatus(), 4000)
})

onBeforeUnmount(() => {
  if (mediaTimer !== null) window.clearInterval(mediaTimer)
})

// 切换相机时关闭弹窗，避免作用于错误相机
watch(
  () => selectedCamera.value?.id,
  () => {
    showCalibration.value = false
    showRules.value = false
    showRecording.value = false
  },
)

async function saveCameraInfo(): Promise<void> {
  const camera = selectedCamera.value
  if (!camera) return
  if (![editForm.x, editForm.y, editForm.z, editForm.heading].every(Number.isFinite)) {
    pushToast('坐标与朝向必须为数字', 'warning')
    return
  }
  savingCamera.value = true
  try {
    await updateCameraInfo(camera.id, {
      status: editForm.status,
      x: editForm.x,
      y: editForm.y,
      z: editForm.z,
      heading: editForm.heading,
    })
    syncEditForm()
  } finally {
    savingCamera.value = false
  }
}
</script>

<template>
  <section class="camera-panel">
    <header class="panel-head">
      <h2>相机详情</h2>
      <div v-if="selectedCamera" class="panel-head-actions">
        <button class="ghost-btn" @click="showRecording = true">录像</button>
        <button class="ghost-btn" @click="focusCamera(selectedCamera.id)">定位</button>
        <button class="ghost-btn" @click="clearSelection">取消选择</button>
      </div>
    </header>

    <div v-if="selectedCamera" class="camera-body">
      <CameraVideo :camera="selectedCamera" :refresh-key="playerEpoch" />

      <div class="camera-title">
        <span
          class="status-dot"
          :style="{ background: CAMERA_STATUS_COLORS[selectedCamera.status], color: CAMERA_STATUS_COLORS[selectedCamera.status] }"
        />
        <div>
          <strong>{{ selectedCamera.code }}</strong>
          <span>{{ selectedCamera.name }} · {{ formatArea(selectedCamera.area_id) }}</span>
        </div>
        <span
          class="status-chip"
          :style="{ color: CAMERA_STATUS_COLORS[selectedCamera.status], borderColor: CAMERA_STATUS_COLORS[selectedCamera.status] }"
        >
          {{ CAMERA_STATUS_LABELS[selectedCamera.status] }}
        </span>
      </div>

      <dl class="detail-grid">
        <div>
          <dt>世界坐标</dt>
          <dd class="mono">{{ coordinateText }}</dd>
        </div>
        <div>
          <dt>方位角</dt>
          <dd class="mono">{{ selectedCamera.heading.toFixed(1) }}°</dd>
        </div>
        <div>
          <dt>有效量程</dt>
          <dd class="mono">{{ selectedCamera.range_m.toFixed(0) }} m</dd>
        </div>
        <div>
          <dt>水平视场</dt>
          <dd class="mono">{{ selectedCamera.fov_h.toFixed(1) }}°</dd>
        </div>
        <div>
          <dt>垂直视场</dt>
          <dd class="mono">{{ selectedCamera.fov_v.toFixed(1) }}°</dd>
        </div>
        <div class="wide">
          <dt>更新时间</dt>
          <dd class="mono">{{ formatDateTime(selectedCamera.updated_at) }}</dd>
        </div>
        <div class="wide">
          <dt>单应标定</dt>
          <dd class="calib-row">
            <span :class="selectedCamera.calibration ? 'ok-text' : 'pending-text'">{{ calibrationText }}</span>
            <button v-if="canCalibrate" class="link-btn" @click="showCalibration = true">管理标定</button>
            <span v-else class="text-faint">仅管理员可标定</span>
          </dd>
        </div>
        <div class="wide">
          <dt>检测规则</dt>
          <dd class="calib-row">
            <span class="text-faint">阈值 / 去重 / 类别 / ROI</span>
            <button class="link-btn" @click="showRules = true">
              {{ can('camera:rules') ? '规则配置' : '查看规则' }}
            </button>
          </dd>
        </div>
      </dl>

      <p v-if="isViewer" class="role-notice">观察员只读：设备状态/坐标与检测规则不可编辑。</p>

      <details v-if="canEdit" class="camera-edit">
        <summary>设备编辑（状态 / 坐标 / 朝向）</summary>
        <p v-if="outOfScope" class="form-warn">
          该相机不在您的负责区域，保存会被后端拒绝（403 out_of_scope）。
        </p>
        <div class="camera-edit-grid">
          <label>
            <span>状态</span>
            <select v-model="editForm.status">
              <option v-for="option in cameraStatusOptions" :key="option.value" :value="option.value">
                {{ option.label }}
              </option>
            </select>
          </label>
          <label>
            <span>朝向 °</span>
            <input v-model.number="editForm.heading" type="number" step="1" />
          </label>
          <label>
            <span>E (m)</span>
            <input v-model.number="editForm.x" type="number" step="0.1" />
          </label>
          <label>
            <span>N (m)</span>
            <input v-model.number="editForm.y" type="number" step="0.1" />
          </label>
          <label>
            <span>U (m)</span>
            <input v-model.number="editForm.z" type="number" step="0.1" />
          </label>
        </div>
        <button class="primary-btn" :disabled="savingCamera" @click="saveCameraInfo">
          {{ savingCamera ? '保存中…' : '保存设备信息' }}
        </button>
      </details>

      <details v-if="canEdit" class="camera-edit camera-source">
        <summary>视频接入（RTSP / HLS / 文件 / 测试源）</summary>
        <p v-if="outOfScope" class="form-warn">
          该相机不在您的负责区域，保存会被后端拒绝（403 out_of_scope）。
        </p>
        <div class="camera-edit-grid">
          <label>
            <span>协议</span>
            <select v-model="sourceProtocol" @change="probeResult = null">
              <option v-for="option in sourceProtocolOptions" :key="option.value" :value="option.value">
                {{ option.label }}
              </option>
            </select>
          </label>
          <label class="source-url-field">
            <span>源地址</span>
            <input
              v-model="sourceUrl"
              type="text"
              :placeholder="sourcePlaceholder"
              :disabled="sourceProtocol === 'test'"
              autocomplete="off"
              spellcheck="false"
            />
          </label>
        </div>
        <p class="source-hint">
          保存后由服务端 ffmpeg 拉流并重发布为 HLS（/hls/&lt;相机ID&gt;/index.m3u8）；RTSP 地址中的账号密码不会出现在状态接口中。
        </p>
        <div class="source-status">
          <span>媒体状态：</span>
          <span class="source-state" :class="`source-state-${mediaItem?.state ?? 'idle'}`">{{ mediaStateLabel }}</span>
          <span v-if="mediaItem && mediaItem.restarts > 0" class="source-restarts">· 已重启 {{ mediaItem.restarts }} 次</span>
          <span v-if="ffmpegAvailable === false" class="form-warn">· 本机未检测到 ffmpeg，保存后不会出流</span>
        </div>
        <div class="source-status rec-toggle-row">
          <span>录像：</span>
          <span
            class="source-state"
            :class="mediaItem?.recording_state === 'recording' ? 'source-state-live' : (mediaItem?.recording_state === 'error' ? 'source-state-error' : '')"
          >
            {{ mediaItem?.recording_state === 'recording' ? '录制中' : (mediaItem?.recording_state === 'error' ? '录像异常' : (mediaItem?.record_enabled ? '等待出流' : '未启用')) }}
          </span>
          <button
            class="ghost-btn"
            :disabled="recordingSaving || !mediaItem?.protocol || ffmpegAvailable === false"
            @click="toggleRecording"
          >
            {{ selectedCamera.record_enabled ? '停止录像' : '启用录像' }}
          </button>
          <span class="rec-toggle-hint">分段 MP4，自动索引；默认保留 72 小时</span>
        </div>
        <p v-if="mediaItem?.error" class="form-warn">媒体错误：{{ mediaItem.error }}</p>
        <p v-if="probeResult" class="source-hint">
          <template v-if="probeResult.ok">
            探测结果：{{ probeResult.video_codec || '—' }} · {{ probeResult.width }}×{{ probeResult.height }} @ {{ probeResult.fps || '—' }}fps · {{ probeResult.format }}
            <template v-if="probeResult.duration_seconds"> · {{ probeResult.duration_seconds.toFixed(1) }}s</template>
          </template>
          <template v-else>探测失败：{{ probeResult.error }}</template>
        </p>
        <p v-if="sourceError" class="form-error">{{ sourceError }}</p>
        <div class="source-actions">
          <button
            class="ghost-btn"
            :disabled="probing || (sourceProtocol !== 'test' && sourceUrl.trim() === '')"
            @click="probeSource"
          >
            {{ probing ? '探测中…' : '探测源' }}
          </button>
          <button class="primary-btn" :disabled="savingSource" @click="saveSource">
            {{ savingSource ? '保存中…' : '保存并开流' }}
          </button>
          <button
            class="ghost-btn"
            :disabled="!mediaItem || !mediaItem.protocol"
            @click="restartSource"
          >
            重启拉流
          </button>
          <button
            class="ghost-btn"
            :disabled="!mediaItem || !mediaItem.protocol"
            @click="clearSource"
          >
            清除源
          </button>
        </div>
        <OnvifConnect :camera-id="selectedCamera.id" @applied="() => void loadMediaStatus()" />
      </details>
    </div>

    <div v-else class="camera-empty">
      <p>未选择相机</p>
      <span>在三维场景中点击相机，或点击右侧事件定位到所属相机。</span>
    </div>
  </section>

  <CalibrationDialog
    v-if="selectedCamera && showCalibration"
    :camera="selectedCamera"
    @close="showCalibration = false"
    @saved="showCalibration = false"
  />
  <CameraRulesPanel
    v-if="selectedCamera && showRules"
    :camera="selectedCamera"
    @close="showRules = false"
  />
  <RecordingPlayer
    v-if="selectedCamera && showRecording"
    :camera-id="selectedCamera.id"
    :camera-code="selectedCamera.code"
    @close="showRecording = false"
  />
</template>
