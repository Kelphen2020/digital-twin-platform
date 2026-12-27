# P63.0 变更（第三方集成 + OAuth2：client_credentials 开放 API、客户端管理、消防/门禁/广播/EAM/MES Webhook 适配器）

> 路线图 P63。交付：OAuth2 `client_credentials`（第三方调用开放 API）+ 客户端管理 API/UI；集成适配器
> （消防/门禁/广播/EAM/MES/通用 HTTP Webhook 注册、HMAC 签名、重试、审计）；令牌与适配器投递测试。

## 1. 数据模型（迁移 `029_p63_oauth_integrations.sql`）

| 表 | 关键列 | 说明 |
|---|---|---|
| `oauth_clients` | `id`(PK)、`tenant_id`、`client_id`(UNIQUE)、`secret_hash`、`secret_prefix`、`name`、`description`、`scopes` jsonb、`enabled`、`created_by`、`created_at`、`updated_at`、`last_used_at` | 第三方客户端；**只存 secret 的 SHA-256**，列表仅展示 `secret_prefix`（前 10 字符 + …） |
| `oauth_access_tokens` | `token_hash`(PK)、`tenant_id`、`client_id`、`client_ref`、`scopes` jsonb、`created_at`、`expires_at`、`revoked_at` | 访问令牌仅存哈希（`dtp_oa_…` 原文只返回一次） |
| `integration_adapters` | `id`、`tenant_id`、`name`、`kind`、`description`、`webhook_url`、`secret`、`secret_hint`、`enabled`、`event_types` jsonb、`severities` jsonb、`timeout_seconds`、`max_attempts`、`backoff_seconds`、`signature_header`、`created_by`、`created_at`、`updated_at`、`last_delivery_at`、`last_status`、`last_error` | 出站 Webhook 适配器；`kind` ∈ fire/access/broadcast/eam/mes/generic |
| `integration_deliveries` | `id`、`tenant_id`、`adapter_id`、`adapter_name`、`kind`、`event_id`、`event_type`、`severity`、`camera_id`、`camera_code`、`status`、`attempts`、`http_status`、`duration_ms`、`error`、`request_sha256`、`response_snippet`、`triggered_by`、`created_at` | 每次投递（重试后）结果；删适配器保留历史 |

Store：OAuthClient/Token + IntegrationAdapter/Delivery 的 CRUD/查询（内存 + PostgreSQL）；租户删除时清理四张表。
Token 哈希查询跨租户全局（`/api/open/*` 在解析令牌前没有租户上下文；哈希全局唯一，令牌行携带租户）。

## 2. OAuth2（client_credentials）

### 2.1 Scopes

| scope | 允许的开放 API |
|---|---|
| `events:read` | `GET /api/open/v1`、`GET /api/open/v1/events`、`GET /api/open/v1/events/{id}` |
| `cameras:read` | `GET /api/open/v1/cameras` |
| `stats:read` | `GET /api/open/v1/stats/summary` |
| `ingest:write` | `POST /api/open/v1/detections` |

创建客户端未提供 scopes 时默认 `events:read + cameras:read + stats:read`；可显式加入 `ingest:write`。
签发令牌时 `scope` 参数可**收窄**（必须是客户端 scopes 子集），不可越权；非法 scope → 400 `invalid_scope`。

### 2.2 令牌端点 `POST /oauth/token`（无需登录；公开）

- `application/x-www-form-urlencoded`：`grant_type=client_credentials&client_id=…&client_secret=…[&scope=events:read …]`；
  或 HTTP Basic（`client_id:client_secret`）。仅支持 `client_credentials`。
- 成功 200（`Cache-Control: no-store`）：`{access_token:"dtp_oa_…", token_type:"Bearer", expires_in:3600, scope:"events:read cameras:read …"}`；
  令牌 = `dtp_oa_` + 32 字节 base64url 随机数；DB 存 SHA-256。默认 TTL 3600s（`SetOAuthTokenTTL` 可调）。
- 错误：`{error, error_description}` —— `invalid_client` 401（未知/错误密钥/停用 client，带 `WWW-Authenticate: Basic realm="oauth2"`）；
  `unsupported_grant_type` 400；`invalid_scope` 400；`server_error` 500。
- 中间件校验（`/api/open/*` 专用 `serveOAuthOpenAPI`）：Bearer → SHA-256 → 令牌存在、未撤销、未过期 → 客户端存在且启用 → 注入
  `oauthPrincipal{ClientID, ClientRef, TenantID, Scopes}` + 租户上下文。**JWT 会话不能调用开放 API（401 invalid_token）**；普通 API 也不接受 OAuth 令牌。
- 签发令牌写审计 `oauth.token.issue`（client/scopes/expires_in）；更新 `last_used_at`。

### 2.3 客户端管理 API（admin）

| 方法 | 路径 | 说明 |
|---|---|---|
| `GET` | `/api/oauth/clients` | `{items, scopes, default_scopes, token_endpoint, grant_types}`；不返回哈希/密钥 |
| `POST` | `/api/oauth/clients` | `{name, description?, scopes?, enabled?}` → 201 `{item, client_id, client_secret, secret_shown_once:true}`；`client_id=dtp_cli_…`、`client_secret=dtp_cs_…`（仅此一次返回） |
| `PATCH` | `/api/oauth/clients/{id}` | `{name?, description?, scopes?, enabled?}`；停用会撤销该客户端所有令牌 |
| `DELETE` | `/api/oauth/clients/{id}` | 删除客户端及其令牌；404 重复删除 |
| `POST` | `/api/oauth/clients/{id}/rotate-secret` | 新 `client_secret`（仅返回一次）+ 撤销旧令牌 → `{item, client_secret, revoked_tokens}` |
| `POST` | `/api/oauth/clients/{id}/revoke-tokens` | 撤销该客户端全部未撤销令牌 → `{ok, revoked}` |

校验：name 1–80、description ≤300、scopes 合法、enabled 默认 true。
审计：`oauth.client.create/update/delete/rotate_secret/revoke_tokens`。
配置存于 `oauth_clients`（`oauth_clients_tenant_idx`）；`client_id` 全局唯一（`/oauth/token` 跨租户查找）。

### 2.4 开放 API（`/api/open/v1`，Bearer = OAuth access token；租户来自令牌）

| 方法 | 路径 | scope | 说明 |
|---|---|---|---|
| `GET` | `/api/open/v1` | 任意有效令牌 | 端点发现（服务名/版本/端点/所需 scope） |
| `GET` | `/api/open/v1/events` | `events:read` | 事件查询：`type/severity/status/camera_id/from/to/q/attr.<key>/sort/limit(1–200,默认50)/offset`；返回 `{items,total,limit,offset,client_id}`（事件含 `attributes`；不限区域，租户级） |
| `GET` | `/api/open/v1/events/{id}` | `events:read` | 事件详情 `{item}`；不存在 404 |
| `GET` | `/api/open/v1/cameras` | `cameras:read` | 相机列表（**脱敏**：不含 `source_url` 等可能含凭据字段；含 area_name、状态、坐标、record_enabled、stream_url 相对路径等） |
| `GET` | `/api/open/v1/stats/summary?days=7` | `stats:read` | 统计摘要 `{days, from, to, summary}`（1–90 天） |
| `POST` | `/api/open/v1/detections` | `ingest:write` | 与 `/api/ingest/detections` 相同的检测契约（`{camera_code, ts?, detections[]}` → 规则引擎 → 事件/轨迹/通知/预案/集成适配器）→ 202 `{accepted, dropped, events, tracks}` |

- 缺少/无效/过期/撤销令牌 → 401 `invalid_token`（`WWW-Authenticate: Bearer error="invalid_token"`）；
  令牌 scopes 不含所需 scope → 403 `insufficient_scope`（`WWW-Authenticate: Bearer error="insufficient_scope", scope="…"`）；
- 开放 API 不按用户区域过滤（客户端属于租户，可访问租户全部相机/事件）；`attr.*`、`from/to` 等解析与 `/api/search/events` 一致。
- 无按客户端限流（沿用全局 ingest 限制/配额检查）；无每请求审计（仅令牌签发/管理操作与投递审计）。

## 3. 集成适配器（出站 Webhook）

### 3.1 适配器 API

| 方法 | 路径 | 权限 | 说明 |
|---|---|---|---|
| `GET` | `/api/integrations/adapters` | read | `{items, kinds, event_types, severities, signature}`；不返回 `secret`（`secret` 字段 JSON 隐藏，仅 `secret_hint`） |
| `POST` | `/api/integrations/adapters` | admin | `{name, kind, description?, webhook_url, secret?, enabled?, event_types?, severities?, timeout_seconds?, max_attempts?, backoff_seconds?, signature_header?}` → 201 `{item, secret, secret_shown_once:true}`；`secret` 留空自动生成 `dtp_is_…` |
| `GET` | `/api/integrations/adapters/{id}` | read | 单条 |
| `PATCH` | `/api/integrations/adapters/{id}` | admin | 部分更新（`name/kind/description/webhook_url/enabled/event_types/severities/timeout_seconds/max_attempts/backoff_seconds/signature_header`）；不改 secret（用 rotate-secret） |
| `DELETE` | `/api/integrations/adapters/{id}` | admin | 删除（投递历史保留） |
| `POST` | `/api/integrations/adapters/{id}/rotate-secret` | admin | 新签名密钥（仅返回一次） |
| `POST` | `/api/integrations/adapters/{id}/test` | admin | `{event_id?}`；指定事件或**最新事件**；忽略过滤条件同步投递一次（含重试）→ `{delivery, adapter}`；无事件 → 400 `no_events` |
| `GET` | `/api/integrations/deliveries?adapter_id=&event_id=&limit=50` | read | 投递记录（新→旧；limit 1–200） |

校验：`name` 1–80；`kind` ∈ fire/access/broadcast/eam/mes/generic；`webhook_url` 必须 http(s)、≤500；
`event_types` ∈ 6 种事件类型（空=任意）；`severities` ∈ info/warn/critical（空=任意）；
`timeout_seconds` 1–30（默认 5）；`max_attempts` 1–5（默认 3）；`backoff_seconds` 0–60（默认 1）；
`signature_header` 默认 `X-DTP-Signature`（合法 header name）；`secret` 若提供 8–200 字符。
审计：`integration.adapter.create/update/delete/rotate_secret`、`integration.test`、`integration.deliver`（每次投递，含自动）。

### 3.2 投递协议（签名 / 重试 / 审计）

自动触发：`acceptIngest`（含开放 API ingest）在事件持久化后调用 `triggerIntegrations`（`context.WithoutCancel` + 90s 超时 goroutine；
不阻塞 ingest）：对所有 `enabled` 且匹配 `event_types`（空=任意）与 `severities`（空=任意）的适配器逐事件投递。

请求：`POST <webhook_url>`，`Content-Type: application/json`，原始请求体：

```json
{"delivery_id":"dlv_…","kind":"event",
 "adapter":{"id":"int_…","name":"消防联动适配器","kind":"fire"},
 "event":{…完整事件对象，含 attributes…},"sent_at":"2026-…Z","source":"digital-twin-platform"}
```

Headers：

| Header | 值 |
|---|---|
| `X-DTP-Delivery-ID` | `dlv_…`（同一次投递的所有重试共用） |
| `X-DTP-Adapter` | 适配器 id |
| `X-DTP-Event-ID` | 事件 id |
| `X-DTP-Timestamp` | Unix 秒（投递开始时刻） |
| `X-DTP-Signature`（或自定义 `signature_header`） | `sha256=` + hex(HMAC-SHA256(secret, timestamp + "." + raw_request_body)) |

**验证示例（Python）**：`hmac.new(secret.encode(), timestamp.encode()+b"."+raw_body, hashlib.sha256).hexdigest()` 与 header 去掉 `sha256=` 比对。

- 重试：最多 `max_attempts` 次；每次请求超时 `timeout_seconds`；失败后等待 `backoff_seconds × attempt` 秒（0=不等待）再试；
  2xx 即成功；重试复用同一 body / delivery_id / timestamp / signature（接收方可按 `X-DTP-Delivery-ID` 幂等去重）。
- 结果写入 `integration_deliveries`：`status(success|failed)`、`attempts`、`http_status`（最后一次）、`duration_ms`（总耗时）、
  `error`（最后错误，≤400 字）、`request_sha256`、`response_snippet`（≤300 字）、`triggered_by(auto|manual)`；
  并更新适配器 `last_delivery_at/last_status/last_error`。
- 每次投递写审计 `integration.deliver`（adapter/event/status/attempts/http_status/triggered_by；自动投递 actor=system）。
- 手动 `test` 写 `integration.test`；请求标题/过滤不参与测试（可用任意事件验证签名/重试）。
- 非 2xx、超时、连接失败均记录为 failed 并保留在投递记录中；不阻断事件入库（异步）。

## 4. 前端（侧栏「第三方」`ThirdPartyPanel.vue`）

- **OAuth2 客户端**：说明令牌端点/开放 API；客户端卡片（名称、启停、client_id、secret 前缀、scopes chips、创建/最近换令牌/创建人）；
  按钮（admin）：新建客户端（弹窗：名称/描述/scopes 多选/启用）、停用/启用、轮换密钥、撤销令牌、删除；
  新建/轮换后顶部黄色横幅显示 `client_id` + `client_secret`（仅显示一次，可关闭）。
- **集成适配器**：说明签名/重试/测试语义；适配器卡片（名称、类型中文、启停、secret 前缀、URL、过滤类型/等级、超时/重试/退避/签名头、
  最近投递状态与错误）；按钮（admin）：新建适配器（弹窗：名称/类型/URL/描述/密钥/超时/最多尝试/退避/签名头/事件类型与等级多选/启用）、
  测试投递、编辑、停用/启用、轮换密钥、删除；创建/轮换后黄色横幅显示 `secret`（仅一次）。
- **投递记录**：按事件 ID 过滤；记录卡片（状态、适配器、触发方式、时间、事件/类型/相机、尝试次数、HTTP、耗时、错误、响应片段）。
- 非 admin 只读（列表/投递记录可见，写操作需管理员）；版本 P63.0。
- 截图：`docs/screenshots/p63-thirdparty.png`（客户端+适配器）、`p63-deliveries.png`（投递记录）。

## 5. 验证

| 场景 | 结果 |
|---|---|
| OAuth + 开放 API（`TestOAuthClientCredentialsAndOpenAPI`） | viewer 403；创建客户端（secret 只返回一次；列表无 secret/hash、有 prefix）；错误密钥 401/Basic 认证/错误 grant 400/缺参 401；token 响应（Bearer/3600/scope）；开放 API 无令牌 401、JWT 401、有效 token 200；events 分页/type/attr 过滤/单事件/404；cameras 不含 source_url；stats 汇总；OAuth ingest 202 创建事件（attributes）；scope 收窄（cameras/stats/ingest 403 insufficient_scope；越权 scope 400）；短 TTL 过期 401；撤销令牌 401；轮换密钥后旧密钥/旧令牌失效、新密钥可用；停用→签发 401/旧令牌 401；删除 404；审计 |
| 适配器投递（`TestIntegrationAdaptersDelivery`） | 11 组非法输入 400；viewer 403；创建 secret 自动生成/prefix/默认值；列表无 secret；PATCH（改名/停用/启用/非法值）；手动投递：payload 信封/adapter/event、全部 header、**HMAC 签名按 timestamp+"."+raw body 精确校验**；失败两次后第 3 次成功（attempts=3, hits=3）；始终 500 → failed attempts=2/http=500/error；缺事件 404/缺适配器 404/viewer 403；投递列表 filter/limit；审计 `integration.test`+`integration.deliver`；轮换密钥后新签名使用新 secret；删除后历史保留 |
| 自动触发（`TestIntegrationAutoTrigger`） | 无事件时手动 test → 400 no_events；ingest smoke → 仅匹配适配器收到 1 次自动投递（disabled / 仅车辆适配器 0 次）；deliveries(event_id) 1 条 auto/success；适配器 last_status/last_delivery_at 更新；无 event_id 手动测试用最新事件成功 |
| PostgreSQL（`TestPostgresOAuthAndIntegrations`） | OAuth client create/get by id+client_id/list/update（不改 hash）/update secret/delete（级联删 token）；token create/get by hash（全局）/revoke（2→0）；adapter create/get/list/update（空 secret 保留原值/新 secret）/delete；delivery create/list（adapter/event/limit/排序）/删适配器保留/租户隔离；全 PG 套件连跑两次通过 |
| 实机联调 | 创建 OAuth 客户端（4 scopes）→ `POST /oauth/token`（Bearer,3600,全部 scope）；开放 API：info 200、events total 3、cameras 6、stats events 3；以 OAuth ingest smoke → 202 事件 `evt_3f5708119374d5a8` → **自动**投递到消防适配器（success/attempts 1/HTTP 200）；手动测试消防成功；手动测试不可达适配器 → **failed/attempts 2/connection refused**；投递记录 3 条；本地 sink 收到 `/fire` `kind=event` 的 smoke 事件（自动+手动各 1）；审计 `integration.deliver` |
| 浏览器 E2E | 第三方页：OAuth 客户端 1 个（client_id、scopes chips、secret 前缀、创建/上次换令牌）、适配器 2 个（消防/广播失败演示）、投递 3 条；点消防「测试投递」→ 投递记录变 4 条（手动测试/成功/HTTP 200/事件字段）；截图 2 张 |
| 回归 | `go test ./...`、`golangci-lint`、`pnpm typecheck/lint/build`、`make smoke` 263/263、CI 6 job、CI 无 ffmpeg 模拟覆盖率 ≥62% |

## 6. 已知限制（P63.0）

- OAuth2 仅 `client_credentials`（无授权码/刷新令牌/用户委托）；无 OIDC/JWKS/令牌自省端点；访问令牌为不透明随机串（DB 存哈希，非 JWT）；
  无按客户端限流/配额（仅全局 ingest 限流与租户配额）；令牌默认 TTL 3600s 不可按客户端配置（代码 `SetOAuthTokenTTL` 全局）。
- 开放 API 仅 5 个读/写端点 + 发现；不支持 `events:write`（ack/close 回写）、订阅/WebSocket、批量写、分页 cursor；事件搜索不按用户区域
  （租户级）；无按请求审计（仅签发/管理与投递审计）；相机 `stream_url` 为相对路径可暴露内部路由（无凭据；`source_url` 已剔除）。
- 客户端 secret / 适配器签名 secret：OAuth secret 仅存 SHA-256；**适配器 secret 为出站签名需可逆使用而明文存储**（列表不返回，仅 hint/一次返回）；
  建议部署时数据库/备份访问受控（生产可接 KMS 加密，未包含）。Webhook URL 与 secret 由管理员配置（无 URL 白名单/SSRF 防护，按管理面可信）。
- 适配器为单一出站 Webhook 模式：无入站回调/告警接收、无按厂商 SDK（消防/门禁/广播/EAM/MES 以通用 HTTP 适配器对接，真实系统需各自网关转换）；
  无自定义 headers/body 模板/字段映射（固定信封）；无签名验签入站；无持久队列/死信/重放（自动投递为内存 goroutine，进程退出可能丢失在途投递；
  重试仅内联最多 5 次）；无投递并发限制；无按适配器启用/停用的审计历史（审计日志含）。
- 适配器自动投递在 `acceptIngest` 中与 P59 预案并行触发（两者独立）；P61 设备工单/质量诊断不触发适配器（仅事件）。事件被人工标记误报不撤回已投递。
- 手工测试用最新事件（不筛选）；测试投递不计入 `triggered_by=auto`，不改变自动过滤语义；投递历史默认取 50 条（最多 200），无导出/清理任务
  （租户删除会清理）。真实消防/门禁/EAM/MES 系统与签名校验对方实现属外部集成依赖，本阶段以本地 sink + HMAC 精确校验交付。
