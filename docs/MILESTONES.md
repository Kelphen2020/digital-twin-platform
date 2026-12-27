# 里程碑索引（P0 → P69）

每个阶段都有独立契约文档、验收记录与提交；本页是快速导航。

| 阶段 | 主题 | 契约文档 |
|---|---|---|
| P0 | 事件链路/规则引擎/三维首屏 | `docs/API.md` |
| P1 | 标定/轨迹/处置/统计/视频 | `docs/API_P1.md` |
| P2 | JWT RBAC/工单 | `docs/API_P2.md` |
| P3 | 区域数据权限/通知/升级 | `docs/API_P3.md` |
| P4 | 值班与自动派单/重试静默 | `docs/API_P4.md` |
| P5 | 可回放事件总线 | `docs/API_P5.md` |
| P6 | 2.5D 地图/glTF/视频融合 | `docs/API_P6.md` |
| P7 | 用户管理 | `docs/API_P7.md` |
| P8 | 值班班次/轮转/去重/二次升级 | `docs/API_P8.md` |
| P9 | 背压/采样/限流/压测/运维 | `docs/API_P9.md` |
| P10 | 登录防爆破/密码策略/审计导出/安全头/HTTPS | `docs/API_P10.md` |
| P11 | 刷新令牌/会话吊销/强制下线 | `docs/API_P11.md` |
| P12 | 三维测距/框选/巡检路线 | `docs/API_P12.md` |
| P13 | 巡检计划与执行(异常建单) | `docs/API_P13.md` |
| P14 | 巡检报表/导出/归档 | `docs/API_P14.md` |
| P15 | 告警联动巡检 | `docs/API_P15.md` |
| P16 | 任务取消/超时治理 | `docs/API_P16.md` |
| P17 | PostgreSQL 全链路验证与修复/备份恢复 | — |
| P18 | CI 流水线 | — |
| P19 | 多副本 ingest 回落 | — |
| P20 | 代码质量门禁 | — |
| P21 | auth/store 补测 | — |
| P22 | 错误哨兵统一 | — |
| P23 | realtime/config/model 补测 | — |
| P24 | store 巡检/事件/标定补测 | — |
| P25 | rules/metrics 补测 | — |
| P26 | API 读路径/错误分支补测 | — |
| P27 | 多租户隔离基础 | `docs/API_P27.md` |
| P28–P52 | 多租户深化 / 异步导出 / 可观测性 / 概览 / 性能 / S3 / 下载令牌与审计 / 事件分区 / 归档恢复 | 见 `docs/API_P28.md` … `docs/API_P52.md`、`README.md` 里程碑表 |
| P53 | 视频接入网关 v1（真实源 → ffmpeg → HLS） | `docs/API_P53.md` |
| P54 | 视频巡逻（分屏/轮巡预设/大屏模式） | `docs/API_P54.md` |
| P55 | 录像与回放（分段录制/索引/事件回放） | `docs/API_P55.md` |
| P56 | ONVIF / GB28181 设备接入适配 | `docs/API_P56.md` |
| P57 | AI 推理接入（本地推理服务/心跳/健康） | `docs/API_P57.md` |
| P58 | 误报治理（状态机/反馈/统计/自适应阈值/规则增强） | `docs/API_P58.md` |
| P59 | 联动预案（触发条件 + JSON DAG 动作 / 拓扑并行 / 重试容错 / 审计 / 编排 UI） | `docs/API_P59.md` |
| P60 | 目标检索增强（事件属性 / 结构化搜索 / 以图搜图 / 轨迹同行） | `docs/API_P60.md` |
| P61 | 设备运维（在线率 / 图像质量诊断 / 录像完整性 / 维保提醒 / 设备工单） | `docs/API_P61.md` |
| P62 | 统计报表增强（xlsx 导出 / 安全设备考核 / 周报月报定时推送 / 投递记录） | `docs/API_P62.md` |
| P63 | 第三方集成 + OAuth2（client_credentials 开放 API / 客户端管理 / Webhook 适配器签名重试审计） | `docs/API_P63.md` |
| P64 | 安全合规加固（结构化日志/审计留存/水印截屏追溯/脱敏/Alertmanager 飞书通知/SBOM 扫描/等保自评） | `docs/API_P64.md`、`docs/security/` |
| P65 | Kubernetes / Helm 部署（全栈 chart / HPA / PDB / 迁移 Job / 演练脚本 / CI helm / compose 修复） | `docs/DEPLOY_K8S.md`、`docs/DEPLOY_DRILL_REPORT.md`、`deploy/helm/` |
| P66 | 移动端适配（响应式断点 / 底部导航+抽屉 / 全屏事件确认 / 移动视频预览 / 概览 / E2E 截图） | `docs/API_P66.md`、`docs/screenshots/p66-*.png` |
| P67 | VLM 增强（OpenAI 兼容客户端 + mock / 事件截图描述复核 / 自然语言检索意图解析） | `docs/API_P67.md`、`internal/vlm` |
| P68 | 三维资产管线与标定验证（GeoJSON/OBJ/CAD→glTF、场景配置/上传、LOD/实例化提示、标定验证脚本+报告+回归） | `docs/API_P68.md`、`docs/CALIBRATION_REPORT.md`、`internal/assets` |
| P69 | 最终交付（用户手册、培训、试运行方案+模板、PoC、指标实测、缺口矩阵、安全清单、最终验收脚本/报告） | `docs/USER_MANUAL.md`、`docs/TRAINING.md`、`docs/PILOT_PLAN.md`、`docs/POC_REPORT.md`、`docs/ACCEPTANCE_METRICS.md`、`docs/GAP_CLOSURE_MATRIX.md`、`docs/SECURITY_CHECKLIST.md`、`docs/FINAL_ACCEPTANCE_REPORT.md` |

## 验收与运维文档

| 文档 | 内容 |
|---|---|
| `docs/ACCEPTANCE.md` | 逐阶段验收记录（测试、smoke、E2E、已知限制） |
| `docs/ARCHITECTURE.md` | 架构与各阶段落地位置 |
| `docs/OPERATIONS.md` | 部署/备份恢复/升级/排障/错误语义约定 |
| `docs/PERFORMANCE.md` | 压测矩阵与调优建议 |
| `docs/CI.md` | CI 流水线、质量门禁、本地等价脚本 |
| `docs/API_P8.md` … `docs/API_P68.md`、`docs/DEPLOY_K8S.md`、`docs/CALIBRATION_REPORT.md`、最终交付文档见 `README.md`「最终交付文档（P69）」 | 各阶段 API 增量契约 |
| `docs/GAP_ANALYSIS.md` | 对照方案的缺口审计（2026-12-27） |
| `docs/ROADMAP_P53_P69.md` | P53→P69 后续开发路线与完成定义 |
| `docs/screenshots/` | 各阶段界面截图 |
