<p align="center">
  <img src="docs/assets/banner.jpg" alt="KubeOcto — Lightweight AI Inference Fleet Operator" width="100%" />
</p>

# KubeOcto

**KubeOcto** is a lightweight, open-source Kubernetes operator (written in Go) for managing heterogeneous AI inference fleets — **Apple Silicon oMLX** servers and **Kubernetes GPU nodes** running **vLLM, NVIDIA NIM, or any containerized inference server** — through one unified pair of Custom Resource Definitions (CRDs) and an embedded, zero-CDN Web UI.

## Why KubeOcto?

- **One control plane for Macs and GPU nodes:** Inspect, start, stop, configure, and verify both Apple Silicon oMLX models and Kubernetes GPU models via `kubectl get modelservers,models -o wide` or the built-in **Web UI**.
- **Embedded zero-CDN Web UI (`:8090`):** Dark-mode-first dashboard compiled straight into the Go binary (air-gap ready) with full Server & Model CRUD, bidirectional **Form ↔ Raw YAML** syncing, one-click unmanaged oMLX model adoption, live smoke testing, and a clickable **Activity & Rollbacks** sidebar streaming pod container logs and Kubernetes events.
- **Zero agents, zero SSH on Macs:** Because oMLX already exposes an HTTP `/admin/api`, KubeOcto reconciles oMLX hosts directly from inside the cluster — no daemon, no `kubeconfig`, and no inbound cluster access on your Macs.
- **Template-first Kubernetes workloads & managed Services:** Embed standard Kubernetes `PodTemplateSpec` and Deployment metadata directly in a `Model` CR. Fan out one manifest across multiple GPU nodes with `serverRefs`, expose any model with a managed `ClusterIP` `Service` (`spec.service.enabled: true`), adopt existing Deployments with **zero downtime**, and automatically clean up orphaned Deployments when scaling down servers.
- **Built-in smoke tests & automatic rollback:** Run declarative Go HTTP inference checks (`chat`, `embeddings`, `rerank`, `ranking`, `audio_speech`, `models`, `http`) on both **Kubernetes** and **oMLX** models, with automatic rollback to the last-known-good revision on Kubernetes rollout failure or timeout.
- **Managed Cache Volumes (`ModelCache`) & Local NVMe KV Offload:** Allocate or adopt PersistentVolumeClaims (`RWX` for multi-node sharing or `RWO` for node-local NVMe via `local-path-provisioner`, `Retain` reclaim policy by default) with optional HuggingFace Token authentication, live HF Hub typeahead search, disk usage scanning & per-model pruning, pre-warming of weights/datasets/offline pip wheelhouses/kernel caches, and declarative per-server NVMe KV offloading (`spec.kvOffload` / LMCache). Note: node-local NVMe caches & `spec.kvOffload` require a `WaitForFirstConsumer` local StorageClass such as [Rancher `local-path-provisioner`](https://github.com/rancher/local-path-provisioner) (zero external CSI drivers; add GPU taint tolerations to its `helperPod.yaml` ConfigMap for tainted GPU nodes).
- **Pre-Flight Checks, Revision History, Playground & Live Telemetry (`v0.3.2`):** Validate nodes, taints, PVCs (`WaitForFirstConsumer`-aware), CSINode drivers, and Secrets before rollout with 30s fail-fast mount rollback; browse & revert `Model` spec revisions with inline YAML diffs; test any model via streaming SSE Playground (`TTFT` & `tok/s`); and monitor live node free memory and vLLM/oMLX sparklines (`KV%`, `tok/s`, `Queue`).
- **Model Benchmarking & Side-by-Side Comparison (`ModelBenchmark`):** Run repeatable streaming performance sweeps (TTFT p50/p95, TPOT, `c=1/4/8` throughput, `tok/s per GiB`), 50-case air-gap-safe deterministic quality suites across 7 categories (Reasoning, Coding, JSON/Tools, Instruction Following, RAG Faithfulness, Knowledge MCQ, Long-Context Needle-in-Haystack — with a `>= 2048`-token reasoning budget floor), or official EleutherAI `lm-eval` K8s Jobs (`--gen_kwargs max_gen_toks=2048`). Persist results as CRDs (with instant cancellation on delete), compare models & hardware on a Pareto scatter plot, baseline delta matrix, and prompt-by-prompt output diff, and export a full landscape **PDF report** containing all 4 Pareto views, the comparison matrix, and every prompt diff.

## Architecture

```
                     ┌──────────────────────────────────────────────┐
                     │              Kubernetes Cluster              │
                     │                                              │
  Browser / Web UI ──┼─► :8090 Embedded UI & REST API               │
  kubectl / GitOps ──┼─► ModelServer + Model CRDs                   │
                     │         │                                    │
                     │         ▼                                    │
                     │   kubeocto-controller (Go)                   │
                     │    ├── omlx driver ──────────────────────────┼──► HTTP /admin/api ──► Apple Silicon Mac (oMLX)
                     │    │    └── HTTP Smoke Runner                │         (via Service + EndpointSlice)
                     │    └── kubernetes driver                     │
                     │         ├── apps/v1 Deployments ─────────────┼──► GPU Nodes (vLLM / NIM / containers)
                     │         ├── core/v1 ClusterIP Services       │
                     │         ├── vLLM /metrics KV% scraper        │
                     │         └── HTTP Smoke Runner (auto-rollback)│
                     └──────────────────────────────────────────────┘
```

## Installation

### Helm (Recommended)

Install directly from the OCI chart on GHCR:

```bash
helm upgrade --install kubeocto oci://ghcr.io/mickeysh/charts/kubeocto \
  --version 0.3.0 \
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
  --set image.tag=v0.3.0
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

## Quickstart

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
# View all servers and models across Macs and GPU nodes
kubectl -n models get modelservers,models -o wide

# Stop any model (unloads from oMLX memory OR scales K8s Deployment to 0)
kubectl -n models patch model qwen3-8b-vllm --type=merge -p '{"spec":{"state":"unloaded"}}'

# Start / load any model
kubectl -n models patch model qwen3-8b-vllm --type=merge -p '{"spec":{"state":"loaded"}}'
```

## Documentation

- [Interactive Documentation Site (`docs/index.html`)](https://mickeysh.github.io/kubeocto/) — dark-mode GitHub Pages docs covering architecture, requirements, deployment, `kubectl` + Web UI walkthroughs, benchmarking, and REST API
- [Web UI & REST API Guide](docs/web-ui.md) — embedded dashboard features, Form ↔ Raw YAML sync, Activity & Rollbacks log sidebar, and REST API reference
- [CRD Reference](docs/crds.md) — full schema for `ModelServer`, `Model`, managed `ClusterIP` Services, smoke tests (Kubernetes & oMLX), rollback, and zero-downtime adoption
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
