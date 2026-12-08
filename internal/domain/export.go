package domain

import (
	"bytes"
	"encoding/json"
	"fmt"
	"path"
	"regexp"
	"strings"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
	sigyaml "sigs.k8s.io/yaml"

	v1alpha1 "github.com/kubeocto/kubeocto/api/v1alpha1"
)

// ExportOptions controls how one or more KubeOcto Model CRs are rendered into
// standalone Kubernetes manifests (PersistentVolumeClaim, Deployment, Service)
// that can be applied on any cluster without KubeOcto installed.
type ExportOptions struct {
	// Portable strips node-specific hostname pinning (kubernetes.io/hostname)
	// and collapses multi-server Deployments into a single portable Deployment
	// named after the Model.
	Portable bool
	// IncludeService emits a standard v1 Service alongside each Model's Deployment(s).
	IncludeService bool
	// IncludePVCs emits connected PersistentVolumeClaim manifests (ModelCache PVCs,
	// explicit template volume PVCs when supplied, and KV-offload PVCs), deduplicated
	// across exported models.
	IncludePVCs bool
	// IncludeKVOffloadPVC is a legacy alias for IncludePVCs (if explicitly false when
	// IncludePVCs is true, KV-offload PVCs are omitted).
	IncludeKVOffloadPVC bool
	// Namespace optionally overrides metadata.namespace in all exported resources.
	Namespace string
}

// DefaultExportOptions returns sensible defaults for standalone Kubernetes export.
func DefaultExportOptions() ExportOptions {
	return ExportOptions{
		Portable:            false,
		IncludeService:      true,
		IncludePVCs:         true,
		IncludeKVOffloadPVC: true,
	}
}

// InjectCacheIntoPodSpec mounts a ModelCache PVC and injects HF/kernel env vars + optional HF_TOKEN secretKeyRef
// onto the primary container of a Model PodSpec. Returns a warning message if an RWO cache is used across >1 servers.
func InjectCacheIntoPodSpec(podSpec *corev1.PodSpec, ref *v1alpha1.CacheRefSpec, mc *v1alpha1.ModelCache, serverCount int) string {
	if podSpec == nil || ref == nil || mc == nil || len(podSpec.Containers) == 0 {
		return ""
	}
	pvcName := mc.Status.PVCName
	if pvcName == "" {
		if mc.Spec.Storage.ExistingPVC != "" {
			pvcName = mc.Spec.Storage.ExistingPVC
		} else {
			pvcName = mc.Name
		}
	}
	mountPath := strings.TrimSpace(ref.MountPath)
	if mountPath == "" {
		mountPath = "/cache"
	}

	const volName = "kubeocto-cache"
	hasVol := false
	for i := range podSpec.Volumes {
		if podSpec.Volumes[i].Name == volName {
			podSpec.Volumes[i].PersistentVolumeClaim = &corev1.PersistentVolumeClaimVolumeSource{ClaimName: pvcName}
			hasVol = true
			break
		}
	}
	if !hasVol {
		podSpec.Volumes = append(podSpec.Volumes, corev1.Volume{
			Name: volName,
			VolumeSource: corev1.VolumeSource{
				PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: pvcName},
			},
		})
	}

	c := &podSpec.Containers[0]
	hasMount := false
	for i := range c.VolumeMounts {
		if c.VolumeMounts[i].Name == volName {
			c.VolumeMounts[i].MountPath = mountPath
			hasMount = true
			break
		}
	}
	if !hasMount {
		c.VolumeMounts = append(c.VolumeMounts, corev1.VolumeMount{
			Name:      volName,
			MountPath: mountPath,
		})
	}

	setEnv := func(ev corev1.EnvVar) {
		for i := range c.Env {
			if c.Env[i].Name == ev.Name {
				c.Env[i] = ev
				return
			}
		}
		c.Env = append(c.Env, ev)
	}

	hfHome := path.Join(mountPath, "huggingface")
	setEnv(corev1.EnvVar{Name: "HF_HOME", Value: hfHome})
	setEnv(corev1.EnvVar{Name: "HF_HUB_CACHE", Value: path.Join(hfHome, "hub")})
	setEnv(corev1.EnvVar{Name: "HUGGINGFACE_HUB_CACHE", Value: path.Join(hfHome, "hub")})
	setEnv(corev1.EnvVar{Name: "HF_DATASETS_CACHE", Value: path.Join(hfHome, "datasets")})
	setEnv(corev1.EnvVar{Name: "HF_XET_HIGH_PERFORMANCE", Value: "1"})

	mountKernels := ref.MountKernels == nil || *ref.MountKernels
	if mountKernels {
		kRoot := path.Join(mountPath, "kernels")
		setEnv(corev1.EnvVar{Name: "TRITON_CACHE_DIR", Value: path.Join(kRoot, "triton")})
		setEnv(corev1.EnvVar{Name: "VLLM_CACHE_ROOT", Value: path.Join(kRoot, "vllm")})
		setEnv(corev1.EnvVar{Name: "FLASHINFER_WORKSPACE_BASE", Value: path.Join(kRoot, "flashinfer")})
		setEnv(corev1.EnvVar{Name: "TORCHINDUCTOR_CACHE_DIR", Value: path.Join(kRoot, "torchinductor")})
		setEnv(corev1.EnvVar{Name: "CUDA_CACHE_PATH", Value: path.Join(kRoot, "cuda")})
	}

	injectToken := ref.InjectHFToken == nil || *ref.InjectHFToken
	if injectToken && mc.Spec.HFTokenSecretRef != nil && mc.Spec.HFTokenSecretRef.Name != "" {
		key := mc.Spec.HFTokenSecretRef.Key
		if key == "" {
			key = "token"
		}
		setEnv(corev1.EnvVar{
			Name: "HF_TOKEN",
			ValueFrom: &corev1.EnvVarSource{
				SecretKeyRef: &corev1.SecretKeySelector{
					LocalObjectReference: corev1.LocalObjectReference{Name: mc.Spec.HFTokenSecretRef.Name},
					Key:                  key,
				},
			},
		})
	}

	if serverCount > 1 {
		hasRWX := false
		modes := mc.Status.AccessModes
		if len(modes) == 0 {
			modes = mc.Spec.Storage.AccessModes
		}
		for _, m := range modes {
			if m == string(corev1.ReadWriteMany) || m == "RWX" {
				hasRWX = true
				break
			}
		}
		if len(modes) > 0 && !hasRWX {
			return fmt.Sprintf("ModelCache %q uses ReadWriteOnce (RWO) but Model spans %d servers; use ReadWriteMany (RWX) to avoid multi-node scheduling deadlocks", mc.Name, serverCount)
		}
	}
	return ""
}

// InjectKVOffloadIntoPodSpec mounts a per-server node-local NVMe/disk PVC and injects LMCache env vars
// onto the primary container of a Model PodSpec.
func InjectKVOffloadIntoPodSpec(podSpec *corev1.PodSpec, kv *v1alpha1.KVOffloadSpec, pvcName string) {
	if podSpec == nil || kv == nil || !kv.Enabled || pvcName == "" || len(podSpec.Containers) == 0 {
		return
	}
	mountPath := strings.TrimSpace(kv.MountPath)
	if mountPath == "" {
		mountPath = "/kv-cache"
	}
	const volName = "kubeocto-kv-offload"
	hasVol := false
	for i := range podSpec.Volumes {
		if podSpec.Volumes[i].Name == volName {
			podSpec.Volumes[i].PersistentVolumeClaim = &corev1.PersistentVolumeClaimVolumeSource{ClaimName: pvcName}
			hasVol = true
			break
		}
	}
	if !hasVol {
		podSpec.Volumes = append(podSpec.Volumes, corev1.Volume{
			Name: volName,
			VolumeSource: corev1.VolumeSource{
				PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: pvcName},
			},
		})
	}

	c := &podSpec.Containers[0]
	hasMount := false
	for i := range c.VolumeMounts {
		if c.VolumeMounts[i].Name == volName {
			c.VolumeMounts[i].MountPath = mountPath
			hasMount = true
			break
		}
	}
	if !hasMount {
		c.VolumeMounts = append(c.VolumeMounts, corev1.VolumeMount{
			Name:      volName,
			MountPath: mountPath,
		})
	}

	backend := strings.ToLower(strings.TrimSpace(kv.Backend))
	if backend == "" {
		if strings.TrimSpace(kv.MPServerURL) != "" {
			backend = "lmcache-mp"
		} else {
			backend = "lmcache"
		}
	}
	if backend == "lmcache-mp" {
		hasKVT := false
		for _, a := range c.Args {
			if a == "--kv-transfer-config" || strings.HasPrefix(a, "--kv-transfer-config=") {
				hasKVT = true
				break
			}
		}
		if !hasKVT {
			cfg := map[string]any{
				"kv_connector":             "LMCacheMPConnector",
				"kv_connector_module_path": "lmcache.integration.vllm.lmcache_mp_connector",
				"kv_role":                  "kv_both",
			}
			if mpURL := strings.TrimSpace(kv.MPServerURL); mpURL != "" {
				cfg["kv_connector_extra_config"] = map[string]string{
					"lmcache.mp.server": mpURL,
				}
			}
			if raw, err := json.Marshal(cfg); err == nil {
				c.Args = append(c.Args, "--kv-transfer-config", string(raw))
			}
		}
		return
	}
	if backend != "lmcache" {
		return
	}

	setEnv := func(ev corev1.EnvVar) {
		for i := range c.Env {
			if c.Env[i].Name == ev.Name {
				c.Env[i] = ev
				return
			}
		}
		c.Env = append(c.Env, ev)
	}

	cpuGB := int32(4)
	if kv.CPUBufferGB != nil && *kv.CPUBufferGB >= 0 {
		cpuGB = *kv.CPUBufferGB
	}
	chunkSize := kv.ChunkSize
	if chunkSize <= 0 {
		chunkSize = 256
	}
	maxDiskGB := kv.MaxDiskGB
	if maxDiskGB <= 0 {
		sizeStr := strings.TrimSpace(kv.Size)
		if sizeStr == "" {
			sizeStr = "100Gi"
		}
		if qty, err := resource.ParseQuantity(sizeStr); err == nil {
			gib := qty.Value() / (1024 * 1024 * 1024)
			if gib > 0 {
				maxDiskGB = int32(gib * 80 / 100)
			}
		}
		if maxDiskGB <= 0 {
			maxDiskGB = 80
		}
	}

	diskURI := "file://" + strings.TrimRight(mountPath, "/") + "/"
	setEnv(corev1.EnvVar{Name: "LMCACHE_USE_EXPERIMENTAL", Value: "True"})
	setEnv(corev1.EnvVar{Name: "LMCACHE_LOCAL_DISK", Value: diskURI})
	setEnv(corev1.EnvVar{Name: "LMCACHE_MAX_LOCAL_DISK_SIZE", Value: fmt.Sprintf("%d", maxDiskGB)})
	localCPU := "False"
	if cpuGB > 0 {
		localCPU = "True"
	}
	setEnv(corev1.EnvVar{Name: "LMCACHE_LOCAL_CPU", Value: localCPU})
	if cpuGB > 0 {
		setEnv(corev1.EnvVar{Name: "LMCACHE_MAX_LOCAL_CPU_SIZE", Value: fmt.Sprintf("%d", cpuGB)})
	}
	setEnv(corev1.EnvVar{Name: "LMCACHE_CHUNK_SIZE", Value: fmt.Sprintf("%d", chunkSize)})
}

// ApplyProvenanceToPodSpec pins container image digest and Hugging Face revision when spec.provenance is set.
func ApplyProvenanceToPodSpec(spec *corev1.PodSpec, engine string, prov *v1alpha1.ModelProvenance) {
	if spec == nil || prov == nil || len(spec.Containers) == 0 {
		return
	}
	c := &spec.Containers[0]
	if dig := strings.TrimSpace(prov.ImageDigest); dig != "" && c.Image != "" && !strings.Contains(c.Image, "@") {
		if !strings.HasPrefix(dig, "sha256:") {
			dig = "sha256:" + dig
		}
		base := c.Image
		lastSlash := strings.LastIndex(base, "/")
		if colon := strings.LastIndex(base, ":"); colon > lastSlash {
			base = base[:colon]
		}
		c.Image = base + "@" + dig
	}
	if rev := strings.TrimSpace(prov.HFRevision); rev != "" {
		hasEnv := false
		for _, e := range c.Env {
			if e.Name == "HF_REVISION" {
				hasEnv = true
				break
			}
		}
		if !hasEnv {
			c.Env = append(c.Env, corev1.EnvVar{Name: "HF_REVISION", Value: rev})
		}
		eng := strings.ToLower(strings.TrimSpace(engine))
		if eng == "vllm" || eng == "sglang" {
			hasRevArg := false
			for _, a := range c.Args {
				if a == "--revision" || strings.HasPrefix(a, "--revision=") {
					hasRevArg = true
					break
				}
			}
			if !hasRevArg {
				c.Args = append(c.Args, "--revision", rev)
			}
		}
	}
}

// ExportStandaloneYAML renders a single KubeOcto Model CR (plus optional ModelServers and ModelCache)
// into standard multi-document Kubernetes YAML (v1 PVC + apps/v1 Deployment + v1 Service)
// that can be applied directly on any cluster without KubeOcto installed.
func ExportStandaloneYAML(model *v1alpha1.Model, servers map[string]*v1alpha1.ModelServer, mc *v1alpha1.ModelCache, opts ExportOptions) ([]byte, error) {
	if model == nil {
		return nil, fmt.Errorf("model is required")
	}
	caches := map[string]*v1alpha1.ModelCache{}
	if mc != nil && mc.Name != "" {
		caches[mc.Name] = mc
		if mc.Namespace != "" {
			caches[mc.Namespace+"/"+mc.Name] = mc
		}
	}
	return ExportModelsStandaloneYAML([]*v1alpha1.Model{model}, servers, caches, nil, opts)
}

// ExportModelsStandaloneYAML renders one or more KubeOcto Model CRs (plus optional ModelServers,
// ModelCaches, and live PersistentVolumeClaims) into a single clean multi-document Kubernetes YAML.
// Shared PVCs referenced across multiple Models are automatically deduplicated.
func ExportModelsStandaloneYAML(
	models []*v1alpha1.Model,
	servers map[string]*v1alpha1.ModelServer,
	caches map[string]*v1alpha1.ModelCache,
	pvcs map[string]*corev1.PersistentVolumeClaim,
	opts ExportOptions,
) ([]byte, error) {
	if len(models) == 0 {
		return nil, fmt.Errorf("at least one model is required")
	}

	lookupServer := func(ns, name string) *v1alpha1.ModelServer {
		if servers == nil {
			return nil
		}
		if s, ok := servers[ns+"/"+name]; ok && s != nil {
			return s
		}
		return servers[name]
	}
	lookupCache := func(ns, name string) *v1alpha1.ModelCache {
		if caches == nil {
			return nil
		}
		if c, ok := caches[ns+"/"+name]; ok && c != nil {
			return c
		}
		return caches[name]
	}
	lookupPVC := func(ns, name string) *corev1.PersistentVolumeClaim {
		if pvcs == nil {
			return nil
		}
		if p, ok := pvcs[ns+"/"+name]; ok && p != nil {
			return p
		}
		return pvcs[name]
	}

	var pvcDocs [][]byte
	var workloadDocs [][]byte
	seenPVCs := map[string]bool{}
	var exportedModelNames []string

	emitPVC := func(pvc corev1.PersistentVolumeClaim) error {
		key := pvc.Namespace + "/" + pvc.Name
		if seenPVCs[key] {
			return nil
		}
		seenPVCs[key] = true
		b, err := marshalCleanK8sObject(pvc)
		if err != nil {
			return err
		}
		pvcDocs = append(pvcDocs, b)
		return nil
	}

	for _, model := range models {
		if model == nil {
			continue
		}
		if model.Spec.Kubernetes == nil || len(model.Spec.Kubernetes.Template.Spec.Containers) == 0 {
			if len(models) == 1 {
				return nil, fmt.Errorf("model %q has no spec.kubernetes pod template (engine=%q cannot be exported as a Kubernetes Deployment)", model.Name, model.Spec.Engine)
			}
			continue
		}

		origNS := model.Namespace
		if origNS == "" {
			origNS = "default"
		}
		ns := strings.TrimSpace(opts.Namespace)
		if ns == "" {
			ns = origNS
		}

		// Resolve ModelCache (if cacheRef is set).
		var effectiveMC *v1alpha1.ModelCache
		if model.Spec.CacheRef != nil && strings.TrimSpace(model.Spec.CacheRef.Name) != "" {
			refName := strings.TrimSpace(model.Spec.CacheRef.Name)
			effectiveMC = lookupCache(origNS, refName)
			if effectiveMC == nil {
				effectiveMC = &v1alpha1.ModelCache{
					ObjectMeta: metav1.ObjectMeta{
						Name:      refName,
						Namespace: ns,
					},
				}
			}
		}

		// Determine deployment targets (single portable deployment or one per Kubernetes serverRef).
		type target struct {
			depName    string
			serverName string
			server     *v1alpha1.ModelServer
		}
		var targets []target
		if opts.Portable || len(model.Spec.ServerRefs) == 0 {
			var firstSrv *v1alpha1.ModelServer
			for _, ref := range model.Spec.ServerRefs {
				if s := lookupServer(origNS, ref); s != nil && (s.Spec.Type == "" || s.Spec.Type == v1alpha1.ServerTypeKubernetes) {
					firstSrv = s
					break
				}
			}
			targets = []target{{depName: model.Name, server: firstSrv}}
		} else {
			for _, ref := range model.Spec.ServerRefs {
				srv := lookupServer(origNS, ref)
				if srv != nil && srv.Spec.Type != "" && srv.Spec.Type != v1alpha1.ServerTypeKubernetes {
					continue
				}
				depName := fmt.Sprintf("%s-%s", model.Name, ref)
				if model.Spec.Kubernetes.DeploymentNames != nil {
					if override, ok := model.Spec.Kubernetes.DeploymentNames[ref]; ok && strings.TrimSpace(override) != "" {
						depName = strings.TrimSpace(override)
					}
				}
				targets = append(targets, target{depName: depName, serverName: ref, server: srv})
			}
			if len(targets) == 0 {
				if len(models) == 1 {
					return nil, fmt.Errorf("model %q has no Kubernetes serverRefs to export", model.Name)
				}
				continue
			}
		}

		// Emit connected PVCs (ModelCache PVC + any explicit template volume PVCs).
		if opts.IncludePVCs {
			if effectiveMC != nil && model.Spec.CacheRef != nil {
				cachePVCName := effectiveMC.Status.PVCName
				if cachePVCName == "" {
					if effectiveMC.Spec.Storage.ExistingPVC != "" {
						cachePVCName = effectiveMC.Spec.Storage.ExistingPVC
					} else {
						cachePVCName = effectiveMC.Name
					}
				}
				if livePVC := lookupPVC(origNS, cachePVCName); livePVC != nil {
					if err := emitPVC(sanitizeStandalonePVC(livePVC, ns)); err != nil {
						return nil, err
					}
				} else if synth, ok := buildStandaloneCachePVC(ns, cachePVCName, effectiveMC); ok {
					if err := emitPVC(synth); err != nil {
						return nil, err
					}
				}
			}
			for _, vol := range model.Spec.Kubernetes.Template.Spec.Volumes {
				if vol.PersistentVolumeClaim != nil && strings.TrimSpace(vol.PersistentVolumeClaim.ClaimName) != "" {
					claim := strings.TrimSpace(vol.PersistentVolumeClaim.ClaimName)
					if livePVC := lookupPVC(origNS, claim); livePVC != nil {
						if err := emitPVC(sanitizeStandalonePVC(livePVC, ns)); err != nil {
							return nil, err
						}
					}
				}
			}
		}

		replicas := int32(1)
		if model.Spec.Replicas != nil {
			replicas = *model.Spec.Replicas
		}

		multiServer := len(targets) > 1
		var exportedDeps []appsv1.Deployment

		for _, t := range targets {
			kvPVCName := ""
			if model.Spec.KVOffload != nil && model.Spec.KVOffload.Enabled {
				if t.serverName != "" {
					kvPVCName = fmt.Sprintf("%s-%s-kv", model.Name, t.serverName)
				} else {
					kvPVCName = fmt.Sprintf("%s-kv", model.Name)
				}
				if opts.IncludePVCs && opts.IncludeKVOffloadPVC {
					if livePVC := lookupPVC(origNS, kvPVCName); livePVC != nil {
						if err := emitPVC(sanitizeStandalonePVC(livePVC, ns)); err != nil {
							return nil, err
						}
					} else {
						pvc := buildStandaloneKVOffloadPVC(ns, kvPVCName, model.Name, model.Spec.KVOffload)
						if err := emitPVC(pvc); err != nil {
							return nil, err
						}
					}
				}
			}

			dep := buildStandaloneDeployment(model, ns, t.depName, t.server, replicas, effectiveMC, len(targets), kvPVCName, opts.Portable, multiServer)
			exportedDeps = append(exportedDeps, dep)
			b, err := marshalCleanK8sObject(dep)
			if err != nil {
				return nil, err
			}
			workloadDocs = append(workloadDocs, b)
		}

		if opts.IncludeService {
			svc := buildStandaloneService(model, ns, exportedDeps, multiServer)
			b, err := marshalCleanK8sObject(svc)
			if err != nil {
				return nil, err
			}
			workloadDocs = append(workloadDocs, b)
		}

		exportedModelNames = append(exportedModelNames, ns+"/"+model.Name)
	}

	if len(exportedModelNames) == 0 {
		return nil, fmt.Errorf("no Kubernetes-backed models found to export")
	}

	docs := make([][]byte, 0, len(pvcDocs)+len(workloadDocs))
	docs = append(docs, pvcDocs...)
	docs = append(docs, workloadDocs...)

	var out bytes.Buffer
	modeLabel := "cluster-pinned"
	if opts.Portable {
		modeLabel = "portable"
	}
	if len(exportedModelNames) == 1 {
		fmt.Fprintf(&out, "# Exported from KubeOcto Model %s (%s)\n", exportedModelNames[0], modeLabel)
	} else {
		fmt.Fprintf(&out, "# Exported from %d KubeOcto Models (%s): %s\n", len(exportedModelNames), modeLabel, strings.Join(exportedModelNames, ", "))
	}
	out.WriteString("# Standalone Kubernetes manifests — apply with `kubectl apply -f` on any cluster (no KubeOcto required).\n")
	for i, d := range docs {
		if i > 0 {
			out.WriteString("---\n")
		}
		out.Write(d)
	}
	return out.Bytes(), nil
}

// ParseAndExportYAML parses a single- or multi-document YAML containing one or more KubeOcto Models
// (and optionally accompanying ModelServer, ModelCache, and PersistentVolumeClaim documents) and
// exports standalone Kubernetes PVC + Deployment + Service YAML.
func ParseAndExportYAML(raw []byte, opts ExportOptions) ([]byte, error) {
	chunks := splitYAMLDocuments(raw)
	var models []*v1alpha1.Model
	servers := map[string]*v1alpha1.ModelServer{}
	caches := map[string]*v1alpha1.ModelCache{}
	pvcs := map[string]*corev1.PersistentVolumeClaim{}

	for _, chunk := range chunks {
		trimmed := bytes.TrimSpace(chunk)
		if len(trimmed) == 0 {
			continue
		}
		var header struct {
			Kind string `json:"kind"`
		}
		if err := sigyaml.Unmarshal(trimmed, &header); err != nil {
			return nil, fmt.Errorf("invalid YAML document: %w", err)
		}
		switch header.Kind {
		case "Model":
			var m v1alpha1.Model
			if err := sigyaml.Unmarshal(trimmed, &m); err != nil {
				return nil, fmt.Errorf("invalid Model YAML: %w", err)
			}
			models = append(models, &m)
		case "ModelServer":
			var s v1alpha1.ModelServer
			if err := sigyaml.Unmarshal(trimmed, &s); err != nil {
				return nil, fmt.Errorf("invalid ModelServer YAML: %w", err)
			}
			if s.Name != "" {
				cp := s
				servers[s.Name] = &cp
				if s.Namespace != "" {
					servers[s.Namespace+"/"+s.Name] = &cp
				}
			}
		case "ModelCache":
			var c v1alpha1.ModelCache
			if err := sigyaml.Unmarshal(trimmed, &c); err != nil {
				return nil, fmt.Errorf("invalid ModelCache YAML: %w", err)
			}
			if c.Name != "" {
				cp := c
				caches[c.Name] = &cp
				if c.Namespace != "" {
					caches[c.Namespace+"/"+c.Name] = &cp
				}
			}
		case "PersistentVolumeClaim":
			var p corev1.PersistentVolumeClaim
			if err := sigyaml.Unmarshal(trimmed, &p); err != nil {
				return nil, fmt.Errorf("invalid PersistentVolumeClaim YAML: %w", err)
			}
			if p.Name != "" {
				cp := p
				pvcs[p.Name] = &cp
				if p.Namespace != "" {
					pvcs[p.Namespace+"/"+p.Name] = &cp
				}
			}
		}
	}
	if len(models) == 0 {
		return nil, fmt.Errorf("no KubeOcto Model document found in YAML input")
	}
	return ExportModelsStandaloneYAML(models, servers, caches, pvcs, opts)
}

func buildStandaloneDeployment(
	model *v1alpha1.Model,
	ns, depName string,
	srv *v1alpha1.ModelServer,
	replicas int32,
	mc *v1alpha1.ModelCache,
	serverCount int,
	kvPVCName string,
	portable bool,
	multiServer bool,
) appsv1.Deployment {
	labels := map[string]string{"app": depName}
	var annotations map[string]string
	if model.Spec.Kubernetes.DeploymentMetadata != nil {
		for k, v := range model.Spec.Kubernetes.DeploymentMetadata.Labels {
			labels[k] = v
		}
		if len(model.Spec.Kubernetes.DeploymentMetadata.Annotations) > 0 {
			annotations = map[string]string{}
			for k, v := range model.Spec.Kubernetes.DeploymentMetadata.Annotations {
				if strings.HasPrefix(k, "kubeocto.io/") {
					continue
				}
				annotations[k] = v
			}
			if len(annotations) == 0 {
				annotations = nil
			}
		}
	}

	strategy := appsv1.DeploymentStrategy{Type: appsv1.RecreateDeploymentStrategyType}
	if model.Spec.Kubernetes.Strategy != nil {
		strategy = *model.Spec.Kubernetes.Strategy.DeepCopy()
	}

	matchLabels := map[string]string{"app": depName}
	tpl := *model.Spec.Kubernetes.Template.DeepCopy()
	if mc != nil && model.Spec.CacheRef != nil {
		_ = InjectCacheIntoPodSpec(&tpl.Spec, model.Spec.CacheRef, mc, serverCount)
	}
	if kvPVCName != "" && model.Spec.KVOffload != nil && model.Spec.KVOffload.Enabled {
		InjectKVOffloadIntoPodSpec(&tpl.Spec, model.Spec.KVOffload, kvPVCName)
	}
	if model.Spec.Provenance != nil {
		ApplyProvenanceToPodSpec(&tpl.Spec, model.Spec.Engine, model.Spec.Provenance)
	}
	if tpl.Labels == nil {
		tpl.Labels = map[string]string{}
	}
	tpl.Labels["app"] = depName
	if multiServer {
		tpl.Labels["app.kubernetes.io/name"] = model.Name
	}

	if srv != nil && srv.Spec.Kubernetes != nil {
		if !portable && strings.TrimSpace(srv.Spec.Kubernetes.NodeName) != "" {
			if tpl.Spec.NodeSelector == nil {
				tpl.Spec.NodeSelector = map[string]string{}
			}
			tpl.Spec.NodeSelector["kubernetes.io/hostname"] = srv.Spec.Kubernetes.NodeName
		}
		if tpl.Spec.RuntimeClassName == nil && srv.Spec.Kubernetes.RuntimeClassName != "" {
			rc := srv.Spec.Kubernetes.RuntimeClassName
			tpl.Spec.RuntimeClassName = &rc
		}
		if !tpl.Spec.HostNetwork && srv.Spec.Kubernetes.DefaultHostNetwork {
			tpl.Spec.HostNetwork = true
		}
	}
	if portable && tpl.Spec.NodeSelector != nil {
		delete(tpl.Spec.NodeSelector, "kubernetes.io/hostname")
		if len(tpl.Spec.NodeSelector) == 0 {
			tpl.Spec.NodeSelector = nil
		}
	}

	return appsv1.Deployment{
		TypeMeta: metav1.TypeMeta{
			APIVersion: "apps/v1",
			Kind:       "Deployment",
		},
		ObjectMeta: metav1.ObjectMeta{
			Name:        depName,
			Namespace:   ns,
			Labels:      labels,
			Annotations: annotations,
		},
		Spec: appsv1.DeploymentSpec{
			Replicas: &replicas,
			Strategy: strategy,
			Selector: &metav1.LabelSelector{MatchLabels: matchLabels},
			Template: tpl,
		},
	}
}

func buildStandaloneService(model *v1alpha1.Model, ns string, deps []appsv1.Deployment, multiServer bool) corev1.Service {
	svcName := ""
	svcType := corev1.ServiceTypeClusterIP
	var port, targetPort int32
	var annotations map[string]string

	if model.Spec.Service != nil {
		svcName = strings.TrimSpace(model.Spec.Service.Name)
		if model.Spec.Service.Type != "" {
			svcType = model.Spec.Service.Type
		}
		port = model.Spec.Service.Port
		targetPort = model.Spec.Service.TargetPort
		if len(model.Spec.Service.Annotations) > 0 {
			annotations = map[string]string{}
			for k, v := range model.Spec.Service.Annotations {
				if strings.HasPrefix(k, "kubeocto.io/") {
					continue
				}
				annotations[k] = v
			}
			if len(annotations) == 0 {
				annotations = nil
			}
		}
	}
	if svcName == "" {
		svcName = strings.ReplaceAll(model.Name, ".", "-")
	}
	if port <= 0 {
		port = model.Spec.Port
	}
	if port <= 0 && len(deps) > 0 {
		for _, c := range deps[0].Spec.Template.Spec.Containers {
			for _, p := range c.Ports {
				if p.ContainerPort > 0 {
					port = p.ContainerPort
					break
				}
			}
			if port > 0 {
				break
			}
		}
	}
	if port <= 0 {
		port = 8000
	}
	if targetPort <= 0 {
		if model.Spec.Port > 0 {
			targetPort = model.Spec.Port
		} else {
			targetPort = port
		}
	}

	selector := map[string]string{"app": model.Name}
	if multiServer {
		selector = map[string]string{"app.kubernetes.io/name": model.Name}
	} else if len(deps) == 1 {
		selector = map[string]string{"app": deps[0].Name}
	}

	return corev1.Service{
		TypeMeta: metav1.TypeMeta{
			APIVersion: "v1",
			Kind:       "Service",
		},
		ObjectMeta: metav1.ObjectMeta{
			Name:        svcName,
			Namespace:   ns,
			Labels:      map[string]string{"app": svcName},
			Annotations: annotations,
		},
		Spec: corev1.ServiceSpec{
			Type:     svcType,
			Selector: selector,
			Ports: []corev1.ServicePort{{
				Name:       "http",
				Protocol:   corev1.ProtocolTCP,
				Port:       port,
				TargetPort: intstr.FromInt32(targetPort),
			}},
		},
	}
}

func buildStandaloneKVOffloadPVC(ns, pvcName, modelName string, kv *v1alpha1.KVOffloadSpec) corev1.PersistentVolumeClaim {
	sizeStr := strings.TrimSpace(kv.Size)
	if sizeStr == "" {
		sizeStr = "100Gi"
	}
	qty, err := resource.ParseQuantity(sizeStr)
	if err != nil {
		qty = resource.MustParse("100Gi")
	}
	pvc := corev1.PersistentVolumeClaim{
		TypeMeta: metav1.TypeMeta{
			APIVersion: "v1",
			Kind:       "PersistentVolumeClaim",
		},
		ObjectMeta: metav1.ObjectMeta{
			Name:      pvcName,
			Namespace: ns,
			Labels:    map[string]string{"app": modelName},
		},
		Spec: corev1.PersistentVolumeClaimSpec{
			AccessModes: []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce},
			Resources: corev1.VolumeResourceRequirements{
				Requests: corev1.ResourceList{
					corev1.ResourceStorage: qty,
				},
			},
		},
	}
	if sc := strings.TrimSpace(kv.StorageClassName); sc != "" {
		pvc.Spec.StorageClassName = &sc
	}
	return pvc
}

// buildStandaloneCachePVC synthesizes a portable PersistentVolumeClaim from a ModelCache CR's
// storage spec when no live cluster PVC object is available.
func buildStandaloneCachePVC(ns, pvcName string, mc *v1alpha1.ModelCache) (corev1.PersistentVolumeClaim, bool) {
	if mc == nil || pvcName == "" {
		return corev1.PersistentVolumeClaim{}, false
	}
	sizeStr := strings.TrimSpace(mc.Spec.Storage.Size)
	if sizeStr == "" && mc.Spec.Storage.StorageClassName == "" && len(mc.Spec.Storage.AccessModes) == 0 {
		return corev1.PersistentVolumeClaim{}, false
	}
	if sizeStr == "" {
		sizeStr = "100Gi"
	}
	qty, err := resource.ParseQuantity(sizeStr)
	if err != nil {
		qty = resource.MustParse("100Gi")
	}
	var modes []corev1.PersistentVolumeAccessMode
	for _, m := range mc.Spec.Storage.AccessModes {
		switch strings.TrimSpace(m) {
		case "RWX", string(corev1.ReadWriteMany):
			modes = append(modes, corev1.ReadWriteMany)
		case "ROX", string(corev1.ReadOnlyMany):
			modes = append(modes, corev1.ReadOnlyMany)
		case "RWO", string(corev1.ReadWriteOnce):
			modes = append(modes, corev1.ReadWriteOnce)
		}
	}
	if len(modes) == 0 {
		modes = []corev1.PersistentVolumeAccessMode{corev1.ReadWriteMany}
	}
	pvc := corev1.PersistentVolumeClaim{
		TypeMeta: metav1.TypeMeta{
			APIVersion: "v1",
			Kind:       "PersistentVolumeClaim",
		},
		ObjectMeta: metav1.ObjectMeta{
			Name:      pvcName,
			Namespace: ns,
			Labels:    map[string]string{"app.kubernetes.io/component": "model-cache"},
		},
		Spec: corev1.PersistentVolumeClaimSpec{
			AccessModes: modes,
			Resources: corev1.VolumeResourceRequirements{
				Requests: corev1.ResourceList{
					corev1.ResourceStorage: qty,
				},
			},
		},
	}
	if sc := strings.TrimSpace(mc.Spec.Storage.StorageClassName); sc != "" {
		pvc.Spec.StorageClassName = &sc
	}
	return pvc, true
}

// sanitizeStandalonePVC strips cluster-specific runtime metadata, PV binding fields, and
// KubeOcto operator annotations from a live PersistentVolumeClaim so it can be cleanly
// re-applied on another cluster.
func sanitizeStandalonePVC(src *corev1.PersistentVolumeClaim, targetNS string) corev1.PersistentVolumeClaim {
	spec := *src.Spec.DeepCopy()
	spec.VolumeName = ""
	spec.DataSource = nil
	spec.DataSourceRef = nil

	var labels map[string]string
	for k, v := range src.Labels {
		if strings.HasPrefix(k, "kubeocto.io/") {
			continue
		}
		if labels == nil {
			labels = map[string]string{}
		}
		labels[k] = v
	}
	var annotations map[string]string
	for k, v := range src.Annotations {
		if strings.HasPrefix(k, "kubeocto.io/") ||
			strings.HasPrefix(k, "pv.kubernetes.io/") ||
			strings.HasPrefix(k, "volume.kubernetes.io/") ||
			strings.HasPrefix(k, "volume.beta.kubernetes.io/") ||
			k == "kubectl.kubernetes.io/last-applied-configuration" {
			continue
		}
		if annotations == nil {
			annotations = map[string]string{}
		}
		annotations[k] = v
	}

	return corev1.PersistentVolumeClaim{
		TypeMeta: metav1.TypeMeta{
			APIVersion: "v1",
			Kind:       "PersistentVolumeClaim",
		},
		ObjectMeta: metav1.ObjectMeta{
			Name:        src.Name,
			Namespace:   targetNS,
			Labels:      labels,
			Annotations: annotations,
		},
		Spec: spec,
	}
}

// marshalCleanK8sObject serializes a Kubernetes API struct to YAML after removing
// noisy empty fields (creationTimestamp: null, empty status: {}, empty resources: {}).
func marshalCleanK8sObject(obj any) ([]byte, error) {
	rawJSON, err := json.Marshal(obj)
	if err != nil {
		return nil, err
	}
	var m map[string]any
	if err := json.Unmarshal(rawJSON, &m); err != nil {
		return nil, err
	}
	cleanK8sMap(m)
	return sigyaml.Marshal(m)
}

func cleanK8sMap(m map[string]any) {
	delete(m, "status")
	if meta, ok := m["metadata"].(map[string]any); ok {
		delete(meta, "creationTimestamp")
		if len(meta) == 0 {
			delete(m, "metadata")
		}
	}
	if spec, ok := m["spec"].(map[string]any); ok {
		if tpl, ok := spec["template"].(map[string]any); ok {
			if tmeta, ok := tpl["metadata"].(map[string]any); ok {
				delete(tmeta, "creationTimestamp")
				if len(tmeta) == 0 {
					delete(tpl, "metadata")
				}
			}
			if tspec, ok := tpl["spec"].(map[string]any); ok {
				cleanEmptyContainerResources(tspec, "containers")
				cleanEmptyContainerResources(tspec, "initContainers")
			}
		}
	}
}

func cleanEmptyContainerResources(podSpec map[string]any, key string) {
	list, ok := podSpec[key].([]any)
	if !ok {
		return
	}
	for _, item := range list {
		c, ok := item.(map[string]any)
		if !ok {
			continue
		}
		if res, ok := c["resources"].(map[string]any); ok && len(res) == 0 {
			delete(c, "resources")
		}
	}
}

var yamlDocSepRe = regexp.MustCompile(`(?m)^---\s*$`)

func splitYAMLDocuments(raw []byte) [][]byte {
	idxs := yamlDocSepRe.FindAllIndex(raw, -1)
	if len(idxs) == 0 {
		return [][]byte{raw}
	}
	var out [][]byte
	start := 0
	for _, idx := range idxs {
		out = append(out, raw[start:idx[0]])
		start = idx[1]
	}
	out = append(out, raw[start:])
	return out
}
