# 文档地图

本仓库文档按用途分组，避免在 20+ 个阶段文档里迷路。

## 1. 入口

| 文档 | 说明 |
|---|---|
| [`README.md`](../README.md) | 项目总览、快速开始、里程碑速览 |
| [`docs/MILESTONES.md`](MILESTONES.md) | P0→P69 契约文档导航表 |

## 2. 契约（按阶段）

| 阶段 | 文档 |
|---|---|
| P0 | [`API.md`](API.md) |
| P1+ | 见 `docs/API_P1.md` … `docs/API_P16.md`、`docs/API_P27.md`（多租户）、`docs/API_P29.md`（租户模板/角色/总线）、`docs/API_P30.md`（租户归档/配额）、`docs/API_P31.md`（租户导出/共享限流）、`docs/API_P32.md`（异步导出）、`docs/API_P33.md`（导出持久化/保留）、`docs/API_P35.md`（多租户可观测性）、`docs/API_P37.md`（运维概览）、`docs/API_P44.md`–`docs/API_P52.md`（S3/概览缓存/预签名/下载令牌/审计/分区/归档恢复）、`docs/API_P53.md`（视频接入网关）、`docs/API_P54.md`（视频巡逻/分屏）、`docs/API_P55.md`（录像与回放）、`docs/API_P56.md`（ONVIF/GB28181 接入）、`docs/API_P57.md`（AI 推理接入）、`docs/API_P58.md`（误报治理）、`docs/API_P59.md`（告警联动预案）、`docs/API_P60.md`（目标检索增强）、`docs/API_P61.md`（设备运维）、`docs/API_P62.md`（统计报表增强）、`docs/API_P63.md`（第三方集成与 OAuth2）、`docs/API_P64.md`（安全合规加固）、`docs/DEPLOY_K8S.md`（K8s/Helm 部署）、`docs/DEPLOY_DRILL_REPORT.md`（部署演练报告）、`docs/API_P66.md`（移动端适配）、`docs/API_P67.md`（VLM 增强）、`docs/API_P68.md`（三维资产管线与标定验证）、`docs/CALIBRATION_REPORT.md`（标定误差报告）与 `docs/P19.md`（部署与扩展）；P69 最终交付见 §6 |
| 路线 | [`GAP_ANALYSIS.md`](GAP_ANALYSIS.md) 缺口审计 · [`ROADMAP_P53_P69.md`](ROADMAP_P53_P69.md) 后续开发路线 |

## 3. 验收与质量

| 文档 | 说明 |
|---|---|
| [`ACCEPTANCE.md`](ACCEPTANCE.md) | 逐阶段验收记录（测试命令、结果、已知限制） |
| [`CI.md`](CI.md) | GitHub Actions、本地等价脚本、质量门禁（golangci-lint / eslint / 覆盖率 62%） |
| [`PERFORMANCE.md`](PERFORMANCE.md) | 压测矩阵、瓶颈与调优建议 |

## 4. 最终交付（P69）

| 文档 | 说明 |
|---|---|
| [`USER_MANUAL.md`](USER_MANUAL.md) · [`QUICK_REFERENCE.md`](QUICK_REFERENCE.md) | 用户手册（14 章）· 一页速查卡 |
| [`TRAINING.md`](TRAINING.md) · [`TRAINING_SLIDES.md`](TRAINING_SLIDES.md) | 培训材料（讲师手册/演示脚本/任务卡/测验）· 30 页幻灯片提纲 |
| [`PILOT_PLAN.md`](PILOT_PLAN.md) · [`PILOT_REPORT_TEMPLATE.md`](PILOT_REPORT_TEMPLATE.md) | 试运行方案 · 报告模板 |
| [`POC_REPORT.md`](POC_REPORT.md) | PoC 报告（实测/§13.2 对照/外部依赖/结论） |
| [`ACCEPTANCE_METRICS.md`](ACCEPTANCE_METRICS.md) · [`GAP_CLOSURE_MATRIX.md`](GAP_CLOSURE_MATRIX.md) | 验收指标实测表 · 缺口关闭矩阵 |
| [`SECURITY_CHECKLIST.md`](SECURITY_CHECKLIST.md) · [`FINAL_ACCEPTANCE_REPORT.md`](FINAL_ACCEPTANCE_REPORT.md) | 上线安全清单 · 最终交付验收报告 |
| [`../scripts/final_acceptance.sh`](../scripts/final_acceptance.sh) | 本地全量最终验收脚本（→ `artifacts/final/` 报告） |

## 5. 运行与运维

| 文档 | 说明 |
|---|---|
| [`OPERATIONS.md`](OPERATIONS.md) | 启停、环境变量、观测、备份恢复、升级、排障、错误语义约定 |
| [`ARCHITECTURE.md`](ARCHITECTURE.md) | 分层架构与各阶段落地位置 |
| [`P0_SCOPE.md`](P0_SCOPE.md) | 最初的 P0 范围定义（历史基线） |

## 6. 截图

`docs/screenshots/` 按阶段前缀命名（`p0-*.png` … `p68-*.png`，156 张），与 ACCEPTANCE 记录一一对应；P69 最终交付以文档与脚本为主。
