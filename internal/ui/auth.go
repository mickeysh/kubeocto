package ui

import (
	"crypto/subtle"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const sessionCookieName = "kubeocto_session"

// AuthConfig configures optional Web UI / REST API authentication and 3-tier RBAC (viewer | operator | admin).
type AuthConfig struct {
	Mode            string // none | token | proxy | ldap | oidc
	AdminToken      string
	OperatorToken   string
	ViewerToken     string
	ProxyUserHeader string
	ProxyRoleHeader string
	JWTSecret       string
	SessionTTL      time.Duration
	LDAP            LDAPConfig
	OIDC            OIDCConfig
}

type authIdentity struct {
	Mode          string   `json:"mode"`
	User          string   `json:"user,omitempty"`
	Role          string   `json:"role"` // admin | operator | viewer | anonymous
	Groups        []string `json:"groups,omitempty"`
	Authenticated bool     `json:"authenticated"`
	ProviderName  string   `json:"providerName,omitempty"`
}

func (s *Server) normalizedAuthMode() string {
	m := strings.ToLower(strings.TrimSpace(s.Auth.Mode))
	switch m {
	case "token", "proxy", "ldap", "oidc":
		return m
	default:
		return "none"
	}
}

func (s *Server) jwtSigningKey() []byte {
	s.jwtKeyOnce.Do(func() {
		if strings.TrimSpace(s.Auth.JWTSecret) != "" {
			s.jwtKey = []byte(s.Auth.JWTSecret)
		} else {
			s.jwtKey = generateRandomSecret()
		}
	})
	return s.jwtKey
}

func (s *Server) sessionTTL() time.Duration {
	if s.Auth.SessionTTL > 0 {
		return s.Auth.SessionTTL
	}
	return 24 * time.Hour
}

func (s *Server) ldapAuthenticator() LDAPAuthenticator {
	if s.LDAPAuth != nil {
		return s.LDAPAuth
	}
	return NewLDAPAuthenticator(s.Auth.LDAP)
}

func normalizeRole(r string) string {
	switch strings.ToLower(strings.TrimSpace(r)) {
	case "admin", "owner":
		return "admin"
	case "operator", "edit", "editor":
		return "operator"
	case "viewer", "read", "readonly":
		return "viewer"
	default:
		return "anonymous"
	}
}

func roleRank(role string) int {
	switch normalizeRole(role) {
	case "admin":
		return 3
	case "operator":
		return 2
	case "viewer":
		return 1
	default:
		return 0
	}
}

func extractRequestToken(r *http.Request) string {
	if ah := strings.TrimSpace(r.Header.Get("Authorization")); strings.HasPrefix(strings.ToLower(ah), "bearer ") {
		if t := strings.TrimSpace(ah[7:]); t != "" {
			return t
		}
	}
	if t := strings.TrimSpace(r.Header.Get("X-KubeOcto-Token")); t != "" {
		return t
	}
	if q := strings.TrimSpace(r.URL.Query().Get("token")); q != "" {
		return q
	}
	return ""
}

func (s *Server) matchStaticToken(tok, mode string) (authIdentity, bool) {
	if tok == "" {
		return authIdentity{}, false
	}
	if s.Auth.AdminToken != "" && subtle.ConstantTimeCompare([]byte(tok), []byte(s.Auth.AdminToken)) == 1 {
		return authIdentity{Mode: mode, User: "token-admin", Role: "admin", Authenticated: true}, true
	}
	if s.Auth.OperatorToken != "" && subtle.ConstantTimeCompare([]byte(tok), []byte(s.Auth.OperatorToken)) == 1 {
		return authIdentity{Mode: mode, User: "token-operator", Role: "operator", Authenticated: true}, true
	}
	if s.Auth.ViewerToken != "" && subtle.ConstantTimeCompare([]byte(tok), []byte(s.Auth.ViewerToken)) == 1 {
		return authIdentity{Mode: mode, User: "token-viewer", Role: "viewer", Authenticated: true}, true
	}
	return authIdentity{}, false
}

func (s *Server) resolveIdentity(r *http.Request) authIdentity {
	mode := s.normalizedAuthMode()
	if mode == "none" {
		return authIdentity{Mode: "none", User: "local-admin", Role: "admin", Authenticated: true}
	}

	if mode == "token" {
		if id, ok := s.matchStaticToken(extractRequestToken(r), "token"); ok {
			return id
		}
		return authIdentity{Mode: "token", Role: "anonymous", Authenticated: false}
	}

	if mode == "ldap" || mode == "oidc" {
		providerName := ""
		if mode == "oidc" {
			providerName = strings.TrimSpace(s.Auth.OIDC.DisplayName)
			if providerName == "" {
				providerName = "SSO"
			}
		}
		// 1. Prefer HttpOnly session cookie, then Bearer / header / query token.
		var candidates []string
		if c, err := r.Cookie(sessionCookieName); err == nil && strings.TrimSpace(c.Value) != "" {
			candidates = append(candidates, strings.TrimSpace(c.Value))
		}
		if tok := extractRequestToken(r); tok != "" {
			candidates = append(candidates, tok)
		}
		now := time.Now()
		for _, tok := range candidates {
			if claims, err := verifyHS256JWT(tok, s.jwtSigningKey(), now); err == nil {
				role := normalizeRole(claims.Role)
				if roleRank(role) > 0 {
					return authIdentity{
						Mode:          mode,
						User:          claims.Sub,
						Role:          role,
						Groups:        claims.Groups,
						Authenticated: true,
						ProviderName:  providerName,
					}
				}
			}
			// Optional static service tokens also work in ldap/oidc modes for automation / MCP.
			if id, ok := s.matchStaticToken(tok, mode); ok {
				id.ProviderName = providerName
				return id
			}
		}
		return authIdentity{Mode: mode, Role: "anonymous", Authenticated: false, ProviderName: providerName}
	}

	// proxy mode
	userHdr := s.Auth.ProxyUserHeader
	if strings.TrimSpace(userHdr) == "" {
		userHdr = "X-Forwarded-User"
	}
	roleHdr := s.Auth.ProxyRoleHeader
	if strings.TrimSpace(roleHdr) == "" {
		roleHdr = "X-Forwarded-Role"
	}
	user := strings.TrimSpace(r.Header.Get(userHdr))
	if user == "" {
		return authIdentity{Mode: "proxy", Role: "anonymous", Authenticated: false}
	}
	role := normalizeRole(r.Header.Get(roleHdr))
	if role == "anonymous" {
		role = "viewer"
	}
	return authIdentity{Mode: "proxy", User: user, Role: role, Authenticated: true}
}

// requiredRoleForRequest returns the minimum RBAC role required for an /api/ request.
// Roles: viewer < operator < admin.
func requiredRoleForRequest(r *http.Request) string {
	path := r.URL.Path
	method := r.Method

	// Read-only GET / HEAD / OPTIONS
	if method == http.MethodGet || method == http.MethodHead || method == http.MethodOptions {
		// Listing cluster secret names requires at least operator (needed when deploying gated models).
		if path == "/api/v1/secrets" {
			return "operator"
		}
		return "viewer"
	}

	// Viewer-allowed POST endpoints (read-only exploration, Playground chat, and smoke tests)
	if method == http.MethodPost {
		switch path {
		case "/api/v1/models/preflight",
			"/api/v1/models/preview-yaml",
			"/api/v1/models/parse-yaml",
			"/api/v1/models/export-k8s",
			"/api/v1/analytics/query",
			"/api/v1/placement/recommend":
			return "viewer"
		}
		if strings.HasPrefix(path, "/api/v1/models/") &&
			(strings.HasSuffix(path, "/chat") || strings.HasSuffix(path, "/smoke")) {
			return "viewer"
		}
	}

	// Operator-allowed day-2 ML operations:
	// - Models (deploy, edit, scale, unload, revert, delete)
	// - Benchmarks (run, delete)
	// - Optimizations (run, apply, delete)
	// - Jobs (stop, retry, delete)
	// - Caches (warm, scan only — create/patch/prune/delete remain admin-only)
	if path == "/api/v1/models" || strings.HasPrefix(path, "/api/v1/models/") ||
		path == "/api/v1/benchmarks" || strings.HasPrefix(path, "/api/v1/benchmarks/") ||
		path == "/api/v1/optimizations" || strings.HasPrefix(path, "/api/v1/optimizations/") ||
		strings.HasPrefix(path, "/api/v1/jobs/") {
		return "operator"
	}
	if method == http.MethodPost && strings.HasPrefix(path, "/api/v1/caches/") &&
		(strings.HasSuffix(path, "/warm") || strings.HasSuffix(path, "/scan")) {
		return "operator"
	}

	// Everything else (servers, cache create/patch/prune/delete, endpoints, etc.) requires admin.
	return "admin"
}

func (s *Server) authMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Static assets, healthz, and auth endpoints always bypass auth enforcement
		// so the embedded UI can render the sign-in flow cleanly.
		if !strings.HasPrefix(r.URL.Path, "/api/") ||
			r.URL.Path == "/api/v1/health" ||
			r.URL.Path == "/api/v1/auth/me" ||
			r.URL.Path == "/api/v1/auth/login" ||
			r.URL.Path == "/api/v1/auth/logout" ||
			r.URL.Path == "/api/v1/auth/oidc/login" ||
			r.URL.Path == "/api/v1/auth/oidc/callback" {
			next.ServeHTTP(w, r)
			return
		}

		id := s.resolveIdentity(r)
		if !id.Authenticated {
			writeJSON(w, http.StatusUnauthorized, map[string]any{
				"error": "authentication required",
				"mode":  id.Mode,
			})
			return
		}

		reqRole := requiredRoleForRequest(r)
		if roleRank(id.Role) < roleRank(reqRole) {
			writeJSON(w, http.StatusForbidden, map[string]any{
				"error":        reqRole + " role required for this operation",
				"role":         id.Role,
				"requiredRole": reqRole,
			})
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) handleAuthMe(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.resolveIdentity(r))
}

type loginRequest struct {
	Username string `json:"username"`
	Password string `json:"password"`
}

func (s *Server) handleAuthLogin(w http.ResponseWriter, r *http.Request) {
	if s.normalizedAuthMode() != "ldap" {
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"error": "username/password login is only enabled when auth mode is ldap",
			"mode":  s.normalizedAuthMode(),
		})
		return
	}

	var req loginRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16*1024)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid login payload"})
		return
	}

	user, err := s.ldapAuthenticator().Authenticate(r.Context(), req.Username, req.Password)
	if err != nil {
		switch {
		case errors.Is(err, ErrInvalidCredentials):
			writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "invalid username or password"})
		case errors.Is(err, ErrUnauthorizedGroup):
			writeJSON(w, http.StatusForbidden, map[string]any{"error": "account is not in an authorized KubeOcto group"})
		case errors.Is(err, ErrLDAPNotConfigured):
			writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": "LDAP authentication is not configured"})
		default:
			writeJSON(w, http.StatusBadGateway, map[string]any{"error": "LDAP authentication error: " + err.Error()})
		}
		return
	}

	now := time.Now()
	exp := now.Add(s.sessionTTL())
	token, err := signHS256JWT(jwtClaims{
		Sub:    user.Username,
		Role:   user.Role,
		Groups: user.Groups,
		Iat:    now.Unix(),
		Exp:    exp.Unix(),
	}, s.jwtSigningKey())
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "failed to issue session token"})
		return
	}

	isHTTPS := r.TLS != nil || strings.EqualFold(strings.TrimSpace(r.Header.Get("X-Forwarded-Proto")), "https")
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookieName,
		Value:    token,
		Path:     "/",
		Expires:  exp,
		MaxAge:   int(s.sessionTTL().Seconds()),
		HttpOnly: true,
		Secure:   isHTTPS,
		SameSite: http.SameSiteLaxMode,
	})

	writeJSON(w, http.StatusOK, map[string]any{
		"authenticated": true,
		"mode":          "ldap",
		"user":          user.Username,
		"role":          user.Role,
		"groups":        user.Groups,
		"token":         token,
		"expiresAt":     exp.UTC().Format(time.RFC3339),
	})
}

func (s *Server) handleAuthLogout(w http.ResponseWriter, r *http.Request) {
	isHTTPS := r.TLS != nil || strings.EqualFold(strings.TrimSpace(r.Header.Get("X-Forwarded-Proto")), "https")
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookieName,
		Value:    "",
		Path:     "/",
		Expires:  time.Unix(0, 0),
		MaxAge:   -1,
		HttpOnly: true,
		Secure:   isHTTPS,
		SameSite: http.SameSiteLaxMode,
	})
	resp := map[string]any{"ok": true}
	if s.normalizedAuthMode() == "oidc" {
		if disc, err := s.oidcClient().getDiscovery(r.Context()); err == nil && strings.TrimSpace(disc.EndSessionEndpoint) != "" {
			if endURL, err := url.Parse(disc.EndSessionEndpoint); err == nil {
				q := endURL.Query()
				if cid := strings.TrimSpace(s.Auth.OIDC.ClientID); cid != "" {
					q.Set("client_id", cid)
				}
				q.Set("post_logout_redirect_uri", requestOrigin(r)+"/")
				endURL.RawQuery = q.Encode()
				resp["endSessionURL"] = endURL.String()
			}
		}
	}
	writeJSON(w, http.StatusOK, resp)
}
