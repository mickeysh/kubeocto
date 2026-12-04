# KubeOcto CRD Reference (`kubeocto.io/v1alpha1`)

KubeOcto defines two namespaced Custom Resource Definitions: **`ModelServer`** (`msrv`) and **`Model`** (`mdl`).

---

## `ModelServer` (`modelservers.kubeocto.io`)

Represents an inference host in the fleet.

### Spec Fields

| Field | Type | Required | Description |
|---|---|---|---|
| `spec.type` | `omlx` \| `kubernetes` | Yes | Server driver type |
| `spec.syncInterval` | duration string | No | Reconciliation poll interval (default `30s`, minimum `5s`) |
| `spec.omlx.endpoint` | string | When `type: omlx` | Base HTTP URL of the oMLX server |
| `spec.omlx.authSecretRef` | `{name, key}` | No | Secret in same namespace holding the oMLX admin API key |
| `spec.omlx.hfTokenSecretRef` | `{name, key}` | No | Optional Secret holding a HuggingFace token for gated repos |
| `spec.omlx.discoverModels` | bool | No | Report models on the server without a matching `Model` CR in `status.unmanagedModels` |
| `spec.omlx.globalSettings` | object | No | Arbitrary `/admin/api/global-settings` fields applied when `metadata.generation` changes |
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
| `spec.engine` | string | No | Descriptive engine label (`omlx`, `vllm`, `nim`, `container`) |
| `spec.modelId` | string | Yes | Served model ID (oMLX model ID or OpenAI `/v1` model ID) |
| `spec.serverRef` | string | One of `serverRef`/`serverRefs` | Single target `ModelServer` name |
| `spec.serverRefs` | `[]string` | One of `serverRef`/`serverRefs` | One or more target `ModelServer` names (same `spec.type`) |
| `spec.state` | `loaded` \| `on-demand` \| `unloaded` | No | Desired state. Default: `loaded` (kubernetes) or `on-demand` (omlx) |
| `spec.port` | int32 | No | HTTP port for smoke tests (auto-detected from container ports if omitted) |

### oMLX Driver (`spec.omlx`)

| Field | Type | Default | Description |
|---|---|---|---|
| `hfRepo` | string | `""` | HuggingFace repo ID; triggers `POST /admin/api/hf/download` if model is not on disk |
| `pinned` | `*bool` | nil | Pin/unpin model in oMLX memory (forced `false` when `state: unloaded`) |
| `settings` | object | nil | Arbitrary `PUT /admin/api/models/{id}/settings` payload (applied on generation change) |
| `deleteFromDiskOnDelete` | bool | `false` | Safety guard: if `true`, deletes weights via `DELETE /admin/api/hf/models/{id}` when CR is deleted |
| `unloadOnDelete` | bool | `false` | If `true`, unloads model from memory when CR is deleted |

### Kubernetes Driver (`spec.kubernetes`)

| Field | Type | Default | Description |
|---|---|---|---|
| `deploymentNames` | `map[string]string` | `<model>-<server>` | Per-`ModelServer` override for the generated Deployment name |
| `deploymentMetadata` | `{labels, annotations}` | nil | Stamped onto managed Deployments without restarting pods |
| `strategy` | `DeploymentStrategy` | `Recreate` | Deployment rollout strategy |
| `template` | `PodTemplateSpec` | Required | Standard Kubernetes Pod template; KubeOcto injects `kubernetes.io/hostname` and `app=<deployment>` |
| `rolloutTimeout` | duration string | `25m` | Max wait for a rollout before triggering rollback |

#### Zero-Downtime Adoption
If a `Deployment` with the target name already exists and lacks the `kubeocto.io/spec-hash` annotation, KubeOcto:
1. Records the live `PodTemplateSpec` in `kubeocto.io/last-good-template`.
2. Stamps `kubeocto.io/spec-hash` and syncs `deploymentMetadata` without modifying `spec.template` — causing **zero pod restarts**.
3. Runs any configured `smokeTest` to validate the live instance.

Any subsequent edit to `spec.kubernetes.template` changes the hash and triggers a normal rollout + smoke test + automatic rollback if unhealthy.

### Declarative Smoke Tests & Auto-Rollback (`spec.smokeTest`)

| Field | Type | Description |
|---|---|---|
| `type` | enum | `chat`, `embeddings`, `rerank`, `ranking`, `audio_speech`, `models`, `http` |
| `path` | string | Optional endpoint path override |
| `prompt`, `maxTokens` | string, int | Parameters for `chat` |
| `input` | string | Input text for `embeddings` or `audio_speech` |
| `query`, `documents` | string, `[]string` | Inputs for `rerank` or `ranking` |
| `expectContains` | string | Substring required in `chat` or `http` response |
| `expectEmbeddingDim` | int | Exact vector dimension required for `embeddings` |
| `expectMinBytes` | int | Minimum byte length for `audio_speech` |
| `timeout` | duration string | HTTP timeout (default `60s`) |
| `authSecretRef` | `{name, key}` | Optional Secret for `Authorization: Bearer <token>` |
| `rollbackOnFailure` | `*bool` | Defaults to `true`. Restores `kubeocto.io/last-good-template` on failure and sets `phase: RolledBack` |

### Printer Columns

- Default (`kubectl get models`): `ENGINE`, `MODELID`, `DESIRED`, `PHASE`, `READY`, `SMOKE`, `SIZE`, `AGE`
- Wide (`kubectl get models -o wide`): adds `SERVERS` and `MESSAGE`
