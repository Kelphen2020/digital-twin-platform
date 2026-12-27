# P67.0 VLM 增强（OpenAI 兼容 VLM 客户端 · 事件截图/描述复核 · 自然语言检索意图解析 · mock provider）

> 路线图 P67。交付：`internal/vlm` 可插拔适配器（OpenAI 兼容 `chat/completions` + 无密钥 mock）、事件 AI 复核（快照+元数据 → 结构化结论，
> 落库 `event_vlm_reviews`）、自然语言检索意图解析（规则/LLM → 结构化 intent；可选执行检索）、`/api/ai/*`、SearchPanel「自然语言检索」、
> EventDetail「VLM 智能复核」；单测/API 测试/PostgreSQL 测试/实机 mock 与浏览器 E2E。

## 1. 可插拔 VLM 适配器（`internal/vlm`）

```go
type Provider interface {
    Info() Info
    Review(ctx, ReviewRequest) (ReviewResult, error)
    ParseSearchIntent(ctx, IntentRequest) (SearchIntent, error)
}
```

| 实现 | 触发 | 说明 |
|---|---|---|
| **OpenAI 兼容**（`openai.go`） | `VLM_PROVIDER=openai`（要求 base+model），或 `auto` 且 `VLM_BASE_URL`+`VLM_MODEL` 均配置 | `POST {VLM_BASE_URL}/chat/completions`；`Authorization: Bearer {VLM_API_KEY}`（key 为空则不发）；`{model, messages:[system,user], temperature, max_tokens}`；视觉请求的 user content 为 `[{type:"text"},{type:"image_url",image_url:{url:"data:image/jpeg;base64,…"}}]`；解析 `choices[0].message.content`（字符串或 `[{type:"text",text}]` 数组）；容忍 ```json 代码块```
| **Mock**（`mock.go`） | 默认（`auto` 且未配置 base/model）、`VLM_PROVIDER=mock`，或显式 openai 配置缺失时启动回退 | 确定性启发式，不调用外部；事件复核按元数据规则；意图解析按中英文关键词规则；带 `mock` 标签 |

**配置（环境变量，进程级）**：

| 变量 | 默认 | 说明 |
|---|---|---|
| `VLM_PROVIDER` | `auto` | `auto` / `mock` / `openai`（别名 `openai-compatible`、`vlm`）；未知值启动时回退 mock 并记日志 |
| `VLM_BASE_URL` | 空 | OpenAI 兼容 API 根（含 `/v1`），例如 `https://api.openai.com/v1`、`http://127.0.0.1:8000/v1`（vLLM）、`http://127.0.0.1:11434/v1`（Ollama） |
| `VLM_API_KEY` | 空 | Bearer key；本地 vLLM/Ollama 可留空（此时 `api_key_configured=false`） |
| `VLM_MODEL` | 空 | 模型名（如 `gpt-4o-mini`、`Qwen/Qwen2.5-VL-7B-Instruct`） |
| `VLM_TIMEOUT_SECONDS` | `30` | HTTP 超时（`VLM_TIMEOUT_SECONDS`） |
| `VLM_MAX_TOKENS` | `600` | 生成上限 |
| `VLM_TEMPERATURE` | `0.2` | 采样温度 |

- 启动日志：`api: VLM provider=<name> mode=<mock|openai> model=<…> base_url_configured=<bool> api_key_configured=<bool>`；配置错误（如 `VLM_PROVIDER=openai` 缺 base/model）→ 回退 mock。
- **`GET /api/ai/status`**（read）：`{provider:{name,mode,model,base_url?,api_key_configured,mock,capabilities:["event_review","search_intent"]}, configured_via:{…}, disclaimer}`；
  **永不返回 API key**（只返回是否已配置）；`base_url` 仅用于排障（管理员可读）。
- 安全：API key 只放 `Authorization` 头；不写日志/审计；审计只记录 provider/model/verdict/latency；外部调用由 API 进程发起（需网络出站，运维可配代理/白名单）。
- 错误语义：上游非 2xx/超时/响应非 JSON/缺少 choices/内容空 → `502 {"error":"vlm_error","message":"…"}`（截断上游响应 240 字）；失败**不写入**复核记录；mock 不会失败。
- 测试（httptest 假上游）：请求 path/Authorization/model/messages/图文 data URL；fenced JSON 解析；content-parts 响应；无图文本请求；502/非 JSON/缺 choices/超时错误；`SanitizeIntent` 清洗模型脏输出；`Select` 组合（auto/mock/openai/缺失/未知）→ 见 `internal/vlm/vlm_test.go`。

## 2. 事件截图/描述复核

- 数据：迁移 `031_p67_vlm.sql` 新增 `event_vlm_reviews`（id, tenant_id, event_id, provider, model, verdict, confidence, description, reason,
  tags jsonb, suggested_action, used_image, latency_ms, raw_response, actor, created_at；索引 tenant+event+created_at desc、tenant+created_at desc；租户删除清理）。
  Store：`CreateEventVLMReview` / `ListEventVLMReviews`（内存 + PostgreSQL；列表新→旧，limit 1–100）。
- **`POST /api/ai/events/{id}/review`**（read + 事件相机可见性）：读取事件；若存在事件快照（P60 `POST /api/events/{id}/snapshot`）且 ≤6MB → 附带图片
  （`content_type`/宽/高）；否则仅元数据；调用当前 provider `Review`；成功写入一条 `EventVLMReview` 并返回 `{review, provider}`；
  写审计 `vlm.review`（event_id/verdict/confidence/provider/model/used_image/latency_ms）。**不自动修改事件状态/反馈/派单**。
- 复核结果字段：`id(vlm_…), event_id, provider, model, verdict(confirm|false_positive|uncertain), confidence(0–1), description, reason,
  suggested_action, tags[], used_image, latency_ms, actor, created_at`（`raw_response` 落库但 JSON 隐藏）。
- **`GET /api/ai/events/{id}/reviews?limit=10`**（1–50，read+可见性）→ `{items, total}`（新→旧）；前端打开事件自动加载最近一条。
- **Mock 复核规则**（确定性）：
  1. 属性 `mock_verdict ∈ {confirm,false_positive,uncertain}` → 直接采用（`tags` 加 `override`）；
  2. `status=false_positive` → `false_positive`；
  3. `confidence < 0.60` → `uncertain`；
  4. `severity=critical` 或 `confidence ≥ 0.85` → `confirm`；
  5. 其他（0.60–0.85 且非严重）→ `uncertain`。
  confidence：confirm ≈ 0.62+0.36×上报置信度(+0.04 若 critical，≤0.98)；false_positive 0.80（override 0.90）；uncertain 0.50。
  description 包含类型/相机/上报置信度/等级/时间；有快照时附「已附事件快照（1280×720，image/jpeg）」（`tags` 加 `with_snapshot`）；
  `mock_note` 属性可附线索（≤120 字）。`suggested_action`：confirm→确认并按预案派单；false_positive→人工复核后标记误报并回流样本；uncertain→人工复核/补拍/调录像。
- **OpenAI 复核**：system 提示要求只输出 JSON `{verdict,confidence,description,reason,suggested_action,tags}`；user 传事件元数据（事件ID/类型/等级/状态/置信度/相机/发生时间/属性）
  + 快照 `image_url` data URL 或「无快照，保守判断」。解析后 `sanitizeReview`（非法 verdict→uncertain；confidence 夹取；tags 去重≤10；空建议补默认；截断）。
- 测试：`TestVLMStatusAndEventReview`（mock 状态/无密钥；confirm/uncertain/false_positive；无图/有图 used_image；历史/limit/404/401；operator 越界 403；审计；真实 JPEG 快照上传后 1280×720 描述）；
  `TestVLMPluggableOpenAIAdapter`（通过 `SetVLM` 插入 OpenAI 适配器 + 假上游：状态含 base/model/key 配置但不泄 key；复核请求带 Bearer/模型/事件元数据/`data:image/jpeg;base64` → 解析 false_positive/0.91；上游 500 → 502 且不落库）；
  `TestPostgresEventVLMReviews`（字段/tags/raw、排序、limit、租户隔离、全 PG 套件×2）。

## 3. 自然语言检索意图解析

- **`POST /api/ai/search-intent`**（read）：body `{query(1–500字), execute?(默认 true), limit?(1–100, 默认 20)}`。
  1. 取当前用户可见相机列表（operator 仅区域相机，admin/viewer 全部）作为上下文；
  2. 调用 provider `ParseSearchIntent({query, now, cameras})` → `SearchIntent`（并 `SanitizeIntent`：非法枚举清空；相机仅可解析到可见列表；attrs ≤12、键小写≤40/值≤80；时间 RFC3339 且 from>to 交换；`sort` 仅 occurred_desc/asc）；
  3. 若 `execute`：构造与 `/api/search/events` 相同的 `store.EventSearchFilter`（type/severity/status/camera_id/q/attrs/from/to/sort/limit），叠加可见性（`CameraIDs`），调用 `SearchEvents`；
     **按当前角色脱敏**（P64 masking，viewer/operator/oauth 字段掩码）；`limit` 生效；无可见相机 → 直接空结果（不发起无范围查询）；
  4. 响应：`{query, intent, provider, executed, limit, warning?, items:[事件…], total}`；`execute=false` 时 `executed:false, items:[], total:0`，仍返回 intent；
  5. 写审计 `vlm.search_intent`（query 截断 200、条件、executed、total、provider/model）。
- `SearchIntent` 字段（`intent`）：`type, severity, status, camera_id, camera_code, attrs, q, from, to, sort, explanation`。
- **Mock 意图规则**（`mock.go`，中英文关键词）：
  - 类型：未戴安全帽/安全帽/helmet→no_helmet；烟雾/烟/smoke→smoke；入侵/闯入/翻越/intrusion→intrusion；车辆/车/vehicle/car/truck→vehicle；人员/行人/person/people/人→person；其他/other→other；
  - 等级：严重/紧急/critical→critical；警告/告警/warn→warn；提示/一般/info→info；
  - 状态：误报/false_positive→false_positive；待复核/复核/review→review；已关闭/关闭/closed→closed；已确认/确认/acked→acked；待处置/未处理/未确认/new/pending→new；
  - 时间：`最近N分钟/分/小时/时/天`、`last N minutes/hours/days` → `[now−N, now]`；`今天/today` → 本地 00:00~now；`昨天/yesterday` → 前一日 00:00~23:59:59；
    `最近一周/近7天/last week` → now−7d~now；仅「最近/recent」→ now−24h~now；未提时间 → 不限制；
  - 相机：`CAM-\\d+`（大小写不敏感）匹配 code；或相机名称子串匹配；不在可见相机列表 → 丢弃相机条件；
  - 属性：`attr.key=value`、`key=value`（中文别名 `颜色→color`、`车牌/车牌号→plate`、`品牌→brand`、`类型→vehicle_type`、`区域→zone`、`朝向→direction`）；
    `车牌=京A12345`/`plate` → `plate`；颜色词（红/蓝/黄/绿/灰/白/黑/red/blue/…）→ `color=red|blue|…`；显式 `颜色=蓝色` 规范化为 `blue`；
  - 关键词：引号内容 `"…"`/`“…”` → `q`；若完全未识别到任何结构化条件 → 原始 query 作为 `q`（关键词检索）；
  - `explanation`：「mock 规则解析：类型=…；等级=…；相机=…；时间=…；color=…」。
- **OpenAI 意图解析**：system 提示给出允许枚举/当前时间/时区/可选相机列表，要求只输出 JSON（字段同上 + explanation）；user 给当前时间/本地时间/时区/相机列表/查询；
  解析后 `SanitizeIntent`；支持的模型输出 `camera_id` 或 `camera_code`（按可见相机解析）；非法枚举/不存在相机被清空；时间支持 RFC3339/`YYYY-MM-DD HH:MM:SS`/`YYYY-MM-DD` 等。
- 测试：`TestVLMSearchIntentMock`（「最近1小时 蓝色 车辆」1h 窗口 + color=blue → 仅 evt_s_blue；execute=false；「严重 烟雾」2 条；operator 对 CAM-002 看不到 → 0 且相机条件被丢弃；
  viewer 可见；operator 结果 plate 掩码 `京A***45`、admin 原文；limit=1；无结构关键词回退 q；空/超长 400；401；审计）；
  `internal/vlm` 表驱动（12 条查询：最近2小时/昨天/近7天/今天/英文 last 30 minutes/颜色/车牌/引号/相机名/未知相机/无结构）；`TestVLMPluggableOpenAIAdapter`（OpenAI 意图 + 执行 → evt_p_vehicle；失败 502）。

## 4. 前端

- **SearchPanel「检索」**：新增「自然语言检索 · AI 意图解析」折叠块（`data-ai-search`）：
  - 输入框（`aria-label="自然语言检索"`，500 字）+「AI 解析并检索」；调用 `POST /api/ai/search-intent {execute:false}` →
    展示 provider/model、解析出的类型/等级/状态/相机/关键词/属性/时间 chips 与 explanation、warning；
  - 自动回填下方结构化筛选（type/severity/status/q/cameraId/from/to/attrs/sort，`datetime-local` 本地时间）并调用既有 `runSearch(true)` →
    复用原有 facets/卡片/分页/缩略图；「重置」同时清空 NL 输入与解析结果；
  - 错误内联「意图解析失败：…」；mock/OpenAI 均可用。
- **EventDetail「VLM 智能复核」**（`data-vlm-review`，位于操作区与处置记录之间）：
  - 打开事件自动加载最近一次复核（`GET /api/ai/events/{id}/reviews?limit=3`）；「AI 复核」按钮调用 `POST /api/ai/events/{id}/review`；
  - 结果卡：verdict 徽章（建议确认绿色 / 疑似误报红色 / 需人工复核黄色）、置信度、provider·model、是否使用快照、description、依据、tags、建议、时间、actor、latency；
  - 错误内联（VLM 复核失败…）；不改变事件状态；仍通过既有按钮确认/关闭/标记误报（人工采纳 AI 建议）。
- 样式：`.vlm-block/.vlm-result/.vlm-badge/.vlm-tag/.search-nl*`（`main.css` 末尾 P67 段）；移动端沿用 P66 布局。
- 截图：`docs/screenshots/p67-search-nl.png`（NL 输入/解析 chips/筛选）、`p67-search-nl-results.png`（回填筛选后的 4 条结果/ facets）、
  `p67-vlm-review.png`（烟雾事件详情 + VLM 复核结果：建议确认 98% · mock · 已使用事件快照 · tags）。

## 5. 实机验证（mock provider，无外部密钥）

- 重启 API（默认 `VLM_PROVIDER=auto`、无 base/model）→ 日志/mock；`GET /api/ai/status` → `mock / mock-heuristic-v1 / mock=true / caps=[event_review,search_intent]`。
- 种入：蓝色车辆（attrs color=blue、plate=京A12345、mock_verdict=false_positive）、蓝色车辆（正常）、红色车辆、烟雾（critical，上传 `sample_live.jpg` 1280×720 快照）、
  蓝色人员（mock_verdict=uncertain）。复核结果：烟雾 **confirm / 0.98 / used_image=true**（描述含「已附加事件快照（1280×720，image/jpeg）」）；false_positive 事件 **false_positive / 0.9**；
  正常蓝色车辆 **confirm / 0.94**；uncertain 人员 **uncertain / 0.5**；历史查询 1 条；审计 `vlm.review` 4 条、`vlm.search_intent` 6 条。
- NL 检索（admin）：`最近1小时 蓝色 车辆` → intent `type=vehicle, attrs.color=blue, from/to ~1h`，**total 3**；
  `严重 烟雾` → `smoke+critical`，total 1；`今天 待处置 车辆` → `vehicle+new+今天`，total 7；
  `CAM-001 的蓝色车辆 车牌=京A12345` → `vehicle + cam_001 + color=blue + plate=京A12345`，total 1；`execute=false` → 0（仅 intent）；viewer `蓝色 车辆` → 3。
- 浏览器 E2E（1440×1000，admin）：检索页 NL 输入「最近1小时 蓝色 车辆」→ chips（provider mock、类型 车辆、color=blue、起止时间）+ explanation；自动回填（type=vehicle、from/to、attrs color/blue）→
  facets 命中 4 条（车辆 4 · 提示 4 · CAM-001 4）；「严重 烟雾」→ 1 条；点「查看详情」→ 事件详情自动加载复核（建议确认 98% · mock · 已使用事件快照）；点「AI 复核」→ 新结果 confirm 0.98；
  0 运行时异常。截图 3 张。
- 回归：`go test ./...`、`golangci-lint`、`pnpm typecheck/lint/build`、`make smoke` 263、CI 7 job 全绿；CI 无 ffmpeg 覆盖率 ≥62%。

## 6. 已知限制（P67.0）

- 无真实外部 VLM 密钥/GPU：仅通过 httptest 假上游验证 OpenAI 兼容协议（请求格式/鉴权/图文/解析/错误/超时），**未对真实 OpenAI/Qwen-VL 服务做端到端实测**；
  真实模型的 JSON 遵循度/视觉判断质量取决于模型与提示；模型输出非 JSON 时直接 502（不自动重试/降级 mock）；mock 仅基于元数据/标签规则，**不做真实视觉理解**（不等于 AI 识别）。
- 配置为进程级环境变量（非按租户/按用户/UI 可改）：改 provider 需重启 API；API key 明文在环境变量/部署 Secret 中（不返回接口/不落审计）；无 KMS 集成；`/api/ai/status` 暴露 base_url/model（管理员可读）。
- 复核：同步调用（占用请求直到模型返回，默认超时 30s；无异步队列/流式/重试/缓存/去重/成本与 token 计量）；每次点击新增一条记录，历史无清理任务（仅租户删除清理）；
  只支持单张事件快照（≤6MB）+元数据，不支持视频多帧/时序推理；不自动把结论写回事件反馈/状态/工单（人工采纳）；无审批/引用溯源（raw_response 落库但界面不展示）；
  快照由人工上传（未自动抓取）；复核权限为 read+事件可见（viewer 也可触发，会产生外部调用成本；生产可改用 `PermEventAction`）。
- 意图：mock 规则覆盖有限（中英文常见词；同义词/否定/复杂组合/模糊时间如「上周三」不支持）；「告警」会命中 warn 等级；「人」等单字匹配可能过宽；
  OpenAI 意图依赖模型 JSON；时间默认服务器本地日界；`q` 关键词回退对中文分词不友好；只执行单页（无分页 offset/facets）；attrs 精确等值匹配；相机名子串匹配可能歧义；
  意图解析不记忆用户偏好/不纠错；`execute=false` 前端只回填筛选，实际检索由 `/api/search/events` 完成（两处过滤语义保持一致，但 facets/分页由后者提供）。
- 存储/审计：`raw_response` 可能含模型原文（占用空间；未脱敏）；复核记录不随事件删除而清理（仅租户清理）；无 schema 版本化；`event_vlm_reviews` 未做数据量/归档治理。
- 安全/合规：外部 VLM 会接收事件快照（可能含车牌/人脸等个人信息）与属性，需评估数据出境/第三方处理协议；无内容审核/提示注入防护（快照/属性文本直接进提示）；
  无模型输出可解释性保证；等保自评（P64）中与外部 AI 服务相关的供应商管理属外部依赖。
