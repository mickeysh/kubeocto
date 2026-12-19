package ui

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hmac"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/sha512"
	"crypto/subtle"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"math/big"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

const oidcStateCookieName = "kubeocto_oidc_state"

var (
	ErrOIDCNotConfigured = errors.New("OIDC authentication is not configured")
)

// OIDCConfig configures OpenID Connect (Keycloak, Okta, Dex, Entra ID, etc.) authentication
// and group/user-to-role mapping for the KubeOcto Web UI and REST API.
type OIDCConfig struct {
	IssuerURL          string   // e.g. https://idp.example.com/realms/myrealm
	ClientID           string   // OIDC client ID
	ClientSecret       string   // Optional for public clients using PKCE
	RedirectURL        string   // Optional; auto-derived from request host + /api/v1/auth/oidc/callback when empty
	Scopes             []string // Defaults to ["openid", "profile", "email"]
	UsernameClaim      string   // Defaults to "preferred_username" (fallback: email, sub)
	GroupsClaim        string   // Defaults to "groups" (supports dot paths like "realm_access.roles")
	DisplayName        string   // Optional label for UI button (default: "SSO")
	InsecureSkipVerify bool
	AdminUsers         []string
	OperatorUsers      []string
	ViewerUsers        []string
	AdminGroups        []string
	OperatorGroups     []string
	ViewerGroups       []string // Supports "*" to allow any authenticated OIDC user as viewer
}

type oidcDiscovery struct {
	Issuer                string `json:"issuer"`
	AuthorizationEndpoint string `json:"authorization_endpoint"`
	TokenEndpoint         string `json:"token_endpoint"`
	UserInfoEndpoint      string `json:"userinfo_endpoint"`
	JWKSURI               string `json:"jwks_uri"`
	EndSessionEndpoint    string `json:"end_session_endpoint"`
}

type oidcJWK struct {
	Kty string `json:"kty"`
	Kid string `json:"kid"`
	Use string `json:"use"`
	Alg string `json:"alg"`
	// RSA fields
	N string `json:"n"`
	E string `json:"e"`
	// EC fields
	Crv string `json:"crv"`
	X   string `json:"x"`
	Y   string `json:"y"`
}

type oidcJWKS struct {
	Keys []oidcJWK `json:"keys"`
}

type oidcTokenResponse struct {
	AccessToken string `json:"access_token"`
	IDToken     string `json:"id_token"`
	TokenType   string `json:"token_type"`
	Error       string `json:"error"`
	ErrorDesc   string `json:"error_description"`
}

type oidcStateClaims struct {
	State        string `json:"state"`
	Nonce        string `json:"nonce"`
	CodeVerifier string `json:"cv"`
	RedirectURI  string `json:"ru"`
	Exp          int64  `json:"exp"`
}

type oidcClient struct {
	cfg        OIDCConfig
	httpClient *http.Client

	mu          sync.RWMutex
	discovery   *oidcDiscovery
	discoveryAt time.Time
	jwks        *oidcJWKS
	jwksAt      time.Time
}

func newOIDCClient(cfg OIDCConfig) *oidcClient {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	if cfg.InsecureSkipVerify {
		tr.TLSClientConfig = &tls.Config{InsecureSkipVerify: true} //nolint:gosec // configurable for internal IdP CAs
	}
	return &oidcClient{
		cfg:        cfg,
		httpClient: &http.Client{Timeout: 10 * time.Second, Transport: tr},
	}
}

func (s *Server) oidcClient() *oidcClient {
	s.oidcOnce.Do(func() {
		s.oidc = newOIDCClient(s.Auth.OIDC)
	})
	return s.oidc
}

func (c *oidcClient) isConfigured() bool {
	return strings.TrimSpace(c.cfg.IssuerURL) != "" && strings.TrimSpace(c.cfg.ClientID) != ""
}

func (c *oidcClient) getDiscovery(ctx context.Context) (*oidcDiscovery, error) {
	if !c.isConfigured() {
		return nil, ErrOIDCNotConfigured
	}
	c.mu.RLock()
	if c.discovery != nil && time.Since(c.discoveryAt) < 15*time.Minute {
		d := c.discovery
		c.mu.RUnlock()
		return d, nil
	}
	c.mu.RUnlock()

	wellKnown := strings.TrimRight(strings.TrimSpace(c.cfg.IssuerURL), "/") + "/.well-known/openid-configuration"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, wellKnown, nil)
	if err != nil {
		return nil, fmt.Errorf("build discovery request: %w", err)
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("fetch OIDC discovery: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("OIDC discovery HTTP %d", resp.StatusCode)
	}
	var doc oidcDiscovery
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&doc); err != nil {
		return nil, fmt.Errorf("decode OIDC discovery: %w", err)
	}
	if doc.AuthorizationEndpoint == "" || doc.TokenEndpoint == "" || doc.JWKSURI == "" {
		return nil, errors.New("incomplete OIDC discovery document")
	}
	c.mu.Lock()
	c.discovery = &doc
	c.discoveryAt = time.Now()
	c.mu.Unlock()
	return &doc, nil
}

func (c *oidcClient) getJWKS(ctx context.Context, jwksURI string, forceRefresh bool) (*oidcJWKS, error) {
	if !forceRefresh {
		c.mu.RLock()
		if c.jwks != nil && time.Since(c.jwksAt) < 15*time.Minute {
			j := c.jwks
			c.mu.RUnlock()
			return j, nil
		}
		c.mu.RUnlock()
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, jwksURI, nil)
	if err != nil {
		return nil, fmt.Errorf("build JWKS request: %w", err)
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("fetch JWKS: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("JWKS HTTP %d", resp.StatusCode)
	}
	var set oidcJWKS
	if err := json.NewDecoder(io.LimitReader(resp.Body, 2<<20)).Decode(&set); err != nil {
		return nil, fmt.Errorf("decode JWKS: %w", err)
	}
	c.mu.Lock()
	c.jwks = &set
	c.jwksAt = time.Now()
	c.mu.Unlock()
	return &set, nil
}

func (c *oidcClient) exchangeCode(ctx context.Context, tokenEndpoint, code, redirectURI, codeVerifier string) (*oidcTokenResponse, error) {
	form := url.Values{}
	form.Set("grant_type", "authorization_code")
	form.Set("code", code)
	form.Set("redirect_uri", redirectURI)
	form.Set("client_id", strings.TrimSpace(c.cfg.ClientID))
	if strings.TrimSpace(c.cfg.ClientSecret) != "" {
		form.Set("client_secret", strings.TrimSpace(c.cfg.ClientSecret))
	}
	if codeVerifier != "" {
		form.Set("code_verifier", codeVerifier)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, tokenEndpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, fmt.Errorf("build token request: %w", err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("exchange authorization code: %w", err)
	}
	defer resp.Body.Close()
	var tr oidcTokenResponse
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&tr); err != nil {
		return nil, fmt.Errorf("decode token response: %w", err)
	}
	if resp.StatusCode != http.StatusOK || tr.Error != "" {
		msg := tr.Error
		if tr.ErrorDesc != "" {
			msg += ": " + tr.ErrorDesc
		}
		if msg == "" {
			msg = fmt.Sprintf("HTTP %d", resp.StatusCode)
		}
		return nil, fmt.Errorf("token exchange failed: %s", msg)
	}
	if strings.TrimSpace(tr.IDToken) == "" {
		return nil, errors.New("token response missing id_token")
	}
	return &tr, nil
}

func (c *oidcClient) fetchUserInfo(ctx context.Context, userInfoEndpoint, accessToken string) (map[string]any, error) {
	if strings.TrimSpace(userInfoEndpoint) == "" || strings.TrimSpace(accessToken) == "" {
		return nil, nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, userInfoEndpoint, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+accessToken)
	req.Header.Set("Accept", "application/json")
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("userinfo HTTP %d", resp.StatusCode)
	}
	var claims map[string]any
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&claims); err != nil {
		return nil, err
	}
	return claims, nil
}

func (c *oidcClient) verifyIDToken(ctx context.Context, rawToken, expectedIssuer, expectedNonce string, jwksURI string, now time.Time) (map[string]any, error) {
	parts := strings.Split(rawToken, ".")
	if len(parts) != 3 {
		return nil, errors.New("malformed ID token")
	}
	enc := base64.RawURLEncoding
	hdrBytes, err := enc.DecodeString(parts[0])
	if err != nil {
		return nil, errors.New("invalid ID token header")
	}
	var hdr struct {
		Alg string `json:"alg"`
		Kid string `json:"kid"`
	}
	if err := json.Unmarshal(hdrBytes, &hdr); err != nil {
		return nil, errors.New("invalid ID token header JSON")
	}
	sigBytes, err := enc.DecodeString(parts[2])
	if err != nil {
		return nil, errors.New("invalid ID token signature encoding")
	}
	signingInput := []byte(parts[0] + "." + parts[1])

	jwks, err := c.getJWKS(ctx, jwksURI, false)
	if err != nil {
		return nil, err
	}
	if err := verifyJWTSignatureWithJWKS(hdr.Alg, hdr.Kid, signingInput, sigBytes, jwks); err != nil {
		// Retry once with a fresh JWKS in case the IdP rotated keys.
		jwks, refreshErr := c.getJWKS(ctx, jwksURI, true)
		if refreshErr != nil {
			return nil, err
		}
		if err2 := verifyJWTSignatureWithJWKS(hdr.Alg, hdr.Kid, signingInput, sigBytes, jwks); err2 != nil {
			return nil, err2
		}
	}

	plBytes, err := enc.DecodeString(parts[1])
	if err != nil {
		return nil, errors.New("invalid ID token payload")
	}
	var claims map[string]any
	if err := json.Unmarshal(plBytes, &claims); err != nil {
		return nil, errors.New("invalid ID token claims JSON")
	}

	// Validate issuer (normalize trailing slash).
	iss, _ := claims["iss"].(string)
	normIss := strings.TrimRight(strings.TrimSpace(iss), "/")
	normExp := strings.TrimRight(strings.TrimSpace(expectedIssuer), "/")
	normCfg := strings.TrimRight(strings.TrimSpace(c.cfg.IssuerURL), "/")
	if normIss == "" || (normIss != normExp && normIss != normCfg) {
		return nil, fmt.Errorf("ID token issuer mismatch: got %q", iss)
	}

	// Validate audience contains ClientID.
	if !claimMatchesAudience(claims["aud"], strings.TrimSpace(c.cfg.ClientID)) {
		return nil, errors.New("ID token audience does not match client_id")
	}

	// Validate expiration (30s leeway).
	expVal, ok := claimFloat64(claims["exp"])
	if !ok || now.Unix() > int64(expVal)+30 {
		return nil, errors.New("ID token is expired")
	}

	// Validate nonce when present.
	if expectedNonce != "" {
		gotNonce, _ := claims["nonce"].(string)
		if subtle.ConstantTimeCompare([]byte(gotNonce), []byte(expectedNonce)) != 1 {
			return nil, errors.New("ID token nonce mismatch")
		}
	}

	return claims, nil
}

func verifyJWTSignatureWithJWKS(alg, kid string, signingInput, sig []byte, jwks *oidcJWKS) error {
	if jwks == nil || len(jwks.Keys) == 0 {
		return errors.New("empty JWKS")
	}
	var candidates []oidcJWK
	for _, k := range jwks.Keys {
		if k.Use != "" && k.Use != "sig" {
			continue
		}
		if kid != "" && k.Kid != "" && k.Kid != kid {
			continue
		}
		candidates = append(candidates, k)
	}
	if len(candidates) == 0 {
		return fmt.Errorf("no matching JWK found for kid %q", kid)
	}
	var lastErr error
	for _, k := range candidates {
		if err := verifyJWTSignatureWithJWK(alg, signingInput, sig, k); err == nil {
			return nil
		} else {
			lastErr = err
		}
	}
	if lastErr != nil {
		return lastErr
	}
	return errors.New("ID token signature verification failed")
}

func verifyJWTSignatureWithJWK(alg string, signingInput, sig []byte, jwk oidcJWK) error {
	switch alg {
	case "RS256", "RS384", "RS512":
		if jwk.Kty != "RSA" {
			return fmt.Errorf("JWK kty %q incompatible with %s", jwk.Kty, alg)
		}
		pub, err := parseRSAPublicKey(jwk)
		if err != nil {
			return err
		}
		hFunc, cryptoHash := hashForAlg(alg)
		h := hFunc()
		h.Write(signingInput)
		return rsa.VerifyPKCS1v15(pub, cryptoHash, h.Sum(nil), sig)
	case "ES256", "ES384", "ES512":
		if jwk.Kty != "EC" {
			return fmt.Errorf("JWK kty %q incompatible with %s", jwk.Kty, alg)
		}
		pub, keyBytes, err := parseECPublicKey(jwk)
		if err != nil {
			return err
		}
		if len(sig) != 2*keyBytes {
			return errors.New("invalid ECDSA signature length")
		}
		hFunc, _ := hashForAlg(alg)
		h := hFunc()
		h.Write(signingInput)
		r := new(big.Int).SetBytes(sig[:keyBytes])
		s := new(big.Int).SetBytes(sig[keyBytes:])
		if !ecdsa.Verify(pub, h.Sum(nil), r, s) {
			return errors.New("invalid ECDSA signature")
		}
		return nil
	default:
		return fmt.Errorf("unsupported ID token signing algorithm %q", alg)
	}
}

func hashForAlg(alg string) (func() hash.Hash, crypto.Hash) {
	switch alg {
	case "RS384", "ES384":
		return sha512.New384, crypto.SHA384
	case "RS512", "ES512":
		return sha512.New, crypto.SHA512
	default:
		return sha256.New, crypto.SHA256
	}
}

func parseRSAPublicKey(jwk oidcJWK) (*rsa.PublicKey, error) {
	nb, err := base64.RawURLEncoding.DecodeString(jwk.N)
	if err != nil || len(nb) == 0 {
		return nil, errors.New("invalid RSA JWK modulus")
	}
	eb, err := base64.RawURLEncoding.DecodeString(jwk.E)
	if err != nil || len(eb) == 0 {
		return nil, errors.New("invalid RSA JWK exponent")
	}
	e := int(new(big.Int).SetBytes(eb).Int64())
	if e <= 0 {
		return nil, errors.New("invalid RSA JWK exponent value")
	}
	return &rsa.PublicKey{N: new(big.Int).SetBytes(nb), E: e}, nil
}

func parseECPublicKey(jwk oidcJWK) (*ecdsa.PublicKey, int, error) {
	var curve elliptic.Curve
	var keyBytes int
	switch jwk.Crv {
	case "P-256":
		curve, keyBytes = elliptic.P256(), 32
	case "P-384":
		curve, keyBytes = elliptic.P384(), 48
	case "P-521":
		curve, keyBytes = elliptic.P521(), 66
	default:
		return nil, 0, fmt.Errorf("unsupported EC curve %q", jwk.Crv)
	}
	xb, err := base64.RawURLEncoding.DecodeString(jwk.X)
	if err != nil {
		return nil, 0, errors.New("invalid EC JWK x")
	}
	yb, err := base64.RawURLEncoding.DecodeString(jwk.Y)
	if err != nil {
		return nil, 0, errors.New("invalid EC JWK y")
	}
	return &ecdsa.PublicKey{
		Curve: curve,
		X:     new(big.Int).SetBytes(xb),
		Y:     new(big.Int).SetBytes(yb),
	}, keyBytes, nil
}

func claimMatchesAudience(aud any, clientID string) bool {
	if clientID == "" {
		return false
	}
	switch v := aud.(type) {
	case string:
		return v == clientID
	case []any:
		for _, item := range v {
			if s, ok := item.(string); ok && s == clientID {
				return true
			}
		}
	}
	return false
}

func claimFloat64(v any) (float64, bool) {
	switch n := v.(type) {
	case float64:
		return n, true
	case int64:
		return float64(n), true
	case json.Number:
		f, err := n.Float64()
		return f, err == nil
	default:
		return 0, false
	}
}

func lookupNestedClaim(claims map[string]any, path string) (any, bool) {
	if claims == nil || strings.TrimSpace(path) == "" {
		return nil, false
	}
	if v, ok := claims[path]; ok {
		return v, true
	}
	parts := strings.Split(path, ".")
	var cur any = claims
	for _, p := range parts {
		m, ok := cur.(map[string]any)
		if !ok {
			return nil, false
		}
		cur, ok = m[p]
		if !ok {
			return nil, false
		}
	}
	return cur, true
}

func extractOIDCStringSlice(v any) []string {
	var out []string
	seen := map[string]struct{}{}
	add := func(s string) {
		s = strings.TrimSpace(s)
		if s == "" {
			return
		}
		// Normalize Keycloak full-path groups (e.g. "/octo" -> "octo") while keeping original too.
		trimmed := strings.TrimPrefix(s, "/")
		for _, cand := range []string{trimmed, s} {
			if cand == "" {
				continue
			}
			k := strings.ToLower(cand)
			if _, ok := seen[k]; ok {
				continue
			}
			seen[k] = struct{}{}
			out = append(out, cand)
		}
	}
	switch x := v.(type) {
	case []any:
		for _, item := range x {
			if s, ok := item.(string); ok {
				add(s)
			}
		}
	case []string:
		for _, s := range x {
			add(s)
		}
	case string:
		for _, s := range SplitCSV(x) {
			add(s)
		}
	}
	return out
}

func extractOIDCUserAndGroups(claims map[string]any, cfg OIDCConfig) (username string, identifiers []string, groups []string) {
	userClaim := strings.TrimSpace(cfg.UsernameClaim)
	if userClaim == "" {
		userClaim = "preferred_username"
	}
	addIdent := func(v string) {
		v = strings.TrimSpace(v)
		if v == "" {
			return
		}
		for _, existing := range identifiers {
			if strings.EqualFold(existing, v) {
				return
			}
		}
		identifiers = append(identifiers, v)
	}
	for _, key := range []string{userClaim, "preferred_username", "email", "sub"} {
		if raw, ok := lookupNestedClaim(claims, key); ok {
			if s, ok := raw.(string); ok && strings.TrimSpace(s) != "" {
				if username == "" {
					username = strings.TrimSpace(s)
				}
				addIdent(s)
			}
		}
	}

	groupsClaim := strings.TrimSpace(cfg.GroupsClaim)
	if groupsClaim == "" {
		groupsClaim = "groups"
	}
	if raw, ok := lookupNestedClaim(claims, groupsClaim); ok {
		groups = extractOIDCStringSlice(raw)
	}
	return username, identifiers, groups
}

// resolveRoleForOIDCUser resolves the highest-privilege KubeOcto role for an OIDC user.
// Priority: admin > operator > viewer.
func resolveRoleForOIDCUser(userIdentifiers, userGroups []string, cfg OIDCConfig) (string, bool) {
	if matchesAnyString(userIdentifiers, cfg.AdminUsers) || matchesAnyGroup(userGroups, cfg.AdminGroups) {
		return "admin", true
	}
	if matchesAnyString(userIdentifiers, cfg.OperatorUsers) || matchesAnyGroup(userGroups, cfg.OperatorGroups) {
		return "operator", true
	}
	if matchesAnyString(userIdentifiers, cfg.ViewerUsers) {
		return "viewer", true
	}
	for _, vg := range cfg.ViewerGroups {
		if strings.TrimSpace(vg) == "*" {
			return "viewer", true
		}
	}
	if matchesAnyGroup(userGroups, cfg.ViewerGroups) {
		return "viewer", true
	}
	return "", false
}

func randomURLSafeString(nBytes int) string {
	b := make([]byte, nBytes)
	_, _ = rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}

func pkceS256Challenge(verifier string) string {
	sum := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

func hmacSHA256(msg string, secret []byte) []byte {
	mac := hmac.New(sha256.New, secret)
	mac.Write([]byte(msg))
	return mac.Sum(nil)
}

func signOIDCState(claims oidcStateClaims, secret []byte) (string, error) {
	plBytes, err := json.Marshal(claims)
	if err != nil {
		return "", err
	}
	enc := base64.RawURLEncoding
	pl := enc.EncodeToString(plBytes)
	mac := hmacSHA256(pl, secret)
	return pl + "." + enc.EncodeToString(mac), nil
}

func verifyOIDCState(raw string, secret []byte, now time.Time) (*oidcStateClaims, error) {
	parts := strings.Split(raw, ".")
	if len(parts) != 2 {
		return nil, errors.New("malformed OIDC state cookie")
	}
	enc := base64.RawURLEncoding
	gotSig, err := enc.DecodeString(parts[1])
	if err != nil {
		return nil, errors.New("invalid OIDC state signature")
	}
	expSig := hmacSHA256(parts[0], secret)
	if subtle.ConstantTimeCompare(gotSig, expSig) != 1 {
		return nil, errors.New("invalid OIDC state signature")
	}
	plBytes, err := enc.DecodeString(parts[0])
	if err != nil {
		return nil, errors.New("invalid OIDC state payload")
	}
	var st oidcStateClaims
	if err := json.Unmarshal(plBytes, &st); err != nil {
		return nil, errors.New("invalid OIDC state JSON")
	}
	if st.Exp == 0 || now.Unix() > st.Exp {
		return nil, errors.New("OIDC login state expired")
	}
	return &st, nil
}

func requestOrigin(r *http.Request) string {
	scheme := "http"
	if r.TLS != nil || strings.EqualFold(strings.TrimSpace(r.Header.Get("X-Forwarded-Proto")), "https") {
		scheme = "https"
	}
	host := strings.TrimSpace(r.Header.Get("X-Forwarded-Host"))
	if host == "" {
		host = r.Host
	}
	if idx := strings.Index(host, ","); idx > 0 {
		host = strings.TrimSpace(host[:idx])
	}
	return scheme + "://" + host
}

func (s *Server) oidcRedirectURI(r *http.Request) string {
	if ru := strings.TrimSpace(s.Auth.OIDC.RedirectURL); ru != "" {
		return ru
	}
	return requestOrigin(r) + "/api/v1/auth/oidc/callback"
}

func (s *Server) handleOIDCLogin(w http.ResponseWriter, r *http.Request) {
	if s.normalizedAuthMode() != "oidc" {
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"error": "OIDC login is only enabled when auth mode is oidc",
			"mode":  s.normalizedAuthMode(),
		})
		return
	}
	oc := s.oidcClient()
	disc, err := oc.getDiscovery(r.Context())
	if err != nil {
		http.Redirect(w, r, "/?auth_error="+url.QueryEscape("OIDC provider unavailable: "+err.Error()), http.StatusFound)
		return
	}

	state := randomURLSafeString(24)
	nonce := randomURLSafeString(24)
	verifier := randomURLSafeString(32)
	redirectURI := s.oidcRedirectURI(r)

	stCookie, err := signOIDCState(oidcStateClaims{
		State:        state,
		Nonce:        nonce,
		CodeVerifier: verifier,
		RedirectURI:  redirectURI,
		Exp:          time.Now().Add(5 * time.Minute).Unix(),
	}, s.jwtSigningKey())
	if err != nil {
		http.Redirect(w, r, "/?auth_error="+url.QueryEscape("failed to initiate OIDC login"), http.StatusFound)
		return
	}

	isHTTPS := r.TLS != nil || strings.EqualFold(strings.TrimSpace(r.Header.Get("X-Forwarded-Proto")), "https")
	http.SetCookie(w, &http.Cookie{
		Name:     oidcStateCookieName,
		Value:    stCookie,
		Path:     "/",
		MaxAge:   300,
		HttpOnly: true,
		Secure:   isHTTPS,
		SameSite: http.SameSiteLaxMode,
	})

	scopes := s.Auth.OIDC.Scopes
	if len(scopes) == 0 {
		scopes = []string{"openid", "profile", "email"}
	}
	authURL, err := url.Parse(disc.AuthorizationEndpoint)
	if err != nil {
		http.Redirect(w, r, "/?auth_error="+url.QueryEscape("invalid OIDC authorization endpoint"), http.StatusFound)
		return
	}
	q := authURL.Query()
	q.Set("response_type", "code")
	q.Set("client_id", strings.TrimSpace(s.Auth.OIDC.ClientID))
	q.Set("redirect_uri", redirectURI)
	q.Set("scope", strings.Join(scopes, " "))
	q.Set("state", state)
	q.Set("nonce", nonce)
	q.Set("code_challenge", pkceS256Challenge(verifier))
	q.Set("code_challenge_method", "S256")
	authURL.RawQuery = q.Encode()

	http.Redirect(w, r, authURL.String(), http.StatusFound)
}

func (s *Server) handleOIDCCallback(w http.ResponseWriter, r *http.Request) {
	if s.normalizedAuthMode() != "oidc" {
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"error": "OIDC callback is only enabled when auth mode is oidc",
			"mode":  s.normalizedAuthMode(),
		})
		return
	}

	isHTTPS := r.TLS != nil || strings.EqualFold(strings.TrimSpace(r.Header.Get("X-Forwarded-Proto")), "https")
	clearStateCookie := func() {
		http.SetCookie(w, &http.Cookie{
			Name:     oidcStateCookieName,
			Value:    "",
			Path:     "/",
			Expires:  time.Unix(0, 0),
			MaxAge:   -1,
			HttpOnly: true,
			Secure:   isHTTPS,
			SameSite: http.SameSiteLaxMode,
		})
	}
	clearStateCookie()

	if idpErr := strings.TrimSpace(r.URL.Query().Get("error")); idpErr != "" {
		desc := strings.TrimSpace(r.URL.Query().Get("error_description"))
		msg := idpErr
		if desc != "" {
			msg += ": " + desc
		}
		http.Redirect(w, r, "/?auth_error="+url.QueryEscape(msg), http.StatusFound)
		return
	}

	stRaw, err := r.Cookie(oidcStateCookieName)
	if err != nil || strings.TrimSpace(stRaw.Value) == "" {
		http.Redirect(w, r, "/?auth_error="+url.QueryEscape("missing OIDC login state; please try signing in again"), http.StatusFound)
		return
	}
	st, err := verifyOIDCState(stRaw.Value, s.jwtSigningKey(), time.Now())
	if err != nil {
		http.Redirect(w, r, "/?auth_error="+url.QueryEscape(err.Error()), http.StatusFound)
		return
	}

	gotState := strings.TrimSpace(r.URL.Query().Get("state"))
	if subtle.ConstantTimeCompare([]byte(gotState), []byte(st.State)) != 1 {
		http.Redirect(w, r, "/?auth_error="+url.QueryEscape("OIDC state mismatch"), http.StatusFound)
		return
	}
	code := strings.TrimSpace(r.URL.Query().Get("code"))
	if code == "" {
		http.Redirect(w, r, "/?auth_error="+url.QueryEscape("missing authorization code"), http.StatusFound)
		return
	}

	oc := s.oidcClient()
	disc, err := oc.getDiscovery(r.Context())
	if err != nil {
		http.Redirect(w, r, "/?auth_error="+url.QueryEscape("OIDC discovery failed: "+err.Error()), http.StatusFound)
		return
	}
	tokResp, err := oc.exchangeCode(r.Context(), disc.TokenEndpoint, code, st.RedirectURI, st.CodeVerifier)
	if err != nil {
		http.Redirect(w, r, "/?auth_error="+url.QueryEscape(err.Error()), http.StatusFound)
		return
	}
	claims, err := oc.verifyIDToken(r.Context(), tokResp.IDToken, disc.Issuer, st.Nonce, disc.JWKSURI, time.Now())
	if err != nil {
		http.Redirect(w, r, "/?auth_error="+url.QueryEscape("ID token verification failed: "+err.Error()), http.StatusFound)
		return
	}

	username, identifiers, groups := extractOIDCUserAndGroups(claims, s.Auth.OIDC)
	// If groups or username are absent from the ID token, try UserInfo endpoint as fallback.
	if (len(groups) == 0 || username == "") && disc.UserInfoEndpoint != "" && tokResp.AccessToken != "" {
		if uiClaims, uiErr := oc.fetchUserInfo(r.Context(), disc.UserInfoEndpoint, tokResp.AccessToken); uiErr == nil && uiClaims != nil {
			for k, v := range uiClaims {
				if _, exists := claims[k]; !exists {
					claims[k] = v
				}
			}
			username, identifiers, groups = extractOIDCUserAndGroups(claims, s.Auth.OIDC)
		}
	}
	if username == "" {
		http.Redirect(w, r, "/?auth_error="+url.QueryEscape("OIDC token missing username claim"), http.StatusFound)
		return
	}

	role, ok := resolveRoleForOIDCUser(identifiers, groups, s.Auth.OIDC)
	if !ok {
		http.Redirect(w, r, "/?auth_error="+url.QueryEscape("account is not in an authorized KubeOcto group"), http.StatusFound)
		return
	}

	now := time.Now()
	exp := now.Add(s.sessionTTL())
	sessionToken, err := signHS256JWT(jwtClaims{
		Sub:    username,
		Role:   role,
		Groups: groups,
		Iat:    now.Unix(),
		Exp:    exp.Unix(),
	}, s.jwtSigningKey())
	if err != nil {
		http.Redirect(w, r, "/?auth_error="+url.QueryEscape("failed to issue session token"), http.StatusFound)
		return
	}

	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookieName,
		Value:    sessionToken,
		Path:     "/",
		Expires:  exp,
		MaxAge:   int(s.sessionTTL().Seconds()),
		HttpOnly: true,
		Secure:   isHTTPS,
		SameSite: http.SameSiteLaxMode,
	})
	http.Redirect(w, r, "/", http.StatusFound)
}
