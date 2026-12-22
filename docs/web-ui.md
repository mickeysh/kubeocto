# KubeOcto Web UI & REST API (`v0.4.0`)

KubeOcto ships with a single-binary, **zero-CDN** embedded Web UI served by the controller on `--ui-bind-address=:8090` (set `--ui-bind-address=0` or Helm `ui.enabled=false` to disable). Because all HTML, CSS, JS, SVG icons, and brand assets are compiled into the Go binary via `embed.FS`, the UI works out of the box in air-gapped environments.

---

## Key UI Features

### 1. Overview Homepage, Full-Width Top Bar & Collapsible Sidebar (`v0.3.5`)
- **Dedicated Overview (Home) View (`v0.3.5`):** Landing dashboard featuring clickable **Fleet KPIs** (`Servers Online`, `Models Ready`, `Active Jobs & Sweeps`, `Smoke & Reports`), **Quick Actions**, **Active & Latest Jobs / Benchmarks / Optimizations**, **Fleet Servers** capacity tiles, and **Recent Activity** — keeping all sub-pages (`Models`, `Servers`, `Benchmarks`, `Optimize`, `Endpoints`, `Jobs`) clean and KPI-free.
- **Full-Width Static Top Bar & Collapsible Sidebar (`v0.3.5`):** Sticky top bar with KubeOcto logo, namespace switcher, refresh, and theme toggle; collapsible sidebar underneath organized into **Overview**, **Fleet** (`Models`, `Servers`, `Cache Volumes`, `Endpoints`), **Test & Tune** (`Playground`, `Benchmarks`, `Optimize`), and **System** (`Jobs`, `Activity & Diagnostics`).
- **Right Slide-Over Drawers & Silhouette Icons:** All create/action forms open as right slide-over drawers with backdrop/Escape dismissal; all in-table row actions use compact silhouette SVG icon buttons.
- **Dark mode by default** with a persistent Light/Dark toggle (`localStorage`) and non-destructive 10s auto-refresh.

### 2. Full Server CRUD (`+ Add Server` & Server Drawer)
- Register **Apple Silicon (oMLX)** servers (endpoint URL, Secret picker showing names/keys only, `discoverModels` toggle), **TensorFold (Remote / Mac)** servers (`v0.3.9`, agentless HTTP observe/discovery/benchmarks/Playground), or **Kubernetes GPU / Thor** nodes (cluster Node picker, `runtimeClassName`, `defaultHostNetwork`).
- **Test Connection** button validates oMLX / TensorFold reachability & auth or Kubernetes Node readiness before creating the `ModelServer`.
- Click any server card to edit `syncInterval`, toggle discovery, delete the server, or **one-click Adopt** any discovered unmanaged oMLX or TensorFold models as managed `Model` CRs.

### 3. Deploy, Clone & Bidirectional Form ↔ Raw YAML (`+ Deploy Model`)
- **Apple Silicon (oMLX) mode:** HuggingFace repo auto-download, desired state (`loaded` / `on-demand`), oMLX parameters (`max_context_window`, `ttl_seconds`, `temperature`, `pinned`, `enable_thinking`, `qwen4_ple_ssd_offload`, `deleteFromDiskOnDelete`), and optional **Smoke Test** (reuses server auth automatically).
- **Kubernetes GPU (vLLM, Native SGLang & TensorFold) mode:** Engine selector supporting **vLLM**, **SGLang** (`v0.3.4`), and **TensorFold** (`v0.3.9`, `tensorfold serve` on port `8080` for CUDA / Thor `sm_110` or remote TensorFold servers, with native TensorFold v1.4.4 Prometheus metrics scraping), multi-server placement checkboxes, **server-aware parameter auto-fill** (automatically adapts `--gpu-mem-util` / `--mem-fraction-static`, `--max-model-len` / `--context-length` / `--context`, `--max-num-seqs` / `--parallel`, parsers, and extra args when selecting a model or target servers), container image, port, memory request, optional `mem-guard` initContainer, hostPath volume mount, **Smoke Test Type** selector (`chat`, `embeddings`, `rerank`, `ranking`, `audio_speech`, `models`, `http`), and **ClusterIP Service** (enabled by default).
- **Workload Backend Selector (`v0.4.0`):** Choose per model between **KubeOcto Native (Unified Deployment)**, **KServe InferenceService (`Standard`)**, and **KServe LLMInferenceService (`llm-d`)** with a live `ClusterServingRuntime` picker, `Storage URI`, and optional Gateway API router fields; Models table includes a **`KServe`** filter pill, `ISVC` / `LLMISVC` badges, and an **Unmanaged KServe Discovery** banner with 1-click **Adopt (Observe)**.
- **Bidirectional Form ↔ Raw YAML sync:** Switching from **Form → Raw YAML** renders the exact `Model` manifest for your current engine and parameters; editing or pasting YAML and switching **Raw YAML → Form** automatically switches the engine mode and populates all matching form fields.
- **Clone Model:** Pre-fills the Deploy modal with any existing model's configuration.

### 4. Model Drawer (Placement, Parameters & Clean YAML)
- **Placement & State:** Toggle `Loaded` / `On-Demand` / `Unloaded`, adjust **Replicas** directly with the `/scale` stepper (`v0.3.4`) alongside copyable `kubectl scale` & HPA YAML snippets, scale across servers with a live diff preview (adding/removing Deployments), copy the active **ClusterIP Service URL**, or trigger a **Live Smoke Test** on both Kubernetes and oMLX models.
- **Edit Parameters:** Update oMLX settings, vLLM arguments, smoke test type, or `ClusterIP` Service without editing raw YAML.
- **Edit YAML & Standalone Export (`K8s` & `KServe`):** Strips `last-applied-configuration` and server-managed metadata (`managedFields`, `uid`, `resourceVersion`, `generation`, `creationTimestamp`) for clean direct editing. Switch to **Standalone K8s** (`PVC + Deployment + Service`) or **KServe YAML** (`?format=kserve`, `v0.4.0`) to generate portable manifests for clusters without KubeOcto.
- **Models Table Multi-Row Select (`v0.3.8`):** Check one or more rows in the Models table to reveal the inline bulk action bar with **▶ Start**, **■ Stop**, and **Export K8s** (opens the export modal displaying the selected Kubernetes models as pills, live combined YAML preview, and per-model `<model-name>.yaml` file downloads).

### 5. Activity & Rollbacks Log Sidebar
- Click any row in the **Activity & Rollbacks** tab to open a slide-over log inspector showing:
  - **Pod Container Logs** (tail selector `100` / `150` / `300` / `500`, pod switcher for multi-node models, and **Show Previous** toggle when containers have restarted).
  - **Kubernetes Events** timeline for the `Model` / `ModelServer`, its `Deployment`s, `ReplicaSet`s, and `Pod`s.
  - **Conditions** history and a one-click **Open Model / Open Server** jump button.

### 6. Suite-Aware Model Benchmarking & Comparison (`Benchmarks` Tab — `v0.3.4`)
- **Suite-Aware Adaptive Saved Results Table (`v0.3.4`):** Filter persisted `ModelBenchmark` runs with live-counted suite pills — **`All`** (compact suite-adaptive Key Metrics chip strip with zero empty `—` columns), **`Perf & Quality`** (classic scannable `Quality | Decode (c=1) | Peak (t/s) | TTFT p50/p95 | Efficiency` columns with category mini-bars), **`KV-Cache Tiers`** (`Avg Speedup | Prefill Saved | Warm TTFT by Context | Peak Retrieval`), **`Workloads / SLO`** (`SLO Goodput | SLO Met % | Succeeded | TTFT & TPOT p50/p95 | Energy/Cost`), and **`Scheduled`** (`Cron (UTC) | Completed Runs | Next Scheduled Run`) — plus hardware/search filtering, **Select All**, and **Delete Selected (N)** bulk cleanup. Deleting a running benchmark immediately cancels in-flight HTTP sweeps and terminates owned Jobs.
- **Run Benchmark Drawer:** Pick any model/server, categorized `<optgroup>` Suite Presets (**Performance & Quality**, **KV-Cache & Storage Tiers**, **Workloads & SLO Goodput**, **External Harness (K8s Job)**), optional cron `schedule` & `historyLimit`, and an **Upload JSON & HTML Report to S3 / COSI** section (auto-checked when cluster COSI/S3 default is configured, with optional per-run COSI `BucketInfo` or S3 Secret override).
- **Adaptive Benchmark Inspector Drawer:** Clicking any run opens suite-matched KPI cards, detailed breakdowns, S3 artifact URIs (`results.json` & `report.html`), and one-click **Open HTML Report ↗** / **Download JSON** buttons.
- **Suite-Aware Side-by-Side Compare View:** Select 2+ completed runs to compare them:
  - **KV-Cache Tier Comparison (`v0.3.4`):** Automatically renders horizontal TTFT comparison bars at the largest context length, a winner badge, and a context-by-context warm TTFT / speedup / retrieval matrix when comparing 2+ KV-Cache runs.
  - **Workload / SLO Comparison (`v0.3.4`):** Automatically renders a side-by-side SLO Goodput, SLO Met %, TTFT/TPOT p50/p95, and Energy/Cost matrix with winner highlights when comparing 2+ Workload runs.
  - **Perf & Quality Compare:** **Quality vs. Performance Pareto Scatter Plot** (switchable X-axis: `c=1 tok/s`, `Peak tok/s`, `Efficiency`, `TTFT p50`), **Baseline Delta Matrix**, **Prompt-by-Prompt Output Diff**, and one-click zero-CDN **Export PDF** landscape report.

### 7. Managed Cache Volumes (`Cache Volumes` Tab)
- **Allocate or Adopt PVCs / KServe LocalModelCache (`v0.4.0`):** Click **+ Allocate Cache Volume** to provision a new PVC (selecting `StorageClass` from `/api/v1/storageclasses`, Capacity, `RWX`/`RWO`, and optional delete-PVC reclaim policy — defaults to `Retain`), adopt an existing PVC, or create a **KServe `LocalModelCache`** (`sourceModelUri`, `modelSize`, `nodeGroups`) for node-local NVMe weight pre-caching.
- **Flexible HF Token Auth:** Choose an existing Kubernetes `Secret` (names/keys only) **or** paste an HF token once to have KubeOcto create a Secret securely without echoing the value.
- **Auto-Detected Pre-Warming:** Pick existing `Model`s whose HuggingFace `org/repo` IDs are auto-detected from vLLM args / env / `sourceRepo`, add datasets, toggle offline `lm-eval` pip wheelhouse caching, and launch a fast Xet (`HF_XET_HIGH_PERFORMANCE`) Pre-Warm Job.
- **1-Click Connectors:** Select any `ModelCache` in the **Deploy Model** or **Run Benchmark** modals (with automatic `RWO` multi-node warnings).

### 8. Dedicated Full-Width Playground (`Playground` View — `v0.3.3`)
- **Single & Side-by-Side (A / B) Modes:** Stream live SSE responses from one model or compare two models/backends side-by-side from a shared prompt composer with live server-measured `TTFT` and `tok/s`, collapsible `<think>` reasoning blocks, temperature / max-token / system-prompt controls, and copyable `curl` / Python `openai` SDK snippets.

### 9. Unified Jobs Console (`System → Jobs` — `v0.3.3`)
- **All Background Work in One View:** Lists both Kubernetes `batch/v1` Jobs (`cache-warm`, `cache-scan`, `cache-prune`, `lm-eval`) and in-process `ModelBenchmark` runs with Type/Status filter pills and a live active-count pill in the sidebar.
- **Job Console Drawer:** Multi-container timestamped Pod logs (`tail 200/400/1000`, `prev` toggle), structured timestamped K8s Events, rich execution traces for in-process benchmarks, and one-click **Stop**, **Retry**, and **Delete** controls.

### 10. Diagnostics, Support Bundle & Optional UI Auth (`Activity & Diagnostics` — `v0.3.3`)
- **Sanitized Support Bundle:** One-click `.tar.gz` export (`GET /api/v1/support-bundle`) containing CRDs, K8s events, and telemetry with sensitive env vars redacted to `[REDACTED]`.
- **Optional UI Auth & 3-Tier RBAC (`v0.3.7` / `v0.3.9`):** Supports `--ui-auth-mode=none|token|proxy|ldap|oidc` enforcing `viewer` (read-only + DuckDB SQL + Capacity Planner + Playground chat + smoke tests), `operator` (day-2 Models, Benchmarks, Optimizations, Jobs & cache warm/scan), and `admin` (Servers, Caches CRUD/prune, Endpoints) roles. Includes native **OIDC / Keycloak** Auth Code + PKCE `S256` SSO (`v0.3.9`), LDAP & Bearer token Sign-In overlay, top-bar user/role badge with Sign Out, and role-aware action visibility.
- **Embedded Streamable HTTP MCP (`v0.3.9` / `v0.4.0`):** Optional cluster-internal `--mcp-bind-address=:8095` (`/mcp`) endpoint exposing 14 KubeOcto tools (including `get_kserve_status` and `list_kserve_runtimes`) directly from the controller/API binary for AgentGateway and MCP clients.

### 11. Automated Parameter Optimization & Logical Endpoints (`v0.3.5`)
- **Test & Tune → Optimize (`ModelOptimization`):** Auto-adapts search space fields for Kubernetes GPU models (auto-prefilling `gpuMemoryUtilization` & `maxNumSeqs` from existing args) vs. Apple Silicon **oMLX** models (`maxContextWindow`, `enableThinking`, `qwen4PleSSDOffload`, `temperature`), shows trial progress, constraint pass/fail badges, Pareto badges, and one-click **Apply** to promote the winning trial as a new `Model` revision.
- **Fleet → Endpoints (`ModelEndpoint`):** Create logical aliases backed by weighted healthy `Model`s + fallbacks, inspect resolved backend health, and copy generated LiteLLM router YAML or Gateway API `HTTPRoute` status.

### 12. Capacity Planner, Engine-Aware Deploy & DuckDB Analytics (`v0.3.6`)
- **Capacity Planner & Model-Family Arg Recommendations:** Full-width **Served Model ID** search in **+ Deploy Model** (Hugging Face for vLLM/SGLang, live **NVIDIA NGC NIM-only** search for NIM, and **MLX-filtered** HF search for Apple Silicon oMLX) automatically runs `POST /api/v1/placement/recommend` against live server telemetry memory and `ModelCache` hits, previewing model-family + hardware-fit serving arguments with one-click **Use + Fill Args**.
- **Engine-Specific Form, Quick Templates & Artifact Provenance:** Switching between **vLLM**, **SGLang**, **NVIDIA NIM**, and **Custom Container** adapts argument labels, KV cache options, and container entrypoint/env; includes a **Quick Templates** pill bar and **Artifact Provenance** (`hfRevision`, `imageDigest`) accordion.
- **Test & Tune → Analytics (DuckDB SQL & Charts):** When `analytics.enabled: true` is set in Helm, runs read-only DuckDB SQL across S3/COSI `requests.parquet` and `results.json` (`lm-eval` & built-in suites) with 8 one-click presets, CSV export, and interactive SVG **Bar Chart** & **Scatter Plot** views.

---

## REST API Reference

All endpoints are served under `/api/v1/` on the UI port (`:8090`).

| Method & Path | Description |
|---|---|
| `GET /api/v1/health` | Health check and running KubeOcto version |
| `GET /api/v1/namespaces` | Namespaces containing `ModelServer` or `Model` resources |
| `GET /api/v1/nodes` | Cluster Kubernetes nodes (for GPU `ModelServer` creation) |
| `GET /api/v1/secrets?namespace=<ns>` | Secret names and key names only (values are never returned) |
| `GET /api/v1/servers` | List `ModelServer` resources |
| `POST /api/v1/servers` | Create a `ModelServer` |
| `POST /api/v1/servers/test` | Test oMLX endpoint/auth or Kubernetes Node reachability |
| `PATCH /api/v1/servers/{ns}/{name}` | Update `syncInterval` or `discoverModels` |
| `DELETE /api/v1/servers/{ns}/{name}` | Delete a `ModelServer` |
| `GET /api/v1/models` | List `Model` resources |
| `POST /api/v1/models` | Create a `Model` (oMLX or Kubernetes) |
| `POST /api/v1/models/preview-yaml` | Render a `Model` form payload into clean `kubeocto.io/v1alpha1` YAML |
| `POST /api/v1/models/parse-yaml` | Parse raw `Model` YAML back into JSON for form syncing |
| `POST /api/v1/models/yaml` | Create a `Model` directly from raw YAML |
| `GET /api/v1/models/{ns}/{name}/yaml` | Fetch clean `Model` YAML (stripped of managed metadata) |
| `GET /api/v1/models/export-k8s` | Bulk export multiple (or all) Kubernetes-backed `Model`s into one combined `PVC` + `Deployment` + `Service` YAML with deduplicated PVCs (`?models=ns/a,ns/b&portable=true&pvc=true&service=true`) |
| `GET /api/v1/models/{ns}/{name}/export-k8s` | Export a `Model` as standalone `v1 PVC` + `apps/v1 Deployment` + `v1 Service` YAML (`?portable=true&pvc=true&service=true&targetNamespace=<ns>&download=true`) |
| `POST /api/v1/models/export-k8s` | Convert raw single- or multi-doc KubeOcto YAML (one or more `Model`s + optional `ModelServer`/`ModelCache`/`PVC`) into standalone Kubernetes manifests (`viewer`) |
| `PUT /api/v1/models/{ns}/{name}/yaml` | Update a `Model` from edited YAML |
| `PATCH /api/v1/models/{ns}/{name}` | Patch state, `replicas`, `serverRefs`, oMLX settings, vLLM/SGLang args, `smokeTest`, or `service` |
| `DELETE /api/v1/models/{ns}/{name}` | Delete a `Model` |
| `POST /api/v1/models/{ns}/{name}/smoke` | Trigger an on-demand live smoke test (Kubernetes or oMLX) |
| `GET /api/v1/drivers` | List registered capability-based engine drivers (`vllm`, `sglang`, `tensorfold`, `omlx`, `nim`) and their capabilities (`v0.3.4` / `v0.3.9`) |
| `GET /api/v1/activity` | Recent reconciliation and rollback activity feed |
| `GET /api/v1/activity/logs` | Fetch pod container logs, Kubernetes events, and conditions for a `Model` or `ModelServer` |
| `GET /api/v1/benchmarks` | List persisted `ModelBenchmark` runs |
| `POST /api/v1/benchmarks` | Create a new `ModelBenchmark` CR (supports `kvCache`, `workload`, `runner`, `artifacts`, `schedule` cron & `historyLimit`) |
| `GET /api/v1/benchmarks/{ns}/{name}/report` | Download/view self-contained HTML (`?format=html`) or JSON (`?format=json`) benchmark report (`v0.3.5`) |
| `DELETE /api/v1/benchmarks/{ns}/{name}` | Delete a saved `ModelBenchmark` CR |
| `GET /api/v1/artifacts/config` | Active cluster-wide COSI / S3 default artifact upload configuration (`v0.3.5`, credentials never returned) |
| `GET/POST /api/v1/optimizations` | List or start `ModelOptimization` sweeps (`v0.3.5`) |
| `POST /api/v1/optimizations/{ns}/{name}/apply` | Apply a completed optimization trial as a new `Model` revision (`v0.3.5`) |
| `DELETE /api/v1/optimizations/{ns}/{name}` | Delete a `ModelOptimization` CR (`v0.3.5`) |
| `GET/POST /api/v1/endpoints` | List or create `ModelEndpoint` routing CRs (`v0.3.5`) |
| `DELETE /api/v1/endpoints/{ns}/{name}` | Delete a `ModelEndpoint` CR (`v0.3.5`) |
| `GET /api/v1/jobs` | List KubeOcto `batch/v1` Jobs and in-process `ModelBenchmark` runs |
| `GET /api/v1/jobs/{ns}/{name}/logs` | Fetch multi-container timestamped logs (or in-process execution trace) and structured K8s events |
| `POST /api/v1/jobs/{ns}/{name}/stop` | Stop a running K8s Job or cancel an active in-process benchmark (`operator`) |
| `POST /api/v1/jobs/{ns}/{name}/retry` | Restart/clone a Job or re-run a benchmark (`operator`) |
| `DELETE /api/v1/jobs/{ns}/{name}` | Delete a Job (`operator`) |
| `POST /api/v1/models/{ns}/{name}/chat` | Streaming SSE Playground proxy with server-measured `ttftMs` & `tokPerSec` (`viewer`) |
| `GET /api/v1/models/{ns}/{name}/revisions` | List historical `Model` spec revisions |
| `POST /api/v1/models/{ns}/{name}/revisions/{rev}/revert` | Revert a `Model` to a historical revision (`operator`) |
| `GET /api/v1/telemetry` | Live node free memory & model sparkline series |
| `GET /api/v1/auth/me` | Current UI Auth mode, username, groups, and role (`admin` \| `operator` \| `viewer`) |
| `POST /api/v1/auth/login` · `POST /api/v1/auth/logout` | Authenticate via LDAP/AD (`mode: ldap`) to issue/clear an `HttpOnly` HS256 JWT session cookie & Bearer token (`v0.3.7`) |
| `GET /api/v1/auth/oidc/login` · `/callback` · `/logout` | Native OIDC / Keycloak Authorization Code + PKCE (`S256`) login, callback, and RP-initiated logout (`mode: oidc`, `v0.3.9`) |
| `GET /api/v1/kserve/status` · `/runtimes` · `/unmanaged` | KServe CRD capability detection, `ClusterServingRuntime`/`ServingRuntime` listing, and unmanaged external `InferenceService`/`LLMInferenceService` discovery (`v0.4.0`) |
| `POST /mcp` (port `:8095`) | Embedded cluster-internal Streamable HTTP MCP endpoint exposing 14 KubeOcto tools (`mcp.enabled: true`, `v0.3.9` / `v0.4.0`) |
| `GET /api/v1/support-bundle` | Download sanitized `.tar.gz` diagnostics bundle |
| `POST /api/v1/placement/recommend` | Capacity Planner: HF `config.json` weights + KV-cache footprint, ranked servers & model-family vLLM/SGLang arg recommendations (`v0.3.6`) |
| `GET /api/v1/catalog/templates` | Curated one-click engine deployment templates (`v0.3.6`) |
| `GET /api/v1/catalog/nim-search?q=...` | Live NVIDIA NGC NIM-only container search with offline fallback (`v0.3.6`) |
| `GET /api/v1/analytics/status` · `POST /api/v1/analytics/query` | Optional DuckDB Analytics Sidecar status, 8 presets & read-only SQL over S3 Parquet/JSON (`v0.3.6`) |
