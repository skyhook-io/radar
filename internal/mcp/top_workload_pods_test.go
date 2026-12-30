package mcp

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/skyhook-io/radar/internal/k8s"
	pkgauth "github.com/skyhook-io/radar/pkg/auth"
	"github.com/skyhook-io/radar/pkg/k8score"
)

func TestTopResourcesWorkloadPodRanking(t *testing.T) {
	t.Cleanup(k8s.ResetTestState)
	dep, rs, hot := makeMCPTestDeploymentAndPod("shop", "checkout", "app:v1", "", "node")
	hot.Name = "hot"
	quiet := hot.DeepCopy()
	quiet.Name = "quiet"
	pending := hot.DeepCopy()
	pending.Name, pending.Status.Phase = "pending", corev1.PodPending
	completed := hot.DeepCopy()
	completed.Name, completed.Status.Phase = "done", corev1.PodSucceeded
	stale := hot.DeepCopy()
	stale.Name, stale.OwnerReferences[0].UID = "stale", "old-rs"
	bare := hot.DeepCopy()
	bare.Name, bare.OwnerReferences = "bare", nil
	_, otherRS, foreign := makeMCPTestDeploymentAndPod("shop", "other", "app:v1", "", "node")
	otherRS.OwnerReferences = []metav1.OwnerReference{*metav1.NewControllerRef(&metav1.ObjectMeta{Name: "checkout", UID: "ro"}, schema.GroupVersionKind{Group: "argoproj.io", Version: "v1alpha1", Kind: "Rollout"})}
	foreign.Name, foreign.Labels = "foreign", hot.Labels
	cron := &batchv1.CronJob{ObjectMeta: metav1.ObjectMeta{Namespace: "shop", Name: "nightly", UID: "cron"}}
	job := &batchv1.Job{ObjectMeta: metav1.ObjectMeta{Namespace: "shop", Name: "run", UID: "job", OwnerReferences: []metav1.OwnerReference{*metav1.NewControllerRef(cron, batchv1.SchemeGroupVersion.WithKind("CronJob"))}}}
	worker := hot.DeepCopy()
	worker.Name, worker.OwnerReferences = "worker", []metav1.OwnerReference{*metav1.NewControllerRef(job, batchv1.SchemeGroupVersion.WithKind("Job"))}
	empty, _, _ := makeMCPTestDeploymentAndPod("shop", "empty", "app:v1", "", "node")
	if err := k8s.InitTestResourceCache(fake.NewClientset(dep, rs, hot, quiet, pending, completed, stale, bare, otherRS, foreign, empty, cron, job, worker)); err != nil {
		t.Fatal(err)
	}

	gvr := schema.GroupVersionResource{Group: k8score.MetricsAPIGroup, Version: "v1beta1", Resource: "pods"}
	ro := schema.GroupVersionResource{Group: "argoproj.io", Version: "v1alpha1", Resource: "rollouts"}
	root := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "argoproj.io/v1alpha1", "kind": "Rollout", "metadata": map[string]any{"name": "checkout", "namespace": "shop", "uid": "ro"}}}
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{gvr: "PodMetricsList", ro: "RolloutList"}, root)
	samples := map[string]string{"hot": "300m", "quiet": "0", "foreign": "900m", "stale": "1", "bare": "2", "done": "3", "worker": "400m"}
	for name, cpu := range samples {
		memory := "1Mi"
		if name == "quiet" {
			memory = "30Mi"
		}
		m := &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "metrics.k8s.io/v1beta1", "kind": "PodMetrics", "metadata": map[string]any{"name": name, "namespace": "shop"},
			"containers": []any{map[string]any{"name": "app", "usage": map[string]any{"cpu": cpu, "memory": memory}}},
		}}
		if err := dyn.Tracker().Create(gvr, m, "shop"); err != nil {
			t.Fatal(err)
		}
	}
	if err := k8s.InitTestDynamicResourceCache(dyn, []k8s.APIResource{
		{Group: gvr.Group, Version: gvr.Version, Name: gvr.Resource, Kind: "PodMetrics", Namespaced: true, Verbs: metav1.Verbs{"get", "list"}},
		{Group: ro.Group, Version: ro.Version, Name: ro.Resource, Kind: "Rollout", Namespaced: true, Verbs: metav1.Verbs{"get", "list", "watch"}},
	}); err != nil {
		t.Fatal(err)
	}
	k8s.InitMetricsHistory()
	for deadline := time.Now().Add(5 * time.Second); len(k8s.GetMetricsHistory().GetAllPodMetricsLatest()) < len(samples); {
		if time.Now().After(deadline) {
			t.Fatal("no Pod metrics")
		}
		time.Sleep(10 * time.Millisecond)
	}
	k8s.PublishTestConnectionStatus(k8s.ConnectionStatus{State: k8s.StateConnected, Context: "test"})
	session := connectTestServer(t)
	call := func(args map[string]any) topResourcesAnswer {
		t.Helper()
		result, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: "top_resources", Arguments: args})
		if err != nil || result.IsError {
			t.Fatalf("top_resources: %v %+v", err, result)
		}
		var answer topResourcesAnswer
		if err := json.Unmarshal([]byte(extractText(t, result)), &answer); err != nil {
			t.Fatal(err)
		}
		return answer
	}
	args := map[string]any{"namespace": "shop", "workload": "deployments/checkout", "limit": 1}
	a := call(args)
	if a.Workload != "Deployment/checkout" || a.VisiblePods == nil || *a.VisiblePods != 3 || a.SkippedNoMetrics != 1 || len(a.Items) != 1 || a.Items[0].Name != "hot" || a.Items[0].CPUMilli != 300 || !strings.Contains(a.NarrowHint, "omitted by limit: 1") {
		t.Fatalf("limited = %+v", a)
	}
	owner := a.Items[0].Owner
	if owner == nil || owner.Group != "apps" || owner.Kind != "Deployment" || owner.Name != "checkout" {
		t.Fatalf("owner = %+v", owner)
	}
	args["sort"], args["limit"] = "memory", 2
	a = call(args)
	if len(a.Items) != 2 || a.Items[0].Name != "quiet" || a.Items[0].CPUMilli != 0 || a.Items[1].Name != "hot" || strings.Contains(a.NarrowHint, "limit") {
		t.Fatalf("memory = %+v", a)
	}
	args["workload"] = "ReplicaSet/" + rs.Name
	a = call(args)
	if len(a.Items) != 2 || a.Items[0].Owner == nil || a.Items[0].Owner.Kind != "ReplicaSet" {
		t.Fatalf("direct owner = %+v", a)
	}
	for _, tc := range []struct{ kind, group, name, pod string }{
		{"Rollout", "argoproj.io", "checkout", "foreign"},
		{"CronJob", "batch", "nightly", "worker"},
		{"Job", "batch", "run", "worker"},
	} {
		args["workload"] = tc.kind + "/" + tc.name
		a = call(args)
		want := k8s.TopOwnerInfo{Kind: tc.kind, Group: tc.group, Name: tc.name}
		if len(a.Items) != 1 || a.Items[0].Name != tc.pod || a.Items[0].Owner == nil || *a.Items[0].Owner != want {
			t.Fatalf("%s = %+v", tc.kind, a)
		}
	}
	args["workload"] = "Deployment/empty"
	a = call(args)
	if a.MetricsAvailable || a.VisiblePods == nil || *a.VisiblePods != 0 || a.SkippedNoMetrics != 0 || !strings.Contains(a.Reason, "no nonterminal") || len(a.Items) != 0 {
		t.Fatalf("empty scope = %+v", a)
	}
	a = call(map[string]any{"namespace": "shop", "limit": 1})
	if a.VisiblePods != nil || a.Workload != "" || len(a.Items) != 1 || a.Items[0].Name != "done" {
		t.Fatalf("unfiltered = %+v", a)
	}
}

func TestTopResourcesWorkloadValidation(t *testing.T) {
	for _, tc := range []struct{ kind, namespace, workload string }{
		{"nodes", "shop", "Deployment/api"}, {"workloads", "shop", "Deployment/api"}, {"pods", "", "Deployment/api"},
		{"pods", "shop", ""}, {"pods", "shop", "Service/api"}, {"pods", "shop", "api"}, {"pods", "shop", "Deployment/"}, {"pods", "shop", "Deployment/shop/api"},
	} {
		_, _, err := handleTopResources(t.Context(), nil, topResourcesInput{Kind: tc.kind, Namespace: tc.namespace, Workload: &tc.workload})
		if err == nil || !strings.Contains(err.Error(), "workload") {
			t.Errorf("%+v: %v", tc, err)
		}
	}
}

func TestTopResourcesWorkloadMissingSamplesAndAccess(t *testing.T) {
	t.Cleanup(k8s.ResetTestState)
	t.Cleanup(invalidateTestPermCache)
	dep, rs, pod := makeMCPTestDeploymentAndPod("shop", "checkout", "app:v1", "", "node")
	if err := k8s.InitTestResourceCache(fake.NewClientset(dep, rs, pod)); err != nil {
		t.Fatal(err)
	}
	name := "Deployment/checkout"
	input := topResourcesInput{Namespace: "shop", Workload: &name}
	for _, init := range []bool{false, true} {
		if init {
			stop, err := k8s.InitTestNodeMetrics()
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(stop)
		}
		result, _, err := handleTopResources(t.Context(), nil, input)
		if err != nil {
			t.Fatal(err)
		}
		var a topResourcesAnswer
		if err := json.Unmarshal([]byte(extractText(t, result)), &a); err != nil {
			t.Fatal(err)
		}
		if a.MetricsAvailable || a.VisiblePods == nil || *a.VisiblePods != 1 || a.Reason == "" || strings.Contains(a.Reason, "not initialized") == init || (a.SkippedNoMetrics == 1) != init || strings.Contains(a.NarrowHint, "limit") {
			t.Fatalf("initialized=%t: %+v", init, a)
		}
	}
	denied := withTestUserPerms(t, "limited", nil, []string{"other"})
	result, _, err := handleTopResources(denied, nil, input)
	if err != nil {
		t.Fatal(err)
	}
	if raw := extractText(t, result); !strings.Contains(raw, "no access") || strings.Contains(raw, "visiblePods") || strings.Contains(raw, "checkout") {
		t.Fatalf("denied = %s", raw)
	}
}

func TestTopResourcesWorkloadRequiresReadableMembership(t *testing.T) {
	t.Cleanup(k8s.ResetTestState)
	k8s.ResetResourceCache()
	name := "Deployment/checkout"
	input := topResourcesInput{Namespace: "shop", Workload: &name}
	if _, _, err := handleTopResources(t.Context(), nil, input); err == nil || err.Error() != errNotConnected().Error() {
		t.Fatalf("disconnected: %v", err)
	}
	dep, _, pod := makeMCPTestDeploymentAndPod("shop", "checkout", "app:v1", "", "node")
	if err := k8s.InitScopedTestResourceCache(fake.NewClientset(dep, pod), map[string]k8score.ResourceScope{
		k8score.Deployments: {Enabled: true}, k8score.Pods: {Enabled: true},
	}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := handleTopResources(t.Context(), nil, input); err == nil || !strings.Contains(err.Error(), "forbidden") {
		t.Fatalf("unreadable ReplicaSets: %v", err)
	}

	pin, ns := k8s.ForceNamespaceScope, k8s.GetNamespaceScopeTarget()
	t.Cleanup(func() { k8s.ForceNamespaceScope = pin; k8s.SetNamespaceScopeOverride(ns) })
	k8s.ForceNamespaceScope = true
	k8s.SetNamespaceScopeOverride("other")
	if _, _, err := handleTopResources(t.Context(), nil, input); err == nil || !strings.Contains(err.Error(), "scope") {
		t.Fatalf("pin: %v", err)
	}
}

func TestTopResourcesWorkloadChecksRootAndPodAccess(t *testing.T) {
	t.Cleanup(k8s.ResetTestState)
	t.Cleanup(invalidateTestPermCache)
	dep, rs, pod := makeMCPTestDeploymentAndPod("shop", "checkout", "app:v1", "", "node")
	if err := k8s.InitTestResourceCache(fake.NewClientset(dep, rs, pod)); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		user, kind, group, resource string
		root, pods                  bool
	}{
		{"both", "Deployment", "apps", "deployments", true, true},
		{"no-pods", "Deployment", "apps", "deployments", true, false},
		{"no-root", "Deployment", "apps", "deployments", false, true},
		{"no-rollout", "Rollout", "argoproj.io", "rollouts", false, true},
		{"no-workflow", "Workflow", "argoproj.io", "workflows", false, true},
	} {
		perms := &pkgauth.UserPermissions{AllowedNamespaces: []string{"shop"}}
		perms.SetCanI("get", tc.group, tc.resource, "shop", tc.root)
		perms.SetCanI("list", "", "pods", "shop", tc.pods)
		seedTestPermCache(tc.user, nil, perms)
		ctx := pkgauth.ContextWithUser(t.Context(), &pkgauth.User{Username: tc.user})
		name := tc.kind + "/checkout"
		res, _, err := handleTopResources(ctx, nil, topResourcesInput{Namespace: "shop", Workload: &name})
		if tc.root && tc.pods {
			if err != nil || !strings.Contains(extractText(t, res), "visiblePods") {
				t.Errorf("%s: %v", tc.user, err)
			}
		} else if err == nil || !strings.Contains(err.Error(), "user_forbidden:") || res != nil {
			t.Errorf("%s: %+v %v", tc.user, res, err)
		}
	}
	ctx := withTestUserPerms(t, "unchecked", nil, []string{"shop"})
	name := "Deployment/checkout"
	if _, _, err := handleTopResources(ctx, nil, topResourcesInput{Namespace: "shop", Workload: &name}); err == nil || !strings.Contains(err.Error(), "user_permission_check_failed:") {
		t.Errorf("unchecked access: %v", err)
	}
}

func TestTopResourcesWorkloadLimitHint(t *testing.T) {
	for _, tc := range []struct {
		members, limit int
		omitted, raise bool
	}{{22, 20, false, false}, {23, 20, true, true}, {105, 100, true, false}} {
		scope := &k8s.TopPodScope{Pods: make([]*corev1.Pod, tc.members)}
		resp := k8s.TopMetricsResponse{MetricsAvailable: true, SkippedNoMetrics: 2, Items: make([]k8s.TopMetricsItem, tc.limit)}
		hint := compactWorkloadPods(resp, scope, tc.limit).NarrowHint
		if strings.Contains(hint, "omitted") != tc.omitted || strings.Contains(hint, "raise") != tc.raise {
			t.Errorf("%+v hint %q", tc, hint)
		}
	}
}
