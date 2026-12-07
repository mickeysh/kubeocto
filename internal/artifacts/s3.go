package artifacts

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// S3Config configures a zero-dependency S3-compatible uploader (COSI, MinIO, AWS S3, or any S3-compatible store).
type S3Config struct {
	Endpoint           string
	Bucket             string
	Prefix             string
	Region             string
	AccessKey          string
	SecretKey          string
	InsecureSkipVerify bool
}

// DefaultS3Options configures an optional cluster-wide default S3/COSI target for benchmark report uploads.
type DefaultS3Options struct {
	SecretName         string
	SecretNamespace    string
	Endpoint           string
	Bucket             string
	Prefix             string
	Region             string
	InsecureSkipVerify bool
	AutoUpload         bool
	SaveTelemetry      bool
	TelemetryFormat    string
}

// Enabled reports whether a cluster-wide default S3 or COSI secret is configured.
func (o DefaultS3Options) Enabled() bool {
	return strings.TrimSpace(o.SecretName) != "" || (strings.TrimSpace(o.Endpoint) != "" && strings.TrimSpace(o.Bucket) != "")
}

// ResolvedTelemetryFormat returns the normalized telemetry format ("parquet" by default).
func (o DefaultS3Options) ResolvedTelemetryFormat() string {
	return NormalizeTelemetryFormat(o.TelemetryFormat)
}

// cosiBucketInfo models the standard Kubernetes COSI BucketInfo JSON (objectstorage.k8s.io/v1alpha1).
type cosiBucketInfo struct {
	Spec struct {
		BucketName string `json:"bucketName"`
		SecretS3   *struct {
			Endpoint        string `json:"endpoint"`
			Region          string `json:"region"`
			AccessKeyID     string `json:"accessKeyID"`
			AccessSecretKey string `json:"accessSecretKey"`
		} `json:"secretS3"`
	} `json:"spec"`
}

// ParseCOSIBucketInfo parses a standard Kubernetes COSI BucketInfo JSON payload into an S3Config.
func ParseCOSIBucketInfo(raw []byte) (S3Config, error) {
	var bi cosiBucketInfo
	if err := json.Unmarshal(raw, &bi); err != nil {
		return S3Config{}, fmt.Errorf("parse COSI BucketInfo: %w", err)
	}
	if bi.Spec.SecretS3 == nil {
		return S3Config{}, fmt.Errorf("COSI BucketInfo missing spec.secretS3")
	}
	ep := strings.TrimSpace(bi.Spec.SecretS3.Endpoint)
	if ep != "" && !strings.HasPrefix(ep, "http://") && !strings.HasPrefix(ep, "https://") {
		ep = "http://" + ep
	}
	return S3Config{
		Endpoint:  ep,
		Bucket:    strings.TrimSpace(bi.Spec.BucketName),
		Region:    strings.TrimSpace(bi.Spec.SecretS3.Region),
		AccessKey: strings.TrimSpace(bi.Spec.SecretS3.AccessKeyID),
		SecretKey: strings.TrimSpace(bi.Spec.SecretS3.AccessSecretKey),
	}, nil
}

// ParseSecretToS3Config merges either a COSI BucketInfo Secret or a standard S3 key/secret Secret into base.
// Explicit non-empty fields in base take precedence over values parsed from the Secret.
func ParseSecretToS3Config(data map[string][]byte, base S3Config) S3Config {
	out := base
	if raw, ok := data["BucketInfo"]; ok && len(bytes.TrimSpace(raw)) > 0 {
		if parsed, err := ParseCOSIBucketInfo(raw); err == nil {
			if out.Endpoint == "" {
				out.Endpoint = parsed.Endpoint
			}
			if out.Bucket == "" {
				out.Bucket = parsed.Bucket
			}
			if out.Region == "" {
				out.Region = parsed.Region
			}
			if out.AccessKey == "" {
				out.AccessKey = parsed.AccessKey
			}
			if out.SecretKey == "" {
				out.SecretKey = parsed.SecretKey
			}
			return out
		}
	}
	firstNonEmpty := func(keys ...string) string {
		for _, k := range keys {
			if v, ok := data[k]; ok {
				if s := strings.TrimSpace(string(v)); s != "" {
					return s
				}
			}
		}
		return ""
	}
	if out.AccessKey == "" {
		out.AccessKey = firstNonEmpty("access_key", "accessKey", "accessKeyID", "AWS_ACCESS_KEY_ID")
	}
	if out.SecretKey == "" {
		out.SecretKey = firstNonEmpty("secret_key", "secretKey", "accessSecretKey", "AWS_SECRET_ACCESS_KEY")
	}
	if out.Endpoint == "" {
		out.Endpoint = firstNonEmpty("endpoint", "s3_endpoint", "S3_ENDPOINT")
	}
	if out.Bucket == "" {
		out.Bucket = firstNonEmpty("bucket", "bucketName", "S3_BUCKET")
	}
	if out.Region == "" {
		out.Region = firstNonEmpty("region", "AWS_REGION")
	}
	return out
}

// PutObject uploads `body` to `s3://<bucket>/<prefix>/<objectKey>` using AWS Signature Version 4.
func PutObject(ctx context.Context, cfg S3Config, objectKey, contentType string, body []byte) (string, error) {
	if strings.TrimSpace(cfg.Endpoint) == "" || strings.TrimSpace(cfg.Bucket) == "" {
		return "", fmt.Errorf("s3 endpoint and bucket are required")
	}
	region := strings.TrimSpace(cfg.Region)
	if region == "" {
		region = "us-east-1"
	}
	key := strings.TrimLeft(objectKey, "/")
	if p := strings.Trim(cfg.Prefix, "/"); p != "" {
		key = p + "/" + key
	}

	base := strings.TrimRight(cfg.Endpoint, "/")
	targetURL := fmt.Sprintf("%s/%s/%s", base, cfg.Bucket, key)
	u, err := url.Parse(targetURL)
	if err != nil {
		return "", err
	}

	now := time.Now().UTC()
	amzDate := now.Format("20060102T150405Z")
	dateStamp := now.Format("20060102")
	payloadHash := sha256Hex(body)

	req, err := http.NewRequestWithContext(ctx, http.MethodPut, targetURL, bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	if contentType == "" {
		contentType = "application/json"
	}
	req.Header.Set("Content-Type", contentType)
	req.Header.Set("x-amz-content-sha256", payloadHash)
	req.Header.Set("x-amz-date", amzDate)

	if cfg.AccessKey != "" && cfg.SecretKey != "" {
		canonicalURI := u.EscapedPath()
		canonicalHeaders := fmt.Sprintf("host:%s\nx-amz-content-sha256:%s\nx-amz-date:%s\n", u.Host, payloadHash, amzDate)
		signedHeaders := "host;x-amz-content-sha256;x-amz-date"
		canonicalReq := strings.Join([]string{http.MethodPut, canonicalURI, "", canonicalHeaders, signedHeaders, payloadHash}, "\n")
		credentialScope := fmt.Sprintf("%s/%s/s3/aws4_request", dateStamp, region)
		stringToSign := strings.Join([]string{"AWS4-HMAC-SHA256", amzDate, credentialScope, sha256Hex([]byte(canonicalReq))}, "\n")

		kDate := hmacSHA256([]byte("AWS4"+cfg.SecretKey), dateStamp)
		kRegion := hmacSHA256(kDate, region)
		kService := hmacSHA256(kRegion, "s3")
		kSigning := hmacSHA256(kService, "aws4_request")
		sig := hex.EncodeToString(hmacSHA256(kSigning, stringToSign))
		req.Header.Set("Authorization", fmt.Sprintf("AWS4-HMAC-SHA256 Credential=%s/%s, SignedHeaders=%s, Signature=%s",
			cfg.AccessKey, credentialScope, signedHeaders, sig))
	}

	tr := http.DefaultTransport.(*http.Transport).Clone()
	if cfg.InsecureSkipVerify {
		tr.TLSClientConfig = &tls.Config{InsecureSkipVerify: true} //nolint:gosec
	}
	cli := &http.Client{Timeout: 30 * time.Second, Transport: tr}
	resp, err := cli.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return "", fmt.Errorf("s3 PUT %s failed (HTTP %d): %s", targetURL, resp.StatusCode, strings.TrimSpace(string(msg)))
	}
	return fmt.Sprintf("s3://%s/%s", cfg.Bucket, key), nil
}

func sha256Hex(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

func hmacSHA256(key []byte, data string) []byte {
	m := hmac.New(sha256.New, key)
	m.Write([]byte(data))
	return m.Sum(nil)
}
