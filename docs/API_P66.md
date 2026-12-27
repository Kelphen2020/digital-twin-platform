# P66.0 移动端适配（响应式断点 · 移动导航 · 告警确认/事件详情/视频预览/概览 · 390×844 与桌面回归）

> 路线图 P66。交付：`<=900px` / `<=480px` 响应式断点、底部主导航 + 底部抽屉菜单、全屏事件处置 sheet（确认/关闭/派单/误报/回放）、
> 移动视频预览（HLS + 相机切换 + 全屏）、移动统计概览、登录页适配、安全区与触控尺寸、桌面对照回归；
> 静态契约检查 `scripts/mobile_check.py`（CI）与可复现 CDP E2E `scripts/mobile_e2e.py`（本地验收）。

## 1. 断点与总体布局

| 断点 | 行为 |
|---|---|
| **`max-width: 900px`**（手机/竖屏平板，390×844 主目标） | 单列移动布局：隐藏 3D 视口、桌面侧栏 tabs、CameraDetail；`.sidebar` 变全宽可滚动内容区；顶栏压缩（品牌 + WS 状态 + 头像）；底部固定 4 项主导航；抽屉菜单（底部 sheet）；事件详情为全屏固定 sheet；视频预览为 `MobileVideoPanel`；表单/弹窗单列；toast 移至底部导航上方；水印字号/密度调整 |
| **`max-width: 480px`** | 小屏细节：品牌字号 12px、抽屉 3 列、水印 9px、事件确认按钮更紧凑 |
| **桌面 (>900px)** | 原布局完全保留（3D 视口 + 侧栏 360–420px + CameraDetail + 桌面 tabs）；移动专属元素默认 `display:none`（`.mobile-bottom-nav / .mobile-drawer-backdrop / .mobile-event-detail / .mobile-video-panel`），`>=901px` 不受任何移动规则影响 |

移动端每屏验证无横向溢出：`document.documentElement.scrollWidth === innerWidth`（390 / 360 / 1440 均通过）。

## 2. 移动端导航

- **底部主导航**（`.mobile-bottom-nav`，fixed，`height: calc(56px + env(safe-area-inset-bottom))`，每个按钮 55px 高）：
  - `概览` → `stats`（事件统计/概览：总数、严重、相机三 tile + 等级/类型/TOP5/小时分布）
  - `事件` → `events`（实时事件流，含每条的「确认」快捷按钮）
  - `视频` → `mobilevideo`（`MobileVideoPanel` 视频预览）
  - `菜单` → 打开底部抽屉；当当前 tab 非以上三个时高亮
- **抽屉菜单**（`.mobile-drawer-backdrop` + `.mobile-drawer`，底部圆角 sheet，`max-height: 82dvh`，可滚动）：
  - 顶部：当前用户显示名、租户 · 角色、关闭
  - 20 个功能入口（3 列网格，42px 高）：概览统计 / 事件流 / 视频预览 / 视频巡逻 / 目标检索 / 误报治理 / 联动预案 / 设备运维 / 统计报表 / 工单（未关闭数 badge）/ 值班 / 视频接入 / 第三方集成 / 安全合规 / 运行概览 / 系统设置 / 事件总线 / 租户管理 / 审计日志 / 用户管理（按角色/权限过滤）
  - 快捷操作：`截屏留痕`（调 P64 `POST /api/watermark/traces` → toast 追溯码 + 水印更新）、`退出登录`
  - 选择 tab：`goMobileTab()` 关闭抽屉、关闭已打开的事件详情（`selectEvent(null)`）、`setSidebarTab(tab)`（`stats` 自动加载统计）；切到 `mobilevideo` 时自动选首个在线相机。
- 支持 `aria-label="移动端主导航"`、`aria-haspopup`/`aria-expanded`、抽屉 `role="dialog" aria-modal="true"`；相机条 `role="tablist"`。
- 安全区：顶部 `env(safe-area-inset-top)`、底部导航/抽屉/详情 sheet `env(safe-area-inset-bottom)`。

## 3. 告警确认 / 事件详情（移动）

- **事件流**：`EventFeed` 在移动端全宽；筛选下拉换行（每项约 42% 宽）；每条事件右侧「确认」按钮 36px 高可点；点击条目 → `EventDetail`。
- **移动事件详情**：桌面 `EventDetail` 位于隐藏的 `.viewport` 内，移动端不可见；因此 `App.vue` 在 `.sidebar` 内额外渲染 `<div class="mobile-event-detail"><EventDetail /></div>`（桌面 `display:none`）。移动样式：
  - `.event-detail-panel { position: fixed; inset: 0; width: 100%; height: 100dvh; max-height:none; border-radius:0; z-index:300 }` 全屏 sheet；头部 sticky（含事件类型/状态/等级/升级/再升级 + ✕ 关闭）；body 独立滚动（`-webkit-overflow-scrolling: touch`，底部安全区留白）。
  - 打开详情时底部导航通过 `.app-shell:has(.mobile-event-detail .event-detail-panel) .mobile-bottom-nav { display:none }` 隐藏，避免遮挡按钮；关闭 ✕ 后恢复。
  - 操作按钮 `.event-actions` 换行、两列（每个 ≥42px 高）：确认 / 关闭事件 / 派单 / 录像回放 / 转待复核 / 标记误报 / 确认有效 / 创建工单；关闭备注、误报原因、派单目标、工单创建等表单在 sheet 内可用；详情 grid 两列（世界坐标占整行，字号 12px）。
  - 已实测：点击可确认事件（待处置）→ 点「确认」→ 状态 chip 变「已确认」，成功提示「事件已确认」→ ✕ 关闭详情。
  - 只读角色（viewer）仍显示只读提示；operator 仅能处置可见区域事件（后端既有权限）。

## 4. 视频预览（移动，`MobileVideoPanel.vue`）

- 新增 `SidebarTab = 'mobilevideo'`，仅通过移动端底部导航/抽屉进入（桌面不暴露）。
- 顶部：标题 + 重连 + 全屏；**相机条**（横向滚动，状态点 + 相机编码 + 名称；6 台可见相机）；选中相机默认 `state.selectedCameraId`，否则第一个在线相机（调用既有 `selectCamera`）。
- 复用 `CameraVideo.vue`（hls.js/HLS）→ `.video-frame` 在移动端 `max-height:none; aspect-ratio:16/9; border:none`，390 宽下视频区域 368×207，画面 1280×720；保留 LIVE 徽标、暂停/静音、加载/错误/重试。
- 视频下方元信息：`CAM-001 · 东门入口`、状态 chip、区域/方位/量程、世界坐标；按钮「重连视频」「查看事件流并处置」。
- `全屏` 调用 `.mobile-video-stage.requestFullscreen()`（`:fullscreen` 样式铺满；不支持时 toast 提示）。
- 实测：HLS 加载 `readyState=4`、`videoWidth=1280`、`paused=false`（点击大播放按钮/自动播放后）；点击相机条切换会 `selectCamera` + 重新挂载；`重连` 递增 `epoch`。

## 5. 概览（移动）

- 底部导航「概览」→ `StatsPanel`：三张 tile（事件总数 / 严重事件 / 涉及相机）+ 按等级 / 按类型 / 高发相机 TOP5 / 按小时分布；面板内 `.stats-scroll` 纵向滚动；`scrollWidth==390` 无横向溢出；导出 CSV/刷新按钮换行可用。

## 6. 其它移动端细节

- 顶栏移动端：`DT` mark + 标题（overflow ellipsis）、WS 状态点（文字 `已连接`）、头像；隐藏 metrics、场景工具条、WS 质量、时钟、租户 chip、截屏留痕按钮、桌面退出按钮、用户文字；字号缩小。
- 触控：主要 `.ghost-btn/.primary-btn/.secondary-btn` ≥36px，`.tiny-btn` ≥30px；底部导航 55px、抽屉按钮 42px、事件操作 42px、事件流确认 36px、相机条 42px。
- 弹窗/表单：`.pb-editor-backdrop` 贴底、`.pb-editor-card` 宽 `calc(100vw - 16px)` 最高 `86dvh`；`.rules-grid` / `.ops-modal .rules-grid` / `.reports-form` 单列；toast 底部显示（z-index 500，高于详情/抽屉）。
- 登录页：`.login-card` 宽 min(460px,100%) 在 390 下为 358px、x=16、高 738；输入与演示账号可用；页脚版本更新为 P66.0（TopBar/LoginView/index.html/package.json 全部 P66.0）。
- 水印覆盖层继续生效（移动端 tile 44%/10px，390 下 46%/9px），不拦截点击；事件详情/抽屉/底部导航均在覆盖层之下（pointer-events:none）。
- 桌面回归：1440×900：`bottomNav display:none`、viewport block 1080×838、canvas 存在、sidebar 360、sidebar-tabs flex、camera-panel block、topbar 62、scrollW 1440、水印存在；与 P64/P65 截图布局一致。

## 7. 实现文件

| 文件 | 变更 |
|---|---|
| `apps/web/src/App.vue` | 底部导航、抽屉菜单、`mobileTabs`/`goMobileTab`/`mobileScreenTrace`、`mobilevideo` 面板分支、移动事件详情副本、登出时关闭抽屉 |
| `apps/web/src/components/MobileVideoPanel.vue` | 新增：移动视频预览（相机条/HLS/全屏/元信息/跳转事件流） |
| `apps/web/src/types.ts` | `SidebarTab` 增加 `mobilevideo` |
| `apps/web/src/styles/main.css` | 追加 P66 移动块（`<=900px` / `<=480px` 两断点，约 430 行）+ `:has` 隐藏底部导航 + 桌面隐藏规则 |
| `apps/web/index.html`, `package.json`, `TopBar.vue`, `LoginView.vue` | 版本 P66.0 |
| `scripts/mobile_check.py` | 静态契约检查（断点/移动类/导航/事件 sheet/视频面板/版本；无浏览器依赖，CI `web` job 运行） |
| `scripts/mobile_e2e.py` | CDP 实机 E2E：390×844 → 登录/事件/确认/详情/概览/视频/菜单/抽屉→报表、360×800、1440×900 桌面回归 + 截图 + 断言（需 Chrome + websocket-client） |
| `docs/screenshots/p66-*.png` | 8 张验收截图 |

## 8. 验证

| 项 | 结果 |
|---|---|
| 静态契约 | `python3 scripts/mobile_check.py` → PASS（900/480 断点、移动专属元素桌面隐藏、底栏/抽屉/详情 sheet/视频面板、`:has` 隐藏底栏、触控尺寸、水印/toast、App 接线 4 个导航按钮、版本 P66.0）；CI `web` job 执行 |
| 类型/构建 | `pnpm typecheck`、`pnpm lint`（0 warning）、`pnpm build` 通过 |
| 390×844 移动 E2E | 登录页：scrollW=390、card 358×738；事件页：bottomNav flex 390×56 @y788、viewport none、sidebar-tabs none、camera-panel none、eventFeed 390×728、4 个按钮 55px 高、scrollW=390；无横向溢出 |
| 事件详情/确认 | 打开事件 `evt_f392d69e0014df78`（车辆/待处置）→ 全屏 fixed 390×844；操作按钮 42px；点「确认」→ chip `已确认` + 提示 `事件已确认`；✕ 关闭；底部导航在 sheet 打开时隐藏 |
| 概览 | 概览 tab：`事件统计`、3 tile（事件总数 339 / 严重事件 2 / 涉及相机 5）、scrollW=390 |
| 视频预览 | 相机条 6 台；CAM-001 在线；video 368×207、readyState=4、1280×720、paused=false；元信息/重连/全屏/查看事件流正常 |
| 菜单/导航 | 抽屉 tabs=20、动作 `截屏留痕`/`退出登录`、高 501（y=343，≤82dvh）、scrollW=390；点「统计报表」→ 抽屉关闭 + `.reports-panel` 渲染（h2 统计报表），scrollW=390 |
| 360×800 | 事件页 scrollW=360、sidebar 360、feed 存在 |
| 桌面回归 | 1440×900：底栏 none、drawer/sheet 隐藏；viewport block 1080×838 + canvas；sidebar 360；tabs flex；camera-panel block；topbar 62；scrollW 1440；水印存在 |
| 运行时异常 | 0 |
| 截图 | `docs/screenshots/p66-mobile-login.png`、`p66-mobile-events.png`、`p66-mobile-event-detail.png`、`p66-mobile-overview.png`、`p66-mobile-video.png`、`p66-mobile-menu.png`、`p66-mobile-reports.png`、`p66-desktop-regression.png` |
| CI | `web` job 增加 mobile contract check；7 job 全绿 |

复现：先启动本地环境（`make dev-guard`/推理/事件；确保有 HLS 相机），再
`/tmp/p53shot/venv/bin/python scripts/mobile_e2e.py --base http://127.0.0.1:5173 --out docs/screenshots`（或任意带 `websocket-client` 的 Python + Chrome）。

## 9. 已知限制（P66.0）

- 移动端**不提供 3D 场景/地图**（`.viewport` 隐藏）：390 宽下 WebGL 三维场景、测距/框选/巡逻轨迹、桌面 CameraDetail 不在手机呈现；手机以事件流/视频预览/统计/菜单为主。视频巡逻、目标检索等桌面面板虽可用但未针对小屏重排（通过抽屉可进入，按页面原有布局纵向滚动；部分密集表格/图表面板在窄屏体验一般）。
- 视频预览为复用桌面 `CameraVideo`（HLS）；依赖 hls.js/MSE（iOS Safari 可播放原生 HLS 但未单独验证）；全屏 API 在旧 iOS Safari 不可用时仅 toast 提示；无画中画/录像回放（`EventDetail` 录像回放仍在，移动下弹层可用但未专项验收）；无手势缩放/旋转/横屏专用布局（横屏仍走 ≤900 断点）。
- 底部导航仅 4 个入口（概览/事件/视频/菜单），其余 16+ 功能收在抽屉；抽屉无搜索/分组折叠；不记住上次 tab；无 PWA/离线缓存/推送通知/原生 App 壳；截屏留痕走 API，移动浏览器截屏本身无法阻止。
- 仅 headless Chrome 390×844/360×800/1440×900 仿真验证；**未在真实 iOS/Android 设备或浏览器矩阵（Safari/Firefox/微信内置）实测**，触控滚动/软键盘/安全区/刘海屏需真机复核；无自动化视觉对比（截图人工检查）。
- `:has()` 隐藏底栏依赖现代浏览器（Chrome 105+/Safari 15.4+）；旧浏览器下事件 sheet 仍全屏但底部导航会叠在底部（body 有安全区留白，可滚动）。
- `mobile_e2e.py` 需 Chrome + websocket-client + 演示数据（事件/HLS），不在 CI 运行（CI 仅静态 `mobile_check.py` + 构建/类型/lint）；测试断言依赖演示中文文案（「确认」「概览」「统计报表」），改文案需同步脚本。
- 桌面回归仅 1440×900 一档截图 + 既有测试；1366×768/1920×1080 等未在本次重新截图（CSS 移动规则仅 ≤900 生效，桌面规则未改）。
