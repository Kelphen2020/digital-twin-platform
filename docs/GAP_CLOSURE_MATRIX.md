# 缺口关闭矩阵（Gap Closure Matrix）· P53–P69 · P69.0 最终交付

> 基线：`docs/GAP_ANALYSIS.md`（截至 P52 的方案缺口审计）与 `docs/ROADMAP_P53_P69.md`（P53–P69 逐阶段路线）。
> 状态口径：**关闭** = 代码+测试+验收+文档+提交+CI 全绿；**关闭（本地实现/外部待验证）** = 软件/适配层与本地可验证交付完成，真实设备/集群/测评/现场数据属外部依赖；**未关闭（外部/后续）** = 需现场/组织/后续迭代，已明确责任与清单。
> 证据入口：`docs/ACCEPTANCE.md`、各 `docs/API_P53…P68.md`、`docs/ACCEPTANCE_METRICS.md`、`docs/POC_REPORT.md`、`docs/FINAL_ACCEPTANCE_REPORT.md`。

## 1. 路线阶段关闭情况（P53–P69）

| 阶段 | 原缺口（方案/路线） | 交付（可核验） | 状态 | 残余/外部依赖 |
|---|---|---|---|---|
| **P53** | 真实视频接入：RTSP/HLS/文件/测试源→HLS 网关 | `internal/media` ffmpeg 网关、source_url/protocol、探测/状态/启停/重启 API、`/hls/`、视频接入 UI、ffmpeg 缺失降级 503；测试/实机（HLS 200） | ✅ 关闭（本地实现；真实相机待现场） | 真实 RTSP 品牌/网络、并发预览/首帧指标需现场 |
| **P54** | 视频巡逻与分屏 | 1/4/9/16 视频墙、轮巡预设（序列/停留/自动轮播）、大屏、持久化 API+UI、截图 | ✅ 关闭 | 真机/大屏性能现场验证 |
| **P55** | 录像与回放 | ffmpeg 分段 MP4、录像索引/保留/清理、事件±N 秒、时间轴/倍速/逐帧、录像开关 UI | ✅ 关闭 | 长期保留容量/磁盘需现场规划 |
| **P56** | ONVIF/GB28181 适配 | ONVIF SOAP/WS-Security/WS-Discovery、GetStreamUri→RTSP、ZLM 目录/绑定适配、设备元数据、接入 UI、**模拟 ONVIF 端到端** | ✅ 关闭（适配层+模拟；真实设备待现场） | 真实 ONVIF 设备差异、GB28181 现场 ZLM/信令 |
| **P57** | AI 推理接入 | 可运行本地推理进程（motion；yolo 可选）、ingest 循环、心跳/健康/提供方 API、接入状态卡、推理单测 | ✅ 关闭（本地实现；真实 GPU 模型待外部） | GPU/模型/标注数据/mAP 评测 |
| **P58** | 误报治理 | review/false_positive 状态、反馈、误报率、4 类规则、自适应建议+一键应用、治理 UI、smoke 隔离 | ✅ 关闭 | 阈值效果需真实数据验证 |
| **P59** | 告警联动预案 | 触发条件 + JSON DAG、并行/重试/超时/continue-on-error、通知/派单/Webhook/录像/巡检动作、运行历史/审计、自动触发、UI | ✅ 关闭 | 生产 webhook 真实系统联调 |
| **P60** | 目标检索增强 | 事件属性/结构化搜索/facets/分页、快照、dHash+颜色直方图以图搜图、轨迹/同行分析、UI | ✅ 关闭 | 更大规模数据/跨镜准确率外部 |
| **P61** | 设备运维 | 在线率（区域/类型）、ffmpeg 图像质量 7 类诊断（真实样本校准）、录像完整性、维保提醒、设备工单、UI | ✅ 关闭 | 现场样本校准/厂商协议 |
| **P62** | 统计报表增强 | 无依赖 xlsx、7 类型/14 表、周报月报调度+webhook/飞书、report_runs、Reports UI、示例工作簿 | ✅ 关闭 | 真实邮件/飞书群与调度规模 |
| **P63** | 第三方集成 + OAuth2 | client_credentials 令牌、`/api/open/v1`、客户端管理/轮换/撤销、5 类 Webhook 适配器（HMAC/重试/审计/自动触发）、UI | ✅ 关闭 | 真实第三方系统对接/字段映射 |
| **P64** | 安全合规加固 | slog JSON+轮转+request log、审计 180d 任务/API、水印/截屏追溯、脱敏、Alertmanager→飞书/generic 通知闭环、合规概览、SBOM/依赖扫描、等保自评 | ✅ 关闭（等保自评为自评；正式测评外部） | 等保三级正式测评、KMS/SIEM/异地备份/制度人员、Go 工具链升级复扫 |
| **P65** | K8s/Helm 部署 | chart 34 模板（API/Web-nginx/PG/MinIO/Prometheus/Alertmanager/Grafana/Ingress/HPA/PDB/迁移 Job/helm test/SA/Secret/ConfigMap/PVC）、values → 4 场景 28/29/31/10、kubeconform 98/98、k8s_drill/k8s_render_check、CI helm job、部署文档/演练报告 | ✅ 关闭（渲染/校验；**真实集群未实跑**） | 真实集群部署/HPA/PDB/Ingress-TLS/helm test、多副本调度唯一性 |
| **P66** | 移动端适配 | ≤900px 响应式、底部导航+抽屉、全屏事件详情/确认、移动视频、概览、登录、8 截图、CDP E2E 脚本、mobile contract CI | ✅ 关闭（headless Chrome 仿真；真机外部） | iOS/Android 真机矩阵、PWA/离线/推送 |
| **P67** | VLM 增强 | OpenAI 兼容适配器 + mock、配置 endpoint/key/model、事件快照/元数据复核落库 `event_vlm_reviews`、NL 检索意图解析+脱敏执行、`/api/ai/*`、Search/Detail UI、测试（含假上游） | ✅ 关闭（协议用假上游验证；无真实外部 VLM 密钥） | 真实 VLM 服务/GPU/数据合规评估、成本/限流 |
| **P68** | 三维资产管线与标定验证 | GeoJSON/OBJ/简化 DXF→glTF 2.0（内嵌 buffer）、LOD/实例化提示、`scene_assets` 迁移 032/Store/API/上传/apply/公开 model.gltf、`/api/site` 合并、资产 UI、标定脚本+用例+Go 回归+报告、样例 | ✅ 关闭（简化格式；真实 CAD 全格式/外业标定外部） | STEP/IFC/DWG、纹理/减面/自动 LOD/实例化、真实外业标定/定位误差 |
| **P69** | 最终交付：手册/培训/试运行/PoC/指标/矩阵/地图/部署验证/安全清单 | `USER_MANUAL`、`TRAINING`+`TRAINING_SLIDES`+`QUICK_REFERENCE`、`PILOT_PLAN`+`PILOT_REPORT_TEMPLATE`、`POC_REPORT`、`ACCEPTANCE_METRICS`、本矩阵、`SECURITY_CHECKLIST`、`FINAL_ACCEPTANCE_REPORT`、`scripts/final_acceptance.sh`、README/MILESTONES/README_MAP/OPERATIONS 更新、P69.0 | ✅ 关闭 | 30 天试运行为现场组织活动（方案+模板已交付）；正式等保测评外部 |

## 2. GAP_ANALYSIS §2 未做项对照（P52 审计 → P69）

| GAP_ANALYSIS 条目 | 当前状态 | 证据/说明 |
|---|---|---|
| 2.1 P0 阻断项（真实视频接入、真实 AI、真实三维资产/标定） | ✅ 本地实现/适配层完成 | P53、P56、P57、P68；真实设备/GPU/外业为外部依赖 |
| 2.2 P1 应做（巡逻分屏、录像回放、AI 推理、误报治理、联动预案、检索增强、设备运维、xlsx 报表、第三方/OAuth2、K8s、移动端、VLM） | ✅ 全部完成 | P54–P67（见 §1） |
| 2.3 P2 与数据/部署/合规（水印/审计留存/脱敏/告警闭环/SBOM/等保自评、K8s） | ✅ 完成（自评/本地） | P64、P65；正式测评/集群/制度外部 |
| 2.4 验收与交付物 | 部分：手册/培训/试运行方案+模板/PoC/指标表/缺口矩阵/安全清单/最终验收已交付；**30 天试运行、等保测评、方案 §13.2 现场指标、完整 OpenAPI 规范未完成** | 本表 §3、`POC_REPORT.md` §6/§7、`ACCEPTANCE_METRICS.md` §6、`PILOT_PLAN.md` |

## 3. 残余缺口与外部依赖清单（不冒充已关闭）

| # | 缺口/项 | 类型 | 现状/已交付 | 关闭条件/责任 |
|---|---|---|---|---|
| 1 | 真实摄像机/ONVIF 设备/GB28181 平台接入与品牌兼容 | 外部（现场） | 网关/适配层/模拟 ONVIF/协议单测/降级 | 现场设备+网络+厂商配合，试运行验证 |
| 2 | 真实 GPU 模型（检测/VLM）与 mAP/准确率/误报率/事件时延 | 外部（模型/数据） | motion 可运行；yolo/OpenAI 兼容/mock 适配；假上游协议测试 | GPU/标注数据/模型选型；现场评测 |
| 3 | 方案 §13.2：设备接入成功率/目录完整率/首帧/卡顿/并发预览/定位误差/跨镜准确率/99.9% 可用性/故障恢复 | 外部（现场+运行） | 本地基线/合成标定/压测（100 QPS p95 0.93ms）；指标表 §6 如实标注未测 | 30 天试运行+现场测试 |
| 4 | 30 天试运行 | 外部（组织） | 4 周试运行方案+报告模板+培训+演练场景 | 客户组织执行/签字（W0–W4） |
| 5 | 等保三级正式测评与整改 | 外部（合规） | 自评/安全清单/审计/脱敏/水印/日志/SBOM/依赖扫描 | 测评机构、整改、制度/人员/机房 |
| 6 | 真实 K8s 集群部署/HPA/PDB/Ingress-TLS/helm test | 外部（基础设施） | Helm 34 模板/4 场景/kubeconform 98/98/迁移 Job 幂等/演练脚本 | 集群+证书+存储；现场演练 |
| 7 | 真实第三方系统联调（消防/门禁/广播/EAM/MES、客户 VMS/工单） | 外部（集成） | OAuth2+适配器 HMAC/重试/审计+测试投递；UI | 现场联调/字段映射/安全评审 |
| 8 | Go 工具链升级至 ≥1.26.12 并复扫（6 项标准库漏洞） | 外部（构建环境） | `SECURITY_FINDINGS_P64.md` 已列；当前 go1.23.4；缓解建议 | 构建机升级/重建镜像/复扫 |
| 9 | pnpm audit 版本映射误报跟踪、Python 依赖锁定/pip-audit | 外部（依赖治理） | 已记录；pip check 通过；实际 vite 8.3.6 | 定期复扫/锁 requirements |
| 10 | 真机 iOS/Android 矩阵、PWA/离线/推送 | 外部/后续 | headless Chrome 390/360/1440 + 8 图 | 真机抽测；按需求迭代 |
| 11 | 完整 OpenAPI 3 规范文件 | 后续（文档） | 198 路由 + 分阶段 API 契约文档（`docs/API_P*.md`、`API.md`） | 可用路由/文档生成；不阻塞 P53–P69 路线图 |
| 12 | 调度器多副本唯一性（周报/月报、审计留存、维保提醒等） | 后续/部署约束 | 单副本假设；K8s 部署文档说明保持 1 副本 | Leader 选举/分布式锁 |
| 13 | 真实多租户大规模/分区归档容量验证、备份恢复现场演练 | 外部（运行） | P44–P52 归档恢复测试/脚本；本次备份恢复未现场演练 | 现场数据/容量评估与演练 |
| 14 | 高级能力（跨镜 ReID/自学习、多帧视频 VLM、仿真推演、MES 深度联动等方案三期） | 后续路线 | 未在 P53–P69 范围 | 后续版本规划 |

## 4. 结论

- P53–P69 路线图 **17 个阶段全部完成**，软件侧交付物、测试、验收、文档、部署验证与 CI 齐套：**缺口关闭率（路线阶段）100%**；方案 §13.2 现场指标/外部依赖已逐项披露（§3），未将外部项标为已测/已完成。
- 最终交付就绪度：**软件/文档/本地验证：就绪**；**正式上线：有条件**（完成 §3 中 1–8 项 + `SECURITY_CHECKLIST.md` 必须项 + 试运行准出）。
- 建议下一次评审输入：`docs/FINAL_ACCEPTANCE_REPORT.md`、`docs/ACCEPTANCE_METRICS.md`、`docs/POC_REPORT.md`、本矩阵 §3 外部依赖清单与《试运行报告》。
