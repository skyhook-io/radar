package issues

import (
	"context"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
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
	"github.com/skyhook-io/radar/pkg/karpenter"
)

func TestGPURolloutHolderForEvidencePerPermissionAndKarpenterFallback(t *testing.T) {
	defer k8s.ResetTestState()
	timeline.ResetStore()
	t.Cleanup(timeline.ResetStore)
	if err := timeline.InitStore(timeline.StoreConfig{Type: timeline.StoreTypeMemory, MaxSize: 200}); err != nil {
		t.Fatalf("InitStore: %v", err)
	}
	now := time.Now().UTC()
	created := metav1.NewTime(now.Add(-5 * time.Minute))
	one := int32(1)
	depUID := types.UID("dep-ev-uid")
	oldRSUID := types.UID("rs-ev-old")
	newRSUID := types.UID("rs-ev-new")

	node := &corev1.Node{
		ObjectMeta: metav1.ObjectMeta{
			Name:   "gpu-node-1",
			Labels: map[string]string{"gpu-pool": "l4"},
		},
		Status: corev1.NodeStatus{
			Conditions: []corev1.NodeCondition{{Type: corev1.NodeReady, Status: corev1.ConditionTrue}},
			Allocatable: corev1.ResourceList{
				corev1.ResourceCPU:                    resource.MustParse("48"),
				corev1.ResourceMemory:                 resource.MustParse("192Gi"),
				corev1.ResourcePods:                   resource.MustParse("110"),
				corev1.ResourceName("nvidia.com/gpu"): resource.MustParse("4"),
			},
		},
	}
	dep := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{
			Name: "model", Namespace: "ml", UID: depUID, Generation: 2,
			Annotations: map[string]string{"deployment.kubernetes.io/revision": "2"},
		},
		Spec: appsv1.DeploymentSpec{
			Replicas: &one,
			Strategy: appsv1.DeploymentStrategy{Type: appsv1.RollingUpdateDeploymentStrategyType},
		},
		Status: appsv1.DeploymentStatus{ObservedGeneration: 2},
	}
	oldRS := &appsv1.ReplicaSet{
		ObjectMeta: metav1.ObjectMeta{
			Name: "model-old", Namespace: "ml", UID: oldRSUID,
			Annotations:     map[string]string{"deployment.kubernetes.io/revision": "1"},
			OwnerReferences: []metav1.OwnerReference{{APIVersion: "apps/v1", Kind: "Deployment", Name: "model", UID: depUID, Controller: new(true)}},
		},
		Spec:   appsv1.ReplicaSetSpec{Replicas: &one},
		Status: appsv1.ReplicaSetStatus{Replicas: 1},
	}
	newRS := &appsv1.ReplicaSet{
		ObjectMeta: metav1.ObjectMeta{
			Name: "model-new", Namespace: "ml", UID: newRSUID,
			Annotations:     map[string]string{"deployment.kubernetes.io/revision": "2"},
			OwnerReferences: []metav1.OwnerReference{{APIVersion: "apps/v1", Kind: "Deployment", Name: "model", UID: depUID, Controller: new(true)}},
		},
		Spec:   appsv1.ReplicaSetSpec{Replicas: &one},
		Status: appsv1.ReplicaSetStatus{Replicas: 1},
	}
	gpuReq := corev1.ResourceRequirements{
		Requests: corev1.ResourceList{corev1.ResourceName("nvidia.com/gpu"): resource.MustParse("4")},
		Limits:   corev1.ResourceList{corev1.ResourceName("nvidia.com/gpu"): resource.MustParse("4")},
	}
	oldPod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name: "model-old-a", Namespace: "ml", UID: "pod-old", CreationTimestamp: created,
			OwnerReferences: []metav1.OwnerReference{{APIVersion: "apps/v1", Kind: "ReplicaSet", Name: "model-old", UID: oldRSUID, Controller: new(true)}},
		},
		Spec:   corev1.PodSpec{NodeName: "gpu-node-1", Containers: []corev1.Container{{Name: "server", Resources: gpuReq}}},
		Status: corev1.PodStatus{Phase: corev1.PodRunning},
	}
	newPod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name: "model-new-x", Namespace: "ml", UID: "pod-new", CreationTimestamp: created,
			OwnerReferences: []metav1.OwnerReference{{APIVersion: "apps/v1", Kind: "ReplicaSet", Name: "model-new", UID: newRSUID, Controller: new(true)}},
		},
		Spec: corev1.PodSpec{
			NodeSelector: map[string]string{"gpu-pool": "l4"},
			Containers:   []corev1.Container{{Name: "server", Resources: gpuReq}},
		},
		Status: corev1.PodStatus{
			Phase: corev1.PodPending,
			Conditions: []corev1.PodCondition{{
				Type: corev1.PodScheduled, Status: corev1.ConditionFalse, Reason: corev1.PodReasonUnschedulable,
				Message: "0/1 nodes are available: 1 Insufficient nvidia.com/gpu.", LastTransitionTime: created,
			}},
		},
	}

	if err := k8s.InitTestResourceCache(fake.NewClientset(node, dep, oldRS, newRS, oldPod, newPod)); err != nil {
		t.Fatal(err)
	}

	// 1. Standalone GPU holder: verify each of the 4 reads independently degrades
	// cleanly to the generic Unschedulable row with onset preserved.
	dets := k8s.DetectSchedulingProblems(k8s.GetResourceCache(), "ml")
	if len(dets) != 1 {
		t.Fatalf("got %d scheduling detections, want 1", len(dets))
	}
	issue := fromProblem(dets[0], now, SourceScheduling)

	permChecks := []struct {
		name string
		deny func(EvidenceRead) bool
	}{
		{"missing list nodes", func(r EvidenceRead) bool { return r.Resource == "nodes" && r.Verb == "list" }},
		{"missing get deployments", func(r EvidenceRead) bool { return r.Group == "apps" && r.Resource == "deployments" }},
		{"missing get replicasets", func(r EvidenceRead) bool { return r.Group == "apps" && r.Resource == "replicasets" }},
		{"missing list pods", func(r EvidenceRead) bool { return r.Resource == "pods" && r.Verb == "list" }},
	}
	for _, tc := range permChecks {
		t.Run(tc.name, func(t *testing.T) {
			got, visible := ForEvidence(issue, func(r EvidenceRead) bool { return !tc.deny(r) }, false)
			if !visible {
				t.Fatalf("%s: generic Unschedulable row disappeared", tc.name)
			}
			if got.OnsetUnknown {
				t.Fatalf("%s: onset should remain known on degraded row", tc.name)
			}
			if strings.Contains(got.Cause, "model-old-a") || strings.Contains(got.Action, "Recreate") {
				t.Fatalf("%s: leaked holder details: cause=%q action=%q", tc.name, got.Cause, got.Action)
			}
			if !strings.Contains(got.Message, "insufficient nvidia.com/gpu") {
				t.Fatalf("%s: generic scheduling message lost: %q", tc.name, got.Message)
			}
		})
	}

	// 2. Three-way Karpenter -> GPU holder -> generic scheduler fallback.
	timeline.SetObservationStartForTest(now.Add(-time.Hour))
	ctxName := k8s.ActiveClusterContext()
	if err := timeline.GetStore().AppendBatch(context.Background(), []timeline.TimelineEvent{
		{
			ID: "ev-nc-1-add", Timestamp: now.Add(-10 * time.Minute), ClusterContext: ctxName,
			Source: timeline.SourceInformer, Kind: "NodeClaim", APIVersion: karpenter.APIVersionV1,
			Name: "gpu-batch-aaa", UID: "nc-1", EventType: timeline.EventTypeAdd,
			Labels: map[string]string{karpenter.NodePoolLabelKey: "gpu-batch"},
		},
		{
			ID: "ev-nc-1-fail", Timestamp: now.Add(-10*time.Minute + time.Second), ClusterContext: ctxName,
			Source: timeline.SourceK8sEvent, Kind: "NodeClaim", APIVersion: karpenter.APIVersionV1,
			Name: "gpu-batch-aaa", UID: "nc-1", EventType: timeline.EventTypeWarning,
			Reason: "LaunchFailed", Message: "VcpuLimitExceeded: vCPU limit exceeded",
			Labels: map[string]string{karpenter.NodePoolLabelKey: "gpu-batch"},
		},
		{
			ID: "ev-nc-2-add", Timestamp: now.Add(-5 * time.Minute), ClusterContext: ctxName,
			Source: timeline.SourceInformer, Kind: "NodeClaim", APIVersion: karpenter.APIVersionV1,
			Name: "gpu-batch-bbb", UID: "nc-2", EventType: timeline.EventTypeAdd,
			Labels: map[string]string{karpenter.NodePoolLabelKey: "gpu-batch"},
		},
		{
			ID: "ev-nc-2-fail", Timestamp: now.Add(-5*time.Minute + time.Second), ClusterContext: ctxName,
			Source: timeline.SourceK8sEvent, Kind: "NodeClaim", APIVersion: karpenter.APIVersionV1,
			Name: "gpu-batch-bbb", UID: "nc-2", EventType: timeline.EventTypeWarning,
			Reason: "LaunchFailed", Message: "VcpuLimitExceeded: vCPU limit exceeded",
			Labels: map[string]string{karpenter.NodePoolLabelKey: "gpu-batch"},
		},
	}); err != nil {
		t.Fatalf("AppendBatch: %v", err)
	}

	pool := &unstructured.Unstructured{
		Object: map[string]any{
			"apiVersion": karpenter.APIVersionV1,
			"kind":       karpenter.NodePoolKind,
			"metadata":   map[string]any{"name": "gpu-batch", "uid": "np-gpu-batch", "generation": int64(1)},
			"spec": map[string]any{
				"limits": map[string]any{"nvidia.com/gpu": "8", "cpu": "64"},
				"template": map[string]any{
					"metadata": map[string]any{"labels": map[string]any{"gpu-pool": "l4"}},
					"spec": map[string]any{
						"nodeClassRef": map[string]any{"group": "karpenter.k8s.aws", "kind": "EC2NodeClass", "name": "default"},
						"requirements": []any{
							map[string]any{"key": "kubernetes.io/arch", "operator": "In", "values": []any{"amd64"}},
							map[string]any{"key": "node.kubernetes.io/instance-type", "operator": "In", "values": []any{"g6.12xlarge"}},
							map[string]any{"key": "karpenter.sh/capacity-type", "operator": "In", "values": []any{"on-demand"}},
						},
					},
				},
			},
			"status": map[string]any{
				"conditions": []any{map[string]any{"type": "Ready", "status": "True", "observedGeneration": int64(1)}},
				"resources":  map[string]any{"cpu": "0", "nvidia.com/gpu": "0"},
			},
		},
	}
	nodeClass := &unstructured.Unstructured{
		Object: map[string]any{
			"apiVersion": "karpenter.k8s.aws/v1",
			"kind":       "EC2NodeClass",
			"metadata":   map[string]any{"name": "default", "uid": "nc-default", "generation": int64(1)},
			"status": map[string]any{
				"conditions": []any{map[string]any{"type": "Ready", "status": "True", "observedGeneration": int64(1)}},
			},
		},
	}
	k8s.ResetTestDynamicState()
	t.Cleanup(k8s.ResetTestDynamicState)
	poolGVR := schema.GroupVersionResource{Group: karpenter.Group, Version: "v1", Resource: "nodepools"}
	classGVR := schema.GroupVersionResource{Group: "karpenter.k8s.aws", Version: "v1", Resource: "ec2nodeclasses"}
	dynClient := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		poolGVR:  "NodePoolList",
		classGVR: "EC2NodeClassList",
	}, pool, nodeClass)
	resources := []k8s.APIResource{
		{Group: karpenter.Group, Version: "v1", Kind: karpenter.NodePoolKind, Name: "nodepools", Namespaced: false, IsCRD: true, Verbs: []string{"get", "list", "watch"}},
		{Group: "karpenter.k8s.aws", Version: "v1", Kind: "EC2NodeClass", Name: "ec2nodeclasses", Namespaced: false, IsCRD: true, Verbs: []string{"get", "list", "watch"}},
	}
	if err := k8s.InitTestDynamicResourceCache(dynClient, resources); err != nil {
		t.Fatal(err)
	}
	dynCache := k8s.GetDynamicResourceCache()
	for _, gvr := range []schema.GroupVersionResource{poolGVR, classGVR} {
		if err := dynCache.EnsureWatching(gvr); err != nil {
			t.Fatalf("EnsureWatching(%s): %v", gvr.Resource, err)
		}
		if !dynCache.WaitForSync(gvr, 2*time.Second) {
			t.Fatalf("%s informer did not sync", gvr.Resource)
		}
	}

	kDets := k8s.DetectSchedulingProblems(k8s.GetResourceCache(), "ml")
	if len(kDets) != 1 {
		t.Fatalf("got %d Karpenter scheduling detections, want 1", len(kDets))
	}
	kIssue := fromProblem(kDets[0], now, SourceScheduling)

	// (a) Full permissions -> Karpenter provisioning stays primary.
	fullK, visFull := ForEvidence(kIssue, func(EvidenceRead) bool { return true }, false)
	if !visFull || !strings.Contains(fullK.Message, "gpu-batch") || strings.Contains(fullK.Cause, "model-old-a") {
		t.Fatalf("full caller should see Karpenter primary, got msg=%q cause=%q", fullK.Message, fullK.Cause)
	}

	// (b) Denied Karpenter NodePools, allowed nodes+deployments+replicasets+pods -> GPU holder!
	noKarpenter := func(r EvidenceRead) bool { return r.Group != karpenter.Group }
	holderK, visHolder := ForEvidence(kIssue, noKarpenter, false)
	if !visHolder || !strings.Contains(holderK.Cause, "Old pod model-old-a") || strings.Contains(holderK.Message, "gpu-batch") {
		t.Fatalf("non-Karpenter caller with workload+node reads should see GPU holder, got msg=%q cause=%q", holderK.Message, holderK.Cause)
	}

	// (c) Denied Karpenter AND denied deployments -> generic Unschedulable with onset!
	genericOnly := func(r EvidenceRead) bool { return r.Group != karpenter.Group && r.Resource != "deployments" }
	genK, visGen := ForEvidence(kIssue, genericOnly, false)
	if !visGen || genK.OnsetUnknown || strings.Contains(genK.Message, "gpu-batch") || strings.Contains(genK.Cause, "model-old-a") ||
		!strings.Contains(genK.Message, "insufficient nvidia.com/gpu") {
		t.Fatalf("denied caller should degrade to generic scheduling row with onset, got %+v", genK)
	}
}
