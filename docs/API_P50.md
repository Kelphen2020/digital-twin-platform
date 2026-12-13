# P50.0 变更（前端版本对齐 + 能力可视化）

## 1. 前端版本同步

界面版本号从 **P41.0 → P50.0**（`index.html`、`package.json`、TopBar、登录页）。
此前前端停留在 P41，与后端已相差 9 个里程碑。

## 2. 概览接口扩展 `health` 块

`GET /api/tenants/{id}/overview` 的 `health` 新增字段，用于在面板里直观展示 P42–P49 的成果：

```json
"health": {
  "bus_driver": "jsonl",
  "bus_next_offset": 6273,
  "ws_clients": 1,
  "store_mode": "memory",
  "artifact_backend": "directory",   // s3 | directory | unknown
  "download_redirects": 0,           // P46 预签名直传次数
  "cache_hit_rate": 0.5,             // P45 概览缓存命中率
  "cache_hits": 2,
  "cache_requests": 4,
  "overview_cache_ttl_seconds": 5
}
```

字段全部向后兼容（仅新增）。

## 3. 运维概览面板

「运行状态」区新增两行（按条件显示）：

| 行 | 显示条件 |
|---|---|
| 直传下载 | 产物后端为 S3 时显示（P46） |
| 概览缓存 | TTL > 0 时显示命中率与 `命中/请求`（P45） |

## 验证

| 项 | 结果 |
|---|---|
| 页面标题 | ✅ 数字孪生安防平台 · P50.0 |
| 面板运行状态 | ✅ `存储=内存 / 事件总线=jsonl / 总线偏移=6273 / 导出产物=dir:data/exports / 概览缓存=50%（2/4）` |
| typecheck / lint / build | ✅ 全绿 |
