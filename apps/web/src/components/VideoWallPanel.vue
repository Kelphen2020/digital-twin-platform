<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import {
  apiErrorMessage,
  createVideoWallPreset,
  deleteVideoWallPreset,
  fetchVideoWallPresets,
  updateVideoWallPreset,
} from '../api'
import { useAuthStore } from '../store/auth'
import { useTwinStore } from '../store/twin'
import { pushToast } from '../store/ui'
import type { Camera, VideoWallPreset } from '../types'
import VideoWallGrid from './VideoWallGrid.vue'

const { state } = useTwinStore()
const { can } = useAuthStore()
const canEdit = computed(() => can('camera:update'))

const LAYOUTS = [1, 4, 9, 16]

const layout = ref(4)
const dwell = ref(15)
const autoRotate = ref(true)
const running = ref(false)
const pageIndex = ref(0)
const cameraIds = ref<string[]>([])
const presets = ref<VideoWallPreset[]>([])
const presetName = ref('')
const activePresetId = ref<string | null>(null)
const bigScreen = ref(false)
const saving = ref(false)
let timer: number | null = null

const cameraById = computed(() => new Map(state.cameras.map((camera) => [camera.id, camera])))
const selectedCameras = computed<Camera[]>(() =>
  cameraIds.value.map((id) => cameraById.value.get(id)).filter((camera): camera is Camera => !!camera),
)

/** Split the ordered camera sequence into pages of `layout` cells. */
const pages = computed<Camera[][]>(() => {
  const size = layout.value
  const result: Camera[][] = []
  for (let i = 0; i < selectedCameras.value.length; i += size) {
    result.push(selectedCameras.value.slice(i, i + size))
  }
  return result.length > 0 ? result : [[]]
})
const pageCount = computed(() => pages.value.length)
const safePage = computed(() => Math.min(pageIndex.value, pageCount.value - 1))
const pageCameras = computed<Camera[]>(() => pages.value[safePage.value] ?? [])

/** Always fill the grid to `layout` cells so the wall geometry stays stable. */
const cells = computed<(Camera | null)[]>(() => {
  const list: (Camera | null)[] = [...pageCameras.value]
  while (list.length < layout.value) list.push(null)
  return list
})

function stopTimer(): void {
  if (timer !== null) {
    window.clearInterval(timer)
    timer = null
  }
}

function restartTimer(): void {
  stopTimer()
  if (!running.value || !autoRotate.value || pageCount.value <= 1) return
  timer = window.setInterval(() => {
    pageIndex.value = (safePage.value + 1) % pageCount.value
  }, Math.max(5, dwell.value) * 1000)
}

watch([running, autoRotate, pageCount, dwell], restartTimer)
watch(layout, () => {
  pageIndex.value = 0
})
watch(pageCount, () => {
  if (pageIndex.value >= pageCount.value) pageIndex.value = 0
})

onMounted(async () => {
  if (state.cameras.length > 0 && cameraIds.value.length === 0) {
    cameraIds.value = state.cameras.slice(0, layout.value).map((camera) => camera.id)
  }
  await loadPresets(true)
})

onBeforeUnmount(stopTimer)

async function loadPresets(applyFirst: boolean): Promise<void> {
  try {
    const result = await fetchVideoWallPresets()
    presets.value = result.items
    if (applyFirst && result.items.length > 0 && !activePresetId.value) {
      applyPreset(result.items[0])
    }
  } catch (error) {
    pushToast(apiErrorMessage(error), 'error')
  }
}

function applyPreset(preset: VideoWallPreset): void {
  activePresetId.value = preset.id
  presetName.value = preset.name
  layout.value = LAYOUTS.includes(preset.layout) ? preset.layout : 4
  dwell.value = preset.dwell_seconds || 15
  autoRotate.value = preset.auto_rotate
  cameraIds.value = [...preset.camera_ids]
  pageIndex.value = 0
  running.value = preset.auto_rotate
}

function startNewPreset(): void {
  activePresetId.value = null
  presetName.value = ''
  pageIndex.value = 0
}

function toggleCamera(cameraId: string): void {
  if (!canEdit.value) return
  const index = cameraIds.value.indexOf(cameraId)
  if (index >= 0) {
    cameraIds.value.splice(index, 1)
  } else {
    cameraIds.value.push(cameraId)
  }
  pageIndex.value = 0
}

function resetWall(): void {
  cameraIds.value = state.cameras.slice(0, layout.value).map((camera) => camera.id)
  pageIndex.value = 0
  running.value = false
}

function toggleRunning(): void {
  running.value = !running.value
  if (running.value && pageCount.value <= 1) {
    pushToast('当前只有一页画面，先添加更多相机或改用更小的分屏', 'info')
  }
}

function rotateBy(delta: number): void {
  pageIndex.value = (safePage.value + delta + pageCount.value) % pageCount.value
}

async function savePreset(asNew = false): Promise<void> {
  if (!canEdit.value) return
  const name = presetName.value.trim()
  if (!name) {
    pushToast('请填写巡逻预设名称', 'warning')
    return
  }
  saving.value = true
  try {
    const payload = {
      name,
      layout: layout.value,
      dwell_seconds: dwell.value,
      camera_ids: [...cameraIds.value],
      auto_rotate: autoRotate.value,
    }
    if (activePresetId.value && !asNew) {
      const result = await updateVideoWallPreset(activePresetId.value, payload)
      presets.value = presets.value.map((item) => (item.id === result.item.id ? result.item : item))
      pushToast('巡逻预设已更新', 'success')
    } else {
      const result = await createVideoWallPreset(payload)
      presets.value = [...presets.value, result.item]
      activePresetId.value = result.item.id
      pushToast('巡逻预设已创建', 'success')
    }
  } catch (error) {
    pushToast(apiErrorMessage(error), 'error')
  } finally {
    saving.value = false
  }
}

async function removePreset(): Promise<void> {
  if (!activePresetId.value || !canEdit.value) return
  try {
    await deleteVideoWallPreset(activePresetId.value)
    presets.value = presets.value.filter((item) => item.id !== activePresetId.value)
    activePresetId.value = null
    presetName.value = ''
    pushToast('巡逻预设已删除', 'success')
  } catch (error) {
    pushToast(apiErrorMessage(error), 'error')
  }
}

function onPresetChange(event: Event): void {
  const id = (event.target as HTMLSelectElement).value
  const preset = presets.value.find((item) => item.id === id)
  if (preset) applyPreset(preset)
}
</script>

<template>
  <section class="wall-panel">
    <header class="wall-head">
      <div>
        <h2>视频巡逻</h2>
        <p class="wall-sub">分屏值守 + 自动轮巡（每到停留时长切换下一页画面）</p>
      </div>
      <button class="ghost-btn" @click="bigScreen = true">大屏模式</button>
    </header>

    <div class="wall-toolbar">
      <div class="wall-layouts" role="group" aria-label="分屏布局">
        <button
          v-for="value in LAYOUTS"
          :key="value"
          class="wall-layout-btn"
          :class="{ active: layout === value }"
          @click="layout = value"
        >
          {{ value }} 分屏
        </button>
      </div>
      <div class="wall-tour">
        <button class="primary-btn" :disabled="selectedCameras.length === 0" @click="toggleRunning">
          {{ running ? '停止轮巡' : '开始轮巡' }}
        </button>
        <label class="wall-check">
          <input v-model="autoRotate" type="checkbox" :disabled="!running" />
          自动轮播
        </label>
        <label class="wall-dwell">
          停留
          <input v-model.number="dwell" type="number" min="5" max="300" step="5" /> 秒
        </label>
      </div>
      <div class="wall-pagebar">
        <button class="ghost-btn" :disabled="pageCount <= 1" @click="rotateBy(-1)">上一页</button>
        <span class="wall-pageinfo">第 {{ safePage + 1 }} / {{ pageCount }} 页</span>
        <button class="ghost-btn" :disabled="pageCount <= 1" @click="rotateBy(1)">下一页</button>
      </div>
    </div>

    <div class="wall-preview">
      <VideoWallGrid :cameras="cells" :layout="layout" />
    </div>

    <details class="wall-config" open>
      <summary>巡逻配置（{{ selectedCameras.length }} 台相机{{ pageCount > 1 ? ` · ${pageCount} 页` : '' }}）</summary>
      <div class="wall-preset-row">
        <select :value="activePresetId ?? ''" @change="onPresetChange">
          <option value="">（新预设）</option>
          <option v-for="preset in presets" :key="preset.id" :value="preset.id">
            {{ preset.name }} · {{ preset.layout }} 分屏 · {{ preset.dwell_seconds }}s
          </option>
        </select>
        <input
          v-model="presetName"
          type="text"
          maxlength="60"
          placeholder="预设名称，如：夜间周界巡逻"
          :disabled="!canEdit"
        />
      </div>
      <div class="wall-preset-actions">
        <button class="primary-btn" :disabled="!canEdit || saving" @click="savePreset(false)">
          {{ activePresetId ? '保存修改' : '保存预设' }}
        </button>
        <button v-if="activePresetId" class="ghost-btn" :disabled="!canEdit || saving" @click="savePreset(true)">
          另存为
        </button>
        <button v-if="activePresetId" class="ghost-btn" :disabled="!canEdit" @click="removePreset">删除预设</button>
        <button class="ghost-btn" :disabled="!canEdit" @click="startNewPreset">新建预设</button>
        <button class="ghost-btn" @click="resetWall">重置为前 {{ layout }} 台</button>
      </div>
      <p v-if="!canEdit" class="wall-readonly">观察员只读：可以查看巡逻画面，不能修改/保存预设。</p>

      <div class="wall-cameras">
        <button
          v-for="camera in state.cameras"
          :key="camera.id"
          class="wall-camera-chip"
          :class="{ active: cameraIds.includes(camera.id) }"
          :disabled="!canEdit && !cameraIds.includes(camera.id)"
          :title="`${camera.code} · ${camera.name}`"
          @click="toggleCamera(camera.id)"
        >
          <i class="wall-chip-dot" :class="`camera-${camera.status}`" />
          {{ camera.code }}
          <span v-if="cameraIds.includes(camera.id)" class="wall-chip-order">
            {{ cameraIds.indexOf(camera.id) + 1 }}
          </span>
        </button>
      </div>
      <p class="wall-hint">
        点选相机按顺序加入巡逻序列；超过当前分屏数量的相机会自动分页轮巡。未配置视频源的相机需先在「相机详情 → 视频接入」中添加 RTSP/HLS 源。
      </p>
    </details>

    <div v-if="bigScreen" class="wall-bigscreen">
      <header class="wall-bigscreen-head">
        <div>
          <strong>{{ presetName || '视频巡逻' }}</strong>
          <span class="wall-pageinfo"> · {{ layout }} 分屏 · 第 {{ safePage + 1 }} / {{ pageCount }} 页</span>
          <span v-if="running" class="wall-live-tag">轮巡中</span>
        </div>
        <div class="wall-bigscreen-actions">
          <button class="ghost-btn" :disabled="pageCount <= 1" @click="rotateBy(-1)">上一页</button>
          <button class="primary-btn" @click="toggleRunning">{{ running ? '暂停轮巡' : '继续轮巡' }}</button>
          <button class="ghost-btn" :disabled="pageCount <= 1" @click="rotateBy(1)">下一页</button>
          <button class="ghost-btn" @click="bigScreen = false">退出大屏</button>
        </div>
      </header>
      <VideoWallGrid :cameras="cells" :layout="layout" big />
    </div>
  </section>
</template>
