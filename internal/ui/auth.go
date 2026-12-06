package ui

import (
	"crypto/subtle"
	"net/http"
	"strings"
)

// AuthConfig configures optional Web UI / REST API authentication and RBAC.
type AuthConfig struct {
	Mode            string // none | token | proxy
	AdminToken      string
	ViewerToken     string
	ProxyUserHeader string
	ProxyRoleHeader string
}

type authIdentity struct {
	Mode          string `json:"mode"`
	User          string `json:"user,omitempty"`
	Role          string `json:"role"` // admin | viewer | anonymous
	Authenticated bool   `json:"authenticated"`
}

func (s *Server) normalizedAuthMode() string {
	m := strings.ToLower(strings.TrimSpace(s.Auth.Mode))
	switch m {
	case "token", "proxy":
		return m
	default:
		return "none"
	}
}

func (s *Server) resolveIdentity(r *http.Request) authIdentity {
	mode := s.normalizedAuthMode()
	if mode == "none" {
		return authIdentity{Mode: "none", User: "local-admin", Role: "admin", Authenticated: true}
	}

	if mode == "token" {
		tok := ""
		if ah := strings.TrimSpace(r.Header.Get("Authorization")); strings.HasPrefix(strings.ToLower(ah), "bearer ") {
			tok = strings.TrimSpace(ah[7:])
		}
		if tok == "" {
			tok = strings.TrimSpace(r.Header.Get("X-KubeOcto-Token"))
		}
		if tok == "" {
			if q := strings.TrimSpace(r.URL.Query().Get("token")); q != "" {
				tok = q
			}
		}
		if tok != "" && s.Auth.AdminToken != "" && subtle.ConstantTimeCompare([]byte(tok), []byte(s.Auth.AdminToken)) == 1 {
			return authIdentity{Mode: "token", User: "token-admin", Role: "admin", Authenticated: true}
		}
		if tok != "" && s.Auth.ViewerToken != "" && subtle.ConstantTimeCompare([]byte(tok), []byte(s.Auth.ViewerToken)) == 1 {
			return authIdentity{Mode: "token", User: "token-viewer", Role: "viewer", Authenticated: true}
		}
		return authIdentity{Mode: "token", Role: "anonymous", Authenticated: false}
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
	role := strings.ToLower(strings.TrimSpace(r.Header.Get(roleHdr)))
	if role == "admin" || role == "owner" || role == "edit" {
		role = "admin"
	} else {
		role = "viewer"
	}
	return authIdentity{Mode: "proxy", User: user, Role: role, Authenticated: true}
}

func isReadOnlyAPIRequest(r *http.Request) bool {
	if r.Method == http.MethodGet || r.Method == http.MethodHead || r.Method == http.MethodOptions {
		return true
	}
	if r.Method == http.MethodPost {
		switch r.URL.Path {
		case "/api/v1/models/preflight", "/api/v1/models/preview-yaml", "/api/v1/models/parse-yaml":
			return true
		}
	}
	return false
}

func (s *Server) authMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Static assets, healthz, and /api/v1/auth/me always bypass auth enforcement
		// so the embedded UI can render a sign-in prompt cleanly.
		if !strings.HasPrefix(r.URL.Path, "/api/") ||
			r.URL.Path == "/api/v1/health" ||
			r.URL.Path == "/api/v1/auth/me" {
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
		if id.Role != "admin" && !isReadOnlyAPIRequest(r) {
			writeJSON(w, http.StatusForbidden, map[string]any{
				"error": "admin role required for mutating operation",
				"role":  id.Role,
			})
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) handleAuthMe(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.resolveIdentity(r))
}
