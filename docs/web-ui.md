# KubeOcto Web UI & REST API (`v0.3.4`)

KubeOcto ships with a single-binary, **zero-CDN** embedded Web UI served by the controller on `--ui-bind-address=:8090` (set `--ui-bind-address=0` or Helm `ui.enabled=false` to disable). Because all HTML, CSS, JS, SVG icons, and brand assets are compiled into the Go binary via `embed.FS`, the UI works out of the box in air-gapped environments.

---

## Key UI Features

### 1. Collapsible Sidebar & Dark-First Fleet Overview
- **Grouped Left Sidebar (`v0.3.3`):** Collapsible navigation organized into **Fleet** (`Models`, `Servers`, `Cache Volumes`), **Test & Tune** (`Playground`, `Benchmarks`), and **System** (`Jobs`, `Activity & Diagnostics`).
- **Right Slide-Over Drawers & Silhouette Icons:** All create/action forms (**Deploy Model**, **Add Server**, **Run Benchmark**, **Allocate Cache Volume**) open as full-height right slide-over drawers with full-height YAML editors and backdrop/Escape dismissal; all in-table row actions use compact silhouette SVG icon buttons.
- **Dark mode by default** with a persistent Light/Dark toggle (`localStorage`), namespace switcher, engine/server filters, and non-destructive 10s auto-refresh.

### 2. Full Server CRUD (`+ Add Server` & Server Drawer)
- Register **Apple Silicon (oMLX)** servers (endpoint URL, Secret picker showing names/keys only, `discoverModels` toggle) or **Kubernetes GPU** nodes (cluster Node picker, `runtimeClassName`, `defaultHostNetwork`).
- **Test Connection** button validates oMLX reachability/auth or Kubernetes Node readiness before creating the `ModelServer`.
- Click any server card to edit `syncInterval`, toggle discovery, delete the server, or **one-click Adopt** any discovered unmanaged oMLX models as managed `Model` CRs.

### 3. Deploy, Clone & Bidirectional Form ↔ Raw YAML (`+ Deploy Model`)
- **Apple Silicon (oMLX) mode:** HuggingFace repo auto-download, desired state (`loaded` / `on-demand`), oMLX parameters (`max_context_window`, `ttl_seconds`, `temperature`, `pinned`, `enable_thinking`, `qwen4_ple_ssd_offload`, `deleteFromDiskOnDelete`), and optional **Smoke Test** (reuses server auth automatically).
- **Kubernetes GPU (vLLM & Native SGLang) mode:** Engine selector supporting **vLLM** and **SGLang** (`v0.3.4`, auto-builds `python3 -m sglang.launch_server` on port `30000` with `lmsysorg/sglang:latest` and native SGLang Prometheus metrics scraping), multi-server placement checkboxes, container image, port, memory request, typed engine arguments (`--gpu-memory-utilization`, `--max-model-len`, `--max-num-seqs`, `--kv-cache-dtype`, `--reasoning-parser`, `--tool-call-parser`, extra CLI args), optional `mem-guard` initContainer, hostPath volume mount, **Smoke Test Type** selector (`chat`, `embeddings`, `rerank`, `ranking`, `audio_speech`, `models`, `http`), and **ClusterIP Service** (enabled by default).
- **Bidirectional Form ↔ Raw YAML sync:** Switching from **Form → Raw YAML** renders the exact `Model` manifest for your current engine and parameters; editing or pasting YAML and switching **Raw YAML → Form** automatically switches the engine mode and populates all matching form fields.
- **Clone Model:** Pre-fills the Deploy modal with any existing model's configuration.

### 4. Model Drawer (Placement, Parameters & Clean YAML)
- **Placement & State:** Toggle `Loaded` / `On-Demand` / `Unloaded`, adjust **Replicas** directly with the `/scale` stepper (`v0.3.4`) alongside copyable `kubectl scale` & HPA YAML snippets, scale across servers with a live diff preview (adding/removing Deployments), copy the active **ClusterIP Service URL**, or trigger a **Live Smoke Test** on both Kubernetes and oMLX models.
- **Edit Parameters:** Update oMLX settings, vLLM arguments, smoke test type, or `ClusterIP` Service without editing raw YAML.
- **Edit YAML:** Strips `last-applied-configuration` and server-managed metadata (`managedFields`, `uid`, `resourceVersion`, `generation`, `creationTimestamp`) for clean direct editing.

### 5. Activity & Rollbacks Log Sidebar
- Click any row in the **Activity & Rollbacks** tab to open a slide-over log inspector showing:
  - **Pod Container Logs** (tail selector `100` / `150` / `300` / `500`, pod switcher for multi-node models, and **Show Previous** toggle when containers have restarted).
  - **Kubernetes Events** timeline for the `Model` / `ModelServer`, its `Deployment`s, `ReplicaSet`s, and `Pod`s.
  - **Conditions** history and a one-click **Open Model / Open Server** jump button.

### 6. Suite-Aware Model Benchmarking & Comparison (`Benchmarks` Tab — `v0.3.4`)
- **Suite-Aware Adaptive Saved Results Table (`v0.3.4`):** Filter persisted `ModelBenchmark` runs with live-counted suite pills — **`All`** (compact suite-adaptive Key Metrics chip strip with zero empty `—` columns), **`Perf & Quality`** (classic scannable `Quality | Decode (c=1) | Peak (t/s) | TTFT p50/p95 | Efficiency` columns with category mini-bars), **`KV-Cache Tiers`** (`Avg Speedup | Prefill Saved | Warm TTFT by Context | Peak Retrieval`), **`Workloads / SLO`** (`SLO Goodput | SLO Met % | Succeeded | TTFT & TPOT p50/p95 | Energy/Cost`), and **`Scheduled`** (`Cron (UTC) | Completed Runs | Next Scheduled Run`) — plus hardware/search filtering, **Select All**, and **Delete Selected (N)** bulk cleanup. Deleting a running benchmark immediately cancels in-flight HTTP sweeps and terminates owned Jobs.
- **Run Benchmark Drawer:** Pick any model/server, suite preset (`Standard`, `Deep` 7-category 50-case suite, `Field Report`, `Full Qualification`, `KV-Cache Tiers`, `Realistic Workload & SLO Goodput`, `Official lm-eval`, `Quick Sanity`, `Perf Only`, `Quality Only`), optional cron `schedule` & `historyLimit`, concurrency levels, and categories — with automatic auth reuse from `Model/smokeTest` or `ModelServer` and a `>= 2048`-token reasoning budget floor.
- **Adaptive Benchmark Inspector Drawer:** Clicking any run opens suite-matched KPI cards and detailed breakdowns (KV-Cache per-context cold vs. warm table, Workload/SLO TTFT/TPOT/Energy/Cost grid, Concurrency scaling bars, Quality categories, and S3 artifact URIs).
- **Suite-Aware Side-by-Side Compare View:** Select 2+ completed runs to compare them:
  - **KV-Cache Tier Comparison (`v0.3.4`):** Automatically renders horizontal TTFT comparison bars at the largest context length, a winner badge, and a context-by-context warm TTFT / speedup / retrieval matrix when comparing 2+ KV-Cache runs.
  - **Workload / SLO Comparison (`v0.3.4`):** Automatically renders a side-by-side SLO Goodput, SLO Met %, TTFT/TPOT p50/p95, and Energy/Cost matrix with winner highlights when comparing 2+ Workload runs.
  - **Perf & Quality Compare:** **Quality vs. Performance Pareto Scatter Plot** (switchable X-axis: `c=1 tok/s`, `Peak tok/s`, `Efficiency`, `TTFT p50`), **Baseline Delta Matrix**, **Prompt-by-Prompt Output Diff**, and one-click zero-CDN **Export PDF** landscape report.

### 7. Managed Cache Volumes (`Cache Volumes` Tab)
- **Allocate or Adopt PVCs:** Click **+ Allocate Cache Volume** to provision a new PVC (selecting `StorageClass` from `/api/v1/storageclasses`, Capacity, `RWX`/`RWO`, and optional delete-PVC reclaim policy — defaults to `Retain`) or adopt an existing PVC.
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
- **Optional UI Auth / RBAC:** Supports `--ui-auth-mode=none|token|proxy` enforcing `viewer` (read-only) vs. `admin` (mutating) roles, with live identity status in **Activity & Diagnostics**.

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
| `PUT /api/v1/models/{ns}/{name}/yaml` | Update a `Model` from edited YAML |
| `PATCH /api/v1/models/{ns}/{name}` | Patch state, `replicas`, `serverRefs`, oMLX settings, vLLM/SGLang args, `smokeTest`, or `service` |
| `DELETE /api/v1/models/{ns}/{name}` | Delete a `Model` |
| `POST /api/v1/models/{ns}/{name}/smoke` | Trigger an on-demand live smoke test (Kubernetes or oMLX) |
| `GET /api/v1/drivers` | List registered capability-based engine drivers (`vllm`, `sglang`, `omlx`, `nim`) and their capabilities (`v0.3.4`) |
| `GET /api/v1/activity` | Recent reconciliation and rollback activity feed |
| `GET /api/v1/activity/logs` | Fetch pod container logs, Kubernetes events, and conditions for a `Model` or `ModelServer` |
| `GET /api/v1/benchmarks` | List persisted `ModelBenchmark` runs |
| `POST /api/v1/benchmarks` | Create a new `ModelBenchmark` CR (supports `kvCache`, `workload`, `runner`, `artifacts`, `schedule` cron & `historyLimit`) |
| `DELETE /api/v1/benchmarks/{ns}/{name}` | Delete a saved `ModelBenchmark` CR |
| `GET /api/v1/jobs` | List KubeOcto `batch/v1` Jobs and in-process `ModelBenchmark` runs |
| `GET /api/v1/jobs/{ns}/{name}/logs` | Fetch multi-container timestamped logs (or in-process execution trace) and structured K8s events |
| `POST /api/v1/jobs/{ns}/{name}/stop` | Stop a running K8s Job or cancel an active in-process benchmark (`admin`) |
| `POST /api/v1/jobs/{ns}/{name}/retry` | Restart/clone a Job or re-run a benchmark (`admin`) |
| `DELETE /api/v1/jobs/{ns}/{name}` | Delete a Job (`admin`) |
| `POST /api/v1/models/{ns}/{name}/chat` | Streaming SSE Playground proxy with server-measured `ttftMs` & `tokPerSec` |
| `GET /api/v1/models/{ns}/{name}/revisions` | List historical `Model` spec revisions |
| `POST /api/v1/models/{ns}/{name}/revisions/{rev}/revert` | Revert a `Model` to a historical revision (`admin`) |
| `GET /api/v1/telemetry` | Live node free memory & model sparkline series |
| `GET /api/v1/auth/me` | Current UI Auth mode, username, and role (`admin` \| `viewer`) |
| `GET /api/v1/support-bundle` | Download sanitized `.tar.gz` diagnostics bundle |
