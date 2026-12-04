# KubeOcto Deployment Guide

## 1. Deploy with Helm

```bash
helm upgrade --install kubeocto ./charts/kubeocto \
  --namespace kubeocto-system \
  --create-namespace
```

### Key `values.yaml` Parameters

| Parameter | Default | Description |
|---|---|---|
| `replicaCount` | `1` | Controller replicas (enable `leaderElection.enabled: true` if > 1) |
| `image.repository` | `ghcr.io/kubeocto/kubeocto` | Container image repository |
| `image.tag` | `""` (chart `appVersion`) | Container image tag |
| `image.pullPolicy` | `IfNotPresent` | Image pull policy |
| `imagePullSecrets` | `[]` | Registry pull secrets |
| `rbac.create` | `true` | Create ClusterRole and ClusterRoleBinding |
| `serviceAccount.create` | `true` | Create ServiceAccount |
| `leaderElection.enabled` | `false` | Enable controller-runtime leader election |
| `metrics.enabled` | `true` | Expose Prometheus metrics on `:8080` + metrics `Service` |
| `resources` | `20m/32Mi` req, `200m/128Mi` lim | Controller container resources |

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
4. Apply a `ModelServer` with `spec.type: omlx` and `Model` CRs referencing it.
5. *(Optional)* Expose the oMLX Admin UI (`/admin`) through your Ingress or Gateway API `HTTPRoute` pointing at the `omlx` `Service`.

---

## 3. Building & Pushing Custom Images

```bash
# Build for amd64 (default) or arm64
make docker-build IMG=registry.example.com/kubeocto:v0.2.1 PLATFORM=linux/amd64
docker push registry.example.com/kubeocto:v0.2.1
```

---

## 4. Security & RBAC

The controller runs as non-root (`65532:65532`) on `gcr.io/distroless/static:nonroot` with `readOnlyRootFilesystem: true` and all Linux capabilities dropped. Its ClusterRole grants only:
- `kubeocto.io`: `modelservers`, `models` (+ `/status`, `/finalizers`)
- `apps`: `deployments`, `replicasets`
- `""` (core): `nodes`, `pods`, `secrets` (read-only), `events` (create/patch)
- `coordination.k8s.io`: `leases` (for optional leader election)
