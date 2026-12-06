<p align="center">
  <img src="docs/assets/banner.jpg" alt="KubeOcto — Lightweight AI Inference Fleet Operator" width="100%" />
</p>

# KubeOcto

[![Release](https://img.shields.io/github/v/release/mickeysh/kubeocto?color=2A929D)](https://github.com/mickeysh/kubeocto/releases)
[![CI](https://img.shields.io/github/actions/workflow/status/mickeysh/kubeocto/ci.yml?label=CI)](https://github.com/mickeysh/kubeocto/actions/workflows/ci.yml)
[![Go](https://img.shields.io/badge/Go-1.24-00ADD8?logo=go&logoColor=white)](https://go.dev/)
[![License](https://img.shields.io/badge/License-Apache--2.0-blue.svg)](LICENSE)
[![Docs](https://img.shields.io/badge/Docs-GitHub%20Pages-DF6220)](https://mickeysh.github.io/kubeocto/)

**KubeOcto** is a lightweight, open-source Kubernetes operator (written in Go) for deploying, benchmarking, optimizing, and operating heterogeneous AI inference fleets — **Apple Silicon oMLX** servers and **Kubernetes GPU nodes** running **vLLM, SGLang, NVIDIA NIM, or any containerized inference server** — through six Custom Resource Definitions (`ModelServer`, `Model`, `ModelCache`, `ModelBenchmark`, `ModelOptimization`, `ModelEndpoint`) and an embedded, zero-CDN Web UI.

## Why KubeOcto?

- **One control plane for Macs and GPU nodes:** Inspect, start, stop, configure, and verify both Apple Silicon oMLX models and Kubernetes GPU models via `kubectl get modelservers,models -o wide` or the built-in **Web UI**.
- **Embedded zero-CDN Web UI (`:8090`):** Dark-mode-first dashboard compiled straight into the Go binary (air-gap ready) with full Server & Model CRUD, bidirectional **Form ↔ Raw YAML** syncing, one-click unmanaged oMLX model adoption, live smoke testing, and a clickable **Activity & Rollbacks** sidebar streaming pod container logs and Kubernetes events.
- **Zero agents, zero SSH on Macs:** Because oMLX already exposes an HTTP `/admin/api`, KubeOcto reconciles oMLX hosts directly from inside the cluster — no daemon, no `kubeconfig`, and no inbound cluster access on your Macs.
- **Template-first Kubernetes workloads & managed Services:** Embed standard Kubernetes `PodTemplateSpec` and Deployment metadata directly in a `Model` CR. Fan out one manifest across multiple GPU nodes with `serverRefs`, expose any model with a managed `ClusterIP` `Service` (`spec.service.enabled: true`), adopt existing Deployments with **zero downtime**, and automatically clean up orphaned Deployments when scaling down servers.
- **Built-in smoke tests & automatic rollback:** Run declarative Go HTTP inference checks (`chat`, `embeddings`, `rerank`, `ranking`, `audio_speech`, `models`, `http`) on both **Kubernetes** and **oMLX** models, with automatic rollback to the last-known-good revision on Kubernetes rollout failure or timeout.
- **Managed Cache Volumes (`ModelCache`) & Local NVMe KV Offload:** Allocate or adopt PersistentVolumeClaims (`RWX` for multi-node sharing or `RWO` for node-local NVMe via `local-path-provisioner`, `Retain` reclaim policy by default) with optional HuggingFace Token authentication, live HF Hub typeahead search, disk usage scanning & per-model pruning, pre-warming of weights/datasets/offline pip wheelhouses/kernel caches, and declarative per-server NVMe KV offloading (`spec.kvOffload` / LMCache). Note: node-local NVMe caches & `spec.kvOffload` require a `WaitForFirstConsumer` local StorageClass such as [Rancher `local-path-provisioner`](https://github.com/rancher/local-path-provisioner) (zero external CSI drivers; add GPU taint tolerations to its `helperPod.yaml` ConfigMap for tainted GPU nodes).
- **Pre-Flight Checks, Revision History, Qualification Gates & Live Telemetry (`v0.3.2`–`v0.3.3`):** Validate nodes, taints, PVCs (`WaitForFirstConsumer`-aware), CSINode drivers, and Secrets before rollout with 30s fail-fast mount rollback; gate promotion with automated benchmark **Qualification Gates** (`spec.qualification`) and automatic rollback on regression; browse & revert `Model` spec revisions with inline YAML diffs; and export 9 `kubeocto_*` **Prometheus metrics** on `:8080/metrics` with an included Grafana dashboard & `ServiceMonitor`.
- **Collapsible Sidebar UI, Full-Width A/B Playground & Unified Jobs Console (`v0.3.3`):** Grouped sidebar navigation (`Fleet`, `Test & Tune`, `System`), right slide-over form drawers with full-height YAML editors, silhouette icon row actions, a dedicated **Playground** supporting **Single** & **Side-by-Side (A/B)** SSE streaming (`TTFT` & `tok/s`), a unified **Jobs Console** (K8s `batch/v1` Jobs + in-process benchmarks with multi-container timestamped logs, Stop, and Retry), sanitized **Support Bundle** export (`.tar.gz`), and optional **UI Auth / RBAC** (`none | token | proxy`).
- **KV-Cache Tier Benchmarks, Realistic Workloads, Adaptive Benchmarks UI, Native SGLang & `/scale` Subresource (`v0.3.4`):** Benchmark cold prefill vs. warm shared-prefix retrieval across GPU/CPU/NVMe/NFS cache tiers (`suite: kv-cache`), run RAG/Agent/Coding/Doc/Chat arrival-rate simulations with **SLO Goodput**, custom JSONL datasets, and energy/cost-per-1M-tokens (`suite: workload`), offload raw results to S3-compatible storage (SigV4), execute pluggable external runner Jobs (`suite: custom-runner`), explore heterogeneous runs in a **Suite-Aware Adaptive Benchmarks Table & Compare UI** (`All` / `Perf & Quality` / `KV-Cache Tiers` / `Workloads / SLO` / `Scheduled`), deploy & scrape **native SGLang** via capability-based engine drivers (`GET /api/v1/drivers`), and autoscale `Model` CRs with standard Kubernetes `kubectl scale` / HPA / KEDA via `/scale`.
- **Automated `ModelOptimization`, `ModelEndpoint` Routing, Kubernetes COSI Reports & Overview Homepage (`v0.3.5`):** Sweep Kubernetes GPU flags (isolated trial Deployments with auto-tolerated node taints & isolated ports) or Apple Silicon **oMLX** settings (with automatic snapshot & restore) to find Pareto-optimal configs and promote winners as tracked `Model` revisions (`ModelOptimization` / `mopt`); map logical model aliases to weighted healthy backends & fallbacks for LiteLLM ConfigMaps or Gateway API `HTTPRoute`s (`ModelEndpoint` / `mep`); auto-upload self-contained **HTML + JSON** benchmark reports via **Kubernetes COSI (`BucketClaim`/`BucketAccess`)** or S3 Secrets; and start on a dedicated **Overview** homepage with KPIs, active/latest jobs, fleet server tiles, and recent activity while keeping sub-pages clean and KPI-free.
- **Model Benchmarking, Scheduled Runs & Side-by-Side Comparison (`ModelBenchmark`):** Run repeatable streaming performance sweeps, Field Reports (Domain-Split C1, MTP telemetry, salted long-context cold prefill & multi-key retrieval), 50-case air-gap-safe quality suites, official EleutherAI `lm-eval` Jobs, or **cron-scheduled recurring benchmarks** (`spec.schedule` + `historyLimit`). Compare runs on Pareto scatter plots, baseline delta matrices, and prompt output diffs, and export landscape **PDF reports**.

## Architecture

```
                     ┌──────────────────────────────────────────────────────────┐
                     │                    Kubernetes Cluster                    │
                     │                                                          │
  Browser / Web UI ──┼─► :8090 Embedded UI, A/B Playground, Jobs & REST API     │
  Prometheus ────────┼─► :8080 /metrics (kubeocto_* gauges + ServiceMonitor)    │
  kubectl / GitOps ──┼─► ModelServer · Model · ModelCache · ModelBenchmark · ModelOptimization · ModelEndpoint
                     │         │                                                │
                     │         ▼                                                │
                     │   kubeocto (--mode=all | operator | api)                 │
                     │    ├── omlx driver ──────────────────────────────────────┼──► Apple Silicon Mac (oMLX)
                     │    ├── kubernetes driver ────────────────────────────────┼──► GPU Nodes (vLLM / SGLang / NIM / custom)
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
  --version 0.3.5 \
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
  --set image.tag=v0.3.5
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
