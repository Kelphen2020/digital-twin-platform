# 上线安全清单（Production Go-Live Security Checklist）· P69.0

> 用途：正式上线/客户交付前的逐项核对；**「必须」项未完成不得开放生产**；「建议」按风险接受。证据/参考：`docs/API_P64.md`、`docs/security/MLPS_SELF_ASSESSMENT.md`、`docs/security/SECURITY_FINDINGS_P64.md`、`docs/OPERATIONS.md`、`docs/DEPLOY_K8S.md`。
> 状态列：☐ 待办 · ☑ 已满足（本地/演示） · ⚠ 部分/有条件 · N/A。交付时请在现场重新核对并签字。

## 1. 身份、认证与授权（必须）

| # | 检查项 | 交付现状 | 生产核对 |
|---|---|---|---|
| A1 | 修改/禁用默认演示账号与密码（admin/operator/viewer）；强口令策略；离职/调岗回收 | ☑ 演示账号存在；生产必须改密（`USER_MANUAL` 强调） | ☐ |
| A2 | `JWT_SECRET` 为高熵随机值且不复用演示值；`AUTH_MODE=on`；会话过期/刷新令牌/吊销（改密/停用/角色变更使旧令牌失效） | ☑ 支持（登录锁定、刷新令牌、token_version/会话吊销） | ☐ 换密钥/验证 TTL |
| A3 | RBAC + 区域数据权限：viewer 只读；operator 仅负责区域（事件/相机/录像/导出/检索/告警）；admin 全量；越权返回 403 | ☑ 单测/smoke/E2E（operator 越界 403、viewer 写 403） | ☐ 现场账号/区域配置抽查 |
| A4 | 管理接口（用户/租户/设置/审计/OAuth 客户端/适配器/资产/预案/报表计划）仅 admin/对应权限 | ☑ 路由权限测试 | ☐ 渗透/越权测试 |
| A5 | OAuth2 client_credentials：secret 仅一次性显示、只存哈希；scopes 最小化；轮换撤销旧令牌；JWT 不可调开放 API；审计 `oauth.*` | ☑ 单测/smoke；`POST /oauth/token`；`/api/open/v1` | ☐ 生产第三方 scope/IP 白名单 |
| A6 | ingest 令牌（`INGEST_TOKEN`）/开放 ingest 与网关/回调接口鉴权；无 token 401；开放 API 限流 | ☑ ingest token 支持；OAuth scope；速率限制（P31/P32） | ☐ 换强 token/白名单 |
| A7 | MFA/SSO（如政策要求） | ⚠ 未实现 MFA/SSO；仅有登录锁定/刷新令牌/会话吊销 | ☐ 如等保/客户要求需后续/接入 SSO |
| A8 | 登录防爆破：失败锁定、限速、审计 | ☑（失败次数/锁定窗口/`auth.login_failed` 等） | ☐ 按现场策略调参 |

## 2. 密钥、配置与传输（必须）

| # | 检查项 | 交付现状 | 生产核对 |
|---|---|---|---|
| B1 | 所有默认/演示密钥替换：`JWT_SECRET`、`INGEST_TOKEN`、`ALERT_WEBHOOK_TOKEN`、`VLM_API_KEY`、OAuth/适配器 secret、DB 口令、MinIO/S3 AK/SK、Grafana 口令 | ⚠ 演示值（`p64-alert-token` 等）仅在本地；`deploy/.env.example` 无真实密钥 | ☐ 生成/注入 Secrets |
| B2 | 密钥不落日志/审计/接口/仓库；`/api/ai/status` 不返回 key；适配器 secret 只一次显示；`.env`/Secrets 不入库 | ☑ 单测校验；`.gitignore`；`git grep` 无真实密钥（演示值除外） | ☐ 扫描镜像/仓库/CI 日志 |
| B3 | 生产启用 HTTPS/TLS（Ingress/反代），HSTS/安全头；禁止明文暴露 API/DB/MinIO/Grafana | ⚠ Helm Ingress 支持 TLS/Secret 配置；本地 HTTP | ☐ 证书/跳转/TLS 版本验收 |
| B4 | 数据库/对象存储/缓存仅内网；最小网络暴露（安全组/NetworkPolicy）；K8s Secret 注入（env/secretKeyRef）而非明文 ConfigMap | ⚠ Helm 含 Secret/Service/Network 配置（chart 可扩展 NetworkPolicy）；需现场定 | ☐ 网络策略/端口审计 |
| B5 | CORS/CSRF/请求体大小/超时/头注入防护；反向代理不暴露内部管理端口 | ⚠ 同源 Web/反代；请求体上限（OAuth token 1MiB 等）；需现场反代复核 | ☐ 反代/CORS 实测 |
| B6 | `SITE_CONFIG_FILE` 等文件权限；备份/导出文件保护（预签名/一次性下载令牌/下载审计） | ☑ 预签名/下载令牌/审计（P44–P52）；导出下载受权限 | ☐ 存储桶私有/生命周期 |

## 3. 应用与数据安全（必须）

| # | 检查项 | 交付现状 | 生产核对 |
|---|---|---|---|
| C1 | 审计：登录/操作/导出/配置/权限/告警等关键事件；**180 天**留存任务（每 6h）+ 立即清理 + 审计导出；防篡改（只追加/查询权限） | ☑ P64 `audit.retention`、`/api/admin/audit/retention`、合规页；已实测 | ☐ 留存周期符合客户制度/异地备份 |
| C2 | 结构化日志：JSON、请求日志含 request_id/租户/用户/耗时/状态；轮转 20MB×5；不记录密钥/密码/令牌 | ☑ slog + `http_request`；测试/日志文件 | ☐ 采集到 SIEM/集中日志（外部） |
| C3 | 水印/截屏追溯：全屏 overlay、截屏 `trc_`；xlsx 页脚/CSV 头/响应头；导出审计带 trace；配置可改 | ☑ P64 实测/E2E | ☐ 按客户模板/留痕周期 |
| C4 | 脱敏：默认 viewer/operator/OAuth 掩码 plate/phone/id_card；admin 不脱敏；报表/开放 API/检索/NL 结果一致；可配置 | ☑ 单测（operator `京A***45`） | ☐ 现场字段清单/测评核对 |
| C5 | 输入校验/参数化 SQL/路径穿越/上传类型/大小；XSS（Vue 转义）；SSRF（webhook 目标/导出 URL/资产 URL） | ⚠ 主要接口校验/参数化；webhook URL 未做目标白名单/内网拦截（管理员配置信任）；生产需限制出站 | ☐ SSRF/上传/依赖审计 |
| C6 | 备份与恢复：`scripts/backup.sh`（PG dump/S3/配置）；恢复演练；保留/加密/异地 | ⚠ 脚本+文档+单测；**本次未做真实生产备份恢复演练** | ☐ 现场备份+恢复演练签字 |
| C7 | 数据保留/删除：租户删除清理（含新增表）；导出/录像/日志保留策略；个人信息（快照/车牌）告知/最小化 | ☑ 租户清理列表维护（P67/P68 表已加入）；保留策略可配 | ☐ 隐私政策/影响评估 |
| C8 | 依赖与供应链：SBOM（CycloneDX 221 组件）、govulncheck/pnpm audit/pip check、**6 项 Go 标准库漏洞需升 Go ≥1.26.12**、pnpm 误报核实、Python 依赖锁定/pip-audit | ⚠ 已扫描/已列 `SECURITY_FINDINGS_P64.md`；工具链未升级（外部构建环境项） | ☐ 升级重建+复扫 clean |
| C9 | 三方 AI/VLM 数据合规：快照/属性发送外部 VLM 的告知、脱敏/最小化、供应商协议/出境；或使用内网 VLM | ⚠ 可配置 mock/内网 endpoint；无内容审核/提示注入防护；需评估 | ☐ 数据合规评审/选择内网 |
| C10 | 会话/令牌存储（Web localStorage；XSS 风险）、刷新安全、退出清空 | ⚠ 现有实现；生产反代/CSP 加固 | ☐ CSP/存储策略 |

## 4. 部署与 K8s（必须/建议）

| # | 检查项 | 交付现状 | 生产核对 |
|---|---|---|---|
| D1 | 镜像来源可信/固定 tag/digest，非 root、只读根文件系统、最小权限、资源 requests/limits；Secret/ConfigMap 分离 | ⚠ Helm 模板含 SA/Secret/ConfigMap、探针、资源；安全上下文需现场按集群策略加强 | ☐ 镜像扫描/签名/securityContext |
| D2 | 探针（liveness/readiness/startup）、HPA、PDB、滚动更新/回滚、迁移 Job 幂等（`api migrate`） | ☑ chart 34 模板/4 场景渲染/kubeconform 98/98；迁移 Job 在真实 PG 幂等 | ☐ 真实集群部署/HPA/PDB/回滚实跑 |
| D3 | 调度器单副本（周报/月报、审计留存、维保提醒、网关扫描等）避免重复触发；多副本需 Leader 锁 | ⚠ 单副本假设（文档注明）；chart 副本约束 | ☐ 多副本方案/验证 |
| D4 | 备份/恢复演练（K8s）/PDB 排空/Ingress TLS/helm test | ⚠ 脚本与文档就绪；无集群未执行 | ☐ 现场演练并记录 |
| D5 | 可观测：Prometheus 指标/11 条规则、Grafana 面板、Alertmanager→API→飞书/generic 通知闭环、token 校验/审计/通知日志；告警 runbook | ☑ 配置+单测/实测（mock Alertmanager）；实机集群待部署 | ☐ 现场告警路由/值班/静默/升级演练 |
| D6 | 监控/日志/备份的访问控制与管理面隔离 | ⚠ 依赖部署 | ☐ 现场 |

## 5. 合规、组织与流程（必须/外部）

| # | 检查项 | 交付现状 | 生产核对 |
|---|---|---|---|
| E1 | 等保三级（或客户要求等级）正式测评与整改 | ⚠ 自评对照 `MLPS_SELF_ASSESSMENT.md`；**非测评结论** | ☐ 测评机构/整改计划 |
| E2 | 安全制度/人员/岗位/应急预案/演练/供应链管理/变更审批 | ⚠ 文档模板/流程建议；组织项 | ☐ 客户制度落地 |
| E3 | 机房/边界安全/防火墙/IDS/堡垒机/SIEM/KMS/异地灾备 | 外部 | ☐ 基础设施 |
| E4 | 个人信息保护/隐私告知/视频数据合规（员工告知、存储期限、访问审批） | ⚠ 功能支持最小化/脱敏/审计 | ☐ 法务/合规审批 |
| E5 | 上线前评审：`final_acceptance.sh` PASS、CI 7 job 绿、smoke 263、试运行报告签字、Go/NoGo | ☑ 本地/CI；试运行待现场 | ☐ 评审签字 |
| E6 | 应急回退：版本回滚（镜像/K8s rollback）、数据库迁移回退/备份、密钥轮换 SOP、故障通报 | ⚠ 脚本/文档（k8s_drill rollback、backup）；需现场演练 | ☐ 演练记录 |

## 6. 已知风险/发现（如实，不隐藏）

1. **Go 标准库 6 项漏洞**（GO-2026-7052/7051/7049/7039/7037/6859）：当前工具链 go1.23.4；修复版本 Go ≥1.26.12；本仓库 go.mod 第三方未命中。**上线前必须升级构建工具链并复跑 `govulncheck ./...`**，否则仅在可信内网+反代+限请求体+无 HTTP/2 明文暴露下运行并接受残余风险。
2. **pnpm audit critical**（Vite 开发服务器 RCE）：实际锁定 vite 8.3.6 不在公告范围（registry 映射误报）；生产为 nginx 静态产物；开发服务器不暴露公网。建议后续复扫确认。
3. **Python 推理依赖未锁定/无 pip-audit**：当前本机/演示依赖；生产建议 `requirements.txt` + `pip-audit`。
4. **无 MFA/SSO**：如等保/客户要求需后续或接入统一身份。
5. **外部 VLM/AI 数据合规**：快照/属性外发需评估；建议内网 VLM 或明确告知/最小化。
6. **无集群实跑/备份恢复现场演练/试运行**：见 `POC_REPORT.md` §6–7、`ACCEPTANCE_METRICS.md` §6。
7. **Webhook SSRF 目标未白名单**：适配器/通知 URL 由管理员配置；生产需出站白名单/网络隔离。
8. **调度器单副本**；多副本需 Leader 锁。

## 7. 核对与签字

| 检查范围 | 核对人 | 日期 | 结论（通过/整改后通过/不通过） | 整改项/期限 |
|---|---|---|---|---|
| 身份与授权（§1） | | | | |
| 密钥与传输（§2） | | | | |
| 应用与数据（§3） | | | | |
| 部署与 K8s（§4） | | | | |
| 合规与组织（§5） | | | | |
| 总体上线 Go/NoGo | | | | |

> 本清单为交付模板与现状记录；**现场签字前不得视为生产安全验收通过**。配套：`docs/security/MLPS_SELF_ASSESSMENT.md`（控制项自评/外部依赖）、`docs/security/SECURITY_FINDINGS_P64.md`（发现与处置）、`docs/POC_REPORT.md` §7。
