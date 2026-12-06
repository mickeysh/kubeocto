package artifacts

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// S3Config configures a zero-dependency S3-compatible uploader (MinIO, VAST S3, AWS S3).
type S3Config struct {
	Endpoint  string
	Bucket    string
	Prefix    string
	Region    string
	AccessKey string
	SecretKey string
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

	cli := &http.Client{Timeout: 30 * time.Second}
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
