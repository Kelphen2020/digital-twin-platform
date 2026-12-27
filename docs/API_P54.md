# P54.0 变更（视频巡逻：分屏值守 + 自动轮巡 + 大屏模式）

> 路线图 P54。对应方案 §9.2「视频巡逻」：预设巡航路线（点位序列 + 停留时间自动轮巡）、
> 分屏轮播、大屏模式。依赖 P53 的真实媒体网关（每台相机可有真实 HLS 流）。

## 1. 数据模型

新增迁移 `021_p54_video_wall.sql` → 表 `video_wall_presets`（租户隔离）：

| 字段 | 说明 |
|---|---|
| `id` | `wall_<随机>` |
| `name` | 预设名称（1–60 字） |
| `layout` | 分屏数，仅 `1 / 4 / 9 / 16` |
| `dwell_seconds` | 每页停留秒数，`5–300`，默认 15 |
| `camera_ids` | 有序相机序列（≤64 台，去重，必须属于本租户） |
| `auto_rotate` | 是否自动轮播 |
| `created_at` / `updated_at` | 时间戳 |

`camera_ids` 可多于 `layout`：客户端按 `layout` 切片分页，轮巡时逐页切换（例如 6 台相机 + 4 分屏 = 2 页）。

## 2. 接口

| 方法 | 路径 | 权限 | 说明 |
|---|---|---|---|
| `GET` | `/api/video-wall/presets` | `read` | 列表（按创建时间） |
| `GET` | `/api/video-wall/presets/{id}` | `read` | 单个 |
| `POST` | `/api/video-wall/presets` | `camera.write` | 新建（201） |
| `PATCH` | `/api/video-wall/presets/{id}` | `camera.write` | 局部更新（字段指针合并） |
| `DELETE` | `/api/video-wall/presets/{id}` | `camera.write` | 删除 |

- 默认值：`layout=4`、`dwell_seconds=15`、`auto_rotate=true`、`camera_ids=[]`。
- 校验：名称非空 ≤60；layout ∈ {1,4,9,16}；dwell ∈ [5,300]；camera_ids 不允许重复/未知/空串；最多 64 台。
- 权限：viewer 只读（可查看墙与预设），写操作 403；未知 id → 404；未知相机 → 400。
- 审计：`video_wall.preset.create` / `.update` / `.delete`。
- 租户隔离：store 层按租户过滤；跨租户 get/update/delete 均不可见（`TestVideoWallPresetTenantIsolation`）；
  删除租户时一并清理 `video_wall_presets`。

## 3. 前端

侧栏新增 **「巡逻」** 标签页（`VideoWallPanel.vue` + `VideoWallGrid.vue`）：

- **分屏**：1 / 4 / 9 / 16 四档，网格立即重排。
- **巡逻序列**：点选相机 chip 按顺序加入；chip 上的序号即轮巡顺序；可「重置为前 N 台」。
- **轮巡**：`开始轮巡` / `停止轮巡`，`自动轮播` 开关，停留秒数输入；到点切换到下一页（`第 x / y 页`，可手动上下页）。
- **预设**：命名保存 / 保存修改 / 另存为 / 删除 / 新建；挂载后自动载入第一个预设。
- **大屏模式**：覆盖全屏的网格（`位置: fixed; inset:0`），有独立的上一页/暂停轮巡/下一页/退出按钮；支持 16 分屏。
- 每个格子复用 `CameraVideo`（hls.js，无视频源显示占位；未配置源显示「未配置视频流」）。
- 观察员只读：可看画面与预设，写按钮禁用；后端同样返回 403。
- 侧栏预览中隐藏播放控制条，大屏模式显示（`暂停/取消静音`）。

## 4. 验证

| 场景 | 结果 |
|---|---|
| API CRUD（建/列/查/改/删） | ✅ `TestVideoWallPresetsCRUD` |
| 默认值 / 校验 / 权限 / 404 | ✅ `TestVideoWallPresetValidation` |
| 租户隔离（get/list/update/delete） | ✅ `TestVideoWallPresetTenantIsolation`（store 层） |
| 浏览器：4 分屏 | ✅ 4 格 × `<video>` 全部播放（readyState≥2、无错误） |
| 浏览器：6 相机 4 分屏轮巡 | ✅ `第 1 / 2 页` → 7 秒后 `第 2 / 2 页`（dwell=5s） |
| 预设持久化 | ✅ `夜间周界巡逻 layout=4 dwell=5 cameras=6 auto=true` |
| 浏览器：9 分屏大屏 | ✅ 9 格（6 视频 + 3 空位），6 路播放中；截图 `docs/screenshots/p54-video-wall-9.png` |
| 4 分屏大屏截图 | ✅ `docs/screenshots/p54-video-wall.png` |
| 回归 | `go test ./...`、`golangci-lint`、`pnpm typecheck/lint/build`、`make smoke` ✅ |

## 5. 已知限制（P54.0）

- **轮巡规则（按区域/时段/事件等级编排）** 尚未实现：当前轮巡序列由预设的 `camera_ids` 手工编排；
  按区域自动取景、按时段切换预设、事件触发跳到对应相机待后续阶段补齐。
- 轮巡计时在**客户端**：不同浏览器各自计时，多屏之间不共享当前页（未做服务端大屏会话/同步）。
- 16 分屏会同时解码 16 路 720p（CPU/带宽压力大）；未做低清子码流/按页暂停无关路。
- 「大屏模式」是页内全屏覆盖层（可配合浏览器 F11/投屏），未实现上墙/拼接屏协议。
- 预设修改不会实时推送给其它已打开的大屏客户端（需重新进入/刷新）。
