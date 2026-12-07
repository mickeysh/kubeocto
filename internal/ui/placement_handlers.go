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

	nodeByName := make(map[string]corev1.Node, len(nodes.Items))
	for _, n := range nodes.Items {
		nodeByName[n.Name] = n
	}

	// Build cache lookup: which servers/nodes already have weights matching req.Source
	srcLow := strings.ToLower(strings.TrimSpace(req.Source))
	cachedNodes := map[string]bool{}
	cachedAllK8s := false
	for _, mc := range caches.Items {
		hit := false
		if srcLow != "" {
			if mc.Spec.Contents != nil {
				for _, mID := range mc.Spec.Contents.Models {
					if strings.EqualFold(strings.TrimSpace(mID), srcLow) {
						hit = true
						break
					}
				}
			}
			if !hit {
				for _, a := range mc.Status.CachedItems {
					if strings.EqualFold(strings.TrimSpace(a.ID), srcLow) {
						hit = true
						break
					}
				}
			}
		}
		if hit {
			nodeName := mc.Status.NodeName
			if nodeName == "" {
				nodeName = mc.Spec.Storage.NodeName
			}
			if nodeName != "" {
				cachedNodes[nodeName] = true
			} else {
				// Shared RWX cache accessible from any Kubernetes node
				cachedAllK8s = true
			}
		}
	}

	// Prefer live telemetry memory snapshot (actual pod memory requests on K8s nodes & oMLX live stats)
	var liveServers map[string]struct {
		total, used, free float64
	}
	if s.Telemetry != nil {
		snap := s.Telemetry.Snapshot("")
		liveServers = make(map[string]struct{ total, used, free float64 }, len(snap.Servers))
		for k, sm := range snap.Servers {
			liveServers[k] = struct{ total, used, free float64 }{total: sm.TotalGiB, used: sm.UsedGiB, free: sm.FreeGiB}
		}
	}

	// Fallback estimate of already-used memory per server from active Model CRs (used only when live telemetry is unavailable)
	usedByServer := map[string]float64{}
	for _, m := range models.Items {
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

	caps := make([]domain.ServerCapacity, 0, len(srvs.Items))
	for _, srv := range srvs.Items {
		totalGiB := domain.ParseMemoryGiB(srv.Status.Memory)
		unified := srv.Spec.Type == v1alpha1.ServerTypeOmlx
		gpuCount := 0

		if srv.Spec.Type == v1alpha1.ServerTypeKubernetes && srv.Spec.Kubernetes != nil {
			if node, ok := nodeByName[srv.Spec.Kubernetes.NodeName]; ok {
				if q, hasGPU := node.Status.Allocatable[corev1.ResourceName("nvidia.com/gpu")]; hasGPU {
					gpuCount = int(q.Value())
				}
				if totalGiB == 0 {
					memBytes := node.Status.Allocatable.Memory().Value()
					if memBytes > 0 {
						totalGiB = float64(memBytes) / (1024.0 * 1024.0 * 1024.0)
					}
				}
				// Detect unified-memory ARM64/Jetson/Grace nodes by architecture label
				if arch := node.Labels["kubernetes.io/arch"]; arch == "arm64" {
					unified = true
				}
			}
		}

		used := usedByServer[srv.Name]
		free := totalGiB - used
		if free < 0 {
			free = 0
		}
		// Override with real live telemetry when available
		if ls, ok := liveServers[srv.Namespace+"/"+srv.Name]; ok && ls.total > 0 {
			totalGiB = ls.total
			used = ls.used
			free = ls.free
		}
		cached := cachedNodes[srv.Name]
		if !cached && srv.Spec.Type == v1alpha1.ServerTypeKubernetes {
			if cachedAllK8s {
				cached = true
			} else if srv.Spec.Kubernetes != nil {
				cached = cachedNodes[srv.Spec.Kubernetes.NodeName]
			}
		}
		// Also check if oMLX already lists this model on disk
		if !cached && srcLow != "" {
			for _, mm := range srv.Status.Models {
				if strings.Contains(strings.ToLower(mm), srcLow) {
					cached = true
					break
				}
			}
		}

		caps = append(caps, domain.ServerCapacity{
			Name:           srv.Name,
			Namespace:      srv.Namespace,
			Type:           srv.Spec.Type,
			Ready:          srv.Status.Ready,
			TotalMemoryGiB: totalGiB,
			UsedMemoryGiB:  used,
			FreeMemoryGiB:  free,
			UnifiedMemory:  unified,
			GPUCount:       gpuCount,
			CachedOnServer: cached,
			LoadedModels:   srv.Status.LoadedModels,
		})
	}

	rec := domain.RecommendPlacement(req, hfCfg, caps)
	writeJSON(w, http.StatusOK, rec)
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
	items := make([]NIMCatalogItem, 0, 12)

	// Try live NVIDIA NGC public catalog API filtered to orgName=nim
	if len(q) >= 2 {
		queryObj, _ := json.Marshal(map[string]any{
			"query":    q,
			"filters":  []map[string]string{{"field": "orgName", "value": "nim"}},
			"pageSize": 12,
		})
		u := "https://api.ngc.nvidia.com/v2/search/catalog/resources/CONTAINER?q=" + url.QueryEscape(string(queryObj))
		ctx, cancel := context.WithTimeout(r.Context(), 4*time.Second)
		defer cancel()
		if req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil); err == nil {
			req.Header.Set("Accept", "application/json")
			if resp, err := http.DefaultClient.Do(req); err == nil {
				defer resp.Body.Close()
				if resp.StatusCode == http.StatusOK {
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
					if json.NewDecoder(resp.Body).Decode(&raw) == nil {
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
									ID:                  id,
									Image:               fmt.Sprintf("nvcr.io/nim/%s:latest", id),
									DisplayName:         res.DisplayName,
									Description:         res.Description,
									EstimatedWeightsGiB: hFP.WeightsGiB,
									Source:              "ngc",
								})
							}
						}
					}
				}
			}
		}
	}

	// Air-gap / fallback: filter curated built-in NIM catalog
	if len(items) == 0 {
		ql := strings.ToLower(q)
		for _, it := range builtinNIMCatalog {
			if ql == "" || strings.Contains(strings.ToLower(it.ID), ql) || strings.Contains(strings.ToLower(it.DisplayName), ql) {
				cp := it
				hCfg := domain.InferModelConfigHeuristic(cp.ID)
				cp.EstimatedWeightsGiB = domain.EstimateFootprint(domain.PlacementRequest{Source: cp.ID}, hCfg).WeightsGiB
				items = append(items, cp)
			}
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}
