package ui

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	ldap "github.com/go-ldap/ldap/v3"
)

var (
	ErrInvalidCredentials = errors.New("invalid username or password")
	ErrUnauthorizedGroup  = errors.New("user is not a member of any authorized group")
	ErrLDAPNotConfigured  = errors.New("LDAP authentication is not configured")
)

// LDAPConfig configures LDAP / Active Directory authentication and group-to-role mapping.
type LDAPConfig struct {
	URL                string
	StartTLS           bool
	InsecureSkipVerify bool
	UPNDomain          string // e.g. "example.com" for AD direct user@domain bind without a service account
	BindDN             string // optional service bind DN (for OpenLDAP or non-UPN setups)
	BindPassword       string
	BaseDN             string // e.g. "DC=example,DC=com"
	UserFilter         string // default: (&(objectClass=user)(sAMAccountName=%s)) for UPN, else (uid=%s)
	GroupBaseDN        string // defaults to BaseDN
	GroupFilter        string // default: (&(objectClass=group)(member:1.2.840.113556.1.4.1941:=%s)) for UPN, else (&(objectClass=groupOfNames)(member=%s))
	GroupAttr          string // default: "cn"
	AdminUsers         []string
	OperatorUsers      []string
	ViewerUsers        []string
	AdminGroups        []string
	OperatorGroups     []string
	ViewerGroups       []string // supports "*" to allow any authenticated LDAP user as viewer
}

// LDAPUser represents an authenticated LDAP user and their resolved role.
type LDAPUser struct {
	Username string
	DN       string
	Groups   []string
	Role     string
}

// LDAPAuthenticator abstracts LDAP authentication for unit testing.
type LDAPAuthenticator interface {
	Authenticate(ctx context.Context, username, password string) (*LDAPUser, error)
}

type ldapClientAuthenticator struct {
	cfg LDAPConfig
}

// NewLDAPAuthenticator constructs a real LDAP/LDAPS authenticator.
func NewLDAPAuthenticator(cfg LDAPConfig) LDAPAuthenticator {
	return &ldapClientAuthenticator{cfg: cfg}
}

func (a *ldapClientAuthenticator) Authenticate(_ context.Context, username, password string) (*LDAPUser, error) {
	username = strings.TrimSpace(username)
	if username == "" || password == "" {
		return nil, ErrInvalidCredentials
	}
	if strings.TrimSpace(a.cfg.URL) == "" || strings.TrimSpace(a.cfg.BaseDN) == "" {
		return nil, ErrLDAPNotConfigured
	}

	tlsCfg := &tls.Config{InsecureSkipVerify: a.cfg.InsecureSkipVerify} //nolint:gosec // configurable for internal AD LDAPS
	conn, err := ldap.DialURL(a.cfg.URL, ldap.DialWithTLSConfig(tlsCfg))
	if err != nil {
		return nil, fmt.Errorf("connect LDAP: %w", err)
	}
	defer conn.Close()
	conn.SetTimeout(10 * time.Second)

	if a.cfg.StartTLS {
		if err := conn.StartTLS(tlsCfg); err != nil {
			return nil, fmt.Errorf("LDAP StartTLS: %w", err)
		}
	}

	shortUser := username
	if idx := strings.Index(shortUser, "@"); idx > 0 {
		shortUser = shortUser[:idx]
	}
	if idx := strings.LastIndex(shortUser, `\`); idx >= 0 && idx+1 < len(shortUser) {
		shortUser = shortUser[idx+1:]
	}

	userFilter := strings.TrimSpace(a.cfg.UserFilter)
	if userFilter == "" {
		if strings.TrimSpace(a.cfg.UPNDomain) != "" {
			userFilter = "(&(objectClass=user)(sAMAccountName=%s))"
		} else {
			userFilter = "(uid=%s)"
		}
	}

	var userDN string
	var memberOf []string
	var userIdentifiers []string
	addIdent := func(v string) {
		if v = strings.TrimSpace(v); v != "" {
			userIdentifiers = append(userIdentifiers, v)
		}
	}
	addIdent(username)
	addIdent(shortUser)

	if strings.TrimSpace(a.cfg.BindDN) != "" {
		// Service account bind -> search user DN -> re-bind as user to verify password.
		if err := conn.Bind(a.cfg.BindDN, a.cfg.BindPassword); err != nil {
			return nil, fmt.Errorf("LDAP service bind: %w", err)
		}
		entry, err := searchSingleUser(conn, a.cfg.BaseDN, fmt.Sprintf(userFilter, ldap.EscapeFilter(shortUser)))
		if err != nil {
			return nil, err
		}
		userDN = entry.DN
		memberOf = entry.GetAttributeValues("memberOf")
		addIdent(entry.GetAttributeValue("sAMAccountName"))
		addIdent(entry.GetAttributeValue("uid"))
		addIdent(entry.GetAttributeValue("mail"))
		addIdent(entry.GetAttributeValue("userPrincipalName"))

		if err := conn.Bind(userDN, password); err != nil {
			return nil, ErrInvalidCredentials
		}
	} else {
		// Direct UPN / user bind (Active Directory pattern: no shared service bind account needed).
		bindUser := username
		if !strings.Contains(bindUser, "@") && !strings.Contains(bindUser, "=") && strings.TrimSpace(a.cfg.UPNDomain) != "" {
			bindUser = shortUser + "@" + strings.TrimSpace(a.cfg.UPNDomain)
		}
		if err := conn.Bind(bindUser, password); err != nil {
			return nil, ErrInvalidCredentials
		}
		entry, err := searchSingleUser(conn, a.cfg.BaseDN, fmt.Sprintf(userFilter, ldap.EscapeFilter(shortUser)))
		if err != nil {
			return nil, err
		}
		userDN = entry.DN
		memberOf = entry.GetAttributeValues("memberOf")
		addIdent(entry.GetAttributeValue("sAMAccountName"))
		addIdent(entry.GetAttributeValue("uid"))
		addIdent(entry.GetAttributeValue("mail"))
		addIdent(entry.GetAttributeValue("userPrincipalName"))
	}

	groups := collectUserGroups(conn, a.cfg, userDN, memberOf)
	role, ok := resolveRoleForLDAPUser(userIdentifiers, groups, a.cfg)
	if !ok {
		return nil, ErrUnauthorizedGroup
	}

	return &LDAPUser{
		Username: shortUser,
		DN:       userDN,
		Groups:   groups,
		Role:     role,
	}, nil
}

func searchSingleUser(conn *ldap.Conn, baseDN, filter string) (*ldap.Entry, error) {
	req := ldap.NewSearchRequest(
		baseDN,
		ldap.ScopeWholeSubtree, ldap.NeverDerefAliases, 2, 10, false,
		filter,
		[]string{"dn", "sAMAccountName", "uid", "cn", "mail", "userPrincipalName", "memberOf"},
		nil,
	)
	sr, err := conn.Search(req)
	if err != nil {
		return nil, fmt.Errorf("LDAP user search: %w", err)
	}
	if len(sr.Entries) == 0 {
		return nil, ErrInvalidCredentials
	}
	return sr.Entries[0], nil
}

func collectUserGroups(conn *ldap.Conn, cfg LDAPConfig, userDN string, memberOf []string) []string {
	seen := map[string]struct{}{}
	var out []string
	add := func(g string) {
		g = strings.TrimSpace(g)
		if g == "" {
			return
		}
		k := strings.ToLower(g)
		if _, ok := seen[k]; ok {
			return
		}
		seen[k] = struct{}{}
		out = append(out, g)
	}

	for _, dn := range memberOf {
		add(dn)
		if cn := extractCNFromDN(dn); cn != "" {
			add(cn)
		}
	}

	groupBase := strings.TrimSpace(cfg.GroupBaseDN)
	if groupBase == "" {
		groupBase = strings.TrimSpace(cfg.BaseDN)
	}
	groupAttr := strings.TrimSpace(cfg.GroupAttr)
	if groupAttr == "" {
		groupAttr = "cn"
	}
	groupFilter := strings.TrimSpace(cfg.GroupFilter)
	if groupFilter == "" {
		if strings.TrimSpace(cfg.UPNDomain) != "" {
			groupFilter = "(&(objectClass=group)(member:1.2.840.113556.1.4.1941:=%s))"
		} else {
			groupFilter = "(&(objectClass=groupOfNames)(member=%s))"
		}
	}

	if groupBase != "" && userDN != "" {
		req := ldap.NewSearchRequest(
			groupBase,
			ldap.ScopeWholeSubtree, ldap.NeverDerefAliases, 0, 10, false,
			fmt.Sprintf(groupFilter, ldap.EscapeFilter(userDN)),
			[]string{"dn", groupAttr},
			nil,
		)
		if sr, err := conn.Search(req); err == nil {
			for _, e := range sr.Entries {
				if e.DN != "" {
					add(e.DN)
				}
				if v := e.GetAttributeValue(groupAttr); v != "" {
					add(v)
				}
			}
		}
	}
	return out
}

func extractCNFromDN(dn string) string {
	parsed, err := ldap.ParseDN(dn)
	if err != nil || len(parsed.RDNs) == 0 {
		return ""
	}
	for _, attr := range parsed.RDNs[0].Attributes {
		if strings.EqualFold(attr.Type, "cn") {
			return strings.TrimSpace(attr.Value)
		}
	}
	return ""
}

// resolveRoleForLDAPUser returns the highest-privilege role matching the user's identifiers or groups.
// Priority: admin > operator > viewer.
func resolveRoleForLDAPUser(userIdentifiers, userGroups []string, cfg LDAPConfig) (string, bool) {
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

func matchesAnyString(candidates, allowed []string) bool {
	if len(candidates) == 0 || len(allowed) == 0 {
		return false
	}
	set := make(map[string]struct{}, len(candidates))
	for _, c := range candidates {
		if k := strings.ToLower(strings.TrimSpace(c)); k != "" {
			set[k] = struct{}{}
		}
	}
	for _, a := range allowed {
		if k := strings.ToLower(strings.TrimSpace(a)); k != "" {
			if _, ok := set[k]; ok {
				return true
			}
		}
	}
	return false
}

// resolveRoleFromGroups returns the highest-privilege role matching the user's groups.
// Priority: admin > operator > viewer. A "*" entry in viewerGroups allows any authenticated user.
func resolveRoleFromGroups(userGroups, adminGroups, operatorGroups, viewerGroups []string) (string, bool) {
	if matchesAnyGroup(userGroups, adminGroups) {
		return "admin", true
	}
	if matchesAnyGroup(userGroups, operatorGroups) {
		return "operator", true
	}
	for _, vg := range viewerGroups {
		if strings.TrimSpace(vg) == "*" {
			return "viewer", true
		}
	}
	if matchesAnyGroup(userGroups, viewerGroups) {
		return "viewer", true
	}
	return "", false
}

func matchesAnyGroup(userGroups, allowed []string) bool {
	if len(allowed) == 0 || len(userGroups) == 0 {
		return false
	}
	set := make(map[string]struct{}, len(userGroups)*2)
	for _, g := range userGroups {
		k := strings.ToLower(strings.TrimSpace(g))
		if k != "" {
			set[k] = struct{}{}
		}
		if cn := extractCNFromDN(g); cn != "" {
			set[strings.ToLower(cn)] = struct{}{}
		}
	}
	for _, a := range allowed {
		k := strings.ToLower(strings.TrimSpace(a))
		if k == "" {
			continue
		}
		if _, ok := set[k]; ok {
			return true
		}
		if cn := extractCNFromDN(a); cn != "" {
			if _, ok := set[strings.ToLower(cn)]; ok {
				return true
			}
		}
	}
	return false
}

// SplitCSV splits a comma-separated list into trimmed non-empty strings.
func SplitCSV(s string) []string {
	if strings.TrimSpace(s) == "" {
		return nil
	}
	parts := strings.Split(s, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if v := strings.TrimSpace(p); v != "" {
			out = append(out, v)
		}
	}
	return out
}

// --- Minimal Zero-Dependency HS256 JWT Implementation ---

type jwtHeader struct {
	Alg string `json:"alg"`
	Typ string `json:"typ"`
}

type jwtClaims struct {
	Sub    string   `json:"sub"`
	Role   string   `json:"role"`
	Groups []string `json:"groups,omitempty"`
	Iat    int64    `json:"iat"`
	Exp    int64    `json:"exp"`
}

func signHS256JWT(claims jwtClaims, secret []byte) (string, error) {
	if len(secret) == 0 {
		return "", errors.New("empty JWT signing secret")
	}
	hdrBytes, err := json.Marshal(jwtHeader{Alg: "HS256", Typ: "JWT"})
	if err != nil {
		return "", err
	}
	plBytes, err := json.Marshal(claims)
	if err != nil {
		return "", err
	}
	enc := base64.RawURLEncoding
	signingInput := enc.EncodeToString(hdrBytes) + "." + enc.EncodeToString(plBytes)
	mac := hmac.New(sha256.New, secret)
	mac.Write([]byte(signingInput))
	sig := enc.EncodeToString(mac.Sum(nil))
	return signingInput + "." + sig, nil
}

func verifyHS256JWT(token string, secret []byte, now time.Time) (*jwtClaims, error) {
	if len(secret) == 0 {
		return nil, errors.New("empty JWT signing secret")
	}
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return nil, errors.New("malformed JWT")
	}
	enc := base64.RawURLEncoding
	hdrBytes, err := enc.DecodeString(parts[0])
	if err != nil {
		return nil, errors.New("invalid JWT header")
	}
	var hdr jwtHeader
	if err := json.Unmarshal(hdrBytes, &hdr); err != nil || hdr.Alg != "HS256" {
		return nil, errors.New("unsupported JWT algorithm")
	}
	signingInput := parts[0] + "." + parts[1]
	mac := hmac.New(sha256.New, secret)
	mac.Write([]byte(signingInput))
	expectedSig := mac.Sum(nil)
	gotSig, err := enc.DecodeString(parts[2])
	if err != nil || !hmac.Equal(gotSig, expectedSig) {
		return nil, errors.New("invalid JWT signature")
	}
	plBytes, err := enc.DecodeString(parts[1])
	if err != nil {
		return nil, errors.New("invalid JWT payload")
	}
	var claims jwtClaims
	if err := json.Unmarshal(plBytes, &claims); err != nil {
		return nil, errors.New("invalid JWT claims")
	}
	if claims.Sub == "" || claims.Exp == 0 || now.Unix() >= claims.Exp {
		return nil, errors.New("JWT expired or invalid")
	}
	return &claims, nil
}

func generateRandomSecret() []byte {
	b := make([]byte, 32)
	_, _ = rand.Read(b)
	return b
}
