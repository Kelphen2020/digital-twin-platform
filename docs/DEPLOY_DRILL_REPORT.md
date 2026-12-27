# P65.0 Kubernetes 部署演练报告（render 模式）

- 生成时间（UTC）：2026-12-27T19:25:34Z
- 图表：`deploy/helm/digital-twin-platform`（chart 0.65.0 / appVersion P65.0）
- 工具：helm v3.16.4+g7877b45 · kubectl client: Client Version: v1.36.1 · kubeconform: v0.6.7 · Python 3.14.2 + PyYAML 6.0.5
- 结论：**PASS**（helm lint / 模板渲染 / 结构校验 / kubeconform / compose config）

| 检查 | 结果 | 产物 |
|---|---|---|
| helm lint（default / local / prod） | PASS | `artifacts/k8s/lint-*.log` |
| helm template（4 场景） | PASS | `artifacts/k8s/rendered-*.yaml` |
| kubeconform strict（K8s 1.30.0 schema） | PASS | `artifacts/k8s/kubeconform-*.log` |
| 结构/契约校验（scripts/k8s_render_check.py） | PASS | `artifacts/k8s/render-check.log` |
| docker compose config（compose 仍可用） | PASS (compose still valid) | `artifacts/k8s/compose-config.log` |

## 渲染场景与资源

| 场景 | values | 资源数 | kind 统计 |
|---|---|---|---|
| default | values.yaml（全栈 + HPA 2–6 + PDB + migration Job + MinIO S3） | 28 | ConfigMap×6 Deployment×6 HorizontalPodAutoscaler×1 Job×1 PersistentVolumeClaim×1 Pod×1 PodDisruptionBudget×2 Secret×1 Service×7 ServiceAccount×1 StatefulSet×1  |
| local | values-local.yaml（单副本、无 HPA/PDB、PVC、fullnameOverride=dtp） | 29 | ConfigMap×6 Deployment×6 Job×1 PersistentVolumeClaim×5 Pod×1 Secret×1 Service×7 ServiceAccount×1 StatefulSet×1  |
| prod | values-prod.yaml（3 副本起、HPA 3–10、Ingress+TLS、existingSecret） | 31 | ConfigMap×6 Deployment×6 HorizontalPodAutoscaler×1 Ingress×1 Job×1 PersistentVolumeClaim×4 Pod×1 PodDisruptionBudget×2 Service×7 ServiceAccount×1 StatefulSet×1  |
| external | 外部 PostgreSQL + 外部 S3 + 关闭 observability + Ingress + existingSecret | 10 | ConfigMap×2 Deployment×2 Ingress×1 Job×1 Pod×1 Service×2 ServiceAccount×1  |

## 结构校验覆盖（scripts/k8s_render_check.py）

- 资源：API Deployment（envFrom config+secret、S3 secretKeyRef、/app/data + /tmp、3 个探针 /api/health、资源 requests/limits）、Web Deployment（nginx ConfigMap 挂载、/healthz 探针、/api /ws /hls /recordings 代理）、
  PostgreSQL StatefulSet（pg_isready、POSTGRES_PASSWORD Secret、volumeClaimTemplates）、MinIO Deployment+PVC+Service、Prometheus ConfigMap（scrape api、alerting→alertmanager、alerts.yml 规则）+ Deployment + Service、
  Alertmanager ConfigMap（webhook → api /api/alerts/alertmanager、Bearer token 与 Secret 一致、send_resolved）+ Service、Grafana provisioning/dashboard ConfigMap + Service、
  HPA autoscaling/v2（target、min/max、CPU target）、PDB（api/web minAvailable）、Ingress（host/TLS/backend/annotations）、migration Job（helm hook post-install,post-upgrade、args=[migrate]、envFrom、OnFailure、delete-policy）、helm test Pod、labels。
- 场景语义：default（HPA 时省略 replicas、2 副本 web、MinIO S3 env、Secret 8 keys + DATABASE_URL 指向 postgres 服务）；local（1 副本、无 HPA/PDB、5 个 PVC、api data 挂 PVC）；
  prod（existingSecret 不渲染 Secret、HPA 3–10、PDB 2、Ingress+TLS、storageClass fast-ssd、api PVC 关闭）；external（无 postgres/minio/observability/Secret/HPA/PDB，S3 外部 endpoint + S3_SECRET_KEY、Ingress 默认 host）。

## 集群实机演练

**未在本次环境执行**：当前工作站没有可用的 Kubernetes 集群（仅有 kubectl client；无 kind/minikube/k3d，且无 kubeconfig 上下文）。
因此 `deploy/status/smoke/rollback/uninstall` 模式未运行；已提供可直接执行的脚本，在任何 K8s 1.25+ 集群上执行：

```bash
# 本地 kind/k3d/minikube（先构建本地镜像并加载到集群）
docker build -t digital-twin-platform/api:local services/api
docker build -t digital-twin-platform/web:local -f deploy/Dockerfile.web .
bash scripts/k8s_drill.sh deploy --values deploy/helm/digital-twin-platform/values-local.yaml
bash scripts/k8s_drill.sh status
RUN_SMOKE=1 bash scripts/k8s_drill.sh smoke
REVISION=1 bash scripts/k8s_drill.sh rollback && bash scripts/k8s_drill.sh status
bash scripts/k8s_drill.sh uninstall
# 生产示例（替换 values-prod.yaml 的镜像仓库/域名/Secret/storageClass 后）
bash scripts/k8s_drill.sh deploy --values deploy/helm/digital-twin-platform/values-prod.yaml
```

部署演练步骤（在集群上执行时）：1) `helm upgrade --install … --wait`；2) 等待 migration Job 成功（`kubectl -n dtp get job -l app.kubernetes.io/component=migrate`）；
3) 等待 api/web Deployment available 且 HPA/PDB/Ingress 就绪；4) `kubectl -n dtp port-forward svc/dtp-web 8081:80` 验证 Web + `/healthz`；
5) API `/api/health`、登录 admin/Admin@123456、`RUN_SMOKE=1` 运行 263 项 smoke；6) `helm history` / `helm rollback` 回滚演练；7) `helm uninstall`（PVC 保留）。

## 产物与日志

- `artifacts/k8s/rendered-{default,local,prod,external}.yaml`、`lint-*.log`、`kubeconform-*.log`、`render-check.log`、`compose-config.log`。
- 复现：`bash scripts/k8s_drill.sh render`（需要 helm；kubeconform 与 PyYAML 可选，缺失时该项记为 SKIPPED）。
- CI：`.github/workflows/ci.yml` 的 `helm` job 安装 Helm 3.16.4 / kubeconform 0.6.7 / PyYAML 后执行同一脚本。
