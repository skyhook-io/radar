package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	cnpgsvc "github.com/skyhook-io/radar/internal/cnpg"
	"github.com/skyhook-io/radar/internal/resourceactions"
	pkgactions "github.com/skyhook-io/radar/pkg/resourceactions"
)

// nonActionAPIRoutes is the exact, closed allowlist of write-method /api routes
// and local GET session upgrades that intentionally do NOT bind to a cluster
// resource action in internal/resourceactions (read-only/preview POST queries,
// local Radar settings/config, local session/desktop management).
var nonActionAPIRoutes = map[string]string{
	// Read-only / preview POST queries.
	"POST /api/workloads/{kind}/{namespace}/{name}/actions/preview":          "query: reviewed workload preview (read-only)",
	"POST /api/resource-actions/{group}/{kind}/{namespace}/{name}/preview":   "query: typed reviewed resource action preview (read-only)",
	"POST /api/cnpg/clusters/{namespace}/{name}/protection/preview": "query: CNPG archiving preview (read-only)",
	"POST /api/gitops/write-evidence":                               "query: GitOps write-evidence lookup (read-only)",
	"POST /api/nodes/{name}/drain-plan":                             "query: node drain plan estimate (read-only)",
	"POST /api/resources/preview":                                   "query: dry-run YAML preview (read-only)",
	"POST /api/resources/schemas":                                   "query: OpenAPI schema lookup (read-only)",
	"POST /api/helm/releases/{namespace}/{name}/source/preview":     "query: Helm source values preview (read-only)",
	"POST /api/helm/releases/{namespace}/{name}/values/preview":     "query: Helm values preview (read-only)",
	"POST /api/opencost/application":                                "query: OpenCost application query (read-only)",
	"POST /api/opencost/application/trend":                          "query: OpenCost application trend query (read-only)",
	"POST /api/prometheus/rightsizing/scan":                         "query: Prometheus rightsizing scan start (read-only)",
	"DELETE /api/prometheus/rightsizing/scan/{scanId}":              "local-management: cancel/clear in-memory rightsizing scan",

	// Local session upgrades and local tunnel/connection/context controls.
	"GET /api/local-terminal":           "local-management: local host shell WebSocket upgrade (non-cluster)",
	"DELETE /api/portforwards/{id}":     "local-management: stop local host port-forward tunnel",
	"POST /api/contexts/{name}":         "local-management: switch active local kubeconfig context",
	"POST /api/cluster/namespace":       "local-management: switch active UI/session namespace filter",
	"POST /api/connection/retry":        "local-management: retry local cluster connection",
	"POST /api/prometheus/connect":      "local-management: reconnect Prometheus metrics client",
	"POST /api/agent/metrics-source/refresh": "local-management: refresh Hub metrics source selection",
	"POST /api/traffic/source":          "local-management: select active traffic data source",
	"POST /api/traffic/connect":         "local-management: connect traffic data source",

	// Local Helm chart repository / OCI source configuration (non-cluster).
	"POST /api/helm/repositories":               "settings: add local Helm chart repository",
	"POST /api/helm/repositories/{name}/update": "local-management: refresh local Helm repository index",
	"POST /api/helm/oci-sources":                "settings: add local Helm OCI chart source",
	"DELETE /api/helm/oci-sources":              "settings: remove local Helm OCI chart source",

	// Local AI investigation run lifecycle & consent.
	"POST /api/diagnose/runs":             "local-management: start local AI investigation run",
	"POST /api/diagnose/runs/{id}/turns":  "local-management: send follow-up turn to local AI run",
	"POST /api/diagnose/runs/{id}/stop":   "local-management: stop local AI investigation run",
	"POST /api/diagnose/history/clear":    "local-management: clear local AI investigation history",
	"POST /api/diagnose/consent":          "settings: persist local AI investigation consent",

	// Local Cloud Connect driver state (start itself is bound as a cluster action).
	"POST /api/cloud/install/prepare": "local-management: render/preflight Cloud Connect chart (read-only)",
	"POST /api/cloud/install/cancel":  "local-management: cancel local Cloud Connect driver state",
	"POST /api/cloud/install/dismiss": "local-management: dismiss local Cloud Connect prompt",

	// Local settings, startup config, integration config, usage data, UI state.
	"PUT /api/settings":                        "settings: persist user UI settings",
	"PUT /api/settings/audit":                  "settings: persist cluster audit settings",
	"PUT /api/config":                          "settings: persist startup config",
	"PUT /api/integrations/prometheus":         "settings: persist Prometheus URL setting",
	"PUT /api/integrations/cost":               "settings: persist cost source setting",
	"PUT /api/integrations/argocd":             "settings: persist Argo CD integration config",
	"PUT /api/integrations/connections":        "settings: persist local integration connection",
	"POST /api/integrations/openobserve/setup": "settings: configure local OpenObserve connection",
	"DELETE /api/integrations/openobserve":     "settings: remove local OpenObserve connections",
	"DELETE /api/integrations/openobserve/cluster": "settings: remove cluster OpenObserve mapping",
	"PUT /api/usage-data":                      "settings: persist opt-in usage telemetry preference",
	"POST /api/usage-data/event":               "local-management: record local usage counter",
	"POST /api/usage-data/prompt-shown":        "local-management: record local usage prompt dismissal",
	"POST /api/version-check/browser":          "local-management: browser-side version check state",
	"POST /api/github/star":                    "local-management: trigger GitHub star helper",
	"POST /api/github/dismiss":                 "local-management: dismiss GitHub star banner",
	"POST /api/whats-new/seen":                 "local-management: record seen release notes version",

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

	// 2. Explicit GET session upgrades coverage.
	execBinding, ok := boundRoutes["GET /api/pods/{namespace}/{name}/exec"]
	if !ok || !slices.Equal(execBinding.ActionIDs, []pkgactions.ActionID{resourceactions.ActionPodExec}) {
		t.Fatalf("GET /api/pods/{namespace}/{name}/exec binding = %+v (ok=%v), want [%s]", execBinding.ActionIDs, ok, resourceactions.ActionPodExec)
	}
	if !seenNonAction["GET /api/local-terminal"] {
		t.Fatal("GET /api/local-terminal was not observed as an explicit local session upgrade exception")
	}

	// 2b. Scalar and typed reviewed execute routes must have strictly disjoint
	// ActionIDs whose union matches the live ReviewedCapability projection.
	scalarExec := boundRoutes["POST /api/workloads/{kind}/{namespace}/{name}/actions/execute"]
	typedExec := boundRoutes["POST /api/resource-actions/{group}/{kind}/{namespace}/{name}/execute"]
	if len(scalarExec.ActionIDs) != 11 || len(typedExec.ActionIDs) != 3 {
		t.Fatalf("scalar=%v typed=%v, want 11 scalar and 3 typed reviewed actions", scalarExec.ActionIDs, typedExec.ActionIDs)
	}
	for _, id := range typedExec.ActionIDs {
		if slices.Contains(scalarExec.ActionIDs, id) {
			t.Errorf("typed reviewed route action %q overlaps legacy scalar reviewed route", id)
		}
	}
	combined := append(slices.Clone(scalarExec.ActionIDs), typedExec.ActionIDs...)
	slices.Sort(combined)
	if want := reg.ReviewedCapability().Actions; !slices.Equal(combined, want) {
		t.Fatalf("union of reviewed route bindings = %v, want ReviewedCapability %v", combined, want)
	}

	// 3. Mounted Helm transport aliases must bind to the same logical ActionIDs.
	for route, wantID := range map[string]pkgactions.ActionID{
		"POST /api/helm/releases":                                        resourceactions.ActionHelmInstall,
		"POST /api/helm/releases/install-stream":                         resourceactions.ActionHelmInstall,
		"POST /api/helm/releases/{namespace}/{name}/upgrade":             resourceactions.ActionHelmUpgrade,
		"POST /api/helm/releases/{namespace}/{name}/upgrade-stream":      resourceactions.ActionHelmUpgrade,
		"POST /api/helm/releases/{namespace}/{name}/source/upgrade":      resourceactions.ActionHelmUpgrade,
		"POST /api/helm/releases/{namespace}/{name}/source/upgrade-stream": resourceactions.ActionHelmUpgrade,
		"POST /api/helm/releases/{namespace}/{name}/rollback":            resourceactions.ActionHelmRollback,
		"POST /api/helm/releases/{namespace}/{name}/rollback-stream":     resourceactions.ActionHelmRollback,
		"PUT /api/helm/releases/{namespace}/{name}/values":               resourceactions.ActionHelmApplyValues,
		"PUT /api/helm/releases/{namespace}/{name}/source":               resourceactions.ActionHelmSetSource,
		"DELETE /api/helm/releases/{namespace}/{name}":                   resourceactions.ActionHelmUninstall,
		"POST /api/capi/clusters/{ns}/{name}/connect":                    resourceactions.ActionCAPIClusterConnect,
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

	// 5. Exercise dynamic RouteBinding.Resolve callbacks against real chi URL params.
	withChiParams := func(params map[string]string) *http.Request {
		req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1/", nil)
		rctx := chi.NewRouteContext()
		for k, v := range params {
			rctx.URLParams.Add(k, v)
		}
		return req.WithContext(context.WithValue(req.Context(), chi.RouteCtxKey, rctx))
	}

	// Workloads restart / scale / images / rollback.
	for route, kindParams := range map[string]map[string]pkgactions.ActionID{
		"POST /api/workloads/{kind}/{namespace}/{name}/restart": {
			"deployments":  pkgactions.ActionDeploymentRestart,
			"statefulsets": pkgactions.ActionStatefulSetRestart,
			"daemonsets":   pkgactions.ActionDaemonSetRestart,
			"rollouts":     pkgactions.ActionRolloutRestart,
		},
		"POST /api/workloads/{kind}/{namespace}/{name}/scale": {
			"deployments":  pkgactions.ActionDeploymentScale,
			"statefulsets": pkgactions.ActionStatefulSetScale,
			"rollouts":     pkgactions.ActionRolloutScale,
		},
		"POST /api/workloads/{kind}/{namespace}/{name}/images": {
			"deployments":  resourceactions.ActionDeploymentSetImages,
			"statefulsets": resourceactions.ActionStatefulSetSetImages,
			"daemonsets":   resourceactions.ActionDaemonSetSetImages,
			"rollouts":     resourceactions.ActionRolloutSetImages,
		},
		"POST /api/workloads/{kind}/{namespace}/{name}/rollback": {
			"deployments":  resourceactions.ActionDeploymentRollback,
			"statefulsets": resourceactions.ActionStatefulSetRollback,
			"daemonsets":   resourceactions.ActionDaemonSetRollback,
			"rollouts":     resourceactions.ActionRolloutRollback,
		},
	} {
		b := boundRoutes[route]
		for kind, wantID := range kindParams {
			got, ok := b.Resolve(withChiParams(map[string]string{"kind": kind}))
			if !ok || got.Spec.ID != wantID {
				t.Errorf("%s Resolve(kind=%s) = %q (ok=%v), want %q", route, kind, got.Spec.ID, ok, wantID)
			}
		}
	}

	// Rollout operations, CNPG actions, Velero run artifacts, Flux verbs.
	rolloutB := boundRoutes["POST /api/rollouts/{namespace}/{name}/{action}"]
	for action := range rolloutOperations {
		got, ok := rolloutB.Resolve(withChiParams(map[string]string{"action": action}))
		if !ok || got.Spec.Key.Action != action {
			t.Errorf("rollout Resolve(action=%s) = %q, %v", action, got.Spec.ID, ok)
		}
	}
	cnpgClusterB := boundRoutes["POST /api/cnpg/clusters/{namespace}/{name}/actions/{action}"]
	for _, action := range cnpgsvc.ClusterActions() {
		got, ok := cnpgClusterB.Resolve(withChiParams(map[string]string{"action": action}))
		if !ok || got.Spec.Key.Action != action {
			t.Errorf("cnpg cluster Resolve(action=%s) = %q, %v", action, got.Spec.ID, ok)
		}
	}
	cnpgSchedB := boundRoutes["POST /api/cnpg/scheduledbackups/{namespace}/{name}/actions/{action}"]
	for _, action := range cnpgsvc.ScheduleActions() {
		got, ok := cnpgSchedB.Resolve(withChiParams(map[string]string{"action": action}))
		if !ok || got.Spec.Key.Action != action {
			t.Errorf("cnpg schedule Resolve(action=%s) = %q, %v", action, got.Spec.ID, ok)
		}
	}
	cnpgPoolerB := boundRoutes["POST /api/cnpg/poolers/{namespace}/{name}/actions/{action}"]
	for _, action := range poolerActions {
		got, ok := cnpgPoolerB.Resolve(withChiParams(map[string]string{"action": action}))
		if !ok || got.Spec.Key.Action != action {
			t.Errorf("cnpg pooler Resolve(action=%s) = %q, %v", action, got.Spec.ID, ok)
		}
	}
	for _, verb := range []string{"messages", "contents", "log", "volumes"} {
		veleroB := boundRoutes["POST /api/velero/{kind}/{namespace}/{name}/"+verb]
		for _, kind := range []string{"backups", "restores"} {
			if got, ok := veleroB.Resolve(withChiParams(map[string]string{"kind": kind})); !ok || got.Spec.Key.Action != verb {
				t.Errorf("velero %s Resolve(kind=%s) = %q, %v", verb, kind, got.Spec.ID, ok)
			}
		}
	}
	for _, verb := range []string{"reconcile", "sync-with-source", "suspend", "resume"} {
		fluxB := boundRoutes["POST /api/flux/{kind}/{namespace}/{name}/"+verb]
		kinds := []string{"kustomization", "helmrelease", "gitrepository", "ocirepository", "helmrepository", "helmchart", "bucket"}
		if verb != "sync-with-source" {
			kinds = append(kinds, "alert")
		}
		for _, kind := range kinds {
			if got, ok := fluxB.Resolve(withChiParams(map[string]string{"kind": kind})); !ok || got.Spec.Key.Action != verb {
				t.Errorf("flux %s Resolve(kind=%s) = %q, %v", verb, kind, got.Spec.ID, ok)
			}
		}
		if verb == "sync-with-source" {
			if got, ok := fluxB.Resolve(withChiParams(map[string]string{"kind": "alert"})); ok {
				t.Errorf("flux sync-with-source Resolve(kind=alert) unexpectedly matched %q", got.Spec.ID)
			}
		}
	}
}
