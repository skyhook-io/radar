package server

import (
	"context"
	"testing"
	"time"

	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/pkg/health"
	"github.com/skyhook-io/radar/pkg/packages"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"
)

func TestApplicationsPausedScaledJob(t *testing.T) {
	scaledJob := func(name, ready, paused string) *unstructured.Unstructured {
		return &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "keda.sh/v1alpha1", "kind": "ScaledJob",
			"metadata": map[string]any{"namespace": "shop", "name": name, "annotations": map[string]any{health.KEDAPausedAnnotation: "True"}},
			"status": map[string]any{"conditions": []any{
				map[string]any{"type": "Ready", "status": ready},
				map[string]any{"type": "Active", "status": "True"},
				map[string]any{"type": "Paused", "status": paused},
			}},
		}}
	}
	useTestResourceCache(t, fake.NewClientset())
	gvr := schema.GroupVersionResource{Group: "keda.sh", Version: "v1alpha1", Resource: "scaledjobs"}
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{gvr: "ScaledJobList"},
		scaledJob("paused", "True", "True"), scaledJob("requested", "True", "False"), scaledJob("failed", "False", "True"))
	if err := k8s.InitTestDynamicResourceCache(dyn, []k8s.APIResource{{Group: gvr.Group, Version: gvr.Version, Name: gvr.Resource, Kind: "ScaledJob", Namespaced: true, IsCRD: true, Verbs: []string{"get", "list", "watch"}}}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(k8s.ResetTestDynamicState)
	dc := k8s.GetDynamicResourceCache()
	if err := dc.EnsureWatching(gvr); err != nil || !dc.WaitForSync(gvr, 2*time.Second) {
		t.Fatalf("cache not ready: %v", err)
	}

	type state struct {
		health    packages.Health
		suspended bool
	}
	got := map[string]state{}
	add := func(_ any, _, _, name string, _, _ map[string]string, _ string, h packages.Health, _, _ int, _ *metav1.LabelSelector, _ *health.WorkloadRolloutActivity, batch *appBatchSummary) {
		got[name] = state{h, batch.Suspended}
	}
	lastRunSucceeded := map[string]*appBatchSummary{"shop/paused": {LatestRunPhase: "Succeeded"}}
	addScaledJobWorkloads(context.Background(), k8s.GetResourceCache(), []string{"shop"}, add, lastRunSucceeded)

	want := map[string]state{
		"paused":    {packages.HealthNeutral, true},
		"requested": {packages.HealthNeutral, false},
		"failed":    {packages.HealthUnhealthy, false},
	}
	for name, w := range want {
		if got[name] != w {
			t.Errorf("%s = %+v, want %+v", name, got[name], w)
		}
	}
}
