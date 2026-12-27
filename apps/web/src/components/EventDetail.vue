<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import {
  EVENT_ACTION_LABELS,
  EVENT_STATUS_COLORS,
  EVENT_STATUS_LABELS,
  EVENT_TYPE_LABELS,
  ORDER_PRIORITY_LABELS,
  ORDER_PRIORITY_ORDER,
  SEVERITY_COLORS,
  SEVERITY_LABELS,
  formatDateTime,
} from '../labels'
import { apiErrorMessage, fetchCompanions, fetchEventAIReviews, fetchEventSnapshotBlob, reviewEventAI, uploadEventSnapshot } from '../api'
import { useAuthStore } from '../store/auth'
import { useTwinStore } from '../store/twin'
import type { CompanionsResponse, EventType, EventVLMReview, OrderPriority } from '../types'
import RecordingPlayer from './RecordingPlayer.vue'

const {
  state,
  selectedEvent,
  acknowledgeEvent,
  closeEvent,
  dispatchEvent,
  reviewEvent,
  submitEventFeedback,
  createOrderFromEvent,
  clearActionError,
  loadEventDetail,
  selectEvent,
} = useTwinStore()
const { can } = useAuthStore()

const showReplay = ref(false)
const snapshotUrl = ref('')
const snapshotLoading = ref(false)
const snapshotError = ref('')
const snapshotUploading = ref(false)
const companions = ref<CompanionsResponse | null>(null)
const companionsLoading = ref(false)
const companionsError = ref('')
const companionsWindow = ref(30)

// ---- P67：VLM 智能复核 ----
const vlmReview = ref<EventVLMReview | null>(null)
const vlmLoading = ref(false)
const vlmError = ref('')

function vlmVerdictLabel(verdict: string): string {
  return ({ confirm: '建议确认', false_positive: '疑似误报', uncertain: '需人工复核' } as Record<string, string>)[verdict] ?? verdict
}

async function loadVlmReviews(eventId: string): Promise<void> {
  try {
    const resp = await fetchEventAIReviews(eventId, 3)
    vlmReview.value = resp.items?.[0] ?? null
  } catch {
    // AI review history is optional (e.g. read-only scope); ignore silently
  }
}

async function runVlmReview(): Promise<void> {
  const eventId = event.value?.id
  if (!eventId || vlmLoading.value) return
  vlmLoading.value = true
  vlmError.value = ''
  try {
    const resp = await reviewEventAI(eventId)
    vlmReview.value = resp.review
  } catch (err) {
    vlmError.value = apiErrorMessage(err)
  } finally {
    vlmLoading.value = false
  }
}

watch(
  () => selectedEvent.value?.id,
  (id) => {
    showReplay.value = false
    if (snapshotUrl.value) URL.revokeObjectURL(snapshotUrl.value)
    snapshotUrl.value = ''
    snapshotError.value = ''
    companions.value = null
    companionsError.value = ''
    vlmReview.value = null
    vlmError.value = ''
    if (id) {
      void loadSnapshot(id)
      void loadVlmReviews(id)
    }
  },
)

type FormMode = 'idle' | 'close' | 'dispatch' | 'order' | 'false_positive'

const mode = ref<FormMode>('idle')
const closeNote = ref('')
const feedbackNote = ref('')
const dispatchTarget = ref('安保A组')
const dispatchNote = ref('')
const orderPriority = ref<OrderPriority>('normal')
const orderAssignee = ref('安保A组')
const orderNote = ref('')
const actionSuccess = ref('')

const canHandle = computed(() => can('event:handle'))
const canCreateOrder = computed(() => can('order:create'))

const event = computed(() => state.eventDetail ?? selectedEvent.value)
const actions = computed(() => state.eventActions)
const isClosed = computed(() => event.value?.status === 'closed')
const isFalsePositive = computed(() => event.value?.status === 'false_positive')
const isReview = computed(() => event.value?.status === 'review')
const canAck = computed(() => canHandle.value && event.value?.status === 'new' && state.actionPending === null)
const canClose = computed(
  () => canHandle.value && !!event.value && event.value.status !== 'closed' && !isFalsePositive.value && state.actionPending === null,
)
const canDispatch = computed(() => canHandle.value && !!event.value && !isFalsePositive.value && state.actionPending === null)
const canReview = computed(
  () => canHandle.value && !!event.value && (event.value.status === 'new' || event.value.status === 'acked') && state.actionPending === null,
)
const canFeedback = computed(() => canHandle.value && !!event.value && !isFalsePositive.value && state.actionPending === null)
const ackLabel = computed(() => {
  if (state.actionPending === 'ack') return '确认中…'
  if (event.value?.status === 'acked') return '已确认'
  if (isClosed.value) return '已关闭'
  return '确认'
})
const disabledReason = computed(() => (canHandle.value ? '' : '观察员为只读角色，无处置权限'))
function eventTypeLabelSafe(type: string): string {
  return EVENT_TYPE_LABELS[type as EventType] ?? type
}

const attrEntries = computed<[string, string][]>(() => {
  const attrs = event.value?.attributes ?? {}
  return Object.entries(attrs)
    .filter(([, value]) => value !== null && value !== undefined && typeof value !== 'object')
    .map(([key, value]) => [key, String(value)] as [string, string])
})

async function loadSnapshot(eventId = state.selectedEventId ?? ''): Promise<void> {
  if (!eventId) return
  snapshotLoading.value = true
  snapshotError.value = ''
  try {
    const blob = await fetchEventSnapshotBlob(eventId)
    if (snapshotUrl.value) URL.revokeObjectURL(snapshotUrl.value)
    snapshotUrl.value = URL.createObjectURL(blob)
  } catch {
    // 404 = 还没有快照；静默显示占位说明
    snapshotUrl.value = ''
  } finally {
    snapshotLoading.value = false
  }
}

function onSnapshotFile(picked: Event): void {
  const input = picked.target as HTMLInputElement
  const file = input.files?.[0]
  if (!file) return
  if (!file.type.startsWith('image/')) {
    snapshotError.value = '请选择 PNG / JPEG / GIF 图片'
    return
  }
  const eventId = event.value?.id
  if (!eventId) return
  const reader = new FileReader()
  reader.onload = () => {
    void (async () => {
      snapshotUploading.value = true
      snapshotError.value = ''
      try {
        await uploadEventSnapshot(eventId, String(reader.result ?? ''))
        await loadSnapshot(eventId)
        actionSuccess.value = '事件快照已上传（可用于以图搜图）'
      } catch (err) {
        snapshotError.value = apiErrorMessage(err)
      } finally {
        snapshotUploading.value = false
        input.value = ''
      }
    })()
  }
  reader.readAsDataURL(file)
}

async function loadCompanions(): Promise<void> {
  const eventId = event.value?.id
  if (!eventId) return
  companionsLoading.value = true
  companionsError.value = ''
  try {
    companions.value = await fetchCompanions(eventId, companionsWindow.value)
  } catch (err) {
    companionsError.value = apiErrorMessage(err)
  } finally {
    companionsLoading.value = false
  }
}

onMounted(() => {
  void loadSnapshot()
})
onBeforeUnmount(() => {
  if (snapshotUrl.value) URL.revokeObjectURL(snapshotUrl.value)
})

// 切换事件时重置本地表单状态
watch(
  () => state.selectedEventId,
  () => {
    mode.value = 'idle'
    closeNote.value = ''
    dispatchTarget.value = '安保A组'
    dispatchNote.value = ''
    orderPriority.value = 'normal'
    orderAssignee.value = '安保A组'
    orderNote.value = ''
    actionSuccess.value = ''
  },
)

async function submitAck(): Promise<void> {
  if (!event.value) return
  actionSuccess.value = ''
  if (await acknowledgeEvent(event.value.id)) actionSuccess.value = '事件已确认'
}

function startClose(): void {
  mode.value = 'close'
  clearActionError()
}

function startDispatch(): void {
  mode.value = 'dispatch'
  clearActionError()
}

function startFalsePositive(): void {
  mode.value = 'false_positive'
  feedbackNote.value = ''
  clearActionError()
}

/** P58：转待复核。 */
async function submitReview(): Promise<void> {
  if (!event.value) return
  actionSuccess.value = ''
  if (await reviewEvent(event.value.id)) actionSuccess.value = '已转入待复核'
}

/** P58：确认告警有效（不改状态，仅记录反馈）。 */
async function submitConfirmed(): Promise<void> {
  if (!event.value) return
  actionSuccess.value = ''
  if (await submitEventFeedback(event.value.id, 'confirmed')) actionSuccess.value = '已确认有效'
}

/** P58：标记误报（写反馈 + 状态改 false_positive，停止升级/处置）。 */
async function submitFalsePositive(): Promise<void> {
  if (!event.value) return
  actionSuccess.value = ''
  if (await submitEventFeedback(event.value.id, 'false_positive', feedbackNote.value)) {
    actionSuccess.value = '已标记为误报'
    mode.value = 'idle'
    feedbackNote.value = ''
  }
}

function startOrder(): void {
  mode.value = 'order'
  clearActionError()
}

async function submitClose(): Promise<void> {
  if (!event.value) return
  actionSuccess.value = ''
  if (await closeEvent(event.value.id, closeNote.value)) {
    actionSuccess.value = '事件已关闭'
    mode.value = 'idle'
    closeNote.value = ''
  }
}

async function submitDispatch(): Promise<void> {
  if (!event.value) return
  actionSuccess.value = ''
  if (await dispatchEvent(event.value.id, dispatchTarget.value, dispatchNote.value)) {
    actionSuccess.value = '派单已记录'
    mode.value = 'idle'
    dispatchNote.value = ''
  }
}

async function submitOrder(): Promise<void> {
  if (!event.value) return
  actionSuccess.value = ''
  const order = await createOrderFromEvent(event.value.id, {
    priority: orderPriority.value,
    assignee: orderAssignee.value.trim(),
    note: orderNote.value.trim(),
  })
  if (order) {
    actionSuccess.value = `工单已创建：${order.id}`
    mode.value = 'idle'
    orderNote.value = ''
  }
}

function closePanel(): void {
  selectEvent(null)
}
</script>

<template>
  <aside v-if="event" class="event-detail-panel">
    <header class="event-detail-head">
      <div class="event-detail-title">
        <span class="severity-dot" :style="{ background: SEVERITY_COLORS[event.severity] }" />
        <strong>{{ EVENT_TYPE_LABELS[event.type] }}事件</strong>
        <span
          class="status-chip-sm"
          :style="{ color: EVENT_STATUS_COLORS[event.status], borderColor: EVENT_STATUS_COLORS[event.status] }"
        >
          {{ EVENT_STATUS_LABELS[event.status] }}
        </span>
        <span class="event-severity" :style="{ color: SEVERITY_COLORS[event.severity] }">
          {{ SEVERITY_LABELS[event.severity] }}
        </span>
        <span v-if="event.escalated_at" class="escalation-chip" title="超过处置时限，已由系统升级">已升级</span>
        <span v-if="event.re_escalated_at" class="re-escalation-chip" title="升级后超时仍未关闭，已二次升级">
          再升级
        </span>
      </div>
      <button class="ghost-btn" aria-label="关闭事件详情" @click="closePanel">✕</button>
    </header>

    <div class="event-detail-body">
      <dl class="detail-grid">
        <div class="wide">
          <dt>事件编号</dt>
          <dd class="mono">{{ event.id }}</dd>
        </div>
        <div>
          <dt>相机</dt>
          <dd>{{ event.camera_code }} · {{ event.camera_name }}</dd>
        </div>
        <div>
          <dt>置信度</dt>
          <dd class="mono">{{ (event.confidence * 100).toFixed(0) }}%</dd>
        </div>
        <div>
          <dt>世界坐标</dt>
          <dd class="mono">E {{ event.x.toFixed(1) }} · N {{ event.y.toFixed(1) }} · U {{ event.z.toFixed(1) }}</dd>
        </div>
        <div>
          <dt>发生时间</dt>
          <dd class="mono">{{ formatDateTime(event.occurred_at) }}</dd>
        </div>
        <div v-if="event.closed_at" class="wide">
          <dt>关闭时间</dt>
          <dd class="mono">{{ formatDateTime(event.closed_at) }}</dd>
        </div>
        <div v-if="event.escalated_at" class="wide">
          <dt>升级时间</dt>
          <dd class="mono">{{ formatDateTime(event.escalated_at) }}</dd>
        </div>
        <div v-if="event.re_escalated_at" class="wide">
          <dt>再升级时间</dt>
          <dd class="mono">{{ formatDateTime(event.re_escalated_at) }}</dd>
        </div>
      </dl>

      <div v-if="attrEntries.length" class="event-attrs">
        <h3>事件属性</h3>
        <div class="search-attrs">
          <span v-for="[key, value] in attrEntries" :key="key" class="search-attr">{{ key }}: {{ value }}</span>
        </div>
      </div>

      <div class="event-snapshot-section">
        <div class="event-section-head">
          <h3>事件快照</h3>
          <label v-if="canHandle" class="tiny-btn snapshot-upload-btn">
            {{ snapshotUploading ? '上传中…' : snapshotUrl ? '替换快照' : '上传快照' }}
            <input type="file" accept="image/png,image/jpeg,image/gif" hidden :disabled="snapshotUploading" @change="onSnapshotFile" />
          </label>
        </div>
        <p v-if="snapshotError" class="form-error">{{ snapshotError }}</p>
        <img v-if="snapshotUrl" :src="snapshotUrl" class="event-snapshot-img" alt="事件快照" />
        <p v-else-if="!snapshotLoading" class="wall-hint">暂无快照。上传后可在「检索」页以图搜图 / 用事件快照找相似。</p>
      </div>

      <div class="event-companions">
        <div class="event-section-head">
          <h3>同行轨迹分析</h3>
          <button class="tiny-btn" :disabled="companionsLoading" @click="loadCompanions">
            {{ companionsLoading ? '分析中…' : `分析同行（±${companionsWindow}s）` }}
          </button>
        </div>
        <p v-if="companionsError" class="form-error">{{ companionsError }}</p>
        <template v-if="companions">
          <p class="wall-hint">
            {{ companions.message || `事件轨迹 ${companions.track_id} · 窗口 ±${companions.window_seconds}s · 同行 ${companions.companions.length} 条` }}
          </p>
          <table v-if="companions.companions.length" class="gov-table">
            <thead><tr><th>轨迹</th><th>类别</th><th class="num">重合</th><th class="num">最近</th><th class="num">平均</th></tr></thead>
            <tbody>
              <tr v-for="item in companions.companions" :key="item.track_id">
                <td class="mono">{{ item.track_id }}</td>
                <td>{{ eventTypeLabelSafe(item.class) }}</td>
                <td class="num">{{ item.overlap_seconds }}s</td>
                <td class="num">{{ item.min_distance_m }}m</td>
                <td class="num">{{ item.mean_distance_m }}m</td>
              </tr>
            </tbody>
          </table>
        </template>
      </div>

      <div v-if="state.eventDetailLoading" class="detail-loading">正在加载处置详情…</div>
      <p v-else-if="state.eventDetailError" class="form-error">
        处置详情加载失败：{{ state.eventDetailError }}
        <button class="link-btn" @click="loadEventDetail(event.id)">重试</button>
      </p>

      <p v-if="!canHandle" class="role-notice">观察员为只读角色，无法确认/关闭/派单事件。</p>

      <div class="event-actions">
        <button class="primary-btn" :disabled="!canAck" :title="disabledReason" @click="submitAck">{{ ackLabel }}</button>
        <button class="primary-btn" :disabled="!canClose" :title="disabledReason" @click="startClose">
          {{ isClosed ? '已关闭' : '关闭事件' }}
        </button>
        <button class="primary-btn" :disabled="!canDispatch" :title="disabledReason" @click="startDispatch">派单</button>
        <button class="secondary-btn" title="查看告警前后录像" @click="showReplay = true">录像回放</button>
        <button v-if="canReview" class="secondary-btn" :disabled="state.actionPending !== null" @click="submitReview">
          {{ isReview ? '待复核' : '转待复核' }}
        </button>
        <button v-if="canFeedback" class="secondary-btn" :disabled="state.actionPending !== null" @click="startFalsePositive">标记误报</button>
        <button v-if="canFeedback" class="secondary-btn" :disabled="state.actionPending !== null" @click="submitConfirmed">确认有效</button>
      </div>

      <p v-if="isFalsePositive" class="role-notice">该事件已标记为误报：不会再触发升级/派单，状态不可再确认或关闭。</p>
      <p v-else-if="isReview" class="role-notice">该事件待复核：请核实后关闭，或标记为误报并回流为误报样本。</p>

      <button
        v-if="canCreateOrder"
        class="secondary-btn order-create-btn"
        :disabled="state.orderCreatePending"
        @click="startOrder"
      >
        {{ state.orderCreatePending ? '创建工单中…' : '创建工单' }}
      </button>

      <div v-if="mode === 'close'" class="action-form">
        <label>
          <span>关闭备注（可选）</span>
          <textarea v-model="closeNote" rows="2" placeholder="现场已处置" />
        </label>
        <div class="action-form-buttons">
          <button class="primary-btn" :disabled="state.actionPending !== null" @click="submitClose">提交关闭</button>
          <button class="ghost-btn" @click="mode = 'idle'">取消</button>
        </div>
      </div>

      <div v-if="mode === 'false_positive'" class="action-form">
        <label>
          <span>误报原因 / 备注（可选）</span>
          <textarea v-model="feedbackNote" rows="2" placeholder="例：树影晃动 / 夜间反光 / 车辆误检" />
        </label>
        <p class="form-hint">标记误报后事件状态变为「误报」，并用于相机误报率统计与阈值调优建议。</p>
        <div class="action-form-buttons">
          <button class="primary-btn" :disabled="state.actionPending !== null" @click="submitFalsePositive">确认标记误报</button>
          <button class="ghost-btn" @click="mode = 'idle'">取消</button>
        </div>
      </div>

      <div v-if="mode === 'dispatch'" class="action-form">
        <label>
          <span>派单目标（必填）</span>
          <input v-model="dispatchTarget" type="text" placeholder="安保A组" />
        </label>
        <label>
          <span>派单备注（可选）</span>
          <textarea v-model="dispatchNote" rows="2" placeholder="请5分钟内到场" />
        </label>
        <div class="action-form-buttons">
          <button class="primary-btn" :disabled="state.actionPending !== null" @click="submitDispatch">提交派单</button>
          <button class="ghost-btn" @click="mode = 'idle'">取消</button>
        </div>
      </div>

      <div v-if="mode === 'order'" class="action-form">
        <label>
          <span>优先级</span>
          <select v-model="orderPriority">
            <option v-for="priority in ORDER_PRIORITY_ORDER" :key="priority" :value="priority">
              {{ ORDER_PRIORITY_LABELS[priority] }}
            </option>
          </select>
        </label>
        <label>
          <span>负责人 / 处置组（可选）</span>
          <input v-model="orderAssignee" type="text" placeholder="安保A组" />
        </label>
        <label>
          <span>工单备注（可选）</span>
          <textarea v-model="orderNote" rows="2" placeholder="工单处理要求" />
        </label>
        <div class="action-form-buttons">
          <button class="primary-btn" :disabled="state.orderCreatePending" @click="submitOrder">创建工单</button>
          <button class="ghost-btn" @click="mode = 'idle'">取消</button>
        </div>
      </div>

      <p v-if="state.actionError" class="form-error">
        {{ state.actionError }}
        <button class="link-btn" @click="clearActionError">关闭</button>
      </p>
      <p v-if="actionSuccess" class="form-ok">{{ actionSuccess }}</p>

      <section class="vlm-block" data-vlm-review>
        <header class="vlm-head">
          <h3>VLM 智能复核</h3>
          <button class="secondary-btn" :disabled="vlmLoading || !event" @click="runVlmReview">
            {{ vlmLoading ? '复核中…' : 'AI 复核' }}
          </button>
        </header>
        <p class="wall-hint">
          调用当前配置的 VLM（未配置外部 endpoint/key 时为 mock 规则）结合事件快照与元数据生成描述与复核建议；结果仅作辅助参考，不会自动修改事件状态。
        </p>
        <p v-if="vlmError" class="form-error">VLM 复核失败：{{ vlmError }}</p>
        <div v-if="vlmReview" class="vlm-result" :class="`vlm-${vlmReview.verdict}`" :data-vlm-verdict="vlmReview.verdict">
          <div class="vlm-verdict-line">
            <span class="vlm-badge">{{ vlmVerdictLabel(vlmReview.verdict) }}</span>
            <span class="vlm-confidence">置信度 {{ (vlmReview.confidence * 100).toFixed(0) }}%</span>
            <span class="wall-pageinfo">
              {{ vlmReview.provider }} · {{ vlmReview.model }} ·
              {{ vlmReview.used_image ? '已使用事件快照' : '仅事件元数据' }}
            </span>
          </div>
          <p class="vlm-desc">{{ vlmReview.description }}</p>
          <p class="wall-hint">依据：{{ vlmReview.reason }}</p>
          <div class="vlm-tags">
            <span v-for="tag in vlmReview.tags" :key="tag" class="vlm-tag">{{ tag }}</span>
          </div>
          <p class="wall-hint">
            建议：{{ vlmReview.suggested_action }} · {{ formatDateTime(vlmReview.created_at) }}
            <template v-if="vlmReview.actor"> · {{ vlmReview.actor }}</template>
            · {{ vlmReview.latency_ms }}ms
          </p>
        </div>
        <p v-else-if="!vlmLoading" class="wall-hint">尚未复核：点击「AI 复核」生成结果；历史最近一次复核会自动加载。</p>
      </section>

      <div class="action-timeline">
        <h3>处置记录（{{ actions.length }}）</h3>
        <p v-if="actions.length === 0" class="timeline-empty">暂无处置记录</p>
        <ol v-else>
          <li v-for="action in actions" :key="action.id">
            <span class="timeline-dot" />
            <div>
              <div class="timeline-head">
                <strong>{{ EVENT_ACTION_LABELS[action.action] }}</strong>
                <span v-if="action.target" class="timeline-target">→ {{ action.target }}</span>
                <span class="timeline-actor">{{ action.actor }}</span>
                <time>{{ formatDateTime(action.at) }}</time>
              </div>
              <p v-if="action.note" class="timeline-note">{{ action.note }}</p>
            </div>
          </li>
        </ol>
      </div>
    </div>
  </aside>

  <RecordingPlayer
    v-if="event && showReplay"
    :camera-id="event.camera_id"
    :camera-code="event.camera_code"
    :event-id="event.id"
    :event-at="event.occurred_at"
    :before-seconds="10"
    :after-seconds="30"
    @close="showReplay = false"
  />
</template>
