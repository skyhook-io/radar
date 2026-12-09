package capacity

import (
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
}

func TestDiagnosePinnedNodePools(t *testing.T) {
	ready := true
	gpuPool := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": karpenter.APIVersionV1,
		"kind":       karpenter.NodePoolKind,
		"metadata":   map[string]any{"name": "gpu-batch", "generation": int64(1)},
		"spec": map[string]any{
			"limits": map[string]any{"nvidia.com/gpu": "4", "cpu": "32"},
			"template": map[string]any{
				"metadata": map[string]any{"labels": map[string]any{"workload-tier": "gpu-batch"}},
				"spec": map[string]any{
					"nodeClassRef": map[string]any{"group": "karpenter.k8s.aws", "kind": "EC2NodeClass", "name": "default"},
					"requirements": []any{
						map[string]any{"key": "kubernetes.io/arch", "operator": "In", "values": []any{"amd64"}},
					},
					"taints": []any{
						map[string]any{"key": "nvidia.com/gpu", "value": "true", "effect": "NoSchedule"},
						map[string]any{"key": "dedicated", "effect": "NoSchedule"},
						map[string]any{"key": "soft-hint", "value": "gpu", "effect": "PreferNoSchedule"},
					},
					"startupTaints": []any{
						map[string]any{"key": "node.cilium.io/agent-not-ready", "value": "true", "effect": "NoExecute"},
					},
				},
			},
		},
		"status": map[string]any{
			"conditions": []any{map[string]any{"type": "Ready", "status": "True", "observedGeneration": int64(1)}},
			"resources":  map[string]any{"cpu": "0", "nvidia.com/gpu": "0"},
		},
	}}
	gpuPoolPeer := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": karpenter.APIVersionV1,
		"kind":       karpenter.NodePoolKind,
		"metadata":   map[string]any{"name": "gpu-spot", "generation": int64(1)},
		"spec": map[string]any{
			"template": map[string]any{
				"spec": map[string]any{
					"taints": []any{
						map[string]any{"key": "nvidia.com/gpu", "value": "true", "effect": "NoSchedule"},
						map[string]any{"key": "dedicated", "effect": "NoSchedule"},
					},
				},
			},
		},
		"status": map[string]any{
			"conditions": []any{map[string]any{"type": "Ready", "status": "True", "observedGeneration": int64(1)}},
		},
	}}
	diffTaintPool := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": karpenter.APIVersionV1,
		"kind":       karpenter.NodePoolKind,
		"metadata":   map[string]any{"name": "gpu-h100", "generation": int64(1)},
		"spec": map[string]any{
			"template": map[string]any{
				"spec": map[string]any{
					"taints": []any{
						map[string]any{"key": "nvidia.com/gpu", "value": "h100", "effect": "NoSchedule"},
					},
				},
			},
		},
		"status": map[string]any{
			"conditions": []any{map[string]any{"type": "Ready", "status": "True", "observedGeneration": int64(1)}},
		},
	}}
	startupOnlyPool := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": karpenter.APIVersionV1,
		"kind":       karpenter.NodePoolKind,
		"metadata":   map[string]any{"name": "startup-taint-only", "generation": int64(1)},
		"spec": map[string]any{
			"template": map[string]any{
				"spec": map[string]any{
					"startupTaints": []any{
						map[string]any{"key": "node.cilium.io/agent-not-ready", "value": "true", "effect": "NoExecute"},
					},
				},
			},
		},
		"status": map[string]any{
			"conditions": []any{map[string]any{"type": "Ready", "status": "True", "observedGeneration": int64(1)}},
		},
	}}
	notReadyPool := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": karpenter.APIVersionV1,
		"kind":       karpenter.NodePoolKind,
		"metadata":   map[string]any{"name": "broken-pool", "generation": int64(1)},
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
			"conditions": []any{map[string]any{
				"type": "Ready", "status": "False", "observedGeneration": int64(1),
				"reason": "NodeClassNotReady", "message": `EC2NodeClass "broken" is not ready`,
			}},
		},
	}}
	notReadyPool2 := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": karpenter.APIVersionV1,
		"kind":       karpenter.NodePoolKind,
		"metadata":   map[string]any{"name": "broken-pool-2", "generation": int64(1)},
		"status": map[string]any{
			"conditions": []any{map[string]any{
				"type": "Ready", "status": "False", "observedGeneration": int64(1),
				"reason": "InvalidRequirements", "message": "requirements invalid",
			}},
		},
	}}
	staleGenPool := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": karpenter.APIVersionV1,
		"kind":       karpenter.NodePoolKind,
		"metadata":   map[string]any{"name": "stale-pool", "generation": int64(2)},
		"status": map[string]any{
			"conditions": []any{map[string]any{
				"type": "Ready", "status": "False", "observedGeneration": int64(1),
				"reason": "NodeClassNotReady",
			}},
		},
	}}
	deletingPool := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": karpenter.APIVersionV1,
		"kind":       karpenter.NodePoolKind,
		"metadata":   map[string]any{"name": "deleting-pool", "generation": int64(1), "deletionTimestamp": "2026-07-13T12:00:00Z"},
		"spec": map[string]any{
			"template": map[string]any{
				"spec": map[string]any{
					"taints": []any{map[string]any{"key": "nvidia.com/gpu", "value": "true", "effect": "NoSchedule"}},
				},
			},
		},
		"status": map[string]any{
			"conditions": []any{map[string]any{"type": "Ready", "status": "True", "observedGeneration": int64(1)}},
		},
	}}
	saturatedLimitPool := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": karpenter.APIVersionV1,
		"kind":       karpenter.NodePoolKind,
		"metadata":   map[string]any{"name": "saturated-pool", "generation": int64(1)},
		"spec": map[string]any{
			"limits": map[string]any{"cpu": "16"},
			"template": map[string]any{
				"spec": map[string]any{
					"taints": []any{map[string]any{"key": "nvidia.com/gpu", "value": "true", "effect": "NoSchedule"}},
				},
			},
		},
		"status": map[string]any{
			"conditions": []any{map[string]any{"type": "Ready", "status": "True", "observedGeneration": int64(1)}},
			"resources":  map[string]any{"cpu": "16"},
		},
	}}
	scaleZeroLimitedPool := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": karpenter.APIVersionV1,
		"kind":       karpenter.NodePoolKind,
		"metadata":   map[string]any{"name": "scale-zero-limited", "generation": int64(1)},
		"spec": map[string]any{
			"limits": map[string]any{"nvidia.com/gpu": "8"},
			"template": map[string]any{
				"spec": map[string]any{
					"taints": []any{map[string]any{"key": "nvidia.com/gpu", "value": "true", "effect": "NoSchedule"}},
				},
			},
		},
		"status": map[string]any{
			"conditions": []any{map[string]any{"type": "Ready", "status": "True", "observedGeneration": int64(1)}},
		},
	}}

	pools := []DemandPoolInput{
		{NodePool: gpuPool, NodeClassReady: &ready, ProvisionedKnown: true},
		{NodePool: gpuPoolPeer, NodeClassReady: &ready, ProvisionedKnown: false},
		{NodePool: diffTaintPool, NodeClassReady: &ready, ProvisionedKnown: false},
		{NodePool: startupOnlyPool, NodeClassReady: &ready, ProvisionedKnown: false},
		{NodePool: notReadyPool, NodeClassReady: &ready, ProvisionedKnown: false},
		{NodePool: notReadyPool2, NodeClassReady: &ready, ProvisionedKnown: false},
		{NodePool: staleGenPool, NodeClassReady: &ready, ProvisionedKnown: false},
		{NodePool: deletingPool, NodeClassReady: &ready, ProvisionedKnown: false},
		{NodePool: saturatedLimitPool, NodeClassReady: &ready, ProvisionedKnown: true},
		{NodePool: scaleZeroLimitedPool, NodeClassReady: &ready, ProvisionedKnown: false},
	}

	t.Run("pinned NotReady pool leads with NotReady and records secondary untolerated taint", func(t *testing.T) {
		pod := &corev1.Pod{Spec: corev1.PodSpec{
			NodeSelector: map[string]string{karpenter.NodePoolLabelKey: "broken-pool"},
		}}
		got := DiagnosePinnedNodePools(pod, pools)
		if got == nil || got.Kind != PinnedNodePoolNotReady || len(got.Pools) != 1 {
			t.Fatalf("DiagnosePinnedNodePools = %+v, want single NotReady pool", got)
		}
		p := got.Pools[0]
		if p.PoolName != "broken-pool" || p.ReadyReason != "NodeClassNotReady" {
			t.Errorf("pool = %+v, want broken-pool / NodeClassNotReady", p)
		}
		if len(p.UntoleratedTaints) != 1 || p.UntoleratedTaints[0].Key != "nvidia.com/gpu" {
			t.Errorf("UntoleratedTaints = %+v, want nvidia.com/gpu secondary taint", p.UntoleratedTaints)
		}
	})

	t.Run("pinned Ready pool missing permanent taints ignores startupTaints and PreferNoSchedule", func(t *testing.T) {
		pod := &corev1.Pod{Spec: corev1.PodSpec{
			NodeSelector: map[string]string{karpenter.NodePoolLabelKey: "gpu-batch"},
		}}
		got := DiagnosePinnedNodePools(pod, pools)
		if got == nil || got.Kind != PinnedNodePoolUntoleratedTaint || len(got.Pools) != 1 {
			t.Fatalf("DiagnosePinnedNodePools = %+v, want single UntoleratedTaint pool", got)
		}
		gotTaints := got.Pools[0].UntoleratedTaints
		if len(gotTaints) != 2 || gotTaints[0].Key != "dedicated" || gotTaints[0].Value != "" || gotTaints[1].Key != "nvidia.com/gpu" {
			t.Fatalf("UntoleratedTaints = %+v, want [dedicated:NoSchedule, nvidia.com/gpu=true:NoSchedule]", gotTaints)
		}

		// Startup taint only must NOT trigger untolerated-taint diagnosis.
		startupPod := &corev1.Pod{Spec: corev1.PodSpec{
			NodeSelector: map[string]string{karpenter.NodePoolLabelKey: "startup-taint-only"},
		}}
		if got := DiagnosePinnedNodePools(startupPod, pools); got != nil {
			t.Fatalf("startup-taint-only got %+v, want nil", got)
		}
	})

	t.Run("scale-to-zero pool with spec.limits and omitted status.resources still diagnoses untolerated taint, but refuses absolute limit conflicts", func(t *testing.T) {
		pod := &corev1.Pod{Spec: corev1.PodSpec{
			NodeSelector: map[string]string{karpenter.NodePoolLabelKey: "scale-zero-limited"},
		}}
		got := DiagnosePinnedNodePools(pod, pools)
		if got == nil || got.Kind != PinnedNodePoolUntoleratedTaint || got.Pools[0].PoolName != "scale-zero-limited" {
			t.Fatalf("got %+v, want UntoleratedTaint for scale-zero-limited", got)
		}

		// Pod requesting more GPUs than the pool's absolute spec.limits (9 > 8) must fail closed even when status.resources is omitted.
		overLimitPod := &corev1.Pod{Spec: corev1.PodSpec{
			NodeSelector: map[string]string{karpenter.NodePoolLabelKey: "scale-zero-limited"},
			Containers: []corev1.Container{{
				Name: "gpu",
				Resources: corev1.ResourceRequirements{
					Requests: corev1.ResourceList{corev1.ResourceName("nvidia.com/gpu"): resource.MustParse("9")},
				},
			}},
		}}
		if got := DiagnosePinnedNodePools(overLimitPod, pools); got != nil {
			t.Fatalf("over-limit scale-to-zero pod got %+v, want nil", got)
		}

		// Paused pool capped at zero (spec.limits.cpu=0) with omitted status.resources must fail closed.
		zeroLimitPool := &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": karpenter.APIVersionV1,
			"kind":       karpenter.NodePoolKind,
			"metadata":   map[string]any{"name": "paused-zero-limit", "generation": int64(1)},
			"spec": map[string]any{
				"limits": map[string]any{"cpu": "0"},
				"template": map[string]any{
					"spec": map[string]any{
						"taints": []any{map[string]any{"key": "nvidia.com/gpu", "value": "true", "effect": "NoSchedule"}},
					},
				},
			},
			"status": map[string]any{
				"conditions": []any{map[string]any{"type": "Ready", "status": "True", "observedGeneration": int64(1)}},
			},
		}}
		pausedPod := &corev1.Pod{Spec: corev1.PodSpec{
			NodeSelector: map[string]string{karpenter.NodePoolLabelKey: "paused-zero-limit"},
		}}
		if got := DiagnosePinnedNodePools(pausedPod, []DemandPoolInput{{NodePool: zeroLimitPool, ProvisionedKnown: false}}); got != nil {
			t.Fatalf("zero-limit paused pool got %+v, want nil", got)
		}

		// Non-universal zero limit (limits.nvidia.com/gpu=0 on a CPU pool): CPU-only
		// pod still diagnoses untolerated taint, while a GPU pod fails closed.
		noGPULimitPool := &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": karpenter.APIVersionV1,
			"kind":       karpenter.NodePoolKind,
			"metadata":   map[string]any{"name": "cpu-no-gpu", "generation": int64(1)},
			"spec": map[string]any{
				"limits": map[string]any{"cpu": "100", "nvidia.com/gpu": "0"},
				"template": map[string]any{
					"spec": map[string]any{
						"taints": []any{map[string]any{"key": "dedicated", "value": "cpu", "effect": "NoSchedule"}},
					},
				},
			},
			"status": map[string]any{
				"conditions": []any{map[string]any{"type": "Ready", "status": "True", "observedGeneration": int64(1)}},
			},
		}}
		cpuOnlyPod := &corev1.Pod{Spec: corev1.PodSpec{
			NodeSelector: map[string]string{karpenter.NodePoolLabelKey: "cpu-no-gpu"},
			Containers: []corev1.Container{{
				Name: "cpu",
				Resources: corev1.ResourceRequirements{
					Requests: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("2")},
				},
			}},
		}}
		if got := DiagnosePinnedNodePools(cpuOnlyPod, []DemandPoolInput{{NodePool: noGPULimitPool, ProvisionedKnown: false}}); got == nil || got.Kind != PinnedNodePoolUntoleratedTaint {
			t.Fatalf("CPU-only pod on limits.nvidia.com/gpu=0 pool got %+v, want UntoleratedTaint", got)
		}
		gpuReqPod := &corev1.Pod{Spec: corev1.PodSpec{
			NodeSelector: map[string]string{karpenter.NodePoolLabelKey: "cpu-no-gpu"},
			Containers: []corev1.Container{{
				Name: "gpu",
				Resources: corev1.ResourceRequirements{
					Requests: corev1.ResourceList{corev1.ResourceName("nvidia.com/gpu"): resource.MustParse("1")},
				},
			}},
		}}
		if got := DiagnosePinnedNodePools(gpuReqPod, []DemandPoolInput{{NodePool: noGPULimitPool, ProvisionedKnown: false}}); got != nil {
			t.Fatalf("GPU pod on limits.nvidia.com/gpu=0 pool got %+v, want nil", got)
		}
	})

	t.Run("real Karpenter v1 UnhealthyDependents extracts current-gen failing dependent condition and NodeClassRef", func(t *testing.T) {
		unhealthyNodeClassPool := &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": karpenter.APIVersionV1,
			"kind":       karpenter.NodePoolKind,
			"metadata":   map[string]any{"name": "v1-missing-nc", "generation": int64(2)},
			"spec": map[string]any{
				"template": map[string]any{
					"spec": map[string]any{
						"nodeClassRef": map[string]any{"group": "karpenter.k8s.aws", "kind": "EC2NodeClass", "name": "gpu-nc"},
					},
				},
			},
			"status": map[string]any{
				"conditions": []any{
					map[string]any{"type": "ValidationSucceeded", "status": "False", "observedGeneration": int64(1), "reason": "StaleError", "message": "old gen error"},
					map[string]any{"type": "NodeClassReady", "status": "False", "observedGeneration": int64(2), "reason": "NodeClassNotFound", "message": "NodeClass not found on cluster"},
					map[string]any{"type": "Ready", "status": "False", "observedGeneration": int64(2), "reason": "UnhealthyDependents", "message": "NodeClassReady=False"},
				},
			},
		}}
		pod := &corev1.Pod{Spec: corev1.PodSpec{NodeSelector: map[string]string{karpenter.NodePoolLabelKey: "v1-missing-nc"}}}
		got := DiagnosePinnedNodePools(pod, []DemandPoolInput{{NodePool: unhealthyNodeClassPool}})
		if got == nil || got.Kind != PinnedNodePoolNotReady || len(got.Pools) != 1 {
			t.Fatalf("got %+v, want NotReady", got)
		}
		p := got.Pools[0]
		if p.ReadyConditionType != "NodeClassReady" || p.ReadyReason != "NodeClassNotFound" || p.ReadyMessage != "NodeClass not found on cluster" {
			t.Errorf("condition detail = (%q, %q, %q), want (NodeClassReady, NodeClassNotFound, NodeClass not found on cluster)", p.ReadyConditionType, p.ReadyReason, p.ReadyMessage)
		}
		if p.NodeClassRef == nil || p.NodeClassRef.Kind != "EC2NodeClass" || p.NodeClassRef.Name != "gpu-nc" {
			t.Errorf("NodeClassRef = %+v, want EC2NodeClass/gpu-nc", p.NodeClassRef)
		}

		// ValidationSucceeded=False surfaces the spec validation error instead of NodeClass.
		invalidSpecPool := &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": karpenter.APIVersionV1,
			"kind":       karpenter.NodePoolKind,
			"metadata":   map[string]any{"name": "v1-invalid", "generation": int64(1)},
			"status": map[string]any{
				"conditions": []any{
					map[string]any{"type": "ValidationSucceeded", "status": "False", "observedGeneration": int64(1), "reason": "ValidationFailed", "message": "spec.template.spec.requirements invalid"},
					map[string]any{"type": "Ready", "status": "False", "observedGeneration": int64(1), "reason": "UnhealthyDependents", "message": "ValidationSucceeded=False"},
				},
			},
		}}
		invalidPod := &corev1.Pod{Spec: corev1.PodSpec{NodeSelector: map[string]string{karpenter.NodePoolLabelKey: "v1-invalid"}}}
		gotInvalid := DiagnosePinnedNodePools(invalidPod, []DemandPoolInput{{NodePool: invalidSpecPool}})
		if gotInvalid == nil || gotInvalid.Pools[0].ReadyConditionType != "ValidationSucceeded" || gotInvalid.Pools[0].ReadyReason != "ValidationFailed" {
			t.Fatalf("invalidSpecPool got %+v, want ValidationSucceeded/ValidationFailed", gotInvalid)
		}
	})

	t.Run("implicit NodeClass label from nodeClassRef participates in selector evaluation", func(t *testing.T) {
		greenNotReady := &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": karpenter.APIVersionV1,
			"kind":       karpenter.NodePoolKind,
			"metadata":   map[string]any{"name": "gpu-green-nr", "generation": int64(1)},
			"spec": map[string]any{
				"template": map[string]any{
					"spec": map[string]any{
						"nodeClassRef": map[string]any{"group": "karpenter.k8s.aws", "kind": "EC2NodeClass", "name": "green"},
					},
				},
			},
			"status": map[string]any{
				"conditions": []any{map[string]any{"type": "Ready", "status": "False", "observedGeneration": int64(1), "reason": "NodeClassNotReady"}},
			},
		}}
		greenTainted := &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": karpenter.APIVersionV1,
			"kind":       karpenter.NodePoolKind,
			"metadata":   map[string]any{"name": "gpu-green-tainted", "generation": int64(1)},
			"spec": map[string]any{
				"template": map[string]any{
					"spec": map[string]any{
						"nodeClassRef": map[string]any{"group": "karpenter.k8s.aws", "kind": "EC2NodeClass", "name": "green"},
						"taints":       []any{map[string]any{"key": "nvidia.com/gpu", "value": "true", "effect": "NoSchedule"}},
					},
				},
			},
			"status": map[string]any{
				"conditions": []any{map[string]any{"type": "Ready", "status": "True", "observedGeneration": int64(1)}},
			},
		}}
		inputs := []DemandPoolInput{{NodePool: greenNotReady}, {NodePool: greenTainted}}

		// Mismatching NodeClass label (blue != green) must fail closed even on a NotReady pool.
		wrongClassPod := &corev1.Pod{Spec: corev1.PodSpec{
			NodeSelector: map[string]string{
				karpenter.NodePoolLabelKey:       "gpu-green-nr",
				"karpenter.k8s.aws/ec2nodeclass": "blue",
			},
		}}
		if got := DiagnosePinnedNodePools(wrongClassPod, inputs); got != nil {
			t.Fatalf("mismatching implicit ec2nodeclass label got %+v, want nil", got)
		}

		// Multi-pool OR affinity where pool-a's branch contradicts its own NodeClass
		// ((gpu-green-nr AND ec2nodeclass=blue) OR broken-pool) must NOT let broken-pool's
		// branch clear the NodeClass contradiction for gpu-green-nr.
		multiBranchMismatch := &corev1.Pod{Spec: corev1.PodSpec{
			Affinity: &corev1.Affinity{NodeAffinity: &corev1.NodeAffinity{
				RequiredDuringSchedulingIgnoredDuringExecution: &corev1.NodeSelector{
					NodeSelectorTerms: []corev1.NodeSelectorTerm{
						{MatchExpressions: []corev1.NodeSelectorRequirement{
							{Key: karpenter.NodePoolLabelKey, Operator: corev1.NodeSelectorOpIn, Values: []string{"gpu-green-nr"}},
							{Key: "karpenter.k8s.aws/ec2nodeclass", Operator: corev1.NodeSelectorOpIn, Values: []string{"blue"}},
						}},
						{MatchExpressions: []corev1.NodeSelectorRequirement{
							{Key: karpenter.NodePoolLabelKey, Operator: corev1.NodeSelectorOpIn, Values: []string{"broken-pool"}},
						}},
					},
				},
			}},
		}}
		if got := DiagnosePinnedNodePools(multiBranchMismatch, append(inputs, DemandPoolInput{NodePool: notReadyPool})); got != nil {
			t.Fatalf("multi-pool OR branch with NodeClass contradiction on gpu-green-nr got %+v, want nil", got)
		}

		// Matching undeclared NodeClass label stays unknown on Ready pools (Karpenter v1.0 does not stamp it).
		rightClassPod := &corev1.Pod{Spec: corev1.PodSpec{
			NodeSelector: map[string]string{
				karpenter.NodePoolLabelKey:       "gpu-green-tainted",
				"karpenter.k8s.aws/ec2nodeclass": "green",
			},
		}}
		if got := DiagnosePinnedNodePools(rightClassPod, inputs); got != nil {
			t.Fatalf("undeclared matching ec2nodeclass label on Ready pool got %+v, want nil (v1.0-safe unknown)", got)
		}
	})

	t.Run("matchFields in any required nodeAffinity term fails closed even when that term has a label contradiction", func(t *testing.T) {
		pod := &corev1.Pod{Spec: corev1.PodSpec{
			NodeSelector: map[string]string{"tier": "gpu"},
			Affinity: &corev1.Affinity{NodeAffinity: &corev1.NodeAffinity{
				RequiredDuringSchedulingIgnoredDuringExecution: &corev1.NodeSelector{
					NodeSelectorTerms: []corev1.NodeSelectorTerm{
						{MatchExpressions: []corev1.NodeSelectorRequirement{
							{Key: karpenter.NodePoolLabelKey, Operator: corev1.NodeSelectorOpIn, Values: []string{"broken-pool"}},
						}},
						{
							MatchExpressions: []corev1.NodeSelectorRequirement{
								{Key: "tier", Operator: corev1.NodeSelectorOpIn, Values: []string{"cpu"}},
							},
							MatchFields: []corev1.NodeSelectorRequirement{
								{Key: "metadata.name", Operator: corev1.NodeSelectorOpIn, Values: []string{"node-1"}},
							},
						},
					},
				},
			}},
		}}
		if got := DiagnosePinnedNodePools(pod, pools); got != nil {
			t.Fatalf("DiagnosePinnedNodePools with contradictory matchFields branch got %+v, want nil", got)
		}
		if matched := MatchingReadyNodePools(pod, pools); len(matched) != 0 {
			t.Fatalf("MatchingReadyNodePools with contradictory matchFields branch got %v, want empty", matched)
		}
	})

	t.Run("selector typo, undeclared offering label, saturated limit, deleting, or stale generation refuse taint override", func(t *testing.T) {
		cases := []struct {
			name string
			pod  *corev1.Pod
		}{
			{
				name: "extra undeclared custom label typo on Ready pool",
				pod: &corev1.Pod{Spec: corev1.PodSpec{
					NodeSelector: map[string]string{karpenter.NodePoolLabelKey: "gpu-batch", "custom": "typo"},
				}},
			},
			{
				name: "extra undeclared custom label typo on NotReady pool",
				pod: &corev1.Pod{Spec: corev1.PodSpec{
					NodeSelector: map[string]string{karpenter.NodePoolLabelKey: "broken-pool", "custom": "typo"},
				}},
			},
			{
				name: "undeclared provider-offering zone on Ready pool",
				pod: &corev1.Pod{Spec: corev1.PodSpec{
					NodeSelector: map[string]string{karpenter.NodePoolLabelKey: "gpu-batch", "topology.kubernetes.io/zone": "us-east-1c"},
				}},
			},
			{
				name: "saturated limit pool (capacityShape unknown)",
				pod: &corev1.Pod{Spec: corev1.PodSpec{
					NodeSelector: map[string]string{karpenter.NodePoolLabelKey: "saturated-pool"},
				}},
			},
			{
				name: "deleting pool",
				pod: &corev1.Pod{Spec: corev1.PodSpec{
					NodeSelector: map[string]string{karpenter.NodePoolLabelKey: "deleting-pool"},
				}},
			},
			{
				name: "stale ObservedGeneration (ReadinessUnknown)",
				pod: &corev1.Pod{Spec: corev1.PodSpec{
					NodeSelector: map[string]string{karpenter.NodePoolLabelKey: "stale-pool"},
				}},
			},
			{
				name: "absent pinned pool",
				pod: &corev1.Pod{Spec: corev1.PodSpec{
					NodeSelector: map[string]string{karpenter.NodePoolLabelKey: "does-not-exist"},
				}},
			},
			{
				name: "unpinned pod targeting template label only",
				pod: &corev1.Pod{Spec: corev1.PodSpec{
					NodeSelector: map[string]string{"workload-tier": "gpu-batch"},
				}},
			},
		}
		for _, tc := range cases {
			if got := DiagnosePinnedNodePools(tc.pod, pools); got != nil {
				t.Errorf("%s: got %+v, want nil", tc.name, got)
			}
		}

		// Undeclared zone does NOT block NotReady diagnosis (pool cannot provision anything).
		zoneOnBroken := &corev1.Pod{Spec: corev1.PodSpec{
			NodeSelector: map[string]string{karpenter.NodePoolLabelKey: "broken-pool", "topology.kubernetes.io/zone": "us-east-1c"},
		}}
		if got := DiagnosePinnedNodePools(zoneOnBroken, pools); got == nil || got.Kind != PinnedNodePoolNotReady {
			t.Errorf("zone on NotReady pool: got %+v, want PinnedNodePoolNotReady", got)
		}
	})

	t.Run("multi-pool affinity, global selector intersection, impossible branches, and empty values", func(t *testing.T) {
		mkAffinityPod := func(selector map[string]string, terms ...corev1.NodeSelectorTerm) *corev1.Pod {
			return &corev1.Pod{Spec: corev1.PodSpec{
				NodeSelector: selector,
				Affinity: &corev1.Affinity{NodeAffinity: &corev1.NodeAffinity{
					RequiredDuringSchedulingIgnoredDuringExecution: &corev1.NodeSelector{
						NodeSelectorTerms: terms,
					},
				}},
			}}
		}

		// Both pinned pools NotReady -> PinnedNodePoolNotReady.
		bothBroken := mkAffinityPod(nil, corev1.NodeSelectorTerm{
			MatchExpressions: []corev1.NodeSelectorRequirement{{
				Key: karpenter.NodePoolLabelKey, Operator: corev1.NodeSelectorOpIn, Values: []string{"broken-pool", "broken-pool-2"},
			}},
		})
		if got := DiagnosePinnedNodePools(bothBroken, pools); got == nil || got.Kind != PinnedNodePoolNotReady || len(got.Pools) != 2 {
			t.Fatalf("both NotReady got %+v, want 2 NotReady pools", got)
		}

		// Both pinned pools Ready with identical untolerated taints -> PinnedNodePoolUntoleratedTaint.
		bothSameTaints := mkAffinityPod(nil, corev1.NodeSelectorTerm{
			MatchExpressions: []corev1.NodeSelectorRequirement{{
				Key: karpenter.NodePoolLabelKey, Operator: corev1.NodeSelectorOpIn, Values: []string{"gpu-batch", "gpu-spot"},
			}},
		})
		if got := DiagnosePinnedNodePools(bothSameTaints, pools); got == nil || got.Kind != PinnedNodePoolUntoleratedTaint || len(got.Pools) != 2 {
			t.Fatalf("shared taints got %+v, want 2 UntoleratedTaint pools", got)
		}

		// Differing untolerated taints across pinned pools -> nil.
		diffTaints := mkAffinityPod(nil, corev1.NodeSelectorTerm{
			MatchExpressions: []corev1.NodeSelectorRequirement{{
				Key: karpenter.NodePoolLabelKey, Operator: corev1.NodeSelectorOpIn, Values: []string{"gpu-batch", "gpu-h100"},
			}},
		})
		if got := DiagnosePinnedNodePools(diffTaints, pools); got != nil {
			t.Errorf("differing taints got %+v, want nil", got)
		}

		// Mixed NotReady + untolerated taint -> nil.
		mixed := mkAffinityPod(nil, corev1.NodeSelectorTerm{
			MatchExpressions: []corev1.NodeSelectorRequirement{{
				Key: karpenter.NodePoolLabelKey, Operator: corev1.NodeSelectorOpIn, Values: []string{"broken-pool", "gpu-batch"},
			}},
		})
		if got := DiagnosePinnedNodePools(mixed, pools); got != nil {
			t.Errorf("mixed NotReady + taint got %+v, want nil", got)
		}

		// Global nodeSelector + one viable arch branch + one impossible pool branch -> still pins gpu-batch!
		globalWithImpossibleBranch := mkAffinityPod(
			map[string]string{karpenter.NodePoolLabelKey: "gpu-batch"},
			corev1.NodeSelectorTerm{MatchExpressions: []corev1.NodeSelectorRequirement{{
				Key: "kubernetes.io/arch", Operator: corev1.NodeSelectorOpIn, Values: []string{"amd64"},
			}}},
			corev1.NodeSelectorTerm{MatchExpressions: []corev1.NodeSelectorRequirement{{
				Key: karpenter.NodePoolLabelKey, Operator: corev1.NodeSelectorOpIn, Values: []string{"does-not-exist"},
			}}},
		)
		if got := DiagnosePinnedNodePools(globalWithImpossibleBranch, pools); got == nil || got.Kind != PinnedNodePoolUntoleratedTaint || len(got.Pools) != 1 || got.Pools[0].PoolName != "gpu-batch" {
			t.Fatalf("global + impossible branch got %+v, want gpu-batch UntoleratedTaint", got)
		}

		// Global nodeSelector + Exists affinity -> still pins broken-pool.
		globalWithExists := mkAffinityPod(
			map[string]string{karpenter.NodePoolLabelKey: "broken-pool"},
			corev1.NodeSelectorTerm{MatchExpressions: []corev1.NodeSelectorRequirement{{
				Key: karpenter.NodePoolLabelKey, Operator: corev1.NodeSelectorOpExists,
			}}},
		)
		if got := DiagnosePinnedNodePools(globalWithExists, pools); got == nil || got.Kind != PinnedNodePoolNotReady {
			t.Fatalf("global + Exists got %+v, want broken-pool NotReady", got)
		}

		// In ["", "broken-pool"] admits empty label value -> nil.
		emptyIn := mkAffinityPod(nil, corev1.NodeSelectorTerm{
			MatchExpressions: []corev1.NodeSelectorRequirement{{
				Key: karpenter.NodePoolLabelKey, Operator: corev1.NodeSelectorOpIn, Values: []string{"", "broken-pool"},
			}},
		})
		if got := DiagnosePinnedNodePools(emptyIn, pools); got != nil {
			t.Errorf("empty value in In got %+v, want nil", got)
		}

		// Unpinned second OR branch -> nil.
		unpinnedOr := mkAffinityPod(nil,
			corev1.NodeSelectorTerm{MatchExpressions: []corev1.NodeSelectorRequirement{{
				Key: karpenter.NodePoolLabelKey, Operator: corev1.NodeSelectorOpIn, Values: []string{"broken-pool"},
			}}},
			corev1.NodeSelectorTerm{MatchExpressions: []corev1.NodeSelectorRequirement{{
				Key: "workload-tier", Operator: corev1.NodeSelectorOpIn, Values: []string{"general"},
			}}},
		)
		if got := DiagnosePinnedNodePools(unpinnedOr, pools); got != nil {
			t.Errorf("unpinned OR branch got %+v, want nil", got)
		}
	})

	t.Run("NodeClassReady=false alone does not trigger NotReady (strictly NodePool-only RBAC)", func(t *testing.T) {
		notReadyClass := false
		poolWithNotReadyClass := []DemandPoolInput{{
			NodePool:         startupOnlyPool,
			NodeClassReady:   &notReadyClass,
			ProvisionedKnown: true,
		}}
		pod := &corev1.Pod{Spec: corev1.PodSpec{
			NodeSelector: map[string]string{karpenter.NodePoolLabelKey: "startup-taint-only"},
		}}
		if got := DiagnosePinnedNodePools(pod, poolWithNotReadyClass); got != nil {
			t.Fatalf("got %+v, want nil (must derive strictly from NodePool status)", got)
		}
	})

	t.Run("DaemonSet and mirror pods are excluded", func(t *testing.T) {
		isCtrl := true
		dsPod := &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{
				OwnerReferences: []metav1.OwnerReference{{APIVersion: "apps/v1", Kind: "DaemonSet", Name: "agent", Controller: &isCtrl}},
			},
			Spec: corev1.PodSpec{NodeSelector: map[string]string{karpenter.NodePoolLabelKey: "broken-pool"}},
		}
		if got := DiagnosePinnedNodePools(dsPod, pools); got != nil {
			t.Errorf("DaemonSet pod got %+v, want nil", got)
		}
		mirrorPod := &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Annotations: map[string]string{corev1.MirrorPodAnnotationKey: "hash"}},
			Spec:       corev1.PodSpec{NodeSelector: map[string]string{karpenter.NodePoolLabelKey: "gpu-batch"}},
		}
		if got := DiagnosePinnedNodePools(mirrorPod, pools); got != nil {
			t.Errorf("mirror pod got %+v, want nil", got)
		}
		nowMeta := metav1.Now()
		for _, tc := range []struct {
			name string
			pod  *corev1.Pod
		}{
			{
				name: "nominated pod",
				pod: &corev1.Pod{
					Spec:   corev1.PodSpec{NodeSelector: map[string]string{karpenter.NodePoolLabelKey: "broken-pool"}},
					Status: corev1.PodStatus{NominatedNodeName: "node-1"},
				},
			},
			{
				name: "terminating pod",
				pod: &corev1.Pod{
					ObjectMeta: metav1.ObjectMeta{DeletionTimestamp: &nowMeta},
					Spec:       corev1.PodSpec{NodeSelector: map[string]string{karpenter.NodePoolLabelKey: "broken-pool"}},
				},
			},
			{
				name: "bound pod",
				pod: &corev1.Pod{
					Spec: corev1.PodSpec{NodeName: "node-1", NodeSelector: map[string]string{karpenter.NodePoolLabelKey: "broken-pool"}},
				},
			},
		} {
			if got := DiagnosePinnedNodePools(tc.pod, pools); got != nil {
				t.Errorf("%s got %+v, want nil", tc.name, got)
			}
		}
	})

	t.Run("static NotReady pool is excluded and cross-key impossible OR branch does not veto viable pin", func(t *testing.T) {
		staticNotReady := &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": karpenter.APIVersionV1,
			"kind":       karpenter.NodePoolKind,
			"metadata":   map[string]any{"name": "static-broken", "generation": int64(1)},
			"spec":       map[string]any{"replicas": int64(0)},
			"status": map[string]any{
				"conditions": []any{map[string]any{"type": "Ready", "status": "False", "observedGeneration": int64(1)}},
			},
		}}
		staticPod := &corev1.Pod{Spec: corev1.PodSpec{
			NodeSelector: map[string]string{karpenter.NodePoolLabelKey: "static-broken"},
		}}
		if got := DiagnosePinnedNodePools(staticPod, []DemandPoolInput{{NodePool: staticNotReady}}); got != nil {
			t.Errorf("static NotReady pool got %+v, want nil", got)
		}

		// Global nodeSelector workload-tier=gpu-batch makes Term 1 (workload-tier In [cpu]) impossible,
		// so only Term 2 (karpenter.sh/nodepool In [gpu-batch]) is viable!
		crossKeyPod := &corev1.Pod{Spec: corev1.PodSpec{
			NodeSelector: map[string]string{"workload-tier": "gpu-batch"},
			Affinity: &corev1.Affinity{NodeAffinity: &corev1.NodeAffinity{
				RequiredDuringSchedulingIgnoredDuringExecution: &corev1.NodeSelector{
					NodeSelectorTerms: []corev1.NodeSelectorTerm{
						{MatchExpressions: []corev1.NodeSelectorRequirement{{
							Key: "workload-tier", Operator: corev1.NodeSelectorOpIn, Values: []string{"cpu"},
						}}},
						{MatchExpressions: []corev1.NodeSelectorRequirement{{
							Key: karpenter.NodePoolLabelKey, Operator: corev1.NodeSelectorOpIn, Values: []string{"gpu-batch"},
						}}},
					},
				},
			}},
		}}
		if got := DiagnosePinnedNodePools(crossKeyPod, pools); got == nil || got.Kind != PinnedNodePoolUntoleratedTaint || len(got.Pools) != 1 || got.Pools[0].PoolName != "gpu-batch" {
			t.Fatalf("cross-key impossible OR branch got %+v, want gpu-batch UntoleratedTaint", got)
		}
	})
}
