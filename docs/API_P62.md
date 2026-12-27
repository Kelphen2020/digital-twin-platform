# P62.0 变更（统计报表增强：xlsx 导出 · 安全/设备考核 · 周报/月报定时生成与推送 · 投递记录 · 报表 UI）

> 路线图 P62。交付：xlsx 导出（事件/人流/车辆/违规/安全考核/设备考核 + 汇总工作簿）、周报/月报自动生成 + 推送
> （Webhook / 飞书）、投递记录与下载、UI 导出与推送配置；xlsx 结构校验 + 定时任务测试。

## 1. xlsx 生成器（`internal/xlsx`，零外部依赖）

自实现最小 OOXML（SpreadsheetML）写入器：`archive/zip` 打包 `[Content_Types].xml`、`_rels/.rels`、`docProps/core.xml|app.xml`、
`xl/workbook.xml`、`xl/_rels/workbook.xml.rels`、`xl/styles.xml`、`xl/worksheets/sheetN.xml`：

- 多工作表（名称自动净化：替换 `[]:*?/\`、截断 31 字符、重名追加 ` (2)`）；
- 单元格类型：字符串（`inlineStr`，XML 转义）、数字（int/int64/float；NaN/Inf 置空）、bool（是/否）、time.Time（本地时间 `2006-01-02 15:04:05`）；
- 表头加粗+深蓝填充（styles cellXfs #1）、首行冻结（`pane ySplit=1`）、自动筛选（`autoFilter`）、列宽（显式或按内容估算，8–52）；
- 工作表顺序：`说明` 第一张，之后为各数据表；`dimension` 覆盖全部行列。
- 校验：`internal/xlsx/xlsx_test.go` 解压校验全部部件/转义/数字/冻结/筛选/列宽/重名/空表/负值；
  另含 **openpyxl 可选校验**（本机 Python 3 + openpyxl 3.1.5 实测加载成功：工作表名、单元格、粗体表头、freeze_panes 均正确；CI 无 openpyxl 时自动 skip）。

## 2. 报表类型与工作表

`GET /api/reports/catalog`（read）返回类型目录、默认窗口 7 天、xlsx MIME。

| type | Label | 工作表 | 说明 |
|---|---|---|---|
| `all` | 汇总工作簿 | 说明 + 下面全部 13 张数据表（共 14 张） | 周报/月报推送使用 |
| `events` | 事件报表 | 说明, 事件明细, 事件汇总 | 明细 12 列 + 按类型/等级/状态/相机/区域汇总 |
| `people` | 人流报表 | 说明, 人流汇总, 人流日趋势, 人流分时 | 人员事件计数（代理指标） |
| `vehicles` | 车辆报表 | 说明, 车辆汇总, 车辆日趋势, 车辆分时 | 车辆事件计数（代理指标） |
| `violations` | 违规报表 | 说明, 违规汇总, 违规明细 | 违规 = intrusion/smoke/no_helmet/other |
| `safety` | 安全考核 | 说明, 安全考核, 区域安全考核 | 相机/区域安全评分与 KPI |
| `devices` | 设备考核 | 说明, 设备考核 | 按相机的设备健康评分 |

**说明 sheet**（每份报表第一张，`项目/内容`）：报表类型、统计窗口（UTC RFC3339）、生成时间、数据范围（相机数 + 调用者可见范围）、
事件总数/导出数/是否截断、逐条口径说明、生成系统。

**事件明细列**：事件ID、发生时间、相机编码、相机名称、事件类型、等级、置信度、状态、关闭时间、处置时长(分钟)、是否升级、属性（`key=value; …`）。
**事件汇总**：`维度|取值|数量`（按事件类型/等级/状态/相机/区域 + 合计）。
**人流/车辆**：汇总 `相机编码|相机名称|区域|事件数|占比(%)`（含合计）；日趋势 `日期|事件数|高峰时段`；分时 `时段|事件数`（24 行）。
**违规汇总**：`维度|取值|数量|关闭数|关闭率(%)`（按违规类型、按相机、合计）；违规明细 9 列。

**安全考核评分**（相机 & 区域，同一公式）：

```
安全得分 = 100 − 6×严重(critical) − 2×警告(warn) − 0.5×提示(info)
               − 20×未关闭率 − 1×升级数 − 15×误报率
未关闭率 = 1 − closed 数 / 事件数（无事件 → 0 且得分 100）
误报率   = 误报数 / (误报数 + 确认有效数)，来自 P58 事件反馈
平均处置(分钟) = 已关闭事件 closed_at − occurred_at 的均值
```

结果夹取 [0,100] 四舍五入 1 位；按得分降序排名（并列按相机/区域名）。列：排名、相机ID、相机名称、区域、安全得分、事件数、严重、警告、提示、
已关闭、关闭率(%)、平均处置(分钟)、升级数、误报数、复核数、误报率(%)；区域表去掉相机两列。无事件相机按 100 分计。

**设备考核评分**：

```
设备得分 = 100 − 在线扣分（online 0 / degraded 10 / offline 25 / 其他 5）
               − 质量扣分（无检查 5；最新 failed 20 / warning 8；窗口内额外 failed 每条 3，最多 9）
               − 录像扣分（仅 record_enabled 时：gap 15 / no_data 20）
               − 3 × min(未关闭工单数, 5)
               − 维保（overdue 10 / due_soon 5） − 保修（expired 5）
```

夹取 [0,100] 1 位小数，按得分降序排名。列：排名、相机编码、相机名称、区域、相机类型、在线状态、设备得分、质量状态、质量得分、
窗口异常次数、录像状态、录像覆盖率(%)、未关闭工单、维保状态、保修状态。录像覆盖按报表窗口小时（最多 720h）计算；
质量取最新一次检查（窗口异常次数为窗口内 failed 次数）；工单/维保/保修取当前状态。

## 3. xlsx 导出 API

`GET /api/reports/xlsx?type=<type>&from=&to=`（权限 `read`，受相机可见性约束）

- `from`/`to`：RFC3339、`YYYY-MM-DDTHH:MM`（服务器本地）、`YYYY-MM-DD`（UTC；`to` 含当日全天）；默认 `to=now`、`from=now−7×24h`；
  校验 `from ≤ to`、窗口 ≤ 366 天；非法 type/时间 → 400。
- 事件来源：P60 `SearchEvents`（含属性）分批（每批 5000，最多 20000 条）；超出时截断并在 `说明` 标注（`truncated`）。
  operator 仅导出可见区域相机的事件/设备（`allowed` 过滤）；viewer 无区域限制。
- 响应：`Content-Type: application/vnd.openxmlformats-officedocument.spreadsheetml.sheet`、
  `Content-Disposition: attachment; filename="dtp-report-<type>-<fromYYYYMMDD>-<toYYYYMMDD>.xlsx"`、`Cache-Control: no-store`。
- 写审计 `report.export`（type/from/to/size_bytes/events/cameras）。
- 示例文件：`docs/examples/p62-weekly-report-sample.xlsx`（实机周报 14 张表、18.6KB）。

## 4. 周报 / 月报定时生成与推送

设置保存在 settings 的 `report_schedule`（租户级 JSON）：

```json
{"enabled":true,"frequency":"weekly","weekday":1,"day_of_month":1,"hour":9,"minute":0,
 "format":"generic","webhook_url":"https://…","last_run_at":"…","updated_at":"…","updated_by":"admin"}
```

- `GET /api/reports/schedule`（admin）→ `{item}`，含计算出的 `next_run_at`；
- `PUT /api/reports/schedule`（admin）：校验 frequency ∈ weekly/monthly；weekly 时 `weekday` 1（周一）–7（周日）；
  monthly 时 `day_of_month` 1–28；`hour` 0–23；`minute` 0–59；`format` ∈ generic/feishu；
  `webhook_url` 可空（空则回退系统通知 webhook）或必须 http(s)://。保存时 `last_run_at=now`，因此**从当前时刻起等待下一个计划时间**；
  写审计 `report.schedule.update`。
- 计划时间按**服务器本地时区**计算（`nextReportRun`）：weekly → 下一次该星期几的 HH:MM（严格晚于 reference=last_run_at 或 now）；
  monthly → 下一次该月几号的 HH:MM（最多向后找 15 个月）；禁用 → 零值。
- **调度器**：`StartReportScheduler(ctx, 30s)` 在 `cmd/server` 启动（与归档/导出回收等后台任务同生命周期），每 30s 调
  `RunDueReportSchedules(ctx, now)`：遍历租户 → 读计划 → 若启用且 `now ≥ next` 则生成并投递一次 → `last_run_at=now`（下一轮自然到下一周期）；
  写系统审计 `report.run`（auto:true）。同一周期不会重复；单副本部署假设（多副本可能重复投递，见限制）。
- **周期窗口**（触发时刻 now 往前）：周报 = `[now−7×24h, now]`；月报 = `[now−30×24h, now]`（滚动窗口，非自然周/月；说明 sheet 标注）。
- **生成内容**：`all` 汇总工作簿（14 张表）+ summary（事件总数/严重/警告/提示/已关闭/关闭率/升级/相机总数与在线数/图像异常/待处理工单/截断）。
- `POST /api/reports/schedule/run`（admin，手动）：body `{frequency?, from?, to?}`；`frequency` 缺省取计划频率；
  `from/to` 同时给定时用自定义窗口（均须解析成功、from≤to、≤366 天），否则滚动窗口。返回 `{run,item}`；审计 `report.run`（manual:true）。
- **投递**（`postReportWebhook`，每请求最多 2 次尝试、10s 超时）：
  - generic：`{kind:"report", report_type, title, period:{from,to}, generated_at, summary, filename, size_bytes,
    download_url:"/api/reports/runs/<id>/xlsx", report_base64:<xlsx base64>}`；
  - feishu：`{msg_type:"text", content:{text:"[周报] from ~ to\n事件 N 条（严重 x / 警告 y），关闭率 …；设备在线 a/b，图像异常 c，待处理工单 d。\n完整报表：/api/reports/runs/<id>/xlsx（管理员登录后下载）"}}`（不携带文件）；
  - Webhook URL：`schedule.webhook_url` 为空 → 系统通知设置 webhook；两者都空 → 不投递但**仍生成并保存**，`status="skipped"`；
  - 结果：`status` ∈ `sent`（2xx）/`failed`（非 2xx 或网络错误，`http_status`/`error` 记录）/`skipped`；失败也保留 xlsx 可下载；
  - 审计 `report.run`（status/http_status/size_bytes/auto 或 manual）。
- **投递记录 / 下载（仅 admin）**：
  - `GET /api/reports/runs?limit=50`（1–200）→ `{items,total}`（新→旧；不含 xlsx 字节，`has_file` 标记）；
  - `GET /api/reports/runs/{id}` → `{item}`；`GET /api/reports/runs/{id}/xlsx` → xlsx 附件（无文件 → 404）；
  - 记录字段：`id, report_type(weekly|monthly), title(周报|月报), period_from, period_to, generated_at, triggered_by(schedule|manual),
    actor, format, webhook_url, status, http_status, error, filename, size_bytes, has_file, summary`；xlsx 存 `report_runs.xlsx bytea`。

## 5. 数据模型（迁移 `028_p62_reports.sql`）

`report_runs`（见上字段；`tenant_id`、`report_runs_tenant_time_idx (tenant_id, generated_at desc)`；租户删除时清理）。
调度配置复用既有 `settings` 存储（键 `report_schedule`，租户级）。Store 新增 `CreateReportRun / ListReportRuns / GetReportRun`（内存 + PG）。

## 6. 前端（侧栏「报表」`ReportsPanel.vue`）

- **导出 xlsx 报表**：类型下拉（目录 7 项，显示说明与工作表列表）、起止时间（datetime-local，默认近 7 天）、`导出 xlsx`
  → `fetchWithAuth` 取 blob → 浏览器下载 `dtp-report-<type>-<from>-<to>.xlsx`；显示最近导出文件名/大小 toast；所有角色可用（后端按可见范围过滤）。
- **周报/月报定时生成与推送**（admin）：启用开关、频率、星期/每月日期、小时/分钟、格式 generic/feishu、Webhook URL；
  显示上次/下次运行时间与更新人；`保存推送计划`、`立即生成并推送（近7天/近30天）`；错误内联提示。
- **报表投递记录**（admin）：状态徽标（已推送/推送失败/已生成未推送）、标题、周期、触发方式/actor/时间、格式/大小/HTTP 状态、
  事件数与关闭率摘要、错误信息、`下载 xlsx` 按钮（blob 下载）与文件名。
- 非 admin 仅显示导出区 + 说明（定时与记录仅管理员）；版本 P62.0；截图 `docs/screenshots/p62-reports.png`、`p62-report-runs.png`。

## 7. 验证

| 场景 | 结果 |
|---|---|
| xlsx 写入器测试 | 解压结构/部件、转义（`& < >`）、数字/负数/布尔/时间、粗体冻结/筛选/列宽/重名/空表/非法输入；`ColumnName` A..XFD；`SafeSheetName` 净化/截断/去重；**openpyxl 3.1.5 实测加载**（表名/单元格/粗体/freeze） |
| 导出 API 测试（`TestReportExportTypesAndContent`） | 7 种类型 + all；事件明细排序/属性/排除窗口外事件；事件汇总/人流/车辆/违规计数；安全得分精确校验（cam_001 79、cam_002 98、cam_003 78、cam_004 100、cam_005 99.5、cam_006 93）与排名/区域表；设备得分精确校验（CAM-003 77、CAM-004 85、CAM-001 80、CAM-002 95）；operator 仅可见相机（事件 4 条/设备 3 行）；viewer 全量；Content-Type/Disposition；5 组非法参数 400；未登录 401；审计 `report.export` |
| 定时/投递测试（`TestReportScheduleAndDelivery`） | 9 组校验 400；viewer 403；保存后 next_run_at 未来；手动周报 → generic payload（kind/report_type/filename/download_url/report_base64 解码后 14 张表一致）；投递记录/下载/详情；月报 feishu 文本（[月报]/完整报表/链接）；自定义 from-to；失败 webhook → failed/500/error/文件仍保留；无 webhook → skipped；审计 `report.run` |
| 调度器测试（`TestReportSchedulerDueRuns`） | 刚启用不触发；回拨 last_run_at 14 天 → 运行恰好 1 次、triggered_by=schedule/actor=system/sent、投递 1 次；同周期再次 tick 0 次；last_run_at 更新、next_run_at 未来；禁用后 0 次 |
| 内部单测 | `nextReportRun` 周/月（含周一早晨/晚、周日、ISO7、LastRunAt、禁用、月末非法日回退）；`trailingReportWindow`；`safetyMetrics.finalize`（71.5 精确/空组 100/下限 0）；`deviceScore` 多场景（95/100/74/64/60/85/92） |
| PostgreSQL（`TestPostgresReportRuns`） | report_runs 创建/读取（xlsx bytea、summary JSONB、时期、状态/http/错误）、列表（无 xlsx、has_file）、排序、limit、租户隔离；全 PG 套件连跑两次通过 |
| 实机联调 | 8 条多类型事件（2h~40m 前，含 red/blue/plate 属性、关闭 3 条/确认 1 条）+ 推理事件；维保 cam_001/002；质量样本 cam_003 黑屏(ticket)/cam_004 模糊；维保提醒 2 工单；导出：events 7.9KB/people 7.1KB/vehicles 7.1KB/violations 6.7KB/safety 7.2KB/devices 6.2KB/**all 18.7KB**；openpyxl 校验 all：14 表、事件明细 15 行（14 事件）冻结 A2、安全考核 7 行、设备考核 7 行；PUT 计划（周一 09:00，next=2026-12-28T01:00Z=本地 09:00）；手动周报 → **status sent / HTTP 200 / 18,662 字节 / rpt_7ccf9b1cf736b686**；sink 收到 `/report` `kind=report` `report_type=weekly` summary events=14、base64 24,884 字符；下载 run xlsx 字节一致；投递记录 1 条；示例保存 `docs/examples/p62-weekly-report-sample.xlsx` |
| 浏览器 E2E | 报表页：导出表单（all、近 7 天）、计划回填（weekly/generic/webhook/enabled）、投递记录 1 条；点「导出 xlsx」→ `最近导出：dtp-report-all-20261220-20261227.xlsx · 18.2 KB` + toast；点「立即生成并推送」→ 记录变 2 条（新周报 18.7KB/HTTP 200/事件 21）；上次运行/下次运行显示正常；截图 2 张 |
| 回归 | `go test ./...`、`golangci-lint`、`pnpm typecheck/lint/build`、`make smoke` 263/263、CI 6 job、CI 无 ffmpeg 模拟覆盖率 ≥62% |

## 8. 已知限制（P62.0）

- 自研 xlsx 写入器仅覆盖基础表格能力：无公式/图表/透视表/合并单元格/图片/条件格式/共享字符串（inlineStr，文件略大）；
  样式只有表头；数据值多为预格式化字符串（时间/百分比）；单表行数受事件 20000 条上限约束。
- 人流/车辆为**事件计数**代理（同一人/车多事件会重复计数，非去重人数/车次）；违规仅按事件类型归类；无独立客流设备数据源。
- 安全/设备考核公式为**可解释的启发式评分**（文档化的固定权重），非行业标准；阈值/权重不可在 UI 配置；数据质量（漏报/误报复核）
  会影响得分；无事件相机按 100 分计；设备质量取最新检查，录像按窗口覆盖（最多 720h）；工单/维保取当前状态而非历史均值。
- 报表周期为滚动窗口（周报近 7×24h、月报近 30×24h），非自然周/自然月；计划时间用**服务器本地时区**；时区/夏令时切换未特殊处理。
- 调度器随 API 进程运行：单副本/无共享锁；**多副本部署时每个副本都会触发同一计划（可能重复投递）**；服务停机期间错过的计划在重启后
  若仍 due 会补跑一次；无任务队列/并发控制；报表生成在内存中完成（大窗口大数据量会占内存）。
- 投递：generic 携带 base64 附件（体积约 +33%）；feishu 仅文本+下载链接（飞书机器人不能直接发文件，需应用 API/外部存储，属外部集成）；
  每请求最多 2 次尝试、10s 超时；无投递重试队列/退避持久化；Webhook 地址明文存储（管理员可见），无签名/白名单；运行记录/下载仅 admin。
- 真实飞书/企业微信 Webhook 需外部配置与网络；本阶段以本地 sink 验证负载结构，未对真实租户机器人投递；无邮件/短信通道。
- xlsx 结构测试在 CI 中不依赖 openpyxl（可选 skip）；CI 通过 zip/XML 结构断言 + 运行时生成的字节校验保证有效性。
