package ui

import (
	"slices"
	"testing"
)

func TestBuildTensorFoldModelRequests(t *testing.T) {
	// 1. Kubernetes CUDA/Thor TensorFold model
	k8sModel := buildModelFromCreateRequest(createModelRequest{
		Namespace:  "models",
		Name:       "qwen4-tf",
		Engine:     "tensorfold",
		ModelID:    "Qwen/Qwen4-35B-A3B",
		ServerRefs: []string{"thor-5"},
		VLLM: &vllmParams{
			MaxModelLen: "32768",
			MaxNumSeqs:  "4",
			ExtraArgs:   "--confidential\n--max-tokens 4096",
		},
	})
	if k8sModel.Spec.Port != 8080 {
		t.Fatalf("expected default tensorfold port 8080, got %d", k8sModel.Spec.Port)
	}
	if k8sModel.Spec.Kubernetes == nil || len(k8sModel.Spec.Kubernetes.Template.Spec.Containers) != 1 {
		t.Fatalf("expected k8s container spec for tensorfold")
	}
	ctr := k8sModel.Spec.Kubernetes.Template.Spec.Containers[0]
	if ctr.Name != "tensorfold" || ctr.Image != "ghcr.io/ashhart/tensorfold:latest" {
		t.Fatalf("unexpected container: name=%q image=%q", ctr.Name, ctr.Image)
	}
	if !slices.Equal(ctr.Command, []string{"tensorfold"}) {
		t.Fatalf("unexpected command: %v", ctr.Command)
	}
	for _, want := range []string{"serve", "Qwen/Qwen4-35B-A3B", "--name", "--host", "0.0.0.0", "--port", "8080", "--context", "32768", "--parallel", "4", "--confidential", "--max-tokens", "4096"} {
		if !slices.Contains(ctr.Args, want) {
			t.Fatalf("expected arg %q in %v", want, ctr.Args)
		}
	}

	// 2. Remote / Apple Silicon agentless TensorFold model
	remoteModel := buildModelFromCreateRequest(createModelRequest{
		Namespace:        "models",
		Name:             "mac-qwen4-tf",
		Engine:           "tensorfold",
		ModelID:          "qwen4-35b-a3b",
		ServerRefs:       []string{"mac-tf"},
		RemoteTensorFold: true,
		VLLM: &vllmParams{
			MaxModelLen: "65536",
			MaxNumSeqs:  "2",
		},
	})
	if remoteModel.Spec.Kubernetes != nil {
		t.Fatalf("expected no spec.kubernetes for remote tensorfold model")
	}
	if remoteModel.Spec.TensorFold == nil || remoteModel.Spec.TensorFold.Context != 65536 || remoteModel.Spec.TensorFold.Parallel != 2 {
		t.Fatalf("unexpected spec.tensorfold: %+v", remoteModel.Spec.TensorFold)
	}
}
