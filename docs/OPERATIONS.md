# 运维手册（P9.0）

面向部署/值班同学：如何在单机或 compose 环境启动、观测、备份、升级与排障。

## 1. 进程与端口

| 组件 | 端口 | 启动 |
|---|---|---|
| API | 8080 | `make dev-api` 或 compose `api` |
| Web 开发服务器 | 5173 | `make dev-web` |
| Web 静态站点（compose） | 8081 | `docker compose up -d --build web` |
| PostgreSQL | 5432 | `make db-up` |
| Prometheus / Grafana | 9090 / 3000 | `make obs-up` |

健康检查：`curl -s http://127.0.0.1:8080/api/health`，期望 `{"status":"ok"}`。
WS 健康：浏览器 DevTools Network → `ws://…/ws`（101）。


### 1.1 本地开发守护（脚本 `scripts/dev-guard.sh`）

重启电脑或进程崩溃后 `http://127.0.0.1:5173` / `:8080` 会消失，用守护脚本一键拉起并持续看护：

```bash
make dev-guard          # 启动 API + Web 并后台守护（每 15s 检查，挂了自动重启）
make dev-guard-status   # 查看三态：API / Web / Guard
make dev-guard-stop     # 停止守护与两个服务
```

- 日志：`$TMPDIR/dtp-guard/{api,web,guard}.log`
- 守护进程本身被系统杀掉后不会自动复活（macOS 后台访问 `~/Documents` 会被 TCC 拦截，
  故未注册 launchd 自启）；重开机后手动执行一次 `make dev-guard` 即可。

## 2. 关键环境变量

| 变量 | 默认 | 说明 |
|---|---|---|
| `AUTH_MODE` | on | 关闭仅用于本机联调 |
| `JWT_SECRET` | dev-secret-change-me | 共享环境必须替换 |
| `DATABASE_URL` | 空（内存） | 生产必须配置 PostgreSQL |
| `BUS_DRIVER` / `BUS_DIR` | jsonl / data/bus | 事件总线持久化 |
| `INGEST_RATE_LIMIT` / `INGEST_BURST` | 0 / 200 | 接入限流 |
| `WS_TRACK_SAMPLE` | 1 | 轨迹广播采样 |
| `HUB_CLIENT_BUFFER` | 256 | 单客户端 WS 队列 |
| `MAX_BODY_BYTES` | 1048576 | 请求体上限 |
| `ACCESS_TOKEN_TTL_SECONDS` | 3600 | access token 有效期 |
| `REFRESH_TOKEN_TTL_SECONDS` | 604800 | refresh token 有效期（7 天） |
| `SITE_CONFIG_FILE` | 空 | 站点/模型配置覆盖 |
| `NOTIFY_*` | 运行时设置 | 通知 webhook 由管理页配置 |


### 2.0 概览缓存（P45）

`OVERVIEW_CACHE_SECONDS`（默认 5，0 关闭）控制 `/api/tenants/{id}/overview` 的 TTL 缓存。
命中率看 `dsh_twin_overview_cache_hits_total / dsh_twin_overview_cache_requests_total`；
需要立即反映最新数据时在请求上加 `?refresh=1`。

### 2.2 事件归档与保留（P51）

设置 `ARCHIVE_RETENTION_SECONDS`（如 7776000 = 90 天）后，后台任务每
`ARCHIVE_INTERVAL_SECONDS`（默认 6 小时）执行一次：导出过期事件为 JSONL 写入产物存储，
成功后删除。手动触发与查看：

```bash
curl -s -X POST localhost:8080/api/admin/archive/run   -H "Authorization: Bearer $TOKEN"
curl -s      localhost:8080/api/admin/archive/status -H "Authorization: Bearer $TOKEN"
```

指标：`dsh_twin_events_archived_total`、`dsh_twin_events_purged_total`。

从归档恢复（幂等，重复执行安全）：

```bash
curl -s -X POST localhost:8080/api/admin/archive/restore \
  -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' \
  -d '{"key":"event-archive-default-20261212T082444Z"}'
```

### 2.3 媒体接入、巡逻与录像（P53–P56）

**环境变量**

| 变量 | 默认 | 说明 |
|---|---|---|
| `MEDIA_DIR` / `MEDIA_LEGACY_HLS` | `data/media` / `../../apps/web/public/hls` | ffmpeg 网关 HLS 输出 / 旧演示流回退目录 |
| `FFMPEG_BIN` / `FFPROBE_BIN` | ffmpeg / ffprobe | 缺失时网关/录像/探测自动降级 |
| `RECORDINGS_DIR` | `data/recordings` | MP4 录像分段根目录（`<cameraID>/<UTC>.mp4`） |
| `RECORDING_SEGMENT_SECONDS` | 60 | 单段时长（测试环境可设 4） |
| `RECORDING_RETENTION_HOURS` | 72 | 自动清理阈值（0=不自动清理） |
| `RECORDING_INDEX_SECONDS` | 10 | 扫描并索引新分段的周期 |
| `ONVIF_TIMEOUT_SECONDS` / `ONVIF_DISCOVERY_SECONDS` | 6 / 2 | ONVIF 请求 / WS-Discovery 默认超时 |
| `GB28181_MEDIA_API` | 空（关闭） | ZLMediaKit HTTP API 基址，例如 `http://127.0.0.1:8080` |
| `GB28181_MEDIA_SECRET` | 空 | ZLMediaKit `api.secret` |
| `GB28181_RTSP_BASE` | `rtsp://127.0.0.1:554` | 对外可达的 RTSP 基址（拼 `/<app>/<stream>`） |
| `GB28181_TIMEOUT_SECONDS` | 5 | 访问媒体网关超时 |

**ONVIF 相机接入**

1. 相机详情 →「视频接入」→「ONVIF 接入」，填写 `http://<相机IP>/onvif/device_service` + ONVIF 账号密码；
2. 点「ONVIF 探测」→ 显示厂商/型号/固件/SN 与媒体 profile 列表（RTSP 地址脱敏）；
3. 选择 profile →「接入所选 profile」→ 平台把 RTSP（含凭据）写入相机源、启动 ffmpeg 网关、保存设备元数据；
4. 需要发现设备时：侧栏「接入」→「扫描 ONVIF 设备」（UDP 3702 组播；跨网段/被拦截时手工填地址）。
   接口：`POST /api/onvif/probe`、`POST /api/onvif/discover`、`POST /api/cameras/{id}/onvif/apply`、
   `GET /api/cameras/{id}/onvif`。

**GB28181（外部信令/媒体网关）**

平台**不内置信令栈**：请部署 [WVP-GB28181-pro](https://github.com/648540858/wvp-GB28181-pro)（注册/心跳/目录/点播/云台/回放）
+ [ZLMediaKit](https://github.com/ZLMediaKit/ZLMediaKit)（媒体），按各自文档完成 GB28181 接入与 ZLM `api.secret` 配置；
然后设置 `GB28181_MEDIA_API`（ZLM HTTP）、`GB28181_MEDIA_SECRET`、`GB28181_RTSP_BASE` 并重启 API。

1. 在 WVP/上级平台对设备发起点播（INVITE），ZLMediaKit 出现 `app/stream` 流；
2. 平台侧栏「接入」→「刷新流与绑定」→ 选择相机 →「绑定并开流」；
3. 平台把 `RTSPBase/app/stream` 采纳为相机源并启动 ffmpeg 网关（后续分屏/录像/回放复用）。

排障：`GET /api/gb28181/streams` 返回 503 → 未配置或 API 不可达；`502 gb28181_gateway_error` → 看 ZLM 返回的 `msg`（常见为 secret 错误）。
流名编号按 `<20位device>_<20位channel>` 规则解析；非标准命名 device_id 留空但流仍可绑定。

**录像与回放（P55）**

- 开启：相机详情 →「视频接入」→「启用录像」（需先配置视频源）；
- 查看：相机详情头部「录像」（最近 24h）或事件详情「录像回放」（告警前后 10s/30s 自动定位）；
- 清理：`POST /api/recordings/purge`（admin，`{before?}` 缺省用保留期）；`retention=0` 时需显式 `before`；
- 注意：录像会转码写盘，长时间开启大量相机请评估磁盘与 CPU（当前无磁盘配额保护）。

**视频巡逻/分屏（P54）**

侧栏「巡逻」：1/4/9/16 分屏；选相机序列保存为预设（布局/停留时长/自动轮播）；「大屏模式」全屏覆盖层。

### 2.4 AI 推理服务（P57）

`services/inference` 是一个可运行的本地 CPU 推理进程（Python 3 + Pillow + numpy + ffmpeg）。
它替代 simulator：抓帧 → 检测 → `POST /api/ingest/detections` → 事件 → 三维。

```bash
python3 services/inference/infer_service.py --api http://127.0.0.1:8080 \
  --username admin --password Admin@123456 --backend motion --interval 2 \
  --port 18090 --cameras cam_001 --verbose
```

- 抓帧优先用相机 `stream_url` 的网关 HLS（`http://<api>/hls/...`），其次相机源（rtsp/hls/file），最后 lavfi 测试源；
- 默认 `motion` 后端（前景/连通域启发式，person/vehicle 两类，**不是训练模型**）；
  `--backend yolo` 需 `pip install ultralytics` 并准备权重（`--yolo-weights`），本机未验证；
- `GET http://127.0.0.1:18090/health`、`/stats`；`POST /detect` 提供通用检测 HTTP 契约；
- 平台侧 `GET /api/inference/status` 查看心跳与外部 provider 健康；`INFERENCE_PROVIDER_URL` 指向
  `http://127.0.0.1:18090` 时额外做 `/health` 探测；心跳超过 `INFERENCE_STALE_SECONDS`（默认 30s）判离线；
- 心跳与 ingest 共用 `INGEST_TOKEN` 保护（配置了则服务要带 `--ingest-token`）；
- 排障：状态卡片「尚未收到心跳」→ 看进程日志与 `--cameras`；`provider 不可达` → 检查 URL/端口；
  相机一直无检测 → 确认相机 `stream_url` 可播、画面确有运动（motion 后端需要帧间变化）。

### 2.5 误报治理（P58）

- **值班员/管理员**：事件详情里点「转待复核」「标记误报」（可填原因）或「确认有效」；误报事件为终态（不可再确认/关闭/派单）。
- **管理员**：侧栏「治理」查看 1/7/14/30 天误报率（按相机×类型）与阈值建议，点「应用建议阈值」；
  或相机详情 → 规则配置 调整「多帧确认 / 确认窗口 / 最短轨迹 / 目标面积 / 时段阈值」。
- 接口：`POST /api/events/{id}/review`、`POST /api/events/{id}/feedback`、`GET /api/events/feedback`、
  `GET /api/events/feedback/stats?days=7`、`GET /api/rules/advice?days=7`、`POST /api/cameras/{id}/rules/apply-advice`。
- 阈值建议（确定性）：复核样本 ≥5 才建议；误报率 >40% 上调 0.10、>20% 上调 0.05、<5% 且 ≥10 复核下调 0.05，
  夹取 0.35–0.90；重复应用基于同一窗口会继续上调至上限，请配合新反馈使用。
- 多帧确认/最短轨迹会延迟事件产生（确认窗口/轨迹秒数），压测或联调时注意按需调回 `confirm_frames=1`。

### 2.6 告警联动预案（P59）

- **管理员**：侧栏「预案」→「新建预案」：选触发条件（事件类型/等级/区域/最低置信度），添加动作节点
  （notify / webhook / order / replay），用连线组成 DAG（无连线=同层并行）；保存后事件入库自动匹配执行。
- 列表卡片可「编辑 / 删除 / 选最近事件后手动运行」；「最近运行」展开可看每节点状态、尝试次数、耗时、输出/错误。
- 接口：`GET/POST /api/playbooks`、`GET/PATCH/DELETE /api/playbooks/{id}`、`POST /api/playbooks/{id}/run`、
  `GET /api/playbooks/runs[?event_id=&playbook_id=&limit=]`、`GET /api/playbooks/runs/{id}`。
- 自动触发：`POST /api/ingest/detections` 创建事件后，异步逐预案匹配并执行（不阻塞 ingest）；
  运行记录持久化 `playbook_runs`，审计 `playbook.run`（auto:true）。
- 排障：看「最近运行」节点 error；Webhook 失败会按 `retries` 重试并写入 error；`replay` 输出 0 segment
  说明该时段没有录像（需先开启相机录像，见 P55）；工单节点复用该事件已有未关闭工单。

### 2.7 目标检索（P60）

- 侧栏「检索」：关键词/类型/等级/状态/区域/相机/时间/置信度/动态属性（`attr.key=value`）；分面 chip 可点击；
  结果卡片含属性 chips 与快照缩略图；「查看详情」跳到事件详情。
- 以图搜图：上传查询图片，或选择最近事件快照 → 相似事件（总分 = 0.5 哈希相似 + 0.5 颜色相似）。
  事件需先有快照：事件详情 → 事件快照 → 上传/替换（PNG/JPEG/GIF ≤3MB）。仅管理员/值班员可上传。
- 事件详情提供「同行轨迹分析」（±30s 同相机，依据 `track_id` 与世界坐标）。轨迹摘要 API：
  `GET /api/tracks/summary?camera_id=&from=&to=&class=&track_id=`。
- 接口：`GET /api/search/events`、`POST /api/search/similar-events`、`POST/GET /api/events/{id}/snapshot`、
  `GET /api/events/{id}/companions`、`GET /api/tracks/summary`。
- 说明：属性 `color` 由推理服务按 bbox 均值 RGB 启发式自动附带（外部检测可上报更多属性）；`q` 为子串匹配；
  颜色/车型/车牌等真实识别模型属外部依赖，当前按接口适配层交付。

### 2.8 设备运维（P61）

- 侧栏「运维」：KPI（在线率/图像异常/录像问题/维保到期/待处理工单）、在线率区域/类型表、质量诊断、录像完整性、维保与设备工单。
- **图像质量诊断**：管理员/值班员点「运行全量诊断（实时取帧）」（需 ffmpeg 与 HLS 直播）；或单路「实时检测」；
  也可「上传样本诊断」（黑屏/模糊/遮挡等离线下线样本）。失败（黑屏/遮挡/白屏/无法取流）自动建 `quality` 工单；
  `GET /api/ops/quality/checks/{id}/sample` 查看被分析帧。ffmpeg 缺失时实时诊断报 503，可改用样本上传。
- **录像完整性**：选 1/6/24/72h → 查看各相机覆盖/缺口；「检查并建单」为 gap/no_data 相机建 `recording` 工单。
  先确保相机已开启录像（`PUT /api/cameras/{id}/recording`）；未开启且无历史段的相机显示 `disabled`（不告警）。
- **维保**：点「编辑」维护相机类型/厂商/保修到期/上次维保/周期；保修 ≤30 天/过期、维保 ≤14 天/逾期会在列表标黄/红；
  「生成到期提醒工单」为这些相机建 `maintenance` 工单（每相机同类去重，手动触发）。
- **设备工单**：`新建工单` 可人工登记 offline/other 等；卡片按钮流转 open→in_progress→resolved→closed/重新打开。
  与事件工单（orders / 工单页签）是两套列表。
- 接口：`GET /api/ops/overview?days=`、`GET /api/ops/maintenance`、`POST /api/ops/maintenance/reminders`、
  `GET/PUT /api/cameras/{id}/maintenance`、`POST /api/cameras/{id}/quality-check`、`GET /api/cameras/{id}/quality-checks`、
  `POST /api/ops/diagnostics/run`、`GET /api/ops/quality/checks/{id}/sample`、`GET /api/ops/recording-integrity`、
  `POST /api/ops/recording-integrity/check`、`GET/POST /api/ops/tickets`、`GET/PATCH /api/ops/tickets/{id}`。
- 权限：读接口 `read`（operator 仅可见区域）；写操作（诊断/维保/工单）`camera.write`（admin/operator）并受相机区域约束。

### 2.9 统计报表（P62）

- 侧栏「报表」：选类型（汇总/事件/人流/车辆/违规/安全考核/设备考核）+ 起止时间 → 「导出 xlsx」下载；
  导出范围按当前用户相机可见范围（operator 仅区域）；大窗口上限 366 天、事件明细最多 20000 条。
- **管理员**：配置「周报 / 月报定时生成与推送」：启用、频率、星期/每月日期（1–28）、小时/分钟（服务器本地时间）、格式
  （generic 含 xlsx base64；feishu 文本）、Webhook URL（留空回退系统通知 webhook）；保存后按 `next_run_at` 调度（调度器 30s 检查一次）；
  点「立即生成并推送」可马上生成周报（近 7×24h）/月报（近 30×24h）并推送。投递记录可下载历史 xlsx。
- 接口：`GET /api/reports/catalog`、`GET /api/reports/xlsx`、`GET/PUT /api/reports/schedule`、`POST /api/reports/schedule/run`、
  `GET /api/reports/runs`、`GET /api/reports/runs/{id}`、`GET /api/reports/runs/{id}/xlsx`（schedule/runs 仅 admin）。
- 注意：调度器随 API 进程运行，**多副本部署会重复触发**（当前 compose 单副本）；停机错过会在重启后补跑一次；
  无 webhook 时仍生成并保存（status=skipped），可在投递记录下载；投递失败保留错误与文件。
- 示例报表：`docs/examples/p62-weekly-report-sample.xlsx`（汇总工作簿 14 表）。
- 飞书模板：文本包含 `[周报]`/`[月报]`、周期、事件/严重/警告/关闭率/设备在线/图像异常/待处理工单与下载链接；
  真正以文件形式发飞书需应用 API（外部集成，未包含）。

### 2.10 第三方集成与 OAuth2（P63）

- **OAuth2 客户端**（管理员，侧栏「第三方」→ OAuth2 客户端）：新建客户端（名称/描述/scopes）→ 一次性显示 `client_id` + `client_secret`
  （secret 只存 SHA-256，丢失只能轮换）；`轮换密钥` 会返回新 secret 并撤销旧令牌；`撤销令牌`/`停用`/`删除` 立即使令牌失效。
  第三方换取令牌：`POST /oauth/token`（`grant_type=client_credentials&client_id=…&client_secret=…[&scope=…]`，或 Basic 认证）→ Bearer token（默认 3600s）。
- **开放 API**（`Authorization: Bearer <OAuth access token>`，JWT 不可用）：`GET /api/open/v1`（发现）、`/api/open/v1/events`、`/events/{id}`、
  `/cameras`（脱敏）、`/stats/summary?days=7`、`POST /api/open/v1/detections`（OAuth 版 ingest）。scope：`events:read`、`cameras:read`、`stats:read`、`ingest:write`。
- **集成适配器**（管理员）：新建适配器（消防/门禁/广播/EAM/MES/通用）→ 填 Webhook URL、可选 secret（留空自动生成，仅一次显示）、
  事件类型/等级过滤、超时、最多尝试次数、退避秒、签名头；`测试投递` 用最新事件同步投递一次；`轮换密钥`；`停用/启用`；`删除`（历史投递保留）。
  事件入库会异步投递到匹配的已启用适配器。
- **签名验证**（接收方）：`X-DTP-Timestamp` + `.` + 原始请求体，用共享 secret 做 HMAC-SHA256，`X-DTP-Signature: sha256=<hex>`；
  同时有 `X-DTP-Delivery-ID`（同一次投递所有重试相同，可幂等去重）、`X-DTP-Adapter`、`X-DTP-Event-ID`；重试失败可在投递记录查看 attempts/http/error。
- **投递记录**：按事件 ID 过滤；每条含状态/适配器/触发方式(auto|manual)/尝试次数/HTTP/耗时/错误/响应片段；`GET /api/integrations/deliveries`。
- 接口：`/oauth/token`、`/api/oauth/clients*`、`/api/open/v1/*`、`/api/integrations/adapters*`、`/api/integrations/deliveries`。
- 说明：适配器 secret 明文存 DB（出站签名需要；列表不返回）；仅出站 webhook、无厂商 SDK；自动投递为内存 goroutine（进程退出可能丢在途）；
  `make smoke` 前若有启用的适配器，可临时停用以免 smoke 事件触发外部投递（CI 新库无适配器）。

### 2.11 安全合规（P64）

- **结构化日志**：默认 JSON 写 `data/logs/api.log`（相对 API 工作目录）+ stdout；`LOG_FORMAT/LOG_LEVEL/LOG_MAX_MB/LOG_MAX_BACKUPS/LOG_CONSOLE` 配置；
  按大小轮转（默认 20MB × 5 份，`api.log.1…5`）；`log.Printf` 经 StdAdapter 也进入同一 JSON 流；请求日志含 `request_id`（回显/生成 `X-Request-ID`）、method/path/status/duration_ms/tenant/user。
- **审计留存**：`AUDIT_RETENTION_DAYS=180`（默认）、`AUDIT_RETENTION_INTERVAL_SECONDS=21600`；启动即跑一次 + 定时清理早于 cutoff 的审计记录，每租户写 `audit.retention`；
  手动：`POST /api/admin/audit/retention/run`；查看：`GET /api/admin/audit/retention`（admin）。多副本部署会重复执行（单副本假设）。
- **水印/截屏追溯**：合规页可改模板（默认 `{tenant} · {user} · {time} · {trace}`）；登录后全屏半透明水印；顶栏「截屏留痕」/合规页按钮生成 `trc_…` 并写入 `screen_traces` + `screen.trace` 审计；
  xlsx 每表页脚 + 「说明」导出水印 + `X-DTP-Trace/X-DTP-Watermark` 响应头；CSV 仅响应头（表头不变）；水印关闭时不生成 trace/页脚。
- **脱敏**：合规页配置字段（默认 plate/phone/id_card）与角色（默认 viewer/operator/oauth，前后各保留 2 位）；admin 始终原文；搜索 facets 也脱敏；
  自动周报/月报与通知 webhook 不脱敏。
- **Alertmanager**：`make obs-up`（profiles obs/full）启动 alertmanager（9093）+ prometheus；`deploy/observability/alertmanager.yml` 的 Bearer 需替换为 `ALERT_WEBHOOK_TOKEN`；
  Alertmanager → `POST /api/alerts/alertmanager` → 按「设置 → 通知」webhook/格式逐条投递（feishu 模板或 generic JSON）、失败重试、写通知日志（kind=alert）与 `alert.webhook` 审计；
  通知未启用时 skipped；`GET /api/notifications` 可见 alert 记录。
- **依赖/合规文档**：`docs/security/sbom-cyclonedx.json`（`bash scripts/sbom.sh`）、`docs/security/DEPENDENCY_SCAN.md`（`bash scripts/dep_scan.sh`，`STRICT=1` 可作门禁）、
  `docs/security/SECURITY_FINDINGS_P64.md`（Go 标准库 6 项待升级工具链；pnpm audit 版本映射误报）、`docs/security/MLPS_SELF_ASSESSMENT.md`（等保三级自评，非测评结论）。
- 合规总览：`GET /api/compliance/overview`（admin）；侧栏「合规」页集中配置与执行。

### 2.12 Kubernetes / Helm 部署（P65）

- Chart：`deploy/helm/digital-twin-platform`（`values.yaml` 全栈默认；`values-local.yaml` 单节点单副本+PVC；`values-prod.yaml` 生产示例：3 副本起/HPA 3–10/PDB minAvailable=2/Ingress+TLS/existingSecret）。组件：api（HPA+PDB+探针+迁移环境）、web/nginx（ConfigMap 反代）、PostgreSQL StatefulSet、MinIO、Prometheus、Alertmanager（webhook→`/api/alerts/alertmanager`，Bearer token 一致）、Grafana（datasource+dashboard）、Ingress、迁移 Job、helm test。
- 校验（无需集群）：`bash scripts/k8s_drill.sh render` 或 `make k8s-render`（helm lint + 4 场景 template（default 28 / local 29 / prod 31 / external 10 资源）+ kubeconform strict 1.30 + 结构检查 + compose config）；需 helm 3.16+，kubeconform/PyYAML 可选（CI 安装）。报告 `docs/DEPLOY_DRILL_REPORT.md`。
- 集群部署：先构建并推送/加载镜像（本地 tag `local`），`make k8s-deploy K8S_VALUES=deploy/helm/.../values-local.yaml`（= `helm upgrade --install dtp ... -f values-local.yaml -n dtp --create-namespace --wait`）；`make k8s-status`；`RUN_SMOKE=1 make k8s-smoke`（端口转发 18080/18081 + health + admin 登录 + smoke）；`make k8s-rollback [REVISION=n]`；`make k8s-down`（PVC 保留）。
- 访问：`kubectl -n dtp port-forward svc/dtp-web 8081:80`（本地演示 admin/Admin@123456）；Grafana/Prometheus/Alertmanager 端口转发见 `helm install` 的 NOTES 或 `docs/DEPLOY_K8S.md`。
- 迁移：`api migrate` 子命令（`cmd/server/main.go`）；chart Job `<fullname>-migrate-<rev>` 为 helm hook `post-install,post-upgrade`（`args: ["migrate"]`，envFrom api config+secret，OnFailure，backoffLimit 6）；API 启动也会在 advisory lock 下自动迁移（幂等兜底）。回滚不回退 schema（前向兼容），破坏性迁移用备份恢复。
- 生产注意：务必 `secrets.existingSecret`（keys：JWT_SECRET/INGEST_TOKEN/ALERT_WEBHOOK_TOKEN/DATABASE_URL/POSTGRES_PASSWORD/MINIO_ROOT_PASSWORD/GRAFANA_ADMIN_PASSWORD/S3_SECRET_KEY）；`observability.alertmanager.webhookToken` 必须=Sekret 的 ALERT_WEBHOOK_TOKEN；外部 DB/S3：`postgres.enabled=false`+`externalDatabase.*`、`minio.enabled=false`+`exports.s3.*`；替换 values-prod 的镜像/域名/TLS/storageClass。
- 限制：有状态/观测组件单副本无 HA；多副本 API 无共享事件总线与本地媒体（HPA 适合 REST+S3 导出；严格实时跨副本用单副本/`values-local.yaml`），未含推理服务 Deployment（用 `api.env.INFERENCE_PROVIDER_URL`）；未含 NetworkPolicy/PSA/mTLS/反亲和；本机无集群 → 实机 deploy/smoke/rollback 需在目标集群执行。
- compose 仍用于本地开发（修复重复 minio/minio-data 键后 `docker compose config` 通过）；K8s 部署用 chart。

### 2.13 移动端使用（P66）

- 手机（≤900px）打开 Web 即自动进入移动布局：顶栏精简（品牌/连接状态/头像）；底部导航 **概览 / 事件 / 视频 / 菜单**；隐藏 3D 场景与桌面侧栏。
- **事件与告警确认**：底部「事件」→ 事件流（含每条「确认」快捷按钮）→ 点事件打开全屏处置页（确认 / 关闭事件 / 派单 / 录像回放 / 转待复核 / 标记误报 / 确认有效 / 创建工单），✕ 关闭；只读 viewer 仍只读。
- **视频预览**：底部「视频」→ 相机条选择（6 台可见相机，状态点）→ HLS 直播，支持重连/全屏/查看事件流；默认选首个在线相机或当前选中相机。
- **概览**：底部「概览」→ 事件统计（总数/严重/涉及相机/等级/类型/TOP5/小时分布）。
- **菜单**：底部「菜单」→ 底部抽屉列出全部 20 项功能（按角色过滤）+ 截屏留痕 + 退出登录；选择后抽屉关闭并切换。
- 验收脚本：`python3 scripts/mobile_check.py`（静态契约，CI）；本地 E2E：`python3 scripts/mobile_e2e.py --base http://127.0.0.1:5173 --out docs/screenshots`（需 Chrome + websocket-client + 演示事件/HLS）；截图 `docs/screenshots/p66-*.png`。
- 限制：手机不提供 3D 场景/测距/巡逻轨迹；密集桌面面板（报表/合规/第三方等）可按原布局滚动，未专项重排；真实 iOS/Android 未验证；详见 `docs/API_P66.md` §9。

### 2.14 VLM 增强（P67）

- 配置（环境变量，改后重启 API）：`VLM_PROVIDER=auto|mock|openai`（默认 auto）、`VLM_BASE_URL`（OpenAI 兼容根，含 `/v1`）、`VLM_API_KEY`、`VLM_MODEL`、`VLM_TIMEOUT_SECONDS=30`、`VLM_MAX_TOKENS=600`、`VLM_TEMPERATURE=0.2`。
  `auto` 且 base+model 均配置 → OpenAI 兼容；否则 mock（无需密钥、离线可用）。`GET /api/ai/status` 查看当前 provider/model/能力（不返回 key）。
- **事件 AI 复核**：事件详情 → 「VLM 智能复核」→「AI 复核」；有事件快照（详情 → 快照上传）时会把图片发 VLM，否则仅元数据。结果（verdict/置信度/描述/依据/建议/tags，是否用快照、provider/model、耗时）展示并落库 `event_vlm_reviews`，
  事件详情自动加载最近一次；**不会自动修改事件状态**（仍用确认/关闭/标记误报等按钮人工处置）。`POST /api/ai/events/{id}/review`、`GET /api/ai/events/{id}/reviews?limit=10`。
- **自然语言检索**：检索页「自然语言检索 · AI 意图解析」输入如 `最近2小时 严重 蓝色车辆 CAM-001`、`昨天 已关闭 的烟雾` → 解析 chips/说明并回填下方筛选执行检索；
  `POST /api/ai/search-intent {query, execute?, limit?}`（execute 默认 true 供 API 消费；前端传 execute=false 后回填走既有 `/api/search/events`）。mock 支持类型/等级/状态/相对时间/相机/颜色/车牌/attr/引号；
  OpenAI 兼容模型由 prompt 解析并清洗枚举/可见相机/时间。
- 审计：`vlm.review`、`vlm.search_intent`；通知/工单/事件状态不自动触发。数据保留随租户删除，无自动清理（后续治理）。
- 安全/合规：快照会发送到外部 VLM（若配置 OpenAI 兼容 endpoint）→ 评估个人信息/数据出境/供应商协议；API key 仅 env/Secret、不落日志/接口；`VLM_BASE_URL` 可指向内网 vLLM/Ollama。
- 故障排查：`502 vlm_error` → 看 API 日志/上游可达性/模型名/key/超时；JSON 解析失败 → 模型需严格按提示输出 JSON（或换模型）；回退 mock：`VLM_PROVIDER=mock` 或清空 base/model 后重启。
- 限制见 `docs/API_P67.md` §6（无真实外部 VLM 实测/同步调用/mock 非视觉/仅单快照/无写回/历史无清理/viewer 可触发等）。

### 2.15 三维资产管线与标定验证（P68）

- **资产导入**（管理员，侧栏「资产」或 `POST /api/scene/assets`）：上传 GeoJSON（Polygon/MultiPolygon）/ OBJ（v/f）/ 简化 DXF（闭合 LWPOLYLINE/POLYLINE）；选择 kind、默认高度、CAD 图层高度（JSON）、是否立即应用。
  服务端转 glTF 2.0（内嵌 buffer）+ LOD/实例化提示并落库 `scene_assets`；返回元数据/对象数/三角形/包围盒/`gltf_url`。样例：`docs/examples/assets/`（`sample_buildings.geojson`、`sample_prop.obj`、`sample_floorplan.dxf`、`sample_wgs84.geojson`）。
- **应用与场景**：`POST /api/scene/assets/{id}/apply {applied, transform?}`；已应用资产自动合并到 `GET /api/site` models（URL `/api/scene/assets/<id>/model.gltf?tenant=<tenant>`，公开读取供 GLTFLoader）→ **刷新页面**后 3D 场景加载；`GET /api/scene/config` 查看 site+assets+hints+conventions；取消应用/删除即时从 `/api/site` 移除。
- **LOD/实例化**：响应含 `lod_hints`（L0≤150m full / L1≤450m box_proxy / L2≤1200m bounds_box）与 `instancing_hints`（同几何签名分组）；当前为建议，渲染器仍加载完整几何（后续引擎可切换 InstancedMesh/LOD）。
- **标定验证**：`python3 scripts/calibration_validate.py --cases docs/examples/calibration_cases.json --out docs/CALIBRATION_REPORT.md [--api http://127.0.0.1:8080 --token "$TOKEN"] --check`；
  用例含干净/含噪/离群负向对照/已存矩阵；输出 RMSE/Max/P95 与阈值、结论；`--api` 追加实机相机已存标定状态（RMSE/Max/点数/求解时间/PASS/WARN/未标定）。Go 侧 `go test ./internal/calib/ -run TestCalibrationCasesRegression` 用同一 cases 回归；CI 运行脚本 `--check`。
- 写入标定：`POST /api/calibration/solve {camera_id, points}` → `PUT /api/cameras/{id}/calibration {matrix, rmse, max_residual, points_count}`（既有 P1 API；需 calibration 权限）。实机当前 CAM-001 ≈0.0001m / CAM-002 ≈0.118m（5 点）；其余未标定。
- 限制：仅上述简化格式；孔洞忽略/凹多边形近似/单材质无纹理；LOD/实例化仅建议未自动；无减面/异步/版本/配额；公开 model URL；transform 仅 API；标定用例合成非实拍、单应平面、阈值启发式、报告手动生成；详见 `docs/API_P68.md` §7。

### 2.16 最终交付与最终验收（P69）

- **交付文档入口**：`README.md`「最终交付文档（P69）」/ `docs/README_MAP.md` §4：用户手册、速查卡、培训（讲师手册/幻灯片/任务卡/测验）、试运行方案+报告模板、PoC 报告、验收指标实测表、缺口关闭矩阵、上线安全清单、最终验收报告。
- **最终验收脚本**：`bash scripts/final_acceptance.sh`（需要 API :8080 与 Web :5173 运行、本机 go/pnpm/helm/kubeconform/docker；默认 `RUN_SMOKE=1`）。依次执行：API/Web 健康、`go test ./...`、golangci-lint、`pnpm typecheck/lint/build`、推理单测、mobile_check、calibration_validate --check、k8s_drill render（helm lint+4 场景+kubeconform）、compose config、`make smoke` → 报告 `artifacts/final/FINAL_ACCEPTANCE_REPORT.md`（日志同目录 `commands.log` + 各检查 `.log`）；全部 PASS 退出 0。`RUN_SMOKE=0` 可跳过 live smoke。
- **验收结论**：软件侧通过（本地 13/13 检查、smoke 263、CI 7 job、覆盖率 65.2%、Helm 98/98）；正式上线有条件（`docs/GAP_CLOSURE_MATRIX.md` §3 外部依赖 + `docs/SECURITY_CHECKLIST.md` 必须项 + 试运行签字）。
- **上线前**：按 `docs/SECURITY_CHECKLIST.md` 逐项核对并签字（改密/密钥轮换/TLS/反代/网络/备份恢复/SIEM/等保/工具链升级）；按 `docs/PILOT_PLAN.md` 执行试运行并用 `PILOT_REPORT_TEMPLATE.md` 出报告；外部待办：现场真机、GPU 模型、集群部署、Go ≥1.26.12 升级复扫。
- **回退**：`git revert`/镜像回滚；K8s `bash scripts/k8s_drill.sh rollback`；DB 用 `scripts/backup.sh` 备份恢复；发布前 `bash scripts/final_acceptance.sh` 回归。
- 限制/未做项：完整 OpenAPI 3 规范、调度器多副本唯一性、MFA/SSO、PWA/离线/推送、真实集群/备份恢复演练（详见 `docs/GAP_CLOSURE_MATRIX.md` §3）。

### 2.1 多副本产物存储（P44）

默认导出产物写在本地 `EXPORT_DIR`。多副本部署有两种共享方式：

| 方式 | 配置 | 适用 |
|---|---|---|
| 共享目录 | 所有副本 `EXPORT_DIR` 指向同一 NFS/SMB/绑定挂载路径 | 单机多容器、同机房 |
| **对象存储**（推荐） | 设置 `EXPORT_S3_BUCKET` 等（见 `deploy/.env.example`） | 跨主机/跨可用区 |

```bash
make s3-up     # 本地 MinIO（:9000），供开发验证
```

配置后启动日志会打印 `api: export artifacts backend=s3:<bucket>/<prefix>`；
`GET /api/tenants/{id}/overview` 的 `exports.artifacts` 字段也会显示当前后端。

## 3. 观测

- 指标：`GET /metrics`（Prometheus 文本）。关键指标：
  - 业务：`dsh_twin_events_total`、`dsh_twin_cameras_online`、`dsh_twin_orders_total`、`dsh_twin_escalations_total`
  - 链路：`dsh_twin_ws_frames_total`、`dsh_twin_ws_dropped_total`、`dsh_twin_track_points_written_total`
  - 限流/通知：`dsh_twin_ingest_rejected_total`、`dsh_twin_notifications_total{result}`
  - 总线：`dsh_twin_bus_published_total`、`dsh_twin_bus_lag`
- 多租户指标（P35）：`dsh_twin_tenant_requests_total{tenant}`、`dsh_twin_tenant_ingest_total{tenant}`、
  `dsh_twin_tenant_cameras_online{tenant}`、`dsh_twin_tenant_quota_exceeded_total{tenant,dimension}`、
  `dsh_twin_export_jobs_purged_total`。
- 告警：`deploy/observability/alerts.yml`（API down、无在线相机、WS 丢帧、总线积压、通知失败、限流、升级激增；
  P35 新增租户配额频繁触发、租户无在线相机、租户 ingest 静默、租户请求突增）。
- 看板：`make obs-up` → http://127.0.0.1:3000（admin/admin 首次登录改密）；看板含「多租户」分组的租户筛选变量。
  - Grafana 由 `deploy/observability/grafana-provisioning/` 自动配置数据源与看板（无需手工导入）。
  - 端口被占用时可用 `PROM_PORT=19090 GRAFANA_PORT=13000 make obs-up` 覆盖；国内网络可用
    `PROM_IMAGE=docker.m.daocloud.io/prom/prometheus:latest GRAFANA_IMAGE=docker.m.daocloud.io/grafana/grafana:latest`。
  - 开发环境（API 跑在宿主机）时 Prometheus 的 `api:8080` 目标会显示 down，属预期；`ApiDown` 告警改按
    「整个 job 无存活实例」判定，不会误报。

### 3.1 租户告警处置（P35）

| 告警 | 处置 |
|---|---|
| `TenantQuotaExceeded` | 查看 `PATCH /api/tenants/{id}` 的 `limits` 是否过小；确认是正常业务增长还是客户端重试风暴（`dsh_twin_tenant_requests_total` 曲线）。 |
| `TenantNoOnlineCameras` | 该租户有请求但在线相机为 0：检查采集端推流、`dsh_twin_tenant_ingest_total` 是否同时归零。 |
| `TenantIngestSilent` | 有 API 流量却 15 分钟无 ingest：检查 ingest 客户端 token/网络，或摄像头 RTSP 断流。 |
| `TenantRequestSpike` | 确认是否压测；如是生产异常客户端，用 `INGEST_RATE_LIMIT` 或租户 `ingest_qps` 限额止血。 |

## 4. 备份与恢复（PostgreSQL）

```bash
# 备份（默认写入 backups/twin-<时间>.dump）
make db-backup
# 或指定路径
./scripts/backup.sh backups/manual.dump

# 恢复（破坏性，先停 API）
docker compose -f deploy/docker-compose.yml stop api   # 或 kill 本地 API 进程
make db-restore DUMP=backups/twin-20261110-093000.dump
docker compose -f deploy/docker-compose.yml start api
```

- 容器名/用户/库可用 `PG_CONTAINER`/`PG_USER`/`PG_DB` 覆盖（compose 与本机容器一致默认 `dtp-postgres`）。
- 备份为 `pg_dump -Fc` 自定义格式；恢复使用 `pg_restore --clean --if-exists`。
- 迁移在 API 启动时自动幂等重放（`migrations/*.sql` 全部 `IF NOT EXISTS`），恢复旧备份后启动 API 会补齐新列/表。

内存模式不持久化业务数据（重启回到种子），仅用于演示/联调。

## 5. 升级

1. `git pull` + `make build-api && make build-web`（或 compose `up -d --build`）。
2. 迁移在 API 启动时自动执行（`migrations/*.sql` 幂等）。
3. 升级前备份数据库；升级后验证 `/api/health`、登录、相机列表、事件流。
4. 回滚：切回上一个 commit + 镜像 tag，恢复数据库备份（迁移只增列/建表，向后兼容）。

## 6. 常见故障

| 现象 | 排查 |
|---|---|
| 登录 401 | 用户被停用/密码变更；管理员在「用户」页确认 `active` |
| 会话频繁掉线 | 检查是否被强制下线/改密（token 版本变更）；内存模式重启会清空 refresh 会话（需重新登录） |
| 相机为空 | 数据级权限（用户 areas）或相机全部离线 |
| 事件不上图 | WS 断连（顶栏指示器）、`event` 帧被采样丢弃、权限过滤 |
| 轨迹闪烁/缺帧 | `WS_TRACK_SAMPLE` 过大或 `HUB_CLIENT_BUFFER` 过小，查看 `ws_dropped_total` |
| 通知不发送 | 管理页通知设置未启用/URL 错误；查 `/api/notifications` 投递记录 |
| ingest 429 | 触发 `INGEST_RATE_LIMIT`，看 `ingest_rejected_total`，调高或扩容 |
| 升级不触发 | 升级设置是否启用、严重级别匹配、扫描周期 15s |
| 总线告警 | `GET /api/bus/status` 看 lag；必要时回放或检查磁盘 |

## 7. HTTPS 与证书

- 模板：`deploy/nginx-tls.conf`（80→443 跳转、HSTS、TLS1.2/1.3、静态站点 + `/api`/`/ws`/`/hls` 反代）。证书挂载到 `/etc/nginx/certs/fullchain.pem` 与 `privkey.pem`。
- 自签（内网演示）：`openssl req -x509 -nodes -newkey rsa:2048 -days 365 -keyout privkey.pem -out fullchain.pem -subj "/CN=dtp.local"`。
- Let's Encrypt：域名解析到本机后 `certbot certonly --standalone -d <domain>`，把 `/etc/letsencrypt/live/<domain>/{fullchain,privkey}.pem` 挂载到上述路径；续期用 cron/systemd timer。
- 反代后客户端 IP 通过 `X-Forwarded-For` 传递（登录防爆破按该 IP 计数）。
- 生产建议：只暴露 443；`/metrics` 与 `/api/audit*` 限制到运维网段；开启 WAF/限流。

## 8. PostgreSQL 验证清单（P17）

```bash
# 1) 启动 PostGIS（本机 5432 被占用时换端口即可；镜像源可配）
docker run -d --name dtp-postgres \
  -e POSTGRES_USER=twin -e POSTGRES_PASSWORD=twin -e POSTGRES_DB=twin \
  -p 127.0.0.1:55432:5432 -v dtp-pgdata:/var/lib/postgresql/data \
  docker.m.daocloud.io/postgis/postgis:16-3.4

# 2) 以 Postgres 存储启动 API（迁移自动应用）
cd services/api && go build -o bin/api ./cmd/server
PORT=8081 AUTH_MODE=on JWT_SECRET=dev-secret-change-me \
  DATABASE_URL='postgres://twin:twin@127.0.0.1:55432/twin?sslmode=disable' ./bin/api

# 3) 全量验证（幂等，可重复跑）
API_BASE=http://127.0.0.1:8081 bash scripts/smoke.sh

# 4) 存储契约集成测试（需独立测试库，避免污染）
docker exec dtp-postgres psql -U twin -d twin -c 'CREATE DATABASE twin_test;'
PG_TEST_URL='postgres://twin:twin@127.0.0.1:55432/twin_test?sslmode=disable' \
  go test ./internal/store/ -run TestPostgresContract -v

# 5) 重启持久化 + 备份恢复演练
./scripts/backup.sh backups/drill.dump
# 修改数据后：
kill <api-pid> && ./scripts/restore.sh backups/drill.dump
# 再启动 API 应恢复备份时数据
```

说明：PostGIS 官方镜像在 arm64 上以 amd64 模拟运行（`platform` 警告），功能验证不受影响；生产建议使用原生架构镜像或托管数据库。

## 9. 错误语义约定（P22）

所有存储与认证实现统一使用 `model` 包中的哨兵错误，避免调用方按具体实现比较失效：

| 哨兵 | 含义 | 别名 |
|---|---|---|
| `model.ErrNotFound` | 资源不存在（相机/事件/工单/用户/路线/计划…） | `store.ErrNotFound`、`auth.ErrUserNotFound` |
| `model.ErrConflict` | 唯一性冲突（用户名重复等） | `store.ErrConflict`、`auth.ErrUsernameTaken` |

- API 层统一使用 `store.IsNotFound(err)` / `store.IsConflict(err)`（内部为 `errors.Is`，支持包装错误）。
- 新增存储实现时：返回 `model.ErrNotFound`；可通过 `go test ./internal/store -run Sentinel` 校验契约。
- 不要再用 `err == store.ErrNotFound` 之类的直接比较。

## 10. 安全清单

- 替换 `JWT_SECRET` 与种子账号口令；关闭演示账号或改密。
- 生产启用 HTTPS（nginx/网关），限制 `/metrics` 访问。
- 定期轮换 webhook 密钥；审计日志（`/api/audit`）留存。
- 数据库与备份加密存储；最小权限账号。
