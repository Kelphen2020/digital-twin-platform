# P0 developer entry points. Run `make help` for the list.
# Go is optional on PATH: the P0 PoC on this machine uses ../../.toolchains/go.

GO ?= $(shell command -v go 2>/dev/null || echo $(CURDIR)/../.toolchains/go/bin/go)
export GOPROXY ?= https://goproxy.cn,direct
export GOSUMDB ?= off

API_DIR := services/api
WEB_DIR := apps/web
COMPOSE := docker compose -f deploy/docker-compose.yml
API_URL ?= http://127.0.0.1:8080
K8S_RELEASE ?= dtp
K8S_NAMESPACE ?= dtp
K8S_VALUES ?= deploy/helm/digital-twin-platform/values-local.yaml
QPS ?= 100
DURATION ?= 5
ARGS ?=

.PHONY: help s3-up dev-guard dev-guard-status dev-guard-stop dev-api build-api test-api vet-api dev-web install-web build-web hls model db-up db-down up down obs-up sim sim-status smoke load test fmt status stop k8s-render k8s-deploy k8s-status k8s-smoke k8s-rollback k8s-down

help:
	@echo "P0 targets:"
	@echo "  make dev-api      run the Go API on :8080 (in-memory store)"
	@echo "  make build-api    build services/api/bin/api"
	@echo "  make test-api     go test ./..."
	@echo "  make dev-web      run the Vite dev server on :5173"
	@echo "  make install-web  pnpm install for apps/web"
	@echo "  make build-web    pnpm build for apps/web"
	@echo "  make hls          regenerate the local HLS test stream (ffmpeg)"
	@echo "  make model        regenerate the demo glTF site model"
	@echo "  make db-up        start PostgreSQL/PostGIS (docker compose)"
	@echo "  make up / down    full docker compose stack (API + PostgreSQL)"
	@echo "  make sim          run the detection simulator (ARGS=\"--qps 10 --duration 30\")"
	@echo "  make sim-status   toggle camera status every 10s"
	@echo "  make smoke        end-to-end smoke test against $(API_URL)"
	@echo "  make load         load test (QPS=$(QPS) DURATION=$(DURATION))"
	@echo "  make test         backend tests + web build"
	@echo "  make k8s-render   helm lint + template + kubeconform + structure checks (no cluster needed)"
	@echo "  make k8s-deploy   helm upgrade --install on the current kubeconfig (K8S_VALUES=values-local.yaml)"
	@echo "  make k8s-status   helm release + pods/services/HPA/PDB/jobs"
	@echo "  make k8s-smoke    port-forward web/api and curl health (+ RUN_SMOKE=1 for scripts/smoke.sh)"
	@echo "  make k8s-rollback helm rollback (REVISION=n optional)"
	@echo "  make k8s-down     helm uninstall (PVCs are retained)"

dev-guard:
	./scripts/dev-guard.sh start

dev-guard-status:
	./scripts/dev-guard.sh status

dev-guard-stop:
	./scripts/dev-guard.sh stop

dev-api:
	cd $(API_DIR) && PORT=8080 $(GO) run ./cmd/server

build-api:
	cd $(API_DIR) && $(GO) build -o bin/api ./cmd/server

test-api:
	cd $(API_DIR) && $(GO) test ./...

vet-api:
	cd $(API_DIR) && $(GO) vet ./...

dev-web:
	cd $(WEB_DIR) && pnpm dev

install-web:
	cd $(WEB_DIR) && pnpm install

build-web:
	cd $(WEB_DIR) && pnpm build

hls:
	bash scripts/make_hls.sh

model:
	python3 tools/make_site_model.py

db-up:
	$(COMPOSE) up -d postgres

db-obs-up:
	$(COMPOSE) --profile obs up -d prometheus grafana

# ---- P65: Kubernetes / Helm chart (deploy/helm/digital-twin-platform) ----
k8s-render:
	bash scripts/k8s_drill.sh render

k8s-deploy:
	RELEASE_NAME=$(K8S_RELEASE) NAMESPACE=$(K8S_NAMESPACE) bash scripts/k8s_drill.sh deploy --values $(K8S_VALUES)

k8s-status:
	RELEASE_NAME=$(K8S_RELEASE) NAMESPACE=$(K8S_NAMESPACE) bash scripts/k8s_drill.sh status

k8s-smoke:
	RELEASE_NAME=$(K8S_RELEASE) NAMESPACE=$(K8S_NAMESPACE) bash scripts/k8s_drill.sh smoke

k8s-rollback:
	RELEASE_NAME=$(K8S_RELEASE) NAMESPACE=$(K8S_NAMESPACE) bash scripts/k8s_drill.sh rollback

k8s-down:
	RELEASE_NAME=$(K8S_RELEASE) NAMESPACE=$(K8S_NAMESPACE) bash scripts/k8s_drill.sh uninstall

down:
	$(COMPOSE) down

up:
	$(COMPOSE) up -d --build

s3-up:
	$(COMPOSE) --profile s3 up -d minio

obs-up:
	$(COMPOSE) --profile obs up -d prometheus grafana

# ---- P65: Kubernetes / Helm chart (deploy/helm/digital-twin-platform) ----
k8s-render:
	bash scripts/k8s_drill.sh render

k8s-deploy:
	RELEASE_NAME=$(K8S_RELEASE) NAMESPACE=$(K8S_NAMESPACE) bash scripts/k8s_drill.sh deploy --values $(K8S_VALUES)

k8s-status:
	RELEASE_NAME=$(K8S_RELEASE) NAMESPACE=$(K8S_NAMESPACE) bash scripts/k8s_drill.sh status

k8s-smoke:
	RELEASE_NAME=$(K8S_RELEASE) NAMESPACE=$(K8S_NAMESPACE) bash scripts/k8s_drill.sh smoke

k8s-rollback:
	RELEASE_NAME=$(K8S_RELEASE) NAMESPACE=$(K8S_NAMESPACE) bash scripts/k8s_drill.sh rollback

k8s-down:
	RELEASE_NAME=$(K8S_RELEASE) NAMESPACE=$(K8S_NAMESPACE) bash scripts/k8s_drill.sh uninstall

sim:
	python3 services/simulator/simulator.py --api-base $(API_URL) $(ARGS)

sim-status:
	python3 services/simulator/run_camera_status.py --api-base $(API_URL) $(ARGS)

db-backup:
	./scripts/backup.sh $(DUMP)

db-restore:
	./scripts/restore.sh $(DUMP)

smoke:
	API_BASE=$(API_URL) bash scripts/smoke.sh

load:
	python3 scripts/load.py --api-base $(API_URL) --qps $(QPS) --duration $(DURATION)

test: test-api build-web

fmt:
	cd $(API_DIR) && $(GO) fmt ./...

status:
	@curl -s -o /dev/null -w 'api  :8080 -> %{http_code}\n' $(API_URL)/api/health || true
	@curl -s -o /dev/null -w 'web  :5173 -> %{http_code}\n' http://127.0.0.1:5173/ || true

stop:
	-@pkill -f 'digital-twin-platform/services/api/bin/api' 2>/dev/null || true
	-@pkill -f 'apps/web.*vite' 2>/dev/null || true
	@echo "stopped api/web (if they were running)"
