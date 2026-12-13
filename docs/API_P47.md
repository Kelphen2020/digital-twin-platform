# P47.0 变更（一次性下载令牌）

## 背景

P46 的预签名 URL 在有效期内**可被重复使用**：链接一旦泄漏（日志、浏览器历史、Referer），
任何持有者在过期前都能下载整个租户数据包。

## 变更

新增一条**无需 Bearer 鉴权、但只能用一次**的下载路由：

```http
GET /api/tenants/{id}/exports/{exportId}/download/{token}
```

流程：

1. 管理员带 `Authorization` 请求原下载接口；
2. 响应 `302 Found`，`Location` 指向上面的路由（携带随机 32 字节 token）；
3. 客户端跟随重定向 → 服务端**校验并立即销毁 token** → 返回产物（S3 后端则再 302 到预签名 URL）。

| 项 | 值 |
|---|---|
| Token 长度 | 24 字节随机（base64url，32 字符） |
| 有效期 | `EXPORT_DOWNLOAD_TOKEN_SECONDS`（默认 300 秒） |
| 使用次数 | **1 次**（首次使用即使校验失败也会销毁） |
| 绑定 | `tenant_id` + `export_id` 双绑定，跨租户令牌无效 |
| 容量保护 | > 512 条时清理过期 token |
| 关闭 | `EXPORT_DOWNLOAD_TOKEN_SECONDS=0` → 回退到 P46 的预签名直链 |

## 安全说明

- 中间件仅对**精确匹配** `/api/tenants/{id}/exports/{id}/download/{token}` 的路径放行，
  不放宽任何其他接口鉴权。
- Token 仅存于签发它的 API 进程内存，重启即失效（客户端会立即跟随重定向，不受影响）。
- 令牌不可枚举（24 字节随机），无时间侧信道（一次性比较后即删除）。

## 验证

| 场景 | 结果 |
|---|---|
| 鉴权后获取链接 | ✅ `302` + `Location: .../download/<token>` |
| 第一次使用 | ✅ HTTP 200、3830 字节 |
| 第二次使用（重放） | ✅ **HTTP 403** |
| 伪造令牌 | ✅ HTTP 403 |
| 跨租户使用令牌 | ✅ HTTP 403（`TestOneShotDownloadRejectsWrongTenant`） |
| 单元测试 | `TestOneShotDownloadToken`（完整流程：签发→使用→重放→伪造→再签发） |
