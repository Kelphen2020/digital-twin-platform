# P46.0 变更（导出下载走预签名 URL 直传）

## 背景

P44 的 S3 后端解决了产物共享，但下载仍是「API 从对象存储读 → 再转发给浏览器」，
导出包越大，API 出口带宽与内存占用越高。

## 变更

`GET /api/tenants/{id}/exports/{exportId}/download` 在产物后端支持预签名时，改为：

```
HTTP/1.1 302 Found
Location: https://<bucket>/<prefix>/<exportId>.json?X-Amz-Algorithm=...&X-Amz-Signature=...
Cache-Control: no-store
```

- 浏览器/客户端直接去对象存储取数据，**API 不再转发字节**。
- 预签名有效期 `EXPORT_PRESIGN_SECONDS`（默认 600 秒，最大 7 天）。
- 本地目录后端不支持预签名 → 自动回退到原来的流式转发，行为不变。
- 新增指标 `dsh_twin_export_redirect_total`。

## 实现

`exports.Presigner` 接口 + `S3Store.PresignGet()`：SigV4 **query-string 签名**
（`UNSIGNED-PAYLOAD`），仍使用标准库，无新依赖。

## 验证（真实 MinIO）

| 场景 | 结果 |
|---|---|
| API 下载响应 | ✅ `302 Found` + `Location:` 预签名 URL + `Cache-Control: no-store` |
| 跟随重定向 | ✅ HTTP 200、3865 字节、内容完整（4 区域/6 相机/3 用户），1 次跳转 |
| 直连取数延迟 | ✅ 1.6–1.7 ms（5 次） |
| 签名被篡改 | ✅ 对象存储返回非 200（签名校验生效） |
| 本地目录后端 | 未实现 `Presigner` → 自动走原有流式转发 |

## 安全说明

- 预签名 URL 具有时限性，但**在有效期内任何持有者都可下载**；因此：
  - 有效期默认 10 分钟，不建议大幅调高；
  - 下载接口本身仍要求 admin 鉴权，URL 只在响应头中短暂出现；
  - 前端使用 `no-store` 避免缓存到磁盘。
- 如需更强的「一次性链接」，可后续加「用后即焚」的签名策略或短期网关令牌。
