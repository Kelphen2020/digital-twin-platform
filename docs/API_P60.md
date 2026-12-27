# P60.0 变更（目标检索增强：事件属性 · 结构化检索 · 以图搜图 · 轨迹/同行人分析）

> 路线图 P60。对应方案「目标检索增强」：事件属性存储与检索（类型/等级/区域/时间/相机/属性）、以图搜图
> （快照 + 颜色直方图 / 感知哈希相似度）、轨迹与同行人分析基础、检索 UI。

## 1. 数据模型（迁移 `026_p60_search.sql`）

- `events.attributes jsonb NOT NULL DEFAULT '{}'` + GIN 索引：事件的结构化属性（`color`、`vehicle_type`、
  `plate`、`helmet`、`track_id` 等任意键值）。`Event` JSON 增加 `attributes`（omitempty）与搜索响应中的
  `has_snapshot`（omitempty）。
- `event_snapshots`：`event_id`(PK) / `tenant_id` / `camera_id` / `content_type` / `width` / `height` /
  `size_bytes` / `dhash`(16 hex) / `histogram`(jsonb, 64 floats) / `image`(bytea) / `created_at` / `updated_at`。
  索引 `(tenant_id, created_at desc)`、`(tenant_id, camera_id)`。租户删除时清理。
  快照图片存 DB bytea（≤3MB/张），便于内存/PG 一致与租户清理；生产可换对象存储（见限制）。
- `model.Event` 新增 `Attributes`；`model.Detection` 新增 `attributes`（ingest 时随检测上报）；
  `rules.Evaluate` 把检测属性复制到事件，并把 `track_id`（非空时）写入 `event.Payload["track_id"]`。
  归档导出/导入、升级查询等 PG 列清单同步带上 `attributes`。
- `model.TrackFilter` 增加 `From / To / TrackID / Class`（内存 + PG 的 `ListTrackPoints` 支持）。
- 推理服务（P57）新增 `services/inference/attributes.py`：对 motion 检测的 bbox 取前景均值 RGB →
  `attributes.color`（red/orange/yellow/green/cyan/blue/purple/black/white/gray 启发式，非训练模型），
  通过既有 ingest 契约自动进入事件属性；Pillow 缺失/坏帧时安全跳过。

## 2. 事件检索 API

`GET /api/search/events`（权限 `read`；受相机区域可见性约束）

| 参数 | 说明 |
|---|---|
| `q` | 关键词，子串匹配：事件 ID、相机编码/名称、类型、`payload::text`、`attributes::text`（如 `京A12345`、`red`、`helmet`） |
| `type` | `person/vehicle/intrusion/smoke/no_helmet/other` |
| `severity` | `info/warn/critical` |
| `status` | `new/acked/review/closed/false_positive` |
| `camera_id` | 单相机（区域外 → 403） |
| `area_id` | 区域 → 解析为该区域相机集合（与可见性取交集） |
| `from` / `to` | RFC3339、`YYYY-MM-DDTHH:MM`（服务器本地时区）、`YYYY-MM-DD`（UTC，`to` 含当日全天） |
| `min_confidence` / `max_confidence` | 0–1，min ≤ max |
| `attr.<key>=<value>` | 动态属性精确匹配（大小写不敏感）；可多个；可同时与 `q` 使用 |
| `sort` | `occurred_desc`（默认）/ `occurred_asc` / `confidence_desc` |
| `limit` / `offset` | limit 1–200（默认 30），offset ≥0 |

响应：`{items, total, limit, offset, sort, facets, truncated}`；`facets` 基于全部命中（最多取 5000 条）计算：
`types`、`severities`、`statuses`、`cameras[]`（id/code/name/area_id/count）、`areas`、`attributes{key:{value:count}}`。
非法类型/等级/排序/时间、空 `attr.` 值、越界 confidence/limit/offset、from>to 等 → 400。

## 3. 事件快照与以图搜图

- `POST /api/events/{id}/snapshot`（`event.action` + 相机区域）：body `{image_base64}`（支持 data URL），
  PNG/JPEG/GIF，≤3MB、≤25MP。解码后计算描述子并 upsert 快照；写审计 `event.snapshot.upload`；
  返回 `{snapshot(meta, 含 dhash/size/width/height/histogram), url, has_snapshot}`。
- `GET /api/events/{id}/snapshot`（`read` + 相机区域）：返回图片字节与 Content-Type；无快照 404。
  前端通过带 Bearer 的 `fetchEventSnapshotBlob` 取 blob 展示（`<img>` 无法自带 header）。
- `POST /api/search/similar-events`（`read`）：`{image_base64?, event_id?, camera_id?, limit?(1–50, 默认 10), min_score?(0–1)}`
  - `event_id`：使用该事件快照的描述子（无快照 → 400 `no_snapshot`）；结果排除源事件；
  - `image_base64`：直接上传查询图计算描述子；
  - 可 `camera_id` 过滤（区域外 403），受可见性约束；`min_score` 过滤；
  - 响应 `{query, items:[{event, score, hash_similarity, color_similarity, snapshot_url}], total, limit, min_score, weights}`。

**描述子（`internal/vision`）**

- **dHash**：转灰度 → 9×8 分块均值 → 每行 8 次相邻比较 → 64 bit（`DHashHex` 16 位 hex）；Δ>0.5 才记 1，
  避免纯色区域块大小不同造成的浮点抖动。
- **颜色直方图**：4×4×4 RGB = 64 bin，归一化；**前景直方图**（忽略近白 ≥225 与近黑 ≤35 像素）在
  前景 ≥2% 时优先，避免白底小目标被背景淹没；无足够前景时回退全图直方图。
- **相似度**：`hash_similarity = 1 − Hamming/64`；`color_similarity = Σ min(a_i,b_i)`（直方图交集）；
  `score = 0.5 × hash_similarity + 0.5 × color_similarity`（0–1，四舍五入 4 位）。
- 实测：同图 1.0；同形状异色（红/蓝/绿块）哈希 1.0、颜色 0.0 → 0.5；白底图片颜色区分明显。

## 4. 轨迹摘要与同行人分析

- `GET /api/tracks/summary?camera_id=&from=&to=&class=&track_id=&limit=`（`read` + 可见性）：
  把 `track_points` 按 `camera|track_id` 聚合 → `{track_id, class, camera_id, first_seen, last_seen,
  duration_seconds, points, start_x/y/z, end_x/y/z, distance_m}`，按 last_seen 倒序；`limit` 1–500 默认 100。
- `GET /api/events/{id}/companions?window_seconds=30`（`read` + 事件相机区域；1–300s）：
  - 目标轨迹：`event.attributes.track_id` → `event.payload.track_id`；都没有时取事件 ±3 秒内最近的轨迹点所属 track；
  - 在 `[occurred_at−window, occurred_at+window]` 内取同相机轨迹点，排除目标 track；按 track 聚合：
    `overlap_seconds`（窗口内该 track 首末点差）、`points`、`min_distance_m`/`mean_distance_m`
    （其它轨迹每个点到目标轨迹点的三维世界坐标最小距离/均值，米）；
  - 无目标轨迹且附近无点时返回 200 `{track_id:"", companions:[], message:"事件未关联轨迹…"}`；
  - 响应含 `subject{track_id,class,points,first_seen,last_seen}`。
- 说明：距离依赖检测上报的 `world`（或相机标定的投影）；无世界坐标的 fallback 点可能重合（距离 0）。
  同行分析仅同相机、基于 `track_id`，不做跨相机 ReID/MOT。

## 5. 前端

- **侧栏「检索」**（`SearchPanel.vue`）：关键词、类型、等级、状态、区域、相机、时间范围、置信度上下限、排序；
  动态 `attr` 行；分面 chip（类型/等级/相机，点击切换过滤）；结果卡片（缩略图、属性 chips、状态/等级、置信度、
  「查看详情」）；分页；「以图搜图 / 相似事件」区（上传图片或选最近事件快照 → 结果含总分/哈希相似/颜色相似）。
- **事件详情**：事件属性 chips；快照区（缩略图、上传/替换快照，需处置权限）；「同行轨迹分析」按钮 → 同行表
  （轨迹、类别、重合秒数、最近/平均距离）。
- 版本 P60.0。

## 6. 验证

| 场景 | 结果 |
|---|---|
| 视觉描述子单测（`internal/vision`） | 6 项：同色/异色直方图与分数、图案/位移/反相哈希、hex 往返、PNG/JPEG/GIF 解码与内容类型、坏图/超大图拒绝、base64/data URL、对称性/范围/加权公式 |
| 检索 API 单测 | 类型/等级/区域/相机/时间/置信度/`attr.*`/`q` 过滤、排序、分页、facets（类型/等级/相机/属性计数）、截断标记、operator 区域可见性（403/过滤）、viewer 全量、14 组非法查询 400、未登录 401 |
| 快照/以图搜图单测 | operator 上传（cam_001 200 / cam_002 403）、viewer 403、GET 字节一致 + 内容类型、重复上传、同图得分 1、异色 0.5、`min_score`/`camera_id`、按图查询排序、源事件排除、无快照 400、缺参/坏 base64/坏图/limit/min_score 400、`has_snapshot` 标记、审计 |
| 轨迹/同行单测 | 轨迹摘要（points/duration/distance/start/end/排序/过滤/limit/total）、`track_id`/class/from/to 过滤、无目标回退（±3s 最近点）、无轨迹空结果+message、同行重合/最近/平均距离（t2: 13s/1.41m/1.83m；t3: 10s/9.43m）、window 非法 400、operator 403、cam_002 隔离 |
| PostgreSQL（`TestPostgresSearch`） | attributes 往返 + GIN 列检索（attr/q/类型/等级/时间/置信度/相机/排序/分页）、租户隔离；快照 bytea+直方图+upsert+list 无图字节+租户隔离；TrackFilter 新字段（track_id/class/from/to/租户隔离）；全 PG 套件通过 |
| 推理颜色属性 | `services/inference/tests/test_attributes.py` 4 项：颜色分类、bbox 取色、保留已有属性、空/坏输入安全；Python 总计 25 项（1 skipped 可选 yolo）；实机推理事件带 `attributes.color`（green/blue/gray 等） |
| 实机联调 | 6 条带 track/属性的事件（trk_p60_a/b/c：person/vehicle/intrusion，红/蓝/红，plate 京A12345）；搜索：`attr.color=red` 4 条、`attr.plate` 2 条、`q=京A12345` 2 条；4 张快照（红/红/蓝/绿块图）；按事件 a2 搜相似：c2=1.0、蓝/绿=0.5；按图搜：红=1.0 排名前二；同行分析：`trk_p60_a` → `trk_p60_b` 重合 20s、最近 3.61m、平均 3.82m；轨迹摘要 a:2 点/60s/1.0m、b:2 点/20s/0.5m |
| 浏览器 E2E | 检索页：attr.color=red → 命中 4 条、属性 chips、缩略图加载、分面；选事件 a2 → 相似结果 3 条（100%/50%/50%）；事件详情：属性 red/helmet:no、80×60 快照显示、同行表 trk_p60_b 20s/3.61m/3.82m（截图） |
| 截图 | `docs/screenshots/p60-search.png`、`p60-similar.png`、`p60-event-detail.png` |
| 回归 | `go test ./...`、`golangci-lint`、`pnpm typecheck/lint/build`、`make smoke` 263/263、CI 6 job、CI 无 ffmpeg 模拟覆盖率 ≥62% |

## 7. 已知限制（P60.0）

- 快照与描述子为轻量经典方法（dHash + 颜色直方图），**不是深度 ReID/embedding 模型**；同形状异色靠直方图区分，
  背景复杂照片的相似度较粗；不同拍摄角度/尺度仅部分鲁棒。真实以图搜图/属性识别（车型、车牌 OCR、
  人体属性）需 GPU 模型（外部依赖，可后续用 P67 VLM 或专用模型替换描述子）。
- 快照存 DB bytea（≤3MB/张、单请求 8MB 上限；列表最多 2000 张参与相似检索）；未做对象存储/缩略图/自动清理。
  快照靠人工上传（事件详情），推理服务目前**不自动截帧上传**；无删除快照 API。
- 颜色属性为 bbox 前景均值 RGB 的粗分类启发式（非训练模型），遮挡/光照/背景会影响；其它属性（车牌、车型）
  由外部检测/人工上报，平台只存储与检索。
- 文本检索为 `ILIKE` 子串（未建全文索引），`attr.*` 为精确等值匹配（大小写不敏感；不支持范围/模糊）；
  `q` 会匹配整个 `payload`/`attributes` JSON 文本（可能命中非预期字段）。
- `facets` 基于最多 5000 条命中；`truncated=true` 时提示缩小范围。分页超过 5000 之后为空。
- 同行分析仅同相机、时间窗 ±300s，依赖检测自带 `track_id` 与世界坐标（fallback 点可能重合使距离为 0）；
  无跨相机关联、无长时轨迹/徘徊分析、无同行关系图谱/告警。
- 轨迹摘要不含 bbox/速度/方向；`track_points` 保留策略沿用既有，未做轨迹清理任务。
