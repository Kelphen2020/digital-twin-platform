# 网络安全等级保护 2.0（三级）自评对照表 — 数字孪生安防平台 P64.0

> 说明：本表为**开发团队自评**，用于差距识别与测评准备，**不构成等保测评结论**。等保三级正式测评需由具备资质的测评机构
> 实施（外部依赖，见 §5）。控制项按 GB/T 22239-2019《信息安全技术 网络安全等级保护基本要求》三级安全通用要求的结构归纳，
> 结合平台实际（Go API + PostgreSQL + Vue 3 + 对象存储 + Prometheus/Grafana/Alertmanager + 推理服务）给出状态与证据。
> 状态：✅ 已实现（有证据）· 🟡 部分实现（需外部设施或制度补齐）· ⭕ 不适用/外部负责 · ❌ 未实现（列入差距）。

## 1. 总体结论

- **平台侧已具备的技术控制**：身份鉴别（JWT 短/长期令牌 + 登录锁定 + 刷新轮换）、RBAC 与租户隔离、最小权限路由、审计日志与 180 天留存任务、
  结构化应用日志与轮转、敏感属性脱敏、屏幕/导出水印与截屏追溯、传输层可接 TLS 反向代理、接口限流/配额、输入校验与请求体上限、
  安全响应头/CORS、对象存储导出、可观测性（指标/告警/Alertmanager 闭环）、备份/恢复脚本、依赖 SBOM/漏洞扫描脚本、等保自评表。
- **总体判定（自评）**：**部分符合**。技术面多数控制项已实现或部分实现；物理环境、网络边界（防火墙/IDS/WAF）、堡垒机、
  集中日志审计/SIEM、密钥管理（HSM/KMS）、双因素认证、异地备份、安全管理制度与人员、等保测评本身等属于**外部依赖**，需在项目交付时由
  甲方/运维方补齐并接受测评机构核验。
- **不建议将本表直接作为合规承诺**；正式结论以有资质机构的测评报告为准。

## 2. 技术控制项自评（安全通用要求）

### 2.1 安全物理环境（外部负责）

| 控制项 | 状态 | 平台证据/说明 |
|---|---|---|
| 机房物理访问控制、防火/防水/防雷/温湿度、电力供应、电磁防护 | ⭕ | 由甲方机房/云平台负责；平台不采集物理环境数据。部署需记录机房/云区域与物理访问审批（外部）。 |

### 2.2 安全通信网络

| 控制项 | 状态 | 平台证据/说明 |
|---|---|---|
| 网络架构划分、带宽冗余 | 🟡 | compose 分离 API/DB/MinIO/Prometheus/Grafana；网络分区与冗余由部署环境提供（`deploy/docker-compose.yml`）。 |
| 通信传输完整性/保密性 | 🟡 | 支持 TLS 反向代理（`deploy/nginx-tls.conf`、`deploy/nginx.conf`）；应用层 JWT/HMAC 签名；**生产必须启用 HTTPS/WSS**，本地 dev 为 HTTP。外部证书/加密机由运维提供。 |
| 可信验证 | 🟡 | SBOM（`docs/security/sbom-cyclonedx.json`）+ 依赖扫描脚本；镜像签名/启动度量属外部 CI/基础设施。 |

### 2.3 安全区域边界

| 控制项 | 状态 | 平台证据/说明 |
|---|---|---|
| 边界防护 / 访问控制 | 🟡 | 应用层 RBAC、租户隔离、CORS/安全头（`securityHeaders`）、单次下载令牌、接口限流/配额；网络边界防火墙/WAF/ACL 由基础设施提供。 |
| 入侵防范 / 恶意代码防范 | 🟡 | 输入校验、请求体上限（`maxIngestBody`、MaxBytesReader）、登录锁定、OAuth scope、Webhook 签名；IDS/IPS/防病毒/网关 WAF 属外部设施。 |
| 安全审计（边界） | 🟡 | 平台审计日志（`audit_log`，`GET /api/audit`、CSV 导出）与结构化访问日志（轮转）；集中日志审计/SIEM 属外部。 |
| 可信验证 | 🟡 | 同 2.2；镜像/主机完整性由外部负责。 |

### 2.4 安全计算环境

| 控制项 | 状态 | 平台证据/说明 |
|---|---|---|
| 身份鉴别（唯一标识、复杂度、登录失败处理、超时退出） | 🟡 | 用户名唯一、PBKDF2 密码哈希、登录失败锁定（`LoginMaxFailures`/`LoginLockoutSeconds`）、JWT 短/长期令牌与刷新轮换、logout/logout-all 令牌版本失效、`/api/auth/me` 会话校验（P10/P27）；**双因素认证/MFA、统一身份（LDAP/SSO）未内置**（外部/后续）。 |
| 访问控制（最小权限、默认拒绝、特权账号分离） | ✅ | 角色 `admin/operator/viewer` + 权限 `auth.Can`（`internal/auth`）、路由级 `allow`、区域可见性、多租户 `X-Tenant-ID`/租户隔离、OAuth scope（P63）；管理员/运维/只读分离；跨租户 403。 |
| 安全审计（覆盖用户/重要操作、不可删除、留存 180 天） | ✅ | 审计 `audit_log`（actor/action/resource/detail/at），关键操作（登录、规则、设备、导出、OAuth、集成、留存、水印/脱敏等）写审计；**180 天留存任务**（`StartAuditRetention` + `POST /api/admin/audit/retention/run`，环境变量 `AUDIT_RETENTION_DAYS=180`），每次清理写 `audit.retention`；审计查询/导出需 `audit.read`（P64）。审计防篡改（WORM/外部归档）属外部。 |
| 入侵防范（最小服务、输入校验、漏洞修补） | 🟡 | 请求体上限、严格 JSON/参数校验、Webhook HMAC 校验、OAuth scope、CSP/安全头；SBOM 与 govulncheck 报告（见 `SECURITY_FINDINGS_P64.md`，Go 标准库 6 项待升级工具链修复）；主机/容器加固属运维。 |
| 恶意代码防范 | 🟡 | 无文件上传执行面（图像质量样本仅内存/受控存储）；上传/附件入口有大小限制；主机防恶意代码属外部。 |
| 数据完整性/保密性 | 🟡 | 密钥/密码哈希（PBKDF2、OAuth/适配器 secret 哈希/一次性显示）、敏感属性脱敏（P64：plate/phone/id_card 按角色掩码）、数据库密码属部署配置；静态加密（PG TDE/MinIO SSE）、密钥管理（KMS/HSM）属外部；适配器签名 secret 需出站 HMAC 而明文存 DB（列表不返回），已列限制。 |
| 数据备份恢复 | ✅/🟡 | `scripts/backup.sh` / `scripts/restore.sh`（PostgreSQL/MinIO/导出）；备份加密、异地/定期演练属外部运维。 |
| 剩余信息保护 | 🟡 | 会话/令牌可撤销（refresh token 轮换、logout-all、OAuth revoke/rotate）；敏感数据脱敏与截屏追溯；存储介质销毁属外部。 |
| 个人信息保护 | 🟡 | 仅采集视频/事件与属性（可能含车牌/人脸属性），支持按角色脱敏（P64）与最小化配置；告知同意/隐私政策/数据出境等由运营方负责。 |

### 2.5 安全管理中心

| 控制项 | 状态 | 平台证据/说明 |
|---|---|---|
| 系统管理/审计管理/安全管理/集中管控 | 🟡 | 平台提供管理员/审计查询/告警（Prometheus + Alertmanager → Feishu/generic，P64）、指标 `/metrics`、Grafana 仪表盘（`deploy/observability/`）、结构化日志（JSON + 轮转 `data/logs/api.log`）；三员分立、集中管控平台/SIEM/堡垒机属外部。 |

### 2.6 安全管理制度 / 2.7 安全管理机构 / 2.8 安全管理人员 / 2.9 安全建设管理 / 2.10 安全运维管理

| 类别 | 状态 | 说明 / 交付建议 |
|---|---|---|
| 安全策略、管理制度、操作规程、记录表单 | 🟡 | 技术文档：`docs/OPERATIONS.md`、`docs/API_P64.md`、`docs/security/*`、`README.md`、运维手册；**等保要求的正式制度/发布审批/评审记录需甲方组织制定**（外部）。 |
| 岗位设置、人员录用/离岗、安全意识培训 | ⭕/🟡 | 由甲方人力资源与安全管理部门负责；平台提供账号生命周期（用户启停、租户归档、token 失效）。 |
| 系统建设管理（定级备案、方案设计、产品采购、测试验收、交付） | 🟡 | 定级备案/测评委托属外部；平台交付含架构/接口/验收/测试（`docs/ACCEPTANCE.md`、`docs/API_P*.md`）与 SBOM/扫描报告。 |
| 运维管理（环境、资产、介质、设备、监控、变更、备份、应急） | 🟡 | 平台：`scripts/backup.sh`/`restore.sh`、归档与保留任务、指标/告警/日志、健康检查、CI（6 job）、发布记录（git/CI）；正式变更/应急演练/资产清单需甲方运维落地。 |

## 3. 关键安全功能证据索引

| 能力 | 代码/文档 | 验证 |
|---|---|---|
| 认证/授权/租户隔离 | `internal/auth/*`, `internal/api/server.go` (`allow`, `visibleCameras`), `internal/store/tenant.go` | `go test ./...`（p10/p27/p29 等） |
| 审计 + 180 天留存 | `internal/store/postgres.go` (`PurgeAuditBefore`), `internal/api/compliance.go` (`RunAuditRetention`, `StartAuditRetention`) | `TestAuditRetention`, `TestPostgresComplianceRetentionAndTrace` |
| 脱敏 | `compliance.go` (`maskValue`, `maskEventsForRequest`), settings `masking`；事件/搜索/开放 API/报表 | `TestWatermarkMaskingAndScreenTrace` |
| 水印/截屏追溯 | `WatermarkOverlay.vue`、`CompliancePanel.vue`、xlsx footer、`X-DTP-Trace/Watermark` 头、`screen_traces` 表 | 同上 + 浏览器 E2E + openpyxl 页脚校验 |
| 结构化日志与轮转 | `internal/applog`（`slog` JSON、`RotatingWriter`、`StdAdapter`）、`requestLogging` | `internal/applog` 单测、`TestRequestLogging`、`data/logs/api.log` 实测 |
| 告警闭环 | `deploy/observability/{alerts.yml,alertmanager.yml,prometheus.yml}`、`/api/alerts/alertmanager`、飞书模板 | `TestAlertmanagerWebhook` + 实机 sink |
| OAuth2 / 集成签名 | `internal/api/oauth.go`, `integrations.go` | `TestOAuthClientCredentialsAndOpenAPI`, `TestIntegrationAdaptersDelivery` |
| 依赖治理 | `scripts/sbom.sh`, `scripts/dep_scan.sh`, `docs/security/` | 已生成 SBOM（221 组件）与扫描报告 |
| 备份恢复 / 部署加固 | `scripts/backup.sh`, `scripts/restore.sh`, `deploy/nginx-tls.conf`, `deploy/docker-compose.yml` | README/OPERATIONS、CI 回归 |

## 4. 差距与整改建议（优先级）

| 优先级 | 差距 | 建议 | 负责方 |
|---|---|---|---|
| P0 | Go 工具链 1.23.4 标准库 6 项漏洞（`SECURITY_FINDINGS_P64.md`） | 升级构建/运行工具链至 1.26.12+，重建镜像并复跑 govulncheck | 平台方/CI |
| P0 | 生产 TLS/证书与网络边界未在本仓库强制 | 启用 `nginx-tls.conf`、HSTS、WAF/防火墙 ACL、仅内网暴露 API/DB/MinIO | 运维 |
| P0 | 等保三级测评、定级备案 | 委托有资质测评机构实施；以本表与证据索引准备材料 | 甲方/测评机构 |
| P1 | 无 MFA/SSO/LDAP、无三员分立账号 | 对接统一身份（OIDC/LDAP）或增加 MFA；拆分系统/审计/安全管理员 | 平台后续/外部 |
| P1 | 集中日志/SIEM、审计防篡改归档 | 日志轮转文件 + 审计导出接入 SIEM/WORM 存储；设置日志外发 | 运维 |
| P1 | 静态加密/KMS、适配器 secret 明文存储 | PostgreSQL TDE/磁盘加密、MinIO SSE、适配器 secret 改 KMS 封装；当前列表不返回，访问受控 | 平台后续/运维 |
| P1 | Python 依赖未锁定、pip-audit 未运行 | 增加 `requirements.txt` 锁定 + pip-audit 纳入扫描 | 平台方 |
| P2 | 备份异地/演练、应急预案、制度/培训记录 | 按等保运维管理要求补齐并留存记录 | 甲方/运维 |
| P2 | Webhook secret 无轮换策略、无 URL 白名单 | 定期轮换（已有 rotate-secret）、增加出站白名单/SSRF 防护 | 平台后续 |

## 5. 外部依赖清单（测评/合规前必须落实）

1. **等保测评机构**：定级、备案、差距测评、整改复测与测评报告（本表不可替代）。
2. **物理环境**：机房/云安全区域、门禁、消防、电力、温湿度监控（或云厂商等保证明）。
3. **网络边界**：防火墙 ACL、WAF、IDS/IPS、堡垒机/运维审计、VPN/专线、DNS/DDoS 防护。
4. **身份与密钥**：MFA/统一身份（LDAP/AD/OIDC）、KMS/HSM、证书与 TLS 终止。
5. **集中审计**：SIEM/日志审计平台（采集 `data/logs/api.log`、`audit_log` 导出）与防篡改存储（WORM）。
6. **备份与容灾**：异地备份、恢复演练、RPO/RTO 目标与记录。
7. **制度与人员**：安全管理制度、三员分立、人员背景审查、培训与考核、应急预案演练记录。
8. **工具链**：升级 Go ≥1.26.12；`govulncheck`/`pip-audit` 联网扫描（本机 `goproxy.cn` 已可安装 govulncheck）。
9. **甲方/运营方**：个人信息处理告知同意、隐私政策、数据分类分级与跨境评估（如适用）。
