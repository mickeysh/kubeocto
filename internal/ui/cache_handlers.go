package ui

import (
	"fmt"
	"net/http"
	"sort"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	storagev1 "k8s.io/api/storage/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	v1alpha1 "github.com/kubeocto/kubeocto/api/v1alpha1"
)

type storageClassInfo struct {
	Name        string `json:"name"`
	Provisioner string `json:"provisioner"`
	IsDefault   bool   `json:"isDefault"`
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
		out = append(out, storageClassInfo{
			Name:        sc.Name,
			Provisioner: sc.Provisioner,
			IsDefault:   isDef,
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
	for i := range list.Items {
		m := &list.Items[i]
		// Only list Kubernetes models with an auto-detected HuggingFace org/repo ID
		// (skip Apple Silicon oMLX models and local-path models that aren't relevant to K8s PVC pre-warming).
		if strings.EqualFold(m.Spec.Engine, "omlx") || m.Spec.Omlx != nil {
			continue
		}
		repo := v1alpha1.DetectHFRepo(m)
		if repo == "" {
			continue
		}
		out = append(out, modelRepoSuggestion{
			Namespace: m.Namespace,
			ModelName: m.Name,
			Engine:    m.Spec.Engine,
			HFRepo:    repo,
			Detected:  true,
		})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Detected != out[j].Detected {
			return out[i].Detected
		}
		return out[i].ModelName < out[j].ModelName
	})
	writeJSON(w, http.StatusOK, map[string]any{"items": out})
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
	Namespace            string   `json:"namespace"`
	Name                 string   `json:"name"`
	Size                 string   `json:"size,omitempty"`
	StorageClassName     string   `json:"storageClassName,omitempty"`
	AccessModes          []string `json:"accessModes,omitempty"`
	ExistingPVC          string   `json:"existingPVC,omitempty"`
	ReclaimPolicy        string   `json:"reclaimPolicy,omitempty"`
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
			Storage: v1alpha1.ModelCacheStorageSpec{
				Size:             strings.TrimSpace(req.Size),
				StorageClassName: strings.TrimSpace(req.StorageClassName),
				AccessModes:      req.AccessModes,
				ExistingPVC:      strings.TrimSpace(req.ExistingPVC),
				ReclaimPolicy:    reclaim,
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

	if sizeStr := strings.TrimSpace(req.Size); sizeStr != "" {
		newQty, err := resource.ParseQuantity(sizeStr)
		if err != nil || newQty.Sign() <= 0 {
			writeErr(w, http.StatusBadRequest, fmt.Sprintf("invalid storage size %q (use e.g. 500Gi or 1Ti)", sizeStr))
			return
		}
		curStr := strings.TrimSpace(mc.Spec.Storage.Size)
		if curStr == "" {
			curStr = strings.TrimSpace(mc.Status.Capacity)
		}
		if curStr != "" {
			if curQty, cerr := resource.ParseQuantity(curStr); cerr == nil && newQty.Cmp(curQty) < 0 {
				writeErr(w, http.StatusBadRequest, fmt.Sprintf("Kubernetes PVCs can only be expanded, not shrunk (current: %s, requested: %s)", curQty.String(), newQty.String()))
				return
			}
		}
		mc.Spec.Storage.Size = sizeStr
	}

	if req.ReclaimPolicy != nil && !mc.Status.Adopted && mc.Spec.Storage.ExistingPVC == "" {
		if strings.EqualFold(strings.TrimSpace(*req.ReclaimPolicy), string(v1alpha1.CacheReclaimDelete)) {
			mc.Spec.Storage.ReclaimPolicy = v1alpha1.CacheReclaimDelete
		} else {
			mc.Spec.Storage.ReclaimPolicy = v1alpha1.CacheReclaimRetain
		}
	}

	if req.ClearHFToken {
		mc.Spec.HFTokenSecretRef = nil
	} else if strings.TrimSpace(req.HFTokenRaw) != "" {
		secName := strings.TrimSpace(req.HFTokenNewSecretName)
		if secName == "" {
			secName = mc.Name + "-hf-token"
		}
		secKey := strings.TrimSpace(req.HFTokenSecretKey)
		if secKey == "" {
			secKey = "token"
		}
		ref, err := s.ensureHFTokenSecret(r, ns, secName, secKey, req.HFTokenRaw)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, fmt.Sprintf("failed to save HF token Secret: %v", err))
			return
		}
		mc.Spec.HFTokenSecretRef = ref
	} else if strings.TrimSpace(req.HFTokenSecretName) != "" {
		secKey := strings.TrimSpace(req.HFTokenSecretKey)
		if secKey == "" {
			secKey = "token"
		}
		mc.Spec.HFTokenSecretRef = &v1alpha1.SecretKeyRef{
			Name: strings.TrimSpace(req.HFTokenSecretName),
			Key:  secKey,
		}
	}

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

	if err := s.Client.Update(r.Context(), &mc); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, mc)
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
