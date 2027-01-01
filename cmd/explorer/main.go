package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"maps"
	"net"
	neturl "net/url"
	"os"
	"os/signal"
	"sort"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/skyhook-io/radar/internal/app"
	"github.com/skyhook-io/radar/internal/auth"
	"github.com/skyhook-io/radar/internal/cloud"
	"github.com/skyhook-io/radar/internal/config"
	"github.com/skyhook-io/radar/internal/customrelations"
	"github.com/skyhook-io/radar/internal/diagnosecli"
	"github.com/skyhook-io/radar/internal/helm"
	"github.com/skyhook-io/radar/internal/k8s"
	mcppkg "github.com/skyhook-io/radar/internal/mcp"
	"github.com/skyhook-io/radar/internal/memlimit"
	"github.com/skyhook-io/radar/internal/reachability"
	"github.com/skyhook-io/radar/internal/server"
	versionpkg "github.com/skyhook-io/radar/internal/version"
	"github.com/skyhook-io/radar/internal/vulnerabilities"
	"github.com/skyhook-io/radar/internal/vulnintel"
	pkgauth "github.com/skyhook-io/radar/pkg/auth"
	"github.com/skyhook-io/radar/pkg/k8score"
	"github.com/skyhook-io/radar/pkg/prom"
	"golang.org/x/net/http/httpguts"
	authv1 "k8s.io/api/authorization/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/metadata"
	_ "k8s.io/client-go/plugin/pkg/client/auth" // Register all auth provider plugins (OIDC, GCP, Azure, etc.)
	"k8s.io/client-go/rest"
	"k8s.io/klog/v2"
)

var (
	version = "dev"
)

func main() {
	// Subcommand dispatch (before flag parsing — subcommands own their flags).
	if len(os.Args) > 1 && os.Args[1] == "check" {
		os.Exit(runCheckCommand(os.Args[2:], os.Stdout, os.Stderr))
	}
	// `radar diagnose <kind>/<name>` is a thin client for a RUNNING instance.
	if len(os.Args) > 1 && os.Args[1] == "diagnose" {
		os.Exit(diagnosecli.Run(os.Args[2:], func(url string) {
			app.OpenBrowser(url, "")
		}))
	}

	startupStart := time.Now()

	// Subcommand dispatch: `radar probe` runs a one-shot reachability probe and
	// exits - no server, no cluster client. The in-cluster reachability runner
	// executes this binary in that mode. Intercept before the server flag
	// parsing, since "probe" is a positional argument, not a flag.
	if len(os.Args) > 1 && os.Args[1] == "probe" {
		os.Exit(runProbeCommand(os.Args[2:]))
	}

	// Propagate the build-time version to the cloud dialer so the agent
	// advertises the real version (e.g. "1.5.5") on the tunnel handshake
	// instead of the "dev" default. Dockerfile + Makefile inject
	// `-X main.version=...`; mirror it here rather than adding a second
	// ldflags target so there's a single source of truth.
	cloud.Version = version
	versionpkg.SetCurrent(version)
	configureReachabilityImages()

	// `radar cloud <sub>` — the one subcommand family, dispatched before flag
	// parsing. Supported subcommands handle themselves and exit; the reserved
	// local-preview command exits with in-cluster installation guidance.
	if len(os.Args) >= 2 && os.Args[1] == "cloud" {
		runCloudSubcommand()
	}
	// `radar openobserve <sub>` manages local Radar's shared OpenObserve connection.
	if len(os.Args) >= 2 && os.Args[1] == "openobserve" {
		runOpenObserveSubcommand()
	}

	// Load persistent config (~/.radar/config.json) for flag defaults.
	// CLI flags override config file values.
	fileCfg, err := config.LoadForStartup()
	if err != nil {
		log.Fatal(err)
	}

	// Parse flags (defaults come from config file, falling back to hardcoded values)
	kubeconfig := flag.String("kubeconfig", fileCfg.Kubeconfig, "Path to primary kubeconfig file (default: ~/.kube/config)")
	remoteCluster := flag.Bool("remote-cluster", false, "Radar Cloud only. Read the cluster in --kubeconfig from a pod that runs on another cluster. Radar then reaches that cluster only through its API server, never by Service address, and turns off the local terminal, port-forward listeners and context switching. Requires --kubeconfig with one file")
	kubeconfigDir := flag.String("kubeconfig-dir", fileCfg.KubeconfigDirsFlag(), "Comma-separated directories containing additional kubeconfig files")
	namespace := flag.String("namespace", fileCfg.Namespace, "Initial namespace filter (empty = all namespaces)")
	namespaces := flag.String("namespaces", fileCfg.NamespacesFlag(), "Initial namespace filters as a comma-separated list (e.g. ns1,ns2,ns3). Use this when you can list resources in specific namespaces but cannot list namespaces cluster-wide.")
	port := flag.Int("port", fileCfg.PortOr(9280), "Server port")
	listenAddress := flag.String("listen-address", server.DefaultListenAddress, "HTTP listen IP address (IPv4 or IPv6), or localhost; loopback is local-only, other addresses (including 0.0.0.0) expose shared access")
	basePath := flag.String("base-path", "", "URL path prefix to serve Radar under, e.g. /radar (empty = root). Use when an ingress forwards a subpath without stripping it.")
	allowedHosts := flag.String("allowed-hosts", os.Getenv("RADAR_ALLOWED_HOSTS"), "Comma-separated hostnames, besides localhost, IP addresses and Kubernetes Service names, that an unauthenticated non-loopback listener answers (e.g. radar.internal). Requests for other hostnames are refused so DNS rebinding cannot reach Radar. Exact names or *.example.com for names under a domain; \"*\" turns the check off. Hosts from --trusted-origins are included. Env: RADAR_ALLOWED_HOSTS")
	trustedOrigins := flag.String("trusted-origins", os.Getenv("RADAR_TRUSTED_ORIGINS"), "Comma-separated origins, besides the address Radar is opened at, that may use Radar's API, including changes and terminals (e.g. http://radar.internal). Set this when a proxy in front of Radar rewrites the Host header and changes fail with \"Radar refused this request\". Exact origins only, no wildcards. Does not apply to /mcp (see RADAR_MCP_TRUSTED_ORIGINS). Env: RADAR_TRUSTED_ORIGINS")
	noBrowser := flag.Bool("no-browser", fileCfg.NoBrowser, "Don't auto-open browser")
	browser := flag.String("browser", fileCfg.Browser, "Browser to use when opening the UI (default: OS default browser; macOS app names supported)")
	noVersionCheck := flag.Bool("no-version-check", fileCfg.NoVersionCheck, "Disable automatic checks for newer Radar versions and releases (also enabled via RADAR_DISABLE_VERSION_CHECK=1)")
	devMode := flag.Bool("dev", false, "Development mode (serve frontend from filesystem)")
	showVersion := flag.Bool("version", false, "Show version and exit")
	historyLimit := flag.Int("history-limit", fileCfg.HistoryLimitOr(10000), "Maximum number of events to retain in timeline")
	debugEvents := flag.Bool("debug-events", false, "Enable verbose event debugging (logs all event drops)")
	fakeInCluster := flag.Bool("fake-in-cluster", false, "Simulate in-cluster mode for testing (shows kubectl copy buttons instead of port-forward)")
	disableHelmWrite := flag.Bool("disable-helm-write", false, "Disable Helm release writes, per-release source updates, values previews and manage_helm; also global repository/OCI changes without auth. Signed-in global source management and Cloud install/upgrade continue")
	showSecretsInLogs := flag.Bool("show-secrets-in-logs", fileCfg.ShowSecretsInLogs, "Show logs as they are in the log viewers and their downloads. By default Radar hides the passwords, keys and tokens it recognizes there. What AI agents read and reports made for sharing are redacted either way")
	disableExec := flag.Bool("disable-exec", false, "Disable pod exec: terminal, debug shells, pod file browsing, CloudNativePG sessions and MCP exec_pod")
	disableSelfUpgrade := flag.Bool("disable-self-upgrade", false, "Disable upgrading Radar from Radar Cloud, even when Radar's ServiceAccount may patch its own Deployment. Upgrade with Helm instead")
	disableLocalTerminal := flag.Bool("disable-local-terminal", false, "Disable the host local terminal")
	secretAccess := flag.String("secret-access", string(k8s.SecretAccessAuto), "Whether Radar's own identities read Secrets: auto (whenever its RBAC allows), manual (whenever its RBAC allows; set by the chart, which then grants no Secret access, so Radar reads Secrets only in the namespaces a cluster admin granted) or none (no Secret collection: Secrets, TLS Secret certificates, image pull Secrets, background Helm checks and traffic TLS client certificates are not read; requests made as a signed-in person still use their own access)")
	disableAutoPortForward := flag.Bool("disable-auto-port-forward", fileCfg.DisableAutoPortForward, "Never open port-forwards on Radar's own initiative (metrics, traffic, cost, Argo CD, Agent Substrate and Velero downloads); port-forwards you start still work")
	podShellDefault := flag.String("pod-shell-default", "", "Override the default pod exec shell command (runs as 'sh -c <value>'; empty = built-in bash -il → ash → sh cascade)")
	debugImage := flag.String("debug-image", fileCfg.DebugImage, "Image for ephemeral debug containers and node debug pods (empty = busybox:latest; point at a mirror for air-gapped/private-registry clusters)")
	reachabilityImage := flag.String("reachability-image", fileCfg.ReachabilityImage, "Image for the in-cluster reachability probe Job (empty = RADAR_IMAGE env, then the version-matched published Radar image; point at a mirror for air-gapped clusters)")
	listPageSize := flag.Int64("list-page-size", 0, "Load Pods and ReplicaSets in pages of this many objects when Radar first connects. 0 lets Radar choose: pages of 2000 when it reads a Kubernetes 1.34 to 1.36 cluster from outside, no pages otherwise. No effect where the first load is streamed. Try 2000 if a very large cluster fails to sync")
	rbacNamespaces := flag.String("rbac-namespaces", os.Getenv("RADAR_RBAC_NAMESPACES"), "Every namespace this install's ServiceAccount is granted, as a comma-separated list. Set by the Helm chart's rbac.namespaces. When the ServiceAccount cannot list namespaces cluster-wide, Radar treats this list as its complete namespace set. Env: RADAR_RBAC_NAMESPACES")
	namespaceScope := flag.Bool("namespace-scope", false, "Scope namespaced informer caches to a single namespace (multiple namespaces are not supported yet). Requires --namespace or a kubeconfig context namespace. Local mode can rescope by switching namespaces; auth/cloud mode locks to the startup namespace.")
	// Timeline storage options
	timelineStorage := flag.String("timeline-storage", fileCfg.TimelineStorageOr("memory"), "Timeline storage backend: memory, sqlite, or postgres")
	timelineDBPath := flag.String("timeline-db", fileCfg.TimelineDBPath, "Path to timeline database file (default: ~/.radar/timeline.db)")
	timelineRetention := flag.Duration("timeline-retention", fileCfg.TimelineRetentionOr(7*24*time.Hour), "How long to retain timeline events when --timeline-storage=sqlite or postgres (e.g. 168h, 720h). 0 disables age-based cleanup.")
	timelineMaxSize := flag.String("timeline-max-size", fileCfg.TimelineMaxSizeOr("1Gi"), "Maximum SQLite timeline storage size before pruning oldest events (e.g. 800Mi, 8Gi). 0 disables size-based pruning.")
	// AI investigation history
	aiHistory := flag.Bool("ai-history", fileCfg.AIHistoryOr(true), "Persist AI investigations (transcripts + conclusions) to ~/.radar/ai-runs.db so they survive restarts")
	// Traffic/metrics options
	prometheusURL := flag.String("prometheus-url", fileCfg.PrometheusURL, "Manual Prometheus/VictoriaMetrics URL (skips auto-discovery)")
	workloadSingleCluster := flag.Bool("prometheus-single-cluster", false, "Optional workload/PVC metrics scope override: assert that the backend contains only this Kubernetes cluster. Replaces automatic matching; not saved, and cleared when the cluster, backend or credentials change. Also applies to rightsizing, the node/HPA and other metrics charts, and OpenCost costs from the store.")
	workloadClusterLabels := map[string]string{}
	flag.Func("prometheus-cluster-label", "Optional workload/PVC metrics scope override, also used for the Caretta/Beyla/Istio traffic map on a metrics store you configured: exact label=value identifying this cluster, e.g. cluster=production (repeatable, ANDed). Alternative to --prometheus-single-cluster, with the same lifetime and scope; leave both unset for automatic matching.", func(raw string) error {
		key, value, ok := strings.Cut(raw, "=")
		if !ok {
			return fmt.Errorf("expected label=value")
		}
		if _, err := (prom.WorkloadMetricsScope{ClusterLabels: map[string]string{key: value}}).Matchers(); err != nil {
			return err
		}
		if _, exists := workloadClusterLabels[key]; exists {
			return fmt.Errorf("duplicate cluster label %q", key)
		}
		workloadClusterLabels[key] = value
		return nil
	})
	openCostCurrency := flag.String("opencost-currency", fileCfg.OpenCostCurrency, "Override the ISO 4217 currency label for OpenCost values (empty: auto-detect, then USD)")
	// --prometheus-header Key=Value, repeatable. Shared installations default to
	// the config file; any --prometheus-header flag replaces the file value rather
	// than merging (kubectl semantics: file is the default, CLI wins). Local
	// installations use only this launch's flags.
	promHeaders := newHeaderFlag(fileCfg.PrometheusHeaders)
	flag.Var(promHeaders, "prometheus-header", "HTTP header to send with Prometheus requests, e.g. 'Authorization=Bearer <token>' (repeatable). Required for auth-protected backends.")
	promHeadersFromEnv := newHeaderFromEnvFlag(fileCfg.PrometheusHeadersFromEnv)
	flag.Var(promHeadersFromEnv, "prometheus-header-from-env", "HTTP header to send with Prometheus requests, sourced from an env var, e.g. 'Authorization=PROMETHEUS_TOKEN' (repeatable).")
	lokiURL := flag.String("loki-url", "", "Loki URL for pod log history (skips auto-discovery)")
	lokiHeaders := newHeaderFlag(nil)
	flag.Var(lokiHeaders, "loki-header", "HTTP header to send with Loki requests, e.g. 'X-Scope-OrgID=tenant' (repeatable)")
	lokiCluster := flag.String("loki-cluster", "", "This cluster's value for the cluster label of a Loki shared by several clusters, or label=value (shared installations)")
	beylaJobSelector := flag.String("beyla-job-selector", "", `PromQL matcher fragment for Beyla Live Traffic, e.g. 'job=~"my-beyla.*"' (empty = *beyla* or *alloy* jobs). Workload charts use this override only with an explicit Prometheus scope flag and accept one job equality or regex matcher; automatic workload matching discovers custom jobs without it.`)
	// MCP server
	mcpFlags := config.RegisterMCPFlags(flag.CommandLine, fileCfg)
	mcpCatalogStdio := flag.Bool("mcp-catalog-stdio", false, "Start only the MCP catalog over stdio for registry/inspector introspection; skips Kubernetes initialization")
	mcpCatalogOnly := flag.Bool("mcp-catalog-only", false, "Start only the MCP endpoint for registry/inspector catalog introspection; skips Kubernetes initialization")
	mcpOAuth := flag.Bool("mcp-oauth", false, "Enable OAuth for remote MCP clients (OIDC mode, single replica only)")
	// Auth flags
	authMode := flag.String("auth-mode", "none", "Authentication mode: none, proxy, or oidc")
	authSecret := flag.String("auth-secret", "", "HMAC secret key for OIDC session cookies (auto-generated if empty)")
	authCookieTTL := flag.Duration("auth-cookie-ttl", 4*time.Hour, "OIDC session cookie TTL (sliding — extends on activity)")
	authUserHeader := flag.String("auth-user-header", "X-Forwarded-User", "Header for username (proxy mode)")
	authGroupsHeader := flag.String("auth-groups-header", "X-Forwarded-Groups", "Header for groups (proxy mode)")
	authProxyLogoutURL := flag.String("auth-proxy-logout-url", "", "URL the logout button redirects to in proxy mode, to tear down the upstream proxy session (e.g. oauth2-proxy's /oauth2/sign_out). The proxy must invalidate the session at this URL. Without this flag or --auth-proxy-logout-cookies, the upstream session stays active.")
	authProxyLogoutCookies := flag.String("auth-proxy-logout-cookies", "", "Comma-separated names of the auth proxy's session cookies, for example '_oauth2_proxy*' (* matches any characters). In proxy mode, logout deletes every matching cookie the browser sends, so the next request goes back through the proxy's sign-in. Use it when the proxy has no sign-out URL, or together with --auth-proxy-logout-url.")
	authOIDCIssuer := flag.String("auth-oidc-issuer", "", "OIDC issuer URL")
	authOIDCInternalIssuer := flag.String("auth-oidc-internal-issuer", "", "Internal OIDC issuer base URL used by Radar for discovery and derived server-side endpoints; tokens are still validated against --auth-oidc-issuer")
	authOIDCAuthorizationURL := flag.String("auth-oidc-authorization-url", "", "Browser-facing OIDC authorization endpoint URL (overrides discovery)")
	authOIDCTokenURL := flag.String("auth-oidc-token-url", "", "Server-side OIDC token endpoint URL (overrides discovery)")
	authOIDCUserInfoURL := flag.String("auth-oidc-userinfo-url", "", "Server-side OIDC userinfo endpoint URL (overrides discovery)")
	authOIDCJWKSURL := flag.String("auth-oidc-jwks-url", "", "Server-side OIDC JWKS endpoint URL (overrides discovery)")
	authOIDCClientID := flag.String("auth-oidc-client-id", "", "OIDC client ID")
	authOIDCClientSecret := flag.String("auth-oidc-client-secret", "", "OIDC client secret")
	authOIDCRedirectURL := flag.String("auth-oidc-redirect-url", "", "OIDC redirect URL")
	authOIDCUsernameClaim := flag.String("auth-oidc-username-claim", "", "ID token claim used as the Kubernetes username (must match kube-apiserver --oidc-username-claim); empty uses email, falling back to sub")
	authOIDCGroupsClaim := flag.String("auth-oidc-groups-claim", "groups", "JWT claim for groups")
	authOIDCScopes := flag.String("auth-oidc-scopes", "openid,profile,email,groups", "Comma-separated OAuth2 scopes requested at OIDC authorization (e.g. 'openid,profile,email,groups,offline_access')")
	authOIDCPostLogoutRedirectURL := flag.String("auth-oidc-post-logout-redirect-url", "", "URL to redirect after OIDC provider logout (must be registered with IdP)")
	authOIDCUsernamePrefix := flag.String("auth-oidc-username-prefix", "", "Prefix added to OIDC username for K8s impersonation (must match kube-apiserver --oidc-username-prefix)")
	authOIDCGroupsPrefix := flag.String("auth-oidc-groups-prefix", "", "Prefix added to OIDC groups for K8s impersonation (must match kube-apiserver --oidc-groups-prefix)")
	authOIDCInsecureSkipVerify := flag.Bool("auth-oidc-insecure-skip-verify", false, "Skip TLS certificate verification for OIDC provider (insecure, dev/test only)")
	authOIDCCACert := flag.String("auth-oidc-ca-cert", "", "Path to CA certificate file for OIDC provider TLS verification")
	authOIDCBackchannelLogout := flag.Bool("auth-oidc-backchannel-logout", false, "Enable OIDC Back-Channel Logout endpoint (single-replica only)")
	authOIDCEnablePKCE := flag.Bool("auth-oidc-enable-pkce", false, "Enable PKCE (S256) for the OIDC authorization-code flow (opt-in)")
	// Radar Hub flags — enable connected mode when --cloud-url is set.
	// Local-binary behavior is unchanged when these flags are empty. Each
	// flag falls back to an env var so Kubernetes deployments can source
	// the token from a Secret without exposing it in `ps` output.
	cloudURL := flag.String("cloud-url", os.Getenv("RADAR_CLOUD_URL"), "Radar Hub WebSocket URL (e.g. wss://api.radarhq.io/agent) — empty = local-only. Env: RADAR_CLOUD_URL")
	cloudToken := flag.String("cloud-token", os.Getenv("RADAR_CLOUD_TOKEN"), "Connection token from the Radar install flow (rhc_<random>). Env: RADAR_CLOUD_TOKEN")
	cloudClusterName := flag.String("cluster-name", os.Getenv("RADAR_CLOUD_CLUSTER_NAME"), "Human-readable cluster name shown in Radar (required with --cloud-url). With an enrollment key it is the exact name, and Radar picks one when it is empty. Env: RADAR_CLOUD_CLUSTER_NAME")
	cloudHubURL := flag.String("cloud-hub-url", os.Getenv("RADAR_CLOUD_HUB_URL"), "Radar Hub https:// address to join with an enrollment key. Replaces --cloud-url when --cloud-enrollment-key-file is set. Env: RADAR_CLOUD_HUB_URL")
	cloudEnrollmentKeyFile := flag.String("cloud-enrollment-key-file", os.Getenv("RADAR_CLOUD_ENROLLMENT_KEY_FILE"), "File holding a Radar Hub enrollment key (rhe_...). Radar joins the Hub with it on every start. Ignored when --cloud-token is set. Env: RADAR_CLOUD_ENROLLMENT_KEY_FILE")
	cloudEnrollmentServiceAccountTokenFile := flag.String("cloud-enrollment-service-account-token-file", os.Getenv("RADAR_CLOUD_ENROLLMENT_SERVICE_ACCOUNT_TOKEN_FILE"), "Projected ServiceAccount token file. Radar joins a Hub that has Cluster API join turned on by presenting this token; the token's audience must be the Hub address's scheme and host, without the path of a Hub served under one. Cannot be combined with an enrollment key or --cloud-token. Env: RADAR_CLOUD_ENROLLMENT_SERVICE_ACCOUNT_TOKEN_FILE")
	cloudCAFile := flag.String("cloud-ca-file", os.Getenv("RADAR_CLOUD_CA_FILE"), "With an enrollment key: PEM file of extra CA certificates to trust for the Radar Hub, read once at startup. Env: RADAR_CLOUD_CA_FILE")
	clusterNamePrefix := flag.String("cluster-name-prefix", os.Getenv("RADAR_CLUSTER_NAME_PREFIX"), "With an enrollment key: text put before the cluster name Radar picks. Ignored when --cluster-name is set. Env: RADAR_CLUSTER_NAME_PREFIX")
	clusterNameSuffix := flag.String("cluster-name-suffix", os.Getenv("RADAR_CLUSTER_NAME_SUFFIX"), "With an enrollment key: text put after the cluster name Radar picks. Ignored when --cluster-name is set. Env: RADAR_CLUSTER_NAME_SUFFIX")
	cloudInsecureSkipVerify := flag.Bool("cloud-insecure-skip-verify", os.Getenv("RADAR_CLOUD_INSECURE_SKIP_VERIFY") == "true", "Skip TLS verification on the Radar Hub tunnel — for trials against a Radar Cloud Self-Managed control plane with a self-signed cert (insecure: encrypted but not authenticated). Env: RADAR_CLOUD_INSECURE_SKIP_VERIFY")
	k8sCredentials := flag.String("auth-k8s-credentials", os.Getenv("RADAR_AUTH_K8S_CREDENTIALS"), "How Radar authenticates the Kubernetes calls it makes for a user: impersonate (default; Radar's ServiceAccount impersonates the user) or user-token (the user's own token, received with each request through the Radar Cloud tunnel; no impersonation). user-token requires RADAR_CLOUD_MODE and a verified tunnel. Env: RADAR_AUTH_K8S_CREDENTIALS")
	userTokenServer := flag.String("auth-k8s-user-token-server", os.Getenv("RADAR_AUTH_K8S_USER_TOKEN_SERVER"), "user-token mode only: https:// address to send calls made with a person's token to, instead of the API server Radar uses, such as an OIDC proxy in front of it. Radar's own calls still go to the API server. Env: RADAR_AUTH_K8S_USER_TOKEN_SERVER")
	userTokenServerCAFile := flag.String("auth-k8s-user-token-ca-file", os.Getenv("RADAR_AUTH_K8S_USER_TOKEN_CA_FILE"), "PEM file of the CA certificates Radar trusts for --auth-k8s-user-token-server, instead of the system roots. Radar reads it again when it changes, so a rotated CA needs no restart. Env: RADAR_AUTH_K8S_USER_TOKEN_CA_FILE")
	userTokenServerCASecret := flag.String("auth-k8s-user-token-ca-secret", os.Getenv("RADAR_AUTH_K8S_USER_TOKEN_CA_SECRET"), "<namespace>/<name> of a Secret holding the CA certificates Radar trusts for --auth-k8s-user-token-server, read through the Kubernetes API with Radar's own identity in the cluster Radar reads, so it may be in another namespace. Use instead of --auth-k8s-user-token-ca-file. Radar reads it again every minute. Env: RADAR_AUTH_K8S_USER_TOKEN_CA_SECRET")
	userTokenServerCASecretKey := flag.String("auth-k8s-user-token-ca-secret-key", os.Getenv("RADAR_AUTH_K8S_USER_TOKEN_CA_SECRET_KEY"), "Key in --auth-k8s-user-token-ca-secret that holds the PEM. Empty: ca.crt. Env: RADAR_AUTH_K8S_USER_TOKEN_CA_SECRET_KEY")
	userTokenServerName := flag.String("auth-k8s-user-token-tls-server-name", os.Getenv("RADAR_AUTH_K8S_USER_TOKEN_TLS_SERVER_NAME"), "Name Radar checks the certificate of --auth-k8s-user-token-server against, when it differs from the host in its address. Env: RADAR_AUTH_K8S_USER_TOKEN_TLS_SERVER_NAME")
	// Tunable deadlines for slow / high-latency / SSH-tunneled clusters.
	// Defaults preserve the original behavior. Each flag falls back to an
	// environment variable so Kubernetes deployments can source values from
	// a ConfigMap without exposing them in `ps`. Precedence: CLI flag wins
	// when explicitly set; otherwise env var; otherwise the default.
	contextSwitchTimeout := flag.Duration("context-switch-timeout", k8s.EnvDurationOr("RADAR_CONTEXT_SWITCH_TIMEOUT", 0), "Override the local target connectivity check (default: 5s, 11s with exec credentials) and synchronous switch initialization (default: 30s). Env: RADAR_CONTEXT_SWITCH_TIMEOUT")
	firstPaintBackstop := flag.Duration("first-paint-backstop", k8s.EnvDurationOr("RADAR_FIRST_PAINT_BACKSTOP", 5*time.Minute), "Hard upper bound on the initial critical-cache sync wait before Radar falls through to partial-data render (default: 5m). Env: RADAR_FIRST_PAINT_BACKSTOP")
	namespaceListTimeout := flag.Duration("namespace-list-timeout", k8s.EnvDurationOr("RADAR_NAMESPACE_LIST_TIMEOUT", 5*time.Second), "Timeout for the cluster-wide namespace LIST used to decide if the user is RBAC-namespace-restricted (default: 5s). Widen to 30s or more on slow control planes — a timeout here is misreported in the UI as 'Limited list — RBAC'. Env: RADAR_NAMESPACE_LIST_TIMEOUT")
	maxScopeCandidates := flag.Int("max-scope-candidates", k8s.EnvIntOr("RADAR_MAX_SCOPE_CANDIDATES", 20), "Cap on the namespace-fallback probe fanout for users who can list namespaces cluster-wide but not list a specific kind cluster-wide (default: 20). Raise for clusters with more than 20 namespaces to avoid silently marking kinds as denied in dropped namespaces. Env: RADAR_MAX_SCOPE_CANDIDATES")
	flag.Parse()
	if *noVersionCheck {
		versionpkg.SetDisabled(true)
	}
	if *workloadSingleCluster || len(workloadClusterLabels) > 0 {
		if _, err := (prom.WorkloadMetricsScope{SingleCluster: *workloadSingleCluster, ClusterLabels: workloadClusterLabels}).Matchers(); err != nil {
			log.Fatalf("Invalid workload metrics scope: %v", err)
		}
	}

	// An explicit --reachability-image override applies to BOTH probe paths. It must
	// win over the in-cluster self-read, so record it as the configured override
	// (checked ABOVE self-read), not as DefaultImageRef (the last-resort fallback,
	// below self-read - which would let radar's own pod image beat the operator's
	// explicit choice on the MCP path). REST passes the config as the override arg;
	// MCP has no server config, so it relies on this. Air-gapped mirrors work on both.
	if *reachabilityImage != "" {
		reachability.SetConfiguredImage(*reachabilityImage)
	}

	// Cloud-mode: Radar runs inside a customer cluster and connects to Radar Hub.
	// The ordinary TCP listener is health-only; the full handler is served over
	// the authenticated tunnel, which marks requests in-process before proxy
	// identity headers are accepted.
	// Force --auth-mode=proxy so Radar impersonates the Cloud user against
	// the K8s API instead of falling back to the ServiceAccount (which would
	// give every Cloud user full SA permissions).
	// Read once via the cloud package so we use the same normalized
	// parser (strconv.ParseBool — accepts true/1/T/TRUE etc.) as every
	// other site that reads RADAR_CLOUD_MODE. The resolved mode is included
	// in both the preflight line (so early failures retain it) and the startup
	// summary after the HTTP listener binds.
	cloudStart, err := resolveCloudStartup(cloudStartupFlags{
		CloudURL:                *cloudURL,
		Token:                   *cloudToken,
		ClusterName:             *cloudClusterName,
		InsecureSkipVerify:      *cloudInsecureSkipVerify,
		HubURL:                  *cloudHubURL,
		EnrollmentKeyFile:       *cloudEnrollmentKeyFile,
		ServiceAccountTokenFile: *cloudEnrollmentServiceAccountTokenFile,
		CAFile:                  *cloudCAFile,
		NamePrefix:              *clusterNamePrefix,
		NameSuffix:              *clusterNameSuffix,
		CloudMode:               cloud.Mode(),
		RemoteCluster:           *remoteCluster,
		PodNamespace:            os.Getenv("MY_POD_NAMESPACE"),
		HelmRelease:             os.Getenv("RADAR_HELM_RELEASE"),
	})
	if err != nil {
		log.Fatalf("%v", err)
	}
	for _, warning := range cloudStart.warnings {
		log.Printf("[cloud] WARNING: %s", warning)
	}
	cloudTunnelConfigured := cloudStart.mode != cloudOff
	if cloudTunnelConfigured {
		// KEV and EPSS come from Radar Cloud: once the tunnel connects,
		// Radar asks it for its copy. A Radar without Radar Cloud has none.
		vulnerabilities.ConfigureIntel(vulnintel.Config{Hub: func() (vulnintel.Hub, bool) {
			h, ok := cloud.CurrentHubAPI()
			return vulnintel.Hub{Origin: h.Origin, Token: h.Token, Client: h.Client}, ok
		}})
	}

	cloudMode := cloud.Mode()
	if cloudMode {
		if *authMode != "none" && *authMode != "proxy" {
			log.Fatalf("RADAR_CLOUD_MODE=true incompatible with --auth-mode=%q: Cloud owns authn, only 'proxy' is supported", *authMode)
		}
		*authMode = "proxy"
		// Pin the header names to the Cloud's wire contract. Operators don't
		// get to retarget these; Cloud always sends X-Forwarded-User/Groups.
		*authUserHeader = "X-Forwarded-User"
		*authGroupsHeader = "X-Forwarded-Groups"
		log.Printf("[cloud] RADAR_CLOUD_MODE=true: auth-mode forced to proxy, trusting tunnel-supplied identity headers")
	}
	if err := pkgauth.ValidateProxyLogoutCookies(parseCSV(*authProxyLogoutCookies)); err != nil {
		log.Fatalf("--auth-proxy-logout-cookies: %v", err)
	}
	credentialMode, err := pkgauth.ParseCredentialMode(*k8sCredentials)
	if err != nil {
		log.Fatalf("--auth-k8s-credentials: %v", err)
	}
	if credentialMode == pkgauth.CredentialsUserToken {
		if !cloudMode {
			log.Fatalf("--auth-k8s-credentials=user-token requires RADAR_CLOUD_MODE=true: the token arrives only through the Radar Cloud tunnel")
		}
		// Enrollment mode already refused an insecure or plaintext Hub URL,
		// and the agent address the Hub returns is checked the same way.
		if cloudStart.mode != cloudEnrollMode && (*cloudInsecureSkipVerify || cloud.ValidateWebSocketURL(*cloudURL) != nil) {
			log.Fatalf("--auth-k8s-credentials=user-token needs a verified tunnel (wss:// without --cloud-insecure-skip-verify; ws:// only to loopback): user tokens travel over it")
		}
		log.Printf("[auth] Kubernetes credentials: user-token (no impersonation)")
	}
	tokenServer, err := k8s.ParseUserTokenServer(*userTokenServer, *userTokenServerCAFile, *userTokenServerName)
	if err != nil {
		log.Fatalf("--auth-k8s-user-token-server: %v", err)
	}
	if *userTokenServerCASecret != "" || *userTokenServerCASecretKey != "" {
		if tokenServer == nil {
			log.Fatalf("--auth-k8s-user-token-ca-secret needs --auth-k8s-user-token-server")
		}
		ns, name, ok := strings.Cut(*userTokenServerCASecret, "/")
		if !ok {
			log.Fatalf("--auth-k8s-user-token-ca-secret must be <namespace>/<name>, not %q", *userTokenServerCASecret)
		}
		if err := tokenServer.UseCASecret(ns, name, *userTokenServerCASecretKey); err != nil {
			log.Fatalf("--auth-k8s-user-token-ca-secret: %v", err)
		}
	}
	if tokenServer != nil {
		if credentialMode != pkgauth.CredentialsUserToken {
			log.Fatalf("--auth-k8s-user-token-server needs --auth-k8s-credentials=user-token: only calls made with a person's token go there")
		}
		log.Printf("[auth] Calls made with a person's token go to %s", tokenServer.Host)
	}
	k8s.SetUserTokenServer(tokenServer)
	pkgauth.SetCredentialMode(credentialMode)
	if *showVersion {
		fmt.Printf("radar %s\n", version)
		os.Exit(0)
	}
	impersonation, err := pkgauth.ImpersonationConfigFromEnv(os.Getenv)
	if err != nil {
		log.Fatalf("%v", err)
	}
	pkgauth.SetImpersonationConfig(impersonation)
	if pkgauth.ConstrainedImpersonation() {
		log.Printf("[auth] Impersonation: constrained")
	}

	// Suppress verbose client-go logs (reflector errors, traces, etc.)
	klog.InitFlags(nil)
	_ = flag.Set("v", "0")
	_ = flag.Set("logtostderr", "false")
	_ = flag.Set("alsologtostderr", "false")
	klog.SetOutput(os.Stderr)

	log.Printf("Radar %s starting (mode=%s, auth=%s)...", version, startupModeName(cloudMode, joinedHubOrigin(cloudStart, *cloudURL)), *authMode)
	memlimit.Apply()

	// Validate flags
	switch *authMode {
	case "none", "proxy", "oidc":
		// valid
	default:
		log.Fatalf("Invalid --auth-mode %q: must be none, proxy, or oidc", *authMode)
	}
	parsedSecretAccess, err := k8s.ParseSecretAccess(*secretAccess)
	if err != nil {
		log.Fatal(err)
	}
	normalizedListenAddress, err := server.NormalizeListenAddress(*listenAddress)
	if err != nil {
		log.Fatalf("Invalid --listen-address %q: %v", *listenAddress, err)
	}
	normalizedBasePath, err := server.NormalizeBasePath(*basePath)
	if err != nil {
		log.Fatalf("Invalid --base-path %q: %v", *basePath, err)
	}
	parsedAllowedHosts, err := server.ParseAllowedHosts(*allowedHosts)
	if err != nil {
		log.Printf("WARNING: ignoring --allowed-hosts (RADAR_ALLOWED_HOSTS) entries Radar cannot use; requests for those hostnames will still be refused:\n%v", err)
	}
	parsedTrustedOrigins, err := server.ParseTrustedOrigins(*trustedOrigins)
	if err != nil {
		log.Printf("WARNING: ignoring --trusted-origins (RADAR_TRUSTED_ORIGINS) entries Radar cannot use; changes from those addresses will still be refused:\n%v", err)
	}
	// Radar Hub forwards root-relative paths over the tunnel and the ordinary
	// listener is health-only at the literal /api/health, so a prefixed router
	// would 404 both. Fail loudly instead of coming up broken. Both Cloud
	// signals are checked because the chart sets them together but they are
	// independent inputs, and either one alone is enough to break the prefix.
	if normalizedBasePath != "" && (*cloudURL != "" || cloudTunnelConfigured || cloud.Mode()) {
		log.Fatalf("--base-path is not supported in Radar Cloud mode (--cloud-url / --cloud-enrollment-key-file / RADAR_CLOUD_MODE): Radar Cloud owns the URL path")
	}
	timelineMaxSizeBytes, err := config.ParseByteSize(*timelineMaxSize)
	if err != nil {
		log.Fatalf("Invalid --timeline-max-size %q: %v", *timelineMaxSize, err)
	}
	normalizedOpenCostCurrency, err := config.NormalizeOpenCostCurrency(*openCostCurrency)
	if err != nil {
		log.Fatalf("Invalid --opencost-currency %q: %v", *openCostCurrency, err)
	}
	kubeconfigFlagSet := false
	kubeconfigDirsFlagSet := false
	namespaceFlagSet := false
	namespacesFlagSet := false
	openCostCurrencyFlagSet := false
	prometheusURLFlagSet := false
	lokiURLFlagSet := false
	flag.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "kubeconfig":
			kubeconfigFlagSet = true
		case "kubeconfig-dir":
			kubeconfigDirsFlagSet = true
		case "namespace":
			namespaceFlagSet = true
		case "namespaces":
			namespacesFlagSet = true
		case "opencost-currency":
			openCostCurrencyFlagSet = true
		case "prometheus-url":
			prometheusURLFlagSet = true
		case "loki-url":
			lokiURLFlagSet = true
		}
	})
	enablePprof, err := config.PprofOverrideFromEnv()
	if err != nil {
		log.Fatal(err)
	}
	mcpMode, err := mcpFlags.Resolve()
	if err != nil {
		log.Fatal(err)
	}
	// Catalog entrypoints enable MCP even when the saved default disables it.
	noMCPExplicit := false
	flag.Visit(func(f *flag.Flag) {
		if f.Name == "no-mcp" {
			noMCPExplicit = f.Value.String() == "true"
		}
	})
	if *mcpCatalogOnly && noMCPExplicit {
		log.Fatalf("--mcp-catalog-only cannot be combined with --no-mcp")
	}
	if *mcpCatalogStdio && noMCPExplicit {
		log.Fatalf("--mcp-catalog-stdio cannot be combined with --no-mcp")
	}
	resolvedNamespace, resolvedNamespaces, err := app.ResolveNamespaceSelection(*namespace, *namespaces, namespaceFlagSet, namespacesFlagSet)
	if err != nil {
		log.Fatalf("%v", err)
	}
	if *namespaceScope && len(resolvedNamespaces) > 1 {
		log.Fatalf("--namespace-scope supports a single namespace; use --namespace instead of --namespaces with multiple values")
	}
	if *namespaceScope && len(resolvedNamespaces) == 1 {
		resolvedNamespace = resolvedNamespaces[0]
		resolvedNamespaces = nil
	}
	resolvedRBACNamespaces := app.ParseNamespaces(*rbacNamespaces)
	if *namespaceScope && len(resolvedRBACNamespaces) > 0 {
		log.Fatalf("--namespace-scope cannot be combined with --rbac-namespaces")
	}
	if err := app.CheckNamespaceCount(resolvedNamespaces, *maxScopeCandidates); err != nil {
		log.Fatalf("%v", err)
	}
	resolvedKubeconfig, resolvedKubeconfigDirs := app.ResolveKubeconfigSelection(
		*kubeconfig, *kubeconfigDir, kubeconfigFlagSet, kubeconfigDirsFlagSet,
	)
	mcpEnabled := mcpMode.Enabled
	if *mcpOAuth && (!mcpEnabled || *authMode != "oidc" || *cloudURL != "" || cloud.Mode() || *mcpCatalogOnly || *mcpCatalogStdio) {
		log.Fatal("--mcp-oauth requires OIDC authentication and MCP enabled in a standalone deployment")
	}
	if *mcpCatalogOnly || *mcpCatalogStdio {
		mcpEnabled = true
	}

	// Hub origin overrides for self-hosted control planes. When only the API
	// origin is set, the frontend origin defaults to the same host — the
	// self-hosted stack serves web + API from one origin; the hosted pair
	// (api./app.radarhq.io) stays the default otherwise.
	hubAPIURL, hubAppURL, err := cloud.ResolveHubOriginsFromEnv()
	if err != nil {
		log.Fatalf("%v", err)
	}

	cfg := app.AppConfig{
		Kubeconfig:                  resolvedKubeconfig,
		KubeconfigDirs:              resolvedKubeconfigDirs,
		Namespace:                   resolvedNamespace,
		Namespaces:                  resolvedNamespaces,
		RBACNamespaces:              resolvedRBACNamespaces,
		Port:                        *port,
		ListenAddress:               normalizedListenAddress,
		ShowRemoteAccessHint:        true,
		BasePath:                    normalizedBasePath,
		TrustedOrigins:              parsedTrustedOrigins,
		AllowedHosts:                parsedAllowedHosts,
		NoBrowser:                   *noBrowser,
		Browser:                     *browser,
		DevMode:                     *devMode,
		EnablePprof:                 enablePprof,
		HistoryLimit:                *historyLimit,
		DebugEvents:                 *debugEvents,
		FakeInCluster:               *fakeInCluster,
		RemoteCluster:               *remoteCluster,
		DisableHelmWrite:            *disableHelmWrite,
		ShowSecretsInLogs:           *showSecretsInLogs,
		DisableExec:                 *disableExec,
		DisableSelfUpgrade:          *disableSelfUpgrade,
		SecretAccess:                parsedSecretAccess,
		DisableAutoPortForward:      *disableAutoPortForward,
		DisableLocalTerminal:        *disableLocalTerminal,
		PodShellDefault:             *podShellDefault,
		DebugImage:                  *debugImage,
		ReachabilityImage:           *reachabilityImage,
		ListPageSize:                *listPageSize,
		NamespaceScope:              *namespaceScope,
		TimelineStorage:             *timelineStorage,
		TimelineDBPath:              *timelineDBPath,
		TimelinePostgresDSN:         os.Getenv("RADAR_TIMELINE_POSTGRES_DSN"),
		TimelineRetention:           *timelineRetention,
		TimelineMaxSizeBytes:        timelineMaxSizeBytes,
		PrometheusURL:               *prometheusURL,
		OpenCostCurrency:            normalizedOpenCostCurrency,
		OpenCostFlagSet:             openCostCurrencyFlagSet,
		CostSource:                  fileCfg.CostSource,
		KubecostURL:                 fileCfg.KubecostURL,
		KubecostAPIKey:              fileCfg.KubecostAPIKey,
		KubecostAPIKeyContext:       fileCfg.KubecostAPIKeyContext,
		KubecostClusterID:           fileCfg.KubecostClusterID,
		KubecostClusterIDContext:    fileCfg.KubecostClusterIDContext,
		PrometheusHeaders:           promHeaders.value(),
		PrometheusSavedURL:          fileCfg.PrometheusURL,
		PrometheusLiteralHeaderFlag: promHeaders.overrides,
		PrometheusEnvHeaderFlag:     promHeadersFromEnv.overrides,
		PrometheusHeadersFromEnv:    promHeadersFromEnv.value(),
		PrometheusURLFlag:           prometheusURLFlagSet,
		PrometheusHeaderFlags:       promHeaders.overrides || promHeadersFromEnv.overrides,
		LokiURL:                     *lokiURL,
		LokiHeaders:                 lokiHeaders.value(),
		LokiURLFlag:                 lokiURLFlagSet,
		LokiHeaderFlag:              lokiHeaders.overrides,
		LokiCluster:                 *lokiCluster,
		BeylaJobSelector:            *beylaJobSelector,
		WorkloadMetricsScope:        prom.WorkloadMetricsScope{SingleCluster: *workloadSingleCluster, ClusterLabels: workloadClusterLabels},
		MCPEnabled:                  mcpEnabled,
		MCPReadOnly:                 mcpMode.ReadOnly,
		MCPExecTools:                mcpFlags.ExecToolsEnabled(),
		MCPHTTPTools:                mcpFlags.HTTPToolsEnabled(),
		MCPOAuthEnabled:             *mcpOAuth,
		AIHistory:                   *aiHistory,
		AIHistoryDBPath:             fileCfg.AIHistoryDBPath,
		Version:                     version,
		HubAPIURL:                   hubAPIURL,
		HubAppURL:                   hubAppURL,
		CloudTunnelConfigured:       cloudTunnelConfigured,
		// The raw variable, not hubAppURL: that one is derived from RADAR_HUB_URL
		// when unset, and a derived value must not override the joined Hub.
		JoinedHubOrigin:   joinedHubOrigin(cloudStart, *cloudURL),
		HubAppURLExplicit: strings.TrimSpace(os.Getenv("RADAR_HUB_APP_URL")) != "",
		AuthConfig: auth.Config{
			Mode:                      *authMode,
			TokenReviewer:             k8s.ReviewUserToken,
			TokenReviewViaProxy:       tokenServer != nil,
			Secret:                    *authSecret,
			CookieTTL:                 *authCookieTTL,
			UserHeader:                *authUserHeader,
			GroupsHeader:              *authGroupsHeader,
			ProxyLogoutURL:            *authProxyLogoutURL,
			ProxyLogoutCookies:        parseCSV(*authProxyLogoutCookies),
			OIDCIssuer:                *authOIDCIssuer,
			OIDCInternalIssuer:        *authOIDCInternalIssuer,
			OIDCAuthorizationURL:      *authOIDCAuthorizationURL,
			OIDCTokenURL:              *authOIDCTokenURL,
			OIDCUserInfoURL:           *authOIDCUserInfoURL,
			OIDCJWKSURL:               *authOIDCJWKSURL,
			OIDCClientID:              *authOIDCClientID,
			OIDCClientSecret:          *authOIDCClientSecret,
			OIDCRedirectURL:           *authOIDCRedirectURL,
			OIDCUsernameClaim:         *authOIDCUsernameClaim,
			OIDCGroupsClaim:           *authOIDCGroupsClaim,
			OIDCScopes:                parseCSV(*authOIDCScopes),
			OIDCPostLogoutRedirectURL: *authOIDCPostLogoutRedirectURL,
			OIDCUsernamePrefix:        *authOIDCUsernamePrefix,
			OIDCGroupsPrefix:          *authOIDCGroupsPrefix,
			OIDCInsecureSkipVerify:    *authOIDCInsecureSkipVerify,
			OIDCCACert:                *authOIDCCACert,
			OIDCBackchannelLogout:     *authOIDCBackchannelLogout,
			OIDCEnablePKCE:            *authOIDCEnablePKCE,
		},
	}

	if (*mcpCatalogOnly || *mcpCatalogStdio) && !cfg.FakeInCluster {
		cfg.MCPHTTPTools = false
	}

	// Set global flags
	app.SetGlobals(cfg)

	if *mcpCatalogStdio {
		mode := "full"
		if mcpMode.ReadOnly {
			mode = "read-only"
		}
		log.Printf("MCP catalog stdio mode enabled (%s): skipping Kubernetes initialization", mode)
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		if err := mcppkg.RunStdioMode(ctx, mcpMode.ReadOnly, !cfg.AuthConfig.Enabled() && !cfg.CloudTunnelConfigured); err != nil && !errors.Is(err, context.Canceled) {
			log.Fatalf("MCP stdio server failed: %v", err)
		}
		return
	}

	if *mcpCatalogOnly {
		log.Printf("MCP catalog-only mode enabled: skipping Kubernetes initialization")
		cfg.NoBrowser = true
		srv := app.CreateServer(cfg)
		_, rootCancel := startServer(srv, startupStart)
		defer rootCancel()
		select {}
	}

	// Apply tunable k8s deadlines BEFORE any goroutine reads them. The
	// setter is a no-op for zero values (preserves the default); each non-
	// zero entry mutates the corresponding exported variable in the k8s
	// package. Must run before InitializeK8s so the first connect attempt
	// already observes the operator-chosen bounds.
	k8s.EnableReachabilityChecks()
	k8s.ConfigureDeadlines(k8s.DeadlineOptions{
		ContextSwitchTimeout: *contextSwitchTimeout,
		FirstPaintBackstop:   *firstPaintBackstop,
		NamespaceListTimeout: *namespaceListTimeout,
		MaxScopeCandidates:   *maxScopeCandidates,
	})

	app.LoadCustomRelations()

	// Initialize K8s client (local only — parses kubeconfig, no network)
	t := time.Now()
	if err := app.InitializeK8s(cfg); err != nil {
		log.Fatalf("%v", err)
	}
	k8s.LogTiming(" K8s client init: %v", time.Since(t))

	// Build timeline config and register callbacks
	t = time.Now()
	timelineStoreCfg, err := app.BuildTimelineStoreConfig(cfg)
	if err != nil {
		log.Fatalf("Invalid timeline configuration: %v", err)
	}
	cfg = app.RegisterCallbacks(cfg, timelineStoreCfg)
	k8s.LogTiming(" Callbacks registered: %v", time.Since(t))

	// Create server
	t = time.Now()
	srv := app.CreateServer(cfg)
	k8s.LogTiming(" Server created: %v", time.Since(t))
	app.WatchCustomRelations(srv)

	rootCtx, rootCancel := startServer(srv, startupStart)
	defer rootCancel()
	if cfg.AuthConfig.Enabled() {
		go k8s.RunImpersonationProbeLoop(rootCtx)
	}

	// Open browser — server is confirmed ready to accept connections
	if !cfg.NoBrowser {
		targetURL := "http://" + srv.ActualAddr() + cfg.BasePath
		if cfg.BasePath != "" {
			targetURL += "/"
		}
		if len(cfg.Namespaces) > 0 {
			targetURL += "?namespaces=" + neturl.QueryEscape(strings.Join(cfg.Namespaces, ","))
		} else if cfg.Namespace != "" {
			targetURL += "?namespace=" + neturl.QueryEscape(cfg.Namespace)
		}
		go app.OpenBrowser(targetURL, cfg.Browser)
	}

	// Now initialize cluster connection and caches (browser will see progress via SSE)
	app.InitializeCluster()
	k8s.LogTiming(" Total startup (to connected): %v", time.Since(startupStart))

	// With a Hub configured, dial out to it and serve the existing router
	// over yamux-tunneled streams. No behavior change when none is.
	if cloudStart.mode != cloudOff {
		// The CA fingerprints must describe the cluster whose identity the
		// tunnel carries. With a switchable kubeconfig that is the connection
		// the identity was read from: the start connection, or the one
		// enrollment last read the cluster UID through. In-cluster and fixed
		// remote targets cannot switch, so they read the current connection and
		// pick up a reloaded CA bundle.
		var identityConn atomic.Pointer[k8s.Connection]
		identityConn.Store(k8s.Current())
		tunnelConn := func() *k8s.Connection {
			if k8s.IsInCluster() || k8s.FixedTarget() {
				return k8s.Current()
			}
			return identityConn.Load()
		}
		go func() {
			defer func() {
				if r := recover(); r != nil {
					log.Printf("[cloud] panic in cloud tunnel: %v — local Radar continues to serve", r)
					cloud.RecordJoinStopped()
				}
			}()
			// Try to discover the external API server URL from
			// kube-public/cluster-info so the hub can correlate this
			// cluster against Argo CD's destination references. Best-
			// effort: empty when the ConfigMap is absent (managed K8s)
			// or RBAC denies the read. 3s timeout — the connect path
			// shouldn't block on a single ConfigMap GET.
			discoverCtx, cancel := context.WithTimeout(rootCtx, 3*time.Second)
			apiServerURL := cloud.DiscoverAPIServerURL(discoverCtx, k8s.GetClient())
			cancel()
			namespace := os.Getenv("MY_POD_NAMESPACE")
			deploymentName := os.Getenv("MY_DEPLOYMENT_NAME")
			helmRelease := os.Getenv("RADAR_HELM_RELEASE")
			chartVersion := os.Getenv("RADAR_CHART_VERSION")
			// With --remote-cluster the client belongs to another cluster, not to
			// the one this pod's Deployment is in.
			if client := k8s.GetClient(); chartVersion == "" && client != nil && k8s.IsInCluster() {
				chartVersion = helm.InstalledRadarChart(rootCtx, client, namespace, deploymentName)
			}
			tunnel := cloud.Config{
				Namespace:    namespace,
				Release:      helmRelease,
				ChartVersion: chartVersion,
				APIServerURL: apiServerURL,
				ClusterCAFingerprints: func() []string {
					if c := tunnelConn(); c != nil {
						return cloud.DiscoverClusterCAFingerprints(c.Config())
					}
					return nil
				},
				InsecureSkipVerify: *cloudInsecureSkipVerify,
				SelfUpgradeAvailable: func() bool {
					c := tunnelConn()
					return canSelfUpgrade(rootCtx, c.ClientInterface(), c.Config(), namespace, deploymentName)
				},
				Handler:         srv.Handler(),
				OnMetricsSource: func(d cloud.MetricsSourceDecision) { app.ApplyHubMetricsSource(cfg.IntegrationRuntime, d) },
				OnCustomRelations: func(r cloud.CustomRelationsResponse) {
					_ = customrelations.Default.SetHub(r.Revision, r.YAML)
				},
				CustomRelationsRevision: customrelations.Default.HubRevision,
			}
			var runErr error
			if cloudStart.mode == cloudEnrollMode {
				if k8s.GetClient() == nil {
					log.Printf("[cloud] cannot join the Hub: no Kubernetes client, so this cluster's identity cannot be read")
					cloud.RecordJoinStopped()
					return
				}
				runErr = cloud.RunEnrollment(rootCtx, cloud.EnrollmentConfig{
					HubOrigin:               cloudStart.hubOrigin,
					KeyFile:                 *cloudEnrollmentKeyFile,
					ServiceAccountTokenFile: *cloudEnrollmentServiceAccountTokenFile,
					CA:                      cloudStart.ca,
					// Called until the cluster UID resolves; each call reads the
					// current connection, so rebuilt credentials are used.
					Client: func() kubernetes.Interface {
						c := k8s.Current()
						identityConn.Store(c)
						return c.ClientInterface()
					},
					Namespace: namespace,
					Release:   helmRelease,
					Names:     cloudStart.names,
					Facts:     enrollmentFacts,
					Tunnel:    tunnel,
				})
			} else {
				tunnel.URL = *cloudURL
				tunnel.Token = *cloudToken
				tunnel.ClusterID = *cloudClusterName
				tunnel.ClusterName = *cloudClusterName
				runErr = cloud.Run(rootCtx, tunnel)
			}
			if runErr != nil && !errors.Is(runErr, context.Canceled) {
				log.Printf("[cloud] tunnel exited: %v", runErr)
				cloud.RecordJoinStopped()
			}
		}()
	}

	// Track opens and maybe prompt to star the repo on GitHub (non-blocking)
	app.MaybePromptGitHubStar()

	// Block forever (server is running in background)
	select {}
}

func startServer(srv *server.Server, startupStart time.Time) (context.Context, context.CancelFunc) {
	// Root context cancelled on SIGINT/SIGTERM. Long-running background
	// workers (cloud tunnel, etc.) observe this to shut down cleanly before
	// the process exits.
	rootCtx, rootCancel := context.WithCancel(context.Background())

	// Handle shutdown signals
	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)

	go func() {
		<-sigCh
		rootCancel()
		app.Shutdown(srv)
		os.Exit(0)
	}()

	// Start server in background — wait for it to actually bind the port
	ready := make(chan struct{})
	go func() {
		if err := srv.StartWithReady(ready); err != nil {
			// "use of closed network connection" is expected when the listener
			// is closed during graceful shutdown — not an actual error.
			if !errors.Is(err, net.ErrClosed) {
				log.Fatalf("Server error: %v", err)
			}
		}
	}()
	<-ready
	k8s.LogTiming(" Server listening: %v (since start)", time.Since(startupStart))

	// Write port file so MCP clients can discover the running server
	app.WriteMCPPortFile(srv.ActualAddr(), srv.BasePath())

	return rootCtx, rootCancel
}

func parseCSV(s string) []string {
	parts := strings.Split(s, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// headerFlag is a flag.Value that accumulates repeated --prometheus-header
// Key=Value pairs into a map. The first Set call after construction wipes any
// defaults populated from the config file (kubectl-style: file = default, CLI
// wins outright instead of merging). Local installations ignore the file
// defaults; see preparePrometheusConfiguration.
type headerFlag struct {
	m         map[string]string
	overrides bool
}

func newHeaderFlag(defaults map[string]string) *headerFlag {
	out := make(map[string]string, len(defaults))
	for k, v := range defaults {
		if !httpguts.ValidHeaderFieldName(k) {
			log.Printf("[config] Dropping invalid prometheus header name %q (must be RFC 7230 tokens)", k)
			continue
		}
		if !httpguts.ValidHeaderFieldValue(v) {
			log.Printf("[config] Dropping prometheus header %q: value contains control characters", k)
			continue
		}
		out[k] = v
	}
	return &headerFlag{m: out}
}

// value returns a defensive copy of the accumulated headers (nil if empty).
func (h *headerFlag) value() map[string]string {
	if len(h.m) == 0 {
		return nil
	}
	out := make(map[string]string, len(h.m))
	maps.Copy(out, h.m)
	return out
}

func (h *headerFlag) String() string {
	if len(h.m) == 0 {
		return ""
	}
	keys := make([]string, 0, len(h.m))
	for k := range h.m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, k+"="+h.m[k])
	}
	return strings.Join(parts, ",")
}

func (h *headerFlag) Set(raw string) error {
	idx := strings.IndexByte(raw, '=')
	if idx <= 0 {
		return fmt.Errorf("expected Key=Value, got %q", raw)
	}
	key := strings.TrimSpace(raw[:idx])
	val := raw[idx+1:]
	if key == "" {
		return fmt.Errorf("empty header key in %q", raw)
	}
	// Reject anything net/http would silently corrupt or refuse at send time
	// (control bytes, separators in the key, CR/LF in the value — the classic
	// CRLF-injection vector for header smuggling).
	if !httpguts.ValidHeaderFieldName(key) {
		return fmt.Errorf("invalid header name %q (must be RFC 7230 tokens)", key)
	}
	if !httpguts.ValidHeaderFieldValue(val) {
		return fmt.Errorf("invalid header value for %q (control characters not allowed)", key)
	}
	if !h.overrides {
		// First CLI flag wipes file defaults — all-or-nothing replacement.
		h.m = make(map[string]string)
		h.overrides = true
	}
	h.m[key] = val
	return nil
}

type headerFromEnvFlag struct {
	m         map[string]string
	overrides bool
}

func newHeaderFromEnvFlag(defaults map[string]string) *headerFromEnvFlag {
	out := make(map[string]string, len(defaults))
	for k, v := range defaults {
		k = strings.TrimSpace(k)
		v = strings.TrimSpace(v)
		if !httpguts.ValidHeaderFieldName(k) {
			log.Printf("[config] Dropping invalid prometheus header-from-env name %q (must be RFC 7230 tokens)", k)
			continue
		}
		if !app.ValidEnvVarName(v) {
			log.Printf("[config] Dropping prometheus header-from-env %q: invalid env var name %q", k, v)
			continue
		}
		out[k] = v
	}
	return &headerFromEnvFlag{m: out}
}

func (h *headerFromEnvFlag) value() map[string]string {
	if len(h.m) == 0 {
		return nil
	}
	out := make(map[string]string, len(h.m))
	maps.Copy(out, h.m)
	return out
}

func (h *headerFromEnvFlag) String() string {
	if len(h.m) == 0 {
		return ""
	}
	keys := make([]string, 0, len(h.m))
	for k := range h.m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, k+"="+h.m[k])
	}
	return strings.Join(parts, ",")
}

func (h *headerFromEnvFlag) Set(raw string) error {
	idx := strings.IndexByte(raw, '=')
	if idx <= 0 {
		return fmt.Errorf("expected Key=ENV_VAR, got %q", raw)
	}
	key := strings.TrimSpace(raw[:idx])
	envName := strings.TrimSpace(raw[idx+1:])
	if key == "" {
		return fmt.Errorf("empty header key in %q", raw)
	}
	if !httpguts.ValidHeaderFieldName(key) {
		return fmt.Errorf("invalid header name %q (must be RFC 7230 tokens)", key)
	}
	if !app.ValidEnvVarName(envName) {
		return fmt.Errorf("invalid env var name %q for header %q", envName, key)
	}
	if !h.overrides {
		h.m = make(map[string]string)
		h.overrides = true
	}
	h.m[key] = envName
	return nil
}

// A chart flag can go stale after an image-only upgrade. Probe the actual
// reads and check patch permission on the named Deployment (resourceNames).
func canSelfUpgrade(ctx context.Context, client kubernetes.Interface, cfg *rest.Config, namespace, deploymentName string) bool {
	if k8s.ForceDisableSelfUpgrade || k8s.ForceDisableSecretCollection || !versionpkg.CanSelfUpgradeFrom(versionpkg.Current) {
		return false
	}
	if namespace == "" || deploymentName == "" || client == nil || cfg == nil {
		return false
	}
	probeCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	review := &authv1.SelfSubjectAccessReview{
		Spec: authv1.SelfSubjectAccessReviewSpec{ResourceAttributes: &authv1.ResourceAttributes{
			Namespace: namespace, Group: "apps", Resource: "deployments", Name: deploymentName, Verb: "patch",
		}},
	}
	result, err := client.AuthorizationV1().SelfSubjectAccessReviews().Create(probeCtx, review, metav1.CreateOptions{})
	if err != nil {
		log.Printf("[cloud] self-upgrade capability probe failed, advertising unavailable: %v", err)
		return false
	}
	if !result.Status.Allowed {
		return false
	}
	deploy, err := client.AppsV1().Deployments(namespace).Get(probeCtx, deploymentName, metav1.GetOptions{})
	if err != nil {
		return false
	}
	release, err := server.SelfUpgradeRelease(deploy)
	if err != nil {
		return false
	}
	// Avoid downloading the release manifest on every tunnel recheck.
	meta, err := metadata.NewForConfig(cfg)
	if err != nil {
		return false
	}
	secrets := schema.GroupVersionResource{Version: "v1", Resource: "secrets"}
	list, err := meta.Resource(secrets).Namespace(namespace).List(probeCtx, metav1.ListOptions{
		LabelSelector: labels.Set{"owner": "helm", "name": release}.String(),
		FieldSelector: "type=" + string(k8score.HelmReleaseSecretType),
		Limit:         1,
	})
	return err == nil && len(list.Items) > 0
}
