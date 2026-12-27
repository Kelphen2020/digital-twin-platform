# 平台培训材料 · 讲师手册（P69.0）

> 配套：`docs/USER_MANUAL.md`（操作手册）、`docs/TRAINING_SLIDES.md`（30 页幻灯片提纲）、`docs/QUICK_REFERENCE.md`（一页速查卡）、`docs/PILOT_PLAN.md`（试运行）。
> 建议课时 **4 小时**（3h 讲授+演示 + 1h 实操/答疑），每班 8–20 人，环境为演示站点 `http://127.0.0.1:5173`（账号见速查卡）。

## 1. 培训对象与目标

| 对象 | 建议课时 | 目标 |
|---|---|---|
| 值班员/安保（operator/viewer） | 2h（模块 A+B） | 会看事件、处置事件、看视频/回放、用检索、会手机端确认、知道 AI 复核只作参考 |
| 管理员/系统管理员（admin） | 4h（A–D） | 会用户/租户/设置/报表/第三方 OAuth/预案/治理/资产/合规/审计；会跑 smoke 与基本排障 |
| 运维/交付工程师 | 4h + 附加 1h | 会启停、环境变量、日志、告警、K8s/Helm 部署与回滚、备份、安全清单、最终验收脚本 |

**学完应能**：独立完成一次「告警→确认→工单→关闭/误报」闭环；配置一次误报治理规则并解释建议；创建一条预案并查看执行历史；导出一份 xlsx 周报并配置定时推送；用 OAuth 令牌调用开放 API；创建集成适配器并查看签名投递；查看合规水印/审计/通知日志；导入一个 3D 资产并应用；手机端完成事件确认；执行 `make smoke` 与 `scripts/final_acceptance.sh` 并读懂结果。

## 2. 课程安排

| 模块 | 时长 | 内容 | 产出 |
|---|---|---|---|
| A 概览与值班台 | 45min | 平台定位/边界、角色、3D 场景、事件流、详情动作、VLM 复核、视频接入/巡逻/回放 | 演练：确认一严重事件、关闭一事件、标记一误报、看一次回放 |
| B 检索、治理、预案、运维、报表 | 60min | 目标检索/以图搜图/NL 检索；误报反馈/规则/建议；预案 DAG/运行历史；运维诊断/工单；xlsx/定时推送 | 演练：搜 `蓝色 车辆`、应用阈值建议、建预案、导周报、看投递记录 |
| C 管理、集成、合规、资产 | 60min | 用户/租户/设置；OAuth 客户端+开放 API；Webhook 适配器+签名；水印/脱敏/审计留存/Alertmanager 通知；资产导入/应用/标定验证 | 演练：OAuth 取令牌调 `/api/open/v1/events`；导入 GeoJSON 并应用；跑标定脚本 |
| D 部署、运维与安全 | 45min | `make dev-guard`/`make sim`/`make smoke`；环境变量/日志/排障；K8s/Helm 渲染与演练；备份/回滚；`scripts/final_acceptance.sh`；安全清单/外部依赖 | 演练：看 `api.log` 请求行、`/api/media/status`、`helm template` 数资源、解释外部依赖清单 |
| 实操与答疑 | 30min | 分组完成「值班员考核任务卡」；讲师点评；问卷 | 考核记录/问题清单 |

## 3. 讲师演示脚本（逐步）

### 演示 1：事件闭环（10min，admin 或 operator）
1. 登录 `operator` → 3D 场景自动显示事件流；点顶部筛选「严重」；点一条严重事件。
2. 事件详情 →「录像回放」看事发前后；关闭浮层。
3. 点「VLM 智能复核」→「AI 复核」→ 读建议确认/置信度/是否用快照；强调**不会自动改状态**，由人决定。
4. 点「确认」→ 状态变为已确认/已升级提示；点「派单」→ 生成工单（工单 tab 可见）；点「关闭事件」填备注 → 状态 closed；对另一条点「标记误报」→ false_positive（治理 tab 误报率变化）。
5. 说明 viewer 只读、operator 仅区域（可尝试对 cam_002 事件无权限）。

### 演示 2：检索与自然语言（8min）
1. 检索 → 输入 `最近2小时 严重 蓝色车辆` 点「AI 解析并检索」→ 展示 chips/explanation/回填筛选/facets/结果卡。
2. 点「以图搜图」用 `docs/screenshots/p60-*.png` 或事件快照上传 → 相似度列表；打开事件详情看快照/同行分析。
3. 换结构化条件（类型/等级/时间/属性 `牌=…`）→ 展示分面。

### 演示 3：治理与预案（12min）
1. 治理 → 看某相机误报率与自适应阈值建议 →「应用」；说明规则：多帧/轨迹时长/框面积/时间窗。
2. 预案 → 新建或用现有「严重事件→通知+工单」→ 编辑 JSON DAG → 保存并启用；触发一条严重事件（或「测试」）→ 运行历史看并行/重试/审计；讲 continue_on_error。
3. 提醒：`make smoke` 会自动隔离治理规则与预案，避免测试干扰。

### 演示 4：报表与推送（8min）
1. 报表 → 类型「汇总」+ 近 7 天 →「导出 xlsx」→ 打开下载文件查看 14 表/页脚水印/文件说明。
2. 配置定时推送（generic/feishu + webhook URL + 频率）→「立即生成并推送」→ 投递记录与下载；解释 skipped/failed。

### 演示 5：集成（10min）
1. 第三方 → 新建 OAuth 客户端 → 复制一次性 secret → 终端取 token → 调 `/api/open/v1/events?limit=3` → 展示；JWT 调开放 API 会 401。
2. 新建适配器（消防，事件类型 smoke，webhook 指向演示 sink 或 `https://httpbin.org/post`）→「测试投递」→ 投递记录（尝试次数/HTTP/签名）→ 说明 HMAC 验签公式。

### 演示 6：合规与审计（6min）
1. 合规 → 水印/脱敏设置、截屏留痕（顶栏）→ 生成 trace；审计按 action 搜 `vlm.review`/`report.export`/`alert.webhook`/`scene.asset.import`；导出 CSV。
2. 通知：设置→通知 webhook；用 Alertmanager 测试告警 POST → 通知日志/审计；讲 ALERT_WEBHOOK_TOKEN。
3. 强调 180 天留存、等保自评非测评、外部依赖清单。

### 演示 7：三维资产与标定（8min）
1. 资产 → 导入 `docs/examples/assets/sample_buildings.geojson`（名称/kind/高度/立即应用）→ 看对象/三角形/LOD/实例化建议 → 应用/刷新场景 → 3D 中出现导入楼宇；查看 glTF URL。
2. 标定：`python3 scripts/calibration_validate.py --cases docs/examples/calibration_cases.json --check`；解释 clean/noisy/outlier 负向对照；打开 `docs/CALIBRATION_REPORT.md`；相机详情显示「已标定 RMSE」。

### 演示 8：运维与部署（10min，交付/运维）
1. `make smoke` → 263 项 PASS；`bash scripts/final_acceptance.sh` → 报告；`helm template` 资源数；`bash scripts/k8s_drill.sh render`；`docker compose config -q`。
2. 打开 `api.log` 找一条 `http_request`（request_id/status/duration_ms）；`/api/media/status`、`/api/inference/status`；排障场景：ffmpeg 缺失→503 `media_unavailable`；VLM 上游失败→502 `vlm_error`。
3. 备份/回滚：`scripts/backup.sh`、`k8s_drill.sh rollback`（需集群）；说明无集群时仅渲染校验。

## 4. 学员实操任务卡

**任务卡 1（值班员，15min）**：登录 → 找一条严重事件 → 看回放 → 做 VLM 复核 → 确认 → 派单 → 关闭；把另一条人员事件标记误报并填写原因；手机端（浏览器 390 宽或 F12 设备模式）确认一条事件并截图给讲师。验收：处置记录完整、状态正确、手机底部导航可用。

**任务卡 2（管理员，20min）**：导出 7 天汇总 xlsx 并打开核对表数；创建「周报」定时推送（generic）并立即生成；新建 OAuth 客户端并成功调用 `/api/open/v1/stats/summary?days=7`；创建适配器测试投递一次；把水印模板改成 `{tenant}·{user}` 并验证导出响应头/文件页脚变化（完成后恢复）。

**任务卡 3（运维，20min）**：按 `docs/OPERATIONS.md` 重启 API/Web；确认 `/api/health`、smoke；`/api/media/status` 看 cam_001 HLS；在 `api.log` 找一条 `/api/ai/search-intent` 请求行；导入 `sample_floorplan.dxf`（layer_heights `{"BUILDING":22,"SHED":6}`）并应用；解释 Helm 4 场景资源数与 kubeconform 98/98 的含义。

## 5. 测验题（10 题，答案在下方）

1. 事件处置状态有哪些？误报标记后还能恢复吗？
2. VLM 复核会修改事件状态吗？如何切换真实 VLM？
3. 手机端底部导航有哪四项？移动端不显示哪些 3D 功能？
4. `/api/open/v1/*` 用什么凭证？与 JWT 有何不同？secret 丢失怎么办？
5. 集成适配器签名如何计算/校验？重试失败在哪里看？
6. 导出的 xlsx 中安全考核/设备考核分数公式要点？无事件的相机得几分？
7. 误报治理的规则有哪些？自适应阈值建议如何生效？
8. 预案 DAG 的并行、重试、超时/continue_on_error 如何配置？
9. 三点：资产管线支持哪些格式与限制？LOD/实例化提示是否自动生效？标定验证的负向对照是什么？
10. 生产上线前安全清单至少列出 6 项必须核对的内容；哪些属于外部依赖？

**答案**：1) new/acked/closed/false_positive/review（+升级标记）；误报是终态之一，可由有权限用户重开/重新处置（按现行 API）。2) 不会；`VLM_PROVIDER=openai` + `VLM_BASE_URL/VLM_API_KEY/VLM_MODEL` 重启 API（`auto` 且 base/model 均配置即 OpenAI）。3) 概览/事件/视频/菜单；不显示 3D 场景/测距/巡逻轨迹。4) OAuth2 client_credentials access_token；JWT 不能调开放 API；secret 仅一次性显示，丢失需轮换（旧密失效）或重建客户端。5) `sha256=hex(HMAC_SHA256(secret, X-DTP-Timestamp + "." + raw body))`；投递记录（attempts/http_status/error）与适配器详情/事件过滤。6) 见 `docs/API_P62.md`：安全考核按严重/高/中/低权重与处置时效/误报率等启发式扣分；设备考核按在线/质量/录像/维保等；无事件相机安全分 100。7) 多帧确认、轨迹时长、框面积、时间窗，以及按相机/类型误报率建议阈值；一键应用写回规则并审计。8) `level` 并行；每动作 `retries/retry_backoff_ms/timeout_ms/continue_on_error`；见 `docs/API_P59.md`。9) GeoJSON Polygon/MultiPolygon、OBJ v/f、简化 DXF 闭合 LWPOLYLINE/POLYLINE；无 STL/IFC/STEP/DWG/纹理/减面；LOD/实例化仅为建议（未自动切换）；负向对照 `cam003-outlier`（+9m 离群，预期超阈值 FAIL → 用例 PASS）。10) 改默认密码/JWT_SECRET/INGEST_TOKEN/ALERT_WEBHOOK_TOKEN、TLS/反代、最小权限、网络出口/入站白名单、日志/审计留存、备份恢复、SBOM/依赖扫描/工具链升级、K8s securityContext/Secret/NetworkPolicy、等保/供应商/机房等（外部见 MLPS §5）。

## 6. 培训评估与记录

- 出勤表、任务卡完成截图、测验得分（≥8/10 通过）、问卷（内容/节奏/环境/讲师 1–5 分）。
- 复训：新版本发布/季度一次；新值班员入职 1 周内完成模块 A+B。
- 培训材料版本与平台版本同步（P69.0）；课件提纲见 `TRAINING_SLIDES.md`，可据其制作 PPT（`office` 技能/内部模板）。
