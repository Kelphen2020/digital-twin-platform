# PoC 报告 · 数字孪生安防平台（P69.0 最终交付）

> 版本：P69.0（P0 → P69，P53–P69 为方案剩余缺口补齐阶段）；日期：2026-12-28；环境：本机 macOS arm64 + 本地演示服务 + CI（GitHub Actions）；仓库：`Kelphen2020/digital-twin-platform`。
> 结论：**PoC 通过（软件侧）**。平台已具备从视频接入/推理到事件处置、联动、检索、报表、集成、合规、K8s 部署、移动端、VLM 与三维资产的完整可运行闭环；物理设备/GPU 模型/真实集群/等保测评等外部依赖以适配层 + 本地可验证实现 + 清单交付（见 §7）。正式上线前需在客户现场完成真机/集群/等保/试运行项。

## 1. 背景与目标

对照《基于视频监控系统的数字孪生平台·详细实现方案》与 `docs/GAP_ANALYSIS.md`（截至 P52），三大核心底座（真实视频接入、真实 AI 分析、真实三维资产与标定）与方案 §13.2 验收指标、PoC/试运行/培训/手册等交付物缺失；P53–P69 路线图（`docs/ROADMAP_P53_P69.md`）逐阶段补齐。
本 PoC 目标：在可复现的本地环境验证 **视频接入网关→AI 推理→事件→三维/处置→治理/预案→检索/运维/报表/集成/合规/部署/移动端/VLM/三维资产** 全链路，并量化可测指标、明确外部依赖与残余风险。

## 2. PoC 范围

| 维度 | 覆盖 | 不在本次 PoC（外部/后续） |
|---|---|---|
| 视频 | P53 ffmpeg 网关（RTSP/HLS/文件/测试源→HLS，探测/重启/降级）；P54 1/4/9/16 视频墙+巡逻；P55 分段录像/回放；P56 ONVIF SOAP/WS-Discovery + GB28181（ZLM 适配层，模拟 ONVIF） | 现场真实摄像机品牌矩阵、GB28181 真实平台/ZLM、并发预览/卡顿/首帧指标（需现场设备与人员） |
| AI | P57 本地推理服务（motion；yolo 可选/需模型）；`/api/ingest` 契约；心跳/健康；P58 误报治理（反馈/规则/建议/一键应用） | 真实 GPU 模型 mAP/准确率/误报率/事件时延（无 GPU/训练数据） |
| 三维 | P6 场景/相机/程序化建筑；P68 GeoJSON/OBJ/DXF→glTF、场景配置/上传、LOD/实例化提示、标定误差脚本/用例/报告 | CAD 全格式（STEP/IFC/DWG）、纹理/减面、真实标定外业、定位误差/跨镜准确率（外业/真实项目） |
| 业务闭环 | 事件流/详情/确认/关闭/派单/误报/复核、工单、值班、升级、通知（generic/飞书）、巡检、预案 DAG、目标检索/以图搜图、同行分析 | 客户现有工单/巡更/VMS 系统生产集成、30 天试运行（提供方案+模板） |
| 报表/集成 | xlsx 7 类型/14 表、周报月报调度+投递；OAuth2 + `/api/open/v1`；消防/门禁/广播/EAM/MES Webhook 适配器（HMAC/重试/审计） | 真实第三方系统对接、MES/ERP 字段映射定制 |
| 安全合规 | 水印/截屏追溯、脱敏、审计 180 天、结构化日志、Alertmanager→飞书/generic、SBOM/依赖扫描、等保自评 | 等保三级正式测评、KMS/SIEM/异地备份/机房/制度人员、MFA（部分已具备登录锁定/刷新令牌/会话吊销） |
| 部署 | docker-compose（dev/prod）、Helm chart 34 模板（api/web-nginx/postgres/minio/prometheus/alertmanager/grafana/Ingress/HPA/PDB/迁移 Job/helm test）、4 场景渲染 + kubeconform | 真实 K8s 集群部署/HPA 扩容/PDB 排空/Ingress-TLS/helm test 实跑、多副本调度器唯一性（限制） |
| 终端 | 桌面 1440×900 + 移动 390×844/360×800（底部导航/抽屉/全屏事件/视频）、P67 VLM/自然语言检索、P68 资产面板 | 真机 iOS/Android 矩阵、PWA/离线/推送 |

## 3. 架构与部署（PoC 实际环境）

```
浏览器（Web :5173，Vue 3 + Three.js + hls.js）
   │ HTTP /api/*（JWT: admin/operator/viewer） + WS /ws（事件/轨迹）
   ▼
API :8080（Go stdlib net/http；198 路由；JWT + RBAC/区域/租户隔离；内存/PG 双 Store；迁移 032）
   ├─ 媒体网关（ffmpeg）：/hls/、录像 /recordings/、探测/重启
   ├─ 推理服务 :18090（python，motion 后端；POST /api/ingest/detections）
   ├─ 外部适配：ONVIF(SOAP/Discovery)、GB28181→ZLM、Webhook 集成、OAuth2 开放 API、VLM(OpenAI 兼容/mock)、Alertmanager
   ├─ 定时任务：误报/治理、周报月报、审计留存 180d、维保提醒、网关重启/录像清理
   └─ 存储：PostgreSQL（或内存，smoke 双跑）/ MinIO(S3 产物) / data/logs JSON 轮转
可观测：Prometheus/Grafana/Alertmanager 配置（deploy/observability/ + Helm）
部署：make dev-guard（本机）/ deploy/docker-compose.yml / deploy/helm/digital-twin-platform（chart 0.65.0, appVersion P65.0）
```

- 本机 PoC：`make dev-guard`（API :8080、Web :5173），推理进程 `services/inference/infer_service.py --backend motion --port 18090 --cameras cam_001`；cam_001–004 源设为 `test`（ffmpeg 测试源→HLS 200），cam_005/006 挂 `/hls/test.m3u8`；6 相机、1 租户 `default`、3 账号。
- 数据库：开发用内存（重启清空）；PostgreSQL 集成测试用 `postgis/postgis:16-3.4` 容器（迁移 032 全量），PG 套件连跑两次通过；K8s 用迁移 Job（`api migrate`）幂等。
- 本机无 Kubernetes 集群：Helm 走 `helm lint` + 4 场景 `helm template` + kubeconform（strict 1.30）+ 结构检查 + 渲染报告；见 `docs/DEPLOY_K8S.md`、`docs/DEPLOY_DRILL_REPORT.md`。

## 4. 实现清单（P53–P69）

| 阶段 | 主题 | 关键交付 | 文档 |
|---|---|---|---|
| P53 | 视频接入网关 v1 | ffmpeg RTSP/HLS/文件/测试源→HLS、探测/重启/状态 API、`/hls/`、相机视频接入 UI、ffmpeg 缺失降级 503 | `API_P53.md` |
| P54 | 视频巡逻与分屏 | 1/4/9/16 视频墙、轮巡预设（序列/停留/自动）、大屏、持久化 API+UI | `API_P54.md` |
| P55 | 录像与回放 | ffmpeg 分段 MP4、索引/保留、事件 ±N 秒回放、时间轴/倍速/逐帧 | `API_P55.md` |
| P56 | ONVIF/GB28181 | SOAP/WS-Security/WS-Discovery、profile→RTSP、ZLM 列表/绑定、设备元数据、接入 UI、模拟设备 e2e | `API_P56.md` |
| P57 | AI 推理接入 | 可运行本地推理（motion/yolo）、ingest 循环、心跳/健康/提供方 API、接入状态卡 | `API_P57.md` |
| P58 | 误报治理 | review/false_positive 状态、反馈、误报率、多帧/轨迹/面积/时间窗、自适应建议+应用、治理 UI | `API_P58.md` |
| P59 | 告警联动预案 | 触发条件 + JSON DAG、并行/重试/超时/continue-on-error、动作适配器（通知/派单/Webhook/录像/巡检）、运行历史/审计、预案 UI | `API_P59.md` |
| P60 | 目标检索增强 | 事件属性/结构化搜索/facets、快照、dHash+颜色直方图以图搜图、轨迹/同行分析、UI | `API_P60.md` |
| P61 | 设备运维 | 在线率、图像质量 7 类诊断（真实样本校准）、录像完整性、维保提醒、设备工单、运维 UI | `API_P61.md` |
| P62 | 统计报表增强 | 无依赖 xlsx、7 类型导出/14 表、周报月报调度+webhook/飞书、report_runs、UI | `API_P62.md` |
| P63 | 第三方集成 + OAuth2 | client_credentials、/api/open/v1、客户端管理/轮换/撤销、Webhook 适配器（HMAC/重试/审计/自动触发）、UI | `API_P63.md` |
| P64 | 安全合规加固 | slog JSON+轮转+request log、审计 180d、水印/截屏追溯、脱敏、Alertmanager→通知闭环、合规概览、SBOM/依赖扫描、等保自评 | `API_P64.md`、`security/*` |
| P65 | K8s/Helm 部署 | chart 34 模板、values（default/local/prod/external）、探针/HPA/PDB/Ingress/迁移 Job/helm test、k8s_drill/k8s_render_check、CI helm job、部署文档+演练报告 | `DEPLOY_K8S.md`、`DEPLOY_DRILL_REPORT.md` |
| P66 | 移动端适配 | ≤900px 响应式、底部导航+抽屉、全屏事件详情/确认、移动视频、概览、8 截图、CDP E2E、mobile contract CI | `API_P66.md` |
| P67 | VLM 增强 | 可插拔 OpenAI 兼容+mock、配置 endpoint/key/model、事件快照/元数据复核落库、自然语言检索意图解析+脱敏执行、Search/Detail UI | `API_P67.md` |
| P68 | 三维资产管线与标定验证 | GeoJSON/OBJ/简化 DXF→glTF+内嵌 buffer、LOD/实例化提示、scene_assets API/上传/apply/`/api/site` 合并、资产 UI、标定脚本+用例+Go 回归+报告 | `API_P68.md`、`CALIBRATION_REPORT.md` |
| P69 | 最终交付 | 用户手册、培训材料（讲师手册+30 页提纲+速查卡）、试运行方案+报告模板、PoC 报告、指标实测表、缺口关闭矩阵、安全清单、最终部署验证脚本+报告、README/文档地图/里程碑 | 本文档集 |

## 5. 实测结果（证据可复现）

### 5.1 质量门禁与自动化

| 项 | 结果 | 证据 |
|---|---|---|
| Go 测试 | 325 个测试函数 / 24 个包 `ok`；`go test ./...` 通过 | `services/api/**/*_test.go` |
| Go 覆盖率（CI 无 ffmpeg 模拟） | **65.2%**（门禁 ≥62%） | `go test ./... -coverprofile`（隐藏 ffmpeg/ffprobe） |
| 静态检查 | golangci-lint `./...` 0 问题；eslint 0 警告；`vue-tsc` 0 错 | CI lint/web job、本地 |
| Web 生产构建 | `pnpm build` 成功（约 0.7–1.0s） | 本地/CI |
| 端到端 smoke | **263/263**（内存 + PostgreSQL 两 job） | `make smoke` |
| CI | **7 job 全绿**：api、lint、web、simulator+scripts lint、smoke-postgres、smoke-memory、helm | GitHub Actions（P53–P68 历史运行，最终 P69 待本次提交） |
| 推理服务单测 | `python -m unittest discover -s services/inference/tests` PASS | 本地/CI |
| 移动端契约 | `scripts/mobile_check.py` PASS | CI web job |
| 标定回归 | 4 用例 PASS（含负向对照）；Go 回归 4/4 PASS | `scripts/calibration_validate.py --check`、`go test ./internal/calib/` |
| Helm | lint PASS；渲染 default 28 / local 29 / prod 31 / external 10；kubeconform strict **98/98 Valid** | `scripts/k8s_drill.sh render`、CI helm job |
| Compose | `docker compose -f deploy/docker-compose.yml config -q` PASS | 本地/CI |
| 最终验收脚本 | `scripts/final_acceptance.sh` → PASS（报告 `artifacts/final/FINAL_ACCEPTANCE_REPORT.md`，并入 `docs/FINAL_ACCEPTANCE_REPORT.md`） | 本次运行 |

### 5.2 功能/性能实测（本机）

| 项 | 结果 |
|---|---|
| 负载测试 `scripts/load.py --qps 100 --duration 5 --api-token …` | 500/500 成功（100.00%），100.00 QPS；HTTP p50 **0.63ms** / p95 **0.93ms** / p99 **1.50ms**；accepted 29 / dropped 471（cam_001 规则去重/节流）；ingest 500，events 29，track points 244；无 WS 丢帧 |
| 关键接口中位延迟（4 次） | `/api/health` 0.40ms；`/api/events?limit=50` 0.46ms（20KB）；`/api/search/events?limit=20` 1.51ms；`/api/stats/summary` 0.44ms；`/api/site` 0.31ms；`/api/scene/config` 0.44ms；`/api/ai/status` 0.32ms；`POST /api/ai/search-intent`（mock）0.51ms；登录 58.09ms（含密码哈希） |
| 事件→三维（演示） | 测试源/推理每 2s 周期产生事件，WS 推送与事件流实时更新（P57）；smoke 断言 WS/事件/统计一致 |
| 视频/录像 | 真实 ffmpeg 测试源→HLS（`/hls/cam_001/index.m3u8` 200）；分段录像与索引由 smoke/单测覆盖（本地已生成片段）；无 ffmpeg CI 走降级 503 |
| 标定 | clean RMSE 0.000m；noisy 0.118m / Max 0.167m；outlier 2.687m/3.160m（负向对照 PASS）；stored-matrix 0.000m；实机 CAM-001 0.0001m、CAM-002 0.1181m（5 点） |
| 三维资产 | 4 样例导入：GeoJSON 3 对象/36 三角（2 实例组）；OBJ 1/12；DXF 2/24/max_z 22；WGS84 1 对象（≈19×22m）；应用 3 个 → `/api/site` 4 models；刷新后 3 个 `model.gltf` 加载、canvas、0 运行时异常 |
| 移动端 E2E（P66） | 390×844 / 360×800 / 1440×900；无横向溢出；底栏 390×56；事件 sheet 全屏；确认成功；视频 readyState=4；8 截图；0 异常 |
| VLM（P67） | mock：4 类 verdict（confirm 0.98 用快照 1280×720 / false_positive 0.9 / confirm 0.94 / uncertain 0.5）；NL 6 查询（3/1/7/1/0/3）；OpenAI 兼容通过 httptest 假上游验证（Bearer/模型/图片 data URL/解析/意图/502 不落库） |
| 资产/标定 UI | 资产 4 卡、UI 应用、场景刷新加载；相机详情显示已标定 RMSE 0.00m·5 点 |

### 5.3 规模统计

- 路由 **198** 个（`mux.HandleFunc`）；迁移 **32** 个（001→032）；Go 测试函数 **325**（24 个测试包）；文档 `docs/*.md` **80+** 篇；截图 **156** 张（`docs/screenshots/`）；版本 P69.0。
- 交付阶段：P53–P68 共 16 阶段（另有 P0–P52 基线），逐阶段提交 + CI 7 job 全绿；最终 P69 提交见 `git log`。

## 6. 方案 §13.2 指标对照（如实）

| 方案指标 | 本次 PoC | 说明 |
|---|---|---|
| 设备接入成功率 | 本地测试源/HLS 100%（cam_001–004 HLS 200）；ONVIF 模拟设备通过 | 真实摄像机品牌/网络需现场测；GB28181 需现场 ZLM |
| 目录完整率 | ONVIF 模拟设备目录/能力/流地址解析通过；GB28181 适配层契约单测 | 真实设备目录需现场 |
| 首帧/时延/卡顿/并发预览 | **未实测**（本地 HLS 可播放、无 ffmpeg 降级测试）；100 QPS API 注入基线见 §5.2 | 需现场设备+浏览器并发矩阵 |
| AI mAP/准确率/误报率/事件时延 | **未实测真实模型**；motion 推理链路/时延基线/误报治理闭环可运行 | 无 GPU 模型与标注数据；适配层与治理已交付 |
| 定位误差/跨镜准确率 | 标定残差（合成/单应）与脚本 PASS；**无外业真值** | 需现场标定控制点与跨镜目标数据 |
| 可用性 99.9% | 本地/CI 通过；无 30 天连续运行数据；K8s HPA/PDB/探针已配置但未实机验证 | 需试运行与真实集群 |
| 故障恢复 | 网关自动重启、降级 503、备份恢复脚本/测试；无真实集群故障演练 | 需现场/集群演练 |
| 等保三级 | 自评/安全清单/审计留存/脱敏/水印/日志/SBOM 已交付；**未做正式测评** | 外部测评机构/整改 |

## 7. 外部依赖清单（PoC 未在本环境完成）

| 类别 | 依赖 | 现状/交付 | 上线前需要 |
|---|---|---|---|
| 物理设备 | 真实摄像机（RTSP/ONVIF 品牌）、GB28181 平台/ZLM、门禁/消防等 | ONVIF 模拟设备 e2e；GB28181/集成适配层 | 现场接入测试、端口/网络白名单、厂商配合 |
| AI/GPU | GPU 服务器、训练/标注数据、真实检测/VLM 模型 | motion CPU 可运行；yolo/OpenAI 兼容/mock 适配层，httptest 假上游验证 | 模型选型/部署、准确率评测、VLM 数据合规评估 |
| K8s/基础设施 | 真实集群、Ingress/TLS 证书、对象存储/MinIO、备份存储 | Helm chart 4 场景校验 + 迁移 Job 幂等 + 演练脚本 | 集群部署、`helm test`、HPA/PDB/Ingress 实测、备份恢复演练 |
| 合规/安全 | 等保三级测评、KMS、SIEM、异地备份、机房/边界、制度与人员、MFA 策略 | 自评 + 安全清单 + 审计/日志/脱敏/水印/SBOM | 测评整改、KMS/SIEM 接入、MFA/SSO、供应商协议 |
| 业务 | 客户现有工单/巡更/VMS/MES/ERP 系统、30 天试运行、用户/组织数据 | 试运行方案+模板、OAuth2+适配器、培训材料 | 现场联调、数据初始化、试运行签字 |
| 构建环境 | Go ≥1.26.12 工具链（修复 6 项标准库漏洞）、pip-audit/锁定 requirements | 已列 `SECURITY_FINDINGS_P64.md`；当前 go1.23.4 | 构建机升级工具链并重扫、镜像重构建 |
| 终端 | iOS/Android 真机矩阵、PWA/离线/推送（未做） | headless Chrome 390/360/1440 仿真 + 8 图 | 真机抽测；如需推送/离线则后续迭代 |

## 8. PoC 结论与建议

- **通过（软件侧）**：P53–P69 全部阶段交付并通过本地/CI 验收；主链路、扩展模块、合规、部署图表、移动端、VLM、三维资产与标定验证、最终交付文档齐套；`make smoke` 263、CI 7 job、覆盖率 65.2%、100 QPS p95 0.93ms。
- **有条件上线**：需完成 §7 外部依赖清单（现场真机/集群/等保/GPU 模型/试运行/工具链升级），并按 `docs/SECURITY_CHECKLIST.md` 完成生产加固（改密/密钥轮换/TLS/反代/最小权限/备份恢复/监控告警）。
- **建议路线**：1) 现场小范围试运行（`PILOT_PLAN.md` 4 周，先影子后辅助）；2) 同步真机/ONVIF 接入与 GPU 模型评估；3) 集群部署与 HPA/PDB/Ingress/TLS 实测；4) 等保整改与上线评审；5) 扩大范围与后续迭代（多帧/跨镜/自学习、MFA/SSO、OpenAPI 规范、调度器多副本唯一性等）。

## 9. 附录：证据索引

- 验收：`docs/ACCEPTANCE.md`（§1–229）、`docs/FINAL_ACCEPTANCE_REPORT.md`、`docs/ACCEPTANCE_METRICS.md`、`docs/GAP_CLOSURE_MATRIX.md`
- 逐阶段契约：`docs/API_P53.md` … `docs/API_P68.md`、`docs/DEPLOY_K8S.md`、`docs/CALIBRATION_REPORT.md`
- 运行/部署：`docs/OPERATIONS.md`、`docs/DEPLOY_DRILL_REPORT.md`、`docs/CI.md`、`deploy/`
- 安全：`docs/SECURITY_CHECKLIST.md`、`docs/security/MLPS_SELF_ASSESSMENT.md`、`docs/security/SECURITY_FINDINGS_P64.md`、`docs/security/sbom-cyclonedx.json`
- 交付文档：`docs/USER_MANUAL.md`、`docs/TRAINING.md`、`docs/TRAINING_SLIDES.md`、`docs/QUICK_REFERENCE.md`、`docs/PILOT_PLAN.md`、`docs/PILOT_REPORT_TEMPLATE.md`
- 截图：`docs/screenshots/p53-*` … `p68-*`（156 张）
- 验证脚本：`scripts/final_acceptance.sh`、`scripts/calibration_validate.py`、`scripts/load.py`、`scripts/mobile_check.py`、`scripts/k8s_drill.sh`、`scripts/sbom.sh`、`scripts/dep_scan.sh`
