# KubeOcto Web UI & REST API (`v0.3.0`)

KubeOcto ships with a single-binary, **zero-CDN** embedded Web UI served by the controller on `--ui-bind-address=:8090` (set `--ui-bind-address=0` or Helm `ui.enabled=false` to disable). Because all HTML, CSS, JS, SVG icons, and brand assets are compiled into the Go binary via `embed.FS`, the UI works out of the box in air-gapped environments.

---

## Key UI Features

### 1. Dark-First Fleet Overview
- **Dark mode by default** with a persistent Light/Dark toggle (`localStorage`) and crisp monochrome SVG icons.
- **Namespace switcher**, engine filter pills (`All`, `Apple oMLX`, `vLLM`, `NIM`, `Container`), server filter, and instant text search.
- **KPI strip** showing active servers, loaded models, smoke-test health, and live fleet status.
- **Non-destructive 10s auto-refresh:** Background polling updates tables and KPIs without resetting any open edit drawer or form selections.

### 2. Full Server CRUD (`+ Add Server` & Server Drawer)
- Register **Apple Silicon (oMLX)** servers (endpoint URL, Secret picker showing names/keys only, `discoverModels` toggle) or **Kubernetes GPU** nodes (cluster Node picker, `runtimeClassName`, `defaultHostNetwork`).
- **Test Connection** button validates oMLX reachability/auth or Kubernetes Node readiness before creating the `ModelServer`.
- Click any server card to edit `syncInterval`, toggle discovery, delete the server, or **one-click Adopt** any discovered unmanaged oMLX models as managed `Model` CRs.

### 3. Deploy, Clone & Bidirectional Form ↔ Raw YAML (`+ Deploy Model`)
- **Apple Silicon (oMLX) mode:** HuggingFace repo auto-download, desired state (`loaded` / `on-demand`), oMLX parameters (`max_context_window`, `ttl_seconds`, `temperature`, `pinned`, `enable_thinking`, `qwen4_ple_ssd_offload`, `deleteFromDiskOnDelete`), and optional **Smoke Test** (reuses server auth automatically).
- **Kubernetes GPU (vLLM) mode:** Multi-server placement checkboxes, container image, port, memory request, typed vLLM arguments (`--gpu-memory-utilization`, `--max-model-len`, `--max-num-seqs`, `--kv-cache-dtype`, `--reasoning-parser`, `--tool-call-parser`, extra CLI args), optional `mem-guard` initContainer, hostPath volume mount, **Smoke Test Type** selector (`chat`, `embeddings`, `rerank`, `ranking`, `audio_speech`, `models`, `http`), and **ClusterIP Service** (enabled by default).
- **Bidirectional Form ↔ Raw YAML sync:** Switching from **Form → Raw YAML** renders the exact `Model` manifest for your current engine and parameters; editing or pasting YAML and switching **Raw YAML → Form** automatically switches the engine mode and populates all matching form fields.
- **Clone Model:** Pre-fills the Deploy modal with any existing model's configuration.

### 4. Model Drawer (Placement, Parameters & Clean YAML)
- **Placement & State:** Toggle `Loaded` / `On-Demand` / `Unloaded`, scale across servers with a live diff preview (adding/removing Deployments), copy the active **ClusterIP Service URL**, or trigger a **Live Smoke Test** on both Kubernetes and oMLX models.
- **Edit Parameters:** Update oMLX settings, vLLM arguments, smoke test type, or `ClusterIP` Service without editing raw YAML.
- **Edit YAML:** Strips `last-applied-configuration` and server-managed metadata (`managedFields`, `uid`, `resourceVersion`, `generation`, `creationTimestamp`) for clean direct editing.

### 5. Activity & Rollbacks Log Sidebar
- Click any row in the **Activity & Rollbacks** tab to open a slide-over log inspector showing:
  - **Pod Container Logs** (tail selector `100` / `150` / `300` / `500`, pod switcher for multi-node models, and **Show Previous** toggle when containers have restarted).
  - **Kubernetes Events** timeline for the `Model` / `ModelServer`, its `Deployment`s, `ReplicaSet`s, and `Pod`s.
  - **Conditions** history and a one-click **Open Model / Open Server** jump button.

### 6. Model Benchmarking & Side-by-Side Comparison (`Benchmarks` Tab)
- **Saved Results leaderboard:** View persisted `ModelBenchmark` runs across Apple Silicon (oMLX) and Kubernetes GPU nodes with live progress bars, quality category mini-bars, decode/peak throughput, TTFT p50/p95, memory efficiency (`tok/s per GiB`), **Select All**, and **Delete Selected (N)** bulk cleanup. Deleting a running benchmark immediately cancels in-flight HTTP sweeps and terminates owned `lm-eval` Jobs.
- **Run Benchmark modal:** Pick any model/server, suite preset (`Standard`, `Deep` 7-category 50-case suite, `Official lm-eval` K8s Job with `gsm8k`/`ifeval`/`bbh_cot_zeroshot`/`mmlu_flan_cot_zeroshot`/`minerva_math`/`gpqa_diamond_cot_zeroshot` + sample limit & optional HF cache PVC, `Quick Sanity`, `Perf Only`, `Quality Only`), concurrency levels, and categories — with automatic auth reuse from `Model/smokeTest` or `ModelServer` and a `>= 2048`-token reasoning budget floor.
- **Side-by-Side Compare view:** Select 2+ completed runs to compare them with:
  - **Quality vs. Performance Pareto Scatter Plot** (scoped strictly to the selected runs, switchable X-axis: `c=1 tok/s`, `Peak tok/s`, `Efficiency`, `TTFT p50`).
  - **Baseline Delta Matrix** with green winner highlights, `%` deltas against any chosen baseline, and an automatic hardware/model takeaway banner.
  - **Prompt-by-Prompt Output Diff** showing deterministic `PASS` / `FAIL` grading and raw model outputs side-by-side.
  - **Export PDF:** One-click zero-CDN landscape PDF report containing the executive takeaway, **all 4 Pareto Frontier charts** in a 2×2 vector SVG grid, the full **Side-by-Side Comparison Matrix**, and every **Quality Prompt Output Diff** case.

### 7. Managed Cache Volumes (`Cache Volumes` Tab)
- **Allocate or Adopt PVCs:** Click **+ Allocate Cache Volume** to provision a new PVC (selecting `StorageClass` from `/api/v1/storageclasses`, Capacity, `RWX`/`RWO`, and optional delete-PVC reclaim policy — defaults to `Retain`) or adopt an existing PVC.
- **Flexible HF Token Auth:** Choose an existing Kubernetes `Secret` (names/keys only) **or** paste an HF token once to have KubeOcto create a Secret securely without echoing the value.
- **Auto-Detected Pre-Warming:** Pick existing `Model`s whose HuggingFace `org/repo` IDs are auto-detected from vLLM args / env / `sourceRepo`, add datasets, toggle offline `lm-eval` pip wheelhouse caching, and launch a fast Xet (`HF_XET_HIGH_PERFORMANCE`) Pre-Warm Job.
- **1-Click Connectors:** Select any `ModelCache` in the **Deploy Model** or **Run Benchmark** modals (with automatic `RWO` multi-node warnings).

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
| `PATCH /api/v1/models/{ns}/{name}` | Patch state, `serverRefs`, oMLX settings, vLLM args, `smokeTest`, or `service` |
| `DELETE /api/v1/models/{ns}/{name}` | Delete a `Model` |
| `POST /api/v1/models/{ns}/{name}/smoke` | Trigger an on-demand live smoke test (Kubernetes or oMLX) |
| `GET /api/v1/activity` | Recent reconciliation and rollback activity feed |
| `GET /api/v1/activity/logs` | Fetch pod container logs, Kubernetes events, and conditions for a `Model` or `ModelServer` |
| `GET /api/v1/benchmarks` | List persisted `ModelBenchmark` runs |
| `POST /api/v1/benchmarks` | Create and start a new `ModelBenchmark` CR |
| `DELETE /api/v1/benchmarks/{ns}/{name}` | Delete a saved `ModelBenchmark` CR |
