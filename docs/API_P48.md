# P48.0 变更（导出下载审计）

## 背景

P47 的一次性下载链接虽然安全，但**没有留下可追溯的记录**：谁申请了链接、是谁在使用、
有没有人在重放攻击，运维与合规都查不到。

## 变更

每次下载（成功或失败）都写入审计：

```
action   = tenant.export.download
resource = <exportId>
actor    = 签发链接的管理员（重放/伪造时若能归属同样记录）
detail   = { ok, issued_by, ip, user_agent }
```

覆盖场景：

| 场景 | 记录 |
|---|---|
| 链接被正常使用一次 | `ok=true`，actor = 签发者 |
| 同一链接被重放 | `ok=false`，actor = 签发者（若可归属） |
| 伪造/过期 token | `ok=false` |
| 任务不存在或未完成 | `ok=false`，actor = 签发者 |

实现要点：令牌消费返回**签发者**（`downloadTokens.issue(..., actorOf(r))`）；
会话销毁后再保留一小段时间（最多 512 条），使重放尝试仍可归属到人。
`actor` 与 `ip` 直接复用既有的 `clientIP()`（尊重 `X-Forwarded-For`）。

## 查询方式

```bash
curl -s "http://127.0.0.1:8080/api/audit?action=tenant.export.download&limit=50" \
  -H "Authorization: Bearer $TOKEN"
```

或通过审计页签的 CSV 导出做留档。

## 验证

| 场景 | 结果 |
|---|---|
| 首次下载 | ✅ 审计 1 条 `ok=true`（actor=admin, ip=127.0.0.1） |
| 重放链接 | ✅ HTTP 403 且审计 1 条 `ok=false`，actor 仍为 admin |
| 单元测试 | `TestOneShotDownloadAudits` 断言「成功=1，失败≥1，actor 为签发者」 |

## 副作用修复

编写测试时发现并修复了一个真实缺陷：**重放请求被错误地记为 `ok=true`**
（因为 `issuerOf` 取到了签发者导致成功路径被走通）。现在只有「首次成功消费的令牌」
才会记录成功。
