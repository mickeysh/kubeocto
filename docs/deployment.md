# KubeOcto Deployment Guide

## 1. Deploy with Helm

### From GHCR OCI Registry (Recommended)

```bash
helm upgrade --install kubeocto oci://ghcr.io/mickeysh/charts/kubeocto \
  --version 0.4.0 \
  --namespace kubeocto-system \
  --create-namespace
```

### From Local Chart

```bash
helm upgrade --install kubeocto ./charts/kubeocto \
  --namespace kubeocto-system \
  --create-namespace
```

### Key `values.yaml` Parameters

| Parameter | Default | Description |
|---|---|---|
| `deploymentMode` | `standalone` | `standalone` (single Deployment running `--mode=all`) or `split` (separate `operator` + `api` Deployments) |
| `replicaCount` | `1` | Operator replicas (enable `leaderElection.enabled: true` if > 1) |
| `api.replicaCount` | `2` | Stateless API/UI replicas when `deploymentMode: split` |
| `image.repository` | `ghcr.io/mickeysh/kubeocto` | Container image repository |
| `image.tag` | `""` (chart `appVersion`) | Container image tag |
| `image.pullPolicy` | `IfNotPresent` | Image pull policy |
| `imagePullSecrets` | `[]` | Registry pull secrets |
| `rbac.create` | `true` | Create ClusterRole and ClusterRoleBinding |
| `serviceAccount.create` | `true` | Create ServiceAccount |
| `leaderElection.enabled` | `false` | Enable controller-runtime leader election |
| `metrics.enabled` | `true` | Expose `kubeocto_*` Prometheus metrics on `:8080/metrics` + metrics `Service` |
| `metrics.serviceMonitor.enabled` | `false` | Create a Prometheus Operator `ServiceMonitor` (Grafana dashboard included in `charts/kubeocto/dashboards/kubeocto-overview.json`) |
| `ui.enabled` | `true` | Enable the embedded Web UI & REST API server (`--ui-bind-address=:8090`) |
| `ui.port` | `8090` | Port for the embedded Web UI `Service` (`kubeocto-ui`) |
| `ui.auth.mode` | `none` | Optional UI/API auth & 3-tier RBAC (`viewer` / `operator` / `admin`): `none`, `token` (Bearer tokens from `ui.auth.existingSecret`), `proxy` (`X-Forwarded-User` / `X-Forwarded-Role`), `ldap` (LDAPS/AD direct UPN or service bind with HS256 JWT sessions, `v0.3.7`), or `oidc` (pure-stdlib OIDC / Keycloak Auth Code + PKCE `S256`, JWKS rotation, group RBAC & RP-initiated logout, `v0.3.9`) |
| `mcp.enabled` | `false` | Enable the embedded cluster-internal Streamable HTTP `/mcp` server (`--mcp-bind-address=:8095`, 14 tools including KServe status/runtimes, `v0.3.9` / `v0.4.0`) on a dedicated port not exposed on external UI `HTTPRoute`s |
| `mcp.port` | `8095` | Port for the embedded Streamable HTTP `/mcp` endpoint on `Service/kubeocto-ui` |
| `artifacts.cosi.enabled` | `false` | Provision a Kubernetes COSI `BucketClaim` + `BucketAccess` (`objectstorage.k8s.io/v1alpha1`) for automatic JSON + HTML benchmark report offload (`v0.3.5`) |
| `artifacts.s3.enabled` | `false` | Configure a static S3-compatible default bucket (`endpoint`, `bucket`, `prefix`, `existingSecret`, `autoUpload`) for benchmark report offload (`v0.3.5`) |
| `resources` | `20m/32Mi` req, `200m/128Mi` lim | Container resources |

### Exposing the Web UI

By default, Helm creates `Service/kubeocto-ui` (`ClusterIP`, port `8090`) in `kubeocto-system`.

- **Local port-forward:**
  ```bash
  kubectl -n kubeocto-system port-forward svc/kubeocto-ui 8090:8090
  ```
- **Gateway API (`HTTPRoute`):** Point a `backendRef` at `kubeocto-ui` port `8090` in `kubeocto-system` (or create a standard Ingress).

### Optional LDAP / Active Directory Authentication & 3-Tier RBAC (`v0.3.7`)

KubeOcto supports native LDAPS/LDAP authentication (`ui.auth.mode: ldap`) with HS256-signed JWT sessions (`HttpOnly` cookie for the Web UI + `Authorization: Bearer <jwt>` for CLI / `kubeocto-mcp`) and 3-tier RBAC:

- **`viewer`**: Read-only dashboards, logs, reports, DuckDB SQL Explorer, Capacity Planner, Playground chat, and Smoke tests.
- **`operator`**: Everything `viewer` can do plus day-2 ML operations — deploy/scale/edit/delete `Model`s, run/delete `ModelBenchmark`s & `ModelOptimization`s, manage Jobs, and warm/scan `ModelCache`s.
- **`admin`**: Full control, including `ModelServer`s, `ModelCache` lifecycle/pruning, and `ModelEndpoint`s.

```yaml
ui:
  auth:
    mode: ldap
    existingSecret: kubeocto-ui-auth   # optional key: jwt-secret (and ldap-bind-password if using bindDN)
    sessionTTL: 24h
    ldap:
      url: ldaps://ldap.example.com:636
      insecureSkipVerify: false
      upnDomain: example.com           # AD direct user@domain bind (no shared bind account needed)
      baseDN: DC=example,DC=com
      adminUsers: ["alice@example.com"]
      adminGroups: ["platform-admins"]
      operatorGroups: ["ml-ops"]
      viewerGroups: []                 # use ["*"] to allow any authenticated LDAP user as viewer
```

### Optional Native OIDC (Keycloak) Authentication & Embedded MCP (`v0.3.9`)

KubeOcto supports pure-stdlib **OpenID Connect (OIDC)** login (`ui.auth.mode: oidc`) with Authorization Code + PKCE (`S256`), OIDC discovery & automatic JWKS key-rotation refresh, RS/ES ID token verification, HA-safe HMAC-signed state cookies, UserInfo fallback for `groups`, Keycloak leading-slash group normalization (`/octo` → `octo`), RP-initiated logout, and static service token compatibility:

```yaml
ui:
  auth:
    mode: oidc
    existingSecret: kubeocto-ui-auth   # keys: jwt-secret, oidc-client-secret
    sessionTTL: 24h
    oidc:
      issuerURL: https://idp.example.com/realms/myrealm
      clientID: kubeocto
      clientSecretKey: oidc-client-secret
      displayName: Keycloak
      adminGroups: ["octo"]
      operatorGroups: []
      viewerGroups: ["selab"]

mcp:
  enabled: true                        # serves Streamable HTTP /mcp on :8095 (cluster-internal)
  port: 8095
```

### Upgrading CRDs with Helm

Helm does not automatically upgrade CRDs in `crds/` during `helm upgrade`. When upgrading between versions that change CRD schemas, apply the updated CRDs explicitly first:

```bash
kubectl apply -f charts/kubeocto/crds/
helm upgrade kubeocto ./charts/kubeocto -n kubeocto-system
```

---

## 2. Connecting Remote Apple Silicon (oMLX) Hosts

KubeOcto communicates with oMLX over standard HTTP — no agent or `kubeconfig` is installed on the Mac.

1. Ensure cluster pods can route to the Mac's IP and oMLX port (default `:8005`).
2. Create a selector-less `Service` + `EndpointSlice` (see `config/samples/service-endpointslice.yaml`) so in-cluster workloads and gateways use Kubernetes DNS (`http://omlx.<ns>.svc.cluster.local:8005`).
3. Create a Secret holding the oMLX API key:
   ```bash
   kubectl -n models create secret generic omlx-auth --from-literal=api_key=YOUR_KEY
   ```
4. Apply a `ModelServer` with `spec.type: omlx` (or create it in the Web UI with **Test Connection**) and `Model` CRs referencing it.
5. *(Optional)* Expose the oMLX Admin UI (`/admin`) through your Ingress or Gateway API `HTTPRoute` pointing at the `omlx` `Service`.

---

## 3. Building & Pushing Custom Images

```bash
# Build for amd64 (default) or arm64
make docker-build IMG=registry.example.com/kubeocto:v0.4.0 PLATFORM=linux/amd64
docker push registry.example.com/kubeocto:v0.4.0

# Optional DuckDB Analytics Sidecar (when analytics.enabled=true)
docker buildx build --platform linux/amd64 --push -t registry.example.com/kubeocto-analytics:v0.4.0 ./analytics
```

---

## 4. Security & RBAC

The controller runs as non-root (`65532:65532`) on `gcr.io/distroless/static:nonroot` with `readOnlyRootFilesystem: true` and all Linux capabilities dropped. Its ClusterRole grants:
- `kubeocto.io`: `modelservers`, `models`, `models/scale`, `modelcaches`, `modelbenchmarks`, `modeloptimizations`, `modelendpoints` (+ `/status`, `/finalizers`)
- `gateway.networking.k8s.io`: `httproutes` (optional, for `ModelEndpoint` Gateway API adapter)
- `serving.kserve.io`: `inferenceservices`, `llminferenceservices`, `servingruntimes`, `clusterservingruntimes`, `localmodelcaches`, `localmodelnodegroups`, `localmodelnodes` (optional, for `v0.4.0` KServe integration)
- `apps`: `deployments`, `replicasets`
- `""` (core):
  - `nodes`, `secrets` (read-only; UI exposes only Secret names and keys, never values)
  - `pods` (`get`, `list`, `watch`, `patch` — for zero-downtime Service pod labeling)
  - `pods/log` (`get` — for the Web UI Activity & Rollbacks log sidebar)
  - `services` (`get`, `list`, `watch`, `create`, `update`, `patch`, `delete` — for managed `ClusterIP` Services)
  - `events` (`get`, `list`, `watch`, `create`, `patch` — for recording and displaying reconciliation events)
- `coordination.k8s.io`: `leases` (for optional leader election)

## Exporting Standalone Kubernetes Manifests (`kubeocto export`)

Any Kubernetes-backed `Model` CR can be exported as standard `apps/v1 Deployment` + `v1 Service` (+ optional KV-offload `PersistentVolumeClaim`) manifests that run on any Kubernetes cluster **without KubeOcto installed**:

```bash
# Convert a KubeOcto Model YAML (or multi-doc YAML with ModelServer + ModelCache + PVCs) offline
kubeocto export -f my-model.yaml -o my-model-k8s.yaml

# Export multiple Models (repeatable -f or an entire directory) with deduplicated PVCs
kubeocto export -f ./models-dir/ --portable --namespace inference-prod -o all-models-k8s.yaml

# Export as standalone KServe InferenceService / LLMInferenceService YAML (v0.4.0)
kubeocto export -f my-model.yaml --format kserve -o my-model-isvc.yaml

# Pipe directly into kubectl apply on another cluster
kubeocto export -f my-model.yaml --portable | kubectl apply -f -
```

- **Flags:** `-f <path|dir|->` (repeatable input file/directory or stdin), `-o <path>` (output file, defaults to stdout), `--format <k8s|kserve>` (default `k8s`), `--portable` (strip node pinning), `--namespace <ns>` (override namespace), `--no-pvc`, `--no-service`, `--no-kv-pvc`.
- **Web UI & REST API:** Available in the Models table multi-select action bar (**Start / Stop / Export K8s**), in each Model Inspector's **Edit YAML** tab (**Standalone K8s (PVC + Deploy + Svc)** toggle), via `GET /api/v1/models/export-k8s`, `GET /api/v1/models/{ns}/{name}/export-k8s`, and `POST /api/v1/models/export-k8s`, and via the `export_model_k8s` tool in `kubeocto-mcp`.
