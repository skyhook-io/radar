package capacity

import (
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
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
	summaries := SummarizePoolLaunchFailures(records, now, time.Hour)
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

func TestSummarizePoolLaunchFailures_ResetsAfterRecoveryAndRespectsWindow(t *testing.T) {
	now := time.Date(2026, time.December, 6, 23, 0, 0, 0, time.UTC)
	events := []timeline.TimelineEvent{
		// Pool "recovered" failed twice, then provisioned successfully.
		{
			ID: "r1", Seq: 1, Timestamp: now.Add(-20 * time.Minute),
			Source: timeline.SourceK8sEvent, Kind: "NodeClaim", APIVersion: karpenter.APIVersionV1,
			Name: "recovered-1", UID: "r1", EventType: timeline.EventTypeWarning,
			Reason: "InsufficientCapacityError", Labels: map[string]string{karpenter.NodePoolLabelKey: "recovered"},
		},
		{
			ID: "r2", Seq: 2, Timestamp: now.Add(-15 * time.Minute),
			Source: timeline.SourceK8sEvent, Kind: "NodeClaim", APIVersion: karpenter.APIVersionV1,
			Name: "recovered-2", UID: "r2", EventType: timeline.EventTypeWarning,
			Reason: "UnfulfillableCapacity", Labels: map[string]string{karpenter.NodePoolLabelKey: "recovered"},
		},
		{
			ID: "r3-add", Seq: 3, Timestamp: now.Add(-5 * time.Minute),
			Source: timeline.SourceInformer, Kind: "NodeClaim", APIVersion: karpenter.APIVersionV1,
			Name: "recovered-3", UID: "r3", EventType: timeline.EventTypeAdd,
			Labels: map[string]string{karpenter.NodePoolLabelKey: "recovered"},
		},
		{
			ID: "r3-ready", Seq: 4, Timestamp: now.Add(-4 * time.Minute),
			Source: timeline.SourceK8sEvent, Kind: "NodeClaim", APIVersion: karpenter.APIVersionV1,
			Name: "recovered-3", UID: "r3", EventType: timeline.EventTypeNormal,
			Reason: "Ready", Labels: map[string]string{karpenter.NodePoolLabelKey: "recovered"},
		},
		// Pool "stale" only failed 2h ago (outside 1h window).
		{
			ID: "s1", Seq: 5, Timestamp: now.Add(-2 * time.Hour),
			Source: timeline.SourceK8sEvent, Kind: "NodeClaim", APIVersion: karpenter.APIVersionV1,
			Name: "stale-1", UID: "s1", EventType: timeline.EventTypeWarning,
			Reason: "VcpuLimitExceeded", Labels: map[string]string{karpenter.NodePoolLabelKey: "stale"},
		},
		// Pool "single" has only 1 failure — should summarize, but Repeated() is false.
		{
			ID: "one", Seq: 6, Timestamp: now.Add(-3 * time.Minute),
			Source: timeline.SourceK8sEvent, Kind: "NodeClaim", APIVersion: karpenter.APIVersionV1,
			Name: "single-1", UID: "one", EventType: timeline.EventTypeWarning,
			Reason: "UnfulfillableCapacity", Labels: map[string]string{karpenter.NodePoolLabelKey: "single"},
		},
	}

	records := BuildActivityRecords(events)
	summaries := SummarizePoolLaunchFailures(records, now, time.Hour)
	if _, ok := summaries["recovered"]; ok {
		t.Fatalf("recovered pool should have cleared failures after Ready provision, got %#v", summaries["recovered"])
	}
	if _, ok := summaries["stale"]; ok {
		t.Fatalf("stale pool outside window should be ignored, got %#v", summaries["stale"])
	}
	single, ok := summaries["single"]
	if !ok || single.TotalFailures != 1 || single.Repeated() {
		t.Fatalf("single pool = %#v, want TotalFailures=1 Repeated=false", single)
	}
	if single.LatestReason != "UnfulfillableCapacity" {
		t.Fatalf("single LatestReason = %q, want UnfulfillableCapacity", single.LatestReason)
	}
	// Verify UnfulfillableCapacity classifies as direct launch_failure/failed.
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
	got := SummarizePoolLaunchFailures(records, now, time.Hour)["gpu-batch-ready"]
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
		got := MatchingReadyNodePools(pod, pools, []string{karpenter.NodePoolLabelKey})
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
		got := MatchingReadyNodePools(pod, pools, []string{"workload-tier"})
		if len(got) != 1 || got[0] != "gpu-batch-ready" {
			t.Fatalf("MatchingReadyNodePools = %v, want [gpu-batch-ready]", got)
		}
	})

	t.Run("counterfactual: non-existent pool matches nothing", func(t *testing.T) {
		pod := &corev1.Pod{Spec: corev1.PodSpec{
			NodeSelector: map[string]string{karpenter.NodePoolLabelKey: "does-not-exist"},
		}}
		if got := MatchingReadyNodePools(pod, pools, []string{karpenter.NodePoolLabelKey}); len(got) != 0 {
			t.Fatalf("MatchingReadyNodePools = %v, want empty", got)
		}
	})

	t.Run("counterfactual: NotReady pool does not match", func(t *testing.T) {
		pod := &corev1.Pod{Spec: corev1.PodSpec{
			NodeSelector: map[string]string{karpenter.NodePoolLabelKey: "broken-pool"},
		}}
		if got := MatchingReadyNodePools(pod, pools, []string{karpenter.NodePoolLabelKey}); len(got) != 0 {
			t.Fatalf("MatchingReadyNodePools = %v, want empty", got)
		}
	})

	t.Run("counterfactual: missing required taint toleration does not match", func(t *testing.T) {
		pod := &corev1.Pod{Spec: corev1.PodSpec{
			NodeSelector: map[string]string{karpenter.NodePoolLabelKey: "gpu-batch-ready"},
		}}
		if got := MatchingReadyNodePools(pod, pools, []string{karpenter.NodePoolLabelKey}); len(got) != 0 {
			t.Fatalf("MatchingReadyNodePools = %v, want empty", got)
		}
	})

	t.Run("counterfactual: unconfirmed bogus zone does not match unconstrained pool", func(t *testing.T) {
		pod := &corev1.Pod{Spec: corev1.PodSpec{
			NodeSelector: map[string]string{"topology.kubernetes.io/zone": "mars-east-1a"},
		}}
		if got := MatchingReadyNodePools(pod, pools, []string{"topology.kubernetes.io/zone"}); len(got) != 0 {
			t.Fatalf("MatchingReadyNodePools = %v, want empty", got)
		}
	})
}
