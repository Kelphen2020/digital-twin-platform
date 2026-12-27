# 验收指标实测表（P69.0 · 最终交付）

> 口径：本表汇总 P53–P69 交付时在本机/CI 可复现的实测值；原始证据见 `docs/ACCEPTANCE.md`、`docs/FINAL_ACCEPTANCE_REPORT.md`、`docs/CALIBRATION_REPORT.md`、`docs/DEPLOY_DRILL_REPORT.md`、CI 运行记录。外部依赖相关指标（现场设备、GPU 模型、集群、等保、30 天试运行）在 §6 单列，**不冒充已测**。
> 复现：`bash scripts/final_acceptance.sh`（本地全量）；`make smoke`；`python3 scripts/load.py --qps 100 --duration 5 --api-token "$TOKEN"`。

## 1. 交付进度与质量门禁

| 指标 | 目标/门禁 | 实测 | 证据 | 状态 |
|---|---|---|---|---|
| 路线阶段完成 | P53–P69 全部 17 阶段 | P53–P69 全部完成（P69 为本文档集） | `git log`（`P53.0`…`P69.0`）、`docs/MILESTONES.md` | ✅ |
| Go 测试 | 全部通过 | **325** 个测试函数 / **24** 个测试包 `ok`；`go test ./...` PASS | `services/api/**`、本地/CI api job | ✅ |
| Go 覆盖率（CI 无 ffmpeg 模拟） | ≥62% | **65.2%**（`statements`） | `go test ./... -coverprofile`（隐藏 ffmpeg/ffprobe）；`docs/CI.md` | ✅ |
| 静态检查 | 0 问题 | golangci-lint `./...` 0；eslint 0（`--max-warnings 0`）；`vue-tsc` 0 错 | 本地 + CI lint/web job | ✅ |
| 端到端 smoke | 263/263 | **263/263 PASS**（内存 + PostgreSQL 两 job） | `make smoke`、CI smoke jobs | ✅ |
| CI | 全绿 | **7 job 全绿**（api / lint / web / simulator+scripts lint / smoke-postgres / smoke-memory / helm） | GitHub Actions（P53–P68 及最终 P69） | ✅ |
| 推理服务单测 | 通过 | `python3 -m unittest discover -s services/inference/tests` OK（1 skipped） | 本地/CI | ✅ |
| 移动端契约 | 通过 | `python3 scripts/mobile_check.py` OK | 本地/CI web job | ✅ |
| 标定回归 | 通过 | 用例 4/4 符合预期（含负向对照）；Go `TestCalibrationCasesRegression` 4/4 | `scripts/calibration_validate.py --check`、`docs/CALIBRATION_REPORT.md` | ✅ |
| Helm | lint+render+kubeconform | lint default/local/prod PASS；渲染 **28 / 29 / 31 / 10**（default/local/prod/external）；kubeconform strict **98/98 Valid** | `scripts/k8s_drill.sh render`、CI helm job、`docs/DEPLOY_DRILL_REPORT.md` | ✅（无真实集群） |
| Compose | config 通过 | `docker compose -f deploy/docker-compose.yml config -q` PASS | 本地 | ✅ |
| 最终验收脚本 | PASS | `bash scripts/final_acceptance.sh` PASS | `artifacts/final/FINAL_ACCEPTANCE_REPORT.md` / `docs/FINAL_ACCEPTANCE_REPORT.md` | ✅ |
| 规模 | — | 路由 **198**；迁移 **32**（001→032）；文档 **80+** 篇；截图 **156** 张；版本 **P69.0** | 代码/文档统计 | — |

## 2. 性能与容量（本机，演示/内存或 PG；非生产容量承诺）

| 指标 | 实测 | 条件/证据 |
|---|---|---|
| 注入吞吐（混合） | **100.00 QPS** 达成；**500/500** 成功（100.00%）；0 失败 | `scripts/load.py --qps 100 --duration 5 --api-token …`，10 workers，cameras=6，track_ratio 0.5 |
| HTTP 延迟（注入请求） | **p50 0.63ms / p95 0.93ms / p99 1.50ms** / mean 0.68ms / max 3.95ms | 同上 |
| 事件接受数 | accepted 29 / dropped 471（去重/节流规则）；events=29；ingest 500；track points 244；WS 丢帧 0 | 同上（cam_001 规则 dedupe 等）；不是错误 |
| `/api/health` | 0.40ms | 4 次中位，本机内存 store |
| `/api/events?limit=50` | 0.46ms（20,236 B） | 同上 |
| `/api/search/events?limit=20&q=CAM-001` | 1.51ms（8,906 B） | 同上 |
| `/api/stats/summary?range=24h` | 0.44ms（732 B） | 同上 |
| `/api/site` | 0.31ms（951 B） | 同上（合并已应用资产） |
| `/api/scene/config` | 0.44ms（9,953 B） | 同上（4 资产 + hints） |
| `/api/ai/status` | 0.32ms（447 B） | mock |
| `POST /api/ai/search-intent`（mock） | 0.51ms（9,063 B） | mock intent + execute |
| 登录 `POST /api/auth/login` | 58.09ms | bcrypt/哈希校验；本机 |
| 事件→三维展示 | 推理/模拟器 2s 周期；WS 推送实时（P57 E2E/smoke） | 演示源；非现场时延 |
| Web 生产构建 | ~0.7–1.0s（Vite） | `pnpm build` |

> 说明：以上为**本机单实例**演示数据（约 10–20 事件量级）基线，用于回归比较，不等同生产容量；更大规模见 `docs/PERFORMANCE.md`（P0–P52 压测矩阵）与 K8s HPA 配置。

## 3. 功能与场景实测

| 场景 | 实测结果 | 证据 |
|---|---|---|
| 视频接入（P53） | 测试源→HLS（cam_001–004 `/hls/cam_001/index.m3u8` 200）；探测/重启 API；无 ffmpeg 降级 503 `media_unavailable`（CI 模拟） | `API_P53.md`、smoke、单测 |
| 巡逻/分屏（P54） | 1/4/9/16 分屏、预设 CRUD、轮播/大屏状态持久化；截图 | `API_P54.md`、截图 |
| 录像回放（P55） | 分段 MP4 录制→索引→时间轴/倍速/逐帧/事件±N 秒；本地录制成片 | `API_P55.md`、smoke |
| ONVIF/GB28001（P56） | 模拟 ONVIF 设备（SOAP 探测/设备信息/GetStreamUri/WS-Discovery）端到端；ZLM 列表/绑定适配测试 | `API_P56.md` |
| AI 推理（P57） | 本地 motion 推理进程循环产生检测→ingest→事件→三维/WS；心跳/健康/提供方 API | `API_P57.md`、推理单测 |
| 误报治理（P58） | 反馈/误报率、4 类规则、自适应建议+应用、UI；smoke 隔离并恢复 | `API_P58.md`、e2e |
| 预案（P59） | JSON DAG 拓扑、并行/重试/超时/continue-on-error、5 类动作、运行历史/审计、自动触发 | `API_P59.md`、单测/smoke |
| 目标检索（P60） | 属性/分面/分页、以图搜图（dHash+颜色直方图）、同行/轨迹、UI | `API_P60.md` |
| 设备运维（P61） | 在线率、质量 7 类诊断（真实样本）、录像完整性、维保、工单 | `API_P61.md` |
| 报表（P62） | 7 类型/14 表 xlsx、周报月报调度、webhook/飞书、report_runs | `API_P62.md`、示例工作簿 |
| 第三方（P63） | OAuth2 令牌/开放 API/scopes/轮换吊销；5 类适配器 HMAC/重试/审计 | `API_P63.md` |
| 合规（P64） | 水印/截屏追溯/脱敏/审计 180d/结构化日志/Alertmanager 通知/SBOM/等保自评 | `API_P64.md`、`security/*` |
| K8s（P65） | Helm lint + 4 场景 + kubeconform 98/98 + 演练脚本；**无集群未实跑** | `DEPLOY_K8S.md`、`DEPLOY_DRILL_REPORT.md` |
| 移动端（P66） | 390×844/360×800/1440×900；无横向溢出；底栏 390×56；事件全屏 sheet/确认；视频 readyState=4；抽屉 20 tabs；8 截图；0 异常 | `API_P66.md`、`scripts/mobile_e2e.py` |
| VLM（P67） | mock 4 类 verdict（confirm 0.98/用快照；false_positive 0.9；confirm 0.94；uncertain 0.5）；NL 6 查询（3/1/7/1/0/3）；OpenAI 兼容假上游协议通过；审计/脱敏/scope | `API_P67.md`、`TestVLM*` |
| 三维资产（P68） | 4 样例导入（GeoJSON 3/36；OBJ 1/12；DXF 2/24 max_z 22；WGS84 1）；应用 3 → `/api/site` 4 models；3 个 model.gltf 加载；0 异常 | `API_P68.md`、`TestSceneAssetPipelineAPI` |
| 标定（P68） | clean 0.000m；noisy 0.118m/0.167m；outlier 2.687m/3.160m（负向对照 PASS）；stored 0.000m；实机 CAM-001 0.0001m、CAM-002 0.1181m | `CALIBRATION_REPORT.md` |
| 安全/权限 | viewer 写 403、operator 越界 403、脱敏 `京A***45`、审计/水印头、OAuth 范围限制（单测/smoke） | `ACCEPTANCE.md`、测试 |

## 4. 安全合规实测

| 项 | 实测 | 证据 |
|---|---|---|
| 审计留存 | 180 天任务/立即执行/状态 API；保留计数；租户删除清理 | `API_P64.md`、单测/smoke |
| 结构化日志 | `api.log` JSON，每条请求 `http_request`（request_id/status/duration_ms/tenant/user）；20MB×5 轮转 | 日志文件/单测 |
| 水印/截屏追溯 | 全屏 overlay；截屏生成 `trc_…`；xlsx 页脚/CSV/响应头；导出审计带 trace | `API_P64.md`、E2E |
| 脱敏 | 默认 viewer/operator/oath `plate/phone/id_card` 掩码；admin 不脱敏；报表/开放 API 同样；可配置 | `TestVLM*`（operator 京A***45）、P64 测试 |
| 告警通知 | Alertmanager→API→webhook（feishu/generic）→通知日志/审计；token 401 | `API_P64.md`、单测 |
| 依赖扫描 | govulncheck：Go 标准库 6 项（工具链 go1.23.4；修复需 ≥1.26.12，外部构建环境项）；pnpm audit 1 条为版本映射误报（实际 vite 8.3.6）；pip check 通过 | `security/SECURITY_FINDINGS_P64.md` |
| SBOM | CycloneDX 1.5，221 组件（golang 8/npm 199/pypi 14） | `security/sbom-cyclonedx.json` |
| 等保自评 | 对照控制项自评，非测评结论 | `security/MLPS_SELF_ASSESSMENT.md` |

## 5. 交付文档与可用性

| 项 | 实测/内容 | 位置 |
|---|---|---|
| 用户手册 | 14 章：能力/登录/事件/视频/检索/运维/报表/治理预案/集成/合规/管理/移动/FAQ/外部依赖 | `docs/USER_MANUAL.md` |
| 培训材料 | 讲师手册（对象/4h 课程/8 个演示脚本/3 任务卡/10 题测验+答案/评估）+ 30 页幻灯片提纲 + 一页速查卡 | `docs/TRAINING.md`、`TRAINING_SLIDES.md`、`QUICK_REFERENCE.md` |
| 试运行 | 4 周计划/组织/KPI/准入准出/10 演练场景/风险/交付物 + 可填写报告模板（含示例基准） | `docs/PILOT_PLAN.md`、`PILOT_REPORT_TEMPLATE.md` |
| PoC 报告 | 范围/架构/实现清单/实测/§13.2 对照/外部依赖/结论 | `docs/POC_REPORT.md` |
| 缺口关闭矩阵 | P53–P69 逐项关闭 + 残余/外部依赖 | `docs/GAP_CLOSURE_MATRIX.md` |
| 安全清单 | 生产上线前检查（认证/授权/密钥/TLS/网络/日志/备份/K8s/数据/合规/外部） | `docs/SECURITY_CHECKLIST.md` |
| 最终验收 | 本地全量验证脚本+报告；CI 全绿证据 | `docs/FINAL_ACCEPTANCE_REPORT.md`、`scripts/final_acceptance.sh` |
| README/地图 | P0→P69、里程碑、文档地图、限制更新 | `README.md`、`docs/MILESTONES.md`、`docs/README_MAP.md` |

## 6. 方案 §13.2 指标与外部依赖（未实测/未完成，需现场）

| 指标/项 | 状态 | 原因/需要的条件 |
|---|---|---|
| 设备接入成功率、目录完整率 | 本地测试源/ONVIF 模拟通过；真实设备未测 | 现场摄像机品牌/网络/ONVIF 兼容、GB28181 ZLM |
| 首帧时延、卡顿率、并发预览路数 | **未实测** | 现场相机 + 多客户端并发浏览矩阵 |
| AI mAP/准确率/误报率（真实模型）、事件时延 | **未实测真实模型**；motion 链路/时延/误报治理已交付 | GPU、标注数据、真实摄像头画面 |
| 定位误差、跨镜追踪准确率 | 标定残差合成验证；无外业真值 | 现场控制点测量、跨镜目标数据 |
| 可用性 99.9%、故障恢复 | 无 30 天连续数据；K8s HPA/PDB/探针已配置未实跑 | 真实集群 + 30 天试运行 |
| 等保三级 | 自评+安全清单；**未正式测评** | 测评机构、整改、制度/人员 |
| 30 天试运行 | 方案+模板已交付；**未执行** | 客户现场组织/人员/数据 |
| 真实 K8s 部署/HPA/PDB/Ingress/helm test | 渲染+kubeconform 通过；**未实跑** | 可用集群与证书/存储 |
| Go 工具链升级/复扫、pip-audit | 已列清单；**未升级** | 构建机可用 Go ≥1.26.12；依赖锁定 |
| OpenAPI 规范 | **未提供完整 OpenAPI 3 文件**（198 路由 + 分阶段 API 契约文档） | 后续可由路由/文档生成；不阻塞 P53–P69 路线图验收 |
| 真机 iOS/Android 矩阵、PWA/离线/推送 | 仅 headless Chrome 仿真；PWA/离线未做 | 真机抽测/后续迭代 |

## 7. 结论

- P53–P69 **软件侧验收通过**：325 测试、65.2% 覆盖率（≥62%）、smoke 263、CI 7 job、本地最终验收脚本 PASS、Helm 98/98、标定回归 PASS、浏览器 E2E 0 异常、100 QPS p95 0.93ms。
- 正式上线/正式验收仍需完成 §6 外部依赖（现场真机/GPU 模型/真实集群/30 天试运行/等保测评/工具链升级），并按 `docs/SECURITY_CHECKLIST.md` 逐项核对；本表不将上述项目标为已达成。
