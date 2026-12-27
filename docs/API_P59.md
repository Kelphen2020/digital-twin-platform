# P59.0 变更（告警联动预案：触发条件 + JSON DAG 动作 · 拓扑并行执行 · 重试/容错 · 审计 · 预案编排 UI）

> 路线图 P59。对应方案 §9.3「联动预案」：事件触发（类型/等级/区域）→ 动作（三维定位 / 录像 / 上墙 /
> 通知 / 门禁 / 广播 / 自动工单），底层存 JSON DAG，执行器按拓扑序执行、可并行、失败可重试，
> 并有预案配置界面与执行记录。

## 1. 数据模型（迁移 `025_p59_playbooks.sql`）

`playbooks`

| 列 | 说明 |
|---|---|
| `id` (PK) | `pb_…` |
| `tenant_id` | 租户隔离（默认 `default`） |
| `name` / `description` | 名称（≤80 字）/ 描述（≤500 字） |
| `enabled` | 是否参与自动触发（创建时缺省 true；PATCH 省略时保留原值） |
| `trigger` jsonb | `{event_types:[], severities:[], area_ids:[], min_confidence:0}`；空数组=任意 |
| `nodes` jsonb | 动作节点数组，见下 |
| `edges` jsonb | `[{from,to}]`，语义：`to` 在 `from` 完成后执行 |
| `created_at` / `updated_at` | 时间戳 |

节点 `PlaybookNode`：`{id, type, name?, config{}, retries?, timeout_seconds?, continue_on_error?}`。
`config` 按类型不同：

| type | config | 行为 |
|---|---|---|
| `notify` | `url?`（缺省用系统通知设置 webhook）、`format?`(`generic` 默认 / `feishu`)、`text?` | POST 通知；飞书为 `{msg_type:"text",content:{text}}`，generic 为 `{kind:"playbook", playbook, node, text, event}` |
| `webhook` | `url`（必填）、`note?`、`payload?`（任意 JSON，放进 body.payload） | 通用 Webhook，用于对接广播/门禁/上墙等外部适配器；body `{kind, playbook_id, playbook, node, note, event, payload?}` |
| `order` | `title?`、`priority?`(low/normal/high/urgent)、`assignee?`（默认「自动预案」）、`note?` | 自动创建工单；若该事件已有未关闭工单（`FindOpenOrderForEvent`）则复用并输出 `order already open: <id>`，避免重复建单 |
| `replay` | `before_seconds?`（默认 10，≤120）、`after_seconds?`（默认 30，≤300） | 解析告警前后录像窗口（复用 P55 `ListRecordingSegments`），成功输出 `replay window: N segment(s), /api/events/{id}/replay?before=..&after=..` |

`playbook_runs`（执行记录，历史不可变；删除预案不删历史）：

`id`、`tenant_id`、`playbook_id`、`playbook_name`、`event_id`、`event_type`、`severity`、`camera_id`、`camera_code`、
`status`(`success|partial|failed`)、`nodes` jsonb（每节点 `{node_id,type,name,status(success|failed|skipped),
attempts,duration_ms,error?,output?}`）、`started_at`、`finished_at`、`created_at`。
索引：`(tenant, created_at desc)`、`(tenant, event_id)`、`(tenant, playbook_id, created_at desc)`。
租户删除时清理 `playbook_runs` / `playbooks`。

## 2. DAG 语义（`internal/playbook`）

- **校验**（`Validate`）：名称必填；≥1 节点；节点 id 唯一；type ∈ {notify, webhook, order, replay}；
  `retries` 0–3；`timeout_seconds` 0–120（0=默认 10s）；边 from/to 必须存在、禁止自环/重复边；**必须无环**
  （Kahn 拓扑）；触发 event_types ∈ 6 种事件类型、severities ∈ {info,warn,critical}、min_confidence ∈ [0,1]；
  最多 32 节点 / 64 边。违反返回 400。
- **分层**：`Levels` 用 Kahn 算法把节点分层；同层节点**并行**执行（goroutine + WaitGroup），上一层全部结束
  才进入下一层；输出 `nodes` 始终按预案定义的节点顺序排列（确定性）。
- **重试**：每节点最多尝试 `1 + retries` 次（两次之间 20ms×attempt 退避）；每次尝试有独立超时
  context（默认 10s，`timeout_seconds` 可调），超时/错误计入 `error` 与 `attempts`。
- **失败传播**：节点失败且 `continue_on_error=false` → 其**直接/间接下游**全部 `skipped`（`error:"upstream node x failed"`）；
  其它独立分支继续执行。`continue_on_error=true` 时失败不阻塞下游。
- **运行状态**：无 failed → `success`；有 failed 且有 success → `partial`；全部 failed → `failed`。
- **动作执行**由 API 层注入（`executePlaybookNode`），引擎本身不依赖存储/HTTP，纯函数可测。

## 3. 触发与执行

- **自动触发**：事件由 `POST /api/ingest/detections` 创建并持久化后，`acceptIngest` 调
  `triggerPlaybooks`：用 `context.WithoutCancel(r.Context())` + 60s 超时，在**独立 goroutine** 中按事件顺序
  评估租户内 `enabled` 的预案（不阻塞 ingest 响应）。匹配规则：`enabled` 且（event_types 空或包含事件类型）
  且（severities 空或包含等级）且（area_ids 空或包含相机 `AreaID`）且 `confidence ≥ min_confidence`（若 >0）。
  每个匹配预案同步执行并写入 `playbook_runs`；写系统审计 `playbook.run`（`auto:true`，actor `system`）。
- **手动运行**：`POST /api/playbooks/{id}/run`（admin）`{event_id}` → 同步执行（不受 trigger/enabled 过滤），
  返回 `{run, item}`；写审计 `playbook.run`（请求用户）。
- **审计**：`playbook.create` / `playbook.update` / `playbook.delete` / `playbook.run`。
- **HTTP 出口**：`notify`/`webhook` 用节点超时 context 的 `http.DefaultClient.Do`；仅允许 `http://`/`https://`；
  非 2xx 视为失败并把响应体前 512 字节写入 error；`order` 建单后广播 `order_updated` 并累加 `metrics.Orders`。

## 4. API

| 方法 | 路径 | 权限 | 说明 |
|---|---|---|---|
| `GET` | `/api/playbooks` | `read` | 预案列表（按创建时间） |
| `POST` | `/api/playbooks` | admin | 创建；body=`{name, description?, enabled?, trigger?, nodes, edges}` → 201 `{item}` |
| `GET` | `/api/playbooks/{id}` | `read` | 单个预案 → `{item}`；不存在 404 |
| `PATCH` | `/api/playbooks/{id}` | admin | 更新（trigger/nodes/edges 整体替换；`enabled`、`description` 省略时保留原值）→ `{item}` |
| `DELETE` | `/api/playbooks/{id}` | admin | 删除（保留运行历史）→ `{ok:true}` |
| `POST` | `/api/playbooks/{id}/run` | admin | 手动运行 `{event_id}` → `{run, item}`；event 不存在 404，event_id 缺失 400 |
| `GET` | `/api/playbooks/runs?event_id=&playbook_id=&limit=` | `read` | 运行记录（新→旧；limit 1–200，默认 50）→ `{items,total}` |
| `GET` | `/api/playbooks/runs/{id}` | `read` | 单条运行记录 → `{item}` |

路由注意：`/api/playbooks/runs`、`/api/playbooks/runs/{id}` 为字面量路由，与 `/api/playbooks/{id}` 不冲突（Go 1.22 mux 精确优先）。

## 5. 前端（`PlaybooksPanel.vue`，侧栏「预案」）

- 预案列表：名称、启用徽标、描述、触发摘要（类型/等级/区域/置信度）、动作链摘要、节点/连线数；
  管理员可「编辑 / 删除 / 选事件后手动运行」，其他角色只读。
- 编排弹窗（表单 + 连线，非拖拽画布）：
  - 触发条件：事件类型多选、等级多选、区域多选（来自 `state.areas`）、最低置信度；
  - 动作节点卡片：id（自动 n1…）、类型下拉、按类型渲染 config 字段、重试/超时/「失败继续」、增删；
  - 连线：`from → to` 行增删；无连线 = 全部节点同层并行；
  - 客户端校验名称/节点；服务端 DAG 校验错误在弹窗内显示；保存成功刷新列表。
- 最近运行（30 条）：状态徽标（成功/部分成功/失败）、预案名、相机/事件类型/时间；展开显示节点表
  （节点/类型/状态/尝试次数/耗时/输出或错误）。
- 事件详情仍可查看事件本身；运行记录可通过 API `?event_id=` 过滤（UI 未单独在事件详情嵌入）。

## 6. 验证

| 场景 | 结果 |
|---|---|
| DAG 引擎单测（`internal/playbook/engine_test.go`） | 校验 14 类错误（空名/无节点/重复 id/未知类型/重试超时越界/未知边/自环/重复边/环/非法触发）；拓扑分层；链式顺序；同层并行（峰值并发≥2）；重试恢复（3 次尝试）与耗尽；`continue_on_error` 与跳过语义；单节点超时（1s）；run 状态推导 |
| API 单测（`server_p59_test.go`） | CRUD + 权限（viewer 403）+ 省略字段语义 + 9 组非法定义 400；手动运行 4 节点链（通知/工单/回放/Webhook）成功、Webhook 负载校验、工单字段、二次运行复用未关闭工单不重复；运行列表/过滤/单条/limit 校验；重试（flaky 第 3 次成功）、失败跳过、容错部分成功；**ingest 自动触发**（匹配才跑、不同预案不误触、飞书负载、`auto:true` 审计） |
| PostgreSQL（`TestPostgresPlaybooks`） | playbook JSONB（trigger/nodes/edges/config）与 run（nodes）往返、更新/删除、运行过滤、租户隔离（读写/更新/删除）、删除预案保留历史；全 PG 套件通过 |
| 实机联调 | 创建 2 个预案（「人员告警联动预案（P59 演示）」「重试与容错演示预案」）；ingest 人员检测 → 事件 `evt_41d8dfc8d511bc7c` → **自动**执行成功：n1 notify HTTP 200 → n2 工单 `ord_dd3ee1978bed7ac8`（high/安保A组）→ n3 回放窗口（0 segment，回放 URL）→ n4 webhook HTTP 200；本地 Webhook sink 收到 `/notify`、`/hook` 两个 `playbook` 负载；订单接口可查；审计 `playbook.run` 含 `auto:true` |
| 重试/容错实测 | 手动运行 B：n1 不可达 Webhook `attempts=2` failed（connection refused），`continue_on_error` 使 n2 仍执行（复用已有 open 工单）→ run `partial` |
| 浏览器 E2E | 侧栏「预案」显示 2 张预案卡 + 运行记录；展开运行记录见节点表（4 成功/part 部分成功）；点「编辑」弹出编排弹窗，4 节点/3 连线/触发条件/区域/置信度齐全（截图） |
| 截图 | `docs/screenshots/p59-playbooks.png`、`p59-playbook-runs.png`、`p59-playbook-editor.png` |
| 回归 | `go test ./...`、`golangci-lint`、`pnpm typecheck/lint/build`、`make smoke` 263/263、CI 6 job、CI 无 ffmpeg 模拟覆盖率 **63.x%**（门禁 62%） |

## 7. 已知限制（P59.0）

- 动作适配器只内置 `notify` / `webhook` / `order` / `replay` 四类；**三维定位/上墙/广播/门禁**等通过通用
  `webhook` 对接外部适配器（无厂商 SDK/真实设备）；`patrol`（联动巡检）未做预案节点，现有 P15 超时自动巡逻
  仍独立工作。
- `replay` 只解析回放窗口与链接（P55 已有回放接口），不抽取/转码视频片段；无录像段时仍视为动作成功并输出 `0 segment(s)`。
- 预案编排为「节点卡片 + 连线下拉」的结构化表单，**非拖拽画布**；节点 `name` 不单独编辑（默认 type）。
- 自动触发仅挂接 ingest 新建事件路径；其它途径（如未来批量导入）未接。一次事件匹配多个预案按创建顺序串行执行；
  无并发上限/队列/限流/整体取消；run 失败后不自动重跑整预案（可手动重跑，节点级重试上限 3）。
- `order` 复用「该事件已有未关闭工单」即返回（可能复用人工建单）；`notify` 用系统通知设置时不做静默/等级过滤。
- 运行历史不保留触发时预案快照（仅 playbook_id/name）；删除预案后历史仍可查但无法回放当时的定义。
- `notify`/`webhook` 由管理员配置 URL（存在内网/SSRF 面，按管理面可信处理，未做额外 URL 白名单）。
