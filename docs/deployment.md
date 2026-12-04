# KubeOcto Deployment Guide

## 1. Deploy with Helm

### From GHCR OCI Registry (Recommended)

```bash
helm upgrade --install kubeocto oci://ghcr.io/mickeysh/charts/kubeocto \
  --version 0.3.0 \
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
| `replicaCount` | `1` | Controller replicas (enable `leaderElection.enabled: true` if > 1) |
| `image.repository` | `ghcr.io/mickeysh/kubeocto` | Container image repository |
| `image.tag` | `""` (chart `appVersion`) | Container image tag |
| `image.pullPolicy` | `IfNotPresent` | Image pull policy |
| `imagePullSecrets` | `[]` | Registry pull secrets |
| `rbac.create` | `true` | Create ClusterRole and ClusterRoleBinding |
| `serviceAccount.create` | `true` | Create ServiceAccount |
| `leaderElection.enabled` | `false` | Enable controller-runtime leader election |
| `metrics.enabled` | `true` | Expose Prometheus metrics on `:8080` + metrics `Service` |
| `ui.enabled` | `true` | Enable the embedded Web UI & REST API server (`--ui-bind-address=:8090`) |
| `ui.port` | `8090` | Port for the embedded Web UI `Service` (`kubeocto-ui`) |
| `ui.serviceType` | `ClusterIP` | Kubernetes Service type for `kubeocto-ui` |
| `resources` | `20m/32Mi` req, `200m/128Mi` lim | Controller container resources |

### Exposing the Web UI

By default, Helm creates `Service/kubeocto-ui` (`ClusterIP`, port `8090`) in `kubeocto-system`.

- **Local port-forward:**
  ```bash
  kubectl -n kubeocto-system port-forward svc/kubeocto-ui 8090:8090
  ```
- **Gateway API (`HTTPRoute`):** Point a `backendRef` at `kubeocto-ui` port `8090` in `kubeocto-system` (or create a standard Ingress).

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
make docker-build IMG=registry.example.com/kubeocto:v0.3.0 PLATFORM=linux/amd64
docker push registry.example.com/kubeocto:v0.3.0
```

---

## 4. Security & RBAC

The controller runs as non-root (`65532:65532`) on `gcr.io/distroless/static:nonroot` with `readOnlyRootFilesystem: true` and all Linux capabilities dropped. Its ClusterRole grants:
- `kubeocto.io`: `modelservers`, `models`, `modelbenchmarks` (+ `/status`, `/finalizers`)
- `apps`: `deployments`, `replicasets`
- `""` (core):
  - `nodes`, `secrets` (read-only; UI exposes only Secret names and keys, never values)
  - `pods` (`get`, `list`, `watch`, `patch` — for zero-downtime Service pod labeling)
  - `pods/log` (`get` — for the Web UI Activity & Rollbacks log sidebar)
  - `services` (`get`, `list`, `watch`, `create`, `update`, `patch`, `delete` — for managed `ClusterIP` Services)
  - `events` (`get`, `list`, `watch`, `create`, `patch` — for recording and displaying reconciliation events)
- `coordination.k8s.io`: `leases` (for optional leader election)
