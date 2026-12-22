package ui

import (
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type mockOIDCIdP struct {
	issuer           string
	mux              *http.ServeMux
	privKey          *rsa.PrivateKey
	kid              string
	nextClaims       map[string]any
	userInfoClaims   map[string]any
	lastCodeVerifier string
	lastClientSecret string
}

func newMockOIDCIdP(t *testing.T) *mockOIDCIdP {
	t.Helper()
	priv, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("generate RSA key: %v", err)
	}
	idp := &mockOIDCIdP{
		issuer:  "https://idp.selab.vastdata.com/realms/selab",
		privKey: priv,
		kid:     "test-rsa-key-1",
		mux:     http.NewServeMux(),
	}
	idp.mux.HandleFunc("GET /realms/selab/.well-known/openid-configuration", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{
			"issuer":                 idp.issuer,
			"authorization_endpoint": idp.issuer + "/protocol/openid-connect/auth",
			"token_endpoint":         idp.issuer + "/protocol/openid-connect/token",
			"userinfo_endpoint":      idp.issuer + "/protocol/openid-connect/userinfo",
			"jwks_uri":               idp.issuer + "/protocol/openid-connect/certs",
			"end_session_endpoint":   idp.issuer + "/protocol/openid-connect/logout",
		})
	})
	idp.mux.HandleFunc("GET /realms/selab/protocol/openid-connect/certs", func(w http.ResponseWriter, r *http.Request) {
		pub := &idp.privKey.PublicKey
		writeJSON(w, http.StatusOK, oidcJWKS{
			Keys: []oidcJWK{{
				Kty: "RSA",
				Kid: idp.kid,
				Use: "sig",
				Alg: "RS256",
				N:   base64.RawURLEncoding.EncodeToString(pub.N.Bytes()),
				E:   base64.RawURLEncoding.EncodeToString(big.NewInt(int64(pub.E)).Bytes()),
			}},
		})
	})
	idp.mux.HandleFunc("POST /realms/selab/protocol/openid-connect/token", func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			http.Error(w, "bad form", http.StatusBadRequest)
			return
		}
		idp.lastCodeVerifier = r.FormValue("code_verifier")
		idp.lastClientSecret = r.FormValue("client_secret")
		idTok := idp.signRS256(t, idp.nextClaims)
		writeJSON(w, http.StatusOK, map[string]any{
			"access_token": "mock-access-token",
			"id_token":     idTok,
			"token_type":   "Bearer",
		})
	})
	idp.mux.HandleFunc("GET /realms/selab/protocol/openid-connect/userinfo", func(w http.ResponseWriter, r *http.Request) {
		if idp.userInfoClaims == nil {
			writeJSON(w, http.StatusOK, map[string]any{})
			return
		}
		writeJSON(w, http.StatusOK, idp.userInfoClaims)
	})
	return idp
}

func (m *mockOIDCIdP) transport() http.RoundTripper {
	return roundTripFunc(func(r *http.Request) (*http.Response, error) {
		rec := httptest.NewRecorder()
		m.mux.ServeHTTP(rec, r)
		return rec.Result(), nil
	})
}

func (m *mockOIDCIdP) signRS256(t *testing.T, claims map[string]any) string {
	t.Helper()
	enc := base64.RawURLEncoding
	hdr, _ := json.Marshal(map[string]string{"alg": "RS256", "typ": "JWT", "kid": m.kid})
	pl, _ := json.Marshal(claims)
	input := enc.EncodeToString(hdr) + "." + enc.EncodeToString(pl)
	sum := sha256.Sum256([]byte(input))
	sig, err := rsa.SignPKCS1v15(rand.Reader, m.privKey, crypto.SHA256, sum[:])
	if err != nil {
		t.Fatalf("sign RS256: %v", err)
	}
	return input + "." + enc.EncodeToString(sig)
}

func runOIDCLoginFlow(t *testing.T, h http.Handler, idp *mockOIDCIdP, claims map[string]any) (*httptest.ResponseRecorder, []*http.Cookie) {
	t.Helper()
	loginReq := httptest.NewRequest(http.MethodGet, "https://kubeocto.selab.vastdata.com/api/v1/auth/oidc/login", nil)
	loginRec := httptest.NewRecorder()
	h.ServeHTTP(loginRec, loginReq)
	if loginRec.Code != http.StatusFound {
		t.Fatalf("login redirect = %d, want 302", loginRec.Code)
	}
	loc, err := url.Parse(loginRec.Header().Get("Location"))
	if err != nil {
		t.Fatalf("parse login redirect: %v", err)
	}
	state := loc.Query().Get("state")
	nonce := loc.Query().Get("nonce")
	challenge := loc.Query().Get("code_challenge")
	if state == "" || nonce == "" || challenge == "" || loc.Query().Get("code_challenge_method") != "S256" {
		t.Fatalf("missing PKCE/state/nonce params in %s", loc.String())
	}

	fullClaims := map[string]any{
		"iss":   idp.issuer,
		"aud":   "kubeocto",
		"exp":   time.Now().Add(5 * time.Minute).Unix(),
		"nonce": nonce,
	}
	for k, v := range claims {
		fullClaims[k] = v
	}
	idp.nextClaims = fullClaims

	cbReq := httptest.NewRequest(http.MethodGet, "https://kubeocto.selab.vastdata.com/api/v1/auth/oidc/callback?code=authcode123&state="+url.QueryEscape(state), nil)
	for _, c := range loginRec.Result().Cookies() {
		cbReq.AddCookie(c)
	}
	cbRec := httptest.NewRecorder()
	h.ServeHTTP(cbRec, cbReq)

	if idp.lastCodeVerifier != "" && pkceS256Challenge(idp.lastCodeVerifier) != challenge {
		t.Fatalf("PKCE verifier does not match code_challenge")
	}
	return cbRec, cbRec.Result().Cookies()
}

func TestOIDCAuthKeycloakGroupMapping(t *testing.T) {
	idp := newMockOIDCIdP(t)
	srv := &Server{
		Auth: AuthConfig{
			Mode:       "oidc",
			JWTSecret:  "test-oidc-jwt-secret",
			SessionTTL: time.Hour,
			AdminToken: "svc-admin-tok",
			OIDC: OIDCConfig{
				IssuerURL:    idp.issuer,
				ClientID:     "kubeocto",
				ClientSecret: "kc-secret-123",
				DisplayName:  "Keycloak",
				AdminGroups:  []string{"octo"},
				ViewerGroups: []string{"selab"},
			},
		},
	}
	// Route OIDC client HTTP calls directly to the in-process mock IdP.
	srv.oidcClient().httpClient = &http.Client{Transport: idp.transport()}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/auth/me", srv.handleAuthMe)
	mux.HandleFunc("POST /api/v1/auth/logout", srv.handleAuthLogout)
	mux.HandleFunc("GET /api/v1/auth/oidc/login", srv.handleOIDCLogin)
	mux.HandleFunc("GET /api/v1/auth/oidc/callback", srv.handleOIDCCallback)
	mux.HandleFunc("GET /api/v1/models", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusOK) })
	mux.HandleFunc("POST /api/v1/models", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusOK) })
	h := srv.authMiddleware(mux)

	// Unauthenticated /api/v1/auth/me exposes mode=oidc and providerName=Keycloak
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/auth/me", nil))
	var me authIdentity
	if err := json.Unmarshal(rec.Body.Bytes(), &me); err != nil {
		t.Fatalf("decode /auth/me: %v", err)
	}
	if me.Mode != "oidc" || me.Authenticated || me.ProviderName != "Keycloak" {
		t.Fatalf("unexpected unauth /auth/me: %+v", me)
	}

	// 1. octo group (including Keycloak leading-slash normalization) -> admin
	cbRec, cookies := runOIDCLoginFlow(t, h, idp, map[string]any{
		"sub":                "u-1",
		"preferred_username": "mickey.shaul",
		"email":              "mickey.shaul@vastdata.com",
		"groups":             []string{"/octo", "selab"},
	})
	if cbRec.Code != http.StatusFound || cbRec.Header().Get("Location") != "/" {
		t.Fatalf("admin callback = %d loc=%q, want 302 /", cbRec.Code, cbRec.Header().Get("Location"))
	}
	if idp.lastClientSecret != "kc-secret-123" {
		t.Fatalf("client_secret = %q, want kc-secret-123", idp.lastClientSecret)
	}

	var adminCookie *http.Cookie
	for _, c := range cookies {
		if c.Name == sessionCookieName && c.Value != "" {
			adminCookie = c
		}
	}
	if adminCookie == nil {
		t.Fatalf("expected session cookie for admin")
	}
	meReq := httptest.NewRequest(http.MethodGet, "/api/v1/auth/me", nil)
	meReq.AddCookie(adminCookie)
	meRec := httptest.NewRecorder()
	h.ServeHTTP(meRec, meReq)
	var adminMe authIdentity
	_ = json.Unmarshal(meRec.Body.Bytes(), &adminMe)
	if !adminMe.Authenticated || adminMe.Role != "admin" || adminMe.User != "mickey.shaul" {
		t.Fatalf("unexpected admin identity: %+v", adminMe)
	}
	adminPost := httptest.NewRequest(http.MethodPost, "/api/v1/models", strings.NewReader(`{}`))
	adminPost.AddCookie(adminCookie)
	recAdminPost := httptest.NewRecorder()
	h.ServeHTTP(recAdminPost, adminPost)
	if recAdminPost.Code != http.StatusOK {
		t.Fatalf("admin POST /api/v1/models = %d, want 200", recAdminPost.Code)
	}

	// 2. selab group -> viewer (GET allowed, POST /api/v1/models forbidden)
	cbRec2, cookies2 := runOIDCLoginFlow(t, h, idp, map[string]any{
		"sub":                "u-2",
		"preferred_username": "lab.viewer",
		"groups":             []string{"selab"},
	})
	if cbRec2.Code != http.StatusFound || cbRec2.Header().Get("Location") != "/" {
		t.Fatalf("viewer callback = %d loc=%q, want 302 /", cbRec2.Code, cbRec2.Header().Get("Location"))
	}
	var viewerCookie *http.Cookie
	for _, c := range cookies2 {
		if c.Name == sessionCookieName && c.Value != "" {
			viewerCookie = c
		}
	}
	if viewerCookie == nil {
		t.Fatalf("expected session cookie for viewer")
	}
	getModels := httptest.NewRequest(http.MethodGet, "/api/v1/models", nil)
	getModels.AddCookie(viewerCookie)
	recGet := httptest.NewRecorder()
	h.ServeHTTP(recGet, getModels)
	if recGet.Code != http.StatusOK {
		t.Fatalf("viewer GET /api/v1/models = %d, want 200", recGet.Code)
	}
	postModel := httptest.NewRequest(http.MethodPost, "/api/v1/models", strings.NewReader(`{}`))
	postModel.AddCookie(viewerCookie)
	recPost := httptest.NewRecorder()
	h.ServeHTTP(recPost, postModel)
	if recPost.Code != http.StatusForbidden {
		t.Fatalf("viewer POST /api/v1/models = %d, want 403", recPost.Code)
	}

	// 3. Unauthorized group -> redirected with auth_error and no session cookie
	cbRec3, cookies3 := runOIDCLoginFlow(t, h, idp, map[string]any{
		"sub":                "u-3",
		"preferred_username": "outsider",
		"groups":             []string{"other-team"},
	})
	if cbRec3.Code != http.StatusFound || !strings.Contains(cbRec3.Header().Get("Location"), "auth_error=") {
		t.Fatalf("unauthorized callback = %d loc=%q, want auth_error redirect", cbRec3.Code, cbRec3.Header().Get("Location"))
	}
	for _, c := range cookies3 {
		if c.Name == sessionCookieName && c.Value != "" {
			t.Fatalf("unauthorized user must not receive session cookie")
		}
	}

	// 4. UserInfo fallback when groups are absent from ID token
	idp.userInfoClaims = map[string]any{"groups": []string{"octo"}}
	cbRec4, _ := runOIDCLoginFlow(t, h, idp, map[string]any{
		"sub":                "u-4",
		"preferred_username": "userinfo.admin",
	})
	if cbRec4.Code != http.StatusFound || cbRec4.Header().Get("Location") != "/" {
		t.Fatalf("userinfo fallback callback = %d loc=%q, want 302 /", cbRec4.Code, cbRec4.Header().Get("Location"))
	}
	idp.userInfoClaims = nil

	// 5. Static service token still works in oidc mode for automation/MCP
	svcReq := httptest.NewRequest(http.MethodGet, "/api/v1/auth/me", nil)
	svcReq.Header.Set("Authorization", "Bearer svc-admin-tok")
	svcRec := httptest.NewRecorder()
	h.ServeHTTP(svcRec, svcReq)
	var svcMe authIdentity
	_ = json.Unmarshal(svcRec.Body.Bytes(), &svcMe)
	if !svcMe.Authenticated || svcMe.Role != "admin" {
		t.Fatalf("static token in oidc mode failed: %+v", svcMe)
	}

	// 6. Logout returns endSessionURL
	logoutReq := httptest.NewRequest(http.MethodPost, "https://kubeocto.selab.vastdata.com/api/v1/auth/logout", nil)
	logoutRec := httptest.NewRecorder()
	h.ServeHTTP(logoutRec, logoutReq)
	var logoutResp map[string]any
	_ = json.Unmarshal(logoutRec.Body.Bytes(), &logoutResp)
	endURL, _ := logoutResp["endSessionURL"].(string)
	if !strings.HasPrefix(endURL, idp.issuer+"/protocol/openid-connect/logout") {
		t.Fatalf("unexpected endSessionURL: %q", endURL)
	}
}
