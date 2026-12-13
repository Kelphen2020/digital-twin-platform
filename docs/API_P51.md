# P51.0 变更（事件归档与保留策略）

## 背景

P49 把 `events` 改为按月分区，但没有任何自动化：过期数据会无限增长。

## 变更

### 1. 归档任务

周期性任务：**导出 → 写产物 → 删除**，顺序保证不丢数据。

| 项 | 说明 |
|---|---|
| 触发 | `ARCHIVE_INTERVAL_SECONDS`（默认 21600 = 6 小时） |
| 保留期 | `ARCHIVE_RETENTION_SECONDS`（默认 **0 = 关闭**，需显式开启） |
| 范围 | 每个租户独立：导出 `occurred_at < now-retention` 的事件 |
| 产物 | JSON Lines，键 `event-archive-<tenant>-<cutoff>.json`，写入 `exports.Store`（本地目录或 S3） |
| 删除失败 | 产物已写入但删除失败 → 数据保留，下次重试 |
| 导出失败 | 直接跳过删除，数据零丢失 |

### 2. 管理接口

| 方法 | 路径 | 权限 | 说明 |
|---|---|---|---|
| `GET` | `/api/admin/archive/status` | admin | 是否启用、保留期、最近一次结果、累计计数 |
| `POST` | `/api/admin/archive/run` | admin | 立即执行一次（运维/验证用） |

审计：`events.archive`（每租户一条，含 archived/purged/bytes/cutoff）、`events.archive.run`。

### 3. 指标

```
dsh_twin_events_archived_total    # 累计导出的事件数
dsh_twin_events_purged_total      # 累计删除的事件数
```

### 4. Store 新方法

```go
ExportEvents(ctx, tenantID, from, to, write func([]byte) error) (int64, error)
PurgeEventsBefore(ctx, tenantID, before time.Time) (int64, error)
```

PostgreSQL 实现用游标式流式读取（不一次性加载全部行），删除走分区表只影响相关月份。

## 验证（真实 PostgreSQL + 分区表）

| 场景 | 结果 |
|---|---|
| 灌入 10 条新 + 25 条过期事件 | 35 行 |
| 手动触发归档 | ✅ `archived=25 purged=25 bytes=6566` |
| 产物内容 | ✅ 25 行 JSONL，含 `evt_old_*`，不含新事件 |
| 数据库状态 | ✅ 过期 0 条、保留 10 条 |
| 审计 | ✅ `events.archive {archived:25, purged:25, bytes:6566, cutoff:...}` |
| 指标 | ✅ `archived_total=25 purged_total=25` |

## 一个踩到的坑（已修复）

首版用 `EventHistogram(2000-01-01, cutoff, 24h)` 判断「是否有可归档数据」。
直方图**最多 400 个桶**，20 多年的窗口会被截断到最前面的 400 天，
而过期数据恰恰在 **cutoff 附近（最新端）**，于是判定为 0 条、任务空转。

改为 `EventSeverityCounts`（单查询返回精确总数，无桶数限制）。
