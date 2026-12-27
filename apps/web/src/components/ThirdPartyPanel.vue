<script setup lang="ts">
import { computed, onMounted, reactive, ref } from 'vue'
import {
  apiErrorMessage,
  createIntegrationAdapter,
  createOAuthClient,
  deleteIntegrationAdapter,
  deleteOAuthClient,
  fetchIntegrationAdapters,
  fetchIntegrationDeliveries,
  fetchOAuthClients,
  revokeOAuthClientTokens,
  rotateIntegrationSecret,
  rotateOAuthClientSecret,
  testIntegrationAdapter,
  updateIntegrationAdapter,
  updateOAuthClient,
} from '../api'
import { EVENT_TYPE_LABELS, EVENT_TYPE_ORDER, SEVERITY_LABELS, SEVERITY_ORDER, formatDateTime } from '../labels'
import { useAuthStore } from '../store/auth'
import { pushToast } from '../store/ui'
import type {
  EventType,
  IntegrationAdapter,
  IntegrationDelivery,
  OAuthClient,
  OAuthScopeInfo,
  Severity,
} from '../types'

const { state: authState } = useAuthStore()
const isAdmin = computed(() => authState.user?.role === 'admin')

// ---------------- OAuth clients ----------------
const clients = ref<OAuthClient[]>([])
const scopesCatalog = ref<OAuthScopeInfo[]>([])
const defaultScopes = ref<string[]>([])
const clientsLoading = ref(false)
const clientBusy = ref('')
const oauthSecretBanner = ref<{ clientId: string; clientSecret: string; label: string } | null>(null)

const showClientForm = ref(false)
const clientForm = reactive({ name: '', description: '', scopes: [] as string[], enabled: true })
const clientError = ref('')
const clientSaving = ref(false)

async function loadClients(): Promise<void> {
  clientsLoading.value = true
  try {
    const resp = await fetchOAuthClients()
    clients.value = resp.items ?? []
    scopesCatalog.value = resp.scopes ?? []
    defaultScopes.value = resp.default_scopes ?? []
  } catch (err) {
    pushToast(apiErrorMessage(err), 'error')
  } finally {
    clientsLoading.value = false
  }
}

function openClientForm(): void {
  if (!isAdmin.value) return
  Object.assign(clientForm, { name: '', description: '', scopes: [...defaultScopes.value], enabled: true })
  clientError.value = ''
  showClientForm.value = true
}

function toggleClientScope(scope: string): void {
  clientForm.scopes = clientForm.scopes.includes(scope)
    ? clientForm.scopes.filter((item) => item !== scope)
    : [...clientForm.scopes, scope]
}

async function submitClient(): Promise<void> {
  if (clientSaving.value) return
  if (!clientForm.name.trim()) {
    clientError.value = '请填写客户端名称'
    return
  }
  if (clientForm.scopes.length === 0) {
    clientError.value = '至少选择一个 scope'
    return
  }
  clientSaving.value = true
  clientError.value = ''
  try {
    const resp = await createOAuthClient({
      name: clientForm.name.trim(), description: clientForm.description.trim(),
      scopes: [...clientForm.scopes], enabled: clientForm.enabled,
    })
    showClientForm.value = false
    oauthSecretBanner.value = { clientId: resp.client_id, clientSecret: resp.client_secret, label: resp.item.name }
    pushToast('OAuth2 客户端已创建（密钥只显示一次）', 'success')
    await loadClients()
  } catch (err) {
    clientError.value = apiErrorMessage(err)
  } finally {
    clientSaving.value = false
  }
}

async function toggleClientEnabled(client: OAuthClient): Promise<void> {
  if (!isAdmin.value || clientBusy.value) return
  clientBusy.value = client.id
  try {
    await updateOAuthClient(client.id, { enabled: !client.enabled })
    pushToast(`客户端已${client.enabled ? '停用' : '启用'}`, 'success')
    await loadClients()
  } catch (err) {
    pushToast(apiErrorMessage(err), 'error')
  } finally {
    clientBusy.value = ''
  }
}

async function rotateOAuthSecret(client: OAuthClient): Promise<void> {
  if (!isAdmin.value || clientBusy.value) return
  clientBusy.value = client.id
  try {
    const resp = await rotateOAuthClientSecret(client.id)
    oauthSecretBanner.value = { clientId: resp.client_id, clientSecret: resp.client_secret, label: client.name }
    pushToast(`已轮换密钥并撤销 ${resp.revoked_tokens ?? 0} 个旧令牌`, 'success')
    await loadClients()
  } catch (err) {
    pushToast(apiErrorMessage(err), 'error')
  } finally {
    clientBusy.value = ''
  }
}

async function revokeTokens(client: OAuthClient): Promise<void> {
  if (!isAdmin.value || clientBusy.value) return
  clientBusy.value = client.id
  try {
    const resp = await revokeOAuthClientTokens(client.id)
    pushToast(`已撤销 ${resp.revoked} 个访问令牌`, 'success')
  } catch (err) {
    pushToast(apiErrorMessage(err), 'error')
  } finally {
    clientBusy.value = ''
  }
}

async function removeClient(client: OAuthClient): Promise<void> {
  if (!isAdmin.value || clientBusy.value) return
  clientBusy.value = client.id
  try {
    await deleteOAuthClient(client.id)
    pushToast('OAuth2 客户端已删除（令牌一并失效）', 'success')
    await loadClients()
  } catch (err) {
    pushToast(apiErrorMessage(err), 'error')
  } finally {
    clientBusy.value = ''
  }
}

// ---------------- integration adapters ----------------
const adapters = ref<IntegrationAdapter[]>([])
const kinds = ref<{ value: string; label: string }[]>([])
const deliveries = ref<IntegrationDelivery[]>([])
const adaptersLoading = ref(false)
const adapterBusy = ref('')
const adapterSecretBanner = ref<{ adapterName: string; secret: string } | null>(null)
const deliveryEventFilter = ref('')

const showAdapterForm = ref(false)
const editingAdapterId = ref('')
const adapterForm = reactive({
  name: '', kind: 'fire', description: '', webhook_url: '', secret: '', enabled: true,
  event_types: [] as string[], severities: [] as string[],
  timeout_seconds: 5, max_attempts: 3, backoff_seconds: 1, signature_header: 'X-DTP-Signature',
})
const adapterError = ref('')
const adapterSaving = ref(false)

function kindLabel(kind: string): string {
  return kinds.value.find((item) => item.value === kind)?.label ?? kind
}

async function loadAdapters(): Promise<void> {
  adaptersLoading.value = true
  try {
    const resp = await fetchIntegrationAdapters()
    adapters.value = resp.items ?? []
    kinds.value = resp.kinds ?? []
  } catch (err) {
    pushToast(apiErrorMessage(err), 'error')
  } finally {
    adaptersLoading.value = false
  }
}

async function loadDeliveries(): Promise<void> {
  try {
    const resp = await fetchIntegrationDeliveries({ limit: 20, eventId: deliveryEventFilter.value || undefined })
    deliveries.value = resp.items ?? []
  } catch (err) {
    pushToast(apiErrorMessage(err), 'error')
  }
}

function openAdapterForm(adapter?: IntegrationAdapter): void {
  if (!isAdmin.value) return
  editingAdapterId.value = adapter?.id ?? ''
  Object.assign(adapterForm, {
    name: adapter?.name ?? '',
    kind: adapter?.kind ?? 'fire',
    description: adapter?.description ?? '',
    webhook_url: adapter?.webhook_url ?? '',
    secret: '',
    enabled: adapter ? adapter.enabled : true,
    event_types: adapter ? [...adapter.event_types] : [],
    severities: adapter ? [...adapter.severities] : [],
    timeout_seconds: adapter?.timeout_seconds ?? 5,
    max_attempts: adapter?.max_attempts ?? 3,
    backoff_seconds: adapter?.backoff_seconds ?? 1,
    signature_header: adapter?.signature_header ?? 'X-DTP-Signature',
  })
  adapterError.value = ''
  showAdapterForm.value = true
}

function toggleAdapterList(field: 'event_types' | 'severities', value: string): void {
  const current = adapterForm[field]
  adapterForm[field] = current.includes(value) ? current.filter((item) => item !== value) : [...current, value]
}

async function submitAdapter(): Promise<void> {
  if (adapterSaving.value) return
  if (!adapterForm.name.trim()) {
    adapterError.value = '请填写适配器名称'
    return
  }
  if (!adapterForm.webhook_url.trim()) {
    adapterError.value = '请填写 Webhook URL'
    return
  }
  adapterSaving.value = true
  adapterError.value = ''
  try {
    const payload: Record<string, unknown> = {
      name: adapterForm.name.trim(), kind: adapterForm.kind, description: adapterForm.description.trim(),
      webhook_url: adapterForm.webhook_url.trim(), enabled: adapterForm.enabled,
      event_types: [...adapterForm.event_types], severities: [...adapterForm.severities],
      timeout_seconds: Number(adapterForm.timeout_seconds), max_attempts: Number(adapterForm.max_attempts),
      backoff_seconds: Number(adapterForm.backoff_seconds), signature_header: adapterForm.signature_header.trim(),
    }
    if (adapterForm.secret.trim()) payload.secret = adapterForm.secret.trim()
    if (editingAdapterId.value) {
      await updateIntegrationAdapter(editingAdapterId.value, payload)
      pushToast('适配器已保存', 'success')
    } else {
      const resp = await createIntegrationAdapter(payload)
      if (resp.secret) adapterSecretBanner.value = { adapterName: resp.item.name, secret: resp.secret }
      pushToast('适配器已创建（签名密钥只显示一次）', 'success')
    }
    showAdapterForm.value = false
    await loadAdapters()
  } catch (err) {
    adapterError.value = apiErrorMessage(err)
  } finally {
    adapterSaving.value = false
  }
}

async function toggleAdapterEnabled(adapter: IntegrationAdapter): Promise<void> {
  if (!isAdmin.value || adapterBusy.value) return
  adapterBusy.value = adapter.id
  try {
    await updateIntegrationAdapter(adapter.id, { enabled: !adapter.enabled })
    pushToast(`适配器已${adapter.enabled ? '停用' : '启用'}`, 'success')
    await loadAdapters()
  } catch (err) {
    pushToast(apiErrorMessage(err), 'error')
  } finally {
    adapterBusy.value = ''
  }
}

async function rotateAdapterSecret(adapter: IntegrationAdapter): Promise<void> {
  if (!isAdmin.value || adapterBusy.value) return
  adapterBusy.value = adapter.id
  try {
    const resp = await rotateIntegrationSecret(adapter.id)
    adapterSecretBanner.value = { adapterName: adapter.name, secret: resp.secret }
    pushToast('签名密钥已轮换（只显示一次）', 'success')
    await loadAdapters()
  } catch (err) {
    pushToast(apiErrorMessage(err), 'error')
  } finally {
    adapterBusy.value = ''
  }
}

async function runAdapterTest(adapter: IntegrationAdapter): Promise<void> {
  if (!isAdmin.value || adapterBusy.value) return
  adapterBusy.value = adapter.id
  try {
    const resp = await testIntegrationAdapter(adapter.id)
    const d = resp.delivery
    pushToast(
      `测试投递：${d.status === 'success' ? '成功' : '失败'}（${d.attempts} 次尝试${d.http_status ? `，HTTP ${d.http_status}` : ''}）`,
      d.status === 'success' ? 'success' : 'warning',
    )
    await loadAdapters()
    await loadDeliveries()
  } catch (err) {
    pushToast(apiErrorMessage(err), 'error')
  } finally {
    adapterBusy.value = ''
  }
}

async function removeAdapter(adapter: IntegrationAdapter): Promise<void> {
  if (!isAdmin.value || adapterBusy.value) return
  adapterBusy.value = adapter.id
  try {
    await deleteIntegrationAdapter(adapter.id)
    pushToast('适配器已删除（历史投递保留）', 'success')
    await loadAdapters()
    await loadDeliveries()
  } catch (err) {
    pushToast(apiErrorMessage(err), 'error')
  } finally {
    adapterBusy.value = ''
  }
}

function eventTypeLabel(value: string): string {
  return EVENT_TYPE_LABELS[value as EventType] ?? value
}

function severityLabel(value: string): string {
  return SEVERITY_LABELS[value as Severity] ?? value
}

function deliveryStatusLabel(status: string): string {
  return status === 'success' ? '成功' : '失败'
}

onMounted(() => {
  void loadClients()
  void loadAdapters()
  void loadDeliveries()
})
</script>

<template>
  <section class="thirdparty-panel">
    <header class="wall-head">
      <div>
        <h2>第三方集成</h2>
        <p class="wall-sub">OAuth2 client_credentials 开放 API · 消防/门禁/广播/EAM/MES Webhook 适配器（HMAC 签名 / 重试 / 投递审计）</p>
      </div>
    </header>

    <!-- secret banners -->
    <div v-if="oauthSecretBanner" class="tp-secret-banner">
      <strong>OAuth2 客户端「{{ oauthSecretBanner.label }}」凭据（仅显示一次，请立即保存）</strong>
      <p class="mono">client_id: {{ oauthSecretBanner.clientId }}</p>
      <p class="mono">client_secret: {{ oauthSecretBanner.clientSecret }}</p>
      <p class="wall-hint">令牌端点：<span class="mono">POST /oauth/token</span>（grant_type=client_credentials，form 或 Basic 认证）。</p>
      <button class="ghost-btn" @click="oauthSecretBanner = null">我已保存，关闭</button>
    </div>
    <div v-if="adapterSecretBanner" class="tp-secret-banner">
      <strong>适配器「{{ adapterSecretBanner.adapterName }}」签名密钥（仅显示一次）</strong>
      <p class="mono">secret: {{ adapterSecretBanner.secret }}</p>
      <p class="wall-hint">签名：<span class="mono">X-DTP-Signature: sha256=hex(HMAC_SHA256(secret, timestamp + "." + raw_body))</span>，时间戳在 <span class="mono">X-DTP-Timestamp</span>。</p>
      <button class="ghost-btn" @click="adapterSecretBanner = null">我已保存，关闭</button>
    </div>

    <!-- OAuth2 clients -->
    <details class="wall-config" open>
      <summary>OAuth2 客户端（{{ clients.length }}）· 开放 API：/api/open/v1</summary>
      <p class="wall-hint">
        第三方系统以 <span class="mono">POST /oauth/token</span>（client_credentials）换取 Bearer 访问令牌（默认 3600s），再调用
        <span class="mono">/api/open/v1/events</span>、<span class="mono">/api/open/v1/cameras</span>、
        <span class="mono">/api/open/v1/stats/summary</span>、<span class="mono">POST /api/open/v1/detections</span>；
        scope 控制可访问接口（events:read / cameras:read / stats:read / ingest:write）。
      </p>
      <div class="ops-actions">
        <button class="primary-btn" :disabled="!isAdmin" @click="openClientForm">新建客户端</button>
        <span v-if="!isAdmin" class="wall-pageinfo">仅管理员可创建/轮换/删除 OAuth2 客户端</span>
      </div>
      <p v-if="clientsLoading" class="wall-hint">加载中…</p>
      <p v-else-if="clients.length === 0" class="wall-hint">暂无 OAuth2 客户端。</p>
      <div v-else class="tp-list">
        <div v-for="client in clients" :key="client.id" class="tp-card">
          <div class="tp-card-head">
            <strong>{{ client.name }}</strong>
            <span class="ops-badge" :class="client.enabled ? 'good' : 'muted'">{{ client.enabled ? '已启用' : '已停用' }}</span>
            <span class="wall-pageinfo mono">{{ client.client_id }}</span>
            <span v-if="client.secret_prefix" class="wall-pageinfo">secret {{ client.secret_prefix }}</span>
          </div>
          <p v-if="client.description" class="wall-hint">{{ client.description }}</p>
          <div class="tp-chips">
            <span v-for="scope in client.scopes" :key="scope" class="tp-chip">{{ scope }}</span>
          </div>
          <p class="wall-hint">
            创建 {{ formatDateTime(client.created_at) }} · 最近换令牌 {{ client.last_used_at ? formatDateTime(client.last_used_at) : '—' }}
            <template v-if="client.created_by"> · {{ client.created_by }}</template>
          </p>
          <div v-if="isAdmin" class="ops-q-actions">
            <button class="tiny-btn" :disabled="clientBusy === client.id" @click="toggleClientEnabled(client)">{{ client.enabled ? '停用' : '启用' }}</button>
            <button class="tiny-btn" :disabled="clientBusy === client.id" @click="rotateOAuthSecret(client)">轮换密钥</button>
            <button class="tiny-btn" :disabled="clientBusy === client.id" @click="revokeTokens(client)">撤销令牌</button>
            <button class="tiny-btn" :disabled="clientBusy === client.id" @click="removeClient(client)">删除</button>
          </div>
        </div>
      </div>
    </details>

    <!-- integration adapters -->
    <details class="wall-config" open>
      <summary>集成适配器（{{ adapters.length }}）· 出站 Webhook · HMAC 签名 · 重试 · 投递审计</summary>
      <p class="wall-hint">
        新事件入库时按「类型/等级」过滤后自动 POST 到适配器 Webhook；请求带
        <span class="mono">X-DTP-Delivery-ID / X-DTP-Adapter / X-DTP-Event-ID / X-DTP-Timestamp / X-DTP-Signature</span>；
        失败按 <span class="mono">max_attempts</span> 与 <span class="mono">backoff_seconds</span> 重试，结果写入投递记录；
        「测试投递」会用最新事件（或指定事件）同步投递一次（忽略过滤条件）。
      </p>
      <div class="ops-actions">
        <button class="primary-btn" :disabled="!isAdmin" @click="openAdapterForm()">新建适配器</button>
        <span v-if="!isAdmin" class="wall-pageinfo">仅管理员可创建/编辑/测试/轮换适配器</span>
      </div>
      <p v-if="adaptersLoading" class="wall-hint">加载中…</p>
      <p v-else-if="adapters.length === 0" class="wall-hint">暂无集成适配器。</p>
      <div v-else class="tp-list">
        <div v-for="adapter in adapters" :key="adapter.id" class="tp-card">
          <div class="tp-card-head">
            <strong>{{ adapter.name }}</strong>
            <span class="ops-badge muted">{{ kindLabel(adapter.kind) }}</span>
            <span class="ops-badge" :class="adapter.enabled ? 'good' : 'muted'">{{ adapter.enabled ? '已启用' : '已停用' }}</span>
            <span v-if="adapter.secret_hint" class="wall-pageinfo">密钥 {{ adapter.secret_hint }}</span>
          </div>
          <p class="wall-hint mono">{{ adapter.webhook_url }}</p>
          <p class="wall-hint">
            过滤：
            <template v-if="adapter.event_types.length">类型 {{ adapter.event_types.map(eventTypeLabel).join('/') }}</template>
            <template v-else>任意类型</template>
            ·
            <template v-if="adapter.severities.length">等级 {{ adapter.severities.map(severityLabel).join('/') }}</template>
            <template v-else>任意等级</template>
            · 超时 {{ adapter.timeout_seconds }}s · 最多 {{ adapter.max_attempts }} 次 · 退避 {{ adapter.backoff_seconds }}s · 签名头 {{ adapter.signature_header }}
          </p>
          <p v-if="adapter.last_status" class="wall-hint">
            最近投递 {{ adapter.last_delivery_at ? formatDateTime(adapter.last_delivery_at) : '—' }} ·
            <span :class="adapter.last_status === 'success' ? 'gov-ok' : 'gov-fp'">{{ adapter.last_status === 'success' ? '成功' : '失败' }}</span>
            <template v-if="adapter.last_error"> · {{ adapter.last_error }}</template>
          </p>
          <div v-if="isAdmin" class="ops-q-actions">
            <button class="tiny-btn" :disabled="adapterBusy === adapter.id" @click="runAdapterTest(adapter)">{{ adapterBusy === adapter.id ? '投递中…' : '测试投递' }}</button>
            <button class="tiny-btn" @click="openAdapterForm(adapter)">编辑</button>
            <button class="tiny-btn" :disabled="adapterBusy === adapter.id" @click="toggleAdapterEnabled(adapter)">{{ adapter.enabled ? '停用' : '启用' }}</button>
            <button class="tiny-btn" :disabled="adapterBusy === adapter.id" @click="rotateAdapterSecret(adapter)">轮换密钥</button>
            <button class="tiny-btn" :disabled="adapterBusy === adapter.id" @click="removeAdapter(adapter)">删除</button>
          </div>
        </div>
      </div>
    </details>

    <!-- deliveries -->
    <details class="wall-config" open>
      <summary>投递记录（最近 {{ deliveries.length }} 条）</summary>
      <div class="ops-actions">
        <input v-model="deliveryEventFilter" class="tp-filter" type="text" placeholder="按事件 ID 过滤…" @keyup.enter="loadDeliveries" />
        <button class="ghost-btn" @click="loadDeliveries">查询</button>
        <button v-if="deliveryEventFilter" class="ghost-btn" @click="deliveryEventFilter = ''; loadDeliveries()">清除</button>
      </div>
      <p v-if="deliveries.length === 0" class="wall-hint">暂无投递。新事件入库或点击「测试投递」后会出现在这里。</p>
      <div v-else class="tp-list">
        <div v-for="delivery in deliveries" :key="delivery.id" class="tp-delivery">
          <div class="tp-card-head">
            <span class="ops-badge" :class="delivery.status === 'success' ? 'good' : 'bad'">{{ deliveryStatusLabel(delivery.status) }}</span>
            <strong>{{ delivery.adapter_name || delivery.adapter_id }}</strong>
            <span class="wall-pageinfo">{{ delivery.triggered_by === 'auto' ? '自动' : '手动测试' }} · {{ formatDateTime(delivery.created_at) }}</span>
          </div>
          <p class="wall-hint">
            事件 <span class="mono">{{ delivery.event_id }}</span>
            <template v-if="delivery.event_type"> · {{ eventTypeLabel(delivery.event_type) }}</template>
            <template v-if="delivery.camera_code"> · {{ delivery.camera_code }}</template>
            · 尝试 {{ delivery.attempts }} 次
            <template v-if="delivery.http_status"> · HTTP {{ delivery.http_status }}</template>
            · {{ delivery.duration_ms }}ms
            <template v-if="delivery.triggered_by === 'auto'"> · 自动</template>
          </p>
          <p v-if="delivery.error" class="form-error">{{ delivery.error }}</p>
          <p v-if="delivery.response_snippet" class="wall-hint mono">响应：{{ delivery.response_snippet.slice(0, 160) }}</p>
        </div>
      </div>
    </details>

    <!-- client form -->
    <div v-if="showClientForm" class="pb-editor-backdrop" @click.self="showClientForm = false">
      <section class="pb-editor-card ops-modal" role="dialog" aria-label="新建 OAuth2 客户端">
        <header class="modal-head">
          <h2>新建 OAuth2 客户端</h2>
          <button class="ghost-btn" @click="showClientForm = false">关闭</button>
        </header>
        <div class="pb-editor-body">
          <div class="rules-grid">
            <label><span>名称（必填）</span><input v-model="clientForm.name" type="text" maxlength="80" placeholder="如：EAM 工单系统" /></label>
            <label><span>描述（可选）</span><input v-model="clientForm.description" type="text" maxlength="300" /></label>
          </div>
          <label class="pb-check"><input v-model="clientForm.enabled" type="checkbox" /> 启用</label>
          <h3>Scopes（访问范围）</h3>
          <div class="rules-classes">
            <label v-for="scope in scopesCatalog" :key="scope.value" class="rules-class">
              <input type="checkbox" :checked="clientForm.scopes.includes(scope.value)" @change="toggleClientScope(scope.value)" />
              <span>{{ scope.value }} — {{ scope.label }}</span>
            </label>
          </div>
          <p class="wall-hint">创建后 client_id 与 client_secret 只显示一次；secret 仅保存 SHA-256 哈希。</p>
          <p v-if="clientError" class="form-error">{{ clientError }}</p>
          <div class="modal-buttons">
            <button class="primary-btn" :disabled="clientSaving" @click="submitClient">{{ clientSaving ? '创建中…' : '创建客户端' }}</button>
            <button class="ghost-btn" @click="showClientForm = false">取消</button>
          </div>
        </div>
      </section>
    </div>

    <!-- adapter form -->
    <div v-if="showAdapterForm" class="pb-editor-backdrop" @click.self="showAdapterForm = false">
      <section class="pb-editor-card ops-modal" role="dialog" aria-label="集成适配器">
        <header class="modal-head">
          <h2>{{ editingAdapterId ? '编辑集成适配器' : '新建集成适配器' }}</h2>
          <button class="ghost-btn" @click="showAdapterForm = false">关闭</button>
        </header>
        <div class="pb-editor-body">
          <div class="rules-grid">
            <label><span>名称（必填）</span><input v-model="adapterForm.name" type="text" maxlength="80" placeholder="如：消防主机联动" /></label>
            <label><span>对接系统类型</span>
              <select v-model="adapterForm.kind" aria-label="适配器类型">
                <option v-for="item in kinds" :key="item.value" :value="item.value">{{ item.label }}（{{ item.value }}）</option>
              </select>
            </label>
            <label style="grid-column: 1 / -1"><span>Webhook URL（必填，http/https）</span><input v-model="adapterForm.webhook_url" type="text" placeholder="http://127.0.0.1:9000/fire" /></label>
            <label style="grid-column: 1 / -1"><span>描述（可选）</span><input v-model="adapterForm.description" type="text" maxlength="300" /></label>
            <label style="grid-column: 1 / -1">
              <span>签名密钥（{{ editingAdapterId ? '留空保持不变；轮换密钥请用卡片按钮' : '留空自动生成；8–200 字符' }}）</span>
              <input v-model="adapterForm.secret" type="text" placeholder="留空自动生成" autocomplete="off" />
            </label>
            <label><span>请求超时（秒，1–30）</span><input v-model.number="adapterForm.timeout_seconds" type="number" min="1" max="30" /></label>
            <label><span>最多尝试次数（1–5）</span><input v-model.number="adapterForm.max_attempts" type="number" min="1" max="5" /></label>
            <label><span>重试退避（秒，0–60）</span><input v-model.number="adapterForm.backoff_seconds" type="number" min="0" max="60" /></label>
            <label><span>签名请求头</span><input v-model="adapterForm.signature_header" type="text" placeholder="X-DTP-Signature" /></label>
          </div>
          <label class="pb-check"><input v-model="adapterForm.enabled" type="checkbox" /> 启用（事件入库时自动投递）</label>
          <h3>触发 — 事件类型（不选 = 任意）</h3>
          <div class="rules-classes">
            <label v-for="type in EVENT_TYPE_ORDER" :key="type" class="rules-class">
              <input type="checkbox" :checked="adapterForm.event_types.includes(type)" @change="toggleAdapterList('event_types', type)" />
              <span>{{ eventTypeLabel(type) }}</span>
            </label>
          </div>
          <h3>触发 — 等级（不选 = 任意）</h3>
          <div class="rules-classes">
            <label v-for="sev in SEVERITY_ORDER" :key="sev" class="rules-class">
              <input type="checkbox" :checked="adapterForm.severities.includes(sev)" @change="toggleAdapterList('severities', sev)" />
              <span>{{ severityLabel(sev) }}</span>
            </label>
          </div>
          <p class="wall-hint">签名：X-DTP-Signature = sha256=hex(HMAC_SHA256(secret, X-DTP-Timestamp + "." + 原始请求体))；同时带 X-DTP-Delivery-ID / X-DTP-Adapter / X-DTP-Event-ID。</p>
          <p v-if="adapterError" class="form-error">{{ adapterError }}</p>
          <div class="modal-buttons">
            <button class="primary-btn" :disabled="adapterSaving" @click="submitAdapter">{{ adapterSaving ? '保存中…' : '保存适配器' }}</button>
            <button class="ghost-btn" @click="showAdapterForm = false">取消</button>
          </div>
        </div>
      </section>
    </div>
  </section>
</template>
