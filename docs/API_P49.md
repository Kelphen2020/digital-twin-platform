# P49.0 变更（事件表按月分区）

## 背景

`events` 是增长最快的表。单表无限增长会让「保留 N 天」的清理变成大事务，
也让归档（导出/删除历史数据）成本越来越高。

## 变更

迁移 `019_p49_events_partition.sql` 把 `events` 改为**按月 RANGE 分区**：

| 项 | 之前 | 之后 |
|---|---|---|
| 表类型 | 普通表 | `PARTITION BY RANGE (occurred_at)` |
| 主键 | `(id)` | **`(id, occurred_at)`**（分区表要求主键含分区键） |
| 分区 | — | `events_YYYYMM`，预置 **2020-01 … 2029-12**（120 个） |
| 索引 | 单表索引 | 父表索引，每个分区自动继承 |
| 未来月份 | — | `ensure_event_partition(date)` 函数可按月补建 |

### 迁移安全

- 整个迁移在**单事务**内完成：任何一步失败都回滚，旧表保持原样。
- 顺序严格为：改名旧表 → 建分区父表 → **先建分区** → 再复制数据 → 删除旧表。
- 幂等：若 `events` 已是分区表则直接返回；复制步骤以「旧表是否存在」为守卫。

## 关键工程问题 1：外键依赖

`event_actions` 与 `orders` 通过 `REFERENCES events(id)` 指向旧表。PG 的分区表**不能**作为
单列外键的目标（主键变为 `(id, occurred_at)`）。迁移先 `DROP CONSTRAINT`，再改名旧表，
否则 `DROP TABLE events_unpartitioned` 会报
`cannot drop table ... because other objects depend on it`（CI 实测）。

移除外键后由应用层保证一致性：API 始终按 `id + tenant_id` 操作，删除事件时显式处理关联行。

## 关键工程问题 2：pgx 的多语句批次

第一版迁移通过了空库测试，但在**有 5 万行历史数据的库上失败**：
`no partition of relation "events" found for row`。

根因：pgx 把整个 `.sql` 文件作为**一次隐式批次**发送，父表的分区列表在批次开始时就已解析，
同批次内后建的 `CREATE TABLE ... PARTITION OF` 对前面的 `INSERT` 不可见。

修复：迁移文件声明 `-- migrate:split`，由 `Store.execStatements()` 在**同一事务内逐条执行**，
并配套一个 SQL 分割器（正确处理字符串、`$tag$` 块、注释、转义引号）。

## 验证（真实 PostgreSQL 16）

| 场景 | 结果 |
|---|---|
| 空库首次迁移 | ✅ 120 个分区创建成功 |
| **5 万行历史数据迁移** | ✅ 数据完整迁移（50000 行），旧表删除，0 数据丢失 |
| 重复执行（幂等） | ✅ 行数仍为 50000，无重复复制 |
| 查询分区裁剪 | ✅ 24 小时查询只扫 `events_202612` 等少数分区，用 `Index Only Scan` |
| 失败回滚 | ✅ 早期失败版本验证过：事务回滚，数据与结构保持不变 |
| PG 契约测试 | ✅ 在分区表上全部通过 |
| SQL 分割器 | ✅ 8 个子测试（字面量分号/转义引号/`$$`/`$fn$`/注释/无末尾分号/真实迁移文件） |

## 运维

- 每月补建分区：`SELECT ensure_event_partition(date_trunc('month', now()) + interval '1 month');`
  （也可挂 cron/pg_cron）。预置已到 2029-12，正常使用无需手工干预。
- 归档：直接 `DETACH PARTITION` + 导出 + `DROP`，不再需要大范围 DELETE。
- 保留策略：按分区粒度删除整月数据，操作是 O(1) 的元数据变更。
