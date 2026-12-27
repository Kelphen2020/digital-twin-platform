<script setup lang="ts">
import { computed, onMounted, reactive, ref } from 'vue'
import {
  apiErrorMessage,
  fetchReportCatalog,
  fetchReportRunXlsxBlob,
  fetchReportRuns,
  fetchReportSchedule,
  fetchReportXlsxBlob,
  runReportNow,
  saveReportSchedule,
} from '../api'
import { formatDateTime } from '../labels'
import { useAuthStore } from '../store/auth'
import { pushToast } from '../store/ui'
import type { ReportCatalogItem, ReportRun, ReportSchedule } from '../types'

const { state: authState } = useAuthStore()
const isAdmin = computed(() => authState.user?.role === 'admin')

const catalog = ref<ReportCatalogItem[]>([
  { type: 'all', label: '汇总工作簿', description: '全部工作表', sheets: [] },
  { type: 'events', label: '事件报表', description: '', sheets: [] },
  { type: 'people', label: '人流报表', description: '', sheets: [] },
  { type: 'vehicles', label: '车辆报表', description: '', sheets: [] },
  { type: 'violations', label: '违规报表', description: '', sheets: [] },
  { type: 'safety', label: '安全考核', description: '', sheets: [] },
  { type: 'devices', label: '设备考核', description: '', sheets: [] },
])

function localInput(date: Date): string {
  const pad = (value: number): string => String(value).padStart(2, '0')
  return `${date.getFullYear()}-${pad(date.getMonth() + 1)}-${pad(date.getDate())}T${pad(date.getHours())}:${pad(date.getMinutes())}`
}

const exportForm = reactive({
  type: 'all',
  from: localInput(new Date(Date.now() - 7 * 24 * 3600 * 1000)),
  to: localInput(new Date()),
})
const exporting = ref(false)
const lastExport = ref('')

const schedule = ref<ReportSchedule | null>(null)
const scheduleForm = reactive({
  enabled: false, frequency: 'weekly', weekday: 1, day_of_month: 1, hour: 9, minute: 0,
  format: 'generic', webhook_url: '',
})
const savingSchedule = ref(false)
const runningReport = ref(false)
const scheduleError = ref('')
const scheduleLoaded = ref(false)

const runs = ref<ReportRun[]>([])
const runsLoading = ref(false)
const downloadingId = ref('')

const selectedTypeInfo = computed(() => catalog.value.find((item) => item.type === exportForm.type))

async function loadCatalog(): Promise<void> {
  try {
    const resp = await fetchReportCatalog()
    if (resp.types?.length) catalog.value = resp.types
  } catch {
    // fall back to the built-in catalog
  }
}

function toIso(value: string): string | null {
  if (!value) return null
  const parsed = new Date(value)
  if (Number.isNaN(parsed.getTime())) return null
  return parsed.toISOString()
}

function triggerDownload(blob: Blob, filename: string): void {
  const url = URL.createObjectURL(blob)
  const anchor = document.createElement('a')
  anchor.href = url
  anchor.download = filename
  document.body.appendChild(anchor)
  anchor.click()
  anchor.remove()
  setTimeout(() => URL.revokeObjectURL(url), 1500)
}

async function exportReport(): Promise<void> {
  if (exporting.value) return
  const from = toIso(exportForm.from)
  const to = toIso(exportForm.to)
  if (!from || !to) {
    pushToast('请选择有效的起止时间', 'warning')
    return
  }
  exporting.value = true
  try {
    const blob = await fetchReportXlsxBlob(exportForm.type, from, to)
    const stamp = (value: string): string => value.slice(0, 10).replace(/-/g, '')
    const filename = `dtp-report-${exportForm.type}-${stamp(from)}-${stamp(to)}.xlsx`
    triggerDownload(blob, filename)
    lastExport.value = `${filename} · ${(blob.size / 1024).toFixed(1)} KB`
    pushToast(`已导出 ${selectedTypeInfo.value?.label ?? exportForm.type}（${(blob.size / 1024).toFixed(1)} KB）`, 'success')
  } catch (err) {
    pushToast(apiErrorMessage(err), 'error')
  } finally {
    exporting.value = false
  }
}

async function loadSchedule(): Promise<void> {
  if (!isAdmin.value) return
  try {
    const resp = await fetchReportSchedule()
    schedule.value = resp.item
    Object.assign(scheduleForm, {
      enabled: resp.item.enabled, frequency: resp.item.frequency,
      weekday: resp.item.weekday || 1, day_of_month: resp.item.day_of_month || 1,
      hour: resp.item.hour, minute: resp.item.minute, format: resp.item.format || 'generic',
      webhook_url: resp.item.webhook_url || '',
    })
    scheduleLoaded.value = true
  } catch (err) {
    scheduleError.value = apiErrorMessage(err)
  }
}

async function loadRuns(): Promise<void> {
  if (!isAdmin.value) return
  runsLoading.value = true
  try {
    const resp = await fetchReportRuns(20)
    runs.value = resp.items ?? []
  } catch (err) {
    pushToast(apiErrorMessage(err), 'error')
  } finally {
    runsLoading.value = false
  }
}

async function saveSchedule(): Promise<void> {
  if (!isAdmin.value || savingSchedule.value) return
  scheduleError.value = ''
  if (scheduleForm.frequency === 'weekly' && (scheduleForm.weekday < 1 || scheduleForm.weekday > 7)) {
    scheduleError.value = '星期需在 1（周一）–7（周日）'
    return
  }
  if (scheduleForm.frequency === 'monthly' && (scheduleForm.day_of_month < 1 || scheduleForm.day_of_month > 28)) {
    scheduleError.value = '每月日期需在 1–28'
    return
  }
  savingSchedule.value = true
  try {
    const payload: Record<string, unknown> = {
      enabled: scheduleForm.enabled, frequency: scheduleForm.frequency,
      weekday: scheduleForm.weekday, day_of_month: scheduleForm.day_of_month,
      hour: Number(scheduleForm.hour), minute: Number(scheduleForm.minute),
      format: scheduleForm.format, webhook_url: scheduleForm.webhook_url.trim(),
    }
    const resp = await saveReportSchedule(payload)
    schedule.value = resp.item
    pushToast('报表推送计划已保存', 'success')
    await loadRuns()
  } catch (err) {
    scheduleError.value = apiErrorMessage(err)
  } finally {
    savingSchedule.value = false
  }
}

async function runNow(): Promise<void> {
  if (!isAdmin.value || runningReport.value) return
  runningReport.value = true
  scheduleError.value = ''
  try {
    const frequency = scheduleForm.frequency || 'weekly'
    const resp = await runReportNow({ frequency })
    const run = resp.run
    const label = run.status === 'sent' ? '已生成并推送' : run.status === 'skipped' ? '已生成（未配置 Webhook，未推送）' : `生成成功但推送失败：${run.error ?? ''}`
    pushToast(`${run.title}：${label}（${(run.size_bytes / 1024).toFixed(1)} KB）`, run.status === 'sent' ? 'success' : 'warning')
    await loadRuns()
  } catch (err) {
    scheduleError.value = apiErrorMessage(err)
  } finally {
    runningReport.value = false
  }
}

async function downloadRun(run: ReportRun): Promise<void> {
  if (downloadingId.value || !run.has_file) return
  downloadingId.value = run.id
  try {
    const blob = await fetchReportRunXlsxBlob(run.id)
    triggerDownload(blob, run.filename || `report-${run.id}.xlsx`)
    pushToast('报表文件已下载', 'success')
  } catch (err) {
    pushToast(apiErrorMessage(err), 'error')
  } finally {
    downloadingId.value = ''
  }
}

function runStatusLabel(status: string): string {
  return ({ sent: '已推送', failed: '推送失败', skipped: '已生成（未推送）' } as Record<string, string>)[status] ?? status
}

function statusClass(status: string): string {
  return status === 'sent' ? 'good' : status === 'failed' ? 'bad' : 'warn'
}

function formatPercent(value: unknown): string {
  if (typeof value === 'number') return `${(value * 100).toFixed(1)}%`
  return '—'
}

onMounted(() => {
  void loadCatalog()
  void loadSchedule()
  void loadRuns()
})
</script>

<template>
  <section class="reports-panel">
    <header class="wall-head">
      <div>
        <h2>统计报表</h2>
        <p class="wall-sub">xlsx 导出（事件/人流/车辆/违规/安全考核/设备考核）· 周报/月报定时生成与推送 · 投递记录</p>
      </div>
    </header>

    <details class="wall-config" open>
      <summary>导出 xlsx 报表</summary>
      <div class="reports-form">
        <label>
          <span>报表类型</span>
          <select v-model="exportForm.type" aria-label="报表类型">
            <option v-for="item in catalog" :key="item.type" :value="item.type">{{ item.label }}（{{ item.type }}）</option>
          </select>
        </label>
        <label>
          <span>开始时间</span>
          <input v-model="exportForm.from" type="datetime-local" aria-label="导出开始时间" />
        </label>
        <label>
          <span>结束时间</span>
          <input v-model="exportForm.to" type="datetime-local" aria-label="导出结束时间" />
        </label>
      </div>
      <p class="wall-hint">{{ selectedTypeInfo?.description }}<template v-if="selectedTypeInfo?.sheets?.length"> · 工作表：{{ selectedTypeInfo.sheets.join(' / ') }}</template></p>
      <div class="ops-actions">
        <button class="primary-btn" :disabled="exporting" @click="exportReport">{{ exporting ? '生成中…' : '导出 xlsx' }}</button>
        <span class="wall-pageinfo">按当前登录用户的相机可见范围导出（operator 仅可见区域）</span>
      </div>
      <p v-if="lastExport" class="form-ok">最近导出：{{ lastExport }}</p>
    </details>

    <template v-if="isAdmin">
      <details class="wall-config" open>
        <summary>周报 / 月报定时生成与推送</summary>
        <p v-if="scheduleError" class="form-error">{{ scheduleError }}</p>
        <div class="reports-form">
          <label class="reports-check"><input v-model="scheduleForm.enabled" type="checkbox" /> 启用定时报表</label>
          <label>
            <span>频率</span>
            <select v-model="scheduleForm.frequency" aria-label="报表频率">
              <option value="weekly">周报（近 7 天）</option>
              <option value="monthly">月报（近 30 天）</option>
            </select>
          </label>
          <label v-if="scheduleForm.frequency === 'weekly'">
            <span>星期几（1=周一 … 7=周日）</span>
            <select v-model.number="scheduleForm.weekday" aria-label="星期几">
              <option v-for="d in 7" :key="d" :value="d">{{ d === 7 ? '周日' : '周' + '一二三四五六'[d - 1] }}</option>
            </select>
          </label>
          <label v-else>
            <span>每月几号（1–28）</span>
            <input v-model.number="scheduleForm.day_of_month" type="number" min="1" max="28" />
          </label>
          <label>
            <span>小时（0–23，服务器本地时间）</span>
            <input v-model.number="scheduleForm.hour" type="number" min="0" max="23" />
          </label>
          <label>
            <span>分钟（0–59）</span>
            <input v-model.number="scheduleForm.minute" type="number" min="0" max="59" />
          </label>
          <label>
            <span>推送格式</span>
            <select v-model="scheduleForm.format" aria-label="推送格式">
              <option value="generic">generic（JSON，含 xlsx base64）</option>
              <option value="feishu">feishu（文本消息）</option>
            </select>
          </label>
          <label class="reports-wide">
            <span>Webhook URL（留空则使用「设置 → 通知」的 webhook）</span>
            <input v-model="scheduleForm.webhook_url" type="text" placeholder="https://open.feishu.cn/open-apis/bot/v2/hook/…" />
          </label>
        </div>
        <p class="wall-hint">
          周报 = 触发时刻往前 7×24 小时；月报 = 往前 30×24 小时；生成「汇总工作簿」（全部工作表）并 POST 到 Webhook。
          调度器每 30 秒检查一次；保存后从当前时刻起等待下一个计划时间（不会立即触发，可点「立即生成并推送」测试）。
        </p>
        <p v-if="schedule" class="wall-pageinfo">
          上次运行：{{ schedule.last_run_at ? formatDateTime(schedule.last_run_at) : '—' }} ·
          下次运行：{{ schedule.next_run_at ? formatDateTime(schedule.next_run_at) : '—' }}
          <template v-if="schedule.updated_by"> · 更新人 {{ schedule.updated_by }}</template>
        </p>
        <div class="ops-actions">
          <button class="primary-btn" :disabled="savingSchedule" @click="saveSchedule">{{ savingSchedule ? '保存中…' : '保存推送计划' }}</button>
          <button class="ghost-btn" :disabled="runningReport" @click="runNow">{{ runningReport ? '生成中…' : `立即生成并推送（${scheduleForm.frequency === 'monthly' ? '近30天' : '近7天'}）` }}</button>
        </div>
      </details>

      <details class="wall-config" open>
        <summary>报表投递记录（{{ runs.length }}）</summary>
        <p v-if="runsLoading" class="wall-hint">加载中…</p>
        <p v-else-if="runs.length === 0" class="wall-hint">暂无历史报表。点「立即生成并推送」或等待定时任务触发后会出现在这里。</p>
        <div v-else class="reports-runs">
          <div v-for="run in runs" :key="run.id" class="reports-run">
            <div class="reports-run-head">
              <span class="ops-badge" :class="statusClass(run.status)">{{ runStatusLabel(run.status) }}</span>
              <strong>{{ run.title }}</strong>
              <span class="wall-pageinfo">{{ formatDateTime(run.period_from) }} ~ {{ formatDateTime(run.period_to) }}</span>
            </div>
            <p class="wall-hint">
              {{ run.triggered_by === 'schedule' ? '定时' : '手动' }} · {{ run.actor || '—' }} · {{ formatDateTime(run.generated_at) }} ·
              {{ run.format }} · {{ (run.size_bytes / 1024).toFixed(1) }} KB
              <template v-if="run.http_status"> · HTTP {{ run.http_status }}</template>
              <template v-if="run.summary?.events_total !== undefined"> · 事件 {{ run.summary.events_total }} · 关闭率 {{ formatPercent(run.summary.closed_rate) }}</template>
            </p>
            <p v-if="run.error" class="form-error">投递错误：{{ run.error }}</p>
            <div class="ops-q-actions">
              <button v-if="run.has_file" class="tiny-btn" :disabled="downloadingId === run.id" @click="downloadRun(run)">
                {{ downloadingId === run.id ? '下载中…' : '下载 xlsx' }}
              </button>
              <span class="wall-pageinfo mono">{{ run.filename }}</span>
            </div>
          </div>
        </div>
      </details>
    </template>
    <p v-else class="role-notice">定时周报/月报与投递记录仅管理员可见与配置；导出功能对所有角色开放（数据按您的相机可见范围过滤）。</p>
  </section>
</template>
