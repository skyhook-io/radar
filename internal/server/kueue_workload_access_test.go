package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"

	"github.com/skyhook-io/radar/internal/auth"
	"github.com/skyhook-io/radar/internal/k8s"
	topology "github.com/skyhook-io/radar/pkg/topology"
)

var (
	kueueTestWorkloadGVR   = schema.GroupVersionResource{Group: kueueGroup, Version: "v1beta2", Resource: "workloads"}
	foreignTestWorkloadGVR = schema.GroupVersionResource{Group: "example.com", Version: "v1", Resource: "workloads"}
)

func setupKueueWorkloadsForAccessTest(t *testing.T) {
	t.Helper()
	addPackageNamespaces(t, "ml-allowed", "ml-denied")
	mkWorkload := func(gvr schema.GroupVersionResource, ns, name, queue string) *unstructured.Unstructured {
		u := &unstructured.Unstructured{Object: map[string]any{
			"spec": map[string]any{"queueName": queue},
		}}
		u.SetAPIVersion(gvr.Group + "/" + gvr.Version)
		u.SetKind("Workload")
		u.SetNamespace(ns)
		u.SetName(name)
		return u
	}
	wAllowed := mkWorkload(kueueTestWorkloadGVR, "ml-allowed", "train-allowed", "gpu-q")
	wDenied := mkWorkload(kueueTestWorkloadGVR, "ml-denied", "train-denied", "gpu-q")
	wForeign := mkWorkload(foreignTestWorkloadGVR, "ml-denied", "foreign-wl", "other-q")
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		kueueTestWorkloadGVR:   "WorkloadList",
		foreignTestWorkloadGVR: "WorkloadList",
		{Group: "discovery.k8s.io", Version: "v1", Resource: "endpointslices"}: "EndpointSliceList",
	}, wAllowed, wDenied, wForeign)
	if err := k8s.InitTestDynamicResourceCache(dyn, []k8s.APIResource{
		{Group: kueueTestWorkloadGVR.Group, Version: kueueTestWorkloadGVR.Version, Kind: "Workload", Name: kueueTestWorkloadGVR.Resource, Namespaced: true, IsCRD: true, Verbs: []string{"get", "list", "watch"}},
		{Group: foreignTestWorkloadGVR.Group, Version: foreignTestWorkloadGVR.Version, Kind: "Workload", Name: foreignTestWorkloadGVR.Resource, Namespaced: true, IsCRD: true, Verbs: []string{"get", "list", "watch"}},
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(k8s.ResetTestDynamicState)
	dc := k8s.GetDynamicResourceCache()
	for _, gvr := range []schema.GroupVersionResource{kueueTestWorkloadGVR, foreignTestWorkloadGVR} {
		if err := dc.EnsureWatching(gvr); err != nil {
			t.Fatal(err)
		}
		if !dc.WaitForSync(gvr, 5*time.Second) {
			t.Fatalf("%s cache did not sync", gvr)
		}
	}
}

// Generic reads of Kueue Workloads require exact per-namespace RBAC on
// workloads.kueue.x-k8s.io, matching the Kueue queue and admission views.
func TestProxyAuth_KueueWorkloadsFollowExactRBAC(t *testing.T) {
	setupKueueWorkloadsForAccessTest(t)
	const key = "kueue.x-k8s.io/Workload"

	for _, tt := range []struct {
		name    string
		granted bool
	}{{"without workloads RBAC", false}, {"with workloads RBAC", true}} {
		t.Run(tt.name, func(t *testing.T) {
			env := newAuthTestServer(t)
			perms := &auth.UserPermissions{AllowedNamespaces: []string{"ml-denied"}}
			for _, ns := range []string{"", "ml-denied"} {
				perms.SetCanI("list", kueueGroup, "workloads", ns, tt.granted)
				perms.SetCanI("get", kueueGroup, "workloads", ns, tt.granted)
			}
			env.srv.seedUserPerms("viewer", nil, perms)

			for _, path := range []string{
				"/api/resources/workloads?group=kueue.x-k8s.io&namespaces=ml-denied",
				"/api/resources/workloads/ml-denied/train-denied?group=kueue.x-k8s.io",
				"/api/ai/resources/workloads/ml-denied/train-denied?group=kueue.x-k8s.io",
			} {
				resp := env.authGet(t, path, "viewer", "")
				body := readBody(t, resp)
				if tt.granted && resp.StatusCode != http.StatusOK {
					t.Errorf("%s: status %d body=%s, want 200", path, resp.StatusCode, body)
				}
				if !tt.granted && (resp.StatusCode != http.StatusForbidden || strings.Contains(body, "train-denied")) {
					t.Errorf("%s: status %d body=%s, want 403 without the workload", path, resp.StatusCode, body)
				}
			}

			// A Workload CRD in another API group still follows ordinary namespace visibility.
			foreignResp := env.authGet(t, "/api/resources/workloads?group=example.com&namespaces=ml-denied", "viewer", "")
			foreignBody := readBody(t, foreignResp)
			if foreignResp.StatusCode != http.StatusOK || !strings.Contains(foreignBody, "foreign-wl") {
				t.Errorf("example.com/workloads: status %d body=%s, want 200 with foreign-wl", foreignResp.StatusCode, foreignBody)
			}

			searchResp := env.authGet(t, "/api/search?q=train-denied&include=raw", "viewer", "")
			searchBody := readBody(t, searchResp)
			if searchResp.StatusCode != http.StatusOK {
				t.Errorf("search status %d body=%s, want 200", searchResp.StatusCode, searchBody)
			}
			var searchJSON map[string]any
			if err := json.Unmarshal([]byte(searchBody), &searchJSON); err != nil {
				t.Errorf("search invalid JSON: %v (%s)", err, searchBody)
			}
			if tt.granted && !strings.Contains(searchBody, "train-denied") {
				t.Errorf("search with workloads RBAC missed train-denied: %s", searchBody)
			}
			if !tt.granted && strings.Contains(searchBody, "train-denied") {
				t.Errorf("search returned denied Kueue Workload: %s", searchBody)
			}

			crdsResp := env.authGet(t, "/api/dashboard/crds", "viewer", "")
			crdsBody := readBody(t, crdsResp)
			if crdsResp.StatusCode != http.StatusOK {
				t.Errorf("dashboard crds status %d body=%s, want 200", crdsResp.StatusCode, crdsBody)
			}
			var crdsJSON map[string]any
			if err := json.Unmarshal([]byte(crdsBody), &crdsJSON); err != nil {
				t.Errorf("dashboard crds invalid JSON: %v (%s)", err, crdsBody)
			}
			if tt.granted && !strings.Contains(crdsBody, `"group":"kueue.x-k8s.io"`) {
				t.Errorf("dashboard CRD counts with workloads RBAC missed kueue.x-k8s.io: %s", crdsBody)
			}
			if !tt.granted && strings.Contains(crdsBody, `"group":"kueue.x-k8s.io"`) {
				t.Errorf("dashboard CRD counts included denied Kueue Workload: %s", crdsBody)
			}

			resp := env.authGet(t, "/api/resource-counts", "viewer", "")
			var counts testCounts
			if err := json.Unmarshal([]byte(readBody(t, resp)), &counts); err != nil {
				t.Fatal(err)
			}
			if tt.granted && counts.Counts[key] != 1 {
				t.Errorf("count = %d, want 1", counts.Counts[key])
			}
			if !tt.granted && !slices.Contains(counts.Forbidden, key) {
				t.Errorf("counts forbidden = %v, want %s", counts.Forbidden, key)
			}
		})
	}

	t.Run("partial namespace access narrows list and counts cleanly", func(t *testing.T) {
		env := newAuthTestServer(t)
		perms := &auth.UserPermissions{AllowedNamespaces: []string{"ml-allowed", "ml-denied"}}
		perms.SetCanI("list", kueueGroup, "workloads", "", false)
		perms.SetCanI("list", kueueGroup, "workloads", "ml-allowed", true)
		perms.SetCanI("list", kueueGroup, "workloads", "ml-denied", false)
		perms.SetCanI("get", kueueGroup, "workloads", "ml-allowed", true)
		perms.SetCanI("get", kueueGroup, "workloads", "ml-denied", false)
		env.srv.seedUserPerms("partial-viewer", nil, perms)

		resp := env.authGet(t, "/api/resources/workloads?group=kueue.x-k8s.io&namespaces=ml-allowed,ml-denied", "partial-viewer", "")
		body := readBody(t, resp)
		if resp.StatusCode != http.StatusOK || !strings.Contains(body, "train-allowed") || strings.Contains(body, "train-denied") {
			t.Fatalf("partial list: status %d body=%s, want only train-allowed", resp.StatusCode, body)
		}

		countsResp := env.authGet(t, "/api/resource-counts", "partial-viewer", "")
		var counts testCounts
		if err := json.Unmarshal([]byte(readBody(t, countsResp)), &counts); err != nil {
			t.Fatal(err)
		}
		if counts.Counts[key] != 1 {
			t.Fatalf("partial count = %d, want 1 (ml-allowed only)", counts.Counts[key])
		}
	})

	t.Run("cluster-wide namespace visibility requires cluster-wide workloads list when unscoped", func(t *testing.T) {
		env := newAuthTestServer(t)
		perms := &auth.UserPermissions{AllowedNamespaces: nil}
		perms.SetCanI("list", kueueGroup, "workloads", "", false)
		perms.SetCanI("list", kueueGroup, "workloads", "ml-allowed", true)
		env.srv.seedUserPerms("cluster-pods-viewer", nil, perms)

		unscoped := env.authGet(t, "/api/resources/workloads?group=kueue.x-k8s.io", "cluster-pods-viewer", "")
		unscopedBody := readBody(t, unscoped)
		if unscoped.StatusCode != http.StatusForbidden || strings.Contains(unscopedBody, "train-allowed") {
			t.Fatalf("unscoped list without cluster-wide workloads RBAC: status %d body=%s, want 403", unscoped.StatusCode, unscopedBody)
		}

		scoped := env.authGet(t, "/api/resources/workloads?group=kueue.x-k8s.io&namespaces=ml-allowed", "cluster-pods-viewer", "")
		scopedBody := readBody(t, scoped)
		if scoped.StatusCode != http.StatusOK || !strings.Contains(scopedBody, "train-allowed") || strings.Contains(scopedBody, "train-denied") {
			t.Fatalf("scoped list with per-namespace workloads RBAC: status %d body=%s, want 200 with train-allowed only", scoped.StatusCode, scopedBody)
		}
	})
}

func TestNoAuth_KueueWorkloadsReadable(t *testing.T) {
	setupKueueWorkloadsForAccessTest(t)
	srv := New(Config{DevMode: true})
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(func() {
		ts.Close()
		srv.Stop()
	})

	for _, path := range []string{
		"/api/resources/workloads?group=kueue.x-k8s.io&namespaces=ml-denied",
		"/api/resources/workloads/ml-denied/train-denied?group=kueue.x-k8s.io",
	} {
		resp, err := http.Get(ts.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		body := readBody(t, resp)
		if resp.StatusCode != http.StatusOK || !strings.Contains(body, "train-denied") {
			t.Errorf("no-auth %s: status %d body=%s, want 200 with train-denied", path, resp.StatusCode, body)
		}
	}
}

func TestAuthorizedKueueWorkloadTuplesFilterSSETopology(t *testing.T) {
	allowedID := "workload/ml-allowed/train-allowed/kueue.x-k8s.io"
	deniedID := "workload/ml-denied/train-denied/kueue.x-k8s.io"
	topo := &topology.Topology{
		Nodes: []topology.Node{
			{ID: allowedID, Kind: topology.NodeKind("Workload"), Name: "train-allowed", Data: map[string]any{"namespace": "ml-allowed", "apiVersion": "kueue.x-k8s.io/v1beta2"}},
			{ID: deniedID, Kind: topology.NodeKind("Workload"), Name: "train-denied", Data: map[string]any{"namespace": "ml-denied", "apiVersion": "kueue.x-k8s.io/v1beta2"}},
		},
	}

	allowed := authorizedKueueWorkloadTuples(topo, func(group, resource, namespace, verb string) bool {
		return group == kueueGroup && resource == "workloads" && namespace == "ml-allowed" && verb == "list"
	})
	filtered := cloneTopology(topo)
	filtered.StripKueueWorkloadsExcept(allowed)
	if len(filtered.Nodes) != 1 || filtered.Nodes[0].ID != allowedID {
		t.Fatalf("SSE Kueue filter nodes = %+v, want only %s", filtered.Nodes, allowedID)
	}

	// Missing authorizer fails closed.
	closed := cloneTopology(topo)
	closed.StripKueueWorkloadsExcept(authorizedKueueWorkloadTuples(topo, nil))
	if len(closed.Nodes) != 0 {
		t.Fatalf("Kueue Workload nodes survived a missing authorizer = %+v", closed.Nodes)
	}
}
