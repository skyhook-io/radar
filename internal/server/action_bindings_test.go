package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"

	cnpgsvc "github.com/skyhook-io/radar/internal/cnpg"
	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/internal/resourceactions"
	velerosvc "github.com/skyhook-io/radar/internal/velero"
)

// nonActionAPIRoutes is the exact, closed allowlist of write-method /api routes
// and local GET session upgrades that intentionally do NOT bind to a cluster
// resource action in internal/resourceactions.
var nonActionAPIRoutes = map[string]string{
	// Read-only / preview POST queries.
	"POST /api/cnpg/clusters/{namespace}/{name}/protection/preview": "query: CNPG archiving preview (read-only)",
	"POST /api/gitops/write-evidence":                               "query: GitOps write-evidence lookup (read-only)",
	"POST /api/nodes/{name}/drain-plan":                             "query: node drain plan estimate (read-only)",
	"POST /api/resource-actions/{group}/{kind}/{verb}/access":       "query: D4 resource-action RBAC check (read-only)",
	"POST /api/resource-actions/{group}/{kind}/{verb}/preview":      "query: D4 resource-action preview (read-only)",
	"POST /api/resource-actions/{group}/{kind}/{verb}/observe":      "query: D4 resource-action dispatch observation (read-only)",
	"POST /api/resources/preview":                                   "query: dry-run YAML preview (read-only)",
	"POST /api/resources/schemas":                                   "query: OpenAPI schema lookup (read-only)",
	"POST /api/sveltos/applied":                                     "query: Sveltos batch applied evidence (read-only)",
	"POST /api/sveltos/join-inventory":                              "query: Sveltos fleet join inventory (read-only)",
	"POST /api/sveltos/overview":                                    "query: Sveltos overview with target filter body (read-only)",
	"POST /api/workloads/health":                                    "query: batch workload health grading (read-only)",
	"POST /api/helm/releases/{namespace}/{name}/source/preview":     "query: Helm source values preview (read-only)",
	"POST /api/helm/releases/{namespace}/{name}/values/preview":     "query: Helm values preview (read-only)",
	"POST /api/opencost/application":                                "query: OpenCost application query (read-only)",
	"POST /api/opencost/application/trend":                          "query: OpenCost application trend query (read-only)",
	"POST /api/prometheus/rightsizing/scan":                         "query: Prometheus rightsizing scan start (read-only)",
	"DELETE /api/prometheus/rightsizing/scan/{scanId}":              "local-management: cancel/clear in-memory rightsizing scan",

	// Local session upgrades and local connection/context controls.
	"GET /api/local-terminal":                  "local-management: local host shell WebSocket upgrade (non-cluster)",
	"POST /api/contexts/{name}":                "local-management: switch active local kubeconfig context",
	"POST /api/cluster/namespace":              "local-management: switch active UI/session namespace filter",
	"POST /api/connection/retry":               "local-management: retry local cluster connection",
	"POST /api/prometheus/connect":             "local-management: reconnect Prometheus metrics client",
	"POST /api/agent/metrics-source/refresh":   "local-management: refresh Hub metrics source selection",
	"POST /api/agent/custom-relations/refresh": "local-management: fetch Hub relationship rules",
	"POST /api/traffic/source":                 "local-management: select active traffic data source",
	"POST /api/traffic/connect":                "local-management: connect traffic data source",

	// Local Helm chart repository / OCI source configuration (non-cluster).
	"POST /api/helm/repositories":               "settings: add local Helm chart repository",
	"POST /api/helm/repositories/{name}/update": "local-management: refresh local Helm repository index",
	"POST /api/helm/oci-sources":                "settings: add local Helm OCI chart source",
	"DELETE /api/helm/oci-sources":              "settings: remove local Helm OCI chart source",

	// Local AI investigation run lifecycle & consent.
	"POST /api/diagnose/runs":            "local-management: start local AI investigation run",
	"POST /api/diagnose/runs/{id}/turns": "local-management: send follow-up turn to local AI run",
	"POST /api/diagnose/runs/{id}/stop":  "local-management: stop local AI investigation run",
	"POST /api/diagnose/history/clear":   "local-management: clear local AI investigation history",
	"POST /api/diagnose/consent":         "settings: persist local AI investigation consent",

	// Local Cloud Connect driver state (start itself is bound as a cluster action).
	"POST /api/cloud/install/prepare": "local-management: render/preflight Cloud Connect chart (read-only)",
	"POST /api/cloud/install/cancel":  "local-management: cancel local Cloud Connect driver state",
	"POST /api/cloud/install/dismiss": "local-management: dismiss local Cloud Connect prompt",

	// Local settings, startup config, integration config, usage data, UI state.
	"PUT /api/settings":                            "settings: persist user UI settings",
	"PUT /api/settings/audit":                      "settings: persist cluster audit settings",
	"PUT /api/config":                              "settings: persist startup config",
	"PUT /api/integrations/prometheus":             "settings: persist Prometheus URL setting",
	"PUT /api/integrations/cost":                   "settings: persist cost source setting",
	"PUT /api/integrations/argocd":                 "settings: persist Argo CD integration config",
	"PUT /api/integrations/connections":            "settings: persist local integration connection",
	"PUT /api/substrate/connection":                "settings: persist the local Agent Substrate connection",
	"POST /api/integrations/openobserve/setup":     "settings: configure local OpenObserve connection",
	"DELETE /api/integrations/openobserve":         "settings: remove local OpenObserve connections",
	"DELETE /api/integrations/openobserve/cluster": "settings: remove cluster OpenObserve mapping",
	"PUT /api/usage-data":                          "settings: persist opt-in usage telemetry preference",
	"POST /api/usage-data/event":                   "local-management: record local usage counter",
	"POST /api/usage-data/prompt-shown":            "local-management: record local usage prompt dismissal",
	"POST /api/version-check/browser":              "local-management: browser-side version check state",
	"POST /api/github/star":                        "local-management: trigger GitHub star helper",
	"POST /api/github/dismiss":                     "local-management: dismiss GitHub star banner",
	"POST /api/whats-new/seen":                     "local-management: record seen release notes version",
	"POST /api/poll/shown":                         "local-management: record that the feedback poll card showed",
	"POST /api/poll/dismiss":                       "local-management: snooze or turn off the feedback poll",
	"POST /api/poll/submit":                        "local-management: relay feedback poll answers the user sent",

	// Desktop OS helpers.
	"POST /api/desktop/open-url":     "local-management: desktop open external URL",
	"POST /api/desktop/open-file":    "local-management: desktop open local file",
	"POST /api/desktop/open-folder":  "local-management: desktop open local folder",
	"POST /api/desktop/save-file":    "local-management: desktop save local file dialog",
	"POST /api/desktop/update":       "local-management: desktop binary update download",
	"POST /api/desktop/update/apply": "local-management: desktop binary update apply",
}

// mcpOnlyCatalogActions are concrete catalog actions exposed only via MCP (no HTTP route).
var mcpOnlyCatalogActions = map[resourceactions.ActionID]bool{
	resourceactions.ActionResourcePatch: true, // MCP patch_resource (HTTP uses PUT update / POST apply)
}

func TestHTTPRouteWalkBindsAllEffectfulRoutesAndGETSessionUpgrades(t *testing.T) {
	reg := resourceactions.Default()
	srv := New(Config{DevMode: true})

	seenNonAction := map[string]bool{}
	seenActionIDs := map[resourceactions.ActionID]bool{}
	boundRoutes := map[string]resourceactions.RouteBinding{}

	err := chi.Walk(srv.router, func(method, route string, handler http.Handler, _ ...func(http.Handler) http.Handler) error {
		if !strings.HasPrefix(route, "/api/") {
			return nil
		}
		key := method + " " + route
		bound, isBound := handler.(*resourceactions.BoundHTTPHandler)
		_, isNonAction := nonActionAPIRoutes[key]

		if isBound && isNonAction {
			t.Errorf("route %q is both bound to %v and listed in nonActionAPIRoutes", key, bound.Binding.ActionIDs)
		}
		if isNonAction {
			seenNonAction[key] = true
		}

		isWriteMethod := !slices.Contains([]string{http.MethodGet, http.MethodHead, http.MethodOptions, http.MethodTrace, http.MethodConnect}, method)
		if isWriteMethod && !isBound && !isNonAction {
			t.Errorf("unclassified write-method route %q: bind it to internal/resourceactions or explicitly classify it in nonActionAPIRoutes", key)
		}

		if isBound {
			binding := bound.Binding
			if len(binding.ActionIDs) == 0 {
				t.Errorf("bound route %q declares no ActionIDs", key)
			}
			for _, id := range binding.ActionIDs {
				if _, ok := reg.LookupByID(id); !ok {
					t.Errorf("bound route %q references unregistered ActionID %q", key, id)
				}
				seenActionIDs[id] = true
			}
			boundRoutes[key] = binding
		}
		return nil
	})
	if err != nil {
		t.Fatalf("chi.Walk failed: %v", err)
	}

	for route := range nonActionAPIRoutes {
		if !seenNonAction[route] {
			t.Errorf("nonActionAPIRoutes lists %q which is not a mounted route", route)
		}
	}

	// Explicit GET session upgrade, port-forward lifecycle split, Helm transport aliases, and CAPI connect.
	for route, wantID := range map[string]resourceactions.ActionID{
		"GET /api/pods/{namespace}/{name}/exec":                            resourceactions.ActionPodExec,
		"POST /api/portforwards":                                           resourceactions.ActionPodPortForward,
		"DELETE /api/portforwards/{id}":                                    resourceactions.ActionPodPortForwardStop,
		"POST /api/helm/releases":                                          resourceactions.ActionHelmInstall,
		"POST /api/helm/releases/install-stream":                           resourceactions.ActionHelmInstall,
		"POST /api/helm/releases/{namespace}/{name}/upgrade":               resourceactions.ActionHelmUpgrade,
		"POST /api/helm/releases/{namespace}/{name}/upgrade-stream":        resourceactions.ActionHelmUpgrade,
		"POST /api/helm/releases/{namespace}/{name}/source/upgrade":        resourceactions.ActionHelmUpgrade,
		"POST /api/helm/releases/{namespace}/{name}/source/upgrade-stream": resourceactions.ActionHelmUpgrade,
		"POST /api/helm/releases/{namespace}/{name}/rollback":              resourceactions.ActionHelmRollback,
		"POST /api/helm/releases/{namespace}/{name}/rollback-stream":       resourceactions.ActionHelmRollback,
		"PUT /api/helm/releases/{namespace}/{name}/values":                 resourceactions.ActionHelmApplyValues,
		"PUT /api/helm/releases/{namespace}/{name}/source":                 resourceactions.ActionHelmSetSource,
		"DELETE /api/helm/releases/{namespace}/{name}":                     resourceactions.ActionHelmUninstall,
		"POST /api/capi/clusters/{ns}/{name}/connect":                      resourceactions.ActionCAPIClusterConnect,
	} {
		b, ok := boundRoutes[route]
		if !ok || !slices.Equal(b.ActionIDs, []resourceactions.ActionID{wantID}) {
			t.Errorf("route %q binding = %v (ok=%v), want [%s]", route, b.ActionIDs, ok, wantID)
		}
	}

	// Every HTTP-reachable action in the catalog must be bound on the mounted router.
	for _, entry := range reg.Entries() {
		if mcpOnlyCatalogActions[entry.ID] {
			continue
		}
		if !seenActionIDs[entry.ID] {
			t.Errorf("catalog action %q is not bound to any mounted HTTP route", entry.ID)
		}
	}

	expectSet := func(route string, want []resourceactions.ActionID) {
		t.Helper()
		b, ok := boundRoutes[route]
		if !ok {
			t.Errorf("missing bound route %q", route)
			return
		}
		got := slices.Clone(b.ActionIDs)
		wantSorted := slices.Clone(want)
		slices.Sort(got)
		slices.Sort(wantSorted)
		if !slices.Equal(got, wantSorted) {
			t.Errorf("route %q ActionIDs = %v, want %v", route, got, wantSorted)
		}
	}

	expectSet("POST /api/workloads/{kind}/{namespace}/{name}/restart", []resourceactions.ActionID{
		"apps/Deployment/restart",
		"apps/StatefulSet/restart",
		"apps/DaemonSet/restart",
		"argoproj.io/Rollout/restart",
	})
	expectSet("POST /api/workloads/{kind}/{namespace}/{name}/scale", []resourceactions.ActionID{
		"apps/Deployment/scale",
		"apps/StatefulSet/scale",
		"argoproj.io/Rollout/scale",
	})
	expectSet("POST /api/workloads/{kind}/{namespace}/{name}/images", []resourceactions.ActionID{
		"apps/Deployment/set-images",
		"apps/StatefulSet/set-images",
		"apps/DaemonSet/set-images",
		"argoproj.io/Rollout/set-images",
	})
	expectSet("POST /api/workloads/{kind}/{namespace}/{name}/rollback", []resourceactions.ActionID{
		"apps/Deployment/rollback",
		"apps/StatefulSet/rollback",
		"apps/DaemonSet/rollback",
		"argoproj.io/Rollout/rollback",
	})
	expectSet("POST /api/rollouts/{namespace}/{name}/{action}", []resourceactions.ActionID{
		"argoproj.io/Rollout/abort",
		"argoproj.io/Rollout/promote",
		"argoproj.io/Rollout/promote-full",
		"argoproj.io/Rollout/retry",
		"argoproj.io/Rollout/skip-step",
	})

	cnpgClusterWant := make([]resourceactions.ActionID, 0, len(cnpgsvc.ClusterActions()))
	for _, action := range cnpgsvc.ClusterActions() {
		cnpgClusterWant = append(cnpgClusterWant, resourceactions.ActionKey{Group: cnpgsvc.Group, Kind: "Cluster", Verb: action}.ID())
	}
	expectSet("POST /api/cnpg/clusters/{namespace}/{name}/actions/{action}", cnpgClusterWant)

	cnpgSchedWant := make([]resourceactions.ActionID, 0, len(cnpgsvc.ScheduleActions()))
	for _, action := range cnpgsvc.ScheduleActions() {
		cnpgSchedWant = append(cnpgSchedWant, resourceactions.ActionKey{Group: cnpgsvc.Group, Kind: "ScheduledBackup", Verb: action}.ID())
	}
	expectSet("POST /api/cnpg/scheduledbackups/{namespace}/{name}/actions/{action}", cnpgSchedWant)

	cnpgPoolerWant := make([]resourceactions.ActionID, 0, len(cnpgsvc.PoolerActions()))
	for _, action := range cnpgsvc.PoolerActions() {
		cnpgPoolerWant = append(cnpgPoolerWant, resourceactions.ActionKey{Group: cnpgsvc.Group, Kind: "Pooler", Verb: action}.ID())
	}
	expectSet("POST /api/cnpg/poolers/{namespace}/{name}/actions/{action}", cnpgPoolerWant)

	for _, verb := range velerosvc.RunArtifactVerbs() {
		expectSet("POST /api/velero/{kind}/{namespace}/{name}/"+verb, resourceactions.VeleroRunArtifactActionIDs(verb))
	}
	for _, verb := range []string{"reconcile", "sync-with-source", "suspend", "resume"} {
		expectSet("POST /api/flux/{kind}/{namespace}/{name}/"+verb, resourceactions.FluxActionIDs(verb))
	}
}

func TestBoundHTTPHandlersPreserveNativeBehaviorAndDispatch(t *testing.T) {
	router, dyn := reviewedRestartRouter(t, reviewedDeployment())
	previousStatus := k8s.GetConnectionStatus()
	k8s.PublishTestConnectionStatus(k8s.ConnectionStatus{State: k8s.StateConnected})
	t.Cleanup(func() { k8s.PublishTestConnectionStatus(previousStatus) })

	// 1. Representative live HTTP calls through bound routes hit their existing operations.
	{
		req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1/api/workloads/deployments/prod/web/pause", nil)
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("POST pause status = %d, want 200 (body %s)", w.Code, w.Body.String())
		}
		var body map[string]string
		if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil || body["message"] != "Deployment paused" {
			t.Fatalf("POST pause body = %s, want Deployment paused", w.Body.String())
		}
	}
	// Scale preserves existing native validation ({} -> 0 replicas, >10000 -> 400).
	{
		req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1/api/workloads/deployments/prod/web/scale", strings.NewReader(`{}`))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("POST scale {} status = %d, want 200 (body %s)", w.Code, w.Body.String())
		}
		req = httptest.NewRequest(http.MethodPost, "http://127.0.0.1/api/workloads/deployments/prod/web/scale", strings.NewReader(`{"replicas":10001}`))
		req.Header.Set("Content-Type", "application/json")
		w = httptest.NewRecorder()
		router.ServeHTTP(w, req)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("POST scale 10001 status = %d, want 400 (body %s)", w.Code, w.Body.String())
		}
	}

	actionsBeforeRejects := len(dyn.Actions())

	// 2. Provider and kind-spelling edge cases keep their native rejections without reaching K8s.
	for _, kind := range []string{"backup", "restore"} {
		req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1/api/velero/"+kind+"/velero/nightly/messages", nil)
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		if w.Code != http.StatusBadRequest {
			t.Errorf("POST /api/velero/%s/.../messages status = %d, want 400", kind, w.Code)
		}
	}
	for _, tc := range []struct {
		path string
		body string
	}{
		{"/api/rollouts/prod/web/bogus", ""},
		{"/api/workloads/deploy/prod/web/pause", ""},
		{"/api/workloads/deploy/prod/web/restart", ""},
		{"/api/workloads/ro/prod/web/restart", ""},
		{"/api/workloads/deploy/prod/web/scale", `{"replicas":2}`},
	} {
		req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1"+tc.path, strings.NewReader(tc.body))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		if w.Code != http.StatusBadRequest {
			t.Errorf("POST %s status = %d, want 400 (body %s)", tc.path, w.Code, w.Body.String())
		}
	}
	if len(dyn.Actions()) != actionsBeforeRejects {
		t.Fatalf("rejected requests reached Kubernetes: %v", dyn.Actions()[actionsBeforeRejects:])
	}

	// 3. Bound DELETE /api/portforwards/{id} preserves native session close and 404 behavior.
	{
		pfSrv := &Server{listenAddress: "0.0.0.0", portForwards: newPortForwardManager()}
		pfRouter := chi.NewRouter()
		pfSrv.setupAppRoutes(pfRouter)
		t.Cleanup(pfSrv.portForwards.stopAll)

		req := httptest.NewRequest(http.MethodDelete, "http://127.0.0.1/api/portforwards/nonexistent-session", nil)
		w := httptest.NewRecorder()
		pfRouter.ServeHTTP(w, req)
		if w.Code != http.StatusNotFound {
			t.Fatalf("DELETE missing portforward status = %d, want 404", w.Code)
		}

		admission, err := k8s.CaptureServingConnection()
		if err != nil {
			t.Fatalf("capture serving connection: %v", err)
		}
		stopCh := make(chan struct{})
		sessionID, ok := pfSrv.portForwards.register(&PortForwardSession{Status: "running", stopCh: stopCh}, admission)
		if !ok {
			t.Fatal("register portforward under live admission returned false")
		}

		req = httptest.NewRequest(http.MethodDelete, "http://127.0.0.1/api/portforwards/"+sessionID, nil)
		w = httptest.NewRecorder()
		pfRouter.ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("DELETE active portforward status = %d, want 200", w.Code)
		}
		select {
		case <-stopCh:
		default:
			t.Fatal("expected DELETE /api/portforwards/{id} to close session stopCh")
		}
	}

	// 4. Flux sync-with-source refuses GitRepository with 400 (only Kustomization and HelmRelease support it).
	{
		gitRepoGVR := schema.GroupVersionResource{Group: "source.toolkit.fluxcd.io", Version: "v1", Resource: "gitrepositories"}
		fluxDyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(
			runtime.NewScheme(),
			map[schema.GroupVersionResource]string{gitRepoGVR: "GitRepositoryList"},
			&unstructured.Unstructured{Object: map[string]any{
				"apiVersion": "source.toolkit.fluxcd.io/v1",
				"kind":       "GitRepository",
				"metadata":   map[string]any{"name": "podinfo", "namespace": "flux-system"},
				"spec":       map[string]any{"url": "https://example.invalid/podinfo"},
			}},
		)
		if err := k8s.InitTestDynamicResourceCache(fluxDyn, []k8s.APIResource{
			{Group: "source.toolkit.fluxcd.io", Version: "v1", Kind: "GitRepository", Name: "gitrepositories", Namespaced: true, IsCRD: true},
		}); err != nil {
			t.Fatalf("seed flux dynamic cache: %v", err)
		}
		t.Cleanup(k8s.ResetTestDynamicState)

		req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1/api/flux/gitrepository/flux-system/podinfo/sync-with-source", nil)
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("POST /api/flux/gitrepository/.../sync-with-source status = %d, want 400 (body %s)", w.Code, w.Body.String())
		}
	}
}
