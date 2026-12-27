<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, reactive, ref } from 'vue'
import {
  apiErrorMessage,
  createDeviceTicket,
  fetchOpsMaintenance,
  fetchOpsOverview,
  fetchOpsTickets,
  fetchQualityChecks,
  fetchQualitySampleBlob,
  fetchRecordingIntegrity,
  runMaintenanceReminders,
  runOpsDiagnostics,
  runQualityCheck,
  runRecordingIntegrityCheck,
  saveCameraMaintenance,
  updateDeviceTicket,
} from '../api'
import { formatDateTime } from '../labels'
import { useAuthStore } from '../store/auth'
import { useTwinStore } from '../store/twin'
import { pushToast } from '../store/ui'
import type {
  CameraMaintenanceRecord,
  DeviceTicket,
  OpsOverview,
  QualityCheckItem,
  RecordingIntegrity,
} from '../types'

const { state } = useTwinStore()
const { can, isCameraOutOfScope } = useAuthStore()
const canWrite = computed(() => can('camera:update'))

const days = ref(7)
const loading = ref(false)
const error = ref('')
const overview = ref<OpsOverview | null>(null)
const maintenance = ref<CameraMaintenanceRecord[]>([])
const maintenanceSummary = ref<Record<string, number>>({})
const integrity = ref<RecordingIntegrity | null>(null)
const integrityHours = ref(24)
const tickets = ref<DeviceTicket[]>([])
const ticketStatusFilter = ref('')
const checksByCamera = reactive<Record<string, QualityCheckItem[]>>({})
const sampleUrls = reactive<Record<string, string>>({})
const pendingSamples = new Set<string>()
const activeHistory = ref('')
const busyCamera = ref('')
const diagnosticsRunning = ref(false)
const recordingChecking = ref(false)
const remindersRunning = ref(false)
const busyTicket = ref('')

const maintenanceSummaryText = computed(() => {
  const s = maintenanceSummary.value
  return `保修到期 ${s.warranty_due_soon ?? 0} · 保修过期 ${s.warranty_expired ?? 0} · 维保逾期 ${s.maintenance_overdue ?? 0} · 维保临近 ${s.maintenance_due_soon ?? 0}`
})

const recordingIssueCount = computed(() => {
  const t = integrity.value?.totals ?? {}
  return Number(t.gap ?? 0) + Number(t.no_data ?? 0)
})

function canTouchCamera(cameraId: string): boolean {
  if (!canWrite.value) return false
  const camera = state.cameras.find((item) => item.id === cameraId)
  if (!camera) return false
  return !isCameraOutOfScope(camera)
}

function statusLabel(status: string): string {
  switch (status) {
    case 'ok': return '正常'
    case 'warning': return '警告'
    case 'failed': return '异常'
    case 'gap': return '有缺口'
    case 'no_data': return '无录像'
    case 'disabled': return '未启用'
    case 'open': return '待处理'
    case 'in_progress': return '处理中'
    case 'resolved': return '已解决'
    case 'closed': return '已关闭'
    default: return status
  }
}

function statusClass(status: string): string {
  switch (status) {
    case 'ok': case 'resolved': return 'good'
    case 'warning': case 'due_soon': case 'in_progress': return 'warn'
    case 'failed': case 'gap': case 'no_data': case 'overdue': case 'expired': return 'bad'
    default: return 'muted'
  }
}

function ticketCategoryLabel(category: string): string {
  return ({ quality: '图像质量', recording: '录像完整性', maintenance: '维保', offline: '离线', other: '其他' } as Record<string, string>)[category] ?? category
}

function severityLabel(severity: string): string {
  return ({ info: '提示', warning: '警告', critical: '严重' } as Record<string, string>)[severity] ?? severity
}

async function ensureSample(checkId: string): Promise<void> {
  if (sampleUrls[checkId] || pendingSamples.has(checkId)) return
  pendingSamples.add(checkId)
  try {
    const blob = await fetchQualitySampleBlob(checkId)
    sampleUrls[checkId] = URL.createObjectURL(blob)
  } catch {
    // no sample (e.g. no_frame) → ignore
  } finally {
    pendingSamples.delete(checkId)
  }
}

async function load(): Promise<void> {
  loading.value = true
  error.value = ''
  try {
    const [ov, maint, integ, tks] = await Promise.all([
      fetchOpsOverview(days.value),
      fetchOpsMaintenance(),
      fetchRecordingIntegrity(integrityHours.value, 90),
      fetchOpsTickets({ status: ticketStatusFilter.value || undefined, limit: 200 }),
    ])
    overview.value = ov
    maintenance.value = maint.items ?? []
    maintenanceSummary.value = maint.summary ?? {}
    integrity.value = integ
    tickets.value = tks.items ?? []
    for (const cam of ov.camera_items ?? []) {
      const checkId = cam.latest_quality?.check_id
      if (checkId) void ensureSample(checkId)
    }
    if (activeHistory.value) await loadHistory(activeHistory.value)
  } catch (err) {
    error.value = apiErrorMessage(err)
  } finally {
    loading.value = false
  }
}

async function loadHistory(cameraId: string): Promise<void> {
  activeHistory.value = cameraId
  try {
    const resp = await fetchQualityChecks(cameraId, 10)
    checksByCamera[cameraId] = resp.items ?? []
    for (const check of resp.items ?? []) {
      if (check.has_sample) void ensureSample(check.id)
    }
  } catch (err) {
    pushToast(apiErrorMessage(err), 'error')
  }
}

async function reloadIntegrity(): Promise<void> {
  try {
    integrity.value = await fetchRecordingIntegrity(integrityHours.value, 90)
  } catch (err) {
    pushToast(apiErrorMessage(err), 'error')
  }
}

async function reloadTickets(): Promise<void> {
  try {
    const resp = await fetchOpsTickets({ status: ticketStatusFilter.value || undefined, limit: 200 })
    tickets.value = resp.items ?? []
  } catch (err) {
    pushToast(apiErrorMessage(err), 'error')
  }
}

async function diagnoseLive(cameraId: string): Promise<void> {
  if (!canTouchCamera(cameraId) || busyCamera.value) return
  busyCamera.value = cameraId
  try {
    const result = await runQualityCheck(cameraId)
    pushToast(`${cameraId} 实时诊断：${statusLabel(result.check.status)}（${result.check.score} 分）`, result.check.status === 'ok' ? 'success' : 'warning')
    await load()
    await loadHistory(cameraId)
  } catch (err) {
    pushToast(apiErrorMessage(err), 'error')
  } finally {
    busyCamera.value = ''
  }
}

function onSamplePicked(cameraId: string, event: Event): void {
  const input = event.target as HTMLInputElement
  const file = input.files?.[0]
  if (!file || !canTouchCamera(cameraId)) return
  if (!file.type.startsWith('image/')) {
    pushToast('请选择 PNG / JPEG / GIF 图片样本', 'warning')
    return
  }
  busyCamera.value = cameraId
  const reader = new FileReader()
  reader.onload = () => {
    void (async () => {
      try {
        const result = await runQualityCheck(cameraId, String(reader.result ?? ''))
        pushToast(`${cameraId} 样本诊断：${statusLabel(result.check.status)}（${result.check.score} 分${result.ticket_created ? '，已建工单' : ''}）`, result.check.status === 'ok' ? 'success' : 'warning')
        await load()
        await loadHistory(cameraId)
      } catch (err) {
        pushToast(apiErrorMessage(err), 'error')
      } finally {
        busyCamera.value = ''
        input.value = ''
      }
    })()
  }
  reader.readAsDataURL(file)
}

async function runAllDiagnostics(): Promise<void> {
  if (!canWrite.value || diagnosticsRunning.value) return
  diagnosticsRunning.value = true
  try {
    const res = await runOpsDiagnostics()
    pushToast(`全量诊断：检查 ${res.checked} 路，正常 ${res.ok}，警告 ${res.warning}，异常 ${res.failed}，新建工单 ${res.tickets_created}`, res.failed > 0 ? 'warning' : 'success')
    await load()
  } catch (err) {
    pushToast(apiErrorMessage(err), 'error')
  } finally {
    diagnosticsRunning.value = false
  }
}

async function checkRecording(): Promise<void> {
  if (!canWrite.value || recordingChecking.value) return
  recordingChecking.value = true
  try {
    const res = await runRecordingIntegrityCheck(integrityHours.value, 90)
    integrity.value = res
    pushToast(`录像完整性检查完成：新建工单 ${res.tickets_created ?? 0}`, (res.tickets_created ?? 0) > 0 ? 'warning' : 'success')
    await load()
  } catch (err) {
    pushToast(apiErrorMessage(err), 'error')
  } finally {
    recordingChecking.value = false
  }
}

async function sendReminders(): Promise<void> {
  if (!canWrite.value || remindersRunning.value) return
  remindersRunning.value = true
  try {
    const res = await runMaintenanceReminders()
    pushToast(`维保提醒：新建工单 ${res.tickets_created}`, res.tickets_created > 0 ? 'warning' : 'success')
    await load()
  } catch (err) {
    pushToast(apiErrorMessage(err), 'error')
  } finally {
    remindersRunning.value = false
  }
}

async function setTicketStatus(ticket: DeviceTicket, status: string): Promise<void> {
  if (!canWrite.value || busyTicket.value) return
  busyTicket.value = ticket.id
  try {
    await updateDeviceTicket(ticket.id, { status })
    pushToast(`工单 ${ticket.id.slice(-6)} → ${statusLabel(status)}`, 'success')
    await load()
  } catch (err) {
    pushToast(apiErrorMessage(err), 'error')
  } finally {
    busyTicket.value = ''
  }
}

// ---------------- maintenance editor ----------------
const editingMaint = ref<CameraMaintenanceRecord | null>(null)
const maintForm = reactive({
  camera_type: 'fixed', vendor: '', model: '', serial: '', install_date: '', warranty_until: '',
  last_maintenance_at: '', maintenance_interval_days: 0, contact: '', note: '',
})
const savingMaint = ref(false)
const maintError = ref('')

function dayString(value?: string | null): string {
  return value ? value.slice(0, 10) : ''
}

function openMaintEdit(item: CameraMaintenanceRecord): void {
  if (!canTouchCamera(item.camera_id)) return
  editingMaint.value = item
  Object.assign(maintForm, {
    camera_type: item.camera_type || 'fixed', vendor: item.vendor || '', model: item.model || '', serial: item.serial || '',
    install_date: dayString(item.install_date), warranty_until: dayString(item.warranty_until),
    last_maintenance_at: dayString(item.last_maintenance_at), maintenance_interval_days: item.maintenance_interval_days || 0,
    contact: item.contact || '', note: item.note || '',
  })
  maintError.value = ''
}

async function saveMaint(): Promise<void> {
  const item = editingMaint.value
  if (!item) return
  savingMaint.value = true
  maintError.value = ''
  try {
    await saveCameraMaintenance(item.camera_id, {
      camera_type: maintForm.camera_type,
      vendor: maintForm.vendor.trim(), model: maintForm.model.trim(), serial: maintForm.serial.trim(),
      install_date: maintForm.install_date || null,
      warranty_until: maintForm.warranty_until || null,
      last_maintenance_at: maintForm.last_maintenance_at || null,
      maintenance_interval_days: Number(maintForm.maintenance_interval_days) || 0,
      contact: maintForm.contact.trim(), note: maintForm.note.trim(),
    })
    pushToast('维保档案已保存', 'success')
    editingMaint.value = null
    await load()
  } catch (err) {
    maintError.value = apiErrorMessage(err)
  } finally {
    savingMaint.value = false
  }
}

// ---------------- new ticket ----------------
const showTicketForm = ref(false)
const ticketForm = reactive({ camera_id: '', category: 'offline', severity: 'warning', title: '', description: '', assignee: '' })
const ticketError = ref('')
const ticketSaving = ref(false)

function openTicketForm(): void {
  if (!canWrite.value) return
  const first = state.cameras.find((camera) => !isCameraOutOfScope(camera))
  Object.assign(ticketForm, { camera_id: first?.id ?? '', category: 'offline', severity: 'warning', title: '', description: '', assignee: '' })
  ticketError.value = ''
  showTicketForm.value = true
}

async function submitTicket(): Promise<void> {
  ticketSaving.value = true
  ticketError.value = ''
  try {
    await createDeviceTicket({
      camera_id: ticketForm.camera_id, category: ticketForm.category, severity: ticketForm.severity,
      title: ticketForm.title.trim(), description: ticketForm.description.trim(), assignee: ticketForm.assignee.trim(),
    })
    pushToast('设备工单已创建', 'success')
    showTicketForm.value = false
    await load()
  } catch (err) {
    ticketError.value = apiErrorMessage(err)
  } finally {
    ticketSaving.value = false
  }
}

function cameraName(cameraId: string): string {
  const camera = state.cameras.find((item) => item.id === cameraId)
  return camera ? `${camera.code} · ${camera.name}` : cameraId
}

onMounted(() => void load())
onBeforeUnmount(() => {
  for (const url of Object.values(sampleUrls)) URL.revokeObjectURL(url)
})
</script>

<template>
  <section class="ops-panel">
    <header class="wall-head">
      <div>
        <h2>设备运维</h2>
        <p class="wall-sub">在线率 · 图像质量诊断 · 录像完整性 · 维保提醒 · 设备故障工单</p>
      </div>
      <div class="ops-head-actions">
        <select v-model.number="days" aria-label="统计窗口" :disabled="loading" @change="load">
          <option :value="1">近 1 天</option>
          <option :value="7">近 7 天</option>
          <option :value="30">近 30 天</option>
        </select>
        <button class="ghost-btn" :disabled="loading" @click="load">{{ loading ? '刷新中…' : '刷新' }}</button>
      </div>
    </header>

    <p v-if="error" class="form-error">{{ error }}</p>
    <p v-if="!canWrite" class="role-notice">当前角色只读：诊断、维保维护、工单处理需管理员/值班员（camera:update）权限。</p>

    <template v-if="overview">
      <div class="ops-tiles">
        <div class="ops-tile"><span>摄像头</span><strong>{{ overview.cameras.online }}/{{ overview.cameras.total }}</strong></div>
        <div class="ops-tile"><span>在线率</span><strong>{{ (overview.cameras.online_rate * 100).toFixed(1) }}%</strong></div>
        <div class="ops-tile"><span>图像异常</span><strong :class="overview.quality.failed > 0 ? 'gov-fp' : ''">{{ overview.quality.failed }}</strong></div>
        <div class="ops-tile"><span>录像问题</span><strong :class="recordingIssueCount > 0 ? 'gov-fp' : ''">{{ recordingIssueCount }}</strong></div>
        <div class="ops-tile"><span>维保到期</span><strong>{{ (overview.maintenance.warranty_due_soon ?? 0) + (overview.maintenance.warranty_expired ?? 0) + (overview.maintenance.maintenance_overdue ?? 0) + (overview.maintenance.maintenance_due_soon ?? 0) }}</strong></div>
        <div class="ops-tile"><span>待处理工单</span><strong>{{ overview.tickets.open + overview.tickets.in_progress }}</strong></div>
      </div>

      <details class="wall-config" open>
        <summary>在线率看板（区域 / 类型）—— 在线 {{ overview.cameras.online }} · 离线 {{ overview.cameras.offline }} · 异常 {{ overview.cameras.degraded }}</summary>
        <table class="gov-table ops-table">
          <thead><tr><th>区域</th><th class="num">总数</th><th class="num">在线</th><th class="num">异常</th><th class="num">离线</th><th class="num">在线率</th></tr></thead>
          <tbody>
            <tr v-for="area in overview.by_area" :key="area.area_id">
              <td>{{ area.area_name || area.area_id }}</td>
              <td class="num">{{ area.total }}</td>
              <td class="num">{{ area.online }}</td>
              <td class="num">{{ area.degraded }}</td>
              <td class="num">{{ area.offline }}</td>
              <td class="num">{{ (area.online_rate * 100).toFixed(0) }}%</td>
            </tr>
          </tbody>
        </table>
        <table class="gov-table ops-table">
          <thead><tr><th>相机类型</th><th class="num">总数</th><th class="num">在线</th><th class="num">在线率</th></tr></thead>
          <tbody>
            <tr v-for="row in overview.by_type" :key="row.camera_type">
              <td>{{ row.camera_type }}</td>
              <td class="num">{{ row.total }}</td>
              <td class="num">{{ row.online }}</td>
              <td class="num">{{ (row.online_rate * 100).toFixed(0) }}%</td>
            </tr>
          </tbody>
        </table>
      </details>

      <details class="wall-config" open>
        <summary>图像质量诊断（{{ overview.quality.checked }} 路已检 · 正常 {{ overview.quality.ok }} · 警告 {{ overview.quality.warning }} · 异常 {{ overview.quality.failed }}）</summary>
        <div class="ops-actions">
          <button class="primary-btn" :disabled="!canWrite || diagnosticsRunning" @click="runAllDiagnostics">
            {{ diagnosticsRunning ? '诊断中…' : '运行全量诊断（实时取帧）' }}
          </button>
          <span v-if="overview.quality.last_check_at" class="wall-pageinfo">最近检查 {{ formatDateTime(overview.quality.last_check_at) }}</span>
        </div>
        <p class="wall-hint">实时诊断通过 ffmpeg 从 HLS 取帧；无直播源会记为「无法取流」并自动建单。也可为单路相机上传样本图（黑屏/模糊/遮挡等）诊断。</p>
        <div class="ops-cam-list">
          <div v-for="cam in overview.camera_items" :key="cam.camera_id" class="ops-cam-row">
            <div class="ops-cam-head">
              <strong>{{ cam.code }} · {{ cam.name }}</strong>
              <span class="ops-badge" :class="statusClass(cam.status)">{{ cam.status }}</span>
              <span class="wall-pageinfo">{{ cam.camera_type }}<template v-if="cam.area_name"> · {{ cam.area_name }}</template></span>
            </div>
            <div class="ops-q-head">
              <template v-if="cam.latest_quality">
                <span class="ops-badge" :class="statusClass(cam.latest_quality.status)">{{ statusLabel(cam.latest_quality.status) }} {{ cam.latest_quality.score }} 分</span>
                <span class="wall-pageinfo">{{ formatDateTime(cam.latest_quality.created_at) }}</span>
                <span v-if="cam.latest_quality.issues.length" class="gov-fp">{{ cam.latest_quality.issues.join(', ') }}</span>
              </template>
              <span v-else class="wall-pageinfo">尚未诊断</span>
              <span style="flex: 1" />
              <span v-if="cam.open_tickets > 0" class="gov-fp">工单 {{ cam.open_tickets }}</span>
            </div>
            <img v-if="cam.latest_quality && sampleUrls[cam.latest_quality.check_id]" :src="sampleUrls[cam.latest_quality.check_id]" class="ops-thumb" alt="质量诊断样本" />
            <div class="ops-q-actions">
              <button class="tiny-btn" :disabled="!canTouchCamera(cam.camera_id) || busyCamera === cam.camera_id" @click="diagnoseLive(cam.camera_id)">
                {{ busyCamera === cam.camera_id ? '检测中…' : '实时检测' }}
              </button>
              <label class="tiny-btn" :class="{ disabled: !canTouchCamera(cam.camera_id) }">
                上传样本诊断
                <input type="file" accept="image/png,image/jpeg,image/gif" hidden :disabled="!canTouchCamera(cam.camera_id) || busyCamera === cam.camera_id" @change="onSamplePicked(cam.camera_id, $event)" />
              </label>
              <button class="tiny-btn" @click="activeHistory === cam.camera_id ? (activeHistory = '') : loadHistory(cam.camera_id)">
                {{ activeHistory === cam.camera_id ? '收起历史' : '历史' }}
              </button>
            </div>
            <div v-if="activeHistory === cam.camera_id" class="ops-history">
              <p v-if="(checksByCamera[cam.camera_id] ?? []).length === 0" class="wall-hint">暂无历史诊断记录。</p>
              <div v-for="check in checksByCamera[cam.camera_id] ?? []" :key="check.id" class="ops-history-row">
                <img v-if="sampleUrls[check.id]" :src="sampleUrls[check.id]" class="ops-thumb-sm" alt="历史样本" />
                <div>
                  <span class="ops-badge" :class="statusClass(check.status)">{{ statusLabel(check.status) }} {{ check.score }} 分</span>
                  <span class="wall-pageinfo"> {{ check.source === 'live' ? '实时' : '样本' }} · {{ formatDateTime(check.created_at) }}</span>
                  <p v-if="check.issues.length" class="wall-hint">{{ check.issues.map((i) => i.message).join('；') }}</p>
                </div>
              </div>
            </div>
          </div>
        </div>
      </details>

      <details class="wall-config" open>
        <summary>录像完整性检查（近 {{ integrity?.hours ?? integrityHours }} 小时 · 缺口阈值 {{ integrity?.gap_seconds ?? 90 }} 秒）</summary>
        <div class="ops-actions">
          <select v-model.number="integrityHours" aria-label="录像检查窗口" @change="reloadIntegrity">
            <option :value="1">近 1 小时</option>
            <option :value="6">近 6 小时</option>
            <option :value="24">近 24 小时</option>
            <option :value="72">近 72 小时</option>
          </select>
          <button class="ghost-btn" :disabled="!canWrite || recordingChecking" @click="checkRecording">
            {{ recordingChecking ? '检查中…' : '检查并建单' }}
          </button>
          <span v-if="integrity" class="wall-pageinfo">
            覆盖 {{ ((Number(integrity.totals.coverage_rate ?? 0)) * 100).toFixed(1) }}% ·
            有缺口 {{ integrity.totals.gap ?? 0 }} · 无录像 {{ integrity.totals.no_data ?? 0 }} · 未启用 {{ integrity.totals.disabled ?? 0 }}
          </span>
        </div>
        <table v-if="integrity" class="gov-table ops-table">
          <thead><tr><th>相机</th><th>录像</th><th class="num">段数</th><th class="num">覆盖率</th><th class="num">缺口</th><th>状态</th></tr></thead>
          <tbody>
            <tr v-for="cam in integrity.cameras" :key="cam.camera_id">
              <td>{{ cam.camera_code }}</td>
              <td>{{ cam.record_enabled ? '启用' : '关闭' }}</td>
              <td class="num">{{ cam.segments }}</td>
              <td class="num">{{ (cam.coverage_rate * 100).toFixed(1) }}%</td>
              <td class="num">{{ cam.gaps.length }}</td>
              <td><span class="ops-badge" :class="statusClass(cam.status)">{{ statusLabel(cam.status) }}</span></td>
            </tr>
          </tbody>
        </table>
        <p class="wall-hint">覆盖率按「记录开启的相机在窗口内应有连续录像」计算；镜像/多段自动合并，缺口 &gt; 阈值即计入。缺口最多显示前 20 段。</p>
      </details>

      <details class="wall-config" open>
        <summary>维保与到期提醒（{{ maintenanceSummaryText }}）</summary>
        <div class="ops-actions">
          <button class="ghost-btn" :disabled="!canWrite || remindersRunning" @click="sendReminders">
            {{ remindersRunning ? '生成中…' : '生成到期提醒工单' }}
          </button>
          <span class="wall-pageinfo">保修 ≤30 天/已过期、维保 ≤14 天/已逾期将建单（同相机同类别去重）</span>
        </div>
        <table class="gov-table ops-table">
          <thead><tr><th>相机</th><th>类型</th><th>保修</th><th>维保</th><th>下次维保</th><th></th></tr></thead>
          <tbody>
            <tr v-for="item in maintenance" :key="item.camera_id">
              <td>{{ item.camera_code }}</td>
              <td>{{ item.camera_type }}</td>
              <td>
                <span class="ops-badge" :class="statusClass(item.computed?.warranty_status ?? 'unset')">{{ item.computed?.warranty_status ?? 'unset' }}</span>
                <span v-if="item.computed?.days_to_warranty !== undefined" class="wall-pageinfo"> {{ item.computed.days_to_warranty }}d</span>
              </td>
              <td>
                <span class="ops-badge" :class="statusClass(item.computed?.maintenance_status ?? 'unset')">{{ item.computed?.maintenance_status ?? 'unset' }}</span>
                <span v-if="item.computed?.days_to_maintenance !== undefined" class="wall-pageinfo"> {{ item.computed.days_to_maintenance }}d</span>
              </td>
              <td class="wall-pageinfo">{{ item.computed?.next_maintenance_at ? formatDateTime(item.computed.next_maintenance_at) : '—' }}</td>
              <td>
                <button class="tiny-btn" :disabled="!canTouchCamera(item.camera_id)" @click="openMaintEdit(item)">编辑</button>
              </td>
            </tr>
          </tbody>
        </table>
      </details>

      <details class="wall-config" open>
        <summary>设备故障工单（{{ tickets.length }} 条）</summary>
        <div class="ops-actions">
          <select v-model="ticketStatusFilter" aria-label="工单状态" @change="reloadTickets">
            <option value="">全部状态</option>
            <option value="open">待处理</option>
            <option value="in_progress">处理中</option>
            <option value="resolved">已解决</option>
            <option value="closed">已关闭</option>
          </select>
          <button class="primary-btn" :disabled="!canWrite" @click="openTicketForm">新建工单</button>
          <span class="wall-pageinfo">图像诊断失败、录像缺口、维保到期会自动建单（去重）</span>
        </div>
        <p v-if="tickets.length === 0" class="wall-hint">暂无设备工单。</p>
        <div class="ops-ticket-list">
          <div v-for="ticket in tickets" :key="ticket.id" class="ops-ticket">
            <div class="ops-ticket-head">
              <span class="ops-badge" :class="statusClass(ticket.status)">{{ statusLabel(ticket.status) }}</span>
              <span class="ops-badge" :class="ticket.severity === 'critical' ? 'bad' : ticket.severity === 'warning' ? 'warn' : 'muted'">{{ severityLabel(ticket.severity) }}</span>
              <span class="ops-badge muted">{{ ticketCategoryLabel(ticket.category) }}</span>
              <strong>{{ ticket.title }}</strong>
            </div>
            <p class="wall-hint">
              {{ ticket.camera_code || cameraName(ticket.camera_id) }} · {{ formatDateTime(ticket.created_at) }}
              <template v-if="ticket.assignee"> · 负责人 {{ ticket.assignee }}</template>
              <template v-if="ticket.created_by"> · 创建人 {{ ticket.created_by }}</template>
            </p>
            <p v-if="ticket.description" class="ops-ticket-desc">{{ ticket.description }}</p>
            <div v-if="canTouchCamera(ticket.camera_id)" class="ops-q-actions">
              <button v-if="ticket.status === 'open'" class="tiny-btn" :disabled="busyTicket === ticket.id" @click="setTicketStatus(ticket, 'in_progress')">开始处理</button>
              <button v-if="ticket.status === 'in_progress'" class="tiny-btn" :disabled="busyTicket === ticket.id" @click="setTicketStatus(ticket, 'resolved')">标记解决</button>
              <button v-if="ticket.status === 'resolved'" class="tiny-btn" :disabled="busyTicket === ticket.id" @click="setTicketStatus(ticket, 'closed')">关闭</button>
              <button v-if="ticket.status === 'resolved' || ticket.status === 'closed'" class="tiny-btn" :disabled="busyTicket === ticket.id" @click="setTicketStatus(ticket, 'open')">重新打开</button>
            </div>
          </div>
        </div>
      </details>
    </template>

    <!-- maintenance editor -->
    <div v-if="editingMaint" class="pb-editor-backdrop" @click.self="editingMaint = null">
      <section class="pb-editor-card ops-modal" role="dialog" aria-label="维保档案编辑">
        <header class="modal-head">
          <h2>维保档案 · {{ editingMaint.camera_code || editingMaint.camera_id }}</h2>
          <button class="ghost-btn" @click="editingMaint = null">关闭</button>
        </header>
        <div class="pb-editor-body">
          <div class="rules-grid">
            <label><span>相机类型</span>
              <select v-model="maintForm.camera_type">
                <option value="fixed">fixed（枪机）</option><option value="ptz">ptz（球机）</option><option value="dome">dome（半球）</option><option value="panoramic">panoramic（全景）</option><option value="other">other</option>
              </select>
            </label>
            <label><span>维保周期（天，0=不提醒）</span><input v-model.number="maintForm.maintenance_interval_days" type="number" min="0" max="3650" /></label>
            <label><span>厂商</span><input v-model="maintForm.vendor" type="text" placeholder="Hikvision" /></label>
            <label><span>型号</span><input v-model="maintForm.model" type="text" placeholder="DS-2CD" /></label>
            <label><span>序列号</span><input v-model="maintForm.serial" type="text" /></label>
            <label><span>联系人</span><input v-model="maintForm.contact" type="text" placeholder="张工 / 400-xxx" /></label>
            <label><span>安装日期</span><input v-model="maintForm.install_date" type="date" /></label>
            <label><span>保修到期</span><input v-model="maintForm.warranty_until" type="date" /></label>
            <label><span>上次维保</span><input v-model="maintForm.last_maintenance_at" type="date" /></label>
            <label><span>备注</span><input v-model="maintForm.note" type="text" /></label>
          </div>
          <p v-if="maintError" class="form-error">{{ maintError }}</p>
          <div class="modal-buttons">
            <button class="primary-btn" :disabled="savingMaint" @click="saveMaint">{{ savingMaint ? '保存中…' : '保存维保档案' }}</button>
            <button class="ghost-btn" @click="editingMaint = null">取消</button>
          </div>
        </div>
      </section>
    </div>

    <!-- new ticket -->
    <div v-if="showTicketForm" class="pb-editor-backdrop" @click.self="showTicketForm = false">
      <section class="pb-editor-card ops-modal" role="dialog" aria-label="新建设备工单">
        <header class="modal-head">
          <h2>新建设备工单</h2>
          <button class="ghost-btn" @click="showTicketForm = false">关闭</button>
        </header>
        <div class="pb-editor-body">
          <div class="rules-grid">
            <label><span>相机</span>
              <select v-model="ticketForm.camera_id">
                <option v-for="camera in state.cameras.filter((c) => !isCameraOutOfScope(c))" :key="camera.id" :value="camera.id">{{ camera.code }} · {{ camera.name }}</option>
              </select>
            </label>
            <label><span>类别</span>
              <select v-model="ticketForm.category">
                <option value="offline">离线</option><option value="quality">图像质量</option><option value="recording">录像完整性</option><option value="maintenance">维保</option><option value="other">其他</option>
              </select>
            </label>
            <label><span>严重程度</span>
              <select v-model="ticketForm.severity"><option value="info">提示</option><option value="warning">警告</option><option value="critical">严重</option></select>
            </label>
            <label><span>负责人（可选）</span><input v-model="ticketForm.assignee" type="text" placeholder="运维组" /></label>
            <label style="grid-column: 1 / -1"><span>标题（必填）</span><input v-model="ticketForm.title" type="text" maxlength="120" placeholder="如：CAM-002 镜头模糊需现场清洁" /></label>
            <label style="grid-column: 1 / -1"><span>描述（可选）</span><input v-model="ticketForm.description" type="text" placeholder="现象、处理要求" /></label>
          </div>
          <p v-if="ticketError" class="form-error">{{ ticketError }}</p>
          <div class="modal-buttons">
            <button class="primary-btn" :disabled="ticketSaving" @click="submitTicket">{{ ticketSaving ? '创建中…' : '创建工单' }}</button>
            <button class="ghost-btn" @click="showTicketForm = false">取消</button>
          </div>
        </div>
      </section>
    </div>
  </section>
</template>
