<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import CameraVideo from './CameraVideo.vue'
import { CAMERA_STATUS_COLORS, CAMERA_STATUS_LABELS, formatArea } from '../labels'
import { pushToast } from '../store/ui'
import { useTwinStore } from '../store/twin'

// P66: compact mobile live-video workspace. Reuses CameraVideo (HLS) and lets the
// operator switch visible cameras, refresh/reconnect, go fullscreen, or jump to
// the event feed to acknowledge alerts.
const { state, selectedCamera, selectCamera, setSidebarTab } = useTwinStore()
const epoch = ref(0)
const stageRef = ref<HTMLElement | null>(null)
const cameras = computed(() => state.cameras)

onMounted(() => {
  if (!state.selectedCameraId && cameras.value.length > 0) {
    const preferred = cameras.value.find((camera) => camera.status === 'online') ?? cameras.value[0]
    selectCamera(preferred.id)
  }
})

function pick(cameraId: string): void {
  if (state.selectedCameraId === cameraId) return
  selectCamera(cameraId)
  epoch.value += 1
}

function refresh(): void {
  epoch.value += 1
}

async function toggleFullscreen(): Promise<void> {
  const el = stageRef.value
  if (!el) return
  try {
    if (document.fullscreenElement) await document.exitFullscreen()
    else if (el.requestFullscreen) await el.requestFullscreen()
    else pushToast('当前浏览器不支持全屏预览', 'warning')
  } catch {
    pushToast('全屏预览不可用', 'warning')
  }
}

function openEvents(): void {
  setSidebarTab('events')
}
</script>

<template>
  <section class="mobile-video-panel">
    <header class="panel-head">
      <h2>视频预览</h2>
      <div class="panel-head-actions">
        <button class="ghost-btn" @click="refresh">重连</button>
        <button class="ghost-btn" @click="toggleFullscreen">全屏</button>
      </div>
    </header>

    <div class="mobile-video-scroll">
      <div class="mobile-camera-strip" role="tablist" aria-label="选择相机">
        <button
          v-for="camera in cameras"
          :key="camera.id"
          :class="{ active: camera.id === state.selectedCameraId }"
          role="tab"
          :aria-selected="camera.id === state.selectedCameraId"
          @click="pick(camera.id)"
        >
          <i class="status-dot" :style="{ background: CAMERA_STATUS_COLORS[camera.status] }" />
          <strong>{{ camera.code }}</strong>
          <span>{{ camera.name }}</span>
        </button>
      </div>

      <div v-if="selectedCamera" ref="stageRef" class="mobile-video-stage">
        <CameraVideo :camera="selectedCamera" :refresh-key="epoch" />
        <div class="mobile-video-meta">
          <div class="mobile-video-title">
            <strong>{{ selectedCamera.code }} · {{ selectedCamera.name }}</strong>
            <span
              class="status-chip"
              :style="{ color: CAMERA_STATUS_COLORS[selectedCamera.status], borderColor: CAMERA_STATUS_COLORS[selectedCamera.status] }"
            >
              {{ CAMERA_STATUS_LABELS[selectedCamera.status] }}
            </span>
          </div>
          <span>{{ formatArea(selectedCamera.area_id) }} · 方位 {{ selectedCamera.heading.toFixed(0) }}° · 量程 {{ selectedCamera.range_m.toFixed(0) }}m</span>
          <span>E {{ selectedCamera.x.toFixed(1) }} · N {{ selectedCamera.y.toFixed(1) }} · U {{ selectedCamera.z.toFixed(1) }}</span>
        </div>
        <div class="mobile-video-actions">
          <button class="secondary-btn" @click="refresh">重连视频</button>
          <button class="primary-btn" @click="openEvents">查看事件流并处置</button>
        </div>
      </div>
      <p v-else class="wall-hint">暂无可见相机（请检查区域权限或登录状态）。</p>
    </div>
  </section>
</template>
