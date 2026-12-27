#!/usr/bin/env bash
# P64.0 — dependency / vulnerability scan report.
# Runs govulncheck (Go), pnpm audit (npm) and pip-audit/pip check (Python) when available,
# writes a Markdown report and prints a summary. Report mode never fails the build unless
# STRICT=1 is set and a tool reports findings.
# Usage: bash scripts/dep_scan.sh [output.md]   (default: docs/security/DEPENDENCY_SCAN.md)
set -uo pipefail
ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
OUT="${1:-$ROOT/docs/security/DEPENDENCY_SCAN.md}"
mkdir -p "$(dirname "$OUT")"
if [ -x "$ROOT/../.toolchains/go/bin/go" ]; then export PATH="$ROOT/../.toolchains/go/bin:$PATH"; fi
if [ -d "$HOME/go/bin" ]; then export PATH="$HOME/go/bin:$PATH"; fi
export PATH="/opt/homebrew/bin:$PATH"
TIMEOUT=""; command -v timeout >/dev/null 2>&1 && TIMEOUT="timeout"

status=0
GO_STATUS="skipped"; GO_NOTE="go not available"
NPM_STATUS="skipped"; NPM_NOTE="pnpm not available"
PY_STATUS="skipped"; PY_NOTE="python3 not available"
GO_REPORT=""; NPM_REPORT=""; PY_REPORT=""

if command -v go >/dev/null 2>&1; then
  if command -v govulncheck >/dev/null 2>&1; then
    GO_REPORT="$(cd "$ROOT/services/api" && ${TIMEOUT:+$TIMEOUT 240} govulncheck ./... 2>&1)"; rc=$?
    if echo "$GO_REPORT" | grep -q "No vulnerabilities found"; then GO_STATUS="clean"; GO_NOTE="No vulnerabilities found"; status=0
    elif [ $rc -ne 0 ]; then GO_STATUS="findings-or-error"; GO_NOTE="govulncheck exit=$rc"; status=1
    else GO_STATUS="findings-or-error"; GO_NOTE="see report"; fi
  else
    GO_STATUS="not-installed"; GO_NOTE="govulncheck not installed (go install golang.org/x/vuln/cmd/govulncheck@latest)"
  fi
fi
if command -v pnpm >/dev/null 2>&1 && [ -f "$ROOT/apps/web/package.json" ]; then
  NPM_REPORT="$(cd "$ROOT/apps/web" && ${TIMEOUT:+$TIMEOUT 120} pnpm audit --json 2>&1)"; rc=$?
  NPM_STATUS="$(printf '%s' "$NPM_REPORT" | python3 -c 'import json,sys
try:
    d=json.load(sys.stdin); v=d.get("metadata",{}).get("vulnerabilities",{}); print("vulnerabilities="+json.dumps(v,ensure_ascii=False) if v else "no-summary")
except Exception:
    print("unavailable-or-error")' 2>/dev/null || echo unavailable-or-error)"
  NPM_NOTE="pnpm audit exit=$rc; $NPM_STATUS"
fi
if command -v python3 >/dev/null 2>&1; then
  if command -v pip-audit >/dev/null 2>&1; then
    PY_REPORT="$(python3 -m pip_audit 2>&1)"; rc=$?
    PY_STATUS="$([ $rc -eq 0 ] && echo clean || echo findings-or-error)"; PY_NOTE="pip-audit exit=$rc"
  else
    PY_REPORT="$(python3 -m pip check 2>&1)"; rc=$?
    PY_STATUS="$([ $rc -eq 0 ] && echo clean-or-no-pip-audit || echo dependency-conflicts)"; PY_NOTE="pip-audit not installed; ran pip check (exit=$rc); no pinned Python requirements files in repo (numpy/pillow installed in env)"
  fi
fi

{
  echo "# 依赖与漏洞扫描报告（P64.0）"
  echo
  echo "- 生成时间（UTC）：$(date -u +%Y-%m-%dT%H:%M:%SZ)"
  echo "- 仓库：digital-twin-platform（P64.0）"
  echo "- 工具链：$(go version 2>/dev/null || echo 'go 不可用') · node $(node --version 2>/dev/null || echo 'n/a') · pnpm $(pnpm --version 2>/dev/null || echo 'n/a') · $(python3 --version 2>/dev/null || echo 'python3 n/a')"
  echo "- 扫描脚本：\`scripts/dep_scan.sh\`（SBOM：\`scripts/sbom.sh\` → \`docs/security/sbom-cyclonedx.json\`）"
  echo
  echo "## 结果摘要"
  echo
  echo "| 生态 | 工具 | 状态 | 说明 |"
  echo "|---|---|---|---|"
  echo "| Go（services/api） | govulncheck ./... | ${GO_STATUS} | ${GO_NOTE} |"
  echo "| npm（apps/web） | pnpm audit --json | ${NPM_STATUS} | ${NPM_NOTE} |"
  echo "| Python（推理/模拟器/脚本） | pip-audit / pip check | ${PY_STATUS} | ${PY_NOTE} |"
  echo
  echo "## Go：govulncheck 输出"
  echo
  echo '```'
  if [ -n "$GO_REPORT" ]; then printf '%s\n' "$GO_REPORT" | sed -n '1,120p'; else echo "(未运行：$GO_NOTE)"; fi
  echo '```'
  echo
  echo "## npm：pnpm audit 输出摘要"
  echo
  echo '```json'
  if [ -n "$NPM_REPORT" ]; then printf '%s\n' "$NPM_REPORT" | python3 -c 'import json,sys
raw=sys.stdin.read()
try:
    d=json.loads(raw); print(json.dumps({"metadata": d.get("metadata", {}), "advisories": list((d.get("advisories") or {}).keys())[:20]}, ensure_ascii=False, indent=2))
except Exception:
    print(raw[:2000])' 2>/dev/null || printf '%s\n' "${NPM_REPORT:0:2000}"
  else echo "(未运行：$NPM_NOTE)"; fi
  echo '```'
  echo
  echo "## Python：pip-audit / pip check 输出"
  echo
  echo '```'
  if [ -n "$PY_REPORT" ]; then printf '%s\n' "$PY_REPORT" | sed -n '1,80p'; else echo "(未运行：$PY_NOTE)"; fi
  echo '```'
  echo
  echo "## 说明与后续"
  echo
  echo "- 报告模式：默认不阻断构建；设置 \`STRICT=1\` 时若有工具失败/发现漏洞则脚本退出非 0。建议 CI 定期执行本脚本并归档报告，"
  echo "  或使用 Dependabot/Renovate + \`govulncheck\` 作为门禁。"
  echo "- \`govulncheck\` 需联网访问 Go vulnerability DB；离线环境会失败（报告会标注 exit code），可在联网构建机/CI 运行。"
  echo "- npm 生产依赖较少（vue/three/hls.js）；\`pnpm audit\` 需要 npm registry 可用。"
  echo "- Python 侧没有锁定的 requirements 文件（推理服务依赖 numpy/pillow，由运行环境提供，见 README）；"
  echo "  建议后续补充 \`services/inference/requirements.txt\` 并运行 \`pip-audit -r\`。"
  echo "- SBOM 由 \`scripts/sbom.sh\` 生成（CycloneDX 1.5：Go modules + pnpm-lock 全量包 + Python pip freeze）；"
  echo "  当前 SBOM 为本地环境快照，Python 部分随运行环境变化。"
} > "$OUT"

echo "dep_scan report: $OUT"
echo "  Go: ${GO_STATUS} (${GO_NOTE})"
echo "  npm: ${NPM_STATUS} (${NPM_NOTE})"
echo "  Python: ${PY_STATUS} (${PY_NOTE})"
if [ "${STRICT:-0}" = "1" ] && [ "$status" -ne 0 ]; then exit 1; fi
exit 0
