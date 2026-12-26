package mcp

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/skyhook-io/radar/internal/k8s"
	pkgauth "github.com/skyhook-io/radar/pkg/auth"
	"github.com/skyhook-io/radar/pkg/issuesapi"
	"github.com/skyhook-io/radar/pkg/readreason"
	topology "github.com/skyhook-io/radar/pkg/topology"
)

func TestMCPToolsGateKueueWorkloadsByExactRBAC(t *testing.T) {
	if err := k8s.InitTestResourceCache(fake.NewClientset(&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "ml"}})); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(k8s.ResetResourceCache)
	k8s.ResetTestDynamicState()
	t.Cleanup(k8s.ResetTestDynamicState)

	wlGVR := schema.GroupVersionResource{Group: "kueue.x-k8s.io", Version: "v1beta2", Resource: "workloads"}
	foreignGVR := schema.GroupVersionResource{Group: "example.com", Version: "v1", Resource: "workloads"}
	since := time.Now().Add(-time.Hour).UTC().Format(time.RFC3339)
	wl := &unstructured.Unstructured{Object: map[string]any{
		"spec": map[string]any{"queueName": "missing-q"},
		"status": map[string]any{"conditions": []any{map[string]any{
			"type": "QuotaReserved", "status": "False", "reason": "Inadmissible",
			"message": "LocalQueue missing-q doesn't exist", "observedGeneration": int64(1), "lastTransitionTime": since,
		}}},
	}}
	wl.SetAPIVersion("kueue.x-k8s.io/v1beta2")
	wl.SetKind("Workload")
	wl.SetNamespace("ml")
	wl.SetName("train-run")
	wl.SetGeneration(1)
	wl.SetCreationTimestamp(metav1.NewTime(time.Now().Add(-time.Hour)))

	foreign := &unstructured.Unstructured{Object: map[string]any{"spec": map[string]any{}}}
	foreign.SetAPIVersion("example.com/v1")
	foreign.SetKind("Workload")
	foreign.SetNamespace("ml")
	foreign.SetName("other-run")

	client := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		wlGVR:      "WorkloadList",
		foreignGVR: "WorkloadList",
	}, wl, foreign)
	if err := k8s.InitTestDynamicResourceCache(client, []k8s.APIResource{
		{Group: wlGVR.Group, Version: wlGVR.Version, Kind: "Workload", Name: wlGVR.Resource, Namespaced: true, IsCRD: true, Verbs: []string{"get", "list", "watch"}},
		{Group: foreignGVR.Group, Version: foreignGVR.Version, Kind: "Workload", Name: foreignGVR.Resource, Namespaced: true, IsCRD: true, Verbs: []string{"get", "list", "watch"}},
	}); err != nil {
		t.Fatal(err)
	}
	dc := k8s.GetDynamicResourceCache()
	for _, gvr := range []schema.GroupVersionResource{wlGVR, foreignGVR} {
		if err := dc.EnsureWatching(gvr); err != nil {
			t.Fatal(err)
		}
		if !dc.WaitForSync(gvr, 2*time.Second) {
			t.Fatalf("%s cache did not sync", gvr)
		}
	}

	// Auth mode: caller sees namespace "ml" but only gets Workloads with exact RBAC.
	ctx := pkgauth.ContextWithUser(context.Background(), &pkgauth.User{Username: "kueue-viewer"})
	perms := &pkgauth.UserPermissions{AllowedNamespaces: []string{"ml"}}
	getPermCache().Set("kueue-viewer", nil, perms)
	t.Cleanup(func() { getPermCache().Invalidate() })

	for _, granted := range []bool{false, true} {
		perms.SetCanI("list", "kueue.x-k8s.io", "workloads", "", false)
		perms.SetCanI("list", "kueue.x-k8s.io", "workloads", "ml", granted)
		perms.SetCanI("get", "kueue.x-k8s.io", "workloads", "ml", granted)

		listRes, _, listErr := handleListResources(ctx, nil, listResourcesInput{
			Kind: "workloads", Group: "kueue.x-k8s.io", Namespace: "ml",
		})
		getRes, _, getErr := handleGetResource(ctx, nil, getResourceInput{
			Kind: "workloads", Group: "kueue.x-k8s.io", Namespace: "ml", Name: "train-run",
		})
		for verb, res := range map[string]struct {
			text string
			err  error
		}{
			"list": {mcpKagentText(t, listRes), listErr},
			"get":  {mcpKagentText(t, getRes), getErr},
		} {
			if granted && (res.err != nil || !strings.Contains(res.text, "train-run")) {
				t.Errorf("%s with access: text=%s err=%v", verb, res.text, res.err)
			}
			if !granted {
				code, _ := readErrorCodeOf(res.err)
				if code != readreason.UserForbidden {
					t.Errorf("%s without access: want forbidden, got %v", verb, res.err)
				}
			}
		}

		// Issues tool withholds Kueue Workload findings when caller lacks RBAC.
		issRes, _, issErr := handleIssuesTool(ctx, nil, issuesInput{Namespace: "ml", Kind: "Workload"})
		if issErr != nil {
			t.Fatal(issErr)
		}
		var issResp issuesapi.Response
		if err := json.Unmarshal([]byte(extractText(t, issRes)), &issResp); err != nil {
			t.Fatal(err)
		}
		found := 0
		for _, iss := range issResp.Issues {
			if iss.Kind == "Workload" && iss.Group == "kueue.x-k8s.io" {
				found++
			}
		}
		if want := map[bool]int{false: 0, true: 1}[granted]; found != want {
			t.Errorf("issues with access=%v: found=%d, want=%d (%+v)", granted, found, want, issResp.Issues)
		}

		// Topology RBAC strips unauthorized Kueue Workloads and preserves authorized ones.
		topo := &topology.Topology{
			Nodes: []topology.Node{
				{ID: "workload/ml/train-run/kueue.x-k8s.io", Kind: topology.NodeKind("Workload"), Name: "train-run", Data: map[string]any{"namespace": "ml", "apiVersion": "kueue.x-k8s.io/v1beta2"}},
			},
		}
		applyClusterScopedTopologyRBAC(ctx, topo)
		if wantNodes := map[bool]int{false: 0, true: 1}[granted]; len(topo.Nodes) != wantNodes {
			t.Errorf("topology nodes with access=%v: got %d, want %d", granted, len(topo.Nodes), wantNodes)
		}
	}

	// Unrelated Workload CRD in example.com stays readable via namespace visibility.
	foreignRes, _, foreignErr := handleListResources(ctx, nil, listResourcesInput{
		Kind: "workloads", Group: "example.com", Namespace: "ml",
	})
	if foreignErr != nil || !strings.Contains(mcpKagentText(t, foreignRes), "other-run") {
		t.Errorf("example.com/workloads: text=%s err=%v", mcpKagentText(t, foreignRes), foreignErr)
	}

	// No-auth mode: Kueue Workloads remain readable.
	noAuthRes, _, noAuthErr := handleListResources(context.Background(), nil, listResourcesInput{
		Kind: "workloads", Group: "kueue.x-k8s.io", Namespace: "ml",
	})
	if noAuthErr != nil || !strings.Contains(mcpKagentText(t, noAuthRes), "train-run") {
		t.Errorf("no-auth list_resources: text=%s err=%v", mcpKagentText(t, noAuthRes), noAuthErr)
	}
}
