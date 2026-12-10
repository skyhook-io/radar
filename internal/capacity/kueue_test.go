package capacity

import (
	"fmt"
	"testing"
	"time"

	"github.com/skyhook-io/radar/pkg/capacityapi"
	"github.com/skyhook-io/radar/pkg/readreason"
	"github.com/skyhook-io/radar/pkg/resourceapi"
	"github.com/skyhook-io/radar/pkg/resourcecontext"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
)

type stubLocalQueues struct {
	items map[string]*unstructured.Unstructured
	read  map[string]bool
	all   bool
}

func (s stubLocalQueues) Get(namespace, name string) (*unstructured.Unstructured, bool) {
	if !s.all && !s.read[namespace] {
		return nil, false
	}
	return s.items[namespace+"/"+name], true
}

func testLocalQueue(ns, name, clusterQueue string) *unstructured.Unstructured {
	u := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "kueue.x-k8s.io/v1beta2",
		"kind":       "LocalQueue",
		"spec":       map[string]any{"clusterQueue": clusterQueue},
	}}
	u.SetNamespace(ns)
	u.SetName(name)
	u.SetUID(types.UID("lq-" + ns + "-" + name))
	return u
}

func testKueueWorkload(ns, name, queue string, mutate func(u *unstructured.Unstructured)) *unstructured.Unstructured {
	u := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "kueue.x-k8s.io/v1beta2",
		"kind":       "Workload",
		"spec": map[string]any{
			"active":    true,
			"queueName": queue,
			"podSets": []any{
				map[string]any{
					"name":  "main",
					"count": int64(1),
					"template": map[string]any{
						"spec": map[string]any{
							"containers": []any{
								map[string]any{
									"name": "trainer",
									"resources": map[string]any{
										"requests": map[string]any{
											"cpu":            "2",
											"memory":         "8Gi",
											"nvidia.com/gpu": "4",
										},
									},
								},
							},
						},
					},
				},
			},
		},
	}}
	u.SetNamespace(ns)
	u.SetName(name)
	u.SetUID(types.UID("wl-" + ns + "-" + name))
	u.SetCreationTimestamp(metav1.NewTime(time.Date(2026, time.November, 4, 10, 0, 0, 0, time.UTC)))
	if mutate != nil {
		mutate(u)
	}
	return u
}

func completeKueueCoverage() *resourceapi.Coverage {
	return &resourceapi.Coverage{
		Status: resourceapi.CoverageComplete,
		Scope:  resourceapi.Scope{Type: resourceapi.ScopeAllNamespaces},
		Read:   &resourceapi.Scope{Type: resourceapi.ScopeAllNamespaces},
		Gaps:   []resourceapi.Gap{},
	}
}

func TestBuildKueueAdmissionOverviewSeparatesAllFourPopulationsWithoutDoubleCounting(t *testing.T) {
	now := time.Date(2026, time.November, 4, 12, 0, 0, 0, time.UTC)

	// 1. Actively waiting — Pending, insufficient quota (spec.podSets count=2 -> 8 GPUs).
	wQuota := testKueueWorkload("ml", "a-quota-wait", "gpu-lq", func(u *unstructured.Unstructured) {
		podSets, _, _ := unstructured.NestedSlice(u.Object, "spec", "podSets")
		podSets[0].(map[string]any)["count"] = int64(2)
		_ = unstructured.SetNestedSlice(u.Object, podSets, "spec", "podSets")
		_ = unstructured.SetNestedSlice(u.Object, []any{
			map[string]any{
				"type":    "QuotaReserved",
				"status":  "False",
				"reason":  "Pending",
				"message": "couldn't assign flavors to pod set main: insufficient unused quota for nvidia.com/gpu in flavor a100, 8 more needed",
			},
		}, "status", "conditions")
	})

	// 2. Actively waiting — Pending, stopped ClusterQueue (no status.resourceRequests -> falls back to spec.podSets: 2 * 4 = 8 GPUs).
	wStopped := testKueueWorkload("ml", "b-stopped-queue", "stopped-lq", func(u *unstructured.Unstructured) {
		podSets, _, _ := unstructured.NestedSlice(u.Object, "spec", "podSets")
		podSets[0].(map[string]any)["count"] = int64(2)
		_ = unstructured.SetNestedSlice(u.Object, podSets, "spec", "podSets")
		_ = unstructured.SetNestedSlice(u.Object, []any{
			map[string]any{
				"type":    "QuotaReserved",
				"status":  "False",
				"reason":  "Inadmissible",
				"message": "ClusterQueue cq-stopped is inactive",
			},
		}, "status", "conditions")
	})

	// 3. Actively waiting — QuotaReserved=True, waiting on AdmissionCheck (reserves 4 GPUs -> ReservedQuota ONLY, NOT DeclaredDemand!).
	wCheckPending := testKueueWorkload("ml", "c-check-pending", "gpu-lq", func(u *unstructured.Unstructured) {
		_ = unstructured.SetNestedMap(u.Object, map[string]any{
			"clusterQueue": "cq-gpu",
			"podSetAssignments": []any{
				map[string]any{
					"name":          "main",
					"count":         int64(1),
					"resourceUsage": map[string]any{"cpu": "2", "memory": "8Gi", "nvidia.com/gpu": "4"},
				},
			},
		}, "status", "admission")
		_ = unstructured.SetNestedSlice(u.Object, []any{
			map[string]any{"type": "QuotaReserved", "status": "True", "reason": "QuotaReserved"},
		}, "status", "conditions")
		_ = unstructured.SetNestedSlice(u.Object, []any{
			map[string]any{"name": "prov-check", "state": "Pending", "message": "waiting for provisioning"},
		}, "status", "admissionChecks")
	})

	// 4. AdmissionCheck Rejected — spec.active is still true, NOT deactivated -> Rejected bucket ONLY!
	wCheckRejected := testKueueWorkload("ml", "d-check-rejected", "gpu-lq", func(u *unstructured.Unstructured) {
		_ = unstructured.SetNestedSlice(u.Object, []any{
			map[string]any{"type": "QuotaReserved", "status": "False", "reason": "Pending"},
		}, "status", "conditions")
		_ = unstructured.SetNestedSlice(u.Object, []any{
			map[string]any{"name": "prov-check", "state": "Rejected", "message": "provisioning request failed"},
		}, "status", "admissionChecks")
	})

	// 5. Deactivated manually (spec.active=false) -> Deactivated bucket ONLY!
	wDeactivatedManual := testKueueWorkload("ml", "e-deactivated-manual", "gpu-lq", func(u *unstructured.Unstructured) {
		_ = unstructured.SetNestedField(u.Object, false, "spec", "active")
	})

	// 6. Deactivated by Kueue (spec.active=false + Evicted DeactivatedDueToAdmissionCheck) -> Deactivated bucket!
	wDeactivatedKueue := testKueueWorkload("ml", "f-deactivated-kueue", "gpu-lq", func(u *unstructured.Unstructured) {
		_ = unstructured.SetNestedField(u.Object, false, "spec", "active")
		_ = unstructured.SetNestedSlice(u.Object, []any{
			map[string]any{
				"type":    "Evicted",
				"status":  "True",
				"reason":  "DeactivatedDueToAdmissionCheck",
				"message": "deactivated due to rejected check",
			},
		}, "status", "conditions")
	})

	// 7. Admitted Workload (JobSet) with 1 Pending Pod (4 GPUs) and 1 Running Pod (4 GPUs), reserving 8 GPUs total.
	isController := true
	wAdmittedJobSet := testKueueWorkload("ml", "g-admitted-jobset", "gpu-lq", func(u *unstructured.Unstructured) {
		u.SetOwnerReferences([]metav1.OwnerReference{{
			APIVersion: "jobset.x-k8s.io/v1alpha2",
			Kind:       "JobSet",
			Name:       "atlas-pretrain",
			UID:        types.UID("js-uid-1"),
			Controller: &isController,
		}})
		_ = unstructured.SetNestedMap(u.Object, map[string]any{
			"clusterQueue": "cq-gpu",
			"podSetAssignments": []any{
				map[string]any{
					"name":          "workers",
					"count":         int64(2),
					"resourceUsage": map[string]any{"cpu": "4", "memory": "16Gi", "nvidia.com/gpu": "8"},
				},
			},
		}, "status", "admission")
		_ = unstructured.SetNestedSlice(u.Object, []any{
			map[string]any{"type": "QuotaReserved", "status": "True", "reason": "QuotaReserved"},
			map[string]any{"type": "Admitted", "status": "True", "reason": "Admitted"},
			map[string]any{"type": "PodsReady", "status": "False", "reason": "WaitForStart", "message": "waiting for pods"},
		}, "status", "conditions")
	})

	// 8. Admitted Workload whose Pods are all Running -> should NOT appear in AdmittedWithPendingPods!
	wAdmittedRunning := testKueueWorkload("ml", "h-admitted-running", "gpu-lq", func(u *unstructured.Unstructured) {
		u.SetOwnerReferences([]metav1.OwnerReference{{
			APIVersion: "batch/v1",
			Kind:       "Job",
			Name:       "running-job",
			UID:        types.UID("job-running-uid"),
			Controller: &isController,
		}})
		_ = unstructured.SetNestedSlice(u.Object, []any{
			map[string]any{"type": "QuotaReserved", "status": "True", "reason": "QuotaReserved"},
			map[string]any{"type": "Admitted", "status": "True", "reason": "Admitted"},
		}, "status", "conditions")
	})

	// 9. Excluded: Finished, Deleting, Variant, and queueName="" Workloads.
	wFinished := testKueueWorkload("ml", "i-finished", "gpu-lq", func(u *unstructured.Unstructured) {
		_ = unstructured.SetNestedSlice(u.Object, []any{
			map[string]any{"type": "Finished", "status": "True", "reason": "Succeeded"},
		}, "status", "conditions")
	})
	wDeleting := testKueueWorkload("ml", "j-deleting", "gpu-lq", func(u *unstructured.Unstructured) {
		ts := metav1.NewTime(now)
		u.SetDeletionTimestamp(&ts)
	})
	wVariant := testKueueWorkload("ml", "k-variant", "gpu-lq", func(u *unstructured.Unstructured) {
		u.SetOwnerReferences([]metav1.OwnerReference{{
			APIVersion: "kueue.x-k8s.io/v1beta2",
			Kind:       "Workload",
			Name:       "parent-wl",
			UID:        types.UID("parent-uid"),
			Controller: &isController,
		}})
	})
	wNoQueue := testKueueWorkload("ml", "l-no-queue", "", nil)

	// Pods: 1 Pending Pod belonging to JobSet atlas-pretrain (via Job -> ResolvePodOwners), 1 Running Pod, 1 gated Pod.
	pendingJobSetPod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: "ml",
			Name:      "atlas-pretrain-workers-0-0",
			UID:       "pod-pending-1",
			OwnerReferences: []metav1.OwnerReference{{
				APIVersion: "batch/v1",
				Kind:       "Job",
				Name:       "atlas-pretrain-workers-0",
				UID:        "job-child-uid",
				Controller: &isController,
			}},
		},
		Spec: corev1.PodSpec{
			Containers: []corev1.Container{{
				Name: "trainer",
				Resources: corev1.ResourceRequirements{
					Requests: corev1.ResourceList{
						corev1.ResourceCPU:                    resource.MustParse("2"),
						corev1.ResourceMemory:                 resource.MustParse("8Gi"),
						corev1.ResourceName("nvidia.com/gpu"): resource.MustParse("4"),
					},
				},
			}},
		},
	}
	runningJobSetPod := pendingJobSetPod.DeepCopy()
	runningJobSetPod.Name = "atlas-pretrain-workers-1-0"
	runningJobSetPod.UID = "pod-running-1"
	runningJobSetPod.Spec.NodeName = "node-a100-1"

	gatedPod := pendingJobSetPod.DeepCopy()
	gatedPod.Name = "gated-pod"
	gatedPod.UID = "pod-gated-1"
	gatedPod.Spec.SchedulingGates = []corev1.PodSchedulingGate{{Name: "kueue.x-k8s.io/admission"}}

	lqs := stubLocalQueues{
		all: true,
		items: map[string]*unstructured.Unstructured{
			"ml/gpu-lq":     testLocalQueue("ml", "gpu-lq", "cq-gpu"),
			"ml/stopped-lq": testLocalQueue("ml", "stopped-lq", "cq-stopped"),
		},
	}

	got := BuildKueueAdmissionOverview(KueueAdmissionInput{
		GeneratedAt:       now,
		Workloads:         []*unstructured.Unstructured{wQuota, wStopped, wCheckPending, wCheckRejected, wDeactivatedManual, wDeactivatedKueue, wAdmittedJobSet, wAdmittedRunning, wFinished, wDeleting, wVariant, wNoQueue},
		WorkloadsCoverage: completeKueueCoverage(),
		LocalQueues:       lqs,
		Pods:              []*corev1.Pod{pendingJobSetPod, runningJobSetPod, gatedPod},
		PodsObserved:      true,
		PodsExact:         true,
		ResolvePodOwners: func(pod *corev1.Pod) ([]KueuePodOwner, bool) {
			if pod.Name == "atlas-pretrain-workers-0-0" {
				return []KueuePodOwner{{Group: "jobset.x-k8s.io", Kind: "JobSet", Namespace: "ml", Name: "atlas-pretrain", UID: types.UID("js-uid-1")}}, false
			}
			return nil, true
		},
	})

	// Verify Awaiting: 3 total (2 unreserved + 1 quota_reserved) with exact certainty.
	if got.Awaiting == nil || got.Awaiting.Certainty != capacityapi.CertaintyExact || got.Awaiting.Count != 3 || got.Awaiting.QuotaReservedCount != 1 {
		t.Fatalf("awaiting = %+v, want exact count=3 (quotaReserved=1)", got.Awaiting)
	}
	// DeclaredDemand = wQuota (8 GPU) + wStopped (2*4=8 GPU) = 16 GPU. Must NOT include wCheckPending (4 GPU) or wAdmittedJobSet (8 GPU) or rejected/deactivated!
	if got.Awaiting.DeclaredDemand == nil || got.Awaiting.DeclaredDemand.Resources["nvidia.com/gpu"] != "16" || got.Awaiting.DeclaredDemand.Certainty != capacityapi.CertaintyExact {
		t.Fatalf("awaiting.declaredDemand = %+v, want 16 GPUs exact", got.Awaiting.DeclaredDemand)
	}
	// ReservedQuota = wCheckPending (4 GPU) ONLY! Must NOT include wAdmittedJobSet!
	if got.Awaiting.ReservedQuota == nil || got.Awaiting.ReservedQuota.Resources["nvidia.com/gpu"] != "4" || got.Awaiting.ReservedQuota.Certainty != capacityapi.CertaintyExact {
		t.Fatalf("awaiting.reservedQuota = %+v, want 4 GPUs exact", got.Awaiting.ReservedQuota)
	}

	// Verify Rejected is distinct from Deactivated and Awaiting.
	if got.Rejected == nil || got.Rejected.Certainty != capacityapi.CertaintyExact || got.Rejected.Count != 1 || len(got.Rejected.Workloads) != 1 {
		t.Fatalf("rejected = %+v, want exact count=1", got.Rejected)
	}
	if got.Rejected.Workloads[0].Admission.State != resourcecontext.KueueAdmissionCheckRejected {
		t.Fatalf("rejected state = %q, want admission_check_rejected", got.Rejected.Workloads[0].Admission.State)
	}

	// Verify Deactivated has both manual (paused) and Kueue-deactivated (action_needed) cleanly separated by reason.
	if got.Deactivated == nil || got.Deactivated.Certainty != capacityapi.CertaintyExact || got.Deactivated.Count != 2 || len(got.Deactivated.ByReason) != 2 {
		t.Fatalf("deactivated = %+v, want exact count=2 across 2 reason buckets", got.Deactivated)
	}

	// Verify AdmittedWithPendingPods: 1 workload, 1 pending pod (4 GPUs), 8 GPUs reserved quota.
	if got.AdmittedWithPendingPods == nil || got.AdmittedWithPendingPods.Certainty != capacityapi.CertaintyExact || got.AdmittedWithPendingPods.WorkloadCount != 1 || got.AdmittedWithPendingPods.PendingPodCount != 1 {
		t.Fatalf("admittedWithPendingPods = %+v, want exact 1 workload / 1 pending pod", got.AdmittedWithPendingPods)
	}
	if got.AdmittedWithPendingPods.PendingPodRequests == nil || got.AdmittedWithPendingPods.PendingPodRequests.Resources["nvidia.com/gpu"] != "4" {
		t.Fatalf("admitted pendingPodRequests = %+v, want 4 GPUs", got.AdmittedWithPendingPods.PendingPodRequests)
	}
	if got.AdmittedWithPendingPods.ReservedQuota == nil || got.AdmittedWithPendingPods.ReservedQuota.Resources["nvidia.com/gpu"] != "8" {
		t.Fatalf("admitted reservedQuota = %+v, want 8 GPUs", got.AdmittedWithPendingPods.ReservedQuota)
	}
	if got.AdmittedWithPendingPods.Workloads[0].PodsReadyStatus != "False" {
		t.Fatalf("admitted podsReadyStatus = %q, want False", got.AdmittedWithPendingPods.Workloads[0].PodsReadyStatus)
	}

	// Verify Demand summary matches Overview's awaiting count and certainty identically.
	demandSummary := BuildKueueAdmissionDemandSummary(KueueAdmissionInput{
		GeneratedAt:       now,
		Workloads:         []*unstructured.Unstructured{wQuota, wStopped, wCheckPending, wCheckRejected, wDeactivatedManual, wDeactivatedKueue, wAdmittedJobSet, wAdmittedRunning, wFinished, wDeleting, wVariant, wNoQueue},
		WorkloadsCoverage: completeKueueCoverage(),
	})
	if demandSummary.Certainty != capacityapi.CertaintyExact {
		t.Fatalf("demandSummary.certainty = %q, want exact", demandSummary.Certainty)
	}
	if demandSummary.AwaitingCount == nil || *demandSummary.AwaitingCount != got.Awaiting.Count {
		t.Fatalf("demandSummary.AwaitingCount = %v, want %d", demandSummary.AwaitingCount, got.Awaiting.Count)
	}
}

func TestBuildKueueAdmissionOverviewScale500WorkloadsBounded(t *testing.T) {
	now := time.Date(2026, time.November, 4, 12, 0, 0, 0, time.UTC)
	workloads := make([]*unstructured.Unstructured, 0, 500)
	lqs := stubLocalQueues{all: true, items: map[string]*unstructured.Unstructured{}}
	for i := 0; i < 30; i++ {
		lqName := fmt.Sprintf("lq-%02d", i)
		cqName := fmt.Sprintf("cq-%02d", i)
		lqs.items["team/"+lqName] = testLocalQueue("team", lqName, cqName)
	}
	for i := 0; i < 500; i++ {
		lqName := fmt.Sprintf("lq-%02d", i%30)
		reasonMsg := "couldn't assign flavors to pod set main: insufficient unused quota for nvidia.com/gpu in flavor a100, 4 more needed"
		reason := "Pending"
		if i%5 == 0 {
			reason = "Inadmissible"
			reasonMsg = fmt.Sprintf("ClusterQueue cq-%02d is inactive", i%30)
		}
		w := testKueueWorkload("team", fmt.Sprintf("wl-%03d", i), lqName, func(u *unstructured.Unstructured) {
			_ = unstructured.SetNestedSlice(u.Object, []any{
				map[string]any{"type": "QuotaReserved", "status": "False", "reason": reason, "message": reasonMsg},
			}, "status", "conditions")
		})
		workloads = append(workloads, w)
	}

	got := BuildKueueAdmissionOverview(KueueAdmissionInput{
		GeneratedAt:       now,
		Workloads:         workloads,
		WorkloadsCoverage: completeKueueCoverage(),
		LocalQueues:       lqs,
		PodsObserved:      true,
		PodsExact:         true,
	})

	if got.Awaiting == nil || got.Awaiting.Count != 500 {
		t.Fatalf("awaiting.count = %+v, want 500", got.Awaiting)
	}
	// 500 * 4 GPUs = 2000 GPUs exact (DecimalSI formats 2000 as "2k").
	if got.Awaiting.DeclaredDemand == nil {
		t.Fatalf("declaredDemand is nil, want 2000 GPUs")
	}
	if qty := resource.MustParse(got.Awaiting.DeclaredDemand.Resources["nvidia.com/gpu"]); qty.Value() != 2000 {
		t.Fatalf("declaredDemand nvidia.com/gpu = %s (%d), want 2000", qty.String(), qty.Value())
	}
	// Workloads list bounded at 25 with exact truncation metadata.
	if len(got.Awaiting.Workloads) != 25 || !got.Awaiting.WorkloadsMeta.Truncated || got.Awaiting.WorkloadsMeta.Total != 500 || got.Awaiting.WorkloadsMeta.Returned != 25 {
		t.Fatalf("workloads bounding = len:%d meta:%+v", len(got.Awaiting.Workloads), got.Awaiting.WorkloadsMeta)
	}
	// Alphabetical deterministic ordering (wl-000 .. wl-024).
	if got.Awaiting.Workloads[0].Workload.Ref.Name != "wl-000" || got.Awaiting.Workloads[24].Workload.Ref.Name != "wl-024" {
		t.Fatalf("workloads ordering = %s .. %s, want wl-000 .. wl-024", got.Awaiting.Workloads[0].Workload.Ref.Name, got.Awaiting.Workloads[24].Workload.Ref.Name)
	}
	// Reason buckets sum to all 500 (400 insufficient_quota + 100 cluster_queue_inactive)
	// and each bucket carries top 3 queues + truncation metadata.
	if len(got.Awaiting.ByReason) != 2 || got.Awaiting.ByReason[0].Count != 400 || got.Awaiting.ByReason[1].Count != 100 {
		t.Fatalf("byReason = %+v, want 400 + 100", got.Awaiting.ByReason)
	}
	if len(got.Awaiting.ByReason[0].Queues) != 3 || !got.Awaiting.ByReason[0].QueuesMeta.Truncated || got.Awaiting.ByReason[0].QueuesMeta.Total != 24 {
		t.Fatalf("byReason[0].Queues = len:%d meta:%+v, want 3 of 24 truncated", len(got.Awaiting.ByReason[0].Queues), got.Awaiting.ByReason[0].QueuesMeta)
	}
	if len(got.Awaiting.ByReason[1].Queues) != 3 || !got.Awaiting.ByReason[1].QueuesMeta.Truncated || got.Awaiting.ByReason[1].QueuesMeta.Total != 6 {
		t.Fatalf("byReason[1].Queues = len:%d meta:%+v, want 3 of 6 truncated", len(got.Awaiting.ByReason[1].Queues), got.Awaiting.ByReason[1].QueuesMeta)
	}
}

func TestBuildKueueAdmissionOverviewCoverageAndUnavailableAreNeverZero(t *testing.T) {
	now := time.Date(2026, time.November, 4, 12, 0, 0, 0, time.UTC)

	t.Run("workloads read error omits counts", func(t *testing.T) {
		got := BuildKueueAdmissionOverview(KueueAdmissionInput{
			GeneratedAt: now,
			WorkloadsError: &resourceapi.ReadError{
				Error:     "insufficient permissions to list workloads",
				ErrorCode: readreason.UserForbidden,
			},
		})
		if got.Awaiting != nil || got.Rejected != nil || got.Deactivated != nil || got.AdmittedWithPendingPods != nil {
			t.Fatalf("expected all counts omitted under workloadsError, got %+v", got)
		}
	})

	t.Run("pods unobserved omits admittedWithPendingPods", func(t *testing.T) {
		got := BuildKueueAdmissionOverview(KueueAdmissionInput{
			GeneratedAt:       now,
			WorkloadsCoverage: completeKueueCoverage(),
			PodsObserved:      false,
		})
		if got.Awaiting == nil || got.Awaiting.Count != 0 {
			t.Fatalf("expected exact 0 awaiting when workloads observed, got %+v", got.Awaiting)
		}
		if got.AdmittedWithPendingPods != nil {
			t.Fatalf("admittedWithPendingPods must be omitted when pods are unobserved: %+v", got.AdmittedWithPendingPods)
		}
	})

	t.Run("partial coverage marks demand lower_bound and unresolved localqueues stay grouped", func(t *testing.T) {
		w := testKueueWorkload("team-a", "wl-1", "gpu-lq", func(u *unstructured.Unstructured) {
			_ = unstructured.SetNestedSlice(u.Object, []any{
				map[string]any{"type": "QuotaReserved", "status": "False", "reason": "WaitingForQuota", "message": "waiting"},
			}, "status", "conditions")
		})
		partialCov := &resourceapi.Coverage{
			Status: resourceapi.CoveragePartial,
			Scope:  resourceapi.Scope{Type: resourceapi.ScopeAllNamespaces},
			Read:   &resourceapi.Scope{Type: resourceapi.ScopeNamespaces, Namespaces: resourceapi.Names([]string{"team-a"}, resourceapi.RESTSetLimit)},
			Gaps:   []resourceapi.Gap{{Code: readreason.UserForbidden, Namespaces: resourceapi.Names([]string{"team-b"}, resourceapi.RESTSetLimit)}},
		}
		got := BuildKueueAdmissionOverview(KueueAdmissionInput{
			GeneratedAt:          now,
			Workloads:            []*unstructured.Unstructured{w},
			WorkloadsCoverage:    partialCov,
			LocalQueues:          nil,
			SubmissionUnresolved: resourceapi.Names([]string{"team-a"}, resourceapi.RESTSetLimit),
			PodsObserved:         true,
			PodsExact:            false,
		})
		if got.Awaiting == nil || got.Awaiting.DeclaredDemand == nil || got.Awaiting.DeclaredDemand.Certainty != capacityapi.CertaintyLowerBound {
			t.Fatalf("partial coverage declaredDemand = %+v, want lower_bound", got.Awaiting)
		}
		if len(got.Awaiting.Workloads) != 1 || !got.Awaiting.Workloads[0].ClusterQueueUnresolved || got.Awaiting.Workloads[0].ClusterQueue != nil {
			t.Fatalf("unresolved localqueue workload = %+v", got.Awaiting.Workloads)
		}
		if len(got.Awaiting.ByReason) != 1 || len(got.Awaiting.ByReason[0].Queues) != 1 || got.Awaiting.ByReason[0].Queues[0].Ref.Kind != "LocalQueue" {
			t.Fatalf("unresolved reason queue ref = %+v", got.Awaiting.ByReason)
		}
	})

	t.Run("limits-only GPU podSet template and AdmissionGated workload", func(t *testing.T) {
		w := &unstructured.Unstructured{
			Object: map[string]any{
				"apiVersion": "kueue.x-k8s.io/v1beta2",
				"kind":       "Workload",
				"metadata": map[string]any{
					"name":      "wl-limits-only-gated",
					"namespace": "ml",
					"uid":       "uid-limits-only",
					"annotations": map[string]any{
						"kueue.x-k8s.io/admission-gated-by": "external.example.io/gate",
					},
				},
				"spec": map[string]any{
					"queueName": "gpu-lq",
					"podSets": []any{
						map[string]any{
							"name":  "workers",
							"count": int64(2),
							"template": map[string]any{
								"spec": map[string]any{
									"containers": []any{
										map[string]any{
											"name": "trainer",
											"resources": map[string]any{
												"limits": map[string]any{
													"nvidia.com/gpu": "4",
												},
											},
										},
									},
								},
							},
						},
					},
				},
				"status": map[string]any{
					"conditions": []any{
						map[string]any{
							"type":    "QuotaReserved",
							"status":  "False",
							"reason":  "AdmissionGated",
							"message": "Admission is gated by: external.example.io/gate",
						},
					},
				},
			},
		}
		got := BuildKueueAdmissionOverview(KueueAdmissionInput{
			GeneratedAt:       now,
			Workloads:         []*unstructured.Unstructured{w},
			WorkloadsCoverage: completeKueueCoverage(),
			LocalQueues:       stubLocalQueues{all: true, items: map[string]*unstructured.Unstructured{"ml/gpu-lq": testLocalQueue("ml", "gpu-lq", "cq-gpu")}},
			PodsObserved:      true,
			PodsExact:         true,
		})
		if got.Awaiting == nil || got.Awaiting.Count != 1 {
			t.Fatalf("awaiting = %+v, want count=1", got.Awaiting)
		}
		if got.Awaiting.DeclaredDemand == nil || got.Awaiting.DeclaredDemand.Resources["nvidia.com/gpu"] != "8" {
			t.Fatalf("limits-only declaredDemand = %+v, want 8 nvidia.com/gpu (2 replicas x 4 GPU limit)", got.Awaiting.DeclaredDemand)
		}
		if len(got.Awaiting.ByReason) != 1 || got.Awaiting.ByReason[0].State != resourcecontext.KueueAdmissionAdmissionGated {
			t.Fatalf("byReason = %+v, want admission_gated", got.Awaiting.ByReason)
		}
	})
}

func TestBuildKueueAdmissionOverviewEdgeCasesFromCrossReview(t *testing.T) {
	now := time.Date(2026, time.November, 4, 12, 0, 0, 0, time.UTC)
	lqs := stubLocalQueues{
		all:   true,
		items: map[string]*unstructured.Unstructured{"ml/gpu-lq": testLocalQueue("ml", "gpu-lq", "cq-gpu")},
	}

	t.Run("rejected check with QuotaReserved=True and stale Evicted=True stays in Rejected without inheriting eviction staleness", func(t *testing.T) {
		w := testKueueWorkload("ml", "evicted-rejected", "gpu-lq", func(u *unstructured.Unstructured) {
			u.SetGeneration(3)
			_ = unstructured.SetNestedMap(u.Object, map[string]any{
				"clusterQueue": "cq-gpu",
				"podSetAssignments": []any{
					map[string]any{
						"name":          "main",
						"count":         int64(1),
						"resourceUsage": map[string]any{"nvidia.com/gpu": "4"},
					},
				},
			}, "status", "admission")
			_ = unstructured.SetNestedSlice(u.Object, []any{
				map[string]any{"type": "QuotaReserved", "status": "True", "reason": "QuotaReserved", "observedGeneration": int64(3)},
				map[string]any{"type": "Evicted", "status": "True", "reason": "Preempted", "message": "evicted while check failed", "observedGeneration": int64(1)},
			}, "status", "conditions")
			_ = unstructured.SetNestedSlice(u.Object, []any{
				map[string]any{"name": "prov", "state": "Rejected", "message": "provisioning request failed"},
			}, "status", "admissionChecks")
		})
		got := BuildKueueAdmissionOverview(KueueAdmissionInput{
			GeneratedAt:       now,
			Workloads:         []*unstructured.Unstructured{w},
			WorkloadsCoverage: completeKueueCoverage(),
			LocalQueues:       lqs,
			PodsObserved:      true,
			PodsExact:         true,
		})
		if got.Awaiting == nil || got.Awaiting.Count != 0 || got.Awaiting.ReservedQuota != nil {
			t.Fatalf("rejected+evicted workload leaked into awaiting: %+v", got.Awaiting)
		}
		if got.Rejected == nil || got.Rejected.Count != 1 || got.Rejected.Workloads[0].Admission.State != resourcecontext.KueueAdmissionCheckRejected {
			t.Fatalf("expected rejected count=1 with admission_check_rejected, got %+v", got.Rejected)
		}
		if got.Rejected.Workloads[0].Admission.Stale {
			t.Fatalf("current rejected check must not inherit Stale=true from stale Evicted condition: %+v", got.Rejected.Workloads[0].Admission)
		}
		demand := BuildKueueAdmissionDemandSummary(KueueAdmissionInput{
			GeneratedAt:       now,
			Workloads:         []*unstructured.Unstructured{w},
			WorkloadsCoverage: completeKueueCoverage(),
		})
		if demand.AwaitingCount == nil || *demand.AwaitingCount != 0 {
			t.Fatalf("demand awaitingCount = %v, want 0", demand.AwaitingCount)
		}
	})

	t.Run("recreated Pod or Job with different UID is never joined to old admitted Workload", func(t *testing.T) {
		isController := true
		oldAdmittedPodWL := testKueueWorkload("ml", "old-pod-wl", "gpu-lq", func(u *unstructured.Unstructured) {
			u.SetOwnerReferences([]metav1.OwnerReference{{
				APIVersion: "v1",
				Kind:       "Pod",
				Name:       "same-pod",
				UID:        types.UID("pod-uid-old"),
				Controller: &isController,
			}})
			_ = unstructured.SetNestedSlice(u.Object, []any{
				map[string]any{"type": "QuotaReserved", "status": "True"},
				map[string]any{"type": "Admitted", "status": "True"},
			}, "status", "conditions")
		})
		oldAdmittedJobWL := testKueueWorkload("ml", "old-job-wl", "gpu-lq", func(u *unstructured.Unstructured) {
			u.SetOwnerReferences([]metav1.OwnerReference{{
				APIVersion: "batch/v1",
				Kind:       "Job",
				Name:       "same-job",
				UID:        types.UID("job-uid-old"),
				Controller: &isController,
			}})
			_ = unstructured.SetNestedSlice(u.Object, []any{
				map[string]any{"type": "QuotaReserved", "status": "True"},
				map[string]any{"type": "Admitted", "status": "True"},
			}, "status", "conditions")
		})
		newPod := &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Namespace: "ml", Name: "same-pod", UID: types.UID("pod-uid-new")},
		}
		newJobPod := &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{
				Namespace: "ml",
				Name:      "same-job-abc",
				UID:       types.UID("job-pod-uid-new"),
				OwnerReferences: []metav1.OwnerReference{{
					APIVersion: "batch/v1",
					Kind:       "Job",
					Name:       "same-job",
					UID:        types.UID("job-uid-new"),
					Controller: &isController,
				}},
			},
		}
		got := BuildKueueAdmissionOverview(KueueAdmissionInput{
			GeneratedAt:       now,
			Workloads:         []*unstructured.Unstructured{oldAdmittedPodWL, oldAdmittedJobWL},
			WorkloadsCoverage: completeKueueCoverage(),
			LocalQueues:       lqs,
			Pods:              []*corev1.Pod{newPod, newJobPod},
			PodsObserved:      true,
			PodsExact:         true,
		})
		if got.AdmittedWithPendingPods == nil || got.AdmittedWithPendingPods.WorkloadCount != 0 || got.AdmittedWithPendingPods.PendingPodCount != 0 {
			t.Fatalf("recreated pod/job with different UID must not join old workload: %+v", got.AdmittedWithPendingPods)
		}
	})

	t.Run("incomplete pod owner resolution downgrades admitted certainty to lower_bound", func(t *testing.T) {
		isController := true
		admittedWL := testKueueWorkload("ml", "admitted-app", "gpu-lq", func(u *unstructured.Unstructured) {
			u.SetOwnerReferences([]metav1.OwnerReference{{
				APIVersion: "workload.codeflare.dev/v1beta2",
				Kind:       "AppWrapper",
				Name:       "aw-1",
				UID:        types.UID("aw-uid-1"),
				Controller: &isController,
			}})
			_ = unstructured.SetNestedSlice(u.Object, []any{
				map[string]any{"type": "QuotaReserved", "status": "True"},
				map[string]any{"type": "Admitted", "status": "True"},
			}, "status", "conditions")
		})
		pod := &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{
				Namespace: "ml",
				Name:      "deploy-rs-pod",
				UID:       types.UID("pod-uid-partial"),
				OwnerReferences: []metav1.OwnerReference{{
					APIVersion: "apps/v1",
					Kind:       "ReplicaSet",
					Name:       "deploy-rs",
					UID:        types.UID("rs-uid-1"),
					Controller: &isController,
				}},
			},
		}
		got := BuildKueueAdmissionOverview(KueueAdmissionInput{
			GeneratedAt:       now,
			Workloads:         []*unstructured.Unstructured{admittedWL},
			WorkloadsCoverage: completeKueueCoverage(),
			LocalQueues:       lqs,
			Pods:              []*corev1.Pod{pod},
			PodsObserved:      true,
			PodsExact:         true,
			ResolvePodOwners: func(*corev1.Pod) ([]KueuePodOwner, bool) {
				// Deployment hop was denied/unavailable -> chainComplete=false.
				return []KueuePodOwner{{Group: "apps", Kind: "Deployment", Namespace: "ml", Name: "my-deploy", UID: types.UID("deploy-uid-1")}}, false
			},
		})
		if got.AdmittedWithPendingPods == nil || got.AdmittedWithPendingPods.Certainty != capacityapi.CertaintyLowerBound {
			t.Fatalf("expected lower_bound certainty under incomplete owner chain, got %+v", got.AdmittedWithPendingPods)
		}
	})

	t.Run("reason bucket marks lower_bound when one workload lacks spec.podSets and sampleMessage is deterministic", func(t *testing.T) {
		wUnknown := testKueueWorkload("ml", "a-unknown-podsets", "gpu-lq", func(u *unstructured.Unstructured) {
			unstructured.RemoveNestedField(u.Object, "spec", "podSets")
			_ = unstructured.SetNestedSlice(u.Object, []any{
				map[string]any{"type": "QuotaReserved", "status": "False", "reason": "Pending", "message": "insufficient unused quota (from a)"},
			}, "status", "conditions")
		})
		wKnown := testKueueWorkload("ml", "b-known-podsets", "gpu-lq", func(u *unstructured.Unstructured) {
			_ = unstructured.SetNestedSlice(u.Object, []any{
				map[string]any{"type": "QuotaReserved", "status": "False", "reason": "Pending", "message": "insufficient unused quota (from b)"},
			}, "status", "conditions")
		})
		got1 := BuildKueueAdmissionOverview(KueueAdmissionInput{
			GeneratedAt:       now,
			Workloads:         []*unstructured.Unstructured{wKnown, wUnknown},
			WorkloadsCoverage: completeKueueCoverage(),
			LocalQueues:       lqs,
		})
		got2 := BuildKueueAdmissionOverview(KueueAdmissionInput{
			GeneratedAt:       now,
			Workloads:         []*unstructured.Unstructured{wUnknown, wKnown},
			WorkloadsCoverage: completeKueueCoverage(),
			LocalQueues:       lqs,
		})
		if len(got1.Awaiting.ByReason) != 1 || got1.Awaiting.ByReason[0].DeclaredDemand == nil || got1.Awaiting.ByReason[0].DeclaredDemand.Certainty != capacityapi.CertaintyLowerBound {
			t.Fatalf("reason bucket declaredDemand must be lower_bound when one workload lacks podSets: %+v", got1.Awaiting.ByReason)
		}
		if got1.Awaiting.ByReason[0].SampleMessage != got2.Awaiting.ByReason[0].SampleMessage || got1.Awaiting.ByReason[0].SampleMessage != "insufficient unused quota (from a)" {
			t.Fatalf("sampleMessage must be deterministic across input orders: %q vs %q", got1.Awaiting.ByReason[0].SampleMessage, got2.Awaiting.ByReason[0].SampleMessage)
		}
	})

	t.Run("unfollowed CRD chain like RayCluster->RayJob lowers admitted certainty instead of claiming exact zero", func(t *testing.T) {
		isController := true
		admittedRayJob := testKueueWorkload("ml", "rayjob-wl", "gpu-lq", func(u *unstructured.Unstructured) {
			u.SetOwnerReferences([]metav1.OwnerReference{{
				APIVersion: "ray.io/v1",
				Kind:       "RayJob",
				Name:       "my-rayjob",
				UID:        types.UID("rayjob-uid-1"),
				Controller: &isController,
			}})
			_ = unstructured.SetNestedSlice(u.Object, []any{
				map[string]any{"type": "QuotaReserved", "status": "True"},
				map[string]any{"type": "Admitted", "status": "True"},
			}, "status", "conditions")
		})
		rayWorkerPod := &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{
				Namespace: "ml",
				Name:      "my-raycluster-worker-0",
				UID:       types.UID("ray-pod-uid-1"),
				OwnerReferences: []metav1.OwnerReference{{
					APIVersion: "ray.io/v1",
					Kind:       "RayCluster",
					Name:       "my-raycluster",
					UID:        types.UID("raycluster-uid-1"),
					Controller: &isController,
				}},
			},
		}
		got := BuildKueueAdmissionOverview(KueueAdmissionInput{
			GeneratedAt:       now,
			Workloads:         []*unstructured.Unstructured{admittedRayJob},
			WorkloadsCoverage: completeKueueCoverage(),
			LocalQueues:       lqs,
			Pods:              []*corev1.Pod{rayWorkerPod},
			PodsObserved:      true,
			PodsExact:         true,
			ResolvePodOwners: func(pod *corev1.Pod) ([]KueuePodOwner, bool) {
				// Simulates kueuePodOwnerResolver returning (nil, false) for unfollowed RayCluster.
				return nil, false
			},
		})
		if got.AdmittedWithPendingPods == nil || got.AdmittedWithPendingPods.Certainty != capacityapi.CertaintyLowerBound {
			t.Fatalf("unfollowed RayCluster->RayJob chain must downgrade certainty to lower_bound, got %+v", got.AdmittedWithPendingPods)
		}
	})

	t.Run("conflicting job-uid label never overrides authoritative controller OwnerReference UID", func(t *testing.T) {
		isController := true
		wl := testKueueWorkload("ml", "wl-conflict", "gpu-lq", func(u *unstructured.Unstructured) {
			u.SetOwnerReferences([]metav1.OwnerReference{{
				APIVersion: "batch/v1",
				Kind:       "Job",
				Name:       "job-a",
				UID:        types.UID("job-uid-a"),
				Controller: &isController,
			}})
			u.SetLabels(map[string]string{"kueue.x-k8s.io/job-uid": "job-uid-b"})
			_ = unstructured.SetNestedSlice(u.Object, []any{
				map[string]any{"type": "QuotaReserved", "status": "True"},
				map[string]any{"type": "Admitted", "status": "True"},
			}, "status", "conditions")
		})
		podFromJobB := &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{
				Namespace: "ml",
				Name:      "job-b-pod",
				UID:       types.UID("pod-b-uid"),
				OwnerReferences: []metav1.OwnerReference{{
					APIVersion: "batch/v1",
					Kind:       "Job",
					Name:       "job-b",
					UID:        types.UID("job-uid-b"),
					Controller: &isController,
				}},
			},
		}
		got := BuildKueueAdmissionOverview(KueueAdmissionInput{
			GeneratedAt:       now,
			Workloads:         []*unstructured.Unstructured{wl},
			WorkloadsCoverage: completeKueueCoverage(),
			LocalQueues:       lqs,
			Pods:              []*corev1.Pod{podFromJobB},
			PodsObserved:      true,
			PodsExact:         true,
		})
		if got.AdmittedWithPendingPods.WorkloadCount != 0 {
			t.Fatalf("conflicting job-uid label must not match Pod from job-b: %+v", got.AdmittedWithPendingPods)
		}
	})

	t.Run("omitted sibling resourceUsage preserves GPUs and reclaimablePods scales reserved usage", func(t *testing.T) {
		isController := true
		wMultiPodSet := testKueueWorkload("ml", "a-multi-podset", "gpu-lq", func(u *unstructured.Unstructured) {
			_ = unstructured.SetNestedMap(u.Object, map[string]any{
				"clusterQueue": "cq-gpu",
				"podSetAssignments": []any{
					map[string]any{"name": "head", "count": int64(1)}, // no flavored resources -> omitted resourceUsage
					map[string]any{"name": "workers", "count": int64(4), "resourceUsage": map[string]any{"nvidia.com/gpu": "4"}},
				},
			}, "status", "admission")
			_ = unstructured.SetNestedSlice(u.Object, []any{
				map[string]any{"type": "QuotaReserved", "status": "True"},
			}, "status", "conditions")
			_ = unstructured.SetNestedSlice(u.Object, []any{
				map[string]any{"name": "prov", "state": "Pending"},
			}, "status", "admissionChecks")
		})
		wReclaimed := testKueueWorkload("ml", "b-reclaimed", "gpu-lq", func(u *unstructured.Unstructured) {
			u.SetOwnerReferences([]metav1.OwnerReference{{
				APIVersion: "batch/v1",
				Kind:       "Job",
				Name:       "reclaim-job",
				UID:        types.UID("reclaim-job-uid"),
				Controller: &isController,
			}})
			_ = unstructured.SetNestedSlice(u.Object, []any{
				map[string]any{"name": "workers", "count": int64(8)},
			}, "spec", "podSets")
			_ = unstructured.SetNestedMap(u.Object, map[string]any{
				"clusterQueue": "cq-gpu",
				"podSetAssignments": []any{
					map[string]any{"name": "workers", "count": int64(8), "resourceUsage": map[string]any{"nvidia.com/gpu": "8"}},
				},
			}, "status", "admission")
			_ = unstructured.SetNestedSlice(u.Object, []any{
				map[string]any{"name": "workers", "count": int64(6)},
			}, "status", "reclaimablePods")
			_ = unstructured.SetNestedSlice(u.Object, []any{
				map[string]any{"type": "QuotaReserved", "status": "True"},
				map[string]any{"type": "Admitted", "status": "True"},
			}, "status", "conditions")
		})
		pendingPod := &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{
				Namespace: "ml",
				Name:      "reclaim-job-7",
				UID:       types.UID("reclaim-pod-uid"),
				OwnerReferences: []metav1.OwnerReference{{
					APIVersion: "batch/v1",
					Kind:       "Job",
					Name:       "reclaim-job",
					UID:        types.UID("reclaim-job-uid"),
					Controller: &isController,
				}},
			},
		}
		got := BuildKueueAdmissionOverview(KueueAdmissionInput{
			GeneratedAt:       now,
			Workloads:         []*unstructured.Unstructured{wMultiPodSet, wReclaimed},
			WorkloadsCoverage: completeKueueCoverage(),
			LocalQueues:       lqs,
			Pods:              []*corev1.Pod{pendingPod},
			PodsObserved:      true,
			PodsExact:         true,
		})
		if got.Awaiting.ReservedQuota == nil || got.Awaiting.ReservedQuota.Resources["nvidia.com/gpu"] != "4" || got.Awaiting.ReservedQuota.Certainty != capacityapi.CertaintyExact {
			t.Fatalf("omitted sibling resourceUsage dropped GPUs: %+v", got.Awaiting.ReservedQuota)
		}
		if got.AdmittedWithPendingPods.ReservedQuota == nil || got.AdmittedWithPendingPods.ReservedQuota.Resources["nvidia.com/gpu"] != "2" || got.AdmittedWithPendingPods.ReservedQuota.Certainty != capacityapi.CertaintyExact {
			t.Fatalf("reclaimablePods should reduce 8 GPUs (6/8 reclaimed) to 2 GPUs exact: %+v", got.AdmittedWithPendingPods.ReservedQuota)
		}
	})

	t.Run("partial admission + reclaimablePods keeps full admitted usage until post-reclaim spec count drops below admitted count, and omitted assignment count defaults to spec count", func(t *testing.T) {
		// Case A: spec.count=10, admitted=6, reclaimable=2 -> postReclaimSpec=8 >= 6 -> stays 6 GPUs exact.
		wPartialAbove := testKueueWorkload("ml", "a-partial-above", "gpu-lq", func(u *unstructured.Unstructured) {
			_ = unstructured.SetNestedSlice(u.Object, []any{
				map[string]any{"name": "workers", "count": int64(10)},
			}, "spec", "podSets")
			_ = unstructured.SetNestedMap(u.Object, map[string]any{
				"clusterQueue": "cq-gpu",
				"podSetAssignments": []any{
					map[string]any{"name": "workers", "count": int64(6), "resourceUsage": map[string]any{"nvidia.com/gpu": "6"}},
				},
			}, "status", "admission")
			_ = unstructured.SetNestedSlice(u.Object, []any{
				map[string]any{"name": "workers", "count": int64(2)},
			}, "status", "reclaimablePods")
			_ = unstructured.SetNestedSlice(u.Object, []any{
				map[string]any{"type": "QuotaReserved", "status": "True"},
			}, "status", "conditions")
			_ = unstructured.SetNestedSlice(u.Object, []any{
				map[string]any{"name": "prov", "state": "Pending"},
			}, "status", "admissionChecks")
		})
		// Case B: spec.count=10, admitted=6, reclaimable=6 -> postReclaimSpec=4 < 6 -> scales to 4 GPUs exact.
		wPartialBelow := testKueueWorkload("ml", "b-partial-below", "gpu-lq", func(u *unstructured.Unstructured) {
			_ = unstructured.SetNestedSlice(u.Object, []any{
				map[string]any{"name": "workers", "count": int64(10)},
			}, "spec", "podSets")
			_ = unstructured.SetNestedMap(u.Object, map[string]any{
				"clusterQueue": "cq-gpu",
				"podSetAssignments": []any{
					map[string]any{"name": "workers", "count": int64(6), "resourceUsage": map[string]any{"nvidia.com/gpu": "6"}},
				},
			}, "status", "admission")
			_ = unstructured.SetNestedSlice(u.Object, []any{
				map[string]any{"name": "workers", "count": int64(6)},
			}, "status", "reclaimablePods")
			_ = unstructured.SetNestedSlice(u.Object, []any{
				map[string]any{"type": "QuotaReserved", "status": "True"},
			}, "status", "conditions")
			_ = unstructured.SetNestedSlice(u.Object, []any{
				map[string]any{"name": "prov", "state": "Pending"},
			}, "status", "admissionChecks")
		})
		// Case C: omitted assignment.count defaults to spec.podSets[].count (=8), reclaimable=2 -> 6 GPUs exact.
		wOmittedCount := testKueueWorkload("ml", "c-omitted-count", "gpu-lq", func(u *unstructured.Unstructured) {
			_ = unstructured.SetNestedSlice(u.Object, []any{
				map[string]any{"name": "workers", "count": int64(8)},
			}, "spec", "podSets")
			_ = unstructured.SetNestedMap(u.Object, map[string]any{
				"clusterQueue": "cq-gpu",
				"podSetAssignments": []any{
					map[string]any{"name": "workers", "resourceUsage": map[string]any{"nvidia.com/gpu": "8"}},
				},
			}, "status", "admission")
			_ = unstructured.SetNestedSlice(u.Object, []any{
				map[string]any{"name": "workers", "count": int64(2)},
			}, "status", "reclaimablePods")
			_ = unstructured.SetNestedSlice(u.Object, []any{
				map[string]any{"type": "QuotaReserved", "status": "True"},
			}, "status", "conditions")
			_ = unstructured.SetNestedSlice(u.Object, []any{
				map[string]any{"name": "prov", "state": "Pending"},
			}, "status", "admissionChecks")
		})

		got := BuildKueueAdmissionOverview(KueueAdmissionInput{
			GeneratedAt:       now,
			Workloads:         []*unstructured.Unstructured{wPartialAbove, wPartialBelow, wOmittedCount},
			WorkloadsCoverage: completeKueueCoverage(),
			LocalQueues:       lqs,
		})
		// 6 + 4 + 6 = 16 GPUs exact.
		if got.Awaiting == nil || got.Awaiting.ReservedQuota == nil || got.Awaiting.ReservedQuota.Resources["nvidia.com/gpu"] != "16" || got.Awaiting.ReservedQuota.Certainty != capacityapi.CertaintyExact {
			t.Fatalf("partial admission + omitted count reservedQuota = %+v, want 16 GPUs exact", got.Awaiting.ReservedQuota)
		}
		if len(got.Awaiting.Workloads) != 3 {
			t.Fatalf("expected 3 awaiting workloads, got %d", len(got.Awaiting.Workloads))
		}
		wantPerWL := map[string]string{
			"a-partial-above": "6",
			"b-partial-below": "4",
			"c-omitted-count": "6",
		}
		for _, wl := range got.Awaiting.Workloads {
			want := wantPerWL[wl.Workload.Ref.Name]
			if wl.ReservedQuota == nil || wl.ReservedQuota.Resources["nvidia.com/gpu"] != want || wl.ReservedQuota.Certainty != capacityapi.CertaintyExact {
				t.Fatalf("workload %s reservedQuota = %+v, want %s GPUs exact", wl.Workload.Ref.Name, wl.ReservedQuota, want)
			}
		}
	})

	t.Run("multi-hop Pod->RS->Deployment->AppWrapper matches and unrelated namespaces never invoke ResolvePodOwners", func(t *testing.T) {
		isController := true
		admittedAW := testKueueWorkload("ml", "aw-wl", "gpu-lq", func(u *unstructured.Unstructured) {
			u.SetOwnerReferences([]metav1.OwnerReference{{
				APIVersion: "workload.codeflare.dev/v1beta2",
				Kind:       "AppWrapper",
				Name:       "my-aw",
				UID:        types.UID("aw-uid-1"),
				Controller: &isController,
			}})
			_ = unstructured.SetNestedSlice(u.Object, []any{
				map[string]any{"type": "QuotaReserved", "status": "True"},
				map[string]any{"type": "Admitted", "status": "True"},
			}, "status", "conditions")
		})
		awPod := &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{
				Namespace: "ml",
				Name:      "my-deploy-rs-abc",
				UID:       types.UID("aw-pod-1"),
				OwnerReferences: []metav1.OwnerReference{{
					APIVersion: "apps/v1",
					Kind:       "ReplicaSet",
					Name:       "my-deploy-rs",
					UID:        types.UID("rs-uid-1"),
					Controller: &isController,
				}},
			},
		}
		unrelatedNsPod := &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{
				Namespace: "other-ns",
				Name:      "other-rs-xyz",
				UID:       types.UID("other-pod-1"),
				OwnerReferences: []metav1.OwnerReference{{
					APIVersion: "apps/v1",
					Kind:       "ReplicaSet",
					Name:       "other-rs",
					UID:        types.UID("other-rs-uid"),
					Controller: &isController,
				}},
			},
		}
		var resolvedPods []string
		got := BuildKueueAdmissionOverview(KueueAdmissionInput{
			GeneratedAt:       now,
			Workloads:         []*unstructured.Unstructured{admittedAW},
			WorkloadsCoverage: completeKueueCoverage(),
			LocalQueues:       lqs,
			Pods:              []*corev1.Pod{awPod, unrelatedNsPod},
			PodsObserved:      true,
			PodsExact:         true,
			ResolvePodOwners: func(pod *corev1.Pod) ([]KueuePodOwner, bool) {
				resolvedPods = append(resolvedPods, pod.Namespace+"/"+pod.Name)
				return []KueuePodOwner{
					{Group: "apps", Kind: "Deployment", Namespace: "ml", Name: "my-deploy", UID: types.UID("deploy-uid-1")},
					{Group: "workload.codeflare.dev", Kind: "AppWrapper", Namespace: "ml", Name: "my-aw", UID: types.UID("aw-uid-1")},
				}, false
			},
		})
		if len(resolvedPods) != 1 || resolvedPods[0] != "ml/my-deploy-rs-abc" {
			t.Fatalf("ResolvePodOwners called for %v, want only [ml/my-deploy-rs-abc]", resolvedPods)
		}
		if got.AdmittedWithPendingPods == nil || got.AdmittedWithPendingPods.WorkloadCount != 1 || got.AdmittedWithPendingPods.PendingPodCount != 1 || got.AdmittedWithPendingPods.Certainty != capacityapi.CertaintyExact {
			t.Fatalf("multi-hop AppWrapper join = %+v, want 1 workload / 1 pod exact", got.AdmittedWithPendingPods)
		}
	})

	t.Run("stale controller evidence after queue move stays separated with Stale=true and omits newly-edited ClusterQueue", func(t *testing.T) {
		lqsTwo := stubLocalQueues{
			all: true,
			items: map[string]*unstructured.Unstructured{
				"ml/new-lq": testLocalQueue("ml", "new-lq", "cq-new"),
				"ml/gpu-lq": testLocalQueue("ml", "gpu-lq", "cq-gpu"),
			},
		}
		wStale := testKueueWorkload("ml", "moved-wl", "new-lq", func(u *unstructured.Unstructured) {
			u.SetGeneration(2)
			_ = unstructured.SetNestedSlice(u.Object, []any{
				map[string]any{
					"type":               "QuotaReserved",
					"status":             "False",
					"reason":             "Pending",
					"message":            "insufficient unused quota in old queue",
					"observedGeneration": int64(1),
				},
			}, "status", "conditions")
		})
		wFresh := testKueueWorkload("ml", "fresh-wl", "gpu-lq", func(u *unstructured.Unstructured) {
			u.SetGeneration(2)
			_ = unstructured.SetNestedSlice(u.Object, []any{
				map[string]any{
					"type":               "QuotaReserved",
					"status":             "False",
					"reason":             "Pending",
					"message":            "insufficient unused quota in cq-gpu",
					"observedGeneration": int64(2),
				},
			}, "status", "conditions")
		})
		got := BuildKueueAdmissionOverview(KueueAdmissionInput{
			GeneratedAt:       now,
			Workloads:         []*unstructured.Unstructured{wStale, wFresh},
			WorkloadsCoverage: completeKueueCoverage(),
			LocalQueues:       lqsTwo,
		})
		if got.Awaiting == nil || len(got.Awaiting.ByReason) != 2 {
			t.Fatalf("expected 2 separate reason buckets (fresh + stale), got %+v", got.Awaiting)
		}
		// Fresh bucket sorts before stale bucket on tie.
		fresh, stale := got.Awaiting.ByReason[0], got.Awaiting.ByReason[1]
		if fresh.Stale || len(fresh.Queues) != 1 || fresh.Queues[0].Ref.Name != "cq-gpu" {
			t.Fatalf("fresh bucket = %+v, want Stale=false with cq-gpu", fresh)
		}
		if !stale.Stale || len(stale.Queues) != 0 {
			t.Fatalf("stale bucket = %+v, want Stale=true with no newly-edited ClusterQueue attributed", stale)
		}
	})

	t.Run("scaleResourceListExact preserves fractional CPU millis and scales large memory without overflow", func(t *testing.T) {
		// 3 CPU across 2 pods, 1 reclaimed -> 1500m (1.5 CPU) exact; 3Gi -> 1536Mi exact.
		scaled, exact := scaleResourceListExact(corev1.ResourceList{
			corev1.ResourceCPU:    resource.MustParse("3"),
			corev1.ResourceMemory: resource.MustParse("3Gi"),
		}, 1, 2)
		if !exact {
			t.Fatalf("expected exact=true for 3 CPU and 3Gi scaled by 1/2, got %+v", scaled)
		}
		if gotCPU := scaled[corev1.ResourceCPU]; gotCPU.MilliValue() != 1500 {
			t.Fatalf("scaled CPU = %s (%dm), want 1500m", gotCPU.String(), gotCPU.MilliValue())
		}
		if gotMem := scaled[corev1.ResourceMemory]; gotMem.Cmp(resource.MustParse("1536Mi")) != 0 {
			t.Fatalf("scaled memory = %s, want 1536Mi", gotMem.String())
		}

		// 64Ti memory scaled by 500/1000 must not overflow int64.
		scaledBig, exactBig := scaleResourceListExact(corev1.ResourceList{
			corev1.ResourceMemory: resource.MustParse("64Ti"),
		}, 500, 1000)
		if !exactBig {
			t.Fatalf("expected exact=true for 64Ti * 500/1000, got %+v", scaledBig)
		}
		if gotBig := scaledBig[corev1.ResourceMemory]; gotBig.Cmp(resource.MustParse("32Ti")) != 0 {
			t.Fatalf("scaled 64Ti memory = %s, want 32Ti", gotBig.String())
		}
	})

	t.Run("unreserved DeclaredDemand prefers fresh status.resourceRequests and falls back to spec.podSets when stale", func(t *testing.T) {
		fresh := testKueueWorkload("ml", "dra-fresh", "gpu-lq", func(u *unstructured.Unstructured) {
			u.SetGeneration(2)
			_ = unstructured.SetNestedSlice(u.Object, []any{
				map[string]any{
					"type":               "QuotaReserved",
					"status":             "False",
					"reason":             "WaitingForQuota",
					"message":            "insufficient unused quota",
					"observedGeneration": int64(2),
				},
			}, "status", "conditions")
			// Kueue propagated status.resourceRequests includes overhead + DRA logical GPU resource.
			_ = unstructured.SetNestedSlice(u.Object, []any{
				map[string]any{
					"name": "workers",
					"resources": map[string]any{
						"cpu":            "9",
						"nvidia.com/gpu": "8",
					},
				},
			}, "status", "resourceRequests")
		})
		stale := testKueueWorkload("ml", "edited-stale", "gpu-lq", func(u *unstructured.Unstructured) {
			u.SetGeneration(3)
			_ = unstructured.SetNestedSlice(u.Object, []any{
				map[string]any{
					"type":               "QuotaReserved",
					"status":             "False",
					"reason":             "WaitingForQuota",
					"message":            "insufficient unused quota",
					"observedGeneration": int64(2),
				},
			}, "status", "conditions")
			// Outdated pre-edit status.resourceRequests (99 GPUs) must be ignored in favor of spec.podSets.
			_ = unstructured.SetNestedSlice(u.Object, []any{
				map[string]any{
					"name": "workers",
					"resources": map[string]any{
						"nvidia.com/gpu": "99",
					},
				},
			}, "status", "resourceRequests")
			_ = unstructured.SetNestedSlice(u.Object, []any{
				map[string]any{
					"name":  "workers",
					"count": int64(2),
					"template": map[string]any{
						"spec": map[string]any{
							"containers": []any{
								map[string]any{
									"name": "train",
									"resources": map[string]any{
										"limits": map[string]any{"nvidia.com/gpu": "2"},
									},
								},
							},
						},
					},
				},
			}, "spec", "podSets")
		})
		got := BuildKueueAdmissionOverview(KueueAdmissionInput{
			GeneratedAt:       now,
			Workloads:         []*unstructured.Unstructured{fresh, stale},
			WorkloadsCoverage: completeKueueCoverage(),
			LocalQueues:       lqs,
		})
		if got.Awaiting == nil || got.Awaiting.DeclaredDemand == nil {
			t.Fatalf("expected DeclaredDemand, got %+v", got.Awaiting)
		}
		// 8 GPUs from fresh status.resourceRequests + 4 GPUs from stale fallback spec.podSets = 12 GPUs.
		if gpu := got.Awaiting.DeclaredDemand.Resources["nvidia.com/gpu"]; gpu != "12" {
			t.Fatalf("total DeclaredDemand GPUs = %q, want 12 (8 fresh status + 4 stale spec fallback)", gpu)
		}
		if len(got.Awaiting.DeclaredDemand.Sources) != 2 ||
			got.Awaiting.DeclaredDemand.Sources[0] != "kueue.workloads.status.resourceRequests" ||
			got.Awaiting.DeclaredDemand.Sources[1] != "kueue.workloads.spec.podSets" {
			t.Errorf("unexpected DeclaredDemand sources: %v", got.Awaiting.DeclaredDemand.Sources)
		}
		byName := map[string]capacityapi.KueueAdmissionWorkload{}
		for _, r := range got.Awaiting.Workloads {
			byName[r.Workload.Ref.Name] = r
		}
		if byName["dra-fresh"].DeclaredDemand == nil ||
			byName["dra-fresh"].DeclaredDemand.Resources["nvidia.com/gpu"] != "8" ||
			len(byName["dra-fresh"].DeclaredDemand.Sources) != 1 ||
			byName["dra-fresh"].DeclaredDemand.Sources[0] != "kueue.workloads.status.resourceRequests" {
			t.Errorf("fresh row = %+v, want 8 GPUs from status.resourceRequests", byName["dra-fresh"].DeclaredDemand)
		}
		if byName["edited-stale"].DeclaredDemand == nil ||
			byName["edited-stale"].DeclaredDemand.Resources["nvidia.com/gpu"] != "4" ||
			len(byName["edited-stale"].DeclaredDemand.Sources) != 1 ||
			byName["edited-stale"].DeclaredDemand.Sources[0] != "kueue.workloads.spec.podSets" {
			t.Errorf("stale row = %+v, want 4 GPUs from spec.podSets fallback", byName["edited-stale"].DeclaredDemand)
		}

		// Controller-reconciled stopped-queue verdict with current observedGeneration
		// does not refresh status.resourceRequests; must fall back to spec.podSets.
		stoppedQueue := testKueueWorkload("ml", "stopped-lq-wl", "gpu-lq", func(u *unstructured.Unstructured) {
			u.SetGeneration(3)
			_ = unstructured.SetNestedSlice(u.Object, []any{
				map[string]any{
					"type":               "QuotaReserved",
					"status":             "False",
					"reason":             "Inadmissible",
					"message":            "LocalQueue gpu-lq is stopped",
					"observedGeneration": int64(3),
				},
			}, "status", "conditions")
			_ = unstructured.SetNestedSlice(u.Object, []any{
				map[string]any{"name": "workers", "resources": map[string]any{"nvidia.com/gpu": "64"}},
			}, "status", "resourceRequests")
			_ = unstructured.SetNestedSlice(u.Object, []any{
				map[string]any{
					"name":  "workers",
					"count": int64(1),
					"template": map[string]any{
						"spec": map[string]any{
							"containers": []any{
								map[string]any{
									"name":      "train",
									"resources": map[string]any{"limits": map[string]any{"nvidia.com/gpu": "2"}},
								},
							},
						},
					},
				},
			}, "spec", "podSets")
		})
		stoppedGot := BuildKueueAdmissionOverview(KueueAdmissionInput{
			GeneratedAt:       now,
			Workloads:         []*unstructured.Unstructured{stoppedQueue},
			WorkloadsCoverage: completeKueueCoverage(),
			LocalQueues:       lqs,
		})
		if stoppedGot.Awaiting == nil || stoppedGot.Awaiting.DeclaredDemand == nil ||
			stoppedGot.Awaiting.DeclaredDemand.Resources["nvidia.com/gpu"] != "2" ||
			stoppedGot.Awaiting.DeclaredDemand.Sources[0] != "kueue.workloads.spec.podSets" {
			t.Fatalf("stopped-queue Workload must ignore pre-edit status.resourceRequests and read spec.podSets (2 GPUs), got %+v", stoppedGot.Awaiting)
		}
	})

	t.Run("spec.podSets fallback defaults KEP-2837 pod-level limits and guards malformed pod-level requests", func(t *testing.T) {
		w := testKueueWorkload("ml", "pod-level-res", "gpu-lq", func(u *unstructured.Unstructured) {
			_ = unstructured.SetNestedSlice(u.Object, []any{
				map[string]any{
					"name":  "pod-limit-only",
					"count": int64(2),
					"template": map[string]any{
						"spec": map[string]any{
							"resources": map[string]any{
								"limits": map[string]any{"cpu": "4", "memory": "8Gi"},
							},
							"overhead": map[string]any{"cpu": "500m"},
							"containers": []any{
								map[string]any{"name": "app"},
							},
						},
					},
				},
				map[string]any{
					"name":  "malformed-smaller-pod-level",
					"count": int64(1),
					"template": map[string]any{
						"spec": map[string]any{
							"resources": map[string]any{
								"requests": map[string]any{"cpu": "1"},
							},
							"containers": []any{
								map[string]any{
									"name":      "app",
									"resources": map[string]any{"requests": map[string]any{"cpu": "3"}},
								},
							},
						},
					},
				},
			}, "spec", "podSets")
		})
		res, complete := workloadDeclaredRequests(w)
		if !complete {
			t.Fatalf("expected complete=true, got res=%+v", res)
		}
		// pod-limit-only: (4 CPU + 500m overhead) * 2 = 9 CPU; 8Gi * 2 = 16Gi.
		// malformed-smaller-pod-level: max(1, 3) = 3 CPU. Total CPU = 12, Memory = 16Gi.
		if gotCPU := res[corev1.ResourceCPU]; gotCPU.Cmp(resource.MustParse("12")) != 0 {
			t.Fatalf("CPU = %s, want 12", gotCPU.String())
		}
		if gotMem := res[corev1.ResourceMemory]; gotMem.Cmp(resource.MustParse("16Gi")) != 0 {
			t.Fatalf("Memory = %s, want 16Gi", gotMem.String())
		}
	})
}
