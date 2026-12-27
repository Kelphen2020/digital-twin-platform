# 基于视频监控系统的数字孪生安防平台（P0 → P69）

> 一个**可直接运行**的视频监控数字孪生平台开源实现：检测数据接入 → 规则引擎 → 三维态势一张图 →
> 告警处置/工单/值班/巡检 → 多租户隔离 → 可观测性，全链路端到端验证。

[![CI](https://github.com/Kelphen2020/digital-twin-platform/actions/workflows/ci.yml/badge.svg)](https://github.com/Kelphen2020/digital-twin-platform/actions/workflows/ci.yml)
[![License: MIT](https://img.shields.io/badge/License-MIT-blue.svg)](LICENSE)
[![Go](https://img.shields.io/badge/Go-1.23-00ADD8?logo=go)](services/api/go.mod)
[![Vue](https://img.shields.io/badge/Vue-3-42b883?logo=vue.js)](apps/web/package.json)
[![Three.js](https://img.shields.io/badge/Three.js-r170-000000?logo=three.js)](apps/web/package.json)
[![PostgreSQL](https://img.shields.io/badge/PostgreSQL-16%2BPostGIS-336791?logo=postgresql)](deploy/docker-compose.yml)

| 快速索引 | 内容 |
|---|---|
| 文档地图 | [`docs/README_MAP.md`](docs/README_MAP.md)（所有文档的分组索引） |
| 里程碑索引 | [`docs/MILESTONES.md`](docs/MILESTONES.md)（P0→P69 契约文档导航） |
| 当前状态 | `make smoke` **263/263 PASS**（内存 + PostgreSQL 双跑）；`go test ./...` 全绿；覆盖率 **64.8%**（门禁 62%，含 PG 阶段 72%） |
| API 规模 | **93 个** REST/WS 端点、19 张表、17 个幂等迁移 |
| 验收记录 | [`docs/ACCEPTANCE.md`](docs/ACCEPTANCE.md)（P0–P69 逐阶段真实输出） |
| 安全须知 | [`SECURITY.md`](SECURITY.md)（**部署前必读**：替换默认密钥/口令、启用 HTTPS） |
| 贡献指南 | [`CONTRIBUTING.md`](CONTRIBUTING.md) |
| 许可协议 | [MIT](LICENSE) |

## 它是什么 / 不是什么

**是**：一个覆盖「接入 → 规则 → 三维 → 处置 → 巡检 → 多租户 → 观测」全链路的参考实现，
每一轮功能都附带真实的验收记录、截图与端到端回归，可直接 `make` 起来跑通。

**不是**：开箱即用的生产系统。当前视频源与检测数据来自**模拟器**；尚未实现 RTSP/GB28181 真实取流、
真实 AI 推理、BIM/CAD 资产导入与 GPU 编排。详见文末「已知限制」。

## 快速开始（3 条命令）

```bash
git clone https://github.com/Kelphen2020/digital-twin-platform.git && cd REPO

make dev-api    # ① 终端 1：启动 API（内存存储，:8080，自动种子 6 台相机/3 个账号）
make dev-web    # ② 终端 2：启动前端（:5173）
make sim        # ③ 终端 3：模拟摄像头推送检测数据（可选，看事件流滚动起来）
```

打开 <http://127.0.0.1:5173>，用演示账号登录：

| 账号 | 口令 | 角色 |
|---|---|---|
| `admin` | `Admin@123456` | 管理员（全部功能 + 租户管理） |
| `operator` | `Operator@123` | 值班员（事件处置/工单，限授权区域） |
| `viewer` | `Viewer@123` | 观察员（只读） |

> 演示口令仅用于本机体验，**生产必须替换**。

```bash
make smoke               # 263 项端到端回归（约 2 分钟）
./scripts/ci_local.sh    # 8 阶段本地 CI（含 PostgreSQL，需 Docker）
make obs-up              # Prometheus :9090 + Grafana :3000（看板/告警）
```

## 最终交付文档（P69）

| 文档 | 用途 |
|---|---|
| [`docs/USER_MANUAL.md`](docs/USER_MANUAL.md) · [`docs/QUICK_REFERENCE.md`](docs/QUICK_REFERENCE.md) | 用户手册（14 章）· 一页速查卡 |
| [`docs/TRAINING.md`](docs/TRAINING.md) · [`docs/TRAINING_SLIDES.md`](docs/TRAINING_SLIDES.md) | 培训材料（讲师手册/演示脚本/任务卡/测验）· 30 页幻灯片提纲 |
| [`docs/PILOT_PLAN.md`](docs/PILOT_PLAN.md) · [`docs/PILOT_REPORT_TEMPLATE.md`](docs/PILOT_REPORT_TEMPLATE.md) | 试运行方案（4 周/准入准出/KPI/演练）· 试运行报告模板 |
| [`docs/POC_REPORT.md`](docs/POC_REPORT.md) | PoC 报告（范围/架构/实测/§13.2 对照/外部依赖/结论） |
| [`docs/ACCEPTANCE_METRICS.md`](docs/ACCEPTANCE_METRICS.md) · [`docs/GAP_CLOSURE_MATRIX.md`](docs/GAP_CLOSURE_MATRIX.md) | 验收指标实测表 · 缺口关闭矩阵 |
| [`docs/SECURITY_CHECKLIST.md`](docs/SECURITY_CHECKLIST.md) · [`docs/FINAL_ACCEPTANCE_REPORT.md`](docs/FINAL_ACCEPTANCE_REPORT.md) | 上线安全清单 · 最终交付验收报告（含最终验收脚本结果） |
| [`scripts/final_acceptance.sh`](scripts/final_acceptance.sh) | 本地全量最终验收（go test/lint/web/推理/mobile/标定/Helm/compose/smoke）→ 报告 |

最终验收结论：**软件侧通过**（13/13 本地检查、smoke 263、CI 7 job、覆盖率 65.2%）；**正式上线有条件**（外部依赖见 `docs/GAP_CLOSURE_MATRIX.md` §3 与 `docs/SECURITY_CHECKLIST.md`）。

## 里程碑速览（P0 → P69）

| 阶段 | 主题 |
|---|---|
| P0 | 最小可运行 MVP：ingest → 规则引擎 → 事件流 → 三维场景 → 处置 |
| P1 | 相机标定、轨迹、处置动作、统计、HLS 视频 |
| P2–P4 | JWT RBAC、处置规则、工单、区域数据权限、通知 webhook、值班与自动派单、重试/静默 |
| P5–P7 | 可回放事件总线、2.5D 地图/glTF/视频融合、用户管理 |
| P8–P10 | 值班班次与轮转、派单去重、二次升级；背压/采样/限流与压测；登录防爆破、密码策略、审计导出、安全头、HTTPS |
| P11–P13 | 刷新令牌与会话吊销；三维测距/框选/巡检路线；巡检计划与执行（异常建单） |
| P14–P16 | 巡检报表/导出/归档；告警联动巡检；任务取消与超时治理 |
| P17–P19 | PostgreSQL 全链路验证与修复、备份恢复；CI 流水线；多副本 ingest 回落 |
| P20–P26 | 代码质量门禁（golangci-lint/eslint/覆盖率）与逐包补测 |
| P27–P28 | 多租户隔离基础（租户表/作用域存储/JWT `tnt`/租户 CRUD）；值班组与轨迹按租户 |
| P29–P31 | 租户模板与租户管理员、归档/删除/配额、数据导出与共享限流 |
| P32–P33 | 异步导出任务；导出任务持久化与保留策略 |
| P34–P35 | PG 契约测试与覆盖率门禁；多租户可观测性（租户指标/看板/告警） |
| P36 | 可观测性端到端（Grafana 自动配置、总线 lag 与 ApiDown 误报修复） |
| P37 | 租户运维概览面板（聚合接口 + 前端概览页签）+ 前端版本同步 |
| P38 | 多副本导出任务领取（原子 claim + 心跳 + 孤儿回收；迁移 018） |
| P39 | 导出产物可插拔存储（多副本共享目录）+ 并发迁移 advisory lock 加固 |
| P40 | 运维概览时间窗口切换（1h/6h/24h/7d）+ 环比趋势 + KPI 跳转 |
| P41 | 概览柱状图随窗口自适应分桶（5min/30min/1h/1d） |
| P42 | 事件直方图下推存储层（PG `date_bin` 聚合，去掉 10 万行内存扫描） |
| P43 | 概览接口性能优化（12→4 查询，7d 窗口 ~12×）+ 可复现压测脚本 `scripts/bench.sh` |
| P44 | S3 兼容导出产物后端（标准库 SigV4，MinIO 实测跨副本下载） |
| P45 | 概览结果缓存（5s TTL，并发吞吐 ~2×，可 `?refresh=1` 强刷） |
| P46 | 导出下载预签名 URL 直传（302 重定向到对象存储，省 API 出口带宽） |
| P47 | 一次性下载令牌（单次使用 + 租户绑定，杜绝预签名链接被重放） |
| P48 | 导出下载审计（成功/重放/伪造均留痕，含签发者与 IP） |
| P49 | 事件表按月分区（120 分区 + 历史数据迁移 + 分区裁剪） |
| P50 | 前端版本对齐 P50 + 概览面板展示缓存命中率与直传下载 |
| P51 | 事件归档与保留策略（导出 JSONL → 删除，管理接口 + 指标） |
| P52 | 从归档恢复事件（幂等导入，管理接口 + 审计） |
| P53 | 视频接入网关 v1（相机源配置、ffmpeg → HLS 重发布、探测/状态/启停 + 前端「视频接入」） |
| P54 | 视频巡逻（1/4/9/16 分屏、预设轮巡序列/停留时长、自动轮播、大屏模式） |
| P55 | 录像与回放（ffmpeg 分段录制、录像索引、时间轴/倍速/逐帧、事件前后 N 秒回放） |
| P56 | ONVIF / GB28181 接入（SOAP 探测/WS-Discovery、ZLMediaKit 流绑定、「接入」页签） |
| P57 | AI 推理接入（本地 CPU 推理服务 motion/yolo 后端、ingest 闭环、心跳/健康 API、provider 探测） |
| P58 | 误报治理（待复核/误报状态与反馈闭环、误报率统计、多帧/轨迹/面积/时段规则、自适应阈值建议） |
| P59 | 告警联动预案（触发条件 + JSON DAG 动作、拓扑并行执行、重试/容错、审计、预案编排 UI） |
| P60 | 目标检索增强（事件属性、结构化搜索、快照+以图搜图、轨迹/同行人分析、检索 UI） |
| P61 | 设备运维（在线率看板、ffmpeg 图像质量诊断、录像完整性、维保到期提醒、设备故障工单） |
| P62 | 统计报表增强（xlsx 导出：事件/人流/车辆/违规/安全考核/设备考核、周报/月报定时生成+Webhook/飞书推送、投递记录、报表 UI） |
| P63 | 第三方集成 + OAuth2（client_credentials 开放 API、客户端管理 UI/API、消防/门禁/广播/EAM/MES Webhook 适配器：签名/重试/审计） |
| P64 | 安全合规加固（结构化日志与轮转、审计 180 天留存、水印与截屏追溯、敏感属性脱敏、Alertmanager→飞书通知闭环、SBOM/依赖扫描、等保自评） |
| P65 | Kubernetes / Helm 部署（Helm chart：api/web/postgres/minio/prometheus/alertmanager/grafana + HPA/PDB/Ingress/迁移 Job/helm test；values；演练脚本；CI helm job；compose 修复仍可用） |
| P66 | 移动端适配（<=900px 响应式、底部导航+抽屉菜单、全屏事件处置/确认、移动视频预览 HLS、概览、登录页、触控与安全区、移动 E2E 截图） |
| P67 | VLM 增强（OpenAI 兼容 VLM 适配器 + mock、事件快照/元数据 AI 复核、自然语言检索意图解析、SearchPanel/EventDetail 集成） |
| P68 | 三维资产管线与标定验证（GeoJSON/OBJ/CAD(简化) → glTF + 场景配置/上传/LOD/实例化提示；标定误差验证脚本+用例+报告+Go 回归） |
| P69 | 最终交付（用户手册、培训材料、试运行方案+报告模板、PoC 报告、验收指标实测表、缺口关闭矩阵、安全清单、最终部署验证脚本/报告） |

完整逐轮记录见 [`docs/ACCEPTANCE.md`](docs/ACCEPTANCE.md) 与 [`docs/MILESTONES.md`](docs/MILESTONES.md)。

## 技术栈

| 层 | 选型 |
|---|---|
| 后端 | Go 1.23（stdlib `net/http` + gorilla/websocket + pgx v5），无重型框架 |
| 前端 | Vue 3 + TypeScript + Vite + Three.js（2.5D 场景/glTF/视频融合） |
| 存储 | PostgreSQL 16 + PostGIS（生产）/ 内存实现（开发与测试） |
| 观测 | Prometheus 指标 + Grafana 看板 + Alertmanager 规则 |
| 模拟器 | Python 3 标准库（无第三方依赖） |
| 部署 | Docker Compose + Nginx（含 TLS 配置） |

## 已知限制（现状，P69）

完整缺口审计见 [`docs/GAP_ANALYSIS.md`](docs/GAP_ANALYSIS.md)，逐阶段路线见 [`docs/ROADMAP_P53_P69.md`](docs/ROADMAP_P53_P69.md)。

| 缺口 | 说明 |
|---|---|
| 视频接入 | P53 网关 + P54 分屏巡逻 + P55 录制回放 + P56 ONVIF 探测/GB28181（外部 ZLM 适配）已就绪；**尚未**联调物理摄像机、真实 WVP/ZLM 与 WebRTC |
| AI 推理 | P57 新增可运行本地 CPU 推理服务（motion 启发式默认；yolo 可选）；**未装真实训练模型**、未测 mAP（外部依赖） |
| 联动预案 | P59 内置 notify/webhook/order/replay 四类动作；上墙/广播/门禁经通用 Webhook 对接外部适配器（无厂商 SDK）；编排为表单+连线非拖拽画布；自动触发仅 ingest 路径 |
| 目标检索 | P60 使用轻量 dHash+颜色直方图（非深度 ReID/属性模型）；颜色为 bbox 均值启发式；快照存 DB bytea、人工上传；q 为 ILIKE；同行仅同相机、依赖 track_id/世界坐标 |
| 设备运维 | P61 图像质量为阈值启发式（非 ML、单帧）；实时诊断依赖 ffmpeg/HLS 且不改 camera.status、无定时任务；录像完整性仅元数据覆盖；维保提醒手动；设备工单独立于事件工单 |
| 统计报表 | P62 自研 xlsx 仅基础表格（无公式/图表/合并）；人流/车辆为事件计数代理；考核为启发式公式；周报/月报滚动窗口+服务器时区；调度器单副本假设（多副本可能重复投递）；feishu 仅文本+链接；webhook 无签名 |
| 第三方集成 | P63 OAuth2 仅 client_credentials（无 OIDC/刷新令牌/按客户端限流）；开放 API 端点有限、无按请求审计；适配器 secret 明文存储（列表不返回）；仅出站 Webhook（无厂商 SDK/入站/模板/持久队列/死信） |
| 安全合规 | P64 日志仅大小轮转/无归档清理；审计留存单副本+未分批；屏幕水印为 DOM 覆盖层（非帧烧录）；脱敏仅 attributes 字符串、自动报表/webhook 不脱敏；Alertmanager 仅转发；Go 标准库 6 项待升级工具链、pnpm audit 误报待复扫、Python 未锁依赖；等保自评非测评结论（物理/边界/MFA/KMS/SIEM/制度外部依赖） |
| K8s 部署 | P65 集群实机部署/HPA 扩容/PDB/Ingress/helm test 未在本机执行（无集群，仅 render 校验）；PG/MinIO/Prometheus/Alertmanager/Grafana 单副本无 HA；多副本 API 无共享事件总线/本地媒体；默认演示口令仅本地；values-prod 镜像/域名/alertmanager token 需替换；无 NetworkPolicy/mTLS/镜像签名/反亲和；未含推理 Deployment |
| 移动端 | P66 移动端无 3D 场景/测距/巡逻轨迹（隐藏 viewport）；视频巡逻/检索等密集面板未专项重排；仅 headless Chrome 390×844/360/1440 仿真，未真机 iOS/Android 验证；无 PWA/离线/推送/手势/横屏专用布局；`:has` 依赖现代浏览器；mobile E2E 不在 CI（仅静态契约检查） |
| VLM 增强 | P67 无真实外部 VLM 密钥（仅 httptest 假上游验证协议）；mock 不做真实视觉理解；配置为进程级 env（重启生效，key 在 env/Secret）；同步调用无异步/流式/重试/成本计量；仅单张快照≤6MB、不自动写回事件；viewer 可触发；mock 规则有限；外部 VLM 接收快照的个人信息/数据出境/提示注入属外部；意图执行无分页 |
| 三维资产/标定 | P68 仅 GeoJSON Polygon/OBJ v-f/简化 DXF；孔洞忽略/凹多边形近似/单材质无纹理；LOD 与实例化仅建议（未自动切换/实例化）；无减面/异步/版本/配额；glTF 存 bytea、公开 model.gltf；transform 仅 API；标定用例合成非实拍、单应平面、阈值启发式、两套 DLT 交叉验证、报告手动、仅 CAM-001/002 实机标定 |
| 真实三维资产 | 示例 glTF 模型；BIM/CAD/正射影像导入与 LOD 见 P68 |
| 生产环境验证 | 本机与 CI 验证；K8s/Helm、HA、等保见 P64–P65 |
| 可观测性闭环 | Prometheus 规则与看板已验证；Alertmanager 通知通道见 P64 |

> 缺口正在按路线图逐阶段关闭；每个阶段都有验收记录与提交。

## 贡献

见 [`CONTRIBUTING.md`](CONTRIBUTING.md)。发现问题请按 [Issue 模板](.github/ISSUE_TEMPLATE) 提交；
安全问题请按 [`SECURITY.md`](SECURITY.md) 私下报告。

## 许可

[MIT](LICENSE) © 2026 Digital Twin Platform contributors
