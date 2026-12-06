package artifacts

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	v1alpha1 "github.com/kubeocto/kubeocto/api/v1alpha1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func TestPutObjectSigV4(t *testing.T) {
	var gotAuth, gotPath, gotBody string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPut {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		gotAuth = r.Header.Get("Authorization")
		gotPath = r.URL.Path
		b, _ := io.ReadAll(r.Body)
		gotBody = string(b)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	uri, err := PutObject(context.Background(), S3Config{
		Endpoint:  srv.URL,
		Bucket:    "benchmarks",
		Prefix:    "kubeocto",
		Region:    "us-east-1",
		AccessKey: "AKIAEXAMPLE",
		SecretKey: "SECRETEXAMPLE",
	}, "models/run-1/results.json", "application/json", []byte(`{"ok":true}`))
	if err != nil {
		t.Fatalf("PutObject failed: %v", err)
	}
	if uri != "s3://benchmarks/kubeocto/models/run-1/results.json" {
		t.Fatalf("unexpected URI: %s", uri)
	}
	if !strings.HasPrefix(gotAuth, "AWS4-HMAC-SHA256 Credential=AKIAEXAMPLE/") {
		t.Fatalf("missing SigV4 Authorization header: %q", gotAuth)
	}
	if gotPath != "/benchmarks/kubeocto/models/run-1/results.json" || gotBody != `{"ok":true}` {
		t.Fatalf("unexpected PUT path=%q body=%q", gotPath, gotBody)
	}
}

func TestParseCOSIBucketInfoAndSecretMerge(t *testing.T) {
	raw := []byte(`{
		"apiVersion": "objectstorage.k8s.io/v1alpha1",
		"kind": "BucketInfo",
		"metadata": {"name": "kubeocto-artifacts"},
		"spec": {
			"bucketName": "kubeocto-bench-bucket",
			"secretS3": {
				"endpoint": "s3.example.local:9000",
				"region": "us-west-2",
				"accessKeyID": "COSIACCESS",
				"accessSecretKey": "COSISECRET"
			}
		}
	}`)
	cfg := ParseSecretToS3Config(map[string][]byte{"BucketInfo": raw}, S3Config{Prefix: "runs"})
	if cfg.Bucket != "kubeocto-bench-bucket" || cfg.Endpoint != "http://s3.example.local:9000" || cfg.Region != "us-west-2" || cfg.AccessKey != "COSIACCESS" || cfg.SecretKey != "COSISECRET" || cfg.Prefix != "runs" {
		t.Fatalf("unexpected parsed COSI config: %+v", cfg)
	}
}

func TestRenderHTMLReport(t *testing.T) {
	b := &v1alpha1.ModelBenchmark{
		ObjectMeta: metav1.ObjectMeta{Name: "gemma-kv", Namespace: "models"},
		Spec:       v1alpha1.ModelBenchmarkSpec{ModelRef: "gemma4-26b", Suite: "kv-cache"},
		Status: v1alpha1.ModelBenchmarkStatus{
			Phase:    "Succeeded",
			Duration: "1m20s",
			Hardware: &v1alpha1.BenchmarkHardwareSnapshot{Server: "gpu-1", Engine: "vllm", MemoryGiB: 48},
			KVCache: &v1alpha1.BenchmarkKVCacheResult{
				TierLabel:            "local-nvme",
				AvgSpeedupFactor:     43.04,
				AvgPrefillSavedPct:   96.5,
				PeakRetrievalTokPerS: 48352,
				Points: []v1alpha1.BenchmarkKVCachePoint{
					{ContextTokens: 8192, ColdTTFTMs: 5152, WarmTTFTMs: 317, SpeedupFactor: 16.3, PrefillSavedPct: 93.8, RetrievalTokPerSec: 25852},
				},
			},
		},
	}
	htmlBytes := RenderHTMLReport(b)
	s := string(htmlBytes)
	if !strings.Contains(s, "gemma4-26b") || !strings.Contains(s, "43.04x") || !strings.Contains(s, "local-nvme") {
		t.Fatalf("rendered HTML missing expected fields")
	}
}
