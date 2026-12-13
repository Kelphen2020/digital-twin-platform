# P52.0 变更（从归档恢复事件）

## 背景

P51 的归档任务只做单向操作：导出 → 删除。一旦误删或需要回查历史，
运维没有任何手段把数据放回去。

## 变更

新增 `POST /api/admin/archive/restore`（admin）：

```json
{ "key": "event-archive-default-20261212T082444Z", "tenant_id": "default" }
```

- `key`：归档产物键（来自 `POST /api/admin/archive/run` 的返回或 `archive/status`）。
- `tenant_id`：可省略，省略时从键名推导（`<prefix>-<tenant>-<cutoff>`）。
- 响应：`{ key, tenant_id, total, imported, skipped }`。

### 幂等性

导入使用 `INSERT ... ON CONFLICT (id, occurred_at) DO NOTHING`（主键来自 P49 的复合键），
因此**重复恢复同一归档是安全的**：第二次会返回 `imported=0, skipped=<total>`，不会产生重复事件。

### 校验

| 情况 | 响应 |
|---|---|
| 缺少 `key` | `400 bad_request` |
| 产物不存在 | `404 archive_not_found` |
| 租户不存在 | `400 unknown_tenant` |
| 归档内容不是合法 JSONL（缺 id/occurred_at） | `400 bad_request`（含行号） |
| 非 admin | `403` |

### 审计

`events.archive.restore`，detail 含 `tenant_id / imported / skipped / total`。

## 验证（真实 PostgreSQL + 分区表）

| 步骤 | 结果 |
|---|---|
| 灌入 5 条新 + 12 条过期事件（17 行） | — |
| 归档 | 17 → **5 行**（导出 12 条） |
| 恢复同一归档 | 5 → **17 行**，`imported=12 skipped=0` |
| 重复恢复 | 仍 **17 行**，`imported=0 skipped=12`（幂等） |
| 单元测试 | `TestArchiveRestore`（含幂等断言）、`TestArchiveRestoreValidation` |

## 已知限制

- 只支持按「单个归档对象」恢复，未提供批量恢复。
- 恢复不重建 `event_actions`（处置记录）与关联工单；这些表在归档时并未导出。
- 大归档整体解析进内存后批量写入；千万级归档需改流式分批。
