package server

import (
	"context"
	"fmt"
	"log"
	"net/http"
	"runtime"
	"sort"
	"time"

	"github.com/skyhook-io/radar/internal/connectionruntime"
	"github.com/skyhook-io/radar/internal/desktopenv"
	"github.com/skyhook-io/radar/internal/errorlog"
	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/internal/timeline"
	"github.com/skyhook-io/radar/internal/version"
	"github.com/skyhook-io/radar/pkg/k8score"
	"github.com/skyhook-io/radar/pkg/perfstats"
)

// diagTimelinePingTimeout bounds the reachability check so a database that
// drops packets cannot stall the whole diagnostics snapshot.
const diagTimelinePingTimeout = 2 * time.Second

// DiagConfig holds sanitized configuration for the diagnostics endpoint.
// No sensitive values (kubeconfig paths, Prometheus URLs, etc.).
type DiagConfig struct {
	Port                 int    `json:"port"`
	DevMode              bool   `json:"devMode"`
	Namespace            string `json:"namespace,omitempty"`
	TimelineStorage      string `json:"timelineStorage"`
	HistoryLimit         int    `json:"historyLimit"`
	DebugEvents          bool   `json:"debugEvents"`
	MCPReadOnly          bool   `json:"mcpReadOnly"`
	MCPEnabled           bool   `json:"mcpEnabled"`
	Pprof                bool   `json:"pprof"`
	OpenCostCurrency     string `json:"opencostCurrency,omitempty"`
	HasPrometheusURL     bool   `json:"hasPrometheusURL"`
	HasPrometheusHeaders bool   `json:"hasPrometheusHeaders"`
}

// DiagnosticsSnapshot is the top-level diagnostics response.
type DiagnosticsSnapshot struct {
	Timestamp    string `json:"timestamp"`
	RadarVersion string `json:"radarVersion"`
	GoVersion    string `json:"goVersion"`
	GOOS         string `json:"goos"`
	GOARCH       string `json:"goarch"`
	Uptime       string `json:"uptime"`
	UptimeSec    int64  `json:"uptimeSec"`

	Connection *DiagConnection `json:"connection,omitempty"`
	Kubeconfig *DiagKubeconfig `json:"kubeconfig,omitempty"`
	diagClusterSections
	SSE                 *DiagSSE              `json:"sse,omitempty"`
	Perf                *perfstats.Snapshot   `json:"perf,omitempty"`
	Desktop             *desktopenv.Snapshot  `json:"desktop,omitempty"`
	Runtime             *DiagRuntime          `json:"runtime,omitempty"`
	Config              *DiagConfig           `json:"config,omitempty"`
	RecentErrors        []errorlog.ErrorEntry `json:"recentErrors,omitempty"`
	TotalErrorsRecorded int64                 `json:"totalErrorsRecorded,omitempty"`
	Errors              []string              `json:"errors,omitempty"`
}

// diagClusterSections are published together only if the connection stays current.
type diagClusterSections struct {
	Cluster       *DiagCluster                 `json:"cluster,omitempty"`
	Cache         *DiagCache                   `json:"cache,omitempty"`
	Metrics       *k8s.MetricsCollectionHealth `json:"metrics,omitempty"`
	Timeline      *DiagTimeline                `json:"timeline,omitempty"`
	EventPipeline *DiagEventPipeline           `json:"eventPipeline,omitempty"`
	Informers     *DiagInformers               `json:"informers,omitempty"`
	Prometheus    *DiagPrometheus              `json:"prometheus,omitempty"`
	Traffic       *DiagTraffic                 `json:"traffic,omitempty"`
	Permissions   *DiagPermissions             `json:"permissions,omitempty"`
	APIDiscovery  *DiagAPIDiscovery            `json:"apiDiscovery,omitempty"`
}

// DiagConnection holds connection state info.
type DiagConnection struct {
	State           string `json:"state"`
	Context         string `json:"context"`
	ClusterName     string `json:"clusterName,omitempty"`
	Error           string `json:"error,omitempty"`
	ErrorType       string `json:"errorType,omitempty"`
	ProgressMessage string `json:"progressMessage,omitempty"`
}

// DiagKubeconfig holds non-sensitive kubeconfig loading state. It never
// includes resolved file paths — only counts, mode flags, and exec plugin
// command basenames suitable for inclusion in a public bug report. Helps
// triage issues like "some clusters don't show up in the switcher" or
// "can't switch clusters on the desktop app" (radar#411) — the answer
// typically lives in one of: kubeconfig loading mode, context-name
// collisions, shell env enrichment, or an exec auth plugin missing from
// the desktop app's PATH.
type DiagKubeconfig struct {
	Mode                       string   `json:"mode"`                             // in-cluster, single, multi-env, multi-dir, multi-source, or "" if not initialized
	FileCount                  int      `json:"fileCount"`                        // Number of kubeconfig files loaded
	DirectoryFileCount         int      `json:"directoryFileCount"`               // Loaded files discovered from configured directories
	ContextCount               int      `json:"contextCount"`                     // Contexts exposed after source resolution
	EnrichedFromShell          bool     `json:"enrichedFromShell"`                // Desktop app captured KUBECONFIG from login shell
	KubeconfigEnvIgnored       bool     `json:"kubeconfigEnvIgnored"`             // KUBECONFIG suppressed by configured sources
	KubeconfigEnvIgnoredReason string   `json:"kubeconfigEnvIgnoredReason"`       // Non-sensitive reason KUBECONFIG was suppressed
	CurrentContextUsesExec     *bool    `json:"currentContextUsesExec,omitempty"` // Current context's AuthInfo uses an exec credential plugin
	ExecPluginsPresent         []string `json:"execPluginsPresent,omitempty"`     // Exec plugin command basenames resolvable on $PATH
	ExecPluginsMissing         []string `json:"execPluginsMissing,omitempty"`     // Exec plugin command basenames NOT resolvable on $PATH (smoking gun for desktop-app multi-cluster failures)
}

// DiagCluster holds cluster detection info.
type DiagCluster struct {
	ObservedAt        string `json:"observedAt"`
	Platform          string `json:"platform"`
	KubernetesVersion string `json:"kubernetesVersion"`
	NodeCount         int    `json:"nodeCount"`
	NamespaceCount    int    `json:"namespaceCount"`
	InCluster         bool   `json:"inCluster"`
}

// DiagCache holds resource cache info.
type DiagCache struct {
	WatchedKinds   []string `json:"watchedKinds"`
	TotalResources int      `json:"totalResources"`
	// FirstLoad is how the cache fetched its first copy of the cluster.
	FirstLoad string `json:"firstLoad"`
}

// DiagTimeline holds timeline store info.
type DiagTimeline struct {
	StorageType string `json:"storageType"`
	// Degraded reports that the configured persistent backend failed to open
	// and this session runs on a volatile in-memory fallback — the first thing
	// to check when history vanished after a restart. StorageType reflects the
	// ACTUAL store in use, not the configured one.
	Degraded       bool   `json:"degraded,omitempty"`
	DegradedReason string `json:"degradedReason,omitempty"`
	TotalEvents    int64  `json:"totalEvents"`
	OldestEvent    string `json:"oldestEvent,omitempty"`
	NewestEvent    string `json:"newestEvent,omitempty"`
	StorageBytes   int64  `json:"storageBytes,omitempty"`
	StoreErrors    int64  `json:"storeErrors"`
	TotalDrops     int64  `json:"totalDrops"`

	// SQLite-only retention/cleanup state.
	RetentionAge       string `json:"retentionAge,omitempty"`
	MaxStorageBytes    int64  `json:"maxStorageBytes,omitempty"`
	LastCleanupAt      string `json:"lastCleanupAt,omitempty"`
	LastCleanupDeleted int64  `json:"lastCleanupDeletedRows,omitempty"`
	LastCleanupError   string `json:"lastCleanupError,omitempty"`
}

// DiagEventPipeline holds event pipeline metrics.
type DiagEventPipeline struct {
	Received    map[string]int64      `json:"received"`
	Dropped     map[string]int64      `json:"dropped"`
	Recorded    map[string]int64      `json:"recorded"`
	RecentDrops []timeline.DropRecord `json:"recentDrops"`
	Uptime      string                `json:"uptime"`
}

// DiagInformers holds informer counts and sync status.
type DiagInformers struct {
	TypedCount   int                      `json:"typedCount"`
	DynamicCount *int                     `json:"dynamicCount,omitempty"`
	WatchedCRDs  []string                 `json:"watchedCRDs"`
	SyncStatus   *k8score.CacheSyncStatus `json:"syncStatus,omitempty"`
}

// DiagPrometheus holds Prometheus connection info.
type DiagPrometheus struct {
	Connected        bool   `json:"connected"`
	Address          string `json:"address,omitempty"`
	ServiceName      string `json:"serviceName,omitempty"`
	ServiceNamespace string `json:"serviceNamespace,omitempty"`
}

// DiagTraffic holds traffic source info.
type DiagTraffic struct {
	ActiveSource string   `json:"activeSource"`
	Detected     []string `json:"detected"`
	NotDetected  []string `json:"notDetected"`
}

// DiagSSE holds SSE broadcaster info.
type DiagSSE struct {
	ConnectedClients int `json:"connectedClients"`
}

// DiagPermissions holds RBAC permission info (read-only from cache).
type DiagPermissions struct {
	Exec            bool     `json:"exec"`
	Logs            bool     `json:"logs"`
	PortForward     bool     `json:"portForward"`
	Secrets         bool     `json:"secrets"`
	HelmWrite       bool     `json:"helmWrite"`
	NamespaceScoped bool     `json:"namespaceScoped"`
	Namespace       string   `json:"namespace,omitempty"`
	Restricted      []string `json:"restricted,omitempty"`
}

// DiagAPIDiscovery holds API resource discovery info.
type DiagAPIDiscovery struct {
	TotalResources int    `json:"totalResources"`
	CRDCount       int    `json:"crdCount"`
	LastRefresh    string `json:"lastRefresh,omitempty"`
}

// DiagRuntime holds Go runtime info.
type DiagRuntime struct {
	HeapMB       float64 `json:"heapMB"`
	HeapObjectsK float64 `json:"heapObjectsK"`
	Goroutines   int     `json:"goroutines"`
	NumCPU       int     `json:"numCPU"`
}

// collectSafe runs fn, recovering from panics. On error/panic, appends to errs.
func collectSafe(name string, errs *[]string, fn func()) {
	defer func() {
		if r := recover(); r != nil {
			msg := fmt.Sprintf("%s: panic: %v", name, r)
			log.Printf("[diagnostics] %s", msg)
			*errs = append(*errs, msg)
		}
	}()
	fn()
}

func (s *Server) handleDiagnostics(w http.ResponseWriter, r *http.Request) {
	now := time.Now()
	uptime := now.Sub(s.startTime)

	snap := DiagnosticsSnapshot{
		Timestamp:    now.Format(time.RFC3339),
		RadarVersion: version.Current,
		GoVersion:    runtime.Version(),
		GOOS:         runtime.GOOS,
		GOARCH:       runtime.GOARCH,
		Uptime:       uptime.Truncate(time.Second).String(),
		UptimeSec:    int64(uptime.Seconds()),
	}

	conn := k8s.BoundOrCurrent(r.Context())
	var errs []string
	var operation context.Context
	var metricsStore *k8s.MetricsHistoryStore
	var cache *k8s.ResourceCache
	var dynCache *k8s.DynamicResourceCache
	var integrations connectionruntime.Set
	var status k8s.ConnectionStatus
	stable := k8s.CaptureClusterReads(func() {
		operation = k8s.OperationContext()
		metricsStore = conn.MetricsHistory()
		cache = conn.ResourceCache()
		status = k8s.GetConnectionStatus()
		integrations = connectionruntime.SetFor(conn)
		if status.State == k8s.StateConnected {
			dynCache = conn.DynamicResourceCache()
		} else {
			integrations.Traffic = nil
		}
	})

	var clusterErrors []string
	collectClusterSection := func(name string, fn func()) {
		if stable && operation.Err() == nil {
			collectSafe(name, &clusterErrors, fn)
		}
	}

	var dropContext string
	collectSafe("kubeconfig", &errs, func() {
		summary, name, ok := k8s.TryKubeconfigSummary()
		if !ok {
			errs = append(errs, "Kubeconfig details are temporarily busy.")
			return
		}
		snap.Kubeconfig = &DiagKubeconfig{
			Mode:                       summary.Mode,
			FileCount:                  summary.FileCount,
			DirectoryFileCount:         summary.DirectoryFileCount,
			ContextCount:               summary.ContextCount,
			EnrichedFromShell:          summary.EnrichedFromShell,
			KubeconfigEnvIgnored:       summary.KubeconfigEnvIgnored,
			KubeconfigEnvIgnoredReason: summary.KubeconfigEnvIgnoredReason,
			ExecPluginsPresent:         summary.ExecPluginsPresent,
			ExecPluginsMissing:         summary.ExecPluginsMissing,
		}
		if stable && status.Context == name && (name != "" || summary.Mode == "in-cluster") {
			dropContext = k8s.TimelineClusterContext(name)
			snap.Kubeconfig.CurrentContextUsesExec = &summary.CurrentContextUsesExec
		}
	})

	// Cache
	collectClusterSection("cache", func() {
		if cache == nil {
			return
		}
		enabled := cache.GetEnabledResources()
		kinds := make([]string, 0, len(enabled))
		for kind, ok := range enabled {
			if ok {
				kinds = append(kinds, kind)
			}
		}
		sort.Strings(kinds)
		snap.Cache = &DiagCache{
			WatchedKinds:   kinds,
			TotalResources: cache.GetResourceCount(),
			FirstLoad:      cache.InitialLoad(),
		}
	})

	// Metrics health
	collectClusterSection("metrics", func() {
		if metricsStore == nil {
			return
		}
		h := metricsStore.CollectionHealth()
		snap.Metrics = &h
	})

	// Timeline
	collectClusterSection("timeline", func() {
		store := timeline.GetStore()
		if store == nil {
			// A missing timeline with no explanation is the hardest kind of
			// failure to chase, so report the reason rather than omitting the
			// section entirely.
			if reason := timeline.TimelineUnavailableReason(); reason != "" {
				snap.Timeline = &DiagTimeline{
					StorageType:    "unavailable",
					Degraded:       true,
					DegradedReason: reason,
					TotalDrops:     timeline.GetTotalDropCount(),
				}
			}
			return
		}
		// A database that went away after startup leaves the store in place,
		// and Stats reads its failed queries as zeros: an outage would show as
		// a healthy, empty timeline.
		ctx, cancel := context.WithTimeout(context.Background(), diagTimelinePingTimeout)
		err := timeline.Unavailable(ctx)
		cancel()
		if err != nil {
			storageType := "postgres"
			if s.diagConfig != nil {
				storageType = s.diagConfig.TimelineStorage
			}
			snap.Timeline = &DiagTimeline{
				StorageType:    storageType,
				Degraded:       true,
				DegradedReason: err.Error(),
				StoreErrors:    timeline.GetStoreErrorCount(),
				TotalDrops:     timeline.GetTotalDropCount(),
			}
			return
		}
		stats := store.Stats()
		diag := &DiagTimeline{
			TotalEvents:        stats.TotalEvents,
			StorageBytes:       stats.StorageBytes,
			StoreErrors:        timeline.GetStoreErrorCount(),
			TotalDrops:         timeline.GetTotalDropCount(),
			LastCleanupDeleted: stats.LastCleanupDeletedRows,
			LastCleanupError:   stats.LastCleanupError,
		}
		if !stats.OldestEvent.IsZero() {
			diag.OldestEvent = stats.OldestEvent.Format(time.RFC3339)
		}
		if !stats.NewestEvent.IsZero() {
			diag.NewestEvent = stats.NewestEvent.Format(time.RFC3339)
		}
		if !stats.LastCleanupAt.IsZero() {
			diag.LastCleanupAt = stats.LastCleanupAt.Format(time.RFC3339)
		}
		if stats.RetentionAge > 0 {
			diag.RetentionAge = stats.RetentionAge.String()
		}
		diag.MaxStorageBytes = stats.MaxStorageBytes
		if s.diagConfig != nil {
			diag.StorageType = s.diagConfig.TimelineStorage
		}
		if stats.Degraded {
			diag.StorageType = "memory"
			diag.Degraded = true
			diag.DegradedReason = stats.DegradedReason
		}
		snap.Timeline = diag
	})

	// Event pipeline
	collectClusterSection("eventPipeline", func() {
		metrics := timeline.GetMetrics()
		if metrics == nil {
			return
		}
		snapshot := metrics.GetSnapshot()
		snap.EventPipeline = &DiagEventPipeline{
			Received: snapshot.Counters.Received,
			Dropped:  snapshot.Counters.Dropped,
			Recorded: snapshot.Counters.Recorded,
			Uptime:   snapshot.Uptime,
		}
		if dropContext != "" {
			snap.EventPipeline.RecentDrops = s.filterDropsByRBAC(r, timeline.DropsForCluster(snapshot.RecentDrops, dropContext))
		} else if len(snapshot.RecentDrops) > 0 {
			clusterErrors = append(clusterErrors, "Recent drop details are unavailable until the cluster identity can be read.")
		}
	})

	// Informers
	collectClusterSection("informers", func() {
		if cache == nil {
			return
		}
		diag := &DiagInformers{}

		// Get typed informer count and sync status from cache
		enabled := cache.GetEnabledResources()
		count := 0
		for _, ok := range enabled {
			if ok {
				count++
			}
		}
		diag.TypedCount = count
		syncStatus := cache.GetSyncStatus()
		diag.SyncStatus = &syncStatus

		if dynCache != nil {
			count := dynCache.GetInformerCount()
			diag.DynamicCount = &count
			watched := dynCache.GetWatchedResources()
			crds := make([]string, 0, len(watched))
			for _, gvr := range watched {
				crds = append(crds, fmt.Sprintf("%s.%s", gvr.Resource, gvr.Group))
			}
			sort.Strings(crds)
			diag.WatchedCRDs = crds
		}
		snap.Informers = diag
	})

	// Prometheus
	collectClusterSection("prometheus", func() {
		client := integrations.Metrics
		if client == nil {
			return
		}
		status := client.GetStatus()
		diag := &DiagPrometheus{
			Connected: status.Connected,
			Address:   status.Address,
		}
		if status.Service != nil {
			diag.ServiceName = status.Service.Name
			diag.ServiceNamespace = status.Service.Namespace
		}
		snap.Prometheus = diag
	})

	// Traffic — only read cached state, never trigger network I/O
	collectClusterSection("traffic", func() {
		if integrations.Traffic == nil {
			return
		}
		name, ok := integrations.Traffic.ActiveSourceNameIfIdle()
		if !ok {
			clusterErrors = append(clusterErrors, "Traffic source details are temporarily busy.")
			return
		}
		snap.Traffic = &DiagTraffic{
			ActiveSource: name,
		}
	})

	// Permissions — read-only from cache, no RBAC checks
	collectClusterSection("permissions", func() {
		caps := conn.CachedCapabilities()
		permResult := conn.CachedPermissionResult()
		if caps == nil && permResult == nil {
			return
		}
		diag := &DiagPermissions{}
		if caps != nil {
			diag.Exec = caps.Exec
			diag.Logs = caps.Logs
			diag.PortForward = caps.PortForward
			diag.Secrets = caps.Secrets
			diag.HelmWrite = caps.HelmWrite
		}
		if permResult != nil {
			diag.NamespaceScoped = permResult.NamespaceScoped
			diag.Namespace = permResult.Namespace
			if permResult.Perms != nil {
				// Collect restricted resources
				type permEntry struct {
					name    string
					allowed bool
				}
				entries := []permEntry{
					{"pods", permResult.Perms.Pods},
					{"services", permResult.Perms.Services},
					{"deployments", permResult.Perms.Deployments},
					{"daemonSets", permResult.Perms.DaemonSets},
					{"statefulSets", permResult.Perms.StatefulSets},
					{"replicaSets", permResult.Perms.ReplicaSets},
					{"ingresses", permResult.Perms.Ingresses},
					{"configMaps", permResult.Perms.ConfigMaps},
					{"secrets", permResult.Perms.Secrets},
					{"events", permResult.Perms.Events},
					{"nodes", permResult.Perms.Nodes},
					{"jobs", permResult.Perms.Jobs},
					{"cronJobs", permResult.Perms.CronJobs},
				}
				var restricted []string
				for _, e := range entries {
					if !e.allowed {
						restricted = append(restricted, e.name)
					}
				}
				if len(restricted) > 0 {
					diag.Restricted = restricted
				}
			}
		}
		snap.Permissions = diag
	})

	// API Discovery — read-only stats, no refresh
	collectClusterSection("apiDiscovery", func() {
		discovery := conn.Discovery()
		if discovery == nil {
			return
		}
		stats := discovery.Stats()
		diag := &DiagAPIDiscovery{
			TotalResources: stats.TotalResources,
			CRDCount:       stats.CRDCount,
		}
		if !stats.LastRefresh.IsZero() {
			diag.LastRefresh = stats.LastRefresh.Format(time.RFC3339)
		}
		snap.APIDiscovery = diag
	})

	// SSE
	collectSafe("sse", &errs, func() {
		snap.SSE = &DiagSSE{
			ConnectedClients: s.broadcaster.ClientCount(),
		}
	})

	// Perf — always-on counters + sample windows for topology build/SSE
	// behavior at scale. Cheap to collect (atomic loads + copy of a
	// 100-entry ring buffer per metric).
	collectSafe("perf", &errs, func() {
		perf := perfstats.GetSnapshot()
		snap.Perf = &perf
	})

	// Desktop host environment — the display server and WebKit render
	// overrides decide whether the webview renders at all, and the CLI shares
	// this endpoint, so gate on actually being the desktop app.
	collectSafe("desktop", &errs, func() {
		if !version.IsDesktop() {
			return
		}
		snap.Desktop = desktopenv.Collect()
	})

	// Runtime
	collectSafe("runtime", &errs, func() {
		var m runtime.MemStats
		runtime.ReadMemStats(&m)
		snap.Runtime = &DiagRuntime{
			HeapMB:       float64(m.HeapAlloc) / 1024 / 1024,
			HeapObjectsK: float64(m.HeapObjects) / 1000,
			Goroutines:   runtime.NumGoroutine(),
			NumCPU:       runtime.NumCPU(),
		}
	})

	// Config
	collectSafe("config", &errs, func() {
		if s.diagConfig != nil {
			current := *s.diagConfig
			current.OpenCostCurrency = ""
			collectClusterSection("OpenCost currency", func() { current.OpenCostCurrency = integrations.Currency.Resolve() })
			current.Pprof = s.pprofEnabled()
			snap.Config = &current
		}
	})

	// Error log
	collectSafe("errorLog", &errs, func() {
		entries := errorlog.GetEntries()
		if len(entries) > 0 {
			snap.RecentErrors = entries
		}
		if total := errorlog.TotalRecorded(); total > 0 {
			snap.TotalErrorsRecorded = total
		}
	})

	// Collection can outlast a switch. Keep its API and storage reads outside
	// the operation lock, then publish them together for the original session.
	current := false
	if stable {
		k8s.CaptureClusterReads(func() {
			latest := k8s.GetConnectionStatus()
			current = operation.Err() == nil && k8s.IsInstalled(conn) && cache == conn.ResourceCache() && status.Context == latest.Context
			status = latest
		})
	}
	if current {
		// Cluster info — the last completed read for this cache, whatever the
		// connection state now: during an outage it is the evidence a report
		// needs, and observedAt says how old it is.
		collectClusterSection("cluster", func() {
			if cache == nil {
				clusterErrors = append(clusterErrors, "Cluster details are unavailable while the cache is offline.")
				return
			}
			info, observed := cache.LastClusterInfo()
			if observed.IsZero() {
				clusterErrors = append(clusterErrors, "Cluster details have not been collected for the current connection.")
				return
			}
			// A status published late by a check that started before a switch
			// can name the previous context while this cache serves the new one.
			if info.Context != status.Context {
				clusterErrors = append(clusterErrors, "Cluster details are unavailable until the connection status settles.")
				return
			}
			snap.Cluster = &DiagCluster{
				ObservedAt:        observed.UTC().Format(time.RFC3339),
				Platform:          info.Platform,
				KubernetesVersion: info.KubernetesVersion,
				NodeCount:         info.NodeCount,
				NamespaceCount:    info.NamespaceCount,
				InCluster:         info.InCluster,
			}
		})

		if status.State != k8s.StateConnected {
			snap.Traffic = nil
			if snap.Informers != nil {
				snap.Informers.DynamicCount = nil
				snap.Informers.WatchedCRDs = nil
			}
		}
		errs = append(errs, clusterErrors...)
	} else {
		snap.diagClusterSections = diagClusterSections{}
		if snap.Kubeconfig != nil {
			snap.Kubeconfig.CurrentContextUsesExec = nil
		}
		if snap.Config != nil {
			snap.Config.OpenCostCurrency = ""
		}
		errs = append(errs, "Cluster details are unavailable during a connection change. Retry after the connection settles.")
		status = k8s.GetConnectionStatus()
	}

	// Connection — always available, no cluster needed
	collectSafe("connection", &errs, func() {
		connectionError := status.Error
		if status.ErrorType == "config" && connectionError != "" {
			connectionError = "Kubeconfig initialization failed; see local Radar logs for details"
		}
		snap.Connection = &DiagConnection{
			State:           string(status.State),
			Context:         status.Context,
			ClusterName:     status.ClusterName,
			Error:           connectionError,
			ErrorType:       status.ErrorType,
			ProgressMessage: status.ProgressMsg,
		}
	})

	if len(errs) > 0 {
		snap.Errors = errs
	}

	// People copy this into public bug reports, and errors can quote anything.
	s.writeRedactedJSON(w, snap)
}
