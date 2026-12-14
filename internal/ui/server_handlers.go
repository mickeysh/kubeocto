package ui

import (
	"encoding/json"
	"fmt"
	"net/http"
	"sort"

	corev1 "k8s.io/api/core/v1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	v1alpha1 "github.com/kubeocto/kubeocto/api/v1alpha1"
	"github.com/kubeocto/kubeocto/internal/omlx"
	"github.com/kubeocto/kubeocto/internal/tensorfold"
)

func (s *Server) handleListServers(w http.ResponseWriter, r *http.Request) {
	ns := r.URL.Query().Get("namespace")
	var list v1alpha1.ModelServerList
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

type createServerRequest struct {
	Namespace          string `json:"namespace"`
	Name               string `json:"name"`
	Type               string `json:"type"` // omlx | kubernetes
	SyncInterval       string `json:"syncInterval,omitempty"`
	Endpoint           string `json:"endpoint,omitempty"`
	AuthSecretName     string `json:"authSecretName,omitempty"`
	AuthSecretKey      string `json:"authSecretKey,omitempty"`
	DiscoverModels     bool   `json:"discoverModels,omitempty"`
	NodeName           string `json:"nodeName,omitempty"`
	RuntimeClassName   string `json:"runtimeClassName,omitempty"`
	DefaultHostNetwork bool   `json:"defaultHostNetwork,omitempty"`
}

func (s *Server) handleCreateServer(w http.ResponseWriter, r *http.Request) {
	var req createServerRequest
	if err := decodeJSON(r.Body, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if req.Namespace == "" || req.Name == "" || req.Type == "" {
		writeErr(w, http.StatusBadRequest, "namespace, name, and type are required")
		return
	}
	syncInt := req.SyncInterval
	if syncInt == "" {
		syncInt = "30s"
	}

	srv := &v1alpha1.ModelServer{
		ObjectMeta: metav1.ObjectMeta{Name: req.Name, Namespace: req.Namespace},
		Spec:       v1alpha1.ModelServerSpec{Type: v1alpha1.ServerType(req.Type), SyncInterval: syncInt},
	}

	switch srv.Spec.Type {
	case v1alpha1.ServerTypeOmlx:
		if req.Endpoint == "" {
			writeErr(w, http.StatusBadRequest, "endpoint is required for omlx server")
			return
		}
		cfg := &v1alpha1.OmlxServerConfig{
			Endpoint:       req.Endpoint,
			DiscoverModels: req.DiscoverModels,
		}
		if req.AuthSecretName != "" {
			key := req.AuthSecretKey
			if key == "" {
				key = "api_key"
			}
			cfg.AuthSecretRef = &v1alpha1.SecretKeyRef{Name: req.AuthSecretName, Key: key}
		}
		srv.Spec.Omlx = cfg
	case v1alpha1.ServerTypeKubernetes:
		if req.NodeName == "" {
			writeErr(w, http.StatusBadRequest, "nodeName is required for kubernetes server")
			return
		}
		srv.Spec.Kubernetes = &v1alpha1.KubernetesServerConfig{
			NodeName:           req.NodeName,
			RuntimeClassName:   req.RuntimeClassName,
			DefaultHostNetwork: req.DefaultHostNetwork,
		}
	case v1alpha1.ServerTypeTensorFold:
		if req.Endpoint == "" {
			writeErr(w, http.StatusBadRequest, "endpoint is required for tensorfold server")
			return
		}
		cfg := &v1alpha1.TensorFoldServerConfig{
			Endpoint:       req.Endpoint,
			DiscoverModels: req.DiscoverModels,
		}
		if req.AuthSecretName != "" {
			key := req.AuthSecretKey
			if key == "" {
				key = "api_key"
			}
			cfg.AuthSecretRef = &v1alpha1.SecretKeyRef{Name: req.AuthSecretName, Key: key}
		}
		srv.Spec.TensorFold = cfg
	default:
		writeErr(w, http.StatusBadRequest, fmt.Sprintf("unsupported server type %q", req.Type))
		return
	}

	if err := s.Client.Create(r.Context(), srv); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, srv)
}

func (s *Server) handleTestServer(w http.ResponseWriter, r *http.Request) {
	var req createServerRequest
	if err := decodeJSON(r.Body, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	ctx := r.Context()
	if req.Type == string(v1alpha1.ServerTypeOmlx) {
		if req.Endpoint == "" {
			writeErr(w, http.StatusBadRequest, "endpoint is required")
			return
		}
		apiKey := ""
		if req.AuthSecretName != "" && req.Namespace != "" {
			var sec corev1.Secret
			if err := s.Client.Get(ctx, types.NamespacedName{Namespace: req.Namespace, Name: req.AuthSecretName}, &sec); err == nil {
				key := req.AuthSecretKey
				if key == "" {
					key = "api_key"
				}
				apiKey = string(sec.Data[key])
			}
		}
		cli := omlx.NewClient(req.Endpoint, apiKey)
		if err := cli.Health(ctx); err != nil {
			writeJSON(w, http.StatusOK, map[string]any{"ok": false, "message": fmt.Sprintf("Health check failed: %v", err)})
			return
		}
		msg := fmt.Sprintf("Connected to %s", req.Endpoint)
		if models, err := cli.ListModels(ctx); err == nil {
			msg = fmt.Sprintf("Connected to %s (%d models found)", req.Endpoint, len(models))
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "message": msg})
		return
	}
	if req.Type == string(v1alpha1.ServerTypeTensorFold) {
		if req.Endpoint == "" {
			writeErr(w, http.StatusBadRequest, "endpoint is required")
			return
		}
		apiKey := ""
		if req.AuthSecretName != "" && req.Namespace != "" {
			var sec corev1.Secret
			if err := s.Client.Get(ctx, types.NamespacedName{Namespace: req.Namespace, Name: req.AuthSecretName}, &sec); err == nil {
				key := req.AuthSecretKey
				if key == "" {
					key = "api_key"
				}
				apiKey = string(sec.Data[key])
			}
		}
		cli := tensorfold.NewClient(req.Endpoint, apiKey)
		if _, err := cli.Health(ctx); err != nil {
			writeJSON(w, http.StatusOK, map[string]any{"ok": false, "message": fmt.Sprintf("Health check failed: %v", err)})
			return
		}
		msg := fmt.Sprintf("Connected to TensorFold at %s", req.Endpoint)
		if models, err := cli.ListModels(ctx); err == nil {
			msg = fmt.Sprintf("Connected to TensorFold at %s (%d model(s) served)", req.Endpoint, len(models))
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "message": msg})
		return
	}

	var node corev1.Node
	if err := s.Client.Get(ctx, types.NamespacedName{Name: req.NodeName}, &node); err != nil {
		writeJSON(w, http.StatusOK, map[string]any{"ok": false, "message": fmt.Sprintf("Node %q not found: %v", req.NodeName, err)})
		return
	}
	ready := false
	for _, c := range node.Status.Conditions {
		if c.Type == corev1.NodeReady && c.Status == corev1.ConditionTrue {
			ready = true
			break
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": ready, "message": fmt.Sprintf("Node %s ready=%v", node.Name, ready)})
}

type patchServerRequest struct {
	SyncInterval   *string        `json:"syncInterval,omitempty"`
	DiscoverModels *bool          `json:"discoverModels,omitempty"`
	GlobalSettings map[string]any `json:"globalSettings,omitempty"`
}

func (s *Server) handlePatchServer(w http.ResponseWriter, r *http.Request) {
	ns, name := r.PathValue("ns"), r.PathValue("name")
	var req patchServerRequest
	if err := decodeJSON(r.Body, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	var srv v1alpha1.ModelServer
	if err := s.Client.Get(r.Context(), types.NamespacedName{Namespace: ns, Name: name}, &srv); err != nil {
		writeErr(w, http.StatusNotFound, err.Error())
		return
	}
	if req.SyncInterval != nil && *req.SyncInterval != "" {
		srv.Spec.SyncInterval = *req.SyncInterval
	}
	if srv.Spec.Omlx != nil {
		if req.DiscoverModels != nil {
			srv.Spec.Omlx.DiscoverModels = *req.DiscoverModels
		}
		if len(req.GlobalSettings) > 0 {
			merged := map[string]any{}
			if srv.Spec.Omlx.GlobalSettings != nil && len(srv.Spec.Omlx.GlobalSettings.Raw) > 0 {
				_ = json.Unmarshal(srv.Spec.Omlx.GlobalSettings.Raw, &merged)
			}
			for k, v := range req.GlobalSettings {
				merged[k] = v
			}
			if raw, err := json.Marshal(merged); err == nil {
				srv.Spec.Omlx.GlobalSettings = &apiextensionsv1.JSON{Raw: raw}
			}
		}
	}
	if srv.Spec.TensorFold != nil && req.DiscoverModels != nil {
		srv.Spec.TensorFold.DiscoverModels = *req.DiscoverModels
	}
	if err := s.Client.Update(r.Context(), &srv); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, srv)
}

func (s *Server) handleDeleteServer(w http.ResponseWriter, r *http.Request) {
	ns, name := r.PathValue("ns"), r.PathValue("name")
	var srv v1alpha1.ModelServer
	if err := s.Client.Get(r.Context(), types.NamespacedName{Namespace: ns, Name: name}, &srv); err != nil {
		writeErr(w, http.StatusNotFound, err.Error())
		return
	}
	if err := s.Client.Delete(r.Context(), &srv); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"deleted": name})
}
