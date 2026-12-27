#!/usr/bin/env python3
"""P65.0 — Helm rendered-manifest structural checks.

Validates the manifests rendered by `helm template` for four value scenarios:
  default   full stack + HPA + PDB + migration Job (2 replicas via HPA)
  local     values-local.yaml (single replica, no HPA, PVCs, fullnameOverride dtp)
  prod      values-prod.yaml (3 replicas, HPA 3-10, ingress+TLS, existingSecret)
  external  external DB + external S3 + observability disabled + ingress + existingSecret

Run via scripts/k8s_drill.sh render. Requires PyYAML (python3 -m pip install pyyaml).
"""
import argparse
import sys
from collections import Counter

try:
    import yaml
except ImportError:  # pragma: no cover
    print("FAIL: PyYAML is required (python3 -m pip install pyyaml)", file=sys.stderr)
    sys.exit(2)

FAILURES = []


def check(condition, message):
    if not condition:
        FAILURES.append(message)


def load(path):
    with open(path, encoding="utf-8") as handle:
        return [doc for doc in yaml.safe_load_all(handle) if isinstance(doc, dict)]


def kind_count(docs, kind):
    return sum(1 for doc in docs if doc.get("kind") == kind)


def find(docs, kind, name):
    for doc in docs:
        if doc.get("kind") == kind and doc.get("metadata", {}).get("name") == name:
            return doc
    return None


def names(docs, kind):
    return sorted(doc["metadata"]["name"] for doc in docs if doc.get("kind") == kind)


def container(deployment):
    return deployment["spec"]["template"]["spec"]["containers"][0]


def env_names(deployment):
    return {item["name"]: item for item in container(deployment).get("env", [])}


def env_from_names(deployment):
    out = set()
    for item in container(deployment).get("envFrom", []):
        if "configMapRef" in item:
            out.add(("configmap", item["configMapRef"]["name"]))
        if "secretRef" in item:
            out.add(("secret", item["secretRef"]["name"]))
    return out


def check_common(docs, scenario, release, fullname):
    labels = [doc.get("metadata", {}).get("labels", {}) for doc in docs]
    for i, label in enumerate(labels):
        check(label.get("app.kubernetes.io/name") == "digital-twin-platform",
              f"{scenario}: resource #{i} missing app.kubernetes.io/name label")
        check(label.get("app.kubernetes.io/managed-by") == "Helm",
              f"{scenario}: resource #{i} missing managed-by=Helm label")
        check(label.get("app.kubernetes.io/instance") == release,
              f"{scenario}: resource #{i} instance label != {release}")
        check(label.get("helm.sh/chart") == "digital-twin-platform-0.65.0",
              f"{scenario}: resource #{i} chart label wrong: {label.get('helm.sh/chart')}")
    for kind in ("Deployment", "StatefulSet"):
        for doc in docs:
            if doc.get("kind") == kind:
                pod = doc["spec"]["template"]["spec"]
                containers = pod.get("containers", [])
                check(bool(containers), f"{scenario}: {kind} {doc['metadata']['name']} has no containers")
                for c in containers:
                    check(bool(c.get("image")), f"{scenario}: {kind} {doc['metadata']['name']} missing image")
                    check(bool(c.get("resources", {}).get("requests")) and bool(c.get("resources", {}).get("limits")),
                          f"{scenario}: {kind} {doc['metadata']['name']}/{c['name']} missing resource requests/limits")
                if kind == "Deployment":
                    first = containers[0]
                    check("readinessProbe" in first, f"{scenario}: Deployment {doc['metadata']['name']} lacks readinessProbe")
                    check("livenessProbe" in first, f"{scenario}: Deployment {doc['metadata']['name']} lacks livenessProbe")
            if doc.get("kind") == "Service":
                check(not doc.get("spec", {}).get("clusterIP"), f"{scenario}: Service {doc['metadata']['name']} hardcodes clusterIP")
    # Deployment/StatefulSet selectors must match pod labels.
    for doc in docs:
        if doc.get("kind") in ("Deployment", "StatefulSet"):
            selector = doc["spec"]["selector"]["matchLabels"]
            pod_labels = doc["spec"]["template"]["metadata"]["labels"]
            for key, value in selector.items():
                check(pod_labels.get(key) == value,
                      f"{scenario}: {doc['kind']} {doc['metadata']['name']} selector {key} does not match pod labels")


def check_stack(docs, scenario, fullname, env_namespaces):
    api = find(docs, "Deployment", f"{fullname}-api")
    web = find(docs, "Deployment", f"{fullname}-web")
    check(api is not None, f"{scenario}: api Deployment missing")
    check(web is not None, f"{scenario}: web Deployment missing")
    if api is not None:
        image = container(api)["image"]
        check(image.startswith("digital-twin-platform/api") or "digital-twin-platform/api" in image,
              f"{scenario}: unexpected api image {image}")
        port_names = [p["name"] for p in container(api).get("ports", [])]
        check("http" in port_names, f"{scenario}: api container port should be named http")
        probes = container(api)
        check(probes.get("startupProbe", {}).get("httpGet", {}).get("path") == "/api/health",
              f"{scenario}: api startupProbe should GET /api/health")
        check(probes.get("livenessProbe", {}).get("httpGet", {}).get("path") == "/api/health",
              f"{scenario}: api livenessProbe should GET /api/health")
        check(probes.get("readinessProbe", {}).get("httpGet", {}).get("path") == "/api/health",
              f"{scenario}: api readinessProbe should GET /api/health")
        mounts = {m["mountPath"] for m in container(api).get("volumeMounts", [])}
        check("/app/data" in mounts and "/tmp" in mounts, f"{scenario}: api should mount /app/data and /tmp")
        refs = env_from_names(api)
        check(("configmap", f"{fullname}-api-config") in refs, f"{scenario}: api envFrom missing api ConfigMap")
        check(("secret", env_namespaces["secret"]) in refs, f"{scenario}: api envFrom missing Secret")
    if web is not None:
        image = container(web)["image"]
        check("digital-twin-platform/web" in image, f"{scenario}: unexpected web image {image}")
        check(container(web)["readinessProbe"]["httpGet"]["path"] == "/healthz",
              f"{scenario}: web readinessProbe should GET /healthz")
        nginx = find(docs, "ConfigMap", f"{fullname}-nginx-config")
        check(nginx is not None, f"{scenario}: nginx ConfigMap missing")
        if nginx is not None:
            conf = nginx.get("data", {}).get("default.conf", "")
            check(f"proxy_pass http://{fullname}-api:8080" in conf, f"{scenario}: nginx should proxy /api to api service")
            check("location = /healthz" in conf, f"{scenario}: nginx /healthz location missing")
            check("location /ws" in conf and "Upgrade $http_upgrade" in conf, f"{scenario}: nginx /ws upgrade block missing")
    return api, web


def check_migration_job(docs, scenario, fullname, release, secret_name, revision="1"):
    job = find(docs, "Job", f"{fullname}-migrate-{revision}")
    check(job is not None, f"{scenario}: migration Job {fullname}-migrate-{revision} missing")
    if job is None:
        return
    annotations = job.get("metadata", {}).get("annotations", {})
    check("post-install" in annotations.get("helm.sh/hook", "") and "post-upgrade" in annotations.get("helm.sh/hook", ""),
          f"{scenario}: migration Job hook should be post-install,post-upgrade")
    check("helm.sh/hook-delete-policy" in annotations, f"{scenario}: migration Job should set helm.sh/hook-delete-policy")
    pod = job["spec"]["template"]["spec"]
    check(pod.get("restartPolicy") == "OnFailure", f"{scenario}: migration Job restartPolicy should be OnFailure")
    mc = pod["containers"][0]
    check(mc.get("args") == ["migrate"], f"{scenario}: migration Job args should be [migrate]: {mc.get('args')}")
    check(mc["image"].endswith("/api:P65.0") or ":P65.0" in mc["image"] or ":local" in mc["image"] or "digital-twin-platform/api" in mc["image"],
          f"{scenario}: migration Job should use the api image: {mc['image']}")
    refs = set()
    for item in mc.get("envFrom", []):
        if "configMapRef" in item:
            refs.add(("configmap", item["configMapRef"]["name"]))
        if "secretRef" in item:
            refs.add(("secret", item["secretRef"]["name"]))
    check(("configmap", f"{fullname}-api-config") in refs, f"{scenario}: migration Job missing api configmap envFrom")
    check(("secret", secret_name) in refs, f"{scenario}: migration Job missing secret envFrom ({secret_name})")


def check_observability(docs, scenario, fullname, alert_token):
    prom_cm = find(docs, "ConfigMap", f"{fullname}-prometheus-config")
    am_cm = find(docs, "ConfigMap", f"{fullname}-alertmanager-config")
    graf_cm = find(docs, "ConfigMap", f"{fullname}-grafana-provisioning")
    check(prom_cm is not None and am_cm is not None and graf_cm is not None,
          f"{scenario}: observability ConfigMaps missing")
    if prom_cm is not None:
        cfg = prom_cm["data"]["prometheus.yml"]
        check(f"{fullname}-api:8080" in cfg, f"{scenario}: prometheus should scrape {fullname}-api:8080")
        check(f"{fullname}-alertmanager:9093" in cfg, f"{scenario}: prometheus should target {fullname}-alertmanager:9093")
        alerts = prom_cm["data"]["alerts.yml"]
        check("alert: ApiDown" in alerts and "alert: NoOnlineCameras" in alerts,
              f"{scenario}: prometheus alerts.yml content missing ApiDown/NoOnlineCameras")
        check("dsh_twin_" in alerts, f"{scenario}: prometheus alerts.yml should reference dsh_twin_* metrics")
    if am_cm is not None:
        cfg = am_cm["data"]["alertmanager.yml"]
        check(f"http://{fullname}-api:8080/api/alerts/alertmanager" in cfg,
              f"{scenario}: alertmanager webhook should point at {fullname}-api /api/alerts/alertmanager")
        check("send_resolved: true" in cfg, f"{scenario}: alertmanager should send resolved alerts")
        check(f"credentials: '{alert_token}'" in cfg,
              f"{scenario}: alertmanager bearer token should match API ALERT_WEBHOOK_TOKEN ({alert_token!r})")
        check("group_by: ['alertname', 'instance']" in cfg, f"{scenario}: alertmanager route group_by wrong")
    if graf_cm is not None:
        ds = graf_cm["data"]["datasources.yaml"]
        check(f"http://{fullname}-prometheus:9090" in ds, f"{scenario}: grafana datasource should point to prometheus service")
        dash = find(docs, "ConfigMap", f"{fullname}-grafana-dashboard")
        check(dash is not None and "dtp-overview.json" in dash.get("data", {}), f"{scenario}: grafana dashboard ConfigMap missing")
        if dash is not None:
            check('"panels"' in dash["data"]["dtp-overview.json"], f"{scenario}: grafana dashboard JSON invalid/empty")
    for svc in (f"{fullname}-prometheus", f"{fullname}-alertmanager", f"{fullname}-grafana"):
        check(find(docs, "Service", svc) is not None, f"{scenario}: Service {svc} missing")


def scenario_default(docs, release="dtp"):
    fullname = f"{release}-digital-twin-platform"
    check(len(docs) == 28, f"default: expected 28 resources, got {len(docs)}")
    expected = {"ConfigMap": 6, "Deployment": 6, "HorizontalPodAutoscaler": 1, "Job": 1, "PersistentVolumeClaim": 1,
                "Pod": 1, "PodDisruptionBudget": 2, "Secret": 1, "Service": 7, "ServiceAccount": 1, "StatefulSet": 1}
    actual = Counter(doc.get("kind") for doc in docs)
    check(dict(actual) == expected, f"default: kind counts {dict(actual)} != {expected}")
    check_common(docs, "default", release, fullname)
    secret = find(docs, "Secret", f"{fullname}-secrets")
    check(secret is not None, "default: chart Secret missing")
    if secret is not None:
        keys = set(secret.get("stringData", {}))
        for key in ("JWT_SECRET", "INGEST_TOKEN", "ALERT_WEBHOOK_TOKEN", "DATABASE_URL", "POSTGRES_PASSWORD",
                    "MINIO_ROOT_PASSWORD", "GRAFANA_ADMIN_PASSWORD", "S3_SECRET_KEY"):
            check(key in keys, f"default: Secret missing key {key}")
        db_url = secret["stringData"]["DATABASE_URL"]
        check(f"@{fullname}-postgres:5432/{ 'twin' }" in db_url and db_url.startswith("postgres://twin:"),
              f"default: DATABASE_URL wrong: {db_url}")
        alert_token = secret["stringData"]["ALERT_WEBHOOK_TOKEN"]
    else:
        alert_token = "change-me-P65-alert-webhook-token"
    api, web = check_stack(docs, "default", fullname, {"secret": f"{fullname}-secrets"})
    check_migration_job(docs, "default", fullname, release, f"{fullname}-secrets")
    # HPA + PDB + replicas semantics
    hpa = find(docs, "HorizontalPodAutoscaler", f"{fullname}-api")
    check(hpa is not None and hpa["spec"]["scaleTargetRef"]["name"] == f"{fullname}-api",
          "default: HPA should target the api Deployment")
    if hpa is not None:
        check(hpa["spec"]["minReplicas"] == 2 and hpa["spec"]["maxReplicas"] == 6, "default: HPA should be 2–6 replicas")
        check(hpa["spec"]["metrics"][0]["resource"]["target"]["averageUtilization"] == 70, "default: HPA CPU target should be 70")
        check(hpa["apiVersion"] == "autoscaling/v2", "default: HPA should use autoscaling/v2")
    if api is not None:
        check("replicas" not in api["spec"], "default: api Deployment should omit replicas when HPA is enabled")
    api_pdb = find(docs, "PodDisruptionBudget", f"{fullname}-api")
    web_pdb = find(docs, "PodDisruptionBudget", f"{fullname}-web")
    check(api_pdb is not None and api_pdb["spec"]["minAvailable"] == 1, "default: api PDB minAvailable=1 missing")
    check(web_pdb is not None and web_pdb["spec"]["minAvailable"] == 1, "default: web PDB minAvailable=1 missing")
    if api_pdb is not None:
        check(api_pdb["spec"]["selector"]["matchLabels"]["app.kubernetes.io/component"] == "api", "default: api PDB selector wrong")
    if web is not None:
        check(web["spec"]["replicas"] == 2, "default: web replicas should be 2")
    # API config + minio S3 wiring
    api_cm = find(docs, "ConfigMap", f"{fullname}-api-config")
    check(api_cm is not None, "default: api ConfigMap missing")
    if api_cm is not None:
        data = api_cm["data"]
        for key, want in {"AUTH_MODE": "on", "LOG_FORMAT": "json", "AUDIT_RETENTION_DAYS": "180",
                          "AUDIT_RETENTION_INTERVAL_SECONDS": "21600", "BUS_DRIVER": "jsonl", "PORT": "8080"}.items():
            check(data.get(key) == want, f"default: api ConfigMap {key} = {data.get(key)!r} want {want!r}")
        check(data.get("EXPORT_S3_ENDPOINT") == f"http://{fullname}-minio:9000", f"default: EXPORT_S3_ENDPOINT wrong: {data.get('EXPORT_S3_ENDPOINT')}")
        check(data.get("EXPORT_S3_BUCKET") == "dtp-exports", "default: EXPORT_S3_BUCKET should be dtp-exports")
        check(data.get("DATABASE_URL") is None, "default: DATABASE_URL must live in the Secret, not the ConfigMap")
    if api is not None:
        e = env_names(api)
        check("EXPORT_S3_SECRET_KEY" in e and e["EXPORT_S3_SECRET_KEY"]["valueFrom"]["secretKeyRef"]["key"] == "MINIO_ROOT_PASSWORD",
              "default: EXPORT_S3_SECRET_KEY should come from MINIO_ROOT_PASSWORD secret key")
    check_observability(docs, "default", fullname, alert_token)
    check(find(docs, "Ingress", fullname) is None, "default: ingress should be disabled by default")
    # statefulset volumeClaimTemplates + service wiring
    pg = find(docs, "StatefulSet", f"{fullname}-postgres")
    check(pg is not None, "default: postgres StatefulSet missing")
    if pg is not None:
        check(pg["spec"]["serviceName"] == f"{fullname}-postgres", "default: postgres StatefulSet serviceName wrong")
        vct = pg["spec"].get("volumeClaimTemplates", [])
        check(len(vct) == 1 and vct[0]["spec"]["resources"]["requests"]["storage"] == "10Gi",
              "default: postgres volumeClaimTemplates should request 10Gi")
        pc = pg["spec"]["template"]["spec"]["containers"][0]
        check("pg_isready" in " ".join(pc.get("readinessProbe", {}).get("exec", {}).get("command", [])),
              "default: postgres readinessProbe should run pg_isready")
        env_names_pg = {x["name"] for x in pc.get("env", [])}
        check("POSTGRES_PASSWORD" in env_names_pg, "default: postgres should take POSTGRES_PASSWORD from secret")
    check(find(docs, "Service", f"{fullname}-postgres") is not None, "default: postgres Service missing")
    check(find(docs, "PersistentVolumeClaim", f"{fullname}-minio-data") is not None, "default: minio PVC missing")
    check(find(docs, "Deployment", f"{fullname}-minio") is not None, "default: minio Deployment missing")
    check(find(docs, "Pod", f"{fullname}-test-connection") is not None, "default: helm test pod missing")


def scenario_local(docs, release="dtp"):
    fullname = "dtp"
    expected = {"ConfigMap": 6, "Deployment": 6, "Job": 1, "PersistentVolumeClaim": 5, "Pod": 1, "Secret": 1,
                "Service": 7, "ServiceAccount": 1, "StatefulSet": 1}
    actual = Counter(doc.get("kind") for doc in docs)
    check(dict(actual) == expected, f"local: kind counts {dict(actual)} != {expected}")
    check(len(docs) == 29, f"local: expected 29 resources, got {len(docs)}")
    check_common(docs, "local", release, fullname)
    api, web = check_stack(docs, "local", fullname, {"secret": "dtp-secrets"})
    if api is not None:
        check(api["spec"].get("replicas") == 1, "local: api replicas should be 1")
        vols = {v["name"]: v for v in api["spec"]["template"]["spec"].get("volumes", [])}
        check(vols.get("data", {}).get("persistentVolumeClaim", {}).get("claimName") == "dtp-api-data",
              "local: api data volume should use PVC dtp-api-data")
    if web is not None:
        check(web["spec"].get("replicas") == 1, "local: web replicas should be 1")
    check(find(docs, "HorizontalPodAutoscaler", "dtp-api") is None, "local: HPA should be disabled")
    check(kind_count(docs, "PodDisruptionBudget") == 0, "local: PDBs should be disabled")
    for pvc in ("dtp-api-data", "dtp-minio-data", "dtp-prometheus-data", "dtp-alertmanager-data", "dtp-grafana-data"):
        check(find(docs, "PersistentVolumeClaim", pvc) is not None, f"local: PVC {pvc} missing")
    check_migration_job(docs, "local", fullname, release, "dtp-secrets")
    alert_token = find(docs, "Secret", "dtp-secrets")["stringData"]["ALERT_WEBHOOK_TOKEN"]
    check(alert_token == "local-dev-alert-token", "local: alert token should come from values-local.yaml")
    check_observability(docs, "local", fullname, alert_token)
    check(find(docs, "StatefulSet", "dtp-postgres")["spec"]["template"]["spec"]["containers"][0]["image"].endswith(":16-3.4"),
          "local: postgres image should be pinned to 16-3.4")


def scenario_prod(docs, release="dtp"):
    fullname = "digital-twin-platform"
    expected = {"ConfigMap": 6, "Deployment": 6, "HorizontalPodAutoscaler": 1, "Ingress": 1, "Job": 1,
                "PersistentVolumeClaim": 4, "Pod": 1, "PodDisruptionBudget": 2, "Service": 7,
                "ServiceAccount": 1, "StatefulSet": 1}
    actual = Counter(doc.get("kind") for doc in docs)
    check(dict(actual) == expected, f"prod: kind counts {dict(actual)} != {expected}")
    check(len(docs) == 31, f"prod: expected 31 resources, got {len(docs)}")
    check_common(docs, "prod", release, fullname)
    check(find(docs, "Secret", f"{fullname}-secrets") is None, "prod: chart must not create a Secret when existingSecret is used")
    api, web = check_stack(docs, "prod", fullname, {"secret": "digital-twin-platform-secrets"})
    if api is not None:
        check("replicas" not in api["spec"], "prod: api Deployment should omit replicas with HPA")
    if web is not None:
        check(web["spec"]["replicas"] == 3, "prod: web replicas should be 3")
    hpa = find(docs, "HorizontalPodAutoscaler", f"{fullname}-api")
    check(hpa is not None and hpa["spec"]["minReplicas"] == 3 and hpa["spec"]["maxReplicas"] == 10,
          "prod: HPA should be 3–10 replicas")
    api_pdb = find(docs, "PodDisruptionBudget", f"{fullname}-api")
    web_pdb = find(docs, "PodDisruptionBudget", f"{fullname}-web")
    check(api_pdb is not None and api_pdb["spec"]["minAvailable"] == 2, "prod: api PDB should require minAvailable=2")
    check(web_pdb is not None and web_pdb["spec"]["minAvailable"] == 2, "prod: web PDB should require minAvailable=2")
    ingress = find(docs, "Ingress", fullname)
    check(ingress is not None, "prod: Ingress missing")
    if ingress is not None:
        check(ingress["spec"]["ingressClassName"] == "nginx", "prod: ingressClassName should be nginx")
        check(ingress["spec"]["tls"][0]["secretName"] == "digital-twin-platform-tls", "prod: ingress TLS secret wrong")
        rule = ingress["spec"]["rules"][0]
        check(rule["host"] == "dtp.example.com", "prod: ingress host should be dtp.example.com")
        backend = rule["http"]["paths"][0]["backend"]["service"]
        check(backend["name"] == f"{fullname}-web" and backend["port"]["number"] == 80,
              f"prod: ingress backend should be {fullname}-web:80")
        check("nginx.ingress.kubernetes.io/proxy-body-size" in ingress["metadata"].get("annotations", {}),
              "prod: ingress annotations missing")
    check_migration_job(docs, "prod", fullname, release, "digital-twin-platform-secrets")
    check(env_names(api) is not None, "prod: api env missing")
    alert_token = find(docs, "ConfigMap", f"{fullname}-alertmanager-config")["data"]["alertmanager.yml"]
    check("replace-with-the-same-value-as-ALERT_WEBHOOK_TOKEN" in alert_token,
          "prod: alertmanager should use the webhookToken value from values-prod.yaml")
    check_observability(docs, "prod", fullname, "replace-with-the-same-value-as-ALERT_WEBHOOK_TOKEN")
    # External DB/MinIO are NOT used here: bundled postgres/minio remain with prod storage classes.
    pg = find(docs, "StatefulSet", f"{fullname}-postgres")
    check(pg is not None and pg["spec"]["volumeClaimTemplates"][0]["spec"]["storageClassName"] == "fast-ssd",
          "prod: postgres storageClass should be fast-ssd")
    check(find(docs, "PersistentVolumeClaim", f"{fullname}-api-data") is None, "prod: api PVC should be disabled")


def scenario_external(docs, release="dtp"):
    fullname = "dtp-ext"
    expected = {"ConfigMap": 2, "Deployment": 2, "Ingress": 1, "Job": 1, "Pod": 1, "Service": 2, "ServiceAccount": 1}
    actual = Counter(doc.get("kind") for doc in docs)
    check(dict(actual) == expected, f"external: kind counts {dict(actual)} != {expected}")
    check(len(docs) == 10, f"external: expected 10 resources, got {len(docs)}")
    check_common(docs, "external", release, fullname)
    check(find(docs, "StatefulSet", f"{fullname}-postgres") is None, "external: bundled postgres must be disabled")
    check(find(docs, "Service", f"{fullname}-postgres") is None, "external: postgres Service must not be rendered")
    check(find(docs, "Deployment", f"{fullname}-minio") is None, "external: bundled minio must be disabled")
    check(kind_count(docs, "Secret") == 0, "external: chart must not create a Secret with existingSecret")
    check(kind_count(docs, "HorizontalPodAutoscaler") == 0, "external: HPA disabled in this scenario")
    check(kind_count(docs, "PodDisruptionBudget") == 0, "external: PDB disabled in this scenario")
    api, web = check_stack(docs, "external", fullname, {"secret": "dtp-prod-secrets"})
    if api is not None:
        check(api["spec"].get("replicas") == 1, "external: api replicas should be 1")
        e = env_names(api)
        check(e.get("EXPORT_S3_SECRET_KEY", {}).get("valueFrom", {}).get("secretKeyRef", {}).get("key") == "S3_SECRET_KEY",
              "external: EXPORT_S3_SECRET_KEY should come from S3_SECRET_KEY")
    if web is not None:
        check(web["spec"].get("replicas") == 1, "external: web replicas should be 1")
    api_cm = find(docs, "ConfigMap", f"{fullname}-api-config")
    check(api_cm is not None, "external: api ConfigMap missing")
    if api_cm is not None:
        data = api_cm["data"]
        check(data.get("EXPORT_S3_ENDPOINT") == "http://s3.example.com:9000",
              f"external: EXPORT_S3_ENDPOINT wrong: {data.get('EXPORT_S3_ENDPOINT')}")
        check(data.get("EXPORT_S3_BUCKET") == "dtp-exports", "external: external bucket wrong")
        check(data.get("EXPORT_S3_ACCESS_KEY") == "ak", "external: external S3 access key wrong")
        check(data.get("EXPORT_S3_REGION") == "cn-north-1", "external: external S3 region wrong")
        check(data.get("DATABASE_URL") is None, "external: DATABASE_URL should come from the existing Secret")
    ingress = find(docs, "Ingress", fullname)
    check(ingress is not None and ingress["spec"]["rules"][0]["host"] == "dtp.local", "external: ingress host should be default dtp.local")
    check_migration_job(docs, "external", fullname, release, "dtp-prod-secrets")
    for name in ("observability",):
        check(find(docs, "Deployment", f"{fullname}-prometheus") is None and find(docs, "Deployment", f"{fullname}-grafana") is None
              and find(docs, "Deployment", f"{fullname}-alertmanager") is None, "external: observability must be disabled")


def main():
    parser = argparse.ArgumentParser(description="Validate rendered Helm manifests for P65.0")
    parser.add_argument("--default", required=True)
    parser.add_argument("--local", required=True)
    parser.add_argument("--prod", required=True)
    parser.add_argument("--external", required=True)
    parser.add_argument("--release", default="dtp")
    args = parser.parse_args()
    scenarios = [("default", args.default), ("local", args.local), ("prod", args.prod), ("external", args.external)]
    for name, path in scenarios:
        docs = load(path)
        globals()[f"scenario_{name}"](docs, args.release)
        detail = f"{name}: {len(docs)} resources ({dict(Counter(d.get('kind') for d in docs))})"
        print(f"  scenario {detail}")
    if FAILURES:
        print(f"\nFAIL: {len(FAILURES)} problem(s):", file=sys.stderr)
        for failure in FAILURES:
            print("  - " + failure, file=sys.stderr)
        return 1
    print(f"OK: rendered-manifest checks passed for all {len(scenarios)} scenarios")
    return 0


if __name__ == "__main__":
    sys.exit(main())
