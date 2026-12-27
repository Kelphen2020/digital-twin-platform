#!/usr/bin/env bash
# P65.0 — Kubernetes deployment validation & drill script.
#
# Modes:
#   render     helm lint + helm template (4 scenarios) + kubeconform + structural checks
#              + docker compose config check. Works WITHOUT a cluster. (default)
#   deploy     helm upgrade --install on the current kubeconfig (local cluster: values-local.yaml)
#   status     show releases, pods, services, HPA, PDB, jobs and ingress
#   smoke      port-forward web/api and curl health + login (+ scripts/smoke.sh when RUN_SMOKE=1)
#   rollback   helm rollback to the previous revision (or REVISION=<n>)
#   uninstall  helm uninstall (PVCs are retained)
#   all        deploy -> status -> smoke
#
# Environment:
#   RELEASE_NAME (dtp) · NAMESPACE (dtp) · VALUES_FILE (chart values-local.yaml) ·
#   REPORT (artifacts/k8s/DEPLOY_DRILL_REPORT.md) · PYTHON (python3 with PyYAML) ·
#   RUN_SMOKE=1 · REVISION=<n> · TIMEOUT=10m · API_PORT=18080 · WEB_PORT=18081
set -uo pipefail
ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
CHART="$ROOT/deploy/helm/digital-twin-platform"
RELEASE="${RELEASE_NAME:-dtp}"
NAMESPACE="${NAMESPACE:-dtp}"
VALUES_FILE="${VALUES_FILE:-$CHART/values-local.yaml}"
REPORT="${REPORT:-$ROOT/artifacts/k8s/DEPLOY_DRILL_REPORT.md}"
API_PORT="${API_PORT:-18080}"
WEB_PORT="${WEB_PORT:-18081}"
TIMEOUT="${TIMEOUT:-10m}"
MODE="${1:-render}"
shift || true
while [ $# -gt 0 ]; do
  case "$1" in
    --report) REPORT="${2:-}"; shift 2 ;;
    --values) VALUES_FILE="${2:-}"; shift 2 ;;
    --namespace) NAMESPACE="${2:-}"; shift 2 ;;
    --release) RELEASE="${2:-}"; shift 2 ;;
    -h|--help) sed -n '2,22p' "$0"; exit 0 ;;
    *) echo "k8s_drill: unknown argument $1" >&2; exit 2 ;;
  esac
done
if [ -x "$ROOT/../.toolchains/go/bin/go" ]; then export PATH="$ROOT/../.toolchains/go/bin:$PATH"; fi
if [ -d "$HOME/go/bin" ]; then export PATH="$HOME/go/bin:$PATH"; fi
export PATH="/opt/homebrew/bin:/usr/local/bin:$PATH"
ART_DIR="$(dirname "$REPORT")"
mkdir -p "$ART_DIR"

have() { command -v "$1" >/dev/null 2>&1; }
log() { echo "k8s_drill: $*"; }

pick_python() {
  local candidate
  if [ -n "${PYTHON:-}" ] && "$PYTHON" -c 'import yaml' >/dev/null 2>&1; then return 0; fi
  for candidate in python3 "$ROOT/../.tools/python/bin/python3" /tmp/p53shot/venv/bin/python "$ROOT/artifacts/.venv/bin/python"; do
    if command -v "$candidate" >/dev/null 2>&1 && "$candidate" -c 'import yaml' >/dev/null 2>&1; then
      PYTHON="$candidate"; return 0
    fi
  done
  return 1
}

# ---------------------------------------------------------------------------
render_mode() {
  local fail=0
  local helm_version kubectl_version kc_version py_version
  helm_version="$(helm version --short 2>/dev/null || echo 'helm missing')"
  kubectl_version="$(kubectl version --client 2>/dev/null | head -1 || echo 'kubectl missing')"
  kc_version="$(kubeconform -v 2>/dev/null || echo 'not installed')"
  if pick_python; then py_version="$("$PYTHON" --version 2>&1) + PyYAML $("$PYTHON" -c 'import yaml;print(yaml.__version__)' 2>/dev/null)"; else py_version="python3 without PyYAML — structural checks skipped"; fi
  if ! have helm; then echo "k8s_drill render: helm not found in PATH" >&2; exit 1; fi

  log "helm lint (default / local / prod)…"
  if ! helm lint "$CHART" > "$ART_DIR/lint-default.log" 2>&1; then fail=1; fi
  if ! helm lint "$CHART" -f "$CHART/values-local.yaml" > "$ART_DIR/lint-local.log" 2>&1; then fail=1; fi
  if ! helm lint "$CHART" -f "$CHART/values-prod.yaml" > "$ART_DIR/lint-prod.log" 2>&1; then fail=1; fi
  local lint_result="PASS"; [ "$fail" -eq 0 ] || lint_result="FAIL"

  log "helm template (default / local / prod / external)…"
  helm template dtp "$CHART" -n dtp > "$ART_DIR/rendered-default.yaml" 2> "$ART_DIR/template-default.log" || fail=1
  helm template dtp "$CHART" -n dtp -f "$CHART/values-local.yaml" > "$ART_DIR/rendered-local.yaml" 2> "$ART_DIR/template-local.log" || fail=1
  helm template dtp "$CHART" -n dtp -f "$CHART/values-prod.yaml" > "$ART_DIR/rendered-prod.yaml" 2> "$ART_DIR/template-prod.log" || fail=1
  helm template dtp "$CHART" -n dtp \
    --set fullnameOverride=dtp-ext \
    --set postgres.enabled=false \
    --set externalDatabase.enabled=true --set externalDatabase.host=db.example.com --set externalDatabase.database=twin \
    --set externalDatabase.username=twin --set externalDatabase.sslmode=require \
    --set minio.enabled=false \
    --set exports.s3.endpoint=http://s3.example.com:9000 --set exports.s3.bucket=dtp-exports \
    --set exports.s3.accessKey=ak --set exports.s3.region=cn-north-1 \
    --set observability.prometheus.enabled=false --set observability.alertmanager.enabled=false --set observability.grafana.enabled=false \
    --set api.hpa.enabled=false --set api.replicaCount=1 --set api.pdb.enabled=false \
    --set web.replicaCount=1 --set web.pdb.enabled=false \
    --set secrets.existingSecret=dtp-prod-secrets --set ingress.enabled=true \
    > "$ART_DIR/rendered-external.yaml" 2> "$ART_DIR/template-external.log" || fail=1
  local tpl_result="PASS"; [ "$fail" -eq 0 ] || tpl_result="FAIL"

  # kubeconform: offline-first schema mirrors (jsDelivr → ghproxy → upstream).
  local kc_result="SKIPPED (kubeconform not installed)"
  local schema_mirror='https://fastly.jsdelivr.net/gh/yannh/kubernetes-json-schema@master/{{.NormalizedKubernetesVersion}}-standalone-strict/{{.ResourceKind}}{{.KindSuffix}}.json'
  local schema_gh='https://ghproxy.net/https://raw.githubusercontent.com/yannh/kubernetes-json-schema/master/{{.NormalizedKubernetesVersion}}-standalone-strict/{{.ResourceKind}}{{.KindSuffix}}.json'
  local schema_raw='https://raw.githubusercontent.com/yannh/kubernetes-json-schema/master/{{.NormalizedKubernetesVersion}}-standalone-strict/{{.ResourceKind}}{{.KindSuffix}}.json'
  local KUBECONFORM_SCHEMA="${KUBECONFORM_SCHEMA:-$schema_mirror}"
  if have kubeconform; then
    kc_result="PASS"
    for s in default local prod external; do
      if ! kubeconform -strict -summary -kubernetes-version "${K8S_VERSION:-1.30.0}" \
          -schema-location "$KUBECONFORM_SCHEMA" -schema-location "$schema_gh" -schema-location "$schema_raw" \
          "$ART_DIR/rendered-$s.yaml" > "$ART_DIR/kubeconform-$s.log" 2>&1; then kc_result="FAIL"; fail=1; fi
    done
  fi

  local check_result="SKIPPED (PyYAML unavailable)"
  if pick_python; then
    if "$PYTHON" "$ROOT/scripts/k8s_render_check.py" \
        --default "$ART_DIR/rendered-default.yaml" --local "$ART_DIR/rendered-local.yaml" \
        --prod "$ART_DIR/rendered-prod.yaml" --external "$ART_DIR/rendered-external.yaml" \
        > "$ART_DIR/render-check.log" 2>&1; then check_result="PASS"; else check_result="FAIL"; fail=1; fi
  fi

  local compose_result="SKIPPED (docker compose not available)"
  if docker compose version >/dev/null 2>&1; then
    if docker compose -f "$ROOT/deploy/docker-compose.yml" config -q > "$ART_DIR/compose-config.log" 2>&1; then compose_result="PASS (compose still valid)"; else compose_result="FAIL"; fail=1; fi
  fi

  local overall="PASS"; [ "$fail" -eq 0 ] || overall="FAIL"
  {
    echo "# P65.0 Kubernetes 部署演练报告（render 模式）"
    echo
    echo "- 生成时间（UTC）：$(date -u +%Y-%m-%dT%H:%M:%SZ)"
    echo "- 图表：\`deploy/helm/digital-twin-platform\`（chart 0.65.0 / appVersion P65.0）"
    echo "- 工具：helm ${helm_version} · kubectl client: ${kubectl_version} · kubeconform: ${kc_version} · ${py_version}"
    echo "- 结论：**${overall}**（helm lint / 模板渲染 / 结构校验 / kubeconform / compose config）"
    echo
    echo "| 检查 | 结果 | 产物 |"
    echo "|---|---|---|"
    echo "| helm lint（default / local / prod） | ${lint_result} | \`artifacts/k8s/lint-*.log\` |"
    echo "| helm template（4 场景） | ${tpl_result} | \`artifacts/k8s/rendered-*.yaml\` |"
    echo "| kubeconform strict（K8s ${K8S_VERSION:-1.30.0} schema） | ${kc_result} | \`artifacts/k8s/kubeconform-*.log\` |"
    echo "| 结构/契约校验（scripts/k8s_render_check.py） | ${check_result} | \`artifacts/k8s/render-check.log\` |"
    echo "| docker compose config（compose 仍可用） | ${compose_result} | \`artifacts/k8s/compose-config.log\` |"
    echo
    echo "## 渲染场景与资源"
    echo
    echo "| 场景 | values | 资源数 | kind 统计 |"
    echo "|---|---|---|---|"
    echo "| default | values.yaml（全栈 + HPA 2–6 + PDB + migration Job + MinIO S3） | $(grep -c '^kind:' "$ART_DIR/rendered-default.yaml" 2>/dev/null || echo '?') | $(grep '^kind:' "$ART_DIR/rendered-default.yaml" 2>/dev/null | sort | uniq -c | awk '{printf "%s×%s ",$3,$1}') |"
    echo "| local | values-local.yaml（单副本、无 HPA/PDB、PVC、fullnameOverride=dtp） | $(grep -c '^kind:' "$ART_DIR/rendered-local.yaml" 2>/dev/null || echo '?') | $(grep '^kind:' "$ART_DIR/rendered-local.yaml" 2>/dev/null | sort | uniq -c | awk '{printf "%s×%s ",$3,$1}') |"
    echo "| prod | values-prod.yaml（3 副本起、HPA 3–10、Ingress+TLS、existingSecret） | $(grep -c '^kind:' "$ART_DIR/rendered-prod.yaml" 2>/dev/null || echo '?') | $(grep '^kind:' "$ART_DIR/rendered-prod.yaml" 2>/dev/null | sort | uniq -c | awk '{printf "%s×%s ",$3,$1}') |"
    echo "| external | 外部 PostgreSQL + 外部 S3 + 关闭 observability + Ingress + existingSecret | $(grep -c '^kind:' "$ART_DIR/rendered-external.yaml" 2>/dev/null || echo '?') | $(grep '^kind:' "$ART_DIR/rendered-external.yaml" 2>/dev/null | sort | uniq -c | awk '{printf "%s×%s ",$3,$1}') |"
    echo
    echo "## 结构校验覆盖（scripts/k8s_render_check.py）"
    echo
    echo "- 资源：API Deployment（envFrom config+secret、S3 secretKeyRef、/app/data + /tmp、3 个探针 /api/health、资源 requests/limits）、Web Deployment（nginx ConfigMap 挂载、/healthz 探针、/api /ws /hls /recordings 代理）、"
    echo "  PostgreSQL StatefulSet（pg_isready、POSTGRES_PASSWORD Secret、volumeClaimTemplates）、MinIO Deployment+PVC+Service、Prometheus ConfigMap（scrape api、alerting→alertmanager、alerts.yml 规则）+ Deployment + Service、"
    echo "  Alertmanager ConfigMap（webhook → api /api/alerts/alertmanager、Bearer token 与 Secret 一致、send_resolved）+ Service、Grafana provisioning/dashboard ConfigMap + Service、"
    echo "  HPA autoscaling/v2（target、min/max、CPU target）、PDB（api/web minAvailable）、Ingress（host/TLS/backend/annotations）、migration Job（helm hook post-install,post-upgrade、args=[migrate]、envFrom、OnFailure、delete-policy）、helm test Pod、labels。"
    echo "- 场景语义：default（HPA 时省略 replicas、2 副本 web、MinIO S3 env、Secret 8 keys + DATABASE_URL 指向 postgres 服务）；local（1 副本、无 HPA/PDB、5 个 PVC、api data 挂 PVC）；"
    echo "  prod（existingSecret 不渲染 Secret、HPA 3–10、PDB 2、Ingress+TLS、storageClass fast-ssd、api PVC 关闭）；external（无 postgres/minio/observability/Secret/HPA/PDB，S3 外部 endpoint + S3_SECRET_KEY、Ingress 默认 host）。"
    echo
    echo "## 集群实机演练"
    echo
    echo "**未在本次环境执行**：当前工作站没有可用的 Kubernetes 集群（仅有 kubectl client；无 kind/minikube/k3d，且无 kubeconfig 上下文）。"
    echo "因此 \`deploy/status/smoke/rollback/uninstall\` 模式未运行；已提供可直接执行的脚本，在任何 K8s 1.25+ 集群上执行："
    echo
    echo '```bash'
    echo '# 本地 kind/k3d/minikube（先构建本地镜像并加载到集群）'
    echo 'docker build -t digital-twin-platform/api:local services/api'
    echo 'docker build -t digital-twin-platform/web:local -f deploy/Dockerfile.web .'
    echo "bash scripts/k8s_drill.sh deploy --values deploy/helm/digital-twin-platform/values-local.yaml"
    echo 'bash scripts/k8s_drill.sh status'
    echo 'RUN_SMOKE=1 bash scripts/k8s_drill.sh smoke'
    echo 'REVISION=1 bash scripts/k8s_drill.sh rollback && bash scripts/k8s_drill.sh status'
    echo 'bash scripts/k8s_drill.sh uninstall'
    echo '# 生产示例（替换 values-prod.yaml 的镜像仓库/域名/Secret/storageClass 后）'
    echo 'bash scripts/k8s_drill.sh deploy --values deploy/helm/digital-twin-platform/values-prod.yaml'
    echo '```'
    echo
    echo "部署演练步骤（在集群上执行时）：1) \`helm upgrade --install … --wait\`；2) 等待 migration Job 成功（\`kubectl -n dtp get job -l app.kubernetes.io/component=migrate\`）；"
    echo "3) 等待 api/web Deployment available 且 HPA/PDB/Ingress 就绪；4) \`kubectl -n dtp port-forward svc/dtp-web 8081:80\` 验证 Web + \`/healthz\`；"
    echo "5) API \`/api/health\`、登录 admin/Admin@123456、\`RUN_SMOKE=1\` 运行 263 项 smoke；6) \`helm history\` / \`helm rollback\` 回滚演练；7) \`helm uninstall\`（PVC 保留）。"
    echo
    echo "## 产物与日志"
    echo
    echo "- \`artifacts/k8s/rendered-{default,local,prod,external}.yaml\`、\`lint-*.log\`、\`kubeconform-*.log\`、\`render-check.log\`、\`compose-config.log\`。"
    echo "- 复现：\`bash scripts/k8s_drill.sh render\`（需要 helm；kubeconform 与 PyYAML 可选，缺失时该项记为 SKIPPED）。"
    echo "- CI：\`.github/workflows/ci.yml\` 的 \`helm\` job 安装 Helm 3.16.4 / kubeconform 0.6.7 / PyYAML 后执行同一脚本。"
  } > "$REPORT"

  echo "== k8s drill (render): ${overall}"
  echo "   helm lint: ${lint_result} | template: ${tpl_result} | kubeconform: ${kc_result} | structure: ${check_result} | compose: ${compose_result}"
  echo "   report: ${REPORT}"
  echo "   rendered: ${ART_DIR}/rendered-*.yaml"
  if [ "$fail" -ne 0 ]; then
    echo "--- lint-default.log"; tail -5 "$ART_DIR/lint-default.log" 2>/dev/null
    echo "--- render-check.log"; tail -20 "$ART_DIR/render-check.log" 2>/dev/null
    echo "--- kubeconform"; for s in default local prod external; do tail -2 "$ART_DIR/kubeconform-$s.log" 2>/dev/null; done
    exit 1
  fi
  if [ "$kc_result" != "PASS" ]; then
    echo "   note: install kubeconform (v0.6.7) to enable strict schema validation; CI does this."
  fi
  if [ "$check_result" != "PASS" ]; then
    echo "   note: install PyYAML (python3 -m pip install pyyaml) to enable structural checks; CI does this."
  fi
  return 0
}

# ---------------------------------------------------------------------------
require_cluster() {
  if ! have kubectl || ! have helm; then echo "k8s_drill: kubectl & helm are required for '$MODE'" >&2; exit 3; fi
  if ! kubectl version --request-timeout=8s >/dev/null 2>&1; then
    echo "k8s_drill: no reachable Kubernetes cluster (kubectl context/kubeconfig missing)." >&2
    echo "  This environment can validate manifests with: bash scripts/k8s_drill.sh render" >&2
    exit 3
  fi
}
deploy_mode() {
  require_cluster
  log "helm upgrade --install $RELEASE ($CHART) -n $NAMESPACE -f $VALUES_FILE --wait --timeout $TIMEOUT"
  helm upgrade --install "$RELEASE" "$CHART" -n "$NAMESPACE" --create-namespace -f "$VALUES_FILE" --wait --timeout "$TIMEOUT" || return 1
  kubectl -n "$NAMESPACE" wait --for=condition=available deployment -l "app.kubernetes.io/instance=$RELEASE" --timeout=300s || true
  kubectl -n "$NAMESPACE" get jobs,pods,svc,hpa,pdb,ingress -l "app.kubernetes.io/instance=$RELEASE" -o wide || kubectl -n "$NAMESPACE" get all,hpa,pdb,ingress -o wide
}
status_mode() {
  require_cluster
  helm status "$RELEASE" -n "$NAMESPACE" || true
  helm history "$RELEASE" -n "$NAMESPACE" || true
  kubectl -n "$NAMESPACE" get deployment,statefulset,pods,svc,hpa,pdb,ingress,jobs -l "app.kubernetes.io/instance=$RELEASE" -o wide || true
}
smoke_mode() {
  require_cluster
  local pf_web pf_api
  kubectl -n "$NAMESPACE" port-forward "svc/$RELEASE-web" "$WEB_PORT:80" > "$ART_DIR/port-forward-web.log" 2>&1 & pf_web=$!
  kubectl -n "$NAMESPACE" port-forward "svc/$RELEASE-api" "$API_PORT:8080" > "$ART_DIR/port-forward-api.log" 2>&1 & pf_api=$!
  trap 'kill "$pf_web" "$pf_api" 2>/dev/null || true' RETURN
  local i ok_web=0 ok_api=0
  for i in $(seq 1 30); do
    curl -fsS --max-time 2 "http://127.0.0.1:$WEB_PORT/healthz" >/dev/null 2>&1 && ok_web=1
    curl -fsS --max-time 2 "http://127.0.0.1:$API_PORT/api/health" >/dev/null 2>&1 && ok_api=1
    [ "$ok_web" -eq 1 ] && [ "$ok_api" -eq 1 ] && break
    sleep 1
  done
  if [ "$ok_web" -ne 1 ] || [ "$ok_api" -ne 1 ]; then echo "k8s_drill smoke: health check failed (web=$ok_web api=$ok_api)" >&2; return 1; fi
  echo "web healthz: OK (http://127.0.0.1:$WEB_PORT)"
  echo "api health: OK (http://127.0.0.1:$API_PORT)"
  local token
  token="$(curl -fsS --max-time 10 -X POST "http://127.0.0.1:$API_PORT/api/auth/login" -H 'Content-Type: application/json' \
      -d '{"username":"admin","password":"Admin@123456"}' | "$PYTHON" -c 'import json,sys; print(json.load(sys.stdin).get("token",""))' 2>/dev/null || true)"
  if [ -n "$token" ]; then echo "admin login: OK"; else echo "admin login: FAILED (default demo password may differ in production values)" >&2; fi
  if [ "${RUN_SMOKE:-0}" = "1" ]; then
    log "running scripts/smoke.sh against port-forwarded API…"
    API_BASE="http://127.0.0.1:$API_PORT" bash "$ROOT/scripts/smoke.sh" || return 1
  fi
}
rollback_mode() {
  require_cluster
  if [ -n "${REVISION:-}" ]; then helm rollback "$RELEASE" "$REVISION" -n "$NAMESPACE" --wait --timeout "$TIMEOUT"; else helm rollback "$RELEASE" -n "$NAMESPACE" --wait --timeout "$TIMEOUT"; fi
  kubectl -n "$NAMESPACE" rollout status deployment -l "app.kubernetes.io/instance=$RELEASE" --timeout=300s || true
}
uninstall_mode() {
  require_cluster
  helm uninstall "$RELEASE" -n "$NAMESPACE"
  echo "note: PVCs created by StatefulSets/Deployments are retained; delete them manually if desired."
}

case "$MODE" in
  render) render_mode ;;
  deploy) deploy_mode ;;
  status) status_mode ;;
  smoke) pick_python || PYTHON=python3; smoke_mode ;;
  rollback) rollback_mode ;;
  uninstall) uninstall_mode ;;
  all) pick_python || PYTHON=python3; deploy_mode && status_mode && smoke_mode && { [ "${DRILL_ROLLBACK:-0}" = "1" ] && rollback_mode && status_mode || true; } ;;
  *) echo "k8s_drill: unknown mode $MODE (use render|deploy|status|smoke|rollback|uninstall|all)" >&2; exit 2 ;;
esac
