package k8s

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"

	capacitymodel "github.com/skyhook-io/radar/internal/capacity"
	"github.com/skyhook-io/radar/internal/timeline"
	"github.com/skyhook-io/radar/pkg/karpenter"
)

func seedKarpenterNodePoolsForTest(t *testing.T, objects ...runtime.Object) {
	t.Helper()
	ResetTestDynamicState()
	t.Cleanup(ResetTestDynamicState)

	poolGVR := schema.GroupVersionResource{Group: karpenter.Group, Version: "v1", Resource: "nodepools"}
	classGVR := schema.GroupVersionResource{Group: "karpenter.k8s.aws", Version: "v1", Resource: "ec2nodeclasses"}
	dynamicClient := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(
		runtime.NewScheme(),
		map[schema.GroupVersionResource]string{
			poolGVR:  "NodePoolList",
			classGVR: "EC2NodeClassList",
		},
		objects...,
	)
	resources := []APIResource{
		{Group: karpenter.Group, Version: "v1", Kind: karpenter.NodePoolKind, Name: "nodepools", Namespaced: false, IsCRD: true, Verbs: []string{"get", "list", "watch"}},
		{Group: "karpenter.k8s.aws", Version: "v1", Kind: "EC2NodeClass", Name: "ec2nodeclasses", Namespaced: false, IsCRD: true, Verbs: []string{"get", "list", "watch"}},
	}
	if err := InitTestDynamicResourceCache(dynamicClient, resources); err != nil {
		t.Fatalf("InitTestDynamicResourceCache: %v", err)
	}
	dc := GetDynamicResourceCache()
	for _, gvr := range []schema.GroupVersionResource{poolGVR, classGVR} {
		if err := dc.EnsureWatching(gvr); err != nil {
			t.Fatalf("EnsureWatching(%s): %v", gvr.Resource, err)
		}
		if !dc.WaitForSync(gvr, 2*time.Second) {
			t.Fatalf("%s informer did not sync", gvr.Resource)
		}
	}
}

func testReadyGPUNodePool(name string) *unstructured.Unstructured {
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": karpenter.APIVersionV1,
		"kind":       karpenter.NodePoolKind,
		"metadata":   map[string]any{"name": name, "generation": int64(1)},
		"spec": map[string]any{
			"limits": map[string]any{"nvidia.com/gpu": "4", "cpu": "32"},
			"template": map[string]any{
				"metadata": map[string]any{
					"labels": map[string]any{"workload-tier": "gpu-batch"},
				},
				"spec": map[string]any{
					"nodeClassRef": map[string]any{"group": "karpenter.k8s.aws", "kind": "EC2NodeClass", "name": "playground-al2023"},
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
}

func testReadyEC2NodeClass(name string) *unstructured.Unstructured {
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "karpenter.k8s.aws/v1",
		"kind":       "EC2NodeClass",
		"metadata":   map[string]any{"name": name, "generation": int64(1)},
		"status": map[string]any{
			"conditions": []any{
				map[string]any{"type": "Ready", "status": "True", "observedGeneration": int64(1)},
			},
		},
	}}
}

func TestDetectSchedulingProblems_KarpenterPoolLaunchFailuresAndCounterfactuals(t *testing.T) {
	defer ResetTestState()
	timeline.ResetStore()
	t.Cleanup(timeline.ResetStore)
	if err := timeline.InitStore(timeline.StoreConfig{Type: timeline.StoreTypeMemory, MaxSize: 200}); err != nil {
		t.Fatalf("InitStore: %v", err)
	}
	now := time.Now().UTC()
	timeline.SetObservationStartForTest(now.Add(-time.Hour))

	ctxName := ActiveClusterContext()
	if err := timeline.GetStore().AppendBatch(context.Background(), []timeline.TimelineEvent{
		{
			ID: "nc-1-add", Timestamp: now.Add(-10 * time.Minute), ClusterContext: ctxName,
			Source: timeline.SourceInformer, Kind: "NodeClaim", APIVersion: karpenter.APIVersionV1,
			Name: "gpu-batch-ready-aaa", UID: "nc-1", EventType: timeline.EventTypeAdd,
			Labels: map[string]string{karpenter.NodePoolLabelKey: "gpu-batch-ready"},
		},
		{
			ID: "nc-1-fail", Timestamp: now.Add(-10*time.Minute + time.Second), ClusterContext: ctxName,
			Source: timeline.SourceK8sEvent, Kind: "NodeClaim", APIVersion: karpenter.APIVersionV1,
			Name: "gpu-batch-ready-aaa", UID: "nc-1", EventType: timeline.EventTypeWarning,
			Reason:  "LaunchFailed",
			Message: "creating instance, with fleet error(s), VcpuLimitExceeded: You have requested more vCPU capacity than your current vCPU limit of 0 allows",
			Labels:  map[string]string{karpenter.NodePoolLabelKey: "gpu-batch-ready"},
		},
		{
			ID: "nc-2-add", Timestamp: now.Add(-5 * time.Minute), ClusterContext: ctxName,
			Source: timeline.SourceInformer, Kind: "NodeClaim", APIVersion: karpenter.APIVersionV1,
			Name: "gpu-batch-ready-bbb", UID: "nc-2", EventType: timeline.EventTypeAdd,
			Labels: map[string]string{karpenter.NodePoolLabelKey: "gpu-batch-ready"},
		},
		{
			ID: "nc-2-fail", Timestamp: now.Add(-5*time.Minute + time.Second), ClusterContext: ctxName,
			Source: timeline.SourceK8sEvent, Kind: "NodeClaim", APIVersion: karpenter.APIVersionV1,
			Name: "gpu-batch-ready-bbb", UID: "nc-2", EventType: timeline.EventTypeWarning,
			Reason:  "LaunchFailed",
			Message: "creating instance, with fleet error(s), VcpuLimitExceeded: You have requested more vCPU capacity than your current vCPU limit of 0 allows",
			Labels:  map[string]string{karpenter.NodePoolLabelKey: "gpu-batch-ready"},
		},
		{
			ID: "np-nocap", Timestamp: now.Add(-2 * time.Minute), ClusterContext: ctxName,
			Source: timeline.SourceK8sEvent, Kind: "NodePool", APIVersion: karpenter.APIVersionV1,
			Name: "gpu-batch-ready", UID: "np-gpu", EventType: timeline.EventTypeNormal,
			Reason:  "NoCompatibleInstanceTypes",
			Message: "no instance type satisfied the requirements",
		},
	}); err != nil {
		t.Fatalf("AppendBatch: %v", err)
	}

	seedKarpenterNodePoolsForTest(t,
		testReadyGPUNodePool("gpu-batch-ready"),
		testReadyEC2NodeClass("playground-al2023"),
	)

	node1 := &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "cpu-1", Labels: map[string]string{karpenter.NodePoolLabelKey: "core-on-demand", "kubernetes.io/arch": "amd64"}}}
	node2 := &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "cpu-2", Labels: map[string]string{karpenter.NodePoolLabelKey: "core-on-demand", "kubernetes.io/arch": "amd64"}}}
	schedMsg := "0/2 nodes are available: 2 node(s) didn't match Pod's node affinity/selector."
	gpuToleration := []corev1.Toleration{{Key: "nvidia.com/gpu", Value: "true", Effect: corev1.TaintEffectNoSchedule}}
	gpuContainer := []corev1.Container{{
		Name: "gpu",
		Resources: corev1.ResourceRequirements{
			Requests: corev1.ResourceList{corev1.ResourceName("nvidia.com/gpu"): resource.MustParse("1")},
		},
	}}

	mkPod := func(name string, spec corev1.PodSpec) *corev1.Pod {
		return &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "ml", UID: types.UID("uid-" + name)},
			Spec:       spec,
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
	}

	gpuPinnedPod := mkPod("gpu-pinned", corev1.PodSpec{
		NodeSelector: map[string]string{karpenter.NodePoolLabelKey: "gpu-batch-ready"},
		Tolerations:  gpuToleration,
		Containers:   gpuContainer,
	})
	gpuLabelPod := mkPod("gpu-by-label", corev1.PodSpec{
		NodeSelector: map[string]string{"workload-tier": "gpu-batch"},
		Tolerations:  gpuToleration,
		Containers:   gpuContainer,
	})
	missingPoolPod := mkPod("missing-pool", corev1.PodSpec{
		NodeSelector: map[string]string{karpenter.NodePoolLabelKey: "does-not-exist"},
	})
	missingTolerationPod := mkPod("missing-toleration", corev1.PodSpec{
		NodeSelector: map[string]string{karpenter.NodePoolLabelKey: "gpu-batch-ready"},
	})

	if err := InitTestResourceCache(fake.NewClientset(node1, node2, gpuPinnedPod, gpuLabelPod, missingPoolPod, missingTolerationPod)); err != nil {
		t.Fatalf("InitTestResourceCache: %v", err)
	}

	freshNodes := func() []NodeFacts {
		return []NodeFacts{
			{Name: "cpu-1", Labels: node1.Labels},
			{Name: "cpu-2", Labels: node2.Labels},
		}
	}
	problems := DetectSchedulingProblemsWithNodes(GetResourceCache(), "ml", freshNodes)

	for _, podName := range []string{"gpu-pinned", "gpu-by-label"} {
		det, ok := detectionFor(problems, podName)
		if !ok {
			t.Fatalf("%s: expected detection, got %+v", podName, problems)
		}
		if !strings.Contains(det.Message, `Waiting for Karpenter NodePool "gpu-batch-ready" to provision`) {
			t.Errorf("%s: Message = %q, want waiting on gpu-batch-ready", podName, det.Message)
		}
		if !strings.Contains(det.Message, "VcpuLimitExceeded ×2") {
			t.Errorf("%s: Message = %q, want VcpuLimitExceeded ×2", podName, det.Message)
		}
		if strings.Contains(strings.ToLower(det.Action), "relax") {
			t.Errorf("%s: Action must not advise relaxing selector: %q", podName, det.Action)
		}
		if !strings.Contains(det.Action, "Capacity Activity") {
			t.Errorf("%s: Action should point to Capacity Activity: %q", podName, det.Action)
		}
		if det.RawMessage != schedMsg {
			t.Errorf("%s: RawMessage = %q, want %q", podName, det.RawMessage, schedMsg)
		}
		if !det.SuppressSchedulingBlockerWhenVerified {
			t.Errorf("%s: SuppressSchedulingBlockerWhenVerified = false, want true so authorized callers hide missing_node_selector while denied callers see no oracle", podName)
		}
		if det.KarpenterPoolProvisioning == nil || len(det.KarpenterPoolProvisioning.LaunchFailures) != 1 {
			t.Errorf("%s: KarpenterPoolProvisioning = %+v, want gpu-batch-ready failure", podName, det.KarpenterPoolProvisioning)
		}
		if det.Degraded == nil || !strings.Contains(det.Degraded.Action, "relax it") {
			t.Errorf("%s: Degraded fallback should hold non-Karpenter diagnosis, got %+v", podName, det.Degraded)
		}
		if len(det.RequiredReads) < 2 {
			t.Errorf("%s: RequiredReads = %+v, want nodepools + nodeclaims/events", podName, det.RequiredReads)
		}
	}

	// Counterfactual 1: non-existent pool MUST still report selector mismatch & relax advice.
	badPool, ok := detectionFor(problems, "missing-pool")
	if !ok {
		t.Fatalf("missing-pool: expected detection")
	}
	if !strings.Contains(badPool.Message, "no node has karpenter.sh/nodepool=does-not-exist") {
		t.Errorf("missing-pool: Message = %q, want genuine selector mismatch", badPool.Message)
	}
	if !strings.Contains(badPool.Action, "relax it") {
		t.Errorf("missing-pool: Action = %q, want relax advice for non-existent pool", badPool.Action)
	}
	if badPool.KarpenterPoolProvisioning != nil {
		t.Errorf("missing-pool: KarpenterPoolProvisioning = %+v, want nil", badPool.KarpenterPoolProvisioning)
	}
	if badPool.SchedulingBlocker == nil || badPool.SchedulingBlocker.Value != "does-not-exist" {
		t.Errorf("missing-pool: SchedulingBlocker = %+v, want missing_node_selector blocker", badPool.SchedulingBlocker)
	}

	// Counterfactual 2: pod missing permanent pool taint toleration is NOT awaiting
	// provisioning (no VcpuLimitExceeded launch-failure leakage), and instead gets
	// a pinned-pool untolerated-taint diagnosis naming the required toleration.
	missingTol, ok := detectionFor(problems, "missing-toleration")
	if !ok {
		t.Fatalf("missing-toleration: expected detection")
	}
	if missingTol.KarpenterPoolProvisioning != nil {
		t.Errorf("missing-toleration: KarpenterPoolProvisioning = %+v, want nil when pod misses pool taint", missingTol.KarpenterPoolProvisioning)
	}
	if strings.Contains(missingTol.Message, "VcpuLimitExceeded") {
		t.Errorf("missing-toleration must not inherit launch-failure history: %q", missingTol.Message)
	}
	if missingTol.KarpenterPinnedPool == nil || missingTol.KarpenterPinnedPool.Kind != capacitymodel.PinnedNodePoolUntoleratedTaint {
		t.Fatalf("missing-toleration: KarpenterPinnedPool = %+v, want PinnedNodePoolUntoleratedTaint", missingTol.KarpenterPinnedPool)
	}
	if !strings.Contains(missingTol.Message, "nvidia.com/gpu=true:NoSchedule") || strings.Contains(strings.ToLower(missingTol.Action), "relax") {
		t.Errorf("missing-toleration: msg=%q action=%q, want nvidia.com/gpu=true:NoSchedule without relax", missingTol.Message, missingTol.Action)
	}
}

func TestMatchKarpenterProvisioning_InsufficientResourceRequiresPinOrAllPoolsFailing(t *testing.T) {
	ready := true
	spotPool := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": karpenter.APIVersionV1, "kind": karpenter.NodePoolKind,
		"metadata": map[string]any{"name": "spot-flex", "generation": int64(1)},
		"status":   map[string]any{"conditions": []any{map[string]any{"type": "Ready", "status": "True", "observedGeneration": int64(1)}}},
	}}
	onDemandPool := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": karpenter.APIVersionV1, "kind": karpenter.NodePoolKind,
		"metadata": map[string]any{"name": "core-on-demand", "generation": int64(1)},
		"status":   map[string]any{"conditions": []any{map[string]any{"type": "Ready", "status": "True", "observedGeneration": int64(1)}}},
	}}
	pools := []capacitymodel.DemandPoolInput{
		{NodePool: spotPool, NodeClassReady: &ready, ProvisionedKnown: true},
		{NodePool: onDemandPool, NodeClassReady: &ready, ProvisionedKnown: true},
	}
	failures := map[string]capacitymodel.PoolLaunchFailureSummary{
		"spot-flex": {
			PoolName: "spot-flex", TotalFailures: 3, LaunchFailures: 3,
			Reasons: []capacitymodel.PoolFailureReasonCount{{Reason: "InsufficientInstanceCapacity", Count: 3}},
		},
	}
	reasons := []SchedulingReason{{Class: SchedInsufficientResource, Resource: "cpu", NodeCount: 4}}

	getFailures := func() (map[string]capacitymodel.PoolLaunchFailureSummary, KarpenterLaunchFailureCoverage) {
		return failures, KarpenterLaunchFailureCoverage{}
	}

	// Generic CPU pod with healthy core-on-demand available must NOT blame spot-flex.
	genericPod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "web", Namespace: "prod"}}
	if got := matchKarpenterProvisioning(genericPod, reasons, pools, getFailures); got != nil {
		t.Fatalf("generic pod with healthy alternate pool got %+v, want nil", got)
	}

	// Pod explicitly pinned to spot-flex DOES get spot-flex's repeated launch failures.
	pinnedPod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "spot-worker", Namespace: "prod"},
		Spec:       corev1.PodSpec{NodeSelector: map[string]string{karpenter.NodePoolLabelKey: "spot-flex"}},
	}
	got := matchKarpenterProvisioning(pinnedPod, reasons, pools, getFailures)
	if got == nil || len(got.LaunchFailures) != 1 || got.LaunchFailures[0].PoolName != "spot-flex" {
		t.Fatalf("pinned pod got %+v, want spot-flex launch failure", got)
	}

	// Pod with karpenter.sh/nodepool Exists or multi-pool In [spot-flex, core-on-demand]
	// must NOT treat spot-flex as a single-pool pin while core-on-demand is healthy.
	existsPod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "exists-worker", Namespace: "prod"},
		Spec: corev1.PodSpec{
			Affinity: &corev1.Affinity{NodeAffinity: &corev1.NodeAffinity{
				RequiredDuringSchedulingIgnoredDuringExecution: &corev1.NodeSelector{
					NodeSelectorTerms: []corev1.NodeSelectorTerm{{
						MatchExpressions: []corev1.NodeSelectorRequirement{{
							Key: karpenter.NodePoolLabelKey, Operator: corev1.NodeSelectorOpExists,
						}},
					}},
				},
			}},
		},
	}
	if got := matchKarpenterProvisioning(existsPod, reasons, pools, getFailures); got != nil {
		t.Fatalf("Exists pod with healthy alternate pool got %+v, want nil", got)
	}
	multiInPod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "multi-in-worker", Namespace: "prod"},
		Spec: corev1.PodSpec{
			Affinity: &corev1.Affinity{NodeAffinity: &corev1.NodeAffinity{
				RequiredDuringSchedulingIgnoredDuringExecution: &corev1.NodeSelector{
					NodeSelectorTerms: []corev1.NodeSelectorTerm{{
						MatchExpressions: []corev1.NodeSelectorRequirement{{
							Key: karpenter.NodePoolLabelKey, Operator: corev1.NodeSelectorOpIn, Values: []string{"spot-flex", "core-on-demand"},
						}},
					}},
				},
			}},
		},
	}
	if got := matchKarpenterProvisioning(multiInPod, reasons, pools, getFailures); got != nil {
		t.Fatalf("multi-pool In pod with healthy alternate pool got %+v, want nil", got)
	}
}

func TestFormatKarpenterProvisioningDiagnosis_PartialPoolFailuresAndMultiPoolBlocked(t *testing.T) {
	t.Run("partial failures across two eligible pools preserve both candidates", func(t *testing.T) {
		prov := &KarpenterPoolProvisioning{
			Pools: []string{"pool-a", "pool-b"},
			LaunchFailures: []capacitymodel.PoolLaunchFailureSummary{{
				PoolName:       "pool-a",
				TotalFailures:  2,
				LaunchFailures: 2,
				Reasons:        []capacitymodel.PoolFailureReasonCount{{Reason: "VcpuLimitExceeded", Count: 2}},
			}},
		}
		msg, cause, _ := formatKarpenterProvisioningDiagnosis(prov, 4)
		if !strings.Contains(msg, `"pool-a"`) || !strings.Contains(msg, `"pool-b"`) {
			t.Errorf("msg = %q, want both pool-a and pool-b preserved", msg)
		}
		if !strings.Contains(cause, `"pool-b"`) || !strings.Contains(cause, "no observed failures") {
			t.Errorf("cause = %q, want pool-b noted as having no observed failures", cause)
		}
	})

	t.Run("multi-pool all-blocked says provisioning blocked, not recent launches failed", func(t *testing.T) {
		prov := &KarpenterPoolProvisioning{
			Pools: []string{"pool-a", "pool-b"},
			LaunchFailures: []capacitymodel.PoolLaunchFailureSummary{
				{
					PoolName: "pool-a", TotalFailures: 1, BlockedProvisions: 1,
					Reasons: []capacitymodel.PoolFailureReasonCount{{Reason: "NoCompatibleInstanceTypes", Count: 1}},
				},
				{
					PoolName: "pool-b", TotalFailures: 1, BlockedProvisions: 1,
					Reasons: []capacitymodel.PoolFailureReasonCount{{Reason: "NoCompatibleInstanceTypes", Count: 1}},
				},
			},
		}
		msg, cause, _ := formatKarpenterProvisioningDiagnosis(prov, 4)
		if strings.Contains(msg, "launches failed") || strings.Contains(cause, "launches") {
			t.Errorf("blocked-only multi-pool must not say launches failed: msg=%q cause=%q", msg, cause)
		}
		if !strings.Contains(msg, "provisioning blocked") {
			t.Errorf("msg = %q, want provisioning blocked", msg)
		}
	})
}

type failingTimelineStore struct {
	timeline.EventStore
	err error
}

func (f failingTimelineStore) Query(context.Context, timeline.QueryOptions) ([]timeline.TimelineEvent, error) {
	return nil, f.err
}

func TestKarpenterPoolLaunchFailuresWithContext_QueryErrorReportsUnavailable(t *testing.T) {
	defer ResetTestState()
	timeline.ResetStore()
	t.Cleanup(timeline.ResetStore)
	if err := timeline.InitStore(timeline.StoreConfig{Type: timeline.StoreTypeMemory, MaxSize: 10}); err != nil {
		t.Fatalf("InitStore: %v", err)
	}
	now := time.Now().UTC()
	timeline.SetObservationStartForTest(now.Add(-time.Hour))
	if err := InitTestResourceCache(fake.NewClientset()); err != nil {
		t.Fatalf("InitTestResourceCache: %v", err)
	}

	wantErr := errors.New("store timeout")
	summaries, cov := KarpenterPoolLaunchFailuresWithContext(context.Background(), GetResourceCache(), failingTimelineStore{err: wantErr}, now, capacitymodel.DefaultLaunchFailureWindow, nil, nil)
	if summaries != nil {
		t.Fatalf("summaries = %+v, want nil on store error", summaries)
	}
	if !cov.Unavailable || !errors.Is(cov.Err, wantErr) {
		t.Fatalf("coverage = %+v, want Unavailable=true with store timeout", cov)
	}

	// Zero ObservationStart (uninitialized timeline) reports Unavailable=true with nil Err.
	timeline.SetObservationStartForTest(time.Time{})
	summaries, cov = KarpenterPoolLaunchFailuresWithContext(context.Background(), GetResourceCache(), nil, now, capacitymodel.DefaultLaunchFailureWindow, nil, nil)
	if summaries != nil || !cov.Unavailable || cov.Err != nil {
		t.Fatalf("zero ObservationStart: summaries=%+v cov=%+v, want nil + Unavailable=true + Err=nil", summaries, cov)
	}
}

func TestMatchKarpenterProvisioning_MixedCapacityTypePoolUnpinnedKeepsSchedulerDiagnosis(t *testing.T) {
	mixedPool := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": karpenter.APIVersionV1, "kind": karpenter.NodePoolKind,
		"metadata": map[string]any{"name": "mixed-pool", "generation": int64(1)},
		"spec": map[string]any{
			"template": map[string]any{
				"spec": map[string]any{
					"requirements": []any{
						map[string]any{
							"key":      karpenter.CapacityTypeLabelKey,
							"operator": "In",
							"values":   []any{"spot", "on-demand"},
						},
					},
				},
			},
		},
		"status": map[string]any{"conditions": []any{map[string]any{"type": "Ready", "status": "True", "observedGeneration": int64(1)}}},
	}}
	pools := []capacitymodel.DemandPoolInput{{NodePool: mixedPool, ProvisionedKnown: true}}
	failures := map[string]capacitymodel.PoolLaunchFailureSummary{
		"mixed-pool": {
			PoolName: "mixed-pool", TotalFailures: 3, LaunchFailures: 3,
			Reasons: []capacitymodel.PoolFailureReasonCount{{Reason: "InsufficientInstanceCapacity", Count: 3}},
		},
	}
	getFailures := func() (map[string]capacitymodel.PoolLaunchFailureSummary, KarpenterLaunchFailureCoverage) {
		return failures, KarpenterLaunchFailureCoverage{}
	}
	reasons := []SchedulingReason{{Class: SchedInsufficientResource, Resource: "cpu", NodeCount: 4}}

	unpinned := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "web", Namespace: "prod"}}
	if got := matchKarpenterProvisioning(unpinned, reasons, pools, getFailures); got != nil {
		t.Fatalf("unpinned pod on mixed spot+on-demand pool got %+v, want nil (keep scheduler diagnosis)", got)
	}

	pinned := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "pinned-web", Namespace: "prod"},
		Spec:       corev1.PodSpec{NodeSelector: map[string]string{karpenter.NodePoolLabelKey: "mixed-pool"}},
	}
	if got := matchKarpenterProvisioning(pinned, reasons, pools, getFailures); got == nil || len(got.LaunchFailures) != 1 {
		t.Fatalf("explicitly pinned pod got %+v, want mixed-pool launch failure", got)
	}
}

func TestDetectSchedulingProblems_PinnedNotReadyAndUntoleratedPoolsZeroTimelineQueries(t *testing.T) {
	defer ResetTestState()
	timeline.ResetStore()
	t.Cleanup(timeline.ResetStore)
	if err := timeline.InitStore(timeline.StoreConfig{Type: timeline.StoreTypeMemory, MaxSize: 50}); err != nil {
		t.Fatalf("InitStore: %v", err)
	}
	now := time.Now().UTC()
	timeline.SetObservationStartForTest(now.Add(-time.Hour))

	notReadyPool := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": karpenter.APIVersionV1,
		"kind":       karpenter.NodePoolKind,
		"metadata":   map[string]any{"name": "gpu-broken", "generation": int64(1)},
		"spec": map[string]any{
			"template": map[string]any{
				"spec": map[string]any{
					"nodeClassRef": map[string]any{"group": "karpenter.k8s.aws", "kind": "EC2NodeClass", "name": "missing-nc"},
					"taints": []any{
						map[string]any{"key": "nvidia.com/gpu", "value": "true", "effect": "NoSchedule"},
					},
				},
			},
		},
		"status": map[string]any{
			"conditions": []any{map[string]any{
				"type": "Ready", "status": "False", "observedGeneration": int64(1),
				"reason": "NodeClassNotReady", "message": `EC2NodeClass "missing-nc" not found`,
			}},
		},
	}}
	readyTaintedPool := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": karpenter.APIVersionV1,
		"kind":       karpenter.NodePoolKind,
		"metadata":   map[string]any{"name": "gpu-tainted", "generation": int64(1)},
		"spec": map[string]any{
			"template": map[string]any{
				"spec": map[string]any{
					"nodeClassRef": map[string]any{"group": "karpenter.k8s.aws", "kind": "EC2NodeClass", "name": "playground-al2023"},
					"taints": []any{
						map[string]any{"key": "nvidia.com/gpu", "value": "true", "effect": "NoSchedule"},
						map[string]any{"key": "dedicated", "effect": "NoSchedule"},
					},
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
	seedKarpenterNodePoolsForTest(t, notReadyPool, readyTaintedPool, testReadyEC2NodeClass("playground-al2023"))

	node1 := &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "cpu-1", Labels: map[string]string{karpenter.NodePoolLabelKey: "core-on-demand"}}}
	schedMsg := "0/1 nodes are available: 1 node(s) didn't match Pod's node affinity/selector."
	mkPod := func(name string, spec corev1.PodSpec) *corev1.Pod {
		return &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "ml", UID: types.UID("uid-" + name)},
			Spec:       spec,
			Status: corev1.PodStatus{
				Phase: corev1.PodPending,
				Conditions: []corev1.PodCondition{{
					Type: corev1.PodScheduled, Status: corev1.ConditionFalse,
					Reason: corev1.PodReasonUnschedulable, Message: schedMsg,
				}},
			},
		}
	}

	notReadyPod := mkPod("notready-pod", corev1.PodSpec{
		NodeSelector: map[string]string{karpenter.NodePoolLabelKey: "gpu-broken"},
		Tolerations:  []corev1.Toleration{{Key: "nvidia.com/gpu", Value: "true", Effect: corev1.TaintEffectNoSchedule}},
	})
	notReadyAlsoUntolerated := mkPod("notready-plus-taint", corev1.PodSpec{
		NodeSelector: map[string]string{karpenter.NodePoolLabelKey: "gpu-broken"},
	})
	untoleratedPod := mkPod("untolerated-pod", corev1.PodSpec{
		NodeSelector: map[string]string{karpenter.NodePoolLabelKey: "gpu-tainted"},
	})
	absentPoolPod := mkPod("absent-pool", corev1.PodSpec{
		NodeSelector: map[string]string{karpenter.NodePoolLabelKey: "does-not-exist"},
	})
	typoOnTaintedPod := mkPod("typo-plus-taint", corev1.PodSpec{
		NodeSelector: map[string]string{karpenter.NodePoolLabelKey: "gpu-tainted", "custom": "typo"},
	})

	if err := InitTestResourceCache(fake.NewClientset(node1, notReadyPod, notReadyAlsoUntolerated, untoleratedPod, absentPoolPod, typoOnTaintedPod)); err != nil {
		t.Fatalf("InitTestResourceCache: %v", err)
	}

	freshNodes := func() []NodeFacts { return []NodeFacts{{Name: "cpu-1", Labels: node1.Labels}} }
	scope := NewDetectScope()
	problems := DetectSchedulingProblemsInScope(GetResourceCache(), "ml", freshNodes, scope)

	if _, queried := scope.values["karpenter-launch-failures"]; queried {
		t.Fatalf("karpenter-launch-failures timeline query was triggered; want 0 timeline queries for NotReady/untolerated-taint pods")
	}

	// Also prove matchKarpenterProvisioning never invokes getFailures for NotReady or untolerated-taint pods.
	poolsInput := karpenterDemandPoolInputs(GetResourceCache())
	_, parsedReasons := parseSchedulerMessage(schedMsg)
	for _, pod := range []*corev1.Pod{notReadyPod, notReadyAlsoUntolerated, untoleratedPod} {
		if prov := matchKarpenterProvisioning(pod, parsedReasons, poolsInput, func() (map[string]capacitymodel.PoolLaunchFailureSummary, KarpenterLaunchFailureCoverage) {
			t.Fatalf("%s: unexpected getFailures callback invoked", pod.Name)
			return nil, KarpenterLaunchFailureCoverage{}
		}); prov != nil {
			t.Fatalf("%s: matchKarpenterProvisioning = %+v, want nil", pod.Name, prov)
		}
	}

	nr, ok := detectionFor(problems, "notready-pod")
	if !ok || nr.KarpenterPinnedPool == nil || nr.KarpenterPinnedPool.Kind != capacitymodel.PinnedNodePoolNotReady {
		t.Fatalf("notready-pod = %+v, want PinnedNodePoolNotReady", nr)
	}
	if !strings.Contains(nr.Message, `NodePool "gpu-broken" is NotReady (NodeClassNotReady)`) {
		t.Errorf("notready-pod Message = %q", nr.Message)
	}
	if !strings.Contains(nr.Cause, `EC2NodeClass "missing-nc" not found`) || strings.Contains(nr.Cause, "tolerate") {
		t.Errorf("notready-pod Cause = %q, want NodeClass detail and no untolerated-taint note", nr.Cause)
	}
	if strings.Contains(strings.ToLower(nr.Action), "relax") || !strings.Contains(nr.Action, "NodeClass") {
		t.Errorf("notready-pod Action = %q, want NodePool/NodeClass advice without relax", nr.Action)
	}
	if len(nr.RequiredReads) != 1 || nr.RequiredReads[0].Resource != "nodepools" {
		t.Errorf("notready-pod RequiredReads = %+v, want [list nodepools]", nr.RequiredReads)
	}
	if !nr.SuppressSchedulingBlockerWhenVerified || nr.Degraded == nil || !nr.Degraded.ClearRawMessage || nr.RawMessage != schedMsg {
		t.Errorf("notready-pod RBAC/degraded metadata invalid: suppress=%v degraded=%+v raw=%q", nr.SuppressSchedulingBlockerWhenVerified, nr.Degraded, nr.RawMessage)
	}

	// Precedence: NotReady pool that ALSO has untolerated taint leads with NotReady and notes the taint.
	nrTaint, ok := detectionFor(problems, "notready-plus-taint")
	if !ok || nrTaint.KarpenterPinnedPool == nil || nrTaint.KarpenterPinnedPool.Kind != capacitymodel.PinnedNodePoolNotReady {
		t.Fatalf("notready-plus-taint = %+v, want PinnedNodePoolNotReady", nrTaint)
	}
	if !strings.Contains(nrTaint.Message, "NotReady") || !strings.Contains(nrTaint.Cause, "nvidia.com/gpu=true:NoSchedule") || !strings.Contains(nrTaint.Action, "nvidia.com/gpu=true:NoSchedule") {
		t.Errorf("notready-plus-taint should lead with NotReady and note secondary taint: msg=%q cause=%q action=%q", nrTaint.Message, nrTaint.Cause, nrTaint.Action)
	}

	// Untolerated permanent taints (key=value:Effect and key:Effect); startupTaints excluded.
	ut, ok := detectionFor(problems, "untolerated-pod")
	if !ok || ut.KarpenterPinnedPool == nil || ut.KarpenterPinnedPool.Kind != capacitymodel.PinnedNodePoolUntoleratedTaint {
		t.Fatalf("untolerated-pod = %+v, want PinnedNodePoolUntoleratedTaint", ut)
	}
	if !strings.Contains(ut.Message, "dedicated:NoSchedule") || !strings.Contains(ut.Message, "nvidia.com/gpu=true:NoSchedule") {
		t.Errorf("untolerated-pod Message = %q, want dedicated:NoSchedule and nvidia.com/gpu=true:NoSchedule", ut.Message)
	}
	if strings.Contains(ut.Message, "cilium") || strings.Contains(ut.Cause, "cilium") {
		t.Errorf("untolerated-pod must not report startupTaints: msg=%q cause=%q", ut.Message, ut.Cause)
	}
	if strings.Contains(strings.ToLower(ut.Action), "relax") || !strings.Contains(ut.Action, "toleration") {
		t.Errorf("untolerated-pod Action = %q, want toleration advice without relax", ut.Action)
	}

	// Counterfactuals keep baseline selector mismatch + relax advice.
	for _, podName := range []string{"absent-pool", "typo-plus-taint"} {
		det, ok := detectionFor(problems, podName)
		if !ok {
			t.Fatalf("%s: expected detection", podName)
		}
		if det.KarpenterPinnedPool != nil || det.KarpenterPoolProvisioning != nil {
			t.Errorf("%s: got pinned=%+v prov=%+v, want both nil", podName, det.KarpenterPinnedPool, det.KarpenterPoolProvisioning)
		}
		if !strings.Contains(det.Action, "relax it") {
			t.Errorf("%s: Action = %q, want baseline relax advice", podName, det.Action)
		}
	}

	// Cordoned or tainted live node in the pinned pool keeps baseline live-node advice;
	// cordoned/tainted off-pool node still diagnoses scale-to-zero pool AND marks
	// checkedLiveNodes so RequiredReads includes list nodes.
	totalCordoned, cordonedReasons := parseSchedulerMessage("0/2 nodes are available: 1 node(s) were unschedulable, 1 node(s) didn't match Pod's node affinity/selector.")
	totalTainted, taintedReasons := parseSchedulerMessage("0/2 nodes are available: 1 node(s) had untolerated taint {maintenance: true}, 1 node(s) didn't match Pod's node affinity/selector.")
	offPoolNodes := []NodeFacts{
		{Name: "cp-1", Labels: map[string]string{"node-role.kubernetes.io/control-plane": ""}},
		{Name: "cpu-1", Labels: map[string]string{karpenter.NodePoolLabelKey: "core-on-demand"}},
	}
	if got, checkedNodes := matchKarpenterPinnedPoolBlocker(notReadyPod, totalCordoned, cordonedReasons, offPoolNodes, poolsInput); got == nil || got.Kind != capacitymodel.PinnedNodePoolNotReady || !checkedNodes {
		t.Errorf("cordoned off-pool node should diagnose scale-to-zero NotReady pool with checkedNodes=true, got diag=%+v checkedNodes=%v", got, checkedNodes)
	}
	if got, checkedNodes := matchKarpenterPinnedPoolBlocker(notReadyPod, totalCordoned, cordonedReasons, nil, poolsInput); got != nil || checkedNodes {
		t.Errorf("missing node facts under early-filter verdict must fail closed, got diag=%+v checkedNodes=%v", got, checkedNodes)
	}
	if got, checkedNodes := matchKarpenterPinnedPoolBlocker(notReadyPod, totalCordoned, cordonedReasons, offPoolNodes[:1], poolsInput); got != nil || checkedNodes {
		t.Errorf("partial node snapshot (1 of 2 nodes) under early-filter verdict must fail closed, got diag=%+v checkedNodes=%v", got, checkedNodes)
	}
	onPoolBrokenNodes := []NodeFacts{
		{Name: "gpu-1", Labels: map[string]string{karpenter.NodePoolLabelKey: "gpu-broken"}},
		{Name: "cpu-1", Labels: map[string]string{karpenter.NodePoolLabelKey: "core-on-demand"}},
	}
	if got, _ := matchKarpenterPinnedPoolBlocker(notReadyPod, totalCordoned, cordonedReasons, onPoolBrokenNodes, poolsInput); got != nil {
		t.Errorf("cordoned live node in pinned NotReady pool must keep uncordon advice, got %+v", got)
	}
	if got, _ := matchKarpenterPinnedPoolBlocker(notReadyPod, totalTainted, taintedReasons, onPoolBrokenNodes, poolsInput); got != nil {
		t.Errorf("tainted live node in pinned NotReady pool must keep live-node taint advice, got %+v", got)
	}
	onPoolTaintedNodes := []NodeFacts{
		{Name: "gpu-2", Labels: map[string]string{karpenter.NodePoolLabelKey: "gpu-tainted"}},
		{Name: "cpu-1", Labels: map[string]string{karpenter.NodePoolLabelKey: "core-on-demand"}},
	}
	if got, _ := matchKarpenterPinnedPoolBlocker(untoleratedPod, totalCordoned, cordonedReasons, onPoolTaintedNodes, poolsInput); got != nil {
		t.Errorf("cordoned live node in pinned Ready tainted pool must keep uncordon advice, got %+v", got)
	}

	// All live nodes rejected by early taint/cordon filters (e.g. EKS system nodes
	// with CriticalAddonsOnly taint while workload NodePools are scaled to 0):
	// diagnoses pinned NotReady / untolerated pool with checkedNodes=true when a
	// full live node snapshot proves 0 nodes belong to the pinned pool; fails closed
	// when a live node belongs to the pinned pool or the snapshot is incomplete.
	allTaintedTotal, allTaintedReasons := parseSchedulerMessage("0/2 nodes are available: 2 node(s) had untolerated taint {CriticalAddonsOnly: true}.")
	if got, checkedNodes := matchKarpenterPinnedPoolBlocker(notReadyPod, allTaintedTotal, allTaintedReasons, offPoolNodes, poolsInput); got == nil || got.Kind != capacitymodel.PinnedNodePoolNotReady || !checkedNodes {
		t.Errorf("all-tainted off-pool nodes should diagnose NotReady pool with checkedNodes=true, got diag=%+v checkedNodes=%v", got, checkedNodes)
	}
	if got, checkedNodes := matchKarpenterPinnedPoolBlocker(untoleratedPod, allTaintedTotal, allTaintedReasons, offPoolNodes, poolsInput); got == nil || got.Kind != capacitymodel.PinnedNodePoolUntoleratedTaint || !checkedNodes {
		t.Errorf("all-tainted off-pool nodes should diagnose UntoleratedTaint pool with checkedNodes=true, got diag=%+v checkedNodes=%v", got, checkedNodes)
	}
	if got, _ := matchKarpenterPinnedPoolBlocker(notReadyPod, allTaintedTotal, allTaintedReasons, onPoolBrokenNodes, poolsInput); got != nil {
		t.Errorf("all-tainted verdict with live node in pinned pool must fail closed, got %+v", got)
	}
	if got, _ := matchKarpenterPinnedPoolBlocker(notReadyPod, allTaintedTotal, allTaintedReasons, offPoolNodes[:1], poolsInput); got != nil {
		t.Errorf("all-tainted verdict with partial node snapshot must fail closed, got %+v", got)
	}

	// Scheduler-enforced node affinity is not the Pod's own selector mismatch;
	// preserve the scheduler verdict through both Karpenter override paths.
	enforcedTotal, enforcedReasons := parseSchedulerMessage("0/2 nodes are available: 2 node(s) didn't match scheduler-enforced node affinity.")
	if got, _ := matchKarpenterPinnedPoolBlocker(notReadyPod, enforcedTotal, enforcedReasons, offPoolNodes, poolsInput); got != nil {
		t.Errorf("scheduler-enforced affinity must not trigger pinned-pool override, got %+v", got)
	}
	if prov := matchKarpenterProvisioning(notReadyPod, enforcedReasons, poolsInput, nil); prov != nil {
		t.Errorf("scheduler-enforced affinity must not trigger provisioning override, got %+v", prov)
	}

	// Live node in the pinned pool during drift whose labels do NOT match the
	// Pod's full nodeSelector (tier=v1 vs tier=v2) must not mask the pinned pool
	// diagnosis, while a cordoned node matching tier=v2 still fails closed.
	driftPool := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": karpenter.APIVersionV1,
		"kind":       karpenter.NodePoolKind,
		"metadata":   map[string]any{"name": "gpu-drift", "generation": int64(1)},
		"spec": map[string]any{
			"template": map[string]any{
				"metadata": map[string]any{"labels": map[string]any{"tier": "v2"}},
				"spec": map[string]any{
					"nodeClassRef": map[string]any{"group": "karpenter.k8s.aws", "kind": "EC2NodeClass", "name": "gpu-nc"},
				},
			},
		},
		"status": map[string]any{
			"conditions": []any{
				map[string]any{"type": "ValidationSucceeded", "status": "False", "observedGeneration": int64(1), "reason": "ValidationFailed", "message": "invalid spec"},
				map[string]any{"type": "Ready", "status": "False", "observedGeneration": int64(1), "reason": "UnhealthyDependents", "message": "ValidationSucceeded=False"},
			},
		},
	}}
	driftPod := mkPod("drift-pod", corev1.PodSpec{
		NodeSelector: map[string]string{karpenter.NodePoolLabelKey: "gpu-drift", "tier": "v2"},
	})
	staleDriftNodes := []NodeFacts{
		{Name: "gpu-old", Labels: map[string]string{karpenter.NodePoolLabelKey: "gpu-drift", "tier": "v1"}},
		{Name: "cpu-1", Labels: map[string]string{karpenter.NodePoolLabelKey: "core-on-demand"}},
	}
	matchingDriftNodes := []NodeFacts{
		{Name: "gpu-v2", Labels: map[string]string{karpenter.NodePoolLabelKey: "gpu-drift", "tier": "v2"}},
		{Name: "cpu-1", Labels: map[string]string{karpenter.NodePoolLabelKey: "core-on-demand"}},
	}
	driftInputs := []capacitymodel.DemandPoolInput{{NodePool: driftPool}}
	driftDiag, driftChecked := matchKarpenterPinnedPoolBlocker(driftPod, totalCordoned, cordonedReasons, staleDriftNodes, driftInputs)
	if driftDiag == nil || driftDiag.Kind != capacitymodel.PinnedNodePoolNotReady || !driftChecked {
		t.Fatalf("stale cordoned drift node (tier=v1) should not mask tier=v2 pinned pool: diag=%+v checked=%v", driftDiag, driftChecked)
	}
	_, _, driftAction := formatKarpenterPinnedPoolDiagnosis(driftDiag, totalCordoned)
	if !strings.Contains(driftAction, "spec validation error") || strings.Contains(driftAction, "NodeClass") {
		t.Errorf("ValidationSucceeded NotReady action should direct to spec validation error, not NodeClass: %q", driftAction)
	}
	if got, _ := matchKarpenterPinnedPoolBlocker(driftPod, totalCordoned, cordonedReasons, matchingDriftNodes, driftInputs); got != nil {
		t.Errorf("cordoned drift node matching pod's full placement (tier=v2) must fail closed, got %+v", got)
	}

	// Nested UnhealthyDependents on NodeClassReady (the common EC2NodeClass SG/AMI/subnet
	// failure shape in Karpenter v1) surfaces "NodeClassReady: SecurityGroupsReady=False"
	// instead of repeating "UnhealthyDependents", and NodeClassNotFound recommends creating
	// the missing class or updating nodeClassRef.
	nestedMsg, nestedCause, nestedAction := formatKarpenterPinnedPoolDiagnosis(&KarpenterPinnedPoolDiagnosis{
		Kind: capacitymodel.PinnedNodePoolNotReady,
		Pools: []capacitymodel.PinnedNodePoolBlocker{{
			PoolName:           "gpu-sg",
			ReadyConditionType: "NodeClassReady",
			ReadyReason:        "UnhealthyDependents",
			ReadyMessage:       "SecurityGroupsReady=False",
			NodeClassRef:       &karpenter.NodeClassRef{Group: "karpenter.k8s.aws", Kind: "EC2NodeClass", Name: "gpu-nc"},
		}},
	}, 3)
	if strings.Contains(nestedMsg, "UnhealthyDependents") || !strings.Contains(nestedMsg, "NodeClassReady: SecurityGroupsReady=False") {
		t.Errorf("nested UnhealthyDependents headline = %q, want NodeClassReady: SecurityGroupsReady=False", nestedMsg)
	}
	if strings.Contains(nestedCause, "UnhealthyDependents") || !strings.Contains(nestedCause, "NodeClassReady: SecurityGroupsReady=False") {
		t.Errorf("nested UnhealthyDependents cause = %q, want NodeClassReady: SecurityGroupsReady=False", nestedCause)
	}
	if !strings.Contains(nestedAction, `EC2NodeClass "gpu-nc"`) {
		t.Errorf("nested UnhealthyDependents action = %q, want referenced EC2NodeClass name", nestedAction)
	}
	_, _, notFoundAction := formatKarpenterPinnedPoolDiagnosis(&KarpenterPinnedPoolDiagnosis{
		Kind: capacitymodel.PinnedNodePoolNotReady,
		Pools: []capacitymodel.PinnedNodePoolBlocker{{
			PoolName:           "gpu-missing",
			ReadyConditionType: "NodeClassReady",
			ReadyReason:        "NodeClassNotFound",
			ReadyMessage:       "NodeClass not found on cluster",
			NodeClassRef:       &karpenter.NodeClassRef{Group: "karpenter.k8s.aws", Kind: "EC2NodeClass", Name: "gpu-nc"},
		}},
	}, 3)
	if !strings.Contains(notFoundAction, `Create EC2NodeClass "gpu-nc"`) || !strings.Contains(notFoundAction, "nodeClassRef") {
		t.Errorf("NodeClassNotFound action = %q, want create-or-update-nodeClassRef guidance", notFoundAction)
	}
	fourTaintMsg, fourTaintCause, _ := formatKarpenterPinnedPoolDiagnosis(&KarpenterPinnedPoolDiagnosis{
		Kind: capacitymodel.PinnedNodePoolUntoleratedTaint,
		Pools: []capacitymodel.PinnedNodePoolBlocker{{
			PoolName: "gpu-4",
			UntoleratedTaints: []corev1.Taint{
				{Key: "a", Effect: corev1.TaintEffectNoSchedule},
				{Key: "b", Effect: corev1.TaintEffectNoSchedule},
				{Key: "c", Effect: corev1.TaintEffectNoSchedule},
				{Key: "d", Effect: corev1.TaintEffectNoSchedule},
			},
		}},
	}, 3)
	if !strings.Contains(fourTaintMsg, "(+1 more)") || !strings.Contains(fourTaintCause, "d:NoSchedule") {
		t.Errorf("4-taint formatting should keep headline compact and include 4th taint in cause: msg=%q cause=%q", fourTaintMsg, fourTaintCause)
	}
	_, multiDiffCause, multiDiffAction := formatKarpenterPinnedPoolDiagnosis(&KarpenterPinnedPoolDiagnosis{
		Kind: capacitymodel.PinnedNodePoolNotReady,
		Pools: []capacitymodel.PinnedNodePoolBlocker{
			{PoolName: "gpu-a", ReadyReason: "NodeClassNotReady", UntoleratedTaints: []corev1.Taint{{Key: "team", Value: "a", Effect: corev1.TaintEffectNoSchedule}}},
			{PoolName: "gpu-b", ReadyReason: "NodeClassNotReady", UntoleratedTaints: []corev1.Taint{{Key: "team", Value: "b", Effect: corev1.TaintEffectNoSchedule}}},
		},
	}, 3)
	if !strings.Contains(multiDiffCause, "team=a:NoSchedule") || !strings.Contains(multiDiffCause, "team=b:NoSchedule") {
		t.Errorf("multi-pool NotReady with differing taints must list per-pool taints in cause: %q", multiDiffCause)
	}
	if !strings.Contains(multiDiffAction, "missing toleration") || strings.Contains(multiDiffAction, "unblocks provisioning") {
		t.Errorf("multi-pool NotReady with differing taints must mention missing toleration(s): %q", multiDiffAction)
	}

	// Zero-node cluster ("no nodes available to schedule pods") diagnoses pinned NotReady / untolerated pools without node reads.
	zeroTotal, zeroReasons := parseSchedulerMessage("no nodes available to schedule pods")
	if got, checkedNodes := matchKarpenterPinnedPoolBlocker(notReadyPod, zeroTotal, zeroReasons, nil, poolsInput); got == nil || got.Kind != capacitymodel.PinnedNodePoolNotReady || checkedNodes {
		t.Errorf("zero-node cluster NotReady got diag=%+v checkedNodes=%v, want NotReady + checkedNodes=false", got, checkedNodes)
	}
	if got, checkedNodes := matchKarpenterPinnedPoolBlocker(untoleratedPod, zeroTotal, zeroReasons, nil, poolsInput); got == nil || got.Kind != capacitymodel.PinnedNodePoolUntoleratedTaint || checkedNodes {
		t.Errorf("zero-node cluster untolerated taint got diag=%+v checkedNodes=%v, want UntoleratedTaint + checkedNodes=false", got, checkedNodes)
	}
}
