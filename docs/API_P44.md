# P44.0 变更（S3 兼容的导出产物后端）

## 1. 背景

P39 把导出产物抽象成 `exports.Store` 接口（当时只有本地目录实现），多副本共享依赖
「同一路径在所有副本可见」（NFS/SMB/绑定挂载）。跨主机、跨可用区部署时这个前提不成立。

## 2. 新增实现

`services/api/internal/exports/s3.go`：`S3Store`，用**标准库**实现 SigV4 签名 + PUT/GET/DELETE，
不引入 AWS SDK（项目依赖仍只有 gorilla/websocket 与 pgx）。

- 兼容 AWS S3、MinIO、Ceph RGW 等 S3 API 服务
- 写入后立即可被其他副本读取（对象存储强一致读）
- 删除任务时同步删除对象
- 启动时 `EnsureBucket()`：桶不存在则创建，已存在（409）视为成功

## 3. 配置

| 变量 | 默认 | 说明 |
|---|---|---|
| `EXPORT_S3_ENDPOINT` | — | 服务地址，如 `http://minio:9000` |
| `EXPORT_S3_BUCKET` | — | **设置后启用 S3 后端**；为空则继续用本地 `EXPORT_DIR` |
| `EXPORT_S3_PREFIX` | `tenant-exports` | 对象键前缀 |
| `EXPORT_S3_ACCESS_KEY` | — | 访问密钥 |
| `EXPORT_S3_SECRET_KEY` | — | 密钥 |
| `EXPORT_S3_REGION` | `us-east-1` | 签名区域 |
| `EXPORT_S3_PATH_STYLE` | `1` | 路径式寻址（MinIO 必需） |

Grafana 风格的 `overview.exports.artifacts` 会显示当前后端：`s3:dtp-artifacts/tenant-exports` 或 `dir:/data/exports`。

## 4. 部署

```bash
make s3-up        # 起本地 MinIO（compose profile s3），端口 9000
# 或在 .env 里指定外部对象存储
EXPORT_S3_ENDPOINT=http://minio:9000
EXPORT_S3_BUCKET=dtp-artifacts
EXPORT_S3_ACCESS_KEY=...
EXPORT_S3_SECRET_KEY=...
```

## 5. 验证（真实 MinIO + 两个副本）

| 场景 | 结果 |
|---|---|
| 副本 A 执行导出任务 | ✅ `status=done owner=s3-a size=3856` |
| 副本 B（**不共享文件系统**）下载该产物 | ✅ HTTP 200、3856 字节、内容完整（4 区域/6 相机/3 用户） |
| 两副本本地 `EXPORT_DIR` | ✅ 均为 0 个文件（证明只落 S3） |
| 删除任务后再下载 | ✅ 对象删除，HTTP 404 |
| 集成测试 | `TestS3StoreRoundTrip`（真实 MinIO）、`TestS3StoreRejectsBadConfig` |
