<script setup lang="ts">
import { computed, onMounted, reactive, ref } from 'vue'
import {
  apiErrorMessage,
  applySceneAsset,
  deleteSceneAsset,
  fetchSceneAssets,
  fetchSceneConfig,
  importSceneAsset,
} from '../api'
import { formatDateTime } from '../labels'
import { useAuthStore } from '../store/auth'
import { pushToast } from '../store/ui'
import type { SceneAsset, SceneConfigResponse } from '../types'

const { state: authState } = useAuthStore()
const isAdmin = computed(() => authState.user?.role === 'admin')

const assets = ref<SceneAsset[]>([])
const config = ref<SceneConfigResponse | null>(null)
const loading = ref(false)
const busy = ref('')
const error = ref('')
const fileInput = ref<HTMLInputElement | null>(null)

const form = reactive({
  file: null as File | null,
  name: '',
  kind: 'building',
  default_height: 12,
  layer_heights: '',
  apply: true,
})
const importing = ref(false)

const kinds = [
  { value: 'building', label: '建筑 building' },
  { value: 'site', label: '园区/场地 site' },
  { value: 'prop', label: '装置/道具 prop' },
  { value: 'floor', label: '楼层/厂房 floor' },
  { value: 'other', label: '其他 other' },
]

const appliedCount = computed(() => config.value?.applied_count ?? assets.value.filter((a) => a.applied).length)
const siteModelCount = computed(() => config.value?.site?.models?.length ?? 0)

function gltfUrl(asset: SceneAsset): string {
  const tenant = authState.tenantId || 'default'
  return `/api/scene/assets/${encodeURIComponent(asset.id)}/model.gltf?tenant=${encodeURIComponent(tenant)}`
}

function lodLevels(asset: SceneAsset): Array<Record<string, any>> {
  const levels = asset.lod_hints?.levels
  return Array.isArray(levels) ? (levels as Array<Record<string, any>>) : []
}

function instancingGroups(asset: SceneAsset): Array<Record<string, any>> {
  const groups = asset.instancing_hints?.groups
  return Array.isArray(groups) ? (groups as Array<Record<string, any>>) : []
}

function boundsText(asset: SceneAsset): string {
  const b = asset.bounds ?? {}
  const f = (value: unknown): string => (typeof value === 'number' ? value.toFixed(1) : '—')
  return `X ${f(b.min_x)}~${f(b.max_x)} · Y ${f(b.min_y)}~${f(b.max_y)} · Z ${f(b.min_z)}~${f(b.max_z)} m`
}

function formatLabel(value: string): string {
  return ({ geojson: 'GeoJSON', obj: 'OBJ', cad: 'DXF（简化 CAD）' } as Record<string, string>)[value] ?? value
}

async function load(): Promise<void> {
  loading.value = true
  error.value = ''
  try {
    const [list, cfg] = await Promise.all([fetchSceneAssets(), fetchSceneConfig()])
    assets.value = list.items ?? []
    config.value = cfg
  } catch (err) {
    error.value = apiErrorMessage(err)
  } finally {
    loading.value = false
  }
}

function onFileChange(event: Event): void {
  const input = event.target as HTMLInputElement
  const file = input.files?.[0] ?? null
  form.file = file
  if (file && !form.name.trim()) {
    form.name = file.name.replace(/\.[^.]+$/, '')
  }
}

async function submitImport(): Promise<void> {
  if (importing.value) return
  if (!isAdmin.value) return
  error.value = ''
  if (!form.file) {
    error.value = '请选择 .geojson / .obj / .dxf 文件'
    return
  }
  if (!form.name.trim()) {
    error.value = '请填写资产名称'
    return
  }
  let layerHeights: Record<string, number> | undefined
  if (form.layer_heights.trim()) {
    try {
      const parsed = JSON.parse(form.layer_heights)
      if (!parsed || typeof parsed !== 'object' || Array.isArray(parsed)) throw new Error('object expected')
      layerHeights = parsed as Record<string, number>
    } catch {
      error.value = '图层高度需为 JSON 对象，例如 {"BUILDING": 22, "SHED": 6}'
      return
    }
  }
  importing.value = true
  try {
    const data = new FormData()
    data.append('file', form.file)
    data.append('name', form.name.trim())
    data.append('kind', form.kind)
    data.append('default_height', String(Number(form.default_height) || 12))
    data.append('apply', form.apply ? 'true' : 'false')
    if (layerHeights) data.append('layer_heights', JSON.stringify(layerHeights))
    const resp = await importSceneAsset(data)
    pushToast(`已导入 ${resp.item.name}：${resp.item.object_count} 个对象 / ${resp.item.triangle_count} 三角形 → glTF ${(resp.item.gltf_size_bytes / 1024).toFixed(1)} KB`, 'success')
    form.file = null
    form.name = ''
    form.layer_heights = ''
    if (fileInput.value) fileInput.value.value = ''
    await load()
  } catch (err) {
    error.value = apiErrorMessage(err)
  } finally {
    importing.value = false
  }
}

async function toggleApplied(asset: SceneAsset): Promise<void> {
  if (!isAdmin.value || busy.value) return
  busy.value = asset.id
  try {
    await applySceneAsset(asset.id, { applied: !asset.applied })
    pushToast(asset.applied ? `已取消应用：${asset.name}` : `已应用到场景：${asset.name}（刷新页面后 3D 场景加载）`, 'success')
    await load()
  } catch (err) {
    error.value = apiErrorMessage(err)
  } finally {
    busy.value = ''
  }
}

async function removeAsset(asset: SceneAsset): Promise<void> {
  if (!isAdmin.value || busy.value) return
  busy.value = asset.id
  try {
    await deleteSceneAsset(asset.id)
    pushToast(`已删除资产：${asset.name}`, 'success')
    await load()
  } catch (err) {
    error.value = apiErrorMessage(err)
  } finally {
    busy.value = ''
  }
}

onMounted(() => { void load() })
</script>

<template>
  <section class="assets-panel">
    <header class="wall-head">
      <div>
        <h2>三维资产</h2>
        <p class="wall-sub">GeoJSON / OBJ / CAD(简化 DXF) 导入 → glTF 2.0 + LOD/实例化提示 → 场景配置（/api/site 自动加载已应用资产）</p>
      </div>
      <button class="ghost-btn" :disabled="loading" @click="load">{{ loading ? '刷新中…' : '刷新' }}</button>
    </header>

    <p v-if="error" class="form-error">{{ error }}</p>

    <details class="wall-config" open>
      <summary>导入资产（管理员）</summary>
      <div class="reports-form">
        <label class="reports-wide">
          <span>源文件（.geojson / .obj / .dxf，≤8 MiB）</span>
          <input ref="fileInput" type="file" accept=".geojson,.json,.obj,.dxf" aria-label="选择资产文件" :disabled="!isAdmin" @change="onFileChange" />
        </label>
        <label><span>资产名称</span><input v-model="form.name" type="text" maxlength="80" placeholder="如：园区楼宇 / 仓库模型" /></label>
        <label><span>类型 kind</span>
          <select v-model="form.kind">
            <option v-for="item in kinds" :key="item.value" :value="item.value">{{ item.label }}</option>
          </select>
        </label>
        <label><span>默认高度（米，GeoJSON/CAD 拉伸）</span><input v-model.number="form.default_height" type="number" min="1" max="500" /></label>
        <label><span>图层高度 JSON（CAD，可选，如 {"BUILDING":22,"SHED":6}）</span><input v-model="form.layer_heights" type="text" placeholder="例如 BUILDING=22, SHED=6" /></label>
        <label class="reports-check"><input v-model="form.apply" type="checkbox" /> 导入后立即应用到场景</label>
      </div>
      <p class="wall-hint">
        GeoJSON：Polygon/MultiPolygon（坐标在园区原点 ±1° 内按 WGS84 转 ENU，否则按本地米；按 properties.height / levels×3.2 / 默认高度拉伸）；
        OBJ：v + f（三角/四边/多边形扇形三角化，o/g 分组；坐标按 glTF/three 轴 x=东 y=上 z=南）；
        DXF：仅闭合 LWPOLYLINE/POLYLINE 拉伸为棱柱（按 layer_heights 或默认高度）。转换后生成 glTF 2.0（内嵌 buffer）与建议提示。
      </p>
      <div class="ops-actions">
        <button class="primary-btn" :disabled="!isAdmin || importing" @click="submitImport">{{ importing ? '转换中…' : '导入并生成 glTF' }}</button>
        <span v-if="!isAdmin" class="wall-pageinfo">仅管理员可导入/应用/删除资产</span>
      </div>
    </details>

    <details class="wall-config" open>
      <summary>场景配置（{{ siteModelCount }} 个模型 · 已应用 {{ appliedCount }} 个导入资产）</summary>
      <p class="wall-pageinfo">
        `/api/site` 的 models 已自动合并「已应用」资产（GLTFLoader 加载）；当前模型：
        <span class="mono">{{ (config?.site?.models || []).map((m) => m.name || m.id).join('、') || '—' }}</span>
      </p>
      <p class="wall-hint">
        已应用资产以 `gltf_url` 追加到场景配置；<strong>刷新页面</strong>后三维场景自动加载（失败不影响程序化建筑）。LOD 与实例化为建议提示，当前渲染器加载完整几何。
      </p>
      <div class="asset-conventions">
        <span v-for="(value, key) in (config?.conventions || {})" :key="key" class="asset-conv" :title="value">{{ key }}</span>
      </div>
    </details>

    <details class="wall-config" open>
      <summary>资产列表（{{ assets.length }}）</summary>
      <p v-if="loading && assets.length === 0" class="wall-hint">加载中…</p>
      <p v-else-if="assets.length === 0" class="wall-hint">暂无三维资产。可在上方导入 GeoJSON / OBJ / DXF 样例（见 docs/examples/assets/）。</p>
      <div v-else class="asset-list">
        <article v-for="asset in assets" :key="asset.id" class="asset-card" :data-asset-id="asset.id">
          <div class="asset-head">
            <strong>{{ asset.name }}</strong>
            <span class="asset-badge">{{ formatLabel(asset.source_format) }}</span>
            <span class="asset-badge muted">{{ asset.kind }}</span>
            <span class="asset-badge" :class="asset.applied ? 'good' : 'muted'">{{ asset.applied ? '已应用' : '未应用' }}</span>
            <span class="wall-pageinfo mono">{{ asset.id }}</span>
          </div>
          <p class="wall-pageinfo">
            {{ asset.object_count }} 对象 · {{ asset.triangle_count }} 三角形 · {{ asset.vertex_count }} 顶点 · 源 {{ (asset.size_bytes / 1024).toFixed(1) }} KB → glTF {{ (asset.gltf_size_bytes / 1024).toFixed(1) }} KB
            · {{ boundsText(asset) }}
          </p>
          <p class="wall-hint">
            LOD：
            <template v-if="lodLevels(asset).length">
              <span v-for="level in lodLevels(asset)" :key="String(level.level)" class="asset-loD">L{{ level.level }} ≤{{ level.max_distance_m }}m {{ level.detail }}</span>
            </template>
            <template v-else>—</template>
            · 实例化：{{ asset.instancing_hints?.recommended ? `建议（${instancingGroups(asset).map((g) => `${g.count}× ${g.signature}`).join('，')}）` : '不需要' }}
          </p>
          <p v-if="instancingGroups(asset).length" class="wall-hint">
            实例组：<span v-for="group in instancingGroups(asset)" :key="String(group.signature)" class="mono">{{ group.signature }} ({{ group.count }}) </span>
          </p>
          <p class="wall-hint">创建 {{ formatDateTime(asset.created_at) }} · {{ asset.created_by || '—' }} · 变换 x={{ asset.transform.x }} y={{ asset.transform.y }} z={{ asset.transform.z }} rot={{ asset.transform.rotation_y }}° scale={{ asset.transform.scale }}</p>
          <div class="ops-q-actions">
            <a class="tiny-btn asset-link" :href="gltfUrl(asset)" target="_blank" rel="noopener">查看 glTF</a>
            <button class="tiny-btn" :disabled="!isAdmin || busy === asset.id" @click="toggleApplied(asset)">{{ asset.applied ? '取消应用' : '应用到场景' }}</button>
            <button class="tiny-btn" :disabled="!isAdmin || busy === asset.id" @click="removeAsset(asset)">删除</button>
          </div>
        </article>
      </div>
    </details>

    <p class="wall-hint">
      标定误差验证见 `docs/CALIBRATION_REPORT.md`（脚本 `scripts/calibration_validate.py` + 共享用例 `docs/examples/calibration_cases.json` + Go 回归 `internal/calib`）。
    </p>
  </section>
</template>
