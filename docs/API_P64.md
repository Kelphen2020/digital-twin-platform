# P64.0 变更（安全合规加固：结构化日志与轮转 · 审计 180 天留存 · 水印与截屏追溯 · 脱敏 · Alertmanager 通知闭环 · SBOM/依赖扫描 · 等保自评）

> 路线图 P64。交付：结构化应用日志与大小轮转、审计日志 180 天留存任务、Alertmanager → 平台 → 通知（含飞书模板）闭环、
> 屏幕/导出水印与截屏追溯码、敏感属性脱敏配置、SBOM 与依赖扫描脚本、等保 2.0 三级自评对照表；全部附单测/实机证据。

## 1. 结构化应用日志与轮转（`internal/applog`，P64.0）

- 基于标准库 `log/slog`：`LOG_FORMAT=json`（默认）或 `text`，`LOG_LEVEL`（debug/info/warn/error，默认 info），
  `LOG_FILE=data/logs/api.log`（默认，工作目录下；`services/api/data/logs/api.log`），`LOG_MAX_MB=20`，`LOG_MAX_BACKUPS=5`，
  `LOG_CONSOLE=true`（同时输出到 stdout，dev-guard 日志可见）。
- **大小轮转** `RotatingWriter`：写入前检查 `size+len(p) > maxBytes` → 关闭、`api.log.N` 依次后移、`api.log → api.log.1`、
  新开文件；仅保留 `maxBackups` 份历史（更旧删除）；进程重启时按现有文件大小继续计数；目录自动创建；并发安全（mutex）。
- **旧 `log.Printf` 迁移**：`applog.Install(logger)` 将标准库 `log` 输出改为 `StdAdapter`，每一行包装为 `{"level":"INFO","msg":"<原行>","component":"stdlib"}`，
  所有历史日志进入同一 JSON 流（不改动各模块的 log 调用）。
- **请求日志**：`Server.requestLogging`（`Handler` 外层中间件，`SetLogger` 注入）为每个 HTTP 请求输出一行 `msg="http_request"`：
  `request_id, method, path, status, duration_ms, bytes, tenant, user, remote, user_agent`；`/api/health`、`/metrics` 记为 DEBUG（默认 info 级别不打印），
  其余 INFO；`X-Request-ID` 请求头回显或自动生成 `req_…`；WebSocket `/ws` 直接透传（不包裹 ResponseWriter，保留 Hijacker）。
  `user` 为用户名；OAuth 开放 API 为 `oauth:<client_id>`；匿名 webhook 为空。actor 经 context holder 从 `authenticate` 回传。
- 启动日志：`api: structured logging enabled (format=… file=… max_mb=… max_backups=…)`；应用日志样例见
  [`docs/examples/p64-api-log-sample.jsonl`](./examples/p64-api-log-sample.jsonl)（实机 JSON 行，request_id/path/status/tenant/user）。
- 测试：`internal/applog/applog_test.go`（轮转/备份上限/重开大小/JSON 字段/StdAdapter/Install/回退/文本格式）；`TestRequestLogging`（
  X-Request-ID、健康检查 DEBUG、登录请求 user=admin、OAuth user=oauth:client）。`/ws` 行为由既有 WebSocket 测试回归覆盖。

## 2. 审计日志 180 天留存任务

- 环境变量：`AUDIT_RETENTION_DAYS=180`（默认 180，范围 1–3650）、`AUDIT_RETENTION_INTERVAL_SECONDS=21600`（默认 6 小时）。
- 后台：`SetAuditRetention(days, interval)` + `StartAuditRetention(ctx)`（`cmd/server` 启动后立即执行一次，之后按间隔 ticker）→
  `RunAuditRetention(ctx, now)`：`cutoff = now − retention_days×24h`；遍历租户 → `PurgeAuditBefore(tenantCtx, cutoff)`（PG：`DELETE FROM audit_log WHERE tenant_id=$1 AND at < $2`；
  内存：过滤）；每租户写入系统审计 `audit.retention`（cutoff/purged/retention_days）；记录 `last_run_at/last_cutoff/last_purged/last_tenants`；
  结构化日志 `msg="audit_retention"`。
- API（admin）：`GET /api/admin/audit/retention` → `{item:{retention_days, interval_seconds, cutoff, last_run_at?, last_cutoff?, last_purged?, last_tenants?}}`；
  `POST /api/admin/audit/retention/run` → 立即执行 `{item, result:{at, cutoff, purged, tenants}}`，另写 `audit.retention.run`。
- 删除逻辑：仅删除 `at < cutoff` 的记录（当前日志仍保留；`audit.retention` 条目本身为新建、不会被删）；租户隔离；不影响通知日志/导出等其它表。
- 说明：正式等保要求的“审计记录保存不少于 6 个月”由本任务保证平台留存 180 天；外部 SIEM/WORM 归档由运维负责。
- 测试：`TestAuditRetention`（默认 180 天：200 天前删除、100/40/2 天前保留；30 天配置后 40/100 天前删除、2 天前保留；ticker 30ms 自动删除 5 天前条目；
  viewer 403；`audit.retention`/`audit.retention.run` 审计）；`TestPostgresComplianceRetentionAndTrace`（PG 租户隔离、边界）。

## 3. 水印与截屏追溯

- 设置（settings 键 `watermark`，租户级）：`{enabled, text}`，默认 `{enabled:true, text:"{tenant} · {user} · {time} · {trace}"}`；
  模板变量 `{tenant}`（租户 id）、`{user}`（用户名）、`{time}`（服务器本地 `YYYY-MM-DD HH:mm:ss`）、`{trace}`（截屏/导出追溯码，未生成时为 `—`）。
  - `GET /api/settings/watermark`（read）→ `{item, template_vars}`；`PUT /api/settings/watermark`（admin）：启用时 text 必填、≤200 字符；审计 `settings.watermark.put`。
- **屏幕水印**：`WatermarkOverlay.vue` 固定全屏覆盖层（`pointer-events:none`、`z-index:99999`、旋转平铺、半透明、不拦截操作），登录后显示；
  水印文本随 {@time} 每秒更新；点顶栏「截屏留痕」或合规页「截屏留痕（生成追溯码）」→ 生成 `trc_…` 并显示在屏幕水印中。
  （未登录的登录页不显示水印、也不请求设置接口——避免 401 处理器误登出。）
- **截屏追溯**：迁移 `030_p64_compliance.sql` 新增 `screen_traces(code PK, tenant_id, actor, path, note, user_agent, created_at)`；
  `POST /api/watermark/traces`（read；`{path?, note?}`）→ 201 `{item, watermark}`；`GET /api/watermark/traces/{code}`（read，租户内）→ `{item}`；
  写审计 `screen.trace`（resource=code，detail path/note/watermark）。水印中的 trace 码可反查“谁在何时从何路径截图”。
  - 导出（xlsx/CSV）也会自动生成一条 `trc_…` 记录（note=`report:<type>` / `export:events.csv` / `export:audit.csv`），审计 `screen.trace`。
- **导出水印**：
  - xlsx：每张工作表打印页脚居中水印（OOXML `<headerFooter><oddFooter>&amp;C…</oddFooter></headerFooter>`，openpyxl `ws.oddFooter.center.text` 可读）；
    「说明」sheet 增加行 `导出水印 | <文本>`；报表导出响应头 `X-DTP-Trace: trc_…`、`X-DTP-Watermark: <url.QueryEscape(文本)>`；
    `report.export` 审计 detail 增 `watermark_trace`；周报/月报自动生成使用 `{tenant}/{user:"system"}/{time}/{trace:"scheduled"}` 水印。
  - CSV（`/api/stats/events.csv`、`/api/audit/export`）：响应头 `X-DTP-Trace` / `X-DTP-Watermark`（不改 CSV 表头/行，保持兼容）；
    生成截屏追溯记录 + 审计。
  - 水印关闭时：不生成 trace、不写页脚/响应头，保持原行为。
- 测试：`TestWatermarkMaskingAndScreenTrace`（默认设置/校验/审计、trace 创建与查询、xlsx 页脚/说明/响应头、viewer 导出 vs admin、CSV 响应头不破坏表头、
  水印关闭行为由 `issueExportWatermark` 分支覆盖）；`TestSheetFooterWatermark`（XML 转义、`&C` 格式）；openpyxl 实机校验页脚。

## 4. 敏感属性脱敏

- 设置（settings 键 `masking`）：`{enabled, fields:[...], roles:[...], keep_prefix, keep_suffix}`；
  默认 `enabled=true, fields=["plate","phone","id_card"], roles=["viewer","operator","oauth"], keep_prefix=2, keep_suffix=2`。
  - `GET /api/settings/masking`（read）→ `{item, available_fields:[plate, phone, id_card, name, address], roles:[viewer, operator, oauth]}`；
  - `PUT /api/settings/masking`（admin）：字段 `[a-z0-9_-]{1,40}`（小写去重，≤20）；roles 只能 viewer/operator/oauth；prefix/suffix 0–8；启用时 fields 非空；
    审计 `settings.masking.put`。
- 规则 `maskValue(value, prefix, suffix)`：保留前 prefix 与后 suffix 个字符，中间替换为 `*`；长度不足/prefix+suffix≥长度 → 全 `*`。
  例：`京A12345`→`京A***45`；`13800000001`→`13*******01`；`110101199001011234`→`11**************34`。
- 应用范围（仅匹配 roles 的角色；admin 永不脱敏）：`GET /api/events`、`GET /api/events/{id}`、`GET /api/search/events`（**先脱敏再生成 facets**，避免属性分面泄露原文）、
  `GET /api/open/v1/events`、`GET /api/open/v1/events/{id}`、`GET /api/reports/xlsx`（报表导出传 requester 角色；**周报/月报自动生成（system）不脱敏**）。
  不改变事件原文存储；不脱敏 camera_name/备注等非 attributes 字段；CSV 不含 attributes；`/api/tracks/summary` 等聚合不涉及字段值。
- OAuth 客户端使用 `oauth` 伪角色；`q`/`attr.*` 查询仍按原文匹配（仅返回脱敏值）。
- 测试：`TestWatermarkMaskingAndScreenTrace`（默认脱敏 viewer/operator/oauth、admin 原文；自定义字段/Prefix/Suffix；search facets 不泄露；报表导出 viewer 脱敏 vs admin 原文；
  5 组非法配置 400；viewer 403；恢复默认；审计）。

## 5. Alertmanager 通知闭环（含飞书模板）

- 配置：`deploy/observability/prometheus.yml` 增加 `alerting.alertmanagers: ["alertmanager:9093"]`；
  `deploy/observability/alertmanager.yml`（route group_by alertname/instance、`send_resolved: true`、receiver `dtp-webhook` →
  `http://host.docker.internal:8080/api/alerts/alertmanager`，`authorization: Bearer <ALERT_WEBHOOK_TOKEN>`）；
  `deploy/docker-compose.yml` 新增 `alertmanager` 服务（profiles `obs`/`full`，端口 9093，挂载配置）；`.env.example` 增加 `ALERT_WEBHOOK_TOKEN`。
- 平台端点 **`POST /api/alerts/alertmanager`**（不经 JWT；`ALERT_WEBHOOK_TOKEN` 非空时要求 `X-Alert-Token: <token>` 或 `Authorization: Bearer <token>`，
  不匹配 401 `alert_unauthorized`；token 为空=本地开发放行并启动日志警告）。请求体为标准 Alertmanager webhook JSON
  （`receiver/status/alerts[{status,fingerprint,labels,annotations,startsAt,endsAt}]/groupLabels/commonLabels/commonAnnotations/externalURL/version`）；
  校验：JSON 合法、alerts 1–200 条，否则 400；2 MiB 上限。
- 投递：读取通知设置（`GET/PUT /api/settings/notifications`）：`enabled`、`webhook_url`、`format`、`timeout_seconds`、`max_attempts`、`backoff_seconds`；
  逐条告警投递：
  - **feishu 模板**（`format=feishu`）：`{msg_type:"text", content:{text}}`，文本：
    ```
    【告警通知】 ApiDown（严重）         ← resolved 时【告警恢复】
    状态：告警中                        ← 已恢复
    实例：api:8080
    任务：digital-twin-api
    摘要：数字孪生 API 不可用
    描述：Prometheus 连续 1 分钟无法抓取 API。
    开始：2026-12-28 03:01:17
    恢复：2026-12-28 03:06:17           ← resolved 且 endsAt 非零
    接收器：dtp-alertmanager
    Alertmanager：http://localhost:9093
    ```
    （严重→严重 / warning→警告 / info→提示；缺失字段省略对应行）
  - **generic**（其它 format）：`{kind:"alert", source:"alertmanager", status, receiver, alertname, severity, fingerprint, labels, annotations,
    starts_at, ends_at, group_labels, external_url, text}`；
  - 未启用/未配置 webhook → 每条 `skipped`（不发送，仍返回计数）；发送失败按 `max_attempts` 重试（指数退避 `backoff_seconds × 2^(attempt-1)`）；
  - 每条投递写 `notification_log`：`kind="alert"`、`event_id=fingerprint`、`url`、`format`、`ok`、`status_code`、`attempts`、`error`；成功/失败更新指标
    `dsh_twin_notifications_total`；整次请求写 `alert.webhook` 审计（receiver/status/alerts/firing/resolved/delivered/failed/skipped/format）。
- 响应 200：`{received, firing, resolved, delivered, failed, skipped, format, delivered_all, results:[{fingerprint, alertname, severity, status, ok, attempts,
  http_status, skipped, error, notification_id}]}`。查看投递：`GET /api/notifications?limit=50`（admin，含 kind=alert 记录）；`GET /api/audit?action=alert.webhook`。
- 测试：`TestAlertmanagerWebhook`（无/错 token 401；2 条（firing+resolved）→ feishu 两条文本逐字段校验；通知日志 kind=alert/ok/200/attempts=1；审计；
  generic + Bearer token 校验 payload/text；失败 webhook → attempts=2/failed=1/error；通知禁用 → skipped 且不发请求；空 alerts / 非法 JSON 400）。
- 实机：`POST /api/alerts/alertmanager`（X-Alert-Token）→ 200 delivered=2（firing 1 / resolved 1），sink 收到 `/alert` 两条飞书文本（`【告警通知】 ApiDown（严重）…`
  与 `【告警恢复】 HighLatency（警告）…`）；通知日志 2 条 `kind=alert ok=true`；`alert.webhook` 审计 1 条。

## 6. 合规总览 API 与前端

- `GET /api/compliance/overview`（admin）→ `{watermark, masking, audit_retention:{…}, alert_webhook:{path, method, token_configured, header,
  notifications_enabled, notify_format, send_resolved}, log:{file, format, level, max_mb, max_backups, console}}`。
- 前端：侧栏「合规」`CompliancePanel.vue`：水印模板/启用 + 保存 + 截屏留痕；脱敏字段/角色/前后缀 + 保存；审计留存状态 + 立即执行；
  Alertmanager 端点/token 状态/通知设置/结构化日志配置与示例。顶栏新增「截屏留痕」按钮；全屏 `WatermarkOverlay`。
- 截图：`docs/screenshots/p64-watermark.png`（水印 + 顶栏截屏留痕 toast + 追溯码显示）、`p64-compliance.png`（水印/脱敏/留存/告警日志配置）、
  `p64-compliance-retention.png`（留存与告警/日志区）。
- 示例：`docs/examples/p64-watermarked-report.xlsx`（实机 14 表，页脚水印 + 说明导出水印，openpyxl 可读）、`docs/examples/p64-api-log-sample.jsonl`。

## 7. SBOM / 依赖扫描 / 等保自评

- `scripts/sbom.sh [out.json]`：CycloneDX 1.5 —— Go（解析 `services/api/go.mod` 的 8 个依赖）、npm（解析 `apps/web/pnpm-lock.yaml` 全量 199 包）、
  Python（`pip freeze` 14 包）；输出 `docs/security/sbom-cyclonedx.json`（221 组件，37KB）。
- `scripts/dep_scan.sh [out.md]`：`govulncheck ./...`（Go）、`pnpm audit --json`（npm）、`pip-audit`/`pip check`（Python）；
  生成 `docs/security/DEPENDENCY_SCAN.md`；`STRICT=1` 时有发现即非 0；无工具/离线时记录原因不崩溃。CI scripts lint 已加入两个脚本的 `bash -n`。
- 扫描发现与处置：`docs/security/SECURITY_FINDINGS_P64.md`
  - Go 1.23.4 标准库 6 条（GO-2026-7052/7051/7049/7039/7037/6859），修复需 Go ≥1.26.11/1.26.12 → **外部工具链升级项**；已对 OAuth token form 加 1MiB 上限作缓解；
  - pnpm audit 报 vite critical（公告范围 ≥7.0.0 <7.3.8，findings 显示 7.3.7）而 lockfile/node_modules 实际为 **8.3.6** → 判为 audit/registry 映射不一致，待复扫；
  - Python 无锁定 requirements、未装 pip-audit → 列后续事项。
- 等保 2.0 三级自评：`docs/security/MLPS_SELF_ASSESSMENT.md`（安全物理环境/通信网络/区域边界/计算环境/管理中心/管理制度/机构/人员/建设/运维对照，
  状态/证据索引/差距整改优先级/外部依赖清单；明确“自评不构成测评结论”）。

## 8. 验证汇总（P64）

| 项 | 结果 |
|---|---|
| 单测 | `internal/applog` 6 项；`TestAuditRetention`；`TestWatermarkMaskingAndScreenTrace`；`TestAlertmanagerWebhook`；`TestRequestLogging`；`TestSheetFooterWatermark`；`TestPostgresComplianceRetentionAndTrace`；全 PG 套件连跑两次通过 |
| 实机 | 脱敏：admin `京A12345` vs viewer `京A***45`（列表同）；截屏 trace `trc_…` 水印文本 `default · viewer · 2026-12-28 03:07:14 · trc_…`；viewer 报表导出响应头 trace + 页脚（openpyxl `oddFooter.center.text` 读取成功）+ 说明「导出水印」+ 明细脱敏；all 报表 14 表 17.6KB；留存 GET/POST 正常（180 天/21600 秒/cutoff、last_run_at；`audit.retention` 审计 2 条）；Alertmanager 2 条飞书投递成功；`/api/compliance/overview` 返回 watermark/masking/audit_retention/alert_webhook/log；结构化日志 `services/api/data/logs/api.log` JSON 行（http_request/request_id/status/tenant/user 等）|
| 浏览器 E2E | 登录后水印覆盖层显示 `default · admin · <time> · —`；顶栏「截屏留痕」→ toast `截屏追溯码：trc_…（已写入审计）`，水印立即显示该 trace；「合规」页 4 个区块回填正常（180 天/21600 秒/Token 已配置/通知 feishu/日志 json 20MB×5）；合规页截屏留痕/立即执行留存均成功；3 张截图 |
| 回归 | `go test ./...`、`golangci-lint run ./...`、`pnpm typecheck/lint/build`、`python3 -m unittest discover -s services/inference/tests`、`make smoke` 263/263、CI 6 job、CI 无 ffmpeg 模拟覆盖率 ≥62% |

## 9. 已知限制（P64.0）

- 日志：轮转按大小，不按日期/压缩；无日志保留天数清理（旧备份仅按份数）；无集中采集/SIEM/脱敏（请求日志含 path 与 remote；不记录 body/Authorization）；
  审计日志在 DB 内，WORM/防篡改归档依赖外部；`GET /api/audit` 无导出水印外的签名。
- 留存：180 天为可配默认值；后台任务随 API 进程运行（单副本假设；多副本会重复执行 DELETE/审计，无分布式锁），停机期间不补跑（下次启动立即执行）；PG 大表 DELETE
  未分批/归档，超大审计表需窗口/归档策略。
- 水印：屏幕水印是前端半透明 DOM 覆盖层（非视频帧烧录；被截屏工具/浏览器开发者工具可移除；正式取证需结合截屏追溯与外部终端管控）；没有逐用户可追溯的“像素隐写”；
  xlsx 页脚作为打印水印（不改变屏幕显示/单元格内容）；CSV 仅响应头；水印模板无富文本/变量校验；无图片水印/PDF 水印。
- 脱敏：仅按 attributes 字段名做字符串掩码（不覆盖数组/嵌套/数字、不覆盖非 attributes 字段/日志/导出文件名）；管理员不脱敏；搜索/分面基于原文（先查后掩码）；
  自动周报/月报（system）及通知 webhook 事件 payload 不脱敏（需按接收方可信度评估）；`compliance overview`/设置接口为 admin。
- Alertmanager：仅 webhook receiver 模式；平台只把告警转发到系统通知 webhook（不按告警级别/路由再分发、无静默/抑制/升级/去重；Alertmanager 自身负责 group/repeat）；
  逐条投递（一次请求最多 200 条，串行）；重试为内联有限次；通知日志无独立清理任务；无告警恢复与事件联动的工单/预案；token 共享单一值，无 mTLS/来源 IP 限制。
- 依赖扫描：`govulncheck` 需要联网访问 vuln DB（离线失败记为 findings-or-error）；Go 标准库 6 项待升级工具链；pnpm audit 存在版本映射误报待复扫；
  Python 无 requirements 锁定/无 pip-audit；SBOM 中 Python 为环境快照；不自动阻断 CI（`STRICT=1` 可选）。
- 等保自评仅为开发团队自评/差距识别，不是测评结论；物理环境、边界安全、MFA/SSO、KMS/HSM、SIEM、异地备份、制度与人员、等保测评本身为外部依赖
  （详见 `docs/security/MLPS_SELF_ASSESSMENT.md` §4/§5）。
