# P64.0 依赖扫描发现与处置（2026-12-28）

扫描方式：`bash scripts/dep_scan.sh` → 原始报告 [`DEPENDENCY_SCAN.md`](./DEPENDENCY_SCAN.md)；SBOM：
[`sbom-cyclonedx.json`](./sbom-cyclonedx.json)（CycloneDX 1.5，221 个组件：golang 8 / npm 199 / pypi 14）。

| # | 工具 | 发现 | 影响面 | 处置 / 结论 |
|---|---|---|---|---|
| 1 | govulncheck（Go 1.23.4） | 6 条标准库漏洞：GO-2026-7052（httputil trailer CPU）、GO-2026-7051（net/http IDNA CPU）、GO-2026-7049（HTTPS proxy HTTP/2 连接池）、GO-2026-7039 / GO-2026-7037（multipart / media type 内存与分配）、GO-2026-6859（MaxBytesReader header race） | **标准库**（不是 go.mod 第三方模块；本仓库 8 个 Go 依赖模块未命中） | 修复版本均为 **Go ≥1.26.11/1.26.12**；本机工具链 `go1.23.4 darwin/arm64`（go.mod `go 1.23`）。**升级 Go 工具链到 1.26.12+ 后重新构建镜像/二进制并复跑 `govulncheck ./...`**（属于构建环境/CI 依赖，需在可用新工具链的构建机执行）。临时缓解：API 仅部署在可信内网/反向代理后，限制请求体（已对 OAuth token form 加 1MiB `MaxBytesReader`）、关闭外网直连、避免 HTTP/2 明文暴露；`mime/multipart` 未用于业务接口（OAuth token 为 urlencoded）。 |
| 2 | pnpm audit（pnpm 10.32 / Node 25.8） | 1 条 critical：Vite 开发服务器 RCE（GHSA-p4f5-76q4-ffq7，范围 `>=7.0.0 <7.3.8`） | **开发依赖**（vite），非生产构建产物；`package.json`/`pnpm-lock.yaml`/`node_modules` 实际为 **vite 8.3.6**（不在公告范围） | 疑似 `pnpm audit` 与 registry advisory 的版本映射不一致（其 findings 误报 `7.3.7`）。已确认安装版本 8.3.6 并完成 `pnpm build`；待 pnpm/registry 更新后复跑。开发服务器仅本地 `--strictPort` 使用，不暴露公网；生产由 nginx 提供静态产物。建议将 `pnpm audit` 纳入定期扫描并跟踪公告更新。 |
| 3 | pip check / pip-audit | `pip-audit` 未安装；`pip check` 通过（无依赖冲突） | Python 运行环境（numpy / pillow 等 14 个包，未锁定 requirements 文件） | 后续建议补 `services/inference/requirements.txt` 并安装 `pip-audit` 做 `pip-audit -r`。当前推理服务为本机演示依赖。 |

**复现**：

```bash
bash scripts/sbom.sh          # → docs/security/sbom-cyclonedx.json
bash scripts/dep_scan.sh      # → docs/security/DEPENDENCY_SCAN.md
# 升级 Go 后（预期 clean）：
(cd services/api && govulncheck ./...)
STRICT=1 bash scripts/dep_scan.sh   # 有 findings 时退出非 0
```

**门禁建议**：CI 可新增定期任务执行 `govulncheck ./...`（需联网访问 Go vuln DB）与 `pnpm audit --prod`；本仓库当前不将
`dep_scan.sh` 作为硬门禁（`STRICT=1` 可选），以避免离线/registry 抖动阻断构建。Go 工具链升级属外部依赖项，列入 P69 最终交付清单。
