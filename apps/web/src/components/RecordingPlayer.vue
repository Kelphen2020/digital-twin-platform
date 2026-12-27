<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref } from 'vue'
import { apiErrorMessage, fetchEventReplay, fetchRecordings, recordingFileUrl } from '../api'
import type { RecordingSegment } from '../types'

const props = defineProps<{
  cameraId: string
  cameraCode?: string
  /** When set, opens the event-linked replay window (before/after the event). */
  eventId?: string
  eventAt?: string
  beforeSeconds?: number
  afterSeconds?: number
}>()

const emit = defineEmits<{ (e: 'close'): void }>()

const loading = ref(true)
const error = ref('')
const segments = ref<RecordingSegment[]>([])
const windowStart = ref<string | null>(null)
const windowEnd = ref<string | null>(null)
const offsetSeconds = ref(0)
const currentIndex = ref(0)
const videoRef = ref<HTMLVideoElement | null>(null)
const speed = ref(1)
const playing = ref(false)
const notice = ref('')

let pendingSeek: number | null = null
let pendingPlay = false

const isReplay = computed(() => !!props.eventId)
const SPEEDS = [0.5, 1, 2, 4]
const FPS_ASSUMED = 25

const current = computed<RecordingSegment | null>(() => segments.value[currentIndex.value] ?? null)
const currentUrl = computed(() => (current.value ? recordingFileUrl(current.value.file_name) : ''))

const range = computed<{ start: number; end: number } | null>(() => {
  if (segments.value.length === 0) return null
  const first = segments.value[0]
  const last = segments.value[segments.value.length - 1]
  let start = Date.parse(first.started_at)
  let end = Date.parse(last.ended_at)
  if (isReplay.value && windowStart.value && windowEnd.value) {
    start = Math.min(start, Date.parse(windowStart.value))
    end = Math.max(end, Date.parse(windowEnd.value))
  }
  if (!Number.isFinite(start) || !Number.isFinite(end)) return null
  return { start, end: Math.max(end, start + 1000) }
})

interface TimelineBlock {
  index: number
  left: number
  width: number
  segment: RecordingSegment
}
const blocks = computed<TimelineBlock[]>(() => {
  const r = range.value
  if (!r) return []
  const span = r.end - r.start
  return segments.value.map((segment, index) => {
    const startMs = Math.max(Date.parse(segment.started_at), r.start)
    const endMs = Math.min(Date.parse(segment.ended_at), r.end)
    return {
      index,
      segment,
      left: ((startMs - r.start) / span) * 100,
      width: Math.max(((endMs - startMs) / span) * 100, 0.8),
    }
  })
})
const eventMarker = computed<number | null>(() => {
  const r = range.value
  if (!r || !props.eventAt) return null
  const at = Date.parse(props.eventAt)
  if (!Number.isFinite(at) || at < r.start || at > r.end) return null
  return ((at - r.start) / (r.end - r.start)) * 100
})
const totalSeconds = computed(() => segments.value.reduce((sum, segment) => sum + segment.duration_seconds, 0))

function fmtClock(iso: string): string {
  const date = new Date(iso)
  if (Number.isNaN(date.getTime())) return '--:--:--'
  return date.toLocaleTimeString('zh-CN', { hour12: false })
}
function fmtDuration(seconds: number): string {
  const total = Math.max(0, Math.round(seconds))
  const mm = Math.floor(total / 60)
  const ss = total % 60
  return `${String(mm).padStart(2, '0')}:${String(ss).padStart(2, '0')}`
}

async function load(): Promise<void> {
  loading.value = true
  error.value = ''
  notice.value = ''
  try {
    if (isReplay.value && props.eventId) {
      const replay = await fetchEventReplay(props.eventId, props.beforeSeconds ?? 10, props.afterSeconds ?? 30)
      segments.value = replay.segments
      windowStart.value = replay.window_start
      windowEnd.value = replay.window_end
      offsetSeconds.value = replay.start_offset_seconds
      currentIndex.value = 0
      pendingSeek = replay.start_offset_seconds > 0 ? replay.start_offset_seconds : 0
      pendingPlay = replay.segments.length > 0
      if (replay.segments.length === 0) {
        notice.value = `该事件前后 ${props.beforeSeconds ?? 10}s / ${props.afterSeconds ?? 30}s 暂无录像（请确认该相机已开启录像且分段已写入）`
      }
    } else {
      const to = new Date()
      const from = new Date(to.getTime() - 24 * 3600 * 1000)
      const result = await fetchRecordings({
        cameraId: props.cameraId,
        from: from.toISOString(),
        to: to.toISOString(),
        limit: 300,
      })
      segments.value = result.items
      windowStart.value = null
      windowEnd.value = null
      offsetSeconds.value = 0
      currentIndex.value = 0
      pendingSeek = 0
      pendingPlay = result.items.length > 0
      if (result.items.length === 0) {
        notice.value = '最近 24 小时暂无录像（在相机详情的「视频接入」中开启录像后，分段写入约需一个分段时长）'
      }
    }
  } catch (err) {
    error.value = apiErrorMessage(err)
  } finally {
    loading.value = false
  }
}

function onMetadata(): void {
  const video = videoRef.value
  if (!video) return
  video.muted = true
  video.playbackRate = speed.value
  if (pendingSeek !== null) {
    const seek = pendingSeek
    pendingSeek = null
    if (seek > 0) {
      const max = Number.isFinite(video.duration) && video.duration > 0 ? Math.max(0, video.duration - 0.05) : seek
      video.currentTime = Math.min(seek, max)
    }
  }
  if (pendingPlay) {
    pendingPlay = false
    void video.play().catch(() => {
      // 自动播放被拦截时由用户点击播放
    })
  }
}

function selectSegment(index: number, seek = 0): void {
  notice.value = ''
  if (index === currentIndex.value && videoRef.value) {
    const video = videoRef.value
    if (seek > 0) video.currentTime = seek
    void video.play().catch(() => {})
    return
  }
  pendingSeek = seek
  pendingPlay = true
  currentIndex.value = index
}

function clickBlock(block: TimelineBlock): void {
  clickSegment(block.index)
}

function clickSegment(index: number): void {
  const seek = isReplay.value && index === 0 ? offsetSeconds.value : 0
  selectSegment(index, seek)
}

function onEnded(): void {
  playing.value = false
  if (currentIndex.value < segments.value.length - 1) {
    selectSegment(currentIndex.value + 1, 0)
  }
}

function setSpeed(value: number): void {
  speed.value = value
  if (videoRef.value) videoRef.value.playbackRate = value
}

/** 逐帧：暂停后按假定 25fps 步进（≈40ms/帧）。 */
function stepFrame(delta: number): void {
  const video = videoRef.value
  if (!video) return
  video.pause()
  video.currentTime = Math.max(0, video.currentTime + delta / FPS_ASSUMED)
}

function onPlayState(): void {
  playing.value = !!(videoRef.value && !videoRef.value.paused)
}

function onKeydown(event: KeyboardEvent): void {
  if (event.key === 'Escape') emit('close')
}
onMounted(() => {
  window.addEventListener('keydown', onKeydown)
  void load()
})
onBeforeUnmount(() => window.removeEventListener('keydown', onKeydown))
</script>

<template>
  <div class="rec-backdrop" @click.self="emit('close')">
    <section class="rec-dialog" role="dialog" aria-label="录像回放">
      <header class="rec-head">
        <div>
          <h3>{{ isReplay ? '事件录像回放' : '录像回放' }} · {{ cameraCode || cameraId }}</h3>
          <p v-if="isReplay" class="rec-sub">
            告警前后回放：前 {{ beforeSeconds ?? 10 }}s / 后 {{ afterSeconds ?? 30 }}s
            <span v-if="windowStart && windowEnd"> · 窗口 {{ fmtClock(windowStart) }} – {{ fmtClock(windowEnd) }}</span>
          </p>
          <p v-else class="rec-sub">最近 24 小时 · 共 {{ segments.length }} 段 · {{ fmtDuration(totalSeconds) }}</p>
        </div>
        <div class="rec-head-actions">
          <button class="ghost-btn" :disabled="loading" @click="load">刷新</button>
          <button class="ghost-btn" aria-label="关闭录像回放" @click="emit('close')">✕</button>
        </div>
      </header>

      <p v-if="error" class="rec-error">{{ error }}</p>
      <div v-if="loading" class="rec-empty"><span class="spinner" /> 正在加载录像索引…</div>
      <template v-else-if="segments.length > 0 && range">
        <div class="rec-timeline" aria-label="录像时间轴">
          <div class="rec-timeline-labels">
            <span>{{ fmtClock(new Date(range.start).toISOString()) }}</span>
            <span v-if="eventAt" class="rec-event-at">告警 {{ fmtClock(eventAt) }}</span>
            <span>{{ fmtClock(new Date(range.end).toISOString()) }}</span>
          </div>
          <div class="rec-timeline-track">
            <button
              v-for="block in blocks"
              :key="block.segment.id"
              class="rec-block"
              :class="{ active: block.index === currentIndex }"
              :style="{ left: block.left + '%', width: block.width + '%' }"
              :title="`${fmtClock(block.segment.started_at)} · ${fmtDuration(block.segment.duration_seconds)}`"
              @click="clickBlock(block)"
            />
            <span v-if="eventMarker !== null" class="rec-event-marker" :style="{ left: eventMarker + '%' }" />
          </div>
        </div>

        <div class="rec-video-wrap">
          <video
            ref="videoRef"
            class="rec-video"
            :key="currentUrl"
            :src="currentUrl"
            controls
            playsinline
            muted
            preload="metadata"
            @loadedmetadata="onMetadata"
            @ended="onEnded"
            @play="onPlayState"
            @pause="onPlayState"
          />
        </div>

        <div class="rec-controls">
          <div class="rec-speed">
            <span>倍速</span>
            <button
              v-for="value in SPEEDS"
              :key="value"
              class="rec-chip"
              :class="{ active: speed === value }"
              @click="setSpeed(value)"
            >
              {{ value }}×
            </button>
          </div>
          <div class="rec-frame">
            <span>逐帧（≈{{ FPS_ASSUMED }}fps）</span>
            <button class="rec-chip" title="上一帧" @click="stepFrame(-1)">⏪ 上一帧</button>
            <button class="rec-chip" title="下一帧" @click="stepFrame(1)">下一帧 ⏩</button>
          </div>
          <span class="rec-state">{{ playing ? '播放中' : '已暂停' }}</span>
        </div>

        <div class="rec-segments">
          <button
            v-for="(segment, index) in segments"
            :key="segment.id"
            class="rec-seg"
            :class="{ active: index === currentIndex }"
            @click="clickSegment(index)"
          >
            <span class="mono">{{ fmtClock(segment.started_at) }} – {{ fmtClock(segment.ended_at) }}</span>
            <span class="rec-seg-meta">{{ fmtDuration(segment.duration_seconds) }} · {{ (segment.size_bytes / 1024).toFixed(0) }} KB</span>
          </button>
        </div>
        <p class="rec-hint">
          录像按分段存储（MP4，支持 Range 拖动）；当前段播完自动接下一段。事件回放会自动跳到告警前
          {{ beforeSeconds ?? 10 }}s 并高亮告警时刻。逐帧按 25fps 近似步进。
        </p>
      </template>
      <div v-else class="rec-empty">
        <p>{{ notice || '暂无录像' }}</p>
        <p class="rec-hint">开启方式：相机详情 →「视频接入」→ 启用录像（需要先配置视频源）。</p>
      </div>
    </section>
  </div>
</template>
