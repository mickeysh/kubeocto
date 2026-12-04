<p align="center">
  <img src="docs/assets/banner.jpg" alt="KubeOcto — Lightweight AI Inference Fleet Operator" width="100%" />
</p>

# KubeOcto

**KubeOcto** is a lightweight, open-source Kubernetes operator (written in Go) for managing heterogeneous AI inference fleets — **Apple Silicon oMLX** servers and **Kubernetes GPU nodes** running **vLLM, NVIDIA NIM, or any containerized inference server** — through one unified pair of Custom Resource Definitions (CRDs).

## Why KubeOcto?

- **One control plane for Macs and GPU nodes:** Inspect, start, stop, configure, and verify both Apple Silicon oMLX models and Kubernetes GPU models with `kubectl get modelservers,models -o wide`.
- **Zero agents, zero SSH on Macs:** Because oMLX already exposes an HTTP `/admin/api`, KubeOcto reconciles oMLX hosts directly from inside the cluster — no daemon, no `kubeconfig`, and no inbound cluster access on your Macs.
- **Template-first Kubernetes workloads:** Embed standard Kubernetes `PodTemplateSpec` and Deployment metadata directly in a `Model` CR. Fan out one manifest across multiple GPU nodes with `serverRefs`, update labels/annotations without restarting pods, and adopt existing Deployments with **zero downtime**.
- **Built-in smoke tests & automatic rollback:** Run declarative Go HTTP inference checks (`chat`, `embeddings`, `rerank`, `ranking`, `audio_speech`, `models`, `http`) after every rollout and automatically roll back to the last-known-good revision on failure or rollout timeout.

## Architecture

```
                     ┌──────────────────────────────────────┐
                     │          Kubernetes Cluster          │
                     │                                      │
  kubectl / GitOps ──┼─► ModelServer + Model CRDs           │
                     │         │                            │
                     │         ▼                            │
                     │   kubeocto-controller (Go)           │
                     │    ├── omlx driver ──────────────────┼──► HTTP /admin/api ──► Apple Silicon Mac (oMLX)
                     │    └── kubernetes driver             │         (via Service + EndpointSlice)
                     │         ├── apps/v1 Deployments ─────┼──► GPU Nodes (vLLM / NIM / containers)
                     │         └── HTTP Smoke Runner        │
                     │             (auto-rollback on fail)  │
                     └──────────────────────────────────────┘
```

## Installation

### Helm (Recommended)

```bash
helm upgrade --install kubeocto ./charts/kubeocto \
  -n kubeocto-system --create-namespace
```

Override the image repository/tag if hosting in a private registry:

```bash
helm upgrade --install kubeocto ./charts/kubeocto \
  -n kubeocto-system --create-namespace \
  --set image.repository=registry.example.com/kubeocto/kubeocto \
  --set image.tag=v0.2.1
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

**Apple Silicon oMLX model** (auto-downloads from HuggingFace if not on disk):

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
  omlx:
    hfRepo: mlx-community/Qwen3-8B-4bit
    pinned: true
    deleteFromDiskOnDelete: false
    settings:
      max_context_window: 32768
```

**Kubernetes vLLM model** (with multi-node fan-out + smoke test + auto-rollback):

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

- [CRD Reference](docs/crds.md) — full schema for `ModelServer`, `Model`, smoke tests, rollback, and zero-downtime adoption
- [Deployment Guide](docs/deployment.md) — Helm values, Kustomize, networking (`Service` + `EndpointSlice`), RBAC, and upgrades

## Development

```bash
make tidy          # update go.mod / go.sum in Docker
make test          # run Go unit tests in Docker
make helm-lint     # validate Helm chart
make docker-build IMG=ghcr.io/kubeocto/kubeocto:dev
```

## License

Apache-2.0 — see [LICENSE](LICENSE).
