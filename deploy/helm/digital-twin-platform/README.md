# digital-twin-platform Helm chart (P65.0)

Deploys the Digital Twin Security Platform: **api** (HPA 2–6 + PDB), **web/nginx** (PDB), **PostgreSQL/PostGIS** StatefulSet,
**MinIO**, **Prometheus**, **Alertmanager**, **Grafana**, optional **Ingress**, a **migration Job** (`api migrate`), and a helm test Pod.

```bash
# Validate without a cluster (helm + optional kubeconform/PyYAML)
bash scripts/k8s_drill.sh render

# Local single-node cluster (kind/k3d/minikube): build images first with :local tags
helm upgrade --install dtp . -n dtp --create-namespace -f values-local.yaml --wait
kubectl -n dtp port-forward svc/dtp-web 8081:80   # http://127.0.0.1:8081 (admin / Admin@123456)

# Production example (edit images/host/TLS/storageClass and use your own Secret)
helm upgrade --install dtp . -n dtp --create-namespace -f values-prod.yaml --wait
```

- `values.yaml` — full stack defaults (HPA 2–6, PDBs, MinIO S3 export, migration Job).
- `values-local.yaml` — 1 replica, no HPA/PDB, PVCs, `fullnameOverride: dtp`, local images.
- `values-prod.yaml` — 3+ replicas, HPA 3–10, PDB minAvailable=2, Ingress+TLS, `secrets.existingSecret`, `fast-ssd` storage class.
- With `secrets.existingSecret` the Secret must contain: `JWT_SECRET`, `INGEST_TOKEN`, `ALERT_WEBHOOK_TOKEN`, `DATABASE_URL`,
  `POSTGRES_PASSWORD`, `MINIO_ROOT_PASSWORD`, `GRAFANA_ADMIN_PASSWORD`, `S3_SECRET_KEY`; also set
  `observability.alertmanager.webhookToken` to the same value as `ALERT_WEBHOOK_TOKEN`.
- External DB/S3: `postgres.enabled=false` + `externalDatabase.enabled=true`, `minio.enabled=false` + `exports.s3.*`.
- Full runbook, design notes, drill results and limitations: [`docs/DEPLOY_K8S.md`](../../../docs/DEPLOY_K8S.md) and
  [`docs/DEPLOY_DRILL_REPORT.md`](../../../docs/DEPLOY_DRILL_REPORT.md).
