<script setup lang="ts">
import { computed, onMounted, reactive, ref } from 'vue'
import {
  apiErrorMessage,
  createScreenTrace,
  fetchComplianceOverview,
  runAuditRetention,
  saveMaskingSettings,
  saveWatermarkSettings,
} from '../api'
import { formatDateTime } from '../labels'
import { useAuthStore } from '../store/auth'
import { pushToast } from '../store/ui'
import { watermarkState } from '../store/watermark'
import type { ComplianceOverview } from '../types'

const { state: authState } = useAuthStore()
const isAdmin = computed(() => authState.user?.role === 'admin')

const overview = ref<ComplianceOverview | null>(null)
const loading = ref(false)
const savingWm = ref(false)
const savingMask = ref(false)
const runningRetention = ref(false)
const tracing = ref(false)
const error = ref('')

const wmForm = reactive({ enabled: true, text: '{tenant} · {user} · {time} · {trace}' })
const maskForm = reactive({
  enabled: true, fields: 'plate, phone, id_card', roles: ['viewer', 'operator', 'oauth'] as string[],
  keep_prefix: 2, keep_suffix: 2,
})
const lastTrace = ref<{ code: string; text: string } | null>(null)

const retention = computed(() => (overview.value?.audit_retention ?? {}) as Record<string, unknown>)

async function load(): Promise<void> {
  loading.value = true
  try {
    const resp = await fetchComplianceOverview()
    overview.value = resp
    wmForm.enabled = resp.watermark.enabled
    wmForm.text = resp.watermark.text
    maskForm.enabled = resp.masking.enabled
    maskForm.fields = (resp.masking.fields ?? []).join(', ')
    maskForm.roles = [...(resp.masking.roles ?? [])]
    maskForm.keep_prefix = resp.masking.keep_prefix
    maskForm.keep_suffix = resp.masking.keep_suffix
    watermarkState.settings = resp.watermark
  } catch (err) {
    error.value = apiErrorMessage(err)
  } finally {
    loading.value = false
  }
}

async function saveWatermark(): Promise<void> {
  if (savingWm.value) return
  savingWm.value = true
  error.value = ''
  try {
    await saveWatermarkSettings({ enabled: wmForm.enabled, text: wmForm.text.trim() })
    watermarkState.settings = { enabled: wmForm.enabled, text: wmForm.text.trim() }
    pushToast('水印配置已保存', 'success')
    await load()
  } catch (err) {
    error.value = apiErrorMessage(err)
  } finally {
    savingWm.value = false
  }
}

function toggleMaskRole(role: string): void {
  maskForm.roles = maskForm.roles.includes(role) ? maskForm.roles.filter((r) => r !== role) : [...maskForm.roles, role]
}

async function saveMasking(): Promise<void> {
  if (savingMask.value) return
  savingMask.value = true
  error.value = ''
  try {
    await saveMaskingSettings({
      enabled: maskForm.enabled,
      fields: maskForm.fields.split(',').map((item) => item.trim()).filter(Boolean),
      roles: [...maskForm.roles],
      keep_prefix: Number(maskForm.keep_prefix), keep_suffix: Number(maskForm.keep_suffix),
    })
    pushToast('脱敏配置已保存', 'success')
    await load()
  } catch (err) {
    error.value = apiErrorMessage(err)
  } finally {
    savingMask.value = false
  }
}

async function runRetention(): Promise<void> {
  if (runningRetention.value) return
  runningRetention.value = true
  error.value = ''
  try {
    const resp = await runAuditRetention()
    pushToast(`审计留存任务完成：清理 ${String(resp.result.purged ?? 0)} 条（保留 ${String(resp.result.retention ?? retention.value.retention_days ?? 180)} 天）`, 'success')
    await load()
  } catch (err) {
    error.value = apiErrorMessage(err)
  } finally {
    runningRetention.value = false
  }
}

async function captureTrace(): Promise<void> {
  if (tracing.value) return
  tracing.value = true
  try {
    const resp = await createScreenTrace({ path: location.pathname, note: '合规页截屏留痕' })
    watermarkState.trace = resp.item.code
    watermarkState.traceText = resp.watermark
    lastTrace.value = { code: resp.item.code, text: resp.watermark }
    pushToast(`截屏追溯码：${resp.item.code}（已写入审计）`, 'success')
  } catch (err) {
    pushToast(apiErrorMessage(err), 'error')
  } finally {
    tracing.value = false
  }
}

function roleLabel(role: string): string {
  return ({ viewer: '只读 viewer', operator: '操作员 operator', oauth: 'OAuth2 客户端' } as Record<string, string>)[role] ?? role
}

onMounted(() => { void load() })
</script>

<template>
  <section class="compliance-panel">
    <header class="wall-head">
      <div>
        <h2>安全合规</h2>
        <p class="wall-sub">水印与截屏追溯 · 敏感属性脱敏 · 审计日志 180 天留存 · Alertmanager 通知闭环 · 结构化日志</p>
      </div>
    </header>

    <p v-if="!isAdmin" class="role-notice">安全合规配置（水印 / 脱敏 / 审计留存 / 告警通知）仅管理员可查看与修改。</p>
    <template v-else>
      <p v-if="error" class="form-error">{{ error }}</p>
      <p v-if="loading && !overview" class="wall-hint">加载中…</p>

      <!-- watermark -->
      <details class="wall-config" open>
        <summary>水印与截屏追溯</summary>
        <div class="reports-form">
          <label class="reports-check"><input v-model="wmForm.enabled" type="checkbox" /> 启用水印（屏幕叠加 + 导出页脚）</label>
          <label class="reports-wide">
            <span>水印模板（可用变量：{tenant} {user} {time} {trace}）</span>
            <input v-model="wmForm.text" type="text" maxlength="200" aria-label="水印模板" />
          </label>
        </div>
        <p class="wall-hint">
          屏幕上以半透明平铺水印显示「租户 · 用户 · 时间 · 追溯码」；xlsx 报表每张工作表页脚写入水印、说明页记录「导出水印」，
          下载响应带 <span class="mono">X-DTP-Trace</span> / <span class="mono">X-DTP-Watermark</span>，且自动生成截屏追溯记录；
          CSV 导出同样带水印响应头（不改变 CSV 表头）。
        </p>
        <div class="ops-actions">
          <button class="primary-btn" :disabled="savingWm" @click="saveWatermark">{{ savingWm ? '保存中…' : '保存水印配置' }}</button>
          <button class="ghost-btn" :disabled="tracing" @click="captureTrace">{{ tracing ? '记录中…' : '截屏留痕（生成追溯码）' }}</button>
        </div>
        <p v-if="lastTrace || watermarkState.trace" class="wall-pageinfo">
          当前追溯码：<span class="mono">{{ lastTrace?.code || watermarkState.trace }}</span>
          <template v-if="lastTrace"> · 水印：{{ lastTrace.text }}</template>
        </p>
      </details>

      <!-- masking -->
      <details class="wall-config" open>
        <summary>敏感属性脱敏</summary>
        <div class="reports-form">
          <label class="reports-check"><input v-model="maskForm.enabled" type="checkbox" /> 启用脱敏</label>
          <label class="reports-wide">
            <span>脱敏字段（事件 attributes 键，逗号分隔，最多 20 个）</span>
            <input v-model="maskForm.fields" type="text" aria-label="脱敏字段" placeholder="plate, phone, id_card" />
          </label>
          <label><span>保留前缀字符数（0–8）</span><input v-model.number="maskForm.keep_prefix" type="number" min="0" max="8" /></label>
          <label><span>保留后缀字符数（0–8）</span><input v-model.number="maskForm.keep_suffix" type="number" min="0" max="8" /></label>
        </div>
        <div class="rules-classes">
          <label v-for="role in ['viewer', 'operator', 'oauth']" :key="role" class="rules-class">
            <input type="checkbox" :checked="maskForm.roles.includes(role)" @change="toggleMaskRole(role)" />
            <span>{{ roleLabel(role) }}</span>
          </label>
        </div>
        <p class="wall-hint">
          对所选角色在「事件列表 / 事件详情 / 目标检索 / 开放 API 事件 / 报表导出」中脱敏指定 attributes 字段（如 京A12345 → 京A***45）；
          管理员始终可见原文；默认脱敏 viewer/operator/oauth 的 plate/phone/id_card（前后各保留 2 位）。
        </p>
        <div class="ops-actions">
          <button class="primary-btn" :disabled="savingMask" @click="saveMasking">{{ savingMask ? '保存中…' : '保存脱敏配置' }}</button>
        </div>
      </details>

      <!-- audit retention -->
      <details class="wall-config" open>
        <summary>审计日志留存（{{ retention.retention_days ?? '—' }} 天）</summary>
        <p class="wall-pageinfo">
          当前保留天数：<strong>{{ retention.retention_days ?? '—' }}</strong> 天 · 检查间隔 {{ retention.interval_seconds ?? '—' }} 秒 ·
          当前截止时间：{{ retention.cutoff ? formatDateTime(String(retention.cutoff)) : '—' }}
        </p>
        <p class="wall-pageinfo">
          上次运行：{{ retention.last_run_at ? formatDateTime(String(retention.last_run_at)) : '尚未运行' }}
          <template v-if="retention.last_run_at"> · 清理 {{ retention.last_purged ?? 0 }} 条 · 截止 {{ formatDateTime(String(retention.last_cutoff)) }}</template>
        </p>
        <p class="wall-hint">
          后台任务每 6 小时（<span class="mono">AUDIT_RETENTION_INTERVAL_SECONDS</span>，默认 21600）清理早于
          <span class="mono">AUDIT_RETENTION_DAYS</span>（默认 180）天的审计记录；每次清理写入系统审计 <span class="mono">audit.retention</span>。
        </p>
        <div class="ops-actions">
          <button class="ghost-btn" :disabled="runningRetention" @click="runRetention">{{ runningRetention ? '执行中…' : '立即执行留存清理' }}</button>
        </div>
      </details>

      <!-- alertmanager + logs -->
      <details class="wall-config" open>
        <summary>Alertmanager 通知闭环 & 结构化日志</summary>
        <p class="wall-pageinfo">
          Alertmanager Webhook：<span class="mono">POST {{ overview?.alert_webhook.path ?? '/api/alerts/alertmanager' }}</span>
          · 鉴权头 <span class="mono">{{ overview?.alert_webhook.header }}</span>
          · <strong :class="overview?.alert_webhook.token_configured ? 'gov-ok' : 'gov-fp'">{{ overview?.alert_webhook.token_configured ? 'Token 已配置' : 'Token 未配置（仅本地）' }}</strong>
        </p>
        <p class="wall-pageinfo">
          通知设置：{{ overview?.alert_webhook.notifications_enabled ? '已启用' : '未启用' }} · 格式
          <span class="mono">{{ overview?.alert_webhook.notify_format || 'generic' }}</span> · 支持 resolved 恢复通知
        </p>
        <p class="wall-hint">
          Alertmanager 将 alerts POST 到该地址后，平台按通知设置逐条投递：feishu 文本模板（【告警通知】/【告警恢复】 + 状态/实例/摘要/描述/时间）
          或 generic JSON（kind=alert）；投递记录写入通知日志（kind=alert），并审计 <span class="mono">alert.webhook</span>；
          失败按通知设置重试。
        </p>
        <p v-if="overview?.log" class="wall-pageinfo">
          结构化日志：<span class="mono">{{ overview.log.file || 'stdout' }}</span> · {{ overview.log.format }} · level {{ overview.log.level }}
          · 轮转 {{ overview.log.max_mb }}MB × {{ overview.log.max_backups }} 份 · 每请求 JSON 行（request_id/method/path/status/duration_ms/tenant/user）
        </p>
        <p class="wall-hint">
          示例 Alertmanager receiver：
          <span class="mono">webhook_configs: [{ url: 'http://api:8080/api/alerts/alertmanager', http_config: { authorization: { credentials: '&lt;ALERT_WEBHOOK_TOKEN&gt;' } }, send_resolved: true }]</span>
        </p>
      </details>
    </template>
  </section>
</template>
