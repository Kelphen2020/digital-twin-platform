<script setup lang="ts">
import { computed, onMounted, reactive, ref } from 'vue'
import {
  apiErrorMessage,
  createPlaybook,
  deletePlaybook,
  fetchPlaybooks,
  fetchPlaybookRuns,
  runPlaybook,
  updatePlaybook,
} from '../api'
import { EVENT_TYPE_LABELS, EVENT_TYPE_ORDER, SEVERITY_LABELS, SEVERITY_ORDER, formatDateTime } from '../labels'
import { useAuthStore } from '../store/auth'
import { useTwinStore } from '../store/twin'
import { pushToast } from '../store/ui'
import type { EventType, Playbook, PlaybookEdge, PlaybookNode, PlaybookPayload, PlaybookRun, Severity } from '../types'

const { state } = useTwinStore()
const { state: authState } = useAuthStore()
const isAdmin = computed(() => authState.user?.role === 'admin')

const playbooks = ref<Playbook[]>([])
const runs = ref<PlaybookRun[]>([])
const loading = ref(false)
const error = ref('')
const runPicks = reactive<Record<string, string>>({})
const runningId = ref('')
const deletingId = ref('')

const NODE_TYPES = [
  { value: 'notify', label: '通知（Webhook / 飞书）' },
  { value: 'webhook', label: '通用 Webhook（广播/门禁等）' },
  { value: 'order', label: '自动生成工单' },
  { value: 'replay', label: '调取事件回放窗口' },
]
const NODE_TYPE_LABELS: Record<string, string> = { notify: '通知', webhook: 'Webhook', order: '工单', replay: '回放' }
const RUN_STATUS_LABELS: Record<string, string> = { success: '成功', partial: '部分成功', failed: '失败' }
const RUN_STATUS_CLASS: Record<string, string> = { success: 'ok', partial: 'warn', failed: 'bad' }

interface EditableNode {
  id: string
  type: string
  config: Record<string, string>
  retries: number
  timeout_seconds: number
  continue_on_error: boolean
}
interface EditablePlaybook {
  id: string
  name: string
  description: string
  enabled: boolean
  eventTypes: string[]
  severities: string[]
  areaIds: string[]
  minConfidence: number
  nodes: EditableNode[]
  edges: PlaybookEdge[]
}
const editing = ref<EditablePlaybook | null>(null)
const saving = ref(false)
const editorError = ref('')
let nodeSeq = 0

function configToStrings(config?: Record<string, unknown>): Record<string, string> {
  const out: Record<string, string> = {}
  if (!config) return out
  for (const [key, value] of Object.entries(config)) {
    if (value !== null && value !== undefined && typeof value !== 'object') out[key] = String(value)
  }
  return out
}

function editPlaybook(pb: Playbook): void {
  editing.value = {
    id: pb.id,
    name: pb.name,
    description: pb.description ?? '',
    enabled: pb.enabled,
    eventTypes: [...(pb.trigger?.event_types ?? [])],
    severities: [...(pb.trigger?.severities ?? [])],
    areaIds: [...(pb.trigger?.area_ids ?? [])],
    minConfidence: pb.trigger?.min_confidence ?? 0,
    nodes: (pb.nodes ?? []).map((node) => ({
      id: node.id,
      type: node.type,
      config: configToStrings(node.config),
      retries: node.retries ?? 0,
      timeout_seconds: node.timeout_seconds ?? 0,
      continue_on_error: !!node.continue_on_error,
    })),
    edges: (pb.edges ?? []).map((edge) => ({ from: edge.from, to: edge.to })),
  }
  editorError.value = ''
  nodeSeq = editing.value.nodes.reduce((max, node) => Math.max(max, Number(node.id.replace(/^n/, '')) || 0), 0)
}

function addNodeObject(type: string): EditableNode {
  nodeSeq += 1
  return { id: `n${nodeSeq}`, type, config: {}, retries: 0, timeout_seconds: 0, continue_on_error: false }
}

function newPlaybook(): void {
  nodeSeq = 0
  editing.value = {
    id: '', name: '', description: '', enabled: true,
    eventTypes: [], severities: [], areaIds: [], minConfidence: 0,
    nodes: [addNodeObject('notify')], edges: [],
  }
  editorError.value = ''
}

function addNode(): void {
  if (editing.value) editing.value.nodes = [...editing.value.nodes, addNodeObject('notify')]
}

function removeNode(index: number): void {
  if (!editing.value) return
  const id = editing.value.nodes[index].id
  editing.value.nodes = editing.value.nodes.filter((_, i) => i !== index)
  editing.value.edges = editing.value.edges.filter((edge) => edge.from !== id && edge.to !== id)
}

function addEdge(): void {
  if (!editing.value || editing.value.nodes.length < 2) return
  editing.value.edges = [...editing.value.edges, { from: editing.value.nodes[0].id, to: editing.value.nodes[1].id }]
}

function removeEdge(index: number): void {
  if (!editing.value) return
  editing.value.edges = editing.value.edges.filter((_, i) => i !== index)
}

function toggleItem(list: string[], value: string): string[] {
  return list.includes(value) ? list.filter((item) => item !== value) : [...list, value]
}

function toggleEventType(type: EventType): void {
  if (editing.value) editing.value.eventTypes = toggleItem(editing.value.eventTypes, type)
}
function toggleSeverity(severity: Severity): void {
  if (editing.value) editing.value.severities = toggleItem(editing.value.severities, severity)
}
function toggleArea(areaId: string): void {
  if (editing.value) editing.value.areaIds = toggleItem(editing.value.areaIds, areaId)
}

function onNodeTypeChange(node: EditableNode): void {
  node.config = {}
}

function nodeSummary(pb: Playbook): string {
  return (pb.nodes ?? []).map((node) => `${node.id}:${NODE_TYPE_LABELS[node.type] ?? node.type}`).join(' → ')
}

function triggerSummary(pb: Playbook): string {
  const trigger = pb.trigger
  const parts: string[] = []
  if (trigger?.event_types?.length) {
    parts.push('类型 ' + trigger.event_types.map((type) => EVENT_TYPE_LABELS[type as EventType] ?? type).join('/'))
  } else {
    parts.push('任意类型')
  }
  if (trigger?.severities?.length) {
    parts.push('等级 ' + trigger.severities.map((sev) => SEVERITY_LABELS[sev as Severity] ?? sev).join('/'))
  }
  if (trigger?.area_ids?.length) {
    parts.push('区域 ' + trigger.area_ids.map((id) => state.areas.find((area) => area.id === id)?.name ?? id).join('/'))
  }
  if ((trigger?.min_confidence ?? 0) > 0) parts.push(`置信度 ≥ ${trigger.min_confidence}`)
  return parts.join(' · ')
}

async function load(): Promise<void> {
  loading.value = true
  error.value = ''
  try {
    const [pbResp, runResp] = await Promise.all([fetchPlaybooks(), fetchPlaybookRuns({ limit: 30 })])
    playbooks.value = pbResp.items ?? []
    runs.value = runResp.items ?? []
  } catch (err) {
    error.value = apiErrorMessage(err)
  } finally {
    loading.value = false
  }
}

async function savePlaybook(): Promise<void> {
  const ed = editing.value
  if (!ed) return
  if (!ed.name.trim()) {
    editorError.value = '请填写预案名称'
    return
  }
  if (ed.nodes.length === 0) {
    editorError.value = '至少需要一个动作节点'
    return
  }
  const payload: PlaybookPayload = {
    name: ed.name.trim(),
    description: ed.description.trim(),
    enabled: ed.enabled,
    trigger: {
      event_types: ed.eventTypes as EventType[],
      severities: ed.severities as Severity[],
      area_ids: [...ed.areaIds],
      min_confidence: ed.minConfidence || 0,
    },
    nodes: ed.nodes.map((node): PlaybookNode => {
      const config: Record<string, unknown> = {}
      for (const [key, value] of Object.entries(node.config)) {
        if (value === '' || value === undefined) continue
        if (key === 'before_seconds' || key === 'after_seconds') config[key] = Number(value) || 0
        else config[key] = value
      }
      return {
        id: node.id,
        type: node.type,
        config,
        retries: node.retries || 0,
        timeout_seconds: node.timeout_seconds || 0,
        continue_on_error: node.continue_on_error,
      }
    }),
    edges: ed.edges.map((edge) => ({ from: edge.from, to: edge.to })),
  }
  saving.value = true
  editorError.value = ''
  try {
    if (ed.id) await updatePlaybook(ed.id, payload)
    else await createPlaybook(payload)
    editing.value = null
    pushToast('联动预案已保存', 'success')
    await load()
  } catch (err) {
    editorError.value = apiErrorMessage(err)
  } finally {
    saving.value = false
  }
}

async function removePlaybook(pb: Playbook): Promise<void> {
  if (!isAdmin.value || deletingId.value) return
  deletingId.value = pb.id
  try {
    await deletePlaybook(pb.id)
    pushToast('预案已删除（历史运行记录保留）', 'success')
    await load()
  } catch (err) {
    pushToast(apiErrorMessage(err), 'error')
  } finally {
    deletingId.value = ''
  }
}

async function manualRun(pb: Playbook): Promise<void> {
  if (!isAdmin.value || runningId.value) return
  const eventId = runPicks[pb.id] ?? ''
  if (!eventId) {
    pushToast('请先选择要运行的事件', 'warning')
    return
  }
  runningId.value = pb.id
  try {
    const result = await runPlaybook(pb.id, eventId)
    pushToast(`预案已执行：${RUN_STATUS_LABELS[result.run.status] ?? result.run.status}`, result.run.status === 'success' ? 'success' : 'warning')
    await load()
  } catch (err) {
    pushToast(apiErrorMessage(err), 'error')
  } finally {
    runningId.value = ''
  }
}

function recentEvents(): { id: string; label: string }[] {
  return state.events.slice(0, 30).map((ev) => ({
    id: ev.id,
    label: `${ev.camera_code} · ${EVENT_TYPE_LABELS[ev.type] ?? ev.type} · ${formatDateTime(ev.occurred_at)}`,
  }))
}

onMounted(() => void load())
</script>

<template>
  <section class="playbook-panel">
    <header class="wall-head">
      <div>
        <h2>联动预案</h2>
        <p class="wall-sub">触发条件 → DAG 动作（通知 / Webhook / 工单 / 回放）· 自动执行 + 可手动运行</p>
      </div>
      <div class="source-actions">
        <button class="ghost-btn" :disabled="loading" @click="load">{{ loading ? '刷新中…' : '刷新' }}</button>
        <button v-if="isAdmin" class="primary-btn" @click="newPlaybook">新建预案</button>
      </div>
    </header>

    <p v-if="error" class="form-error">{{ error }}</p>
    <p v-if="!isAdmin" class="role-notice">仅管理员可创建/编辑/删除预案和手动运行；其他角色可查看列表与运行记录。</p>

    <p v-if="!loading && playbooks.length === 0" class="wall-hint">
      暂无联动预案。管理员点击「新建预案」：选择触发条件（事件类型/等级/区域/置信度），添加动作节点并用连线组成 DAG。
      事件入库后自动匹配并执行；也可在下方选事件后「手动运行」。
    </p>

    <div class="pb-list">
      <article v-for="pb in playbooks" :key="pb.id" class="pb-card" :class="{ disabled: !pb.enabled }">
        <div class="pb-card-head">
          <strong>{{ pb.name }}</strong>
          <span class="pb-badge" :class="{ on: pb.enabled }">{{ pb.enabled ? '已启用' : '已停用' }}</span>
        </div>
        <p class="wall-hint">{{ pb.description || '（无描述）' }}</p>
        <p class="wall-hint">触发：{{ triggerSummary(pb) }}</p>
        <p class="wall-hint mono">动作：{{ nodeSummary(pb) }} · {{ pb.edges?.length ?? 0 }} 条连线</p>
        <div class="pb-actions">
          <template v-if="isAdmin">
            <button class="ghost-btn" @click="editPlaybook(pb)">编辑</button>
            <button class="ghost-btn" :disabled="deletingId === pb.id" @click="removePlaybook(pb)">
              {{ deletingId === pb.id ? '删除中…' : '删除' }}
            </button>
            <select v-model="runPicks[pb.id]" class="pb-event-pick" aria-label="选择运行事件">
              <option value="">选择事件…</option>
              <option v-for="ev in recentEvents()" :key="ev.id" :value="ev.id">{{ ev.label }}</option>
            </select>
            <button class="ghost-btn" :disabled="runningId === pb.id || !runPicks[pb.id]" @click="manualRun(pb)">
              {{ runningId === pb.id ? '执行中…' : '手动运行' }}
            </button>
          </template>
        </div>
      </article>
    </div>

    <details class="wall-config" open>
      <summary>最近运行（{{ runs.length }}）</summary>
      <p v-if="runs.length === 0" class="wall-hint">暂无运行记录。事件触发或手动运行后会出现在这里。</p>
      <div class="pb-runs">
        <details v-for="run in runs" :key="run.id" class="pb-run">
          <summary>
            <span class="pb-run-status" :class="RUN_STATUS_CLASS[run.status] ?? ''">{{ RUN_STATUS_LABELS[run.status] ?? run.status }}</span>
            <strong>{{ run.playbook_name }}</strong>
            <span class="wall-pageinfo">{{ run.camera_code }} · {{ EVENT_TYPE_LABELS[run.event_type as EventType] ?? run.event_type }} · {{ formatDateTime(run.started_at) }}</span>
          </summary>
          <p class="wall-hint mono">run {{ run.id }} · event {{ run.event_id }}</p>
          <table class="gov-table">
            <thead><tr><th>节点</th><th>类型</th><th>状态</th><th class="num">尝试</th><th class="num">耗时</th><th>输出 / 错误</th></tr></thead>
            <tbody>
              <tr v-for="nodeRun in run.nodes" :key="nodeRun.node_id">
                <td class="mono">{{ nodeRun.node_id }}</td>
                <td>{{ NODE_TYPE_LABELS[nodeRun.type] ?? nodeRun.type }}</td>
                <td>
                  <span :class="nodeRun.status === 'success' ? 'gov-ok' : nodeRun.status === 'failed' ? 'gov-fp' : 'wall-pageinfo'">
                    {{ nodeRun.status === 'success' ? '成功' : nodeRun.status === 'failed' ? '失败' : nodeRun.status === 'skipped' ? '跳过' : nodeRun.status }}
                  </span>
                </td>
                <td class="num">{{ nodeRun.attempts }}</td>
                <td class="num">{{ nodeRun.duration_ms }}ms</td>
                <td class="pb-node-output">{{ nodeRun.error || nodeRun.output || '—' }}</td>
              </tr>
            </tbody>
          </table>
        </details>
      </div>
    </details>

    <div v-if="editing" class="pb-editor-backdrop" @click.self="editing = null">
      <section class="pb-editor-card" role="dialog" aria-label="联动预案编辑">
        <header class="modal-head">
          <h2>{{ editing.id ? '编辑预案' : '新建预案' }}</h2>
          <button class="ghost-btn" @click="editing = null">关闭</button>
        </header>
        <div class="pb-editor-body">
          <div class="rules-grid">
            <label>
              <span>预案名称</span>
              <input v-model="editing.name" type="text" maxlength="80" placeholder="如：人员入侵联动预案" />
            </label>
            <label>
              <span>描述（可选）</span>
              <input v-model="editing.description" type="text" maxlength="500" placeholder="用途说明" />
            </label>
          </div>
          <label class="pb-check"><input v-model="editing.enabled" type="checkbox" /> 启用（事件入库后自动匹配执行）</label>

          <h3>触发条件（留空 = 任意）</h3>
          <p class="wall-hint">事件类型：</p>
          <div class="rules-classes">
            <label v-for="type in EVENT_TYPE_ORDER" :key="type" class="rules-class">
              <input type="checkbox" :checked="editing.eventTypes.includes(type)" @change="toggleEventType(type)" />
              <span>{{ EVENT_TYPE_LABELS[type] }}</span>
            </label>
          </div>
          <p class="wall-hint">等级：</p>
          <div class="rules-classes">
            <label v-for="sev in SEVERITY_ORDER" :key="sev" class="rules-class">
              <input type="checkbox" :checked="editing.severities.includes(sev)" @change="toggleSeverity(sev)" />
              <span>{{ SEVERITY_LABELS[sev] }}</span>
            </label>
          </div>
          <p class="wall-hint">区域（相机所属区域）：</p>
          <div class="rules-classes">
            <label v-for="area in state.areas" :key="area.id" class="rules-class">
              <input type="checkbox" :checked="editing.areaIds.includes(area.id)" @change="toggleArea(area.id)" />
              <span>{{ area.name }}</span>
            </label>
            <span v-if="state.areas.length === 0" class="wall-pageinfo">（区域列表未加载）</span>
          </div>
          <label class="pb-min-confidence">
            最低置信度（0 = 不限）
            <input v-model.number="editing.minConfidence" type="number" min="0" max="1" step="0.05" />
          </label>

          <div class="pb-section-head">
            <h3>动作节点（{{ editing.nodes.length }}）</h3>
            <button class="tiny-btn" @click="addNode">添加节点</button>
          </div>
          <div v-for="(node, index) in editing.nodes" :key="node.id" class="pb-node-card">
            <div class="pb-node-head">
              <span class="mono">{{ node.id }}</span>
              <select v-model="node.type" @change="onNodeTypeChange(node)">
                <option v-for="option in NODE_TYPES" :key="option.value" :value="option.value">{{ option.label }}</option>
              </select>
              <label class="pb-check"><input v-model="node.continue_on_error" type="checkbox" /> 失败继续</label>
              <label class="pb-check">重试 <input v-model.number="node.retries" type="number" min="0" max="3" step="1" /></label>
              <label class="pb-check">超时 <input v-model.number="node.timeout_seconds" type="number" min="0" max="120" step="1" />s</label>
              <button class="ghost-btn" :disabled="editing.nodes.length <= 1" @click="removeNode(index)">删除</button>
            </div>
            <div class="pb-node-config">
              <template v-if="node.type === 'notify'">
                <label><span>Webhook URL（留空用系统通知设置）</span><input v-model="node.config.url" type="text" placeholder="http://127.0.0.1:9000/hook" /></label>
                <label><span>格式</span>
                  <select v-model="node.config.format"><option value="">默认（generic）</option><option value="generic">generic</option><option value="feishu">feishu</option></select>
                </label>
                <label><span>文本（可选）</span><input v-model="node.config.text" type="text" placeholder="自定义通知文本" /></label>
              </template>
              <template v-else-if="node.type === 'webhook'">
                <label><span>Webhook URL（必填）</span><input v-model="node.config.url" type="text" placeholder="http://127.0.0.1:9000/hook" /></label>
                <label><span>备注（可选）</span><input v-model="node.config.note" type="text" placeholder="例如：联动广播" /></label>
              </template>
              <template v-else-if="node.type === 'order'">
                <label><span>标题（可选）</span><input v-model="node.config.title" type="text" placeholder="默认：联动处置 · 类型 相机" /></label>
                <label><span>优先级</span>
                  <select v-model="node.config.priority"><option value="">normal</option><option value="low">low</option><option value="normal">normal</option><option value="high">high</option><option value="urgent">urgent</option></select>
                </label>
                <label><span>负责人/组</span><input v-model="node.config.assignee" type="text" placeholder="自动预案" /></label>
                <label><span>备注</span><input v-model="node.config.note" type="text" placeholder="工单说明" /></label>
              </template>
              <template v-else-if="node.type === 'replay'">
                <label><span>告警前（秒）</span><input v-model="node.config.before_seconds" type="number" min="0" max="120" /></label>
                <label><span>告警后（秒）</span><input v-model="node.config.after_seconds" type="number" min="0" max="300" /></label>
              </template>
            </div>
          </div>

          <div class="pb-section-head">
            <h3>连线（DAG：from → to，to 在 from 完成后执行）</h3>
            <button class="tiny-btn" :disabled="editing.nodes.length < 2" @click="addEdge">添加连线</button>
          </div>
          <p v-if="editing.edges.length === 0" class="wall-hint">无连线：所有节点并行执行（同一层）。</p>
          <div v-else class="pb-edge-list">
            <div v-for="(edge, index) in editing.edges" :key="index" class="pb-edge-row">
              <select v-model="edge.from">
                <option v-for="node in editing.nodes" :key="node.id" :value="node.id">{{ node.id }} · {{ NODE_TYPE_LABELS[node.type] ?? node.type }}</option>
              </select>
              <span>→</span>
              <select v-model="edge.to">
                <option v-for="node in editing.nodes" :key="node.id" :value="node.id">{{ node.id }} · {{ NODE_TYPE_LABELS[node.type] ?? node.type }}</option>
              </select>
              <button class="ghost-btn" @click="removeEdge(index)">删除</button>
            </div>
          </div>

          <p v-if="editorError" class="form-error">{{ editorError }}</p>
          <div class="modal-buttons">
            <button class="primary-btn" :disabled="saving" @click="savePlaybook">{{ saving ? '保存中…' : '保存预案' }}</button>
            <button class="ghost-btn" @click="editing = null">取消</button>
          </div>
          <p class="wall-hint">
            动作说明：notify → 发送通知 Webhook（generic/飞书）；webhook → 通用 JSON（可接广播/门禁/上墙适配器）；
            order → 事件自动建工单（已有未关闭工单则复用）；replay → 解析告警前后 N 秒录像窗口并输出回放链接。
            失败且未勾选「失败继续」时，其下游节点会被跳过。
          </p>
        </div>
      </section>
    </div>
  </section>
</template>
