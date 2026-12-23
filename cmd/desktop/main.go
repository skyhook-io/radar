package main

import (
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"os"
	goruntime "runtime"
	"strconv"
	"time"

	"github.com/skyhook-io/radar/internal/app"
	"github.com/skyhook-io/radar/internal/cloud"
	"github.com/skyhook-io/radar/internal/config"
	"github.com/skyhook-io/radar/internal/desktopenv"
	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/internal/updater"
	versionpkg "github.com/skyhook-io/radar/internal/version"
	"github.com/wailsapp/wails/v2"
	"github.com/wailsapp/wails/v2/pkg/options"
	"github.com/wailsapp/wails/v2/pkg/options/assetserver"
	"github.com/wailsapp/wails/v2/pkg/options/linux"
	"github.com/wailsapp/wails/v2/pkg/options/mac"
	"github.com/wailsapp/wails/v2/pkg/options/windows"

	_ "k8s.io/client-go/plugin/pkg/client/auth"
	"k8s.io/klog/v2"
)

var (
	version = "dev"
)

// linuxGPUPolicy is declared once so the value the webview is configured with
// and the value diagnostics reports can never drift apart.
const linuxGPUPolicy = linux.WebviewGpuPolicyOnDemand

func gpuPolicyName(p linux.WebviewGpuPolicy) string {
	switch p {
	case linux.WebviewGpuPolicyAlways:
		return "always"
	case linux.WebviewGpuPolicyOnDemand:
		return "on-demand"
	case linux.WebviewGpuPolicyNever:
		return "never"
	default:
		return "unknown"
	}
}

func main() {
	// Load persistent config (~/.radar/config.json) for flag defaults.
	fileCfg, err := config.LoadForStartup()
	if err != nil {
		log.Fatal(err)
	}

	// Parse flags (defaults come from config file, falling back to hardcoded values)
	kubeconfig := flag.String("kubeconfig", fileCfg.Kubeconfig, "Path to primary kubeconfig file (default: ~/.kube/config)")
	kubeconfigDir := flag.String("kubeconfig-dir", fileCfg.KubeconfigDirsFlag(), "Comma-separated directories containing additional kubeconfig files")
	namespace := flag.String("namespace", fileCfg.Namespace, "Initial namespace filter (empty = all namespaces)")
	namespaces := flag.String("namespaces", fileCfg.NamespacesFlag(), "Initial namespace filters as a comma-separated list (e.g. ns1,ns2,ns3). Use this when you can list resources in specific namespaces but cannot list namespaces cluster-wide.")
	showVersion := flag.Bool("version", false, "Show version and exit")
	historyLimit := flag.Int("history-limit", fileCfg.HistoryLimitOr(10000), "Maximum number of events to retain in timeline")
	debugEvents := flag.Bool("debug-events", false, "Enable verbose event debugging")
	fakeInCluster := flag.Bool("fake-in-cluster", false, "Simulate in-cluster mode for testing")
	disableHelmWrite := flag.Bool("disable-helm-write", false, "Disable Helm release writes, per-release source updates, values previews and manage_helm; also global repository/OCI changes without auth. Signed-in global source management and Cloud install/upgrade continue")
	showSecretsInLogs := flag.Bool("show-secrets-in-logs", fileCfg.ShowSecretsInLogs, "Show logs as they are in the log viewers and their downloads. By default Radar hides the passwords, keys and tokens it recognizes there. What AI agents read and reports made for sharing are redacted either way")
	disableExec := flag.Bool("disable-exec", false, "Disable pod exec: terminal, debug shells, pod file browsing, CloudNativePG sessions and MCP exec_pod")
	disableAutoPortForward := flag.Bool("disable-auto-port-forward", fileCfg.DisableAutoPortForward, "Never open port-forwards on Radar's own initiative (metrics, traffic, cost, Argo CD, Agent Substrate and Velero downloads); port-forwards you start still work")
	podShellDefault := flag.String("pod-shell-default", "", "Override the default pod exec shell command (runs as 'sh -c <value>'; empty = built-in bash -il → ash → sh cascade)")
	timelineStorage := flag.String("timeline-storage", fileCfg.TimelineStorageOr("memory"), "Timeline storage backend: memory, sqlite, or postgres")
	timelineDBPath := flag.String("timeline-db", fileCfg.TimelineDBPath, "Path to timeline database file (default: ~/.radar/timeline.db)")
	timelineRetention := flag.Duration("timeline-retention", fileCfg.TimelineRetentionOr(7*24*time.Hour), "How long to retain timeline events when --timeline-storage=sqlite or postgres (e.g. 168h, 720h). 0 disables age-based cleanup.")
	timelineMaxSize := flag.String("timeline-max-size", fileCfg.TimelineMaxSizeOr("1Gi"), "Maximum SQLite timeline storage size before pruning oldest events (e.g. 800Mi, 8Gi). 0 disables size-based pruning.")
	prometheusURL := flag.String("prometheus-url", fileCfg.PrometheusURL, "Manual Prometheus/VictoriaMetrics URL (skips auto-discovery)")
	openCostCurrency := flag.String("opencost-currency", fileCfg.OpenCostCurrency, "Override the ISO 4217 currency label for OpenCost values (empty: auto-detect, then USD)")
	mcpFlags := config.RegisterMCPFlags(flag.CommandLine, fileCfg)
	noVersionCheck := flag.Bool("no-version-check", fileCfg.NoVersionCheck, "Disable automatic checks for newer Radar versions and releases; manual Desktop checks remain available (also enabled via RADAR_DISABLE_VERSION_CHECK=1)")
	flag.Parse()

	if *noVersionCheck {
		versionpkg.SetDisabled(true)
	}

	if *showVersion {
		fmt.Printf("radar-desktop %s\n", version)
		os.Exit(0)
	}

	if handOffToRunningInstance() {
		return
	}

	mcpMode, err := mcpFlags.Resolve()
	if err != nil {
		log.Fatal(err)
	}

	// Suppress verbose client-go logs
	klog.InitFlags(nil)
	_ = flag.Set("v", "0")
	_ = flag.Set("logtostderr", "false")
	_ = flag.Set("alsologtostderr", "false")
	klog.SetOutput(os.Stderr)

	log.Printf("Radar Desktop %s starting...", version)

	// Log Linux desktop environment (session type, render overrides) so bug
	// reports for startup failures include the diagnostic context by default.
	// No-op on macOS/Windows.
	logBootEnv()

	// Default WebKit on Linux to shared-memory buffers — DMABUF buffers
	// produce blank windows on Wayland+KDE/NVIDIA. Must run before Wails
	// initializes WebKit.
	applyWebKitDefaults()

	// GUI apps (macOS .app, Linux .desktop) get a minimal PATH that
	// doesn't include user-installed tools like gke-gcloud-auth-plugin,
	// gcloud, aws CLI, etc. Enrich PATH from the user's login shell.
	enrichEnv()

	// On Linux, detect system dark mode via xdg-desktop-portal D-Bus and
	// set GTK_THEME so WebKitGTK's prefers-color-scheme media query works.
	applySystemTheme()

	// Inside the AppImage the process runs in the image's library directory
	// (see scripts/build-appimage.sh). Relative paths in the environment are
	// resolved against the folder it was launched from, then processes Radar
	// starts get the environment it was launched with.
	desktopenv.ResolveLaunchEnv()
	separateChildEnv()

	kubeconfigFlagSet := false
	kubeconfigDirsFlagSet := false
	namespaceFlagSet := false
	namespacesFlagSet := false
	openCostCurrencyFlagSet := false
	prometheusURLFlagSet := false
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
		}
	})
	timelineMaxSizeBytes, err := config.ParseByteSize(*timelineMaxSize)
	if err != nil {
		log.Printf("ERROR: invalid --timeline-max-size %q: %v", *timelineMaxSize, err)
		os.Exit(1)
	}
	normalizedOpenCostCurrency, err := config.NormalizeOpenCostCurrency(*openCostCurrency)
	if err != nil {
		log.Printf("ERROR: invalid --opencost-currency %q: %v", *openCostCurrency, err)
		os.Exit(1)
	}
	enablePprof, err := config.PprofOverrideFromEnv()
	if err != nil {
		log.Fatal(err)
	}
	resolvedNamespace, resolvedNamespaces, err := app.ResolveNamespaceSelection(*namespace, *namespaces, namespaceFlagSet, namespacesFlagSet)
	if err != nil {
		log.Printf("ERROR: %v", err)
		os.Exit(1)
	}
	resolvedKubeconfig, resolvedKubeconfigDirs := app.ResolveKubeconfigSelection(
		*kubeconfig, *kubeconfigDir, kubeconfigFlagSet, kubeconfigDirsFlagSet,
	)
	resolvedKubeconfig = desktopenv.ResolveLaunchPath(resolvedKubeconfig)
	for i, dir := range resolvedKubeconfigDirs {
		resolvedKubeconfigDirs[i] = desktopenv.ResolveLaunchPath(dir)
	}

	// The device flow and consent page must identify this build and target the
	// same control plane the CLI would — Desktop starts the same shared server.
	cloud.Version = version
	hubAPIURL, hubAppURL, err := cloud.ResolveHubOriginsFromEnv()
	if err != nil {
		log.Printf("ERROR: %v", err)
		os.Exit(1)
	}

	// A configured port is honored as-is. Otherwise reuse the last launch's
	// port, so the webview keeps its origin and storage.
	desktopPort := fileCfg.PortOr(0)
	desktopPortRemembered := desktopPort == 0
	if desktopPortRemembered {
		desktopPort = lastDesktopPort(desktopPortPath())
	}

	cfg := app.AppConfig{
		Kubeconfig:                resolvedKubeconfig,
		KubeconfigDirs:            resolvedKubeconfigDirs,
		RestoreLastDesktopContext: fileCfg.RestoreLastDesktopContextOr(true),
		Namespace:                 resolvedNamespace,
		Namespaces:                resolvedNamespaces,
		Port:                      desktopPort,
		PortFallback:              desktopPortRemembered,
		ListenAddress:             "127.0.0.1",
		DevMode:                   false,
		EnablePprof:               enablePprof,
		HistoryLimit:              *historyLimit,
		DebugEvents:               *debugEvents,
		FakeInCluster:             *fakeInCluster,
		DisableHelmWrite:          *disableHelmWrite,
		ShowSecretsInLogs:         *showSecretsInLogs,
		DisableExec:               *disableExec,
		DisableAutoPortForward:    *disableAutoPortForward,
		PodShellDefault:           *podShellDefault,
		TimelineStorage:           *timelineStorage,
		TimelineDBPath:            desktopenv.ResolveLaunchPath(*timelineDBPath),
		TimelinePostgresDSN:       os.Getenv("RADAR_TIMELINE_POSTGRES_DSN"),
		TimelineRetention:         *timelineRetention,
		TimelineMaxSizeBytes:      timelineMaxSizeBytes,
		PrometheusURL:             *prometheusURL,
		PrometheusURLFlag:         prometheusURLFlagSet,
		OpenCostCurrency:          normalizedOpenCostCurrency,
		CostSource:                fileCfg.CostSource,
		KubecostURL:               fileCfg.KubecostURL,
		KubecostAPIKey:            fileCfg.KubecostAPIKey,
		KubecostAPIKeyContext:     fileCfg.KubecostAPIKeyContext,
		KubecostClusterID:         fileCfg.KubecostClusterID,
		KubecostClusterIDContext:  fileCfg.KubecostClusterIDContext,
		OpenCostFlagSet:           openCostCurrencyFlagSet,
		PrometheusHeaders:         fileCfg.PrometheusHeaders,
		PrometheusSavedURL:        fileCfg.PrometheusURL,
		PrometheusHeadersFromEnv:  fileCfg.PrometheusHeadersFromEnv,
		Version:                   version,
		HubAPIURL:                 hubAPIURL,
		HubAppURL:                 hubAppURL,
		MCPEnabled:                mcpMode.Enabled,
		MCPReadOnly:               mcpMode.ReadOnly,
		MCPExecTools:              mcpFlags.ExecToolsEnabled(),
		MCPHTTPTools:              mcpFlags.HTTPToolsEnabled(),
		AIHistory:                 fileCfg.AIHistoryOr(true),
		AIHistoryDBPath:           desktopenv.ResolveLaunchPath(fileCfg.AIHistoryDBPath),
	}

	if !cfg.RestoreLastDesktopContext {
		app.ForgetLastContext()
	}

	app.SetGlobals(cfg)
	versionpkg.SetDesktop(true)
	// Someone is at the window to click Retry, so stop re-running a failing
	// sign-in plugin (which may open a browser tab each time) after a few tries.
	k8s.SetAutomaticRetryLimit(3)
	// Installs the in-app updater can't replace (AppImage, .deb/.rpm, a folder
	// Radar can't write to) get no updater (below) and no cleanup of an .old
	// file Radar didn't make; the UI says how to update instead.
	updateMode := updater.DetectMode()
	versionpkg.SetManualUpdate(string(updateMode))
	desktopenv.SetGPUPolicy(gpuPolicyName(linuxGPUPolicy))

	if updateMode == updater.ModeInPlace {
		updater.CleanupOldUpdate()
	}

	// The CLI's --max-scope-candidates, applied the same way the CLI applies it.
	k8s.EnableReachabilityChecks()
	k8s.ConfigureDeadlines(k8s.DeadlineOptions{MaxScopeCandidates: fileCfg.MaxScopeCandidates})

	// Initialize K8s client — if this fails (e.g., no kubeconfig found, or more
	// namespaces than Radar checks), still start the UI so the user sees the
	// error instead of a silent exit.
	app.LoadCustomRelations()

	k8sInitErr := app.InitializeK8s(cfg)
	k8sInitErr = withNamespaceCountCheck(k8sInitErr, cfg.Namespaces)
	if k8sInitErr != nil {
		log.Printf("K8s init failed (will show in UI): %v", k8sInitErr)
		status, blockConnect := initFailureStatus(k8sInitErr, k8s.GetContextName(), namespacesFlagSet, config.Path())
		if blockConnect {
			k8s.BlockClusterAccess(errors.New(status.Error))
		}
		k8s.SetConnectionStatus(status)
	}

	timelineStoreCfg, err := app.BuildTimelineStoreConfig(cfg)
	if err != nil {
		log.Fatalf("Invalid timeline configuration: %v", err)
	}
	cfg = app.RegisterCallbacks(cfg, timelineStoreCfg)

	// Create server and attach desktop updater
	srv := app.CreateServer(cfg)
	app.WatchCustomRelations(srv)
	if updateMode == updater.ModeInPlace {
		srv.SetUpdater(updater.New())
	}

	// Start server and wait until it's accepting connections
	ready := make(chan struct{})
	go func() {
		if err := srv.StartWithReady(ready); err != nil {
			log.Printf("Server error: %v", err)
			os.Exit(1)
		}
	}()
	<-ready

	// Write port file so MCP clients can discover the running server
	app.WriteMCPPortFile(srv.ActualAddr(), srv.BasePath())

	// Initialize cluster in background (browser will see progress via SSE)
	if k8sInitErr == nil {
		go app.InitializeCluster()
	}

	// Track opens and maybe prompt to star (non-blocking)
	app.MaybePromptGitHubStar()

	windowTitle := formatWindowTitle(k8s.GetContextName())

	desktopApp := NewDesktopApp(srv, timelineStoreCfg)
	desktopApp.loadZoom(desktopStatePath(desktopZoomFile))
	if desktopPortRemembered {
		desktopApp.onWindowReady = func() {
			go rememberDesktopPort(desktopPortPath(), desktopPort, srv.ActualPort(), portOwner, loopbackPortBindable)
		}
	}
	// macOS only. Wails maps this to `[NSApp hide:]`, which leaves the dock icon
	// in place, so a dock click or Cmd+Tab brings the window back. The other
	// platforms have no such affordance: GTK hides the window on delete-event and
	// Windows drops the taskbar entry, and Wails v2 ships no tray icon, so a
	// hidden window there is only recoverable by killing the process.
	hideOnClose := goruntime.GOOS == "darwin"

	desktopApp.setMenu(createMenu(desktopApp, version, goruntime.GOOS))
	// The page drives the frameless window's title bar through the Wails
	// runtime, so it must be allowed to talk to it (titlebar.go).
	bindingsOrigins := ""
	if customTitleBar {
		bindingsOrigins = "http://" + net.JoinHostPort("127.0.0.1", strconv.Itoa(srv.ActualPort()))
	}

	disableTextSubstitutions()

	// The address actually bound, not "localhost", which may resolve to [::1]
	// where another service can hold the same port.
	startPage := NewRedirectHandler(net.JoinHostPort("127.0.0.1", strconv.Itoa(srv.ActualPort())), cfg.Namespace, cfg.Namespaces)
	if pageScalesItself {
		startPage.zoom = func() float64 { return desktopApp.pageZoom(desktopApp.currentZoom()) }
	}

	// Pick a roomy default window on large displays (1920x1150) while clamping
	// cleanly to smaller laptop/high-DPI screens before Wails creates the window.
	winW, winH, minW, minH, startState := initialWindowBounds(primaryScreenBounds())

	// Run Wails application
	err = wails.Run(&options.App{
		Title:            windowTitle,
		Width:            winW,
		Height:           winH,
		MinWidth:         minW,
		MinHeight:        minH,
		MaxWidth:         7680,
		MaxHeight:        4320,
		WindowStartState: startState,

		// Closing the window leaves the server running. Quit is explicit
		// (Cmd+Q / File → Quit).
		HideWindowOnClose: hideOnClose,

		AssetServer: &assetserver.Options{
			Handler: startPage,
		},

		Menu:                   desktopApp.menu,
		Frameless:              customTitleBar,
		BindingsAllowedOrigins: bindingsOrigins,

		BackgroundColour: options.NewRGBA(10, 10, 15, 255),

		OnStartup:     desktopApp.startup,
		OnDomReady:    desktopApp.domReady,
		OnBeforeClose: desktopApp.beforeClose,
		OnShutdown:    desktopApp.shutdown,

		Bind: []any{
			desktopApp,
		},

		Mac: &mac.Options{
			TitleBar: mac.TitleBarDefault(),
			About: &mac.AboutInfo{
				Title:   "Radar",
				Message: aboutText(version),
			},
		},

		// Ctrl+wheel would zoom WebView2 on top of the saved zoom, out of reach
		// of Reset Zoom.
		Windows: &windows.Options{
			ZoomFactor:           float64(desktopApp.startZoom) / 100,
			IsZoomControlEnabled: false,
		},

		Linux: &linux.Options{
			ProgramName:      "radar",
			WebviewGpuPolicy: linuxGPUPolicy,
		},
	})

	if err != nil {
		log.Fatalf("Wails error: %v", err)
	}
}
