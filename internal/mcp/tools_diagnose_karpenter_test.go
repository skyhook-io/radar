package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/internal/timeline"
	pkgauth "github.com/skyhook-io/radar/pkg/auth"
	"github.com/skyhook-io/radar/pkg/karpenter"
	pkgtimeline "github.com/skyhook-io/radar/pkg/timeline"
)

func TestHandleDiagnose_KarpenterPoolLaunchFailuresAndCounterfactual(t *testing.T) {
	defer k8s.ResetTestState()
	timeline.ResetStore()
	t.Cleanup(timeline.ResetStore)
	if err := timeline.InitStore(timeline.StoreConfig{Type: timeline.StoreTypeMemory, MaxSize: 200}); err != nil {
		t.Fatalf("InitStore: %v", err)
	}
	now := time.Now().UTC()
	timeline.SetObservationStartForTest(now.Add(-time.Hour))

	ctxName := k8s.ActiveClusterContext()
	if err := timeline.GetStore().AppendBatch(context.Background(), []pkgtimeline.TimelineEvent{
		{
			ID: "nc-1-add", Timestamp: now.Add(-6 * time.Minute), ClusterContext: ctxName,
			Source: pkgtimeline.SourceInformer, Kind: "NodeClaim", APIVersion: karpenter.APIVersionV1,
			Name: "gpu-batch-ready-abc", UID: "nc-1", EventType: pkgtimeline.EventTypeAdd,
			Labels: map[string]string{karpenter.NodePoolLabelKey: "gpu-batch-ready"},
		},
		{
			ID: "nc-1-fail", Timestamp: now.Add(-6*time.Minute + time.Second), ClusterContext: ctxName,
			Source: pkgtimeline.SourceK8sEvent, Kind: "NodeClaim", APIVersion: karpenter.APIVersionV1,
			Name: "gpu-batch-ready-abc", UID: "nc-1", EventType: pkgtimeline.EventTypeWarning,
			Reason:  "LaunchFailed",
			Message: "creating instance, with fleet error(s), VcpuLimitExceeded: vCPU limit of 0",
			Labels:  map[string]string{karpenter.NodePoolLabelKey: "gpu-batch-ready"},
		},
		{
			ID: "np-nocap", Timestamp: now.Add(-2 * time.Minute), ClusterContext: ctxName,
			Source: pkgtimeline.SourceK8sEvent, Kind: "NodePool", APIVersion: karpenter.APIVersionV1,
			Name: "gpu-batch-ready", UID: "np-gpu", EventType: pkgtimeline.EventTypeNormal,
			Reason:  "NoCompatibleInstanceTypes",
			Message: "no instance type satisfied the requirements",
		},
	}); err != nil {
		t.Fatalf("AppendBatch: %v", err)
	}

	poolGVR := schema.GroupVersionResource{Group: karpenter.Group, Version: "v1", Resource: "nodepools"}
	classGVR := schema.GroupVersionResource{Group: "karpenter.k8s.aws", Version: "v1", Resource: "ec2nodeclasses"}
	gpuPool := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": karpenter.APIVersionV1,
		"kind":       karpenter.NodePoolKind,
		"metadata":   map[string]any{"name": "gpu-batch-ready", "generation": int64(1)},
		"spec": map[string]any{
			"limits": map[string]any{"nvidia.com/gpu": "4"},
			"template": map[string]any{
				"spec": map[string]any{
					"nodeClassRef": map[string]any{"group": "karpenter.k8s.aws", "kind": "EC2NodeClass", "name": "playground-al2023"},
					"taints": []any{
						map[string]any{"key": "nvidia.com/gpu", "value": "true", "effect": "NoSchedule"},
					},
				},
			},
		},
		"status": map[string]any{
			"conditions": []any{
				map[string]any{"type": "Ready", "status": "True", "observedGeneration": int64(1)},
			},
			"resources": map[string]any{"nvidia.com/gpu": "0"},
		},
	}}
	nodeClass := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "karpenter.k8s.aws/v1",
		"kind":       "EC2NodeClass",
		"metadata":   map[string]any{"name": "playground-al2023", "generation": int64(1)},
		"status": map[string]any{
			"conditions": []any{
				map[string]any{"type": "Ready", "status": "True", "observedGeneration": int64(1)},
			},
		},
	}}

	k8s.ResetTestDynamicState()
	t.Cleanup(k8s.ResetTestDynamicState)
	dynamicClient := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(
		runtime.NewScheme(),
		map[schema.GroupVersionResource]string{
			poolGVR:  "NodePoolList",
			classGVR: "EC2NodeClassList",
		},
		gpuPool, nodeClass,
	)
	if err := k8s.InitTestDynamicResourceCache(dynamicClient, []k8s.APIResource{
		{Group: karpenter.Group, Version: "v1", Kind: karpenter.NodePoolKind, Name: "nodepools", Namespaced: false, IsCRD: true, Verbs: []string{"get", "list", "watch"}},
		{Group: "karpenter.k8s.aws", Version: "v1", Kind: "EC2NodeClass", Name: "ec2nodeclasses", Namespaced: false, IsCRD: true, Verbs: []string{"get", "list", "watch"}},
	}); err != nil {
		t.Fatalf("InitTestDynamicResourceCache: %v", err)
	}
	dc := k8s.GetDynamicResourceCache()
	for _, gvr := range []schema.GroupVersionResource{poolGVR, classGVR} {
		if err := dc.EnsureWatching(gvr); err != nil {
			t.Fatalf("EnsureWatching(%s): %v", gvr.Resource, err)
		}
		if !dc.WaitForSync(gvr, 2*time.Second) {
			t.Fatalf("%s did not sync", gvr.Resource)
		}
	}

	node := &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "cpu-1", Labels: map[string]string{karpenter.NodePoolLabelKey: "core-on-demand"}}}
	schedMsg := "0/1 nodes are available: 1 node(s) didn't match Pod's node affinity/selector."
	gpuPod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "gpu-job", Namespace: "ml", UID: "pod-gpu-1"},
		Spec: corev1.PodSpec{
			NodeSelector: map[string]string{karpenter.NodePoolLabelKey: "gpu-batch-ready"},
			Tolerations:  []corev1.Toleration{{Key: "nvidia.com/gpu", Value: "true", Effect: corev1.TaintEffectNoSchedule}},
			Containers: []corev1.Container{{
				Name: "gpu",
				Resources: corev1.ResourceRequirements{
					Requests: corev1.ResourceList{corev1.ResourceName("nvidia.com/gpu"): resource.MustParse("1")},
				},
			}},
		},
		Status: corev1.PodStatus{
			Phase: corev1.PodPending,
			Conditions: []corev1.PodCondition{{
				Type:    corev1.PodScheduled,
				Status:  corev1.ConditionFalse,
				Reason:  corev1.PodReasonUnschedulable,
				Message: schedMsg,
			}},
		},
	}
	badSelectorPod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "bad-selector", Namespace: "ml", UID: "pod-bad-1"},
		Spec: corev1.PodSpec{
			NodeSelector: map[string]string{karpenter.NodePoolLabelKey: "nonexistent-pool"},
			Containers:   []corev1.Container{{Name: "app"}},
		},
		Status: corev1.PodStatus{
			Phase: corev1.PodPending,
			Conditions: []corev1.PodCondition{{
				Type:    corev1.PodScheduled,
				Status:  corev1.ConditionFalse,
				Reason:  corev1.PodReasonUnschedulable,
				Message: schedMsg,
			}},
		},
	}

	if err := k8s.InitTestResourceCache(fake.NewClientset(node, gpuPod, badSelectorPod)); err != nil {
		t.Fatalf("InitTestResourceCache: %v", err)
	}

	decodeResult := func(t *testing.T, name string) diagnoseResponse {
		t.Helper()
		res, _, err := handleDiagnose(context.Background(), &mcp.CallToolRequest{}, testDiagnoseInput("pod", "ml", name))
		if err != nil {
			t.Fatalf("handleDiagnose(%s): %v", name, err)
		}
		var out diagnoseResponse
		text := res.Content[0].(*mcp.TextContent).Text
		if err := json.Unmarshal([]byte(text), &out); err != nil {
			t.Fatalf("unmarshal diagnose(%s): %v", name, err)
		}
		return out
	}

	t.Run("pending GPU pod gets causal Karpenter launch-failure diagnosis and events", func(t *testing.T) {
		got := decodeResult(t, "gpu-job")
		if len(got.StartupBlockers) != 1 {
			t.Fatalf("StartupBlockers = %+v, want 1", got.StartupBlockers)
		}
		sb := got.StartupBlockers[0]
		if !strings.Contains(sb.Message, "gpu-batch-ready") || !strings.Contains(sb.Message, "VcpuLimitExceeded") {
			t.Errorf("StartupBlocker.Message = %q, want gpu-batch-ready + VcpuLimitExceeded", sb.Message)
		}
		if strings.Contains(strings.ToLower(sb.Action), "relax") {
			t.Errorf("StartupBlocker.Action must not say relax: %q", sb.Action)
		}
		if len(got.RelatedIssues) == 0 || !strings.Contains(got.RelatedIssues[0].Message, "VcpuLimitExceeded") {
			t.Errorf("RelatedIssues = %+v, want causal VcpuLimitExceeded issue", got.RelatedIssues)
		}
		if got.CapacityProvisioning == nil {
			t.Fatal("expected CapacityProvisioning on diagnose response")
		}
		if len(got.CapacityProvisioning.TargetPools) != 1 || got.CapacityProvisioning.TargetPools[0] != "gpu-batch-ready" {
			t.Errorf("TargetPools = %v, want [gpu-batch-ready]", got.CapacityProvisioning.TargetPools)
		}
		if len(got.CapacityProvisioning.Pools) != 1 || got.CapacityProvisioning.Pools[0].TotalFailures != 2 {
			t.Errorf("Pools = %+v, want 1 pool with 2 failures", got.CapacityProvisioning.Pools)
		}
		if len(got.CapacityProvisioning.RecentEvents) != 2 {
			t.Errorf("RecentEvents = %+v, want 2 NodePool/NodeClaim failure events", got.CapacityProvisioning.RecentEvents)
		}
	})

	t.Run("counterfactual: pod targeting non-existent pool still gets selector mismatch", func(t *testing.T) {
		got := decodeResult(t, "bad-selector")
		if got.CapacityProvisioning != nil {
			t.Errorf("CapacityProvisioning = %+v, want nil for non-existent pool", got.CapacityProvisioning)
		}
		if len(got.StartupBlockers) != 1 || !strings.Contains(got.StartupBlockers[0].Action, "relax it") {
			t.Errorf("StartupBlockers = %+v, want relax advice for non-existent pool", got.StartupBlockers)
		}
	})

	t.Run("rbac: denied nodepools degrades startupBlocker and omits CapacityProvisioning", func(t *testing.T) {
		t.Cleanup(invalidateTestPermCache)
		perms := &pkgauth.UserPermissions{AllowedNamespaces: []string{"ml"}}
		perms.SetCanI("list", karpenter.Group, "nodepools", "", false)
		perms.SetCanI("list", karpenter.Group, "nodeclaims", "", false)
		perms.SetCanI("list", "", "events", "", false)
		perms.SetCanI("list", "", "nodes", "", true)
		seedTestPermCache("no-karpenter", nil, perms)
		userCtx := pkgauth.ContextWithUser(context.Background(), &pkgauth.User{Username: "no-karpenter"})

		blockers, capProv := startupBlockersAndProvisioning(userCtx, k8s.GetResourceCache(), "Pod", "", "ml", "gpu-job", []*corev1.Pod{gpuPod})
		if capProv != nil {
			t.Fatalf("CapacityProvisioning = %+v, want nil when nodepools denied", capProv)
		}
		if len(blockers) != 1 {
			t.Fatalf("StartupBlockers = %+v, want 1 degraded blocker", blockers)
		}
		if strings.Contains(blockers[0].Message, "VcpuLimitExceeded") || strings.Contains(blockers[0].Message, "Karpenter") {
			t.Errorf("degraded blocker must not leak unread NodePool/launch failure data: %+v", blockers[0])
		}
		if !strings.Contains(blockers[0].Action, "relax it") {
			t.Errorf("degraded blocker should fall back to baseline selector advice, got: %+v", blockers[0])
		}
	})

	t.Run("rbac: node labels need list nodes", func(t *testing.T) {
		assertNodeLabelsNeedListNodes(t, "core-on-demand", gpuPod, badSelectorPod)
	})

	t.Run("rbac: denied nodeclaims filters NodeClaim launch failures before folding while keeping authorized NodePool events", func(t *testing.T) {
		t.Cleanup(invalidateTestPermCache)
		perms := &pkgauth.UserPermissions{AllowedNamespaces: []string{"ml"}}
		perms.SetCanI("list", karpenter.Group, "nodepools", "", true)
		perms.SetCanI("list", karpenter.Group, "nodeclaims", "", false)
		perms.SetCanI("list", "", "events", "", true)
		perms.SetCanI("list", "", "nodes", "", true)
		seedTestPermCache("no-nodeclaims", nil, perms)
		userCtx := pkgauth.ContextWithUser(context.Background(), &pkgauth.User{Username: "no-nodeclaims"})

		blockers, capProv := startupBlockersAndProvisioning(userCtx, k8s.GetResourceCache(), "Pod", "", "ml", "gpu-job", []*corev1.Pod{gpuPod})
		if len(blockers) != 1 || strings.Contains(blockers[0].Message, "VcpuLimitExceeded") {
			t.Fatalf("StartupBlockers = %+v, must not leak denied NodeClaim VcpuLimitExceeded", blockers)
		}
		if capProv != nil {
			for _, ev := range capProv.RecentEvents {
				if ev.Kind == karpenter.NodeClaimKind {
					t.Fatalf("CapacityProvisioning leaked denied NodeClaim event: %+v", ev)
				}
			}
		}
	})

	t.Run("rbac: denied events filters unread K8s Events before folding so their timestamps never leak", func(t *testing.T) {
		t.Cleanup(invalidateTestPermCache)
		perms := &pkgauth.UserPermissions{AllowedNamespaces: []string{"ml"}}
		perms.SetCanI("list", karpenter.Group, "nodepools", "", true)
		perms.SetCanI("list", karpenter.Group, "nodeclaims", "", true)
		perms.SetCanI("list", "", "events", "", false)
		perms.SetCanI("list", "", "events", "default", false)
		perms.SetCanI("list", "", "nodes", "", true)
		seedTestPermCache("no-events", nil, perms)
		userCtx := pkgauth.ContextWithUser(context.Background(), &pkgauth.User{Username: "no-events"})

		blockers, capProv := startupBlockersAndProvisioning(userCtx, k8s.GetResourceCache(), "Pod", "", "ml", "gpu-job", []*corev1.Pod{gpuPod})
		if len(blockers) != 1 || strings.Contains(blockers[0].Message, "VcpuLimitExceeded") {
			t.Fatalf("StartupBlockers = %+v, must not leak unread Event failure", blockers)
		}
		if capProv == nil || len(capProv.RecentEvents) != 0 || len(capProv.Pools) != 0 {
			t.Fatalf("CapacityProvisioning = %+v, want zero unread Event records when list events is denied", capProv)
		}
	})

	t.Run("rbac: allowed karpenter keeps CapacityProvisioning aligned with startupBlockers", func(t *testing.T) {
		t.Cleanup(invalidateTestPermCache)
		perms := &pkgauth.UserPermissions{AllowedNamespaces: []string{"ml"}}
		perms.SetCanI("list", karpenter.Group, "nodepools", "", true)
		perms.SetCanI("list", karpenter.Group, "nodeclaims", "", true)
		perms.SetCanI("list", "", "events", "", true)
		perms.SetCanI("list", "", "nodes", "", false)
		seedTestPermCache("karpenter-reader", nil, perms)
		userCtx := pkgauth.ContextWithUser(context.Background(), &pkgauth.User{Username: "karpenter-reader"})

		blockers, capProv := startupBlockersAndProvisioning(userCtx, k8s.GetResourceCache(), "Pod", "", "ml", "gpu-job", []*corev1.Pod{gpuPod})
		if len(blockers) != 1 || !strings.Contains(blockers[0].Message, "VcpuLimitExceeded") {
			t.Fatalf("StartupBlockers = %+v, want causal VcpuLimitExceeded blocker", blockers)
		}
		if capProv == nil || len(capProv.Pools) != 1 || capProv.Pools[0].Pool != "gpu-batch-ready" {
			t.Fatalf("CapacityProvisioning = %+v, want populated pool summary", capProv)
		}
	})
}

// assertNodeLabelsNeedListNodes checks a selector mismatch as told to callers
// who can't list NodePools, with and without Nodes.
func assertNodeLabelsNeedListNodes(t *testing.T, nodeLabel string, pods ...*corev1.Pod) {
	t.Helper()
	t.Cleanup(invalidateTestPermCache)
	for _, canListNodes := range []bool{false, true} {
		perms := &pkgauth.UserPermissions{AllowedNamespaces: []string{"ml"}}
		for _, resource := range []string{"nodepools", "nodeclaims"} {
			perms.SetCanI("list", karpenter.Group, resource, "", false)
			perms.SetCanI("get", karpenter.Group, resource, "", false)
		}
		perms.SetCanI("list", "", "nodes", "", canListNodes)
		username := fmt.Sprintf("nodes-%v", canListNodes)
		seedTestPermCache(username, nil, perms)
		ctx := pkgauth.ContextWithUser(context.Background(), &pkgauth.User{Username: username})
		for _, pod := range pods {
			res, _, err := handleDiagnose(ctx, &mcp.CallToolRequest{}, testDiagnoseInput("pod", "ml", pod.Name))
			if err != nil {
				t.Fatalf("handleDiagnose(%s): %v", pod.Name, err)
			}
			var out diagnoseResponse
			if err := json.Unmarshal([]byte(res.Content[0].(*mcp.TextContent).Text), &out); err != nil {
				t.Fatal(err)
			}
			if len(out.StartupBlockers) != 1 || len(out.RelatedIssues) != 1 {
				t.Fatalf("%s: blockers=%+v related=%+v, want one of each", pod.Name, out.StartupBlockers, out.RelatedIssues)
			}
			for surface, message := range map[string]string{"startupBlockers": out.StartupBlockers[0].Message, "relatedIssues": out.RelatedIssues[0].Message} {
				if !strings.Contains(message, "0/1 nodes available") || strings.Contains(message, nodeLabel) != canListNodes {
					t.Errorf("%s %s, list nodes = %v: %q", pod.Name, surface, canListNodes, message)
				}
			}
		}
	}
}

func TestHandleDiagnose_KarpenterPinnedNotReadyAndUntoleratedTaint(t *testing.T) {
	defer k8s.ResetTestState()
	timeline.ResetStore()
	t.Cleanup(timeline.ResetStore)
	if err := timeline.InitStore(timeline.StoreConfig{Type: timeline.StoreTypeMemory, MaxSize: 100}); err != nil {
		t.Fatalf("InitStore: %v", err)
	}
	now := time.Now().UTC()
	timeline.SetObservationStartForTest(now.Add(-time.Hour))

	poolGVR := schema.GroupVersionResource{Group: karpenter.Group, Version: "v1", Resource: "nodepools"}
	notReadyPool := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": karpenter.APIVersionV1,
		"kind":       karpenter.NodePoolKind,
		"metadata":   map[string]any{"name": "gpu-broken", "generation": int64(1)},
		"status": map[string]any{
			"conditions": []any{map[string]any{
				"type": "Ready", "status": "False", "observedGeneration": int64(1),
				"reason": "NodeClassNotReady", "message": `EC2NodeClass "broken" not found`,
			}},
		},
	}}
	taintedPool := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": karpenter.APIVersionV1,
		"kind":       karpenter.NodePoolKind,
		"metadata":   map[string]any{"name": "gpu-tainted", "generation": int64(1)},
		"spec": map[string]any{
			"template": map[string]any{
				"spec": map[string]any{
					"taints": []any{
						map[string]any{"key": "nvidia.com/gpu", "value": "true", "effect": "NoSchedule"},
					},
				},
			},
		},
		"status": map[string]any{
			"conditions": []any{map[string]any{"type": "Ready", "status": "True", "observedGeneration": int64(1)}},
		},
	}}

	k8s.ResetTestDynamicState()
	t.Cleanup(k8s.ResetTestDynamicState)
	dynamicClient := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(
		runtime.NewScheme(),
		map[schema.GroupVersionResource]string{poolGVR: "NodePoolList"},
		notReadyPool, taintedPool,
	)
	if err := k8s.InitTestDynamicResourceCache(dynamicClient, []k8s.APIResource{
		{Group: karpenter.Group, Version: "v1", Kind: karpenter.NodePoolKind, Name: "nodepools", Namespaced: false, IsCRD: true, Verbs: []string{"get", "list", "watch"}},
	}); err != nil {
		t.Fatalf("InitTestDynamicResourceCache: %v", err)
	}
	dc := k8s.GetDynamicResourceCache()
	if err := dc.EnsureWatching(poolGVR); err != nil {
		t.Fatalf("EnsureWatching: %v", err)
	}
	if !dc.WaitForSync(poolGVR, 2*time.Second) {
		t.Fatal("nodepools did not sync")
	}

	node := &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "cpu-1", Labels: map[string]string{karpenter.NodePoolLabelKey: "core-on-demand"}}}
	schedMsg := "0/1 nodes are available: 1 node(s) didn't match Pod's node affinity/selector."
	mkPod := func(name, poolName string) *corev1.Pod {
		return &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "ml", UID: types.UID("uid-" + name)},
			Spec: corev1.PodSpec{
				NodeSelector: map[string]string{karpenter.NodePoolLabelKey: poolName},
				Containers:   []corev1.Container{{Name: "app"}},
			},
			Status: corev1.PodStatus{
				Phase: corev1.PodPending,
				Conditions: []corev1.PodCondition{{
					Type: corev1.PodScheduled, Status: corev1.ConditionFalse,
					Reason: corev1.PodReasonUnschedulable, Message: schedMsg,
				}},
			},
		}
	}
	notReadyPod := mkPod("broken-job", "gpu-broken")
	taintPod := mkPod("taint-job", "gpu-tainted")

	if err := k8s.InitTestResourceCache(fake.NewClientset(node, notReadyPod, taintPod)); err != nil {
		t.Fatalf("InitTestResourceCache: %v", err)
	}

	decodeResult := func(t *testing.T, name string) diagnoseResponse {
		t.Helper()
		res, _, err := handleDiagnose(context.Background(), &mcp.CallToolRequest{}, testDiagnoseInput("pod", "ml", name))
		if err != nil {
			t.Fatalf("handleDiagnose(%s): %v", name, err)
		}
		var out diagnoseResponse
		text := res.Content[0].(*mcp.TextContent).Text
		if err := json.Unmarshal([]byte(text), &out); err != nil {
			t.Fatalf("unmarshal diagnose(%s): %v", name, err)
		}
		return out
	}

	t.Run("pinned NotReady pool aligns startupBlockers and relatedIssues without capacityProvisioning", func(t *testing.T) {
		got := decodeResult(t, "broken-job")
		if got.CapacityProvisioning != nil {
			t.Errorf("CapacityProvisioning = %+v, want nil for NotReady pool", got.CapacityProvisioning)
		}
		if len(got.StartupBlockers) != 1 || !strings.Contains(got.StartupBlockers[0].Message, `NodePool "gpu-broken" is NotReady`) || strings.Contains(strings.ToLower(got.StartupBlockers[0].Action), "relax") {
			t.Errorf("StartupBlockers = %+v, want NotReady diagnosis without relax", got.StartupBlockers)
		}
		if len(got.RelatedIssues) == 0 || !strings.Contains(got.RelatedIssues[0].Message, `NodePool "gpu-broken" is NotReady`) {
			t.Errorf("RelatedIssues = %+v, want NotReady issue", got.RelatedIssues)
		}
	})

	t.Run("pinned Ready pool with untolerated taint aligns startupBlockers and relatedIssues without capacityProvisioning", func(t *testing.T) {
		got := decodeResult(t, "taint-job")
		if got.CapacityProvisioning != nil {
			t.Errorf("CapacityProvisioning = %+v, want nil for untolerated taint", got.CapacityProvisioning)
		}
		if len(got.StartupBlockers) != 1 || !strings.Contains(got.StartupBlockers[0].Message, "nvidia.com/gpu=true:NoSchedule") || strings.Contains(strings.ToLower(got.StartupBlockers[0].Action), "relax") {
			t.Errorf("StartupBlockers = %+v, want untolerated taint diagnosis without relax", got.StartupBlockers)
		}
		if len(got.RelatedIssues) == 0 || !strings.Contains(got.RelatedIssues[0].Message, "nvidia.com/gpu=true:NoSchedule") {
			t.Errorf("RelatedIssues = %+v, want untolerated taint issue", got.RelatedIssues)
		}
	})

	t.Run("rbac: node labels need list nodes", func(t *testing.T) {
		assertNodeLabelsNeedListNodes(t, "core-on-demand", notReadyPod, taintPod)
	})

	t.Run("rbac: denied nodepools degrades startupBlockers and omits CapacityProvisioning without leaking pool state or taints", func(t *testing.T) {
		t.Cleanup(invalidateTestPermCache)
		perms := &pkgauth.UserPermissions{AllowedNamespaces: []string{"ml"}}
		perms.SetCanI("list", karpenter.Group, "nodepools", "", false)
		perms.SetCanI("list", "", "nodes", "", true)
		seedTestPermCache("no-karpenter-pinned", nil, perms)
		userCtx := pkgauth.ContextWithUser(context.Background(), &pkgauth.User{Username: "no-karpenter-pinned"})

		for _, pod := range []*corev1.Pod{notReadyPod, taintPod} {
			blockers, capProv := startupBlockersAndProvisioning(userCtx, k8s.GetResourceCache(), "Pod", "", "ml", pod.Name, []*corev1.Pod{pod})
			if capProv != nil {
				t.Errorf("%s: CapacityProvisioning = %+v, want nil", pod.Name, capProv)
			}
			if len(blockers) != 1 {
				t.Fatalf("%s: StartupBlockers = %+v, want 1", pod.Name, blockers)
			}
			if strings.Contains(blockers[0].Message, "NotReady") || strings.Contains(blockers[0].Message, "nvidia.com/gpu") || strings.Contains(blockers[0].Message, "Karpenter") {
				t.Errorf("%s: degraded blocker leaked NodePool info: %+v", pod.Name, blockers[0])
			}
			if !strings.Contains(blockers[0].Action, "relax it") {
				t.Errorf("%s: degraded blocker should fall back to baseline relax advice: %+v", pod.Name, blockers[0])
			}
		}
	})
}
