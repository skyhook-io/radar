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
