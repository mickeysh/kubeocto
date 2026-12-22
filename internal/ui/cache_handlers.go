package ui

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	storagev1 "k8s.io/api/storage/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	v1alpha1 "github.com/kubeocto/kubeocto/api/v1alpha1"
	"github.com/kubeocto/kubeocto/internal/domain"
)

type storageClassInfo struct {
	Name              string `json:"name"`
	Provisioner       string `json:"provisioner"`
	VolumeBindingMode string `json:"volumeBindingMode,omitempty"`
	IsDefault         bool   `json:"isDefault"`
}

func (s *Server) handleListStorageClasses(w http.ResponseWriter, r *http.Request) {
	var list storagev1.StorageClassList
	if err := s.Client.List(r.Context(), &list); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	out := make([]storageClassInfo, 0, len(list.Items))
	for _, sc := range list.Items {
		isDef := sc.Annotations["storageclass.kubernetes.io/is-default-class"] == "true" ||
			sc.Annotations["storageclass.beta.kubernetes.io/is-default-class"] == "true"
		vbm := ""
		if sc.VolumeBindingMode != nil {
			vbm = string(*sc.VolumeBindingMode)
		}
		out = append(out, storageClassInfo{
			Name:              sc.Name,
			Provisioner:       sc.Provisioner,
			VolumeBindingMode: vbm,
			IsDefault:         isDef,
		})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].IsDefault != out[j].IsDefault {
			return out[i].IsDefault
		}
		return out[i].Name < out[j].Name
	})
	writeJSON(w, http.StatusOK, map[string]any{"items": out})
}

// hfAPIBaseURL is the Hugging Face Hub base URL (overridable in tests).
var hfAPIBaseURL = "https://huggingface.co"

type modelRepoSuggestion struct {
	Namespace string `json:"namespace"`
	ModelName string `json:"modelName"`
	Engine    string `json:"engine"`
	HFRepo    string `json:"hfRepo"`
	Detected  bool   `json:"detected"`
}

func (s *Server) handleCacheModelRepos(w http.ResponseWriter, r *http.Request) {
	ns := r.URL.Query().Get("namespace")
	var opts []client.ListOption
	if ns != "" && ns != "all" {
		opts = append(opts, client.InNamespace(ns))
	}
	var list v1alpha1.ModelList
	if err := s.Client.List(r.Context(), &list, opts...); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	out := make([]modelRepoSuggestion, 0, len(list.Items))
	seenRepo := map[string]bool{}
	for i := range list.Items {
		m := &list.Items[i]
		// Allowlist vLLM models only for Kubernetes ModelCache HF repo suggestions.
		if !strings.EqualFold(m.Spec.Engine, "vllm") {
			continue
		}
		repo := v1alpha1.DetectHFRepo(m)
		if repo == "" || seenRepo[repo] {
			continue
		}
		seenRepo[repo] = true
		out = append(out, modelRepoSuggestion{
			Namespace: m.Namespace,
			ModelName: m.Name,
			Engine:    m.Spec.Engine,
			HFRepo:    repo,
			Detected:  true,
		})
	}

	// Also merge deduplicated HF repos from existing ModelCache CRs across all namespaces.
	var caches v1alpha1.ModelCacheList
	if err := s.Client.List(r.Context(), &caches); err == nil {
		for i := range caches.Items {
			mc := &caches.Items[i]
			var repos []string
			if mc.Spec.Contents != nil {
				repos = append(repos, mc.Spec.Contents.Models...)
			}
			for _, it := range mc.Status.CachedItems {
				if it.Kind == "model" {
					repos = append(repos, it.ID)
				}
			}
			for _, raw := range repos {
				repo := strings.TrimSpace(raw)
				if !v1alpha1.IsValidHFRepoID(repo) || seenRepo[repo] {
					continue
				}
				seenRepo[repo] = true
				out = append(out, modelRepoSuggestion{
					Namespace: mc.Namespace,
					ModelName: mc.Name,
					Engine:    "cache",
					HFRepo:    repo,
					Detected:  false,
				})
			}
		}
	}

	sort.Slice(out, func(i, j int) bool {
		if out[i].Detected != out[j].Detected {
			return out[i].Detected
		}
		if out[i].ModelName != out[j].ModelName {
			return out[i].ModelName < out[j].ModelName
		}
		return out[i].HFRepo < out[j].HFRepo
	})
	writeJSON(w, http.StatusOK, map[string]any{"items": out})
}

type hfSearchItem struct {
	ID                  string  `json:"id"`
	Downloads           int64   `json:"downloads,omitempty"`
	Likes               int64   `json:"likes,omitempty"`
	PipelineTag         string  `json:"pipelineTag,omitempty"`
	Gated               bool    `json:"gated,omitempty"`
	Private             bool    `json:"private,omitempty"`
	IsMoE               bool    `json:"isMoE,omitempty"`
	IsVision            bool    `json:"isVision,omitempty"`
	EstimatedParamsB    float64 `json:"estimatedParamsB,omitempty"`
	EstimatedWeightsGiB float64 `json:"estimatedWeightsGiB,omitempty"`
	CachedInCluster     bool    `json:"cachedInCluster,omitempty"`
}

func (s *Server) handleHFSearch(w http.ResponseWriter, r *http.Request) {
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	if len(q) < 2 {
		writeJSON(w, http.StatusOK, map[string]any{"items": []hfSearchItem{}})
		return
	}
	limit := parseBoundedInt(r.URL.Query().Get("limit"), 12, 1, 25)
	token := s.resolveQuerySecretToken(r)

	raw, status, errMsg := fetchHFSearchResults(r.Context(), r, q, limit, token)
	if errMsg != "" {
		writeErr(w, status, errMsg)
		return
	}
	cachedSet := s.buildClusterCachedModelSet(r.Context())
	items := buildHFSearchItems(raw, cachedSet)
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

type rawHFModel struct {
	ID          string `json:"id"`
	Downloads   int64  `json:"downloads"`
	Likes       int64  `json:"likes"`
	PipelineTag string `json:"pipeline_tag"`
	Gated       any    `json:"gated"`
	Private     bool   `json:"private"`
}

func parseBoundedInt(raw string, def, minVal, maxVal int) int {
	if raw == "" {
		return def
	}
	if n, err := strconv.Atoi(raw); err == nil && n >= minVal && n <= maxVal {
		return n
	}
	return def
}

func (s *Server) resolveQuerySecretToken(r *http.Request) string {
	secName := strings.TrimSpace(r.URL.Query().Get("secret"))
	ns := strings.TrimSpace(r.URL.Query().Get("namespace"))
	if secName == "" || ns == "" {
		return ""
	}
	key := strings.TrimSpace(r.URL.Query().Get("key"))
	if key == "" {
		key = "token"
	}
	var sec corev1.Secret
	if err := s.Client.Get(r.Context(), types.NamespacedName{Namespace: ns, Name: secName}, &sec); err != nil {
		return ""
	}
	return strings.TrimSpace(string(sec.Data[key]))
}

func fetchHFSearchResults(parentCtx context.Context, r *http.Request, q string, limit int, token string) ([]rawHFModel, int, string) {
	u := fmt.Sprintf("%s/api/models?search=%s&sort=downloads&direction=-1&limit=%d",
		strings.TrimRight(hfAPIBaseURL, "/"), url.QueryEscape(q), limit)
	if lib := strings.TrimSpace(r.URL.Query().Get("library")); lib != "" {
		u += "&filter=" + url.QueryEscape(lib)
	} else if filt := strings.TrimSpace(r.URL.Query().Get("filter")); filt != "" {
		u += "&filter=" + url.QueryEscape(filt)
	}
	ctx, cancel := context.WithTimeout(parentCtx, 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, http.StatusInternalServerError, err.Error()
	}
	req.Header.Set("Accept", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, http.StatusBadGateway, "HuggingFace Hub search failed: " + err.Error()
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		return nil, http.StatusBadGateway, fmt.Sprintf("HuggingFace Hub returned HTTP %d", resp.StatusCode)
	}
	var raw []rawHFModel
	if err := json.NewDecoder(resp.Body).Decode(&raw); err != nil {
		return nil, http.StatusBadGateway, "failed to decode HuggingFace response: " + err.Error()
	}
	return raw, http.StatusOK, ""
}

func (s *Server) buildClusterCachedModelSet(ctx context.Context) map[string]bool {
	cachedSet := map[string]bool{}
	var caches v1alpha1.ModelCacheList
	if err := s.Client.List(ctx, &caches); err != nil {
		return cachedSet
	}
	for i := range caches.Items {
		mc := &caches.Items[i]
		if mc.Spec.Contents != nil {
			for _, mID := range mc.Spec.Contents.Models {
				cachedSet[strings.ToLower(strings.TrimSpace(mID))] = true
			}
		}
		for _, it := range mc.Status.CachedItems {
			if it.Kind == "model" {
				cachedSet[strings.ToLower(strings.TrimSpace(it.ID))] = true
			}
		}
	}
	return cachedSet
}

func buildHFSearchItems(raw []rawHFModel, cachedSet map[string]bool) []hfSearchItem {
	items := make([]hfSearchItem, 0, len(raw))
	for _, it := range raw {
		if !v1alpha1.IsValidHFRepoID(it.ID) {
			continue
		}
		hCfg := domain.InferModelConfigHeuristic(it.ID)
		hFP := domain.EstimateFootprint(domain.PlacementRequest{Source: it.ID}, hCfg)
		pipeLow := strings.ToLower(it.PipelineTag)
		items = append(items, hfSearchItem{
			ID:                  it.ID,
			Downloads:           it.Downloads,
			Likes:               it.Likes,
			PipelineTag:         it.PipelineTag,
			Gated:               parseHFGated(it.Gated),
			Private:             it.Private,
			IsMoE:               hCfg.IsMoE,
			IsVision:            hCfg.IsVision || strings.Contains(pipeLow, "image") || strings.Contains(pipeLow, "vision"),
			EstimatedParamsB:    hCfg.EstimatedParamsB,
			EstimatedWeightsGiB: hFP.WeightsGiB,
			CachedInCluster:     cachedSet[strings.ToLower(it.ID)],
		})
	}
	return items
}

func parseHFGated(v any) bool {
	switch g := v.(type) {
	case bool:
		return g
	case string:
		return g != "" && g != "false"
	default:
		return false
	}
}

func (s *Server) handleListCaches(w http.ResponseWriter, r *http.Request) {
	ns := r.URL.Query().Get("namespace")
	var opts []client.ListOption
	if ns != "" && ns != "all" {
		opts = append(opts, client.InNamespace(ns))
	}
	var list v1alpha1.ModelCacheList
	if err := s.Client.List(r.Context(), &list, opts...); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	sort.Slice(list.Items, func(i, j int) bool {
		return list.Items[i].CreationTimestamp.Time.After(list.Items[j].CreationTimestamp.Time)
	})
	writeJSON(w, http.StatusOK, map[string]any{"items": list.Items})
}

type createCacheRequest struct {
	Namespace            string                        `json:"namespace"`
	Name                 string                        `json:"name"`
	Backend              v1alpha1.ModelCacheBackend    `json:"backend,omitempty"`
	KServeLocalModel     *v1alpha1.KServeLocalModelConfig `json:"kserveLocalModel,omitempty"`
	Size                 string                        `json:"size,omitempty"`
	StorageClassName     string   `json:"storageClassName,omitempty"`
	AccessModes          []string `json:"accessModes,omitempty"`
	ExistingPVC          string   `json:"existingPVC,omitempty"`
	ReclaimPolicy        string   `json:"reclaimPolicy,omitempty"`
	ServerRef            string   `json:"serverRef,omitempty"`
	NodeName             string   `json:"nodeName,omitempty"`
	HFTokenSecretName    string   `json:"hfTokenSecretName,omitempty"`
	HFTokenSecretKey     string   `json:"hfTokenSecretKey,omitempty"`
	HFTokenRaw           string   `json:"hfTokenRaw,omitempty"`
	HFTokenNewSecretName string   `json:"hfTokenNewSecretName,omitempty"`
	Models               []string `json:"models,omitempty"`
	Datasets             []string `json:"datasets,omitempty"`
	CacheLmEvalWheels    bool     `json:"cacheLmEvalWheels,omitempty"`
	IncludeKernels       *bool    `json:"includeKernels,omitempty"`
	PrewarmNow           bool     `json:"prewarmNow,omitempty"`
	PrewarmAuto          bool     `json:"prewarmAuto,omitempty"`
	PrewarmImage         string   `json:"prewarmImage,omitempty"`
}

func (s *Server) ensureHFTokenSecret(r *http.Request, ns, secretName, key, rawToken string) (*v1alpha1.SecretKeyRef, error) {
	rawToken = strings.TrimSpace(rawToken)
	if rawToken == "" {
		return nil, nil
	}
	if secretName == "" {
		secretName = "kubeocto-hf-token"
	}
	if key == "" {
		key = "token"
	}
	var existing corev1.Secret
	err := s.Client.Get(r.Context(), types.NamespacedName{Namespace: ns, Name: secretName}, &existing)
	if apierrors.IsNotFound(err) {
		sec := &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{
				Name:      secretName,
				Namespace: ns,
				Labels: map[string]string{
					"app.kubernetes.io/managed-by": "kubeocto",
					"kubeocto.io/secret-type":      "hf-token",
				},
			},
			Type: corev1.SecretTypeOpaque,
			StringData: map[string]string{
				key: rawToken,
			},
		}
		if cerr := s.Client.Create(r.Context(), sec); cerr != nil {
			return nil, cerr
		}
	} else if err != nil {
		return nil, err
	} else {
		if existing.Data == nil {
			existing.Data = map[string][]byte{}
		}
		existing.Data[key] = []byte(rawToken)
		if uerr := s.Client.Update(r.Context(), &existing); uerr != nil {
			return nil, uerr
		}
	}
	return &v1alpha1.SecretKeyRef{Name: secretName, Key: key}, nil
}

func (s *Server) handleCreateCache(w http.ResponseWriter, r *http.Request) {
	var req createCacheRequest
	if err := decodeJSON(r.Body, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	req.Namespace = strings.TrimSpace(req.Namespace)
	req.Name = strings.TrimSpace(req.Name)
	if req.Namespace == "" || req.Name == "" {
		writeErr(w, http.StatusBadRequest, "namespace and name are required")
		return
	}

	reclaim := v1alpha1.CacheReclaimRetain
	if strings.EqualFold(strings.TrimSpace(req.ReclaimPolicy), string(v1alpha1.CacheReclaimDelete)) {
		reclaim = v1alpha1.CacheReclaimDelete
	}

	var tokenRef *v1alpha1.SecretKeyRef
	if strings.TrimSpace(req.HFTokenRaw) != "" {
		secName := strings.TrimSpace(req.HFTokenNewSecretName)
		if secName == "" {
			secName = req.Name + "-hf-token"
		}
		secKey := strings.TrimSpace(req.HFTokenSecretKey)
		if secKey == "" {
			secKey = "token"
		}
		ref, err := s.ensureHFTokenSecret(r, req.Namespace, secName, secKey, req.HFTokenRaw)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, fmt.Sprintf("failed to create HF token Secret: %v", err))
			return
		}
		tokenRef = ref
	} else if strings.TrimSpace(req.HFTokenSecretName) != "" {
		secKey := strings.TrimSpace(req.HFTokenSecretKey)
		if secKey == "" {
			secKey = "token"
		}
		tokenRef = &v1alpha1.SecretKeyRef{
			Name: strings.TrimSpace(req.HFTokenSecretName),
			Key:  secKey,
		}
	}

	mc := &v1alpha1.ModelCache{
		ObjectMeta: metav1.ObjectMeta{
			Name:      req.Name,
			Namespace: req.Namespace,
		},
		Spec: v1alpha1.ModelCacheSpec{
			Backend:          req.Backend,
			KServeLocalModel: req.KServeLocalModel,
			Storage: v1alpha1.ModelCacheStorageSpec{
				Size:             strings.TrimSpace(req.Size),
				StorageClassName: strings.TrimSpace(req.StorageClassName),
				AccessModes:      req.AccessModes,
				ExistingPVC:      strings.TrimSpace(req.ExistingPVC),
				ReclaimPolicy:    reclaim,
				ServerRef:        strings.TrimSpace(req.ServerRef),
				NodeName:         strings.TrimSpace(req.NodeName),
			},
			HFTokenSecretRef: tokenRef,
			Contents: &v1alpha1.ModelCacheContentsSpec{
				Models:            cleanStringList(req.Models),
				Datasets:          cleanStringList(req.Datasets),
				CacheLmEvalWheels: req.CacheLmEvalWheels,
				IncludeKernels:    req.IncludeKernels,
			},
		},
	}
	if req.PrewarmNow || req.PrewarmAuto || strings.TrimSpace(req.PrewarmImage) != "" {
		pw := &v1alpha1.ModelCachePrewarmSpec{
			Auto:  req.PrewarmAuto,
			Image: strings.TrimSpace(req.PrewarmImage),
		}
		if req.PrewarmNow {
			pw.TriggerNonce = fmt.Sprintf("%d", time.Now().Unix())
		}
		mc.Spec.Prewarm = pw
	}

	if err := s.Client.Create(r.Context(), mc); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, mc)
}

type patchCacheRequest struct {
	Size                 string   `json:"size,omitempty"`
	ReclaimPolicy        *string  `json:"reclaimPolicy,omitempty"`
	ClearHFToken         bool     `json:"clearHFToken,omitempty"`
	HFTokenSecretName    string   `json:"hfTokenSecretName,omitempty"`
	HFTokenSecretKey     string   `json:"hfTokenSecretKey,omitempty"`
	HFTokenRaw           string   `json:"hfTokenRaw,omitempty"`
	HFTokenNewSecretName string   `json:"hfTokenNewSecretName,omitempty"`
	Models               []string `json:"models,omitempty"`
	SetModels            bool     `json:"setModels,omitempty"`
	Datasets             []string `json:"datasets,omitempty"`
	SetDatasets          bool     `json:"setDatasets,omitempty"`
	CacheLmEvalWheels    *bool    `json:"cacheLmEvalWheels,omitempty"`
	IncludeKernels       *bool    `json:"includeKernels,omitempty"`
	PrewarmAuto          *bool    `json:"prewarmAuto,omitempty"`
	PrewarmNow           bool     `json:"prewarmNow,omitempty"`
}

func (s *Server) handlePatchCache(w http.ResponseWriter, r *http.Request) {
	ns, name := r.PathValue("ns"), r.PathValue("name")
	var req patchCacheRequest
	if err := decodeJSON(r.Body, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}

	var mc v1alpha1.ModelCache
	if err := s.Client.Get(r.Context(), types.NamespacedName{Namespace: ns, Name: name}, &mc); err != nil {
		writeErr(w, http.StatusNotFound, err.Error())
		return
	}

	if err := applyCacheSizePatch(&mc, req.Size); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if req.ReclaimPolicy != nil && !mc.Status.Adopted && mc.Spec.Storage.ExistingPVC == "" {
		if strings.EqualFold(strings.TrimSpace(*req.ReclaimPolicy), string(v1alpha1.CacheReclaimDelete)) {
			mc.Spec.Storage.ReclaimPolicy = v1alpha1.CacheReclaimDelete
		} else {
			mc.Spec.Storage.ReclaimPolicy = v1alpha1.CacheReclaimRetain
		}
	}
	if err := s.applyCacheHFTokenPatch(r, ns, &mc, req); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	applyCacheContentsAndPrewarmPatch(&mc, req)

	if err := s.Client.Update(r.Context(), &mc); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, mc)
}

func applyCacheSizePatch(mc *v1alpha1.ModelCache, rawSize string) error {
	sizeStr := strings.TrimSpace(rawSize)
	if sizeStr == "" {
		return nil
	}
	newQty, err := resource.ParseQuantity(sizeStr)
	if err != nil || newQty.Sign() <= 0 {
		return fmt.Errorf("invalid storage size %q (use e.g. 500Gi or 1Ti)", sizeStr)
	}
	curStr := strings.TrimSpace(mc.Spec.Storage.Size)
	if curStr == "" {
		curStr = strings.TrimSpace(mc.Status.Capacity)
	}
	if curStr != "" {
		if curQty, cerr := resource.ParseQuantity(curStr); cerr == nil && newQty.Cmp(curQty) < 0 {
			return fmt.Errorf("Kubernetes PVCs can only be expanded, not shrunk (current: %s, requested: %s)", curQty.String(), newQty.String())
		}
	}
	mc.Spec.Storage.Size = sizeStr
	return nil
}

func (s *Server) applyCacheHFTokenPatch(r *http.Request, ns string, mc *v1alpha1.ModelCache, req patchCacheRequest) error {
	if req.ClearHFToken {
		mc.Spec.HFTokenSecretRef = nil
		return nil
	}
	secKey := strings.TrimSpace(req.HFTokenSecretKey)
	if secKey == "" {
		secKey = "token"
	}
	if strings.TrimSpace(req.HFTokenRaw) != "" {
		secName := strings.TrimSpace(req.HFTokenNewSecretName)
		if secName == "" {
			secName = mc.Name + "-hf-token"
		}
		ref, err := s.ensureHFTokenSecret(r, ns, secName, secKey, req.HFTokenRaw)
		if err != nil {
			return fmt.Errorf("failed to save HF token Secret: %w", err)
		}
		mc.Spec.HFTokenSecretRef = ref
		return nil
	}
	if strings.TrimSpace(req.HFTokenSecretName) != "" {
		mc.Spec.HFTokenSecretRef = &v1alpha1.SecretKeyRef{
			Name: strings.TrimSpace(req.HFTokenSecretName),
			Key:  secKey,
		}
	}
	return nil
}

func applyCacheContentsAndPrewarmPatch(mc *v1alpha1.ModelCache, req patchCacheRequest) {
	if mc.Spec.Contents == nil {
		mc.Spec.Contents = &v1alpha1.ModelCacheContentsSpec{}
	}
	if req.SetModels {
		mc.Spec.Contents.Models = cleanStringList(req.Models)
	}
	if req.SetDatasets {
		mc.Spec.Contents.Datasets = cleanStringList(req.Datasets)
	}
	if req.CacheLmEvalWheels != nil {
		mc.Spec.Contents.CacheLmEvalWheels = *req.CacheLmEvalWheels
	}
	if req.IncludeKernels != nil {
		v := *req.IncludeKernels
		mc.Spec.Contents.IncludeKernels = &v
	}
	if req.PrewarmAuto != nil || req.PrewarmNow {
		if mc.Spec.Prewarm == nil {
			mc.Spec.Prewarm = &v1alpha1.ModelCachePrewarmSpec{}
		}
		if req.PrewarmAuto != nil {
			mc.Spec.Prewarm.Auto = *req.PrewarmAuto
		}
		if req.PrewarmNow {
			mc.Spec.Prewarm.TriggerNonce = fmt.Sprintf("%d", time.Now().Unix())
		}
	}
}

type warmCacheRequest struct {
	AddModels         []string `json:"addModels,omitempty"`
	AddDatasets       []string `json:"addDatasets,omitempty"`
	CacheLmEvalWheels *bool    `json:"cacheLmEvalWheels,omitempty"`
}

func (s *Server) handleWarmCache(w http.ResponseWriter, r *http.Request) {
	ns, name := r.PathValue("ns"), r.PathValue("name")
	var req warmCacheRequest
	_ = decodeJSON(r.Body, &req)

	var mc v1alpha1.ModelCache
	if err := s.Client.Get(r.Context(), types.NamespacedName{Namespace: ns, Name: name}, &mc); err != nil {
		writeErr(w, http.StatusNotFound, err.Error())
		return
	}
	if mc.Spec.Contents == nil {
		mc.Spec.Contents = &v1alpha1.ModelCacheContentsSpec{}
	}
	mc.Spec.Contents.Models = mergeUniqueStrings(mc.Spec.Contents.Models, req.AddModels)
	mc.Spec.Contents.Datasets = mergeUniqueStrings(mc.Spec.Contents.Datasets, req.AddDatasets)
	if req.CacheLmEvalWheels != nil {
		mc.Spec.Contents.CacheLmEvalWheels = *req.CacheLmEvalWheels
	}
	if mc.Spec.Prewarm == nil {
		mc.Spec.Prewarm = &v1alpha1.ModelCachePrewarmSpec{}
	}
	mc.Spec.Prewarm.TriggerNonce = fmt.Sprintf("%d", time.Now().Unix())

	if err := s.Client.Update(r.Context(), &mc); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, mc)
}

func (s *Server) handleDeleteCache(w http.ResponseWriter, r *http.Request) {
	ns, name := r.PathValue("ns"), r.PathValue("name")
	deletePVC := r.URL.Query().Get("deletePVC") == "true"

	var mc v1alpha1.ModelCache
	if err := s.Client.Get(r.Context(), types.NamespacedName{Namespace: ns, Name: name}, &mc); err != nil {
		writeErr(w, http.StatusNotFound, err.Error())
		return
	}
	if deletePVC && !mc.Status.Adopted && mc.Spec.Storage.ExistingPVC == "" {
		mc.Spec.Storage.ReclaimPolicy = v1alpha1.CacheReclaimDelete
		if err := s.Client.Update(r.Context(), &mc); err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
	}
	if err := s.Client.Delete(r.Context(), &mc); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"deleted": name, "deletePVC": deletePVC})
}

type pruneCacheRequest struct {
	Models         []string `json:"models,omitempty"`
	Datasets       []string `json:"datasets,omitempty"`
	ClearKernels   bool     `json:"clearKernels,omitempty"`
	ClearWheels    bool     `json:"clearWheels,omitempty"`
	RemoveFromSpec *bool    `json:"removeFromSpec,omitempty"`
}

func (s *Server) handlePruneCache(w http.ResponseWriter, r *http.Request) {
	ns, name := r.PathValue("ns"), r.PathValue("name")
	var req pruneCacheRequest
	if err := decodeJSON(r.Body, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	var mc v1alpha1.ModelCache
	if err := s.Client.Get(r.Context(), types.NamespacedName{Namespace: ns, Name: name}, &mc); err != nil {
		writeErr(w, http.StatusNotFound, err.Error())
		return
	}
	removeFromSpec := req.RemoveFromSpec == nil || *req.RemoveFromSpec
	if removeFromSpec && mc.Spec.Contents != nil {
		if len(req.Models) > 0 {
			mc.Spec.Contents.Models = removeStrings(mc.Spec.Contents.Models, req.Models)
		}
		if len(req.Datasets) > 0 {
			mc.Spec.Contents.Datasets = removeStrings(mc.Spec.Contents.Datasets, req.Datasets)
		}
		if req.ClearWheels {
			mc.Spec.Contents.CacheLmEvalWheels = false
		}
		if err := s.Client.Update(r.Context(), &mc); err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
	}
	jobName, err := s.launchCacheMaintenanceJob(r.Context(), &mc, "prune",
		domain.BuildPruneScanScript(req.Models, req.Datasets, req.ClearKernels, req.ClearWheels))
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]any{"jobName": jobName, "cache": name})
}

func (s *Server) handleScanCache(w http.ResponseWriter, r *http.Request) {
	ns, name := r.PathValue("ns"), r.PathValue("name")
	var mc v1alpha1.ModelCache
	if err := s.Client.Get(r.Context(), types.NamespacedName{Namespace: ns, Name: name}, &mc); err != nil {
		writeErr(w, http.StatusNotFound, err.Error())
		return
	}
	jobName, err := s.launchCacheMaintenanceJob(r.Context(), &mc, "scan",
		domain.BuildPruneScanScript(nil, nil, false, false))
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]any{"jobName": jobName, "cache": name})
}

func (s *Server) launchCacheMaintenanceJob(ctx context.Context, mc *v1alpha1.ModelCache, action, script string) (string, error) {
	pvcName := mc.Status.PVCName
	if pvcName == "" {
		if mc.Spec.Storage.ExistingPVC != "" {
			pvcName = mc.Spec.Storage.ExistingPVC
		} else {
			pvcName = mc.Name
		}
	}
	image := "python:3.11-slim"
	if mc.Spec.Prewarm != nil && strings.TrimSpace(mc.Spec.Prewarm.Image) != "" {
		image = strings.TrimSpace(mc.Spec.Prewarm.Image)
	}
	base := mc.Name
	if len(base) > 36 {
		base = base[:36]
	}
	base = strings.TrimRight(base, "-")
	jobName := fmt.Sprintf("%s-%s-%s", base, action, time.Now().UTC().Format("0102-150405"))
	var pvcObj *corev1.PersistentVolumeClaim
	var fetchedPVC corev1.PersistentVolumeClaim
	if err := s.Client.Get(ctx, types.NamespacedName{Namespace: mc.Namespace, Name: pvcName}, &fetchedPVC); err == nil {
		pvcObj = &fetchedPVC
	}
	nodeName, tolerations := domain.ResolveCacheNodeScheduling(ctx, s.Client, mc, pvcObj)
	var nodeSelector map[string]string
	if nodeName != "" {
		nodeSelector = map[string]string{"kubernetes.io/hostname": nodeName}
	}
	var backoff int32 = 0
	var ttl int32 = 3600
	job := &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{
			Name:      jobName,
			Namespace: mc.Namespace,
			Labels: map[string]string{
				"app.kubernetes.io/managed-by": "kubeocto",
				"kubeocto.io/cache":            mc.Name,
				"kubeocto.io/cache-action":     action,
				"kubeocto.io/job-kind":         "cache-" + action,
				"kubeocto.io/owner-kind":       "ModelCache",
				"kubeocto.io/owner-name":       mc.Name,
			},
			OwnerReferences: []metav1.OwnerReference{{
				APIVersion: v1alpha1.GroupVersion.String(),
				Kind:       "ModelCache",
				Name:       mc.Name,
				UID:        mc.UID,
			}},
		},
		Spec: batchv1.JobSpec{
			BackoffLimit:            &backoff,
			TTLSecondsAfterFinished: &ttl,
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{
					Labels: map[string]string{
						"app.kubernetes.io/managed-by": "kubeocto",
						"kubeocto.io/cache":            mc.Name,
						"job-name":                     jobName,
					},
				},
				Spec: corev1.PodSpec{
					RestartPolicy: corev1.RestartPolicyNever,
					NodeSelector:  nodeSelector,
					Tolerations:   tolerations,
					Volumes: []corev1.Volume{{
						Name: "cache",
						VolumeSource: corev1.VolumeSource{
							PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: pvcName},
						},
					}},
					Containers: []corev1.Container{{
						Name:         action,
						Image:        image,
						Command:      []string{"bash", "-c", script},
						VolumeMounts: []corev1.VolumeMount{{Name: "cache", MountPath: "/cache"}},
					}},
				},
			},
		},
	}
	if err := s.Client.Create(ctx, job); err != nil {
		return "", err
	}
	mc.Status.LastWarmJobName = jobName
	mc.Status.LastWarmStatus = "Running"
	mc.Status.Phase = "Warming"
	mc.Status.Message = fmt.Sprintf("Running cache %s via Job/%s", action, jobName)
	_ = s.Client.Status().Update(ctx, mc)
	return jobName, nil
}

func removeStrings(base, drop []string) []string {
	rm := map[string]bool{}
	for _, d := range drop {
		rm[strings.TrimSpace(d)] = true
	}
	out := make([]string, 0, len(base))
	for _, b := range base {
		if !rm[strings.TrimSpace(b)] {
			out = append(out, b)
		}
	}
	return out
}

func cleanStringList(in []string) []string {
	var out []string
	seen := map[string]bool{}
	for _, s := range in {
		s = strings.TrimSpace(s)
		if s == "" || seen[s] {
			continue
		}
		seen[s] = true
		out = append(out, s)
	}
	return out
}

func mergeUniqueStrings(base, extra []string) []string {
	return cleanStringList(append(append([]string{}, base...), extra...))
}
