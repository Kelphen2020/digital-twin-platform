/**
 * 与 docs/API.md + docs/API_P1.md + docs/API_P2.md 对齐的数据模型与 WS 消息类型。
 * 坐标统一为局部 ENU 米制：x 东、y 北、z 上；时间统一 RFC3339 UTC 字符串。
 */

export type CameraStatus = 'online' | 'offline' | 'degraded'

export type EventType = 'person' | 'vehicle' | 'intrusion' | 'smoke' | 'no_helmet' | 'other'

export type Severity = 'info' | 'warn' | 'critical'

export type EventStatus = 'new' | 'acked' | 'closed' | 'review' | 'false_positive'

/** 相机单应矩阵标定结果（P1，可空）。 */
export interface CameraCalibration {
  /** 3×3 单应矩阵：像素 → ENU。 */
  matrix: number[][]
  rmse: number
  max_residual?: number | null
  points_count: number
  solved_at?: string | null
}

export interface Camera {
  id: string
  code: string
  name: string
  area_id: string
  x: number
  y: number
  z: number
  heading: number
  fov_h: number
  fov_v: number
  range_m: number
  status: CameraStatus
  stream_url: string | null
  /** P53：上游媒体源与协议（媒体网关据此拉流并重发布 HLS）。 */
  source_url?: string
  source_protocol?: CameraSourceProtocol | ''
  /** P55：是否开启分段录像。 */
  record_enabled?: boolean
  calibration?: CameraCalibration | null
  updated_at: string
}

/** P53：相机上游源协议。 */
export type CameraSourceProtocol = 'rtsp' | 'hls' | 'file' | 'test'

/** P53：GET /api/media/status 的单项。 */
export interface MediaStatusItem {
  camera_id: string
  code: string
  name: string
  protocol: string
  source_url: string
  state: 'idle' | 'starting' | 'live' | 'error' | 'stopped' | string
  hls_url: string
  stream_url: string
  restarts: number
  error?: string
  started_at?: string
  updated_at?: string
  /** P55：该相机是否开启录像 + 录像进程状态。 */
  record_enabled?: boolean
  recording_state?: string
}

export interface MediaStatusResponse {
  items: MediaStatusItem[]
  ffmpeg_available: boolean
}

/** P53：POST /api/media/probe 的结果。 */
export interface MediaProbeResult {
  ok: boolean
  protocol: string
  format?: string
  duration_seconds?: number
  video_codec?: string
  audio_codec?: string
  width?: number
  height?: number
  fps?: string
  error?: string
}

/** PATCH /api/cameras/{id} 允许修改的字段（P0 契约）。 */
export interface CameraUpdatePayload {
  status?: CameraStatus
  x?: number
  y?: number
  z?: number
  heading?: number
}

export interface TwinEvent {
  id: string
  camera_id: string
  camera_code: string
  camera_name: string
  type: EventType
  severity: Severity
  confidence: number
  x: number
  y: number
  z: number
  occurred_at: string
  status: EventStatus
  closed_at?: string | null
  /** 告警升级时间（P3，可空）；非空表示超时未处置已升级。 */
  escalated_at?: string | null
  /** 二次升级时间（P8，可空）；非空表示升级后超时仍未关闭。 */
  re_escalated_at?: string | null
  payload: Record<string, unknown> | null
  /** P60：结构化属性（颜色、车牌、车型…）。 */
  attributes?: Record<string, unknown> | null
  /** P60：是否有事件快照。 */
  has_snapshot?: boolean
}

/** 事件处置动作（审计时间线）。 */
export type EventActionType = 'ack' | 'close' | 'dispatch' | 'review' | 'false_positive' | 'confirmed'

export interface EventAction {
  id: string
  event_id: string
  action: EventActionType
  actor: string
  target: string | null
  note: string | null
  at: string
}

/** 轨迹点（P1）。class 与事件类型取值一致。 */
export interface TrackPoint {
  track_id: string
  camera_id: string
  class: EventType
  x: number
  y: number
  z: number
  ts: string
}

/** 相机标定控制点（像素坐标 + 世界 ENU）。 */
export interface ControlPoint {
  px: number
  py: number
  x: number
  y: number
}

export interface CalibrationSolveResponse {
  matrix: number[][]
  rmse: number
  max_residual: number
  points_count: number
}

export interface CalibrationSavePayload {
  matrix: number[][]
  rmse: number
  max_residual?: number | null
  points_count: number
}

export interface CameraListResponse {
  items: Camera[]
}

export interface EventListResponse {
  items: TwinEvent[]
  total: number
}

export interface EventDetailResponse {
  event: TwinEvent
  actions: EventAction[]
}

export interface TrackListResponse {
  items: TrackPoint[]
}

export interface StatsTotals {
  events: number
  by_severity: Partial<Record<Severity, number>>
  by_type: Partial<Record<EventType, number>>
}

export interface StatsCameraRow {
  camera_id: string
  code: string
  name: string
  count: number
}

export interface StatsHourRow {
  hour: string
  count: number
}

/** GET /api/stats/summary 响应（P1）。 */
export interface StatsSummary {
  from: string
  to: string
  totals: StatsTotals
  by_camera: StatsCameraRow[]
  by_hour: StatsHourRow[]
}

export type StatsRange = '1h' | '24h'

// ---------------- P2：身份与 RBAC ----------------

export type Role = 'viewer' | 'operator' | 'admin' | 'tenant_admin'

export interface AuthUser {
  id: string
  username: string
  display_name: string
  role: Role
  /** 负责区域；admin/viewer 可能为 null（表示全部/只读）。 */
  areas: string[] | null
}

export interface LoginResponse {
  token: string
  expires_at: string
  /** P27：登录租户 id（缺省 default）。 */
  tenant_id?: string
  /** P11：refresh token（轮换，服务端只存哈希）。 */
  refresh_token?: string
  /** P11：refresh token 过期时间（RFC3339）。 */
  refresh_expires_at?: string
  user: AuthUser
}

/** POST /api/auth/refresh（不含 user；refresh_token 为轮换后的新值）。 */
export interface RefreshResponse {
  token: string
  expires_at?: string
  refresh_token: string
  refresh_expires_at?: string
}

/** GET /api/users/{id}/sessions（admin）。 */
export interface UserSession {
  id: string
  created_at: string
  expires_at: string
  ip: string
  user_agent: string
}

export interface UserSessionsResponse {
  items: UserSession[]
}

/** 前端可判定的操作权限键（与后端角色矩阵一致）。 */
export type Permission =
  | 'event:handle'
  | 'order:create'
  | 'order:update'
  | 'camera:update'
  | 'camera:calibration'
  | 'camera:rules'

// ---------------- P2：相机规则 ----------------

export interface CameraTimeThreshold {
  start: string
  end: string
  threshold: number
}

export interface CameraRules {
  camera_id: string
  confidence_threshold: number
  dedupe_seconds: number
  enabled_classes: EventType[]
  /** 归一化图像坐标多边形；null 表示全画面。 */
  roi: [number, number][] | null
  updated_at: string
  /** P58 误报治理：多帧确认 / 轨迹时长 / 目标面积 / 时段阈值。 */
  confirm_frames: number
  confirm_window_seconds: number
  min_track_seconds: number
  min_box_area: number
  max_box_area: number
  time_thresholds: CameraTimeThreshold[]
}

export type CameraRulesPayload = Pick<
  CameraRules,
  | 'confidence_threshold'
  | 'dedupe_seconds'
  | 'enabled_classes'
  | 'roi'
  | 'confirm_frames'
  | 'confirm_window_seconds'
  | 'min_track_seconds'
  | 'min_box_area'
  | 'max_box_area'
  | 'time_thresholds'
>

/** P58：误报/有效反馈记录。 */
export interface EventFeedbackItem {
  id: string
  event_id: string
  camera_id: string
  camera_code?: string
  event_type: string
  severity?: string
  verdict: 'false_positive' | 'confirmed'
  actor: string
  note?: string
  created_at: string
}

/** P58：按相机/类型的误报率统计单行。 */
export interface VerdictStatItem {
  camera_id: string
  camera_code?: string
  event_type: string
  events: number
  false_positives: number
  confirmed: number
  false_positive_rate: number
}

export interface FeedbackStatsResponse {
  days: number
  from: string
  to: string
  items: VerdictStatItem[]
  totals: {
    events: number
    false_positives: number
    confirmed: number
    reviewed: number
    false_positive_rate: number
  }
}

/** P58：自适应阈值建议。 */
export interface ThresholdAdviceItem {
  camera_id: string
  camera_code?: string
  camera_name?: string
  current_threshold: number
  recommended_threshold: number
  changed: boolean
  events: number
  false_positives: number
  confirmed: number
  reviewed: number
  false_positive_rate: number
  reason: string
}

export interface RulesAdviceResponse {
  days: number
  from: string
  to: string
  items: ThresholdAdviceItem[]
}

// ---------------- P2：工单 ----------------

export type OrderStatus = 'open' | 'assigned' | 'processing' | 'done' | 'cancelled'

export type OrderPriority = 'low' | 'normal' | 'high' | 'urgent'

export interface Order {
  id: string
  event_id: string
  camera_id: string
  title: string
  status: OrderStatus
  priority: OrderPriority
  assignee: string
  note: string
  created_at: string
  updated_at: string
  closed_at?: string | null
}

export interface CreateOrderPayload {
  event_id: string
  title?: string
  priority?: OrderPriority
  assignee?: string
  note?: string
}

export interface UpdateOrderPayload {
  status?: OrderStatus
  assignee?: string
  note?: string
}

export interface OrderListResponse {
  items: Order[]
}

// ---------------- WS ----------------

/** WebSocket 推送消息（服务端 → 客户端，P0 + P1 + P2）。 */
export interface WsHelloMessage {
  type: 'hello'
  data: { server_time: string; cameras: number }
}

export interface WsEventMessage {
  type: 'event'
  data: TwinEvent
}

export interface WsEventUpdatedMessage {
  type: 'event_updated'
  data: TwinEvent
}

export interface WsCameraStatusMessage {
  type: 'camera_status'
  data: { id: string; code: string; status: CameraStatus }
}

export interface WsTrackPointMessage {
  type: 'track_point'
  data: TrackPoint
}

export interface WsOrderUpdatedMessage {
  type: 'order_updated'
  data: Order
}

/** P5：总线回放帧（重放的 event_created），data 为 { event, offset, replay }。 */
export interface WsEventReplayMessage {
  type: 'event_replay'
  data: {
    event: TwinEvent
    offset: number
    replay: boolean
  }
}

export interface WsStatsMessage {
  type: 'stats'
  data: { events_total: number; online_cameras: number; ws_clients: number }
}

export interface WsExportStatusMessage {
  type: 'export_status'
  data: ExportJob
}

export type WsMessage =
  | WsHelloMessage
  | WsExportStatusMessage
  | WsEventMessage
  | WsEventUpdatedMessage
  | WsCameraStatusMessage
  | WsTrackPointMessage
  | WsOrderUpdatedMessage
  | WsEventReplayMessage
  | WsPatrolExecutionMessage
  | WsStatsMessage

export type WsState = 'connecting' | 'online' | 'offline'

export interface EventFilters {
  type: EventType | 'all'
  severity: Severity | 'all'
}

// ---------------- P3：设置 / 审计 / 通知投递 ----------------

export type NotificationFormat = 'generic' | 'feishu'

/** GET/PUT /api/settings/notifications（admin；P4 增加重试/去抖字段）。 */
export interface NotificationSettings {
  enabled: boolean
  webhook_url: string
  format: NotificationFormat
  min_severity: Severity
  timeout_seconds: number
  /** 最大尝试次数（1–5，含首次）。 */
  max_attempts: number
  /** 指数退避基数秒：第 n 次重试等待 backoff_seconds × 2^(n-1)。 */
  backoff_seconds: number
  /** 同相机+类型+严重级别的通知静默窗口（0–3600s）。 */
  silence_seconds: number
}

/** GET/PUT /api/settings/escalation（admin；P4 自动派单，P8 二次升级）。 */
export interface EscalationSettings {
  enabled: boolean
  after_seconds: number
  severities: Severity[]
  /** 升级时是否按相机区域解析值班组并自动创建工单。 */
  auto_dispatch: boolean
  /** 升级后再超过该时长仍未关闭则触发二次升级；0 表示关闭（0–604800 秒）。 */
  second_after_seconds: number
  /** P15：告警首次升级/再升级时自动生成待执行巡检任务。 */
  auto_patrol: boolean
}

/** GET /api/audit 审计条目。 */
export interface AuditEntry {
  id: string
  at: string
  actor: string
  action: string
  resource: string
  detail: Record<string, unknown> | null
}

export interface AuditListResponse {
  items: AuditEntry[]
}

/** GET /api/notifications 通知投递记录。 */
export interface NotificationLogEntry {
  id: string
  at: string
  kind: string
  event_id: string
  url: string
  format: string
  ok: boolean
  status_code: number
  error: string
  /** 实际尝试次数（P4，成功或最终失败）。 */
  attempts: number
}

export interface NotificationListResponse {
  items: NotificationLogEntry[]
}

// ---------------- P4：值班组 / 区域 ----------------

/** GET /api/areas 区域（P0 契约，P4 值班组区域下拉使用）。 */
export interface Area {
  id: string
  name: string
  type: string
  polygon?: number[][]
}

export interface AreaListResponse {
  items: Area[]
}

/** P8：值班班次（weekdays 为 ISO 周几：1=周一 … 7=周日）。 */
export interface DutyShift {
  /** 服务端生成的班次 id；新建时缺省。 */
  id?: string
  name: string
  /** HH:MM */
  start: string
  /** HH:MM；end <= start 视为跨夜。 */
  end: string
  weekdays: number[]
  operators: string[]
}

export type DutyRotation = 'group' | 'operator'

export interface DutyGroup {
  id: string
  name: string
  /** 负责区域；空数组表示全局兜底值班组。 */
  areas: string[]
  /** 值班人员用户名（须为已知用户）。 */
  operators: string[]
  active: boolean
  /** P8：派单对象——group=班组名，operator=按班次成员轮转。 */
  rotation?: DutyRotation
  /** P8：班次列表；为空时沿用 operators 全天值班。 */
  shifts?: DutyShift[]
  created_at: string
  updated_at: string
}

export interface DutyGroupPayload {
  name: string
  areas: string[]
  operators: string[]
  active: boolean
  rotation: DutyRotation
  shifts: DutyShift[]
}

export interface DutyListResponse {
  items: DutyGroup[]
}

/** GET /api/duty/current?area_id= */
export interface DutyCurrent {
  area_id: string
  group: DutyGroup | null
  /** P8：当前生效班次（无班次/非值班时间为 null）。 */
  shift?: { id?: string; name: string; start: string; end: string } | null
  operators: string[]
}

// ---------------- P13：巡检计划与执行 ----------------

export type PatrolExecutionStatus = 'pending' | 'running' | 'done' | 'issue' | 'cancelled'

export interface PatrolSchedule {
  id: string
  name: string
  route_id: string
  interval_minutes: number
  enabled: boolean
  created_by: string
  created_at: string
  updated_at: string
  next_run_at: string
}

export interface PatrolSchedulePayload {
  name: string
  route_id: string
  interval_minutes: number
  enabled: boolean
}

export interface PatrolExecution {
  id: string
  schedule_id: string
  route_id: string
  route_name: string
  /** P15：告警联动生成的任务对应事件 id；空表示计划/手动任务。 */
  event_id?: string
  status: PatrolExecutionStatus
  assignee: string
  result: string
  note: string
  order_id: string
  scheduled_at: string
  created_at: string
  started_at: string | null
  finished_at: string | null
}

export interface PatrolExecutionListResponse {
  items: PatrolExecution[]
}

export interface PatrolExecutionCompletePayload {
  result: 'done' | 'issue'
  note: string
}

export interface PatrolStatsRoute {
  route_id: string
  route_name: string
  total: number
  done: number
  issue: number
}

export interface PatrolStatsAssignee {
  assignee: string
  total: number
  done: number
  issue: number
}

/** GET /api/patrol/stats?from=&to=（P14）。 */
export interface PatrolStats {
  from?: string | null
  to?: string | null
  executions_total: number
  pending: number
  running: number
  done: number
  issue: number
  /** P16：已取消/超时关闭任务数。 */
  cancelled: number
  completion_rate: number
  issue_rate: number
  avg_duration_seconds: number
  by_route: PatrolStatsRoute[]
  by_assignee: PatrolStatsAssignee[]
}

/** WS：巡检执行状态变化（P13；后端广播则刷新列表）。 */
export interface WsPatrolExecutionMessage {
  type: 'patrol_execution'
  data: PatrolExecution
}

// ---------------- P27：多租户 ----------------

export interface TenantSeeded {
  cameras: number
  areas: number
  rules: number
  settings: number
  /** 初始管理员用户名；未创建为空字符串。 */
  admin: string
}

export interface TenantExportCounts {
  areas: number
  cameras: number
  camera_rules: number
  settings: number
  users: number
  events: number
  orders: number
  notification_log: number
  patrol_routes: number
  patrol_schedules: number
  patrol_executions: number
  tracks: number
  audit: number
}

export interface ExportJob {
  id: string
  tenant_id: string
  status: 'pending' | 'running' | 'done' | 'failed'
  include_tracks: boolean
  include_audit: boolean
  created_by: string
  created_at: string
  started_at?: string | null
  finished_at?: string | null
  size_bytes: number
  counts: Record<string, number>
  error: string
}

export interface TenantLimits {
  max_cameras: number
  max_users: number
  max_events: number
  ingest_qps: number
}

export interface Tenant {
  id: string
  name: string
  active: boolean
  /** P30：归档状态（可恢复的只读冻结）。 */
  archived?: boolean
  archived_at?: string | null
  /** P30：租户配额；0 或缺失表示不限制。 */
  limits?: Partial<TenantLimits> | null
  /** P29：创建响应中的模板复制/初始管理员结果。 */
  seeded?: TenantSeeded
}

export interface TenantListResponse {
  items: Tenant[]
}

export interface TenantCreatePayload {
  name: string
  /** P29：复制模板的租户 id（缺省不复制）。 */
  template?: string
  /** P29：可选初始管理员（密码走 P10 策略）。 */
  admin?: { username: string; password: string }
}

export interface TenantUpdatePayload {
  name?: string
  active?: boolean
  limits?: Partial<TenantLimits>
}

/** DELETE /api/tenants/{id}?confirm= 的删除计数。 */
export interface TenantDeleteResult {
  deleted: Record<string, number>
}

// ---------------- P12：巡检路线 ----------------

export interface PatrolWaypoint {
  /** ENU 米制点位。 */
  x: number
  y: number
  z: number
  /** 视角方位角（度，默认 0）。 */
  heading?: number
}

export interface PatrolRoute {
  id: string
  name: string
  waypoints: PatrolWaypoint[]
  /** 用于播放时高亮联动的相机 id。 */
  camera_ids: string[]
  /** 航点间飞行/停留秒数（1–60）。 */
  interval_seconds: number
  created_by: string
  created_at: string
  updated_at: string
}

export interface PatrolRoutePayload {
  name: string
  waypoints: PatrolWaypoint[]
  camera_ids: string[]
  interval_seconds: number
}

export interface PatrolRouteListResponse {
  items: PatrolRoute[]
}

// ---------------- P7：用户与账号管理 ----------------

/** GET /api/users 用户对象（密码永不返回）。 */
export interface ManagedUser {
  id: string
  username: string
  display_name: string
  role: Role
  /** 负责区域；空/ null 表示全部区域。 */
  areas: string[] | null
  active?: boolean
  created_at?: string
  updated_at?: string
}

export interface UserListResponse {
  items: ManagedUser[]
}

export interface CreateUserPayload {
  username: string
  password: string
  display_name: string
  role: Role
  areas: string[]
  active: boolean
}

export interface UpdateUserPayload {
  display_name?: string
  password?: string
  role?: Role
  areas?: string[]
  active?: boolean
}

// ---------------- P6：三维站点配置 ----------------

export interface SiteOrigin {
  lat: number
  lng: number
  alt: number
}

/** 站点局部 ENU 米制范围。 */
export interface SiteExtent {
  min_x: number
  max_x: number
  min_y: number
  max_y: number
  min_z: number
  max_z: number
}

export interface SiteModelTransform {
  x: number
  y: number
  z: number
  /** 绕 ENU 上轴（z）旋转角度（度）。 */
  rotation_y: number
  scale: number
}

export interface SiteModel {
  id: string
  name: string
  format: string
  url: string
  transform: SiteModelTransform
}

export interface SiteMapConfig {
  style: string
  image_url: string | null
}

/** GET /api/site（登录用户）。 */
export interface SiteConfig {
  name: string
  origin: SiteOrigin
  extent: SiteExtent
  models: SiteModel[]
  map: SiteMapConfig
}

/** glTF 模型加载状态（用于场景内“模型已加载/回退”指示）。 */
export type SiteModelStatus = 'idle' | 'loading' | 'loaded' | 'partial' | 'fallback'

// ---------------- P5：可回放事件总线 ----------------

/** GET /api/bus/status（admin）。 */
export interface BusStatus {
  driver: string
  /** jsonl 驱动为文件路径；memory 驱动为空字符串。 */
  path: string
  published: number
  replayed: number
  oldest_offset: number
  next_offset: number
  last_publish_at: string
  subscribers: number
}

/** POST /api/bus/replay 请求。 */
export interface BusReplayRequest {
  from_offset: number
  to_offset?: number
  notify: boolean
  limit: number
}

/** POST /api/bus/replay 响应。 */
export interface BusReplayResponse {
  ok: boolean
  replayed: number
  from_offset: number
  to_offset: number
}

/** 前端事件流中的回放条目（不进入实时事件/三维标记）。 */
export interface ReplayFeedItem {
  key: string
  event: TwinEvent
  offset: number
  receivedAt: number
}

export type SidebarTab = 'events' | 'stats' | 'orders' | 'duty' | 'settings' | 'audit' | 'bus' | 'users' | 'tenant' | 'overview' | 'wall' | 'integrations' | 'governance' | 'playbooks' | 'search' | 'ops' | 'reports' | 'thirdparty' | 'compliance' | 'mobilevideo' | 'assets'

/** GET /api/tenants/{id}/overview 的响应（P37.0 内嵌运维面板）。 */
export interface TenantOverview {
  tenant: string
  generated_at: string
  events: {
    total: number
    last_24h: number
    by_severity: Record<string, number>
  }
  /** P41：随窗口自适应的柱状图数据；bucket_seconds 为桶宽。 */
  series: Array<{ bucket: string; count: number }>
  bucket_seconds: number
  /** P40：当前窗口与上一等长窗口的事件数（用于趋势对比）。 */
  window: {
    duration: string
    from: string
    to: string
    current: number
    previous: number
  }
  cameras: {
    total: number
    online: number
    offline: number
  }
  open_orders: number
  patrol: {
    routes: number
    schedules: number
    pending: number
    in_progress: number
  }
  exports: {
    jobs: number
    done: number
    failed: number
    active: number
    artifacts: string
  }
  ingest: {
    accepted: number
    rejected: number
  }
  health: {
    bus_driver: string
    bus_next_offset: number
    ws_clients: number
    store_mode: string
    /** P50：产物后端类型（s3 / directory / unknown）。 */
    artifact_backend: string
    /** P50：预签名直传次数。 */
    download_redirects: number
    cache_hit_rate: number
    cache_hits: number
    cache_requests: number
    overview_cache_ttl_seconds: number
  }
  recent_hourly: Array<{ hour: string; count: number }>
}

/** 场景视角聚焦请求（由事件流/详情面板触发，场景消费后播放运镜动画）。 */
export interface FocusRequest {
  cameraId: string
  seq: number
}


/** P54：视频巡逻/分屏布局预设。 */
export interface VideoWallPreset {
  tenant_id?: string
  id: string
  name: string
  layout: number
  dwell_seconds: number
  camera_ids: string[]
  auto_rotate: boolean
  created_at?: string
  updated_at?: string
}

export interface VideoWallPresetPayload {
  name?: string
  layout?: number
  dwell_seconds?: number
  camera_ids?: string[]
  auto_rotate?: boolean
}


/** P55：一段已完成的 MP4 录像。 */
export interface RecordingSegment {
  tenant_id?: string
  id: string
  camera_id: string
  camera_code: string
  file_name: string
  started_at: string
  ended_at: string
  duration_seconds: number
  size_bytes: number
  created_at?: string
}

export interface RecordingListResponse {
  items: RecordingSegment[]
  from?: string
  to?: string
  total?: number
}

/** P55：GET /api/events/{id}/replay 的响应。 */
export interface EventReplayResponse {
  event_id: string
  camera_id: string
  camera_code?: string
  event_at: string
  window_start: string
  window_end: string
  before_seconds: number
  after_seconds: number
  start_offset_seconds: number
  has_recording: boolean
  segments: RecordingSegment[]
}

/** P55：GET /api/recordings/status 的单项。 */
export interface RecordingStatusItem {
  camera_id: string
  code: string
  name: string
  record_enabled: boolean
  state: string
  restarts: number
  error?: string
  segment_seconds?: number
  segment_dir?: string
}

export interface RecordingStatusResponse {
  items: RecordingStatusItem[]
  ffmpeg_available: boolean
  retention_hours: number
  index_seconds: number
}


/** P56：ONVIF 设备信息。 */
export interface OnvifDeviceInfo {
  manufacturer: string
  model: string
  firmware_version: string
  serial_number: string
  hardware_id: string
}

export interface OnvifProfile {
  token: string
  name: string
  stream_uri?: string
}

export interface OnvifProbeResult {
  endpoint: string
  device: OnvifDeviceInfo
  media_xaddr?: string
  profiles: OnvifProfile[]
  stream_uri?: string
}

export interface OnvifDeviceRecord extends OnvifDeviceInfo {
  camera_id: string
  endpoint: string
  profile_token: string
  profile_name: string
  stream_uri: string
  updated_at: string
}

export interface DiscoveredOnvifDevice {
  endpoint: string
  xaddrs: string[]
  scopes?: string
  types?: string
}

/** P56：GB28181 外部媒体网关中的直播流。 */
export interface GB28181Stream {
  app: string
  stream: string
  schema?: string
  rtsp_url: string
  device_id?: string
  channel_id?: string
  reader_count?: number
}

export interface GB28181Device {
  id: string
  camera_id: string
  camera_code?: string
  device_id: string
  channel_id: string
  app: string
  stream: string
  source_uri: string
  created_at?: string
  updated_at?: string
}


/** P57：推理服务心跳（POST /api/inference/heartbeat）。 */
export interface InferenceHeartbeat {
  service: string
  version?: string
  backend: string
  model?: string
  cameras?: string[]
  interval_seconds?: number
  frames_total: number
  detections_total: number
  ingested_total: number
  last_frame_at?: string
  last_detection_at?: string
  avg_detect_ms?: number
  avg_cycle_ms?: number
  last_error?: string
  received_at?: string
  age_seconds?: number
  stale?: boolean
  remote_addr?: string
}

export interface InferenceProviderHealth {
  reachable: boolean
  endpoint: string
  status?: string
  service?: string
  version?: string
  backend?: string
  model?: string
  cameras?: string[]
  latency_ms?: number
  error?: string
  checked_at?: string
}

export interface InferenceStatusResponse {
  heartbeat_present: boolean
  heartbeat?: InferenceHeartbeat | null
  stale_after_seconds: number
  expected_classes: string[]
  provider_configured: boolean
  provider?: InferenceProviderHealth | null
}


/** P59：联动预案触发条件。空数组=不过滤。 */
export interface PlaybookTrigger {
  event_types: EventType[]
  severities: Severity[]
  area_ids: string[]
  min_confidence?: number
}

/** P59：预案节点（动作）。config 为按类型不同的键值对。 */
export interface PlaybookNode {
  id: string
  type: 'notify' | 'webhook' | 'order' | 'replay' | string
  name?: string
  config?: Record<string, unknown>
  retries?: number
  timeout_seconds?: number
  continue_on_error?: boolean
}

export interface PlaybookEdge {
  from: string
  to: string
}

export interface Playbook {
  tenant_id?: string
  id: string
  name: string
  description: string
  enabled: boolean
  trigger: PlaybookTrigger
  nodes: PlaybookNode[]
  edges: PlaybookEdge[]
  created_at?: string
  updated_at?: string
}

export interface PlaybookPayload {
  name: string
  description?: string
  enabled?: boolean
  trigger: PlaybookTrigger
  nodes: PlaybookNode[]
  edges: PlaybookEdge[]
}

export interface PlaybookNodeRun {
  node_id: string
  type: string
  name?: string
  status: 'success' | 'failed' | 'skipped' | string
  attempts: number
  duration_ms: number
  error?: string
  output?: string
}

export interface PlaybookRun {
  id: string
  playbook_id: string
  playbook_name: string
  event_id: string
  event_type: string
  severity: string
  camera_id: string
  camera_code: string
  status: 'success' | 'partial' | 'failed' | string
  nodes: PlaybookNodeRun[]
  started_at: string
  finished_at: string
  created_at?: string
}


/** P60：事件快照元数据（不含图片字节）。 */
export interface EventSnapshotMeta {
  event_id: string
  camera_id?: string
  content_type: string
  width: number
  height: number
  size_bytes: number
  dhash: string
  created_at?: string
  updated_at?: string
}

export interface SearchFacetCamera {
  id: string
  code: string
  name: string
  area_id?: string
  count: number
}

export interface SearchFacets {
  types: Record<string, number>
  severities: Record<string, number>
  statuses: Record<string, number>
  cameras: SearchFacetCamera[]
  areas: Record<string, number>
  attributes: Record<string, Record<string, number>>
}

export interface EventSearchResponse {
  items: TwinEvent[]
  total: number
  limit: number
  offset: number
  sort: string
  facets: SearchFacets
  truncated?: boolean
}

export interface SimilarEventItem {
  event: TwinEvent
  score: number
  hash_similarity: number
  color_similarity: number
  snapshot_url: string
}

export interface SimilarEventsResponse {
  query: { image?: boolean; event_id?: string; dhash?: string }
  items: SimilarEventItem[]
  total: number
  limit: number
  min_score: number
  weights: { hash: number; color: number }
}

export interface CompanionTrack {
  track_id: string
  class: string
  points: number
  first_seen: string
  last_seen: string
  overlap_seconds: number
  min_distance_m: number
  mean_distance_m: number
}

export interface CompanionsResponse {
  event_id: string
  camera_id: string
  track_id: string
  window_seconds: number
  from: string
  to: string
  subject: { track_id: string; class: string; points: number; first_seen?: string; last_seen?: string } | null
  companions: CompanionTrack[]
  message?: string
}

export interface TrackSummary {
  track_id: string
  class: string
  camera_id?: string
  first_seen: string
  last_seen: string
  duration_seconds: number
  points: number
  start_x: number
  start_y: number
  start_z: number
  end_x: number
  end_y: number
  end_z: number
  distance_m: number
}


/** P61：图像质量诊断问题。 */
export interface QualityIssue {
  code: string
  severity: 'warning' | 'failed' | string
  message: string
}

export interface QualityMetrics {
  width: number
  height: number
  brightness: number
  contrast: number
  sharpness: number
  color_cast: number
  cast_color?: string
  red_mean?: number
  green_mean?: number
  blue_mean?: number
  uniform_ratio?: number
  bright_ratio?: number
}

export interface QualityCheckItem {
  id: string
  camera_id: string
  camera_code?: string
  status: 'ok' | 'warning' | 'failed' | string
  score: number
  source: 'live' | 'upload' | string
  issues: QualityIssue[]
  metrics: QualityMetrics
  has_sample: boolean
  sample_content_type?: string
  created_at: string
}

export interface CameraMaintenanceRecord {
  camera_id: string
  camera_code?: string
  camera_name?: string
  area_id?: string
  camera_type: string
  vendor: string
  model: string
  serial: string
  install_date?: string | null
  warranty_until?: string | null
  last_maintenance_at?: string | null
  maintenance_interval_days: number
  contact: string
  note: string
  updated_at?: string
  computed?: {
    warranty_status: string
    days_to_warranty?: number
    maintenance_status: string
    next_maintenance_at?: string
    days_to_maintenance?: number
  }
}

export interface QualityDigest {
  check_id: string
  status: string
  score: number
  created_at: string
  issues: string[]
}

export interface OpsCameraRow {
  camera_id: string
  code: string
  name: string
  area_id: string
  area_name?: string
  status: string
  camera_type: string
  source_protocol?: string
  record_enabled: boolean
  latest_quality: QualityDigest | null
  recording_status: string
  recording_coverage_rate: number
  maintenance_status: string
  warranty_status: string
  open_tickets: number
}

export interface OpsOverview {
  generated_at: string
  days: number
  cameras: { total: number; online: number; offline: number; degraded: number; online_rate: number }
  by_area: { area_id: string; area_name?: string; total: number; online: number; offline: number; degraded: number; quality_failed?: number; online_rate: number }[]
  by_type: { camera_type: string; total: number; online: number; online_rate: number }[]
  quality: { checked: number; ok: number; warning: number; failed: number; last_check_at?: string | null }
  recording: Record<string, unknown>
  maintenance: Record<string, number>
  tickets: { open: number; in_progress: number; resolved: number; closed: number; total: number; critical_open: number; by_category: Record<string, number> }
  camera_items: OpsCameraRow[]
}

export interface DeviceTicket {
  id: string
  camera_id: string
  camera_code?: string
  category: string
  severity: string
  title: string
  description: string
  status: string
  assignee: string
  source_ref?: string
  created_by: string
  created_at: string
  updated_at: string
  closed_at?: string | null
}

export interface RecordingGap {
  from: string
  to: string
  seconds: number
}

export interface RecordingCameraIntegrity {
  camera_id: string
  camera_code: string
  camera_name?: string
  record_enabled: boolean
  segments: number
  coverage_seconds: number
  expected_seconds: number
  coverage_rate: number
  gaps: RecordingGap[]
  status: string
}

export interface RecordingIntegrity {
  from: string
  to: string
  hours: number
  gap_seconds: number
  cameras: RecordingCameraIntegrity[]
  totals: Record<string, unknown>
  tickets_created?: number
  tickets?: DeviceTicket[]
}


/** P62：报表目录项。 */
export interface ReportCatalogItem {
  type: string
  label: string
  description: string
  sheets: string[]
}

export interface ReportSchedule {
  enabled: boolean
  frequency: 'weekly' | 'monthly' | string
  weekday: number
  day_of_month: number
  hour: number
  minute: number
  format: 'generic' | 'feishu' | string
  webhook_url: string
  last_run_at?: string | null
  next_run_at?: string | null
  updated_at?: string | null
  updated_by?: string
}

export interface ReportRun {
  id: string
  report_type: 'weekly' | 'monthly' | string
  title: string
  period_from: string
  period_to: string
  generated_at: string
  triggered_by: string
  actor?: string
  format: string
  webhook_url?: string
  status: 'sent' | 'failed' | 'skipped' | string
  http_status?: number
  error?: string
  filename: string
  size_bytes: number
  has_file: boolean
  summary?: Record<string, unknown>
}


/** P63：OAuth2 客户端。 */
export interface OAuthClient {
  id: string
  client_id: string
  name: string
  description: string
  scopes: string[]
  enabled: boolean
  secret_prefix?: string
  created_by?: string
  created_at: string
  updated_at: string
  last_used_at?: string | null
}

export interface OAuthScopeInfo {
  value: string
  label: string
  description?: string
}

export interface OAuthClientListResponse {
  items: OAuthClient[]
  scopes: OAuthScopeInfo[]
  default_scopes: string[]
  token_endpoint: string
}

export interface OAuthClientSecretResponse {
  item: OAuthClient
  client_id: string
  client_secret: string
  secret_shown_once: boolean
  revoked_tokens?: number
}

/** P63：集成适配器（消防/门禁/广播/EAM/MES/通用）。 */
export interface IntegrationAdapter {
  id: string
  name: string
  kind: string
  description: string
  webhook_url: string
  secret_hint?: string
  enabled: boolean
  event_types: string[]
  severities: string[]
  timeout_seconds: number
  max_attempts: number
  backoff_seconds: number
  signature_header: string
  created_by?: string
  created_at: string
  updated_at: string
  last_delivery_at?: string | null
  last_status?: string
  last_error?: string
}

export interface IntegrationAdapterListResponse {
  items: IntegrationAdapter[]
  kinds: { value: string; label: string }[]
  event_types: string[]
  severities: string[]
}

export interface IntegrationDelivery {
  id: string
  adapter_id: string
  adapter_name?: string
  kind?: string
  event_id: string
  event_type?: string
  severity?: string
  camera_id?: string
  camera_code?: string
  status: string
  attempts: number
  http_status?: number
  duration_ms: number
  error?: string
  request_sha256?: string
  response_snippet?: string
  triggered_by: string
  created_at: string
}


/** P64：水印 / 脱敏 / 截屏追溯 / 审计留存. */
export interface WatermarkSettings {
  enabled: boolean
  text: string
}

export interface MaskingSettings {
  enabled: boolean
  fields: string[]
  roles: string[]
  keep_prefix: number
  keep_suffix: number
}

export interface ScreenTrace {
  code: string
  actor: string
  path: string
  note?: string
  user_agent?: string
  created_at: string
}

export interface ComplianceOverview {
  watermark: WatermarkSettings
  masking: MaskingSettings
  audit_retention: Record<string, unknown>
  alert_webhook: {
    path: string
    method: string
    token_configured: boolean
    header: string
    notifications_enabled: boolean
    notify_format: string
    send_resolved: boolean
  }
  log: {
    file: string
    format: string
    level: string
    max_mb: number
    max_backups: number
    console: boolean
  } | null
}


/** P67：VLM 复核 / 自然语言检索意图. */
export interface AIProviderInfo {
  name: string
  mode: string
  model: string
  base_url?: string
  api_key_configured: boolean
  mock: boolean
  capabilities: string[]
}

export interface AIStatusResponse {
  provider: AIProviderInfo
  disclaimer: string
}

export interface EventVLMReview {
  id: string
  event_id: string
  provider: string
  model: string
  verdict: 'confirm' | 'false_positive' | 'uncertain' | string
  confidence: number
  description: string
  reason: string
  tags: string[]
  suggested_action: string
  used_image: boolean
  latency_ms: number
  actor?: string
  created_at: string
}

export interface AISearchIntent {
  type?: string
  severity?: string
  status?: string
  camera_id?: string
  camera_code?: string
  attrs?: Record<string, string>
  q?: string
  from?: string
  to?: string
  sort?: string
  explanation?: string
}

export interface AISearchIntentResponse {
  query: string
  intent: AISearchIntent
  provider: AIProviderInfo
  executed: boolean
  limit: number
  total: number
  items: TwinEvent[]
  warning?: string
}


/** P68：三维场景资产（GeoJSON/OBJ/CAD → glTF + LOD/实例化提示）. */
export interface SceneAsset {
  id: string
  name: string
  kind: string
  source_format: string
  filename?: string
  size_bytes: number
  gltf_size_bytes: number
  object_count: number
  vertex_count: number
  triangle_count: number
  bounds: Record<string, number>
  lod_hints: Record<string, any>
  instancing_hints: Record<string, any>
  metadata?: Record<string, any>
  applied: boolean
  transform: { x: number; y: number; z: number; rotation_y: number; scale: number }
  created_by?: string
  created_at: string
  updated_at: string
}

export interface SceneConfigResponse {
  site: { name: string; models: Array<{ id: string; name: string; format: string; url: string; transform?: Record<string, number> }>; [key: string]: unknown }
  assets: SceneAsset[]
  hints: Array<{ asset_id: string; name: string; applied: boolean; lod_hints: Record<string, any>; instancing_hints: Record<string, any> }>
  applied_count: number
  conventions: Record<string, string>
}
