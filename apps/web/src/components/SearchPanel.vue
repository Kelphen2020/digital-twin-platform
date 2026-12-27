<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, reactive, ref } from 'vue'
import {
  apiErrorMessage,
  fetchEventSnapshotBlob,
  parseSearchIntent,
  searchEvents,
  searchSimilarByEvent,
  searchSimilarByImage,
} from '../api'
import {
  EVENT_STATUS_LABELS,
  EVENT_TYPE_LABELS,
  EVENT_TYPE_ORDER,
  SEVERITY_COLORS,
  SEVERITY_LABELS,
  SEVERITY_ORDER,
  formatDateTime,
} from '../labels'
import { useTwinStore } from '../store/twin'
import { pushToast } from '../store/ui'
import type { AISearchIntentResponse, EventSearchResponse, EventType, Severity, SimilarEventItem, SimilarEventsResponse, TwinEvent } from '../types'

const { state, selectEvent, setSidebarTab } = useTwinStore()

const PAGE_SIZE = 20
const filters = reactive({
  q: '',
  type: '',
  severity: '',
  status: '',
  areaId: '',
  cameraId: '',
  from: '',
  to: '',
  minConfidence: '',
  maxConfidence: '',
  sort: 'occurred_desc',
})
const attrRows = ref<{ key: string; value: string }[]>([])
const offset = ref(0)
const loading = ref(false)
const error = ref('')
const result = ref<EventSearchResponse | null>(null)

// ---- P67：自然语言检索（AI 意图解析 → 回填筛选并检索） ----
const nlQuery = ref('')
const nlLoading = ref(false)
const nlError = ref('')
const nlResult = ref<AISearchIntentResponse | null>(null)

function toLocalInput(iso: string): string {
  const parsed = new Date(iso)
  if (Number.isNaN(parsed.getTime())) return ''
  const pad = (value: number): string => String(value).padStart(2, '0')
  return `${parsed.getFullYear()}-${pad(parsed.getMonth() + 1)}-${pad(parsed.getDate())}T${pad(parsed.getHours())}:${pad(parsed.getMinutes())}`
}

function intentSeverityLabel(value: string): string {
  return (SEVERITY_LABELS as Record<string, string>)[value] ?? value
}

function intentStatusLabel(value: string): string {
  return (EVENT_STATUS_LABELS as Record<string, string>)[value] ?? value
}

async function runNaturalLanguage(): Promise<void> {
  const query = nlQuery.value.trim()
  if (!query || nlLoading.value) return
  nlLoading.value = true
  nlError.value = ''
  nlResult.value = null
  try {
    const resp = await parseSearchIntent(query, { execute: false })
    nlResult.value = resp
    const intent = resp.intent
    Object.assign(filters, {
      q: intent.q ?? '',
      type: intent.type ?? '',
      severity: intent.severity ?? '',
      status: intent.status ?? '',
      areaId: '',
      cameraId: intent.camera_id ?? '',
      from: intent.from ? toLocalInput(intent.from) : '',
      to: intent.to ? toLocalInput(intent.to) : '',
      minConfidence: '',
      maxConfidence: '',
      sort: intent.sort || 'occurred_desc',
    })
    attrRows.value = Object.entries(intent.attrs ?? {}).map(([key, value]) => ({ key, value: String(value) }))
    await runSearch(true)
  } catch (err) {
    nlError.value = apiErrorMessage(err)
  } finally {
    nlLoading.value = false
  }
}

const snapshotUrls = reactive<Record<string, string>>({})
const pendingThumbs = new Set<string>()

const recentEvents = computed(() => state.events.slice(0, 40))
const totalPages = computed(() => {
  if (!result.value) return 1
  return Math.max(1, Math.ceil(result.value.total / PAGE_SIZE))
})
const currentPage = computed(() => Math.floor(offset.value / PAGE_SIZE) + 1)

function eventTypeLabel(type: string): string {
  return EVENT_TYPE_LABELS[type as EventType] ?? type
}

function attrEntries(event: TwinEvent): [string, string][] {
  const attrs = event.attributes ?? {}
  return Object.entries(attrs)
    .filter(([, value]) => value !== null && value !== undefined && typeof value !== 'object')
    .map(([key, value]) => [key, String(value)] as [string, string])
}

function sortedEntries(record: Record<string, number> | undefined): [string, number][] {
  return Object.entries(record ?? {}).sort((a, b) => b[1] - a[1])
}

async function ensureThumb(eventId: string): Promise<void> {
  if (snapshotUrls[eventId] || pendingThumbs.has(eventId)) return
  pendingThumbs.add(eventId)
  try {
    const blob = await fetchEventSnapshotBlob(eventId)
    snapshotUrls[eventId] = URL.createObjectURL(blob)
  } catch {
    // no snapshot / not readable → just skip the thumbnail
  } finally {
    pendingThumbs.delete(eventId)
  }
}

function isoOrUndefined(value: string): string | undefined {
  if (!value) return undefined
  const parsed = new Date(value)
  if (Number.isNaN(parsed.getTime())) return undefined
  return parsed.toISOString()
}

async function runSearch(resetOffset = true): Promise<void> {
  if (resetOffset) offset.value = 0
  loading.value = true
  error.value = ''
  try {
    const minConfidence = filters.minConfidence === '' ? undefined : Number(filters.minConfidence)
    const maxConfidence = filters.maxConfidence === '' ? undefined : Number(filters.maxConfidence)
    const response = await searchEvents({
      q: filters.q.trim() || undefined,
      type: filters.type || undefined,
      severity: filters.severity || undefined,
      status: filters.status || undefined,
      areaId: filters.areaId || undefined,
      cameraId: filters.cameraId || undefined,
      from: isoOrUndefined(filters.from),
      to: isoOrUndefined(filters.to),
      minConfidence,
      maxConfidence,
      attrs: attrRows.value.filter((row) => row.key.trim() && row.value.trim()),
      sort: filters.sort,
      limit: PAGE_SIZE,
      offset: offset.value,
    })
    result.value = response
    for (const event of response.items) {
      if (event.has_snapshot) void ensureThumb(event.id)
    }
  } catch (err) {
    error.value = apiErrorMessage(err)
  } finally {
    loading.value = false
  }
}

function resetFilters(): void {
  Object.assign(filters, {
    q: '', type: '', severity: '', status: '', areaId: '', cameraId: '',
    from: '', to: '', minConfidence: '', maxConfidence: '', sort: 'occurred_desc',
  })
  attrRows.value = []
  nlQuery.value = ''
  nlResult.value = null
  nlError.value = ''
  void runSearch(true)
}

function addAttrRow(): void {
  attrRows.value = [...attrRows.value, { key: '', value: '' }]
}

function removeAttrRow(index: number): void {
  attrRows.value = attrRows.value.filter((_, i) => i !== index)
}

function applyFacet(kind: 'type' | 'severity' | 'camera', value: string): void {
  if (kind === 'type') filters.type = filters.type === value ? '' : value
  if (kind === 'severity') filters.severity = filters.severity === value ? '' : value
  if (kind === 'camera') filters.cameraId = filters.cameraId === value ? '' : value
  void runSearch(true)
}

function goPage(delta: number): void {
  const next = offset.value + delta * PAGE_SIZE
  if (next < 0 || (result.value && next >= result.value.total)) return
  offset.value = next
  void runSearch(false)
}

function openEvent(event: TwinEvent): void {
  selectEvent(event.id)
  setSidebarTab('events')
}

// ---------------- 以图搜图 ----------------
const queryImageName = ref('')
const queryImageData = ref('')
const similarEventId = ref('')
const simLoading = ref(false)
const simError = ref('')
const simResult = ref<SimilarEventsResponse | null>(null)

function onPickImage(event: Event): void {
  const input = event.target as HTMLInputElement
  const file = input.files?.[0]
  if (!file) return
  if (!file.type.startsWith('image/')) {
    pushToast('请选择图片文件（png/jpg/gif）', 'warning')
    return
  }
  const reader = new FileReader()
  reader.onload = () => {
    queryImageData.value = String(reader.result ?? '')
    queryImageName.value = file.name
    simError.value = ''
  }
  reader.readAsDataURL(file)
}

async function runSimilarByImage(): Promise<void> {
  if (!queryImageData.value) {
    pushToast('请先选择一张查询图片', 'warning')
    return
  }
  simLoading.value = true
  simError.value = ''
  try {
    const response = await searchSimilarByImage(queryImageData.value, { limit: 10 })
    simResult.value = response
    for (const item of response.items) void ensureThumb(item.event.id)
  } catch (err) {
    simError.value = apiErrorMessage(err)
  } finally {
    simLoading.value = false
  }
}

async function runSimilarByEvent(): Promise<void> {
  if (!similarEventId.value) {
    pushToast('请先选择一个有快照的事件', 'warning')
    return
  }
  simLoading.value = true
  simError.value = ''
  try {
    const response = await searchSimilarByEvent(similarEventId.value, { limit: 10 })
    simResult.value = response
    for (const item of response.items) void ensureThumb(item.event.id)
  } catch (err) {
    simError.value = apiErrorMessage(err)
  } finally {
    simLoading.value = false
  }
}

function scorePercent(score: number): string {
  return `${(score * 100).toFixed(1)}%`
}

function similarLabel(item: SimilarEventItem): string {
  return `${eventTypeLabel(item.event.type)} · ${item.event.camera_code} · ${formatDateTime(item.event.occurred_at)}`
}

onMounted(() => void runSearch(true))
onBeforeUnmount(() => {
  for (const url of Object.values(snapshotUrls)) URL.revokeObjectURL(url)
})
</script>

<template>
  <section class="search-panel">
    <header class="wall-head">
      <div>
        <h2>目标检索</h2>
        <p class="wall-sub">事件属性检索（类型 / 等级 / 区域 / 相机 / 时间 / 置信度 / 动态属性）· 以图搜图 · 快照</p>
      </div>
      <button class="ghost-btn" :disabled="loading" @click="runSearch(true)">{{ loading ? '检索中…' : '检索' }}</button>
    </header>

    <details class="wall-config search-nl" open data-ai-search>
      <summary>自然语言检索 · AI 意图解析</summary>
      <div class="search-nl-row">
        <input
          v-model="nlQuery"
          type="text"
          placeholder="例如：最近2小时 严重 蓝色车辆 CAM-001"
          aria-label="自然语言检索"
          maxlength="500"
          @keyup.enter="runNaturalLanguage"
        />
        <button class="primary-btn" type="button" :disabled="nlLoading || !nlQuery.trim()" @click="runNaturalLanguage">
          {{ nlLoading ? '解析中…' : 'AI 解析并检索' }}
        </button>
      </div>
      <p class="wall-hint">
        支持：事件类型（人员/车辆/入侵/烟雾/未戴安全帽）、等级（严重/警告/提示）、状态（待处置/已确认/已关闭/误报）、相机（CAM-001 或相机名）、
        相对时间（最近2小时/今天/昨天/近7天）、颜色/车牌/attr.键=值、引号关键词。解析后自动回填下方筛选条件并检索；当前使用 mock 或 OpenAI 兼容 VLM。
      </p>
      <p v-if="nlError" class="form-error">意图解析失败：{{ nlError }}</p>
      <div v-if="nlResult" class="search-nl-result" data-ai-intent="1">
        <div class="search-nl-chips">
          <span class="search-chip">provider: {{ nlResult.provider.name }} / {{ nlResult.provider.model }}</span>
          <span v-if="nlResult.intent.type" class="search-chip">类型 {{ eventTypeLabel(nlResult.intent.type) }}</span>
          <span v-if="nlResult.intent.severity" class="search-chip">等级 {{ intentSeverityLabel(nlResult.intent.severity) }}</span>
          <span v-if="nlResult.intent.status" class="search-chip">状态 {{ intentStatusLabel(nlResult.intent.status) }}</span>
          <span v-if="nlResult.intent.camera_code" class="search-chip">相机 {{ nlResult.intent.camera_code }}</span>
          <span v-if="nlResult.intent.q" class="search-chip">关键词 {{ nlResult.intent.q }}</span>
          <span v-for="(value, key) in (nlResult.intent.attrs ?? {})" :key="key" class="search-chip">{{ key }}={{ value }}</span>
          <span v-if="nlResult.intent.from" class="search-chip">起 {{ formatDateTime(nlResult.intent.from) }}</span>
          <span v-if="nlResult.intent.to" class="search-chip">止 {{ formatDateTime(nlResult.intent.to) }}</span>
        </div>
        <p class="wall-hint">{{ nlResult.intent.explanation }}</p>
        <p v-if="nlResult.warning" class="form-error">{{ nlResult.warning }}</p>
      </div>
    </details>

    <form class="search-filters" @submit.prevent="runSearch(true)">
      <div class="search-grid">
        <label class="search-q">
          <span>关键词（相机 / 车牌 / 属性 / 事件 ID）</span>
          <input v-model="filters.q" type="text" placeholder="如：京A12345、red、CAM-001" />
        </label>
        <label>
          <span>事件类型</span>
          <select v-model="filters.type">
            <option value="">全部</option>
            <option v-for="type in EVENT_TYPE_ORDER" :key="type" :value="type">{{ EVENT_TYPE_LABELS[type] }}</option>
          </select>
        </label>
        <label>
          <span>等级</span>
          <select v-model="filters.severity">
            <option value="">全部</option>
            <option v-for="sev in SEVERITY_ORDER" :key="sev" :value="sev">{{ SEVERITY_LABELS[sev] }}</option>
          </select>
        </label>
        <label>
          <span>状态</span>
          <select v-model="filters.status">
            <option value="">全部</option>
            <option v-for="(label, key) in EVENT_STATUS_LABELS" :key="key" :value="key">{{ label }}</option>
          </select>
        </label>
        <label>
          <span>区域</span>
          <select v-model="filters.areaId">
            <option value="">全部</option>
            <option v-for="area in state.areas" :key="area.id" :value="area.id">{{ area.name }}</option>
          </select>
        </label>
        <label>
          <span>相机</span>
          <select v-model="filters.cameraId">
            <option value="">全部</option>
            <option v-for="camera in state.cameras" :key="camera.id" :value="camera.id">{{ camera.code }} · {{ camera.name }}</option>
          </select>
        </label>
        <label>
          <span>开始时间</span>
          <input v-model="filters.from" type="datetime-local" />
        </label>
        <label>
          <span>结束时间</span>
          <input v-model="filters.to" type="datetime-local" />
        </label>
        <label>
          <span>最低置信度（0–1）</span>
          <input v-model="filters.minConfidence" type="number" min="0" max="1" step="0.05" placeholder="不限" />
        </label>
        <label>
          <span>最高置信度（0–1）</span>
          <input v-model="filters.maxConfidence" type="number" min="0" max="1" step="0.05" placeholder="不限" />
        </label>
        <label>
          <span>排序</span>
          <select v-model="filters.sort">
            <option value="occurred_desc">时间新→旧</option>
            <option value="occurred_asc">时间旧→新</option>
            <option value="confidence_desc">置信度高→低</option>
          </select>
        </label>
      </div>

      <div class="search-attr-rows">
        <span class="wall-pageinfo">属性过滤（attr.key = value，精确匹配，大小写不敏感）</span>
        <div v-for="(row, index) in attrRows" :key="index" class="search-attr-row">
          <input v-model="row.key" type="text" placeholder="属性名，如 color / plate" aria-label="属性名" />
          <span>=</span>
          <input v-model="row.value" type="text" placeholder="属性值，如 red" aria-label="属性值" />
          <button class="ghost-btn" type="button" @click="removeAttrRow(index)">删除</button>
        </div>
        <button class="tiny-btn" type="button" @click="addAttrRow">添加属性过滤</button>
      </div>

      <div class="search-actions">
        <button class="primary-btn" type="submit" :disabled="loading">{{ loading ? '检索中…' : '检索事件' }}</button>
        <button class="ghost-btn" type="button" @click="resetFilters">重置</button>
      </div>
    </form>

    <p v-if="error" class="form-error">{{ error }}</p>

    <template v-if="result">
      <div class="search-facets">
        <span class="wall-pageinfo">命中 {{ result.total }} 条</span>
        <button
          v-for="[type, count] in sortedEntries(result.facets.types)"
          :key="'t-' + type"
          class="search-facet"
          :class="{ active: filters.type === type }"
          @click="applyFacet('type', type)"
        >
          {{ eventTypeLabel(type) }} · {{ count }}
        </button>
        <button
          v-for="[sev, count] in sortedEntries(result.facets.severities)"
          :key="'s-' + sev"
          class="search-facet"
          :class="{ active: filters.severity === sev }"
          :style="{ color: SEVERITY_COLORS[sev as Severity] }"
          @click="applyFacet('severity', sev)"
        >
          {{ SEVERITY_LABELS[sev as Severity] ?? sev }} · {{ count }}
        </button>
        <button
          v-for="cam in result.facets.cameras"
          :key="'c-' + cam.id"
          class="search-facet"
          :class="{ active: filters.cameraId === cam.id }"
          @click="applyFacet('camera', cam.id)"
        >
          {{ cam.code }} · {{ cam.count }}
        </button>
      </div>
      <p v-if="result.truncated" class="wall-hint">命中过多：仅保留前 5000 条用于统计/分面，请缩小时间范围。</p>

      <p v-if="result.items.length === 0" class="wall-hint">没有符合条件的事件。可放宽时间范围或清空属性过滤。</p>
      <div class="search-results">
        <article v-for="event in result.items" :key="event.id" class="search-card">
          <img
            v-if="event.has_snapshot && snapshotUrls[event.id]"
            :src="snapshotUrls[event.id]"
            class="search-thumb"
            alt="事件快照"
          />
          <div class="search-card-body">
            <div class="search-card-head">
              <strong>{{ event.camera_code }} · {{ event.camera_name }}</strong>
              <span class="search-chip">{{ eventTypeLabel(event.type) }}</span>
              <span class="search-chip" :style="{ color: SEVERITY_COLORS[event.severity] }">{{ SEVERITY_LABELS[event.severity] }}</span>
              <span class="search-chip">{{ EVENT_STATUS_LABELS[event.status] }}</span>
              <span class="wall-pageinfo">{{ formatDateTime(event.occurred_at) }} · 置信度 {{ (event.confidence * 100).toFixed(0) }}%</span>
            </div>
            <p class="mono wall-pageinfo">{{ event.id }}</p>
            <div v-if="attrEntries(event).length" class="search-attrs">
              <span v-for="[key, value] in attrEntries(event)" :key="key" class="search-attr">{{ key }}: {{ value }}</span>
            </div>
            <div class="search-card-actions">
              <button class="tiny-btn" @click="openEvent(event)">查看详情</button>
              <span v-if="event.has_snapshot" class="wall-pageinfo">📷 有快照</span>
            </div>
          </div>
        </article>
      </div>

      <div v-if="result.total > PAGE_SIZE" class="search-pager">
        <button class="ghost-btn" :disabled="currentPage <= 1" @click="goPage(-1)">上一页</button>
        <span class="wall-pageinfo">第 {{ currentPage }} / {{ totalPages }} 页</span>
        <button class="ghost-btn" :disabled="currentPage >= totalPages" @click="goPage(1)">下一页</button>
      </div>
    </template>

    <details class="wall-config" open>
      <summary>以图搜图 · 相似事件（感知哈希 dHash 50% + 颜色直方图 50%）</summary>
      <div class="search-sim-inputs">
        <div class="search-sim-block">
          <h4>上传查询图片</h4>
          <input type="file" accept="image/png,image/jpeg,image/gif" @change="onPickImage" />
          <img v-if="queryImageData" :src="queryImageData" class="search-query-preview" alt="查询图片预览" />
          <div class="search-sim-actions">
            <button class="primary-btn" :disabled="simLoading || !queryImageData" @click="runSimilarByImage">
              {{ simLoading ? '检索中…' : '以图搜图' }}
            </button>
            <span v-if="queryImageName" class="wall-pageinfo">{{ queryImageName }}</span>
          </div>
        </div>
        <div class="search-sim-block">
          <h4>用已有事件快照搜索</h4>
          <select v-model="similarEventId" aria-label="选择事件快照">
            <option value="">选择事件…</option>
            <option v-for="ev in recentEvents" :key="ev.id" :value="ev.id">
              {{ ev.camera_code }} · {{ eventTypeLabel(ev.type) }} · {{ formatDateTime(ev.occurred_at) }}
            </option>
          </select>
          <div class="search-sim-actions">
            <button class="ghost-btn" :disabled="simLoading || !similarEventId" @click="runSimilarByEvent">
              {{ simLoading ? '检索中…' : '以事件快照搜相似' }}
            </button>
          </div>
          <p class="wall-hint">事件需先上传快照（在事件详情 → 快照）。</p>
        </div>
      </div>

      <p v-if="simError" class="form-error">{{ simError }}</p>
      <template v-if="simResult">
        <p class="wall-pageinfo">
          共 {{ simResult.total }} 个候选 · 显示前 {{ simResult.items.length }} 个 · 权重 哈希 {{ simResult.weights.hash }} / 颜色 {{ simResult.weights.color }}
          <template v-if="simResult.query.event_id"> · 源事件 {{ simResult.query.event_id }}</template>
        </p>
        <p v-if="simResult.items.length === 0" class="wall-hint">没有相似事件。先为更多事件上传快照，或降低 min_score。</p>
        <div class="search-results">
          <article v-for="item in simResult.items" :key="item.event.id" class="search-card">
            <img
              v-if="snapshotUrls[item.event.id]"
              :src="snapshotUrls[item.event.id]"
              class="search-thumb"
              alt="相似事件快照"
            />
            <div class="search-card-body">
              <div class="search-card-head">
                <strong class="search-score">{{ scorePercent(item.score) }}</strong>
                <span>{{ similarLabel(item) }}</span>
              </div>
              <p class="wall-pageinfo">
                哈希相似 {{ (item.hash_similarity * 100).toFixed(1) }}% · 颜色相似 {{ (item.color_similarity * 100).toFixed(1) }}%
              </p>
              <p class="mono wall-pageinfo">{{ item.event.id }}</p>
              <div class="search-card-actions">
                <button class="tiny-btn" @click="openEvent(item.event)">查看详情</button>
                <span v-if="attrEntries(item.event).length" class="search-attrs">
                  <span v-for="[key, value] in attrEntries(item.event)" :key="key" class="search-attr">{{ key }}: {{ value }}</span>
                </span>
              </div>
            </div>
          </article>
        </div>
      </template>
    </details>
  </section>
</template>
