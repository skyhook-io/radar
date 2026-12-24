package server

import (
	"bytes"
	"context"
	"embed"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"maps"
	"net"
	"net/http"
	"net/http/pprof"
	"net/url"
	"os"
	pathpkg "path"
	"reflect"
	"regexp"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
	"github.com/go-chi/cors"
	"golang.org/x/sync/singleflight"
	appsv1 "k8s.io/api/apps/v1"
	autoscalingv2 "k8s.io/api/autoscaling/v2"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
	"k8s.io/client-go/tools/remotecommand"

	"github.com/skyhook-io/radar/internal/ai"
	"github.com/skyhook-io/radar/internal/argocd"
	"github.com/skyhook-io/radar/internal/auth"
	"github.com/skyhook-io/radar/internal/cloud"
	"github.com/skyhook-io/radar/internal/config"
	"github.com/skyhook-io/radar/internal/connectionruntime"
	"github.com/skyhook-io/radar/internal/connections"
	"github.com/skyhook-io/radar/internal/helm"
	"github.com/skyhook-io/radar/internal/images"
	"github.com/skyhook-io/radar/internal/investigationrefs"
	"github.com/skyhook-io/radar/internal/issues"
	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/internal/opencost"
	prometheuspkg "github.com/skyhook-io/radar/internal/prometheus"
	"github.com/skyhook-io/radar/internal/readscope"
	"github.com/skyhook-io/radar/internal/resourceactions"
	"github.com/skyhook-io/radar/internal/settings"
	"github.com/skyhook-io/radar/internal/timeline"
	"github.com/skyhook-io/radar/internal/updater"
	"github.com/skyhook-io/radar/internal/upgrade"
	"github.com/skyhook-io/radar/internal/usagedata"
	"github.com/skyhook-io/radar/internal/version"
	"github.com/skyhook-io/radar/internal/vulnerabilities"
	aicontext "github.com/skyhook-io/radar/pkg/ai/context"
	"github.com/skyhook-io/radar/pkg/argoapi"
	pkgauth "github.com/skyhook-io/radar/pkg/auth"
	"github.com/skyhook-io/radar/pkg/capacityapi"
	"github.com/skyhook-io/radar/pkg/conditions"
	"github.com/skyhook-io/radar/pkg/configrefs"
	"github.com/skyhook-io/radar/pkg/hpadiag"
	"github.com/skyhook-io/radar/pkg/k8score"
	"github.com/skyhook-io/radar/pkg/ownership"
	"github.com/skyhook-io/radar/pkg/perfstats"
	"github.com/skyhook-io/radar/pkg/prom"
	"github.com/skyhook-io/radar/pkg/rbac"
	"github.com/skyhook-io/radar/pkg/readreason"
	pkgactions "github.com/skyhook-io/radar/pkg/resourceactions"
	"github.com/skyhook-io/radar/pkg/resourceid"
	"github.com/skyhook-io/radar/pkg/sveltos"
	topology "github.com/skyhook-io/radar/pkg/topology"
	"github.com/skyhook-io/radar/pkg/urlutil"
)

// Server is the Explorer HTTP server
type Server struct {
	secretReveals secretRevealLimits
	contextSwitch k8s.ContextSwitchTracker
	// gpuFleetSnapshot, when set, replaces the bound connection's fleet GPU
	// advisory read (tests).
	gpuFleetSnapshot        func(context.Context) (prometheuspkg.GPUFleetSnapshot, error)
	router                  *chi.Mux
	broadcaster             *SSEBroadcaster
	portForwards            *PortForwardManager
	execSessions            *execSessionManager
	vitalsMetrics           vitalsMetricsMemo
	port                    int
	portFallback            bool
	listenAddress           string
	basePath                string
	startupLog              bool
	remoteAccessHint        bool
	devMode                 bool
	enablePprof             *bool
	trustedOrigins          map[string]struct{} // normalized; see browserOriginAllowed
	allowedHosts            map[string]struct{} // normalized hostnames; see sharedListenerHostAllowed
	allowAnyHost            bool
	staticFS                fs.FS
	startTime               time.Time
	listener                net.Listener
	updater                 *updater.Updater
	mcpHandler              http.Handler
	mcpApplyHandler         http.Handler
	mcpReadOnlyHandler      http.Handler
	mcpInvestigationHandler http.Handler
	mcpExecTools            bool
	mcpHTTPTools            bool
	diagConfig              *DiagConfig
	effectiveConfig         *config.Config // running config for GET /api/config
	stopUsageData           context.CancelFunc
	currencyManaged         bool
	localConnections        *connections.Resolver
	integrationRuntime      *connectionruntime.Runtime
	promURLFlag             bool
	promHeaderFlags         bool
	authConfig              auth.Config
	noSveltosDestinations   bool
	permCache               *auth.PermissionCache
	oidcHandler             *auth.OIDCHandler
	mcpOAuth                *auth.MCPOAuthServer
	saveFileFunc            func(defaultFilename string, data []byte) (string, error)
	saveFileStreamFunc      func(defaultFilename string, r io.Reader) (string, error)
	// newExecutor builds the exec client for pod file transfers. Nil in
	// production, where the package default is used; tests substitute a fake so
	// the transfer can be driven end to end without a cluster.
	newExecutor         func(*rest.Config, *url.URL) (remotecommand.Executor, error)
	cloudConnectCfg     CloudConnectConfig
	cloudInstall        *cloudInstallManager
	applicationEvidence *applicationEvidenceAPI
	// podFileWriteSlots bounds pod file uploads in flight across all users.
	podFileWriteSlots     chan struct{}
	podFileWriteSlotsOnce sync.Once
	// nsPreferences holds each user's last active-namespace pick from the
	// in-app switcher. Key shape: "<username>\x00<contextName>" when auth is
	// enabled, "\x00<contextName>" when auth is disabled. Cleared on context
	// switch (new cluster ⇒ old picks meaningless). Each browser tab owns its
	// own pick; this one only seeds a tab that has none yet, so it is shared by
	// everyone mapped to the same Kubernetes username. Data reads never
	// inherit it. Picking does NOT narrow the shared informer cache (would
	// corrupt other users' views).
	nsPreferences sync.Map

	// scopeMutationMu keeps concurrent forced-scope handlers from reordering
	// their cache changes and in-memory namespace picks.
	scopeMutationMu sync.Mutex

	// rootHintOnce keeps the base-path misconfiguration hint to a single log
	// line no matter how many requests reach the origin root.
	rootHintOnce sync.Once

	// nsPickMu serializes namespace-pick mutations: the POST handler's
	// persist+set pair and the preference GET's stale-pick prune. Without it, a
	// prune computed from a stale snapshot can land after a user's fresh
	// pick and silently revert it.
	nsPickMu sync.Mutex

	// seededPicks marks (user, context) keys whose picker was already seeded
	// from --namespaces, so the configured list applies once per session and
	// a user's clear back to "All namespaces" is not overridden on later
	// reads. Cleared alongside nsPreferences on context switch.
	seededPicks sync.Map

	// Short-TTL cache for topology builds. The Topology graph is a
	// deterministic projection of the informer cache; rebuilding it walks
	// every resource of every kind. A 5s TTL absorbs the typical bursts
	// (page-load tree+insights, in-flight 2s polling, dashboard widgets)
	// without user-visible staleness — controllers reconcile far slower.
	topoMemo *topology.Memoizer

	// Short-TTL cache for the RBAC reverse-lookup index. A SA detail
	// page fires multiple /api/rbac/* calls in quick succession (subject
	// lookup + role lookup for each linked role); cache absorbs the
	// burst. Index is a pure projection of four cached listers — TTL has
	// no semantic effect.
	rbacMemo *rbac.Memoizer
	// gitopsIssuesMemo shares the issues-engine composition between the
	// GitOps tree and insights requests of one page load (per user).
	gitopsIssuesMemo *gitopsIssuesMemo

	capacityIssueMemo *capacityIssueMemo
	gpuIssueMemo      *capacityIssueMemo

	workloadRevisionMu    sync.Mutex
	workloadRevisionCache map[string]workloadRevisionTargetCacheEntry

	yamlSchemaMu          sync.Mutex
	yamlSchemaCache       map[string][]byte
	yamlSchemaPathCache   map[string]yamlSchemaPathCacheEntry
	yamlSchemaBundleCache map[string]yamlSchemaBundleCacheEntry
	yamlSchemaCacheBytes  int
	yamlSchemaFetchGroup  singleflight.Group

	// accessReviews collapses identical access reviews in flight at once.
	accessReviews pkgauth.AccessReviews

	// actionEngine serves the D4 resource-actions API; nil falls back to DefaultEngine.
	actionEngine *resourceactions.Engine

	// aiMu guards aiDiagnoser and aiRuns: refreshAIEngine turns the engine on
	// when an agent CLI is installed while Radar runs. Read them through
	// aiEngine / aiRunManager.
	aiMu sync.RWMutex
	// aiDiagnoser drives a local agent CLI for AI investigations (nil until a
	// CLI is found; the endpoints then 501).
	aiDiagnoser *ai.Diagnoser
	// aiRuns owns investigations as durable server-side jobs (survive panel close
	// / navigation / refresh). nil exactly when aiDiagnoser is.
	aiRuns *ai.RunManager
	// aiInvestigationRefs and aiHistoryDB are what the engine is built with,
	// kept so it can be built after startup.
	aiInvestigationRefs *investigationrefs.Registry
	aiHistoryDB         string
	// aiChecked is set after the first refreshAIEngine, at startup.
	aiChecked bool
}

// Config holds server configuration
type Config struct {
	Port                    int
	PortFallback            bool // Port is a preference: when it's taken, bind an OS-assigned port instead of failing
	ListenAddress           string
	BasePath                string       // Optional URL path prefix for in-cluster subpath deployments
	StartupLog              bool         // Emit the operator-facing startup block after a successful bind
	RemoteAccessHint        bool         // Explain the explicit shared-listener opt-in (native CLI only)
	DevMode                 bool         // Serve frontend from filesystem instead of embedded
	EnablePprof             *bool        // nil uses the listener/authentication default; Cloud always disables profiling
	TrustedOrigins          []string     // Extra origins allowed to make changes, from ParseTrustedOrigins
	AllowedHosts            []string     // Extra hostnames an unauthenticated shared listener answers, from ParseAllowedHosts
	StaticFS                embed.FS     // Embedded frontend files
	StaticRoot              string       // Path within StaticFS
	MCPHandler              http.Handler // Full MCP server handler (nil = full endpoint disabled)
	MCPApplyHandler         http.Handler
	MCPReadOnlyHandler      http.Handler                // public read-only MCP handler (read tools only)
	MCPInvestigationHandler http.Handler                // internal read-only MCP handler with evidence correlation
	MCPExecTools            bool                        // effective exec tool registration on the public MCP handler
	MCPHTTPTools            bool                        // effective HTTP tool registration on the public MCP handler
	InvestigationRefs       *investigationrefs.Registry // shared private evidence issuance ledger
	DiagConfig              *DiagConfig                 // Sanitized config for diagnostics endpoint
	EffectiveConfig         *config.Config              // Running startup config for GET /api/config
	PrometheusURLFlag       bool
	PrometheusHeaderFlags   bool
	LocalConnections        *connections.Resolver
	IntegrationRuntime      *connectionruntime.Runtime
	RecordLastContext       func(string)
	OpenCostCurrency        string      // ISO 4217 code labeling values returned by OpenCost endpoints
	OpenCostManaged         bool        // true when an explicit CLI/Helm flag owns the running value
	AuthConfig              auth.Config // Authentication configuration
	MCPOAuthEnabled         bool
	AIHistoryDB             string // AI run-history SQLite path ("" = memory-only runs)
	CloudConnect            CloudConnectConfig
}

// New creates a new server instance
func New(cfg Config) *Server {
	cfg.AuthConfig.Defaults()
	basePath, err := NormalizeBasePath(cfg.BasePath)
	if err != nil {
		log.Fatalf("Invalid base path %q: %v", cfg.BasePath, err)
	}
	if cfg.CloudConnect.HubAPIURL == "" {
		cfg.CloudConnect.HubAPIURL = "https://api.radarhq.io"
	}
	if cfg.CloudConnect.HubAppURL == "" {
		cfg.CloudConnect.HubAppURL = "https://app.radarhq.io"
	}
	if cfg.IntegrationRuntime == nil {
		cfg.IntegrationRuntime = connectionruntime.New(nil, connectionruntime.Settings{})
	}
	s := &Server{
		router:                  chi.NewRouter(),
		broadcaster:             NewSSEBroadcaster(),
		portForwards:            newPortForwardManager(),
		execSessions:            newExecSessionManager(),
		port:                    cfg.Port,
		portFallback:            cfg.PortFallback,
		listenAddress:           cfg.ListenAddress,
		basePath:                basePath,
		startupLog:              cfg.StartupLog,
		remoteAccessHint:        cfg.RemoteAccessHint,
		devMode:                 cfg.DevMode,
		enablePprof:             cfg.EnablePprof,
		startTime:               time.Now(),
		mcpHandler:              cfg.MCPHandler,
		mcpApplyHandler:         cfg.MCPApplyHandler,
		mcpReadOnlyHandler:      cfg.MCPReadOnlyHandler,
		mcpInvestigationHandler: cfg.MCPInvestigationHandler,
		mcpExecTools:            cfg.MCPExecTools,
		mcpHTTPTools:            cfg.MCPHTTPTools,
		diagConfig:              cfg.DiagConfig,
		effectiveConfig:         cfg.EffectiveConfig,
		promURLFlag:             cfg.PrometheusURLFlag,
		promHeaderFlags:         cfg.PrometheusHeaderFlags,
		localConnections:        cfg.LocalConnections,
		integrationRuntime:      cfg.IntegrationRuntime,
		currencyManaged:         cfg.OpenCostManaged,
		authConfig:              cfg.AuthConfig,
		noSveltosDestinations:   os.Getenv("RADAR_SVELTOS_DESTINATIONS_ENABLED") == "false",
		cloudConnectCfg:         cfg.CloudConnect,
		topoMemo:                topology.NewMemoizer(5 * time.Second),
		gitopsIssuesMemo:        newGitopsIssuesMemo(5 * time.Second),
		rbacMemo:                rbac.NewMemoizer(5 * time.Second),
		capacityIssueMemo:       newCapacityIssueMemo(5 * time.Second),
		gpuIssueMemo:            newCapacityIssueMemo(5 * time.Second),
		yamlSchemaCache:         make(map[string][]byte),
		yamlSchemaPathCache:     make(map[string]yamlSchemaPathCacheEntry),
		yamlSchemaBundleCache:   make(map[string]yamlSchemaBundleCacheEntry),
	}
	if len(cfg.TrustedOrigins) > 0 {
		s.trustedOrigins = make(map[string]struct{}, len(cfg.TrustedOrigins))
		for _, origin := range cfg.TrustedOrigins {
			if normalized, ok := urlutil.NormalizeOrigin(origin); ok {
				s.trustedOrigins[normalized] = struct{}{}
			}
		}
		log.Printf("Trusting these origins to make changes in addition to Radar's own address: %s", strings.Join(cfg.TrustedOrigins, ", "))
	}
	s.allowedHosts = make(map[string]struct{}, len(cfg.AllowedHosts)+len(cfg.TrustedOrigins))
	for _, host := range cfg.AllowedHosts {
		if host == AllowAnyHost {
			s.allowAnyHost = true
			continue
		}
		s.allowedHosts[normalizeHostname(host)] = struct{}{}
	}
	for _, origin := range cfg.TrustedOrigins {
		if u, err := url.Parse(origin); err == nil && net.ParseIP(u.Hostname()) == nil {
			if hosts, err := ParseAllowedHosts(u.Hostname()); err == nil {
				for _, host := range hosts {
					s.allowedHosts[host] = struct{}{}
				}
			}
		}
	}
	if s.allowAnyHost && !cfg.AuthConfig.Enabled() && !cloud.IsLoopbackHostname(cfg.ListenAddress) {
		log.Printf("WARNING: --allowed-hosts=* turns off Host validation; any web page that rebinds its hostname to this address can use Radar")
	}
	s.cloudInstall = newCloudInstallManager(cfg.CloudConnect)
	s.applicationEvidence = newApplicationEvidenceAPI()
	s.cloudInstall.sharedListener = s.sharedListener
	k8s.SetRunningCodeResolver(newRunningCodeResolver(s.authConfig.Enabled(), k8s.RunsAsServer(), s.sharedListener()))
	k8s.SetRunningCodeCachedSource(newRunningCodeCachedSource(s.authConfig.Enabled(), k8s.RunsAsServer(), s.sharedListener()))

	// Turn on AI investigations if an agent CLI is installed. Later installs are
	// picked up by refreshAIEngine when a client asks for the agent list.
	s.aiInvestigationRefs = cfg.InvestigationRefs
	s.aiHistoryDB = cfg.AIHistoryDB
	s.refreshAIEngine(context.Background())

	k8s.RegisterAdmissionEffect(func(event k8s.AdmissionEvent) {
		s.applyAdmissionEffect(event, cfg.RecordLastContext)
	})
	k8s.SetNamespaceScopePreferencePersister(func(ctxName string, pick []string) ([]string, error) {
		return persistNamespacePick(ctxName, pick, pick != nil)
	})
	k8s.OnConnectionChange(func(status k8s.ConnectionStatus) {
		if status.State == k8s.StateConnected {
			go s.attachRestoredRuns()
		}
	})

	// Initialize auth components when auth is enabled
	if s.authConfig.Enabled() {
		s.permCache = auth.NewPermissionCache().WithConnectionKey(currentPermissionConnection)

		if s.authConfig.Mode == "oidc" {
			// Validate required OIDC fields before attempting provider discovery
			if s.authConfig.OIDCIssuer == "" {
				log.Fatalf("[auth] --auth-oidc-issuer is required when auth-mode=oidc")
			}
			if s.authConfig.OIDCClientID == "" {
				log.Fatalf("[auth] --auth-oidc-client-id is required when auth-mode=oidc")
			}
			if s.authConfig.OIDCClientSecret == "" {
				log.Fatalf("[auth] OIDC client secret is required when auth-mode=oidc (set --auth-oidc-client-secret flag or RADAR_OIDC_CLIENT_SECRET env var)")
			}
			if s.authConfig.OIDCRedirectURL == "" {
				log.Fatalf("[auth] --auth-oidc-redirect-url is required when auth-mode=oidc")
			}
			oidcHandler, err := auth.NewOIDCHandler(context.Background(), s.authConfig, basePath)
			if err != nil {
				log.Fatalf("[auth] OIDC initialization failed (issuer=%s): %v — cannot start with auth-mode=oidc", s.authConfig.OIDCIssuer, err)
			}

			// Wire up backchannel logout revocation store
			if s.authConfig.OIDCBackchannelLogout {
				revoker := auth.NewMemoryRevoker()
				oidcHandler.SetRevoker(revoker)
				s.authConfig.Revoker = revoker // middleware uses this for IsRevoked checks
			}

			s.oidcHandler = oidcHandler
		}

	}

	if cfg.MCPOAuthEnabled {
		if s.authConfig.Mode != "oidc" || cloudMode() || cfg.CloudConnect.CloudTunnelConfigured || (s.mcpHandler == nil && s.mcpReadOnlyHandler == nil) {
			log.Fatal("[auth] MCP OAuth requires OIDC authentication and MCP enabled in a standalone deployment")
		}
		var resources []string
		if s.mcpHandler != nil {
			resources = append(resources, "/mcp")
		}
		if s.mcpReadOnlyHandler != nil {
			resources = append(resources, "/mcp-readonly")
		}
		s.mcpOAuth, err = auth.NewMCPOAuthServer(s.authConfig, basePath, resources)
		if err != nil {
			log.Fatalf("[auth] MCP OAuth initialization failed: %v", err)
		}
		s.oidcHandler.SetMCPOAuthServer(s.mcpOAuth)
	}

	// Set up static file system
	if !cfg.DevMode && cfg.StaticRoot != "" {
		subFS, err := fs.Sub(cfg.StaticFS, cfg.StaticRoot)
		if err == nil {
			s.staticFS = subFS
		}
	}

	s.setupRoutes()
	return s
}

func (s *Server) applyAdmissionEffect(event k8s.AdmissionEvent, recordLastContext func(string)) {
	switch event.Reason {
	case k8s.AdmissionSwitch:
		s.finalizePostContextSwitch()
		vulnerabilities.ResetParseCache()
		s.broadcaster.broadcastContextChanged(event.Context, event.SwitchID)
		if recordLastContext != nil {
			recordLastContext(event.Context)
		}
	case k8s.AdmissionRescope:
		s.finalizePostContextSwitch()
	}
}

func (s *Server) setupRoutes() {
	if s.basePath != "" {
		if s.mcpOAuth != nil {
			s.mountMCPOAuthMetadata(s.router, s.basePath)
		}
		appRouter := chi.NewRouter()
		s.setupAppRoutes(appRouter)
		s.router.Get("/", func(w http.ResponseWriter, r *http.Request) {
			s.hintRootRequestUnderBasePath()
			http.Redirect(w, r, s.basePath+"/"+querySuffix(r), http.StatusFound)
		})
		s.router.Mount(s.basePath, s.basePathHandler(appRouter))
		return
	}
	s.setupAppRoutes(s.router)
}

// basePathHandler adapts the prefixed public URL space to the app router, which
// is written as if it owned the origin's root.
//
// The prefix MUST be stripped from r.URL.Path before any app middleware runs.
// chi's Mount only rewrites the routing context's RoutePath and leaves
// r.URL.Path prefixed, while the auth middleware matches on r.URL.Path and
// treats anything outside /api, /mcp and /debug as public static content — so a
// still-prefixed path reads as public and skips authentication entirely,
// /debug/pprof process diagnostics included. Translating once
// here keeps that concern at the edge rather than in every path check inside.
func (s *Server) basePathHandler(app http.Handler) http.Handler {
	stripped := http.StripPrefix(s.basePath, app)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Canonicalize the bare prefix to a trailing slash so the app always
		// sees a rooted path.
		if r.URL.Path == s.basePath {
			http.Redirect(w, r, s.basePath+"/"+querySuffix(r), http.StatusMovedPermanently)
			return
		}
		stripped.ServeHTTP(w, r)
	})
}

// hintRootRequestUnderBasePath explains, once, the misconfiguration that
// otherwise presents only as an unexplained browser redirect loop: an ingress
// that strips the prefix sitting in front of a Radar that also serves under it.
// Radar sends the browser to {basePath}/, the ingress strips it again, and the
// two bounce until the browser gives up with ERR_TOO_MANY_REDIRECTS.
//
// Phrased as a hint rather than an error because reaching / is legitimate — a
// port-forward straight to the pod lands here, as does an ingress that routes
// the origin root through as well.
func (s *Server) hintRootRequestUnderBasePath() {
	s.rootHintOnce.Do(func() {
		log.Printf("[base-path] serving under %s; a request arrived for / and was redirected to %s/. "+
			"If the browser reports too many redirects, the ingress in front of Radar is stripping the prefix: "+
			"either stop stripping it, or unset --base-path / chart basePath.", s.basePath, s.basePath)
	})
}

func querySuffix(r *http.Request) string {
	if r.URL.RawQuery == "" {
		return ""
	}
	return "?" + r.URL.RawQuery
}

func (s *Server) setupAppRoutes(r chi.Router) {

	// Middleware (applied to all routes)
	r.Use(func(next http.Handler) http.Handler {
		logged := middleware.Logger(next)
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/api/sveltos/overview", "/api/sveltos/join-inventory":
				request := *r
				request.RequestURI = r.URL.EscapedPath()
				r = &request
			}
			logged.ServeHTTP(w, r)
		})
	})
	r.Use(middleware.Recoverer)
	r.Use(s.usageMiddleware)
	r.Use(s.protectUnauthenticatedHost)
	// Note: Timeout middleware is applied per-group below to exempt streaming endpoints

	// gzip response compression (content-type aware: JSON yes, SSE/WS no).
	// nil when RADAR_COMPRESS_LEVEL=0. See compress.go.
	if cm := compressMiddleware(); cm != nil {
		r.Use(cm)
	}

	// CORS for development
	r.Use(cors.Handler(cors.Options{
		AllowedOrigins: []string{"http://localhost:*", "http://127.0.0.1:*"},
		AllowedMethods: []string{"GET", "POST", "PUT", "DELETE", "OPTIONS"},
		AllowedHeaders: []string{"Accept", "Content-Type", requestOriginHeader, connectionHeader},
		// Without an expose entry, cross-origin JS reads these as "" and the
		// timeline client silently falls back to full-ring refetches.
		ExposedHeaders:   []string{"X-Radar-Timeline-Epoch", "X-Radar-Timeline-Max-Seq", "X-Radar-Timeline-Min-Seq"},
		AllowCredentials: true,
	}))

	// Auth middleware (when auth is enabled)
	if s.authConfig.Enabled() {
		r.Use(s.authenticate)
	}

	// Auth routes
	if s.mcpOAuth != nil {
		s.mountMCPOAuthMetadata(r, "")
		r.Get("/auth/mcp/authorize", s.mcpOAuth.HandleAuthorize)
		r.Post("/auth/mcp/authorize", s.mcpOAuth.HandleAuthorize)
		r.Post("/auth/mcp/register", s.mcpOAuth.HandleRegister)
		r.Post("/auth/mcp/token", s.mcpOAuth.HandleToken)
		r.Post("/auth/mcp/revoke", s.mcpOAuth.HandleRevoke)
	}
	if s.oidcHandler != nil {
		r.Get("/auth/login", s.oidcHandler.HandleLogin)
		r.Get("/auth/callback", s.oidcHandler.HandleCallback)
		r.Get("/auth/logout", s.oidcHandler.HandleLogout)
		if s.authConfig.OIDCBackchannelLogout {
			r.Post("/auth/backchannel-logout", s.oidcHandler.HandleBackchannelLogout)
		}
	} else if s.authConfig.Enabled() {
		// Proxy mode: register a simple logout that clears the session cookie
		r.Get("/auth/logout", s.handleLogout)
	}

	metricsHandler := s.newMetricsHandler()
	r.With(s.requireSameOrigin).Get("/metrics", metricsHandler.ServeHTTP)

	// Profiling exposes process diagnostics and can trigger costly collection.
	// Keep unauthenticated shared listeners opt-in and Cloud routes unmounted.
	if s.pprofEnabled() {
		log.Printf("[server] pprof endpoints enabled at /debug/pprof/")
		r.Route("/debug/pprof", func(r chi.Router) {
			r.Use(s.requireSameOrigin)
			r.Get("/", pprof.Index)
			r.Get("/cmdline", func(w http.ResponseWriter, r *http.Request) {
				if s.authConfig.Enabled() {
					s.writeError(w, http.StatusForbidden, "command-line arguments may contain credentials and are unavailable on authenticated installations")
					return
				}
				pprof.Cmdline(w, r)
			})
			r.Get("/profile", pprof.Profile)
			r.Get("/symbol", pprof.Symbol)
			r.Get("/trace", pprof.Trace)
			r.Get("/allocs", pprof.Handler("allocs").ServeHTTP)
			r.Get("/block", pprof.Handler("block").ServeHTTP)
			r.Get("/goroutine", pprof.Handler("goroutine").ServeHTTP)
			r.Get("/heap", pprof.Handler("heap").ServeHTTP)
			r.Get("/mutex", pprof.Handler("mutex").ServeHTTP)
			r.Get("/threadcreate", pprof.Handler("threadcreate").ServeHTTP)
			r.Get("/goroutineleak", pprof.Handler("goroutineleak").ServeHTTP)
		})
	}

	// API routes
	r.Route("/api", func(r chi.Router) {
		r.Use(s.requireSameOrigin)
		r.Use(s.refreshIntegrationProfiles)
		r.Use(bindRequestConnection)
		r.Use(k8s.RecordImpersonationRefusals)
		// Streaming endpoints (SSE/WebSocket) - no timeout
		r.Get("/events/stream", s.handleSSE)
		r.Get("/pods/{namespace}/{name}/logs/stream", s.handlePodLogsStream)
		s.bindAction(r, http.MethodGet, "/pods/{namespace}/{name}/exec", resourceactions.ActionPodExec, s.execWrite(s.handlePodExec))
		r.Get("/local-terminal", s.handleLocalTerminal)
		r.Get("/pods/{namespace}/{name}/files/download", s.handlePodFileDownload)
		// Desktop-only: streams a pod file to disk server-side. Sits outside the
		// 60s timeout group for the same reason the download does — a large file
		// over a slow cluster link legitimately takes longer than that.
		s.bindAction(r, http.MethodPost, "/pods/{namespace}/{name}/files/save", resourceactions.ActionPodSaveFile, s.handlePodFileSave)
		// Outside the 60s timeout group because a large upload over a slow
		// cluster link takes longer.
		s.bindAction(r, http.MethodPost, "/pods/{namespace}/{name}/files/upload", resourceactions.ActionPodUploadFile, s.bindWrite(s.handlePodFileUpload))
		// A save is two execs (re-read, then write); it carries its own bound,
		// podFileEditTimeout, like the upload beside it.
		s.bindAction(r, http.MethodPut, "/pods/{namespace}/{name}/files/content", resourceactions.ActionPodEditFile, s.bindWrite(s.handlePodFileEdit))
		r.Get("/workloads/{kind}/{namespace}/{name}/logs/stream", s.handleWorkloadLogsStream)
		r.Get("/cnpg/clusters/{namespace}/{name}/logs/stream", s.handleCNPGClusterLogsStream)
		// AI investigation event stream via SSE — long-lived; lives outside the
		// 60s timeout group. The run keeps going server-side after disconnect.
		r.Get("/diagnose/runs/{id}/stream", s.handleDiagnoseRunStream)
		r.Get("/vulnerabilities/java4shell/stream", s.handleJava4ShellStream)

		// Node drain — outside the 60s timeout group: it may wait minutes for PDB backoff
		// and, by default, for the evicted pods to finish terminating.
		s.bindAction(r, http.MethodPost, "/nodes/{name}/drain", resourceactions.ActionNodeDrain, s.bindWrite(s.handleDrainNode))

		// Cloud Connect prepare/start — outside the 60s timeout group. prepare
		// downloads and renders the chart and runs the exact-manifest
		// preflight; start probes cluster metadata and creates the Hub
		// request. Either can legitimately outlast 60s on a slow link, and
		// being killed mid-flight is worse than waiting. Both carry their own
		// bound (see cloudInstallHandlerTimeout).
		r.Post("/cloud/install/prepare", s.handleCloudInstallPrepare)
		s.bindAction(r, http.MethodPost, "/cloud/install/start", resourceactions.ActionCloudInstallStart, s.handleCloudInstallStart)

		// All other API routes get a 60-second timeout
		r.Group(func(r chi.Router) {
			r.Use(middleware.Timeout(60 * time.Second))

			r.Get("/health", s.handleHealth)
			r.Get("/agents", s.handleListAgents)
			r.Get("/agents/signin", s.handleAgentSignin)
			// AI investigations as durable server-side jobs (start/list/turn/stop).
			r.Post("/diagnose/runs", s.bindWrite(s.handleDiagnoseStart))
			r.Get("/diagnose/runs", s.handleDiagnoseList)
			r.Get("/diagnose/runs/{id}", s.handleDiagnoseGet)
			r.Get("/diagnose/runs/{id}/original-issue", s.handleDiagnoseOriginalIssue)
			r.Post("/diagnose/runs/{id}/turns", s.bindWrite(s.handleDiagnoseTurn))
			r.Post("/diagnose/runs/{id}/stop", s.handleDiagnoseStop)
			r.Post("/diagnose/history/clear", s.handleDiagnoseHistoryClear)
			r.Post("/diagnose/consent", s.handleDiagnoseConsent)
			r.Get("/diagnostics", s.handleDiagnostics)
			r.Get("/auth/me", s.handleAuthMe)
			r.Get("/version-check", s.handleVersionCheck)
			r.Post("/version-check/browser", s.handleVersionCheckBrowser)
			r.Get("/dashboard", s.handleDashboard)
			r.Get("/vitals", s.handleVitals)
			r.Get("/dashboard/crds", s.handleDashboardCRDs)
			r.Get("/cluster-info", s.handleClusterInfo)
			r.Get("/capabilities", s.handleCapabilities)
			r.Get("/cloud/owner-access/review", s.handleOwnerAccessReview)
			r.Get("/cloud/cluster-access", s.handleCloudClusterAccess)
			r.Get("/capacity", s.handleCapacityOverview)
			r.Get("/capacity/pools", s.handleCapacityPools)
			r.Get("/capacity/pools/{name}", s.handleCapacityPool)
			r.Get("/capacity/pools/{name}/members", s.handleCapacityPoolMembers)
			r.Get("/capacity/demand", s.handleCapacityDemand)
			r.Get("/capacity/activity", s.handleCapacityActivity)

			// In-product Cloud Connect driver lane; every handler re-checks
			// the gate (local + no auth + no tunnel). prepare/start are
			// registered above, outside the 60s timeout.
			r.Get("/cloud/install/status", s.handleCloudInstallStatus)
			r.Get("/cloud/install/discover", s.handleCloudInstallDiscover)
			r.Post("/cloud/install/cancel", s.handleCloudInstallCancel)
			r.Post("/cloud/install/dismiss", s.handleCloudInstallDismiss)
			r.Get("/cloud/connect/self", s.handleCloudConnectSelf)
			r.Get("/topology", s.handleTopology)
			r.Get("/architecture", s.handleArchitecture)
			r.Get("/architecture/endpoints", s.handleArchitectureEndpoints)
			r.Get("/gitops/capabilities/{kind}/{namespace}/{name}", s.handleGitOpsCapabilities)
			r.Get("/gitops/tree/{kind}/{namespace}/{name}", s.handleGitOpsTree)
			r.Get("/gitops/destination/{kind}/{namespace}/{name}", s.handleGitOpsDestination)
			r.Get("/gitops/insights/{kind}/{namespace}/{name}", s.handleGitOpsInsights)
			r.Get("/gitops/managed-resources", s.handleGitOpsManagedResources)
			r.Post("/gitops/write-evidence", s.handleGitOpsWriteEvidence)

			// RBAC reverse-lookup endpoints. Two shapes for /subject:
			// ServiceAccount carries a namespace (3 segments after kind);
			// User and Group are cluster-wide (2 segments). chi disambiguates
			// by segment count. /role uses "_" as a sentinel for ClusterRole's
			// empty namespace because chi requires a literal segment.
			r.Get("/rbac/subject/{kind}/{namespace}/{name}", s.handleRBACSubject)
			r.Get("/rbac/subject/{kind}/{name}", s.handleRBACSubject)
			r.Get("/rbac/role/{kind}/{namespace}/{name}", s.handleRBACRole)
			r.Get("/rbac/namespace/{namespace}", s.handleRBACNamespace)
			r.Get("/rbac/whoami", s.handleRBACWhoami)
			// Agent Substrate workspace. The API-tier routes serve a local
			// Radar on a private listener or a signed-in user who can mint;
			// see substrateGate. Only PUT /connection is local-private.
			r.Get("/substrate/status", s.handleSubstrateStatus)
			r.Get("/substrate/connection", s.handleGetSubstrateConnection)
			r.Put("/substrate/connection", s.handlePutSubstrateConnection)
			r.Get("/substrate/workspace", s.handleSubstrateWorkspace)
			r.Get("/substrate/actors", s.handleSubstrateActors)
			r.Get("/substrate/actors/{atespace}/{name}", s.handleSubstrateActor)
			r.Get("/substrate/actors/{atespace}/{name}/logs", s.handleSubstrateActorLogs)
			r.Get("/substrate/workers", s.handleSubstrateWorkers)
			r.Get("/substrate/templates", s.handleSubstrateTemplates)
			r.Get("/substrate/templates/{atespace}/{name}", s.handleSubstrateTemplate)
			r.Get("/substrate/workerpools/{namespace}/{name}", s.handleSubstratePool)
			r.Get("/substrate/kagent/agents/{namespace}/{name}/sessions", s.handleSubstrateKagentAgentSessions)
			r.Get("/substrate/kagent/summary", s.handleSubstrateKagentSummary)
			r.Get("/kagent/workspace", s.handleKagentWorkspace)
			r.Get("/cnpg/workspace", s.handleCNPGWorkspace)
			r.Get("/cnpg/operator", s.handleCNPGOperator)
			r.Get("/cnpg/operator/status", s.handleCNPGOperatorStatus)
			r.Get("/cnpg/imagecatalogs/{namespace}/{name}/clusters", s.handleCNPGCatalogUsers)
			r.Get("/cnpg/clusterimagecatalogs/{name}/clusters", s.handleCNPGCatalogUsers)
			r.Get("/cnpg/clusters/{namespace}/{name}/logs", s.handleCNPGClusterLogs)
			r.Get("/cnpg/clusters/{namespace}/{name}/activity", s.handleCNPGClusterActivity)
			r.Get("/cnpg/clusters/{namespace}/{name}/runtime", s.handleCNPGClusterRuntime)
			r.Get("/cnpg/clusters/{namespace}/{name}/storage", s.handleCNPGClusterStorage)
			r.Get("/cnpg/clusters/{namespace}/{name}/recovery", s.handleCNPGClusterRecovery)
			s.bindAction(r, http.MethodPost, "/cnpg/clusters/{namespace}/{name}/restore-validation", resourceactions.ActionCNPGClusterRestoreValidation, s.bindWrite(s.handleCNPGRestoreValidation))
			r.Get("/cnpg/restore/capability", s.handleCNPGRestoreCapability)
			r.Get("/cnpg/clusters/{namespace}/{name}/report", s.handleCNPGClusterReport)
			r.Get("/cnpg/clusters/{namespace}/{name}/history", s.handleCNPGClusterHistory)
			r.Get("/cnpg/disk", s.handleCNPGFleetDisk)
			r.Get("/cnpg/clusters/{namespace}/{name}/ha", s.handleCNPGClusterHA)
			r.Get("/cnpg/fleet-metrics", s.handleCNPGFleetMetrics)
			r.Get("/cnpg/poolers/{namespace}/{name}/runtime", s.handleCNPGPoolerRuntime)
			r.Get("/cnpg/clusters/{namespace}/{name}/capabilities", s.handleCNPGClusterCapabilities)
			s.bindActions(r, http.MethodPost, "/cnpg/clusters/{namespace}/{name}/actions/{action}", resourceactions.CNPGClusterActionIDs(), s.bindWrite(s.handleCNPGClusterAction))
			r.Post("/cnpg/clusters/{namespace}/{name}/protection/preview", s.handleCNPGArchivingPreview)
			r.Get("/cnpg/clusters/{namespace}/{name}/schedule-preview", s.handleCNPGDraftSchedulePreview)
			r.Get("/cnpg/scheduledbackups/{namespace}/{name}/capabilities", s.handleCNPGScheduleCapabilities)
			s.bindActions(r, http.MethodPost, "/cnpg/scheduledbackups/{namespace}/{name}/actions/{action}", resourceactions.CNPGScheduleActionIDs(), s.bindWrite(s.handleCNPGScheduleAction))
			r.Get("/cnpg/scheduledbackups/{namespace}/{name}/schedule-preview", s.handleCNPGSchedulePreview)
			r.Get("/cnpg/scheduledbackups/{namespace}/{name}/method-preview", s.handleCNPGScheduleMethodPreview)
			r.Get("/cnpg/clusters/{namespace}/{name}/sessions", s.handleCNPGClusterSessions)
			r.Get("/cnpg/clusters/{namespace}/{name}/restore-checks", s.handleCNPGRestoreChecks)
			r.Get("/cnpg/clusters/{namespace}/{name}/parameters", s.handleCNPGClusterParameters)
			r.Get("/cnpg/clusters/{namespace}/{name}/instances/{pod}/destroy-plan", s.handleCNPGDestroyPlan)
			r.Get("/cnpg/poolers/{namespace}/{name}/capabilities", s.handleCNPGPoolerCapabilities)
			r.Get("/cnpg/poolers/{namespace}/{name}/pgbouncer-state", s.handleCNPGPgBouncerState)
			s.bindActions(r, http.MethodPost, "/cnpg/poolers/{namespace}/{name}/actions/{action}", resourceactions.CNPGPoolerActionIDs(), s.bindWrite(s.handleCNPGPoolerAction))
			r.Get("/agentsandbox/workspace", s.handleAgentSandboxWorkspace)
			r.Get("/velero/workspace", s.handleVeleroWorkspace)
			r.Get("/velero/schedules/{namespace}/{name}/activity", s.handleVeleroScheduleActivity)
			r.Get("/velero/backupstoragelocations/{namespace}/{name}/backups", s.handleVeleroStoredBackups)
			r.Get("/velero/runs/{kind}", s.handleVeleroRuns)
			// POST: creates a DownloadRequest, which is the only supported way to
			// read the messages behind a run's error and warning counts.
			s.bindActions(r, http.MethodPost, "/velero/{kind}/{namespace}/{name}/messages", resourceactions.VeleroRunArtifactActionIDs("messages"), s.handleVeleroRunMessages)
			s.bindActions(r, http.MethodPost, "/velero/{kind}/{namespace}/{name}/contents", resourceactions.VeleroRunArtifactActionIDs("contents"), s.handleVeleroRunContents)
			s.bindActions(r, http.MethodPost, "/velero/{kind}/{namespace}/{name}/log", resourceactions.VeleroRunArtifactActionIDs("log"), s.handleVeleroRunLog)
			s.bindActions(r, http.MethodPost, "/velero/{kind}/{namespace}/{name}/volumes", resourceactions.VeleroRunArtifactActionIDs("volumes"), s.handleVeleroRunVolumes)
			r.Get("/velero/{kind}/{namespace}/{name}/volume-operations", s.handleVeleroVolumeOperations)
			// POST: creates a Backup from the schedule's template, as the caller.
			s.bindAction(r, http.MethodPost, "/velero/schedules/{namespace}/{name}/backup", resourceactions.ActionVeleroScheduleBackup, s.bindWrite(s.handleVeleroBackupNow))
			// POST: sets spec.paused as the caller, as `velero schedule pause|unpause` does.
			s.bindAction(r, http.MethodPost, "/velero/schedules/{namespace}/{name}/pause", resourceactions.ActionVeleroSchedulePause, s.bindWrite(s.handleVeleroSchedulePause(true)))
			s.bindAction(r, http.MethodPost, "/velero/schedules/{namespace}/{name}/resume", resourceactions.ActionVeleroScheduleResume, s.bindWrite(s.handleVeleroSchedulePause(false)))
			// POST: creates a DeleteBackupRequest, the way Velero deletes a backup.
			s.bindAction(r, http.MethodPost, "/velero/backups/{namespace}/{name}/delete", resourceactions.ActionVeleroBackupDelete, s.bindWrite(s.handleVeleroDeleteBackup))
			r.Get("/velero/backups/{namespace}/{name}/deletion", s.handleVeleroBackupDeletion)
			// Bound, unlike the tab's reads: a schedule names its backups alike in
			// every cluster, and a saved file outlives the tab that asked for it.
			s.bindActions(r, http.MethodPost, "/velero/{kind}/{namespace}/{name}/log/download", resourceactions.VeleroRunArtifactActionIDs("log"), s.bindWrite(s.handleVeleroRunLogDownload))
			r.Get("/gpus/workspace", s.handleGPUsWorkspace)
			r.Get("/gpus/fleet-summary", s.handleGPUsFleetSummary)
			r.Get("/gpus/devices", s.handleGPUsDevices)
			r.Get("/gpus/workloads", s.handleGPUsWorkloads)
			r.Get("/gpus/advisories", s.handleGPUsAdvisories)
			r.Get("/gpus/telemetry", s.handleGPUsTelemetry)

			r.Get("/namespaces", s.handleNamespaces)
			r.Get("/api-resources", s.handleAPIResources)
			r.Get("/resource-counts", s.handleResourceCounts)
			r.Get("/resources/{kind}", s.handleListResources)
			r.Get("/resources/{kind}/{namespace}/{name}", s.handleGetResource)
			r.Head("/resources/{kind}/{namespace}/{name}", s.handleGetResource)
			r.Post("/resources/preview", s.handlePreviewResources)
			r.Post("/resources/schemas", s.handleResourceSchemas)
			s.bindAction(r, http.MethodPost, "/resources/apply", resourceactions.ActionResourceApply, s.bindWrite(s.handleApplyResource))
			s.bindAction(r, http.MethodPut, "/resources/{kind}/{namespace}/{name}", resourceactions.ActionResourceUpdate, s.bindWrite(s.handleUpdateResource))
			r.Get("/resources/{kind}/{namespace}/{name}/cascade-preview", s.handleCascadeDeletePreview)
			// Whether the caller may delete and force-delete this object through Radar.
			r.Get("/resources/{kind}/{namespace}/{name}/delete-access", s.handleDeleteAccess)
			s.bindAction(r, http.MethodDelete, "/resources/{kind}/{namespace}/{name}", resourceactions.ActionResourceDelete, s.bindWrite(s.handleDeleteResource))
			r.Get("/secrets/certificate-expiry", s.handleSecretCertExpiry)
			s.bindAction(r, http.MethodPost, "/secrets/{namespace}/{name}/reveal", resourceactions.ActionSecretReveal, s.handleRevealSecret)
			r.Get("/sealedsecrets/controller", s.handleSealedSecretsController)
			r.Get("/traefik/routes", s.handleTraefikRoutes)
			// The serving controller's public sealing certificate, from its fixed
			// /v1/cert.pem; gated on get services/proxy for that Service and port name.
			r.Get("/sealedsecrets/cert", s.handleSealedSecretsCert)
			r.Get("/certificates", s.handleCertificates)

			// Cluster audit
			r.Get("/audit", s.handleAudit)
			r.Get("/audit/resource/{kind}/{namespace}/{name}", s.handleAuditResource)

			// Policy findings for one resource. Separate from /audit so it can
			// carry its own coverage state: an empty list here means one of four
			// things and the response says which.
			r.Get("/policy/resource/{kind}/{namespace}/{name}", s.handlePolicyResource)
			// The inverse: every resource one policy recorded an outcome for.
			r.Get("/policy/policies/{policy}", s.handlePolicyCoverage)
			r.Get("/policy/policies/{policy}/queued", s.handlePolicyQueued)
			r.Get("/upgrade-readiness", s.handleUpgradeReadiness)
			// Scanner findings rolled up to the images that run now.
			r.Get("/vulnerabilities", s.handleVulnerabilities)
			r.Get("/vulnerabilities/export", s.handleVulnerabilitiesExport)
			r.Get("/vulnerabilities/java4shell", s.handleJava4Shell)

			// Network path trace - path-shaped diagnosis for Service /
			// Ingress / HTTPRoute / GRPCRoute / Gateway. See internal/trace.
			r.Get("/trace/{kind}/{namespace}/{name}", s.handleTrace)
			r.Get("/application-evidence/candidates", s.handleApplicationEvidenceCandidates)
			s.bindAction(r, http.MethodPost, "/application-evidence/collect", resourceactions.ActionApplicationEvidence, s.handleCollectApplicationEvidence)
			// Whether the active "test from inside the cluster" (a short-lived,
			// restricted, self-destructing probe Job as the caller's RBAC) can
			// run - gates the UI button and names the cluster + namespace the
			// probe pod would land in.
			r.Get("/trace/{kind}/{namespace}/{name}/probe-in-cluster/capability", s.handleProbeInClusterCapability)
			// Whole-subject in-cluster test: runs every route's live probe and folds
			// them in server-side (canonical merge), returning the finalized trace so
			// the frontend never reimplements a divergent merge.
			s.bindAction(r, http.MethodPost, "/trace/{kind}/{namespace}/{name}/in-cluster", resourceactions.ActionTraceProbeInCluster, s.bindWrite(s.handleTraceInCluster))

			// Packages — merged "what's installed" view across Helm
			// releases, workload labels, CRD registrations, and GitOps
			// declarations. See pkg/packages for merge semantics.
			r.Get("/packages", s.handleListPackages)

			// Applications — the workload-centric twin of /packages: the
			// cluster's own services grouped by pkg/subject app-overlay,
			// anchored on container image:tag. See applications.go.
			r.Get("/applications", s.handleListApplications)
			r.Get("/applications/history", s.handleApplicationHistory)

			// Free-text resource search (name + namespace + labels +
			// annotations + container images). Used by the hub fan-out
			// for cross-cluster search; safe to call directly per-cluster.
			r.Get("/search", s.handleSearch)

			// Unified cluster-health endpoint — composes problems +
			// audit findings + warning events + generic CRD condition
			// fallback into one normalized list. Used by the hub
			// fan-out for cross-cluster issues.
			r.Get("/issues", s.handleIssues)
			r.Get("/issues/resource/{kind}/{namespace}/{name}", s.handleResourceIssues)
			r.Get("/issues/resource/{kind}/{namespace}/{name}/chaos", s.handleResourceActiveChaos)
			r.Get("/issues/recent-changes", s.handleIssueRecentChanges)
			r.Get("/settings/audit", s.handleGetAuditSettings)
			r.Put("/settings/audit", s.handlePutAuditSettings)
			r.Get("/events", s.handleEvents)
			r.Get("/changes", s.handleChanges)
			// The shared timeline wire contract (NDJSON + terminal record) —
			// the same shape the hub serves; backs the web client's single
			// ring-and-delta timeline path.
			r.Get("/timeline/events", s.handleTimelineEvents)

			// Pod logs (non-streaming)
			r.Get("/pods/{namespace}/{name}/logs", s.handlePodLogs)
			r.Get("/pods/{namespace}/{name}/environment", s.handlePodEnvironment)
			s.bindAction(r, http.MethodPost, "/pods/{namespace}/{name}/environment/reveal", resourceactions.ActionPodRevealEnvironment, s.handleRevealPodEnvironment)

			r.Get("/services/{namespace}/{name}/endpointslices", s.handleServiceEndpointSlices)
			r.Get("/gateways/{namespace}/{name}/routes", s.handleGatewayRoutes)

			// Pod debug (ephemeral container)
			r.Get("/pods/{namespace}/{name}/debug-access", s.bindWrite(s.handlePodDebugAccess))
			s.bindAction(r, http.MethodPost, "/pods/{namespace}/{name}/debug", resourceactions.ActionPodDebug, s.execWrite(s.handleCreateDebugContainer))
			s.bindAction(r, http.MethodPost, "/pods/{namespace}/{name}/debug/stop", resourceactions.ActionPodDebugStop, s.execWrite(s.handleStopDebugContainer))

			// Node debug (privileged debug pod)
			s.bindAction(r, http.MethodPost, "/nodes/{name}/debug", resourceactions.ActionNodeDebug, s.execWrite(s.handleNodeDebug))
			s.bindAction(r, http.MethodDelete, "/nodes/{name}/debug", resourceactions.ActionNodeDebugCleanup, s.bindWrite(s.handleNodeDebugCleanup))

			// Node operations (cordon/uncordon), read-only drain plan, and scheduled resource allocation.
			// The drain itself lives outside this timeout group, see above.
			s.bindAction(r, http.MethodPost, "/nodes/{name}/cordon", resourceactions.ActionNodeCordon, s.bindWrite(s.handleCordonNode))
			s.bindAction(r, http.MethodPost, "/nodes/{name}/uncordon", resourceactions.ActionNodeUncordon, s.bindWrite(s.handleUncordonNode))
			r.Post("/nodes/{name}/drain-plan", s.handleDrainPlan)
			r.Get("/nodes/{name}/allocated", s.handleNodeAllocated)

			// Pod file browser
			r.Get("/pods/{namespace}/{name}/files", s.handlePodFileList)
			r.Get("/pods/{namespace}/{name}/file", s.handlePodFilePreview)

			// Metrics (from metrics.k8s.io API)
			r.Get("/metrics/pods/{namespace}/{name}", s.handlePodMetrics)
			r.Get("/metrics/nodes/{name}", s.handleNodeMetrics)
			r.Get("/metrics/pods/{namespace}/{name}/history", s.handlePodMetricsHistory)
			r.Get("/metrics/nodes/{name}/history", s.handleNodeMetricsHistory)
			r.Get("/metrics/top/pods", s.handleTopPods)
			r.Get("/metrics/top/nodes", s.handleTopNodes)
			r.Get("/metrics/top/resources", s.handleTopResources)

			// Port forwarding
			r.Get("/portforwards", s.handleListPortForwards)
			s.bindAction(r, http.MethodPost, "/portforwards", resourceactions.ActionPodPortForward, s.bindWrite(s.handleStartPortForward))
			s.bindAction(r, http.MethodDelete, "/portforwards/{id}", resourceactions.ActionPodPortForwardStop, s.handleStopPortForward)
			r.Get("/portforwards/available/{type}/{namespace}/{name}", s.handleGetAvailablePorts)

			// Curl a Service's HTTP endpoint server-side (direct in-cluster dial,
			// no credentials). Works in-cluster/Cloud where port-forward can't.
			s.bindAction(r, http.MethodPost, "/curl/service", resourceactions.ActionServiceCurl, s.handleCurlService)

			// Active sessions (for context switch confirmation)
			r.Get("/sessions", s.handleGetSessions)

			// CronJob operations
			s.bindAction(r, http.MethodPost, "/cronjobs/{namespace}/{name}/trigger", resourceactions.ActionCronJobTrigger, s.bindWrite(s.handleTriggerCronJob))
			s.bindAction(r, http.MethodPost, "/cronjobs/{namespace}/{name}/suspend", resourceactions.ActionCronJobSuspend, s.bindWrite(s.handleSuspendCronJob))
			s.bindAction(r, http.MethodPost, "/cronjobs/{namespace}/{name}/resume", resourceactions.ActionCronJobResume, s.bindWrite(s.handleResumeCronJob))

			s.bindAction(r, http.MethodPost, "/workflows/{namespace}/{name}/stop", resourceactions.ActionWorkflowStop, s.bindWrite(s.handleWorkflowStop))
			s.bindAction(r, http.MethodPost, "/workflowtemplates/{namespace}/{name}/submit", resourceactions.ActionWorkflowTemplateSubmit, s.bindWrite(s.handleWorkflowTemplateSubmit))

			// Workload restart, scale, rollback. Writes are bound to the connection
			// the caller names (bindWrite in connection_binding.go).
			s.bindActions(r, http.MethodPost, "/workloads/{kind}/{namespace}/{name}/restart", resourceactions.Default().FamilyActionIDs(resourceactions.FamilyRestart), s.bindWrite(s.handleRestartWorkload))
			s.bindAction(r, http.MethodPost, "/workloads/{kind}/{namespace}/{name}/pause", resourceactions.ActionDeploymentPause, s.bindWrite(s.handlePauseDeployment))
			s.bindAction(r, http.MethodPost, "/workloads/{kind}/{namespace}/{name}/resume", resourceactions.ActionDeploymentResume, s.bindWrite(s.handleResumeDeployment))
			s.bindActions(r, http.MethodPost, "/workloads/{kind}/{namespace}/{name}/scale", resourceactions.Default().FamilyActionIDs(resourceactions.FamilyScale), s.bindWrite(s.handleScaleWorkload))
			r.Get("/workloads/{kind}/{namespace}/{name}/images", s.handleGetWorkloadImages)
			s.bindActions(r, http.MethodPost, "/workloads/{kind}/{namespace}/{name}/images", resourceactions.Default().FamilyActionIDs(resourceactions.FamilyWorkloadImages), s.bindWrite(s.handleSetWorkloadImages))
			r.Get("/workloads/{kind}/{namespace}/{name}/revisions", s.handleWorkloadRevisions)
			s.bindActions(r, http.MethodPost, "/workloads/{kind}/{namespace}/{name}/rollback", resourceactions.Default().FamilyActionIDs(resourceactions.FamilyWorkloadRollback), s.bindWrite(s.handleRollbackWorkload))

			// Generic reviewed resource-actions API (D4).
			r.Get("/resource-actions", s.handleResourceActionCatalog)
			r.Post("/resource-actions/{group}/{kind}/{verb}/access", s.handleResourceActionAccess)
			r.Post("/resource-actions/{group}/{kind}/{verb}/preview", s.handleResourceActionPreview)
			r.Post("/resource-actions/{group}/{kind}/{verb}/observe", s.handleResourceActionObserve)
			s.bindActions(r, http.MethodPost, "/resource-actions/{group}/{kind}/{verb}/execute", s.resourceActionEngine().ActionIDs(), s.handleResourceActionExecute)

			// Workload logs (non-streaming)
			r.Get("/workloads/{kind}/{namespace}/{name}/logs", s.handleWorkloadLogs)
			r.Get("/workloads/{kind}/{namespace}/{name}/runs", s.handleWorkloadRuns)
			r.Get("/workloads/{kind}/{namespace}/{name}/history", s.handleWorkloadHistory)
			r.Get("/workloads/{kind}/{namespace}/{name}/pods", s.handleWorkloadPods)
			r.Get("/workloads/{kind}/{namespace}/{name}/source", s.handleWorkloadSource)
			r.Get("/workloads/managed-health", s.handleManagedHealth)
			r.Get("/jobsets/{namespace}/{name}/resources", s.handleJobSetResources)
			r.Get("/jobsets/{namespace}/{name}/logs", s.handleJobSetLogs)
			r.Get("/kueue/admission/{kind}/{namespace}/{name}", s.handleKueueAdmission)
			r.Get("/kueue/provisioning/{namespace}/{name}", s.handleKueueProvisioning)
			r.Get("/kueue/position/{namespace}/{name}", s.handleKueuePosition)
			r.Get("/kueue/clusterqueues/{name}/workloads", s.handleKueueClusterQueueWorkloads)
			r.Get("/kueue/localqueues/{namespace}/{name}/workloads", s.handleKueueLocalQueueWorkloads)

			// Helm routes
			helmHandlers := helm.NewHandlers(s.resolveHelmNamespaces)
			helmHandlers.ConfigWriteAllowed = s.requireHelmSourceConfigWrite
			helmHandlers.ObjectScope = s.helmObjectScope
			helmHandlers.ResolveStorageNamespaces = s.resolveHelmStorageScope
			helmHandlers.BindWrite = s.bindWrite
			helmHandlers.BindAction = func(verb string, handler http.Handler) http.Handler {
				return resourceactions.BindHTTPHandler(handler, resourceactions.HelmActionID(verb))
			}
			helmHandlers.AdmitWrite = s.admitWrite
			helmHandlers.RegisterRoutes(r)

			// Image inspection routes
			imageHandlers := images.NewHandlers(s.imagePodReadDecision, s.imageExecDecision, s.imagePullSecretDecision)
			imageHandlers.RegisterRoutes(r)

			// Prometheus metrics routes. Every metrics read runs with Radar's
			// own Prometheus access, so each route authorizes the caller
			// through this gate before querying — see prometheusAuthGate.
			prometheuspkg.SetAuthGate(s.prometheusAuthGate)
			prometheuspkg.SetOpenObservePath(s.openObservePath)
			r.Post("/prometheus/rightsizing/scan", s.handleRightsizingScan)
			r.Get("/prometheus/rightsizing/scan", s.handleRightsizingScan)
			r.Get("/prometheus/rightsizing/scan/{scanId}", s.handleRightsizingScan)
			r.Delete("/prometheus/rightsizing/scan/{scanId}", s.handleRightsizingScan)
			prometheuspkg.Routes{Capture: connectionruntime.CaptureMetrics}.RegisterRoutes(r)
			r.Get("/metrics/datadog/agent", s.handleDatadogAgentPresence)
			r.Get("/metrics/openobserve/collector", s.handleOpenObserveCollectorPresence)
			r.Get("/agent/metrics-cluster-identity", s.handleMetricsClusterIdentity)
			r.Get("/agent/metrics-pod-sample", s.handleMetricsPodSample)
			r.Post("/agent/metrics-source/refresh", s.handleMetricsSourceRefresh)
			r.Post("/agent/custom-relations/refresh", s.handleCustomRelationsRefresh)
			r.Get("/custom-relations/status", s.handleCustomRelationsStatus)
			r.Get("/agent/workload-rightsizing-inventory", s.handleWorkloadRightsizingInventory)
			r.Get("/agent/workload-rightsizing-scope/{kind}/{namespace}/{name}", s.handleWorkloadRightsizingScope)
			r.Get("/agent/workload-metrics-scope/{kind}/{namespace}/{name}", s.handleWorkloadMetricsScope)

			// OpenCost routes
			r.Post("/opencost/application", s.handleOpenCostApplication)
			r.Post("/opencost/application/trend", s.handleOpenCostApplicationTrend)
			r.Get("/opencost/workload/{kind}/{namespace}/{name}", s.handleOpenCostWorkload)
			r.Get("/opencost/workload/{kind}/{namespace}/{name}/trend", s.handleOpenCostWorkloadTrend)
			opencost.RegisterRoutes(r, s.openCostRouteScope())

			// FluxCD routes
			s.bindActions(r, http.MethodPost, "/flux/{kind}/{namespace}/{name}/reconcile", resourceactions.FluxActionIDs("reconcile"), s.bindWrite(s.handleFluxReconcile))
			s.bindActions(r, http.MethodPost, "/flux/{kind}/{namespace}/{name}/sync-with-source", resourceactions.FluxActionIDs("sync-with-source"), s.bindWrite(s.handleFluxSyncWithSource))
			s.bindActions(r, http.MethodPost, "/flux/{kind}/{namespace}/{name}/suspend", resourceactions.FluxActionIDs("suspend"), s.bindWrite(s.handleFluxSuspend))
			s.bindActions(r, http.MethodPost, "/flux/{kind}/{namespace}/{name}/resume", resourceactions.FluxActionIDs("resume"), s.bindWrite(s.handleFluxResume))

			// Argo Rollouts progressive-delivery control plane. Rollback and
			// revision history are served by the /workloads routes above.
			r.Get("/rollouts/{namespace}/{name}/capabilities", s.handleRolloutCapabilities)
			r.Get("/rollouts/{namespace}/{name}/analysisruns", s.handleRolloutAnalysisRuns)
			s.bindActions(r, http.MethodPost, "/rollouts/{namespace}/{name}/{action}", resourceactions.Default().FamilyActionIDs(resourceactions.FamilyRolloutDelivery), s.bindWrite(s.handleRolloutOperation))

			// ArgoCD routes
			r.Get("/argo/destinations", s.handleArgoDestinations)

			// Sveltos read routes
			r.Get("/sveltos/overview", s.handleSveltosOverview)
			r.Get("/sveltos/join-inventory", s.handleSveltosJoinInventory)
			r.Get("/sveltos/profiles/{kind}/{namespace}/{name}", s.handleSveltosProfile(sveltosProfilePage))
			r.Get("/sveltos/profiles/{kind}/{namespace}/{name}/plan", s.handleSveltosProfile(sveltosProfilePlan))
			r.Get("/sveltos/profiles/{kind}/{namespace}/{name}/targeting", s.handleSveltosProfile(sveltosProfileTargeting))
			r.Get("/sveltos/profiles/{kind}/{namespace}/{name}/targeting/candidates", s.handleSveltosProfile(sveltosProfileCandidates))
			r.Get("/sveltos/clusters/{type}/{namespace}/{name}", s.handleSveltosClusterDetail)
			r.Get("/sveltos/managers", s.handleSveltosManagers)
			s.bindAction(r, http.MethodPost, "/sveltos/profiles/clusterprofiles/{namespace}/{name}/pause", resourceactions.ActionSveltosClusterProfilePause, s.bindWrite(s.handleSveltosProfilePause("clusterprofiles", true)))
			s.bindAction(r, http.MethodPost, "/sveltos/profiles/clusterprofiles/{namespace}/{name}/resume", resourceactions.ActionSveltosClusterProfileResume, s.bindWrite(s.handleSveltosProfilePause("clusterprofiles", false)))
			s.bindAction(r, http.MethodPost, "/sveltos/profiles/profiles/{namespace}/{name}/pause", resourceactions.ActionSveltosProfilePause, s.bindWrite(s.handleSveltosProfilePause("profiles", true)))
			s.bindAction(r, http.MethodPost, "/sveltos/profiles/profiles/{namespace}/{name}/resume", resourceactions.ActionSveltosProfileResume, s.bindWrite(s.handleSveltosProfilePause("profiles", false)))
			s.bindAction(r, http.MethodPost, "/argo/applications/{namespace}/{name}/sync", resourceactions.ActionArgoAppSync, s.bindWrite(s.handleArgoSync))
			s.bindAction(r, http.MethodPost, "/argo/applications/{namespace}/{name}/validate-resource", resourceactions.ActionArgoAppValidateResource, s.bindWrite(s.handleArgoValidateResource))
			s.bindAction(r, http.MethodPost, "/argo/applications/{namespace}/{name}/refresh", resourceactions.ActionArgoAppRefresh, s.bindWrite(s.handleArgoRefresh))
			s.bindAction(r, http.MethodPost, "/argo/applications/{namespace}/{name}/rollback", resourceactions.ActionArgoAppRollback, s.bindWrite(s.handleArgoRollback))
			s.bindAction(r, http.MethodPost, "/argo/applications/{namespace}/{name}/terminate", resourceactions.ActionArgoAppTerminate, s.bindWrite(s.handleArgoTerminate))
			s.bindAction(r, http.MethodPost, "/argo/applications/{namespace}/{name}/suspend", resourceactions.ActionArgoAppSuspend, s.bindWrite(s.handleArgoSuspend))
			s.bindAction(r, http.MethodPost, "/argo/applications/{namespace}/{name}/resume", resourceactions.ActionArgoAppResume, s.bindWrite(s.handleArgoResume))
			r.Get("/argo/applications/{namespace}/{name}/resource-diff", s.handleArgoResourceDiff)
			r.Get("/argo/applications/{namespace}/{name}/sync-diff", s.handleArgoSyncDiff)
			r.Get("/argo/applications/{namespace}/{name}/revision-metadata", s.handleArgoRevisionMetadata)

			// AI resource preview (minified output for MCP/debugging).
			// Mounted as a sub-group so agent-log middleware applies only
			// to /api/ai/* — UI-facing /api/resources/* stays untouched.
			r.Group(func(r chi.Router) {
				r.Use(aiAgentLogMiddleware)
				r.Get("/ai/resources/{kind}", s.handleAIListResources)
				r.Get("/ai/resources/{kind}/{namespace}/{name}", s.handleAIGetResource)
				r.Get("/ai/neighborhood/{kind}/{namespace}/{name}", s.handleAINeighborhood)
			})

			// Debug routes (for event pipeline diagnostics)
			r.Get("/debug/events", s.handleDebugEvents)
			r.Get("/debug/events/diagnose", s.handleDebugEventsDiagnose)
			r.Get("/debug/informers", s.handleDebugInformers)

			// Network policy evaluation
			r.Get("/network-policies/evaluate", s.handleEvaluateNetworkPolicies)

			// Traffic routes (non-streaming)
			r.Get("/traffic/sources", s.handleGetTrafficSources)
			r.Get("/traffic/flows", s.handleGetTrafficFlows)
			r.Get("/traffic/flows/records", s.handleGetTrafficRecords)
			r.Get("/traffic/source", s.handleGetActiveTrafficSource)
			r.Post("/traffic/source", s.handleSetTrafficSource)
			r.Post("/traffic/connect", s.handleTrafficConnect)
			r.Get("/traffic/connection", s.handleTrafficConnectionStatus)

			// Context routes
			r.Get("/contexts", s.handleListContexts)
			r.Post("/contexts/{name}", s.handleSwitchContext)

			// Active namespace switcher (k9s :ns equivalent for the
			// namespace-scoped path; informational filter for cluster-wide users)
			r.Get("/cluster/namespace-scope", s.handleGetNamespaceScope)
			r.Post("/cluster/namespace", s.handleSetActiveNamespace)

			// CAPI routes
			r.Get("/capi/clusters/{ns}/{name}/kubeconfig", s.handleCAPIClusterKubeconfig)
			s.bindAction(r, http.MethodPost, "/capi/clusters/{ns}/{name}/connect", resourceactions.ActionCAPIClusterConnect, s.bindWrite(s.handleCAPIClusterConnect))

			// Connection status routes (for graceful startup)
			r.Get("/connection", s.handleConnectionStatus)
			r.Post("/connection/retry", s.handleConnectionRetry)

			// In-product "help us improve Radar OSS" poll.
			r.Get("/poll", s.handlePollStatus)
			r.Post("/poll/shown", s.handlePollShown)
			r.Post("/poll/dismiss", s.handlePollDismiss)
			r.Post("/poll/submit", s.handlePollSubmit)

			// GitHub star status and action
			r.Get("/github/starred", s.handleGitHubStarStatus)
			r.Post("/github/star", s.handleGitHubStar)
			r.Post("/github/dismiss", s.handleGitHubDismiss)

			// Which release notes this local install has shown (in-cluster: browser-kept)
			r.Get("/whats-new", s.handleGetWhatsNew)
			r.Post("/whats-new/seen", s.handleMarkWhatsNewSeen)

			// Self-upgrade: Hub calls this over the yamux tunnel to patch this
			// Deployment's image. Cloud-owner-gated; uses the SA client (not user
			// impersonation).
			// Requires MY_POD_NAMESPACE + MY_DEPLOYMENT_NAME env vars (set by
			// the Helm chart when rbac.selfUpgrade=true).
			s.bindAction(r, http.MethodPost, "/agent/self-upgrade", resourceactions.ActionAgentSelfUpgrade, s.handleSelfUpgrade)

			// Settings (persisted user preferences)
			r.Get("/settings", s.handleGetSettings)
			r.Put("/settings", s.handlePutSettings)

			// Opt-in usage data: decision, report preview, and view counts
			r.Get("/usage-data", s.handleGetUsageData)
			r.Put("/usage-data", s.handlePutUsageData)
			r.Post("/usage-data/event", s.handleUsageEvent)
			r.Post("/usage-data/prompt-shown", s.handleUsagePromptShown)

			// Config (persisted startup configuration)
			r.Get("/config", s.handleGetConfig)
			r.Put("/config", s.handlePutConfig)
			r.Put("/integrations/prometheus", s.handleApplyPrometheusURL)
			r.Put("/integrations/cost", s.handleApplyCostSource)
			r.Put("/integrations/argocd", s.handleApplyArgoCDConfig)
			r.Get("/integrations/argocd/status", s.handleArgoCDStatus)
			r.Get("/integrations/connections", s.handleLocalConnections)
			r.Put("/integrations/connections", s.handleUpdateLocalConnection)
			r.Get("/integrations/openobserve", s.handleOpenObserveSetupView)
			r.Delete("/integrations/openobserve", s.handleOpenObserveRemoveAll)
			r.Get("/integrations/openobserve/links", s.handleOpenObserveLinks)
			r.Post("/integrations/openobserve/setup", s.handleOpenObserveSetup)
			r.Delete("/integrations/openobserve/cluster", s.handleOpenObserveRemoveCluster)

			// Desktop routes
			r.Post("/desktop/open-url", s.handleDesktopOpenURL)
			r.Post("/desktop/open-file", s.handleDesktopOpenFile)
			r.Post("/desktop/open-folder", s.handleDesktopOpenFolder)
			r.Post("/desktop/save-file", s.handleDesktopSaveFile)
			r.Post("/desktop/update", s.handleDesktopUpdateStart)
			r.Get("/desktop/update/status", s.handleDesktopUpdateStatus)
			r.Post("/desktop/update/apply", s.handleDesktopUpdateApply)
		})

		// Traffic streaming (no timeout)
		r.Get("/traffic/flows/stream", s.handleTrafficFlowsStream)
	})

	// OAuth/OIDC discovery probes from MCP HTTP clients. Without these
	// explicit 404s, two failure modes appear:
	//   (a) the index.html fallback below answers root-level /.well-known/* with the
	//       React index.html (HTTP 200, text/html);
	//   (b) the /mcp Mount answers /mcp/.well-known/* with 405 because the
	//       MCP handler only accepts POST.
	// Both responses trigger claude-code's MCP transport (per upstream issue
	// anthropics/claude-code#46879) to flip the server status to "needs-auth"
	// — Claude Code probes /.well-known/oauth-{protected-resource,
	// authorization-server} and /.well-known/openid-configuration before the
	// MCP initialize and treats any non-404 as "this server is OAuth-
	// protected." That leaks synthetic mcp__<server>__authenticate /
	// complete_authentication tools into the model's tool catalog, which the
	// agent then invents calls for. Per the MCP spec (RFC 9728 + RFC 8414),
	// servers that do not implement OAuth should return 404 here so the
	// client infers no auth is needed. Registered BEFORE the /mcp Mount so
	// chi's radix tree resolves /mcp/.well-known/* to NotFound instead of
	// letting the MCP handler answer with 405.
	r.Handle("/.well-known/*", http.NotFoundHandler())
	r.Handle("/mcp/.well-known/*", http.NotFoundHandler())
	r.Handle("/mcp-readonly/.well-known/*", http.NotFoundHandler())
	r.Handle("/mcp-apply/.well-known/*", http.NotFoundHandler())
	r.Handle("/mcp-investigation/.well-known/*", http.NotFoundHandler())

	// MCP server (Model Context Protocol for AI tools)
	if s.mcpHandler != nil {
		r.Mount("/mcp", s.wrapMCPHandler(s.mcpHandler))
	} else {
		r.Mount("/mcp", http.NotFoundHandler())
	}
	if s.mcpReadOnlyHandler != nil {
		r.Mount("/mcp-readonly", s.wrapMCPHandler(s.mcpReadOnlyHandler))
	} else {
		r.Mount("/mcp-readonly", http.NotFoundHandler())
	}
	if s.mcpApplyHandler != nil {
		r.Mount("/mcp-apply", s.bindWriteHandler(s.wrapMCPHandler(s.mcpApplyHandler)))
	} else {
		r.Mount("/mcp-apply", http.NotFoundHandler())
	}
	if s.mcpInvestigationHandler != nil {
		r.Mount("/mcp-investigation", s.bindWriteHandler(s.wrapMCPHandler(s.mcpInvestigationHandler)))
	} else {
		r.Mount("/mcp-investigation", http.NotFoundHandler())
	}

	// OAuth discovery probes from MCP HTTP clients. Without this, the frontend
	// catch-all answers /.well-known/oauth-* with HTML 200, which newer
	// claude-code parses as a broken OAuth flow and aborts MCP registration.
	// Radar's MCP server is unauthenticated when run locally; signal that
	// cleanly with a 404 so clients proceed without an auth handshake.
	if s.mcpOAuth == nil {
		r.Get("/.well-known/oauth-protected-resource", http.NotFound)
		r.Get("/.well-known/oauth-authorization-server", http.NotFound)
	}

	// Static files (frontend) - index.html fallback for client-side routes.
	if s.staticFS != nil {
		r.Handle("/*", frontendHandler(http.FS(s.staticFS), s.basePath))
	} else if s.devMode {
		// In dev mode, serve from web/dist
		r.Handle("/*", frontendHandler(http.Dir("web/dist"), s.basePath))
	}
}

func (s *Server) openCostRouteScope() opencost.RouteScope {
	return opencost.RouteScope{
		Capture: func(r *http.Request) (*opencost.Manager, func() string) {
			set := connectionruntime.Capture(r.Context())
			return set.Cost, set.Currency.Resolve
		},
		AllowedNamespaces: func(req *http.Request, requested []string) []string {
			if requested != nil {
				if k8s.ForceNamespaceScope {
					target := k8s.BoundOrCurrent(req.Context()).NamespaceScopeTarget()
					if target == "" || !slices.Contains(requested, target) {
						return []string{}
					}
					requested = []string{target}
				}
				return s.getUserNamespaces(req, requested)
			}
			return s.parseNamespacesForUser(req)
		},
		CanReadNodes: func(req *http.Request) bool {
			return s.canRead(req, "", "nodes", "", "list")
		},
	}
}

// NormalizeBasePath canonicalizes the optional URL prefix used when Radar is
// served behind an ingress path like /radar. Empty and "/" mean root.
func NormalizeBasePath(raw string) (string, error) {
	p := strings.TrimSpace(raw)
	if p == "" || p == "/" {
		return "", nil
	}
	if strings.Contains(p, "://") || strings.HasPrefix(p, "//") {
		return "", fmt.Errorf("must be a path, not a URL")
	}
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	// Allowlist rather than a blocklist: the value is interpolated into a chi
	// route pattern and into href/src attributes of the served index.html, so
	// anything outside unreserved RFC 3986 path characters is rejected up front
	// instead of relying on each consumer to escape it. Also blocks %-encoding,
	// which would make the configured prefix and the routed path disagree.
	for _, segment := range strings.Split(p, "/") {
		if segment == "" {
			continue
		}
		if segment == "." || segment == ".." {
			return "", fmt.Errorf("must not contain . or .. path segments")
		}
		for _, c := range segment {
			isAllowed := c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' ||
				c >= '0' && c <= '9' || c == '-' || c == '_' || c == '.' || c == '~'
			if !isAllowed {
				return "", fmt.Errorf("segment %q contains disallowed character %q — use only letters, digits, '-', '_', '.', '~'", segment, c)
			}
		}
	}
	clean := pathpkg.Clean(p)
	if clean == "/" || clean == "." {
		return "", nil
	}
	return clean, nil
}

// frontendHandler serves static files, falling back to index.html for client-side routing
func frontendHandler(fsys http.FileSystem, basePath string) http.Handler {
	fileServer := http.FileServer(fsys)

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Paths arrive root-relative even under a base path — basePathHandler
		// strips the prefix at the router edge. basePath is still needed to
		// rewrite the asset URLs inside index.html.
		path := r.URL.Path
		// The page and its files go out whole. The compression middleware gzips
		// whatever is written, so a range selected here would carry a
		// Content-Range counting uncompressed bytes the body doesn't contain.
		r.Header.Del("Range")

		if path == "/" || path == "/index.html" {
			serveFrontendIndex(w, r, fsys, basePath)
			return
		}

		f, err := fsys.Open(path)
		if err != nil {
			serveFrontendMissing(w, r, fsys, basePath)
			return
		}
		defer f.Close()

		stat, err := f.Stat()
		if err != nil || (stat.IsDir() && path != "/") {
			serveFrontendMissing(w, r, fsys, basePath)
			return
		}

		if fingerprintedAsset.MatchString(path) {
			w = &immutableWhenOK{ResponseWriter: w}
		}
		fileServer.ServeHTTP(w, r)
	})
}

// serveFrontendMissing answers a path with no file behind it. Client-side routes
// get the page. A missing asset gets 404: it is usually a chunk an earlier build
// named, requested by a tab opened before an upgrade, and the page would reach
// the browser as a 200 script it then rejects, hiding the miss from the logs.
func serveFrontendMissing(w http.ResponseWriter, r *http.Request, fsys http.FileSystem, basePath string) {
	if strings.HasPrefix(r.URL.Path, "/assets/") {
		w.Header().Set("Cache-Control", "no-store")
		http.NotFound(w, r)
		return
	}
	serveFrontendIndex(w, r, fsys, basePath)
}

// immutableWhenOK marks only a complete answer as cacheable. FileServer can
// still answer an asset URL with an error, such as 412 for a failed If-Match,
// and that must not be kept for a year.
type immutableWhenOK struct {
	http.ResponseWriter
	wroteHeader bool
}

func (w *immutableWhenOK) WriteHeader(code int) {
	if !w.wroteHeader {
		w.wroteHeader = true
		if code == http.StatusOK {
			w.Header().Set("Cache-Control", "max-age=31536000, immutable")
		}
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *immutableWhenOK) Write(b []byte) (int, error) {
	if !w.wroteHeader {
		w.WriteHeader(http.StatusOK)
	}
	return w.ResponseWriter.Write(b)
}

// fingerprintedAsset matches the build's content-hashed output, which a new
// build never reuses under the same name, so browsers can keep it without
// asking again. The embedded files carry no modification time, so anything
// else is downloaded in full on every page load. Files copied from web/public
// keep their names, including the logos under assets/skyhook/, and must not
// match.
var fingerprintedAsset = regexp.MustCompile(`^/assets/[^/]+-[A-Za-z0-9_-]{8}\.[A-Za-z0-9]+$`)

func serveFrontendIndex(w http.ResponseWriter, r *http.Request, fsys http.FileSystem, basePath string) {
	f, err := fsys.Open("/index.html")
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer f.Close()

	stat, err := f.Stat()
	if err != nil {
		http.NotFound(w, r)
		return
	}
	body, err := io.ReadAll(f)
	if err != nil {
		http.Error(w, "failed to read frontend index", http.StatusInternalServerError)
		return
	}
	body = rewriteFrontendIndex(body, basePath)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	// The page names the current build's chunks, so it must be fetched again
	// after an upgrade.
	w.Header().Set("Cache-Control", "no-cache")
	http.ServeContent(w, r, "index.html", stat.ModTime(), bytes.NewReader(body))
}

// prefixAttrPaths re-roots the href/src URLs of the served index.html under
// basePath, turning both root-absolute ("/x") and Vite's relative ("./x") forms
// into "{basePath}/x" — the latter matters at the root too, where basePath is
// empty and "./x" must still become "/x" so deep client routes resolve assets.
//
// Protocol-relative URLs ("//cdn.example.com/x") are deliberately skipped: they
// address another origin, and prefixing one would silently turn it into a local
// path that 404s. Scheme-qualified URLs never match, since the character after
// the quote isn't a slash.
func prefixAttrPaths(html, basePath string) string {
	for _, attr := range []string{`href="`, `src="`} {
		var out strings.Builder
		rest := html
		for {
			i := strings.Index(rest, attr)
			if i < 0 {
				out.WriteString(rest)
				break
			}
			out.WriteString(rest[:i+len(attr)])
			rest = rest[i+len(attr):]
			switch {
			case strings.HasPrefix(rest, "//"):
				// another origin — leave untouched
			case strings.HasPrefix(rest, "./"):
				out.WriteString(basePath + "/")
				rest = rest[len("./"):]
			case strings.HasPrefix(rest, "/"):
				out.WriteString(basePath + "/")
				rest = rest[len("/"):]
			}
		}
		html = out.String()
	}
	return html
}

func rewriteFrontendIndex(body []byte, basePath string) []byte {
	html := prefixAttrPaths(string(body), basePath)
	if basePath == "" {
		return []byte(html)
	}
	cfg := struct {
		BasePath  string `json:"basePath"`
		ApiBase   string `json:"apiBase"`
		AssetBase string `json:"assetBase"`
	}{
		BasePath:  basePath,
		ApiBase:   basePath + "/api",
		AssetBase: basePath,
	}
	cfgJSON, err := json.Marshal(cfg)
	if err != nil {
		return body
	}

	runtimeScript := `<script>window.__RADAR_RUNTIME_CONFIG__=` + string(cfgJSON) + `;</script>`
	if strings.Contains(html, `<script type="module"`) {
		html = strings.Replace(html, `<script type="module"`, runtimeScript+"\n    "+`<script type="module"`, 1)
	} else {
		html = strings.Replace(html, `</head>`, "    "+runtimeScript+"\n  </head>", 1)
	}
	return []byte(html)
}

// Start starts the server. If port is 0, an OS-assigned port is used.
func (s *Server) Start() error {
	return s.StartWithReady(nil)
}

// StartWithReady starts the server and signals on the ready channel once it
// is accepting connections. If port is 0, an OS-assigned port is used.
func (s *Server) StartWithReady(ready chan<- struct{}) error {
	configuredListenAddress := s.listenAddress
	listenAddress, err := NormalizeListenAddress(configuredListenAddress)
	if err != nil {
		return fmt.Errorf("invalid listen address %q: %w", configuredListenAddress, err)
	}
	s.listenAddress = listenAddress
	ln, err := listenPreferringPort(listenAddress, s.port, s.portFallback)
	if err != nil {
		displayAddr := net.JoinHostPort(listenAddress, strconv.Itoa(s.port))
		return fmt.Errorf("listen on %s: %w", displayAddr, err)
	}
	s.listener = ln
	if s.startupLog {
		s.logStartupSummaryBlock()
	} else {
		// Keep the security warnings fail-safe for any direct Server caller that
		// opts out of the full CLI/desktop startup block.
		if shouldWarnUnauthenticatedListener(listenAddress, s.authConfig.Enabled()) && !cloud.Mode() {
			log.Printf("WARNING: Radar's HTTP listener is unauthenticated and reachable on %s", listenAddress)
		}
		if s.authConfig.Mode == "proxy" && !cloud.Mode() {
			log.Printf("WARNING: Proxy auth trusts %s and %s; ensure the ingress strips client-supplied identity headers",
				sanitizeForLog(s.authConfig.UserHeader), sanitizeForLog(s.authConfig.GroupsHeader))
		}
	}
	s.broadcaster.Start()
	s.startUsageData()

	if ready != nil {
		close(ready)
	}

	return http.Serve(ln, localTCPHandler(s.router, cloudManagedPage(cloud.CurrentJoinStatus, s.cloudConnectCfg.frontendLookup(), s.cloudConnectCfg.cloudManagedLink(), s.staticFS)))
}

// listenPreferringPort binds port, or with fallback set and port taken, an
// OS-assigned port. Falling back inside the bind leaves no window for another
// process to take the port between a check and the listen.
func listenPreferringPort(listenAddress string, port int, fallback bool) (net.Listener, error) {
	ln, err := net.Listen("tcp", socketAddress(listenAddress, port))
	if err == nil || !fallback || port == 0 {
		return ln, err
	}
	log.Printf("Port %d is unavailable (%v); using an OS-assigned port", port, err)
	return net.Listen("tcp", socketAddress(listenAddress, 0))
}

func shouldWarnUnauthenticatedListener(listenAddress string, authEnabled bool) bool {
	return !authEnabled && !cloud.IsLoopbackHostname(listenAddress)
}

// localTCPHandler is the handler exposed on Radar's ordinary pod/host listener.
// In Cloud mode the full application is served only over the authenticated
// yamux session; this listener serves kubelet health probes and, for anyone
// else, a static page pointing to Radar Cloud. Without this split, any pod that
// could reach the ClusterIP Service could spoof the Hub's forwarded identity
// headers and use Radar as a Kubernetes impersonation deputy.
func localTCPHandler(next, cloudManaged http.Handler) http.Handler {
	if !cloud.Mode() {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/health" {
			cloudManaged.ServeHTTP(w, r)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// ActualPort returns the port the server is listening on.
// Useful when configured with port 0 (OS-assigned).
func (s *Server) ActualPort() int {
	if s.listener != nil {
		return s.listener.Addr().(*net.TCPAddr).Port
	}
	return s.port
}

// BasePath returns the normalized URL prefix the server mounted under, or ""
// when it serves from the root.
func (s *Server) BasePath() string {
	return s.basePath
}

// ActualAddr returns a locally dialable host:port, including for wildcard binds.
func (s *Server) ActualAddr() string {
	return clientAddress(s.listenAddress, s.ActualPort())
}

// SetUpdater attaches a desktop updater to the server, enabling the
// /api/desktop/update/* endpoints. Only used by the desktop app.
func (s *Server) SetUpdater(u *updater.Updater) {
	s.updater = u
}

// SetSaveFileFunc attaches a native save-file callback, enabling the
// /api/desktop/save-file endpoint. The callback should show a native OS save
// dialog, write the data to the chosen path, and return the path.
// Only used by the desktop app.
func (s *Server) SetSaveFileFunc(fn func(defaultFilename string, data []byte) (string, error)) {
	s.saveFileFunc = fn
}

// SetSaveFileStreamFunc attaches a native save callback that consumes the file
// as a stream, enabling the /api/pods/{ns}/{name}/files/save endpoint. It exists
// so a large file can go from the cluster to disk without a copy of it passing
// through the webview. The callback should write the stream to the chosen path
// and return that path, leaving nothing behind if the write fails.
// Only used by the desktop app.
func (s *Server) SetSaveFileStreamFunc(fn func(defaultFilename string, r io.Reader) (string, error)) {
	s.saveFileStreamFunc = fn
}

// Handler returns the full application handler for the authenticated Cloud
// tunnel and httptest. In Cloud mode, Start exposes only the health-only wrapper
// on the ordinary TCP listener.
func (s *Server) Handler() http.Handler {
	return s.router
}

// StopInvestigations stops Diagnose runs as "stopped", keeping them resumable
// after a restart. Shutdown calls it before retiring the connection, which would
// otherwise end their turns as stale.
func (s *Server) StopInvestigations() {
	if runs := s.aiRunManager(); runs != nil {
		runs.Shutdown()
	}
}

// Stop gracefully stops the server and releases the listening port.
func (s *Server) Stop() {
	s.contextSwitch.Stop()
	s.portForwards.stopAll()
	s.execSessions.stopAll()
	StopAllLocalTermSessions()
	s.StopInvestigations() // cancel investigations so agent children don't outlive us
	s.broadcaster.Stop()
	if s.stopUsageData != nil {
		s.stopUsageData()
	}
	usagedata.Shutdown()
	if s.listener != nil {
		s.listener.Close()
	}
}

// Handlers

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	conn := k8s.BoundOrCurrent(r.Context())
	cache := conn.ResourceCache()
	status := "healthy"
	if cache == nil {
		status = "degraded"
	}

	// Timeline store status is informational only and doesn't affect overall status.
	var timelineStats map[string]any
	if store := timeline.GetStore(); store != nil {
		timelineStats = map[string]any{
			"store_present": true,
			"store_errors":  timeline.GetStoreErrorCount(),
			"total_drops":   timeline.GetTotalDropCount(),
		}
	}

	// Get runtime stats
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	runtimeStats := map[string]any{
		"heapMB":        float64(m.HeapAlloc) / 1024 / 1024,
		"heapObjectsK":  float64(m.HeapObjects) / 1000,
		"goroutines":    runtime.NumGoroutine(),
		"uptimeSeconds": int(time.Since(s.startTime).Seconds()),
	}

	// Get informer counts for diagnostics
	dynamicInformerCount := 0
	if dynCache := conn.DynamicResourceCache(); dynCache != nil {
		dynamicInformerCount = dynCache.GetInformerCount()
	}
	runtimeStats["typedInformers"] = 16 // Fixed count of typed informers in cache.go
	runtimeStats["dynamicInformers"] = dynamicInformerCount

	// Get metrics collection health
	var metricsHealth *k8s.MetricsCollectionHealth
	if store := conn.MetricsHistory(); store != nil {
		h := store.CollectionHealth()
		metricsHealth = &h
	}

	s.writeJSON(w, map[string]any{
		"status":        status,
		"resourceCount": cache.GetResourceCount(),
		"timeline":      timelineStats,
		"runtime":       runtimeStats,
		"metrics":       metricsHealth,
	})
}

func (s *Server) handleVersionCheck(w http.ResponseWriter, r *http.Request) {
	var info *version.UpdateInfo
	if deploymentMode() == k8s.DeploymentModeCloud {
		info = version.CheckForUpdateRelease(r.Context())
	} else {
		info = version.CheckForUpdate(r.Context())
	}
	s.writeJSON(w, version.WithProductHuntLaunch(info))
}

func (s *Server) handleClusterInfo(w http.ResponseWriter, r *http.Request) {
	info, err := k8s.GetClusterInfo(r.Context())
	if err != nil {
		s.writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.writeJSON(w, info)
}

// advertisedFeatures lists what this binary serves. Every flag is true here;
// an older binary simply lacks it.
func advertisedFeatures() k8s.FeatureCapabilities {
	return k8s.FeatureCapabilities{
		Architecture:                 true,
		ArchitectureSignals:          true,
		ArchitectureEndpoints:        true,
		ApplicationEvidence:          true,
		DatadogAgentPresence:         true,
		DatadogRightsizing:           true,
		SealedSecretsController:      true,
		TraefikRoutes:                true,
		SealedSecretsCert:            true,
		ResourceReadCoverage:         true,
		SearchCoverage:               true,
		SearchEventContent:           true,
		YAMLReview:                   true,
		YAMLSchemas:                  true,
		WorkloadImages:               true,
		DeploymentPause:              true,
		SubstrateHealthMetrics:       true,
		SubstrateWorkspace:           true,
		KagentAttribution:            true,
		KagentWorkspace:              true,
		ResourceIssues:               true,
		ResourceIssueCoverage:        true,
		ResourceActiveChaos:          true,
		IssueCorrelation:             true,
		PodDebugAccess:               true,
		PodDebugProfiles:             true,
		PodDebugStop:                 true,
		PodEnvironment:               true,
		PolicyResource:               true,
		WorkloadHistory:              true,
		WorkloadSource:               true,
		RunningCodeHistory:           true,
		CNPGWorkspace:                true,
		CNPGProtectionSetup:          true,
		CNPGPostureChecks:            true,
		VeleroWorkspace:              true,
		VeleroBackupNow:              true,
		VeleroSchedulePause:          true,
		Sveltos:                      true,
		VeleroRuns:                   true,
		VeleroDeleteBackup:           true,
		ResourceDeletePreconditions:  true,
		WorkloadRestartPreconditions: true,
		RolloutPromoteGate:           true,
		ResourceActions:              true,
		VeleroRunVolumes:             true,
		VeleroRunArtifacts:           true,
		VeleroLogDownload:            true,
		ServiceEndpointSlices:        true,
		GatewayRoutes:                true,
		TrafficRecords:               true,
		GitOpsWriteEvidence:          true,
		GitOpsActionCapabilities:     true,
		OwnerAccessGrantReview:       true,
		CloudClusterAccess:           true,
		ArgoRollbackSync:             true,
		ArgoSyncInheritance:          true,
		ArgoEnableSelfHealOff:        true,
		AgentSigninCheck:             true,
		HelmSourceIdentity:           true,
		HelmInventory:                true,
		SecretLiveRead:               true,
		SecretReveal:                 true,
		ClusterScopedPlaceholder:     true,
		KueuePendingPosition:         true,
		RayClusterPods:               true,
		ReplicaSetLogs:               true,
		PodSidecarMarks:              true,
		KueueQueueWorkloads:          true,
		CapacityKueueAdmission:       true,
		PodFileUpload:                true,
		PodFileEdit:                  true,
		Vulnerabilities:              true,
		VulnerabilitiesExport:        true,
		RuntimeAdvisoryChecks:        true,
		RuntimeAdvisoryProgress:      true,
		VulnerabilityIntel:           true,
		CronJobTriggerJobName:        true,
		WorkflowStop:                 true,
		AgentSandboxWorkspace:        true,
		WorkflowTemplateSubmit:       true,
		KedaPause:                    true,

		OpenObserveCollectorPresence: true,
		OpenObserveLocalSetup:        true,
		ManagedWorkloadHealth:        true,
		OpenObserveLinks:             true,
		ConstrainedImpersonation:     true,
		ResourceDeleteAccess:         true,
		NodeAllocatedResources:       true,
		TopNodesCoverage:             true,
		GPUTelemetry:                 true,
		GPUWorkspace:                 true,
		GPUAdvisory:                  true,
		GPUAdvisoryFleet:             true,
		GPUHistory:                   true,
		GPUFleetTelemetry:            true,
		GPUTelemetrySort:             true,
		ServingMetrics:               true,
	}
}

func (s *Server) handleCapabilities(w http.ResponseWriter, r *http.Request) {
	// Every check below reads one connection, so a switch mid-request can't
	// combine one cluster's grants with another's visibility.
	r = r.WithContext(k8s.CaptureConnection(r.Context()))
	conn := k8s.BoundOrCurrent(r.Context())
	var caps *k8s.Capabilities
	var err error

	// No RBAC checks until connected. Each one runs the exec credential plugin,
	// so a page loaded while Radar is still connecting would queue a dozen
	// extra plugin runs (and browser sign-in tabs) behind the connectivity
	// check. The browser fetches capabilities again once connected.
	connected := k8s.GetConnectionStatus().State == k8s.StateConnected
	if !connected {
		caps = &k8s.Capabilities{HelmWriteUnavailable: true}
	} else if user := auth.UserFromContext(r.Context()); user != nil {
		// When auth is enabled, check capabilities for the specific user
		caps, err = k8s.CheckCapabilitiesForUser(r.Context(), user.Username, user.Groups)
	} else {
		caps, err = k8s.CheckCapabilities(r.Context())
	}
	if err != nil {
		s.writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	responseCaps := *caps
	caps = &responseCaps

	caps.MCPEnabled = s.mcpEnabled()
	caps.MCPReadOnly = s.mcpReadOnly()
	caps.MCPExecTools = s.mcpHandler != nil && s.mcpExecTools
	caps.MCPHTTPTools = s.mcpHandler != nil && s.mcpHTTPTools
	caps.MCPHelmTools = s.mcpHandler != nil && k8s.HelmWriteAvailable(s.authConfig.Enabled())
	caps.MCPApplicationEvidence = s.mcpApplicationEvidenceAvailable(r)
	caps.Deployment = k8s.DeploymentInfo{Mode: deploymentMode()}
	if cloudMode() && !pkgauth.UserTokenMode() && cloud.OwnerAccessConfigured() {
		approved := cloud.OwnerAccess()
		caps.OwnerAccess = &approved
		caps.OwnerAccessSetup = readOwnerAccessSetup()
	}
	caps.CloudConnect = s.cloudConnectCapability()
	caps.GPUAdvisory = true
	caps.Features = advertisedFeatures()
	caps.SveltosInstalled = SveltosInstalled(conn.Discovery())
	caps.ReviewedActions = &pkgactions.ReviewedActionsCapability{
		ContractVersion: pkgactions.ContractVersion,
		Actions:         s.offeredResourceActionIDs(r),
	}
	// handlePodFileUpload and handlePodFileEdit refuse in Radar Cloud; hide
	// the controls to match.
	caps.Features.PodFileUpload = !cloudMode()
	caps.Features.PodFileEdit = !cloudMode()
	caps.SubstrateLocalConnection = s.substrateLocal()
	caps.AuthEnabled = s.authConfig.Enabled()
	caps.ConfigManagement = s.configManagement()
	if s.nodeDebugNeedsSignIn() {
		caps.NodeDebug = new(bool)
	}
	status, _ := s.localTerminalUnavailable(r)
	caps.LocalTerminal = status == 0
	caps.LocalShell = "posix"
	if runtime.GOOS == "windows" {
		caps.LocalShell = "powershell"
	}
	if user := auth.UserFromContext(r.Context()); user != nil {
		caps.Username = user.Username
		caps.Impersonation = k8s.ImpersonationCapabilityFor(conn, user)
	}

	// Namespace-scoped re-check for controls whose permission can differ by
	// namespace. This keeps action visibility aligned with the namespace the
	// user is viewing rather than only the kubeconfig default namespace.
	if ns := r.URL.Query().Get("namespace"); ns != "" && connected {
		var nsCaps *k8s.NamespaceCapabilities
		if user := auth.UserFromContext(r.Context()); user != nil {
			nsCaps, err = k8s.CheckNamespaceCapabilitiesForUser(r.Context(), user.Username, user.Groups, ns)
		} else {
			nsCaps, err = k8s.CheckNamespaceCapabilities(r.Context(), ns)
		}
		if err != nil {
			log.Printf("[capabilities] namespace-scoped check for %q failed: %v", ns, err)
		} else if nsCaps != nil {
			mergeNamespaceCapabilities(caps, nsCaps)
			if caps.PodDebug {
				caps.PodDebugImage = s.resolveDebugImage("")
			}
			if nsCaps.Errors != (k8s.NamespaceCapabilityErrors{}) {
				caps.ChecksIncomplete = true
			}
		}
	}

	// Port-forward binds a local TCP listener on the radar host and proxies it to
	// the pod — only reachable when radar runs as a local binary. In-cluster
	// (Radar Cloud, reached over the tunnel) the listener would live on the radar
	// pod, unreachable from the user's browser, so the feature can't work
	// regardless of RBAC. Force it off after the namespace merge so a clean
	// per-namespace RBAC grant can't re-enable a capability the runtime can't
	// honor. Mirrors LocalTerminal's runtime-mode gate.
	if k8s.RunsAsServer() {
		caps.PortForward = false
	}

	// Resource permissions come straight from the cached probe result, which
	// populates every field of ResourcePermissions via field pointers in
	// resourceProbeTargets(). Using GetEnabledResources() instead would
	// silently drop fields that have no typed informer (the dynamic-cache
	// CRDs surface via probe-result only). The probe-not-yet-run fallback
	// kicks off a probe so the response isn't blank on startup.
	//
	// Intentionally NOT guarded by s.requireConnected — the frontend polls
	// /api/capabilities to detect disconnect/loading state, so the endpoint
	// must still respond when the cluster isn't connected. A nil
	// caps.Resources (resources field omitted from JSON) is the documented
	// "no probe data yet" signal; the frontend has separate connection
	// state to distinguish loading from RBAC restrictions.
	result := conn.CachedPermissionResult()
	if result == nil && conn.ResourceCache() != nil {
		// A probe superseded by a switch or rescope describes what it probed,
		// not what is being rendered: leave resources unset instead.
		if probed, current := conn.CheckResourcePermissions(r.Context()); current {
			result = conn.CachedPermissionResult()
			// Only the no-client response is intentionally served without caching.
			if result == nil && (conn.Client() == nil || conn.Dynamic() == nil) {
				result = probed
			}
		}
	}
	if result != nil {
		caps.Resources = result.Perms
		caps.Visibility = k8s.BuildVisibilitySummary(result, r.URL.Query().Get("namespace"))
	}

	caps.Karpenter = s.karpenterCapability(r, conn)

	// Report the PolicyReport index state so the frontend can say WHY a policy
	// view is empty. Omitted when Kyverno isn't installed at all — there is
	// nothing for the operator to act on, and a "not installed" note on every
	// non-Kyverno cluster would be noise.
	if prStatus := conn.PolicyReportStatus(); prStatus.Status != k8s.KyvernoStatusNotInstalled {
		caps.PolicyReports = &prStatus
	}

	s.writeJSON(w, caps)
}

func mergeNamespaceCapabilities(caps *k8s.Capabilities, nsCaps *k8s.NamespaceCapabilities) {
	caps.PodExecUID = nsCaps.Exec && !nsCaps.Errors.Exec
	caps.PodDebug = !cloudMode() && nsCaps.Exec && nsCaps.PodDebug
	caps.Exec = mergeNamespaceCapability(caps.Exec, nsCaps.Exec, nsCaps.Errors.Exec)
	caps.Logs = mergeNamespaceCapability(caps.Logs, nsCaps.Logs, nsCaps.Errors.Logs)
	caps.PortForward = mergeNamespaceCapability(caps.PortForward, nsCaps.PortForward, nsCaps.Errors.PortForward)
	caps.HelmWrite = mergeNamespaceCapability(caps.HelmWrite, nsCaps.HelmWrite, nsCaps.Errors.HelmWrite)
	k8s.MergeWorkloadWrites(&caps.WorkloadWrites, nsCaps.WorkloadWrites, nsCaps.Errors.WorkloadWrites, mergeNamespaceCapability)
	k8s.MergeCapabilityReasons(caps, nsCaps)
}

func mergeNamespaceCapability(global, namespaced, checkErrored bool) bool {
	if checkErrored {
		return global || namespaced
	}
	// A clean namespace result is authoritative: global may have come from
	// the effective-namespace fallback and must not bleed into a different
	// namespace. On API errors, keep any existing grant so transient SAR
	// failures do not revoke controls.
	return namespaced
}

// parseNamespacesForUser parses namespace query params and filters by user permissions.
// Returns nil for "all namespaces" (no filter), a populated slice for specific namespaces,
// or an empty non-nil slice when the user has no namespace access.
// Use readscope.NoNamespaceAccess() to check the no-access case.
//
// A request that names no namespaces reads everything the caller may see:
// data reads never inherit a stored view selection. The namespace picker's
// selection is a remembered UI preference that the UI sends explicitly, so a
// caller acting as the same user for another purpose (Radar Hub's fan-outs,
// background pollers seeded by --namespaces) isn't silently narrowed by a
// pick made while browsing. The --namespace-scope clamp still applies — it is
// the real extent of the cache.
func (s *Server) parseNamespacesForUser(r *http.Request) []string {
	namespaces, _ := s.parseNamespacesForUserWithStatus(r)
	return namespaces
}

// parseNamespacesForUserWithStatus is parseNamespacesForUser that also reports
// when the caller's namespace access couldn't be determined, so an empty
// answer can be told apart from no access.
func (s *Server) parseNamespacesForUserWithStatus(r *http.Request) ([]string, bool) {
	namespaces := parseNamespaces(r.URL.Query())
	if k8s.ForceNamespaceScope {
		target := k8s.BoundOrCurrent(r.Context()).NamespaceScopeTarget()
		if target == "" {
			return []string{}, false
		}
		if namespaces == nil {
			namespaces = []string{target}
		} else if slices.Contains(namespaces, target) {
			namespaces = []string{target}
		} else {
			return []string{}, false
		}
	}
	return s.getUserNamespacesWithStatus(r, namespaces)
}

// resolveHelmNamespaces decides which namespaces a Helm list (releases, upgrade
// checks, the inventory) should query for this request. Helm releases are
// always namespaced (stored as Secrets/ConfigMaps in a namespace), so unlike
// cluster-scoped kinds it is always safe to narrow an "all namespaces" request
// to the identity's accessible namespaces — which is what lets a
// namespace-restricted ServiceAccount read Helm without a cluster-wide
// `list secrets`.
//
// Returns:
//   - (nil, true)        cluster-wide: a single AllNamespaces list
//   - (namespaces, true) list each and merge
//   - (nil, false)       no namespace access — caller returns an empty result
func (s *Server) resolveHelmNamespaces(r *http.Request) ([]string, bool) {
	namespaces, ok, _ := s.resolveHelmNamespacesChecked(r)
	return namespaces, ok
}

// resolveHelmNamespacesChecked is resolveHelmNamespaces that also says whether
// every Secrets check behind the answer was answered.
func (s *Server) resolveHelmNamespacesChecked(r *http.Request) ([]string, bool, bool) {
	namespaces, ok, checked, _ := s.resolveHelmStorageScope(r)
	return namespaces, ok, checked
}

// resolveHelmStorageScope is resolveHelmNamespacesChecked that also returns
// the namespaces it left out because the caller can't list Secrets there, so
// a read over the result can say what it didn't check.
func (s *Server) resolveHelmStorageScope(r *http.Request) ([]string, bool, bool, []string) {
	// An explicit ?namespace=/?namespaces= request is honored as-is. Helm reads
	// run as the caller (user impersonation, or the SA when auth is off), so the
	// apiserver authorizes the secrets read directly — routing this through
	// parseNamespacesForUser would intersect it with the pod/deployment-based
	// namespace discovery and wrongly drop a namespace where the caller has
	// secrets but no pod access. A denied namespace surfaces as a 403 from the
	// per-namespace list rather than a silent empty result.
	if explicit := parseNamespaces(r.URL.Query()); len(explicit) > 0 {
		// Under --namespace-scope the informer cache holds only the pinned
		// namespace; keep Helm consistent with the rest of the UI by clamping an
		// explicit filter to the pinned namespace (empty when it's out of scope)
		// instead of reading releases the cache doesn't cover.
		if k8s.ForceNamespaceScope {
			if target := k8s.BoundOrCurrent(r.Context()).NamespaceScopeTarget(); target != "" && slices.Contains(explicit, target) {
				return []string{target}, true, true, nil
			}
			return []string{}, true, true, nil
		}
		return explicit, true, true, nil
	}

	namespaces := s.parseNamespacesForUser(r)
	return upgrade.ResolveHelmNamespacesChecked(r.Context(), httpUpgradeAuthorizer{s: s, r: r}, namespaces)
}

// resolveHelmNamespacesForScope applies Helm's Secret-specific RBAC and
// no-auth fallback behavior to an already resolved workload namespace scope.
// Callers that intentionally ignore the browsing namespace picker (such as the
// cluster upgrade scan) can reuse the same Helm resolution without rebuilding
// it from request query state.
func (s *Server) resolveHelmNamespacesForScope(r *http.Request, namespaces []string) ([]string, bool) {
	return upgrade.ResolveHelmNamespaces(r.Context(), httpUpgradeAuthorizer{s: s, r: r}, namespaces)
}

func namespaceNamesInCache(cache *k8s.ResourceCache) []string {
	if cache == nil {
		return nil
	}
	lister := cache.Namespaces()
	if lister == nil {
		return nil
	}
	nsList, err := lister.List(labels.Everything())
	if err != nil {
		return nil
	}
	names := make([]string, 0, len(nsList))
	for _, ns := range nsList {
		names = append(names, ns.Name)
	}
	return names
}

func dedupeStrings(values []string) []string {
	if len(values) < 2 {
		return values
	}
	seen := make(map[string]struct{}, len(values))
	out := values[:0]
	for _, v := range values {
		if _, ok := seen[v]; ok {
			continue
		}
		seen[v] = struct{}{}
		out = append(out, v)
	}
	return out
}

// prometheusAuthGate is the per-request read check behind every metrics
// route. Two checks, both load-bearing:
//
//  1. canRead (SAR): does the user have RBAC for this verb on this resource?
//     With namespace="" that is the all-namespaces check the cluster-wide
//     surfaces (raw PromQL, cluster aggregate) gate on.
//  2. getUserNamespaces: is the namespace in the user's discovered allow-list?
//     Matches handleGetResource semantics on the main resource API. Without
//     it a user with a cluster-wide SAR for "get" could read derived data in
//     namespaces they are otherwise filtered out of.
//
// Passes through when auth is disabled (no user on the request).
func (s *Server) prometheusAuthGate(req *http.Request, group, resource, namespace, verb string) bool {
	if !s.canRead(req, group, resource, namespace, verb) {
		return false
	}
	if namespace != "" && readscope.NoNamespaceAccess(s.getUserNamespaces(req, []string{namespace})) {
		return false
	}
	return true
}

// canRead authorizes a single (verb, group, resource, namespace) tuple for
// the calling user via SubjectAccessReview. Used to gate cluster-scoped
// reads — namespace-list discovery is too narrow a signal to authorize
// arbitrary cluster-scoped kinds (a user can have cluster-wide pod
// visibility without `list nodes`, `list secrets`, etc.).
//
// Returns true when:
//
//   - auth is disabled (no user on context — local kubeconfig case), OR
//   - the apiserver's SAR for this exact tuple says yes
//
// Results are cached on UserPermissions and live only as long as the
// surrounding namespace-discovery cache entry (2-min TTL by default), so
// RBAC changes propagate within the TTL window.
//
// Pass namespace="" for a cluster-scoped check. For a namespaced resource
// an empty namespace makes the SubjectAccessReview an all-namespaces check
// ("may the user list pods cluster-wide?"), which is how cluster-wide
// surfaces are gated.
func (s *Server) canRead(r *http.Request, group, resource, namespace, verb string) bool {
	allowed, _ := s.canReadDecision(r, group, resource, namespace, verb)
	return allowed
}

func (s *Server) canReadDecision(r *http.Request, group, resource, namespace, verb string) (bool, bool) {
	return s.canReadDecisionModeBudgeted(r, group, resource, namespace, verb, true, true)
}

func (s *Server) canReadDecisionModeBudgeted(r *http.Request, group, resource, namespace, verb string, remap, consumeBudget bool) (bool, bool) {
	user := auth.UserFromContext(r.Context())
	if user == nil || s.permCache == nil {
		return true, true
	}
	if k8s.PermissionCacheFor(r.Context(), s.permCache).Get(user.Username, user.Groups) == nil {
		// Trigger namespace discovery so SAR cache has a parent UserPermissions
		// entry. parseNamespacesForUser is the canonical path that populates
		// this; if it hasn't run yet, canReadUser falls through to a fresh SAR.
		_ = s.getUserNamespaces(r, []string{})
	}
	return s.canReadUserDecisionModeBudgeted(r.Context(), user, group, resource, namespace, verb, remap, consumeBudget)
}

// canReadUser is the request-free core of canRead: it authorizes a single
// (verb, group, resource, namespace) tuple for an already-resolved user via
// SubjectAccessReview, memoizing on the user's UserPermissions.canI cache.
//
// Split out so the SSE broadcast loop — a background goroutine with no
// *http.Request — can authorize per-client change frames with the same gate
// REST uses. The caller captures the user at subscribe time (where the request
// is available) and passes a long-lived context for SAR cancellation.
//
// Fail-closed: no apiserver / SAR error → deny. Returns true only when auth is
// disabled (nil user) or the SAR allows it.
func (s *Server) canReadUser(ctx context.Context, user *auth.User, group, resource, namespace, verb string) bool {
	allowed, _ := s.canReadUserDecision(ctx, user, group, resource, namespace, verb)
	return allowed
}

func (s *Server) canReadUserDecision(ctx context.Context, user *auth.User, group, resource, namespace, verb string) (bool, bool) {
	return s.canReadUserDecisionModeBudgeted(ctx, user, group, resource, namespace, verb, true, true)
}

func (s *Server) canReadUserDecisionModeBudgeted(ctx context.Context, user *auth.User, group, resource, namespace, verb string, remap, consumeBudget bool) (bool, bool) {
	if user == nil || s.permCache == nil {
		return true, true
	}
	if remap && group == sveltos.ConfigGroup && resource == "clusterreports" && (verb == "get" || verb == "list" || verb == "watch") {
		decision := k8s.EvaluateClusterReportAccess(ctx, s.sveltosReportAccessCheckerForUser(ctx, user, requestAccessBudget(ctx)), namespace, verb)
		return decision.Allowed(), decision.Checked
	}
	perms := k8s.PermissionCacheFor(ctx, s.permCache).Get(user.Username, user.Groups)
	// Keyed by connection generation, not context name: a reconnect under the
	// same name can reach a different cluster, and the review must run on the
	// client its key names.
	conn := k8s.BoundOrCurrent(ctx)
	client, generation := conn.Client(), conn.ClientGeneration()
	genStr := strconv.FormatUint(generation, 10)
	question := pkgauth.AccessReviewQuestion{Verb: verb, Group: group, Resource: resource, Namespace: namespace}
	if budget := requestAccessBudget(ctx); budget != nil {
		if allowed, hit := s.accessReviews.Cached(perms, genStr, question); hit {
			return ceilingGatedDecision(ctx, user, group, resource, "", namespace, verb, allowed, true)
		}
		if consumeBudget && (ctx.Err() != nil || !readscope.ConsumeAccessBudget(budget)) {
			return false, false
		}
	}
	allowed, authoritative := s.accessReviews.Decide(ctx, user, perms, genStr, question, func(ctx context.Context) (bool, bool) {
		// A SubjectAccessReview is a POST, which the client's request deadlines
		// leave unbounded.
		ctx, cancel := context.WithTimeout(ctx, accessReviewTimeout)
		defer cancel()
		return canReadUserSARWith(ctx, client, user, group, resource, namespace, verb)
	})
	return ceilingGatedDecision(ctx, user, group, resource, "", namespace, verb, allowed, authoritative)
}

func (s *Server) sveltosReportAccessCheckerForUser(ctx context.Context, user *auth.User, budget *atomic.Int32) k8s.ReportAccessChecker {
	if user == nil || s.permCache == nil {
		return k8s.ReportAccessChecker{Unauthenticated: true}
	}
	if budget == nil {
		budget = requestAccessBudget(ctx)
	}
	return k8s.ReportAccessChecker{
		Budget: budget,
		Cached: s.cachedAccessReview(ctx, user),
		Check: func(checkCtx context.Context, group, resource, namespace, verb string) (bool, bool) {
			return s.canReadUserDecisionModeBudgeted(checkCtx, user, group, resource, namespace, verb, false, false)
		},
	}
}

func (s *Server) sveltosReportAccessChecker(r *http.Request, budget *atomic.Int32) k8s.ReportAccessChecker {
	return s.sveltosReportAccessCheckerForUser(r.Context(), auth.UserFromContext(r.Context()), budget)
}

func (s *Server) newSveltosReportProjector(r *http.Request, verb string, budget *atomic.Int32) *k8s.SveltosReportProjector {
	return k8s.NewSveltosReportProjectorWithPolicy(k8s.BoundOrCurrent(r.Context()), verb, s.sveltosReportAccessChecker(r, budget))
}

func (s *Server) projectSveltosReport(r *http.Request, u *unstructured.Unstructured, verb string) *unstructured.Unstructured {
	projected, _ := s.projectSveltosReportWithFacts(r, u, verb)
	return projected
}

func (s *Server) projectSveltosReportWithFacts(r *http.Request, u *unstructured.Unstructured, verb string) (*unstructured.Unstructured, *sveltos.ReportDrawerFacts) {
	if !k8score.IsSveltosClusterReport(u) {
		return u, nil
	}
	projected, planOpts, decision := s.newSveltosReportProjector(r, verb, nil).ProjectWithPlanOptions(r.Context(), u)
	if !decision.Allowed() || projected == nil {
		return projected, nil
	}
	return projected, sveltos.DescribeReport(u, planOpts)
}

func (s *Server) projectSveltosReportList(r *http.Request, items []*unstructured.Unstructured) []*unstructured.Unstructured {
	if len(items) == 0 {
		return items
	}
	budget := requestAccessBudget(r.Context())
	if budget == nil {
		budget = readscope.NewAccessBudget(readscope.MaxAccessChecks)
	}
	return s.newSveltosReportProjector(r, "list", budget).ProjectList(r.Context(), items)
}

// canReadUserSAR runs a fresh SubjectAccessReview on the serving admission's
// client so the SSE memo's TTL does not stack with the shared permission cache's
// TTL. If nothing is serving or the review fails, it returns a non-authoritative denial.
func (s *Server) canReadUserSAR(ctx context.Context, user *auth.User, group, resource, namespace, verb string) (allowed bool, authoritative bool) {
	adm, ok := k8s.ServingAdmission()
	if !ok {
		return false, false
	}
	return canReadUserSARWith(ctx, adm.Connection().Client(), user, group, resource, namespace, verb)
}

func canReadUserSARWith(ctx context.Context, client *kubernetes.Clientset, user *auth.User, group, resource, namespace, verb string) (allowed bool, authoritative bool) {
	if client == nil {
		// Fail-closed: no apiserver to ask, refuse rather than quietly
		// serving from the cache.
		log.Printf("[auth] canReadUserSAR: K8s client unavailable, denying %s on %s/%s for %s", k8s.SanitizeForLog(verb), k8s.SanitizeForLog(group), k8s.SanitizeForLog(resource), k8s.SanitizeForLog(user.Username))
		return false, false
	}
	allowed, err := auth.SubjectCanI(ctx, client, user.Username, user.Groups, namespace, group, resource, verb)
	if err != nil {
		// Fail-closed on SAR error — apiserver said something we don't trust.
		log.Printf("[auth] canReadUserSAR failed for %s on %s/%s in ns=%q: %v", k8s.SanitizeForLog(user.Username), k8s.SanitizeForLog(group), k8s.SanitizeForLog(resource), k8s.SanitizeForLog(namespace), err)
		return false, false
	}
	return allowed, true
}

// filterNamespacesByCanRead returns the subset of `namespaces` where the
// calling user passes a per-namespace SAR for (group, resource, verb).
// Fail-closed: SAR errors drop the namespace.
//
// Used to enforce per-kind RBAC inside a namespace when the cache reads as
// the SA and the SA has broader permissions than individual users (the chart
// can grant the SA cluster-wide secrets — any of rbac.secrets / rbac.helm /
// auth.mode != "none" / cloud.enabled triggers it, for Helm release
// visibility). Results memoize through UserPermissions.canI, so repeated
// reads within the cache TTL don't re-SAR.
//
// nil or empty input is returned unchanged; the caller's namespace-access
// gate (parseNamespacesForUser / readscope.NoNamespaceAccess) is the upstream decision.
func (s *Server) filterNamespacesByCanRead(r *http.Request, group, resource, verb string, namespaces []string) []string {
	out, _ := s.filterNamespacesByCanReadDecision(r, group, resource, verb, namespaces)
	return out
}

func (s *Server) filterNamespacesByCanReadDecision(r *http.Request, group, resource, verb string, namespaces []string) ([]string, bool) {
	if len(namespaces) == 0 {
		return namespaces, true
	}
	allowed, _, unchecked := s.partitionNamespacesByCanRead(r, group, resource, verb, namespaces)
	return allowed, len(unchecked) == 0
}

// partitionNamespacesByCanRead splits namespaces by the caller's SAR for
// (group, resource, verb): allowed, denied, and unchecked (the check itself
// failed). Each part is sorted and non-nil.
func (s *Server) partitionNamespacesByCanRead(r *http.Request, group, resource, verb string, namespaces []string) (allowed, denied, unchecked []string) {
	return readscope.PartitionAccess(namespaces, func(ns string) (bool, bool) {
		return s.canReadDecision(r, group, resource, ns, verb)
	})
}

// deniedClusterScopedTopoKinds returns the set of cluster-scoped topology
// NodeKinds the calling user cannot list. Walks topology.ClusterScopedKinds
// (centralized table — see pkg/topology/cluster_scoped_kinds.go). Reuses
// canRead's per-user canI cache so subsequent topology calls within the
// TTL don't re-SAR.
//
// NodeClass is intentionally excluded here. One synthesized NodeKind contains
// independently authorized provider APIs, including arbitrary custom kinds;
// applyClusterScopedTopologyRBAC filters those by exact node GVR instead.
// Calico policy kinds are also excluded because one NodeKind can represent
// either projectcalico.org or crd.projectcalico.org; the actual topology nodes
// are filtered by their exact API group and resource below.
func (s *Server) deniedClusterScopedTopoKinds(r *http.Request) map[topology.NodeKind]bool {
	deny := make(map[topology.NodeKind]bool)
	disc := k8s.BoundOrCurrent(r.Context()).Discovery()
	for _, ck := range topology.ClusterScopedKinds {
		if ck.Kind == topology.KindNodeClass {
			continue
		}
		if topology.IsCalicoPolicyKind(ck.Kind) {
			continue
		}
		if ck.Group != "" && disc != nil {
			if _, ok := disc.GetResourceWithGroup(ck.Resource, ck.Group); !ok {
				continue
			}
		}
		if !s.canRead(r, ck.Group, ck.Resource, "", "list") {
			deny[ck.Kind] = true
		}
	}
	return deny
}

func (s *Server) authorizedNamespacedTopoTuples(r *http.Request, tuples []topology.SARTuple, group, resource string) map[topology.SARTuple]bool {
	allowed := map[topology.SARTuple]bool{}
	if len(tuples) == 0 {
		return allowed
	}
	if s.canRead(r, group, resource, "", "list") {
		for _, tuple := range tuples {
			allowed[tuple] = true
		}
		return allowed
	}
	namespaces := make([]string, 0, len(tuples))
	for _, tuple := range tuples {
		namespaces = append(namespaces, tuple.Namespace)
	}
	for _, ns := range s.filterNamespacesByCanRead(r, group, resource, "list", namespaces) {
		allowed[topology.SARTuple{Group: group, Resource: resource, Namespace: ns}] = true
	}
	return allowed
}

func (s *Server) applyClusterScopedTopologyRBAC(r *http.Request, topo *topology.Topology) {
	if topo == nil {
		return
	}
	topo.StripSecretsExcept(s.authorizedNamespacedTopoTuples(r, topo.SecretRBACTuples(), "", "secrets"))
	topo.StripKueueWorkloadsExcept(s.authorizedNamespacedTopoTuples(r, topo.KueueWorkloadRBACTuples(), kueueGroup, "workloads"))
	if deny := s.deniedClusterScopedTopoKinds(r); len(deny) > 0 {
		topo.StripNodeKinds(deny)
	}
	allowedCalico := make(map[topology.SARTuple]bool)
	for _, tuple := range topo.CalicoPolicyRBACTuples() {
		if s.canRead(r, tuple.Group, tuple.Resource, tuple.Namespace, "list") {
			allowedCalico[tuple] = true
		}
	}
	topo.StripCalicoPoliciesExcept(allowedCalico)
	allowedNodeClasses := make(map[topology.SARTuple]bool)
	for _, tuple := range topo.NodeClassRBACTuples() {
		if s.canRead(r, tuple.Group, tuple.Resource, "", "list") {
			allowedNodeClasses[tuple] = true
		}
	}
	topo.StripNodeClassesExcept(allowedNodeClasses)

	// Cluster-scoped Crossplane XR/MR nodes carry unbounded provider CRD kinds
	// the fixed denylist can't cover; authorize each by its exact GVR.
	allowedDynamic := make(map[topology.SARTuple]bool)
	for _, tuple := range topo.ClusterScopedDynamicRBACTuples() {
		if s.canRead(r, tuple.Group, tuple.Resource, "", "list") {
			allowedDynamic[tuple] = true
		}
	}
	topo.StripClusterScopedDynamicExcept(allowedDynamic)
}

// parseNamespaces parses the namespace filter from query parameters.
// Supports both "namespaces" (comma-separated, preferred) and "namespace" (single, backward compat).
// A list with no names is an omitted filter.
func parseNamespaces(query url.Values) []string {
	// Prefer "namespaces" (plural, comma-separated)
	if ns := query.Get("namespaces"); ns != "" {
		parts := strings.Split(ns, ",")
		var result []string
		for _, p := range parts {
			if trimmed := strings.TrimSpace(p); trimmed != "" {
				result = append(result, trimmed)
			}
		}
		return dedupeStrings(result)
	}
	// Fall back to "namespace" (singular) for backward compatibility
	if ns := query.Get("namespace"); ns != "" {
		return []string{ns}
	}
	return nil
}

// appendSlice appends elements from a typed slice (returned as any) into a []any.
// This is needed because K8s listers return different concrete slice types (e.g. []*corev1.Pod).
func appendSlice(dst []any, src any) []any {
	v := reflect.ValueOf(src)
	for i := 0; i < v.Len(); i++ {
		dst = append(dst, v.Index(i).Interface())
	}
	return dst
}

func (s *Server) handleTopology(w http.ResponseWriter, r *http.Request) {
	if !s.requireConnected(w) {
		return
	}
	namespaces := s.parseNamespacesForUser(r)
	if readscope.NoNamespaceAccess(namespaces) {
		s.writeJSON(w, map[string]any{"nodes": []any{}, "edges": []any{}})
		return
	}
	// Legacy ?view=traffic bookmarks fall through to the default resources view.
	opts := topology.DefaultBuildOptions()
	opts.Namespaces = namespaces
	if r.URL.Query().Get("policyEffect") == "true" {
		opts.ShowPolicyEffect = true
	}
	if r.URL.Query().Get("includeReplicaSets") == "true" {
		opts.IncludeReplicaSets = true
	}

	conn := k8s.BoundOrCurrent(r.Context())
	builder := topology.NewBuilder(k8s.NewTopologyResourceProvider(conn.ResourceCache())).WithDynamic(k8s.NewTopologyDynamicProvider(conn.DynamicResourceCache(), conn.Discovery()))
	topo, err := builder.Build(opts)
	if err != nil {
		s.writeError(w, http.StatusInternalServerError, err.Error())
		return
	}

	// Strip cluster-scoped resources (Nodes, Karpenter NodePool / NodeClaim,
	// GatewayClass, PV, StorageClass, …) the user can't list. Topology pulls
	// them from the SA-populated cache regardless of namespace scope, so
	// without this strip a namespace-restricted user with cluster-wide pod
	// access would enumerate cluster infrastructure they have no RBAC for.
	s.applyClusterScopedTopologyRBAC(r, topo)

	// Marshal once so we can record the exact wire size in perfstats.
	// (writeJSON streams, which would force a counting-writer wrapper.)
	data, err := json.Marshal(topo)
	if err != nil {
		s.writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	perfstats.RecordTopologyPayload(len(data))
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(data)
}

func (s *Server) handleNamespaces(w http.ResponseWriter, r *http.Request) {
	if !s.requireConnected(w) {
		return
	}
	cache := k8s.BoundOrCurrent(r.Context()).ResourceCache()
	if cache == nil {
		s.writeError(w, http.StatusServiceUnavailable, "Resource cache not available")
		return
	}

	// Authoritative per-user filter from the discovery return value. Reading
	// permCache.Get back after a transient discovery failure conflates
	// "cluster-admin sentinel" with "cache miss" and would silently leak the
	// full namespace list to a restricted user during apiserver flakes.
	allowedNames, discoveryFailed := s.parseNamespacesForUserWithStatus(r)
	if allowedNames != nil && len(allowedNames) == 0 {
		if discoveryFailed {
			s.writeCollectionFailure(w, "namespaces", permissionFailure(false, ""))
			return
		}
		s.writeJSON(w, []map[string]any{})
		return
	}
	var allowedSet map[string]bool
	if allowedNames != nil {
		allowedSet = make(map[string]bool, len(allowedNames))
		for _, ns := range allowedNames {
			allowedSet[ns] = true
		}
	}

	lister := cache.Namespaces()
	if lister == nil {
		// Cluster-wide Namespaces informer isn't available — fall back to
		// GetAccessibleNamespaces (SA-listed). Apply the same per-user
		// filter so restricted users don't see SA-visible names they
		// have no access to.
		accessible, source := k8s.GetAccessibleNamespacesWithSource(r.Context())
		if source == k8s.NamespaceListFailed {
			// The seeds alone would read as the whole list.
			s.writeCollectionFailure(w, "namespaces", readFailuref(readreason.ReadError, "Radar couldn't list namespaces; retry shortly"))
			return
		}
		result := make([]map[string]any, 0, len(accessible))
		for _, name := range accessible {
			if allowedSet != nil && !allowedSet[name] {
				continue
			}
			result = append(result, map[string]any{"name": name, "status": "Active"})
		}
		if len(result) == 0 {
			s.writeError(w, http.StatusForbidden, "insufficient permissions to list namespaces")
			return
		}
		s.writeJSON(w, result)
		return
	}

	namespaces, err := lister.List(labels.Everything())
	if err != nil {
		s.writeError(w, http.StatusInternalServerError, err.Error())
		return
	}

	result := make([]map[string]any, 0, len(namespaces))
	for _, ns := range namespaces {
		if allowedSet != nil && !allowedSet[ns.Name] {
			continue
		}
		result = append(result, map[string]any{
			"name":   ns.Name,
			"status": string(ns.Status.Phase),
		})
	}

	s.writeJSON(w, result)
}

type apiResourceResponse struct {
	k8score.APIResource
	DefinitionName string                              `json:"definitionName,omitempty"`
	Featured       bool                                `json:"featured,omitempty"`
	Observation    *k8score.DynamicResourceObservation `json:"observation,omitempty"`
}

func filterDynamicObservationNamespaces(observation k8score.DynamicResourceObservation, allowed []string) k8score.DynamicResourceObservation {
	if allowed == nil {
		return observation
	}
	switch observation.Scope {
	case k8score.DynamicObservationScopeCluster:
		observation.Scope = k8score.DynamicObservationScopeExplicitNamespaces
		observation.Namespaces = append([]string(nil), allowed...)
	case k8score.DynamicObservationScopeExplicitNamespaces:
		if len(observation.Namespaces) > 0 {
			observation.Namespaces = readscope.SelectNamespaces(allowed, observation.Namespaces)
		}
	}
	if len(allowed) == 0 || (observation.Scope == k8score.DynamicObservationScopeExplicitNamespaces && len(observation.Namespaces) == 0) {
		return k8score.DynamicResourceObservation{
			State:      k8score.DynamicObservationUnwatched,
			ReasonCode: "no_visible_observation",
			Scope:      k8score.DynamicObservationScopeExplicitNamespaces,
		}
	}

	return observation
}

func (s *Server) writeIfDiscoveryPending(w http.ResponseWriter, r *http.Request) bool {
	conn := k8s.BoundOrCurrent(r.Context())
	if !conn.ResourceCache().CustomResourcesPendingWith(conn.DynamicResourceCache()) {
		return false
	}
	s.writeErrorCode(w, http.StatusServiceUnavailable, string(readreason.KindSyncPending), "Kubernetes API discovery is still running")
	return true
}

func (s *Server) handleAPIResources(w http.ResponseWriter, r *http.Request) {
	if !s.requireConnected(w) || s.writeIfDiscoveryPending(w, r) {
		return
	}
	conn := k8s.BoundOrCurrent(r.Context())
	discovery := conn.Discovery()
	if discovery == nil {
		s.writeError(w, http.StatusServiceUnavailable, "Resource discovery not available")
		return
	}

	resources, err := discovery.GetAPIResources()
	if err != nil {
		s.writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	// Every cluster serves built-in kinds, so an empty catalog after a failed
	// refresh means discovery hasn't answered yet, not that nothing exists.
	if len(resources) == 0 && discovery.LastRefreshFailed() {
		discovery.RetryFailedRefresh()
		s.writeErrorCode(w, http.StatusServiceUnavailable, string(readreason.KindSyncPending), "Kubernetes API discovery hasn't answered yet")
		return
	}

	result := make([]apiResourceResponse, 0, len(resources))
	dynamicCache := conn.DynamicResourceCache()
	// IsCRD is a discovery/category heuristic (also true for aggregated APIs).
	// Definition links require an observed CRD, read under the existing list
	// permission. Use only watched inventory: discovery never starts per-kind
	// object reads or a new CRD informer for this optional navigation metadata.
	definitionNames := make(map[string]string)
	canReadDefinitions := dynamicCache != nil && s.canRead(r, crdGVR.Group, crdGVR.Resource, "", "list") && s.canRead(r, crdGVR.Group, crdGVR.Resource, "", "get")
	if canReadDefinitions {
		if definitions, err := dynamicCache.ListWatchedReadOnly(crdGVR); err == nil {
			for _, definition := range definitions {
				group, _, _ := unstructured.NestedString(definition.Object, "spec", "group")
				kind, _, _ := unstructured.NestedString(definition.Object, "spec", "names", "kind")
				plural, _, _ := unstructured.NestedString(definition.Object, "spec", "names", "plural")
				definitionNames[group+"/"+kind+"/"+plural] = definition.GetName()
			}
		}
	}
	var visibleNamespaces []string
	visibleNamespacesResolved := false
	for _, resource := range resources {
		response := apiResourceResponse{
			APIResource:    resource,
			Featured:       isFeaturedKubernetesAPI(resource.Group, resource.Kind),
			DefinitionName: definitionNames[resource.Group+"/"+resource.Kind+"/"+resource.Name],
		}
		isDefinitionsInventory := resource.Group == crdGVR.Group && resource.Name == crdGVR.Resource
		if dynamicCache != nil && ((resource.IsCRD && !isDefinitionsInventory) || (isDefinitionsInventory && canReadDefinitions)) {
			observation := dynamicCache.Observation(schema.GroupVersionResource{
				Group:    resource.Group,
				Version:  resource.Version,
				Resource: resource.Name,
			})
			if resource.Namespaced {
				if !visibleNamespacesResolved {
					visibleNamespaces = s.getUserNamespaces(r, nil)
					visibleNamespacesResolved = true
				}
				observation = filterDynamicObservationNamespaces(observation, visibleNamespaces)
			}
			response.Observation = &observation
		}
		result = append(result, response)
	}
	if !k8s.StillBound(r.Context()) {
		s.writeError(w, http.StatusServiceUnavailable, "Resource discovery changed, please retry shortly")
		return
	}

	s.writeJSON(w, result)
}

func (s *Server) handleListResources(w http.ResponseWriter, r *http.Request) {
	if !s.requireConnectedOrSyncing(w, r) {
		return
	}
	conn := k8s.BoundOrCurrent(r.Context())
	started := readCache(conn)
	kind := normalizeKind(chi.URLParam(r, "kind"))
	group := r.URL.Query().Get("group") // API group for CRD disambiguation
	// include follows /api/search's body-verbosity vocabulary: "summary" =
	// same shape with heavy subtrees stripped per kind profile (see
	// resource_summary.go), "raw" or absent = full objects. Unknown values
	// are rejected with 400 — same posture as /api/search's parseInclude.
	includeSummary, err := parseResourcesInclude(r.URL.Query().Get("include"))
	if err != nil {
		s.writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	// table=1 switches to the printer-column envelope. See resourceTableResponse
	// for why that envelope is written even when there are no columns to report.
	tableMode, err := parseTableMode(r.URL.Query().Get("table"))
	if err != nil {
		s.writeError(w, http.StatusBadRequest, err.Error())
		return
	}

	// parseNamespacesForUser primes the per-user perm cache (triggers
	// DiscoverNamespaces if needed). canRead below relies on it.
	namespaces, accessCheckFailed := s.parseNamespacesForUserWithStatus(r)

	clusterScoped, _, _ := conn.Discovery().ClassifyKindScope(kind, group)
	authz, failure := s.preflightResourceList(r, kind, group, namespaces)
	target := s.resourceListTarget(r, started, authz.gaps, clusterScoped)
	if readCache(conn) != started {
		s.writeCollectionFailure(w, kind, errReadHandlesChanged)
		return
	}
	if failure != nil {
		s.writeReadFailure(w, kind, noAccessFailure(failure, target, accessCheckFailed), &target)
		return
	}
	namespaces = authz.namespaces
	// A named namespace Radar knows doesn't exist is a gap and is never read:
	// an empty read there would say it holds nothing.
	if target.explicit && namespaces != nil {
		namespaces = slices.DeleteFunc(slices.Clone(namespaces), func(ns string) bool { return !slices.Contains(target.namespaces, ns) })
		if len(namespaces) == 0 {
			s.writeReadFailure(w, kind, noAccessFailure(readFailuref(readreason.UserNoNamespaceAccess, "no namespace to read"), target, false), &target)
			return
		}
	}

	cache, ok := s.gateResourceRead(w, conn, kind, group)
	if !ok {
		return
	}
	if cache != started {
		s.writeReadFailure(w, kind, errReadHandlesChanged, &target)
		return
	}

	limit, err := parseResourceListLimit(r, includeSummary)
	if err != nil {
		s.writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	key := informerKeyForKind(kind)
	if key == "" || (group != "" && !k8s.TypedKindOwnsGroup(kind, group)) {
		list, readErr := readDynamicResourceList(r, cache, kind, group, namespaces, target.explicit, limit)
		if readErr != nil {
			s.writeReadFailure(w, kind, readErr, &target)
			return
		}
		if list.narrowed {
			target = target.narrowedByCollection(list.collected, list.uncovered)
		}
		var rows []*unstructured.Unstructured
		if authz.reportAccess != nil {
			proj := s.newSveltosReportProjector(r, "list", authz.reportBudget)
			proj.SeedAccess(*authz.reportAccess)
			rows = proj.ProjectList(r.Context(), list.rows)
		} else {
			rows = s.projectSveltosReportList(r, list.rows)
		}
		coverage := target.coverage(list.read, list.gaps)
		if !s.checkResourceListSize(w, len(rows), limit, target, list.gaps) {
			return
		}
		var result any = rows
		if includeSummary {
			result = applySummaryStrip(result)
		}
		s.writeResourceList(w, r, cache, tableMode, kind, group, result, coverage)
		return
	}
	if liveSecretRead(r, kind, group) {
		s.writeLiveSecretList(w, r, conn, cache, includeSummary, target, namespaces, limit)
		return
	}
	plan, err := typedReadCoverage(cache, key, namespaces, clusterScoped, target.explicit)
	// Under rbac.secretAccess: manual an admin chose where Radar collects
	// Secrets, so the rest is a gap the answer names, not a narrowing.
	if gap, ok := manualSecretCollectionGap(cache, key, namespaces, plan); ok && err == nil {
		plan.gaps = append(plan.gaps, gap)
	} else if len(plan.collected) > 0 {
		target = target.narrowedByCollection(plan.collected, plan.uncovered)
	}
	if err != nil {
		s.writeReadFailure(w, kind, err, &target)
		return
	}
	coverage := target.coverage(plan.read, plan.gaps)
	namespaces = plan.read
	// A kind still loading elsewhere is listed from the stores of the
	// namespaces whose own informers have synced; its lister is withheld
	// until it has loaded everywhere.
	var partialRows []any
	if plan.wholeKindReady {
		if !s.checkResourceListSize(w, typedListCount(cache, key, namespaces), limit, target, plan.gaps) {
			return
		}
	} else {
		objs, ok := cache.ReadableObjects(key, namespaces)
		if !ok {
			s.writeReadFailure(w, kind, readFailuref(readreason.KindSyncPending, "%s are still loading, please retry shortly", key), &target)
			return
		}
		if !s.checkResourceListSize(w, len(objs), limit, target, plan.gaps) {
			return
		}
		partialRows = make([]any, 0, len(objs))
		for _, obj := range objs {
			if secret, ok := obj.(*corev1.Secret); ok {
				obj = withoutSecretValues(secret)
			}
			partialRows = append(partialRows, obj)
		}
	}
	var result any

	// listPerNs is a helper that merges results across multiple namespaces.
	// listAll returns all items; listNs returns items for a single namespace.
	listPerNs := func(listAll func() (any, error), listNs func(string) (any, error)) (any, error) {
		if namespaces == nil {
			return listAll()
		}
		if len(namespaces) == 1 {
			return listNs(namespaces[0])
		}
		var merged []any
		for _, ns := range namespaces {
			items, err := listNs(ns)
			if err != nil {
				return nil, err
			}
			merged = appendSlice(merged, items)
		}
		return merged, nil
	}

	// forbiddenMsg returns a 403 error for RBAC-restricted resource types
	forbiddenMsg := func(resourceKind string) {
		s.writeError(w, http.StatusForbidden, fmt.Sprintf("insufficient permissions to list %s", resourceKind))
	}

	// notReadyOrForbidden returns 503 when a deferred resource is still syncing,
	// or 403 when RBAC denied access. Callers use this for deferred resource types
	// (configmaps, secrets, events, etc.) where a nil lister can mean either case.
	notReadyOrForbidden := func(resourceKind string) {
		if cache.IsDeferredPending(resourceKind) {
			s.writeError(w, http.StatusServiceUnavailable, fmt.Sprintf("%s are still loading, please retry shortly", resourceKind))
			return
		}
		forbiddenMsg(resourceKind)
	}

	// Try typed cache for known resource types first. Canonicalize aliases
	// ("pod", "pvc", "hpa") to their informer key first: gateResourceRead
	// admits the whole typed vocabulary mid-sync, and an alias falling
	// through to the dynamic path would hit a cache that does not exist yet.
	// The get handler's switch already accepts these aliases directly.
	if key := informerKeyForKind(kind); key != "" {
		kind = key
	}
	typedKind := kind
	if partialRows != nil {
		typedKind = ""
	}
	switch typedKind {
	case "":
		result = partialRows
	case "pods":
		if cache.Pods() == nil {
			forbiddenMsg("pods")
			return
		}
		result, err = listPerNs(
			func() (any, error) { return cache.Pods().List(labels.Everything()) },
			func(ns string) (any, error) { return cache.Pods().Pods(ns).List(labels.Everything()) },
		)
	case "services":
		if cache.Services() == nil {
			forbiddenMsg("services")
			return
		}
		result, err = listPerNs(
			func() (any, error) { return cache.Services().List(labels.Everything()) },
			func(ns string) (any, error) { return cache.Services().Services(ns).List(labels.Everything()) },
		)
	case "deployments":
		if cache.Deployments() == nil {
			forbiddenMsg("deployments")
			return
		}
		result, err = listPerNs(
			func() (any, error) { return cache.Deployments().List(labels.Everything()) },
			func(ns string) (any, error) { return cache.Deployments().Deployments(ns).List(labels.Everything()) },
		)
	case "daemonsets":
		if cache.DaemonSets() == nil {
			forbiddenMsg("daemonsets")
			return
		}
		result, err = listPerNs(
			func() (any, error) { return cache.DaemonSets().List(labels.Everything()) },
			func(ns string) (any, error) { return cache.DaemonSets().DaemonSets(ns).List(labels.Everything()) },
		)
	case "statefulsets":
		if cache.StatefulSets() == nil {
			forbiddenMsg("statefulsets")
			return
		}
		result, err = listPerNs(
			func() (any, error) { return cache.StatefulSets().List(labels.Everything()) },
			func(ns string) (any, error) { return cache.StatefulSets().StatefulSets(ns).List(labels.Everything()) },
		)
	case "replicasets":
		if cache.ReplicaSets() == nil {
			// ReplicaSets lister uses isEnabled (not isReady) — available before deferred sync completes.
			// Nil here means RBAC denied, not deferred-pending.
			forbiddenMsg("replicasets")
			return
		}
		result, err = listPerNs(
			func() (any, error) { return cache.ReplicaSets().List(labels.Everything()) },
			func(ns string) (any, error) { return cache.ReplicaSets().ReplicaSets(ns).List(labels.Everything()) },
		)
	case "ingresses":
		if cache.Ingresses() == nil {
			forbiddenMsg("ingresses")
			return
		}
		result, err = listPerNs(
			func() (any, error) { return cache.Ingresses().List(labels.Everything()) },
			func(ns string) (any, error) { return cache.Ingresses().Ingresses(ns).List(labels.Everything()) },
		)
	case "configmaps":
		if cache.ConfigMaps() == nil {
			notReadyOrForbidden("configmaps")
			return
		}
		result, err = listPerNs(
			func() (any, error) { return cache.ConfigMaps().List(labels.Everything()) },
			func(ns string) (any, error) { return cache.ConfigMaps().ConfigMaps(ns).List(labels.Everything()) },
		)
	case "secrets":
		lister := cache.Secrets()
		if lister == nil {
			notReadyOrForbidden("secrets")
			return
		}
		result, err = listPerNs(
			func() (any, error) {
				items, err := lister.List(labels.Everything())
				return secretListItems(items), err
			},
			func(ns string) (any, error) {
				items, err := lister.Secrets(ns).List(labels.Everything())
				return secretListItems(items), err
			},
		)
	case "events":
		if cache.Events() == nil {
			notReadyOrForbidden("events")
			return
		}
		result, err = listPerNs(
			func() (any, error) { return cache.Events().List(labels.Everything()) },
			func(ns string) (any, error) { return cache.Events().Events(ns).List(labels.Everything()) },
		)
	case "persistentvolumeclaims", "pvcs":
		if cache.PersistentVolumeClaims() == nil {
			notReadyOrForbidden("persistentvolumeclaims")
			return
		}
		result, err = listPerNs(
			func() (any, error) { return cache.PersistentVolumeClaims().List(labels.Everything()) },
			func(ns string) (any, error) {
				return cache.PersistentVolumeClaims().PersistentVolumeClaims(ns).List(labels.Everything())
			},
		)
	case "roles":
		if cache.Roles() == nil {
			forbiddenMsg("roles")
			return
		}
		result, err = listPerNs(
			func() (any, error) { return cache.Roles().List(labels.Everything()) },
			func(ns string) (any, error) { return cache.Roles().Roles(ns).List(labels.Everything()) },
		)
	case "clusterroles":
		if cache.ClusterRoles() == nil {
			forbiddenMsg("clusterroles")
			return
		}
		result, err = cache.ClusterRoles().List(labels.Everything())
	case "rolebindings":
		if cache.RoleBindings() == nil {
			forbiddenMsg("rolebindings")
			return
		}
		result, err = listPerNs(
			func() (any, error) { return cache.RoleBindings().List(labels.Everything()) },
			func(ns string) (any, error) { return cache.RoleBindings().RoleBindings(ns).List(labels.Everything()) },
		)
	case "clusterrolebindings":
		if cache.ClusterRoleBindings() == nil {
			forbiddenMsg("clusterrolebindings")
			return
		}
		result, err = cache.ClusterRoleBindings().List(labels.Everything())
	case "jobs":
		if cache.Jobs() == nil {
			forbiddenMsg("jobs")
			return
		}
		result, err = listPerNs(
			func() (any, error) { return cache.Jobs().List(labels.Everything()) },
			func(ns string) (any, error) { return cache.Jobs().Jobs(ns).List(labels.Everything()) },
		)
	case "cronjobs":
		if cache.CronJobs() == nil {
			forbiddenMsg("cronjobs")
			return
		}
		result, err = listPerNs(
			func() (any, error) { return cache.CronJobs().List(labels.Everything()) },
			func(ns string) (any, error) { return cache.CronJobs().CronJobs(ns).List(labels.Everything()) },
		)
	case "hpas", "horizontalpodautoscalers":
		if cache.HorizontalPodAutoscalers() == nil {
			// HPA lister uses isEnabled (not isReady) — available before deferred sync completes.
			forbiddenMsg("horizontalpodautoscalers")
			return
		}
		result, err = listPerNs(
			func() (any, error) { return cache.HorizontalPodAutoscalers().List(labels.Everything()) },
			func(ns string) (any, error) {
				return cache.HorizontalPodAutoscalers().HorizontalPodAutoscalers(ns).List(labels.Everything())
			},
		)
	case "nodes":
		if cache.Nodes() == nil {
			forbiddenMsg("nodes")
			return
		}
		result, err = cache.Nodes().List(labels.Everything())
	case "namespaces":
		if cache.Namespaces() == nil {
			forbiddenMsg("namespaces")
			return
		}
		// SAR gate above already filtered: cluster-admin / no-auth fell
		// through with namespaces=nil; restricted users early-returned [].
		result, err = cache.Namespaces().List(labels.Everything())
	case "persistentvolumes", "pvs":
		if cache.PersistentVolumes() == nil {
			notReadyOrForbidden("persistentvolumes")
			return
		}
		result, err = cache.PersistentVolumes().List(labels.Everything())
	case "storageclasses", "sc":
		if cache.StorageClasses() == nil {
			notReadyOrForbidden("storageclasses")
			return
		}
		result, err = cache.StorageClasses().List(labels.Everything())
	case "poddisruptionbudgets", "pdbs":
		if cache.PodDisruptionBudgets() == nil {
			notReadyOrForbidden("poddisruptionbudgets")
			return
		}
		result, err = listPerNs(
			func() (any, error) { return cache.PodDisruptionBudgets().List(labels.Everything()) },
			func(ns string) (any, error) {
				return cache.PodDisruptionBudgets().PodDisruptionBudgets(ns).List(labels.Everything())
			},
		)
	case "serviceaccounts":
		// ServiceAccounts are in the deferred informer batch, but the typed
		// lister object is available before sync (isEnabled is true). Calling
		// .List() pre-sync would return empty, which the frontend renders as
		// "No ServiceAccount found" — misleading when 46 actually exist.
		// notReadyOrForbidden distinguishes "still syncing" (503) from
		// "RBAC denied" (403).
		if cache.ServiceAccounts() == nil {
			notReadyOrForbidden("serviceaccounts")
			return
		}
		result, err = listPerNs(
			func() (any, error) { return cache.ServiceAccounts().List(labels.Everything()) },
			func(ns string) (any, error) {
				return cache.ServiceAccounts().ServiceAccounts(ns).List(labels.Everything())
			},
		)
	case "ingressclasses":
		if cache.IngressClasses() == nil {
			forbiddenMsg("ingressclasses")
			return
		}
		result, err = cache.IngressClasses().List(labels.Everything())
	case "limitranges":
		if cache.IsDeferredPending("limitranges") || cache.LimitRanges() == nil {
			notReadyOrForbidden("limitranges")
			return
		}
		result, err = listPerNs(
			func() (any, error) { return cache.LimitRanges().List(labels.Everything()) },
			func(ns string) (any, error) {
				return cache.LimitRanges().LimitRanges(ns).List(labels.Everything())
			},
		)
	case "resourcequotas":
		if cache.ResourceQuotas() == nil {
			notReadyOrForbidden("resourcequotas")
			return
		}
		result, err = listPerNs(
			func() (any, error) { return cache.ResourceQuotas().List(labels.Everything()) },
			func(ns string) (any, error) {
				return cache.ResourceQuotas().ResourceQuotas(ns).List(labels.Everything())
			},
		)
	case "networkpolicies", "netpol":
		if cache.NetworkPolicies() == nil {
			notReadyOrForbidden("networkpolicies")
			return
		}
		result, err = listPerNs(
			func() (any, error) { return cache.NetworkPolicies().List(labels.Everything()) },
			func(ns string) (any, error) {
				return cache.NetworkPolicies().NetworkPolicies(ns).List(labels.Everything())
			},
		)
	default:
		s.writeError(w, http.StatusBadRequest, "Unknown typed resource kind")
		return
	}

	if err != nil {
		s.writeError(w, http.StatusInternalServerError, err.Error())
		return
	}

	if !s.checkResourceListSize(w, listSize(result), limit, target, plan.gaps) {
		return
	}
	if includeSummary {
		result = summarizeTypedList(kind, result)
		result = applySummaryStrip(result)
	}
	if readCache(conn) != cache {
		s.writeReadFailure(w, kind, errReadHandlesChanged, &target)
		return
	}
	s.writeResourceList(w, r, cache, tableMode, kind, group, result, coverage)
}

// normalizeKind converts K8s kind names to lowercase for case-insensitive matching
// E.g., "Job" -> "job", "Deployment" -> "deployment"
func normalizeKind(kind string) string {
	return strings.ToLower(kind)
}

// informerKeyForKind maps a normalized URL kind segment — including the
// aliases the list/get handlers accept — to its typed informer key. Returns
// "" for kinds outside the typed informer set (CRDs, dynamic fallthrough).
func informerKeyForKind(kind string) string {
	kind = normalizeKind(kind)
	switch kind {
	case "pods", "pod":
		return "pods"
	case "services", "service":
		return "services"
	case "deployments", "deployment":
		return "deployments"
	case "daemonsets", "daemonset":
		return "daemonsets"
	case "statefulsets", "statefulset":
		return "statefulsets"
	case "replicasets", "replicaset":
		return "replicasets"
	case "ingresses", "ingress":
		return "ingresses"
	case "ingressclasses", "ingressclass":
		return "ingressclasses"
	case "configmaps", "configmap":
		return "configmaps"
	case "secrets", "secret":
		return "secrets"
	case "events", "event":
		return "events"
	case "persistentvolumeclaims", "persistentvolumeclaim", "pvcs", "pvc":
		return "persistentvolumeclaims"
	case "persistentvolumes", "persistentvolume", "pvs", "pv":
		return "persistentvolumes"
	case "storageclasses", "storageclass", "sc":
		return "storageclasses"
	case "poddisruptionbudgets", "poddisruptionbudget", "pdbs", "pdb":
		return "poddisruptionbudgets"
	case "serviceaccounts", "serviceaccount":
		return "serviceaccounts"
	case "jobs", "job":
		return "jobs"
	case "cronjobs", "cronjob":
		return "cronjobs"
	case "hpas", "hpa", "horizontalpodautoscalers", "horizontalpodautoscaler":
		return "horizontalpodautoscalers"
	case "nodes", "node":
		return "nodes"
	case "namespaces", "namespace":
		return "namespaces"
	case "limitranges", "limitrange":
		return "limitranges"
	case "resourcequotas", "resourcequota":
		return "resourcequotas"
	case "networkpolicies", "networkpolicy", "netpol":
		return "networkpolicies"
	case "roles", "role":
		return "roles"
	case "clusterroles", "clusterrole":
		return "clusterroles"
	case "rolebindings", "rolebinding":
		return "rolebindings"
	case "clusterrolebindings", "clusterrolebinding":
		return "clusterrolebindings"
	}
	return ""
}

// gateResourceRead picks which cache serves a typed resource read. Post-connect
// that is the promoted singleton; during initial sync it is the mid-sync
// handle, so kinds become readable one by one instead of waiting behind the
// global connected gate. It does not refuse a kind still loading: callers
// assess the read with typedReadCoverage, which serves the namespaces whose
// informers have synced and reports the rest as gaps, so a partial store never
// serves as an empty or truncated list.
//
// Returns (cache, true) when the read may proceed; otherwise writes the
// response and returns (nil, false). Kinds outside the typed informer set —
// and typed kinds with no informer on this cluster (RBAC-disabled) — fall
// through with ok=true so the handlers' existing dynamic/forbidden semantics
// apply unchanged; the dynamic path keeps the connected gate (the dynamic
// cache exists only after full initialization).
func (s *Server) gateResourceRead(w http.ResponseWriter, conn *k8s.Connection, kind, group string) (*k8s.ResourceCache, bool) {
	key := informerKeyForKind(kind)
	if key == "" || (group != "" && !k8s.TypedKindOwnsGroup(kind, group)) {
		if !s.requireConnected(w) {
			return nil, false
		}
		cache := conn.ResourceCache()
		if cache == nil {
			s.writeError(w, http.StatusServiceUnavailable, "Resource cache not available")
			return nil, false
		}
		return cache, true
	}
	cache, readiness := conn.ReadableCacheForKind(key)
	if cache == nil {
		s.writeNotConnected(w)
		return nil, false
	}
	switch readiness {
	case k8s.KindUnavailable:
		// No informer for a typed-vocabulary kind (RBAC-disabled). The
		// existing forbidden semantics need the fully-initialized stack —
		// mid-sync there is no dynamic cache to fall through to, so answer
		// "still loading" rather than 500 off a half-built path.
		if conn.ResourceCache() == nil {
			s.writeErrorCode(w, http.StatusServiceUnavailable, string(readreason.KindSyncPending),
				fmt.Sprintf("%s are still loading, please retry shortly", key))
			return nil, false
		}
		return cache, true
	default: // ready, or loading in some namespaces: typedReadCoverage decides
		return cache, true
	}
}

// requireConnectedOrSyncing is the progressive-read variant of
// requireConnected: during initial sync the mid-sync cache handle stands in
// for connectedness, and per-kind readiness (gateResourceRead) does the real
// gating. Fully disconnected states keep the exact 503 they had before.
func (s *Server) requireConnectedOrSyncing(w http.ResponseWriter, r *http.Request) bool {
	if k8s.IsConnected() {
		return true
	}
	// Cache handles stand in for connectedness only during startup: the
	// mid-sync handle while Phase 1 runs, and the promoted singleton in the
	// window where later subsystems (discovery, helm, traffic) are still
	// initializing. A disconnected cluster keeps its 503 even though a stale
	// handle may still exist.
	if k8s.GetConnectionStatus().State == k8s.StateConnecting {
		if promoted, syncing := k8s.BoundOrCurrent(r.Context()).SnapshotCaches(); promoted != nil || syncing != nil {
			return true
		}
	}
	s.writeNotConnected(w)
	return false
}

func hpaDiagnosisFor(ctx context.Context, cache *k8s.ResourceCache, resource any) *hpadiag.Diagnosis {
	hpa, ok := resource.(*autoscalingv2.HorizontalPodAutoscaler)
	if !ok {
		return nil
	}
	spec, source := hpaPodSpec(ctx, cache, hpa)
	return hpadiag.AnalyzeWithPodSpec(hpa, spec, source)
}

// hpaPodSpec is the pod spec an HPA's metrics are compared with: the scale
// target's newest live pod, as the controller reads requests from pods, or the
// target's template when there is none. Both are read from the cache in the
// HPA's own namespace, which the caller was admitted to. Nil for other target
// kinds, while that pod is being resized, or when the target or its pods can't
// be read.
func hpaPodSpec(ctx context.Context, cache *k8s.ResourceCache, hpa *autoscalingv2.HorizontalPodAutoscaler) (*corev1.PodSpec, hpadiag.SpecSource) {
	target, ok := configrefs.HPAScaleTarget(hpa)
	if !ok || target.Ref.Group != "apps" || !slices.Contains([]string{"Deployment", "StatefulSet", "ReplicaSet"}, target.Ref.Kind) {
		return nil, ""
	}
	kind, name := target.Ref.Kind, target.Ref.Name
	var newest *corev1.Pod
	pods, err := k8s.WorkloadPods(ctx, cache, kind, hpa.Namespace, name)
	if err != nil {
		return nil, ""
	}
	for _, p := range pods {
		live := p.DeletionTimestamp == nil && p.Status.Phase != corev1.PodSucceeded && p.Status.Phase != corev1.PodFailed
		if live && (newest == nil || p.CreationTimestamp.After(newest.CreationTimestamp.Time)) {
			newest = p
		}
	}
	if newest != nil {
		if k8s.PodHasResizeSignal(newest) {
			// The spec already has the new limit; the container may still run with the old one.
			return nil, ""
		}
		return &newest.Spec, hpadiag.SpecFromPod
	}
	if kind == "ReplicaSet" {
		// The cache strips resources from the template of one scaled to zero.
		return nil, ""
	}
	return k8s.WorkloadTemplateSpec(cache, kind, hpa.Namespace, name), hpadiag.SpecFromTemplate
}

func (s *Server) handleGetResource(w http.ResponseWriter, r *http.Request) {
	if !s.requireConnectedOrSyncing(w, r) {
		return
	}
	conn := k8s.BoundOrCurrent(r.Context())
	started := readCache(conn)
	kind := normalizeKind(chi.URLParam(r, "kind"))
	namespace := chi.URLParam(r, "namespace")
	name := chi.URLParam(r, "name")
	group := r.URL.Query().Get("group") // API group for CRD disambiguation

	// Handle cluster-scoped resources: "_" is used as placeholder for empty namespace
	if namespace == "_" {
		namespace = ""
	}

	// Cluster-scoped GETs (Node, ClusterRole, cluster-scoped CRDs, …) are
	// gated per-kind via SAR. Run BEFORE the namespace access check so
	// users with explicit cluster-scoped RBAC but no namespace access can
	// still get the resource. ClassifyKindScope catches both static cluster-
	// only kinds and dynamic cluster-scoped CRDs (via discovery).
	//
	// "namespaces" is cluster-scoped at the K8s API but exposed as a per-user
	// filtered list — gate the GET via the user's namespace access for the
	// requested name, not via cluster-scoped SAR.
	objectOnly := false
	if failure := s.preflightResourceGetFrom(r, started, kind, namespace, name, group); failure != nil {
		// The Velero lists can be visible without general namespace access.
		// An exact get grants the object on the row, but no related evidence.
		if failure.code == readreason.UserNamespaceNotVisible && group == veleroGroup &&
			slices.Contains([]string{"backups", "restores", "schedules", "backupstoragelocations"}, kind) && outsideNamespacePin(conn, namespace) == nil {
			allowed, checked := s.canReadDecision(r, group, kind, namespace, "get")
			objectOnly = allowed && checked
			if !checked {
				failure = permissionFailure(false, "")
			}
		}
		if !objectOnly {
			s.writeReadFailure(w, kind, failure, nil)
			return
		}
	}
	if failure := outsideNamespacePin(conn, namespace); failure != nil {
		if readCache(conn) != started {
			failure = readFailuref(readreason.ConnectionChanged, "%s", errReadHandlesChanged)
		}
		s.writeReadFailure(w, kind, failure, nil)
		return
	}

	cache, ok := s.gateResourceRead(w, conn, kind, group)
	if !ok {
		return
	}
	if cache != started {
		s.writeCollectionFailure(w, kind, errReadHandlesChanged)
		return
	}
	if r.Method == http.MethodHead {
		// Distinguish an authorized resource lookup from an upstream 404.
		w.Header().Set("X-Radar-Resource-Read", "true")
	}

	if liveSecretRead(r, kind, group) {
		s.writeLiveSecret(w, r, conn, cache, namespace, name)
		return
	}

	// A found object proves existence before its store can prove a miss.
	var readable any
	if key := informerKeyForKind(kind); key != "" && (group == "" || k8s.TypedKindOwnsGroup(kind, group)) {
		clusterScoped, _, _ := conn.Discovery().ClassifyKindScope(kind, group)
		target := []string{namespace}
		if clusterScoped {
			target = nil
		}
		if obj, found := cache.CachedObject(key, namespace, name); found {
			var ok bool
			if readable, ok = s.servedCachedObject(w, r, obj); !ok {
				return
			}
		} else {
			plan, err := typedReadCoverage(cache, key, target, clusterScoped, true)
			if err != nil {
				s.writeCollectionFailure(w, kind, err)
				return
			}
			if !plan.wholeKindReady {
				obj, found, ok := cache.ReadableObject(key, namespace, name)
				if !ok {
					s.writeCollectionFailure(w, kind, readFailuref(readreason.KindSyncPending, "%s are still loading, please retry shortly", key))
					return
				}
				if !found {
					s.writeErrorCode(w, http.StatusNotFound, string(readreason.ObjectNotFound), fmt.Sprintf("%s %q not found", key, name))
					return
				}
				if readable, ok = s.servedCachedObject(w, r, obj); !ok {
					return
				}
			}
		}
	}
	var resource any
	var err error

	// forbiddenGet returns a 403 error for RBAC-restricted resource types
	forbiddenGet := func(resourceKind string) {
		s.writeError(w, http.StatusForbidden, fmt.Sprintf("insufficient permissions to access %s", resourceKind))
	}

	// notReadyOrForbiddenGet is the single-resource counterpart of notReadyOrForbidden (see handleListResources).
	notReadyOrForbiddenGet := func(resourceKind string) {
		if cache.IsDeferredPending(resourceKind) {
			s.writeError(w, http.StatusServiceUnavailable, fmt.Sprintf("%s are still loading, please retry shortly", resourceKind))
			return
		}
		forbiddenGet(resourceKind)
	}

	// A non-empty group routes to the dynamic/CRD cache so CRDs whose plural
	// collides with a core kind (e.g. KNative serving.knative.dev/services vs
	// core "services") reach the right resource. But the frontend also threads the
	// real apiGroup for BUILT-IN workloads (e.g. apps/Deployment), and those
	// live in the typed cache, not the dynamic one — so a built-in addressed by
	// its own group must still take the typed path below. Without this guard,
	// deployments?group=apps fell through to the dynamic cache and 400'd with
	// "unknown resource kind: deployments (group: apps)". Cluster-scoped gating
	// is already done at the top of this handler via conn.Discovery().ClassifyKindScope.
	if group != "" && !k8s.TypedKindOwnsGroup(kind, group) {
		var dynObj *unstructured.Unstructured
		dynObj, err = readDynamicResourceGet(r.Context(), cache, kind, group, namespace, name)
		if err != nil {
			if errors.Is(err, k8s.ErrUnknownDynamicKind) {
				s.writeErrorCode(w, http.StatusBadRequest, string(readreason.KindUnknown), err.Error())
				return
			}
			if apierrors.IsNotFound(err) || errors.Is(err, k8score.ErrResourceNotFound) {
				s.writeErrorCode(w, http.StatusNotFound, string(readreason.ObjectNotFound), err.Error())
				return
			}
			log.Printf("[resources] Failed to get %s %s/%s (group=%s): %v", kind, namespace, name, group, err)
			s.writeCollectionFailure(w, kind, err)
			return
		}
		dynObj = k8s.WithTypeMeta(dynObj)
		var reportFacts *sveltos.ReportDrawerFacts
		var projected *unstructured.Unstructured
		projected, reportFacts = s.projectSveltosReportWithFacts(r, dynObj, "get")
		if projected == nil {
			s.writeReadFailure(w, kind, readFailuref(readreason.UserPermissionCheckFailed, "permission check failed for %s", kind), nil)
			return
		}
		resource = projected

		// Pass the already-fetched resource so ManagedBy synthesis
		// disambiguates by group (avoids kind/plural collisions like Knative
		// Service vs core Service).
		read := topology.ResourceWithRelationships{Resource: resource}
		if !objectOnly {
			read.Relationships = s.relationshipsFor(r, resource)
			read.RelatedFindings = issues.CachedStrimziEvidence(k8s.BoundOrCurrent(r.Context()), resource, s.issueRelatedResourceAccess(r), func(c *ownership.Catalog) ownership.Access { return s.ownershipAccess(r, c) })
			read.HPADiagnosis = hpaDiagnosisFor(r.Context(), cache, resource)
		}
		if readCache(conn) != cache {
			s.writeCollectionFailure(w, kind, errReadHandlesChanged)
			return
		}

		resp := s.resourceReadResponseFor(r, read)
		if reportFacts != nil {
			if resp.Sveltos == nil {
				resp.Sveltos = &sveltos.ResourceFacts{}
			}
			resp.Sveltos.Report = reportFacts
		}
		s.writeJSON(w, resp)
		return
	}

	// Try typed cache for known resource types first
	var reportFacts *sveltos.ReportDrawerFacts
	typedKind := kind
	if readable != nil {
		typedKind = ""
	}
	switch typedKind {
	case "":
		resource = readable
	case "pods", "pod":
		if cache.Pods() == nil {
			forbiddenGet("pods")
			return
		}
		resource, err = cache.Pods().Pods(namespace).Get(name)
	case "services", "service":
		if cache.Services() == nil {
			forbiddenGet("services")
			return
		}
		resource, err = cache.Services().Services(namespace).Get(name)
	case "deployments", "deployment":
		if cache.Deployments() == nil {
			forbiddenGet("deployments")
			return
		}
		resource, err = cache.Deployments().Deployments(namespace).Get(name)
	case "daemonsets", "daemonset":
		if cache.DaemonSets() == nil {
			forbiddenGet("daemonsets")
			return
		}
		resource, err = cache.DaemonSets().DaemonSets(namespace).Get(name)
	case "statefulsets", "statefulset":
		if cache.StatefulSets() == nil {
			forbiddenGet("statefulsets")
			return
		}
		resource, err = cache.StatefulSets().StatefulSets(namespace).Get(name)
	case "replicasets", "replicaset":
		if cache.ReplicaSets() == nil {
			forbiddenGet("replicasets")
			return
		}
		var cached *appsv1.ReplicaSet
		cached, err = cache.ReplicaSets().ReplicaSets(namespace).Get(name)
		if err == nil {
			served, ok := s.servedHistoricalReplicaSet(w, r, cached)
			if !ok {
				return
			}
			resource = served
		}
	case "ingresses", "ingress":
		if cache.Ingresses() == nil {
			forbiddenGet("ingresses")
			return
		}
		resource, err = cache.Ingresses().Ingresses(namespace).Get(name)
	case "configmaps", "configmap":
		if cache.ConfigMaps() == nil {
			notReadyOrForbiddenGet("configmaps")
			return
		}
		resource, err = cache.ConfigMaps().ConfigMaps(namespace).Get(name)
	case "secrets", "secret":
		lister := cache.Secrets()
		if lister == nil {
			notReadyOrForbiddenGet("secrets")
			return
		}
		var cached *corev1.Secret
		cached, err = lister.Secrets(namespace).Get(name)
		if err == nil {
			served, ok := s.servedSecret(w, r, cached)
			if !ok {
				return
			}
			resource = served
		}
	case "events", "event":
		if cache.Events() == nil {
			notReadyOrForbiddenGet("events")
			return
		}
		resource, err = cache.Events().Events(namespace).Get(name)
	case "persistentvolumeclaims", "persistentvolumeclaim", "pvcs", "pvc":
		if cache.PersistentVolumeClaims() == nil {
			notReadyOrForbiddenGet("persistentvolumeclaims")
			return
		}
		resource, err = cache.PersistentVolumeClaims().PersistentVolumeClaims(namespace).Get(name)
	case "hpas", "hpa", "horizontalpodautoscaler", "horizontalpodautoscalers":
		if cache.HorizontalPodAutoscalers() == nil {
			forbiddenGet("horizontalpodautoscalers")
			return
		}
		resource, err = cache.HorizontalPodAutoscalers().HorizontalPodAutoscalers(namespace).Get(name)
	case "jobs", "job":
		if cache.Jobs() == nil {
			forbiddenGet("jobs")
			return
		}
		resource, err = cache.Jobs().Jobs(namespace).Get(name)
	case "cronjobs", "cronjob":
		if cache.CronJobs() == nil {
			forbiddenGet("cronjobs")
			return
		}
		resource, err = cache.CronJobs().CronJobs(namespace).Get(name)
	case "nodes", "node":
		if cache.Nodes() == nil {
			forbiddenGet("nodes")
			return
		}
		resource, err = cache.Nodes().Get(name)
	case "namespaces", "namespace":
		if cache.Namespaces() == nil {
			forbiddenGet("namespaces")
			return
		}
		resource, err = cache.Namespaces().Get(name)
	case "persistentvolumes", "persistentvolume", "pvs", "pv":
		if cache.PersistentVolumes() == nil {
			notReadyOrForbiddenGet("persistentvolumes")
			return
		}
		resource, err = cache.PersistentVolumes().Get(name)
	case "storageclasses", "storageclass", "sc":
		if cache.StorageClasses() == nil {
			notReadyOrForbiddenGet("storageclasses")
			return
		}
		resource, err = cache.StorageClasses().Get(name)
	case "poddisruptionbudgets", "poddisruptionbudget", "pdbs", "pdb":
		if cache.PodDisruptionBudgets() == nil {
			notReadyOrForbiddenGet("poddisruptionbudgets")
			return
		}
		resource, err = cache.PodDisruptionBudgets().PodDisruptionBudgets(namespace).Get(name)
	case "networkpolicies", "networkpolicy", "netpol":
		if cache.NetworkPolicies() == nil {
			notReadyOrForbiddenGet("networkpolicies")
			return
		}
		resource, err = cache.NetworkPolicies().NetworkPolicies(namespace).Get(name)
	case "serviceaccounts", "serviceaccount":
		if cache.ServiceAccounts() == nil {
			notReadyOrForbiddenGet("serviceaccounts")
			return
		}
		resource, err = cache.ServiceAccounts().ServiceAccounts(namespace).Get(name)
	case "ingressclasses", "ingressclass":
		if cache.IngressClasses() == nil {
			forbiddenGet("ingressclasses")
			return
		}
		resource, err = cache.IngressClasses().Get(name)
	case "limitranges", "limitrange":
		if cache.IsDeferredPending("limitranges") || cache.LimitRanges() == nil {
			notReadyOrForbiddenGet("limitranges")
			return
		}
		if !cache.KindCoversNamespace("limitranges", namespace) {
			s.writeError(w, http.StatusForbidden, "Radar does not have LimitRange visibility for the requested namespace")
			return
		}
		resource, err = cache.LimitRanges().LimitRanges(namespace).Get(name)
	case "resourcequotas", "resourcequota":
		if cache.ResourceQuotas() == nil {
			notReadyOrForbiddenGet("resourcequotas")
			return
		}
		resource, err = cache.ResourceQuotas().ResourceQuotas(namespace).Get(name)
	case "roles", "role":
		if cache.Roles() == nil {
			forbiddenGet("roles")
			return
		}
		resource, err = cache.Roles().Roles(namespace).Get(name)
	case "clusterroles", "clusterrole":
		if cache.ClusterRoles() == nil {
			forbiddenGet("clusterroles")
			return
		}
		resource, err = cache.ClusterRoles().Get(name)
	case "rolebindings", "rolebinding":
		if cache.RoleBindings() == nil {
			forbiddenGet("rolebindings")
			return
		}
		resource, err = cache.RoleBindings().RoleBindings(namespace).Get(name)
	case "clusterrolebindings", "clusterrolebinding":
		if cache.ClusterRoleBindings() == nil {
			forbiddenGet("clusterrolebindings")
			return
		}
		resource, err = cache.ClusterRoleBindings().Get(name)
	default:
		// Fall back to dynamic cache for CRDs and other unknown resources
		// Use group to disambiguate when multiple API groups have similar resource names
		var dynObj *unstructured.Unstructured
		dynObj, err = readDynamicResourceGet(r.Context(), cache, kind, group, namespace, name)
		if err != nil {
			if errors.Is(err, k8s.ErrUnknownDynamicKind) {
				s.writeErrorCode(w, http.StatusBadRequest, string(readreason.KindUnknown), err.Error())
				return
			}
			if apierrors.IsNotFound(err) || errors.Is(err, k8score.ErrResourceNotFound) {
				s.writeErrorCode(w, http.StatusNotFound, string(readreason.ObjectNotFound), err.Error())
				return
			}
			s.writeCollectionFailure(w, kind, err)
			return
		}
		dynObj = k8s.WithTypeMeta(dynObj)
		var projected *unstructured.Unstructured
		projected, reportFacts = s.projectSveltosReportWithFacts(r, dynObj, "get")
		if projected == nil {
			s.writeReadFailure(w, kind, readFailuref(readreason.UserPermissionCheckFailed, "permission check failed for %s", kind), nil)
			return
		}
		resource = projected
	}

	if err != nil {
		if apierrors.IsNotFound(err) || errors.Is(err, k8score.ErrResourceNotFound) {
			s.writeErrorCode(w, http.StatusNotFound, string(readreason.ObjectNotFound), err.Error())
		} else {
			s.writeCollectionFailure(w, kind, err)
		}
		return
	}
	if r.Method == http.MethodHead {
		w.WriteHeader(http.StatusOK)
		return
	}

	// Set APIVersion and Kind for typed resources (informers don't populate these)
	resource = k8s.WithTypeMeta(resource)

	// Pass the already-fetched resource so ManagedBy synthesis uses the
	// authoritative object instead of a group-blind kind/name lookup.
	response := topology.ResourceWithRelationships{
		RelatedFindings: issues.CachedStrimziEvidence(k8s.BoundOrCurrent(r.Context()), resource, s.issueRelatedResourceAccess(r), func(c *ownership.Catalog) ownership.Access { return s.ownershipAccess(r, c) }),
		Resource:        resource,
		Relationships:   s.relationshipsFor(r, resource),
		HPADiagnosis:    hpaDiagnosisFor(r.Context(), cache, resource),
	}

	if secret, ok := resource.(*corev1.Secret); ok {
		response.CertificateInfo = topology.ParseSecretCertificates(secret)
		response.Resource = withoutSecretValues(secret)
	}

	if readCache(conn) != cache {
		s.writeCollectionFailure(w, kind, errReadHandlesChanged)
		return
	}
	resp := s.resourceReadResponseFor(r, response)
	if reportFacts != nil {
		if resp.Sveltos == nil {
			resp.Sveltos = &sveltos.ResourceFacts{}
		}
		resp.Sveltos.Report = reportFacts
	}
	s.writeJSON(w, resp)
}

// servedSecret returns a cached Secret as it may be served: without values
// where the ceiling withholds them, otherwise as cached. The cache holds
// digests in place of Helm release values and large TLS private keys, so those
// are read live. False means the answer was already written.
func (s *Server) servedSecret(w http.ResponseWriter, r *http.Request, cached *corev1.Secret) (any, bool) {
	if s.secretValuesWithheldFor(r, cached.Namespace) != nil {
		return withoutSecretValues(cached), true
	}
	// A HEAD lookup only asks whether the Secret exists, so it never needs
	// the values the cache replaces with digests.
	if !k8score.HasDigestedSecretValues(cached) || r.Method == http.MethodHead {
		return cached, true
	}
	live, status, err := s.getLiveSecret(r, cached.Namespace, cached.Name)
	if err != nil {
		s.writeError(w, status, err.Error())
		return nil, false
	}
	if live.UID != cached.UID {
		// Not the object the cache answered for: recreated since, or
		// the cluster context switched mid-request. Retryable.
		s.writeErrorCode(w, http.StatusServiceUnavailable, "cluster_connecting",
			fmt.Sprintf("Secret %s/%s changed while it was being read, please retry", cached.Namespace, cached.Name))
		return nil, false
	}
	return live, true
}

// servedCachedObject resolves any typed cached object whose informer transform
// omits fields (digested Secrets, historical ReplicaSets) via a live API read.
// Returns false when an error response has already been written.
func (s *Server) servedCachedObject(w http.ResponseWriter, r *http.Request, obj any) (any, bool) {
	switch typed := obj.(type) {
	case *corev1.Secret:
		return s.servedSecret(w, r, typed)
	case *appsv1.ReplicaSet:
		return s.servedHistoricalReplicaSet(w, r, typed)
	default:
		return obj, true
	}
}

// servedHistoricalReplicaSet returns a cached ReplicaSet as it may be served.
// Scaled-to-zero Deployment-owned ReplicaSets have their pod template trimmed
// in the informer cache, so single-object reads fetch them live; false means
// the error response was already written.
func (s *Server) servedHistoricalReplicaSet(w http.ResponseWriter, r *http.Request, cached *appsv1.ReplicaSet) (any, bool) {
	if !k8score.IsHistoricalReplicaSet(cached) || r.Method == http.MethodHead {
		return cached, true
	}
	live, status, err := s.getLiveReplicaSet(r, cached.Namespace, cached.Name)
	if err != nil {
		s.writeError(w, status, err.Error())
		return nil, false
	}
	if live.UID != cached.UID {
		s.writeErrorCode(w, http.StatusServiceUnavailable, "cluster_connecting",
			fmt.Sprintf("ReplicaSet %s/%s changed while it was being read, please retry", cached.Namespace, cached.Name))
		return nil, false
	}
	return live, true
}

// getLiveReplicaSet reads one ReplicaSet from the API server as the caller. It
// returns the HTTP status to answer with when the read fails.
func (s *Server) getLiveReplicaSet(r *http.Request, namespace, name string) (*appsv1.ReplicaSet, int, error) {
	client := s.getClientForRequest(r)
	if client == nil {
		return nil, http.StatusServiceUnavailable, fmt.Errorf("cluster client not available")
	}
	rs, err := client.AppsV1().ReplicaSets(namespace).Get(r.Context(), name, metav1.GetOptions{})
	switch {
	case err == nil:
		rs.ManagedFields = nil
		delete(rs.Annotations, "kubectl.kubernetes.io/last-applied-configuration")
		return rs, http.StatusOK, nil
	case apierrors.IsNotFound(err):
		return nil, http.StatusNotFound, err
	case apierrors.IsForbidden(err):
		return nil, http.StatusForbidden, err
	default:
		log.Printf("[resources] Failed to read ReplicaSet %s/%s: %v", namespace, name, err)
		return nil, http.StatusInternalServerError, fmt.Errorf("failed to read ReplicaSet %s/%s: %w", namespace, name, err)
	}
}

// getLiveSecret reads one Secret from the API server as the caller. It
// returns the HTTP status to answer with when the read fails.
func (s *Server) getLiveSecret(r *http.Request, namespace, name string) (*corev1.Secret, int, error) {
	client := s.getClientForRequest(r)
	if client == nil {
		return nil, http.StatusServiceUnavailable, fmt.Errorf("cluster client not available")
	}
	secret, err := client.CoreV1().Secrets(namespace).Get(r.Context(), name, metav1.GetOptions{})
	switch {
	case err == nil:
		// Same shape the cache serves for every other Secret.
		secret.ManagedFields = nil
		delete(secret.Annotations, "kubectl.kubernetes.io/last-applied-configuration")
		return secret, http.StatusOK, nil
	case apierrors.IsNotFound(err):
		return nil, http.StatusNotFound, err
	case apierrors.IsForbidden(err):
		return nil, http.StatusForbidden, err
	default:
		log.Printf("[resources] Failed to read Secret %s/%s: %v", namespace, name, err)
		return nil, http.StatusInternalServerError, fmt.Errorf("failed to read Secret %s/%s: %w", namespace, name, err)
	}
}

// handlePodMetrics fetches metrics for a specific pod from the metrics.k8s.io API
func (s *Server) handlePodMetrics(w http.ResponseWriter, r *http.Request) {
	namespace := chi.URLParam(r, "namespace")
	name := chi.URLParam(r, "name")

	if readscope.NoNamespaceAccess(s.getUserNamespaces(r, []string{namespace})) {
		s.writeError(w, http.StatusForbidden, "no access to namespace "+namespace)
		return
	}

	conn := k8s.BoundOrCurrent(r.Context())
	metrics, err := conn.GetPodMetrics(r.Context(), namespace, name)
	if err != nil {
		if k8score.MetricsAPIUnavailable(err) {
			s.writeError(w, http.StatusNotFound, "Pod metrics not found (metrics-server may not be installed)")
			return
		}
		s.writeError(w, http.StatusInternalServerError, err.Error())
		return
	}

	s.writeJSON(w, metrics)
}

// handleNodeMetrics fetches metrics for a specific node from the metrics.k8s.io API
func (s *Server) handleNodeMetrics(w http.ResponseWriter, r *http.Request) {
	name := chi.URLParam(r, "name")
	if !s.canRead(r, "", "nodes", "", "get") {
		s.writeError(w, http.StatusForbidden, "no access to nodes (cluster-scoped resource requires explicit RBAC)")
		return
	}

	conn := k8s.BoundOrCurrent(r.Context())
	metrics, err := conn.GetNodeMetrics(r.Context(), name)
	if err != nil {
		if k8score.MetricsAPIUnavailable(err) {
			s.writeError(w, http.StatusNotFound, "Node metrics not found (metrics-server may not be installed)")
			return
		}
		s.writeError(w, http.StatusInternalServerError, err.Error())
		return
	}

	s.writeJSON(w, metrics)
}

const (
	metricsAPIServiceKind  = "APIService"
	metricsAPIServiceGroup = "apiregistration.k8s.io"
)

var metricsAPIServiceNames = []string{
	"v1.metrics.k8s.io",
	"v1beta1.metrics.k8s.io",
}

func metricsAPIServiceNamesForVersion(version string) []string {
	if version == "" {
		return metricsAPIServiceNames
	}
	selected := version + ".metrics.k8s.io"
	names := make([]string, 0, len(metricsAPIServiceNames)+1)
	names = append(names, selected)
	for _, name := range metricsAPIServiceNames {
		if name != selected {
			names = append(names, name)
		}
	}
	return names
}

var metricsAPIServiceDiagnosisMemo = metricsAPIServiceDiagnosisCache{
	ttl: 5 * time.Second,
}

type metricsAPIServiceDiagnosisCache struct {
	mu      sync.Mutex
	ttl     time.Duration
	entries map[metricsAPIServiceDiagnosisKey]metricsAPIServiceDiagnosisEntry
}

type metricsAPIServiceDiagnosisKey struct {
	includeConditionMessage bool
	metricsVersion          string
}

type metricsAPIServiceDiagnosisEntry struct {
	contextName string
	expiresAt   time.Time
	diagnosis   string
}

func (c *metricsAPIServiceDiagnosisCache) get(contextName string, key metricsAPIServiceDiagnosisKey, build func() (string, bool)) string {
	if c == nil || c.ttl <= 0 {
		diagnosis, _ := build()
		return diagnosis
	}

	c.mu.Lock()
	if c.entries == nil {
		c.entries = make(map[metricsAPIServiceDiagnosisKey]metricsAPIServiceDiagnosisEntry, 4)
	}
	if entry, ok := c.entries[key]; ok && entry.contextName == contextName && time.Now().Before(entry.expiresAt) {
		c.mu.Unlock()
		return entry.diagnosis
	}
	c.mu.Unlock()

	diagnosis, cacheable := build()
	if !cacheable {
		return diagnosis
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.entries == nil {
		c.entries = make(map[metricsAPIServiceDiagnosisKey]metricsAPIServiceDiagnosisEntry, 4)
	}
	now := time.Now()
	if entry, ok := c.entries[key]; ok && entry.contextName != contextName && now.Before(entry.expiresAt) {
		return diagnosis
	}
	c.entries[key] = metricsAPIServiceDiagnosisEntry{
		contextName: contextName,
		diagnosis:   diagnosis,
		expiresAt:   now.Add(c.ttl),
	}
	return diagnosis
}

func metricsHistoryCollectionError(ctx context.Context, source, errMsg string, includeAPIServiceConditionMessage bool) (string, string, string, bool) {
	if errMsg == "" {
		return "", "", "", false
	}
	if k8score.MetricsAPIUnavailable(fmt.Errorf("failed to get %s metrics: %s", strings.ToLower(source), errMsg)) {
		return fmt.Sprintf("%s metrics not found (metrics-server may not be installed)", source), errMsg, metricsUnavailableDiagnosis(ctx, includeAPIServiceConditionMessage), true
	}
	return errMsg, "", "", false
}

func metricsUnavailableDiagnosis(ctx context.Context, includeAPIServiceConditionMessage bool) string {
	conn := k8s.BoundOrCurrent(ctx)
	cache := conn.ResourceCache()
	if cache == nil {
		return ""
	}

	contextName := conn.ContextName()
	metricsVersion := ""
	if discovery := conn.Discovery(); discovery != nil {
		if gvr, ok := discovery.GetGVRWithGroup("nodes", k8score.MetricsAPIGroup); ok {
			metricsVersion = gvr.Version
		}
	}
	key := metricsAPIServiceDiagnosisKey{includeConditionMessage: includeAPIServiceConditionMessage, metricsVersion: metricsVersion}
	return metricsAPIServiceDiagnosisMemo.get(contextName, key, func() (string, bool) {
		for _, name := range metricsAPIServiceNamesForVersion(metricsVersion) {
			apiService, err := cache.GetDynamicWithGroup(ctx, metricsAPIServiceKind, "", name, metricsAPIServiceGroup)
			if err == nil {
				return metricsAPIServiceLookupDiagnosis(name, apiService, nil, includeAPIServiceConditionMessage), isMetricsAPIServiceLookupCacheable(apiService, nil)
			}
			if apierrors.IsNotFound(err) || errors.Is(err, k8score.ErrResourceNotFound) {
				continue
			}
			return metricsAPIServiceLookupDiagnosis(name, nil, err, includeAPIServiceConditionMessage), false
		}
		return "The metrics.k8s.io APIService is not registered. Install metrics-server or restore that APIService.", true
	})
}

func isMetricsAPIServiceLookupCacheable(apiService *unstructured.Unstructured, err error) bool {
	if err == nil {
		return apiService != nil
	}
	return apierrors.IsNotFound(err) || errors.Is(err, k8score.ErrResourceNotFound)
}

func metricsAPIServiceLookupDiagnosis(apiServiceName string, apiService *unstructured.Unstructured, err error, includeConditionMessage bool) string {
	if err != nil {
		if apierrors.IsNotFound(err) || errors.Is(err, k8score.ErrResourceNotFound) {
			return fmt.Sprintf("The %s APIService is not registered. Install metrics-server or restore that APIService.", apiServiceName)
		}
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return ""
		}
		log.Printf("[metrics] Failed to inspect %s APIService for metrics unavailable diagnosis: %v", apiServiceName, err)
		return ""
	}
	if apiService == nil {
		return ""
	}
	return metricsAPIServiceDiagnosis(apiServiceName, apiService, includeConditionMessage)
}

func metricsAPIServiceDiagnosis(apiServiceName string, apiService *unstructured.Unstructured, includeConditionMessage bool) string {
	condition, found := conditions.Find(apiService, "Available")
	if !found {
		return fmt.Sprintf("The %s APIService exists but has no Available condition. Check metrics-server and API aggregation status.", apiServiceName)
	}
	reasonSuffix := ""
	if condition.Reason != "" {
		reasonSuffix = " (" + condition.Reason + ")"
	}
	messageSuffix := ""
	if includeConditionMessage {
		messageSuffix = metricsAPIServiceConditionMessageSuffix(condition.Message)
	}

	switch condition.Status {
	case "True":
		return fmt.Sprintf("The %s APIService is Available, but metrics reads still fail. Check metrics-server logs and API aggregation errors.", apiServiceName)
	case "False", "Unknown":
		return metricsAPIServiceDiagnosisSentence(
			"The "+apiServiceName+" APIService is not Available"+reasonSuffix+messageSuffix,
			"Check the metrics-server Service, endpoints, and API aggregation/TLS configuration.",
		)
	default:
		return metricsAPIServiceDiagnosisSentence(
			"The "+apiServiceName+" APIService has an unexpected Available status"+reasonSuffix+messageSuffix,
			"Check metrics-server and API aggregation status.",
		)
	}
}

func metricsAPIServiceConditionMessageSuffix(message string) string {
	message = strings.Join(strings.Fields(message), " ")
	message = strings.TrimRight(message, ":;,")
	if message == "" {
		return ""
	}

	const maxRunes = 180
	runes := []rune(message)
	if len(runes) > maxRunes {
		message = string(runes[:maxRunes]) + "..."
	}
	return ": " + message
}

func metricsAPIServiceDiagnosisSentence(subject, action string) string {
	if strings.HasSuffix(subject, ".") || strings.HasSuffix(subject, "?") || strings.HasSuffix(subject, "!") {
		return subject + " " + action
	}
	return subject + ". " + action
}

// handlePodMetricsHistory returns historical metrics for a specific pod
func (s *Server) handlePodMetricsHistory(w http.ResponseWriter, r *http.Request) {
	namespace := chi.URLParam(r, "namespace")
	name := chi.URLParam(r, "name")

	if readscope.NoNamespaceAccess(s.getUserNamespaces(r, []string{namespace})) {
		s.writeError(w, http.StatusForbidden, "no access to namespace "+namespace)
		return
	}

	conn := k8s.BoundOrCurrent(r.Context())
	store := conn.MetricsHistory()
	if store == nil {
		s.writeError(w, http.StatusServiceUnavailable, "Metrics history not available")
		return
	}

	includeAPIServiceConditionMessage := s.canRead(r, metricsAPIServiceGroup, "apiservices", "", "get")
	history := podMetricsHistoryResponse(r.Context(), store.GetPodMetricsHistory(namespace, name), namespace, name, store.CollectionHealth(), includeAPIServiceConditionMessage)
	s.writeJSON(w, history)
}

type podMetricsHistoryWithAvailability struct {
	*k8s.PodMetricsHistory
	MetricsAPIReachable bool `json:"metricsAPIReachable"`
}

func podMetricsHistoryResponse(ctx context.Context, history *k8s.PodMetricsHistory, namespace, name string, health k8s.MetricsCollectionHealth, includeAPIServiceConditionMessage bool) *podMetricsHistoryWithAvailability {
	if history == nil {
		history = &k8s.PodMetricsHistory{
			Namespace:  namespace,
			Name:       name,
			Containers: []k8s.ContainerMetricsHistory{},
		}
	}
	if health.PodMetrics.ConsecutiveErrors > 0 {
		history.CollectionError, history.RawCollectionError, history.MetricsUnavailableDiagnosis, history.MetricsUnavailable = metricsHistoryCollectionError(ctx, "Pod", health.PodMetrics.LastError, includeAPIServiceConditionMessage)
	}
	return &podMetricsHistoryWithAvailability{
		PodMetricsHistory:   history,
		MetricsAPIReachable: health.PodMetrics.LastSuccess != "" && health.PodMetrics.ConsecutiveErrors == 0,
	}
}

// handleNodeMetricsHistory returns historical metrics for a specific node
func (s *Server) handleNodeMetricsHistory(w http.ResponseWriter, r *http.Request) {
	name := chi.URLParam(r, "name")
	if !s.canRead(r, "", "nodes", "", "get") {
		s.writeError(w, http.StatusForbidden, "no access to nodes (cluster-scoped resource requires explicit RBAC)")
		return
	}

	conn := k8s.BoundOrCurrent(r.Context())
	store := conn.MetricsHistory()
	if store == nil {
		s.writeError(w, http.StatusServiceUnavailable, "Metrics history not available")
		return
	}

	includeAPIServiceConditionMessage := s.canRead(r, metricsAPIServiceGroup, "apiservices", "", "get")
	history := nodeMetricsHistoryResponse(r.Context(), store.GetNodeMetricsHistory(name), name, store.CollectionHealth(), includeAPIServiceConditionMessage)
	s.writeJSON(w, history)
}

func nodeMetricsHistoryResponse(ctx context.Context, history *k8s.NodeMetricsHistory, name string, health k8s.MetricsCollectionHealth, includeAPIServiceConditionMessage bool) *k8s.NodeMetricsHistory {
	if history == nil {
		history = &k8s.NodeMetricsHistory{
			Name:       name,
			DataPoints: []k8s.MetricsDataPoint{},
		}
	}
	if health.NodeMetrics.ConsecutiveErrors > 0 {
		history.CollectionError, history.RawCollectionError, history.MetricsUnavailableDiagnosis, history.MetricsUnavailable = metricsHistoryCollectionError(ctx, "Node", health.NodeMetrics.LastError, includeAPIServiceConditionMessage)
	}
	return history
}

// handleTopPods returns the latest metrics for all pods (bulk endpoint for table view)
func (s *Server) handleTopPods(w http.ResponseWriter, r *http.Request) {
	if !s.requireConnected(w) {
		return
	}
	namespaces := s.parseNamespacesForUser(r)
	if readscope.NoNamespaceAccess(namespaces) {
		s.writeJSON(w, []k8s.TopPodMetrics{})
		return
	}

	conn := k8s.BoundOrCurrent(r.Context())
	// Build metrics lookup (may be empty if metrics-server is unavailable)
	metricsMap := make(map[string]*k8s.TopPodMetrics)
	var containerUsage map[string]map[string]k8s.ContainerResourceMetrics
	if store := conn.MetricsHistory(); store != nil {
		raw := store.GetAllPodMetricsLatest()
		for i := range raw {
			metricsMap[raw[i].Namespace+"/"+raw[i].Name] = &raw[i]
		}
		containerUsage = store.GetAllPodContainerMetricsLatest()
	}

	// Get pod lister from cache to enrich with requests/limits
	cache := conn.ResourceCache()
	if cache == nil || cache.Pods() == nil {
		// No cache — return metrics-only data
		result := make([]k8s.TopPodMetrics, 0, len(metricsMap))
		for _, m := range metricsMap {
			if !namespaceAllowed(namespaces, m.Namespace) {
				continue
			}
			result = append(result, *m)
		}
		s.writeJSON(w, result)
		return
	}

	var pods []*corev1.Pod
	if namespaces == nil {
		var err error
		pods, err = cache.Pods().List(labels.Everything())
		if err != nil {
			log.Printf("[metrics] Failed to list pods for top pods: %v", err)
			s.writeError(w, http.StatusInternalServerError, "Failed to list pods")
			return
		}
	} else {
		for _, ns := range namespaces {
			items, err := cache.Pods().Pods(ns).List(labels.Everything())
			if err != nil {
				log.Printf("[metrics] Failed to list pods for top pods in filtered namespace: %v", err)
				s.writeError(w, http.StatusInternalServerError, "Failed to list pods")
				return
			}
			pods = append(pods, items...)
		}
	}

	result := make([]k8s.TopPodMetrics, 0, len(pods))
	for _, pod := range pods {
		key := pod.Namespace + "/" + pod.Name
		entry := k8s.TopPodMetrics{
			Namespace: pod.Namespace,
			Name:      pod.Name,
		}

		// Merge usage metrics if available
		if m, ok := metricsMap[key]; ok {
			entry.CPU = m.CPU
			entry.Memory = m.Memory
		}

		// Sum requests and limits over the pod's running containers (regular
		// containers plus native sidecars) so they align with how usage is
		// summed — otherwise a native sidecar's usage inflates the pod's
		// over-limit percentage.
		totals := k8s.SumRunningContainerResources(pod)
		entry.CPURequest = totals.CPURequest
		entry.CPULimit = totals.CPULimit
		entry.MemoryRequest = totals.MemoryRequest
		entry.MemoryLimit = totals.MemoryLimit

		// Per-container breakdown drives the table's per-container display.
		// Nil for single-running-container pods without a pod-level budget,
		// where the client falls back to the pod-level sums above.
		entry.Containers = k8s.BuildPodContainerMetrics(pod, containerUsage[key])

		result = append(result, entry)
	}

	s.writeJSON(w, result)
}

// handleTopResources returns ranked live metrics for agents and compact
// diagnostics. It is intentionally separate from /metrics/top/{pods,nodes},
// which back UI tables and answer unsorted.
func (s *Server) handleTopResources(w http.ResponseWriter, r *http.Request) {
	if !s.requireConnected(w) {
		return
	}
	q := r.URL.Query()
	kind := q.Get("kind")
	if kind == "" {
		kind = k8s.TopMetricsKindPods
	}
	opts := k8s.NormalizeTopMetricsOptions(k8s.TopMetricsOptions{
		Kind:      kind,
		Namespace: q.Get("namespace"),
		Sort:      q.Get("sort"),
		Limit:     parseLimit(q.Get("limit")),
	})

	conn := k8s.BoundOrCurrent(r.Context())
	if opts.Kind == k8s.TopMetricsKindNodes {
		if !s.canRead(r, "", "nodes", "", "list") {
			s.writeJSON(w, k8s.TopMetricsResponse{
				Kind:   opts.Kind,
				Sort:   opts.Sort,
				Reason: "no access to nodes (cluster-scoped resource requires explicit RBAC)",
			})
			return
		}
		cache := readCache(conn)
		opts.AllPodsVisible = cache != nil && s.planNodePodRead(r, cache).certainty == capacityapi.CertaintyExact
		s.writeJSON(w, k8s.BuildTopMetrics(conn, opts))
		return
	}

	namespaces := s.parseNamespacesForUser(r)
	if opts.Namespace != "" {
		if !namespaceAllowed(namespaces, opts.Namespace) {
			s.writeJSON(w, k8s.TopMetricsResponse{
				Kind:      opts.Kind,
				Sort:      opts.Sort,
				Namespace: opts.Namespace,
				Reason:    "no access to namespace",
			})
			return
		}
		s.writeJSON(w, k8s.BuildTopMetrics(conn, opts))
		return
	}
	if readscope.NoNamespaceAccess(namespaces) {
		s.writeJSON(w, k8s.TopMetricsResponse{Kind: opts.Kind, Sort: opts.Sort, Reason: "no namespace access"})
		return
	}
	if namespaces == nil {
		s.writeJSON(w, k8s.BuildTopMetrics(conn, opts))
		return
	}
	if len(namespaces) == 1 {
		opts.Namespace = namespaces[0]
		s.writeJSON(w, k8s.BuildTopMetrics(conn, opts))
		return
	}
	s.writeError(w, http.StatusBadRequest, "namespace is required when access is limited to multiple namespaces")
}

func namespaceAllowed(namespaces []string, namespace string) bool {
	if namespaces == nil {
		return true
	}
	for _, ns := range namespaces {
		if ns == namespace {
			return true
		}
	}
	return false
}

func (s *Server) handleEvents(w http.ResponseWriter, r *http.Request) {
	if !s.requireConnected(w) {
		return
	}
	limit, err := parseResourceListLimit(r, false)
	if err != nil {
		s.writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	namespaces := s.parseNamespacesForUser(r)

	cache := k8s.BoundOrCurrent(r.Context()).ResourceCache()
	if cache == nil {
		s.writeError(w, http.StatusServiceUnavailable, "Resource cache not available")
		return
	}

	eventsLister := cache.Events()
	if eventsLister == nil {
		s.writeError(w, http.StatusForbidden, "insufficient permissions to list events")
		return
	}

	if readscope.NoNamespaceAccess(namespaces) {
		s.writeJSON(w, []any{})
		return
	}

	if count := k8score.ListCountNamespaced(eventsLister, namespaces); count > limit {
		s.writeReadFailure(w, "", &resourceReadFailure{
			code:    readreason.ListTooLarge,
			message: "Too many resources to load; select fewer namespaces",
			count:   count,
			limit:   limit,
		}, nil)
		return
	}

	var events any
	if len(namespaces) == 1 {
		events, err = eventsLister.Events(namespaces[0]).List(labels.Everything())
	} else if len(namespaces) > 1 {
		var merged []any
		for _, ns := range namespaces {
			items, listErr := eventsLister.Events(ns).List(labels.Everything())
			if listErr != nil {
				s.writeError(w, http.StatusInternalServerError, listErr.Error())
				return
			}
			merged = appendSlice(merged, items)
		}
		events = merged
	} else {
		events, err = eventsLister.List(labels.Everything())
	}

	if err != nil {
		s.writeError(w, http.StatusInternalServerError, err.Error())
		return
	}

	s.writeJSON(w, events)
}

// clampMinSeqToPage bounds the advertised retention floor (the store's oldest
// retained seq) to the lowest seq actually delivered on this page. pageMinSeq
// is 0 for an empty page — nothing to be inconsistent with — so the raw floor
// stands. A genuine gap (low seqs evicted before the query, so pageMinSeq is
// already at or above the floor) is preserved, because min() keeps the floor.
// The clamp only bites when a fresh floor read has risen above a seq still
// present in the body (e.g. eviction during the slow RBAC filter), which would
// otherwise make a consumer record a false coverage gap and skip delivered
// events.
func clampMinSeqToPage(retainedFloor, pageMinSeq int64) int64 {
	if pageMinSeq > 0 && pageMinSeq < retainedFloor {
		return pageMinSeq
	}
	return retainedFloor
}

// handleChanges returns timeline events using the unified timeline.TimelineEvent format.
// This is the main timeline API endpoint - it queries the timeline store directly.
func (s *Server) handleChanges(w http.ResponseWriter, r *http.Request) {
	if !s.requireConnected(w) {
		return
	}
	namespaces := s.parseNamespacesForUser(r)
	if readscope.NoNamespaceAccess(namespaces) {
		s.writeJSON(w, []any{})
		return
	}
	kind := r.URL.Query().Get("kind")
	name := r.URL.Query().Get("name")
	sinceStr := r.URL.Query().Get("since")
	sinceSeqStr := r.URL.Query().Get("since_seq")
	limitStr := r.URL.Query().Get("limit")
	filterPreset := r.URL.Query().Get("filter")
	includeK8sEvents := r.URL.Query().Get("include_k8s_events") != "false" // default true
	includeManaged := r.URL.Query().Get("include_managed") == "true"       // default false
	includeDeleted := r.URL.Query().Get("include_deleted") != "false"      // default true
	sourcesParam := r.URL.Query().Get("sources")                           // comma-separated, e.g. "k8s_event"

	// Parse since timestamp
	var since time.Time
	if sinceStr != "" {
		if ts, err := time.Parse(time.RFC3339, sinceStr); err == nil {
			since = ts
		}
	}

	// Parse limit (default 200)
	limit := 200
	if limitStr != "" {
		if l, err := fmt.Sscanf(limitStr, "%d", &limit); err == nil && l > 0 {
			if limit > 10000 {
				limit = 10000
			}
		}
	}

	store := timeline.GetStore()
	if store == nil {
		s.writeTimelineStoreUnavailable(w)
		return
	}

	// Build query options
	if filterPreset == "" {
		filterPreset = "default"
	}
	opts := timeline.QueryOptions{
		Namespaces:       namespaces,
		Since:            since,
		Limit:            limit,
		IncludeManaged:   includeManaged,
		ExcludeDeleted:   !includeDeleted,
		IncludeK8sEvents: includeK8sEvents,
		FilterPreset:     filterPreset,
		// The persistent store retains events from previously-connected
		// clusters; the timeline view answers for the current one only.
		ClusterContext: k8s.TimelineClusterContext(k8s.BoundOrCurrent(r.Context()).ContextName()),
	}
	if r.URL.Query().Has("group") {
		group := r.URL.Query().Get("group")
		opts.APIGroups = []string{group}
		// Dynamic informers always record apiVersion, so a versionless row for a
		// built-in kind came from its typed informer (rows persisted before
		// typed apiVersions were stamped). Only a drill-down into a group that
		// shadows the built-in needs positive version evidence.
		builtinGroup, builtin := resourceid.BuiltinGroup(kind)
		opts.RequireAPIVersion = !builtin || builtinGroup != group
	}
	if sinceSeqStr != "" {
		n, err := strconv.ParseInt(sinceSeqStr, 10, 64)
		if err != nil || n < 0 {
			s.writeError(w, http.StatusBadRequest, fmt.Sprintf("invalid since_seq %q (expected a non-negative integer)", sinceSeqStr))
			return
		}
		opts.SinceSeq = n
		// An explicit since_seq — including 0 — selects seq paging (ascending
		// arrival order). since_seq=0 is the full-backfill page one: "every
		// row, oldest arrival first", resumable via the returned max seq.
		// Callers that want the newest-first full fetch omit the parameter
		// (the shipped web client only sends since_seq when its cursor > 0).
		opts.SeqPaging = true
	}
	if kind != "" {
		opts.Kinds = []string{kind}
	}
	if name != "" {
		opts.Names = []string{name}
	}
	if sourcesParam != "" {
		validSources := map[timeline.EventSource]bool{
			timeline.SourceInformer:   true,
			timeline.SourceK8sEvent:   true,
			timeline.SourceHistorical: true,
		}
		for raw := range strings.SplitSeq(sourcesParam, ",") {
			src := timeline.EventSource(strings.TrimSpace(raw))
			if src == "" {
				continue
			}
			if !validSources[src] {
				s.writeError(w, http.StatusBadRequest, fmt.Sprintf("invalid source %q (valid: informer, k8s_event, historical)", src))
				return
			}
			opts.Sources = append(opts.Sources, src)
		}
	}

	rawEvents, err := store.Query(r.Context(), opts)
	if err != nil {
		s.writeTimelineQueryError(w, err)
		return
	}
	// Cursor progress must be derived from the page BEFORE the RBAC filter
	// below: rows the user can't read still advance the delta frontier, or a
	// run of unreadable rows would pin a delta client's cursor in place while
	// it re-fetches the same page forever.
	//
	// Known limitation: rows dropped inside store.Query (managed resources,
	// excluded K8s events, presets — and every filter in the memory store)
	// can't advance maxSeq, so a client whose newest rows are all filtered
	// re-reads that filtered tail on every poll. A re-scan inefficiency, not
	// data loss: every matching row is still delivered. Worst case is the
	// SQLite store, whose SQL LIMIT applies before the Go-side content filter
	// — a matching row buried behind more than `limit` consecutive filtered
	// rows in seq order never surfaces through the delta path and reaches the
	// client only via its periodic full resync. A precise fix needs a
	// same-snapshot store max-seq that ignores content filters; deferred as
	// not worth the concurrency risk here.
	var maxSeq, pageMinSeq int64
	for _, e := range rawEvents {
		if e.Seq > maxSeq {
			maxSeq = e.Seq
		}
		if pageMinSeq == 0 || e.Seq < pageMinSeq {
			pageMinSeq = e.Seq
		}
	}
	// Sample the retained floor here, from the same pre-filter moment maxSeq is
	// taken — before filterEventsByRBAC below issues its (slow, SAR-bound)
	// SubjectAccessReview round-trips. Reading it after the filter would let a
	// busy ring evict mid-request and raise OldestSeq above seqs still in this
	// response body, so the emitted floor could exceed a seq we actually
	// deliver. The clamp below closes any residual skew, but sampling early
	// keeps the two values consistent to begin with.
	retainedFloor := store.Stats().OldestSeq

	events := s.filterEventsByRBAC(r, rawEvents)
	if events == nil {
		events = []timeline.TimelineEvent{}
	}

	// The store epoch validates delta cursors: seq restarts from 1 when the
	// store is re-created (process restart, context switch), so a client
	// holding a cursor from another epoch must full-resync instead of
	// trusting an empty delta as "nothing new".
	w.Header().Set("X-Radar-Timeline-Epoch", strconv.FormatInt(timeline.ObservationStart().UnixNano(), 10))
	if maxSeq > 0 {
		w.Header().Set("X-Radar-Timeline-Max-Seq", strconv.FormatInt(maxSeq, 10))
	}
	// The store's oldest retained seq lets a consumer pulling forward from a
	// cursor detect that events below its cursor were evicted while it was
	// behind. Clamp it to the lowest seq actually delivered in this response
	// (pageMinSeq, computed pre-RBAC-filter so it aligns with maxSeq): the
	// header must never claim a floor above a seq present in the body, or a
	// consumer would record a false coverage gap and skip events it received.
	// A genuine gap — low seqs evicted before this query, so pageMinSeq is
	// already high — is preserved, since min() keeps the true floor. Mirrors
	// the Max-Seq header's marshaling and its skip-when-zero convention: an
	// empty store reports OldestSeq==0, so the header is omitted, not sent as 0.
	if minSeq := clampMinSeqToPage(retainedFloor, pageMinSeq); minSeq > 0 {
		w.Header().Set("X-Radar-Timeline-Min-Seq", strconv.FormatInt(minSeq, 10))
	}
	s.writeJSON(w, events)
}

// filterEventsByRBAC drops timeline events the calling user lacks RBAC to read,
// authorizing each event's exact kind via SubjectAccessReview.
//
// Namespace membership (parseNamespacesForUser) is the upstream gate, but it is
// not sufficient on its own: within a namespace the user CAN see, they may lack
// read on a specific kind (e.g. `list pods` but not `list secrets`) — the event
// still carries the resource name, labels, owner and a change summary, so a
// namespace-only gate leaks the existence of resources the user can't read.
// This closes that gap on both axes:
//   - namespaced events → require (group, resource) read in that namespace;
//   - cluster-scoped events (namespace=="") → require the cluster-scoped read.
//
// canRead memoizes per request on UserPermissions.canI, so repeated kinds are a
// map hit. Events whose kind can't be resolved (unknown CRD mid-discovery) fail
// closed. Auth disabled → canReadUser short-circuits to allow, so this is a
// no-op for the local single-user case.
func (s *Server) filterEventsByRBAC(r *http.Request, events []timeline.TimelineEvent) []timeline.TimelineEvent {
	user := auth.UserFromContext(r.Context())
	if user == nil || s.permCache == nil {
		// Auth off → nothing to filter; skip GVR resolution entirely.
		return events
	}

	// Resolve each event's GVR once and collect the distinct
	// (group, resource, namespace) tuples to authorize.
	type key struct{ group, resource, namespace string }
	type resolution struct {
		ok bool
		k  key
	}
	resolved := make([]resolution, len(events))
	distinct := make(map[key]struct{})
	disc := k8s.BoundOrCurrent(r.Context()).Discovery()
	for i, e := range events {
		g, res, clusterScoped, ok := disc.ResolveChangeGVR(e.Kind, resourceid.GroupFromAPIVersion(e.APIVersion))
		// Cluster-scoped kinds authorize at namespace "": the event row may carry
		// a namespace (a K8s Event about a Node stores the Event's own namespace),
		// and a namespaced SAR is strictly broader than the cluster-scoped read.
		ns := e.Namespace
		if clusterScoped {
			ns = ""
		}
		resolved[i] = resolution{ok: ok, k: key{g, res, ns}}
		if ok {
			distinct[key{g, res, ns}] = struct{}{}
		}
	}

	// Prime the parent UserPermissions entry once so the parallel canReadUser
	// calls below share its SAR memo instead of racing to populate it.
	if k8s.PermissionCacheFor(r.Context(), s.permCache).Get(user.Username, user.Groups) == nil {
		_ = s.getUserNamespaces(r, []string{})
	}

	// Authorize distinct tuples in bounded parallel — a broad timeline load can
	// span many (kind, namespace) pairs and a serial SAR loop would stack the
	// round-trips. Mirrors filterNamespacesByCanRead / capabilities probing.
	allow := make(map[key]bool, len(distinct))
	var mu sync.Mutex
	const maxConcurrent = 16
	sem := make(chan struct{}, maxConcurrent)
	var wg sync.WaitGroup
	ctx := r.Context()
	for k := range distinct {
		wg.Add(1)
		go func(k key) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			ok := s.canReadUser(ctx, user, k.group, k.resource, k.namespace, "list")
			mu.Lock()
			allow[k] = ok
			mu.Unlock()
		}(k)
	}
	wg.Wait()

	filtered := make([]timeline.TimelineEvent, 0, len(events))
	for i, e := range events {
		// Unresolvable kind → fail closed (drop). Otherwise keep only if the
		// per-kind SAR for this namespace (or cluster scope) allowed it.
		if resolved[i].ok && allow[resolved[i].k] {
			filtered = append(filtered, e)
		}
	}
	return s.dropUnreadableRunningCode(ctx, filtered)
}

// dropUnreadableRunningCode drops RunningCodeChanged rows from namespaces where
// the ctx user can't get Pods. Those rows hold what Pods run (digests, and
// commits Radar read with its own or the Pods' registry credentials), the
// same facts /source gates on get pods; reading the workload isn't enough.
// Rebuilt rows also derive images and times from ReplicaSets, so they require
// get apps/replicasets as well. Checks cluster-wide (namespace "") first so
// cluster readers short-circuit without per-namespace SARs, and fans out
// remaining per-namespace checks with bounded concurrency. Auth off → unchanged.
func (s *Server) dropUnreadableRunningCode(ctx context.Context, events []timeline.TimelineEvent) []timeline.TimelineEvent {
	user := auth.UserFromContext(ctx)
	if user == nil {
		return events
	}
	hasRunningCode := false
	podNamespaces := make(map[string]struct{})
	rsNamespaces := make(map[string]struct{})
	for _, e := range events {
		if e.Reason != timeline.ReasonRunningCodeChanged {
			continue
		}
		hasRunningCode = true
		if e.Namespace == "" {
			continue
		}
		podNamespaces[e.Namespace] = struct{}{}
		if k8s.RunningCodeReconstructed(e) {
			rsNamespaces[e.Namespace] = struct{}{}
		}
	}
	if !hasRunningCode {
		return events
	}

	checkNamespaces := func(group, resource string, namespaces map[string]struct{}) (clusterWide bool, perNS map[string]bool) {
		if len(namespaces) == 0 {
			return false, nil
		}
		if s.canReadUser(ctx, user, group, resource, "", "get") {
			return true, nil
		}
		perNS = make(map[string]bool, len(namespaces))
		var mu sync.Mutex
		const maxConcurrent = 16
		sem := make(chan struct{}, maxConcurrent)
		var wg sync.WaitGroup
		for ns := range namespaces {
			wg.Add(1)
			go func(ns string) {
				defer wg.Done()
				sem <- struct{}{}
				defer func() { <-sem }()
				ok := s.canReadUser(ctx, user, group, resource, ns, "get")
				mu.Lock()
				perNS[ns] = ok
				mu.Unlock()
			}(ns)
		}
		wg.Wait()
		return false, perNS
	}

	clusterPods, canGetPods := checkNamespaces("", "pods", podNamespaces)
	if !clusterPods && len(rsNamespaces) > 0 {
		for ns := range rsNamespaces {
			if !canGetPods[ns] {
				delete(rsNamespaces, ns)
			}
		}
	}
	clusterRS, canGetReplicaSets := checkNamespaces("apps", "replicasets", rsNamespaces)

	out := events[:0]
	for _, e := range events {
		if e.Reason == timeline.ReasonRunningCodeChanged {
			if e.Namespace == "" {
				continue
			}
			if !clusterPods && !canGetPods[e.Namespace] {
				continue
			}
			if k8s.RunningCodeReconstructed(e) && !clusterRS && !canGetReplicaSets[e.Namespace] {
				continue
			}
		}
		out = append(out, e)
	}
	return out
}

// changeAuthorizerForCtx returns a per-kind authorizer bound to the ctx user, for
// the shared k8s.ChangeReadAllowed gate. Callers on a request path have already
// primed the permission cache via parseNamespacesForUser, so canReadUser hits the
// memo. Nil user (auth off) is handled by canReadUser (returns true).
func (s *Server) changeAuthorizerForCtx(ctx context.Context) func(group, resource, namespace string) bool {
	user := auth.UserFromContext(ctx)
	return func(group, resource, namespace string) bool {
		return s.canReadUser(ctx, user, group, resource, namespace, "list")
	}
}

// filterTimelineEventsByRBAC drops timeline events the ctx user can't read, via
// the shared per-kind gate. For the low-volume secondary surfaces (dashboard,
// diagnose); the high-volume /api/changes path uses filterEventsByRBAC with its
// dedupe+parallel SAR. Auth off → returned unchanged.
func (s *Server) filterTimelineEventsByRBAC(ctx context.Context, events []timeline.TimelineEvent) []timeline.TimelineEvent {
	if auth.UserFromContext(ctx) == nil {
		return events
	}
	authz := s.changeAuthorizerForCtx(ctx)
	disc := k8s.BoundOrCurrent(ctx).Discovery()
	out := events[:0]
	for _, e := range events {
		if disc.ChangeReadAllowed(e.Kind, e.APIVersion, e.Namespace, authz) {
			out = append(out, e)
		}
	}
	return s.dropUnreadableRunningCode(ctx, out)
}

// handleApplyResource creates or updates a Kubernetes resource from YAML.
// Supports ?mode=create (strict) or ?mode=apply (default, server-side apply).
// Supports ?dryRun=true for validation without persisting.
// Accepts multi-document YAML (split on ---).
func (s *Server) handleApplyResource(w http.ResponseWriter, r *http.Request) {
	if !s.requireConnected(w) {
		return
	}

	body, ok := s.readBoundedTextBody(w, r, maxYAMLApplyRequestBytes)
	if !ok {
		return
	}

	yamlContent := strings.TrimSpace(body)
	if yamlContent == "" {
		s.writeError(w, http.StatusBadRequest, "request body is empty")
		return
	}

	mode := r.URL.Query().Get("mode")
	if mode == "" {
		mode = "apply"
	}
	if mode != "apply" && mode != "create" {
		s.writeError(w, http.StatusBadRequest, "mode must be 'apply' or 'create'")
		return
	}
	dryRun := r.URL.Query().Get("dryRun") == "true"
	force := r.URL.Query().Get("force") == "true"
	reviewedContext := r.URL.Query().Get("reviewedContext")
	reviewedResourceVersions := make(map[int]string)
	if encoded := r.URL.Query().Get("reviewedVersions"); encoded != "" {
		if dryRun {
			s.writeError(w, http.StatusBadRequest, "reviewed resource versions require a non-dry-run request")
			return
		}
		if err := json.Unmarshal([]byte(encoded), &reviewedResourceVersions); err != nil {
			s.writeError(w, http.StatusBadRequest, "reviewedVersions must be a document-index to resourceVersion map")
			return
		}
	}

	// Validate the whole request before reaching for a cluster client.
	docs := k8s.SplitYAMLDocuments(yamlContent)
	if len(docs) > maxYAMLApplyDocuments {
		s.writeError(w, http.StatusBadRequest, fmt.Sprintf("apply supports at most %d YAML documents", maxYAMLApplyDocuments))
		return
	}
	for index := range reviewedResourceVersions {
		if index < 0 || index >= len(docs) {
			s.writeError(w, http.StatusBadRequest, "reviewedVersions contains an invalid document index")
			return
		}
	}

	client, contextName := s.getDynamicClientSnapshotForRequest(r)
	if client == nil {
		s.writeError(w, http.StatusServiceUnavailable, "cluster client not available — check cluster connection")
		return
	}
	if reviewedContext != "" && reviewedContext != contextName {
		s.writeError(w, http.StatusConflict, "cluster context changed after review; review the YAML again before applying")
		return
	}

	var results []k8s.ApplyResourceResult
	for i, doc := range docs {
		doc = strings.TrimSpace(doc)
		if doc == "" {
			continue
		}

		reviewedResourceVersion, reviewed := reviewedResourceVersions[i]
		result, err := k8s.ApplyResourceWithClient(r.Context(), k8s.ApplyResourceOptions{
			YAML:                    doc,
			Mode:                    mode,
			DryRun:                  dryRun,
			Force:                   force,
			ExpectedResourceVersion: reviewedResourceVersion,
			ExpectedResourceAbsent:  reviewed && reviewedResourceVersion == "",
		}, client)
		if err != nil {
			errMsg := err.Error()
			if len(docs) > 1 {
				errMsg = fmt.Sprintf("document %d: %s", i+1, errMsg)
			}
			if apierrors.IsConflict(err) || apierrors.IsAlreadyExists(err) {
				s.writeApplyResourceError(w, http.StatusConflict, errMsg, results, i, len(docs))
				return
			}
			if apierrors.IsForbidden(err) {
				s.writeApplyResourceError(w, http.StatusForbidden, errMsg, results, i, len(docs))
				return
			}
			if apierrors.IsNotFound(err) || errors.Is(err, k8score.ErrResourceNotFound) {
				s.writeApplyResourceError(w, http.StatusNotFound, errMsg, results, i, len(docs))
				return
			}
			if errors.Is(err, k8score.ErrDiscoveryIncomplete) {
				s.writeApplyResourceError(w, http.StatusServiceUnavailable, errMsg, results, i, len(docs))
				return
			}
			if apierrors.IsInvalid(err) || apierrors.IsBadRequest(err) || errors.Is(err, k8score.ErrUnsupportedAPIVersion) {
				s.writeApplyResourceError(w, http.StatusUnprocessableEntity, errMsg, results, i, len(docs))
				return
			}
			if errors.Is(err, resourceid.ErrInvalidAPIVersion) || errors.Is(err, k8score.ErrUnknownResourceKind) ||
				strings.Contains(err.Error(), "invalid YAML") || strings.Contains(err.Error(), "must include") {
				s.writeApplyResourceError(w, http.StatusBadRequest, errMsg, results, i, len(docs))
				return
			}
			log.Printf("[apply] Failed to apply resource: %v", err)
			s.writeApplyResourceError(w, http.StatusInternalServerError, errMsg, results, i, len(docs))
			return
		}
		auth.AuditLog(r, result.Namespace, result.Name)
		results = append(results, *result)
	}

	if len(results) == 0 {
		s.writeError(w, http.StatusBadRequest, "no valid YAML documents found")
		return
	}

	s.writeJSON(w, results)
}

// handleUpdateResource updates a Kubernetes resource from YAML
func (s *Server) handleUpdateResource(w http.ResponseWriter, r *http.Request) {
	kind := chi.URLParam(r, "kind")
	namespace := normalizeNamespaceParam(chi.URLParam(r, "namespace"))
	name := chi.URLParam(r, "name")

	// Read request body (YAML content)
	body, err := io.ReadAll(r.Body)
	if err != nil {
		s.writeError(w, http.StatusBadRequest, "failed to read request body")
		return
	}
	defer r.Body.Close()

	// Update the resource (use impersonated client when auth is enabled)
	auth.AuditLog(r, namespace, name)
	client, contextName := s.getDynamicClientSnapshotForRequest(r)
	if client == nil {
		s.writeError(w, http.StatusServiceUnavailable, "cluster client not available — check cluster connection")
		return
	}
	// The editor resubmits the full live manifest, so an unforced apply would
	// conflict on every field owned by Helm/Flux/Argo/a controller. Default to
	// force; the editor's checkbox sends force=false to opt out.
	force := r.URL.Query().Get("force") != "false"
	expectedResourceVersion := r.URL.Query().Get("resourceVersion")
	reviewedContext := r.URL.Query().Get("reviewedContext")
	if reviewedContext != "" && reviewedContext != contextName {
		s.writeError(w, http.StatusConflict, "cluster context changed after review; review the YAML again before saving")
		return
	}
	result, err := k8s.UpdateResourceWithClient(r.Context(), k8s.UpdateResourceOptions{
		Kind:                    kind,
		Namespace:               namespace,
		Name:                    name,
		YAML:                    string(body),
		Force:                   force,
		ExpectedResourceVersion: expectedResourceVersion,
	}, client)
	if err != nil {
		if apierrors.IsConflict(err) {
			s.writeError(w, http.StatusConflict, err.Error())
			return
		}
		if apierrors.IsNotFound(err) || errors.Is(err, k8score.ErrResourceNotFound) {
			s.writeError(w, http.StatusNotFound, err.Error())
			return
		}
		if apierrors.IsForbidden(err) {
			s.writeError(w, http.StatusForbidden, err.Error())
			return
		}
		if errors.Is(err, k8score.ErrDiscoveryIncomplete) {
			s.writeError(w, http.StatusServiceUnavailable, err.Error())
			return
		}
		if errors.Is(err, k8score.ErrUnsupportedAPIVersion) {
			s.writeError(w, http.StatusUnprocessableEntity, err.Error())
			return
		}
		if errors.Is(err, resourceid.ErrInvalidAPIVersion) || errors.Is(err, k8score.ErrUnknownResourceKind) {
			s.writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		if strings.Contains(err.Error(), "not found") {
			s.writeError(w, http.StatusNotFound, err.Error())
			return
		}
		if strings.Contains(err.Error(), "invalid YAML") || strings.Contains(err.Error(), "mismatch") {
			s.writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		s.writeError(w, http.StatusInternalServerError, err.Error())
		return
	}

	// A successful YAML update must not send other Secret keys back to the client.
	if result.GetAPIVersion() == "v1" && result.GetKind() == "Secret" {
		w.Header().Set("Cache-Control", "no-store")
		if data, ok := result.Object["data"].(map[string]any); ok {
			for key := range data {
				data[key] = nil
			}
		} else {
			delete(result.Object, "data")
		}
		delete(result.Object, "stringData")
		annotations := result.GetAnnotations()
		delete(annotations, "kubectl.kubernetes.io/last-applied-configuration")
		result.SetAnnotations(annotations)
	}
	s.writeJSON(w, result)
}

// deletePreconditionFailed is the API server's own message when a delete's UID
// or resourceVersion precondition doesn't match the stored object.
var deletePreconditionFailed = regexp.MustCompile(`Precondition failed: (UID|ResourceVersion) in precondition`)

// handleDeleteResource deletes a Kubernetes resource
func (s *Server) handleDeleteResource(w http.ResponseWriter, r *http.Request) {
	kind := chi.URLParam(r, "kind")
	namespace := normalizeNamespaceParam(chi.URLParam(r, "namespace"))
	name := chi.URLParam(r, "name")
	force := r.URL.Query().Get("force") == "true"
	group := r.URL.Query().Get("group")
	// Optional: delete only the object the caller reviewed (409 when it changed).
	uid, resourceVersion := r.URL.Query().Get("uid"), r.URL.Query().Get("resourceVersion")
	if force && (uid != "" || resourceVersion != "") {
		s.writeError(w, http.StatusBadRequest, "force cannot be combined with uid or resourceVersion")
		return
	}

	auth.AuditLog(r, namespace, name)
	if !s.requireConnectedForAction(w) {
		return
	}
	client := s.getDynamicClientForRequest(r)
	if client == nil {
		s.writeError(w, http.StatusServiceUnavailable, "cluster client not available — check cluster connection")
		return
	}
	result, err := k8s.DeleteResourceWithClient(r.Context(), k8s.DeleteResourceOptions{
		Kind:            kind,
		Group:           group,
		Namespace:       namespace,
		Name:            name,
		Force:           force,
		UID:             types.UID(uid),
		ResourceVersion: resourceVersion,
	}, client)
	if err != nil {
		if apierrors.IsNotFound(err) || errors.Is(err, k8score.ErrResourceNotFound) {
			s.writeError(w, http.StatusNotFound, err.Error())
			return
		}
		if apierrors.IsForbidden(err) {
			s.writeError(w, http.StatusForbidden, err.Error())
			return
		}
		if apierrors.IsConflict(err) {
			// A precondition the API server checked, not an admission webhook's 409.
			if (uid != "" || resourceVersion != "") && deletePreconditionFailed.MatchString(err.Error()) {
				s.writeError(w, http.StatusConflict, "it changed since you reviewed it, so it was not deleted; review it again")
				return
			}
			s.writeError(w, http.StatusConflict, err.Error())
			return
		}
		var status apierrors.APIStatus
		if errors.As(err, &status) && status.Status().Code >= 400 && status.Status().Code < 500 {
			s.writeError(w, int(status.Status().Code), err.Error())
			return
		}
		log.Printf("[delete] Failed to delete %s %s/%s (force=%v): %v", kind, namespace, name, force, err)
		s.writeError(w, http.StatusInternalServerError, err.Error())
		return
	}

	s.writeJSON(w, result)
}

// handleCascadeDeletePreview reads the root as the caller, then projects
// observed garbage collection and root GitOps cleanup from caller-scoped caches.
func (s *Server) handleCascadeDeletePreview(w http.ResponseWriter, r *http.Request) {
	if !s.requireConnected(w) {
		return
	}

	kind := normalizeKind(chi.URLParam(r, "kind"))
	namespace := chi.URLParam(r, "namespace")
	name := chi.URLParam(r, "name")
	group := r.URL.Query().Get("group")
	if namespace == "_" {
		namespace = ""
	}

	if failure := s.preflightResourceGet(r, kind, namespace, name, group); failure != nil {
		s.writeReadFailure(w, kind, failure, nil)
		return
	}
	client, _, operation, captureErr := k8s.DeletionClientSnapshot(r.Context())
	if captureErr != nil {
		s.writeError(w, http.StatusServiceUnavailable, captureErr.Error())
		return
	}
	if client == nil {
		s.writeError(w, http.StatusServiceUnavailable, "cluster client unavailable")
		return
	}
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	stop := context.AfterFunc(operation, cancel)
	defer stop()
	r = r.WithContext(ctx)
	discovery := k8s.BoundOrCurrent(r.Context()).Discovery()
	if discovery == nil {
		s.writeError(w, http.StatusServiceUnavailable, "resource discovery unavailable")
		return
	}
	gvr, found := discovery.GetGVRWithGroup(kind, group)
	if operation.Err() != nil {
		s.writeError(w, http.StatusServiceUnavailable, "cluster connection changed during deletion preview")
		return
	}
	if !found {
		s.writeError(w, http.StatusBadRequest, "unknown resource kind")
		return
	}
	obj, err := client.Resource(gvr).Namespace(namespace).Get(r.Context(), name, metav1.GetOptions{})
	if err != nil {
		switch {
		case operation.Err() != nil:
			s.writeError(w, http.StatusServiceUnavailable, "cluster connection changed during deletion preview")
		case apierrors.IsForbidden(err):
			s.writeError(w, http.StatusForbidden, err.Error())
		case apierrors.IsNotFound(err):
			s.writeError(w, http.StatusNotFound, err.Error())
		default:
			log.Printf("[delete-preview] Failed to read %s %s/%s: %v", sanitizeForLog(kind), sanitizeForLog(namespace), sanitizeForLog(name), err)
			s.writeError(w, http.StatusInternalServerError, err.Error())
		}
		return
	}
	preview := k8s.DeletionPreview(r.Context(), obj, operation, func(c *ownership.Catalog) ownership.Access { return s.ownershipAccess(r, c) })

	s.writeJSON(w, preview)
}

// Session management handlers

// SessionCounts returns counts of active sessions
type SessionCounts struct {
	PortForwards   int `json:"portForwards"`
	ExecSessions   int `json:"execSessions"`
	LocalTerminals int `json:"localTerminals"`
	Total          int `json:"total"`
}

func (s *Server) handleGetSessions(w http.ResponseWriter, r *http.Request) {
	servingID := k8s.ServingConnectionID()
	pf := s.portForwards.countForAdmission(servingID)
	exec := s.execSessions.countForAdmission(servingID)
	lt := GetLocalTermSessionCount()
	s.writeJSON(w, SessionCounts{
		PortForwards:   pf,
		ExecSessions:   exec,
		LocalTerminals: lt,
		Total:          pf + exec + lt,
	})
}

// Context switching handlers

func (s *Server) handleListContexts(w http.ResponseWriter, r *http.Request) {
	contexts, err := k8s.GetAvailableContexts()
	if err != nil {
		s.writeError(w, http.StatusInternalServerError, err.Error())
		return
	}

	s.writeJSON(w, contexts)
}

func (s *Server) beginUntrackedSwitch(w http.ResponseWriter) func() {
	release := s.contextSwitch.BeginUntracked()
	if release == nil {
		s.writeError(w, http.StatusConflict, "Another cluster switch is already in progress.")
	}
	return release
}

func (s *Server) handleSwitchContext(w http.ResponseWriter, r *http.Request) {
	if !s.requireConfigEditable(w, r) {
		return
	}
	name := chi.URLParam(r, "name")
	if name == "" {
		s.writeError(w, http.StatusBadRequest, "context name is required")
		return
	}

	// URL-decode the context name (handles special chars like : and / in AWS ARNs)
	decodedName, err := url.PathUnescape(name)
	if err != nil {
		s.writeError(w, http.StatusBadRequest, "invalid context name encoding")
		return
	}
	name = decodedName

	if k8s.IsInCluster() {
		s.writeError(w, http.StatusBadRequest, "cannot switch context when running in-cluster")
		return
	}
	if k8s.FixedTarget() {
		s.writeError(w, http.StatusBadRequest, "cannot switch context: this Radar reads one remote cluster, set at startup")
		return
	}

	query := r.URL.Query()
	if (query.Has("cancelSwitch") || query.Has("stopSwitch")) && s.configManagement() != "local" {
		s.writeError(w, http.StatusForbidden, "Tracked context switches are available on local Radar.")
		return
	}
	if id := query.Get("stopSwitch"); query.Has("stopSwitch") {
		if !s.contextSwitch.StopSwitch(id, name) {
			s.writeError(w, http.StatusConflict, "This switch can no longer be stopped.")
			return
		}
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if id := query.Get("cancelSwitch"); query.Has("cancelSwitch") {
		if !s.contextSwitch.Cancel(id, name) {
			s.writeError(w, http.StatusConflict, "This switch can no longer be cancelled.")
			return
		}
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if query.Get("track") == "1" && s.configManagement() == "local" {
		op, ok := s.contextSwitch.Start(name, countRefusedSwitch)
		if !ok {
			s.writeError(w, http.StatusConflict, "Another cluster switch is already in progress.")
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusAccepted)
		s.writeJSON(w, op)
		return
	}

	release := s.beginUntrackedSwitch(w)
	if release == nil {
		return
	}
	defer release()
	if err := k8s.PerformCheckedContextSwitch(r.Context(), name); err != nil {
		// A preflight rejection fails before any teardown — the current cluster is
		// still connected, so don't poison the global connection status.
		if errors.Is(err, k8s.ErrContextSwitchPreflight) {
			countRefusedSwitch(err)
			s.writeSwitchPreflightError(w, "", err)
			return
		}
		// Another switch or retry started while this one checked its target;
		// nothing was torn down on this request's behalf.
		if errors.Is(err, k8s.ErrReconnectSuperseded) {
			s.writeError(w, http.StatusConflict, err.Error())
			return
		}

		s.writeError(w, http.StatusInternalServerError, err.Error())
		return
	}

	// The optional info read can outlive the switch, especially if an exec
	// plugin blocks. Release admission first and discard any mixed-cluster read.
	var operation context.Context
	k8s.CaptureClusterReads(func() {
		if k8s.GetContextName() == name {
			operation = k8s.OperationContext()
		}
	})
	release()
	if operation != nil && operation.Err() == nil {
		if info, err := k8s.GetClusterInfo(r.Context()); err == nil && info.Context == name && operation.Err() == nil {
			s.writeJSON(w, info)
			return
		}
	}
	s.writeJSON(w, map[string]string{"status": "ok", "context": name})
}

// Connection status handlers (for graceful startup)

func (s *Server) handleConnectionStatus(w http.ResponseWriter, r *http.Request) {
	status := k8s.GetConnectionStatus()

	response := map[string]any{
		"state":           status.State,
		"context":         status.Context,
		"clusterName":     status.ClusterName,
		"error":           status.Error,
		"errorType":       status.ErrorType,
		"progressMessage": status.ProgressMsg,
		"disconnectedAt":  status.DisconnectedAt,
		// Lets the browser stand down its auto-retry for the whole auth-loss
		// episode, even when the live errorType flips to non-auth values.
		"authRecoveryOwed": k8s.RuntimeAuthRecoveryOwed(),
		"autoRetryStopped": status.AutoRetryStopped,
	}
	connectionIdentityFields(status, response)

	if op := s.contextSwitch.Snapshot(); op != nil {
		if op.Phase == "switching" && op.Target == status.Context && status.State == k8s.StateConnecting && status.ProgressMsg != "" {
			op.Progress = status.ProgressMsg
		}
		response["contextSwitch"] = op
	}
	// Context enumeration re-reads kubeconfig files (under the client write
	// lock in multi-file mode) — too expensive for the UI's perpetual
	// fallback poll, which opts out via ?contexts=0.
	if r.URL.Query().Get("contexts") != "0" {
		contexts, _ := k8s.GetAvailableContexts() // Always works (reads kubeconfig)
		response["contexts"] = contexts
	}
	// While the initial sync is running, expose per-kind readiness so the
	// frontend can render the app shell progressively instead of the splash.
	// GetSyncSnapshot is deliberately cheap (no lister walks) — this endpoint
	// is polled sub-second during the connecting phase.
	if status.State == k8s.StateConnecting {
		promoted, syncing := k8s.SnapshotCaches()
		if syncing != nil {
			response["syncStatus"] = syncing.GetSyncSnapshot()
		} else if promoted != nil {
			// Phase-1 done but later subsystems still initializing: keep the
			// progressive shell up (deferred kinds keep ticking) instead of
			// collapsing back to the splash until 'connected'.
			response["syncStatus"] = promoted.GetSyncSnapshot()
		}
	}

	s.writeJSON(w, response)
}

func (s *Server) handleConnectionRetry(w http.ResponseWriter, r *http.Request) {
	retryCtx, release := s.contextSwitch.BeginRetry()
	if release == nil {
		s.writeError(w, http.StatusConflict, "Another cluster switch is already in progress.")
		return
	}
	defer release()
	if k8s.GetContextName() == "" {
		s.writeError(w, http.StatusBadRequest, "no context configured")
		return
	}
	var err error
	if s.configManagement() == "local" && !k8s.IsInCluster() {
		err = k8s.RetryLocalConnection(retryCtx)
	} else {
		err = k8s.RetryCurrentConnection()
	}
	if err != nil {
		if errors.Is(err, k8s.ErrContextSwitchPreflight) {
			s.writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		if errors.Is(err, k8s.ErrReconnectSuperseded) {
			s.writeErrorCode(w, http.StatusConflict, "reconnect_superseded", err.Error())
			return
		}
		if errors.Is(err, k8s.ErrRetryAfterStop) {
			s.writeErrorCode(w, http.StatusConflict, "switch_stopped", "The cluster switch was stopped, so there is no connection to retry. Choose a cluster to connect.")
			return
		}
		errorType := k8s.ClassifyError(err)

		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusServiceUnavailable)
		if encodeErr := json.NewEncoder(w).Encode(map[string]string{"error": err.Error(), "errorType": errorType}); encodeErr != nil {
			log.Printf("Failed to encode connection retry error response: %v", encodeErr)
		}
		return
	}

	// RetryCurrentConnection published the connected status under the
	// context-operation lock; a second publish here would race a queued
	// operation's teardown.
	s.writeJSON(w, publishedStatus(k8s.GetConnectionStatus()))
}

// CAPI handlers

func (s *Server) handleCAPIClusterKubeconfig(w http.ResponseWriter, r *http.Request) {
	if !s.requireConnected(w) {
		return
	}

	ns := chi.URLParam(r, "ns")
	name := chi.URLParam(r, "name")
	if ns == "" || name == "" {
		s.writeError(w, http.StatusBadRequest, "namespace and name are required")
		return
	}

	client := s.getClientForRequest(r)
	if client == nil {
		s.writeError(w, http.StatusServiceUnavailable, "cluster client not available — check cluster connection")
		return
	}

	// CAPI stores workload cluster kubeconfig in a Secret named "{cluster-name}-kubeconfig"
	secretName := name + "-kubeconfig"
	if k8s.OwnSecretReadBlocked(auth.UserFromContext(r.Context())) {
		s.writeErrorCode(w, readStatusFor(readreason.RadarKindNotCollected), string(readreason.RadarKindNotCollected), fmt.Sprintf("Radar can't read kubeconfig Secret %q in namespace %q. %s.", secretName, ns, k8s.SecretCollectionDisabledMessage))
		return
	}
	secret, err := client.CoreV1().Secrets(ns).Get(r.Context(), secretName, metav1.GetOptions{})
	if err != nil {
		if apierrors.IsNotFound(err) || errors.Is(err, k8score.ErrResourceNotFound) {
			s.writeError(w, http.StatusNotFound, fmt.Sprintf("kubeconfig secret %q not found in namespace %q", secretName, ns))
			return
		}
		if _, status, ok := k8s.RadarRefusal(err); ok {
			s.writeError(w, status, err.Error())
			return
		}
		if apierrors.IsForbidden(err) {
			s.writeError(w, http.StatusForbidden, fmt.Sprintf("insufficient permissions to read kubeconfig secret in namespace %q", ns))
			return
		}
		log.Printf("[capi] Failed to get kubeconfig secret %s/%s: %v", ns, secretName, err)
		s.writeError(w, http.StatusInternalServerError, err.Error())
		return
	}

	// The kubeconfig is stored in the "value" key
	kubeconfigData, ok := secret.Data["value"]
	if !ok {
		s.writeError(w, http.StatusNotFound, "kubeconfig secret does not contain 'value' key")
		return
	}

	// Return as YAML download
	w.Header().Set("Content-Type", "application/x-yaml")
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", name+"-kubeconfig.yaml"))
	if _, err := w.Write(kubeconfigData); err != nil {
		log.Printf("[capi] Failed to write kubeconfig response for %s/%s: %v", ns, name, err)
	}
}

func (s *Server) handleCAPIClusterConnect(w http.ResponseWriter, r *http.Request) {
	if !s.requireConfigEditable(w, r) {
		return
	}
	release := s.beginUntrackedSwitch(w)
	if release == nil {
		return
	}
	defer release()
	if !s.requireConnected(w) {
		return
	}

	ns := chi.URLParam(r, "ns")
	name := chi.URLParam(r, "name")
	if ns == "" || name == "" {
		s.writeError(w, http.StatusBadRequest, "namespace and name are required")
		return
	}

	if k8s.IsInCluster() {
		s.writeError(w, http.StatusBadRequest, "cannot connect to workload cluster when running in-cluster")
		return
	}
	if k8s.FixedTarget() {
		s.writeError(w, http.StatusBadRequest, "cannot connect to a workload cluster: this Radar reads one remote cluster, set at startup")
		return
	}
	if k8s.UserTokenServerSet() {
		s.writeError(w, http.StatusBadRequest, k8s.ErrUserTokenServerPinsContext.Error())
		return
	}

	client, managementBinding := s.getClientSafetySnapshotForRequest(r)
	if client == nil {
		s.writeError(w, http.StatusServiceUnavailable, "cluster client not available — check cluster connection")
		return
	}
	// The snapshot reads the current clients: any switch since admission
	// changed the connection, so a snapshot that isn't the admitted one fails here.
	if !k8s.StillBound(r.Context()) {
		s.writeErrorCode(w, http.StatusConflict, errCodeContextChanged,
			"Nothing was changed: the cluster changed while connecting. Check the current cluster and try again.")
		return
	}

	// Fetch the kubeconfig Secret
	secretName := name + "-kubeconfig"
	if k8s.OwnSecretReadBlocked(auth.UserFromContext(r.Context())) {
		s.writeErrorCode(w, readStatusFor(readreason.RadarKindNotCollected), string(readreason.RadarKindNotCollected), fmt.Sprintf("Radar can't read kubeconfig Secret %q in namespace %q. %s.", secretName, ns, k8s.SecretCollectionDisabledMessage))
		return
	}
	secret, err := client.CoreV1().Secrets(ns).Get(r.Context(), secretName, metav1.GetOptions{})
	if err != nil {
		if apierrors.IsNotFound(err) || errors.Is(err, k8score.ErrResourceNotFound) {
			s.writeError(w, http.StatusNotFound, fmt.Sprintf("kubeconfig secret %q not found in namespace %q", secretName, ns))
			return
		}
		if _, status, ok := k8s.RadarRefusal(err); ok {
			s.writeError(w, status, err.Error())
			return
		}
		if apierrors.IsForbidden(err) {
			s.writeError(w, http.StatusForbidden, fmt.Sprintf("insufficient permissions to read kubeconfig secret in namespace %q", ns))
			return
		}
		log.Printf("[capi] Failed to get kubeconfig secret %s/%s: %v", ns, secretName, err)
		s.writeError(w, http.StatusInternalServerError, err.Error())
		return
	}

	kubeconfigData, ok := secret.Data["value"]
	if !ok {
		s.writeError(w, http.StatusNotFound, "kubeconfig secret does not contain 'value' key")
		return
	}

	// Parse the workload cluster kubeconfig
	newConfig, err := clientcmd.Load(kubeconfigData)
	if err != nil {
		log.Printf("[capi] Failed to parse kubeconfig from secret %s/%s: %v", ns, secretName, err)
		s.writeError(w, http.StatusInternalServerError, "failed to parse kubeconfig: "+err.Error())
		return
	}
	// Whoever can write this Secret controls the kubeconfig, but the client
	// runs here with the operator's credentials, so it must not run commands
	// or read local files.
	if reasons := k8s.UntrustedKubeconfigReasons(newConfig); len(reasons) > 0 {
		log.Printf("[capi] Refused kubeconfig from secret %s/%s: %s", ns, secretName, strings.Join(reasons, "; "))
		s.writeError(w, http.StatusUnprocessableEntity, fmt.Sprintf(
			"Not connected: the kubeconfig in Secret %s/%s would run a command or read a file on this computer (%s). Radar doesn't use those settings from a kubeconfig stored in the cluster. If you trust it, download it, check it and add it to your own kubeconfig.",
			ns, secretName, strings.Join(reasons, "; ")))
		return
	}

	// Determine the context name to use from the workload kubeconfig
	contextName := newConfig.CurrentContext
	if contextName == "" {
		// Use the first available context
		for ctxName := range newConfig.Contexts {
			contextName = ctxName
			break
		}
	}
	if contextName == "" {
		s.writeError(w, http.StatusBadRequest, "workload cluster kubeconfig contains no contexts")
		return
	}

	// Merge into the user's kubeconfig. The returned qualifiedName reflects
	// any disambiguation the registry had to do (e.g. if another file already
	// owned this context name). Always switch using the qualified name.
	safetyBinding := k8s.CAPIClusterSafetyBinding(managementBinding, ns, name)
	qualifiedName, mergedPath, created, err := k8s.MergeAndSwitchContext(kubeconfigData, contextName, safetyBinding)
	if err != nil {
		log.Printf("[capi] Failed to merge kubeconfig for cluster %s/%s: %v", ns, name, err)
		s.writeError(w, http.StatusInternalServerError, "failed to connect: "+err.Error())
		return
	}

	// CAPI connects keep the unchecked switch: the merged source is shared by
	// reconnects to the same workload cluster, and probing outside the switch
	// lock would let one request discard a source another just refreshed.
	if err := k8s.PerformContextSwitch(qualifiedName); err != nil {
		discarded := k8s.DiscardFailedMergedContext(mergedPath, created)
		if discarded {
			log.Printf("[capi] Discarded inactive kubeconfig after failed switch to %q", qualifiedName)
		}
		if errors.Is(err, k8s.ErrContextSwitchPreflight) {
			s.writeError(w, http.StatusBadRequest, "failed to switch context: "+err.Error())
			return
		}

		s.writeError(w, http.StatusInternalServerError, "failed to switch context: "+err.Error())
		return
	}

	// Use %q on user-influenced values (context name derived from an uploaded
	// kubeconfig YAML, temp path partly includes the system TMPDIR) so a
	// crafted context name can't inject forged log lines when Radar's stderr
	// is scraped by a log aggregator. CodeQL alert "Log entries created from
	// user input".
	log.Printf("[capi] Connected to workload cluster %s/%s (context: %q, kubeconfig: %q)", ns, name, qualifiedName, mergedPath)

	s.writeJSON(w, map[string]string{
		"status":  "connected",
		"context": qualifiedName,
	})
}

// Helper methods

// normalizeNilSlice turns a nil slice into an empty one. Nil slices serialize
// as "null", which breaks callers that expect an array. Shared with the
// printer-column envelope, where the slice is nested a level down and so never
// reaches writeJSON's own top-level check.
func normalizeNilSlice(data any) any {
	if data == nil || (reflect.TypeOf(data) != nil && reflect.TypeOf(data).Kind() == reflect.Slice && reflect.ValueOf(data).IsNil()) {
		return []any{}
	}
	return data
}

// Four slots bound idle retention to 64 MiB. A full pod list can grow the
// buffer to 16 MiB even though the encoded response is about half that size.
const jsonResponseRetainedCap = 16 << 20

var jsonResponseBuffers = make(chan *bytes.Buffer, 4)

// writeRedactedJSON hides the secrets in data, as MCP does in every result.
// keep is that of aicontext.RedactJSON.
func (s *Server) writeRedactedJSON(w http.ResponseWriter, data any, keep ...string) {
	// One item of a list at a time, as a copy of a whole list can be large.
	items, isList := data.([]any)
	if !isList {
		items = []any{normalizeNilSlice(data)}
	}
	var out bytes.Buffer
	if isList {
		out.WriteByte('[')
	}
	for i, item := range items {
		raw, err := json.Marshal(item)
		if err != nil {
			log.Printf("Failed to encode JSON response: %v", err)
			s.writeError(w, http.StatusInternalServerError, "failed to encode the response")
			return
		}
		if i > 0 {
			out.WriteByte(',')
		}
		out.Write(aicontext.RedactJSON(raw, keep...))
	}
	if isList {
		out.WriteByte(']')
	}
	out.WriteByte('\n')
	w.Header().Set("Content-Type", "application/json")
	if _, err := w.Write(out.Bytes()); err != nil {
		log.Printf("Failed to write JSON response: %v", err)
	}
}

func (s *Server) writeJSON(w http.ResponseWriter, data any) {
	w.Header().Set("Content-Type", "application/json")

	var buf *bytes.Buffer
	select {
	case buf = <-jsonResponseBuffers:
		buf.Reset()
	default:
		buf = new(bytes.Buffer)
	}
	defer func() {
		if buf.Cap() <= jsonResponseRetainedCap {
			select {
			case jsonResponseBuffers <- buf:
			default:
			}
		}
	}()

	if err := jsonv2.MarshalWrite(buf, normalizeNilSlice(data), json.DefaultOptionsV1()); err != nil {
		log.Printf("Failed to encode JSON response: %v", err)
		return
	}
	buf.WriteByte('\n')
	if _, err := w.Write(buf.Bytes()); err != nil {
		log.Printf("Failed to encode JSON response: %v", err)
	}
}

// writeSwitchPreflightError answers a context switch refused before any
// teardown. When the refusal was a failed reachability check it adds
// errorType, the connection screen's error vocabulary, so the UI can explain
// it in plain words while the person stays on their current cluster.
func (s *Server) writeSwitchPreflightError(w http.ResponseWriter, prefix string, err error) {
	var probeErr *k8s.ContextProbeError
	if !errors.As(err, &probeErr) {
		s.writeError(w, http.StatusBadRequest, prefix+err.Error())
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusBadRequest)
	if encodeErr := json.NewEncoder(w).Encode(map[string]string{
		"error":     prefix + probeErr.Error(),
		"errorType": probeErr.Classification(),
	}); encodeErr != nil {
		log.Printf("Failed to encode error response: %v", encodeErr)
	}
}

func (s *Server) writeError(w http.ResponseWriter, status int, message string) {
	s.writeErrorFields(w, status, message, map[string]string{})
}

func (s *Server) writeErrorFields(w http.ResponseWriter, status int, message string, fields map[string]string) {
	body := map[string]any{}
	for k, v := range fields {
		body[k] = v
	}
	body["error"] = message
	if k8s.IsUserTokenRequired(message) {
		status = http.StatusForbidden
		body["reason"] = pkgauth.UserTokenRequiredReason
	}
	if refusal, ok := k8s.ImpersonationRefusal(w, message); ok {
		status = refusal.Status
		if refusal.Code != "" {
			body["error_code"] = refusal.Code
		}
		if refusal.Need != nil {
			body["ceiling"] = refusal.Need
		}
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(body); err != nil {
		log.Printf("Failed to encode error response: %v", err)
	}
}

func (s *Server) writeApplyResourceError(w http.ResponseWriter, status int, message string, results []k8s.ApplyResourceResult, failedIndex, total int) {
	refusal, ok := k8s.ImpersonationRefusal(w, message)
	if ok {
		status = refusal.Status
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	payload := struct {
		Error       string                    `json:"error"`
		ErrorCode   string                    `json:"error_code,omitempty"`
		Ceiling     *pkgauth.CeilingNeed      `json:"ceiling,omitempty"`
		Results     []k8s.ApplyResourceResult `json:"results,omitempty"`
		FailedIndex int                       `json:"failedIndex"`
		Total       int                       `json:"total"`
	}{
		Error:       message,
		ErrorCode:   refusal.Code,
		Ceiling:     refusal.Need,
		Results:     results,
		FailedIndex: failedIndex,
		Total:       total,
	}
	if err := json.NewEncoder(w).Encode(payload); err != nil {
		log.Printf("Failed to encode apply error response: %v", err)
	}
}

// writeErrorCode is writeError plus a stable machine-readable `error_code`
// the frontend branches on (e.g. cloud_role_insufficient → "your role can't do
// this" instead of a generic auth failure).
func (s *Server) writeErrorCode(w http.ResponseWriter, status int, code, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(map[string]string{"error": message, "error_code": code}); err != nil {
		log.Printf("Failed to encode error response: %v", err)
	}
}

// writeTimelineStoreUnavailable answers a timeline read that found no store.
func (s *Server) writeTimelineStoreUnavailable(w http.ResponseWriter) {
	if reason := timeline.TimelineUnavailableReason(); reason != "" {
		s.writeTimelineDatabaseUnreachable(w, reason)
		return
	}
	s.writeError(w, http.StatusServiceUnavailable, "Timeline store not available")
}

// writeTimelineQueryError answers a timeline query that failed.
func (s *Server) writeTimelineQueryError(w http.ResponseWriter, err error) {
	if timeline.DatabaseUnreachable(err) {
		s.writeTimelineDatabaseUnreachable(w, err.Error())
		return
	}
	// A timeout alone can't tell a database that stopped answering from a slow
	// query. A short ping can: only the first fails it too.
	if errors.Is(err, context.DeadlineExceeded) {
		ctx, cancel := context.WithTimeout(context.Background(), timelineQueryPingTimeout)
		pingErr := timeline.Unavailable(ctx)
		cancel()
		if pingErr != nil {
			s.writeTimelineDatabaseUnreachable(w, pingErr.Error())
			return
		}
	}
	s.writeError(w, http.StatusInternalServerError, err.Error())
}

// timelineQueryPingTimeout bounds the check a timed-out timeline query makes
// before answering, so the reply is not held much past the timeout itself.
const timelineQueryPingTimeout = 2 * time.Second

// writeTimelineDatabaseUnreachable is the one answer for a PostgreSQL database
// Radar can't connect to, whether it never answered at startup or went away later,
// so the page says the same thing in both cases. `detail` is the driver's error
// with the password already redacted, for the operator to act on.
func (s *Server) writeTimelineDatabaseUnreachable(w http.ResponseWriter, detail string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusServiceUnavailable)
	payload := map[string]string{
		"error":      "Timeline history is unavailable because Radar can't connect to its PostgreSQL database. Radar keeps retrying. Its logs have the details: search them for [timeline].",
		"error_code": "timeline_database_unreachable",
		"detail":     detail,
	}
	if err := json.NewEncoder(w).Encode(payload); err != nil {
		log.Printf("Failed to encode error response: %v", err)
	}
}

// requireCloudRole gates a handler for one of Radar's own features (config,
// settings, integrations) on the caller's Cloud role tier. Returns true if the
// request should proceed.
//
// Outside Cloud, callers with no Cloud role (OSS, OIDC) bypass the gate —
// radar OSS keeps using only K8s RBAC for authz, so the single-user laptop
// case is never 403'd out of its own config. Under Cloud, a caller with no
// tier is denied, and a tier below `min` returns 403 with
// error_code=cloud_role_insufficient.
func (s *Server) requireCloudRole(w http.ResponseWriter, r *http.Request, min auth.CloudRole, opName string) bool {
	role := auth.CloudRoleFromContext(r.Context())
	username := "unknown"
	if u := auth.UserFromContext(r.Context()); u != nil {
		username = u.Username
	}
	// The no-role bypass exists for OSS, where no Cloud roles exist. Under
	// Cloud every person carries a tier, so a caller without one is a
	// synthetic identity (radar:system) and must not reach Radar's own config.
	if role == auth.RoleNone && cloudMode() {
		log.Printf("[settings] Denied %s for %q: no Radar Cloud role on a Cloud request: %q", opName, username, r.URL.Path)
		s.writeErrorCode(w, http.StatusForbidden, auth.ErrCodeCloudRoleInsufficient,
			"This request has no Radar Cloud role, so it cannot "+opName+".")
		return false
	}
	if role.AtLeast(min) {
		return true
	}
	log.Printf("[settings] Cloud role %q denied %s for user %q (need at least %q): %q", role, opName, username, min, r.URL.Path)
	s.writeErrorCode(w, http.StatusForbidden, auth.ErrCodeCloudRoleInsufficient,
		"Your Radar Cloud role ("+role.String()+") cannot "+opName+". Requires "+string(min)+" or higher.")
	return false
}

// requireHelmSourceConfigWrite gates the registered OCI chart sources. They are
// shared Radar configuration that upgrade discovery resolves against, so they
// take the owner gate rather than the caller's cluster RBAC.
func (s *Server) requireHelmSourceConfigWrite(w http.ResponseWriter, r *http.Request) bool {
	return s.requireConfigEditable(w, r) && s.requireCloudRole(w, r, auth.RoleOwner, "manage Helm chart sources")
}

// requireConnected returns false and writes a 503 error if not connected to cluster.
// Use at the start of handlers that require an active cluster connection.
func (s *Server) requireConnected(w http.ResponseWriter) bool {
	if !k8s.IsConnected() {
		s.writeNotConnected(w)
		return false
	}
	return true
}

// writeNotConnected answers a request that needs the cluster while none is
// available. During the connecting phase the 503 carries cluster_connecting so
// the frontend keeps the surface in a loading state ("still loading") instead
// of declaring a healthy, still-syncing cluster unavailable.
func (s *Server) writeNotConnected(w http.ResponseWriter) {
	markClusterNotConnected(w)
	if k8s.GetConnectionStatus().State == k8s.StateConnecting {
		s.writeErrorCode(w, http.StatusServiceUnavailable, "cluster_connecting", "Cluster is still connecting, please retry shortly")
		return
	}
	s.writeError(w, http.StatusServiceUnavailable, "Not connected to cluster")
}

// Auth handlers and helpers

func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request) {
	for _, c := range auth.ClearSessionCookie(r) {
		http.SetCookie(w, c)
	}
	if s.authConfig.Mode == "proxy" {
		for _, c := range auth.ClearProxyCookies(r, s.authConfig.ProxyLogoutCookies, s.basePath) {
			http.SetCookie(w, c)
		}
	}
	w.Header().Set("Content-Type", "application/json")
	resp := map[string]string{"status": "logged out"}
	// Clearing Radar's cookie alone doesn't switch users: the proxy
	// re-injects the identity header on the next request. Redirect to the
	// proxy's sign-out URL so the upstream session is torn down too.
	if s.authConfig.ProxyLogoutURL != "" {
		resp["redirectTo"] = s.authConfig.ProxyLogoutURL
	}
	json.NewEncoder(w).Encode(resp)
}

func (s *Server) handleAuthMe(w http.ResponseWriter, r *http.Request) {
	resp := map[string]any{
		"authEnabled": s.authConfig.Enabled(),
		"authMode":    s.authConfig.Mode,
	}
	// Tells the frontend whether proxy-mode logout can tear down the upstream
	// session (vs only clearing Radar's cookie), so it can warn the user.
	if s.authConfig.Mode == "proxy" {
		resp["proxyLogoutConfigured"] = s.authConfig.ProxyLogoutURL != "" || len(s.authConfig.ProxyLogoutCookies) > 0
	}
	if user := auth.UserFromContext(r.Context()); user != nil {
		resp["username"] = user.Username
		resp["groups"] = user.Groups
		// Pre-compute the Cloud role so the frontend doesn't have to
		// re-parse `cloud:<tier>` group prefixes. Empty string means
		// "not running under Cloud" (OSS deploy or no role group).
		if role := auth.CloudRoleFromContext(r.Context()); role != auth.RoleNone {
			resp["cloudRole"] = string(role)
		}
		// Lets the shell explain an empty cluster: every read is filtered to
		// the user's namespaces, so a user bound to none sees empty lists that
		// look like a cluster with nothing in it. Reported only from a
		// discovery that succeeded (the cached entry): before the cluster
		// connects, or when a SAR errors, discovery fails closed to "none"
		// without caching, and that is not a statement about the user's RBAC.
		// App startup waits on this endpoint and discovery costs a SAR or two
		// per namespace, so a plain call reads the cache only. The banner asks
		// with ?check=namespaces once content has loaded and on each re-check,
		// which runs discovery so an expired cache entry can't make the banner
		// vanish while the user still has no access.
		if k8s.IsConnected() {
			if r.URL.Query().Get("check") == "namespaces" {
				s.getUserNamespaces(r, nil)
			}
			if perms := k8s.PermissionCacheFor(r.Context(), s.permCache).Get(user.Username, user.Groups); perms != nil {
				resp["noNamespaceAccess"] = readscope.NoNamespaceAccess(auth.FilterNamespacesForUser(nil, user, perms))
			}
		}
	}
	s.writeJSON(w, resp)
}

// getDynamicClientForRequest returns an impersonated dynamic client when auth is enabled,
// or the shared client when auth is disabled. Returns nil if impersonation fails
// (never falls back to the ServiceAccount client). Callers must handle nil.
func (s *Server) getDynamicClientForRequest(r *http.Request) dynamic.Interface {
	client, _ := s.getDynamicClientSnapshotForRequest(r)
	return client
}

func (s *Server) getDynamicClientSnapshotForRequest(r *http.Request) (dynamic.Interface, string) {
	ctx := k8s.CaptureConnection(r.Context())
	conn := k8s.BoundOrCurrent(ctx)
	return k8s.DynamicClientFromContext(ctx), k8s.TimelineClusterContext(conn.ContextName())
}

// getConfigForRequest returns an impersonated REST config when auth is enabled,
// or the shared config when auth is disabled. Returns nil if impersonation fails
// (never falls back to the ServiceAccount config). Callers must handle nil.
func (s *Server) getConfigForRequest(r *http.Request) *rest.Config {
	config, _ := s.getConfigSnapshotForRequest(r)
	return config
}

func (s *Server) getConfigSnapshotForRequest(r *http.Request) (*rest.Config, string) {
	ctx := k8s.CaptureConnection(r.Context())
	conn := k8s.BoundOrCurrent(ctx)
	return k8s.ConfigFromContext(ctx), k8s.TimelineClusterContext(conn.ContextName())
}

// getClientForRequest returns an impersonated typed client when auth is enabled,
// or the shared client when auth is disabled. Returns nil if impersonation fails
// (never falls back to the ServiceAccount client). Callers must handle nil.
func (s *Server) getClientForRequest(r *http.Request) kubernetes.Interface {
	return k8s.ClientFromContext(r.Context())
}

func (s *Server) getClientSafetySnapshotForRequest(r *http.Request) (kubernetes.Interface, string) {
	ctx := k8s.CaptureConnection(r.Context())
	conn := k8s.BoundOrCurrent(ctx)
	return k8s.ClientFromContext(ctx), conn.ContextBinding()
}

func currentPermissionConnection() string {
	return strconv.FormatUint(k8s.Current().ClientGeneration(), 10)
}

// getUserNamespaces returns namespace filtering for the current user.
// When auth is disabled, returns the requested namespaces unchanged.
// When auth is enabled, intersects with the user's allowed namespaces.
func (s *Server) getUserNamespaces(r *http.Request, requested []string) []string {
	namespaces, _ := s.getUserNamespacesWithStatus(r, requested)
	return namespaces
}

// getUserNamespacesWithStatus is getUserNamespaces plus whether the result is
// a fail-closed empty set because namespace discovery errored, rather than the
// user genuinely having no access.
func (s *Server) getUserNamespacesWithStatus(r *http.Request, requested []string) (namespaces []string, discoveryFailed bool) {
	user := auth.UserFromContext(r.Context())
	if user == nil || s.permCache == nil {
		return requested, false
	}

	perms := k8s.PermissionCacheFor(r.Context(), s.permCache).Get(user.Username, user.Groups)
	if perms != nil {
		log.Printf("[auth] Using cached permissions for %s: allowed=%v", user.Username, perms.AllowedNamespaces == nil)
	}
	if perms == nil {
		log.Printf("[auth] No cached permissions for %s — discovering namespaces", user.Username)
		// Discover namespaces synchronously on first request
		conn := k8s.BoundOrCurrent(r.Context())
		client, generation := conn.Client(), conn.ClientGeneration()
		if client == nil {
			log.Printf("[auth] K8s client not available for namespace discovery (user=%s) — denying access", k8s.SanitizeForLog(user.Username))
			return []string{}, true // fail-closed: cannot verify permissions
		}
		var ok bool
		perms, ok = k8s.PermissionCacheFor(r.Context(), s.permCache).Resolve(r.Context(), user.Username, user.Groups, strconv.FormatUint(generation, 10), func(ctx context.Context) *auth.UserPermissions {
			return discoverUserPermissions(ctx, client, user)
		})
		if !ok {
			return []string{}, true // fail-closed: no access on discovery error
		}
	}

	return auth.FilterNamespacesForUser(requested, user, perms), false
}

// discoverUserPermissions computes the user's namespace access on client, or
// returns nil when discovery fails.
func discoverUserPermissions(ctx context.Context, client *kubernetes.Clientset, user *auth.User) *auth.UserPermissions {
	var allNamespaces []string
	if cache := k8s.BoundOrCurrent(ctx).ResourceCache(); cache != nil {
		if nsLister := cache.Namespaces(); nsLister != nil {
			nsList, _ := nsLister.List(labels.Everything())
			for _, ns := range nsList {
				allNamespaces = append(allNamespaces, ns.Name)
			}
		}
	}
	// Fallback for namespace-scoped SAs: when the cluster-wide namespace
	// informer is unavailable (SA lacks list-namespaces RBAC), the lister
	// is empty and DiscoverNamespaces' per-namespace SAR loop has nothing
	// to iterate — every non-admin user gets [] even when they have RBAC
	// on the SA's bound namespace. Seed candidates from the kubeconfig
	// context / --namespace fallback so those users get surfaced.
	if len(allNamespaces) == 0 {
		if accessible, _ := k8s.GetAccessibleNamespaces(ctx); len(accessible) > 0 {
			allNamespaces = accessible
		}
	}

	allowed, err := auth.DiscoverNamespaces(ctx, client, user.Username, user.Groups, allNamespaces)
	if err != nil {
		log.Printf("[auth] Failed to discover namespaces for %s: %v — denying access (fail-closed)", k8s.SanitizeForLog(user.Username), err)
		return nil
	}

	log.Printf("[auth] DiscoverNamespaces result for %s: allowed=%v (nil=all, []=none)", user.Username, allowed)
	return &auth.UserPermissions{AllowedNamespaces: allowed}
}

// handleSSE wraps the SSEBroadcaster's HandleSSE with per-user namespace filtering.
func (s *Server) handleSSE(w http.ResponseWriter, r *http.Request) {
	// SSE is usually opened without an explicit namespace filter so the
	// frontend can keep one all-namespace stream and filter topology/events
	// locally. Do not fall back to the saved namespace picker here; only
	// server-filter when the request explicitly asks for it (large-cluster
	// mode), while still intersecting with RBAC for authenticated users.
	namespaces := parseNamespaces(r.URL.Query())
	if namespaces == nil {
		namespaces = s.getUserNamespaces(r, nil)
	} else {
		namespaces = s.getUserNamespaces(r, namespaces)
	}
	// Re-encode filtered namespaces back into query params for the broadcaster
	q := r.URL.Query()
	q.Del("namespace")
	q.Del("namespaces")
	if namespaces != nil {
		if len(namespaces) == 0 {
			// User has no namespace access — use impossible filter to block all events
			q.Set("namespaces", "__no_access__")
		} else {
			q.Set("namespaces", strings.Join(namespaces, ","))
		}
	}
	r.URL.RawQuery = q.Encode()
	// Cluster-scoped topology kinds (Nodes, PV, StorageClass, NodePool, …) have
	// no namespace to filter on, so strip the ones this user can't list — the
	// same gate the REST /api/topology handler applies. Resolved here (the
	// request is available) and threaded through so the broadcast loop never
	// runs a SAR.
	deny := s.deniedClusterScopedTopoKinds(r)
	// Namespace objects are cluster-scoped too (a Namespace k8s_event carries
	// namespace=""), but Namespace is deliberately not in the topology table.
	// Deny its change frames when the user can't list namespaces, so a
	// namespace-restricted user doesn't learn namespace names via SSE.
	if !s.canRead(r, "", "namespaces", "", "list") {
		if deny == nil {
			deny = map[topology.NodeKind]bool{}
		}
		deny[topology.KindNamespace] = true
	}
	// Per-kind authorizer for change (k8s_event) frames, bound to this request's
	// user + context so the broadcast goroutine can SAR-gate diff-bearing frames
	// without a request. Prime the permission cache once here (the request is
	// available) so the closure's canReadUser calls hit the memo. When auth is
	// off, UserFromContext is nil and canReadUser short-circuits to allow.
	user := auth.UserFromContext(r.Context())
	if user != nil && s.permCache != nil && k8s.PermissionCacheFor(r.Context(), s.permCache).Get(user.Username, user.Groups) == nil {
		_ = s.getUserNamespaces(r, []string{})
	}
	s.broadcaster.handleSSEWithAuthorizer(w, r, deny, s.newSSEClientAuthorizer(r.Context(), user))
}

const (
	// sseChangeAuthTTL bounds how long an SSE client's per-frame authorization
	// decision is cached before re-checking, so a revoked grant propagates within
	// the window (matching the REST permission cache's cadence).
	sseChangeAuthTTL = 2 * time.Minute
	// sseChangeAuthSARTimeout caps a single authorization SAR issued from the
	// broadcast goroutine, so one hung apiserver call can't stall broadcasts.
	sseChangeAuthSARTimeout = 5 * time.Second
	// sseChangeAuthNegativeTTL caps how long a transient SAR failure (apiserver
	// unreachable, error, or timeout) is remembered as a fail-closed deny. Short
	// so a momentary blip clears within seconds, but non-zero so a degraded
	// apiserver doesn't re-pay the SAR timeout on every frame for the same tuple
	// in the single broadcast goroutine.
	sseChangeAuthNegativeTTL = 10 * time.Second
	// sseChangeAuthMemoCap bounds one connection's authorization memo. Past it,
	// expired entries are swept before the next insert so a long-lived
	// all-namespace stream can't accumulate them without bound. Soft: a
	// legitimately large live working set may exceed it.
	sseChangeAuthMemoCap = 8192
)

// accessReviewTimeout caps a review shared by the callers asking the same
// question at once; each caller still stops waiting when its own request ends.
var accessReviewTimeout = 10 * time.Second

// newSSEClientAuthorizer returns the per-kind authorizer for one SSE client's
// change frames, backed by a stream-lived memo. Without it, every qualifying
// frame would run an uncached SubjectAccessReview serially in the single
// broadcast goroutine, stalling every client; the memo's TTL still lets RBAC
// changes through, and the bounded SAR context stops a hung apiserver call from
// wedging the loop. The memo keys on the serving admission's ID because a
// stream survives switches and a reconnect can reuse the same context name.
// When nothing is serving, it denies without memoizing. A nil user is a
// passthrough.
func (s *Server) newSSEClientAuthorizer(ctx context.Context, user *auth.User) sseClientAuthorizer {
	if user == nil || s.permCache == nil {
		allowAll := func(_, _, _, _ string) bool { return true }
		allowAllCached := func(_, _, _, _ string) (bool, bool) { return true, true }
		return sseClientAuthorizer{
			Authorize:       allowAll,
			AuthorizeCached: allowAllCached,
		}
	}

	lookupCached := func(group, resource, namespace, verb string) (bool, bool) {
		adm, ok := k8s.ServingAdmission()
		if !ok {
			return false, false
		}
		pc := k8s.PermissionCacheFor(k8s.WithConnection(ctx, adm.Connection()), s.permCache)
		perms := pc.Get(user.Username, user.Groups)
		if perms == nil {
			return false, false
		}
		return perms.CanI(verb, group, resource, namespace)
	}

	cachedReportChecker := k8s.ReportAccessChecker{Cached: lookupCached}

	base := func(group, resource, namespace, verb string) (bool, bool) {
		switch {
		case group == sveltos.ConfigGroup && resource == "clusterreports" && (verb == "get" || verb == "list" || verb == "watch"):
			if d, ok := k8s.EvaluateClusterReportExistenceCached(cachedReportChecker, namespace, verb); ok {
				return d.Allowed(), true
			}
			return false, false
		default:
			sarCtx, cancel := context.WithTimeout(ctx, sseChangeAuthSARTimeout)
			defer cancel()
			return s.canReadUserSAR(sarCtx, user, group, resource, namespace, verb)
		}
	}
	cachedBase := func(group, resource, namespace, verb string) (bool, bool) {
		if group == sveltos.ConfigGroup && resource == "clusterreports" && (verb == "get" || verb == "list" || verb == "watch") {
			if d, ok := k8s.EvaluateClusterReportExistenceCached(cachedReportChecker, namespace, verb); ok {
				return d.Allowed(), true
			}
		}
		return false, false
	}

	authz, authzCached := memoizedAuthorizerPair(base, cachedBase, sseChangeAuthTTL, sseChangeAuthNegativeTTL, sseChangeAuthMemoCap, k8s.ServingConnectionID, time.Now)
	return sseClientAuthorizer{
		Authorize:       authz,
		AuthorizeCached: authzCached,
	}
}

// authMemoEntry is one cached authorization decision in an SSE connection's memo.
type authMemoEntry struct {
	allowed bool
	expires time.Time
}

// sweepExpiredAuthMemo deletes every entry whose TTL has elapsed as of now,
// reclaiming space in a long-lived connection's authorization memo, and returns
// the number removed. The caller holds the memo's lock.
func sweepExpiredAuthMemo(memo map[string]authMemoEntry, now time.Time) int {
	removed := 0
	for k, e := range memo {
		if !now.Before(e.expires) {
			delete(memo, k)
			removed++
		}
	}
	return removed
}

// memoizedAuthorizerPair wraps an authorization predicate with a per-(admission, verb,
// group, resource, namespace) TTL memo so repeated lookups don't re-issue the
// SAR. If admissionID is provided, an empty ID denies without a review or a
// memo entry. base returns (allowed, authoritative):
//
//   - An authoritative allow/deny is cached for the full ttl.
//   - A non-authoritative result (transient SAR failure: no client, error, or
//     timeout) is a fail-closed deny cached only for the short negativeTTL — long
//     enough that a degraded apiserver doesn't re-pay the SAR timeout on every
//     frame for the same tuple in the single broadcast goroutine, short enough
//     that a momentary blip can't deny a readable tuple for the whole ttl.
//   - If the admission changes while base() is in flight, the frame fails
//     closed and nothing is cached, so the next frame re-evaluates cleanly.
//
// maxEntries soft-bounds the memo: past it, expired entries are swept (time-gated
// so a large live working set doesn't trigger an O(n) sweep every frame) before
// the next insert. admissionID and now are injectable for tests.
func memoizedAuthorizerPair(
	base func(group, resource, namespace, verb string) (allowed, authoritative bool),
	cachedBase func(group, resource, namespace, verb string) (allowed, hit bool),
	ttl, negativeTTL time.Duration,
	maxEntries int,
	admissionID func() string,
	now func() time.Time,
) (func(group, resource, namespace, verb string) bool, func(group, resource, namespace, verb string) (bool, bool)) {
	var mu sync.Mutex
	memo := make(map[string]authMemoEntry)
	var lastSweep time.Time

	storeMemo := func(key string, t time.Time, allowed, authoritative bool) {
		expiry := ttl
		if !authoritative {
			expiry = negativeTTL
		}
		expires := t.Add(expiry)
		mu.Lock()
		if maxEntries > 0 && len(memo) >= maxEntries && (lastSweep.IsZero() || t.Sub(lastSweep) >= negativeTTL) {
			sweepExpiredAuthMemo(memo, t)
			lastSweep = t
		}
		memo[key] = authMemoEntry{allowed: allowed, expires: expires}
		mu.Unlock()
	}

	authorizeCached := func(group, resource, namespace, verb string) (bool, bool) {
		id := ""
		if admissionID != nil {
			id = admissionID()
			if id == "" {
				return false, true
			}
		}
		key := id + "\x00" + verb + "\x00" + group + "\x00" + resource + "\x00" + namespace
		t := now()

		mu.Lock()
		if e, ok := memo[key]; ok && t.Before(e.expires) {
			mu.Unlock()
			return e.allowed, true
		}
		mu.Unlock()

		if cachedBase == nil {
			return false, false
		}
		allowed, hit := cachedBase(group, resource, namespace, verb)
		if !hit {
			return false, false
		}
		if admissionID != nil && admissionID() != id {
			return false, true
		}
		storeMemo(key, t, allowed, true)
		return allowed, true
	}

	authorize := func(group, resource, namespace, verb string) bool {
		id := ""
		if admissionID != nil {
			id = admissionID()
			if id == "" {
				return false
			}
		}
		key := id + "\x00" + verb + "\x00" + group + "\x00" + resource + "\x00" + namespace
		t := now()

		mu.Lock()
		if e, ok := memo[key]; ok && t.Before(e.expires) {
			mu.Unlock()
			return e.allowed
		}
		mu.Unlock()

		allowed, authoritative := base(group, resource, namespace, verb)

		if admissionID != nil && admissionID() != id {
			return false
		}

		storeMemo(key, t, allowed, authoritative)
		return allowed
	}
	return authorize, authorizeCached
}

// Settings handlers

// cloudMode reports whether Radar is running under Radar Cloud. Reads
// the resolved deployment mode from internal/cloud (which normalizes
// the RADAR_CLOUD_MODE env var via strconv.ParseBool, so common typos
// like "True" / "1" don't silently degrade to OSS mode). When true,
// user-scoped settings fields (theme, pinnedKinds) are owned by
// Cloud's user_preferences table — not settings.json — because a
// single in-cluster Radar is shared across every Cloud user of the
// cluster and can't meaningfully store per-user state.
func cloudMode() bool {
	return cloud.Mode()
}

// deploymentMode resolves the deployment topology that the frontend
// branches on. Cloud beats in-cluster (Cloud is in-cluster + tunnel,
// but the user-visible behavior is the cloud-tunnel half), and
// in-cluster comes from kubeconfig bootstrap setting context name to
// the literal "in-cluster" sentinel.
func deploymentMode() k8s.DeploymentMode {
	if cloudMode() {
		return k8s.DeploymentModeCloud
	}
	if k8s.IsInCluster() || k8s.GetKubeconfigSummary().Mode == "in-cluster" {
		return k8s.DeploymentModeInCluster
	}
	return k8s.DeploymentModeLocal
}

func (s *Server) handleGetSettings(w http.ResponseWriter, r *http.Request) {
	if s.configManagement() == "operator" {
		s.writeJSON(w, map[string]any{"preferenceStorage": "browser"})
		return
	}
	loaded := settings.Load()
	// Desktop's own state: on a shared instance this would hand every viewer
	// the cluster name from whenever this $HOME last ran the Desktop app.
	loaded.LastDesktopContext = nil
	if cloudMode() {
		// Strip user-scoped fields — Cloud's intercept layer fills them from
		// user_preferences. Audit stays because it's cluster-shared policy.
		loaded.Theme = ""
		loaded.PinnedKinds = nil
	}
	s.writeJSON(w, loaded)
}

func (s *Server) handlePutSettings(w http.ResponseWriter, r *http.Request) {
	if !s.requireConfigEditable(w, r) {
		return
	}
	var patch settings.Settings
	if err := json.NewDecoder(r.Body).Decode(&patch); err != nil {
		s.writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	// Under cloud mode, reject writes to user-scoped fields. Cloud's
	// intercept layer splits the PUT before forwarding — this is a
	// defense-in-depth check so a raw call that bypasses the intercept
	// doesn't silently succeed and cause a cluster-shared settings.json
	// to get mutated by one user.
	if cloudMode() && (patch.Theme != "" || patch.PinnedKinds != nil) {
		s.writeError(w, http.StatusBadRequest, "theme and pinnedKinds are managed by Radar Cloud; use /api/preferences instead")
		return
	}
	result, err := settings.Update(func(current *settings.Settings) {
		if patch.Theme != "" {
			current.Theme = patch.Theme
		}
		if patch.PinnedKinds != nil {
			current.PinnedKinds = patch.PinnedKinds
		}
	})
	if err != nil {
		log.Printf("[settings] Failed to save settings: %v", err)
		s.writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	// The response echoes the merged struct — same reason as handleGetSettings.
	result.LastDesktopContext = nil
	if cloudMode() {
		result.Theme = ""
		result.PinnedKinds = nil
	}
	s.writeJSON(w, result)
}

// Config handlers (persistent startup configuration)

// configResponse bundles the on-disk config file with the effective startup
// config so the UI can show "currently running" hints for values that differ.
type configResponse struct {
	IntegrationProfiles map[config.Integration]connections.ProfileView `json:"integrationProfiles,omitempty"`
	Management          string                                         `json:"management"`
	File                config.Config                                  `json:"file"`
	Effective           config.Config                                  `json:"effective"`
	IsDesktop           bool                                           `json:"isDesktop"`
	// OpenCostManaged tells Settings that an explicit startup flag owns the
	// running value even when the persisted file changes.
	OpenCostManaged bool `json:"openCostCurrencyManaged,omitempty"`
	// PrometheusHeaderKeys lists the configured Prometheus header names so the UI
	// can show what's set without ever receiving the (secret) values.
	PrometheusHeaderKeys     []string `json:"prometheusHeaderKeys,omitempty"`
	PrometheusServerManaged  bool     `json:"prometheusServerManaged"`
	PrometheusHeadersManaged bool     `json:"prometheusHeadersManaged"`
	PrometheusURLFromFlag    bool     `json:"prometheusUrlFromFlag"`
	// ArgoCDTokenSet tells the UI a token is configured without exposing it.
	ArgoCDTokenSet     bool   `json:"argoCdTokenSet,omitempty"`
	KubecostAPIKeySet  bool   `json:"kubecostApiKeySet,omitempty"`
	KubecostEnvManaged bool   `json:"kubecostEnvManaged,omitempty"`
	KubecostEnvError   string `json:"kubecostEnvError,omitempty"`
	// ArgoCDEnvManaged marks the integration as provisioned from the environment
	// (RADAR_ARGOCD_TOKEN / _TOKEN_FILE) — the UI renders it read-only, since the
	// PUT handler refuses changes to a declaratively-configured integration.
	ArgoCDEnvManaged bool `json:"argoCdEnvManaged,omitempty"`
	// ArgoCDEnvError is set when environment provisioning was attempted but failed
	// (bad token file, invalid URL, …) — the read-only card shows the reason so a
	// misconfigured declarative credential isn't invisible behind one startup log.
	ArgoCDEnvError string `json:"argoCdEnvError,omitempty"`
	// ArgoCDCLISession is the detected Argo CD CLI login (server + user, no
	// token), so the UI can offer "use your CLI session" only when it will work.
	ArgoCDCLISession *argoapi.CLISession `json:"argoCdCliSession,omitempty"`
}

// handleGetConfig returns the on-disk config file alongside the effective startup config.
// PrometheusHeaders are redacted — they may contain Bearer tokens / tenant IDs and the
// diagnostics endpoint already masks them as a presence bool.
func (s *Server) handleGetConfig(w http.ResponseWriter, r *http.Request) {
	if s.configManagement() == "operator" {
		s.handleGetOperatorConfig(w, r)
		return
	}
	file := config.Load()
	normalizedCurrency, err := config.NormalizeOpenCostCurrency(file.OpenCostCurrency)
	if err != nil {
		normalizedCurrency = ""
	}
	file.OpenCostCurrency = normalizedCurrency
	integrationSettings := s.integrationRuntime.Settings()
	currentURL, currentHeaders := integrationSettings.Metrics.URL, integrationSettings.Metrics.Headers
	headerKeys := make([]string, 0, len(currentHeaders))
	for k := range currentHeaders {
		headerKeys = append(headerKeys, k)
	}
	sort.Strings(headerKeys)
	file.PrometheusHeaders = nil
	kubecostAPIKeySet := file.KubecostAPIKey != ""
	file.KubecostAPIKey = ""
	kubecostEnvManaged := integrationSettings.CostEnv
	kubecostEnvError := integrationErrorText(integrationSettings.CostError)
	if kubecostEnvManaged {
		effectiveCost := integrationSettings.Cost
		file.CostSource = string(effectiveCost.Source)
		file.KubecostURL = effectiveCost.URL
		file.KubecostClusterID = effectiveCost.ClusterID
		file.KubecostAPIKeyContext = effectiveCost.APIKeyContext
		file.KubecostClusterIDContext = effectiveCost.ClusterIDContext
		kubecostAPIKeySet = effectiveCost.APIKey != ""
		if kubecostEnvError != "" {
			kubecostAPIKeySet = false
		}
	}
	tokenSet := file.ArgoCDToken != ""
	file.ArgoCDToken = ""
	redactOpenObserveToken(&file)
	// When the integration is environment-managed, the on-disk URL/TLS are ignored;
	// surface the effective env values (and the token-set signal) so the read-only
	// Settings card shows the real endpoint rather than stale disk config. When env
	// provisioning was attempted but failed, surface the reason instead — there is
	// no token, so the card shows an error state rather than a phantom "configured".
	envManaged := false
	envError := ""
	if integrationSettings.ArgoEnv {
		envManaged = true
		// Env-managed ignores the on-disk config entirely — present the effective env
		// values (all empty in the errored state, so neither a stale disk URL nor a
		// stale disk token-set signal leaks). Only a successfully-seeded env token
		// counts as set.
		file.ArgoCDURL = integrationSettings.ArgoCD.URL
		file.ArgoCDInsecureTLS = integrationSettings.ArgoCD.InsecureTLS
		tokenSet = false
		if envError = integrationErrorText(integrationSettings.ArgoError); envError == "" {
			tokenSet = true
		}
	}
	resp := configResponse{
		Management:               s.configManagement(),
		File:                     file,
		IsDesktop:                version.IsDesktop(),
		OpenCostManaged:          s.currencyManaged,
		PrometheusHeaderKeys:     headerKeys,
		PrometheusServerManaged:  s.promURLFlag || s.promHeaderFlags || len(file.PrometheusHeadersFromEnv) > 0,
		PrometheusHeadersManaged: s.promHeaderFlags || len(file.PrometheusHeadersFromEnv) > 0,
		PrometheusURLFromFlag:    s.promURLFlag,
		ArgoCDTokenSet:           tokenSet,
		KubecostAPIKeySet:        kubecostAPIKeySet,
		KubecostEnvManaged:       kubecostEnvManaged,
		KubecostEnvError:         kubecostEnvError,
		ArgoCDEnvManaged:         envManaged,
		ArgoCDEnvError:           envError,
	}
	// Best-effort: surface a detected Argo CD CLI login so the UI can offer it.
	// A malformed CLI config just means "no session offered", never a failure.
	if sess, err := argocd.CLISession(); err == nil {
		resp.ArgoCDCLISession = sess
	}
	if s.effectiveConfig != nil {
		effective := *s.effectiveConfig
		effectiveCost := integrationSettings.Cost
		effective.CostSource = string(effectiveCost.Source)
		effective.KubecostURL = effectiveCost.URL
		effective.KubecostClusterID = effectiveCost.ClusterID
		effective.KubecostAPIKeyContext = effectiveCost.APIKeyContext
		effective.KubecostClusterIDContext = effectiveCost.ClusterIDContext
		effective.PrometheusHeaders = nil
		effective.KubecostAPIKey = ""
		effective.ArgoCDToken = ""
		redactOpenObserveToken(&effective)
		resp.Effective = effective
	}
	resp.Effective.PrometheusURL = currentURL
	if s.localConnections != nil && s.configManagement() == "local" {
		views := s.readLocalConnectionViews()
		resp.IntegrationProfiles = views
		view := views[config.IntegrationMetrics]
		resp.File.PrometheusURL = view.URL
		resp.File.PrometheusHeadersFromEnv = nil
		resp.Effective.PrometheusURL = view.URL
		resp.Effective.PrometheusHeadersFromEnv = nil
		resp.PrometheusHeaderKeys = view.HeaderKeys
		resp.PrometheusServerManaged = view.State == "launch"
		resp.PrometheusHeadersManaged = view.HeadersManaged || view.State == "launch"
		resp.PrometheusURLFromFlag = view.State == "launch"
		argo := views[config.IntegrationArgoCD]
		resp.File.ArgoCDURL, resp.Effective.ArgoCDURL = argo.URL, argo.URL
		resp.File.ArgoCDInsecureTLS, resp.Effective.ArgoCDInsecureTLS = argo.InsecureTLS, argo.InsecureTLS
		resp.ArgoCDTokenSet, resp.ArgoCDEnvManaged, resp.ArgoCDEnvError = argo.SecretSet, argo.State == "launch", argo.Error
		cost := views[config.IntegrationCost]
		resp.File.CostSource, resp.Effective.CostSource = cost.Mode, cost.Mode
		resp.File.KubecostURL, resp.Effective.KubecostURL = cost.URL, cost.URL
		resp.File.KubecostClusterID, resp.Effective.KubecostClusterID = cost.ClusterID, cost.ClusterID
		resp.KubecostAPIKeySet, resp.KubecostEnvManaged, resp.KubecostEnvError = cost.SecretSet, cost.State == "launch", cost.Error
	}
	s.writeJSON(w, resp)
}

// handlePutConfig replaces the entire config file. Most changes take effect on next restart;
// the OpenCost currency override is also applied unless an explicit startup flag owns it.
// Unlike handlePutSettings (which merges fields), this is a full replacement.
// Live integration fields are preserved from the on-disk file: their dedicated endpoints
// apply them, and GET redacts their credentials, so a UI round-trip must not replace them.
func (s *Server) handlePutConfig(w http.ResponseWriter, r *http.Request) {
	if !s.requireConfigEditable(w, r) {
		return
	}
	if !s.requireCloudRole(w, r, auth.RoleOwner, "modify Radar configuration") {
		return
	}
	var updated config.Config
	if err := json.NewDecoder(r.Body).Decode(&updated); err != nil {
		s.writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if err := config.ValidateMCPFile(updated); err != nil {
		s.writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	normalizedCurrency, err := config.NormalizeOpenCostCurrency(updated.OpenCostCurrency)
	if err != nil {
		s.writeError(w, http.StatusBadRequest, "invalid OpenCost currency: "+err.Error())
		return
	}
	updated.OpenCostCurrency = normalizedCurrency
	var result config.Config
	persist := func() error {
		var err error
		result, err = config.Update(func(c *config.Config) {
			// Integration connection fields are owned exclusively by the live
			// /api/integrations/* endpoints, not this startup-config PUT. Preserve
			// ALL of them so a full-config save (which is a full replacement) can
			// never disturb a live integration — even if it races an in-flight
			// Apply/Connect or echoes back the redacted token as empty.
			preserved := struct {
				promHeaders              map[string]string
				promHeadersEnv           map[string]string
				promURL                  string
				argoURL                  string
				argoToken                string
				argoInsecure             bool
				argoTokenContext         string
				argoTokenBinding         string
				costSource               string
				kubecostURL              string
				kubecostAPIKey           string
				kubecostAPIKeyContext    string
				kubecostClusterID        string
				kubecostClusterIDContext string
				openObserve              *config.OpenObserveConfig
			}{
				promHeaders:              c.PrometheusHeaders,
				promHeadersEnv:           c.PrometheusHeadersFromEnv,
				promURL:                  c.PrometheusURL,
				argoURL:                  c.ArgoCDURL,
				argoToken:                c.ArgoCDToken,
				argoInsecure:             c.ArgoCDInsecureTLS,
				argoTokenContext:         c.ArgoCDTokenContext,
				argoTokenBinding:         c.ArgoCDTokenBinding,
				costSource:               c.CostSource,
				kubecostURL:              c.KubecostURL,
				kubecostAPIKey:           c.KubecostAPIKey,
				kubecostAPIKeyContext:    c.KubecostAPIKeyContext,
				kubecostClusterID:        c.KubecostClusterID,
				kubecostClusterIDContext: c.KubecostClusterIDContext,
				// Owned by `radar openobserve`; the Settings dialog doesn't edit
				// it, and GET blanks its token.
				openObserve: c.OpenObserve,
			}
			*c = updated
			c.PrometheusHeaders = preserved.promHeaders
			c.PrometheusHeadersFromEnv = preserved.promHeadersEnv
			c.PrometheusURL = preserved.promURL
			c.ArgoCDURL = preserved.argoURL
			c.ArgoCDToken = preserved.argoToken
			c.ArgoCDInsecureTLS = preserved.argoInsecure
			c.ArgoCDTokenContext = preserved.argoTokenContext
			c.ArgoCDTokenBinding = preserved.argoTokenBinding
			c.CostSource = preserved.costSource
			c.KubecostURL = preserved.kubecostURL
			c.KubecostAPIKey = preserved.kubecostAPIKey
			c.KubecostAPIKeyContext = preserved.kubecostAPIKeyContext
			c.KubecostClusterID = preserved.kubecostClusterID
			c.KubecostClusterIDContext = preserved.kubecostClusterIDContext
			c.OpenObserve = preserved.openObserve
		})
		return err
	}
	if s.currencyManaged {
		err = persist()
	} else {
		edit := s.integrationRuntime.PrepareShared(k8s.BoundOrCurrent(r.Context()), s.integrationRuntime.Snapshot(), func(next *connectionruntime.Settings) {
			next.Currency = normalizedCurrency
		})
		err = edit.Commit(persist)
	}
	if errors.Is(err, k8s.ErrContextConfigurationBusy) {
		s.connectionError(w, err)
		return
	}
	if err != nil {
		log.Printf("[config] Failed to save config: %v", err)
		s.writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	result.PrometheusHeaders = nil
	result.ArgoCDToken = ""
	result.KubecostAPIKey = ""
	redactOpenObserveToken(&result)
	s.writeJSON(w, result)
}

// redactOpenObserveToken blanks the saved OpenObserve token in a config about
// to be served, on a copy so the loaded config is left alone. TokenEnv names
// a variable, not a secret, and stays.
func redactOpenObserveToken(c *config.Config) {
	if c.OpenObserve == nil {
		return
	}
	oc := c.OpenObserve.Clone()
	oc.Token = ""
	c.OpenObserve = &oc
}

func (s *Server) handleApplyPrometheusURL(w http.ResponseWriter, r *http.Request) {
	if !s.requireConfigEditable(w, r) {
		return
	}
	if !s.requireCloudRole(w, r, auth.RoleOwner, "modify Radar configuration") {
		return
	}
	if s.localConnections != nil && s.configManagement() == "local" {
		s.writeError(w, http.StatusConflict, "Use the cluster-scoped saved connections endpoint to change this local integration")
		return
	}
	// No requireConnected: persisting + applying a manual URL needs no cluster
	// (the probe hits the URL over HTTP), so operators can point at an external
	// Prometheus even while the cluster is unreachable, like handlePutConfig.
	var body struct {
		PrometheusURL string `json:"prometheusUrl"`
		// Headers is a pointer so we can tell "not editing headers" (nil — keep
		// what's on disk) apart from "clear all headers" (present but empty). The
		// UI only sends it when the user touched the header editor, since GET
		// redacts the values and can't round-trip them.
		Headers *map[string]string `json:"headers"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		s.writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	rawURL := strings.TrimSpace(body.PrometheusURL)

	// Reject anything startup would log.Fatalf on, so "Apply now" can't persist a
	// config that bricks the next launch. Empty reverts to auto-discovery.
	if err := prom.ValidateBaseURL(rawURL); err != nil {
		s.writeError(w, http.StatusBadRequest, err.Error())
		return
	}

	var headers map[string]string
	if body.Headers != nil {
		headers = *body.Headers
		if err := prom.ValidateHeaders(headers); err != nil {
			s.writeError(w, http.StatusBadRequest, err.Error())
			return
		}
	}

	conn := k8s.BoundOrCurrent(r.Context())
	base := s.integrationRuntime.Snapshot()
	currentURL, currentHeaders := base.Metrics.URL, base.Metrics.Headers
	previous := config.Load()
	if body.Headers != nil && (s.promHeaderFlags || len(previous.PrometheusHeadersFromEnv) > 0) {
		s.writeError(w, http.StatusConflict, "Prometheus headers are configured outside Settings. Update their startup flags, environment references or Helm values, then restart Radar; no changes were saved.")
		return
	}

	// On restart, URL or header flags can split a saved endpoint/credential pair.
	// Bind edits to the immutable startup URL, not the mutable running client.
	if (s.promURLFlag || s.promHeaderFlags) && (s.effectiveConfig == nil || !sameIntegrationOrigin(rawURL, s.effectiveConfig.PrometheusURL)) {
		s.writeError(w, http.StatusConflict, "Prometheus is configured by startup flags. Update the URL and header flags together, then restart Radar to set or change the server, or enable auto-discovery.")
		return
	}

	if rawURL != "" {
		savedHeaderURL := previous.PrometheusURL
		if savedHeaderURL == "" && (s.promURLFlag || s.promHeaderFlags) && s.effectiveConfig != nil {
			savedHeaderURL = s.effectiveConfig.PrometheusURL
		}
		if len(previous.PrometheusHeadersFromEnv) > 0 &&
			(!sameIntegrationOrigin(rawURL, currentURL) || previous.PrometheusURL != "" && !sameIntegrationOrigin(rawURL, previous.PrometheusURL)) {
			s.writeError(w, http.StatusConflict, "Prometheus headers are loaded from environment references in the configuration file. Update the URL and header references together in that file, then restart Radar.")
			return
		}
		if body.Headers == nil &&
			(len(currentHeaders) > 0 && !sameIntegrationOrigin(rawURL, currentURL) ||
				len(previous.PrometheusHeaders) > 0 && !sameIntegrationOrigin(rawURL, savedHeaderURL)) {
			s.writeError(w, http.StatusBadRequest, "Changing the Prometheus server requires replacing or clearing its headers. Existing credentials cannot be sent to a different server.")
			return
		}
	}

	// Headers without a URL would send credentials to auto-discovered
	// endpoints, so the pair is refused before anything is persisted. The
	// check runs against what will actually be in effect: the submitted
	// headers, or when they aren't being edited the running client's (which
	// already fold in flags, env and file), plus env-sourced headers on disk
	// that the next start resolves again regardless of what's submitted here.
	if rawURL == "" {
		effective := body.Headers != nil && len(headers) > 0 ||
			body.Headers == nil && (len(currentHeaders) > 0 || len(previous.PrometheusHeaders) > 0) ||
			len(previous.PrometheusHeadersFromEnv) > 0
		if effective {
			s.writeError(w, http.StatusBadRequest, "Prometheus headers require a Prometheus URL: keep a URL, or clear the headers (including any prometheusHeadersFromEnv in the Helm values) before switching back to auto-discovery")
			return
		}
	}

	effectiveHeaders := headers
	if body.Headers == nil {
		effectiveHeaders = currentHeaders
	}
	edit := s.integrationRuntime.PrepareShared(conn, base, func(next *connectionruntime.Settings) {
		next.SetMetrics(prom.Connection{URL: rawURL, Headers: effectiveHeaders})
		if currentURL != rawURL || !maps.Equal(currentHeaders, effectiveHeaders) {
			next.Scope = prom.WorkloadMetricsScope{}
		}
	}, config.IntegrationMetrics)
	err := edit.Commit(func() error {
		_, err := config.Update(func(c *config.Config) {
			c.PrometheusURL = rawURL
			if body.Headers != nil {
				c.PrometheusHeaders = headers
			}
		})
		return err
	})
	if err != nil {
		s.integrationCommitError(w, "Prometheus", err)
		return
	}

	resp := struct {
		Connected bool   `json:"connected"`
		Address   string `json:"address,omitempty"`
		Error     string `json:"error,omitempty"`
	}{}
	client := edit.Set().Metrics
	if client == nil && rawURL != "" {
		client = prometheuspkg.NewClient(nil, nil, conn.ContextName(), nil, false, nil)
		client.Configure(rawURL, effectiveHeaders)
		defer client.Close()
	}
	if client != nil {
		ctx, cancel := context.WithTimeout(r.Context(), 12*time.Second)
		defer cancel()
		addr, _, err := client.EnsureConnected(ctx)
		if err != nil {
			resp.Error = err.Error()
		} else {
			resp.Connected = true
			resp.Address = addr
		}
	}
	s.writeJSON(w, resp)
}

// Debug handlers for event pipeline diagnostics

// handleDebugEvents returns event pipeline metrics and recent drops. The
// aggregate counters/stats carry no resource identity, but RecentDrops name
// individual resources (kind/namespace/name) — filter those to what the caller
// may read so this diagnostic endpoint isn't a side channel around the timeline
// RBAC gate.
func (s *Server) handleDebugEvents(w http.ResponseWriter, r *http.Request) {
	response := timeline.GetDebugEventsResponse()
	// Compose both protections: scope to the active cluster (a straggler drop from
	// a previous cluster, recorded in the async informer-shutdown window, must not
	// surface here) AND per-user RBAC (drop records name resources).
	response.RecentDrops = s.filterDropsByRBAC(r, timeline.DropsForCluster(response.RecentDrops, k8s.TimelineClusterContext(k8s.BoundOrCurrent(r.Context()).ContextName())))
	s.writeJSON(w, response)
}

// filterDropsByRBAC drops records for resources the caller can't read, using the
// same per-kind SAR as the timeline gate. Auth off → returned unchanged. canRead
// memoizes, and the drop ring is small, so a serial loop is cheap.
func (s *Server) filterDropsByRBAC(r *http.Request, drops []timeline.DropRecord) []timeline.DropRecord {
	if auth.UserFromContext(r.Context()) == nil {
		return drops
	}
	disc := k8s.BoundOrCurrent(r.Context()).Discovery()
	out := drops[:0]
	for _, d := range drops {
		group, resource, clusterScoped, ok := disc.ResolveChangeGVR(d.Kind, "")
		if !ok {
			continue // unresolved kind → fail closed
		}
		ns := d.Namespace
		if clusterScoped {
			ns = ""
		}
		if s.canRead(r, group, resource, ns, "list") {
			out = append(out, d)
		}
	}
	return out
}

// handleDebugEventsDiagnose diagnoses why events for a specific resource might be missing
func (s *Server) handleDebugEventsDiagnose(w http.ResponseWriter, r *http.Request) {
	kind := r.URL.Query().Get("kind")
	namespace := r.URL.Query().Get("namespace")
	name := r.URL.Query().Get("name")

	if kind == "" || name == "" {
		s.writeError(w, http.StatusBadRequest, "kind and name query parameters are required")
		return
	}

	// RBAC + cluster scoping both run inside GetDiagnosis before recommendations:
	// the request's connection's timeline context scopes the store query and the
	// stamped drop history to that cluster, and `filter` authorizes each returned
	// row per-kind (plus per-reason gates like RunningCodeChanged) using its own
	// apiVersion (disambiguating a Kind that collides with a builtin — a
	// namespaced CRD Kind=Node must not ride the caller's `list nodes`). Auth off →
	// nil filter → no-op.
	conn := k8s.BoundOrCurrent(r.Context())
	var filter *timeline.DiagnosisFilter
	if user := auth.UserFromContext(r.Context()); user != nil && s.permCache != nil {
		ctx := r.Context()
		authz := s.changeAuthorizerForCtx(ctx)
		disc := conn.Discovery()
		filter = &timeline.DiagnosisFilter{
			Allow: func(kind, apiVersion, namespace string) bool {
				return disc.ChangeReadAllowed(kind, apiVersion, namespace, authz)
			},
			FilterEvents: func(events []timeline.TimelineEvent) []timeline.TimelineEvent {
				return s.filterTimelineEventsByRBAC(ctx, events)
			},
		}
	}
	response := timeline.GetDiagnosis(kind, namespace, name, k8s.TimelineClusterContext(conn.ContextName()), filter)
	s.writeJSON(w, response)
}

// handleDebugInformers returns the list of dynamic informers currently running
func (s *Server) handleDebugInformers(w http.ResponseWriter, r *http.Request) {
	dynCache := k8s.BoundOrCurrent(r.Context()).DynamicResourceCache()
	if dynCache == nil {
		s.writeJSON(w, map[string]any{
			"typedInformers":   16,
			"dynamicInformers": 0,
			"watchedResources": []string{},
		})
		return
	}

	gvrs := dynCache.GetWatchedResources()
	resources := make([]string, len(gvrs))
	for i, gvr := range gvrs {
		if gvr.Group != "" {
			resources[i] = gvr.Resource + "." + gvr.Group
		} else {
			resources[i] = gvr.Resource
		}
	}

	s.writeJSON(w, map[string]any{
		"typedInformers":   16,
		"dynamicInformers": len(gvrs),
		"watchedResources": resources,
	})
}

func (s *Server) pprofEnabled() bool {
	if cloudMode() {
		return false
	}
	if s.enablePprof != nil {
		return *s.enablePprof
	}
	return s.authConfig.Enabled() || s.listenAddress == "" || !s.sharedListener()
}
