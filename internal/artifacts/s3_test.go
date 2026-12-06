package artifacts

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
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
