package ui

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

type mockLDAPAuth struct {
	users map[string]struct {
		password string
		groups   []string
	}
	adminGroups    []string
	operatorGroups []string
	viewerGroups   []string
}

func (m *mockLDAPAuth) Authenticate(_ context.Context, username, password string) (*LDAPUser, error) {
	u, ok := m.users[username]
	if !ok || u.password != password {
		return nil, ErrInvalidCredentials
	}
	role, ok := resolveRoleFromGroups(u.groups, m.adminGroups, m.operatorGroups, m.viewerGroups)
	if !ok {
		return nil, ErrUnauthorizedGroup
	}
	return &LDAPUser{Username: username, Groups: u.groups, Role: role}, nil
}

func TestRequiredRoleForRequest(t *testing.T) {
	cases := []struct {
		method string
		path   string
		want   string
	}{
		// Viewer
		{"GET", "/api/v1/models", "viewer"},
		{"GET", "/api/v1/servers", "viewer"},
		{"GET", "/api/v1/benchmarks", "viewer"},
		{"GET", "/api/v1/support-bundle", "viewer"},
		{"POST", "/api/v1/analytics/query", "viewer"},
		{"POST", "/api/v1/placement/recommend", "viewer"},
		{"POST", "/api/v1/models/preflight", "viewer"},
		{"POST", "/api/v1/models/preview-yaml", "viewer"},
		{"POST", "/api/v1/models/parse-yaml", "viewer"},
		{"POST", "/api/v1/models/default/qwen/chat", "viewer"},
		{"POST", "/api/v1/models/default/qwen/smoke", "viewer"},

		// Operator
		{"GET", "/api/v1/secrets", "operator"},
		{"POST", "/api/v1/models", "operator"},
		{"PATCH", "/api/v1/models/default/qwen", "operator"},
		{"DELETE", "/api/v1/models/default/qwen", "operator"},
		{"POST", "/api/v1/models/default/qwen/revisions/1/revert", "operator"},
		{"POST", "/api/v1/benchmarks", "operator"},
		{"DELETE", "/api/v1/benchmarks/default/b1", "operator"},
		{"POST", "/api/v1/optimizations", "operator"},
		{"POST", "/api/v1/optimizations/default/opt1/apply", "operator"},
		{"DELETE", "/api/v1/optimizations/default/opt1", "operator"},
		{"POST", "/api/v1/jobs/default/j1/stop", "operator"},
		{"POST", "/api/v1/jobs/default/j1/retry", "operator"},
		{"DELETE", "/api/v1/jobs/default/j1", "operator"},
		{"POST", "/api/v1/caches/default/c1/warm", "operator"},
		{"POST", "/api/v1/caches/default/c1/scan", "operator"},

		// Admin
		{"POST", "/api/v1/servers", "admin"},
		{"PATCH", "/api/v1/servers/default/s1", "admin"},
		{"DELETE", "/api/v1/servers/default/s1", "admin"},
		{"POST", "/api/v1/caches", "admin"},
		{"PATCH", "/api/v1/caches/default/c1", "admin"},
		{"POST", "/api/v1/caches/default/c1/prune", "admin"},
		{"DELETE", "/api/v1/caches/default/c1", "admin"},
		{"POST", "/api/v1/endpoints", "admin"},
		{"DELETE", "/api/v1/endpoints/default/e1", "admin"},
	}

	for _, tc := range cases {
		req := httptest.NewRequest(tc.method, tc.path, nil)
		got := requiredRoleForRequest(req)
		if got != tc.want {
			t.Errorf("%s %s: requiredRole = %q, want %q", tc.method, tc.path, got, tc.want)
		}
	}
}

func TestHS256JWT(t *testing.T) {
	secret := []byte("super-secret-signing-key")
	now := time.Now().Truncate(time.Second)
	tok, err := signHS256JWT(jwtClaims{
		Sub:    "alice",
		Role:   "operator",
		Groups: []string{"ml-ops"},
		Iat:    now.Unix(),
		Exp:    now.Add(time.Hour).Unix(),
	}, secret)
	if err != nil {
		t.Fatalf("signHS256JWT: %v", err)
	}

	claims, err := verifyHS256JWT(tok, secret, now.Add(5*time.Minute))
	if err != nil {
		t.Fatalf("verifyHS256JWT: %v", err)
	}
	if claims.Sub != "alice" || claims.Role != "operator" {
		t.Fatalf("unexpected claims: %+v", claims)
	}

	if _, err := verifyHS256JWT(tok, []byte("wrong-secret"), now); err == nil {
		t.Fatal("expected wrong secret to fail verification")
	}
	if _, err := verifyHS256JWT(tok, secret, now.Add(2*time.Hour)); err == nil {
		t.Fatal("expected expired JWT to fail verification")
	}
}

func TestResolveRoleFromGroups(t *testing.T) {
	role, ok := resolveRoleFromGroups(
		[]string{"CN=platform-admins,OU=Groups,DC=example,DC=com"},
		[]string{"platform-admins"},
		[]string{"ml-ops"},
		[]string{"*"},
	)
	if !ok || role != "admin" {
		t.Fatalf("expected admin, got %q (%v)", role, ok)
	}

	role, ok = resolveRoleFromGroups(
		[]string{"ml-ops"},
		[]string{"platform-admins"},
		[]string{"ml-ops"},
		[]string{"*"},
	)
	if !ok || role != "operator" {
		t.Fatalf("expected operator, got %q (%v)", role, ok)
	}

	role, ok = resolveRoleFromGroups(
		[]string{"random-team"},
		[]string{"platform-admins"},
		[]string{"ml-ops"},
		[]string{"*"},
	)
	if !ok || role != "viewer" {
		t.Fatalf("expected viewer via wildcard, got %q (%v)", role, ok)
	}

	if role, ok := resolveRoleFromGroups([]string{"random-team"}, []string{"platform-admins"}, []string{"ml-ops"}, nil); ok {
		t.Fatalf("expected deny when no group matches, got %q", role)
	}

	// Per-user admin override takes precedence over operator group
	role, ok = resolveRoleForLDAPUser(
		[]string{"alice", "alice@example.com"},
		[]string{"ml-ops"},
		LDAPConfig{
			AdminUsers:     []string{"alice@example.com"},
			OperatorGroups: []string{"ml-ops"},
		},
	)
	if !ok || role != "admin" {
		t.Fatalf("expected admin via AdminUsers override, got %q (%v)", role, ok)
	}
}

func TestLDAPLoginAnd3TierRBACMiddleware(t *testing.T) {
	srv := &Server{
		Auth: AuthConfig{
			Mode:       "ldap",
			JWTSecret:  "unit-test-secret",
			SessionTTL: time.Hour,
		},
		LDAPAuth: &mockLDAPAuth{
			users: map[string]struct {
				password string
				groups   []string
			}{
				"alice": {password: "pass-a", groups: []string{"admins"}},
				"bob":   {password: "pass-b", groups: []string{"ml-ops"}},
				"carol": {password: "pass-c", groups: []string{"guests"}},
				"dave":  {password: "pass-d", groups: []string{"other"}},
			},
			adminGroups:    []string{"admins"},
			operatorGroups: []string{"ml-ops"},
			viewerGroups:   []string{"guests"},
		},
	}

	okHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	wrapped := srv.authMiddleware(okHandler)

	// Unauthenticated API call -> 401
	rec := httptest.NewRecorder()
	wrapped.ServeHTTP(rec, httptest.NewRequest("GET", "/api/v1/models", nil))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated GET /api/v1/models = %d, want 401", rec.Code)
	}

	login := func(user, pass string) (int, *http.Cookie, string) {
		body, _ := json.Marshal(loginRequest{Username: user, Password: pass})
		r := httptest.NewRequest("POST", "/api/v1/auth/login", bytes.NewReader(body))
		w := httptest.NewRecorder()
		srv.handleAuthLogin(w, r)
		var resp map[string]any
		_ = json.Unmarshal(w.Body.Bytes(), &resp)
		var ck *http.Cookie
		for _, c := range w.Result().Cookies() {
			if c.Name == sessionCookieName {
				ck = c
			}
		}
		tok, _ := resp["token"].(string)
		return w.Code, ck, tok
	}

	// Bad password -> 401
	if code, _, _ := login("alice", "wrong"); code != http.StatusUnauthorized {
		t.Fatalf("bad password = %d, want 401", code)
	}
	// Unauthorized group -> 403
	if code, _, _ := login("dave", "pass-d"); code != http.StatusForbidden {
		t.Fatalf("unauthorized group = %d, want 403", code)
	}

	// Viewer (carol): allowed on chat, smoke, analytics; denied on model deploy and server create
	code, carolCookie, _ := login("carol", "pass-c")
	if code != http.StatusOK || carolCookie == nil {
		t.Fatalf("carol login failed: code=%d cookie=%v", code, carolCookie)
	}
	for _, tc := range []struct {
		method string
		path   string
		want   int
	}{
		{"POST", "/api/v1/models/default/m1/chat", http.StatusOK},
		{"POST", "/api/v1/models/default/m1/smoke", http.StatusOK},
		{"POST", "/api/v1/analytics/query", http.StatusOK},
		{"POST", "/api/v1/models", http.StatusForbidden},
		{"GET", "/api/v1/secrets", http.StatusForbidden},
		{"POST", "/api/v1/servers", http.StatusForbidden},
	} {
		req := httptest.NewRequest(tc.method, tc.path, nil)
		req.AddCookie(carolCookie)
		rec := httptest.NewRecorder()
		wrapped.ServeHTTP(rec, req)
		if rec.Code != tc.want {
			t.Errorf("viewer %s %s = %d, want %d", tc.method, tc.path, rec.Code, tc.want)
		}
	}

	// Operator (bob): allowed on models, benchmarks, cache warm, secrets; denied on servers & cache prune & endpoints
	code, _, bobToken := login("bob", "pass-b")
	if code != http.StatusOK || bobToken == "" {
		t.Fatalf("bob login failed: code=%d", code)
	}
	for _, tc := range []struct {
		method string
		path   string
		want   int
	}{
		{"POST", "/api/v1/models", http.StatusOK},
		{"POST", "/api/v1/benchmarks", http.StatusOK},
		{"POST", "/api/v1/caches/default/c1/warm", http.StatusOK},
		{"GET", "/api/v1/secrets", http.StatusOK},
		{"POST", "/api/v1/servers", http.StatusForbidden},
		{"POST", "/api/v1/caches/default/c1/prune", http.StatusForbidden},
		{"POST", "/api/v1/endpoints", http.StatusForbidden},
	} {
		req := httptest.NewRequest(tc.method, tc.path, nil)
		req.Header.Set("Authorization", "Bearer "+bobToken)
		rec := httptest.NewRecorder()
		wrapped.ServeHTTP(rec, req)
		if rec.Code != tc.want {
			t.Errorf("operator %s %s = %d, want %d", tc.method, tc.path, rec.Code, tc.want)
		}
	}

	// Admin (alice): allowed on servers, endpoints, cache prune
	code, aliceCookie, _ := login("alice", "pass-a")
	if code != http.StatusOK || aliceCookie == nil {
		t.Fatalf("alice login failed: code=%d", code)
	}
	req := httptest.NewRequest("POST", "/api/v1/servers", nil)
	req.AddCookie(aliceCookie)
	rec = httptest.NewRecorder()
	wrapped.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Errorf("admin POST /api/v1/servers = %d, want 200", rec.Code)
	}

	// Logout clears cookie
	logoutRec := httptest.NewRecorder()
	srv.handleAuthLogout(logoutRec, httptest.NewRequest("POST", "/api/v1/auth/logout", nil))
	if logoutRec.Code != http.StatusOK {
		t.Fatalf("logout = %d, want 200", logoutRec.Code)
	}
	cleared := false
	for _, c := range logoutRec.Result().Cookies() {
		if c.Name == sessionCookieName && c.MaxAge < 0 {
			cleared = true
		}
	}
	if !cleared {
		t.Fatal("expected logout to expire session cookie")
	}
}
