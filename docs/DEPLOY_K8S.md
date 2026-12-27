# P65.0 Kubernetes / Helm 部署（Helm chart · 探针 · HPA · PDB · 迁移 Job · 演练脚本）

> 路线图 P65。交付：`deploy/helm/digital-twin-platform`（api/web-nginx/postgres/minio/prometheus/alertmanager/grafana +
> Ingress + HPA + PDB + 迁移 Job + helm test）、`values.yaml` / `values-local.yaml` / `values-prod.yaml`、`scripts/k8s_drill.sh`、
> `scripts/k8s_render_check.py`、`docs/DEPLOY_DRILL_REPORT.md`、`api migrate` 子命令、CI `helm` job；本地 compose 仍可用（并修复了重复 minio 键）。

## 1. 交付物一览

| 文件 | 说明 |
|---|---|
| `deploy/helm/digital-twin-platform/Chart.yaml` | chart 0.65.0 / appVersion P65.0；kubeVersion ≥1.25 |
| `deploy/helm/digital-twin-platform/values.yaml` | 默认全栈值：API HPA 2–6 + PDB、web 2 副本 + PDB、PostgreSQL/PostGIS StatefulSet、MinIO、Prometheus/Alertmanager/Grafana、迁移 Job、MinIO S3 导出、安全默认（runAsNonRoot 等） |
| `values-local.yaml` | 单节点本地集群（kind/k3d/minikube）：1 副本、无 HPA/PDB、PVC 持久化、`fullnameOverride: dtp`、本地镜像 tag `local` |
| `values-prod.yaml` | 生产示例：3 副本起、HPA 3–10、PDB minAvailable=2、Ingress+TLS、`existingSecret`、外部镜像仓库、storageClass `fast-ssd`、Prometheus 15d |
| `templates/`（34 文件） | 所有工作负载/配置模板 + `NOTES.txt` + `tests/test-connection.yaml` + `_helpers.tpl` |
| `files/alerts.yml`、`files/grafana-dashboard.json` | 从 `deploy/observability/` 复制进 chart（`helm template` 只读取 chart 目录内文件）；`prometheus.yml`/`alertmanager.yml` 由模板生成并指向 chart 内 Service DNS |
| `scripts/k8s_drill.sh` | `render`（无集群校验）/`deploy`/`status`/`smoke`/`rollback`/`uninstall`/`all` 演练脚本 |
| `scripts/k8s_render_check.py` | 渲染后结构/契约校验（4 场景，130+ 断言；依赖 PyYAML） |
| `docs/DEPLOY_DRILL_REPORT.md` | 本次环境实际运行的 render 演练报告（工具版本、结果、资源统计、未执行的集群演练说明） |
| `services/api/cmd/server/main.go` | 新增 `api migrate` 子命令（打开存储 → 在 advisory lock 下应用迁移 → 退出） |
| `.github/workflows/ci.yml` `helm` job | Helm 3.16.4 + kubeconform 0.6.7 + PyYAML → `bash scripts/k8s_drill.sh render`，上传 rendered manifests/report |
| `Makefile` | `k8s-render` / `k8s-deploy` / `k8s-status` / `k8s-smoke` / `k8s-rollback` / `k8s-down` |
| `deploy/docker-compose.yml` | 修复重复 `minio`（与重复 `minio-data`）键，`docker compose config -q`（默认与 `--profile full`）通过，compose 仍可用 |

## 2. Chart 组件与关键设计

| 组件 | 类型 | 探针 | 说明 |
|---|---|---|---|
| **api** | Deployment + Service(ClusterIP :8080) + HPA(v2) + PDB | startup/liveness/readiness `GET /api/health`（http 端口）；startup failureThreshold 60×2s | 2 副本起（HPA 时省略 `spec.replicas`），滚动更新 maxUnavailable=0/maxSurge=1；`envFrom` ConfigMap（端口/AUTH_MODE/BUS_DRIVER/日志/审计留存/推理 URL/EXPORT_S3_*）+ Secret（JWT_SECRET/INGEST_TOKEN/ALERT_WEBHOOK_TOKEN/DATABASE_URL/POSTGRES_PASSWORD/MINIO_ROOT_PASSWORD/GRAFANA_ADMIN_PASSWORD/S3_SECRET_KEY）；`EXPORT_S3_SECRET_KEY` 用 secretKeyRef（MinIO→`MINIO_ROOT_PASSWORD`，外部 S3→`S3_SECRET_KEY`）；挂 `/app/data`（默认 emptyDir；`api.persistence.enabled=true` → PVC）与 `/tmp`；`securityContext`：runAsNonRoot/uid 10001/fsGroup 10001/只读 rootfs 关闭/drop ALL；资源 requests 200m/256Mi、limits 1CPU/1Gi；terminationGracePeriodSeconds 30；annotations 带 config/secret checksum（滚动）。 |
| **web / nginx** | Deployment + Service(:80) + PDB | readiness/liveness `GET /healthz`（nginx `location = /healthz`） | 镜像 `deploy/Dockerfile.web`（构建 SPA + nginx）；chart 用 ConfigMap 覆盖 `/etc/nginx/conf.d/default.conf`，把 `/api/`、`/ws`（Upgrade）、`/hls/`、`/recordings/` 反代到 `<fullname>-api:8080`；`/` SPA fallback；gzip、`client_max_body_size 10m`；tmp emptyDir。 |
| **postgres** | StatefulSet(1) + Service(:5432) + `volumeClaimTemplates` | readiness/liveness `pg_isready -U twin -d twin` | 镜像 `postgis/postgis:16-3.4`（可配）；`POSTGRES_PASSWORD` 来自 Secret；`PGDATA=/var/lib/postgresql/data/pgdata`；默认 10Gi PVC（`storageClass` 可配）；`postgres.enabled=false` + `externalDatabase.enabled=true` 用外部库（`DATABASE_URL` 由 Secret 提供）。 |
| **minio** | Deployment(Recreate) + PVC + Service(:9000/:9001) | HTTP `GET /minio/health/live` | 默认启用，用于导出产物共享（`EXPORT_S3_ENDPOINT=http://<fullname>-minio:9000`、bucket `dtp-exports`、path-style）；`minio.enabled=false` 时用 `exports.s3.*` 外部 S3（endpoint/bucket/accessKey/region）。 |
| **prometheus** | ConfigMap + Deployment + Service(:9090) [+ PVC] | `/-/ready`、`/-/healthy` | scrape `<fullname>-api:8080/metrics`；`rule_files: /etc/prometheus/alerts.yml`（`files/alerts.yml` 全量告警规则）；`alerting.alertmanagers: ["<fullname>-alertmanager:9093"]`；retention 7d；`--web.enable-lifecycle`。 |
| **alertmanager** | ConfigMap + Deployment + Service(:9093) [+ PVC] | `/-/ready`、`/-/healthy` | route receiver `dtp-webhook`（group_by alertname/instance, group_wait 10s, group_interval 1m, repeat 4h）；webhook `http://<fullname>-api:8080/api/alerts/alertmanager` + `send_resolved: true` + `Authorization: Bearer <token>`；token 取 `observability.alertmanager.webhookToken`，缺省用 `secrets.alertWebhookToken`（必须与 API 的 `ALERT_WEBHOOK_TOKEN` 一致；用 `existingSecret` 时需显式设置 `webhookToken`，NOTES 会告警）。 |
| **grafana** | ConfigMap(provisioning+dashboard) + Deployment + Service(:3000) [+ PVC] | `/api/health` | datasource 指向 `<fullname>-prometheus:9090`；dashboard provider 指向 `/var/lib/grafana/dashboards/dtp-overview.json`（`files/grafana-dashboard.json`）；`GF_SECURITY_ADMIN_PASSWORD` 来自 Secret；`GF_USERS_ALLOW_SIGN_UP=false`。 |
| **Ingress** | networking.k8s.io/v1 | — | 默认关闭；启用后 host/path → `<fullname>-web:80`，支持 className、annotations、TLS；web nginx 再反代 API/WS/HLS。 |
| **迁移 Job** | batch/v1 Job（helm hook） | — | 见 §3。 |
| **helm test** | Pod `busybox` | — | `helm test` 时 `wget /healthz`（web）与 `/api/health`（api）。 |
| **ServiceAccount** | 可选创建（默认 `automountServiceAccountToken: false`） | — | 所有 Pod 共用。 |
| **Secret** | 默认由 chart 创建（`<fullname>-secrets`，8 个 key + DATABASE_URL） | — | **生产请用 `secrets.existingSecret`**（由 SealedSecrets/Vault/ESO 管理）；required keys 见 values.yaml 注释；`values-prod.yaml` 已设 `existingSecret: digital-twin-platform-secrets`。 |
| **labels/annotations** | 所有资源带 `app.kubernetes.io/{name,instance,component,version,managed-by}` + `helm.sh/chart` | — | 选择器使用 name/instance/component；资源名 `<fullname>-<component>` 或 `<fullname>-<component>-<sub>`。 |

通用约定：`fullnameOverride` 可固定资源前缀；`nodeSelector`/`tolerations`/`affinity`/`imagePullSecrets`/`podAnnotations` 可按组件配置；所有 Deployment/StatefulSet 带 requests/limits。

## 3. 数据库迁移 Job 与 `api migrate`

- `services/api/cmd/server/main.go`：`api migrate` 子命令 → 读 `DATABASE_URL` → `openStore`（`store.NewPostgres` 在**PostgreSQL advisory lock** 下应用 `migrations/*.sql`）→ 日志 `api migrate: PostgreSQL migrations applied` → 退出 0；
  `DATABASE_URL` 为空（内存模式）→ 打印无需迁移并退出 0。API 镜像 `ENTRYPOINT ["/app/api"]`，Job 用 `args: ["migrate"]` 即可复用同一镜像。
- Chart Job：`<fullname>-migrate-<Release.Revision>`，annotations `helm.sh/hook: post-install,post-upgrade`、`hook-weight: 0`、`hook-delete-policy: before-hook-creation,hook-succeeded`；`backoffLimit: 6`、`activeDeadlineSeconds: 600`、`ttlSecondsAfterFinished: 600`；`restartPolicy: OnFailure`；同一 api ConfigMap + Secret `envFrom`；`securityContext` 同 API；仅挂 `/tmp`。
- 为什么是 `post-install,post-upgrade`：bundled PostgreSQL 是普通资源，`pre-install` 时尚未创建；post hook 时数据库已创建，Job 自身用 `backoffLimit` 重试直到 DB 可达。
  **API 进程启动时也会自动迁移**（P39：advisory lock 串行化，幂等）→ 即使 Job 与 API 并发或 API 先启动，也不会重复/冲突；Job 提供显式、可审计的迁移步骤与日志（`kubectl logs job/<fullname>-migrate-<rev>`）。
- 回滚：Helm `rollback` 回退应用镜像/配置，**不回退数据库迁移**（前向兼容迁移）；破坏性变更需用 `scripts/backup.sh` 的备份恢复。`values.local`/CI 下已验证：真实 PostgreSQL 16 + PostGIS 上 `api migrate` 两次（幂等）→ 已有 `oauth_clients`/`screen_traces`/`report_runs`/`integration_adapters`/`audit_log` 等表。
- Job 可关闭：`migrations.enabled=false`（API 启动自动迁移仍生效）。

## 4. 快速开始

### 4.1 本地单节点（kind / k3d / minikube，或任意测试集群）

```bash
# 1) 构建镜像（chart 默认本地 tag: local；如用 kind，需 kind load docker-image）
docker build -t digital-twin-platform/api:local services/api
docker build -t digital-twin-platform/web:local -f deploy/Dockerfile.web .

# 2) 安装（单副本、无 HPA/PDB、PVC、全栈观测）
helm upgrade --install dtp deploy/helm/digital-twin-platform \
  -n dtp --create-namespace -f deploy/helm/digital-twin-platform/values-local.yaml --wait --timeout 10m

# 3) 访问
kubectl -n dtp get pods,svc,hpa,pdb,jobs
kubectl -n dtp port-forward svc/dtp-web 8081:80         # http://127.0.0.1:8081  管理员 admin / Admin@123456（演示口令，生产须改）
kubectl -n dtp port-forward svc/dtp-api 18080:8080       # curl http://127.0.0.1:18080/api/health
kubectl -n dtp logs job/dtp-migrate-1
helm test dtp -n dtp

# 4) 也可直接用演练脚本（自动构建? 否，需先构建镜像）：
make k8s-deploy K8S_VALUES=deploy/helm/digital-twin-platform/values-local.yaml
make k8s-status
RUN_SMOKE=1 make k8s-smoke     # 端口转发 + 健康检查 + 登录 + 263 项 smoke
make k8s-rollback              # helm rollback 到上一版本（REVISION=n 指定）
make k8s-down                  # helm uninstall（PVC 保留）
```

### 4.2 生产（示例，需按环境调整）

1. 准备 Secret（或使用你的 External Secrets 机制），至少包含：
   `JWT_SECRET`、`INGEST_TOKEN`、`ALERT_WEBHOOK_TOKEN`、`DATABASE_URL`、`POSTGRES_PASSWORD`、`MINIO_ROOT_PASSWORD`、`GRAFANA_ADMIN_PASSWORD`、`S3_SECRET_KEY`。
   `DATABASE_URL` 形如 `postgres://user:pass@db-host:5432/twin?sslmode=require`。
2. 编辑 `values-prod.yaml`：镜像仓库/tag、hosts/TLS、storageClass、`observability.alertmanager.webhookToken`（= Secret 中 `ALERT_WEBHOOK_TOKEN`）、
   副本/HPA/PDB、资源；按需把 `postgres.enabled=false` + `externalDatabase.enabled=true`（host/port/database/username/sslmode）、
   `minio.enabled=false` + `exports.s3.*`（endpoint/bucket/accessKey/region）。
3. `helm upgrade --install dtp deploy/helm/digital-twin-platform -n dtp --create-namespace -f deploy/helm/digital-twin-platform/values-prod.yaml --wait --timeout 15m`
4. `kubectl -n dtp get jobs,pods,svc,hpa,pdb,ingress`；`helm history dtp -n dtp`；`kubectl logs job/<fullname>-migrate-<rev>`。
5. 建议在集群外配置备份 CronJob（调用 `scripts/backup.sh` 或 PG 备份方案）、监控/日志采集（Prometheus 已有；`data/logs` 接入 SIEM）、证书管理（cert-manager 已在 `values-prod.yaml` 注解示例）。

## 5. HPA / PDB / 副本语义

- **HPA**（`autoscaling/v2`）：`api.hpa.enabled`（默认 true）→ min 2 / max 6 / CPU 70%；可设 `targetMemoryUtilizationPercentage` 与 `behavior`；
  启用时 api Deployment **不设置 `spec.replicas`**（由 HPA 管理）；需要集群安装 metrics-server（否则 `kubectl get hpa` 显示 unknown）。
- **PDB**（`policy/v1`）：api/web 默认 `minAvailable: 1`；`values-prod` 为 2。单副本本地场景（values-local）**关闭 PDB**，避免节点排空被阻塞。
- **副本与有状态/实时组件**：
  - **导出**：多副本共享依赖外部对象存储——chart 默认启用 MinIO，API 自动配置 `EXPORT_S3_*`；外部 S3 场景用 `exports.s3.*`。
  - **事件总线 / 实时 WebSocket**：当前实现仅 `memory`（进程内）与 `jsonl`（本地文件）两种驱动，无跨 Pod 共享总线；`BUS_DRIVER=jsonl` + 每 Pod 本地 `/app/data` →
    **跨副本实时推送/事件回放不共享**。需要严格跨副本实时一致时：设 `api.hpa.enabled=false`、`api.replicaCount=1` 并启用 `api.persistence.enabled=true`（values-local 即此模式），或后续引入共享总线驱动。
  - **INGEST_FALLBACK_URL**（P44 多副本 ingest 转发）在 chart 中预留 `api.extraEnv` 可注入，但未按 Pod 序号自动生成（Deployment 无法给副本身份）；默认不需要。
  - **录像/HLS/本地导出缓存**：`/app/data` 为 Pod 本地（emptyDir 或单副本 RWO PVC）；多副本下不共享，媒体持久化请使用 `api.persistence.enabled=true` 的单副本或外部存储方案。
  - StatefulSet/单实例组件（PostgreSQL、MinIO、Prometheus、Alertmanager、Grafana）均为 1 副本，无 HA（见 §8）。
- 滚动更新：api `maxUnavailable=0 / maxSurge=1`，web 同；配合 PDB 保证可用性。

## 6. 可观测性闭环（chart 内）

`values.yaml` 默认启用 Prometheus + Alertmanager + Grafana：
- Prometheus 抓取 `<fullname>-api:8080/metrics`（job `digital-twin-api`），加载 `alerts.yml`（ApiDown/NoOnlineCameras/WebSocketDrops/BusLagHigh/NotificationFailures/IngestRateLimited…）；
- `alerting.alertmanagers` → `<fullname>-alertmanager:9093`；Alertmanager route → webhook `http://<fullname>-api:8080/api/alerts/alertmanager`（Bearer = `ALERT_WEBHOOK_TOKEN`）；
- 平台按「设置 → 通知」webhook（feishu 模板/generic）转发，写通知日志与 `alert.webhook` 审计（P64）；
- Grafana datasource 自动指向 `<fullname>-prometheus:9090` 并预置 `dtp-overview.json`（`Digital Twin` 文件夹，默认首页）。
- 访问（端口转发）：`svc/<fullname>-grafana:3000`（admin / `GRAFANA_ADMIN_PASSWORD`）、`svc/<fullname>-prometheus:9090`、`svc/<fullname>-alertmanager:9093`。
- 可关闭任意组件：`observability.prometheus.enabled=false` 等；关闭 Prometheus/Alertmanager 时对应 ConfigMap/Deployment/Service/PVC/告警规则不渲染（external 场景已验证）。

## 7. 部署演练（render 模式）与验证结果

**本机实际执行**（2026-12-28，`docs/DEPLOY_DRILL_REPORT.md`）：

| 项 | 工具 | 结果 |
|---|---|---|
| helm lint | helm v3.16.4 | default / values-local / values-prod 全部 PASS（0 failed；仅提示 icon 推荐） |
| helm template | helm v3.16.4 | 4 场景渲染成功：default **28**、local **29**、prod **31**、external **10** 个资源 |
| kubeconform strict | v0.6.7，K8s 1.30.0 schema（jsDelivr/ghproxy 镜像） | 28/28、29/29、31/31、10/10 **全部 Valid，0 Errors** |
| 结构/契约校验 | `scripts/k8s_render_check.py`（PyYAML 6.0.5） | 4 场景 PASS（探针、envFrom/Secret、S3 映射、HPA/PDB、Ingress、迁移 Job hooks/args、labels、ConfigMap 内容、Alertmanager token 一致性等） |
| compose 仍可用 | docker compose v5.6.1 | `docker compose -f deploy/docker-compose.yml config -q` 与 `--profile full config -q` PASS（修复了重复 `minio`/`minio-data` 键） |
| `api migrate` | PostgreSQL 16 + PostGIS 真实容器 | 首次迁移 + 二次幂等均 exit 0；目标表存在 |
| **集群实机部署/扩容/回滚** | kind/k3d/minikube | **未执行**：本机无可用 K8s 集群（仅 kubectl client，无 kubeconfig）。脚本 `deploy/status/smoke/rollback/uninstall/all` 已提供并在 `docs/DEPLOY_DRILL_REPORT.md` 列出完整演练命令，需在集群环境执行。 |

**复现**：`bash scripts/k8s_drill.sh render`（或 `make k8s-render`）。kubeconform 缺失时该项记 SKIPPED（CI 安装）；PyYAML 缺失时结构校验 SKIPPED（`python3 -m pip install pyyaml`；本机可 `PYTHON=/tmp/p53shot/venv/bin/python`）。
**CI**：`.github/workflows/ci.yml` 新增 `helm` job：checkout → setup-helm v3.16.4 → setup-python 3.12 + pyyaml → 安装 kubeconform 0.6.7 → `bash scripts/k8s_drill.sh render --report artifacts/k8s/DEPLOY_DRILL_REPORT.md` → 上传 rendered-*.yaml / report / render-check.log。
**脚本模式**：`render`（无集群）、`deploy`（helm upgrade --install --wait + rollout/Jobs）、`status`（helm status/history + kubectl get）、`smoke`（port-forward + `/healthz` + `/api/health` + admin 登录 + 可选 `RUN_SMOKE=1` 263 项 smoke）、`rollback`（helm rollback [REVISION] + rollout）、`uninstall`（保留 PVC）、`all`（deploy→status→smoke，可选 `DRILL_ROLLBACK=1` 回滚演练）。

## 8. 已知限制（P65.0）

- **集群实机演练未在本环境执行**（无 K8s 集群/无 kind）：已验证 lint/模板/JSON-schema/结构/迁移子命令；真正的滚动更新、HPA 扩容（需 metrics-server）、PDB 排空、Ingress/TLS、`helm test` 与 263 项 smoke 需在目标集群按 §4/§7 执行；脚本未在本机跑过 `deploy/status/smoke/rollback` 分支（仅 `bash -n` 与代码审查）。
- 有状态组件与观测组件均为单副本、无 HA：PostgreSQL（无 Patroni/流复制/备份 CronJob）、MinIO（单节点无纠删码）、Prometheus（单实例 local TSDB/emptyDir 或单 PVC）、Alertmanager（单实例，无集群 gossip）、Grafana（内置 sqlite/单 PVC）；生产需接入外部高可用服务或用 `externalDatabase`/`exports.s3.*` 替换。
- 多副本 API：事件总线仅 memory/jsonl（无跨 Pod 总线）、`INGEST_FALLBACK_URL` 未自动按副本注入、本机媒体/录像不共享；默认 HPA 2–6 适合以 REST + 共享 S3 导出为主的场景；严格跨副本实时推送场景用单副本或后续共享总线。WebSocket 经 Ingress 时未配置会话亲和。
- Chart 默认用演示口令/默认 JWT secret（chart 自动创建 Secret）：**仅适用于本地**；生产必须 `secrets.existingSecret` 且轮换全部密钥；`values-prod.yaml` 中 `observability.alertmanager.webhookToken` 为占位值，必须改为与 Secret 的 `ALERT_WEBHOOK_TOKEN` 一致，否则告警 webhook 401（NOTES 有告警）。
- `values-prod.yaml` 的镜像仓库/域名/TLS/storageClass `fast-ssd` 为示例；MinIO 默认 tag `latest`（生产请固定版本）；未配置 NetworkPolicy、Pod Security Admission、Service Mesh/mTLS、镜像签名校验、反亲和/拓扑分布约束、PriorityClass、ResourceQuota；未包含推理服务（`services/inference`）Deployment——通过 `api.env.INFERENCE_PROVIDER_URL` 指向外部推理服务地址。
- 迁移 Job 为 `post-install,post-upgrade`（不是 pre-install）：API 启动也会在 advisory lock 下自动迁移（幂等），因此不会阻塞新版本启动；但若迁移失败，旧版本 API 可能先启动并报错，需查看 Job/Pod 日志。rollback 不回退 schema（前向兼容）；破坏性迁移需备份恢复。
- `helm test` 使用 `busybox:1.36` 镜像（需可拉取）；`kubeconform` 校验依赖外部 schema 镜像（jsDelivr/ghproxy/GitHub raw；离线可 `-schema-location` 指向本地目录）。
- Ingress 只把 `/` 指向 web（由 nginx 反代 API/WS/HLS）；未直接暴露 api Service 到外部（按需自行加 Ingress/网关）；未包含 cert-manager/ingress-nginx 本身（外部依赖）。
- compose 仍为本地开发编排（修复重复 minio 后默认与 full profile 可解析）；与 chart 的二选一关系：K8s 部署用 chart，本机开发用 compose。

## 9. 外部依赖

- Kubernetes 集群（1.25+，推荐 1.29+；HPA 需 metrics-server；Ingress 需 ingress-controller；TLS 需 cert-manager 或自备 Secret）；
- 容器镜像仓库（或在本地集群 load 镜像）；
- 生产：外部 PostgreSQL/PostGIS（高可用）、S3/MinIO（独立持久化）、集中日志/监控/备份、Secret 管理（Vault/ESO/SealedSecrets）、域名的 DNS/TLS；
- 真实集群上的部署演练与扩容/回滚验收。
