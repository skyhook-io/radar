package k8s

import (
	"reflect"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"
)

// Screens drawn before a custom resource's first list arrived have nothing else
// to refresh them: its objects are not sent one by one.
func TestFirstListOfACustomResourceIsReportedOnce(t *testing.T) {
	if err := InitTestResourceCache(fake.NewClientset()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(ResetResourceCache)
	gvr := schema.GroupVersionResource{Group: "example.com", Version: "v1", Resource: "widgets"}
	var widgets []runtime.Object
	for _, name := range []string{"a", "b"} {
		widgets = append(widgets, &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "example.com/v1", "kind": "Widget",
			"metadata": map[string]any{"name": name, "namespace": "shop"},
		}})
	}
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{gvr: "WidgetList"}, widgets...)
	if err := InitTestStreamingDynamicResourceCache(dyn, []APIResource{{Group: gvr.Group, Version: gvr.Version, Kind: "Widget", Name: gvr.Resource, Namespaced: true, IsCRD: true, Verbs: []string{"get", "list", "watch"}}}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(ResetTestDynamicState)
	if err := GetDynamicResourceCache().EnsureWatching(gvr); err != nil {
		t.Fatal(err)
	}
	select {
	case loaded := <-Current().KindsLoaded():
		want := KindLoaded{Kind: "Widget", Group: gvr.Group, Resource: gvr.Resource, Namespaces: []string{"shop"}}
		if !reflect.DeepEqual(loaded, want) {
			t.Fatalf("loaded = %+v, want %+v", loaded, want)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the first list was never reported")
	}
	for changes := GetResourceCache().Changes(); len(changes) > 0; {
		if change := <-changes; change.Resource == gvr.Resource {
			t.Fatalf("a listed object was sent as a change: %+v", change)
		}
	}
}
