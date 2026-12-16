package server

import (
	"encoding/json"
	"io"
	"testing"

	"github.com/skyhook-io/radar/internal/auth"
	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/pkg/capacityapi"
	"github.com/skyhook-io/radar/pkg/karpenter"
	"github.com/skyhook-io/radar/pkg/readreason"
	"github.com/skyhook-io/radar/pkg/resourceapi"
	"github.com/skyhook-io/radar/pkg/resourcecontext"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/fake"
)

func initCapacityKueueCluster(t *testing.T, withKarpenter bool, coreObjects []runtime.Object, dynamicObjects []runtime.Object) {
	t.Helper()
	previousClient := k8s.SetTestClient(&kubernetes.Clientset{})
	t.Cleanup(func() { k8s.SetTestClient(previousClient) })
	useTestResourceCache(t, fake.NewClientset(coreObjects...))

	listKinds := map[schema.GroupVersionResource]string{
		kueueWorkloadsGVR:   "WorkloadList",
		kueueLocalQueuesGVR: "LocalQueueList",
	}
	resources := []k8s.APIResource{
		{Group: kueueGroup, Version: "v1beta2", Name: "workloads", Kind: "Workload", Namespaced: true, IsCRD: true, Verbs: []string{"get", "list", "watch"}},
		{Group: kueueGroup, Version: "v1beta2", Name: "localqueues", Kind: "LocalQueue", Namespaced: true, IsCRD: true, Verbs: []string{"get", "list", "watch"}},
	}
	if withKarpenter {
		listKinds[capacityContractNodePoolGVR] = "NodePoolList"
		resources = append(resources, k8s.APIResource{
			Group: karpenter.Group, Version: "v1", Name: "nodepools", Kind: karpenter.NodePoolKind, Namespaced: false, IsCRD: true, Verbs: []string{"get", "list", "watch"},
		})
	}

	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), listKinds, dynamicObjects...)
	if err := k8s.InitTestDynamicResourceCache(dyn, resources); err != nil {
		t.Fatalf("InitTestDynamicResourceCache: %v", err)
	}
	t.Cleanup(k8s.ResetTestDynamicState)

	dc := k8s.GetDynamicResourceCache()
	discovered := make(chan struct{})
	dc.OnCRDDiscoveryComplete(func() { close(discovered) })
	dc.DiscoverAllCRDs()
	<-discovered

	warmGVRs := []schema.GroupVersionResource{kueueWorkloadsGVR, kueueLocalQueuesGVR}
	if withKarpenter {
		warmGVRs = append(warmGVRs, capacityContractNodePoolGVR)
	}
	for _, gvr := range warmGVRs {
		if err := dc.EnsureWatching(gvr); err != nil {
			t.Fatalf("EnsureWatching %v: %v", gvr, err)
		}
		if !dc.WaitForSync(gvr, kueueQueueSyncWait) {
			t.Fatalf("%v did not sync", gvr)
		}
	}
}

func capacityKueueWorkload(ns, name, queue, gpu string, mutate func(u *unstructured.Unstructured)) *unstructured.Unstructured {
	u := kueueTestObject("Workload", ns, name, map[string]any{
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
									"name": "train",
									"resources": map[string]any{
										"requests": map[string]any{
											"cpu":            "2",
											"memory":         "8Gi",
											"nvidia.com/gpu": gpu,
										},
									},
								},
							},
						},
					},
				},
			},
		},
	})
	if mutate != nil {
		mutate(u)
	}
	return u
}

func TestCapacityOverviewOmitsKueueAdmissionOnNonKueueClusters(t *testing.T) {
	initCapacityContractDynamicState(t, true, true, capacityContractNodePool("general"))

	resp := get(t, "/api/capacity")
	defer resp.Body.Close()
	wire, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read response: %v", err)
	}
	var raw map[string]any
	if err := json.Unmarshal(wire, &raw); err != nil {
		t.Fatalf("decode raw response: %v", err)
	}
	if _, found := raw["kueueAdmission"]; found {
		t.Fatalf("kueueAdmission must be omitted on non-Kueue clusters: %s", wire)
	}
}

func TestCapacityOverviewReportsKueueWorkloadsWithoutDoubleCountingPods(t *testing.T) {
	isController := true
	waitingQuota := capacityKueueWorkload("team-a", "gpu-waiting", "gpu-lq", "8", func(u *unstructured.Unstructured) {
		_ = unstructured.SetNestedSlice(u.Object, []any{
			map[string]any{
				"type":    "QuotaReserved",
				"status":  "False",
				"reason":  "Pending",
				"message": "couldn't assign flavors to pod set main: insufficient unused quota for nvidia.com/gpu in flavor a100, 8 more needed",
			},
		}, "status", "conditions")
	})
	checkRejected := capacityKueueWorkload("team-a", "gpu-rejected", "gpu-lq", "4", func(u *unstructured.Unstructured) {
		_ = unstructured.SetNestedSlice(u.Object, []any{
			map[string]any{"name": "prov", "state": "Rejected", "message": "provisioning rejected"},
		}, "status", "admissionChecks")
	})
	deactivated := capacityKueueWorkload("team-a", "gpu-deactivated", "gpu-lq", "4", func(u *unstructured.Unstructured) {
		_ = unstructured.SetNestedField(u.Object, false, "spec", "active")
	})
	admittedJob := capacityKueueWorkload("team-a", "gpu-admitted", "gpu-lq", "4", func(u *unstructured.Unstructured) {
		u.SetOwnerReferences([]metav1.OwnerReference{{
			APIVersion: "batch/v1",
			Kind:       "Job",
			Name:       "train-job",
			UID:        types.UID("job-uid-1"),
			Controller: &isController,
		}})
		_ = unstructured.SetNestedMap(u.Object, map[string]any{
			"clusterQueue": "gpu-cq",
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
			map[string]any{"type": "Admitted", "status": "True", "reason": "Admitted"},
		}, "status", "conditions")
	})

	pendingPod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: "team-a",
			Name:      "train-job-abc",
			UID:       "pod-uid-1",
			OwnerReferences: []metav1.OwnerReference{{
				APIVersion: "batch/v1",
				Kind:       "Job",
				Name:       "train-job",
				UID:        types.UID("job-uid-1"),
				Controller: &isController,
			}},
		},
		Spec: corev1.PodSpec{
			Containers: []corev1.Container{{
				Name: "train",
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

	coreObjs := []runtime.Object{
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "team-a"}},
		&corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "node-1"}},
		pendingPod,
	}
	dynObjs := []runtime.Object{
		localQueue("team-a", "gpu-lq", "gpu-cq", 1),
		waitingQuota,
		checkRejected,
		deactivated,
		admittedJob,
	}

	for _, withKarpenter := range []bool{false, true} {
		name := "karpenterless"
		objs := append([]runtime.Object(nil), dynObjs...)
		if withKarpenter {
			name = "with-karpenter"
			objs = append(objs, capacityContractNodePool("general"))
		}
		t.Run(name, func(t *testing.T) {
			initCapacityKueueCluster(t, withKarpenter, coreObjs, objs)

			var overview capacityapi.OverviewResponse
			assertOK(t, get(t, "/api/capacity"), &overview)

			if overview.Summary.PendingPodCount == nil || *overview.Summary.PendingPodCount != 1 {
				t.Fatalf("pendingPodCount = %v, want 1 (only the admitted Job's Pending pod)", overview.Summary.PendingPodCount)
			}
			if overview.Summary.AggregateDemand == nil || overview.Summary.AggregateDemand.Resources["nvidia.com/gpu"] != "4" {
				t.Fatalf("aggregateDemand = %+v, want 4 GPUs (never add Kueue awaiting workloads)", overview.Summary.AggregateDemand)
			}
			kueue := overview.KueueAdmission
			if kueue == nil {
				t.Fatal("expected kueueAdmission to be populated")
			}
			if kueue.WorkloadsCoverage == nil {
				t.Fatal("expected workloadsCoverage")
			}
			if err := kueue.WorkloadsCoverage.Validate(); err != nil {
				t.Fatalf("workloadsCoverage invalid: %v", err)
			}
			if kueue.Awaiting == nil || kueue.Awaiting.Count != 1 || kueue.Awaiting.DeclaredDemand == nil || kueue.Awaiting.DeclaredDemand.Resources["nvidia.com/gpu"] != "8" {
				t.Fatalf("awaiting = %+v, want count=1 with 8 GPUs declaredDemand", kueue.Awaiting)
			}
			if kueue.Awaiting.Workloads[0].Admission.State != resourcecontext.KueueAdmissionInsufficientQuota {
				t.Fatalf("awaiting state = %q, want insufficient_quota", kueue.Awaiting.Workloads[0].Admission.State)
			}
			if kueue.Awaiting.Workloads[0].ClusterQueue == nil || kueue.Awaiting.Workloads[0].ClusterQueue.Ref.Name != "gpu-cq" {
				t.Fatalf("awaiting clusterQueue = %+v, want gpu-cq", kueue.Awaiting.Workloads[0].ClusterQueue)
			}
			if kueue.Rejected == nil || kueue.Rejected.Count != 1 {
				t.Fatalf("rejected = %+v, want count=1", kueue.Rejected)
			}
			if kueue.Deactivated == nil || kueue.Deactivated.Count != 1 {
				t.Fatalf("deactivated = %+v, want count=1", kueue.Deactivated)
			}
			if kueue.AdmittedWithPendingPods == nil || kueue.AdmittedWithPendingPods.WorkloadCount != 1 || kueue.AdmittedWithPendingPods.PendingPodCount != 1 {
				t.Fatalf("admittedWithPendingPods = %+v, want 1 workload / 1 pending pod", kueue.AdmittedWithPendingPods)
			}
			var demand capacityapi.DemandResponse
			assertOK(t, get(t, "/api/capacity/demand"), &demand)
			if demand.KueueAdmission == nil || demand.KueueAdmission.AwaitingCount == nil || *demand.KueueAdmission.AwaitingCount != 1 || demand.KueueAdmission.Certainty != capacityapi.CertaintyExact {
				t.Fatalf("demand.kueueAdmission (%s) = %+v, want exact awaitingCount=1", name, demand.KueueAdmission)
			}
		})
	}
}

func TestCapacityKueuePartialVisibilityAndRBACDenial(t *testing.T) {
	wA := capacityKueueWorkload("team-a", "wl-a", "lq-a", "4", func(u *unstructured.Unstructured) {
		_ = unstructured.SetNestedSlice(u.Object, []any{
			map[string]any{"type": "QuotaReserved", "status": "False", "reason": "WaitingForQuota"},
		}, "status", "conditions")
	})
	wB := capacityKueueWorkload("team-b", "wl-b", "lq-b", "8", func(u *unstructured.Unstructured) {
		_ = unstructured.SetNestedSlice(u.Object, []any{
			map[string]any{"type": "QuotaReserved", "status": "False", "reason": "WaitingForQuota"},
		}, "status", "conditions")
	})
	coreObjs := []runtime.Object{
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "team-a"}},
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "team-b"}},
		&corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "node-1"}},
	}
	dynObjs := []runtime.Object{
		localQueue("team-a", "lq-a", "cq-a", 1),
		localQueue("team-b", "lq-b", "cq-b", 1),
		wA,
		wB,
	}
	initCapacityKueueCluster(t, false, coreObjs, dynObjs)

	t.Run("workloads denied reports error and omits counts", func(t *testing.T) {
		env := newAuthTestServer(t)
		perms := &auth.UserPermissions{AllowedNamespaces: nil}
		perms.SetCanI("list", "", "nodes", "", true)
		perms.SetCanI("list", "", "pods", "", false)
		perms.SetCanI("list", "", "pods", "team-a", false)
		perms.SetCanI("list", "", "pods", "team-b", false)
		perms.SetCanI("get", "", "configmaps", "kube-system", false)
		perms.SetCanI("list", karpenter.Group, "nodepools", "", false)
		perms.SetCanI("list", kueueGroup, "workloads", "", false)
		perms.SetCanI("list", kueueGroup, "workloads", "team-a", false)
		perms.SetCanI("list", kueueGroup, "workloads", "team-b", false)
		perms.SetCanI("list", kueueGroup, "localqueues", "", false)
		perms.SetCanI("list", kueueGroup, "localqueues", "team-a", false)
		perms.SetCanI("list", kueueGroup, "localqueues", "team-b", false)
		env.srv.seedUserPerms("alice", nil, perms)

		var body capacityapi.OverviewResponse
		assertOK(t, env.authGet(t, "/api/capacity", "alice", ""), &body)
		if body.KueueAdmission == nil || body.KueueAdmission.WorkloadsError == nil {
			t.Fatalf("expected workloadsError, got %+v", body.KueueAdmission)
		}
		if body.KueueAdmission.WorkloadsError.ErrorCode != readreason.UserForbidden {
			t.Fatalf("error_code = %q, want user_forbidden", body.KueueAdmission.WorkloadsError.ErrorCode)
		}
		if body.KueueAdmission.Awaiting != nil || body.KueueAdmission.AdmittedWithPendingPods != nil {
			t.Fatalf("denied workloads must omit counts: %+v", body.KueueAdmission)
		}
	})

	t.Run("partial namespace access marks workloads coverage partial and lower_bound", func(t *testing.T) {
		env := newAuthTestServer(t)
		perms := &auth.UserPermissions{AllowedNamespaces: nil}
		perms.SetCanI("list", "", "nodes", "", true)
		perms.SetCanI("list", "", "pods", "", false)
		perms.SetCanI("list", "", "pods", "team-a", false)
		perms.SetCanI("list", "", "pods", "team-b", false)
		perms.SetCanI("get", "", "configmaps", "kube-system", false)
		perms.SetCanI("list", karpenter.Group, "nodepools", "", false)
		perms.SetCanI("list", kueueGroup, "workloads", "", false)
		perms.SetCanI("list", kueueGroup, "workloads", "team-a", true)
		perms.SetCanI("list", kueueGroup, "workloads", "team-b", false)
		perms.SetCanI("list", kueueGroup, "localqueues", "", false)
		perms.SetCanI("list", kueueGroup, "localqueues", "team-a", false)
		perms.SetCanI("list", kueueGroup, "localqueues", "team-b", false)
		env.srv.seedUserPerms("bob", nil, perms)

		var body capacityapi.OverviewResponse
		assertOK(t, env.authGet(t, "/api/capacity", "bob", ""), &body)
		kueue := body.KueueAdmission
		if kueue == nil || kueue.WorkloadsCoverage == nil {
			t.Fatalf("expected partial workloadsCoverage, got %+v", kueue)
		}
		if err := kueue.WorkloadsCoverage.Validate(); err != nil {
			t.Fatalf("workloadsCoverage invalid: %v", err)
		}
		if kueue.WorkloadsCoverage.Status != resourceapi.CoveragePartial {
			t.Fatalf("status = %q, want partial", kueue.WorkloadsCoverage.Status)
		}
		if kueue.Awaiting == nil || kueue.Awaiting.Count != 1 {
			t.Fatalf("awaiting = %+v, want 1 visible workload in team-a", kueue.Awaiting)
		}
		if kueue.Awaiting.DeclaredDemand == nil || kueue.Awaiting.DeclaredDemand.Certainty != capacityapi.CertaintyLowerBound {
			t.Fatalf("declaredDemand = %+v, want lower_bound", kueue.Awaiting.DeclaredDemand)
		}
		if kueue.LocalQueuesError == nil || kueue.LocalQueuesError.ErrorCode != readreason.UserForbidden {
			t.Fatalf("localQueuesError = %+v, want user_forbidden", kueue.LocalQueuesError)
		}
		if kueue.SubmissionUnresolved == nil || kueue.SubmissionUnresolved.Count != 1 {
			t.Fatalf("submissionUnresolved = %+v, want team-a unresolved", kueue.SubmissionUnresolved)
		}
		if kueue.AdmittedWithPendingPods != nil {
			t.Fatalf("admittedWithPendingPods must be omitted when pods are denied: %+v", kueue.AdmittedWithPendingPods)
		}
	})
}

func TestCapacityKueueMultiHopOwnerChainAndLazyAuth(t *testing.T) {
	isController := true
	admittedAW := capacityKueueWorkload("team-a", "aw-wl", "gpu-lq", "4", func(u *unstructured.Unstructured) {
		u.SetOwnerReferences([]metav1.OwnerReference{{
			APIVersion: "workload.codeflare.dev/v1beta2",
			Kind:       "AppWrapper",
			Name:       "my-aw",
			UID:        types.UID("aw-uid-1"),
			Controller: &isController,
		}})
		_ = unstructured.SetNestedMap(u.Object, map[string]any{
			"clusterQueue": "gpu-cq",
			"podSetAssignments": []any{
				map[string]any{
					"name":          "main",
					"count":         int64(1),
					"resourceUsage": map[string]any{"nvidia.com/gpu": "4"},
				},
			},
		}, "status", "admission")
		_ = unstructured.SetNestedSlice(u.Object, []any{
			map[string]any{"type": "QuotaReserved", "status": "True"},
			map[string]any{"type": "Admitted", "status": "True"},
		}, "status", "conditions")
	})

	deploy := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: "team-a",
			Name:      "aw-deploy",
			UID:       types.UID("deploy-uid-1"),
			OwnerReferences: []metav1.OwnerReference{{
				APIVersion: "workload.codeflare.dev/v1beta2",
				Kind:       "AppWrapper",
				Name:       "my-aw",
				UID:        types.UID("aw-uid-1"),
				Controller: &isController,
			}},
		},
	}
	rs := &appsv1.ReplicaSet{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: "team-a",
			Name:      "aw-deploy-rs",
			UID:       types.UID("rs-uid-1"),
			OwnerReferences: []metav1.OwnerReference{{
				APIVersion: "apps/v1",
				Kind:       "Deployment",
				Name:       "aw-deploy",
				UID:        types.UID("deploy-uid-1"),
				Controller: &isController,
			}},
		},
	}
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: "team-a",
			Name:      "aw-deploy-rs-xyz",
			UID:       types.UID("pod-uid-1"),
			OwnerReferences: []metav1.OwnerReference{{
				APIVersion: "apps/v1",
				Kind:       "ReplicaSet",
				Name:       "aw-deploy-rs",
				UID:        types.UID("rs-uid-1"),
				Controller: &isController,
			}},
		},
		Spec: corev1.PodSpec{
			Containers: []corev1.Container{{
				Name: "train",
				Resources: corev1.ResourceRequirements{
					Requests: corev1.ResourceList{
						corev1.ResourceName("nvidia.com/gpu"): resource.MustParse("4"),
					},
				},
			}},
		},
	}

	coreObjs := []runtime.Object{
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "team-a"}},
		&corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "node-1"}},
		deploy,
		rs,
		pod,
	}
	dynObjs := []runtime.Object{
		localQueue("team-a", "gpu-lq", "gpu-cq", 1),
		admittedAW,
	}
	initCapacityKueueCluster(t, false, coreObjs, dynObjs)

	t.Run("Pod -> ReplicaSet -> Deployment -> AppWrapper matches admitted Workload", func(t *testing.T) {
		var overview capacityapi.OverviewResponse
		assertOK(t, get(t, "/api/capacity"), &overview)
		admitted := overview.KueueAdmission.AdmittedWithPendingPods
		if admitted == nil || admitted.WorkloadCount != 1 || admitted.PendingPodCount != 1 || admitted.Certainty != capacityapi.CertaintyExact {
			t.Fatalf("admittedWithPendingPods = %+v, want 1 workload / 1 pod exact via 3-hop AppWrapper chain", admitted)
		}
	})

	t.Run("denied Deployment hop lowers admitted certainty and does not match unauthorized Deployment", func(t *testing.T) {
		// Also verify a Deployment-owned admitted Workload is NOT matched when
		// Deployment access is denied (no unverified parent appended before auth).
		admittedDeploy := capacityKueueWorkload("team-a", "deploy-wl", "gpu-lq", "4", func(u *unstructured.Unstructured) {
			u.SetOwnerReferences([]metav1.OwnerReference{{
				APIVersion: "apps/v1",
				Kind:       "Deployment",
				Name:       "aw-deploy",
				UID:        types.UID("deploy-uid-1"),
				Controller: &isController,
			}})
			_ = unstructured.SetNestedSlice(u.Object, []any{
				map[string]any{"type": "QuotaReserved", "status": "True"},
				map[string]any{"type": "Admitted", "status": "True"},
			}, "status", "conditions")
		})
		initCapacityKueueCluster(t, false, coreObjs, []runtime.Object{
			localQueue("team-a", "gpu-lq", "gpu-cq", 1),
			admittedAW,
			admittedDeploy,
		})

		env := newAuthTestServer(t)
		perms := &auth.UserPermissions{AllowedNamespaces: nil}
		perms.SetCanI("list", "", "nodes", "", true)
		perms.SetCanI("list", "", "pods", "", true)
		perms.SetCanI("get", "", "configmaps", "kube-system", false)
		perms.SetCanI("list", karpenter.Group, "nodepools", "", false)
		perms.SetCanI("list", kueueGroup, "workloads", "", true)
		perms.SetCanI("list", kueueGroup, "localqueues", "", true)
		perms.SetCanI("list", "apps", "replicasets", "", true)
		perms.SetCanI("list", "apps", "deployments", "", false)
		perms.SetCanI("list", "apps", "deployments", "team-a", false)
		env.srv.seedUserPerms("carol", nil, perms)

		var overview capacityapi.OverviewResponse
		assertOK(t, env.authGet(t, "/api/capacity", "carol", ""), &overview)
		admitted := overview.KueueAdmission.AdmittedWithPendingPods
		if admitted == nil || admitted.WorkloadCount != 0 || admitted.Certainty != capacityapi.CertaintyLowerBound {
			t.Fatalf("denied Deployment hop must downgrade certainty to lower_bound without matching unauthorized Deployment, got %+v", admitted)
		}
	})
}

func TestCapacityKueueSkipsOwnerAuthWhenNoAdmittedWorkloads(t *testing.T) {
	isController := true
	waitingWL := capacityKueueWorkload("team-a", "waiting-wl", "gpu-lq", "4", func(u *unstructured.Unstructured) {
		_ = unstructured.SetNestedSlice(u.Object, []any{
			map[string]any{"type": "QuotaReserved", "status": "False", "reason": "Pending"},
		}, "status", "conditions")
	})
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: "team-a",
			Name:      "unrelated-rs-pod",
			UID:       types.UID("pod-uid-unrelated"),
			OwnerReferences: []metav1.OwnerReference{{
				APIVersion: "apps/v1",
				Kind:       "ReplicaSet",
				Name:       "unrelated-rs",
				UID:        types.UID("rs-uid-unrelated"),
				Controller: &isController,
			}},
		},
	}
	initCapacityKueueCluster(t, false,
		[]runtime.Object{
			&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "team-a"}},
			&corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "node-1"}},
			pod,
		},
		[]runtime.Object{
			localQueue("team-a", "gpu-lq", "gpu-cq", 1),
			waitingWL,
		},
	)

	env := newAuthTestServer(t)
	perms := &auth.UserPermissions{AllowedNamespaces: nil}
	perms.SetCanI("list", "", "nodes", "", true)
	perms.SetCanI("list", "", "pods", "", true)
	perms.SetCanI("get", "", "configmaps", "kube-system", false)
	perms.SetCanI("list", karpenter.Group, "nodepools", "", false)
	perms.SetCanI("list", kueueGroup, "workloads", "", true)
	perms.SetCanI("list", kueueGroup, "localqueues", "", true)
	// Deliberately leave apps/replicasets unseeded (and fail-closed on fake client):
	// since there are 0 admitted Workloads, the resolver must not even be called,
	// so admittedWithPendingPods remains exact zero without touching RS permissions.
	env.srv.seedUserPerms("dave", nil, perms)

	var overview capacityapi.OverviewResponse
	assertOK(t, env.authGet(t, "/api/capacity", "dave", ""), &overview)
	admitted := overview.KueueAdmission.AdmittedWithPendingPods
	if admitted == nil || admitted.WorkloadCount != 0 || admitted.Certainty != capacityapi.CertaintyExact {
		t.Fatalf("with 0 admitted Workloads, expected exact zero without owner lookups, got %+v", admitted)
	}
}

func TestCapacityKueueHonorsNamespacesQueryFilter(t *testing.T) {
	wlA := capacityKueueWorkload("team-a", "waiting-a", "lq-a", "2", func(u *unstructured.Unstructured) {
		_ = unstructured.SetNestedSlice(u.Object, []any{
			map[string]any{"type": "QuotaReserved", "status": "False", "reason": "Pending"},
		}, "status", "conditions")
	})
	wlB := capacityKueueWorkload("team-b", "waiting-b", "lq-b", "4", func(u *unstructured.Unstructured) {
		_ = unstructured.SetNestedSlice(u.Object, []any{
			map[string]any{"type": "QuotaReserved", "status": "False", "reason": "Pending"},
		}, "status", "conditions")
	})
	initCapacityKueueCluster(t, false,
		[]runtime.Object{
			&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "team-a"}},
			&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "team-b"}},
			&corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "node-1"}},
		},
		[]runtime.Object{
			localQueue("team-a", "lq-a", "cq-a", 1),
			localQueue("team-b", "lq-b", "cq-b", 1),
			wlA,
			wlB,
		},
	)

	// Omitted ?namespaces= stays cluster-wide and exact.
	var fullOverview capacityapi.OverviewResponse
	assertOK(t, get(t, "/api/capacity"), &fullOverview)
	if fullOverview.KueueAdmission == nil || fullOverview.KueueAdmission.Awaiting == nil {
		t.Fatalf("expected kueueAdmission awaiting summary on cluster-wide Overview, got %+v", fullOverview.KueueAdmission)
	}
	if fullOverview.KueueAdmission.Awaiting.Count != 2 || fullOverview.KueueAdmission.Awaiting.Certainty != capacityapi.CertaintyExact {
		t.Fatalf("Overview without ?namespaces= must stay cluster-wide: count=%d certainty=%q, want 2/exact",
			fullOverview.KueueAdmission.Awaiting.Count, fullOverview.KueueAdmission.Awaiting.Certainty)
	}

	var fullDemand capacityapi.DemandResponse
	assertOK(t, get(t, "/api/capacity/demand"), &fullDemand)
	if fullDemand.KueueAdmission == nil || fullDemand.KueueAdmission.AwaitingCount == nil {
		t.Fatalf("expected kueueAdmission awaitingCount on cluster-wide Demand, got %+v", fullDemand.KueueAdmission)
	}
	if *fullDemand.KueueAdmission.AwaitingCount != 2 || fullDemand.KueueAdmission.Certainty != capacityapi.CertaintyExact {
		t.Fatalf("Demand without ?namespaces= must stay cluster-wide: count=%d certainty=%q, want 2/exact",
			*fullDemand.KueueAdmission.AwaitingCount, fullDemand.KueueAdmission.Certainty)
	}

	// Explicit ?namespaces=team-a scopes Kueue consistently with Pods and marks lower_bound.
	var overview capacityapi.OverviewResponse
	assertOK(t, get(t, "/api/capacity?namespaces=team-a"), &overview)
	if overview.KueueAdmission == nil || overview.KueueAdmission.Awaiting == nil {
		t.Fatalf("expected kueueAdmission awaiting summary on Overview, got %+v", overview.KueueAdmission)
	}
	if overview.KueueAdmission.Awaiting.Count != 1 || overview.KueueAdmission.Awaiting.Certainty != capacityapi.CertaintyLowerBound {
		t.Fatalf("Overview ?namespaces=team-a must scope kueueAdmission consistently: count=%d certainty=%q, want 1/lower_bound",
			overview.KueueAdmission.Awaiting.Count, overview.KueueAdmission.Awaiting.Certainty)
	}

	var demand capacityapi.DemandResponse
	assertOK(t, get(t, "/api/capacity/demand?namespaces=team-a"), &demand)
	if demand.KueueAdmission == nil || demand.KueueAdmission.AwaitingCount == nil {
		t.Fatalf("expected kueueAdmission awaitingCount on Demand, got %+v", demand.KueueAdmission)
	}
	if *demand.KueueAdmission.AwaitingCount != 1 || demand.KueueAdmission.Certainty != capacityapi.CertaintyLowerBound {
		t.Fatalf("Demand ?namespaces=team-a must scope kueueAdmission consistently: count=%d certainty=%q, want 1/lower_bound",
			*demand.KueueAdmission.AwaitingCount, demand.KueueAdmission.Certainty)
	}
}
