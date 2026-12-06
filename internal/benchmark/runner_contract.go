package benchmark

import (
	"encoding/json"
	"fmt"
	"strings"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	v1alpha1 "github.com/kubeocto/kubeocto/api/v1alpha1"
)

const (
	RunnerResultStart = "KUBEOCTO_RUNNER_RESULT_START"
	RunnerResultEnd   = "KUBEOCTO_RUNNER_RESULT_END"
)

// RunnerInputSpec is serialized into KUBEOCTO_BENCHMARK_SPEC for pluggable Job runners.
type RunnerInputSpec struct {
	BenchmarkName string                       `json:"benchmarkName"`
	Namespace     string                       `json:"namespace"`
	Endpoint      string                       `json:"endpoint"`
	ModelID       string                       `json:"modelId"`
	Suite         string                       `json:"suite"`
	KVCache       *v1alpha1.BenchmarkKVCacheSpec  `json:"kvCache,omitempty"`
	Workload      *v1alpha1.BenchmarkWorkloadSpec `json:"workload,omitempty"`
}

// RunnerOutputResult is the normalized JSON schema emitted between RunnerResultStart and RunnerResultEnd.
type RunnerOutputResult struct {
	Performance *v1alpha1.BenchmarkPerfResult     `json:"performance,omitempty"`
	KVCache     *v1alpha1.BenchmarkKVCacheResult  `json:"kvCache,omitempty"`
	Workload    *v1alpha1.BenchmarkWorkloadResult `json:"workload,omitempty"`
	Quality     *v1alpha1.BenchmarkQualityResult  `json:"quality,omitempty"`
	Artifacts   *v1alpha1.BenchmarkArtifactsStatus `json:"artifacts,omitempty"`
}

// ParseRunnerOutput extracts and decodes the normalized RunnerOutputResult from runner pod logs.
func ParseRunnerOutput(logs string) (*RunnerOutputResult, error) {
	sIdx := strings.LastIndex(logs, RunnerResultStart)
	eIdx := strings.LastIndex(logs, RunnerResultEnd)
	if sIdx < 0 || eIdx <= sIdx {
		return nil, fmt.Errorf("runner result markers not found in pod logs")
	}
	raw := strings.TrimSpace(logs[sIdx+len(RunnerResultStart) : eIdx])
	var out RunnerOutputResult
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		return nil, fmt.Errorf("invalid runner result JSON: %w", err)
	}
	return &out, nil
}

// BuildPluggableRunnerJob builds a standardized Kubernetes Job for an external benchmark runner image.
func BuildPluggableRunnerJob(bench *v1alpha1.ModelBenchmark, input RunnerInputSpec, authToken string) (*batchv1.Job, error) {
	if bench == nil || bench.Spec.Runner == nil || strings.TrimSpace(bench.Spec.Runner.Image) == "" {
		return nil, fmt.Errorf("runner.image is required for pluggable runner job")
	}
	specJSON, err := json.Marshal(input)
	if err != nil {
		return nil, err
	}
	jobName := bench.Name + "-runner"
	if len(jobName) > 63 {
		jobName = jobName[:63]
	}
	env := []corev1.EnvVar{
		{Name: "KUBEOCTO_BENCHMARK_SPEC", Value: string(specJSON)},
		{Name: "KUBEOCTO_ENDPOINT", Value: input.Endpoint},
		{Name: "KUBEOCTO_MODEL_ID", Value: input.ModelID},
	}
	if authToken != "" {
		env = append(env, corev1.EnvVar{Name: "OPENAI_API_KEY", Value: authToken})
	}
	backoff := int32(0)
	ttl := int32(3600)
	return &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{
			Name:      jobName,
			Namespace: bench.Namespace,
			Labels: map[string]string{
				"app.kubernetes.io/managed-by": "kubeocto",
				"kubeocto.io/benchmark":        bench.Name,
				"kubeocto.io/job-kind":         "benchmark-runner",
				"kubeocto.io/owner-kind":       "ModelBenchmark",
				"kubeocto.io/owner-name":       bench.Name,
			},
		},
		Spec: batchv1.JobSpec{
			BackoffLimit:            &backoff,
			TTLSecondsAfterFinished: &ttl,
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{
					Labels: map[string]string{
						"kubeocto.io/benchmark": bench.Name,
						"kubeocto.io/job-kind":  "benchmark-runner",
					},
				},
				Spec: corev1.PodSpec{
					RestartPolicy: corev1.RestartPolicyNever,
					Containers: []corev1.Container{{
						Name:    "runner",
						Image:   bench.Spec.Runner.Image,
						Command: bench.Spec.Runner.Command,
						Args:    bench.Spec.Runner.Args,
						Env:     env,
					}},
				},
			},
		},
	}, nil
}
