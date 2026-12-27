<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import AuditPanel from './components/AuditPanel.vue'
import BusPanel from './components/BusPanel.vue'
import TenantPanel from './components/TenantPanel.vue'
import OverviewPanel from './components/OverviewPanel.vue'
import UserPanel from './components/UserPanel.vue'
import CameraDetail from './components/CameraDetail.vue'
import DutyPanel from './components/DutyPanel.vue'
import EventDetail from './components/EventDetail.vue'
import EventFeed from './components/EventFeed.vue'
import LoginView from './components/LoginView.vue'
import OfflineBanner from './components/OfflineBanner.vue'
import OrdersPanel from './components/OrdersPanel.vue'
import PatrolPanel from './components/PatrolPanel.vue'
import SettingsPanel from './components/SettingsPanel.vue'
import GovernancePanel from './components/GovernancePanel.vue'
import IntegrationPanel from './components/IntegrationPanel.vue'
import PlaybooksPanel from './components/PlaybooksPanel.vue'
import SearchPanel from './components/SearchPanel.vue'
import OpsPanel from './components/OpsPanel.vue'
import ReportsPanel from './components/ReportsPanel.vue'
import ThirdPartyPanel from './components/ThirdPartyPanel.vue'
import CompliancePanel from './components/CompliancePanel.vue'
import SceneAssetsPanel from './components/SceneAssetsPanel.vue'
import MobileVideoPanel from './components/MobileVideoPanel.vue'
import WatermarkOverlay from './components/WatermarkOverlay.vue'
import StatsPanel from './components/StatsPanel.vue'
import VideoWallPanel from './components/VideoWallPanel.vue'
import ToastHost from './components/ToastHost.vue'
import TopBar from './components/TopBar.vue'
import { formatArea } from './labels'
import { createScreenTrace } from './api'
import { pushToast } from './store/ui'
import { watermarkState } from './store/watermark'
import type { SidebarTab } from './types'
import TwinScene from './scene/TwinScene.vue'
import { useAdminStore } from './store/admin'
import { useAuthStore } from './store/auth'
import { useDutyStore } from './store/duty'
import { usePatrolStore } from './store/patrol'
import { useTenantStore } from './store/tenant'
import { useTwinStore } from './store/twin'

const { state: authState, isAuthenticated, restoreSession, logout } = useAuthStore()
const { state, start, stop, reset, selectCamera, selectEvent, setFps, setSidebarTab } = useTwinStore()
const admin = useAdminStore()
const duty = useDutyStore()
const patrol = usePatrolStore()
const tenantStore = useTenantStore()

// ---- P12：测距 / 框选 / 巡检面板 ----
const measureMode = ref(false)
const patrolOpen = ref(false)
const boxSelectedCameraIds = ref<string[]>([])
const patrolRoute = computed(() => patrol.selectedRoute.value)
const patrolPendingCount = computed(() => patrol.pendingCount.value)

function toggleMeasureMode(): void {
  measureMode.value = !measureMode.value
}

function handleBoxSelect(cameraIds: string[]): void {
  boxSelectedCameraIds.value = cameraIds
}

const isAdmin = computed(() => authState.user?.role === 'admin')
/** P29：租户管理员可管理本租户用户/查看审计，但不能管理租户本体。 */
const canManageUsers = computed(
  () => authState.user?.role === 'admin' || authState.user?.role === 'tenant_admin',
)
const canReadAudit = computed(
  () => authState.user?.role === 'admin' || authState.user?.role === 'tenant_admin',
)

const openOrders = computed(
  () => state.orders.filter((order) => order.status !== 'done' && order.status !== 'cancelled').length,
)

// ---- P66：移动端导航（底部导航 + 底部抽屉菜单） ----
const mobileMenuOpen = ref(false)
const mobileTracing = ref(false)
const mobileMenuActive = computed(() => !['stats', 'events', 'mobilevideo'].includes(state.sidebarTab))
const mobileTabs = computed<{ value: SidebarTab; label: string; badge?: number }[]>(() => {
  const tabs: { value: SidebarTab; label: string; badge?: number }[] = [
    { value: 'stats', label: '概览统计' },
    { value: 'events', label: '事件流' },
    { value: 'mobilevideo', label: '视频预览' },
    { value: 'wall', label: '视频巡逻' },
    { value: 'search', label: '目标检索' },
    { value: 'assets', label: '三维资产' },
    { value: 'governance', label: '误报治理' },
    { value: 'playbooks', label: '联动预案' },
    { value: 'ops', label: '设备运维' },
    { value: 'reports', label: '统计报表' },
    { value: 'orders', label: '工单', badge: openOrders.value || undefined },
    { value: 'duty', label: '值班' },
    { value: 'integrations', label: '视频接入' },
    { value: 'thirdparty', label: '第三方集成' },
    { value: 'compliance', label: '安全合规' },
  ]
  if (isAdmin.value) {
    tabs.push({ value: 'overview', label: '运行概览' }, { value: 'settings', label: '系统设置' },
      { value: 'bus', label: '事件总线' }, { value: 'tenant', label: '租户管理' })
  }
  if (canReadAudit.value) tabs.push({ value: 'audit', label: '审计日志' })
  if (canManageUsers.value) tabs.push({ value: 'users', label: '用户管理' })
  return tabs
})

function goMobileTab(tab: SidebarTab): void {
  mobileMenuOpen.value = false
  if (state.selectedEventId) selectEvent(null)
  setSidebarTab(tab)
}

async function mobileScreenTrace(): Promise<void> {
  if (mobileTracing.value) return
  mobileTracing.value = true
  try {
    const resp = await createScreenTrace({ path: location.pathname, note: '移动端截屏留痕' })
    watermarkState.trace = resp.item.code
    watermarkState.traceText = resp.watermark
    pushToast(`截屏追溯码：${resp.item.code}（已写入审计）`, 'success')
    mobileMenuOpen.value = false
  } catch (err) {
    pushToast('截屏留痕失败，请稍后重试', 'error')
    void err
  } finally {
    mobileTracing.value = false
  }
}

/** 非 admin 且负责区域非空时，后端只返回区域内数据 —— 侧栏显示提示 */
const areaHint = computed(() => {
  const user = authState.user
  if (!user || user.role === 'admin') return ''
  const areas = user.areas ?? []
  return areas.length > 0 ? areas.map(formatArea).join('、') : ''
})

onMounted(() => {
  void restoreSession()
})
onBeforeUnmount(() => {
  stop()
})

// 登录成功 → 启动数据/WS；登出/过期 → 停止并清空历史数据
watch(isAuthenticated, (authenticated) => {
  if (authenticated) {
    start()
    void patrol.loadExecutions()
  }
  else {
    reset()
    admin.reset()
    duty.reset()
    patrol.reset()
    tenantStore.reset()
    measureMode.value = false
    patrolOpen.value = false
    boxSelectedCameraIds.value = []
    mobileMenuOpen.value = false
  }
})
</script>

<template>
  <div v-if="authState.booting" class="boot-screen">
    <span class="spinner" />
    <span>正在验证登录状态…</span>
  </div>

  <LoginView v-else-if="!isAuthenticated" />

  <div v-else class="app-shell">
    <TopBar />

    <div class="app-body">
      <section class="viewport">
        <TwinScene
          :cameras="state.cameras"
          :events="state.events"
          :selected-camera-id="state.selectedCameraId"
          :selected-event-id="state.selectedEventId"
          :focus-request="state.focusRequest"
          :offline="!state.backendOnline"
          :tracks="state.tracks"
          :show-tracks="state.showTracks"
          :site="state.site"
          :areas="state.areas"
          :show-base-map="state.showBaseMap"
          :show-model-details="state.showModelDetails"
          :show-video-fusion="state.showVideoFusion"
          :measure-mode="measureMode"
          :patrol-route="patrolRoute"
          :patrol-playing="patrol.state.playing"
          :patrol-index="patrol.state.currentIndex"
          :patrol-pending-count="patrolPendingCount"
          @select-camera="selectCamera"
          @open-event="selectEvent"
          @fps="setFps"
          @toggle-measure="toggleMeasureMode"
          @open-patrol="patrolOpen = true"
          @box-select="handleBoxSelect"
        />
        <PatrolPanel
          v-if="patrolOpen"
          :box-selected-camera-ids="boxSelectedCameraIds"
          @close="patrolOpen = false"
        />
        <OfflineBanner />
        <EventDetail />
      </section>

      <aside class="sidebar">
        <p v-if="areaHint" class="area-scope-hint">
          <span class="area-scope-dot" />
          仅显示负责区域：{{ areaHint }}
        </p>
        <CameraDetail />
        <div class="sidebar-tabs" :class="{ 'admin-tabs': isAdmin }" role="tablist">
          <button
            class="sidebar-tab"
            :class="{ active: state.sidebarTab === 'events' }"
            role="tab"
            :aria-selected="state.sidebarTab === 'events'"
            @click="setSidebarTab('events')"
          >
            事件流
          </button>
          <button
            class="sidebar-tab"
            :class="{ active: state.sidebarTab === 'stats' }"
            role="tab"
            :aria-selected="state.sidebarTab === 'stats'"
            @click="setSidebarTab('stats')"
          >
            统计
          </button>
          <button
            class="sidebar-tab"
            :class="{ active: state.sidebarTab === 'wall' }"
            role="tab"
            :aria-selected="state.sidebarTab === 'wall'"
            @click="setSidebarTab('wall')"
          >
            巡逻
          </button>
          <button
            class="sidebar-tab"
            :class="{ active: state.sidebarTab === 'integrations' }"
            role="tab"
            :aria-selected="state.sidebarTab === 'integrations'"
            @click="setSidebarTab('integrations')"
          >
            接入
          </button>
          <button
            class="sidebar-tab"
            :class="{ active: state.sidebarTab === 'search' }"
            role="tab"
            :aria-selected="state.sidebarTab === 'search'"
            @click="setSidebarTab('search')"
          >
            检索
          </button>
          <button
            class="sidebar-tab"
            :class="{ active: state.sidebarTab === 'assets' }"
            role="tab"
            :aria-selected="state.sidebarTab === 'assets'"
            @click="setSidebarTab('assets')"
          >
            资产
          </button>
          <button
            class="sidebar-tab"
            :class="{ active: state.sidebarTab === 'ops' }"
            role="tab"
            :aria-selected="state.sidebarTab === 'ops'"
            @click="setSidebarTab('ops')"
          >
            运维
          </button>
          <button
            class="sidebar-tab"
            :class="{ active: state.sidebarTab === 'reports' }"
            role="tab"
            :aria-selected="state.sidebarTab === 'reports'"
            @click="setSidebarTab('reports')"
          >
            报表
          </button>
          <button
            class="sidebar-tab"
            :class="{ active: state.sidebarTab === 'thirdparty' }"
            role="tab"
            :aria-selected="state.sidebarTab === 'thirdparty'"
            @click="setSidebarTab('thirdparty')"
          >
            第三方
          </button>
          <button
            class="sidebar-tab"
            :class="{ active: state.sidebarTab === 'compliance' }"
            role="tab"
            :aria-selected="state.sidebarTab === 'compliance'"
            @click="setSidebarTab('compliance')"
          >
            合规
          </button>
          <button
            class="sidebar-tab"
            :class="{ active: state.sidebarTab === 'governance' }"
            role="tab"
            :aria-selected="state.sidebarTab === 'governance'"
            @click="setSidebarTab('governance')"
          >
            治理
          </button>
          <button
            class="sidebar-tab"
            :class="{ active: state.sidebarTab === 'playbooks' }"
            role="tab"
            :aria-selected="state.sidebarTab === 'playbooks'"
            @click="setSidebarTab('playbooks')"
          >
            预案
          </button>
          <button
            v-if="isAdmin"
            class="sidebar-tab"
            :class="{ active: state.sidebarTab === 'overview' }"
            role="tab"
            :aria-selected="state.sidebarTab === 'overview'"
            @click="setSidebarTab('overview')"
          >
            概览
          </button>
          <button
            class="sidebar-tab"
            :class="{ active: state.sidebarTab === 'orders' }"
            role="tab"
            :aria-selected="state.sidebarTab === 'orders'"
            @click="setSidebarTab('orders')"
          >
            工单
            <span v-if="openOrders > 0" class="tab-badge">{{ openOrders }}</span>
          </button>
          <button
            class="sidebar-tab"
            :class="{ active: state.sidebarTab === 'duty' }"
            role="tab"
            :aria-selected="state.sidebarTab === 'duty'"
            @click="setSidebarTab('duty')"
          >
            值班
          </button>
          <button
            v-if="isAdmin"
            class="sidebar-tab"
            :class="{ active: state.sidebarTab === 'settings' }"
            role="tab"
            :aria-selected="state.sidebarTab === 'settings'"
            @click="setSidebarTab('settings')"
          >
            设置
          </button>
          <button
            v-if="canReadAudit"
            class="sidebar-tab"
            :class="{ active: state.sidebarTab === 'audit' }"
            role="tab"
            :aria-selected="state.sidebarTab === 'audit'"
            @click="setSidebarTab('audit')"
          >
            审计
          </button>
          <button
            v-if="isAdmin"
            class="sidebar-tab"
            :class="{ active: state.sidebarTab === 'bus' }"
            role="tab"
            :aria-selected="state.sidebarTab === 'bus'"
            @click="setSidebarTab('bus')"
          >
            总线
          </button>
          <button
            v-if="canManageUsers"
            class="sidebar-tab"
            :class="{ active: state.sidebarTab === 'users' }"
            role="tab"
            :aria-selected="state.sidebarTab === 'users'"
            @click="setSidebarTab('users')"
          >
            用户
          </button>
          <button
            v-if="isAdmin"
            class="sidebar-tab"
            :class="{ active: state.sidebarTab === 'tenant' }"
            role="tab"
            :aria-selected="state.sidebarTab === 'tenant'"
            @click="setSidebarTab('tenant')"
          >
            租户
          </button>
        </div>
        <EventFeed v-if="state.sidebarTab === 'events'" />
        <StatsPanel v-else-if="state.sidebarTab === 'stats'" />
        <MobileVideoPanel v-else-if="state.sidebarTab === 'mobilevideo'" />
        <VideoWallPanel v-else-if="state.sidebarTab === 'wall'" />
        <IntegrationPanel v-else-if="state.sidebarTab === 'integrations'" />
        <SceneAssetsPanel v-else-if="state.sidebarTab === 'assets'" />
        <GovernancePanel v-else-if="state.sidebarTab === 'governance'" />
        <SearchPanel v-else-if="state.sidebarTab === 'search'" />
        <OpsPanel v-else-if="state.sidebarTab === 'ops'" />
        <ReportsPanel v-else-if="state.sidebarTab === 'reports'" />
        <ThirdPartyPanel v-else-if="state.sidebarTab === 'thirdparty'" />
        <CompliancePanel v-else-if="state.sidebarTab === 'compliance'" />
        <PlaybooksPanel v-else-if="state.sidebarTab === 'playbooks'" />
        <OverviewPanel v-else-if="state.sidebarTab === 'overview' && isAdmin" />
        <OrdersPanel v-else-if="state.sidebarTab === 'orders'" />
        <DutyPanel v-else-if="state.sidebarTab === 'duty'" />
        <SettingsPanel v-else-if="state.sidebarTab === 'settings' && isAdmin" />
        <AuditPanel v-else-if="state.sidebarTab === 'audit' && canReadAudit" />
        <BusPanel v-else-if="state.sidebarTab === 'bus' && isAdmin" />
        <UserPanel v-else-if="state.sidebarTab === 'users' && canManageUsers" />
        <TenantPanel v-else-if="state.sidebarTab === 'tenant' && isAdmin" />
        <EventFeed v-else />
        <!-- P66: on mobile the 3D viewport is hidden, so the event detail sheet is rendered here (full-screen on small screens). -->
        <div class="mobile-event-detail"><EventDetail /></div>
      </aside>
    </div>

    <!-- P66: mobile bottom navigation -->
    <nav class="mobile-bottom-nav" aria-label="移动端主导航">
      <button class="mobile-nav-btn" :class="{ active: state.sidebarTab === 'stats' }" @click="goMobileTab('stats')">
        <span class="mobile-nav-ico" aria-hidden="true">▦</span><span>概览</span>
      </button>
      <button class="mobile-nav-btn" :class="{ active: state.sidebarTab === 'events' }" @click="goMobileTab('events')">
        <span class="mobile-nav-ico" aria-hidden="true">◉</span><span>事件</span>
      </button>
      <button class="mobile-nav-btn" :class="{ active: state.sidebarTab === 'mobilevideo' }" @click="goMobileTab('mobilevideo')">
        <span class="mobile-nav-ico" aria-hidden="true">▶</span><span>视频</span>
      </button>
      <button class="mobile-nav-btn" :class="{ active: mobileMenuActive || mobileMenuOpen }" aria-haspopup="dialog" :aria-expanded="mobileMenuOpen" @click="mobileMenuOpen = true">
        <span class="mobile-nav-ico" aria-hidden="true">☰</span><span>菜单</span>
      </button>
    </nav>
  </div>

  <!-- P66: mobile navigation drawer (all tabs + quick actions) -->
  <div v-if="mobileMenuOpen" class="mobile-drawer-backdrop" @click.self="mobileMenuOpen = false">
    <aside class="mobile-drawer" role="dialog" aria-modal="true" aria-label="移动端导航菜单">
      <header class="mobile-drawer-head">
        <div>
          <strong>{{ authState.user?.display_name || authState.user?.username || '未登录' }}</strong>
          <span>{{ authState.tenantId || 'default' }} · {{ authState.user?.role }}</span>
        </div>
        <button class="ghost-btn" aria-label="关闭导航菜单" @click="mobileMenuOpen = false">关闭 ✕</button>
      </header>
      <p class="mobile-drawer-title">全部功能</p>
      <div class="mobile-drawer-grid">
        <button
          v-for="tab in mobileTabs"
          :key="tab.value"
          class="mobile-drawer-tab"
          :class="{ active: state.sidebarTab === tab.value }"
          @click="goMobileTab(tab.value)"
        >
          {{ tab.label }}<span v-if="tab.badge" class="tab-badge">{{ tab.badge }}</span>
        </button>
      </div>
      <div class="mobile-drawer-actions">
        <button class="ghost-btn" :disabled="mobileTracing" @click="mobileScreenTrace">{{ mobileTracing ? '留痕中…' : '截屏留痕' }}</button>
        <button class="ghost-btn" @click="logout">退出登录</button>
      </div>
    </aside>
  </div>

  <WatermarkOverlay />
  <ToastHost />
</template>
