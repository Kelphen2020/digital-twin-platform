# P43.0 变更（概览接口性能优化 + 可复现压测）

## 1. 新的存储层方法

```go
// Store
EventSeverityCounts(ctx context.Context, from, to time.Time) (map[string]int64, int64, error)
```

单条 `GROUP BY severity` 聚合，返回分级计数与总数。用于替换原先为拿「近 24h 严重级别分布」
而执行整次 `Stats()`（4 条聚合查询，其中按相机 JOIN 完全用不上）。

## 2. `/api/tenants/{id}/overview` 查询数下降

| 组成 | 之前 | 之后 |
|---|---|---|
| 近 24h 事件数 + 分级 | `Stats()`（4 查询） | `EventSeverityCounts()`（1 查询） |
| 近 24h 小时直方图 | 同上 `Stats()` 内 | `EventHistogram(24h, 1h)`（1 查询） |
| 当前窗口总数 | `Stats()`（4 查询） | 复用已取回的 `series` 求和（0 查询） |
| 上一窗口总数 | `Stats()`（4 查询） | `EventHistogram(上一窗口, 窗口长度)`（1 查询） |
| **合计** | **12 条重查询** | **4 条轻查询** |

接口字段**完全兼容**，无破坏性变更。

## 3. 实测（20 万事件 / PostgreSQL，端到端）

| 窗口 | 优化前 | 优化后 |
|---|---|---|
| 1h | 43–125 ms | 40–89 ms |
| 24h | 152–539 ms | 49 ms |
| 7d | 716–1882 ms | 95 ms |

## 4. 新增压测脚本

```bash
./scripts/bench.sh [events] [port]     # 默认 200000 事件 / :18099
```

自动完成：起临时 PostgreSQL 容器 → 应用迁移 → 灌数据 + `VACUUM ANALYZE` → 起 API →
测量三档窗口延迟 → 跑 200 QPS ingest 压测 → 打印直方图 SQL 计划 → 清理（`KEEP=1` 保留）。

详见 `docs/PERFORMANCE.md` 第 10–16 节。
