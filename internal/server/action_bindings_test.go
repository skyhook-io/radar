package server

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	cnpgsvc "github.com/skyhook-io/radar/internal/cnpg"
	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/internal/resourceactions"
	pkgactions "github.com/skyhook-io/radar/pkg/resourceactions"
)

// nonActionAPIRoutes is the exact, closed allowlist of write-method /api routes
// and local GET session upgrades that intentionally do NOT bind to a cluster
// resource action in internal/resourceactions (read-only/preview POST queries,
// local Radar settings/config, local session/desktop management).
var nonActionAPIRoutes = map[string]string{
	// Read-only / preview POST queries.
	"POST /api/workloads/{kind}/{namespace}/{name}/actions/access":         "query: reviewed workload action caller RBAC check (read-only)",
	"POST /api/workloads/{kind}/{namespace}/{name}/actions/preview":        "query: reviewed workload preview (read-only)",
	"POST /api/services/{namespace}/{name}/actions/access":                 "query: reviewed Service routing action caller RBAC check (read-only)",
	"POST /api/services/{namespace}/{name}/actions/preview":                "query: reviewed Service routing preview (read-only)",
	"POST /api/resource-actions/{group}/{kind}/{namespace}/{name}/preview": "query: typed reviewed resource action preview (read-only)",
	"POST /api/cnpg/clusters/{namespace}/{name}/protection/preview":        "query: CNPG archiving preview (read-only)",
	"POST /api/gitops/write-evidence":                                      "query: GitOps write-evidence lookup (read-only)",
	"POST /api/nodes/{name}/drain-plan":                                    "query: node drain plan estimate (read-only)",
	"POST /api/resources/preview":                                          "query: dry-run YAML preview (read-only)",
	"POST /api/resources/schemas":                                          "query: OpenAPI schema lookup (read-only)",
	"POST /api/helm/releases/{namespace}/{name}/source/preview":            "query: Helm source values preview (read-only)",
	"POST /api/helm/releases/{namespace}/{name}/values/preview":            "query: Helm values preview (read-only)",
	"POST /api/opencost/application":                                       "query: OpenCost application query (read-only)",
	"POST /api/opencost/application/trend":                                 "query: OpenCost application trend query (read-only)",
	"POST /api/prometheus/rightsizing/scan":                                "query: Prometheus rightsizing scan start (read-only)",
	"DELETE /api/prometheus/rightsizing/scan/{scanId}":                     "local-management: cancel/clear in-memory rightsizing scan",

	// Local session upgrades and local connection/context controls.
	"GET /api/local-terminal":                "local-management: local host shell WebSocket upgrade (non-cluster)",
	"POST /api/contexts/{name}":              "local-management: switch active local kubeconfig context",
	"POST /api/cluster/namespace":            "local-management: switch active UI/session namespace filter",
	"POST /api/connection/retry":             "local-management: retry local cluster connection",
	"POST /api/prometheus/connect":           "local-management: reconnect Prometheus metrics client",
	"POST /api/agent/metrics-source/refresh": "local-management: refresh Hub metrics source selection",
	"POST /api/traffic/source":               "local-management: select active traffic data source",
	"POST /api/traffic/connect":              "local-management: connect traffic data source",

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

	// Desktop OS helpers.
	"POST /api/desktop/open-url":     "local-management: desktop open external URL",
	"POST /api/desktop/open-file":    "local-management: desktop open local file",
	"POST /api/desktop/open-folder":  "local-management: desktop open local folder",
	"POST /api/desktop/save-file":    "local-management: desktop save local file dialog",
	"POST /api/desktop/update":       "local-management: desktop binary update download",
	"POST /api/desktop/update/apply": "local-management: desktop binary update apply",
}

// mcpOnlyCatalogActions are concrete catalog actions exposed only via MCP (no HTTP route).
var mcpOnlyCatalogActions = map[pkgactions.ActionID]bool{
	resourceactions.ActionResourcePatch: true, // MCP patch_resource (HTTP uses PUT update / POST apply)
}

func TestHTTPRouteWalkBindsAllEffectfulRoutesAndGETSessionUpgrades(t *testing.T) {
	reg := resourceactions.Default()
	srv := New(Config{DevMode: true})

	seenNonAction := map[string]bool{}
	seenActionIDs := map[pkgactions.ActionID]bool{}
	boundRoutes := map[string]resourceactions.RouteBinding{}

	err := chi.Walk(srv.router, func(method, route string, handler http.Handler, _ ...func(http.Handler) http.Handler) error {
		if !strings.HasPrefix(route, "/api/") {
			return nil
		}
		key := method + " " + route
		binding, isBound := resourceactions.UnwrapRouteBinding(handler)
		_, isNonAction := nonActionAPIRoutes[key]

		if isBound && isNonAction {
			t.Errorf("route %q is both bound to %v and listed in nonActionAPIRoutes", key, binding.ActionIDs)
		}
		if isNonAction {
			seenNonAction[key] = true
		}

		isWriteMethod := !slices.Contains([]string{http.MethodGet, http.MethodHead, http.MethodOptions, http.MethodTrace, http.MethodConnect}, method)
		if isWriteMethod && !isBound && !isNonAction {
			t.Errorf("unclassified write-method route %q: bind it to internal/resourceactions or explicitly classify it in nonActionAPIRoutes", key)
		}

		if isBound {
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

	// 1. No stale nonActionAPIRoutes entries.
	for route := range nonActionAPIRoutes {
		if !seenNonAction[route] {
			t.Errorf("nonActionAPIRoutes lists %q which is not a mounted route", route)
		}
	}

	// 2. Explicit GET session upgrades and port-forward lifecycle bindings.
	for route, wantID := range map[string]pkgactions.ActionID{
		"GET /api/pods/{namespace}/{name}/exec": resourceactions.ActionPodExec,
		"POST /api/portforwards":                resourceactions.ActionPodPortForward,
		"DELETE /api/portforwards/{id}":         resourceactions.ActionPodPortForwardStop,
	} {
		b, ok := boundRoutes[route]
		if !ok || !slices.Equal(b.ActionIDs, []pkgactions.ActionID{wantID}) {
			t.Errorf("route %q binding = %v (ok=%v), want [%s]", route, b.ActionIDs, ok, wantID)
		}
	}
	if !seenNonAction["GET /api/local-terminal"] {
		t.Fatal("GET /api/local-terminal was not observed as an explicit local session upgrade exception")
	}

	// 2b. Scalar, Service, and typed reviewed execute routes must have strictly
	// disjoint ActionIDs whose union matches the live ReviewedCapability projection.
	scalarExec := boundRoutes["POST /api/workloads/{kind}/{namespace}/{name}/actions/execute"]
	serviceExec := boundRoutes["POST /api/services/{namespace}/{name}/actions/execute"]
	typedExec := boundRoutes["POST /api/resource-actions/{group}/{kind}/{namespace}/{name}/execute"]
	if len(scalarExec.ActionIDs) != 13 || len(serviceExec.ActionIDs) != 1 || len(typedExec.ActionIDs) != 3 {
		t.Fatalf("scalar=%v service=%v typed=%v, want 13 scalar, 1 service, and 3 typed reviewed actions", scalarExec.ActionIDs, serviceExec.ActionIDs, typedExec.ActionIDs)
	}
	if slices.Contains(scalarExec.ActionIDs, pkgactions.ActionServiceSetSelectorLabel) {
		t.Errorf("Service-only action %q must not be bound to workload execute route: %v", pkgactions.ActionServiceSetSelectorLabel, scalarExec.ActionIDs)
	}
	if !slices.Contains(scalarExec.ActionIDs, pkgactions.ActionDeploymentSetPodTemplateLabel) {
		t.Errorf("workload execute route missing %q: %v", pkgactions.ActionDeploymentSetPodTemplateLabel, scalarExec.ActionIDs)
	}
	if !slices.Contains(scalarExec.ActionIDs, pkgactions.ActionDeploymentSetContainerResources) {
		t.Errorf("workload execute route missing %q: %v", pkgactions.ActionDeploymentSetContainerResources, scalarExec.ActionIDs)
	}
	if !slices.Equal(serviceExec.ActionIDs, []pkgactions.ActionID{pkgactions.ActionServiceSetSelectorLabel}) {
		t.Errorf("service execute route ActionIDs = %v, want [%s]", serviceExec.ActionIDs, pkgactions.ActionServiceSetSelectorLabel)
	}
	for _, id := range typedExec.ActionIDs {
		if slices.Contains(scalarExec.ActionIDs, id) || slices.Contains(serviceExec.ActionIDs, id) {
			t.Errorf("typed reviewed route action %q overlaps scalar/service reviewed routes", id)
		}
	}
	for _, id := range serviceExec.ActionIDs {
		if slices.Contains(scalarExec.ActionIDs, id) || slices.Contains(typedExec.ActionIDs, id) {
			t.Errorf("service reviewed route action %q overlaps scalar/typed reviewed routes", id)
		}
	}
	combined := append(slices.Clone(scalarExec.ActionIDs), serviceExec.ActionIDs...)
	combined = append(combined, typedExec.ActionIDs...)
	slices.Sort(combined)
	if want := reg.ReviewedCapability().Actions; !slices.Equal(combined, want) {
		t.Fatalf("union of reviewed route bindings = %v, want ReviewedCapability %v", combined, want)
	}

	// 3. Mounted Helm transport aliases, CAPI connect, Job suspend/resume, and ExternalSecret refresh bindings.
	for route, wantID := range map[string]pkgactions.ActionID{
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
		"POST /api/jobs/{namespace}/{name}/suspend":                        resourceactions.ActionJobSuspend,
		"POST /api/jobs/{namespace}/{name}/resume":                         resourceactions.ActionJobResume,
		"POST /api/externalsecrets/{namespace}/{name}/refresh":             resourceactions.ActionExternalSecretRefresh,
	} {
		b, ok := boundRoutes[route]
		if !ok || !slices.Equal(b.ActionIDs, []pkgactions.ActionID{wantID}) {
			t.Errorf("route %q binding = %v (ok=%v), want [%s]", route, b.ActionIDs, ok, wantID)
		}
	}

	// 4. Every HTTP-reachable action in the catalog must be bound on the mounted router.
	for _, entry := range reg.Entries() {
		if mcpOnlyCatalogActions[entry.Spec.ID] {
			continue
		}
		if !seenActionIDs[entry.Spec.ID] {
			t.Errorf("catalog action %q is not bound to any mounted HTTP route", entry.Spec.ID)
		}
	}

	// 5. Verify exact multi-ID sets and arity derived from actual provider dispatch tables.
	expectSet := func(route string, want []pkgactions.ActionID) {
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

	expectSet("POST /api/workloads/{kind}/{namespace}/{name}/actions/execute", reg.ReviewedActionIDs(pkgactions.ReviewRouteScalar))
	expectSet("POST /api/services/{namespace}/{name}/actions/execute", reg.ReviewedActionIDs(pkgactions.ReviewRouteService))
	expectSet("POST /api/resource-actions/{group}/{kind}/{namespace}/{name}/execute", reg.ReviewedActionIDs(pkgactions.ReviewRouteTyped))
	expectSet("POST /api/workloads/{kind}/{namespace}/{name}/restart", []pkgactions.ActionID{
		pkgactions.ActionDeploymentRestart,
		pkgactions.ActionStatefulSetRestart,
		pkgactions.ActionDaemonSetRestart,
		pkgactions.ActionRolloutRestart,
	})
	expectSet("POST /api/workloads/{kind}/{namespace}/{name}/scale", []pkgactions.ActionID{
		pkgactions.ActionDeploymentScale,
		pkgactions.ActionStatefulSetScale,
		pkgactions.ActionRolloutScale,
	})
	expectSet("POST /api/workloads/{kind}/{namespace}/{name}/images", []pkgactions.ActionID{
		resourceactions.ActionDeploymentSetImages,
		resourceactions.ActionStatefulSetSetImages,
		resourceactions.ActionDaemonSetSetImages,
		resourceactions.ActionRolloutSetImages,
	})
	expectSet("POST /api/workloads/{kind}/{namespace}/{name}/rollback", []pkgactions.ActionID{
		resourceactions.ActionDeploymentRollback,
		resourceactions.ActionStatefulSetRollback,
		resourceactions.ActionDaemonSetRollback,
		resourceactions.ActionRolloutRollback,
	})

	rolloutWant := make([]pkgactions.ActionID, 0, len(rolloutOperations))
	for action := range rolloutOperations {
		rolloutWant = append(rolloutWant, pkgactions.ActionKey{Group: "argoproj.io", Kind: "Rollout", Action: action}.ID())
	}
	expectSet("POST /api/rollouts/{namespace}/{name}/{action}", rolloutWant)

	cnpgClusterWant := make([]pkgactions.ActionID, 0, len(cnpgsvc.ClusterActions()))
	for _, action := range cnpgsvc.ClusterActions() {
		cnpgClusterWant = append(cnpgClusterWant, pkgactions.ActionKey{Group: "postgresql.cnpg.io", Kind: "Cluster", Action: action}.ID())
	}
	expectSet("POST /api/cnpg/clusters/{namespace}/{name}/actions/{action}", cnpgClusterWant)

	cnpgSchedWant := make([]pkgactions.ActionID, 0, len(cnpgsvc.ScheduleActions()))
	for _, action := range cnpgsvc.ScheduleActions() {
		cnpgSchedWant = append(cnpgSchedWant, pkgactions.ActionKey{Group: "postgresql.cnpg.io", Kind: "ScheduledBackup", Action: action}.ID())
	}
	expectSet("POST /api/cnpg/scheduledbackups/{namespace}/{name}/actions/{action}", cnpgSchedWant)

	cnpgPoolerWant := make([]pkgactions.ActionID, 0, len(poolerActions))
	for _, action := range poolerActions {
		cnpgPoolerWant = append(cnpgPoolerWant, pkgactions.ActionKey{Group: "postgresql.cnpg.io", Kind: "Pooler", Action: action}.ID())
	}
	expectSet("POST /api/cnpg/poolers/{namespace}/{name}/actions/{action}", cnpgPoolerWant)

	for _, verb := range []string{"messages", "contents", "log", "volumes"} {
		want := make([]pkgactions.ActionID, 0, len(veleroRunKinds))
		for _, kind := range veleroRunKinds {
			want = append(want, pkgactions.ActionKey{Group: veleroGroup, Kind: kind, Action: verb}.ID())
		}
		expectSet("POST /api/velero/{kind}/{namespace}/{name}/"+verb, want)
	}
	for _, verb := range []string{"reconcile", "sync-with-source", "suspend", "resume"} {
		expectSet("POST /api/flux/{kind}/{namespace}/{name}/"+verb, resourceactions.FluxActionIDs(verb))
	}
}

func TestBoundHTTPHandlersPreserveNativeBehaviorAndKindSpellings(t *testing.T) {
	router, dyn := reviewedRestartRouter(t, reviewedDeployment())
	previousStatus := k8s.GetConnectionStatus()
	k8s.PublishTestConnectionStatus(k8s.ConnectionStatus{State: k8s.StateConnected})
	t.Cleanup(func() { k8s.PublishTestConnectionStatus(previousStatus) })

	// 1. Native Velero handler rejects singular kind spellings ("backup", "restore").
	for _, kind := range []string{"backup", "restore"} {
		req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1/api/velero/"+kind+"/velero/nightly/messages", nil)
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		if w.Code != http.StatusBadRequest {
			t.Errorf("POST /api/velero/%s/.../messages status = %d, want 400 (body %s)", kind, w.Code, w.Body.String())
		}
	}

	// 2. Native Rollout handler rejects unknown action with 400.
	{
		req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1/api/rollouts/prod/web/bogus", nil)
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		if w.Code != http.StatusBadRequest {
			t.Errorf("POST /api/rollouts/.../bogus status = %d, want 400 (body %s)", w.Code, w.Body.String())
		}
	}

	// 3. Manual workload routes preserve their old accepted kind spellings (rejecting short aliases like "deploy", "ro").
	for _, tc := range []struct {
		path string
		body string
	}{
		{"/api/workloads/deploy/prod/web/pause", ""},
		{"/api/workloads/deploy/prod/web/restart", ""},
		{"/api/workloads/ro/prod/web/restart", ""},
		{"/api/workloads/deploy/prod/web/scale", `{"replicas":2}`},
		{"/api/workloads/ro/prod/web/scale", `{"replicas":2}`},
		{"/api/workloads/ro/prod/web/actions/preview", `{"action":"scale","parameters":{"replicas":2}}`},
	} {
		req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1"+tc.path, strings.NewReader(tc.body))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		if w.Code != http.StatusBadRequest {
			t.Errorf("POST %s status = %d, want 400 (body %s)", tc.path, w.Code, w.Body.String())
		}
	}
	if len(dyn.Actions()) != 0 {
		t.Fatalf("rejected requests reached Kubernetes: %v", dyn.Actions())
	}

	// 4. Reviewed workload endpoint preserves BuiltinForName aliases (e.g. "deploy").
	{
		req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1/api/workloads/deploy/prod/web/actions/preview", strings.NewReader(`{"action":"pause"}`))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Errorf("POST /api/workloads/deploy/.../actions/preview status = %d, want 200 (body %s)", w.Code, w.Body.String())
		}
	}

	// 5. Bound DELETE /api/portforwards/{id} preserves native handle ownership and close behavior.
	{
		req := httptest.NewRequest(http.MethodDelete, "http://127.0.0.1/api/portforwards/nonexistent-session", nil)
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		if w.Code != http.StatusNotFound {
			t.Fatalf("DELETE missing portforward status = %d, want 404 (body %s)", w.Code, w.Body.String())
		}

		stopCh := make(chan struct{})
		const sessionID = "test-bound-pf-session"
		pfManager.mu.Lock()
		pfManager.sessions[sessionID] = &PortForwardSession{ID: sessionID, stopCh: stopCh}
		pfManager.mu.Unlock()
		t.Cleanup(func() {
			pfManager.mu.Lock()
			delete(pfManager.sessions, sessionID)
			pfManager.mu.Unlock()
		})

		req = httptest.NewRequest(http.MethodDelete, "http://127.0.0.1/api/portforwards/"+sessionID, nil)
		w = httptest.NewRecorder()
		router.ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("DELETE active portforward status = %d, want 200 (body %s)", w.Code, w.Body.String())
		}
		select {
		case <-stopCh:
		default:
			t.Fatal("expected DELETE /api/portforwards/{id} to close session stopCh")
		}
		pfManager.mu.Lock()
		_, stillPresent := pfManager.sessions[sessionID]
		pfManager.mu.Unlock()
		if stillPresent {
			t.Fatal("expected DELETE /api/portforwards/{id} to remove session from pfManager")
		}
	}
}
