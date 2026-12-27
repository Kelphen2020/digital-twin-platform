# P61.0 变更（设备运维：在线率看板 · 图像质量诊断 · 录像完整性 · 维保到期提醒 · 设备故障工单）

> 路线图 P61。交付：在线率看板（区域/类型）、图像质量诊断（ffmpeg 取帧 + 模糊/亮度/偏色/黑屏/遮挡）、
> 录像完整性检查、设备故障工单（自动 + 人工）、维保到期提醒；附真实样本诊断与测试。

## 1. 数据模型（迁移 `027_p61_ops.sql`）

新表（均带 `tenant_id`，租户删除时清理）：

| 表 | 关键列 | 说明 |
|---|---|---|
| `camera_maintenance` | `camera_id`(PK)、`camera_type`、`vendor`、`model`、`serial`、`install_date`、`warranty_until`、`last_maintenance_at`、`maintenance_interval_days`、`contact`、`note`、`updated_at` | 每相机维保档案；`camera_type` ∈ fixed / ptz / dome / panoramic / other（默认 fixed） |
| `camera_quality_checks` | `id`、`camera_id`、`camera_code`、`status`(ok/warning/failed)、`score`、`source`(live/upload)、`issues` jsonb、`metrics` jsonb、`sample` bytea、`sample_content_type`、`created_at` | 每次图像质量诊断结果 + 被分析帧样本（≤3MB） |
| `device_tickets` | `id`、`camera_id`、`camera_code`、`category`(quality/recording/maintenance/offline/other)、`severity`(info/warning/critical)、`title`、`description`、`status`(open/in_progress/resolved/closed)、`assignee`、`source_ref`、`created_by`、`created_at`、`updated_at`、`closed_at` | 设备故障/维保工单（独立于事件工单 orders） |

Store 新增：维护档案 Get/List/Upsert；质量检查 Create/List（不带样本字节）/Get（含样本）；
设备工单 Create/Get/List/Update。索引：质量检查 `(tenant,camera,created_at desc)`、`(tenant,created_at desc)`；
工单 `(tenant,status,created_at desc)`、`(tenant,camera,category)`。

## 2. 图像质量诊断（`internal/quality`，纯 Go）

输入：JPEG/PNG/GIF 字节（≤3MB、尺寸 ≤8000、像素 ≤25MP）。分析时把图像采样到 ≤320px 宽的网格：

| 指标 | 算法 |
|---|---|
| `brightness` | 平均亮度（Rec.601 luma 0–255） |
| `contrast` | luma 标准差 |
| `sharpness` | 网格内 4 邻域拉普拉斯方差（失焦/模糊时显著降低） |
| `color_cast` + `cast_color` | R/G/B 通道均值最大差（≥45 判偏色；输出 red/orange/yellow/green/cyan/blue/purple/magenta 等） |
| `uniform_ratio` | 与平均亮度差 ≤3 的采样点占比 |
| `bright_ratio` | 近白（luma≥250）采样点占比 |
| `red_mean/green_mean/blue_mean`、`width/height` | 辅助量 |

**判定阈值**（`internal/quality/quality.go` 常量；经真实 1280×720 测试图帧 + 合成样本标定）：

| 问题 code | 级别 | 条件 | 扣分 |
|---|---|---|---|
| `black_screen` | failed | `brightness ≤ 15` | −65 |
| `overexposed`（白屏） | failed | `brightness > 235 && contrast < 20` | −60 |
| `occlusion` | failed | 非黑/白屏，`contrast < 10 && sharpness < 10`（均匀无细节 → 遮挡/镜头糊死） | −60 |
| `low_contrast` | warning | `contrast < 18`（未判遮挡） | −12 |
| `blur` | warning | `sharpness < 40` | −25 |
| `too_dark` | warning | `15 < brightness < 55` | −25 |
| `overexposed`（过曝） | warning | `brightness > 228 || bright_ratio ≥ 0.60` | −25 |
| `color_cast` | warning | `color_cast ≥ 45` 且可归因通道 | −12 |

`score = clamp(100 − 扣分, 0, 100)`；任一 failed → `status=failed`，否则任一 warning → `warning`，否则 `ok`。
诊断模块为规则/阈值型（非 ML 质量模型）；阈值可按现场调整（代码常量）。

**真实样本与标定（`internal/quality/testdata/`）**

| 样本 | 来源 | 实测 | 判定 |
|---|---|---|---|
| `sample_live.jpg` | 真实现场帧：cam_001 HLS 用 ffmpeg 抽取的 1280×720 测试图帧 | brightness 127.7 / contrast 64.9 / sharpness 1172.9 / cast 5.8 | **ok 100** |
| `sample_blurred.jpg` | 同上 + `boxblur=8` | sharpness 27.2（其余近似） | **warning 75 · blur** |
| `sample_black.jpg` | 640×360 纯黑 | brightness 0 / contrast 0 / sharpness 0 | **failed 35 · black_screen** |
| `sample_occluded.jpg` | 640×360 均匀灰（遮挡） | brightness 128 / contrast 0 / sharpness 0 | **failed 40 · occlusion** |
| `sample_white.jpg` | 纯白（无信号/过曝） | brightness 255 / bright_ratio 1.0 | **failed 40 · overexposed** |
| `sample_dark.jpg` | 真实帧压暗（`eq=brightness=-0.9`） | brightness 45.5 / contrast 16.2 | **warning · too_dark + low_contrast** |
| `sample_cast.jpg` | 真实帧强红偏色（colorchannelmixer） | cast 80.9 → red | **warning · color_cast(red)** |

**取帧（live）**：`media.Gateway.GrabFrame` 用 ffmpeg 从 `<HLSRoot>/<camera>/index.m3u8` 抓 1 帧 JPEG（`-frames:v 1 -f image2pipe -vcodec mjpeg`，10s 超时）。
ffmpeg 不可用 → 503 `ffmpeg_unavailable`（可改用上传样本诊断）；无 playlist/取帧失败 → 409 `no_live_frame`。

**API**

| 方法 | 路径 | 权限 | 说明 |
|---|---|---|---|
| `POST` | `/api/cameras/{id}/quality-check` | `camera.write` + 区域 | body 可选 `{image_base64}`（data URL 亦可）→ 无图则实时取帧；返回 `{check, ticket?, ticket_created?}`；failed 自动建 `quality` 工单（每相机同类 open 工单去重） |
| `GET` | `/api/cameras/{id}/quality-checks?limit=20` | read + 区域 | 历史（新→旧，limit 1–200）；不含样本字节，`has_sample` 标记 |
| `GET` | `/api/ops/quality/checks/{id}/sample` | read + 相机区域 | 返回被分析帧原始字节 + Content-Type |
| `POST` | `/api/ops/diagnostics/run` | `camera.write`（operator 仅可见相机） | body `{camera_ids?}`；逐相机实时取帧诊断；无 ffmpeg 或无直播源 → 记 `failed` + `no_frame` 问题并建单；返回 `{checked, ok, warning, failed, tickets_created, items, errors, generated_at}` |

写审计：`ops.quality.check`（camera/status/score/source/issues 码）、`ops.ticket.create`（auto:true）、`ops.diagnostics.run`。

## 3. 录像完整性检查

`GET /api/ops/recording-integrity?hours=24&gap_seconds=90`（read + 可见相机；hours 1–720 默认 24，gap_seconds 1–3600 默认 90）

- 窗口 `[now−hours, now]`；取 `recording_segments` 与窗口重叠的段并裁剪；按开始时间合并区间；
- `coverage_seconds` = 合并覆盖时长；`expected_seconds` = hours×3600；`coverage_rate` = coverage/expected（4 位小数）；
- 缺口 = 窗口内未被覆盖且长度 > `gap_seconds` 的区间（最多返回 20 段）：`{from,to,seconds}`；
- `status`：`disabled`（record_enabled=false 且无段；不要求录像、不产生缺口）、`no_data`（开启但窗口内无段）、
  `ok`（coverage_rate ≥ 0.9 且 gaps=0）、`gap`（其它）；
- `totals`：cameras / enabled / ok / gap / no_data / disabled / segments / gaps / coverage_seconds / expected_seconds / coverage_rate（仅对 record_enabled 相机汇总期望与覆盖）。

`POST /api/ops/recording-integrity/check`（`camera.write`）body `{hours?, gap_seconds?}`：运行同一分析，对 `gap`/`no_data`
相机自动建 `recording` 工单（去重；`no_data` 或 coverage<0.5 → critical，否则 warning；`source_ref=recording-integrity:<camera>`），
返回同 GET 结构 + `tickets_created` + `tickets`；审计 `ops.recording.check`。

> 说明：完整性基于段元数据的时间覆盖（段时长/缺口），不逐文件校验可播放性/码流；`disabled` 相机的历史段（如曾开启）仍会计算
> coverage 并可能显示 `gap`。`GET /api/recordings` 与完整性共用 `recording_segments`。

## 4. 维保档案与到期提醒

`GET /api/cameras/{id}/maintenance`（read + 区域）→ `{item: {…档案, camera_code, camera_name, area_id, computed}}`；
无档案返回默认（camera_type=fixed）。

`PUT /api/cameras/{id}/maintenance`（`camera.write` + 区域）body：
`{camera_type, vendor, model, serial, install_date?, warranty_until?, last_maintenance_at?, maintenance_interval_days, contact, note}`；
`camera_type` ∈ fixed/ptz/dome/panoramic/other；interval 0–3650；日期接受 RFC3339 / `YYYY-MM-DD` / `YYYY-MM-DDTHH:MM`，
空字符串/null 清空；非法 → 400。写审计 `ops.maintenance.update`。

`computed` 计算（`computeMaintenance`，now=UTC）：
- 保修：无 date → `unset`；`days<0` → `expired`；`≤30` → `due_soon`；否则 `ok`（`days_to_warranty`）；
- 维保：interval≤0 或缺少 last/install → `unset`；`next = last_maintenance_at（无则 install_date）+ interval 天`；
  `days<0` → `overdue`；`≤14` → `due_soon`；否则 `ok`（`next_maintenance_at` / `days_to_maintenance`）。

`GET /api/ops/maintenance`（read）→ 对**所有可见相机**返回（无档案用默认）`items[]` + `summary{total, warranty_expired, warranty_due_soon, maintenance_overdue, maintenance_due_soon, unset}`。

`POST /api/ops/maintenance/reminders`（`camera.write`，operator 仅可见相机）：对保修 expired/due_soon 或维保 overdue/due_soon
的相机建 `maintenance` 工单（严重程度：过期/逾期 → critical，临近 → warning；`source_ref` 留空；每相机同类 open 工单去重）；
审计 `ops.maintenance.reminders` + `ops.ticket.create`；返回 `{tickets_created, items}`。

## 5. 设备故障工单

| 方法 | 路径 | 权限 | 说明 |
|---|---|---|---|
| `GET` | `/api/ops/tickets?status=&camera_id=&limit=100` | read + 可见性 | status ∈ open/in_progress/resolved/closed；limit 1–500；operator 自动限定可见相机；`camera_id` 越权 → 403 |
| `POST` | `/api/ops/tickets` | `camera.write` + 区域 | `{camera_id, category, severity?, title, description?, assignee?, source_ref?}` → 201；category ∈ quality/recording/maintenance/offline/other；severity ∈ info/warning/critical（默认 warning） |
| `GET` | `/api/ops/tickets/{id}` | read + 区域 | 单条（越权 403） |
| `PATCH` | `/api/ops/tickets/{id}` | `camera.write` + 区域 | `{status?, assignee?, description?}`；`resolved`/`closed` 自动置 `closed_at`，重开（open/in_progress）清空；非法状态 → 400 |

**自动建单（去重）**：`ensureDeviceTicket(camera, category, …)` 若该相机+类别已有 `open`/`in_progress` 工单则复用；
质量诊断 failed → `quality`；录像 `gap`/`no_data` → `recording`；维保到期 → `maintenance`。
人工可通过 `POST` 建单（`offline`/`other` 等）。写审计 `ops.ticket.create` / `ops.ticket.update`。
工单与事件工单（`orders`，`/api/orders`）相互独立，不在同一列表；UI 在「运维」页签内管理。

## 6. 设备运维总览

`GET /api/ops/overview?days=7`（read；days 1–90 默认 7；operator 自动限定可见区域）

响应结构：

```json
{
  "generated_at": "…", "days": 7,
  "cameras": {"total":6,"online":5,"offline":0,"degraded":1,"online_rate":0.8333},
  "by_area": [{"area_id":"area_gate","area_name":"东门","total":2,"online":2,"offline":0,"degraded":0,"quality_failed":0,"online_rate":1}],
  "by_type": [{"camera_type":"fixed","total":5,"online":4,"online_rate":0.8}],
  "quality": {"checked":6,"ok":2,"warning":1,"failed":3,"last_check_at":"…"},
  "recording": {"cameras":6,"enabled":1,"ok":0,"gap":1,"no_data":0,"disabled":5,"segments":755,"gaps":2,"coverage_seconds":815,"expected_seconds":86400,"coverage_rate":0.0094},
  "maintenance": {"warranty_expired":1,"warranty_due_soon":1,"maintenance_overdue":2,"maintenance_due_soon":0},
  "tickets": {"open":4,"in_progress":2,"resolved":1,"closed":0,"total":7,"critical_open":5,"by_category":{"quality":2,"recording":1,"maintenance":2,"offline":1}},
  "camera_items": [{"camera_id":"cam_001","code":"CAM-001","name":"东门入口","area_id":"area_gate","area_name":"东门","status":"online","camera_type":"ptz","record_enabled":false,"latest_quality":{"check_id":"qc_…","status":"ok","score":100,"created_at":"…","issues":[]},"recording_status":"gap","recording_coverage_rate":0.0094,"maintenance_status":"overdue","warranty_status":"due_soon","open_tickets":3}]
}
```

- `by_area` / `by_type` 在线率 = online / total（含 degraded 计非在线）；`camera_type` 来自维保档案（默认 fixed）；
- `quality` 取每相机**最新**一次质量检查（最多取最近 200 条内）；`recording` 用 `days×24` 小时窗口与 90s 缺口阈值；
- `tickets` 仅统计可见相机（operator 作用域内）；`camera_items` 逐相机汇总（含 `latest_quality`、`recording_status`、`maintenance_status`、`warranty_status`、`open_tickets`）；
- `days` 非法 → 400；未登录 → 401。

## 7. 前端（侧栏「运维」`OpsPanel.vue`）

- KPI 磁贴：摄像头在线/总数、在线率、图像异常、录像问题、维保到期、待处理工单；窗口 1/7/30 天。
- **在线率看板**：按区域表（总数/在线/异常/离线/在线率）+ 按类型表。
- **图像质量诊断**：`运行全量诊断（实时取帧）`；每路相机：状态徽标+分数+问题码+样本缩略图+样本上传/实时检测/历史；
  历史展开显示各次检查（样本缩略图、来源 live/上传、问题中文描述）。
- **录像完整性检查**：窗口选择 1/6/24/72h；`检查并建单`；相机表（录像开关、段数、覆盖率、缺口数、状态）。
- **维保与到期提醒**：`生成到期提醒工单`；相机维保表（类型/保修状态+天数/维保状态+天数/下次维保）；`编辑` 弹窗（相机类型、周期、厂商/型号/序列号、安装/保修/上次维保日期、联系/备注）。
- **设备故障工单**：状态筛选；`新建工单` 弹窗（相机/类别/严重程度/负责人/标题/描述）；工单卡片 + 流程按钮（开始处理 / 标记解决 / 关闭 / 重新打开）。
- 只读角色（viewer）隐藏/禁用写操作；operator 仅能操作可见区域相机（`isCameraOutOfScope` + 后端 403 双保险）。
- 顺带优化：侧栏页签过多导致单字竖排 → `.sidebar-tabs` 支持换行（管理员 16 个页签两行展示）。
- 版本 P61.0；截图 `docs/screenshots/p61-ops.png`、`p61-quality.png`、`p61-tickets.png`。

## 8. 验证

| 场景 | 结果 |
|---|---|
| 质量分析单测（`internal/quality`，7 组） | 真实 live 样本 ok/100；blur warning/75（sharpness 27.2）；black failed/35；occlusion failed/40；white failed/overexposed；dark warning + too_dark；cast warning + red；合成棋盘 ok；9 组边界（亮度/对比度/清晰度/偏色/白屏）与分数区间；坏输入拒绝 |
| API 单测（`server_p61_test.go` 5 组） | 权限/区域（viewer 403、operator cam_002 403）；上传 live→ok/100、blur→warning、black→failed+自动工单、occluded→failed+工单、重复失败不重复建单；历史排序/limit/has_sample；样本下载字节一致+越权 403；无 ffmpeg→503；坏图 400；**假 ffmpeg + 假 HLS** 的实时取帧→ok、无 playlist→409、`diagnostics/run` 6 路→1 ok+5 no_frame+5 工单、二次运行 0 新单、camera_ids 限定/越权 403；维保 PUT/GET/默认/汇总/校验/reminders 去重/operator 作用域；工单 CRUD/校验/状态流转(closed_at)/作用域；录像完整性 gap/no_data/disabled/覆盖率/gaps、填充后 ok、检查建单去重、operator 可见性；overview 的在线率/区域/类型/质量/录像/维保/工单计数、camera_items、operator 作用域（3 相机、2 区域、scoped quality/tickets） |
| PostgreSQL（`TestPostgresDeviceOps`） | 维保 JSON 往返/更新时间/租户隔离；质量检查 issues/metrics JSONB + bytea 样本往返、列表不含样本字节且 has_sample、camera 过滤/limit、租户隔离；工单创建/读取/状态+相机+CameraIDs 过滤/解决(closed_at)/重开/租户隔离；全 PG 套件连跑两次通过 |
| 实机联调 | 维保 cam_001 ptz（保修 9 天后到期→due_soon、维保逾期 11 天→overdue）、cam_002 dome（保修过期 6 天、维保逾期 31 天）；`diagnostics/run`：6 路 → ok 4（test pattern 实时帧 100 分）、failed 2（cam_005/006 无源→no_frame）→ 2 工单；样本诊断：cam_003 黑屏 → failed 35 + 工单；cam_004 模糊 → warning 75；维保提醒 → 2 工单；录像：cam_001 开启录制 3.7s → 段入库 → 完整性 `gap`（1 小时窗口覆盖 1.7%）→ 1 工单；手工 offline 工单 1 条 → 共 7 条（open 4/in_progress 2/resolved 1/critical_open 5）；overview：在线 5/6=83.3%、质量 ok2/warn1/fail3、录像 enabled1/gap1、维保 overdue2/due1/expired1、tickets 7 |
| 浏览器 E2E | 运维页签：2 行页签正常；磁贴 5/6、83.3%、图像异常 3、录像问题 1、维保到期 4、待处理工单 6；在线率区域/类型表；质量卡片缩略图 4 张加载；CAM-003 历史展开显示黑屏样本 + 中文问题 + 正常实时记录；工单区 7 条（录像完整性/离线/维保/质量）与流程按钮；截图 3 张 |
| 回归 | `go test ./...`、`golangci-lint`、`pnpm typecheck/lint/build`、`make smoke` 263/263、CI 6 job、CI 无 ffmpeg 模拟覆盖率 ≥62% |

## 9. 已知限制（P61.0）

- 图像质量是**阈值/规则型**启发式（非 ML 质量模型）：阈值以真实测试图帧标定，暗光/低纹理/复杂场景可能误报或漏报；
  仅分析单帧（不检测冻结帧/花屏/码流卡顿/音频异常）；遮挡与低对比度有重叠语义；颜色偏色仅按通道均值。
- 实时诊断依赖 ffmpeg 与新鲜 HLS playlist；无直播源/无 ffmpeg 会记 `no_frame` 失败，不代表相机硬件已坏；
  诊断**不会**自动修改 `camera.status` 或触发自动巡检；无定时自动诊断任务（仅手动/全量运行）。
- 录像完整性仅按段元数据的时间覆盖判断（不校验文件可播放性/帧完整性/码率）；`disabled` 相机不计入期望覆盖；
  高负载下段扫描有延迟；期望窗口假设「开启录像即应连续」。
- 维保提醒需手动触发（无 cron/消息推送）；保修/维保阈值固定（30 天 / 14 天）；`camera_type` 存于维保档案（默认 fixed），
  未与相机主表/设备台账同步；日期按 UTC 天计算。
- 设备工单为独立轻量工单（无 SLA/审批/派单通知/关联事件），与事件工单列表分离；自动建单去重为「每相机+类别一条未关闭」，
  同一相机多个不同故障不会分成多张（同类别）；工单处理只记状态/负责人/描述，无操作时间线。
- 质量样本存 DB bytea（≤3MB/次），历史检查无自动清理；诊断样本来自当前帧，不做多帧平均。
- 真实摄像机硬件故障/网络指标（丢包/延迟）与 AI 质量模型属外部依赖，本阶段以适配层 + 本地样本/假 ffmpeg 测试交付。
