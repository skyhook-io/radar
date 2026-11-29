package k8s

import (
	"go/ast"
	"go/build"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestNoClusterGlobals(t *testing.T) {
	for _, dir := range []string{
		".", "../portforward", "../helm", "../prometheus", "../argocd", "../opencost", "../traffic", "../openobserve", "../connections", "../connectionruntime", "../server", "../mcp",
		"../audit", "../auditcontext", "../issues", "../issuecorrelation", "../meaningfulchanges", "../search", "../kueuevisibility", "../upgrade", "../vulnerabilities", "../summarycontext", "../images", "../trace", "../servicehttp", "../reachability",
	} {
		t.Run(filepath.Base(dir), func(t *testing.T) { checkClusterGlobals(t, dir) })
	}
}

func checkClusterGlobals(t *testing.T, dir string) {
	denied := []string{
		"github.com/skyhook-io/radar/internal/helm.UninstallMemo", "*github.com/skyhook-io/radar/internal/helm.UninstallMemo",
		"github.com/skyhook-io/radar/internal/portforward.Handles", "*github.com/skyhook-io/radar/internal/portforward.Handles",
		"resourceObservers", "*resourceObservers",
		"github.com/skyhook-io/radar/internal/portforward.Manager", "*github.com/skyhook-io/radar/internal/portforward.Manager",
		"map[*github.com/skyhook-io/radar/internal/portforward.Handle]struct{}", "*github.com/skyhook-io/radar/internal/portforward.Handle",
		"*k8s.io/client-go/kubernetes.Clientset", "k8s.io/client-go/kubernetes.Interface",
		"*k8s.io/client-go/rest.Config", "k8s.io/client-go/dynamic.Interface",
		"*k8s.io/client-go/discovery.DiscoveryClient", "k8s.io/client-go/discovery.DiscoveryInterface",
		"*sharedKubernetesClients", "*ResourceDiscovery", "*permissionState",
		"DynamicResourceCache", "*DynamicResourceCache", "connectionDynamicCache", "*connectionDynamicCache",
		"github.com/skyhook-io/radar/pkg/k8score.DynamicResourceCache", "*github.com/skyhook-io/radar/pkg/k8score.DynamicResourceCache",
		"*github.com/skyhook-io/radar/pkg/k8score.MetricsHistoryStore", "github.com/skyhook-io/radar/pkg/k8score.MetricsHistoryStore",
		"*ResourceCache", "connectionCache", "*connectionCache", "recreateStash", "*recreateStash", "recreateEntry", "*recreateEntry", "map[string]recreateEntry",
		"*github.com/skyhook-io/radar/pkg/timeline.TombstoneCache", "github.com/skyhook-io/radar/pkg/timeline.TombstoneCache",
		"connectionPolicyReports", "*connectionPolicyReports", "policyReportSnapshot", "*policyReportSnapshot", "PolicyReportStatus", "*PolicyReportStatus", "KyvernoStatus", "*KyvernoStatus",
		"github.com/skyhook-io/radar/pkg/policyreports.Index", "*github.com/skyhook-io/radar/pkg/policyreports.Index",
		"*PermissionCheckResult", "*Capabilities", "userCapEntry", "*userCapEntry", "userNSCapEntry", "*userNSCapEntry",
	}
	pkg, err := build.ImportDir(dir, 0)
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	var files []*ast.File
	for _, name := range pkg.GoFiles {
		f, err := parser.ParseFile(fset, filepath.Join(dir, name), nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		files = append(files, f)
	}

	// Resolve constructor results (including multi-result initializers) and
	// import aliases using the same dependency versions the test was built with.
	out, err := exec.Command("go", "list", "-deps", "-export", "-f", "{{.ImportPath}} {{.Export}}", dir).Output()
	if err != nil {
		t.Fatal(err)
	}
	exports := map[string]string{}
	for line := range strings.SplitSeq(string(out), "\n") {
		path, archive, ok := strings.Cut(line, " ")
		if ok {
			exports[path] = archive
		}
	}
	conf := types.Config{Importer: importer.ForCompiler(fset, "gc", func(path string) (io.ReadCloser, error) {
		return os.Open(exports[path])
	})}
	info := &types.Info{Defs: map[*ast.Ident]types.Object{}, Uses: map[*ast.Ident]types.Object{}}
	checked, err := conf.Check("github.com/skyhook-io/radar/internal/"+pkg.Name, fset, files, info)
	if err != nil {
		t.Fatal(err)
	}
	removed := map[string][]string{
		"helm":        {"uninstallStarts"},
		"k8s":         {"SetSessionStopper", "sessionStopFunc", "RestartTrafficSubsystem", "RegisterTrafficFuncs", "RegisterPrometheusFuncs", "RegisterCostResetFunc", "trafficResetFunc", "trafficReinitFunc", "prometheusResetFunc", "prometheusReinitFunc", "costResetFunc", "resourceObserversMu", "resourceObservers", "OnResourceObserved", "notifyResourceObservers"},
		"portforward": {"onForwardLost", "SetOnForwardLost"},
		"prometheus": {"discoveryGate", "RegisterRediscoverySignals", "observeResourceChange", "globalClient", "GetClient", "ClientForOperation", "clientMu",
			"activeRelay", "relayHooks", "relayHooksMu", "notifyRelayChange", "OnRelayChange", "EnableRelay", "DisableRelay", "RelayActive", "OperatorScopeDuringRelay",
			"scanManager", "RightsizingScans", "note", "noteMu", "SetSourceNote", "ConnectionSource", "Reinitialize", "Initialize", "Reset", "Retire",
			"Configure", "SetManualURL", "SetHeaders", "HasHeaders", "CurrentHeaders", "CurrentConfig", "SetWorkloadMetricsScope", "Availability", "Prewarm"},
		"argocd": {"defaultManager", "CurrentManager", "ReadMayRecover", "ManagedResourcesCached", "ApplicationHealthCached", "RevisionMetadataCached", "RepositoriesCached",
			"SetConfig", "RestoreConfig", "SeedFromEnvVars", "SeedFromEnv", "SeedFromEnvFailed", "IsEnvManaged", "EnvManagedConfig", "EnvManagedError",
			"IsConfigured", "AnonymousReadAllowed", "TokenSet", "LastProbeError", "TokenContext", "TokenBinding", "TokenBindingUpgradeRequired",
			"Reset", "Get", "Probe", "Prewarm", "Connecting", "Retrying", "LastReadError", "Address", "RedactToken"},
		"opencost": {"defaultManager", "CurrentManager", "processCurrencyResolver", "PublishCurrencyResolver", "ResolveCurrency", "InvalidateCurrency", "Selected",
			"ConfigSnapshot", "Reset", "Configure", "ConfigureStartup", "DisableLocal", "IsEnvManaged", "EnvManagedError", "SelectedSourceSnapshot"},
		"traffic": {"manager", "initOnce", "metricsConfigMu", "metricsConfigGen", "configuredMetricsURL", "configuredMetricsHeaders", "configuredBeylaJobSelector",
			"SetMetricsConfig", "SetMetricsURL", "SetMetricsHeaders", "SetBeylaJobSelector", "BeylaJobSelector", "GetManager", "Initialize",
			"InitializeWithPortForwards", "ReinitializeWithPortForwards", "Reset"},
		"openobserve": {"Default"},
		"connections": {"RegisterRefresh", "Refresh", "refreshMu", "refreshOperation"},
		"upgrade":     {"upgradeScanMemoSingleton", "upgradeScanMemoSingletonOnce", "getUpgradeScanMemo"},
		"server":      {"lastUsageTrafficSource", "pfManager", "execManager", "StopAllSessions", "StopAllPortForwards", "StopAllExecSessions"},
	}
	for _, name := range removed[pkg.Name] {
		switch obj := checked.Scope().Lookup(name).(type) {
		case *types.Var, *types.Func:
			t.Errorf("%s: %s belongs to its owning connection or member", fset.Position(obj.Pos()), name)
		}
	}
	if pkg.Name == "connectionruntime" {
		runtime := checked.Scope().Lookup("Runtime").Type()
		for _, method := range []string{"Apply", "ActivateSwitch", "Refresh"} {
			if obj, _, _ := types.LookupFieldOrMethod(runtime, true, checked, method); obj != nil {
				t.Errorf("%s: %s must run through the checked edit and admission paths", fset.Position(obj.Pos()), method)
			}
		}
	}
	installedGetters := []string{
		"GetResourceCache", "GetDynamicResourceCache", "GetResourceDiscovery",
		"GetClient", "GetClientInterface", "GetConfig", "Current",
		"GetContextName", "ActiveClusterContext", "GetNamespaceScopeTarget",
		"SnapshotCaches", "ReadableCacheForKind",
		"UserClient", "UserDynamicClient", "UserConfig",
	}
	allowedGetterFuncs := map[string]map[string][]string{
		"mcp": {
			// Process-wide fallback permission cache keys unbound reads by installed client generation.
			"getPermCache": {"Current"},
		},
	}
	installedWrappers := []string{
		"GetServerVersion", "GetCachedPermissionResult", "ClassifyKindScope", "ReadableCacheForKind",
		"GetDynamicClient", "GetDiscoveryClient", "AllNamespaceNames",
		"GetPolicyReportIndex", "GetPolicyReportStatus",
		"MetricsAPIPath", "GetMetricsHistory", "GetSyncingResourceCache",
	}
	if pkg.Name == "server" {
		server := checked.Scope().Lookup("Server").Type()
		if obj, _, _ := types.LookupFieldOrMethod(server, true, checked, "openCostCurrency"); obj != nil {
			t.Errorf("%s: currency belongs to the integration set", fset.Position(obj.Pos()))
		}
		checkServerInstalledGetters(t, fset, files, info, installedGetters, installedWrappers)
		return
	}
	if pkg.Name == "k8s" {
		checkConnectionMethodGetters(t, fset, files, checked, info)
	}
	var bannedGetters []string
	switch pkg.Name {
	case "audit", "auditcontext", "issues", "issuecorrelation", "meaningfulchanges", "search",
		"kueuevisibility", "upgrade", "vulnerabilities", "summarycontext", "images", "trace",
		"servicehttp", "reachability", "mcp":
		bannedGetters = append(slices.Clone(installedGetters), installedWrappers...)
	case "helm", "prometheus", "argocd", "traffic":
		bannedGetters = installedGetters
	case "opencost":
		bannedGetters = []string{"GetResourceCache", "GetDynamicResourceCache"}
	}
	if len(bannedGetters) > 0 {
		allowed := allowedGetterFuncs[pkg.Name]
		checkIdent := func(ident *ast.Ident, enclosing string) {
			fn, ok := info.Uses[ident].(*types.Func)
			if !ok || fn.Signature().Recv() != nil || fn.Pkg() == nil || fn.Pkg().Path() != "github.com/skyhook-io/radar/internal/k8s" || !slices.Contains(bannedGetters, fn.Name()) {
				return
			}
			if slices.Contains(allowed[enclosing], fn.Name()) {
				return
			}
			t.Errorf("%s: %s must come from the captured connection", fset.Position(ident.Pos()), ident.Name)
		}
		for _, file := range files {
			ast.Inspect(file, func(n ast.Node) bool {
				switch node := n.(type) {
				case *ast.FuncDecl:
					if node.Body != nil {
						ast.Inspect(node.Body, func(inner ast.Node) bool {
							if ident, ok := inner.(*ast.Ident); ok {
								checkIdent(ident, node.Name.Name)
							}
							return true
						})
					}
					return false
				case *ast.Ident:
					checkIdent(node, "")
				}
				return true
			})
		}
	}
	for _, name := range checked.Scope().Names() {
		v, ok := checked.Scope().Lookup(name).(*types.Var)
		if !ok {
			continue
		}
		typ := types.Unalias(v.Type())
		// A package may re-export the pointee (internal/timeline does).
		// Resolve it inside both *T and atomic.Pointer[T].
		if named, ok := typ.(*types.Named); ok && named.Obj().Pkg() != nil &&
			named.Obj().Pkg().Path() == "sync/atomic" && named.Obj().Name() == "Pointer" {
			typ = types.NewPointer(named.TypeArgs().At(0))
		}
		if ptr, ok := typ.(*types.Pointer); ok {
			typ = types.NewPointer(types.Unalias(ptr.Elem()))
		}
		typeName := types.TypeString(typ, func(p *types.Package) string {
			if p == checked && pkg.Name == "k8s" {
				return ""
			}
			return p.Path()
		})
		// Reject other generic containers of the denied types as well.
		wrapped := slices.ContainsFunc(denied, func(d string) bool {
			return strings.HasSuffix(typeName, "["+strings.TrimPrefix(d, "*")+"]")
		})
		_, isMap := typ.Underlying().(*types.Map)
		cacheType := isMap || typeName == "sync.Map" || typeName == "golang.org/x/sync/singleflight.Group"
		lowerName := strings.ToLower(name)
		forwardMap := isMap && strings.Contains(typeName, "github.com/skyhook-io/radar/internal/portforward.")
		cacheName := strings.Contains(lowerName, "capabilit") || strings.Contains(lowerName, "perm")
		policyState := strings.Contains(lowerName, "kyverno") || strings.Contains(lowerName, "policyreport") || strings.Contains(lowerName, "warmup")
		policyCounter := policyState && (strings.HasSuffix(lowerName, "gen") || strings.HasSuffix(lowerName, "generation"))
		if name == "helmResetFunc" || name == "helmReinitFunc" {
			t.Errorf("%s: Helm operations use the request connection and need no switch callback", name)
		}
		// mcpPermCacheOnce initializes the unbound-caller fallback PermissionCache; bound requests use k8s.PermissionCacheFor.
		cacheOnce := strings.Contains(lowerName, "cacheonce") && !(pkg.Name == "mcp" && name == "mcpPermCacheOnce")
		if forwardMap || policyCounter || strings.Contains(lowerName, "cachegeneration") || cacheOnce || slices.Contains(denied, typeName) || wrapped || (cacheName && cacheType) {
			t.Errorf("%s: %s has type %s: cluster state belongs on *Connection", fset.Position(v.Pos()), name, typeName)
		}
	}
}

func checkConnectionMethodGetters(t *testing.T, fset *token.FileSet, files []*ast.File, pkg *types.Package, info *types.Info) {
	t.Helper()
	scope := pkg.Scope()
	current := scope.Lookup("Current")
	referencedObject := func(id *ast.Ident) types.Object {
		obj := info.Uses[id]
		if fn, ok := obj.(*types.Func); ok {
			return fn.Origin()
		}
		return obj
	}
	// References include taking a function or method as a value, even inside a closure.
	referrers := map[types.Object][]types.Object{}
	recordReferences := func(owner types.Object, body ast.Node) {
		for node := range ast.Preorder(body) {
			if id, ok := node.(*ast.Ident); ok {
				if obj := referencedObject(id); obj != nil && obj.Pkg() == pkg {
					referrers[obj] = append(referrers[obj], owner)
				}
			}
		}
	}

	connPtr := types.NewPointer(scope.Lookup("Connection").Type())
	var methods []*ast.FuncDecl
	for _, file := range files {
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			obj := info.Defs[fn.Name].(*types.Func)
			if recv := obj.Signature().Recv(); recv != nil && types.Identical(recv.Type(), connPtr) {
				methods = append(methods, fn)
				continue
			}
			recordReferences(obj, fn.Body)
		}
	}
	for _, init := range info.InitOrder {
		for _, v := range init.Lhs {
			if _, ok := v.Type().Underlying().(*types.Signature); ok {
				recordReferences(v, init.Rhs)
			}
		}
	}

	var pending []types.Object
	for _, name := range []string{"Current", "installedConn", "BoundOrCurrent"} {
		obj := scope.Lookup(name)
		if obj == nil {
			t.Fatalf("unknown installed-connection source %s", name)
		}
		pending = append(pending, obj)
	}
	denied := map[types.Object]bool{}
	for len(pending) > 0 {
		obj := pending[0]
		pending = pending[1:]
		if !denied[obj] {
			denied[obj] = true
			pending = append(pending, referrers[obj]...)
		}
	}

	for _, fn := range methods {
		receiver := info.Defs[fn.Name].(*types.Func).Signature().Recv()
		ast.Inspect(fn.Body, func(node ast.Node) bool {
			switch n := node.(type) {
			case *ast.BinaryExpr:
				if n.Op != token.EQL || !slices.Contains([]string{
					"cacheIsCurrent",           // Publication requires the cache's owner to still be installed.
					"accessibleNamespaces",     // A superseded namespace LIST must still fall back to its seeds.
					"permissionStateIsCurrent", // Permission checks report whether their result is still current.
				}, fn.Name.Name) {
					return true
				}
				left, right := n.X, n.Y
				if _, ok := right.(*ast.CallExpr); ok {
					left, right = right, left
				}
				call, ok := left.(*ast.CallExpr)
				recv, _ := right.(*ast.Ident)
				if ok && info.Uses[recv] == receiver {
					callee, _ := call.Fun.(*ast.Ident)
					return info.Uses[callee] != current
				}
			case *ast.Ident:
				if obj := referencedObject(n); denied[obj] {
					t.Errorf("%s: (*Connection).%s uses %s: use the connection's own state, not the installed connection's", fset.Position(n.Pos()), fn.Name, obj.Name())
				}
			}
			return true
		})
	}
}

func checkServerInstalledGetters(t *testing.T, fset *token.FileSet, files []*ast.File, info *types.Info, installedGetters, installedWrappers []string) {
	t.Helper()
	banned := append(slices.Clone(installedGetters), installedWrappers...)
	banned = append(banned,
		"SnapshotCaches",
		"GetPodMetrics", "GetNodeMetrics", "MetricsAPIPath", "ResolveMetricsGVR", "GetMetricsHistory",
		"GetPolicyReportIndex", "GetPolicyReportStatus", "GetKyvernoStatus",
		"GetCachedCapabilities", "GetContextNamespace", "GetClusterName", "HasNamespaceFallback",
	)
	allowed := map[string]bool{
		"(*Server).refreshAIEngine":                 true, // Long-lived AI run manager callback has no request context.
		"(*Server).handleSetActiveNamespace":        true, // Connection-lifecycle handler for namespace rescope.
		"(*Server).canReadUserSAR":                  true, // SSE change authorizer runs SARs on the installed cluster across switches.
		"(*Server).handleSwitchContext":             true, // Connection-lifecycle handler for context switching.
		"(*Server).handleConnectionStatus":          true, // Connection-lifecycle handler reporting installed connection status.
		"(*Server).handleConnectionRetry":           true, // Connection-lifecycle handler retrying the installed connection.
		"currentPermissionConnection":               true, // Server-wide permission cache key callback has no request context.
		"(*Server).newSSEChangeAuthorizer":          true, // Long-lived SSE stream memo keyed by the installed context name.
		"(*SSEBroadcaster).watchDeferredSync":       true, // SSE background worker has no request context.
		"(*SSEBroadcaster).watchResourceChanges":    true, // SSE background worker has no request context.
		"(*SSEBroadcaster).broadcastTopologyUpdate": true, // SSE broadcaster worker has no request context.
		"(*SSEBroadcaster).HandleSSE":               true, // SSE broadcaster stream handler is shared across switches.
		"(*Server).logStartupSummaryBlock":          true, // Startup banner logged once outside any request.
	}
	enclosingName := func(decl ast.Decl) string {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok {
			return "<package>"
		}
		if fn.Recv == nil || len(fn.Recv.List) == 0 {
			return fn.Name.Name
		}
		switch expr := fn.Recv.List[0].Type.(type) {
		case *ast.StarExpr:
			if id, ok := expr.X.(*ast.Ident); ok {
				return "(*" + id.Name + ")." + fn.Name.Name
			}
		case *ast.Ident:
			return "(" + expr.Name + ")." + fn.Name.Name
		}
		return fn.Name.Name
	}
	for _, file := range files {
		for _, decl := range file.Decls {
			owner := enclosingName(decl)
			ast.Inspect(decl, func(node ast.Node) bool {
				ident, ok := node.(*ast.Ident)
				if !ok {
					return true
				}
				obj := info.Uses[ident]
				fn, ok := obj.(*types.Func)
				if !ok || fn.Signature().Recv() != nil || fn.Pkg() == nil || fn.Pkg().Path() != "github.com/skyhook-io/radar/internal/k8s" {
					return true
				}
				if slices.Contains(banned, fn.Name()) && !allowed[owner] {
					t.Errorf("%s: %s uses k8s.%s: read from the bound connection instead", fset.Position(ident.Pos()), owner, fn.Name())
				}
				return true
			})
		}
	}
}
