package k8s

import (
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
func TestFirstListOfACustomResourceIsOneChange(t *testing.T) {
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
	for timeout := time.After(5 * time.Second); ; {
		select {
		case change := <-GetResourceCache().Changes():
			if change.Resource != gvr.Resource {
				continue
			}
			if change.Operation != OpKindLoaded || change.Kind != "Widget" || change.Group != gvr.Group || change.Name != "" {
				t.Fatalf("first change = %+v, want the kind reported loaded", change)
			}
			return
		case <-timeout:
			t.Fatal("the first list was never reported")
		}
	}
}
