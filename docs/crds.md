# KubeOcto CRD Reference (`kubeocto.io/v1alpha1`)

KubeOcto defines six namespaced Custom Resource Definitions: **`ModelServer`** (`msrv`), **`Model`** (`mdl`), **`ModelCache`** (`mcache`), **`ModelBenchmark`** (`mbench`), **`ModelOptimization`** (`mopt`), and **`ModelEndpoint`** (`mep`).

---

## `ModelServer` (`modelservers.kubeocto.io`)

Represents an inference host in the fleet.

### Spec Fields

| Field | Type | Required | Description |
|---|---|---|---|
| `spec.type` | `omlx` \| `tensorfold` \| `kubernetes` | Yes | Server driver type (`tensorfold` added in `v0.3.9` for agentless remote / Apple Silicon TensorFold hosts) |
| `spec.syncInterval` | duration string | No | Reconciliation poll interval (default `30s`, minimum `5s`) |
| `spec.omlx.endpoint` | string | When `type: omlx` | Base HTTP URL of the oMLX server |
| `spec.omlx.authSecretRef` | `{name, key}` | No | Secret in same namespace holding the oMLX admin/inference API key |
| `spec.omlx.hfTokenSecretRef` | `{name, key}` | No | Optional Secret holding a HuggingFace token for gated repos |
| `spec.omlx.discoverModels` | bool | No | Report models on the server without a matching `Model` CR in `status.unmanagedModels` |
| `spec.omlx.globalSettings` | object | No | Arbitrary `/admin/api/global-settings` fields applied when `metadata.generation` changes |
| `spec.tensorfold.endpoint` | string | When `type: tensorfold` | Base HTTP URL of the remote TensorFold server (e.g., `http://mac-studio:8080`) |
| `spec.tensorfold.authSecretRef` | `{name, key}` | No | Optional Secret in same namespace holding a Bearer token for TensorFold |
| `spec.tensorfold.discoverModels` | bool | No | Report models served on `/v1/models` without a matching `Model` CR in `status.unmanagedModels` |
| `spec.kubernetes.nodeName` | string | When `type: kubernetes` | Kubernetes Node name (`kubernetes.io/hostname`) |
| `spec.kubernetes.runtimeClassName` | string | No | Default `runtimeClassName` (e.g., `nvidia`) injected if unset on `Model` |
| `spec.kubernetes.defaultHostNetwork` | bool | No | Default `hostNetwork` injected if unset on `Model` |

### Status & Printer Columns

`kubectl get modelservers` displays `TYPE`, `ADDRESS`, `PHASE`, `LOADED`, `TOTAL`, `MEMORY`, `AGE`.

---

## `Model` (`models.kubeocto.io`)

Declares a model managed on one or more `ModelServer`s.

### Common Spec Fields

| Field | Type | Required | Description |
|---|---|---|---|
| `spec.backend` | `kubernetes` \| `kserve` | No | Kubernetes workload backend (`v0.4.0`): `kubernetes` (default native unified Deployment) or `kserve` (`InferenceService` / `LLMInferenceService`) |
| `spec.engine` | string | No | Engine driver (`omlx`, `vllm`, `sglang`, `tensorfold`, `nim`, `container`) |
| `spec.modelId` | string | Yes | Served model ID (oMLX model ID or OpenAI `/v1` model ID) |
| `spec.serverRef` | string | One of `serverRef`/`serverRefs` | Single target `ModelServer` name |
| `spec.serverRefs` | `[]string` | One of `serverRef`/`serverRefs` | One or more target `ModelServer` names (same `spec.type`) |
| `spec.state` | `loaded` \| `on-demand` \| `unloaded` | No | Desired state. Default: `loaded` (kubernetes) or `on-demand` (omlx) |
| `spec.replicas` | `*int32` | No | Desired replica count per managed Deployment (`v0.3.4`). Exposed via the Kubernetes `/scale` subresource (`status.replicas`, `status.selector`) for `kubectl scale model` and HPA/KEDA autoscaling |
| `spec.port` | int32 | No | HTTP port for smoke tests and managed Services (auto-detected from container ports if omitted) |

### Managed Kubernetes Service (`spec.service`)

Optional managed `core/v1` `Service` for Kubernetes-backed models, load-balancing across all servers in `spec.serverRefs`.

| Field | Type | Default | Description |
|---|---|---|---|
| `enabled` | bool | `false` | When `true`, creates/reconciles a `Service`. Setting `false` or omitting deletes only KubeOcto-managed Services |
| `name` | string | `metadata.name` (dots replaced with `-`) | Custom Service name (DNS-1035 safe) |
| `type` | `ServiceType` | `ClusterIP` | Kubernetes Service type (`ClusterIP`, `NodePort`, `LoadBalancer`) |
| `port` | int32 | `spec.port` | Exposed Service port |
| `targetPort` | int32 | `spec.port` | Container target port |
| `annotations` | `map[string]string` | nil | Additional annotations stamped on the managed Service |

#### Zero-Downtime Pod Selection
- **New Deployments:** KubeOcto stamps `kubeocto.io/model: <model-name>` on every pod template and selects by it.
- **Pre-existing Adopted Deployments:** Single-server Deployments reuse their existing `spec.selector.matchLabels`; multi-server adopted Deployments either share a common pod label or have `kubeocto.io/model: <model-name>` patched onto live pods in-place — giving instant Service Endpoints with **zero pod restarts**.
- When active, `status.serviceEndpoint` reports the full in-cluster URL (e.g., `http://my-model.models.svc.cluster.local:8000`).

### oMLX Driver (`spec.omlx`)

| Field | Type | Default | Description |
|---|---|---|---|
| `hfRepo` | string | `""` | HuggingFace repo ID; triggers `POST /admin/api/hf/download` if model is not on disk |
| `pinned` | `*bool` | nil | Pin/unpin model in oMLX memory (forced `false` when `state: unloaded`) |
| `settings` | object | nil | Arbitrary `PUT /admin/api/models/{id}/settings` payload (applied on generation change) |
| `deleteFromDiskOnDelete` | bool | `false` | Safety guard: if `true`, deletes weights via `DELETE /admin/api/hf/models/{id}` when CR is deleted |
| `unloadOnDelete` | bool | `false` | If `true`, unloads model from memory when CR is deleted |

### TensorFold Driver (`spec.tensorfold`, `v0.3.9`)

Used with `spec.engine: tensorfold` on either a Kubernetes GPU/Thor `ModelServer` (runs `tensorfold serve` on port `8080` with Prometheus `/metrics` scraping including TensorFold v1.4.4 native metrics) or an agentless remote / Apple Silicon `type: tensorfold` `ModelServer` (observes `/health`, `/v1/models`, and `/metrics` for discovery, smoke tests, benchmarks, telemetry, and Playground).

| Field | Type | Default | Description |
|---|---|---|---|
| `modelPath` | string | `""` | Optional local model path or HuggingFace repo ID passed to `tensorfold serve` |
| `contextLength` | int | `0` | Optional `--context` length override |
| `parallel` | int | `0` | Optional `--parallel` concurrency slot override |
| `extraArgs` | `[]string` | nil | Additional CLI flags forwarded to `tensorfold serve` |

### Kubernetes Driver (`spec.kubernetes`)

| Field | Type | Default | Description |
|---|---|---|---|
| `placementMode` | `unified` \| `per-server` | `unified` (`v0.4.0`) | `unified` creates 1 multi-replica Deployment across selected `serverRefs` (`nodeAffinity` + `podAntiAffinity`); `per-server` creates 1 Deployment per server (auto-preserved for existing `v0.3.x` Deployments) |
| `deploymentNames` | `map[string]string` | `<model>` or `<model>-<server>` | Per-`ModelServer` override for the generated Deployment name (forces `per-server` mode) |
| `deploymentMetadata` | `{labels, annotations}` | nil | Stamped onto managed Deployments without restarting pods |
| `strategy` | `DeploymentStrategy` | `Recreate` | Deployment rollout strategy |
| `template` | `PodTemplateSpec` | Required | Standard Kubernetes Pod template; KubeOcto injects `kubernetes.io/hostname`, `app=<deployment>`, and `kubeocto.io/model=<model>` |
| `rolloutTimeout` | duration string | `25m` | Max wait for a rollout before triggering rollback (already-known-good revisions are protected from transient `NodeNotReady` dips) |
| `provenance` | `{hfRevision, imageDigest}` | nil | Optional GitOps pinning (`v0.3.6`): pins container image to `@sha256:...` and injects `HF_REVISION` / `--revision` for vLLM & SGLang |

#### Zero-Downtime Adoption & Orphan Cleanup
If a `Deployment` with the target name already exists and lacks the `kubeocto.io/spec-hash` annotation, KubeOcto:
1. Records the live `PodTemplateSpec` in `kubeocto.io/last-good-template`.
2. Stamps `kubeocto.io/spec-hash` and syncs `deploymentMetadata` without modifying `spec.template` — causing **zero pod restarts**.
3. Runs any configured `smokeTest` to validate the live instance.

Any subsequent edit to `spec.kubernetes.template` changes the hash and triggers a normal rollout + smoke test + automatic rollback if unhealthy. Removing a server from `spec.serverRefs` automatically deletes its orphaned KubeOcto-managed Deployment.

### KServe Driver (`spec.kserve`, `v0.4.0`)

Used when `spec.backend: kserve` on Kubernetes `ModelServer`s. Uses unstructured dynamic client calls (`serving.kserve.io`) with zero KServe Go module dependencies and graceful degradation when KServe CRDs are not installed.

| Field | Type | Default | Description |
|---|---|---|---|
| `kind` | `InferenceService` \| `LLMInferenceService` | `InferenceService` | Reconciles `serving.kserve.io/v1beta1 InferenceService` or `v1alpha2`/`v1alpha1 LLMInferenceService` (`llm-d` + `InferencePool`) |
| `runtime` | string | `""` | Optional `ClusterServingRuntime` / `ServingRuntime` name (e.g., `thor-vllm`) |
| `storageUri` | string | `""` | Optional model URI (`hf://`, `pvc://`, `s3://`; auto-derived from `spec.cacheRef` when omitted) |
| `deploymentMode` | string | `Standard` | KServe deployment mode annotation (`Standard` / RawDeployment or `Serverless`) |
| `minReplicas` / `maxReplicas` | `*int32` | `len(serverRefs)` | KServe autoscaling bounds (`0` when `state: unloaded`) |
| `llm` | `{gatewayName, gatewayNamespace, inferencePoolName, enableRouter}` | nil | Optional `LLMInferenceService` Gateway API + `llm-d` EPP router settings |
| `adoptExisting` | `{name, observeOnly}` | nil | Attach in observe-only mode to an externally/GitOps-managed KServe CR without mutating its spec |
| `predictorTemplate` | `PodTemplateSpec` | nil | Optional custom container/pod overrides (auto-enforces `limits.memory >= requests.memory` for KServe webhook compatibility) |

### Declarative Smoke Tests & Auto-Rollback (`spec.smokeTest`)

Works on both **Kubernetes** and **oMLX** models:
- **Kubernetes models:** Runs after rollout readiness; automatically rolls back to `kubeocto.io/last-good-template` on failure or rollout timeout when `rollbackOnFailure: true`.
- **oMLX models:** Automatically runs once per generation when `state: loaded` (skipped for `on-demand` / `unloaded` so idle models stay unloaded in unified memory), reusing `ModelServer.spec.omlx.authSecretRef` if `smokeTest.authSecretRef` is omitted. Can also be triggered on demand from the Web UI.

| Field | Type | Description |
|---|---|---|
| `type` | enum | `chat`, `embeddings`, `rerank`, `ranking`, `audio_speech`, `models`, `http` |
| `path` | string | Optional endpoint path override (defaults to `/health` for `http`) |
| `prompt`, `maxTokens` | string, int | Parameters for `chat` |
| `input` | string | Input text for `embeddings` or `audio_speech` |
| `query`, `documents` | string, `[]string` | Inputs for `rerank` or `ranking` |
| `expectContains` | string | Substring required in `chat` or `http` response |
| `expectEmbeddingDim` | int | Exact vector dimension required for `embeddings` |
| `expectMinBytes` | int | Minimum byte length for `audio_speech` |
| `timeout` | duration string | HTTP timeout (default `60s`) |
| `authSecretRef` | `{name, key}` | Optional Secret for `Authorization: Bearer <token>` (auto-falls back to `ModelServer` auth for oMLX) |
| `rollbackOnFailure` | `*bool` | Defaults to `true`. Restores `kubeocto.io/last-good-template` on Kubernetes rollout failure and sets `phase: RolledBack` |

### Status & Printer Columns

- **Live Telemetry:** `status.size` (oMLX weight size or Kubernetes `resources.requests.memory`), `status.kvCacheUsage` (live `vllm:kv_cache_usage_perc` scraped from vLLM `/metrics`), `status.smokeStatus`, and `status.serviceEndpoint`.
- Default (`kubectl get models`): `ENGINE`, `MODELID`, `DESIRED`, `PHASE`, `READY`, `SMOKE`, `SIZE`, `KV%`, `AGE`
- Wide (`kubectl get models -o wide`): adds `SERVERS` and `MESSAGE`

---

## `ModelBenchmark` (`modelbenchmarks.kubeocto.io`)

Runs and persists repeatable performance and quality benchmarks against any `Model` managed by KubeOcto (`kubectl get mbench`).

### Spec Fields

| Field | Type | Required | Description |
|---|---|---|---|
| `spec.modelRef` | string | Yes | Target `Model` CR name in the same namespace |
| `spec.serverRef` | string | No | Pin to a specific `ModelServer` when the model spans multiple servers |
| `spec.suite` | `standard` \| `deep` \| `field-report` \| `full-qualification` \| `kv-cache` \| `workload` \| `lm-eval` \| `custom-runner` \| `perf` \| `quality` \| `quick` | No | Preset suite (default: `standard`; `kv-cache` benchmarks cold vs. warm shared-prefix retrieval across cache tiers; `workload` runs arrival-rate SLO Goodput profiles; `custom-runner` launches a pluggable external runner Job) |
| `spec.tag` | string | No | Optional user tag/note (e.g. `mlx-4bit`, `vllm-fp8`) for comparing configs |
| `spec.performance.concurrency` | `[]int` | No | Concurrency levels to sweep (default: `[1, 4, 8]`) |
| `spec.performance.promptTokens` | int | No | Approximate prompt length in tokens (default: `512`) |
| `spec.performance.outputTokens` | int | No | `max_tokens` per request (default: `256`) |
| `spec.performance.requestsPerLevel` | int | No | Requests per concurrency level (default: `4`) |
| `spec.performance.warmupRequests` | int | No | Unmeasured warmup requests (default: `1`) |
| `spec.quality.depth` | `quick` \| `standard` \| `deep` | No | Built-in quality depth (~11 / ~26 / ~50 cases); enforces a `>= 2048`-token output floor so reasoning/thinking models finish before emitting their final answer |
| `spec.quality.categories` | `[]string` | No | Subset of `reasoning`, `coding`, `json`, `instruction`, `rag`, `knowledge`, `needle` (default: all 7) |
| `spec.quality.contextLengths` | `[]int` | No | Context lengths for Needle-in-Haystack tests (default: `[4096, 16384]`) |
| `spec.lmEval.tasks` | `[]string` | No | Official generative `lm-eval` tasks (`gsm8k`, `ifeval`, `bbh_cot_zeroshot`, `mmlu_flan_cot_zeroshot`, `minerva_math`, `gpqa_diamond_cot_zeroshot`); runs with `num_concurrent=8`, `max_retries=3`, and `--gen_kwargs "max_gen_toks=<maxGenToks>"` |
| `spec.lmEval.limit` | int | No | Samples per task/subtask (default: `50`; `0` = full dataset) |
| `spec.lmEval.maxGenToks` | int | No | `--gen_kwargs max_gen_toks` generation budget (default: `4096` for verbose reasoning models) |
| `spec.lmEval.image` | string | No | Runner image for `lm-eval` Job (default: `python:3.11-slim`) |
| `spec.lmEval.cachePVC` | string | No | Optional PVC mounted at `/cache/huggingface` to cache HuggingFace datasets |
| `spec.lmEval.includePerf` | `*bool` | No | Also run KubeOcto's streaming perf sweep alongside `lm-eval` (default: `true`) |
| `spec.authSecretRef` | `{name, key}` | No | Optional Bearer token override; auto-reuses `Model.spec.smokeTest.authSecretRef` or `ModelServer.spec.omlx.authSecretRef` when omitted |
| `spec.timeout` | duration string | No | Total benchmark timeout (default: `15m` for built-in suites, `2h` for `lm-eval`). Deleting a running `ModelBenchmark` immediately cancels in-flight requests and garbage-collects any owned `lm-eval` Job. |
| `spec.runner.artifactUpload` | `{endpoint, bucket, prefix, region, saveTelemetry, telemetryFormat, credentialsSecretRef}` | No | Optional per-benchmark S3/COSI report & per-request telemetry offload (`v0.3.6`: `telemetryFormat` defaults to `parquet`, also supports `jsonl`; populates `status.artifacts.telemetryURI`) |

### Status & Printer Columns

`ModelBenchmark.status` persists `hardware` snapshot (server, engine, hardware label, memory GiB, endpoint, auth source), `performance` (`singleStreamTokPerSec`, `peakTokPerSec`, `ttftP50Ms`, `ttftP95Ms`, `tpotP50Ms`, `efficiencyTokPerSecPerGiB`, per-concurrency `levels`), and `quality` (`overallScore`, per-category scores, and per-case prompt/response outputs).

`kubectl get modelbenchmarks` (`mbench`) displays `MODEL`, `SERVER`, `SUITE`, `PHASE`, `QUALITY`, `DECODE(T/S)`, `PEAK(T/S)`, `TTFT(MS)`, `AGE`.

---

## `ModelCache` (`modelcaches.kubeocto.io`)

Allocates or adopts a PersistentVolumeClaim (`kubectl get mcache`) for caching HuggingFace model weights, `lm-eval` datasets & offline pip wheelhouses, and GPU kernel caches (`TRITON_CACHE_DIR`, `VLLM_CACHE_ROOT`, `FLASHINFER_WORKSPACE_BASE`).

### Spec Fields

| Field | Type | Required | Description |
|---|---|---|---|
| `spec.backend` | `pvc` \| `kserve-localmodelcache` | No | Storage backend (`v0.4.0`): `pvc` (default) or `kserve-localmodelcache` (reconciles KServe `LocalModelCache` CRs for node-local NVMe pre-caching) |
| `spec.kserveLocalModel` | `{sourceModelUri, modelSize, nodeGroups}` | When `backend: kserve-localmodelcache` | KServe `LocalModelCache` spec; surfaces per-node download copy readiness (`available/total`) in `status` |
| `spec.storage.size` | quantity string | Conditional | PVC size to allocate (e.g., `200Gi`, `500Gi`); required unless `existingPVC` is set |
| `spec.storage.storageClassName` | string | No | Kubernetes `StorageClass` name (uses cluster default when omitted) |
| `spec.storage.accessModes` | `[]string` | No | PVC access modes (default: `["ReadWriteMany"]`; use `ReadWriteOnce` for single-node NVMe) |
| `spec.storage.existingPVC` | string | No | Adopt an existing PVC in the same namespace instead of creating one (adopted PVCs are never deleted) |
| `spec.storage.reclaimPolicy` | `Retain` \| `Delete` | No | Whether a KubeOcto-created PVC is kept (`Retain`, **default**) or deleted (`Delete`) when this `ModelCache` CR is deleted |
| `spec.hfTokenSecretRef` | `{name, key}` | No | Optional Secret containing `HF_TOKEN` for gated repos and faster Xet (`HF_XET_HIGH_PERFORMANCE`) pulls |
| `spec.contents.models` | `[]string` | No | HuggingFace `org/repo` model IDs to pre-warm into `/cache/huggingface/hub` |
| `spec.contents.datasets` | `[]string` | No | HuggingFace / `lm-eval` dataset IDs to pre-warm into `/cache/huggingface/datasets` |
| `spec.contents.cacheLmEvalWheels` | bool | No | Pre-download `lm-eval[api,ifeval,math]` wheels into `/cache/pip/wheels` for fast offline benchmark startup |
| `spec.contents.includeKernels` | `*bool` | No | Prepare `/cache/kernels` subdirectories for Triton, vLLM, FlashInfer, TorchInductor, and CUDA (default: `true`) |
| `spec.prewarm.auto` | bool | No | Automatically run a pre-warm `batch/v1 Job` once the PVC binds (default: `false`) |
| `spec.prewarm.triggerNonce` | string | No | Bump to trigger an on-demand pre-warm Job |

### Attaching to `Model` & `ModelBenchmark` (`spec.cacheRef`)

Set `spec.cacheRef.name` on any Kubernetes `Model` or `ModelBenchmark` to mount the `ModelCache` PVC, inject `HF_HOME` / kernel cache env vars, and inject `HF_TOKEN` via `secretKeyRef`. `Model.spec.sourceRepo` can optionally be set when container args use a local path so the UI can auto-detect the HuggingFace repo ID for pre-warming.

---

## 5. Continuous Qualification Gates (`Model.spec.qualification`, `v0.3.3`)

Gate Kubernetes `Model` promotions on an automated `ModelBenchmark` compared against a pinned baseline:

```yaml
spec:
  qualification:
    enabled: true
    suite: quick                         # quick | perf | quality | standard | field-report | full-qualification
    baselineBenchmarkRef: qwen-baseline  # completed ModelBenchmark in the same namespace
    rollbackOnFailure: true              # automatically rolls back Deployments on regression (default: true)
    thresholds:
      maxTTFTRegressionPercent: 15       # max allowable p95 TTFT increase vs baseline (default: 15%)
      maxThroughputRegressionPercent: 10 # max allowable tok/s drop vs baseline (default: 10%)
      maxQualityRegressionPercent: 2     # max allowable quality score drop in pp vs baseline (default: 2pp)
```

Verdicts are recorded in `status.qualification` (`Pending` | `Running` | `Qualified` | `Failed`) and stamped onto `status.revisions[].outcome`.

---

## 6. Scheduled Benchmarks (`ModelBenchmark.spec.schedule`, `v0.3.3`)

Turn any `ModelBenchmark` into a recurring UTC cron template that spawns timestamped child runs and prunes completed children beyond `historyLimit` (default `5`):

```yaml
apiVersion: kubeocto.io/v1alpha1
kind: ModelBenchmark
metadata:
  name: qwen-nightly
  namespace: models
spec:
  modelRef: qwen4-35b-a3b
  suite: field-report
  schedule: "0 3 * * *"   # 5-field UTC cron or @hourly / @daily / @weekly
  historyLimit: 5
```

---

## 7. KV-Cache Tier Benchmarks (`suite: kv-cache`, `v0.3.4`)

Measures cold prefill TTFT vs. warm shared-prefix retrieval TTFT, speedup factor, prefill saved %, and effective retrieval bandwidth (`tok/s`) across configurable context lengths and cache tiers (`gpu-hbm`, `cpu-ram`, `local-nvme`, `shared-nfs`):

```yaml
apiVersion: kubeocto.io/v1alpha1
kind: ModelBenchmark
metadata:
  name: gemma4-kv-nvme
  namespace: models
spec:
  modelRef: gemma4-26b
  serverRef: gpu-1
  suite: kv-cache
  kvCache:
    tierLabel: local-nvme
    contextLengths: [8192, 16384, 32768]
    warmIterations: 2
    outputTokens: 64
```

Results are stored in `status.kvCache` (`tierLabel`, `avgSpeedupFactor`, `avgPrefillSavedPct`, `peakRetrievalTokPerSec`, and per-context `points[]`).

---

## 8. Realistic Workload Profiles & SLO Goodput (`suite: workload`, `v0.3.4`)

Replays realistic prompt/output distributions (`rag`, `agent`, `coding`, `doc-processing`, `chat`) at a target arrival rate (`req/s`) and computes **SLO Goodput** (requests/s meeting both TTFT and TPOT SLOs), SLO compliance %, TTFT/TPOT p50/p95, and optional energy (`J/tok`) & cost (`$/1M output tokens`):

```yaml
apiVersion: kubeocto.io/v1alpha1
kind: ModelBenchmark
metadata:
  name: qwen-rag-slo
  namespace: models
spec:
  modelRef: qwen4-35b-a3b
  suite: workload
  workload:
    profile: rag                # rag | agent | coding | doc-processing | chat
    arrivalRateRPS: 1.5
    totalRequests: 24
    ttftSLOMs: 2000
    tpotSLOMs: 50
    datasetConfigMapRef: ""     # optional ConfigMap containing prompts.jsonl
    gpuWattsEstimate: 350       # optional power estimate for J/tok
    hourlyCostUSD: 2.50         # optional instance rate for $/1M output tokens
```

Results are persisted in `status.workload`.

---

## 9. Pluggable Runner Contract & S3 Artifact Offload (`v0.3.4`)

- **Pluggable Runner (`suite: custom-runner`):** Configure `spec.runner` (`image`, `command`, `args`, `env`, `serviceAccountName`) to run any external benchmark harness (e.g., `vllm bench`, `genai-perf`, `guidellm`) as a managed Kubernetes Job labeled `kubeocto.io/job-kind: benchmark-runner`. KubeOcto injects `KUBEOCTO_MODEL_ENDPOINT`, `KUBEOCTO_MODEL_ID`, `KUBEOCTO_BENCHMARK_NAME`, and optional bearer auth, and parses `KUBEOCTO_RESULT_START ... KUBEOCTO_RESULT_END` JSON summaries from container logs.
- **S3 / Kubernetes COSI Artifact Offload (`spec.runner.artifactUpload`):** Configure `bucket`, `prefix`, `endpoint`, `region`, and `credentialsSecretRef` — or point at a standard Kubernetes **COSI (`objectstorage.k8s.io/v1alpha1`) `BucketInfo` Secret** (which auto-fills endpoint, bucket, region, and keys). KubeOcto uploads both `<ns>/<name>/results.json` (`status.artifacts.rawResultsURI`) and a self-contained HTML report `<ns>/<name>/report.html` (`status.artifacts.reportURI`) via zero-dependency AWS SigV4.

---

## 10. `ModelOptimization` (`modeloptimizations.kubeocto.io`, `mopt`, `v0.3.5`)

Automates bounded parameter sweeps across **Kubernetes GPU models** (using isolated trial `Model`/Deployments with auto-tolerated node taints and isolated `18000+` ports) or **Apple Silicon oMLX models** (snapshotting and restoring `spec.omlx.settings` automatically), evaluates constraints and Pareto optimality, and promotes the approved winner as a tracked `Model` revision:

```yaml
apiVersion: kubeocto.io/v1alpha1
kind: ModelOptimization
metadata:
  name: opt-qwen4
  namespace: models
spec:
  modelRef: qwen4-35b-a3b
  objective: maximize-throughput   # maximize-throughput | minimize-ttft | maximize-goodput
  benchmarkSuite: quick
  autoApply: false                 # require manual approval by default
  constraints:
    maxTTFTP95Ms: 1500
    minQualityScore: 85
  searchSpace:
    # Kubernetes GPU dimensions:
    gpuMemoryUtilization: ["0.85", "0.92"]
    maxNumSeqs: [32, 64]
    kvCacheDtype: ["auto", "fp8"]
    # Or Apple Silicon oMLX dimensions:
    # maxContextWindow: [16384, 32768]
    # enableThinking: [true, false]
    # qwen4PleSSDOffload: [false, true]
    maxTrials: 4
```

---

## 11. `ModelEndpoint` (`modelendpoints.kubeocto.io`, `mep`, `v0.3.5`)

Maps a logical model alias (e.g. `octo/chat-large`) to weighted healthy `Model` backends and fallbacks, reconciling **LiteLLM router `ConfigMap`s** and/or **Gateway API `HTTPRoute`s** while keeping KubeOcto strictly in the control plane:

```yaml
apiVersion: kubeocto.io/v1alpha1
kind: ModelEndpoint
metadata:
  name: chat-large
  namespace: models
spec:
  logicalName: octo/chat-large
  adapter: litellm                 # litellm | gateway-api | both
  backends:
    - modelRef: qwen4-35b-a3b
      weight: 70
      priority: 1
    - modelRef: mac-qwen3-8b
      weight: 100
      priority: 2
      fallback: true
  litellm:
    routerStrategy: latency-based-routing
```
