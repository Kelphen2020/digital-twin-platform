# P58.0 变更（误报治理：人工反馈闭环 · 多帧/轨迹/面积/时段规则 · 自适应阈值）

> 路线图 P58。对应方案 §5.7「误报治理（决定项目能否活下去）」与 §9.3 告警状态机
> （待复核 / 误报分支）。目标：让值班员能一键标注误报、让误报率可统计、让阈值能按点位
> 历史误报率自动给出建议并一键应用，同时在规则引擎里加入多帧确认、轨迹时长、目标尺寸、时段策略。

## 1. 事件状态机扩展

原有 `new → acked → closed`；P58 新增：

```
new ──ack──> acked ──review──> review（待复核）──close──> closed
  │                              │
  └──────────── feedback(false_positive) ──────────────> false_positive（误报，终态）
```

- `POST /api/events/{id}/review`：`new`/`acked` → `review`（幂等）；`closed` / `false_positive` → 409。
- `POST /api/events/{id}/feedback`：`{verdict: "false_positive"|"confirmed", note?}`
  - `false_positive`：记录反馈 + 事件状态 → `false_positive`（`closed_at` 置为当前时间）+ 处置动作 + WS 广播；
  - `confirmed`：仅记录反馈（状态不变，可对任意非误报事件使用）。
- 终态保护：`false_positive` 事件再 `ack`/`close` → 409 `event_false_positive`；重复标记误报 → 409；
  `closed` 事件不可再标误报（409 `event_closed`）。
- 升级/二次升级：`review`、`false_positive` 与 `closed` 一样不再参与超时升级（内存 + PG 查询同步修改）。
- 新事件动作类型：`review` / `false_positive` / `confirmed`（前端标签已补）；写审计 `event.feedback`。

> 说明：`review` 仍使用 `event.action` 权限（值班员/管理员，沿用区域数据权限），未新增独立复核员角色。

## 2. 反馈数据与统计（迁移 024）

新表 `event_feedback`：`id / tenant_id / event_id / camera_id / camera_code / event_type / severity /
verdict(false_positive|confirmed) / actor / note / created_at`；索引 `(tenant,created_at)`、`(tenant,event_id)`、
`(tenant,camera_id,event_type)`。租户删除时清理。

**统计口径**：按事件发生时间落在窗口 `[from,to)` 内的事件分组（相机 × 事件类型）；每条事件取**最新一条**
反馈（按 created_at 倒序，PG 用 LATERAL 子查询；内存实现等价）；`误报率 = 误报 /（误报 + 确认有效）`，
无复核样本时记 0。

| 方法 | 路径 | 权限 | 说明 |
|---|---|---|---|
| `POST` | `/api/events/{id}/review` | `event.action` + 区域 | 转待复核 |
| `POST` | `/api/events/{id}/feedback` | `event.action` + 区域 | 人工判定：误报 / 确认有效（`note` ≤500 字） |
| `GET` | `/api/events/feedback?camera_id=&verdict=&limit=` | `read` | 最近反馈记录（limit 1–200，默认 50；verdict 非法 400） |
| `GET` | `/api/events/feedback/stats?days=7` | `read` | 按相机/类型统计 + `totals`（events / false_positives / confirmed / reviewed / false_positive_rate）；days 1–90 |
| `GET` | `/api/rules/advice?days=7` | `read` | 每台相机的阈值建议（见 §3） |
| `POST` | `/api/cameras/{id}/rules/apply-advice` | `camera.rules`（admin）+ 区域 | 应用建议阈值（`{days?}`）；写 `camera.rules.auto_tune` 审计；无建议时返回 `applied:false` |

## 3. 自适应阈值建议算法（确定性、可解释）

对每台相机汇总窗口内全部类型的 `events / false_positives / confirmed`，`reviewed = FP + confirmed`，
`rate = FP / reviewed`（reviewed>0 时）；当前阈值取相机规则（不存在则默认 0.6）：

| 条件 | 建议 |
|---|---|
| `reviewed < 5` | 维持（样本不足） |
| `rate > 0.40` | 当前 + 0.10 |
| `rate > 0.20` | 当前 + 0.05 |
| `rate < 0.05` 且 `reviewed ≥ 10` | 当前 − 0.05 |
| 其它 | 维持 |

建议值夹取在 **[0.35, 0.90]** 并四舍五入到两位；`changed` 表示与当前阈值差 ≥0.005；
`reason` 给出样本量与误报占比的中文解释。**每次应用都基于当前窗口重新计算**——如果误报率未下降，
重复点击会继续上调直到 0.90 上限；建议配合新的复核反馈使用。响应同时给出 `advice`（含 `current_threshold`、
`recommended_threshold`、`changed`、`events`、`false_positives`、`confirmed`、`reviewed`、`false_positive_rate`、`reason`）。

## 4. 规则引擎增强（`internal/rules`，`camera_rules` 新列）

迁移 024 给 `camera_rules` 增加：`confirm_frames`（默认 1）、`confirm_window_seconds`（10）、
`min_track_seconds`（0）、`min_box_area`（0）、`max_box_area`（0）、`time_thresholds`（jsonb `[]`）。
`GET/PUT /api/cameras/{id}/rules` 接受并校验这些字段（`validateRules`）：

- **多帧确认 `confirm_frames`**（0–20，1=关闭）：同一 `camera|class` 连续命中 ≥ N 次、且相邻命中间隔
  ≤ `confirm_window_seconds`（0–600，默认 10s）才允许出事件；命中后在去重窗口内继续抑制重复事件。
  未达阈值时计入 `dropped`；间隔超过窗口则重新计数。
- **最短轨迹 `min_track_seconds`**（0–300s）：同一 `camera|class` 从首次命中起持续 ≥ N 秒才出事件
  （以同类别连续命中近似"轨迹存活"；间隔超过确认窗口则重新计时）。
- **目标尺寸 `min_box_area` / `max_box_area`**（归一化 bbox 面积 0–1，0=关闭；min 不得大于 max）：
  过滤过小噪点与过大的全场变化（如整帧亮度突变）。
- **时段阈值 `time_thresholds`**：`[{start:"HH:MM", end:"HH:MM", threshold:0..1}, …]`（≤24 条），按**服务器
  本地时间**匹配每日窗口（支持跨零点，如 22:00–06:00；`start==end` 视为全天）；命中第一条匹配窗口时用其阈值
  替换基础 `confidence_threshold`；格式非法/越界 → 400。`confirm_frames=1` 且 `min_track_seconds=0` 时行为
  与旧版完全一致。

**向后兼容**：`PUT /api/cameras/{id}/rules` 对 **缺失** 的 P58 字段保留已存值（而不是重置为 0），
不存在旧规则时用默认值填充（`confirm_frames=1, confirm_window_seconds=10`）。这样旧客户端（例如
`scripts/smoke.sh` 的规则保存/恢复）不会清掉已调好的误报治理字段；要显式清零必须显式传 0/[]。

**前端**：相机详情 → 规则配置（`CameraRulesPanel`）新增「误报治理」区块：多帧确认/确认窗口/最短轨迹/最小·最大
面积输入 + 时段阈值行增删。

## 5. 前端

- **事件详情**新增按钮：`转待复核`、`标记误报`（弹出备注输入后确认）、`确认有效`；`误报` 状态有橙色徽标与
  说明条（不可再确认/关闭/派单；`确认` 按钮禁用）；`待复核` 状态有提示条；处置动作时间线显示「标记误报」等标签。
- **侧栏新增「治理」页签**（`GovernancePanel.vue`）：统计窗口 1/7/14/30 天；KPI 磁贴（事件/误报/确认有效/复核样本/
  误报率）；按相机×类型统计表；自适应阈值建议列表（当前→建议阈值、样本、误报率、原因、「应用建议阈值」按钮，
  仅 admin 可点）；最近人工反馈列表。
- 事件状态标签/颜色、处置动作标签已补 `review` / `false_positive`；版本同步至 P58.0。

## 6. 验证

| 场景 | 结果 |
|---|---|
| 规则引擎单测 | ✅ `rules_p58_test.go` 7 项：多帧确认（3 次命中才出事件、去重后重新计数）、间隔重置、最短轨迹、面积上下界、跨零点时段阈值（夜间 0.85 / 白天 0.6）、非法窗口回退、默认规则无行为变化 |
| API 单测 | ✅ 误报/确认/复核流程、终态 409、反馈列表过滤、统计与总数、建议（0.6→0.70@60%）、20% 维持、无事件维持、应用建议后规则=0.70 + 审计、规则新字段校验（5 个非法用例） |
| 真实 PostgreSQL | ✅ `TestPostgresGovernance`：规则 JSONB 字段读写、review/false_positive 状态与 closed_at、反馈写入/过滤、最新反馈优先的 verdict 统计、窗口隔离、重复运行幂等（修复了测试窗口复用导致的不幂等） |
| 实机联调（推理服务持续产事件） | ✅ 10 条事件中标记 3 误报 + 2 确认有效 + 1 待复核；`stats.totals={events:10,fp:3,confirmed:2,reviewed:5,rate:0.6}`；建议 `0.6 → 0.7`（「复核 5 条（误报 3，占 60%），建议上调阈值」）；应用后 `cam_001.confidence_threshold=0.70` |
| 终态保护 | ✅ 误报事件 ack/close 均 409；重复标记误报 409 |
| 浏览器 E2E | ✅ 事件详情点「标记误报」→ 填备注 → 确认 → 状态徽标「误报」+ 说明条 + 处置动作「标记误报 admin」+ 事件流显示「误报」；治理页展示磁贴/表/建议/反馈；规则配置弹窗出现新字段（截图） |
| 截图 | `docs/screenshots/p58-event-false-positive.png`、`p58-governance.png`、`p58-rules-modal.png` |
| **修复的真实缺陷 1** | `scripts/smoke.sh` 旧版规则保存/恢复 payload 不含 P58 字段 → `confirm_frames` / `time_thresholds` 等被归零。（阈值 0.6 是 smoke 显式恢复的默认值，属其设计行为。）修复：`PUT rules` 对**缺失**新字段保留已存值；补旧版 payload 兼容测试 | 实测旧版 payload 后 P58 字段保留 |
| **修复的真实缺陷 2** | 若相机已配置多帧确认/时段阈值，smoke 的单次注入断言会失败（0.99 阈值被时段 0.85 覆盖；确认帧不足不出事件）。修复：smoke 开始前保存全部相机完整规则并临时禁用 P58 约束（confirm_frames=1 / min_track=0 / box=0 / time_thresholds=[]），cleanup 中恢复原规则 | `confirm_frames=3` 等配置下 `make smoke` **263/263**，跑完后字段原样恢复 |
| 回归 | `go test ./...`、`golangci-lint`、`pnpm typecheck/lint/build`、`make smoke` 263/263、CI 6 job |
| CI 无 ffmpeg 模拟 | ✅ 总覆盖率 **63.6%**（门禁 62%） |

## 7. 已知限制（P58.0）

- 误报/有效判定依赖人工复核；没有模型自动复核/重训练（VLM 见 P67；负样本导出/自动训练不在本阶段）。
- 误报率口径基于「最新一条反馈」与事件发生时间窗；同一事件多次改判以最后一次为准；未复核事件不计入分母，
  因此 `reviewed` 少时统计不具代表性（建议规则要求 reviewed≥5）。
- 自适应阈值只调整**基础**置信度阈值（不含各时段阈值/ROI/类别）；重复应用会持续上调至 0.90，需配合新反馈。
- 规则引擎的「多帧确认/轨迹时长」以同类别连续命中近似轨迹，不使用 `track_id`；推理服务 motion 后端每拍约 2s，
  因此确认会带来事件延迟（N 帧 × 间隔）。
- 时段阈值使用服务器本地时区（未按租户/相机时区配置）；跨时区部署需注意。
- 状态机非严格流转：`review` 状态仍可直接 `ack`（回落 acked）；未拆独立复核员角色/审批流。
- 反馈里没有事件截图/样本图（P60 快照后可与误报样本关联）；无反馈导出 API。
