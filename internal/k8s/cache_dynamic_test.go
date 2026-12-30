package k8s

import (
	"context"
	"reflect"
	"sync/atomic"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	k8stesting "k8s.io/client-go/testing"
)

func TestClusterConfigurationGetOnly(t *testing.T) {
	gvr := schema.GroupVersionResource{Group: "config.projectsveltos.io", Version: "v1beta1", Resource: "clusterconfigurations"}
	if !ShouldGetDirect(gvr) || ShouldBypassDynamicInformer(gvr) || !RequiresExactNamespaceAccess(gvr) {
		t.Fatal("inventory needs direct GET, ordinary list behavior and exact access")
	}
	gvr.Group = "other.example.com"
	if ShouldGetDirect(gvr) {
		t.Fatal("unrelated kind bypasses the informer")
	}
}

func TestGetDynamicWithGroupDirectFetchesAPIService(t *testing.T) {
	defer ResetTestDynamicState()

	gvr := schema.GroupVersionResource{Group: "apiregistration.k8s.io", Version: "v1", Resource: "apiservices"}
	apiService := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "apiregistration.k8s.io/v1",
		"kind":       "APIService",
		"metadata": map[string]any{
			"name": "v1beta1.metrics.k8s.io",
		},
	}}
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(
		runtime.NewScheme(),
		map[schema.GroupVersionResource]string{gvr: "APIServiceList"},
		apiService,
	)
	if err := InitTestDynamicResourceCache(dyn, []APIResource{{
		Group:      "apiregistration.k8s.io",
		Version:    "v1",
		Kind:       "APIService",
		Name:       "apiservices",
		Namespaced: false,
	}}); err != nil {
		t.Fatalf("InitTestDynamicResourceCache: %v", err)
	}

	got, err := (&ResourceCache{}).GetDynamicWithGroup(context.Background(), "APIService", "", "v1beta1.metrics.k8s.io", "apiregistration.k8s.io")
	if err != nil {
		t.Fatalf("GetDynamicWithGroup: %v", err)
	}
	if got.GetName() != "v1beta1.metrics.k8s.io" {
		t.Fatalf("GetDynamicWithGroup name = %q", got.GetName())
	}
	if count := GetDynamicResourceCache().GetInformerCount(); count != 0 {
		t.Fatalf("GetDynamicWithGroup(APIService) started %d dynamic informer(s), want direct GET", count)
	}
}

func TestHighChurnDynamicBuiltinsBypassInformer(t *testing.T) {
	cases := []struct {
		name       string
		group      string
		version    string
		kind       string
		resource   string
		listKind   string
		namespace  string
		apiVersion string
	}{
		{
			name:       "EndpointSlice",
			group:      "discovery.k8s.io",
			version:    "v1",
			kind:       "EndpointSlice",
			resource:   "endpointslices",
			listKind:   "EndpointSliceList",
			namespace:  "default",
			apiVersion: "discovery.k8s.io/v1",
		},
		{
			name:       "Lease",
			group:      "coordination.k8s.io",
			version:    "v1",
			kind:       "Lease",
			resource:   "leases",
			listKind:   "LeaseList",
			namespace:  "kube-node-lease",
			apiVersion: "coordination.k8s.io/v1",
		},
		{
			name:       "Endpoints",
			group:      "",
			version:    "v1",
			kind:       "Endpoints",
			resource:   "endpoints",
			listKind:   "EndpointsList",
			namespace:  "default",
			apiVersion: "v1",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			defer ResetTestDynamicState()

			gvr := schema.GroupVersionResource{Group: tc.group, Version: tc.version, Resource: tc.resource}
			lastApplied := `{"kind":"` + tc.kind + `"}`
			obj := &unstructured.Unstructured{Object: map[string]any{
				"apiVersion": tc.apiVersion,
				"kind":       tc.kind,
				"metadata": map[string]any{
					"name":      "sample",
					"namespace": tc.namespace,
					"annotations": map[string]any{
						"kubectl.kubernetes.io/last-applied-configuration": lastApplied,
					},
				},
			}}
			dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(
				runtime.NewScheme(),
				map[schema.GroupVersionResource]string{gvr: tc.listKind},
				obj,
			)
			if err := InitTestDynamicResourceCache(dyn, []APIResource{{
				Group:      tc.group,
				Version:    tc.version,
				Kind:       tc.kind,
				Name:       tc.resource,
				Namespaced: true,
				Verbs:      []string{"get", "list", "watch"},
			}}); err != nil {
				t.Fatalf("InitTestDynamicResourceCache: %v", err)
			}

			cache := &ResourceCache{}
			items, err := cache.ListDynamicWithGroup(context.Background(), tc.kind, tc.namespace, tc.group)
			if err != nil {
				t.Fatalf("ListDynamicWithGroup: %v", err)
			}
			if len(items) != 1 || items[0].GetName() != "sample" {
				t.Fatalf("ListDynamicWithGroup returned %#v", items)
			}
			borrowed, err := cache.ListDynamicReadOnlyWithGroup(context.Background(), tc.kind, tc.namespace, tc.group)
			if err != nil || !reflect.DeepEqual(items, borrowed) {
				t.Fatalf("read-only direct list=%v err=%v, want %v", borrowed, err, items)
			}
			got, err := cache.GetDynamicWithGroup(context.Background(), tc.kind, tc.namespace, "sample", tc.group)
			if err != nil {
				t.Fatalf("GetDynamicWithGroup: %v", err)
			}
			if got.GetName() != "sample" {
				t.Fatalf("GetDynamicWithGroup name = %q", got.GetName())
			}
			if _, ok := got.GetAnnotations()["kubectl.kubernetes.io/last-applied-configuration"]; ok {
				t.Fatalf("GetDynamicWithGroup should strip last-applied")
			}
			preserved, err := cache.GetDynamicWithGroupPreserveLastApplied(context.Background(), tc.kind, tc.namespace, "sample", tc.group)
			if err != nil {
				t.Fatalf("GetDynamicWithGroupPreserveLastApplied: %v", err)
			}
			if preserved.GetAnnotations()["kubectl.kubernetes.io/last-applied-configuration"] != lastApplied {
				t.Fatalf("GetDynamicWithGroupPreserveLastApplied did not preserve last-applied: %v", preserved.GetAnnotations())
			}
			if count := GetDynamicResourceCache().GetInformerCount(); count != 0 {
				t.Fatalf("%s started %d dynamic informer(s), want direct reads", tc.kind, count)
			}
		})
	}
}

func TestListDynamicReadOnlyWithGroupStartsControllerRevisionWatch(t *testing.T) {
	defer ResetTestDynamicState()
	gvr := schema.GroupVersionResource{Group: "apps", Version: "v1", Resource: "controllerrevisions"}
	obj := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "apps/v1", "kind": "ControllerRevision",
		"metadata": map[string]any{"namespace": "prod", "name": "revision", "managedFields": []any{map[string]any{"manager": "controller"}}, "annotations": map[string]any{"kubectl.kubernetes.io/last-applied-configuration": "{}", "keep": "yes"}},
		"revision": int64(1),
	}}
	client := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{gvr: "ControllerRevisionList"}, obj)
	if err := InitTestDynamicResourceCache(client, []APIResource{{Group: "apps", Version: "v1", Kind: "ControllerRevision", Name: "controllerrevisions", Namespaced: true, Verbs: []string{"get", "list", "watch"}}}); err != nil {
		t.Fatal(err)
	}
	cache := &ResourceCache{}
	dynamic := GetDynamicResourceCache()
	if dynamic.GetInformerCount() != 0 {
		t.Fatal("watch started before the read")
	}
	if _, err := cache.ListDynamicReadOnlyWithGroup(context.Background(), "ControllerRevision", "prod", "apps"); err != nil {
		t.Fatal(err)
	}
	if !dynamic.WaitForSync(gvr, 2*time.Second) {
		t.Fatal("ControllerRevision watch did not sync")
	}
	first, err := cache.ListDynamicReadOnlyWithGroup(context.Background(), "ControllerRevision", "prod", "apps")
	if err != nil || len(first) != 1 {
		t.Fatalf("read=%v err=%v", first, err)
	}
	second, err := cache.ListDynamicReadOnlyWithGroup(context.Background(), "ControllerRevision", "prod", "apps")
	if err != nil || len(second) != 1 || first[0] != second[0] {
		t.Fatal("read-only list did not borrow the cached object")
	}
	copied, err := cache.ListDynamicWithGroup(context.Background(), "ControllerRevision", "prod", "apps")
	if err != nil || len(copied) != 1 || first[0] == copied[0] || !reflect.DeepEqual(first[0], copied[0]) {
		t.Fatal("copying and read-only lists differ in value or ownership")
	}
	if first[0].GetAnnotations()["keep"] != "yes" {
		t.Fatal("read-only list stripped a retained annotation")
	}
	if len(first[0].GetManagedFields()) != 0 || first[0].GetAnnotations()["kubectl.kubernetes.io/last-applied-configuration"] != "" {
		t.Fatal("borrowed object was not stripped")
	}
}

// The cache keeps SBOM reports without component properties and the
// dependency graph, so reading one report must return the live object.
func TestGetDynamicWithGroupReadsSBOMReportLive(t *testing.T) {
	defer ResetTestDynamicState()

	gvr := schema.GroupVersionResource{Group: "aquasecurity.github.io", Version: "v1alpha1", Resource: "sbomreports"}
	report := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "aquasecurity.github.io/v1alpha1",
		"kind":       "SbomReport",
		"metadata":   map[string]any{"name": "replicaset-api-api", "namespace": "default"},
		"report": map[string]any{"components": map[string]any{
			"components": []any{map[string]any{
				"name":       "openssl",
				"properties": []any{map[string]any{"name": "aquasecurity:trivy:PkgType", "value": "alpine"}},
			}},
			"dependencies": []any{map[string]any{"ref": "root"}},
		}},
	}}
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(
		runtime.NewScheme(),
		map[schema.GroupVersionResource]string{gvr: "SbomReportList"},
		report,
	)
	if err := InitTestDynamicResourceCache(dyn, []APIResource{{
		Group: gvr.Group, Version: gvr.Version, Kind: "SbomReport", Name: gvr.Resource, Namespaced: true,
	}}); err != nil {
		t.Fatalf("InitTestDynamicResourceCache: %v", err)
	}

	got, err := (&ResourceCache{}).GetDynamicWithGroup(context.Background(), "SbomReport", "default", "replicaset-api-api", gvr.Group)
	if err != nil {
		t.Fatalf("GetDynamicWithGroup: %v", err)
	}
	if _, found, _ := unstructured.NestedSlice(got.Object, "report", "components", "dependencies"); !found {
		t.Fatal("SbomReport read lost its dependency graph")
	}
	if count := GetDynamicResourceCache().GetInformerCount(); count != 0 {
		t.Fatalf("GetDynamicWithGroup(SbomReport) started %d dynamic informer(s), want direct GET", count)
	}
}

// The cache keeps only the Pod steps of a Workflow, so reading one Workflow
// returns the live object. A caller that reads what the cache keeps asks for
// the cached copy, and gets it without an API call once Workflows are watched.
func TestGetDynamicWithGroupCachedReadsATrimmedKindFromTheCache(t *testing.T) {
	defer ResetTestDynamicState()

	gvr := schema.GroupVersionResource{Group: "argoproj.io", Version: "v1alpha1", Resource: "workflows"}
	workflow := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "argoproj.io/v1alpha1",
		"kind":       "Workflow",
		"metadata":   map[string]any{"name": "build-1", "namespace": "ci"},
		"status": map[string]any{"phase": "Succeeded", "nodes": map[string]any{
			"build-1":   map[string]any{"type": "DAG", "phase": "Succeeded"},
			"build-1-a": map[string]any{"type": "Pod", "phase": "Succeeded"},
		}},
	}}
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(
		runtime.NewScheme(),
		map[schema.GroupVersionResource]string{gvr: "WorkflowList"},
		workflow,
	)
	var gets atomic.Int32
	dyn.PrependReactor("get", "workflows", func(k8stesting.Action) (bool, runtime.Object, error) {
		gets.Add(1)
		return false, nil, nil
	})
	if err := InitTestDynamicResourceCache(dyn, []APIResource{{
		Group: gvr.Group, Version: gvr.Version, Kind: "Workflow", Name: gvr.Resource, Namespaced: true, Verbs: []string{"get", "list", "watch"},
	}}); err != nil {
		t.Fatalf("InitTestDynamicResourceCache: %v", err)
	}
	cache := &ResourceCache{}
	read := func(get func(context.Context, string, string, string, string) (*unstructured.Unstructured, error)) (steps int) {
		t.Helper()
		u, err := get(context.Background(), "Workflow", "ci", "build-1", gvr.Group)
		if err != nil {
			t.Fatal(err)
		}
		nodes, _, _ := unstructured.NestedMap(u.Object, "status", "nodes")
		return len(nodes)
	}

	if steps := read(cache.GetDynamicWithGroupCached); steps != 2 || gets.Load() != 1 || GetDynamicResourceCache().GetInformerCount() != 0 {
		t.Fatalf("before Workflows are watched: %d of 2 steps, %d API reads, %d informers; want the live object and no new watch",
			steps, gets.Load(), GetDynamicResourceCache().GetInformerCount())
	}
	if err := GetDynamicResourceCache().EnsureWatching(gvr); err != nil {
		t.Fatal(err)
	}
	if !GetDynamicResourceCache().WaitForSync(gvr, 10*time.Second) {
		t.Fatal("workflows did not sync")
	}
	if steps := read(cache.GetDynamicWithGroupCached); steps != 1 || gets.Load() != 1 {
		t.Fatalf("cached read: %d steps after %d API reads, want the cached copy and no new API read", steps, gets.Load())
	}
	if steps := read(cache.GetDynamicWithGroup); steps != 2 || gets.Load() != 2 {
		t.Fatalf("read of one Workflow: %d of 2 steps after %d API reads, want the live object", steps, gets.Load())
	}
}
