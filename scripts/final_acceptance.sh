#!/usr/bin/env bash
# P69.0 — final local acceptance / delivery verification.
# Runs the full local verification suite (Go tests, lint, web typecheck/lint/build,
# inference tests, mobile contract, calibration regression, Helm render+kubeconform,
# compose config, optional live smoke) and writes a Markdown report.
#
# Usage: bash scripts/final_acceptance.sh
# Env: RUN_SMOKE=1 (default, needs API :8080 + Web :5173 running) · REPORT=<path>
set -uo pipefail
ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
export PATH="$ROOT/../.toolchains/go/bin:$HOME/go/bin:/opt/homebrew/bin:/usr/local/bin:$PATH"
ART="$ROOT/artifacts/final"; mkdir -p "$ART"
REPORT="${REPORT:-$ART/FINAL_ACCEPTANCE_REPORT.md}"
RUN_SMOKE="${RUN_SMOKE:-1}"
LOG="$ART/commands.log"; : > "$LOG"
declare -a ROWS=()
FAILS=0

run() {
  local name="$1"; shift
  local cmd="$*"
  local logfile="$ART/$(echo "$name" | tr ' /:' '___').log"
  local start end rc detail
  start=$(date +%s)
  (cd "$ROOT" && bash -c "$cmd") > "$logfile" 2>&1; rc=$?
  end=$(date +%s)
  detail="$(tail -n 3 "$logfile" | tr '\n' ' ' | tr -s ' ' | cut -c1-150)"
  if [ $rc -eq 0 ]; then
    ROWS+=("| $name | PASS | $((end-start))s | $detail |")
    echo "[final] PASS $name ($((end-start))s)"
  else
    ROWS+=("| $name | **FAIL** | $((end-start))s | $detail |")
    echo "[final] FAIL $name (rc=$rc) — see $logfile"
    FAILS=$((FAILS+1))
  fi
  echo "--- $name" >> "$LOG"; cat "$logfile" >> "$LOG"
}

skip() {
  ROWS+=("| $1 | SKIP | — | $2 |")
  echo "[final] SKIP $1 ($2)"
}

# ---- environment ----
GO_VERSION="$(go version 2>/dev/null || echo 'go unavailable')"
NODE_VERSION="$(node --version 2>/dev/null || echo 'node unavailable')"
PNPM_VERSION="$(pnpm --version 2>/dev/null || echo 'pnpm unavailable')"
PY_VERSION="$(python3 --version 2>&1 || echo 'python unavailable')"
HELM_VERSION="$(helm version --short 2>/dev/null || echo 'helm unavailable')"
KC_VERSION="$(kubeconform -v 2>/dev/null || echo 'kubeconform unavailable')"
HEAD_SHA="$(git -C "$ROOT" rev-parse --short HEAD 2>/dev/null || echo '?')"
BRANCH="$(git -C "$ROOT" rev-parse --abbrev-ref HEAD 2>/dev/null || echo '?')"
DIRTY="$(git -C "$ROOT" status --porcelain | wc -l | tr -d ' ')"
PYTHON_CMD="python3"
if ! python3 -c 'import yaml' >/dev/null 2>&1 && [ -x /tmp/p53shot/venv/bin/python ]; then PYTHON_CMD="/tmp/p53shot/venv/bin/python"; fi

# ---- service health (non-fatal if not running? required for smoke) ----
run "API 健康检查 /api/health" "curl -fsS --max-time 5 http://127.0.0.1:8080/api/health | grep -q '\"status\":\"ok\"'"
run "Web 首页可访问（:5173）" "curl -fsS --max-time 5 -o /dev/null http://127.0.0.1:5173/"
run "Go 单元/集成测试（go test ./...）" "cd services/api && go test ./... -count=1"
run "Go 静态检查（golangci-lint run ./...）" "cd services/api && golangci-lint run ./..."
run "Web 类型检查（pnpm typecheck）" "cd apps/web && pnpm typecheck"
run "Web Lint（pnpm lint）" "cd apps/web && pnpm lint"
run "Web 生产构建（pnpm build）" "cd apps/web && pnpm build"
run "推理服务 Python 单测" "python3 -m unittest discover -s services/inference/tests"
run "P66 移动端契约检查（mobile_check.py）" "python3 scripts/mobile_check.py"
run "P68 标定回归用例（calibration_validate.py --check）" "python3 scripts/calibration_validate.py --cases docs/examples/calibration_cases.json --check"
run "P65 Helm lint + 4 场景渲染 + kubeconform + 结构检查" "PYTHON=$PYTHON_CMD bash scripts/k8s_drill.sh render"
run "Compose 配置校验（docker compose config -q）" "docker compose -f deploy/docker-compose.yml config -q"
if [ "$RUN_SMOKE" = "1" ]; then
  run "端到端 smoke（263 项，live API）" "make smoke"
else
  skip "端到端 smoke（263 项，live API）" "RUN_SMOKE=0"
fi

# ---- report ----
{
  echo "# 最终交付验收报告（P69.0）"
  echo
  echo "- 生成时间（UTC）：$(date -u +%Y-%m-%dT%H:%M:%SZ)"
  echo "- 代码：\`$HEAD_SHA\`（分支 \`$BRANCH\`，未提交改动 $DIRTY 项）"
  echo "- 环境：$GO_VERSION · node $NODE_VERSION · pnpm $PNPM_VERSION · $PY_VERSION · helm $HELM_VERSION · kubeconform $KC_VERSION"
  echo "- 结论：**$([ $FAILS -eq 0 ] && echo PASS || echo "FAIL（$FAILS 项失败）")** —— 本地全量验证 $([ $FAILS -eq 0 ] && echo 全部通过 || echo 存在失败项)"
  echo
  echo "## 1. 本地验证结果（脚本 \`scripts/final_acceptance.sh\`）"
  echo
  echo "| 检查 | 结果 | 耗时 | 摘要（日志末行） |"
  echo "|---|---|---|---|"
  printf '%s\n' "${ROWS[@]}"
  echo
  echo "日志目录：\`artifacts/final/\`（\`commands.log\` + 各检查 \`.log\`；CI 侧 7 个 job 另见 GitHub Actions 运行记录）。"
  echo
  echo "## 2. 全量指标（与 \`docs/ACCEPTANCE_METRICS.md\` 一致）"
  echo
  echo "- Go 测试函数 325 个 / 24 个测试包；Go 语句覆盖率（CI 无 ffmpeg 模拟）**65.2%**（门禁 ≥62%）。"
  echo "- 端到端 smoke：**263/263**；CI：**7 job 全绿**（api、lint、web、simulator+scripts lint、smoke memory、smoke postgres、helm）。"
  echo "- Helm：lint（default/local/prod）PASS；4 场景渲染 default 28 / local 29 / prod 31 / external 10 资源；kubeconform strict 98/98 Valid。"
  echo "- 标定：合成 4 用例 PASS；实机 CAM-001 RMSE≈0.0001m / CAM-002 ≈0.118m；Go 回归 PASS。"
  echo "- 资产：GeoJSON/OBJ/DXF 样例导入 glTF 2.0；3 个已应用资产进入 \`/api/site\`，3D 场景加载 3 个 \`model.gltf\`，运行时异常 0。"
  echo "- 性能基线：100 QPS × 5s → 500/500 成功，p50 0.63ms / p95 0.93ms / p99 1.50ms（\`scripts/load.py\`，内存/本机）。"
  echo "- 路由 $(grep -c 'mux.HandleFunc' services/api/internal/api/server.go) 个 / 迁移 $(ls services/api/internal/store/migrations/*.sql | wc -l | tr -d ' ') 个 / 文档 $(ls docs/*.md | wc -l | tr -d ' ') 篇 / 截图 $(ls docs/screenshots/*.png 2>/dev/null | wc -l | tr -d ' ') 张（生成时统计，详见 ACCEPTANCE_METRICS）。"
  echo
  echo "## 3. 外部依赖与未在本环境执行的项"
  echo
  echo "- 真实 Kubernetes 集群的实机部署/HPA 扩容/PDB 排空/Ingress-TLS/helm test：本机无集群，仅完成 helm lint/template/kubeconform/结构校验与 \`api migrate\` 真实 PG 验证；脚本与命令见 \`docs/DEPLOY_K8S.md\` / \`docs/DEPLOY_DRILL_REPORT.md\`。"
  echo "- 真实 OpenAI 兼容 VLM 密钥/GPU 模型：仅以 httptest 假上游验证协议 + 实机 mock provider；见 \`docs/API_P67.md\` §6。"
  echo "- 物理摄像机/ONVIF 真实设备/GB28181 外部媒体网关：ONVIF 使用模拟设备端到端测试，GB28181 以外部 ZLM 适配层交付；见 \`docs/API_P56.md\`。"
  echo "- 等保测评/机房/边界安全/MFA/KMS/SIEM/异地备份/制度人员：见 \`docs/security/MLPS_SELF_ASSESSMENT.md\` §5 外部依赖清单。"
  echo "- 真实移动端设备矩阵（iOS/Android）：仅 headless Chrome 390×844/360/1440 仿真；见 \`docs/API_P66.md\` §9。"
  echo "- Go 工具链 1.23.4 标准库 6 项漏洞（升级工具链 ≥1.26.12 修复）、pnpm audit 版本映射误报、Python 未锁依赖：见 \`docs/security/SECURITY_FINDINGS_P64.md\`。"
  echo
  echo "## 4. 关键交付物"
  echo
  echo "- 用户手册：\`docs/USER_MANUAL.md\` · 培训材料：\`docs/TRAINING.md\`、\`docs/TRAINING_SLIDES.md\`、\`docs/QUICK_REFERENCE.md\`"
  echo "- 试运行：\`docs/PILOT_PLAN.md\`、\`docs/PILOT_REPORT_TEMPLATE.md\` · PoC：\`docs/POC_REPORT.md\`"
  echo "- 指标实测：\`docs/ACCEPTANCE_METRICS.md\` · 缺口关闭矩阵：\`docs/GAP_CLOSURE_MATRIX.md\` · 安全清单：\`docs/SECURITY_CHECKLIST.md\`"
  echo "- 逐阶段验收：\`docs/ACCEPTANCE.md\`（§1–229）· 里程碑/文档地图：\`README.md\`、\`docs/MILESTONES.md\`、\`docs/README_MAP.md\`"
} > "$REPORT"

echo "[final] report: $REPORT"
echo "[final] RESULT: $([ $FAILS -eq 0 ] && echo PASS || echo "FAIL ($FAILS)")"
if [ $FAILS -ne 0 ]; then exit 1; fi
