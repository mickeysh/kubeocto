package ui

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"

	v1alpha1 "github.com/kubeocto/kubeocto/api/v1alpha1"
	"github.com/kubeocto/kubeocto/internal/domain"
)

// CatalogTemplate describes a curated one-click engine deployment template.
type CatalogTemplate struct {
	ID            string   `json:"id"`
	Name          string   `json:"name"`
	Engine        string   `json:"engine"`
	ServerType    string   `json:"serverType"`
	Description   string   `json:"description"`
	DefaultImage  string   `json:"defaultImage,omitempty"`
	DefaultPort   int      `json:"defaultPort"`
	DefaultArgs   []string `json:"defaultArgs,omitempty"`
	Tags          []string `json:"tags"`
}

type liveServerMem struct {
	total, used, free float64
}

func (s *Server) handlePlacementRecommend(w http.ResponseWriter, r *http.Request) {
	var req domain.PlacementRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid JSON payload: "+err.Error())
		return
	}
	if strings.TrimSpace(req.Source) == "" && req.ParamsBillions <= 0 {
		writeErr(w, http.StatusBadRequest, "source or paramsBillions is required")
		return
	}

	ctx := r.Context()
	hfCfg := domain.FetchHFModelConfig(ctx, req.Source, req.Revision, os.Getenv("HF_TOKEN"))

	var srvs v1alpha1.ModelServerList
	if err := s.Client.List(ctx, &srvs); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	var models v1alpha1.ModelList
	_ = s.Client.List(ctx, &models)
	var caches v1alpha1.ModelCacheList
	_ = s.Client.List(ctx, &caches)
	var nodes corev1.NodeList
	_ = s.Client.List(ctx, &nodes)

	nodeByName := indexNodesByName(nodes.Items)
	srcLow := strings.ToLower(strings.TrimSpace(req.Source))
	cachedNodes, cachedAllK8s := buildPlacementCacheIndex(caches.Items, srcLow)
	liveServers := s.liveTelemetryMemoryMap()
	usedByServer := estimateFallbackUsedByServer(models.Items)

	caps := make([]domain.ServerCapacity, 0, len(srvs.Items))
	for _, srv := range srvs.Items {
		caps = append(caps, buildPlacementServerCapacity(&srv, srcLow, nodeByName, liveServers, usedByServer, cachedNodes, cachedAllK8s))
	}
	writeJSON(w, http.StatusOK, domain.RecommendPlacement(req, hfCfg, caps))
}

func indexNodesByName(nodes []corev1.Node) map[string]corev1.Node {
	out := make(map[string]corev1.Node, len(nodes))
	for _, n := range nodes {
		out[n.Name] = n
	}
	return out
}

func buildPlacementCacheIndex(caches []v1alpha1.ModelCache, srcLow string) (map[string]bool, bool) {
	cachedNodes := map[string]bool{}
	cachedAllK8s := false
	if srcLow == "" {
		return cachedNodes, false
	}
	for _, mc := range caches {
		if !cacheContainsSource(&mc, srcLow) {
			continue
		}
		nodeName := mc.Status.NodeName
		if nodeName == "" {
			nodeName = mc.Spec.Storage.NodeName
		}
		if nodeName != "" {
			cachedNodes[nodeName] = true
		} else {
			cachedAllK8s = true
		}
	}
	return cachedNodes, cachedAllK8s
}

func cacheContainsSource(mc *v1alpha1.ModelCache, srcLow string) bool {
	if mc.Spec.Contents != nil {
		for _, mID := range mc.Spec.Contents.Models {
			if strings.EqualFold(strings.TrimSpace(mID), srcLow) {
				return true
			}
		}
	}
	for _, a := range mc.Status.CachedItems {
		if strings.EqualFold(strings.TrimSpace(a.ID), srcLow) {
			return true
		}
	}
	return false
}

func (s *Server) liveTelemetryMemoryMap() map[string]liveServerMem {
	if s.Telemetry == nil {
		return nil
	}
	snap := s.Telemetry.Snapshot("")
	out := make(map[string]liveServerMem, len(snap.Servers))
	for k, sm := range snap.Servers {
		out[k] = liveServerMem{total: sm.TotalGiB, used: sm.UsedGiB, free: sm.FreeGiB}
	}
	return out
}

func estimateFallbackUsedByServer(models []v1alpha1.Model) map[string]float64 {
	usedByServer := map[string]float64{}
	for _, m := range models {
		if m.Spec.State == v1alpha1.ModelStateUnloaded || m.Status.Phase == "Stopped" || m.Status.Phase == "Unloaded" || (m.Spec.Replicas != nil && *m.Spec.Replicas == 0) {
			continue
		}
		src := m.Spec.SourceRepo
		if src == "" {
			src = m.Spec.ModelID
		}
		mCfg := domain.InferModelConfigHeuristic(src)
		mFP := domain.EstimateFootprint(domain.PlacementRequest{Source: src}, mCfg)
		for _, ref := range m.Spec.ResolvedServerRefs() {
			usedByServer[ref] += mFP.WeightsGiB + mFP.OverheadGiB
		}
	}
	return usedByServer
}

func buildPlacementServerCapacity(
	srv *v1alpha1.ModelServer,
	srcLow string,
	nodeByName map[string]corev1.Node,
	liveServers map[string]liveServerMem,
	usedByServer map[string]float64,
	cachedNodes map[string]bool,
	cachedAllK8s bool,
) domain.ServerCapacity {
	totalGiB := domain.ParseMemoryGiB(srv.Status.Memory)
	unified := srv.Spec.Type == v1alpha1.ServerTypeOmlx || srv.Spec.Type == v1alpha1.ServerTypeTensorFold
	gpuCount := 0

	if srv.Spec.Type == v1alpha1.ServerTypeKubernetes && srv.Spec.Kubernetes != nil {
		if node, ok := nodeByName[srv.Spec.Kubernetes.NodeName]; ok {
			if q, hasGPU := node.Status.Allocatable[corev1.ResourceName("nvidia.com/gpu")]; hasGPU {
				gpuCount = int(q.Value())
			}
			if totalGiB == 0 {
				if memBytes := node.Status.Allocatable.Memory().Value(); memBytes > 0 {
					totalGiB = float64(memBytes) / (1024.0 * 1024.0 * 1024.0)
				}
			}
			if node.Labels["kubernetes.io/arch"] == "arm64" {
				unified = true
			}
		}
	}

	used := usedByServer[srv.Name]
	free := totalGiB - used
	if free < 0 {
		free = 0
	}
	if ls, ok := liveServers[srv.Namespace+"/"+srv.Name]; ok && ls.total > 0 {
		totalGiB, used, free = ls.total, ls.used, ls.free
	}
	return domain.ServerCapacity{
		Name: srv.Name, Namespace: srv.Namespace, Type: srv.Spec.Type, Ready: srv.Status.Ready,
		TotalMemoryGiB: totalGiB, UsedMemoryGiB: used, FreeMemoryGiB: free,
		UnifiedMemory: unified, GPUCount: gpuCount,
		CachedOnServer: isSourceCachedOnServer(srv, srcLow, cachedNodes, cachedAllK8s),
		LoadedModels:   srv.Status.LoadedModels,
	}
}

func isSourceCachedOnServer(srv *v1alpha1.ModelServer, srcLow string, cachedNodes map[string]bool, cachedAllK8s bool) bool {
	if cachedNodes[srv.Name] {
		return true
	}
	if srv.Spec.Type == v1alpha1.ServerTypeKubernetes {
		if cachedAllK8s || (srv.Spec.Kubernetes != nil && cachedNodes[srv.Spec.Kubernetes.NodeName]) {
			return true
		}
	}
	if srcLow != "" {
		for _, mm := range srv.Status.Models {
			if strings.Contains(strings.ToLower(mm), srcLow) {
				return true
			}
		}
	}
	return false
}

func (s *Server) handleCatalogTemplates(w http.ResponseWriter, r *http.Request) {
	templates := []CatalogTemplate{
		{
			ID:           "vllm-openai",
			Name:         "vLLM OpenAI Server (GPU)",
			Engine:       "vllm",
			ServerType:   "kubernetes",
			Description:  "High-throughput PagedAttention + prefix caching + FP8/AWQ/GPTQ support on NVIDIA GPUs.",
			DefaultImage: "vllm/vllm-openai:latest",
			DefaultPort:  8000,
			DefaultArgs:  []string{"--enable-prefix-caching", "--gpu-memory-utilization", "0.88", "--max-num-seqs", "32"},
			Tags:         []string{"gpu", "prefix-cache", "fp8", "mtp"},
		},
		{
			ID:           "sglang-router",
			Name:         "SGLang RadixAttention Server (GPU)",
			Engine:       "sglang",
			ServerType:   "kubernetes",
			Description:  "RadixAttention zero-copy prefix sharing for multi-turn agent & RAG workloads.",
			DefaultImage: "lmsysorg/sglang:latest",
			DefaultPort:  30000,
			DefaultArgs:  []string{"--mem-fraction-static", "0.88", "--enable-metrics"},
			Tags:         []string{"gpu", "radix-attention", "agents"},
		},
		{
			ID:           "tensorfold-cuda",
			Name:         "TensorFold Server (CUDA / Thor sm_110)",
			Engine:       "tensorfold",
			ServerType:   "kubernetes",
			Description:  "Zig native CUDA/Metal engine with byte-exact speculative decoding and NVFP4/TFQ kernels.",
			DefaultImage: "ghcr.io/ashhart/tensorfold:latest",
			DefaultPort:  8080,
			DefaultArgs:  []string{"--context", "32768", "--parallel", "4"},
			Tags:         []string{"gpu", "thor-sm110", "spec-decode", "nvfp4"},
		},
		{
			ID:          "tensorfold-remote",
			Name:        "TensorFold Remote / Apple Silicon (Metal)",
			Engine:      "tensorfold",
			ServerType:  "tensorfold",
			Description: "Agentless remote TensorFold endpoint (e.g., Apple Silicon Mac running tensorfold serve).",
			DefaultPort: 8080,
			Tags:        []string{"apple-silicon", "metal", "spec-decode"},
		},
		{
			ID:           "nim-trtllm",
			Name:         "NVIDIA NIM (TensorRT-LLM)",
			Engine:       "nim",
			ServerType:   "kubernetes",
			Description:  "Optimized TensorRT-LLM container with NGC profile auto-selection.",
			DefaultImage: "nvcr.io/nim/meta/llama-3.1-8b-instruct:latest",
			DefaultPort:  8000,
			Tags:         []string{"gpu", "tensorrt-llm", "enterprise"},
		},
		{
			ID:          "omlx-apple-silicon",
			Name:        "Apple Silicon oMLX (Unified Memory)",
			Engine:      "omlx",
			ServerType:  "omlx",
			Description: "Native MLX unified-memory serving with SSD KV-cache offload & Lightning MTP.",
			DefaultPort: 8005,
			Tags:        []string{"apple-silicon", "unified-memory", "ssd-kv"},
		},
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": templates})
}

// NIMCatalogItem describes an NVIDIA NIM container returned by NGC Catalog search (or offline fallback).
type NIMCatalogItem struct {
	ID                  string  `json:"id"`
	Image               string  `json:"image"`
	DisplayName         string  `json:"displayName,omitempty"`
	Description         string  `json:"description,omitempty"`
	EstimatedWeightsGiB float64 `json:"estimatedWeightsGiB,omitempty"`
	Source              string  `json:"source"` // "ngc" | "builtin"
}

var builtinNIMCatalog = []NIMCatalogItem{
	{ID: "meta/llama-3.1-8b-instruct", Image: "nvcr.io/nim/meta/llama-3.1-8b-instruct:latest", DisplayName: "Llama 3.1 8B Instruct", Source: "builtin"},
	{ID: "meta/llama-3.1-70b-instruct", Image: "nvcr.io/nim/meta/llama-3.1-70b-instruct:latest", DisplayName: "Llama 3.1 70B Instruct", Source: "builtin"},
	{ID: "meta/llama-3.3-70b-instruct", Image: "nvcr.io/nim/meta/llama-3.3-70b-instruct:latest", DisplayName: "Llama 3.3 70B Instruct", Source: "builtin"},
	{ID: "nvidia/llama-3.1-nemotron-70b-instruct", Image: "nvcr.io/nim/nvidia/llama-3.1-nemotron-70b-instruct:latest", DisplayName: "Llama 3.1 Nemotron 70B", Source: "builtin"},
	{ID: "nvidia/nv-embedqa-e5-v5", Image: "nvcr.io/nim/nvidia/nv-embedqa-e5-v5:latest", DisplayName: "NV-EmbedQA E5 v5 (Embeddings)", Source: "builtin"},
	{ID: "nvidia/nv-rerankqa-mistral-4b-v3", Image: "nvcr.io/nim/nvidia/nv-rerankqa-mistral-4b-v3:latest", DisplayName: "NV-RerankQA Mistral 4B v3", Source: "builtin"},
	{ID: "qwen/qwen2.5-7b-instruct", Image: "nvcr.io/nim/qwen/qwen2.5-7b-instruct:latest", DisplayName: "Qwen 2.5 7B Instruct", Source: "builtin"},
	{ID: "mistralai/mistral-7b-instruct-v0.3", Image: "nvcr.io/nim/mistralai/mistral-7b-instruct-v0.3:latest", DisplayName: "Mistral 7B Instruct v0.3", Source: "builtin"},
	{ID: "google/gemma-2-9b-it", Image: "nvcr.io/nim/google/gemma-2-9b-it:latest", DisplayName: "Gemma 2 9B IT", Source: "builtin"},
	{ID: "deepseek-ai/deepseek-r1-distill-llama-8b", Image: "nvcr.io/nim/deepseek-ai/deepseek-r1-distill-llama-8b:latest", DisplayName: "DeepSeek-R1 Distill Llama 8B", Source: "builtin"},
}

func (s *Server) handleNIMSearch(w http.ResponseWriter, r *http.Request) {
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	items := searchLiveNGCCatalog(r.Context(), q)
	if len(items) == 0 {
		items = searchBuiltinNIMCatalog(q)
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func searchLiveNGCCatalog(parentCtx context.Context, q string) []NIMCatalogItem {
	if len(q) < 2 {
		return nil
	}
	queryObj, _ := json.Marshal(map[string]any{
		"query":    q,
		"filters":  []map[string]string{{"field": "orgName", "value": "nim"}},
		"pageSize": 12,
	})
	u := "https://api.ngc.nvidia.com/v2/search/catalog/resources/CONTAINER?q=" + url.QueryEscape(string(queryObj))
	ctx, cancel := context.WithTimeout(parentCtx, 4*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil
	}
	req.Header.Set("Accept", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil
	}
	var raw struct {
		Results []struct {
			Resources []struct {
				OrgName     string `json:"orgName"`
				TeamName    string `json:"teamName"`
				Name        string `json:"name"`
				DisplayName string `json:"displayName"`
				Description string `json:"description"`
				ResourceID  string `json:"resourceId"`
			} `json:"resources"`
		} `json:"results"`
	}
	if json.NewDecoder(resp.Body).Decode(&raw) != nil {
		return nil
	}
	items := make([]NIMCatalogItem, 0, 12)
	seen := map[string]bool{}
	for _, grp := range raw.Results {
		for _, res := range grp.Resources {
			if res.OrgName != "nim" || res.Name == "" {
				continue
			}
			id := res.Name
			if res.TeamName != "" {
				id = res.TeamName + "/" + res.Name
			}
			if seen[id] {
				continue
			}
			seen[id] = true
			hCfg := domain.InferModelConfigHeuristic(id)
			hFP := domain.EstimateFootprint(domain.PlacementRequest{Source: id}, hCfg)
			items = append(items, NIMCatalogItem{
				ID: id, Image: fmt.Sprintf("nvcr.io/nim/%s:latest", id),
				DisplayName: res.DisplayName, Description: res.Description,
				EstimatedWeightsGiB: hFP.WeightsGiB, Source: "ngc",
			})
		}
	}
	return items
}

func searchBuiltinNIMCatalog(q string) []NIMCatalogItem {
	ql := strings.ToLower(q)
	items := make([]NIMCatalogItem, 0, len(builtinNIMCatalog))
	for _, it := range builtinNIMCatalog {
		if ql != "" && !strings.Contains(strings.ToLower(it.ID), ql) && !strings.Contains(strings.ToLower(it.DisplayName), ql) {
			continue
		}
		cp := it
		hCfg := domain.InferModelConfigHeuristic(cp.ID)
		cp.EstimatedWeightsGiB = domain.EstimateFootprint(domain.PlacementRequest{Source: cp.ID}, hCfg).WeightsGiB
		items = append(items, cp)
	}
	return items
}
