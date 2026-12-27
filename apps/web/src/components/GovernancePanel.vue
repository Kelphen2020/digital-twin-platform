<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import { apiErrorMessage, applyRulesAdvice, fetchFeedbackList, fetchFeedbackStats, fetchRulesAdvice } from '../api'
import { EVENT_TYPE_LABELS, formatDateTime } from '../labels'
import { useAuthStore } from '../store/auth'
import { pushToast } from '../store/ui'
import type { EventFeedbackItem, FeedbackStatsResponse, ThresholdAdviceItem } from '../types'

const { can } = useAuthStore()
const canTune = computed(() => can('camera:rules'))

const days = ref(7)
const loading = ref(false)
const error = ref('')
const stats = ref<FeedbackStatsResponse | null>(null)
const advice = ref<ThresholdAdviceItem[]>([])
const feedback = ref<EventFeedbackItem[]>([])
const applyingId = ref('')

const changedAdvice = computed(() => advice.value.filter((item) => item.changed))
const TYPE_LABELS: Record<string, string> = { ...EVENT_TYPE_LABELS, other: '其他' }

function rateText(rate: number): string {
  return `${(rate * 100).toFixed(1)}%`
}

function eventTypeLabel(type: string): string {
  return TYPE_LABELS[type] ?? type
}

async function load(): Promise<void> {
  loading.value = true
  error.value = ''
  try {
    const [statsResp, adviceResp, feedbackResp] = await Promise.all([
      fetchFeedbackStats(days.value),
      fetchRulesAdvice(days.value),
      fetchFeedbackList({ limit: 20 }),
    ])
    stats.value = statsResp
    advice.value = adviceResp.items ?? []
    feedback.value = feedbackResp.items ?? []
  } catch (err) {
    error.value = apiErrorMessage(err)
  } finally {
    loading.value = false
  }
}

async function applyAdvice(item: ThresholdAdviceItem): Promise<void> {
  if (!canTune.value || applyingId.value) return
  applyingId.value = item.camera_id
  try {
    const result = await applyRulesAdvice(item.camera_id, days.value)
    if (result.applied) {
      pushToast(
        `${item.camera_code || item.camera_id} 阈值 ${item.current_threshold} → ${result.advice.recommended_threshold}`,
        'success',
      )
    } else {
      pushToast('当前没有可应用的阈值建议（样本不足或误报率在合理区间）', 'info')
    }
    await load()
  } catch (err) {
    pushToast(apiErrorMessage(err), 'error')
  } finally {
    applyingId.value = ''
  }
}

onMounted(() => void load())
</script>

<template>
  <section class="governance-panel">
    <header class="wall-head">
      <div>
        <h2>误报治理</h2>
        <p class="wall-sub">人工复核反馈 · 误报率统计 · 自适应阈值建议</p>
      </div>
      <button class="ghost-btn" :disabled="loading" @click="load">{{ loading ? '刷新中…' : '刷新' }}</button>
    </header>

    <div class="source-actions">
      <label class="wall-dwell">
        统计窗口
        <select v-model.number="days" :disabled="loading" @change="load">
          <option :value="1">近 1 天</option>
          <option :value="7">近 7 天</option>
          <option :value="14">近 14 天</option>
          <option :value="30">近 30 天</option>
        </select>
      </label>
      <span class="wall-pageinfo">误报率 = 误报 /（误报 + 确认有效）</span>
    </div>

    <p v-if="error" class="form-error">{{ error }}</p>

    <template v-if="stats">
      <div class="gov-tiles">
        <div class="gov-tile"><span>事件</span><strong>{{ stats.totals.events }}</strong></div>
        <div class="gov-tile"><span>误报</span><strong class="gov-fp">{{ stats.totals.false_positives }}</strong></div>
        <div class="gov-tile"><span>确认有效</span><strong class="gov-ok">{{ stats.totals.confirmed }}</strong></div>
        <div class="gov-tile"><span>复核样本</span><strong>{{ stats.totals.reviewed }}</strong></div>
        <div class="gov-tile"><span>误报率</span><strong>{{ rateText(stats.totals.false_positive_rate) }}</strong></div>
      </div>

      <details class="wall-config" open>
        <summary>按相机 / 类型统计（{{ stats.items.length }} 行）</summary>
        <p v-if="stats.items.length === 0" class="wall-hint">窗口内没有事件。</p>
        <table v-else class="gov-table">
          <thead>
            <tr><th>相机</th><th>类型</th><th class="num">事件</th><th class="num">误报</th><th class="num">有效</th><th class="num">误报率</th></tr>
          </thead>
          <tbody>
            <tr v-for="item in stats.items" :key="item.camera_id + item.event_type">
              <td>{{ item.camera_code || item.camera_id }}</td>
              <td>{{ eventTypeLabel(item.event_type) }}</td>
              <td class="num">{{ item.events }}</td>
              <td class="num gov-fp">{{ item.false_positives }}</td>
              <td class="num gov-ok">{{ item.confirmed }}</td>
              <td class="num">{{ rateText(item.false_positive_rate) }}</td>
            </tr>
          </tbody>
        </table>
        <p class="wall-hint">在事件详情中点击「标记误报 / 确认有效 / 转待复核」即可人工标注；标注将进入下一轮阈值建议。</p>
      </details>

      <details class="wall-config" open>
        <summary>自适应阈值建议（{{ changedAdvice.length }} 条可应用）</summary>
        <p v-if="advice.length === 0" class="wall-hint">暂无相机。</p>
        <div class="gov-advice">
          <div v-for="item in advice" :key="item.camera_id" class="gov-advice-row" :class="{ changed: item.changed }">
            <div class="gov-advice-head">
              <strong>{{ item.camera_code || item.camera_id }}</strong>
              <span class="wall-pageinfo">{{ item.camera_name }}</span>
              <span class="gov-badge" :class="{ ok: !item.changed }">{{ item.changed ? '建议调整' : '维持' }}</span>
              <span class="wall-pageinfo">
                阈值 {{ item.current_threshold }} → {{ item.recommended_threshold }}
              </span>
            </div>
            <p class="wall-hint">
              事件 {{ item.events }} · 误报 {{ item.false_positives }} · 有效 {{ item.confirmed }} · 复核 {{ item.reviewed }} ·
              误报率 {{ rateText(item.false_positive_rate) }}
            </p>
            <p class="wall-hint">{{ item.reason }}</p>
            <div v-if="item.changed" class="gov-advice-actions">
              <button
                class="primary-btn"
                :disabled="!canTune || applyingId !== ''"
                :title="canTune ? '' : '仅管理员可应用阈值建议'"
                @click="applyAdvice(item)"
              >
                {{ applyingId === item.camera_id ? '应用中…' : '应用建议阈值' }}
              </button>
              <span v-if="!canTune" class="wall-pageinfo">观察员/值班员只读，仅管理员可应用建议</span>
            </div>
          </div>
        </div>
        <p class="wall-hint">
          建议规则：复核样本 ≥5 才给建议；误报率 &gt;40% 上调 0.10、&gt;20% 上调 0.05；&lt;5% 且 ≥10 条复核时下调 0.05；
          阈值夹取在 0.35–0.90。每次应用都基于当前窗口重新计算（若误报率未下降，重复应用会继续上调至上限）。
        </p>
      </details>
    </template>

    <details class="wall-config" open>
      <summary>最近人工反馈（{{ feedback.length }}）</summary>
      <p v-if="feedback.length === 0" class="wall-hint">暂无反馈。在事件详情里标记误报或确认有效后会出现在这里。</p>
      <ul v-else class="gov-feedback-list">
        <li v-for="item in feedback" :key="item.id">
          <span>
            <span :class="item.verdict === 'false_positive' ? 'gov-fp' : 'gov-ok'">
              {{ item.verdict === 'false_positive' ? '误报' : '有效' }}
            </span>
            · {{ item.camera_code || item.camera_id }} · {{ eventTypeLabel(item.event_type) }}
            <template v-if="item.note"> · {{ item.note }}</template>
          </span>
          <span class="wall-pageinfo">{{ item.actor }} · {{ formatDateTime(item.created_at) }}</span>
        </li>
      </ul>
    </details>
  </section>
</template>
