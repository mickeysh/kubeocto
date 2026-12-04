package controller

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	v1alpha1 "github.com/kubeocto/kubeocto/api/v1alpha1"
	"github.com/kubeocto/kubeocto/internal/omlx"
)

const defaultSyncInterval = 30 * time.Second

type cachedClient struct {
	fingerprint string
	cli         *omlx.Client
}

// ClientCache caches authenticated omlx.Client instances per OmlxServer key.
type ClientCache struct {
	mu    sync.Mutex
	items map[string]cachedClient
}

func NewClientCache() *ClientCache {
	return &ClientCache{items: make(map[string]cachedClient)}
}

func (c *ClientCache) Get(key, endpoint, apiKey string) *omlx.Client {
	sum := sha256.Sum256([]byte(endpoint + "\x00" + apiKey))
	fp := hex.EncodeToString(sum[:])

	c.mu.Lock()
	defer c.mu.Unlock()
	if entry, ok := c.items[key]; ok && entry.fingerprint == fp {
		return entry.cli
	}
	cli := omlx.NewClient(endpoint, apiKey)
	c.items[key] = cachedClient{fingerprint: fp, cli: cli}
	return cli
}

func readSecretKey(ctx context.Context, k8s client.Client, namespace string, ref *v1alpha1.SecretKeyRef) (string, error) {
	if ref == nil {
		return "", nil
	}
	var sec corev1.Secret
	if err := k8s.Get(ctx, types.NamespacedName{Namespace: namespace, Name: ref.Name}, &sec); err != nil {
		return "", fmt.Errorf("read secret %s/%s: %w", namespace, ref.Name, err)
	}
	val, ok := sec.Data[ref.Key]
	if !ok {
		return "", fmt.Errorf("secret %s/%s missing key %q", namespace, ref.Name, ref.Key)
	}
	return string(val), nil
}

func parseSyncInterval(raw string) time.Duration {
	if raw == "" {
		return defaultSyncInterval
	}
	d, err := time.ParseDuration(raw)
	if err != nil || d < 5*time.Second {
		return defaultSyncInterval
	}
	return d
}
