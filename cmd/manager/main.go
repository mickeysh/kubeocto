package main

import (
	"bytes"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"k8s.io/apimachinery/pkg/runtime"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	"k8s.io/client-go/kubernetes"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/healthz"
	"sigs.k8s.io/controller-runtime/pkg/log/zap"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"

	v1alpha1 "github.com/kubeocto/kubeocto/api/v1alpha1"
	"github.com/kubeocto/kubeocto/internal/artifacts"
	"github.com/kubeocto/kubeocto/internal/controller"
	"github.com/kubeocto/kubeocto/internal/domain"
	"github.com/kubeocto/kubeocto/internal/telemetry"
	"github.com/kubeocto/kubeocto/internal/ui"
)

var scheme = runtime.NewScheme()

func init() {
	utilruntime.Must(clientgoscheme.AddToScheme(scheme))
	utilruntime.Must(v1alpha1.AddToScheme(scheme))
}

type managerConfig struct {
	mode                 string
	metricsAddr          string
	probeAddr            string
	uiAddr               string
	mcpAddr              string
	enableLeaderElection bool
	uiAuthMode           string
	uiAdminToken         string
	uiOperatorToken      string
	uiViewerToken        string
	uiProxyUserHeader    string
	uiProxyRoleHeader    string
	uiJWTSecret          string
	uiSessionTTL         string
	uiLDAPURL            string
	uiLDAPStartTLS       bool
	uiLDAPInsecure       bool
	uiLDAPUPNDomain      string
	uiLDAPBindDN         string
	uiLDAPBindPassword   string
	uiLDAPBaseDN         string
	uiLDAPUserFilter     string
	uiLDAPGroupBaseDN    string
	uiLDAPGroupFilter    string
	uiLDAPGroupAttr      string
	uiLDAPAdminUsers     string
	uiLDAPOperatorUsers  string
	uiLDAPViewerUsers    string
	uiLDAPAdminGroups    string
	uiLDAPOperatorGroups string
	uiLDAPViewerGroups   string
	uiOIDCIssuerURL      string
	uiOIDCClientID       string
	uiOIDCClientSecret   string
	uiOIDCRedirectURL    string
	uiOIDCScopes         string
	uiOIDCUsernameClaim  string
	uiOIDCGroupsClaim    string
	uiOIDCDisplayName    string
	uiOIDCInsecure       bool
	uiOIDCAdminUsers     string
	uiOIDCOperatorUsers  string
	uiOIDCViewerUsers    string
	uiOIDCAdminGroups    string
	uiOIDCOperatorGroups string
	uiOIDCViewerGroups   string
	analyticsURL         string
	defaultS3            artifacts.DefaultS3Options
}

func bindManagerFlags(cfg *managerConfig, defaultMode string) {
	flag.StringVar(&cfg.mode, "mode", defaultMode, "Process execution mode: all (operator+api/ui), operator (reconcilers only), or api (REST API + Web UI only).")
	flag.StringVar(&cfg.metricsAddr, "metrics-bind-address", ":8080", "The address the metrics endpoint binds to.")
	flag.StringVar(&cfg.probeAddr, "health-probe-bind-address", ":8081", "The address the probe endpoint binds to.")
	flag.StringVar(&cfg.uiAddr, "ui-bind-address", ":8090", "The address the embedded Web UI binds to (set '0' to disable).")
	flag.StringVar(&cfg.mcpAddr, "mcp-bind-address", envOrDefault("KUBEOCTO_MCP_BIND_ADDRESS", "0"), "Optional cluster-internal bind address for the Streamable HTTP MCP server (/mcp, e.g. :8095; '0' disables).")
	flag.BoolVar(&cfg.enableLeaderElection, "leader-elect", false, "Enable leader election for controller manager.")
	flag.StringVar(&cfg.uiAuthMode, "ui-auth-mode", envOrDefault("KUBEOCTO_UI_AUTH_MODE", "none"), "Web UI/API auth mode: none | token | proxy | ldap | oidc.")
	flag.StringVar(&cfg.uiAdminToken, "ui-admin-token", os.Getenv("KUBEOCTO_UI_ADMIN_TOKEN"), "Bearer token granting admin (full read/write) role when --ui-auth-mode=token, ldap, or oidc.")
	flag.StringVar(&cfg.uiOperatorToken, "ui-operator-token", os.Getenv("KUBEOCTO_UI_OPERATOR_TOKEN"), "Bearer token granting operator (day-2 ML ops) role when --ui-auth-mode=token, ldap, or oidc.")
	flag.StringVar(&cfg.uiViewerToken, "ui-viewer-token", os.Getenv("KUBEOCTO_UI_VIEWER_TOKEN"), "Bearer token granting viewer (read-only + playground/smoke) role when --ui-auth-mode=token, ldap, or oidc.")
	flag.StringVar(&cfg.uiProxyUserHeader, "ui-proxy-user-header", envOrDefault("KUBEOCTO_UI_PROXY_USER_HEADER", "X-Forwarded-User"), "HTTP header containing authenticated username when --ui-auth-mode=proxy.")
	flag.StringVar(&cfg.uiProxyRoleHeader, "ui-proxy-role-header", envOrDefault("KUBEOCTO_UI_PROXY_ROLE_HEADER", "X-Forwarded-Role"), "HTTP header containing role (admin|operator|viewer) when --ui-auth-mode=proxy.")
	flag.StringVar(&cfg.uiJWTSecret, "ui-jwt-secret", os.Getenv("KUBEOCTO_UI_JWT_SECRET"), "HS256 signing secret for Web UI/API session JWTs when --ui-auth-mode=ldap or oidc (auto-generated if empty).")
	flag.StringVar(&cfg.uiSessionTTL, "ui-session-ttl", envOrDefault("KUBEOCTO_UI_SESSION_TTL", "24h"), "Session JWT duration when --ui-auth-mode=ldap or oidc (e.g. 8h, 24h).")
	flag.StringVar(&cfg.uiLDAPURL, "ui-ldap-url", os.Getenv("KUBEOCTO_UI_LDAP_URL"), "LDAP/LDAPS server URL (e.g. ldaps://ldap.example.com:636) when --ui-auth-mode=ldap.")
	flag.BoolVar(&cfg.uiLDAPStartTLS, "ui-ldap-starttls", os.Getenv("KUBEOCTO_UI_LDAP_STARTTLS") == "true", "Upgrade plain ldap:// connection using StartTLS.")
	flag.BoolVar(&cfg.uiLDAPInsecure, "ui-ldap-insecure", os.Getenv("KUBEOCTO_UI_LDAP_INSECURE") == "true", "Skip TLS certificate verification for LDAPS/StartTLS.")
	flag.StringVar(&cfg.uiLDAPUPNDomain, "ui-ldap-upn-domain", os.Getenv("KUBEOCTO_UI_LDAP_UPN_DOMAIN"), "Active Directory UPN domain for direct user@domain bind without a service account.")
	flag.StringVar(&cfg.uiLDAPBindDN, "ui-ldap-bind-dn", os.Getenv("KUBEOCTO_UI_LDAP_BIND_DN"), "Optional LDAP service bind DN (for OpenLDAP or non-UPN setups).")
	flag.StringVar(&cfg.uiLDAPBindPassword, "ui-ldap-bind-password", os.Getenv("KUBEOCTO_UI_LDAP_BIND_PASSWORD"), "Optional LDAP service bind password.")
	flag.StringVar(&cfg.uiLDAPBaseDN, "ui-ldap-base-dn", os.Getenv("KUBEOCTO_UI_LDAP_BASE_DN"), "Base DN for LDAP user searches (e.g. DC=example,DC=com).")
	flag.StringVar(&cfg.uiLDAPUserFilter, "ui-ldap-user-filter", os.Getenv("KUBEOCTO_UI_LDAP_USER_FILTER"), "Optional LDAP user search filter (must contain %s).")
	flag.StringVar(&cfg.uiLDAPGroupBaseDN, "ui-ldap-group-base-dn", os.Getenv("KUBEOCTO_UI_LDAP_GROUP_BASE_DN"), "Optional base DN for LDAP group searches (defaults to --ui-ldap-base-dn).")
	flag.StringVar(&cfg.uiLDAPGroupFilter, "ui-ldap-group-filter", os.Getenv("KUBEOCTO_UI_LDAP_GROUP_FILTER"), "Optional LDAP group search filter (must contain %s for user DN).")
	flag.StringVar(&cfg.uiLDAPGroupAttr, "ui-ldap-group-attr", envOrDefault("KUBEOCTO_UI_LDAP_GROUP_ATTR", "cn"), "LDAP attribute holding group name (default: cn).")
	flag.StringVar(&cfg.uiLDAPAdminUsers, "ui-ldap-admin-users", os.Getenv("KUBEOCTO_UI_LDAP_ADMIN_USERS"), "Comma-separated LDAP usernames or email addresses granted the admin role.")
	flag.StringVar(&cfg.uiLDAPOperatorUsers, "ui-ldap-operator-users", os.Getenv("KUBEOCTO_UI_LDAP_OPERATOR_USERS"), "Comma-separated LDAP usernames or email addresses granted the operator role.")
	flag.StringVar(&cfg.uiLDAPViewerUsers, "ui-ldap-viewer-users", os.Getenv("KUBEOCTO_UI_LDAP_VIEWER_USERS"), "Comma-separated LDAP usernames or email addresses granted the viewer role.")
	flag.StringVar(&cfg.uiLDAPAdminGroups, "ui-ldap-admin-groups", os.Getenv("KUBEOCTO_UI_LDAP_ADMIN_GROUPS"), "Comma-separated LDAP group CNs/DNs granted the admin role.")
	flag.StringVar(&cfg.uiLDAPOperatorGroups, "ui-ldap-operator-groups", os.Getenv("KUBEOCTO_UI_LDAP_OPERATOR_GROUPS"), "Comma-separated LDAP group CNs/DNs granted the operator role.")
	flag.StringVar(&cfg.uiLDAPViewerGroups, "ui-ldap-viewer-groups", os.Getenv("KUBEOCTO_UI_LDAP_VIEWER_GROUPS"), "Comma-separated LDAP group CNs/DNs granted the viewer role (use '*' for any authenticated LDAP user).")
	flag.StringVar(&cfg.uiOIDCIssuerURL, "ui-oidc-issuer-url", os.Getenv("KUBEOCTO_UI_OIDC_ISSUER_URL"), "OIDC issuer URL (e.g. https://idp.example.com/realms/myrealm) when --ui-auth-mode=oidc.")
	flag.StringVar(&cfg.uiOIDCClientID, "ui-oidc-client-id", os.Getenv("KUBEOCTO_UI_OIDC_CLIENT_ID"), "OIDC client ID when --ui-auth-mode=oidc.")
	flag.StringVar(&cfg.uiOIDCClientSecret, "ui-oidc-client-secret", os.Getenv("KUBEOCTO_UI_OIDC_CLIENT_SECRET"), "Optional OIDC client secret when --ui-auth-mode=oidc (omit for public PKCE clients).")
	flag.StringVar(&cfg.uiOIDCRedirectURL, "ui-oidc-redirect-url", os.Getenv("KUBEOCTO_UI_OIDC_REDIRECT_URL"), "Optional OIDC redirect URI (defaults to <request-origin>/api/v1/auth/oidc/callback).")
	flag.StringVar(&cfg.uiOIDCScopes, "ui-oidc-scopes", envOrDefault("KUBEOCTO_UI_OIDC_SCOPES", "openid,profile,email"), "Comma-separated OIDC scopes requested during login.")
	flag.StringVar(&cfg.uiOIDCUsernameClaim, "ui-oidc-username-claim", envOrDefault("KUBEOCTO_UI_OIDC_USERNAME_CLAIM", "preferred_username"), "OIDC ID token / UserInfo claim used as username.")
	flag.StringVar(&cfg.uiOIDCGroupsClaim, "ui-oidc-groups-claim", envOrDefault("KUBEOCTO_UI_OIDC_GROUPS_CLAIM", "groups"), "OIDC ID token / UserInfo claim containing group memberships (supports dot paths like realm_access.roles).")
	flag.StringVar(&cfg.uiOIDCDisplayName, "ui-oidc-display-name", envOrDefault("KUBEOCTO_UI_OIDC_DISPLAY_NAME", "SSO"), "Display name for the OIDC provider shown on the sign-in button (e.g. Keycloak).")
	flag.BoolVar(&cfg.uiOIDCInsecure, "ui-oidc-insecure", os.Getenv("KUBEOCTO_UI_OIDC_INSECURE") == "true", "Skip TLS certificate verification when contacting the OIDC provider.")
	flag.StringVar(&cfg.uiOIDCAdminUsers, "ui-oidc-admin-users", os.Getenv("KUBEOCTO_UI_OIDC_ADMIN_USERS"), "Comma-separated OIDC usernames or email addresses granted the admin role.")
	flag.StringVar(&cfg.uiOIDCOperatorUsers, "ui-oidc-operator-users", os.Getenv("KUBEOCTO_UI_OIDC_OPERATOR_USERS"), "Comma-separated OIDC usernames or email addresses granted the operator role.")
	flag.StringVar(&cfg.uiOIDCViewerUsers, "ui-oidc-viewer-users", os.Getenv("KUBEOCTO_UI_OIDC_VIEWER_USERS"), "Comma-separated OIDC usernames or email addresses granted the viewer role.")
	flag.StringVar(&cfg.uiOIDCAdminGroups, "ui-oidc-admin-groups", os.Getenv("KUBEOCTO_UI_OIDC_ADMIN_GROUPS"), "Comma-separated OIDC group names granted the admin role.")
	flag.StringVar(&cfg.uiOIDCOperatorGroups, "ui-oidc-operator-groups", os.Getenv("KUBEOCTO_UI_OIDC_OPERATOR_GROUPS"), "Comma-separated OIDC group names granted the operator role.")
	flag.StringVar(&cfg.uiOIDCViewerGroups, "ui-oidc-viewer-groups", os.Getenv("KUBEOCTO_UI_OIDC_VIEWER_GROUPS"), "Comma-separated OIDC group names granted the viewer role (use '*' for any authenticated OIDC user).")
	flag.StringVar(&cfg.defaultS3.SecretName, "default-s3-secret", os.Getenv("KUBEOCTO_DEFAULT_S3_SECRET"), "Optional default COSI BucketInfo or S3 credentials Secret name for benchmark report uploads.")
	flag.StringVar(&cfg.defaultS3.SecretNamespace, "default-s3-secret-namespace", envOrDefault("KUBEOCTO_DEFAULT_S3_SECRET_NAMESPACE", envOrDefault("POD_NAMESPACE", "kubeocto-system")), "Namespace containing --default-s3-secret.")
	flag.StringVar(&cfg.defaultS3.Endpoint, "default-s3-endpoint", os.Getenv("KUBEOCTO_DEFAULT_S3_ENDPOINT"), "Optional default S3 endpoint URL (auto-detected if --default-s3-secret is a COSI BucketInfo Secret).")
	flag.StringVar(&cfg.defaultS3.Bucket, "default-s3-bucket", os.Getenv("KUBEOCTO_DEFAULT_S3_BUCKET"), "Optional default S3 bucket name (auto-detected if --default-s3-secret is a COSI BucketInfo Secret).")
	flag.StringVar(&cfg.defaultS3.Prefix, "default-s3-prefix", envOrDefault("KUBEOCTO_DEFAULT_S3_PREFIX", "benchmarks"), "Default key prefix for uploaded benchmark reports.")
	flag.StringVar(&cfg.defaultS3.Region, "default-s3-region", os.Getenv("KUBEOCTO_DEFAULT_S3_REGION"), "Optional default S3 region.")
	flag.BoolVar(&cfg.defaultS3.InsecureSkipVerify, "default-s3-insecure", os.Getenv("KUBEOCTO_DEFAULT_S3_INSECURE") == "true", "Skip TLS verification when uploading to default S3 endpoint.")
	flag.BoolVar(&cfg.defaultS3.AutoUpload, "default-s3-auto-upload", os.Getenv("KUBEOCTO_DEFAULT_S3_AUTO_UPLOAD") == "true", "Automatically upload JSON & HTML reports for all completed benchmarks when default S3/COSI is configured.")
	flag.BoolVar(&cfg.defaultS3.SaveTelemetry, "default-s3-save-telemetry", os.Getenv("KUBEOCTO_DEFAULT_S3_SAVE_TELEMETRY") == "true", "Automatically offload per-request benchmark telemetry (Parquet/JSONL) to default S3/COSI.")
	flag.StringVar(&cfg.defaultS3.TelemetryFormat, "default-s3-telemetry-format", envOrDefault("KUBEOCTO_DEFAULT_S3_TELEMETRY_FORMAT", "parquet"), "Per-request telemetry file format when saving to S3/COSI: parquet (default) | jsonl.")
	flag.StringVar(&cfg.analyticsURL, "analytics-url", os.Getenv("KUBEOCTO_ANALYTICS_URL"), "Optional DuckDB analytics sidecar base URL (e.g. http://127.0.0.1:8096).")
}

func registerOperatorControllers(mgr ctrl.Manager, kubeClient kubernetes.Interface, defaultS3 artifacts.DefaultS3Options) error {
	clientCache := controller.NewClientCache()
	if err := (&controller.ModelServerReconciler{Client: mgr.GetClient(), Scheme: mgr.GetScheme(), Clients: clientCache}).SetupWithManager(mgr); err != nil {
		return fmt.Errorf("ModelServer controller: %w", err)
	}
	if err := (&controller.ModelReconciler{Client: mgr.GetClient(), Scheme: mgr.GetScheme(), Clients: clientCache}).SetupWithManager(mgr); err != nil {
		return fmt.Errorf("Model controller: %w", err)
	}
	if err := (&controller.ModelBenchmarkReconciler{Client: mgr.GetClient(), Scheme: mgr.GetScheme(), KubeClient: kubeClient, DefaultS3: defaultS3}).SetupWithManager(mgr); err != nil {
		return fmt.Errorf("ModelBenchmark controller: %w", err)
	}
	if err := (&controller.ModelCacheReconciler{Client: mgr.GetClient(), Scheme: mgr.GetScheme(), KubeClient: kubeClient}).SetupWithManager(mgr); err != nil {
		return fmt.Errorf("ModelCache controller: %w", err)
	}
	if err := (&controller.ModelOptimizationReconciler{Client: mgr.GetClient(), Scheme: mgr.GetScheme()}).SetupWithManager(mgr); err != nil {
		return fmt.Errorf("ModelOptimization controller: %w", err)
	}
	if err := (&controller.ModelEndpointReconciler{Client: mgr.GetClient(), Scheme: mgr.GetScheme()}).SetupWithManager(mgr); err != nil {
		return fmt.Errorf("ModelEndpoint controller: %w", err)
	}
	return nil
}

func buildUIServer(cfg *managerConfig, mgr ctrl.Manager, kubeClient kubernetes.Interface, telemetryCollector *telemetry.Collector) *ui.Server {
	parsedTTL, err := time.ParseDuration(strings.TrimSpace(cfg.uiSessionTTL))
	if err != nil || parsedTTL <= 0 {
		parsedTTL = 24 * time.Hour
	}
	return &ui.Server{
		Addr: cfg.uiAddr, Version: "v0.3.9", Client: mgr.GetClient(), KubeClient: kubeClient,
		Telemetry: telemetryCollector, DefaultS3: cfg.defaultS3, AnalyticsURL: cfg.analyticsURL,
		Auth: ui.AuthConfig{
			Mode: cfg.uiAuthMode, AdminToken: cfg.uiAdminToken, OperatorToken: cfg.uiOperatorToken,
			ViewerToken: cfg.uiViewerToken, ProxyUserHeader: cfg.uiProxyUserHeader, ProxyRoleHeader: cfg.uiProxyRoleHeader,
			JWTSecret: cfg.uiJWTSecret, SessionTTL: parsedTTL,
			LDAP: ui.LDAPConfig{
				URL: cfg.uiLDAPURL, StartTLS: cfg.uiLDAPStartTLS, InsecureSkipVerify: cfg.uiLDAPInsecure,
				UPNDomain: cfg.uiLDAPUPNDomain, BindDN: cfg.uiLDAPBindDN, BindPassword: cfg.uiLDAPBindPassword,
				BaseDN: cfg.uiLDAPBaseDN, UserFilter: cfg.uiLDAPUserFilter, GroupBaseDN: cfg.uiLDAPGroupBaseDN,
				GroupFilter: cfg.uiLDAPGroupFilter, GroupAttr: cfg.uiLDAPGroupAttr,
				AdminUsers: ui.SplitCSV(cfg.uiLDAPAdminUsers), OperatorUsers: ui.SplitCSV(cfg.uiLDAPOperatorUsers),
				ViewerUsers: ui.SplitCSV(cfg.uiLDAPViewerUsers), AdminGroups: ui.SplitCSV(cfg.uiLDAPAdminGroups),
				OperatorGroups: ui.SplitCSV(cfg.uiLDAPOperatorGroups), ViewerGroups: ui.SplitCSV(cfg.uiLDAPViewerGroups),
			},
			OIDC: ui.OIDCConfig{
				IssuerURL: cfg.uiOIDCIssuerURL, ClientID: cfg.uiOIDCClientID, ClientSecret: cfg.uiOIDCClientSecret,
				RedirectURL: cfg.uiOIDCRedirectURL, Scopes: ui.SplitCSV(cfg.uiOIDCScopes),
				UsernameClaim: cfg.uiOIDCUsernameClaim, GroupsClaim: cfg.uiOIDCGroupsClaim,
				DisplayName: cfg.uiOIDCDisplayName, InsecureSkipVerify: cfg.uiOIDCInsecure,
				AdminUsers: ui.SplitCSV(cfg.uiOIDCAdminUsers), OperatorUsers: ui.SplitCSV(cfg.uiOIDCOperatorUsers),
				ViewerUsers: ui.SplitCSV(cfg.uiOIDCViewerUsers), AdminGroups: ui.SplitCSV(cfg.uiOIDCAdminGroups),
				OperatorGroups: ui.SplitCSV(cfg.uiOIDCOperatorGroups), ViewerGroups: ui.SplitCSV(cfg.uiOIDCViewerGroups),
			},
		},
	}
}

func parseStartupMode() string {
	if len(os.Args) <= 1 || strings.HasPrefix(os.Args[1], "-") {
		return "all"
	}
	switch strings.ToLower(os.Args[1]) {
	case "export":
		os.Exit(runExportCLI(os.Args[2:]))
	case "all", "operator", "api":
		mode := strings.ToLower(os.Args[1])
		os.Args = append([]string{os.Args[0]}, os.Args[2:]...)
		return mode
	}
	return "all"
}

func setupManagerRunnables(mgr ctrl.Manager, cfg *managerConfig, kubeClient *kubernetes.Clientset, runOperator, runAPI bool) error {
	if runOperator {
		if err := registerOperatorControllers(mgr, kubeClient, cfg.defaultS3); err != nil {
			return err
		}
	}
	telemetryCollector := telemetry.NewCollector(mgr.GetClient())
	if err := mgr.Add(telemetryCollector); err != nil {
		return err
	}
	if runAPI {
		authMode := strings.ToLower(strings.TrimSpace(cfg.uiAuthMode))
		if (authMode == "ldap" || authMode == "oidc") && strings.TrimSpace(cfg.uiJWTSecret) == "" {
			ctrl.Log.WithName("setup").Info("WARNING: --ui-jwt-secret is empty in " + authMode + " mode; generating ephemeral signing key (sessions will reset on pod restart)")
		}
		uiSrv := buildUIServer(cfg, mgr, kubeClient, telemetryCollector)
		if err := mgr.Add(uiSrv); err != nil {
			return err
		}
		if mcpAddr := strings.TrimSpace(cfg.mcpAddr); mcpAddr != "" && mcpAddr != "0" {
			if err := mgr.Add(&ui.MCPServer{Addr: mcpAddr, Server: uiSrv}); err != nil {
				return err
			}
		}
	}
	if err := mgr.AddHealthzCheck("healthz", healthz.Ping); err != nil {
		return err
	}
	return mgr.AddReadyzCheck("readyz", healthz.Ping)
}

func main() {
	defaultMode := parseStartupMode()

	var cfg managerConfig
	bindManagerFlags(&cfg, defaultMode)
	opts := zap.Options{Development: false}
	opts.BindFlags(flag.CommandLine)
	flag.Parse()

	cfg.mode = strings.ToLower(strings.TrimSpace(cfg.mode))
	if cfg.mode != "all" && cfg.mode != "operator" && cfg.mode != "api" {
		os.Stderr.WriteString("invalid --mode (must be all, operator, or api): " + cfg.mode + "\n")
		os.Exit(2)
	}

	ctrl.SetLogger(zap.New(zap.UseFlagOptions(&opts)))
	setupLog := ctrl.Log.WithName("setup")

	runOperator := cfg.mode == "all" || cfg.mode == "operator"
	runAPI := (cfg.mode == "all" || cfg.mode == "api") && cfg.uiAddr != "" && cfg.uiAddr != "0"

	mgr, err := ctrl.NewManager(ctrl.GetConfigOrDie(), ctrl.Options{
		Scheme:                 scheme,
		Metrics:                metricsserver.Options{BindAddress: cfg.metricsAddr},
		HealthProbeBindAddress: cfg.probeAddr,
		LeaderElection:         cfg.enableLeaderElection && runOperator,
		LeaderElectionID:       "kubeocto.io",
	})
	if err != nil {
		setupLog.Error(err, "unable to start manager")
		os.Exit(1)
	}

	kubeClient, err := kubernetes.NewForConfig(mgr.GetConfig())
	if err != nil {
		setupLog.Error(err, "unable to create kubernetes clientset; pod logs and lm-eval Jobs will be limited")
	}

	if err := setupManagerRunnables(mgr, &cfg, kubeClient, runOperator, runAPI); err != nil {
		setupLog.Error(err, "unable to configure manager runnables")
		os.Exit(1)
	}

	setupLog.Info("starting kubeocto", "mode", cfg.mode, "operator", runOperator, "api", runAPI, "uiAuthMode", cfg.uiAuthMode)
	if err := mgr.Start(ctrl.SetupSignalHandler()); err != nil {
		setupLog.Error(err, "problem running manager")
		os.Exit(1)
	}
}

func envOrDefault(key, def string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return def
}

type multiStringFlag []string

func (m *multiStringFlag) String() string { return strings.Join(*m, ",") }
func (m *multiStringFlag) Set(v string) error {
	*m = append(*m, v)
	return nil
}

// runExportCLI implements `kubeocto export` to convert one or more KubeOcto Model YAML files
// (or a directory of YAMLs, optionally with ModelServer/ModelCache/PVC docs) into standalone
// Kubernetes PVC + Deployment + Service YAML.
func runExportCLI(args []string) int {
	fs := flag.NewFlagSet("export", flag.ContinueOnError)
	var files multiStringFlag
	var outPath string
	var portable bool
	var noService bool
	var noPVC bool
	var noKVPVC bool
	var namespace string
	var format string
	fs.Var(&files, "f", "Input KubeOcto YAML file, directory, or '-' for stdin (repeatable for multi-model export).")
	fs.StringVar(&outPath, "o", "", "Optional output file path (defaults to stdout).")
	fs.StringVar(&format, "format", "k8s", "Export format: 'k8s' (default: PVC + Deployment + Service) or 'kserve' (standalone InferenceService / LLMInferenceService).")
	fs.BoolVar(&portable, "portable", false, "Strip node hostname pinning and emit a single portable Deployment per Model.")
	fs.BoolVar(&noService, "no-service", false, "Omit generated v1 Service manifests.")
	fs.BoolVar(&noPVC, "no-pvc", false, "Omit connected PersistentVolumeClaim manifests (cache, volume, and KV-offload PVCs).")
	fs.BoolVar(&noKVPVC, "no-kv-pvc", false, "Omit KV-offload PersistentVolumeClaim manifest(s).")
	fs.StringVar(&namespace, "namespace", "", "Optional namespace override for exported manifests.")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if len(files) == 0 {
		files = append(files, "-")
	}

	var combined bytes.Buffer
	appendDoc := func(b []byte) {
		if combined.Len() > 0 {
			combined.WriteString("\n---\n")
		}
		combined.Write(b)
	}
	for _, p := range files {
		if p == "" || p == "-" {
			b, err := io.ReadAll(os.Stdin)
			if err != nil {
				fmt.Fprintf(os.Stderr, "error reading stdin: %v\n", err)
				return 1
			}
			appendDoc(b)
			continue
		}
		info, err := os.Stat(p)
		if err != nil {
			fmt.Fprintf(os.Stderr, "error accessing %s: %v\n", p, err)
			return 1
		}
		if info.IsDir() {
			entries, err := os.ReadDir(p)
			if err != nil {
				fmt.Fprintf(os.Stderr, "error reading directory %s: %v\n", p, err)
				return 1
			}
			var yamlFiles []string
			for _, e := range entries {
				if e.IsDir() {
					continue
				}
				lower := strings.ToLower(e.Name())
				if strings.HasSuffix(lower, ".yaml") || strings.HasSuffix(lower, ".yml") {
					yamlFiles = append(yamlFiles, filepath.Join(p, e.Name()))
				}
			}
			sort.Strings(yamlFiles)
			for _, yf := range yamlFiles {
				b, err := os.ReadFile(yf)
				if err != nil {
					fmt.Fprintf(os.Stderr, "error reading %s: %v\n", yf, err)
					return 1
				}
				appendDoc(b)
			}
			continue
		}
		b, err := os.ReadFile(p)
		if err != nil {
			fmt.Fprintf(os.Stderr, "error reading %s: %v\n", p, err)
			return 1
		}
		appendDoc(b)
	}

	opts := domain.DefaultExportOptions()
	opts.Portable = portable
	opts.IncludeService = !noService
	opts.IncludePVCs = !noPVC
	opts.IncludeKVOffloadPVC = !noPVC && !noKVPVC
	opts.Namespace = namespace
	opts.Format = format

	out, err := domain.ParseAndExportYAML(combined.Bytes(), opts)
	if err != nil {
		fmt.Fprintf(os.Stderr, "export failed: %v\n", err)
		return 1
	}

	if strings.TrimSpace(outPath) != "" {
		if err := os.WriteFile(outPath, out, 0o644); err != nil {
			fmt.Fprintf(os.Stderr, "error writing %s: %v\n", outPath, err)
			return 1
		}
		return 0
	}
	_, _ = os.Stdout.Write(out)
	return 0
}
