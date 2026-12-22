<p align="center">
  <img src="docs/assets/banner.jpg" alt="KubeOcto — Lightweight AI Inference Fleet Operator" width="100%" />
</p>

# KubeOcto

[![Release](https://img.shields.io/github/v/release/mickeysh/kubeocto?color=2A929D)](https://github.com/mickeysh/kubeocto/releases)
[![CI](https://img.shields.io/github/actions/workflow/status/mickeysh/kubeocto/ci.yml?label=CI)](https://github.com/mickeysh/kubeocto/actions/workflows/ci.yml)
[![Go](https://img.shields.io/badge/Go-1.24-00ADD8?logo=go&logoColor=white)](https://go.dev/)
[![License](https://img.shields.io/badge/License-Apache--2.0-blue.svg)](LICENSE)
[![Docs](https://img.shields.io/badge/Docs-GitHub%20Pages-DF6220)](https://mickeysh.github.io/kubeocto/)

**KubeOcto** is a lightweight, open-source Kubernetes operator (written in Go) for deploying, benchmarking, optimizing, and operating heterogeneous AI inference fleets — **Apple Silicon (oMLX & TensorFold)** servers and **Kubernetes GPU / Jetson Thor nodes** running **vLLM, SGLang, TensorFold, NVIDIA NIM, or any containerized inference server** — through six Custom Resource Definitions (`ModelServer`, `Model`, `ModelCache`, `ModelBenchmark`, `ModelOptimization`, `ModelEndpoint`) and an embedded, zero-CDN Web UI.

## Why KubeOcto?

- **One control plane for Macs, Native K8s & KServe (`v0.4.0`):** Manage Apple Silicon **oMLX** & **TensorFold** hosts and Kubernetes GPU / Thor (`sm_110`) nodes (**vLLM**, **SGLang**, **TensorFold**, **NVIDIA NIM**, or custom containers) using either **KubeOcto native unified Deployments** (`nodeAffinity` + `podAntiAffinity`) or **KServe** (`InferenceService`, `LLMInferenceService` / `llm-d` + `InferencePool`, and `LocalModelCache`) — with **zero agents or SSH** on Macs and observe-only adoption for GitOps-managed KServe models.

- **Embedded zero-CDN Web UI (`:8090`):** Air-gap-ready dashboard compiled into the Go binary with an **Overview** homepage, bidirectional **Form ↔ Raw YAML** editing, server-aware parameter auto-fill, Single & Side-by-Side (A/B) **Playground**, **Jobs Console**, live pod/Job logs, and optional **Auth / 3-Tier RBAC** (`none | token | proxy | ldap | oidc` with pure-stdlib Keycloak/OIDC PKCE `S256` and `viewer`, `operator`, and `admin` roles).

- **Safe, GitOps-ready rollouts & zero lock-in export:** Pre-flight node/taint/PVC checks, 7-protocol smoke tests, revision history with one-click revert, benchmark **Qualification Gates** with automatic rollback, immutable `spec.provenance` pinning (`hfRevision` + `imageDigest`), Kubernetes `/scale` (HPA/KEDA), and one-click **Standalone Export** (`Deployment` + `Service` YAML or standalone **KServe** `InferenceService` / `LLMInferenceService` YAML via `--format kserve` across Web UI, REST API, `kubeocto export` CLI, or `export_model_k8s` MCP tool).

- **Capacity Planner & Placement Advisor:** Inspects Hugging Face `config.json` to estimate exact weight + KV-cache GiB, checks running models and local `ModelCache` hits, and ranks best-fit servers before deployment.

- **Managed Cache Volumes & NVMe KV Offload:** Provision or adopt `RWX` / node-local `RWO` PVCs (`ModelCache`) for weights, datasets, and kernels, plus declarative per-server NVMe KV-cache offload (`spec.kvOffload` / LMCache).

- **Comprehensive Benchmarking & S3/Parquet Telemetry:** Run streaming perf sweeps, KV-cache tier benchmarks, realistic RAG/Agent/Coding **SLO Goodput** workloads, 50-case quality suites, cron schedules, and `lm-eval` Jobs — with Pareto Compare, self-contained **HTML/JSON** reports via **Kubernetes COSI / S3**, and optional **Apache Parquet** per-request telemetry ready for **DuckDB**.

- **Automated Tuning & Declarative Routing:** Sweep GPU flags or oMLX settings on isolated trials to find Pareto-optimal configs (`ModelOptimization`), and map logical aliases to weighted backends & fallbacks for LiteLLM or Gateway API (`ModelEndpoint`).

- **Observability & AI Agent Ready:** Exports 9 `kubeocto_*` Prometheus metrics with a Grafana dashboard & `ServiceMonitor`, sanitized `.tar.gz` support bundles, an embedded cluster-internal **Streamable HTTP `/mcp` server** (`:8095`, 14 tools including KServe discovery & runtimes, Helm `mcp.enabled: true`), and a standalone **`kubeocto-mcp`** CLI binary for AI coding agents.

## Architecture

```
                     ┌──────────────────────────────────────────────────────────┐
                     │                    Kubernetes Cluster                    │
                     │                                                          │
  Browser / Web UI ──┼─► :8090 Embedded UI (OIDC/LDAP/RBAC), Playground & API   │
  MCP / Gateways ────┼─► :8095 Embedded Streamable HTTP /mcp (12 tools)         │
  Prometheus ────────┼─► :8080 /metrics (kubeocto_* gauges + ServiceMonitor)    │
  kubectl / GitOps ──┼─► ModelServer · Model · ModelCache · ModelBenchmark · ModelOptimization · ModelEndpoint
                     │         │                                                │
                     │         ▼                                                │
                     │   kubeocto (--mode=all | operator | api)                 │
                     │    ├── omlx & tensorfold drivers ────────────────────────┼──► Apple Silicon Mac (oMLX / TensorFold)
                     │    ├── kubernetes driver ────────────────────────────────┼──► GPU / Thor Nodes (vLLM / SGLang / TensorFold / NIM)
                     │    │    ├── Pre-Flight, Revisions, Qualification & /scale
                     │    │    └── Local NVMe KV Offload (LMCache / MP)
                     │    ├── cache controller (RWX NFS & RWO local-nvme PVCs)
                     │    └── benchmark controller (Field Report, KV-Cache, Workload/SLO, Cron, lm-eval)
                     └──────────────────────────────────────────────────────────┘
```

## Installation

### Helm (Recommended)

Install directly from the OCI chart on GHCR:

```bash
helm upgrade --install kubeocto oci://ghcr.io/mickeysh/charts/kubeocto \
  --version 0.4.0 \
  -n kubeocto-system --create-namespace
```

Or from a local checkout:

```bash
helm upgrade --install kubeocto ./charts/kubeocto \
  -n kubeocto-system --create-namespace
```

Override the image repository/tag if hosting in a private registry:

```bash
helm upgrade --install kubeocto ./charts/kubeocto \
  -n kubeocto-system --create-namespace \
  --set image.repository=registry.example.com/kubeocto/kubeocto \
  --set image.tag=v0.4.0
```

Access the embedded Web UI locally via port-forward (or expose `svc/kubeocto-ui:8090` via Ingress / Gateway API `HTTPRoute`):

```bash
kubectl -n kubeocto-system port-forward svc/kubeocto-ui 8090:8090
# Open http://localhost:8090
```

### Kustomize

```bash
kubectl apply -k config/
```

## 5-Minute Quickstart

1. **Install KubeOcto** with Helm above and open the Web UI on `http://localhost:8090` via `kubectl -n kubeocto-system port-forward svc/kubeocto-ui 8090:8090`.
2. **Register your servers** (`ModelServer`) and **deploy a model** (`Model`) via `kubectl` below or using the right slide-over drawers in the Web UI.
3. **Test, benchmark & monitor** using the **Playground** (Single or Side-by-Side A/B), **Benchmarks**, **Jobs Console**, and Prometheus `:8080/metrics`.

### 1. Register your servers (`ModelServer`)

```yaml
apiVersion: kubeocto.io/v1alpha1
kind: ModelServer
metadata:
  name: mac-studio
  namespace: models
spec:
  type: omlx
  syncInterval: 30s
  omlx:
    endpoint: http://omlx.models.svc.cluster.local:8005
    authSecretRef: {name: omlx-auth, key: api_key}
    discoverModels: true
---
apiVersion: kubeocto.io/v1alpha1
kind: ModelServer
metadata:
  name: gpu-1
  namespace: models
spec:
  type: kubernetes
  syncInterval: 30s
  kubernetes:
    nodeName: gpu-node-1
    runtimeClassName: nvidia
    defaultHostNetwork: true
```

### 2. Declare your models (`Model`)

**Apple Silicon oMLX model** (auto-downloads from HuggingFace if not on disk, with optional smoke test reusing server auth):

```yaml
apiVersion: kubeocto.io/v1alpha1
kind: Model
metadata:
  name: qwen3-8b-4bit
  namespace: models
spec:
  engine: omlx
  serverRef: mac-studio
  modelId: Qwen3-8B-4bit
  state: loaded # loaded | on-demand | unloaded
  smokeTest:
    type: chat
  omlx:
    hfRepo: mlx-community/Qwen3-8B-4bit
    pinned: true
    deleteFromDiskOnDelete: false
    settings:
      max_context_window: 32768
```

**Kubernetes vLLM model** (with multi-node fan-out, managed `ClusterIP` Service, smoke test, and auto-rollback):

```yaml
apiVersion: kubeocto.io/v1alpha1
kind: Model
metadata:
  name: qwen3-8b-vllm
  namespace: models
spec:
  engine: vllm
  modelId: Qwen/Qwen3-8B
  serverRefs: [gpu-1]
  state: loaded # loaded (replicas: 1) | unloaded (replicas: 0)
  port: 8000
  service:
    enabled: true # creates ClusterIP Service http://qwen3-8b-vllm.models.svc.cluster.local:8000
  smokeTest:
    type: chat
    prompt: "What is 17*23? Answer with the number only."
    expectContains: "391"
    rollbackOnFailure: true
  kubernetes:
    template:
      spec:
        containers:
          - name: vllm
            image: vllm/vllm-openai:latest
            args: ["--model", "Qwen/Qwen3-8B", "--port", "8000"]
            ports: [{name: http, containerPort: 8000}]
            resources:
              requests:
                memory: 16Gi
```

### 3. Day-2 Operations

```bash
# View all servers, models, caches, and benchmarks across Macs and GPU nodes
kubectl -n models get modelservers,models,mcache,mbench -o wide

# Stop any model (unloads from oMLX memory OR scales K8s Deployment to 0)
kubectl -n models patch model qwen3-8b-vllm --type=merge -p '{"spec":{"state":"unloaded"}}'

# Start / load any model
kubectl -n models patch model qwen3-8b-vllm --type=merge -p '{"spec":{"state":"loaded"}}'

# Scale replicas directly via Kubernetes /scale subresource (HPA / KEDA compatible)
kubectl -n models scale model qwen3-8b-vllm --replicas=2
```

## Documentation

- [Interactive Documentation Site (`docs/index.html`)](https://mickeysh.github.io/kubeocto/) — dark-mode GitHub Pages docs covering architecture, requirements, deployment, `kubectl` + Web UI walkthroughs, benchmarking, and REST API
- [Web UI & REST API Guide](docs/web-ui.md) — embedded dashboard features, Form ↔ Raw YAML sync, Activity & Rollbacks log sidebar, and REST API reference
- [CRD Reference](docs/crds.md) — full schema for `ModelServer`, `Model`, `ModelCache`, `ModelBenchmark`, managed `ClusterIP` Services, KV offload, smoke tests, revisions, and zero-downtime adoption
- [Deployment Guide](docs/deployment.md) — Helm values, OCI chart, Kustomize, networking (`Service` + `EndpointSlice`), exposing the Web UI, RBAC, and upgrades

## Development

```bash
make tidy          # update go.mod / go.sum in Docker
make test          # run Go unit tests in Docker
make helm-lint     # validate Helm chart
make docker-build IMG=ghcr.io/mickeysh/kubeocto:dev
```

## License

Apache-2.0 — see [LICENSE](LICENSE).
