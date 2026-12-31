package server

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"sigs.k8s.io/yaml"

	cnpgsvc "github.com/skyhook-io/radar/internal/cnpg"
	"github.com/skyhook-io/radar/internal/resourceactions"
	"github.com/skyhook-io/radar/pkg/resourceid"
	"github.com/skyhook-io/radar/pkg/rollouts"
)

// Every /api route family that serves a write method is classified here, so a
// new family can't skip the table. Integration families act on integration
// custom resources; workload and resource-actions routes also accept Argo
// Rollouts (and any future integration actions registered in the D4 engine).
var (
	integrationRouteFamilies = []string{"argo", "flux", "rollouts", "workflows", "workflowtemplates", "velero", "gitops", "cnpg", "policy", "capi", "resource-actions", "substrate", "kargo"}
	// Built-in kinds (cronjobs, jobs, nodes, pods), generic edits of any object as
	// the caller (resources), Helm, Radar's own settings, sessions and
	// connections, and read-only queries sent as POST.
	nonIntegrationRouteFamilies = []string{
		"agent", "application-evidence", "cloud", "cluster", "cluster-proxies", "config", "connection", "contexts", "cronjobs", "curl",
		"desktop", "diagnose", "github", "helm", "integrations", "jobs", "nodes", "opencost", "pods", "poll",
		"portforwards", "prometheus", "resources", "secrets", "settings", "trace", "traffic", "usage-data",
		"version-check", "whats-new",
	}
	// Routes that write no cluster objects.
	nonMutatingIntegrationRoutes = []string{
		"POST /api/gitops/write-evidence",
		"POST /api/capi/clusters/{ns}/{name}/connect",
		"POST /api/cnpg/clusters/{namespace}/{name}/protection/preview",
		"POST /api/resource-actions/{group}/{kind}/{verb}/access",
		"POST /api/resource-actions/{group}/{kind}/{verb}/preview",
		"POST /api/resource-actions/{group}/{kind}/{verb}/observe",
		"PUT /api/substrate/connection",
	}
)

// integrationWriteActions returns the table actions a write route needs.
func integrationWriteActions(method, route string) ([]string, error) {
	if !strings.HasPrefix(route, "/api/") {
		// The SPA, static assets and MCP mounts; MCP tools have their own test.
		return nil, nil
	}
	family, _, _ := strings.Cut(strings.TrimPrefix(route, "/api/"), "/")
	action := method + " " + route
	switch {
	case action == "POST /api/workloads/{kind}/{namespace}/{name}/pause",
		action == "POST /api/workloads/{kind}/{namespace}/{name}/resume":
		return nil, nil
	case family == "workloads":
		return []string{action + " kind=rollouts"}, nil
	case slices.Contains(nonIntegrationRouteFamilies, family):
		return nil, nil
	case !slices.Contains(integrationRouteFamilies, family):
		return nil, fmt.Errorf("%s: classify /api/%s as an integration or non-integration route family", action, family)
	case slices.Contains(nonMutatingIntegrationRoutes, action):
		return nil, nil
	case route == "/api/resource-actions/{group}/{kind}/{verb}/execute":
		return resourceActionIntegrationWriteActions(action)
	case strings.Contains(route, "{action}"):
		var names []string
		switch {
		case family == "rollouts":
			for _, op := range rollouts.Operations() {
				names = append(names, op.Verb)
			}
		case route == "/api/cnpg/clusters/{namespace}/{name}/actions/{action}":
			names = cnpgsvc.ClusterActions()
		case route == "/api/cnpg/scheduledbackups/{namespace}/{name}/actions/{action}":
			names = cnpgsvc.ScheduleActions()
		case route == "/api/cnpg/poolers/{namespace}/{name}/actions/{action}":
			names = cnpgsvc.PoolerActions()
		default:
			return nil, fmt.Errorf("%s dispatches on {action}; enumerate its actions here", action)
		}
		var actions []string
		for _, name := range names {
			actions = append(actions, action+" action="+name)
		}
		return actions, nil
	default:
		return []string{action}, nil
	}
}

// resourceActionIntegrationWriteActions derives integration action inventory rows
// for D4 execute from the canonical resource-actions engine and catalog. Built-in
// Kubernetes kinds are skipped; every non-builtin registered action must have
// reviewed RBAC rows in internal/testdata/integration-write-actions.yaml.
func resourceActionIntegrationWriteActions(action string) ([]string, error) {
	engine := resourceactions.DefaultEngine()
	reg := resourceactions.Default()
	var actions []string
	for _, id := range engine.ActionIDs() {
		entry, ok := reg.LookupByID(id)
		if !ok {
			return nil, fmt.Errorf("%s references unregistered resource action %q", action, id)
		}
		if b, builtin := resourceid.BuiltinForKind(entry.Key.Kind); builtin && b.Group == entry.Key.Group {
			continue
		}
		actions = append(actions, action+" action="+string(id))
	}
	return actions, nil
}

func TestIntegrationWriteActionClassification(t *testing.T) {
	for route, want := range map[string]bool{
		"/api/crossplane/managedresources/{namespace}/{name}/pause": false,
		"/api/argo/applications/{namespace}/{name}/sync":            true,
		"/api/workloads/{kind}/{namespace}/{name}/restart":          true,
		"/api/helm/releases/{namespace}/{name}/rollback":            true,
		"/api/resource-actions/{group}/{kind}/{verb}/access":        true,
		"/api/resource-actions/{group}/{kind}/{verb}/preview":       true,
		"/api/resource-actions/{group}/{kind}/{verb}/observe":       true,
		"/api/resource-actions/{group}/{kind}/{verb}/execute":       true,
		"/assets/*": true,
	} {
		if _, err := integrationWriteActions(http.MethodPost, route); (err == nil) != want {
			t.Errorf("%s: classified = %v, want %v (err %v)", route, err == nil, want, err)
		}
	}

	for _, route := range []string{
		"/api/resource-actions/{group}/{kind}/{verb}/access",
		"/api/resource-actions/{group}/{kind}/{verb}/preview",
		"/api/resource-actions/{group}/{kind}/{verb}/observe",
	} {
		actions, err := integrationWriteActions(http.MethodPost, route)
		if err != nil {
			t.Fatalf("%s: unexpected error: %v", route, err)
		}
		if len(actions) != 0 {
			t.Errorf("%s: got actions %v, want none (no cluster mutation)", route, actions)
		}
	}

	execActions, err := integrationWriteActions(http.MethodPost, "/api/resource-actions/{group}/{kind}/{verb}/execute")
	if err != nil {
		t.Fatalf("execute: unexpected error: %v", err)
	}
	for _, wantAction := range []string{
		"POST /api/resource-actions/{group}/{kind}/{verb}/execute action=argoproj.io/Rollout/abort",
		"POST /api/resource-actions/{group}/{kind}/{verb}/execute action=argoproj.io/Rollout/restart",
		"POST /api/resource-actions/{group}/{kind}/{verb}/execute action=argoproj.io/Rollout/retry",
		"POST /api/resource-actions/{group}/{kind}/{verb}/execute action=argoproj.io/Rollout/rollback",
		"POST /api/resource-actions/{group}/{kind}/{verb}/execute action=argoproj.io/Rollout/scale",
		"POST /api/resource-actions/{group}/{kind}/{verb}/execute action=cert-manager.io/Certificate/renew",
	} {
		if !slices.Contains(execActions, wantAction) {
			t.Errorf("execute actions %v missing %q", execActions, wantAction)
		}
	}
	if slices.Contains(execActions, "POST /api/resource-actions/{group}/{kind}/{verb}/execute action=apps/Deployment/scale") {
		t.Errorf("execute actions %v should not include built-in Kubernetes actions", execActions)
	}
}

// TestIntegrationWriteActionsHaveReviewedRows makes a new integration action
// route fail until internal/testdata/integration-write-actions.yaml lists it in some
// row's actions. It checks the action inventory only: whether a row names
// every resource and verb the action needs stays a review and live-test job.
func TestIntegrationWriteActionsHaveReviewedRows(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "testdata", "integration-write-actions.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	var policy struct {
		Entries []struct {
			Actions []string `json:"actions"`
		} `json:"entries"`
	}
	if err := yaml.Unmarshal(raw, &policy); err != nil {
		t.Fatal(err)
	}
	listed := map[string]bool{}
	for _, entry := range policy.Entries {
		for _, action := range entry.Actions {
			if !strings.HasPrefix(action, "MCP ") {
				listed[action] = true
			}
		}
	}

	var required []string
	seenReadOnly := map[string]bool{}
	srv := New(Config{DevMode: true})
	err = chi.Walk(srv.router, func(method, route string, _ http.Handler, _ ...func(http.Handler) http.Handler) error {
		if slices.Contains([]string{http.MethodGet, http.MethodHead, http.MethodOptions, http.MethodTrace, http.MethodConnect}, method) {
			return nil
		}
		if action := method + " " + route; slices.Contains(nonMutatingIntegrationRoutes, action) {
			seenReadOnly[action] = true
		}
		actions, err := integrationWriteActions(method, route)
		if err != nil {
			t.Error(err)
		}
		required = append(required, actions...)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(required) < 20 {
		t.Fatalf("found only %d integration action routes; the router walk is not seeing the API", len(required))
	}
	for _, action := range required {
		if !listed[action] {
			t.Errorf("integration action %q has no row in internal/testdata/integration-write-actions.yaml", action)
		}
		delete(listed, action)
	}
	for action := range listed {
		t.Errorf("internal/testdata/integration-write-actions.yaml lists %q, which is not a registered integration action route", action)
	}
	for _, action := range nonMutatingIntegrationRoutes {
		if !seenReadOnly[action] {
			t.Errorf("nonMutatingIntegrationRoutes lists %q, which is not a registered write-method route", action)
		}
	}
}
