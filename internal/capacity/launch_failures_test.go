package capacity

import (
	"fmt"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/skyhook-io/radar/pkg/capacityapi"
	"github.com/skyhook-io/radar/pkg/k8score"
	"github.com/skyhook-io/radar/pkg/karpenter"
	"github.com/skyhook-io/radar/pkg/timeline"
)

func TestSummarizePoolLaunchFailures_AggregatesAndCanonicalizes(t *testing.T) {
	now := time.Date(2026, time.December, 6, 23, 0, 0, 0, time.UTC)
	events := []timeline.TimelineEvent{
		{
			ID: "c1-add", Seq: 1, Timestamp: now.Add(-15 * time.Minute),
			Source: timeline.SourceInformer, Kind: "NodeClaim", APIVersion: karpenter.APIVersionV1,
			Name: "gpu-batch-ready-aaa", UID: "c1", EventType: timeline.EventTypeAdd,
			Labels: map[string]string{karpenter.NodePoolLabelKey: "gpu-batch-ready"},
		},
		{
			ID: "c1-fail", Seq: 2, Timestamp: now.Add(-15*time.Minute + time.Second),
			Source: timeline.SourceInformer, Kind: "NodeClaim", APIVersion: karpenter.APIVersionV1,
			Name: "gpu-batch-ready-aaa", UID: "c1", EventType: timeline.EventTypeUpdate,
			Labels: map[string]string{karpenter.NodePoolLabelKey: "gpu-batch-ready"},
			Diff:   &k8score.DiffInfo{Fields: []k8score.FieldChange{{Path: "status.conditions[Launched]", NewValue: "Unknown\x00VCPULimitExceeded"}}},
		},
		{
			ID: "c1-del", Seq: 3, Timestamp: now.Add(-15*time.Minute + 2*time.Second),
			Source: timeline.SourceInformer, Kind: "NodeClaim", APIVersion: karpenter.APIVersionV1,
			Name: "gpu-batch-ready-aaa", UID: "c1", EventType: timeline.EventTypeDelete,
			Labels: map[string]string{karpenter.NodePoolLabelKey: "gpu-batch-ready"},
		},
		{
			ID: "c2-add", Seq: 4, Timestamp: now.Add(-10 * time.Minute),
			Source: timeline.SourceInformer, Kind: "NodeClaim", APIVersion: karpenter.APIVersionV1,
			Name: "gpu-batch-ready-bbb", UID: "c2", EventType: timeline.EventTypeAdd,
			Labels: map[string]string{karpenter.NodePoolLabelKey: "gpu-batch-ready"},
		},
		{
			ID: "c2-ev", Seq: 5, Timestamp: now.Add(-10*time.Minute + time.Second),
			Source: timeline.SourceK8sEvent, Kind: "NodeClaim", APIVersion: karpenter.APIVersionV1,
			Name: "gpu-batch-ready-bbb", UID: "c2", EventType: timeline.EventTypeWarning,
			Reason:  "LaunchFailed",
			Message: "creating instance, with fleet error(s), VcpuLimitExceeded: You have requested more vCPU capacity than your current vCPU limit of 0 allows",
			Labels:  map[string]string{karpenter.NodePoolLabelKey: "gpu-batch-ready"},
		},
		{
			ID: "np-blocked-1", Seq: 6, Timestamp: now.Add(-5 * time.Minute),
			Source: timeline.SourceK8sEvent, Kind: "NodePool", APIVersion: karpenter.APIVersionV1,
			Name: "gpu-batch-ready", UID: "np-gpu", EventType: timeline.EventTypeNormal,
			Reason:  "NoCompatibleInstanceTypes",
			Message: "no instance type satisfied the requirements",
		},
		{
			ID: "np-blocked-2", Seq: 7, Timestamp: now.Add(-2 * time.Minute),
			Source: timeline.SourceK8sEvent, Kind: "NodePool", APIVersion: karpenter.APIVersionV1,
			Name: "gpu-batch-ready", UID: "np-gpu", EventType: timeline.EventTypeNormal,
			Reason:  "NoCompatibleInstanceTypes",
			Message: "no instance type satisfied the requirements",
		},
	}

	records := BuildActivityRecords(events)
	summaries := SummarizePoolLaunchFailuresForPools(records, now, DefaultLaunchFailureWindow, nil)
	got, ok := summaries["gpu-batch-ready"]
	if !ok {
		t.Fatalf("expected summary for gpu-batch-ready, got %#v", summaries)
	}
	if got.TotalFailures != 4 || got.LaunchFailures != 2 || got.BlockedProvisions != 2 {
		t.Fatalf("counts = total:%d launch:%d blocked:%d, want 4/2/2", got.TotalFailures, got.LaunchFailures, got.BlockedProvisions)
	}
	if !got.Repeated() {
		t.Fatal("expected Repeated() = true")
	}
	wantFormatted := "VcpuLimitExceeded ×2 · NoCompatibleInstanceTypes ×2"
	if formatted := got.FormatReasons(2); formatted != wantFormatted {
		t.Fatalf("FormatReasons = %q, want %q", formatted, wantFormatted)
	}
	if !strings.Contains(got.LatestMessage, "VcpuLimitExceeded") {
		t.Fatalf("LatestMessage = %q, want concrete launch failure message prioritized over NoCompatibleInstanceTypes", got.LatestMessage)
	}
	if len(got.RecentEvents) != 4 {
		t.Fatalf("RecentEvents = %d, want 4", len(got.RecentEvents))
	}
	if got.RecentEvents[0].Reason != "NoCompatibleInstanceTypes" || !got.RecentEvents[0].At.Equal(now.Add(-2*time.Minute)) {
		t.Fatalf("RecentEvents[0] = %#v, want newest event first", got.RecentEvents[0])
	}
}

func TestSummarizePoolLaunchFailures_WindowMixedOfferingsAndRepeatedThreshold(t *testing.T) {
	now := time.Date(2026, time.December, 6, 23, 0, 0, 0, time.UTC)
	events := []timeline.TimelineEvent{
		// Mixed pool: Spot launches fail twice while an On-Demand claim succeeds —
		// failures remain visible in the 30m window instead of being erased.
		{
			ID: "m1", Seq: 1, Timestamp: now.Add(-12 * time.Minute),
			Source: timeline.SourceK8sEvent, Kind: "NodeClaim", APIVersion: karpenter.APIVersionV1,
			Name: "mixed-1", UID: "m1", EventType: timeline.EventTypeWarning,
			Reason: "InsufficientCapacityError", Message: "InsufficientInstanceCapacity: spot stockout",
			Labels: map[string]string{karpenter.NodePoolLabelKey: "mixed"},
		},
		{
			ID: "m2", Seq: 2, Timestamp: now.Add(-8 * time.Minute),
			Source: timeline.SourceK8sEvent, Kind: "NodeClaim", APIVersion: karpenter.APIVersionV1,
			Name: "mixed-2", UID: "m2", EventType: timeline.EventTypeWarning,
			Reason: "UnfulfillableCapacity", Message: "UnfulfillableCapacity: spot unavailable",
			Labels: map[string]string{karpenter.NodePoolLabelKey: "mixed"},
		},
		{
			ID: "m3-add", Seq: 3, Timestamp: now.Add(-5 * time.Minute),
			Source: timeline.SourceInformer, Kind: "NodeClaim", APIVersion: karpenter.APIVersionV1,
			Name: "mixed-3", UID: "m3", EventType: timeline.EventTypeAdd,
			Labels: map[string]string{karpenter.NodePoolLabelKey: "mixed"},
		},
		{
			ID: "m3-ready", Seq: 4, Timestamp: now.Add(-4 * time.Minute),
			Source: timeline.SourceK8sEvent, Kind: "NodeClaim", APIVersion: karpenter.APIVersionV1,
			Name: "mixed-3", UID: "m3", EventType: timeline.EventTypeNormal,
			Reason: "Ready", Labels: map[string]string{karpenter.NodePoolLabelKey: "mixed"},
		},
		// Stale failure outside 30m window expires.
		{
			ID: "s1", Seq: 5, Timestamp: now.Add(-45 * time.Minute),
			Source: timeline.SourceK8sEvent, Kind: "NodeClaim", APIVersion: karpenter.APIVersionV1,
			Name: "stale-1", UID: "s1", EventType: timeline.EventTypeWarning,
			Reason: "VcpuLimitExceeded", Labels: map[string]string{karpenter.NodePoolLabelKey: "stale"},
		},
		// Zero-timestamp failure must not bypass window cutoff.
		{
			ID: "z1", Seq: 6,
			Source: timeline.SourceK8sEvent, Kind: "NodeClaim", APIVersion: karpenter.APIVersionV1,
			Name: "undated-1", UID: "z1", EventType: timeline.EventTypeWarning,
			Reason: "VcpuLimitExceeded", Labels: map[string]string{karpenter.NodePoolLabelKey: "undated"},
		},
		// Two pure NoCompatibleInstanceTypes events (0 actual launches) must not
		// claim Repeated() launch failures.
		{
			ID: "b1", Seq: 7, Timestamp: now.Add(-6 * time.Minute),
			Source: timeline.SourceK8sEvent, Kind: "NodePool", APIVersion: karpenter.APIVersionV1,
			Name: "blocked-only", UID: "b-np", EventType: timeline.EventTypeNormal,
			Reason: "NoCompatibleInstanceTypes", Message: "no instance type satisfied the requirements",
		},
		{
			ID: "b2", Seq: 8, Timestamp: now.Add(-3 * time.Minute),
			Source: timeline.SourceK8sEvent, Kind: "NodePool", APIVersion: karpenter.APIVersionV1,
			Name: "blocked-only", UID: "b-np", EventType: timeline.EventTypeNormal,
			Reason: "NoCompatibleInstanceTypes", Message: "no instance type satisfied the requirements",
		},
		// Single failure — summarizes for pod diagnosis, but Repeated() is false.
		{
			ID: "one", Seq: 9, Timestamp: now.Add(-3 * time.Minute),
			Source: timeline.SourceK8sEvent, Kind: "NodeClaim", APIVersion: karpenter.APIVersionV1,
			Name: "single-1", UID: "one", EventType: timeline.EventTypeWarning,
			Reason: "UnfulfillableCapacity", Labels: map[string]string{karpenter.NodePoolLabelKey: "single"},
		},
	}

	records := BuildActivityRecords(events)
	summaries := SummarizePoolLaunchFailuresForPools(records, now, DefaultLaunchFailureWindow, nil)

	mixed, ok := summaries["mixed"]
	if !ok || mixed.LaunchFailures != 2 || !mixed.Repeated() {
		t.Fatalf("mixed pool = %#v, want 2 launch failures preserved in window", mixed)
	}
	if !strings.Contains(mixed.LatestMessage, "UnfulfillableCapacity") {
		t.Fatalf("mixed LatestMessage = %q, want newest launch-failure message", mixed.LatestMessage)
	}
	if _, ok := summaries["stale"]; ok {
		t.Fatalf("stale pool outside window should be ignored, got %#v", summaries["stale"])
	}
	if _, ok := summaries["undated"]; ok {
		t.Fatalf("undated event should be excluded by window cutoff, got %#v", summaries["undated"])
	}
	blockedOnly, ok := summaries["blocked-only"]
	if !ok || blockedOnly.BlockedProvisions != 2 || blockedOnly.LaunchFailures != 0 || blockedOnly.Repeated() {
		t.Fatalf("blocked-only = %#v, want BlockedProvisions=2 LaunchFailures=0 Repeated=false", blockedOnly)
	}
	single, ok := summaries["single"]
	if !ok || single.TotalFailures != 1 || single.Repeated() {
		t.Fatalf("single pool = %#v, want TotalFailures=1 Repeated=false", single)
	}
	if single.LatestReason != "UnfulfillableCapacity" {
		t.Fatalf("single LatestReason = %q, want UnfulfillableCapacity", single.LatestReason)
	}
	foundUnfulfillable := false
	for _, r := range records {
		if r.Episode.Pool != nil && r.Episode.Pool.Ref.Name == "single" {
			foundUnfulfillable = r.Episode.Type == capacityapi.ActivityLaunchFailure && r.Episode.State == capacityapi.ActivityFailed
		}
	}
	if !foundUnfulfillable {
		t.Fatalf("expected UnfulfillableCapacity to classify as launch_failure/failed")
	}
}

func TestSummarizePoolLaunchFailures_ExtractsCloudCodeInsideInsufficientCapacityError(t *testing.T) {
	now := time.Date(2026, time.December, 7, 0, 14, 0, 0, time.UTC)
	events := []timeline.TimelineEvent{
		{
			ID: "e1", Seq: 1, Timestamp: now.Add(-20 * time.Second),
			Source: timeline.SourceK8sEvent, Kind: "NodeClaim", APIVersion: karpenter.APIVersionV1,
			Name: "gpu-batch-ready-xqmjx", UID: "u1", EventType: timeline.EventTypeWarning,
			Reason:  "InsufficientCapacityError",
			Message: "NodeClaim gpu-batch-ready-xqmjx event: creating instance, insufficient capacity, with fleet error(s), UnfulfillableCapacity: Unable to fulfill capacity due to your request configuration.",
			Labels:  map[string]string{karpenter.NodePoolLabelKey: "gpu-batch-ready"},
		},
		{
			ID: "e2", Seq: 2, Timestamp: now.Add(-10 * time.Second),
			Source: timeline.SourceK8sEvent, Kind: "NodeClaim", APIVersion: karpenter.APIVersionV1,
			Name: "gpu-batch-ready-hc846", UID: "u2", EventType: timeline.EventTypeWarning,
			Reason:  "InsufficientCapacityError",
			Message: "NodeClaim gpu-batch-ready-hc846 event: creating instance, insufficient capacity, with fleet error(s), VcpuLimitExceeded: You have requested more vCPU capacity than your current vCPU limit of 0 allows.",
			Labels:  map[string]string{karpenter.NodePoolLabelKey: "gpu-batch-ready"},
		},
		{
			ID: "e3", Seq: 3, Timestamp: now.Add(-5 * time.Second),
			Source: timeline.SourceK8sEvent, Kind: "NodeClaim", APIVersion: karpenter.APIVersionV1,
			Name: "gpu-batch-ready-njgzj", UID: "u3", EventType: timeline.EventTypeWarning,
			Reason:  "InsufficientCapacityError",
			Message: "NodeClaim gpu-batch-ready-njgzj event: creating instance, insufficient capacity, with fleet error(s), UnfulfillableCapacity: Unable to fulfill capacity due to your request configuration.",
			Labels:  map[string]string{karpenter.NodePoolLabelKey: "gpu-batch-ready"},
		},
	}

	records := BuildActivityRecords(events)
	got := SummarizePoolLaunchFailuresForPools(records, now, DefaultLaunchFailureWindow, nil)["gpu-batch-ready"]
	want := "UnfulfillableCapacity ×2 · VcpuLimitExceeded"
	if formatted := got.FormatReasons(2); formatted != want {
		t.Fatalf("FormatReasons = %q, want %q", formatted, want)
	}
}

func TestMatchingReadyNodePools(t *testing.T) {
	ready := true
	gpuPool := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": karpenter.APIVersionV1,
		"kind":       karpenter.NodePoolKind,
		"metadata":   map[string]any{"name": "gpu-batch-ready", "generation": int64(1)},
		"spec": map[string]any{
			"limits": map[string]any{"nvidia.com/gpu": "4", "cpu": "32"},
			"template": map[string]any{
				"metadata": map[string]any{
					"labels": map[string]any{"workload-tier": "gpu-batch"},
				},
				"spec": map[string]any{
					"nodeClassRef": map[string]any{"group": "karpenter.k8s.aws", "kind": "EC2NodeClass", "name": "default"},
					"requirements": []any{
						map[string]any{"key": "kubernetes.io/arch", "operator": "In", "values": []any{"amd64"}},
						map[string]any{"key": "node.kubernetes.io/instance-type", "operator": "In", "values": []any{"g5.xlarge", "g6.xlarge"}},
					},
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
			"resources": map[string]any{"cpu": "0", "nvidia.com/gpu": "0"},
		},
	}}
	generalPool := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": karpenter.APIVersionV1,
		"kind":       karpenter.NodePoolKind,
		"metadata":   map[string]any{"name": "core-on-demand", "generation": int64(1)},
		"spec": map[string]any{
			"template": map[string]any{
				"spec": map[string]any{
					"nodeClassRef": map[string]any{"group": "karpenter.k8s.aws", "kind": "EC2NodeClass", "name": "default"},
					"requirements": []any{
						map[string]any{"key": "kubernetes.io/arch", "operator": "In", "values": []any{"amd64"}},
					},
				},
			},
		},
		"status": map[string]any{
			"conditions": []any{
				map[string]any{"type": "Ready", "status": "True", "observedGeneration": int64(1)},
			},
		},
	}}
	notReadyPool := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": karpenter.APIVersionV1,
		"kind":       karpenter.NodePoolKind,
		"metadata":   map[string]any{"name": "broken-pool", "generation": int64(1)},
		"status": map[string]any{
			"conditions": []any{
				map[string]any{"type": "Ready", "status": "False", "observedGeneration": int64(1)},
			},
		},
	}}
	pools := []DemandPoolInput{
		{NodePool: gpuPool, NodeClassReady: &ready, ProvisionedKnown: true},
		{NodePool: generalPool, NodeClassReady: &ready, ProvisionedKnown: true},
		{NodePool: notReadyPool, NodeClassReady: &ready, ProvisionedKnown: true},
	}

	gpuToleration := corev1.Toleration{Key: "nvidia.com/gpu", Value: "true", Effect: corev1.TaintEffectNoSchedule}
	gpuRequests := corev1.ResourceList{corev1.ResourceName("nvidia.com/gpu"): resource.MustParse("1")}

	t.Run("matches Ready pool pinned via karpenter.sh/nodepool with GPU request", func(t *testing.T) {
		pod := &corev1.Pod{Spec: corev1.PodSpec{
			NodeSelector: map[string]string{karpenter.NodePoolLabelKey: "gpu-batch-ready"},
			Tolerations:  []corev1.Toleration{gpuToleration},
			Containers:   []corev1.Container{{Name: "gpu", Resources: corev1.ResourceRequirements{Requests: gpuRequests}}},
		}}
		got := MatchingReadyNodePools(pod, pools)
		if len(got) != 1 || got[0] != "gpu-batch-ready" {
			t.Fatalf("MatchingReadyNodePools = %v, want [gpu-batch-ready]", got)
		}
	})

	t.Run("matches Ready pool via template label without explicit nodepool key", func(t *testing.T) {
		pod := &corev1.Pod{Spec: corev1.PodSpec{
			NodeSelector: map[string]string{"workload-tier": "gpu-batch"},
			Tolerations:  []corev1.Toleration{gpuToleration},
			Containers:   []corev1.Container{{Name: "gpu", Resources: corev1.ResourceRequirements{Requests: gpuRequests}}},
		}}
		got := MatchingReadyNodePools(pod, pools)
		if len(got) != 1 || got[0] != "gpu-batch-ready" {
			t.Fatalf("MatchingReadyNodePools = %v, want [gpu-batch-ready]", got)
		}
	})

	t.Run("counterfactual: non-existent pool matches nothing", func(t *testing.T) {
		pod := &corev1.Pod{Spec: corev1.PodSpec{
			NodeSelector: map[string]string{karpenter.NodePoolLabelKey: "does-not-exist"},
		}}
		if got := MatchingReadyNodePools(pod, pools); len(got) != 0 {
			t.Fatalf("MatchingReadyNodePools = %v, want empty", got)
		}
	})

	t.Run("counterfactual: NotReady pool does not match", func(t *testing.T) {
		pod := &corev1.Pod{Spec: corev1.PodSpec{
			NodeSelector: map[string]string{karpenter.NodePoolLabelKey: "broken-pool"},
		}}
		if got := MatchingReadyNodePools(pod, pools); len(got) != 0 {
			t.Fatalf("MatchingReadyNodePools = %v, want empty", got)
		}
	})

	t.Run("counterfactual: missing required taint toleration does not match", func(t *testing.T) {
		pod := &corev1.Pod{Spec: corev1.PodSpec{
			NodeSelector: map[string]string{karpenter.NodePoolLabelKey: "gpu-batch-ready"},
		}}
		if got := MatchingReadyNodePools(pod, pools); len(got) != 0 {
			t.Fatalf("MatchingReadyNodePools = %v, want empty", got)
		}
	})

	t.Run("counterfactual: undeclared custom label typo does not match any pool", func(t *testing.T) {
		pod := &corev1.Pod{Spec: corev1.PodSpec{
			NodeSelector: map[string]string{"team": "paymnts"},
		}}
		if got := MatchingReadyNodePools(pod, pools); len(got) != 0 {
			t.Fatalf("MatchingReadyNodePools = %v, want empty", got)
		}
	})

	t.Run("counterfactual: typo on declared template label value does not match", func(t *testing.T) {
		pod := &corev1.Pod{Spec: corev1.PodSpec{
			NodeSelector: map[string]string{"workload-tier": "gpu-batchh"},
			Tolerations:  []corev1.Toleration{gpuToleration},
		}}
		if got := MatchingReadyNodePools(pod, pools); len(got) != 0 {
			t.Fatalf("MatchingReadyNodePools = %v, want empty", got)
		}
	})

	t.Run("counterfactual: unconfirmed zone on pool that leaves zone undeclared does not match even when paired with nodepool pin", func(t *testing.T) {
		pod := &corev1.Pod{Spec: corev1.PodSpec{
			NodeSelector: map[string]string{
				karpenter.NodePoolLabelKey:    "gpu-batch-ready",
				"topology.kubernetes.io/zone": "us-east-1c",
			},
			Tolerations: []corev1.Toleration{gpuToleration},
		}}
		if got := MatchingReadyNodePools(pod, pools); len(got) != 0 {
			t.Fatalf("MatchingReadyNodePools = %v, want empty when zone is undeclared on the pool", got)
		}
	})

	t.Run("counterfactual: DaemonSet and mirror pods are never matched", func(t *testing.T) {
		isCtrl := true
		dsPod := &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{
				OwnerReferences: []metav1.OwnerReference{{APIVersion: "apps/v1", Kind: "DaemonSet", Name: "agent", Controller: &isCtrl}},
			},
			Spec: corev1.PodSpec{
				NodeSelector: map[string]string{karpenter.NodePoolLabelKey: "gpu-batch-ready"},
				Tolerations:  []corev1.Toleration{gpuToleration},
			},
		}
		if got := MatchingReadyNodePools(dsPod, pools); len(got) != 0 {
			t.Fatalf("DaemonSet pod matched %v, want empty", got)
		}
		mirrorPod := &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{
				Annotations: map[string]string{corev1.MirrorPodAnnotationKey: "hash"},
			},
			Spec: corev1.PodSpec{
				NodeSelector: map[string]string{karpenter.NodePoolLabelKey: "gpu-batch-ready"},
				Tolerations:  []corev1.Toleration{gpuToleration},
			},
		}
		if got := MatchingReadyNodePools(mirrorPod, pools); len(got) != 0 {
			t.Fatalf("mirror pod matched %v, want empty", got)
		}
	})

	t.Run("counterfactual: required matchFields metadata.name never matches a NodePool", func(t *testing.T) {
		pod := &corev1.Pod{Spec: corev1.PodSpec{
			NodeSelector: map[string]string{karpenter.NodePoolLabelKey: "gpu-batch-ready"},
			Tolerations:  []corev1.Toleration{gpuToleration},
			Affinity: &corev1.Affinity{
				NodeAffinity: &corev1.NodeAffinity{
					RequiredDuringSchedulingIgnoredDuringExecution: &corev1.NodeSelector{
						NodeSelectorTerms: []corev1.NodeSelectorTerm{{
							MatchFields: []corev1.NodeSelectorRequirement{{
								Key: "metadata.name", Operator: corev1.NodeSelectorOpIn, Values: []string{"gpu-01"},
							}},
						}},
					},
				},
			},
		}}
		if got := MatchingReadyNodePools(pod, pools); len(got) != 0 {
			t.Fatalf("matchFields metadata.name pod matched %v, want empty", got)
		}
	})

	t.Run("NodeClassReady=false alone does not influence MatchingReadyNodePools (derives from NodePool only)", func(t *testing.T) {
		notReadyClass := false
		poolWithNotReadyClass := []DemandPoolInput{{
			NodePool:         gpuPool,
			NodeClassReady:   &notReadyClass,
			ProvisionedKnown: true,
		}}
		pod := &corev1.Pod{Spec: corev1.PodSpec{
			NodeSelector: map[string]string{karpenter.NodePoolLabelKey: "gpu-batch-ready"},
			Tolerations:  []corev1.Toleration{gpuToleration},
		}}
		if got := MatchingReadyNodePools(pod, poolWithNotReadyClass); len(got) != 1 || got[0] != "gpu-batch-ready" {
			t.Fatalf("MatchingReadyNodePools = %v, want [gpu-batch-ready] (must not leak unread NodeClass state)", got)
		}
	})
}

func TestSummarizePoolLaunchFailuresForPools_IdentityAndCoherentLatest(t *testing.T) {
	now := time.Date(2026, time.July, 13, 12, 0, 0, 0, time.UTC)

	t.Run("delete and recreate pool under same name excludes predecessor UID and ambiguous name-only history", func(t *testing.T) {
		events := []timeline.TimelineEvent{
			// Predecessor pool's NodeClaim add (carries Owner.UID = pool-uid-old) + K8s Event (label-only)
			{
				ID: "old-nc-add", Timestamp: now.Add(-15 * time.Minute),
				Source: timeline.SourceInformer, Kind: "NodeClaim", APIVersion: karpenter.APIVersionV1,
				Name: "gpu-batch-ready-old1", UID: "nc-old-1", EventType: timeline.EventTypeAdd,
				Owner:  &timeline.OwnerInfo{Kind: "NodePool", Name: "gpu-batch-ready", UID: "pool-uid-old"},
				Labels: map[string]string{karpenter.NodePoolLabelKey: "gpu-batch-ready"},
			},
			{
				ID: "old-nc-fail", Timestamp: now.Add(-14 * time.Minute),
				Source: timeline.SourceK8sEvent, Kind: "NodeClaim", APIVersion: karpenter.APIVersionV1,
				Name: "gpu-batch-ready-old1", UID: "nc-old-1", EventType: timeline.EventTypeWarning,
				Reason: "InsufficientCapacityError", Message: "VcpuLimitExceeded: limit 0",
				Labels: map[string]string{karpenter.NodePoolLabelKey: "gpu-batch-ready"},
			},
			// Name-only K8s event without Owner.UID — ambiguous once pool-uid-old was seen.
			{
				ID: "ambig-nc-fail", Timestamp: now.Add(-4 * time.Minute),
				Source: timeline.SourceK8sEvent, Kind: "NodeClaim", APIVersion: karpenter.APIVersionV1,
				Name: "gpu-batch-ready-ambig", UID: "nc-ambig", EventType: timeline.EventTypeWarning,
				Reason: "LaunchFailed", Message: "VcpuLimitExceeded: limit 0",
				Labels: map[string]string{karpenter.NodePoolLabelKey: "gpu-batch-ready"},
			},
		}
		records := BuildActivityRecords(events)
		// Verify BuildActivityRecords carried Owner.UID and preserved it across label-only event.
		foundOldUID := false
		for _, rec := range records {
			if rec.Episode.Claim != nil && rec.Episode.Claim.Ref.Name == "gpu-batch-ready-old1" {
				if rec.Episode.Pool == nil || rec.Episode.Pool.UID != "pool-uid-old" {
					t.Fatalf("episode.Pool = %+v, want UID pool-uid-old preserved", rec.Episode.Pool)
				}
				foundOldUID = true
			}
		}
		if !foundOldUID {
			t.Fatal("did not find old claim episode")
		}

		currentPools := map[string]PoolIdentity{
			"gpu-batch-ready": {UID: "pool-uid-new", CreatedAt: now.Add(-5 * time.Minute)},
		}
		got := SummarizePoolLaunchFailuresForPools(records, now, DefaultLaunchFailureWindow, currentPools)
		if len(got) != 0 {
			t.Fatalf("recreated pool inherited predecessor/ambiguous failures: %+v", got)
		}
	})

	t.Run("LatestAt, LatestReason, and LatestMessage always come from one coherent record", func(t *testing.T) {
		launchAt := now.Add(-6 * time.Minute)
		blockedAt := now.Add(-2 * time.Minute)
		events := []timeline.TimelineEvent{
			{
				ID: "launch-fail", Timestamp: launchAt,
				Source: timeline.SourceK8sEvent, Kind: "NodeClaim", APIVersion: karpenter.APIVersionV1,
				Name: "gpu-batch-ready-1", UID: "nc-1", EventType: timeline.EventTypeWarning,
				Reason: "InsufficientCapacityError", Message: "VcpuLimitExceeded: vCPU limit of 0",
				Labels: map[string]string{karpenter.NodePoolLabelKey: "gpu-batch-ready"},
			},
			{
				ID: "blocked-newer", Timestamp: blockedAt,
				Source: timeline.SourceK8sEvent, Kind: "NodePool", APIVersion: karpenter.APIVersionV1,
				Name: "gpu-batch-ready", UID: "np-1", EventType: timeline.EventTypeNormal,
				Reason: "NoCompatibleInstanceTypes", Message: "no compatible instance types",
			},
		}
		got := SummarizePoolLaunchFailuresForPools(BuildActivityRecords(events), now, DefaultLaunchFailureWindow, nil)
		s := got["gpu-batch-ready"]
		if !s.LatestAt.Equal(launchAt) || s.LatestReason != "VcpuLimitExceeded" || !strings.Contains(s.LatestMessage, "VcpuLimitExceeded") {
			t.Fatalf("inconsistent Latest triple: at=%v reason=%q msg=%q (want launchAt=%v + VcpuLimitExceeded)", s.LatestAt, s.LatestReason, s.LatestMessage, launchAt)
		}
		// One launch failure plus one NoCompatibleInstanceTypes block must NOT
		// count as repeated launch failures (requires >=2 actual launch failures).
		if s.Repeated() {
			t.Fatalf("expected Repeated() = false for 1 launch failure + 1 blocked provision, got %+v", s)
		}
	})

	t.Run("concrete cloud error codes win over InsufficientCapacityError wrapper and Ready-rollup is excluded", func(t *testing.T) {
		events := []timeline.TimelineEvent{
			{
				ID: "subnet-fail", Timestamp: now.Add(-5 * time.Minute),
				Source: timeline.SourceK8sEvent, Kind: "NodeClaim", APIVersion: karpenter.APIVersionV1,
				Name: "net-1", UID: "nc-net-1", EventType: timeline.EventTypeWarning,
				Reason:  "InsufficientCapacityError",
				Message: "creating instance, InsufficientFreeAddressesInSubnet: subnet full",
				Labels:  map[string]string{karpenter.NodePoolLabelKey: "net-pool"},
			},
			{
				ID: "ready-rollup", Timestamp: now.Add(-4 * time.Minute),
				Source: timeline.SourceInformer, Kind: "NodeClaim", APIVersion: karpenter.APIVersionV1,
				Name: "ready-1", UID: "nc-ready-1", EventType: timeline.EventTypeUpdate,
				Labels: map[string]string{karpenter.NodePoolLabelKey: "ready-only-pool"},
				Diff:   &k8score.DiffInfo{Fields: []k8score.FieldChange{{Path: "status.conditions[Ready]", NewValue: "False\x00NodeNotReady"}}},
			},
		}
		got := SummarizePoolLaunchFailuresForPools(BuildActivityRecords(events), now, DefaultLaunchFailureWindow, nil)
		if netSummary, ok := got["net-pool"]; !ok || netSummary.LatestReason != "InsufficientFreeAddressesInSubnet" {
			t.Fatalf("net-pool = %+v, want InsufficientFreeAddressesInSubnet ahead of InsufficientCapacityError", netSummary)
		}
		if _, ok := got["ready-only-pool"]; ok {
			t.Fatalf("Ready-rollup condition failure must not be counted as a launch failure: %+v", got["ready-only-pool"])
		}
	})

	t.Run("extracts concrete AWS, Azure, and GCP cloud provider error tokens ahead of InsufficientCapacityError", func(t *testing.T) {
		cases := []struct {
			message string
			want    string
		}{
			{"CreateFleet: MaxSpotInstanceCountExceeded: Max spot instance count exceeded", "MaxSpotInstanceCountExceeded"},
			{"NodeClaim gpu-batch-ready-csmcf event: creating instance, insufficient capacity, with fleet error(s), MaxSpotInstanceCountExceeded: Max spot instance count exceeded; UnfulfillableCapacity: Unable to fulfill capacity due to your request configuration. Please adjust your request and try again. (aws-error-code=UnfulfillableCapacity)", "MaxSpotInstanceCountExceeded"},
			{"UnfulfillableCapacity: Unable to fulfill capacity due to your request configuration", "UnfulfillableCapacity"},
			{"Not enough free addresses in subnet subnet-123", "InsufficientFreeAddressesInSubnet"},
			{"Subnet subnet-123 does not have sufficient free IPv4 addresses or prefixes", "InsufficientFreeAddressesInSubnet"},
			{"There aren't sufficient free Ipv4 addresses or prefixes", "InsufficientFreeAddressesInSubnet"},
			{"regional on-demand vCPU quota limit for subscription has been reached", "RegionalQuotaReached"},
			{"OverconstrainedZonalAllocationFailure: unable to allocate VM", "OverconstrainedZonalAllocationFailure"},
			{"ZonalAllocationFailed: Allocation failed. We do not have sufficient capacity for the requested VM size in this zone", "ZonalAllocationFailure"},
			{"AllocationFailed: Allocation failed. We do not have sufficient capacity for the requested VM size", "AllocationFailure"},
			{"googleapi: Error 503: ZONE_RESOURCE_POOL_EXHAUSTED_WITH_DETAILS", "ZONE_RESOURCE_POOL_EXHAUSTED"},
			{"googleapi: Error 403: QUOTA_EXCEEDED for NVIDIA_H100_GPUS", "QuotaExceeded"},
			{"Azure ARM QuotaExceeded: core quota exceeded", "QuotaExceeded"},
		}
		for i, tc := range cases {
			poolName := fmt.Sprintf("cloud-pool-%d", i)
			events := []timeline.TimelineEvent{{
				ID: fmt.Sprintf("ev-%d", i), Timestamp: now.Add(-2 * time.Minute),
				Source: timeline.SourceK8sEvent, Kind: "NodeClaim", APIVersion: karpenter.APIVersionV1,
				Name: fmt.Sprintf("nc-%d", i), UID: fmt.Sprintf("uid-%d", i), EventType: timeline.EventTypeWarning,
				Reason: "InsufficientCapacityError", Message: tc.message,
				Labels: map[string]string{karpenter.NodePoolLabelKey: poolName},
			}}
			got := SummarizePoolLaunchFailuresForPools(BuildActivityRecords(events), now, DefaultLaunchFailureWindow, nil)
			summary, ok := got[poolName]
			if !ok || summary.LatestReason != tc.want {
				t.Errorf("message %q => reason %q (ok=%v), want %q", tc.message, summary.LatestReason, ok, tc.want)
			}
		}
		if got := matchKnownFailureToken("", "subnet has sufficient free IPv4 addresses or prefixes"); got != "" {
			t.Fatalf("positive IPv4 availability prose must not match failure token, got %q", got)
		}
	})

	t.Run("end_to_end_condition_diffs_and_direct_events_for_azure_aws_gcp_launch_failures", func(t *testing.T) {
		events := []timeline.TimelineEvent{
			{
				ID: "aks-cond", Seq: 1, Timestamp: now.Add(-5 * time.Minute),
				Source: timeline.SourceInformer, Kind: "NodeClaim", APIVersion: karpenter.APIVersionV1,
				Name: "aks-claim-1", UID: "aks-1", EventType: timeline.EventTypeUpdate,
				Labels: map[string]string{karpenter.NodePoolLabelKey: "aks-gpu"},
				Diff:   &k8score.DiffInfo{Fields: []k8score.FieldChange{{Path: "status.conditions[Launched]", NewValue: "Unknown\x00SubscriptionQuotaReached"}}},
			},
			{
				ID: "aks-ev", Seq: 2, Timestamp: now.Add(-4 * time.Minute),
				Source: timeline.SourceK8sEvent, Kind: "NodeClaim", APIVersion: karpenter.APIVersionV1,
				Name: "aks-claim-2", UID: "aks-2", EventType: timeline.EventTypeWarning,
				Reason: "SKUNotAvailable", Message: "SKU unavailable in zone",
				Labels: map[string]string{karpenter.NodePoolLabelKey: "aks-gpu"},
			},
			{
				ID: "aws-cond", Seq: 3, Timestamp: now.Add(-3 * time.Minute),
				Source: timeline.SourceInformer, Kind: "NodeClaim", APIVersion: karpenter.APIVersionV1,
				Name: "aws-claim-1", UID: "aws-1", EventType: timeline.EventTypeUpdate,
				Labels: map[string]string{karpenter.NodePoolLabelKey: "aws-gpu"},
				Diff:   &k8score.DiffInfo{Fields: []k8score.FieldChange{{Path: "status.conditions[Launched]", NewValue: "Unknown\x00UserDataSizeLimitExceeded"}}},
			},
			{
				ID: "gcp-cond", Seq: 4, Timestamp: now.Add(-2 * time.Minute),
				Source: timeline.SourceInformer, Kind: "NodeClaim", APIVersion: karpenter.APIVersionV1,
				Name: "gcp-claim-1", UID: "gcp-1", EventType: timeline.EventTypeUpdate,
				Labels: map[string]string{karpenter.NodePoolLabelKey: "gcp-gpu"},
				Diff:   &k8score.DiffInfo{Fields: []k8score.FieldChange{{Path: "status.conditions[Launched]", NewValue: "Unknown\x00ResourceNotReady"}}},
			},
			{
				ID: "gcp-disk", Seq: 5, Timestamp: now.Add(-1 * time.Minute),
				Source: timeline.SourceInformer, Kind: "NodeClaim", APIVersion: karpenter.APIVersionV1,
				Name: "gcp-claim-2", UID: "gcp-2", EventType: timeline.EventTypeUpdate,
				Labels: map[string]string{karpenter.NodePoolLabelKey: "gcp-gpu"},
				Diff:   &k8score.DiffInfo{Fields: []k8score.FieldChange{{Path: "status.conditions[Launched]", NewValue: "Unknown\x00BootDiskTooSmall"}}},
			},
		}
		records := BuildActivityRecords(events)
		got := SummarizePoolLaunchFailuresForPools(records, now, DefaultLaunchFailureWindow, nil)
		aks, ok := got["aks-gpu"]
		if !ok || aks.LaunchFailures != 2 || !aks.Repeated() || aks.LatestReason != "SKUNotAvailable" {
			t.Fatalf("aks-gpu summary = %+v, want 2 launch failures (SubscriptionQuotaReached + SKUNotAvailable)", aks)
		}
		// Condition transition Launched=Unknown/SubscriptionQuotaReached must
		// emit the same specific PrimaryReasonCode ("quota_exceeded") as an Event.
		foundQuotaCond := false
		for _, rec := range records {
			if rec.Episode.Claim != nil && rec.Episode.Claim.Ref.Name == "aks-claim-1" {
				foundQuotaCond = true
				if rec.Episode.PrimaryReasonCode != "quota_exceeded" {
					t.Fatalf("Launched=Unknown/SubscriptionQuotaReached PrimaryReasonCode = %q, want quota_exceeded", rec.Episode.PrimaryReasonCode)
				}
			}
		}
		if !foundQuotaCond {
			t.Fatalf("expected Activity record for aks-claim-1")
		}
		aws, ok := got["aws-gpu"]
		if !ok || aws.LaunchFailures != 1 || aws.LatestReason != "UserDataSizeLimitExceeded" {
			t.Fatalf("aws-gpu summary = %+v, want 1 launch failure (UserDataSizeLimitExceeded)", aws)
		}
		gcp, ok := got["gcp-gpu"]
		if !ok || gcp.LaunchFailures != 1 || gcp.Repeated() || gcp.LatestReason != "BootDiskTooSmall" {
			t.Fatalf("gcp-gpu summary = %+v, want 1 launch failure (BootDiskTooSmall only; ResourceNotReady must not classify as launch failure)", gcp)
		}
	})

	t.Run("every_launch_failure_event_classification_satisfies_karpenter_IsFailureReason", func(t *testing.T) {
		for reason, cls := range karpenterEventClassifications {
			if cls.activityType == capacityapi.ActivityLaunchFailure &&
				!karpenter.IsFailedLifecycleCondition(metav1.Condition{Type: "Launched", Status: metav1.ConditionUnknown, Reason: reason}) {
				t.Errorf("karpenterEventClassifications[%q] is ActivityLaunchFailure but IsFailedLifecycleCondition(Launched/Unknown/%q) = false", reason, reason)
			}
		}
		// Wrapper events carrying provider tokens (e.g. GCP QUOTA_EXCEEDED,
		// camelCase quotaExceeded) and Launched=Unknown/VCPULimitExceeded must
		// emit the same specific Activity PrimaryReasonCode as Overview/MCP.
		wrapped := BuildActivityRecords([]timeline.TimelineEvent{
			{
				ID: "gcp-wrap", Seq: 1, Timestamp: now.Add(-3 * time.Minute),
				Source: timeline.SourceK8sEvent, Kind: "NodeClaim", APIVersion: karpenter.APIVersionV1,
				Name: "gcp-wrap-1", UID: "gw-1", EventType: timeline.EventTypeWarning,
				Reason:  "InsufficientCapacityError",
				Message: "googleapi: Error 403: QUOTA_EXCEEDED for NVIDIA_H100_GPUS",
				Labels:  map[string]string{karpenter.NodePoolLabelKey: "gcp-wrap"},
			},
			{
				ID: "camel-quota", Seq: 2, Timestamp: now.Add(-2 * time.Minute),
				Source: timeline.SourceK8sEvent, Kind: "NodeClaim", APIVersion: karpenter.APIVersionV1,
				Name: "camel-1", UID: "gw-2", EventType: timeline.EventTypeWarning,
				Reason:  "InsufficientCapacityError",
				Message: "googleapi: Error 403: quotaExceeded for GPUS_ALL_REGIONS",
				Labels:  map[string]string{karpenter.NodePoolLabelKey: "gcp-wrap"},
			},
			{
				ID: "aws-vcpu-cond", Seq: 3, Timestamp: now.Add(-1 * time.Minute),
				Source: timeline.SourceInformer, Kind: "NodeClaim", APIVersion: karpenter.APIVersionV1,
				Name: "aws-vcpu-1", UID: "gw-3", EventType: timeline.EventTypeUpdate,
				Labels: map[string]string{karpenter.NodePoolLabelKey: "aws-wrap"},
				Diff:   &k8score.DiffInfo{Fields: []k8score.FieldChange{{Path: "status.conditions[Launched]", NewValue: "Unknown\x00VCPULimitExceeded"}}},
			},
		})
		byClaim := map[string]string{}
		for _, rec := range wrapped {
			if rec.Episode.Claim != nil {
				byClaim[rec.Episode.Claim.Ref.Name] = rec.Episode.PrimaryReasonCode
			}
		}
		if byClaim["gcp-wrap-1"] != "quota_exceeded" || byClaim["camel-1"] != "quota_exceeded" || byClaim["aws-vcpu-1"] != "vcpu_limit_exceeded" {
			t.Fatalf("Activity PrimaryReasonCodes = %+v, want quota_exceeded / quota_exceeded / vcpu_limit_exceeded", byClaim)
		}
		// GCE zone-operation QUOTA_EXCEEDED and synchronous quotaExceeded on
		// the same pool must collapse into one QuotaExceeded aggregation bucket
		// while preserving each raw provider message in RecentEvents.
		gcpWrapped := SummarizePoolLaunchFailuresForPools(wrapped, now, DefaultLaunchFailureWindow, nil)["gcp-wrap"]
		if len(gcpWrapped.Reasons) != 1 || gcpWrapped.Reasons[0].Reason != "QuotaExceeded" || gcpWrapped.Reasons[0].Count != 2 {
			t.Fatalf("gcp-wrap reasons = %+v, want single QuotaExceeded×2 bucket", gcpWrapped.Reasons)
		}
		if len(gcpWrapped.RecentEvents) != 2 || !strings.Contains(gcpWrapped.RecentEvents[0].Message, "quotaExceeded") || !strings.Contains(gcpWrapped.RecentEvents[1].Message, "QUOTA_EXCEEDED") {
			t.Fatalf("gcp-wrap RecentEvents = %+v, want both raw provider messages preserved", gcpWrapped.RecentEvents)
		}
	})

	t.Run("infers_pool_for_pre_boot_deleted_nodeclaim_events_with_generateName_and_guards", func(t *testing.T) {
		poolCreated := now.Add(-15 * time.Minute)
		events := []timeline.TimelineEvent{
			{
				ID: "deleted-claim-ok", Seq: 1, Timestamp: now.Add(-5 * time.Minute),
				Source: timeline.SourceK8sEvent, Kind: "NodeClaim", APIVersion: karpenter.APIVersionV1,
				Name: "gpu-batch-ready-6zc68", UID: "nc-del-1", EventType: timeline.EventTypeWarning,
				Reason:  "InsufficientCapacityError",
				Message: "MaxSpotInstanceCountExceeded: Max spot instance count exceeded; UnfulfillableCapacity: unable to fulfill",
			},
			{
				ID: "longest-prefix", Seq: 2, Timestamp: now.Add(-4 * time.Minute),
				Source: timeline.SourceK8sEvent, Kind: "NodeClaim", APIVersion: karpenter.APIVersionV1,
				Name: "gpu-batch-abc12", UID: "nc-del-2", EventType: timeline.EventTypeWarning,
				Reason:  "InsufficientCapacityError",
				Message: "InsufficientInstanceCapacity: capacity unavailable",
			},
			{
				ID: "invalid-suffix-extra", Seq: 3, Timestamp: now.Add(-3 * time.Minute),
				Source: timeline.SourceK8sEvent, Kind: "NodeClaim", APIVersion: karpenter.APIVersionV1,
				Name: "gpu-batch-ready-extra-suffix", UID: "nc-del-3", EventType: timeline.EventTypeWarning,
				Reason: "InsufficientCapacityError", Message: "VcpuLimitExceeded",
			},
			{
				ID: "invalid-suffix-upper", Seq: 4, Timestamp: now.Add(-3 * time.Minute),
				Source: timeline.SourceK8sEvent, Kind: "NodeClaim", APIVersion: karpenter.APIVersionV1,
				Name: "gpu-batch-ready-ABC12", UID: "nc-del-4", EventType: timeline.EventTypeWarning,
				Reason: "InsufficientCapacityError", Message: "VcpuLimitExceeded",
			},
			{
				ID: "predates-pool-created", Seq: 5, Timestamp: now.Add(-20 * time.Minute),
				Source: timeline.SourceK8sEvent, Kind: "NodeClaim", APIVersion: karpenter.APIVersionV1,
				Name: "gpu-batch-ready-old99", UID: "nc-del-5", EventType: timeline.EventTypeWarning,
				Reason: "InsufficientCapacityError", Message: "VcpuLimitExceeded",
			},
			// Predecessor UID on "recreated" pool marks it recreated, so a
			// deleted-claim event on "recreated-ab12c" must be excluded.
			{
				ID: "recreated-pred", Seq: 6, Timestamp: now.Add(-8 * time.Minute),
				Source: timeline.SourceInformer, Kind: "NodeClaim", APIVersion: karpenter.APIVersionV1,
				Name: "recreated-old11", UID: "nc-rec-old", EventType: timeline.EventTypeUpdate,
				Owner: &timeline.OwnerInfo{Kind: "NodePool", Name: "recreated", UID: "pool-old-uid"},
				Diff:  &k8score.DiffInfo{Fields: []k8score.FieldChange{{Path: "status.conditions[Launched]", NewValue: "Unknown\x00LaunchFailed"}}},
			},
			{
				ID: "recreated-deleted-claim", Seq: 7, Timestamp: now.Add(-2 * time.Minute),
				Source: timeline.SourceK8sEvent, Kind: "NodeClaim", APIVersion: karpenter.APIVersionV1,
				Name: "recreated-ab12c", UID: "nc-rec-2", EventType: timeline.EventTypeWarning,
				Reason: "InsufficientCapacityError", Message: "VcpuLimitExceeded",
			},
		}
		records := BuildActivityRecords(events)
		currentPools := map[string]PoolIdentity{
			"gpu":             {UID: "uid-gpu", CreatedAt: poolCreated},
			"gpu-batch":       {UID: "uid-gpu-batch", CreatedAt: poolCreated},
			"gpu-batch-ready": {UID: "uid-gpu-batch-ready", CreatedAt: poolCreated},
			"recreated":       {UID: "pool-new-uid", CreatedAt: poolCreated},
		}
		got := SummarizePoolLaunchFailuresForPools(records, now, DefaultLaunchFailureWindow, currentPools)

		if s, ok := got["gpu-batch-ready"]; !ok || s.LaunchFailures != 1 || s.LatestReason != "MaxSpotInstanceCountExceeded" {
			t.Fatalf("gpu-batch-ready = %+v (ok=%v), want 1 failure with MaxSpotInstanceCountExceeded (excluding invalid suffixes and pre-creation event)", s, ok)
		}
		if s, ok := got["gpu-batch"]; !ok || s.LaunchFailures != 1 || s.LatestReason != "InsufficientInstanceCapacity" {
			t.Fatalf("gpu-batch = %+v (ok=%v), want 1 failure matched by longest prefix", s, ok)
		}
		if _, ok := got["gpu"]; ok {
			t.Fatalf("shorter prefix pool 'gpu' must not receive gpu-batch-abc12: %+v", got["gpu"])
		}
		if _, ok := got["recreated"]; ok {
			t.Fatalf("recreated pool must exclude inferred deleted-claim event: %+v", got["recreated"])
		}
		// Ensure SummarizePoolLaunchFailuresForPools did not mutate shared Episode.Pool.
		for _, rec := range records {
			if rec.Episode.Claim != nil && rec.Episode.Claim.Ref.Name == "gpu-batch-ready-6zc68" && rec.Episode.Pool != nil {
				t.Fatalf("SummarizePoolLaunchFailuresForPools mutated shared Episode.Pool: %+v", rec.Episode.Pool)
			}
		}
	})
}

func TestDiagnosePinnedNodePool(t *testing.T) {
	mkPool := func(name string, conds []any, spec map[string]any, statusResources map[string]any, gen int64, deleting bool) *unstructured.Unstructured {
		meta := map[string]any{"name": name, "generation": gen}
		if deleting {
			meta["deletionTimestamp"] = "2026-07-13T12:00:00Z"
		}
		status := map[string]any{"conditions": conds}
		if statusResources != nil {
			status["resources"] = statusResources
		}
		return &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": karpenter.APIVersionV1, "kind": karpenter.NodePoolKind,
			"metadata": meta, "spec": spec, "status": status,
		}}
	}
	readyCond := []any{map[string]any{"type": "Ready", "status": "True", "observedGeneration": int64(1)}}
	gpuTaint := map[string]any{"key": "nvidia.com/gpu", "value": "true", "effect": "NoSchedule"}
	startupTaint := map[string]any{"key": "node.cilium.io/agent-not-ready", "value": "true", "effect": "NoExecute"}

	gpuPool := mkPool("gpu-batch", readyCond, map[string]any{
		"limits": map[string]any{"nvidia.com/gpu": "4", "cpu": "32"},
		"template": map[string]any{
			"metadata": map[string]any{"labels": map[string]any{"workload-tier": "gpu-batch"}},
			"spec": map[string]any{
				"taints": []any{
					gpuTaint,
					map[string]any{"key": "dedicated", "effect": "NoSchedule"},
					map[string]any{"key": "soft-hint", "value": "gpu", "effect": "PreferNoSchedule"},
				},
				"startupTaints": []any{startupTaint},
			},
		},
	}, map[string]any{"cpu": "0", "nvidia.com/gpu": "0"}, 1, false)
	startupOnlyPool := mkPool("startup-only", readyCond, map[string]any{
		"template": map[string]any{"spec": map[string]any{"startupTaints": []any{startupTaint}}},
	}, nil, 1, false)
	notReadyPool := mkPool("broken-pool", []any{map[string]any{
		"type": "Ready", "status": "False", "observedGeneration": int64(1),
		"reason": "NodeClassNotReady", "message": `EC2NodeClass "broken" is not ready`,
	}}, map[string]any{
		"template": map[string]any{"spec": map[string]any{"taints": []any{gpuTaint}}},
	}, nil, 1, false)
	staleGenPool := mkPool("stale-pool", []any{map[string]any{
		"type": "Ready", "status": "False", "observedGeneration": int64(1), "reason": "NodeClassNotReady",
	}}, map[string]any{}, nil, 2, false)
	deletingPool := mkPool("deleting-pool", readyCond, map[string]any{
		"template": map[string]any{"spec": map[string]any{"taints": []any{gpuTaint}}},
	}, nil, 1, true)
	saturatedPool := mkPool("saturated-pool", readyCond, map[string]any{
		"limits":   map[string]any{"cpu": "16"},
		"template": map[string]any{"spec": map[string]any{"taints": []any{gpuTaint}}},
	}, map[string]any{"cpu": "16"}, 1, false)
	scaleZeroPool := mkPool("scale-zero", readyCond, map[string]any{
		"limits":   map[string]any{"nvidia.com/gpu": "8"},
		"template": map[string]any{"spec": map[string]any{"taints": []any{gpuTaint}}},
	}, nil, 1, false)
	staticPool := mkPool("static-broken", []any{map[string]any{
		"type": "Ready", "status": "False", "observedGeneration": int64(1),
	}}, map[string]any{"replicas": int64(0)}, nil, 1, false)

	ready := true
	pools := []DemandPoolInput{
		{NodePool: gpuPool, NodeClassReady: &ready, ProvisionedKnown: true},
		{NodePool: startupOnlyPool, NodeClassReady: &ready},
		{NodePool: notReadyPool, NodeClassReady: &ready},
		{NodePool: staleGenPool, NodeClassReady: &ready},
		{NodePool: deletingPool, NodeClassReady: &ready},
		{NodePool: saturatedPool, NodeClassReady: &ready, ProvisionedKnown: true},
		{NodePool: scaleZeroPool, NodeClassReady: &ready},
		{NodePool: staticPool, NodeClassReady: &ready},
	}

	t.Run("pinned NotReady leads with NotReady and records secondary taint", func(t *testing.T) {
		pod := &corev1.Pod{Spec: corev1.PodSpec{NodeSelector: map[string]string{karpenter.NodePoolLabelKey: "broken-pool"}}}
		got := DiagnosePinnedNodePool(pod, pools)
		if got == nil || got.Kind != PinnedNodePoolNotReady || got.PoolName != "broken-pool" || got.ReadyReason != "NodeClassNotReady" {
			t.Fatalf("got %+v, want broken-pool NotReady/NodeClassNotReady", got)
		}
		if len(got.UntoleratedTaints) != 1 || got.UntoleratedTaints[0].Key != "nvidia.com/gpu" {
			t.Errorf("UntoleratedTaints = %+v, want nvidia.com/gpu", got.UntoleratedTaints)
		}
		// Undeclared offering zone still reports NotReady.
		zonePod := &corev1.Pod{Spec: corev1.PodSpec{
			NodeSelector: map[string]string{karpenter.NodePoolLabelKey: "broken-pool", "topology.kubernetes.io/zone": "us-east-1c"},
		}}
		if got := DiagnosePinnedNodePool(zonePod, pools); got == nil || got.Kind != PinnedNodePoolNotReady {
			t.Errorf("zone on NotReady pool = %+v, want PinnedNodePoolNotReady", got)
		}
	})

	t.Run("UnhealthyDependents resolves current-gen NodeClassReady and ValidationSucceeded", func(t *testing.T) {
		ncPool := mkPool("v1-missing-nc", []any{
			map[string]any{"type": "ValidationSucceeded", "status": "False", "observedGeneration": int64(1), "reason": "StaleError"},
			map[string]any{"type": "NodeClassReady", "status": "False", "observedGeneration": int64(2), "reason": "NodeClassNotFound", "message": "NodeClass not found on cluster"},
			map[string]any{"type": "Ready", "status": "False", "observedGeneration": int64(2), "reason": "UnhealthyDependents", "message": "NodeClassReady=False"},
		}, map[string]any{
			"template": map[string]any{"spec": map[string]any{
				"nodeClassRef": map[string]any{"group": "karpenter.k8s.aws", "kind": "EC2NodeClass", "name": "gpu-nc"},
			}},
		}, nil, 2, false)
		got := DiagnosePinnedNodePool(&corev1.Pod{Spec: corev1.PodSpec{NodeSelector: map[string]string{karpenter.NodePoolLabelKey: "v1-missing-nc"}}}, []DemandPoolInput{{NodePool: ncPool}})
		if got == nil || got.ReadyConditionType != "NodeClassReady" || got.ReadyReason != "NodeClassNotFound" || got.NodeClassRef == nil || got.NodeClassRef.Name != "gpu-nc" {
			t.Fatalf("v1-missing-nc got %+v, want NodeClassReady/NodeClassNotFound + EC2NodeClass/gpu-nc", got)
		}

		valPool := mkPool("v1-invalid", []any{
			map[string]any{"type": "ValidationSucceeded", "status": "False", "observedGeneration": int64(1), "reason": "ValidationFailed", "message": "spec invalid"},
			map[string]any{"type": "Ready", "status": "False", "observedGeneration": int64(1), "reason": "UnhealthyDependents", "message": "ValidationSucceeded=False"},
		}, map[string]any{}, nil, 1, false)
		gotVal := DiagnosePinnedNodePool(&corev1.Pod{Spec: corev1.PodSpec{NodeSelector: map[string]string{karpenter.NodePoolLabelKey: "v1-invalid"}}}, []DemandPoolInput{{NodePool: valPool}})
		if gotVal == nil || gotVal.ReadyConditionType != "ValidationSucceeded" || gotVal.ReadyReason != "ValidationFailed" {
			t.Fatalf("v1-invalid got %+v, want ValidationSucceeded/ValidationFailed", gotVal)
		}
	})

	t.Run("pinned Ready pool reports permanent taints and ignores startupTaints and PreferNoSchedule", func(t *testing.T) {
		pod := &corev1.Pod{Spec: corev1.PodSpec{NodeSelector: map[string]string{karpenter.NodePoolLabelKey: "gpu-batch"}}}
		got := DiagnosePinnedNodePool(pod, pools)
		if got == nil || got.Kind != PinnedNodePoolUntoleratedTaint || len(got.UntoleratedTaints) != 2 ||
			got.UntoleratedTaints[0].Key != "dedicated" || got.UntoleratedTaints[1].Key != "nvidia.com/gpu" {
			t.Fatalf("got %+v, want [dedicated:NoSchedule, nvidia.com/gpu=true:NoSchedule]", got)
		}
		// Clean single-value required nodeAffinity pin works identically.
		affPod := &corev1.Pod{Spec: corev1.PodSpec{
			Affinity: &corev1.Affinity{NodeAffinity: &corev1.NodeAffinity{
				RequiredDuringSchedulingIgnoredDuringExecution: &corev1.NodeSelector{
					NodeSelectorTerms: []corev1.NodeSelectorTerm{{MatchExpressions: []corev1.NodeSelectorRequirement{{
						Key: karpenter.NodePoolLabelKey, Operator: corev1.NodeSelectorOpIn, Values: []string{"gpu-batch"},
					}}}},
				},
			}},
		}}
		if got := DiagnosePinnedNodePool(affPod, pools); got == nil || got.Kind != PinnedNodePoolUntoleratedTaint || got.PoolName != "gpu-batch" {
			t.Fatalf("single-value affinity pin got %+v, want gpu-batch UntoleratedTaint", got)
		}
		// startupTaints only must not trigger.
		if got := DiagnosePinnedNodePool(&corev1.Pod{Spec: corev1.PodSpec{NodeSelector: map[string]string{karpenter.NodePoolLabelKey: "startup-only"}}}, pools); got != nil {
			t.Fatalf("startup-only got %+v, want nil", got)
		}
	})

	t.Run("scale-to-zero spec.limits enforces absolute and universal zero limits", func(t *testing.T) {
		if got := DiagnosePinnedNodePool(&corev1.Pod{Spec: corev1.PodSpec{NodeSelector: map[string]string{karpenter.NodePoolLabelKey: "scale-zero"}}}, pools); got == nil || got.Kind != PinnedNodePoolUntoleratedTaint {
			t.Fatalf("scale-zero within limit got %+v, want UntoleratedTaint", got)
		}
		overLimit := &corev1.Pod{Spec: corev1.PodSpec{
			NodeSelector: map[string]string{karpenter.NodePoolLabelKey: "scale-zero"},
			Containers:   []corev1.Container{{Name: "gpu", Resources: corev1.ResourceRequirements{Requests: corev1.ResourceList{"nvidia.com/gpu": resource.MustParse("9")}}}},
		}}
		if got := DiagnosePinnedNodePool(overLimit, pools); got != nil {
			t.Fatalf("over-limit pod got %+v, want nil", got)
		}
		zeroCPU := mkPool("paused", readyCond, map[string]any{
			"limits":   map[string]any{"cpu": "0"},
			"template": map[string]any{"spec": map[string]any{"taints": []any{gpuTaint}}},
		}, nil, 1, false)
		if got := DiagnosePinnedNodePool(&corev1.Pod{Spec: corev1.PodSpec{NodeSelector: map[string]string{karpenter.NodePoolLabelKey: "paused"}}}, []DemandPoolInput{{NodePool: zeroCPU}}); got != nil {
			t.Fatalf("zero-cpu paused pool got %+v, want nil", got)
		}
		noGPUPool := mkPool("cpu-only", readyCond, map[string]any{
			"limits":   map[string]any{"cpu": "100", "nvidia.com/gpu": "0"},
			"template": map[string]any{"spec": map[string]any{"taints": []any{map[string]any{"key": "dedicated", "value": "cpu", "effect": "NoSchedule"}}}},
		}, nil, 1, false)
		cpuPod := &corev1.Pod{Spec: corev1.PodSpec{
			NodeSelector: map[string]string{karpenter.NodePoolLabelKey: "cpu-only"},
			Containers:   []corev1.Container{{Name: "c", Resources: corev1.ResourceRequirements{Requests: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("2")}}}},
		}}
		if got := DiagnosePinnedNodePool(cpuPod, []DemandPoolInput{{NodePool: noGPUPool}}); got == nil || got.Kind != PinnedNodePoolUntoleratedTaint {
			t.Fatalf("CPU pod on nvidia.com/gpu=0 pool got %+v, want UntoleratedTaint", got)
		}
	})

	t.Run("fail-closed guards: multi-pool, ambiguous affinity, matchFields, lifecycle, and NodeClass-only RBAC", func(t *testing.T) {
		mkAffPod := func(terms ...corev1.NodeSelectorTerm) *corev1.Pod {
			return &corev1.Pod{Spec: corev1.PodSpec{
				Affinity: &corev1.Affinity{NodeAffinity: &corev1.NodeAffinity{
					RequiredDuringSchedulingIgnoredDuringExecution: &corev1.NodeSelector{NodeSelectorTerms: terms},
				}},
			}}
		}
		isCtrl := true
		nowMeta := metav1.Now()
		matchFieldsPod := mkAffPod(
			corev1.NodeSelectorTerm{MatchExpressions: []corev1.NodeSelectorRequirement{{Key: karpenter.NodePoolLabelKey, Operator: corev1.NodeSelectorOpIn, Values: []string{"broken-pool"}}}},
			corev1.NodeSelectorTerm{MatchFields: []corev1.NodeSelectorRequirement{{Key: "metadata.name", Operator: corev1.NodeSelectorOpIn, Values: []string{"node-1"}}}},
		)
		if matched := MatchingReadyNodePools(matchFieldsPod, pools); len(matched) != 0 {
			t.Fatalf("MatchingReadyNodePools with matchFields = %v, want empty", matched)
		}
		cases := []struct {
			name string
			pod  *corev1.Pod
		}{
			{"multi-pool In", mkAffPod(corev1.NodeSelectorTerm{MatchExpressions: []corev1.NodeSelectorRequirement{{Key: karpenter.NodePoolLabelKey, Operator: corev1.NodeSelectorOpIn, Values: []string{"broken-pool", "gpu-batch"}}}})},
			{"unpinned OR branch", mkAffPod(
				corev1.NodeSelectorTerm{MatchExpressions: []corev1.NodeSelectorRequirement{{Key: karpenter.NodePoolLabelKey, Operator: corev1.NodeSelectorOpIn, Values: []string{"broken-pool"}}}},
				corev1.NodeSelectorTerm{MatchExpressions: []corev1.NodeSelectorRequirement{{Key: "workload-tier", Operator: corev1.NodeSelectorOpIn, Values: []string{"general"}}}},
			)},
			{"Exists alone", mkAffPod(corev1.NodeSelectorTerm{MatchExpressions: []corev1.NodeSelectorRequirement{{Key: karpenter.NodePoolLabelKey, Operator: corev1.NodeSelectorOpExists}}})},
			{"matchFields", matchFieldsPod},
			{"empty pool value", &corev1.Pod{Spec: corev1.PodSpec{NodeSelector: map[string]string{karpenter.NodePoolLabelKey: ""}}}},
			{"selector typo on Ready", &corev1.Pod{Spec: corev1.PodSpec{NodeSelector: map[string]string{karpenter.NodePoolLabelKey: "gpu-batch", "custom": "typo"}}}},
			{"undeclared zone on Ready", &corev1.Pod{Spec: corev1.PodSpec{NodeSelector: map[string]string{karpenter.NodePoolLabelKey: "gpu-batch", "topology.kubernetes.io/zone": "us-east-1c"}}}},
			{"saturated limit", &corev1.Pod{Spec: corev1.PodSpec{NodeSelector: map[string]string{karpenter.NodePoolLabelKey: "saturated-pool"}}}},
			{"deleting pool", &corev1.Pod{Spec: corev1.PodSpec{NodeSelector: map[string]string{karpenter.NodePoolLabelKey: "deleting-pool"}}}},
			{"static pool", &corev1.Pod{Spec: corev1.PodSpec{NodeSelector: map[string]string{karpenter.NodePoolLabelKey: "static-broken"}}}},
			{"stale gen", &corev1.Pod{Spec: corev1.PodSpec{NodeSelector: map[string]string{karpenter.NodePoolLabelKey: "stale-pool"}}}},
			{"absent pool", &corev1.Pod{Spec: corev1.PodSpec{NodeSelector: map[string]string{karpenter.NodePoolLabelKey: "missing"}}}},
			{"unpinned pod", &corev1.Pod{Spec: corev1.PodSpec{NodeSelector: map[string]string{"workload-tier": "gpu-batch"}}}},
			{"DaemonSet pod", &corev1.Pod{ObjectMeta: metav1.ObjectMeta{OwnerReferences: []metav1.OwnerReference{{APIVersion: "apps/v1", Kind: "DaemonSet", Name: "ds", Controller: &isCtrl}}}, Spec: corev1.PodSpec{NodeSelector: map[string]string{karpenter.NodePoolLabelKey: "broken-pool"}}}},
			{"mirror pod", &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Annotations: map[string]string{corev1.MirrorPodAnnotationKey: "h"}}, Spec: corev1.PodSpec{NodeSelector: map[string]string{karpenter.NodePoolLabelKey: "gpu-batch"}}}},
			{"bound pod", &corev1.Pod{Spec: corev1.PodSpec{NodeName: "n1", NodeSelector: map[string]string{karpenter.NodePoolLabelKey: "broken-pool"}}}},
			{"terminating pod", &corev1.Pod{ObjectMeta: metav1.ObjectMeta{DeletionTimestamp: &nowMeta}, Spec: corev1.PodSpec{NodeSelector: map[string]string{karpenter.NodePoolLabelKey: "broken-pool"}}}},
			{"nominated pod", &corev1.Pod{Spec: corev1.PodSpec{NodeSelector: map[string]string{karpenter.NodePoolLabelKey: "broken-pool"}}, Status: corev1.PodStatus{NominatedNodeName: "n1"}}},
		}
		for _, tc := range cases {
			if got := DiagnosePinnedNodePool(tc.pod, pools); got != nil {
				t.Errorf("%s: got %+v, want nil", tc.name, got)
			}
		}
		// NodeClassReady=false alone must not trigger NotReady (strictly NodePool-only RBAC).
		notReadyClass := false
		if got := DiagnosePinnedNodePool(
			&corev1.Pod{Spec: corev1.PodSpec{NodeSelector: map[string]string{karpenter.NodePoolLabelKey: "startup-only"}}},
			[]DemandPoolInput{{NodePool: startupOnlyPool, NodeClassReady: &notReadyClass, ProvisionedKnown: true}},
		); got != nil {
			t.Fatalf("NodeClassReady=false alone got %+v, want nil", got)
		}
	})
}
