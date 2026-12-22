package ui

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strconv"
	"strings"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/intstr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	sigyaml "sigs.k8s.io/yaml"

	v1alpha1 "github.com/kubeocto/kubeocto/api/v1alpha1"
	"github.com/kubeocto/kubeocto/internal/smoke"
)

func (s *Server) handleListModels(w http.ResponseWriter, r *http.Request) {
	ns := r.URL.Query().Get("namespace")
	var list v1alpha1.ModelList
	var opts []client.ListOption
	if ns != "" && ns != "all" {
		opts = append(opts, client.InNamespace(ns))
	}
	if err := s.Client.List(r.Context(), &list, opts...); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	sort.Slice(list.Items, func(i, j int) bool {
		if list.Items[i].Namespace != list.Items[j].Namespace {
			return list.Items[i].Namespace < list.Items[j].Namespace
		}
		return list.Items[i].Name < list.Items[j].Name
	})
	writeJSON(w, http.StatusOK, map[string]any{"items": list.Items})
}

func (s *Server) handleModelYAML(w http.ResponseWriter, r *http.Request) {
	ns, name := r.PathValue("ns"), r.PathValue("name")
	var m v1alpha1.Model
	if err := s.Client.Get(r.Context(), types.NamespacedName{Namespace: ns, Name: name}, &m); err != nil {
		writeErr(w, http.StatusNotFound, err.Error())
		return
	}
	m.ManagedFields = nil
	m.UID = ""
	m.ResourceVersion = ""
	m.Generation = 0
	m.CreationTimestamp = metav1.Time{}
	if m.Annotations != nil {
		delete(m.Annotations, "kubectl.kubernetes.io/last-applied-configuration")
		if len(m.Annotations) == 0 {
			m.Annotations = nil
		}
	}
	if m.APIVersion == "" {
		m.APIVersion = v1alpha1.GroupVersion.String()
	}
	if m.Kind == "" {
		m.Kind = "Model"
	}
	b, err := sigyaml.Marshal(m)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	w.Header().Set("Content-Type", "text/yaml; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(b)
}

func (s *Server) handleCreateModelYAML(w http.ResponseWriter, r *http.Request) {
	raw, err := io.ReadAll(io.LimitReader(r.Body, 2<<20))
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	var m v1alpha1.Model
	if err := sigyaml.Unmarshal(raw, &m); err != nil {
		writeErr(w, http.StatusBadRequest, fmt.Sprintf("invalid YAML: %v", err))
		return
	}
	if m.Name == "" || m.Namespace == "" {
		writeErr(w, http.StatusBadRequest, "metadata.name and metadata.namespace are required in YAML")
		return
	}
	m.ResourceVersion = ""
	if err := s.Client.Create(r.Context(), &m); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, m)
}

func (s *Server) handlePutModelYAML(w http.ResponseWriter, r *http.Request) {
	ns, name := r.PathValue("ns"), r.PathValue("name")
	raw, err := io.ReadAll(io.LimitReader(r.Body, 2<<20))
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	var incoming v1alpha1.Model
	if err := sigyaml.Unmarshal(raw, &incoming); err != nil {
		writeErr(w, http.StatusBadRequest, fmt.Sprintf("invalid YAML: %v", err))
		return
	}
	var existing v1alpha1.Model
	if err := s.Client.Get(r.Context(), types.NamespacedName{Namespace: ns, Name: name}, &existing); err != nil {
		writeErr(w, http.StatusNotFound, err.Error())
		return
	}
	existing.Spec = incoming.Spec
	if incoming.Labels != nil {
		existing.Labels = incoming.Labels
	}
	if incoming.Annotations != nil {
		existing.Annotations = incoming.Annotations
	}
	if err := s.Client.Update(r.Context(), &existing); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, existing)
}

type vllmParams struct {
	Image         string `json:"image,omitempty"`
	Port          int32  `json:"port,omitempty"`
	MemoryRequest string `json:"memoryRequest,omitempty"`
	GpuMemUtil    string `json:"gpuMemUtil,omitempty"`
	MaxModelLen   string `json:"maxModelLen,omitempty"`
	MaxNumSeqs    string `json:"maxNumSeqs,omitempty"`
	KvCacheDtype  string `json:"kvCacheDtype,omitempty"`
	Reasoning     string `json:"reasoningParser,omitempty"`
	ToolParser    string `json:"toolCallParser,omitempty"`
	ExtraArgs     string `json:"extraArgs,omitempty"`
	MemGuardGiB   int    `json:"memGuardGiB,omitempty"`
	ModelsHostDir string `json:"modelsHostDir,omitempty"`
}

type smokeTestParams struct {
	Enabled        bool   `json:"enabled"`
	Type           string `json:"type,omitempty"`
	Path           string `json:"path,omitempty"`
	ExpectContains string `json:"expectContains,omitempty"`
}

type serviceParams struct {
	Enabled bool   `json:"enabled"`
	Name    string `json:"name,omitempty"`
	Port    int32  `json:"port,omitempty"`
}

type patchModelRequest struct {
	State          *v1alpha1.ModelState      `json:"state,omitempty"`
	Replicas       *int32                    `json:"replicas,omitempty"`
	ServerRefs     []string                  `json:"serverRefs,omitempty"`
	Pinned         *bool                     `json:"pinned,omitempty"`
	Settings       map[string]any            `json:"settings,omitempty"`
	VLLM           *vllmParams               `json:"vllm,omitempty"`
	SmokeTest      *smokeTestParams          `json:"smokeTest,omitempty"`
	Service        *serviceParams            `json:"service,omitempty"`
	SourceRepo     *string                   `json:"sourceRepo,omitempty"`
	CacheRef       *v1alpha1.CacheRefSpec    `json:"cacheRef,omitempty"`
	ClearCache     bool                      `json:"clearCache,omitempty"`
	KVOffload      *v1alpha1.KVOffloadSpec   `json:"kvOffload,omitempty"`
	ClearKVOffload bool                      `json:"clearKVOffload,omitempty"`
	Provenance     *v1alpha1.ModelProvenance `json:"provenance,omitempty"`
}

func (s *Server) handlePatchModel(w http.ResponseWriter, r *http.Request) {
	ns, name := r.PathValue("ns"), r.PathValue("name")

	var req patchModelRequest
	if err := decodeJSON(r.Body, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}

	var m v1alpha1.Model
	if err := s.Client.Get(r.Context(), types.NamespacedName{Namespace: ns, Name: name}, &m); err != nil {
		writeErr(w, http.StatusNotFound, err.Error())
		return
	}

	if err := applyModelStatePatch(&m, req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := applyOmlxModelPatch(&m, req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	applyVLLMModelPatch(&m, req.VLLM)
	applyModelAuxiliaryPatch(&m, req)

	if err := s.Client.Update(r.Context(), &m); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, m)
}

func applyModelStatePatch(m *v1alpha1.Model, req patchModelRequest) error {
	if req.State != nil {
		switch *req.State {
		case v1alpha1.ModelStateLoaded, v1alpha1.ModelStateOnDemand, v1alpha1.ModelStateUnloaded:
			m.Spec.State = *req.State
		default:
			return fmt.Errorf("invalid state %q", *req.State)
		}
	}
	if req.Replicas != nil {
		rVal := *req.Replicas
		if rVal < 0 {
			rVal = 0
		}
		m.Spec.Replicas = &rVal
		if rVal == 0 {
			m.Spec.State = v1alpha1.ModelStateUnloaded
		} else if m.Spec.State == v1alpha1.ModelStateUnloaded || m.Spec.State == "" {
			m.Spec.State = v1alpha1.ModelStateLoaded
		}
	}
	if len(req.ServerRefs) > 0 {
		m.Spec.ServerRef = ""
		m.Spec.ServerRefs = req.ServerRefs
	}
	return nil
}

func applyOmlxModelPatch(m *v1alpha1.Model, req patchModelRequest) error {
	if req.Pinned == nil && len(req.Settings) == 0 {
		return nil
	}
	if m.Spec.Omlx == nil {
		m.Spec.Omlx = &v1alpha1.OmlxModelConfig{}
	}
	if req.Pinned != nil {
		p := *req.Pinned
		m.Spec.Omlx.Pinned = &p
	}
	if len(req.Settings) == 0 {
		return nil
	}
	merged := map[string]any{}
	if m.Spec.Omlx.Settings != nil && len(m.Spec.Omlx.Settings.Raw) > 0 {
		_ = json.Unmarshal(m.Spec.Omlx.Settings.Raw, &merged)
	}
	for k, v := range req.Settings {
		merged[k] = v
	}
	raw, err := json.Marshal(merged)
	if err != nil {
		return err
	}
	m.Spec.Omlx.Settings = &apiextensionsv1.JSON{Raw: raw}
	return nil
}

func applyVLLMModelPatch(m *v1alpha1.Model, vllm *vllmParams) {
	if vllm == nil || m.Spec.Kubernetes == nil || len(m.Spec.Kubernetes.Template.Spec.Containers) == 0 {
		return
	}
	c := &m.Spec.Kubernetes.Template.Spec.Containers[0]
	if vllm.Image != "" {
		c.Image = vllm.Image
	}
	if vllm.MemoryRequest != "" {
		if q, err := resource.ParseQuantity(vllm.MemoryRequest); err == nil {
			if c.Resources.Requests == nil {
				c.Resources.Requests = corev1.ResourceList{}
			}
			c.Resources.Requests[corev1.ResourceMemory] = q
		}
	}
	upsertArgFlag(&c.Args, "--gpu-memory-utilization", vllm.GpuMemUtil)
	upsertArgFlag(&c.Args, "--max-model-len", vllm.MaxModelLen)
	upsertArgFlag(&c.Args, "--max-num-seqs", vllm.MaxNumSeqs)
	upsertArgFlag(&c.Args, "--kv-cache-dtype", vllm.KvCacheDtype)
	upsertArgFlag(&c.Args, "--reasoning-parser", vllm.Reasoning)
	upsertArgFlag(&c.Args, "--tool-call-parser", vllm.ToolParser)
}

func upsertArgFlag(args *[]string, flag, val string) {
	if val == "" {
		return
	}
	for i := 0; i < len(*args); i++ {
		if (*args)[i] == flag && i+1 < len(*args) {
			(*args)[i+1] = val
			return
		}
	}
	*args = append(*args, flag, val)
}

func applyModelAuxiliaryPatch(m *v1alpha1.Model, req patchModelRequest) {
	if req.SmokeTest != nil {
		if !req.SmokeTest.Enabled {
			m.Spec.SmokeTest = nil
		} else {
			var authRef *v1alpha1.SecretKeyRef
			if m.Spec.SmokeTest != nil {
				authRef = m.Spec.SmokeTest.AuthSecretRef
			}
			m.Spec.SmokeTest = buildSmokeTestSpec(req.SmokeTest.Type, req.SmokeTest.Path, req.SmokeTest.ExpectContains)
			m.Spec.SmokeTest.AuthSecretRef = authRef
		}
	}
	if req.Service != nil {
		if !req.Service.Enabled {
			m.Spec.Service = nil
		} else {
			m.Spec.Service = &v1alpha1.ModelServiceSpec{
				Enabled: true, Name: req.Service.Name, Type: corev1.ServiceTypeClusterIP, Port: req.Service.Port,
			}
		}
	}
	if req.SourceRepo != nil {
		m.Spec.SourceRepo = strings.TrimSpace(*req.SourceRepo)
	}
	if req.Provenance != nil {
		rev := strings.TrimSpace(req.Provenance.HFRevision)
		dig := strings.TrimSpace(req.Provenance.ImageDigest)
		if rev == "" && dig == "" {
			m.Spec.Provenance = nil
		} else {
			m.Spec.Provenance = &v1alpha1.ModelProvenance{HFRevision: rev, ImageDigest: dig}
		}
	}
	if req.ClearCache {
		m.Spec.CacheRef = nil
	} else if req.CacheRef != nil && strings.TrimSpace(req.CacheRef.Name) != "" {
		m.Spec.CacheRef = req.CacheRef
	}
	if req.ClearKVOffload {
		m.Spec.KVOffload = nil
	} else if req.KVOffload != nil && req.KVOffload.Enabled {
		m.Spec.KVOffload = req.KVOffload
	}
}

type createModelRequest struct {
	Namespace              string                    `json:"namespace"`
	Name                   string                    `json:"name"`
	Engine                 string                    `json:"engine"`
	ModelID                string                    `json:"modelId"`
	ServerRefs             []string                  `json:"serverRefs"`
	State                  string                    `json:"state"`
	Replicas               *int32                    `json:"replicas,omitempty"`
	HFRepo                 string                    `json:"hfRepo,omitempty"`
	Pinned                 bool                      `json:"pinned,omitempty"`
	DeleteFromDiskOnDelete bool                      `json:"deleteFromDiskOnDelete,omitempty"`
	OmlxSettings           map[string]any            `json:"omlxSettings,omitempty"`
	Image                  string                    `json:"image,omitempty"`
	Port                   int32                     `json:"port,omitempty"`
	MemoryRequest          string                    `json:"memoryRequest,omitempty"`
	EnableSmokeTest        bool                      `json:"enableSmokeTest,omitempty"`
	SmokeType              string                    `json:"smokeType,omitempty"`
	SmokePath              string                    `json:"smokePath,omitempty"`
	SmokeExpect            string                    `json:"smokeExpect,omitempty"`
	Service                *serviceParams            `json:"service,omitempty"`
	VLLM                   *vllmParams               `json:"vllm,omitempty"`
	SourceRepo             string                    `json:"sourceRepo,omitempty"`
	CacheRef               *v1alpha1.CacheRefSpec    `json:"cacheRef,omitempty"`
	KVOffload              *v1alpha1.KVOffloadSpec   `json:"kvOffload,omitempty"`
	Provenance             *v1alpha1.ModelProvenance `json:"provenance,omitempty"`
	RemoteTensorFold       bool                      `json:"remoteTensorFold,omitempty"`
	Backend                v1alpha1.ModelBackend     `json:"backend,omitempty"`
	KServe                 *v1alpha1.KServeModelConfig `json:"kserve,omitempty"`
}

func (s *Server) handleCreateModel(w http.ResponseWriter, r *http.Request) {
	var req createModelRequest
	if err := decodeJSON(r.Body, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if req.Namespace == "" || req.Name == "" || req.ModelID == "" || len(req.ServerRefs) == 0 {
		writeErr(w, http.StatusBadRequest, "namespace, name, modelId, and serverRefs are required")
		return
	}

	m := buildModelFromCreateRequest(req)

	if err := s.Client.Create(r.Context(), m); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, m)
}

func (s *Server) handlePreviewModelYAML(w http.ResponseWriter, r *http.Request) {
	var req createModelRequest
	if err := decodeJSON(r.Body, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	applyPreviewDefaults(&req)

	m := buildModelFromCreateRequest(req)
	m.APIVersion = v1alpha1.GroupVersion.String()
	m.Kind = "Model"
	b, err := sigyaml.Marshal(m)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	w.Header().Set("Content-Type", "text/yaml; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(b)
}

func applyPreviewDefaults(req *createModelRequest) {
	if req.Namespace == "" {
		req.Namespace = "default"
	}
	if req.Engine == "" {
		req.Engine = "omlx"
	}
	if req.Engine == "omlx" {
		if req.HFRepo == "" {
			req.HFRepo = "mlx-community/Qwen3-8B-4bit"
		}
		if req.ModelID == "" {
			parts := strings.Split(req.HFRepo, "/")
			req.ModelID = parts[len(parts)-1]
		}
		if req.Name == "" {
			req.Name = "my-omlx-model"
		}
		if len(req.ServerRefs) == 0 {
			req.ServerRefs = []string{"mac-studio"}
		}
		return
	}
	if req.ModelID == "" {
		req.ModelID = "Qwen/Qwen3-8B"
	}
	if req.Name == "" {
		req.Name = "my-vllm-model"
	}
	if len(req.ServerRefs) == 0 {
		req.ServerRefs = []string{"gpu-1"}
	}
}

func (s *Server) handleParseModelYAML(w http.ResponseWriter, r *http.Request) {
	raw, err := io.ReadAll(io.LimitReader(r.Body, 2<<20))
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	var m v1alpha1.Model
	if err := sigyaml.Unmarshal(raw, &m); err != nil {
		writeErr(w, http.StatusBadRequest, fmt.Sprintf("invalid YAML: %v", err))
		return
	}
	writeJSON(w, http.StatusOK, m)
}

func buildModelFromCreateRequest(req createModelRequest) *v1alpha1.Model {
	state := v1alpha1.ModelState(req.State)
	if state == "" {
		state = v1alpha1.ModelStateLoaded
	}

	m := &v1alpha1.Model{
		ObjectMeta: metav1.ObjectMeta{Name: req.Name, Namespace: req.Namespace},
		Spec: v1alpha1.ModelSpec{
			Backend:    req.Backend,
			Engine:     req.Engine,
			ModelID:    req.ModelID,
			SourceRepo: strings.TrimSpace(req.SourceRepo),
			ServerRefs: req.ServerRefs,
			State:      state,
			Replicas:   req.Replicas,
			Port:       req.Port,
		},
	}
	if req.CacheRef != nil && strings.TrimSpace(req.CacheRef.Name) != "" {
		m.Spec.CacheRef = req.CacheRef
	}
	if req.KVOffload != nil && req.KVOffload.Enabled {
		m.Spec.KVOffload = req.KVOffload
	}
	if req.Provenance != nil {
		rev := strings.TrimSpace(req.Provenance.HFRevision)
		dig := strings.TrimSpace(req.Provenance.ImageDigest)
		if rev != "" || dig != "" {
			m.Spec.Provenance = &v1alpha1.ModelProvenance{HFRevision: rev, ImageDigest: dig}
		}
	}

	if req.Engine == "omlx" {
		populateOmlxModelSpec(m, req)
	} else if strings.EqualFold(req.Engine, "tensorfold") && req.RemoteTensorFold {
		populateRemoteTensorFoldSpec(m, req)
	} else if req.Backend == v1alpha1.ModelBackendKServe {
		populateKServeModelSpec(m, req)
	} else {
		populateK8sModelSpec(m, req)
	}
	if req.EnableSmokeTest {
		m.Spec.SmokeTest = buildSmokeTestSpec(req.SmokeType, req.SmokePath, req.SmokeExpect)
	}
	return m
}

func populateOmlxModelSpec(m *v1alpha1.Model, req createModelRequest) {
	p := req.Pinned
	cfg := &v1alpha1.OmlxModelConfig{
		HFRepo:                 req.HFRepo,
		Pinned:                 &p,
		DeleteFromDiskOnDelete: req.DeleteFromDiskOnDelete,
	}
	if len(req.OmlxSettings) > 0 {
		if raw, err := json.Marshal(req.OmlxSettings); err == nil {
			cfg.Settings = &apiextensionsv1.JSON{Raw: raw}
		}
	}
	m.Spec.Omlx = cfg
}

func populateRemoteTensorFoldSpec(m *v1alpha1.Model, req createModelRequest) {
	cfg := &v1alpha1.TensorFoldModelConfig{}
	if req.VLLM != nil {
		if v, err := strconv.Atoi(strings.TrimSpace(req.VLLM.MaxModelLen)); err == nil && v > 0 {
			cfg.Context = int32(v)
		}
		if v, err := strconv.Atoi(strings.TrimSpace(req.VLLM.MaxNumSeqs)); err == nil && v > 0 {
			cfg.Parallel = int32(v)
		}
		if extra := appendExtraArgs(nil, req.VLLM.ExtraArgs); len(extra) > 0 {
			cfg.ExtraArgs = extra
		}
	}
	m.Spec.TensorFold = cfg
}

func populateKServeModelSpec(m *v1alpha1.Model, req createModelRequest) {
	ks := &v1alpha1.KServeModelConfig{
		Kind:           v1alpha1.KServeKindInferenceService,
		DeploymentMode: "Standard",
	}
	if req.KServe != nil {
		ks = req.KServe.DeepCopy()
		if ks.Kind == "" {
			ks.Kind = v1alpha1.KServeKindInferenceService
		}
		if ks.DeploymentMode == "" {
			ks.DeploymentMode = "Standard"
		}
	}
	// If no runtime is selected and custom container args/image were provided via the form,
	// attach them as PredictorTemplate so the KServe driver builds a custom predictor pod.
	if ks.AdoptExisting == nil && strings.TrimSpace(ks.Runtime) == "" && ks.PredictorTemplate == nil {
		tmp := &v1alpha1.Model{Spec: m.Spec}
		populateK8sModelSpec(tmp, req)
		if tmp.Spec.Kubernetes != nil {
			tpl := tmp.Spec.Kubernetes.Template
			ks.PredictorTemplate = &tpl
			m.Spec.Port = tmp.Spec.Port
		}
	}
	m.Spec.Backend = v1alpha1.ModelBackendKServe
	m.Spec.KServe = ks
}

func populateK8sModelSpec(m *v1alpha1.Model, req createModelRequest) {
	isSGLang := strings.EqualFold(req.Engine, "sglang")
	isTensorFold := strings.EqualFold(req.Engine, "tensorfold")
	port := req.Port
	if port <= 0 {
		switch {
		case isSGLang:
			port = 30000
		case isTensorFold:
			port = 8080
		default:
			port = 8000
		}
	}
	img := resolveContainerImage(req, isSGLang)
	ctrName, cmd, args, envVars := buildEngineContainerCommand(req, port)

	container := corev1.Container{
		Name: ctrName, Image: img, Env: envVars, Command: cmd, Args: args,
		Ports: []corev1.ContainerPort{{Name: "http", ContainerPort: port}},
		ReadinessProbe: &corev1.Probe{
			ProbeHandler:  corev1.ProbeHandler{HTTPGet: &corev1.HTTPGetAction{Path: "/health", Port: intstr.FromInt32(port)}},
			PeriodSeconds: 10,
		},
	}
	memReq := req.MemoryRequest
	if req.VLLM != nil && req.VLLM.MemoryRequest != "" {
		memReq = req.VLLM.MemoryRequest
	}
	if memReq != "" {
		if q, err := resource.ParseQuantity(memReq); err == nil {
			container.Resources.Requests = corev1.ResourceList{corev1.ResourceMemory: q}
		}
	}

	podSpec := buildModelPodSpec(container, img, req.VLLM)
	m.Spec.Port = port
	m.Spec.Kubernetes = &v1alpha1.KubernetesModelConfig{
		Strategy: &appsv1.DeploymentStrategy{Type: appsv1.RecreateDeploymentStrategyType},
		Template: corev1.PodTemplateSpec{Spec: podSpec},
	}
	if req.Service != nil && req.Service.Enabled {
		m.Spec.Service = &v1alpha1.ModelServiceSpec{
			Enabled: true, Name: req.Service.Name, Type: corev1.ServiceTypeClusterIP, Port: req.Service.Port,
		}
	}
}

func resolveContainerImage(req createModelRequest, isSGLang bool) string {
	img := req.Image
	if req.VLLM != nil && req.VLLM.Image != "" {
		img = req.VLLM.Image
	}
	if img != "" {
		return img
	}
	if isSGLang {
		return "lmsysorg/sglang:latest"
	}
	if strings.EqualFold(req.Engine, "tensorfold") {
		return "ghcr.io/ashhart/tensorfold:latest"
	}
	return "vllm/vllm-openai:latest"
}

func buildEngineContainerCommand(req createModelRequest, port int32) (string, []string, []string, []corev1.EnvVar) {
	modelArg := req.ModelID
	if req.VLLM != nil && req.VLLM.ModelsHostDir != "" {
		modelArg = "/models"
	}
	engineLower := strings.ToLower(req.Engine)
	switch engineLower {
	case "sglang":
		args := []string{"--model-path", modelArg, "--served-model-name", req.ModelID, "--host", "0.0.0.0", "--port", fmt.Sprintf("%d", port), "--enable-metrics"}
		args = appendSGLangArgs(args, req.VLLM)
		return "sglang", []string{"python3", "-m", "sglang.launch_server"}, args, nil
	case "tensorfold":
		args := []string{"serve", modelArg, "--name", req.ModelID, "--host", "0.0.0.0", "--port", fmt.Sprintf("%d", port)}
		args = appendTensorFoldArgs(args, req.VLLM)
		return "tensorfold", []string{"tensorfold"}, args, nil
	case "nim", "container":
		ctrName := "model"
		var envVars []corev1.EnvVar
		if engineLower == "nim" {
			ctrName = "nim"
			envVars = buildNIMEnvVars(req.VLLM)
		}
		var args []string
		if req.VLLM != nil {
			args = appendExtraArgs(args, req.VLLM.ExtraArgs)
		}
		return ctrName, nil, args, envVars
	default:
		args := []string{modelArg, "--served-model-name", req.ModelID, "--host", "0.0.0.0", "--port", fmt.Sprintf("%d", port)}
		args = appendVLLMArgs(args, req.VLLM)
		return "vllm", []string{"vllm", "serve"}, args, nil
	}
}

func appendSGLangArgs(args []string, v *vllmParams) []string {
	if v == nil {
		return args
	}
	args = appendOptArg(args, "--mem-fraction-static", v.GpuMemUtil)
	args = appendOptArg(args, "--context-length", v.MaxModelLen)
	args = appendOptArg(args, "--max-running-requests", v.MaxNumSeqs)
	args = appendOptArg(args, "--kv-cache-dtype", v.KvCacheDtype)
	args = appendOptArg(args, "--reasoning-parser", v.Reasoning)
	args = appendOptArg(args, "--tool-call-parser", v.ToolParser)
	return appendExtraArgs(args, v.ExtraArgs)
}

func appendTensorFoldArgs(args []string, v *vllmParams) []string {
	if v == nil {
		return args
	}
	args = appendOptArg(args, "--context", v.MaxModelLen)
	args = appendOptArg(args, "--parallel", v.MaxNumSeqs)
	return appendExtraArgs(args, v.ExtraArgs)
}

func appendVLLMArgs(args []string, v *vllmParams) []string {
	if v == nil {
		return args
	}
	args = appendOptArg(args, "--gpu-memory-utilization", v.GpuMemUtil)
	args = appendOptArg(args, "--max-model-len", v.MaxModelLen)
	args = appendOptArg(args, "--max-num-seqs", v.MaxNumSeqs)
	args = appendOptArg(args, "--kv-cache-dtype", v.KvCacheDtype)
	args = appendOptArg(args, "--reasoning-parser", v.Reasoning)
	if v.ToolParser != "" {
		args = append(args, "--enable-auto-tool-choice", "--tool-call-parser", v.ToolParser)
	}
	return appendExtraArgs(args, v.ExtraArgs)
}

func buildNIMEnvVars(v *vllmParams) []corev1.EnvVar {
	if v == nil {
		return nil
	}
	var envVars []corev1.EnvVar
	if v.MaxModelLen != "" {
		envVars = append(envVars, corev1.EnvVar{Name: "NIM_MAX_MODEL_LEN", Value: v.MaxModelLen})
	}
	if v.MaxNumSeqs != "" {
		envVars = append(envVars, corev1.EnvVar{Name: "NIM_MAX_NUM_SEQS", Value: v.MaxNumSeqs})
	}
	return envVars
}

func appendOptArg(args []string, k, v string) []string {
	if v != "" {
		return append(args, k, v)
	}
	return args
}

func appendExtraArgs(args []string, extra string) []string {
	for _, line := range strings.Split(extra, "\n") {
		if line = strings.TrimSpace(line); line != "" {
			args = append(args, strings.Fields(line)...)
		}
	}
	return args
}

func buildModelPodSpec(container corev1.Container, img string, v *vllmParams) corev1.PodSpec {
	podSpec := corev1.PodSpec{Containers: []corev1.Container{container}}
	if v == nil {
		return podSpec
	}
	if v.ModelsHostDir != "" {
		dirType := corev1.HostPathDirectory
		podSpec.Volumes = append(podSpec.Volumes, corev1.Volume{
			Name:         "models",
			VolumeSource: corev1.VolumeSource{HostPath: &corev1.HostPathVolumeSource{Path: v.ModelsHostDir, Type: &dirType}},
		})
		podSpec.Containers[0].VolumeMounts = append(podSpec.Containers[0].VolumeMounts, corev1.VolumeMount{
			Name: "models", MountPath: "/models", ReadOnly: true,
		})
	}
	if v.MemGuardGiB > 0 {
		priv := true
		podSpec.InitContainers = append(podSpec.InitContainers, corev1.Container{
			Name:            "mem-guard",
			Image:           img,
			ImagePullPolicy: corev1.PullIfNotPresent,
			SecurityContext: &corev1.SecurityContext{Privileged: &priv},
			Command: []string{
				"sh", "-c",
				fmt.Sprintf("sync; echo 3 > /proc/sys/vm/drop_caches; sleep 3; a=$(awk '/MemAvailable/{print int($2/1048576)}' /proc/meminfo); echo \"MemAvailable $a GiB (need %d)\"; [ $a -ge %d ] || exit 1", v.MemGuardGiB, v.MemGuardGiB),
			},
		})
	}
	return podSpec
}

func buildSmokeTestSpec(stType, path, expect string) *v1alpha1.SmokeTestSpec {
	rb := true
	if stType == "" {
		stType = "chat"
	}
	spec := &v1alpha1.SmokeTestSpec{
		Type:              stType,
		Path:              path,
		ExpectContains:    expect,
		Timeout:           "120s",
		RollbackOnFailure: &rb,
	}
	switch stType {
	case "chat":
		spec.Prompt = "What is 17*23? Answer with the number only."
		spec.MaxTokens = 256
		if spec.ExpectContains == "" {
			spec.ExpectContains = "391"
		}
	case "http":
		if spec.Path == "" {
			spec.Path = "/health"
		}
	}
	return spec
}

func (s *Server) handleDeleteModel(w http.ResponseWriter, r *http.Request) {
	ns, name := r.PathValue("ns"), r.PathValue("name")
	var m v1alpha1.Model
	if err := s.Client.Get(r.Context(), types.NamespacedName{Namespace: ns, Name: name}, &m); err != nil {
		writeErr(w, http.StatusNotFound, err.Error())
		return
	}
	if err := s.Client.Delete(r.Context(), &m); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"deleted": name})
}

func (s *Server) handleSmokeModel(w http.ResponseWriter, r *http.Request) {
	ns, name := r.PathValue("ns"), r.PathValue("name")
	ctx := r.Context()

	var m v1alpha1.Model
	if err := s.Client.Get(ctx, types.NamespacedName{Namespace: ns, Name: name}, &m); err != nil {
		writeErr(w, http.StatusNotFound, err.Error())
		return
	}
	if m.Spec.SmokeTest == nil {
		writeErr(w, http.StatusBadRequest, "model has no spec.smokeTest configured")
		return
	}

	authToken := s.resolveSmokeModelAuth(ctx, ns, &m)

	type srvResult struct {
		Server string `json:"server"`
		Passed bool   `json:"passed"`
		Error  string `json:"error,omitempty"`
	}
	var results []srvResult
	allPassed := true

	for i := range m.Status.Servers {
		st := &m.Status.Servers[i]
		if st.Address == "" {
			continue
		}
		baseURL := st.Address
		if !strings.HasPrefix(baseURL, "http://") && !strings.HasPrefix(baseURL, "https://") {
			if m.Spec.Port == 0 {
				continue
			}
			baseURL = fmt.Sprintf("http://%s:%d", baseURL, m.Spec.Port)
		}
		if err := smoke.Run(ctx, baseURL, m.Spec.ModelID, authToken, m.Spec.SmokeTest); err != nil {
			allPassed = false
			st.SmokeStatus = "Failed"
			results = append(results, srvResult{Server: st.Server, Passed: false, Error: err.Error()})
		} else {
			st.SmokeStatus = "Passed"
			results = append(results, srvResult{Server: st.Server, Passed: true})
		}
	}
	if len(results) > 0 {
		if allPassed {
			m.Status.SmokeStatus = "Passed"
		} else {
			m.Status.SmokeStatus = "Failed"
		}
		_ = s.Client.Status().Update(ctx, &m)
	}
	writeJSON(w, http.StatusOK, map[string]any{"passed": allPassed, "results": results})
}

func (s *Server) resolveSmokeModelAuth(ctx context.Context, ns string, m *v1alpha1.Model) string {
	var ref *v1alpha1.SecretKeyRef
	if m.Spec.SmokeTest.AuthSecretRef != nil {
		ref = m.Spec.SmokeTest.AuthSecretRef
	} else if m.Spec.Engine == "omlx" {
		srvName := m.Spec.ServerRef
		if srvName == "" && len(m.Spec.ServerRefs) > 0 {
			srvName = m.Spec.ServerRefs[0]
		}
		if srvName != "" {
			var srv v1alpha1.ModelServer
			if err := s.Client.Get(ctx, types.NamespacedName{Namespace: ns, Name: srvName}, &srv); err == nil && srv.Spec.Omlx != nil {
				ref = srv.Spec.Omlx.AuthSecretRef
			}
		}
	}
	if ref == nil {
		return ""
	}
	var sec corev1.Secret
	if err := s.Client.Get(ctx, types.NamespacedName{Namespace: ns, Name: ref.Name}, &sec); err != nil {
		return ""
	}
	return string(sec.Data[ref.Key])
}
