# 数字孪生安防平台 · 用户手册（P69.0 最终交付）

> 适用于 P0–P68 全部功能（最终版本 P69.0 文档集）。演示环境默认地址：Web `http://127.0.0.1:5173`、API `http://127.0.0.1:8080`。
> 演示账号：`admin / Admin@123456`（管理员）、`operator / Operator@123`（值班员，仅负责区域）、`viewer / Viewer@123`（只读）。**生产环境必须修改密码/密钥。**

## 1. 平台能做什么

| 能力 | 说明 | 入口 |
|---|---|---|
| 三维态势 | 园区 2.5D/3D 场景、相机视锥、事件上图、轨迹、测距/框选/巡检、导入 glTF 资产 | 首页 3D 场景 |
| 实时事件 | 事件流、等级/类型筛选、确认/关闭/派单/误报/复核、快照、录像回放、同行分析、VLM 复核 | 事件流 / 事件详情 |
| 视频接入与回放 | RTSP/HLS/文件/测试源 → HLS 网关、ONVIF 探测/发现、GB28181 适配层、分段录像与时间轴回放、1/4/9/16 视频墙与巡逻 | 视频接入 / 巡逻 / 录像 |
| AI 与治理 | 可插拔推理（motion/yolo）、误报反馈与阈值建议、联动预案 DAG、目标检索/以图搜图、VLM 复核/自然语言检索 | 治理 / 预案 / 检索 / 详情 |
| 设备运维 | 在线率、ffmpeg 图像质量诊断、录像完整性、维保提醒、设备工单 | 运维 |
| 报表 | 事件/人流/车辆/违规/安全考核/设备考核 xlsx（14 表汇总工作簿）、周报/月报定时生成 + webhook/飞书推送 | 报表 |
| 第三方集成 | OAuth2 client_credentials 开放 API、消防/门禁/广播/EAM/MES Webhook 适配器（HMAC 签名/重试/审计） | 第三方 |
| 安全合规 | 水印+截屏追溯、字段脱敏、审计 180 天留存、结构化日志、Alertmanager→飞书通知、SBOM/依赖扫描、等保自评 | 合规 |
| 三维资产 | GeoJSON/OBJ/简化 DXF 导入 → glTF + LOD/实例化提示 + 场景应用；标定误差验证 | 资产 / 标定 |
| 移动端 | 手机浏览器单列布局、底部导航 + 抽屉、全屏事件处置、视频预览、概览 | 手机访问同地址 |

## 2. 登录与界面

1. 打开 Web 地址 → 输入租户（默认 `default`）、用户名、密码（或点击「演示账号」自动填入）→ 登录。
2. **顶栏**：在线相机数、事件总数、帧率、场景开关（轨迹/视频融合/模型细节/2.5D 底图）、WS 状态与质量、时钟、租户、用户与退出、`截屏留痕`（生成 `trc_…` 写入水印与审计）。
3. **左侧 3D 场景**：拖拽旋转、滚轮缩放、右键拖拽/Shift+拖拽平移；点击相机/事件图标查看；底部显示 FPS/模型加载状态。
4. **右侧侧栏**：
   - 「相机详情」：选中相机的实时视频、视频接入（源协议/URL/探测/重启）、录像开关、标定、规则配置、ONVIF 探测/发现、坐标与量程；
   - 标签页：事件流、统计、巡逻、接入、检索、资产、运维、报表、第三方、合规、治理、预案、概览、工单、值班、设置、审计、总线、用户、租户（后 4 项按角色显示）；
   - 首屏默认「事件流」。
5. **移动端（≤900px）**：顶栏精简；底部导航「概览 / 事件 / 视频 / 菜单」；「菜单」抽屉列出全部功能（按角色过滤）+ 截屏留痕 + 退出；事件详情全屏；视频预览相机条 + HLS + 全屏。

## 3. 实时监控与事件处置

1. **事件流**：按类型/等级筛选；每条显示类型、等级、状态、相机、时间、置信度；可点「确认」（操作员/管理员）；点条目打开详情。
2. **事件详情**：
   - 事件编号/类型/状态/等级/升级标记/相机/置信度/坐标/发生时间/关闭时间/属性；
   - 「事件快照」查看/上传（用于以图搜图、VLM 复核）；「同行轨迹分析」；
   - 动作：**确认**、**关闭事件**（可填备注）、**派单**（创建工单）、**录像回放**（事件前后 N 秒）、**转待复核**、**标记误报**（误报原因可填）、**确认有效**、**创建工单**；
   - **VLM 智能复核**：点「AI 复核」→ 返回建议确认/疑似误报/需人工复核 + 置信度/描述/依据/建议/tags（mock 或 OpenAI 兼容 VLM）；**不会自动改变事件状态**，请人工采纳；
   - 处置记录时间线。
3. 权限：`viewer` 只读；`operator` 仅可见/可处置负责区域相机；`admin` 全部。

## 4. 视频接入、巡逻与录像

- **视频接入**（相机详情）：`source_protocol` rtsp/hls/file/test + `source_url`；保存后网关用 ffmpeg 拉流重发布 HLS（`/hls/<cam>/index.m3u8`），可探测、重启、查看状态；ONVIF：探针/设备信息/GetStreamUri/发现（WS-Discovery）后「应用」为 RTSP 源；GB28181：配置外部媒体网关（`GB28181_MEDIA_API` 等）后导入设备/目录/点播。
- **视频墙/巡逻**（「巡逻」）：1/4/9/16 分屏；保存轮巡预设（相机序列 + 停留秒数 + 自动轮播）；大屏模式；分页轮换。视频用 hls.js（不支持时回退原生 HLS）。
- **录像回放**：相机详情「录像」或事件详情「录像回放」；按时间轴选段、倍速（0.5–4x）、逐帧；依赖 ffmpeg 分段录制与索引；保留策略由配置决定。

## 5. 统计、检索与 AI 复核

- **统计**：时间范围（1h/24h/7d…）、事件总数/严重/相机、按等级/类型/相机/小时分布；导出 `events.csv`。
- **目标检索**：结构化筛选（关键词、类型、等级、状态、区域、相机、时间、置信度、attr.键=值）；结果分面/卡片/快照/分页；**以图搜图**（上传图片）与**以事件快照搜相似**（dHash 50% + 颜色直方图 50%）。
- **自然语言检索**：顶部「自然语言检索 · AI 意图解析」输入如 `最近2小时 严重 蓝色车辆 CAM-001`、`昨天 已关闭 的烟雾` → 显示解析 chips/说明并自动回填下方筛选与检索；mock 支持类型/等级/状态/相对时间/相机/颜色/车牌/attr/引号关键词；OpenAI 兼容 VLM 由提示解析。
- **VLM 配置**（管理员/运维，重启生效）：`VLM_PROVIDER=auto|mock|openai`、`VLM_BASE_URL`、`VLM_API_KEY`、`VLM_MODEL`；未配置时自动 mock；`GET /api/ai/status` 查看当前模式（不返回 key）。

## 6. 设备运维

- 「运维」：在线率（区域/类型）、图像质量诊断（对实时帧或上传样本：黑屏/过曝/模糊/遮挡/偏暗/低对比/偏色，附得分与样本）、录像完整性（覆盖率/gap/no_data）、维保档案与到期提醒、设备工单（open/in_progress/resolved，自动/手动创建）。
- 在线率/质量/录像为当前或窗口统计；设备工单独立于事件工单；支持按相机/状态筛选。

## 7. 统计报表与推送

- 「报表」→ **导出 xlsx**：类型 7 种（汇总/事件/人流/车辆/违规/安全考核/设备考核）+ 起止时间（默认近 7 天）；汇总工作簿 14 张表（说明 + 13 数据表）；超 20000 事件截断；导出受当前用户相机可见范围限制；响应头/页脚带水印与 `trc_…`。
- **安全/设备考核公式**见 `docs/API_P62.md`（可解释启发式综合分；无事件相机 100 分）。
- **定时推送**（admin）：「启用定时报表」、频率（周报=近 7×24h/月报=近 30×24h）、星期/日期、时:分（服务器本地）、格式 generic（含 base64 xlsx）/feishu（文本）、Webhook URL（空则回退系统通知）；保存后按 `next_run_at` 调度（30s 检查）；「立即生成并推送」可手动触发；投递记录可下载历史 xlsx；无 webhook 时仍生成并保存（skipped）。
- 注意：调度器单副本假设（多副本会重复触发）；飞书为文本+链接，不直接发文件；导出水印默认开启。

## 8. 误报治理与联动预案

- **治理**：事件「转待复核 / 标记误报 / 确认有效」反馈；按相机/类型的误报率统计；规则约束（多帧确认、轨迹时长、框面积、时间窗）与自适应阈值建议（可一键应用）；指标看板。
- **预案**（「预案」）：JSON DAG（触发条件：类型/等级/相机/关键词等；动作：通知、派单、Webhook、录像、巡检等）；支持并行层级、重试/超时/continue-on-error；事件入库自动触发；运行历史与审计；可保存/启停/编辑。
- 演练建议：先停用/隔离测试预案再调优，避免重复外部通知（`make smoke` 会自动隔离治理规则与预案）。

## 9. 第三方集成与 OAuth2

- **OAuth2 客户端**（「第三方」，admin）：新建客户端（名称/描述/scopes：`events:read`、`cameras:read`、`stats:read`、`ingest:write`）→ **一次性显示** `client_id` + `client_secret`（只存哈希，丢失只能轮换）；轮换密钥会撤销旧令牌；撤销令牌/停用/删除即时生效。
  - 取令牌：`curl -X POST http://127.0.0.1:8080/oauth/token -d 'grant_type=client_credentials&client_id=…&client_secret=…'` → `access_token`（默认 3600s）。
  - 调用：`Authorization: Bearer <access_token>` → `GET /api/open/v1`（发现）、`/api/open/v1/events`、`/events/{id}`、`/cameras`（脱敏）、`/stats/summary?days=7`、`POST /api/open/v1/detections`（OAuth 版 ingest）。**JWT 不能调用开放 API**。
- **集成适配器**：新建（消防/门禁/广播/EAM/MES/通用）、Webhook URL、密钥（一次性显示）、事件类型/等级过滤、超时/最多尝试/退避/签名头；`测试投递`（用最新事件同步投递）；`轮换密钥`、停用/启用、删除。事件入库自动异步投递；签名 `X-DTP-Signature: sha256=hex(HMAC_SHA256(secret, X-DTP-Timestamp + "." + 原始 body))`，另带 `X-DTP-Delivery-ID/Adapter/Event-ID/Timestamp`；失败重试并记录 attempts/http/error；投递记录可按事件过滤；删除适配器保留历史。
- 测试：未配置 webhook 时可先看投递记录；`text` 模板见 `docs/API_P63.md`。

## 10. 安全合规

- **水印/截屏追溯**（「合规」与顶栏）：默认开启全屏半透明水印（租户·用户·时间·追溯码）；「截屏留痕」生成 `trc_…` 写入审计；xlsx 导出页脚+说明行+响应头、CSV 响应头、导出审计均带 trace；模板可改（`{tenant} {user} {time} {trace}`）。
- **敏感属性脱敏**：默认对 viewer/operator/OAuth 掩码 `plate/phone/id_card`（前后各留 2 位：`京A***45`）；可配置字段/角色/前后缀；admin 永不脱敏；报表导出与开放 API 同样生效；自动周报/月报不脱敏。
- **审计留存**：`AUDIT_RETENTION_DAYS=180`（默认），每 6h 清理并写 `audit.retention`；合规页可「立即执行留存清理」；`GET /api/admin/audit/retention` 查看。审计查询/导出需审计权限；可导出 CSV（带水印头）。
- **结构化日志**：`data/logs/api.log` JSON（`LOG_FORMAT/LEVEL/MAX_MB/MAX_BACKUPS/LOG_FILE`）；每请求一行 `http_request`（request_id/method/path/status/duration_ms/tenant/user）；旧 `log.Printf` 同流；大小轮转默认 20MB×5。
- **Alertmanager 通知闭环**：`deploy/observability/alertmanager.yml` → `POST /api/alerts/alertmanager`（`ALERT_WEBHOOK_TOKEN` 作为 Bearer/X-Alert-Token）→ 按「设置→通知」webhook 逐条转发（feishu 模板/通用 JSON），写通知日志（kind=alert）与 `alert.webhook` 审计；支持告警/恢复；通知未启用时 skipped。
- **等保自评/依赖**：`docs/security/MLPS_SELF_ASSESSMENT.md`（自评非测评结论）；`docs/security/SECURITY_FINDINGS_P64.md`（Go 标准库 6 项待升级工具链、pnpm audit 版本映射误报、Python 未锁依赖）；SBOM/扫描脚本 `scripts/sbom.sh`、`scripts/dep_scan.sh`。生产上线前请按 `docs/SECURITY_CHECKLIST.md` 复核。

## 11. 管理与设置

- **设置**（admin）：站点、通知（webhook/格式/等级/超时/重试/静默）、升级策略、值班组等（`GET/PUT /api/settings/*`）。
- **用户**（admin/tenant_admin）：创建/启停/角色/区域/重置密码；**租户**（admin）：新增/编辑/归档/恢复/导出/删除/配额/模板；**总线**（admin）：事件总线状态/重放；**审计**：查询/导出；**概览**：运行概览。
- 演示环境默认关闭外部依赖；生产请设置 `JWT_SECRET`、`INGEST_TOKEN`、`ALERT_WEBHOOK_TOKEN`、`DATABASE_URL`、`VLM_*`、SMTP/Webhook、TLS 等（见 `docs/OPERATIONS.md`、`deploy/.env.example`）。

## 12. 移动端使用

- 手机浏览器访问同一地址：自动单列；底部导航「概览/事件/视频/菜单」；事件流每条可直接「确认」；点事件 → 全屏详情（操作按钮 42px，✕ 关闭）；「视频」→ 相机条 + 实时 HLS + 重连/全屏；「概览」→ 事件统计；「菜单」→ 全部功能 + 截屏留痕 + 退出。
- 移动端不显示 3D 场景/测距/巡逻轨迹；密集桌面面板（报表/合规/第三方等）可按原布局滚动查看。

## 13. 常见问题（FAQ）

| 现象 | 处理 |
|---|---|
| 登录 401/锁定 | 确认账号角色与密码；连续失败会锁定（默认 5 次/60s）；管理员可等锁定结束或用其他管理员重置 |
| 事件流为空 | 确认模拟器/推理服务在运行（`make sim` / `services/inference`）、WS 已连接、筛选/时间范围/区域权限；查看 `/api/ingest/status` 或 `/api/inference/status` |
| 相机视频不播放 | 检查视频接入源、ffmpeg 是否安装/网关状态 `/api/media/status`、`/hls/<cam>/index.m3u8` 是否 200；浏览器的 HLS 支持；点「重试/重启」 |
| 报表导出 400/422 | 检查时间范围（≤366 天、from≤to）、类型；导出范围按当前用户相机；超大窗口截断到 20000 事件 |
| 报表推送 skipped/failed | 「设置→通知」与报表计划 webhook 是否配置；查看投递记录 error/http_status；飞书机器人地址与签名/关键词限制；重试 |
| AI 复核报错 `vlm_error` | OpenAI 兼容端点不可达/超时/模型输出非 JSON/缺 key；检查 `VLM_*` 与 `GET /api/ai/status`；可切回 mock（重启）；复核不影响事件状态 |
| 自然语言检索没有结果 | 查看解析 chips/说明与回填条件；mock 规则有限（同义词/复杂时间/单字）；换用结构化筛选；operator 仅可见区域 |
| 资产导入失败 | 仅支持 GeoJSON Polygon/MultiPolygon、OBJ v/f、DXF 闭合 LWPOLYLINE/POLYLINE；≤8MB；DXF 需闭合环；GeoJSON 属性 height/levels；OBJ 坐标按 glTF 轴；错误详情见响应 message |
| 模型加载不了/场景看不到资产 | 刷新页面；查看 `/api/scene/config`、资产 `applied`、`/api/site` models、`model.gltf` URL 是否 200；GLTFLoader 单个失败不影响程序化建筑；资产应用后需刷新 |
| 告警 webhook 401 | `ALERT_WEBHOOK_TOKEN` 与 Alertmanager `credentials`/`observability.alertmanager.webhookToken` 不一致；`alert.webhook` 审计与通知日志查看 |
| 水印遮挡/太显眼 | 合规页关闭或调整模板/透明度配置（P64 `watermark` 设置）；水印不拦截点击 |
| 存储/性能 | `docs/PERFORMANCE.md`、`docs/ACCEPTANCE_METRICS.md`；K8s 用 `docs/DEPLOY_K8S.md`；数据备份 `scripts/backup.sh` |

## 14. 外部依赖与支持

- 外部依赖：物理摄像机/ONVIF 设备/GB28181 媒体网关、GPU/真实 VLM 服务、等保测评/机房/边界安全/KMS/SIEM/异地备份/制度人员（见 `docs/security/MLPS_SELF_ASSESSMENT.md` §5）。
- 运维/部署：`docs/OPERATIONS.md`、`docs/DEPLOY_K8S.md`、`docs/DEPLOY_DRILL_REPORT.md`、`docs/CI.md`；安全：`docs/SECURITY_CHECKLIST.md`；培训：`docs/TRAINING.md`；试运行：`docs/PILOT_PLAN.md`；问题反馈：项目仓库 Issues（`Kelphen2020/digital-twin-platform`）。
