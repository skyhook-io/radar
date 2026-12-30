package issues

import (
	"reflect"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/skyhook-io/radar/internal/k8s"
)

// Every issues request scans every watched custom resource. Copying them would
// allocate as much as the whole cache on each poll.
func TestDynamicListsBorrowCachedObjects(t *testing.T) {
	defer k8s.ResetTestState()
	defer k8s.ResetTestDynamicState()
	if err := k8s.InitTestResourceCache(fake.NewClientset()); err != nil {
		t.Fatal(err)
	}
	gvr := schema.GroupVersionResource{Group: "example.com", Version: "v1", Resource: "widgets"}
	client := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(),
		map[schema.GroupVersionResource]string{gvr: "WidgetList"},
		&unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "example.com/v1", "kind": "Widget",
			"metadata": map[string]any{"name": "w", "namespace": "shop"},
		}})
	if err := k8s.InitTestDynamicResourceCache(client, []k8s.APIResource{{
		Group: gvr.Group, Version: gvr.Version, Kind: "Widget", Name: gvr.Resource, Namespaced: true, IsCRD: true,
		Verbs: metav1.Verbs{"get", "list", "watch"},
	}}); err != nil {
		t.Fatal(err)
	}
	dynamic := k8s.GetDynamicResourceCache()
	if err := dynamic.EnsureWatching(gvr); err != nil {
		t.Fatal(err)
	}
	if !dynamic.WaitForSync(gvr, 5*time.Second) {
		t.Fatal("widgets did not sync")
	}
	cached, err := dynamic.ListWatchedReadOnly(gvr)
	if err != nil || len(cached) != 1 {
		t.Fatalf("cached = %v, %v", cached, err)
	}
	p := NewCacheProviderFor(k8s.Current())
	for name, list := range map[string]func() ([]*unstructured.Unstructured, error){
		"cluster":        func() ([]*unstructured.Unstructured, error) { return p.ListDynamicReadOnly(gvr, "") },
		"namespace":      func() ([]*unstructured.Unstructured, error) { return p.ListDynamicReadOnly(gvr, "shop") },
		"all namespaces": func() ([]*unstructured.Unstructured, error) { return p.ListDynamicAllNamespacesReadOnly(gvr) },
	} {
		got, err := list()
		if err != nil || len(got) != 1 || got[0] != cached[0] {
			t.Errorf("%s list = %v, %v; want the cached object itself", name, got, err)
		}
	}
}

func TestComposeLeavesBorrowedObjectsUnchanged(t *testing.T) {
	failing := func(apiVersion, kind string) *unstructured.Unstructured {
		return &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": apiVersion, "kind": kind,
			"metadata": map[string]any{
				"name": "x", "namespace": "shop", "generation": int64(2),
				"labels": map[string]any{"b": "2", "a": "1"}, "annotations": map[string]any{"note": "n"},
			},
			"spec": map[string]any{"schedule": "0 * * * *", "secretName": "tls", "issuerRef": map[string]any{"name": "ca", "kind": "Issuer"}},
			"status": map[string]any{
				"observedGeneration": int64(2), "phase": "Failed",
				"conditions": []any{
					map[string]any{"type": "Synced", "status": "True", "lastTransitionTime": "2026-01-01T00:00:00Z"},
					map[string]any{"type": "Ready", "status": "False", "reason": "Broken", "message": "it broke", "lastTransitionTime": "2026-01-01T00:00:00Z"},
				},
			},
		}}
	}
	p := &fakeProvider{dynamic: map[schema.GroupVersionResource][]*unstructured.Unstructured{}, kinds: map[schema.GroupVersionResource]string{}, namespaced: map[schema.GroupVersionResource]bool{}}
	before := map[*unstructured.Unstructured]*unstructured.Unstructured{}
	for _, k := range []struct{ group, version, resource, kind string }{
		{"example.com", "v1", "widgets", "Widget"},
		{"argoproj.io", "v1alpha1", "workflows", "Workflow"},
		{"cert-manager.io", "v1", "certificates", "Certificate"},
		{"postgresql.cnpg.io", "v1", "clusters", "Cluster"},
		{"postgresql.cnpg.io", "v1", "scheduledbackups", "ScheduledBackup"},
		{"kafka.strimzi.io", "v1beta2", "kafkaconnectors", "KafkaConnector"},
		{"velero.io", "v1", "backupstoragelocations", "BackupStorageLocation"},
		{"karpenter.sh", "v1", "nodeclaims", "NodeClaim"},
	} {
		gvr := schema.GroupVersionResource{Group: k.group, Version: k.version, Resource: k.resource}
		u := failing(k.group+"/"+k.version, k.kind)
		p.dynamic[gvr], p.kinds[gvr], p.namespaced[gvr] = []*unstructured.Unstructured{u}, k.kind, true
		before[u] = u.DeepCopy()
	}
	if len(Compose(p, Filters{})) == 0 {
		t.Fatal("no issues, so no detector read the objects")
	}
	for u, was := range before {
		if !reflect.DeepEqual(u.Object, was.Object) {
			t.Errorf("a detector modified the borrowed %s", was.GetKind())
		}
	}
}
