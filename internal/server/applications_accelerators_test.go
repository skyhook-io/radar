package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/skyhook-io/radar/internal/auth"
	"github.com/skyhook-io/radar/internal/k8s"
)

func TestPodSpecAcceleratorRequests_SidecarAndInitPeakAndLimitsFallback(t *testing.T) {
	restartAlways := corev1.ContainerRestartPolicyAlways
	spec := &corev1.PodSpec{
		InitContainers: []corev1.Container{
			{
				Name:          "sidecar",
				RestartPolicy: &restartAlways,
				Resources: corev1.ResourceRequirements{
					Limits: corev1.ResourceList{
						corev1.ResourceName("nvidia.com/gpu"): resource.MustParse("1"),
					},
				},
			},
			{
				Name: "model-loader",
				Resources: corev1.ResourceRequirements{
					Limits: corev1.ResourceList{
						corev1.ResourceName("nvidia.com/gpu"): resource.MustParse("2"),
					},
				},
			},
		},
		Containers: []corev1.Container{
			{
				Name: "worker",
				Resources: corev1.ResourceRequirements{
					Limits: corev1.ResourceList{
						corev1.ResourceName("nvidia.com/gpu"):        resource.MustParse("1"),
						corev1.ResourceName("nvidia.com/mig-1g.5gb"): resource.MustParse("2"),
						corev1.ResourceName("aws.amazon.com/neuron"): resource.MustParse("1"),
					},
				},
			},
		},
	}

	got := podSpecAcceleratorRequests(spec)
	// Sidecar (1) runs alongside model-loader init (2) -> peak 3 > sidecar(1)+worker(1)=2.
	if got["nvidia.com/gpu"] != 3 {
		t.Fatalf("nvidia.com/gpu = %d, want 3 (sidecar 1 + init 2 peak)", got["nvidia.com/gpu"])
	}
	if got["nvidia.com/mig-1g.5gb"] != 2 {
		t.Fatalf("nvidia.com/mig-1g.5gb = %d, want 2", got["nvidia.com/mig-1g.5gb"])
	}
	if got["aws.amazon.com/neuron"] != 1 {
		t.Fatalf("aws.amazon.com/neuron = %d, want 1", got["aws.amazon.com/neuron"])
	}
	if len(got) != 3 {
		t.Fatalf("distinct accelerator keys = %d, want 3: %+v", len(got), got)
	}
}

func TestBuildWorkloadAcceleratorRequests_OwnerResolutionAndHonesty(t *testing.T) {
	isCtrl := true
	depReplicas := int32(2)
	zeroReplicas := int32(0)

	dep := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Name: "vllm", Namespace: "ml", UID: types.UID("dep-vllm")},
		Spec: appsv1.DeploymentSpec{
			Replicas: &depReplicas,
			Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": "vllm"}},
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{"app": "vllm"}},
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{{
						Name:  "vllm",
						Image: "vllm/vllm-openai:v0.10.1",
						Resources: corev1.ResourceRequirements{
							Limits: corev1.ResourceList{corev1.ResourceName("nvidia.com/gpu"): resource.MustParse("2")},
						},
					}},
				},
			},
		},
	}
	rs := &appsv1.ReplicaSet{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "vllm-abc",
			Namespace: "ml",
			UID:       types.UID("rs-vllm"),
			OwnerReferences: []metav1.OwnerReference{{
				APIVersion: "apps/v1", Kind: "Deployment", Name: "vllm", UID: "dep-vllm", Controller: &isCtrl,
			}},
		},
	}
	scaledZero := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Name: "trainer", Namespace: "ml", UID: types.UID("dep-trainer")},
		Spec: appsv1.DeploymentSpec{
			Replicas: &zeroReplicas,
			Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": "trainer"}},
			Template: corev1.PodTemplateSpec{
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{{
						Name: "trainer",
						Resources: corev1.ResourceRequirements{
							Limits: corev1.ResourceList{corev1.ResourceName("nvidia.com/gpu"): resource.MustParse("4")},
						},
					}},
				},
			},
		},
	}
	cpuDep := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Name: "api", Namespace: "ml", UID: types.UID("dep-api")},
		Spec: appsv1.DeploymentSpec{
			Replicas: &depReplicas,
			Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": "api"}},
			Template: corev1.PodTemplateSpec{
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{{
						Name: "api",
						Resources: corev1.ResourceRequirements{
							Requests: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("500m")},
						},
					}},
				},
			},
		},
	}

	cj := &batchv1.CronJob{
		ObjectMeta: metav1.ObjectMeta{Name: "nightly-embed", Namespace: "ml", UID: types.UID("cj-embed")},
		Spec: batchv1.CronJobSpec{
			Schedule: "0 2 * * *",
			JobTemplate: batchv1.JobTemplateSpec{
				Spec: batchv1.JobSpec{
					Template: corev1.PodTemplateSpec{
						Spec: corev1.PodSpec{
							Containers: []corev1.Container{{
								Name: "embed",
								Resources: corev1.ResourceRequirements{
									Limits: corev1.ResourceList{corev1.ResourceName("amd.com/gpu"): resource.MustParse("1")},
								},
							}},
						},
					},
				},
			},
		},
	}
	cjJob := &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "nightly-embed-1",
			Namespace: "ml",
			UID:       types.UID("job-embed-1"),
			OwnerReferences: []metav1.OwnerReference{{
				APIVersion: "batch/v1", Kind: "CronJob", Name: "nightly-embed", UID: "cj-embed", Controller: &isCtrl,
			}},
		},
	}

	podRunning := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "vllm-abc-1",
			Namespace: "ml",
			Labels:    map[string]string{"app": "vllm"},
			OwnerReferences: []metav1.OwnerReference{{
				APIVersion: "apps/v1", Kind: "ReplicaSet", Name: "vllm-abc", UID: "rs-vllm", Controller: &isCtrl,
			}},
		},
		Spec: corev1.PodSpec{
			Containers: []corev1.Container{{
				Name: "vllm",
				Resources: corev1.ResourceRequirements{
					Requests: corev1.ResourceList{corev1.ResourceName("nvidia.com/gpu"): resource.MustParse("2")},
					Limits:   corev1.ResourceList{corev1.ResourceName("nvidia.com/gpu"): resource.MustParse("2")},
				},
			}},
		},
		Status: corev1.PodStatus{Phase: corev1.PodRunning},
	}
	podPending := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "vllm-abc-2",
			Namespace: "ml",
			Labels:    map[string]string{"app": "vllm"},
			OwnerReferences: []metav1.OwnerReference{{
				APIVersion: "apps/v1", Kind: "ReplicaSet", Name: "vllm-abc", UID: "rs-vllm", Controller: &isCtrl,
			}},
		},
		Spec: corev1.PodSpec{
			Containers: []corev1.Container{{
				Name: "vllm",
				Resources: corev1.ResourceRequirements{
					Requests: corev1.ResourceList{corev1.ResourceName("nvidia.com/gpu"): resource.MustParse("2")},
				},
			}},
		},
		Status: corev1.PodStatus{Phase: corev1.PodPending},
	}
	podTerminal := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "vllm-abc-old",
			Namespace: "ml",
			Labels:    map[string]string{"app": "vllm"},
			OwnerReferences: []metav1.OwnerReference{{
				APIVersion: "apps/v1", Kind: "ReplicaSet", Name: "vllm-abc", UID: "rs-vllm", Controller: &isCtrl,
			}},
		},
		Spec: corev1.PodSpec{
			Containers: []corev1.Container{{
				Name: "vllm",
				Resources: corev1.ResourceRequirements{
					Requests: corev1.ResourceList{corev1.ResourceName("nvidia.com/gpu"): resource.MustParse("2")},
				},
			}},
		},
		Status: corev1.PodStatus{Phase: corev1.PodFailed},
	}
	cjPod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "nightly-embed-1-pod",
			Namespace: "ml",
			OwnerReferences: []metav1.OwnerReference{{
				APIVersion: "batch/v1", Kind: "Job", Name: "nightly-embed-1", UID: "job-embed-1", Controller: &isCtrl,
			}},
		},
		Spec: corev1.PodSpec{
			Containers: []corev1.Container{{
				Name: "embed",
				Resources: corev1.ResourceRequirements{
					Requests: corev1.ResourceList{corev1.ResourceName("amd.com/gpu"): resource.MustParse("1")},
				},
			}},
		},
		Status: corev1.PodStatus{Phase: corev1.PodRunning},
	}

	useTestResourceCache(t, fake.NewClientset(dep, rs, scaledZero, cpuDep, cj, cjJob, podRunning, podPending, podTerminal, cjPod))
	cache := k8s.GetResourceCache()
	podsByNS := indexPodsByNamespace(cache, []string{"ml"})
	idx := indexAppOwnedActivePods(cache, []string{"ml"}, true, podsByNS, nil)

	// 1. Deployment with 1 Running + 1 Pending + 1 Failed pod: counts 4 (excludes Failed).
	gotVLLM := buildWorkloadAcceleratorRequests(dep, cache, "apps", "Deployment", "ml", "vllm", idx)
	if len(gotVLLM) != 1 || gotVLLM[0].ResourceKey != "nvidia.com/gpu" || gotVLLM[0].Requested == nil || *gotVLLM[0].Requested != 4 || gotVLLM[0].TemplatePerPod == nil || *gotVLLM[0].TemplatePerPod != 2 {
		t.Fatalf("vllm accelerators = %+v, want resourceKey=nvidia.com/gpu requested=4 templatePerPod=2", gotVLLM)
	}

	// 1b. Same-name recreated Deployment with a different UID must NOT inherit old Pods.
	recreatedDep := dep.DeepCopy()
	recreatedDep.UID = types.UID("dep-vllm-new")
	gotRecreated := buildWorkloadAcceleratorRequests(recreatedDep, cache, "apps", "Deployment", "ml", "vllm", idx)
	if len(gotRecreated) != 1 || gotRecreated[0].Requested == nil || *gotRecreated[0].Requested != 0 || gotRecreated[0].TemplatePerPod == nil || *gotRecreated[0].TemplatePerPod != 2 {
		t.Fatalf("recreated dep accelerators = %+v, want requested=0 templatePerPod=2 (must not inherit old UID pods)", gotRecreated)
	}

	// 2. Scaled-to-zero Deployment: Requested is explicit 0 (not nil), TemplatePerPod is 4.
	gotZero := buildWorkloadAcceleratorRequests(scaledZero, cache, "apps", "Deployment", "ml", "trainer", idx)
	if len(gotZero) != 1 || gotZero[0].Requested == nil || *gotZero[0].Requested != 0 || gotZero[0].TemplatePerPod == nil || *gotZero[0].TemplatePerPod != 4 {
		t.Fatalf("scaledZero accelerators = %+v, want requested=0 templatePerPod=4", gotZero)
	}

	// 3. CronJob with running child Job pod: attributed to CronJob (requested=1).
	gotCJ := buildWorkloadAcceleratorRequests(cj, cache, "batch", "CronJob", "ml", "nightly-embed", idx)
	if len(gotCJ) != 1 || gotCJ[0].ResourceKey != "amd.com/gpu" || gotCJ[0].Requested == nil || *gotCJ[0].Requested != 1 || gotCJ[0].TemplatePerPod == nil || *gotCJ[0].TemplatePerPod != 1 {
		t.Fatalf("cronjob accelerators = %+v, want amd.com/gpu requested=1 templatePerPod=1", gotCJ)
	}

	// 4. CPU-only Deployment: nil (omitted from JSON).
	gotCPU := buildWorkloadAcceleratorRequests(cpuDep, cache, "apps", "Deployment", "ml", "api", idx)
	if gotCPU != nil {
		t.Fatalf("cpu-only accelerators = %+v, want nil", gotCPU)
	}
	raw, err := json.Marshal(appWorkload{Kind: "Deployment", Name: "api", Namespace: "ml", Accelerators: gotCPU})
	if err != nil {
		t.Fatalf("marshal cpu workload: %v", err)
	}
	if string(raw) != `{"kind":"Deployment","namespace":"ml","name":"api","health":"","ready":0,"desired":0,"restarts":0}` {
		t.Fatalf("expected accelerators omitted on cpu workload, got %s", string(raw))
	}

	// 5. Pods unobserved (podsSynced=false captured before listing): Requested is nil, TemplatePerPod still reported.
	unobserved := indexAppOwnedActivePods(cache, []string{"ml"}, false, podsByNS, nil)
	gotUnobserved := buildWorkloadAcceleratorRequests(dep, cache, "apps", "Deployment", "ml", "vllm", unobserved)
	if len(gotUnobserved) != 1 || gotUnobserved[0].Requested != nil || gotUnobserved[0].TemplatePerPod == nil || *gotUnobserved[0].TemplatePerPod != 2 {
		t.Fatalf("unobserved pods accelerators = %+v, want requested=nil templatePerPod=2", gotUnobserved)
	}
}

func TestUnstructuredJobSetAccelerators_HeterogeneousOmitsPerPod(t *testing.T) {
	isCtrl := true
	js := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "jobset.x-k8s.io/v1alpha2",
		"kind":       "JobSet",
		"metadata": map[string]any{
			"name":      "train-run",
			"namespace": "ml",
			"uid":       "js-1",
		},
		"spec": map[string]any{
			"replicatedJobs": []any{
				map[string]any{
					"name": "driver",
					"template": map[string]any{
						"spec": map[string]any{
							"template": map[string]any{
								"spec": map[string]any{
									"containers": []any{map[string]any{"name": "driver"}},
								},
							},
						},
					},
				},
				map[string]any{
					"name": "worker",
					"template": map[string]any{
						"spec": map[string]any{
							"template": map[string]any{
								"spec": map[string]any{
									"containers": []any{map[string]any{
										"name": "worker",
										"resources": map[string]any{
											"limits": map[string]any{"nvidia.com/gpu": "4"},
										},
									}},
								},
							},
						},
					},
				},
			},
		},
	}}

	workerJob := &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "train-run-worker-0",
			Namespace: "ml",
			UID:       types.UID("job-w0"),
			OwnerReferences: []metav1.OwnerReference{{
				APIVersion: "jobset.x-k8s.io/v1alpha2", Kind: "JobSet", Name: "train-run", UID: "js-1", Controller: &isCtrl,
			}},
		},
	}
	workerPod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "train-run-worker-0-pod",
			Namespace: "ml",
			OwnerReferences: []metav1.OwnerReference{{
				APIVersion: "batch/v1", Kind: "Job", Name: "train-run-worker-0", UID: "job-w0", Controller: &isCtrl,
			}},
		},
		Spec: corev1.PodSpec{
			Containers: []corev1.Container{{
				Name: "worker",
				Resources: corev1.ResourceRequirements{
					Requests: corev1.ResourceList{corev1.ResourceName("nvidia.com/gpu"): resource.MustParse("4")},
				},
			}},
		},
		Status: corev1.PodStatus{Phase: corev1.PodRunning},
	}

	useTestResourceCache(t, fake.NewClientset(workerJob, workerPod))
	cache := k8s.GetResourceCache()
	podsByNS := indexPodsByNamespace(cache, []string{"ml"})
	idx := indexAppOwnedActivePods(cache, []string{"ml"}, true, podsByNS, map[string]*unstructured.Unstructured{"ml/train-run": js})

	got := buildWorkloadAcceleratorRequests(js, cache, "jobset.x-k8s.io", "JobSet", "ml", "train-run", idx)
	if len(got) != 1 || got[0].ResourceKey != "nvidia.com/gpu" {
		t.Fatalf("jobset accelerators = %+v, want 1 nvidia.com/gpu entry", got)
	}
	if got[0].Requested == nil || *got[0].Requested != 4 {
		t.Fatalf("jobset requested = %v, want 4", got[0].Requested)
	}
	if got[0].TemplatePerPod != nil {
		t.Fatalf("heterogeneous jobset must omit templatePerPod, got %d", *got[0].TemplatePerPod)
	}
	if !got[0].declaredInTemplate {
		t.Fatalf("heterogeneous jobset entry must preserve declaredInTemplate=true")
	}
}

func TestFilterApplicationAccelerators_EnforcesPodListAndWorkloadRefRBAC(t *testing.T) {
	req4 := int64(4)
	perPod2 := int64(2)
	admissionOnly1 := int64(1)
	shared := &applicationsResponse{
		Applications: []appRow{{
			Key: "app:ml/chat",
			Workloads: []appWorkload{
				{
					Kind:      "Deployment",
					Namespace: "ml",
					Name:      "vllm",
					Accelerators: []appAcceleratorRequest{
						{ResourceKey: "nvidia.com/gpu", Requested: &req4, TemplatePerPod: &perPod2, declaredInTemplate: true},
						{ResourceKey: "nvidia.com/mig-1g.5gb", Requested: &admissionOnly1},
					},
				},
				{
					Kind:      "JobSet",
					Group:     "jobset.x-k8s.io",
					Namespace: "ml",
					Name:      "hetero-train",
					Accelerators: []appAcceleratorRequest{
						{ResourceKey: "nvidia.com/gpu", Requested: &req4, declaredInTemplate: true},
					},
				},
				{
					Kind:      "Rollout",
					Group:     "argoproj.io",
					Namespace: "ml",
					Name:      "canary-infer",
					Accelerators: []appAcceleratorRequest{
						{
							ResourceKey:        "nvidia.com/gpu",
							Requested:          &req4,
							TemplatePerPod:     &perPod2,
							declaredInTemplate: true,
							templateRef:        &appAcceleratorTemplateRef{group: "apps", resource: "deployments", namespace: "ml"},
						},
					},
				},
			},
		}},
	}

	srv := &Server{permCache: auth.NewPermissionCache().WithConnectionKey(currentPermissionConnection)}
	deniedPerms := &auth.UserPermissions{AllowedNamespaces: []string{"ml"}}
	deniedPerms.SetCanI("list", "", "pods", "ml", false)
	deniedPerms.SetCanI("get", "apps", "deployments", "ml", false)
	srv.seedUserPerms("restricted-reader", nil, deniedPerms)

	req := httptest.NewRequest(http.MethodGet, "/api/applications", nil)
	req = req.WithContext(auth.ContextWithUser(req.Context(), &auth.User{Username: "restricted-reader"}))

	filtered := srv.filterApplicationsForUser(req, shared)
	// Deployment keeps template-declared nvidia.com/gpu without Requested and drops admission-only MIG.
	gotDep := filtered.Applications[0].Workloads[0].Accelerators
	if len(gotDep) != 1 || gotDep[0].ResourceKey != "nvidia.com/gpu" || gotDep[0].Requested != nil || gotDep[0].TemplatePerPod == nil || *gotDep[0].TemplatePerPod != 2 {
		t.Fatalf("denied pods caller must strip Requested and admission-only keys, got %+v", gotDep)
	}
	// Heterogeneous JobSet retains its template-declared key with Requested=nil and TemplatePerPod=nil.
	gotJS := filtered.Applications[0].Workloads[1].Accelerators
	if len(gotJS) != 1 || gotJS[0].ResourceKey != "nvidia.com/gpu" || gotJS[0].Requested != nil || gotJS[0].TemplatePerPod != nil {
		t.Fatalf("heterogeneous jobset must retain template-declared entry when list pods denied, got %+v", gotJS)
	}
	// Rollout with workloadRef Deployment must hide both Pod requests and referenced Deployment template when both are denied.
	gotRollout := filtered.Applications[0].Workloads[2].Accelerators
	if len(gotRollout) != 0 {
		t.Fatalf("rollout workloadRef template must be withheld when get deployments is denied, got %+v", gotRollout)
	}
	// Shared cache slice must remain untouched.
	if len(shared.Applications[0].Workloads[0].Accelerators) != 2 || shared.Applications[0].Workloads[0].Accelerators[0].Requested == nil {
		t.Fatalf("filterApplicationAccelerators mutated shared cache entry")
	}

	// Caller with list pods=true, get deployments=false on a scaled-to-zero Rollout
	// must NOT see the hidden Deployment's accelerator key via requested=0.
	req0 := int64(0)
	zeroRolloutShared := &applicationsResponse{
		Applications: []appRow{{
			Key: "app:ml/zero-rollout",
			Workloads: []appWorkload{{
				Kind:      "Rollout",
				Group:     "argoproj.io",
				Namespace: "ml",
				Name:      "scaled-zero-canary",
				Accelerators: []appAcceleratorRequest{{
					ResourceKey:        "nvidia.com/gpu",
					Requested:          &req0,
					TemplatePerPod:     &perPod2,
					declaredInTemplate: true,
					templateRef:        &appAcceleratorTemplateRef{group: "apps", resource: "deployments", namespace: "ml"},
				}},
			}},
		}},
	}
	podsOnlyPerms := &auth.UserPermissions{AllowedNamespaces: []string{"ml"}}
	podsOnlyPerms.SetCanI("list", "", "pods", "ml", true)
	podsOnlyPerms.SetCanI("get", "apps", "deployments", "ml", false)
	srv.seedUserPerms("pods-only-reader", nil, podsOnlyPerms)
	podsOnlyReq := httptest.NewRequest(http.MethodGet, "/api/applications", nil)
	podsOnlyReq = podsOnlyReq.WithContext(auth.ContextWithUser(podsOnlyReq.Context(), &auth.User{Username: "pods-only-reader"}))
	if gotZeroRollout := srv.filterApplicationsForUser(podsOnlyReq, zeroRolloutShared).Applications[0].Workloads[0].Accelerators; len(gotZeroRollout) != 0 {
		t.Fatalf("pods-only caller on scaled-zero Rollout must not see hidden workloadRef key via requested=0, got %+v", gotZeroRollout)
	}

	// Caller with list pods + get deployments keeps all accelerator entries intact.
	allowedPerms := &auth.UserPermissions{AllowedNamespaces: []string{"ml"}}
	allowedPerms.SetCanI("list", "", "pods", "ml", true)
	allowedPerms.SetCanI("get", "apps", "deployments", "ml", true)
	srv.seedUserPerms("full-reader", nil, allowedPerms)
	allowedReq := httptest.NewRequest(http.MethodGet, "/api/applications", nil)
	allowedReq = allowedReq.WithContext(auth.ContextWithUser(allowedReq.Context(), &auth.User{Username: "full-reader"}))
	allowedFiltered := srv.filterApplicationsForUser(allowedReq, shared)
	keptDep := allowedFiltered.Applications[0].Workloads[0].Accelerators
	if len(keptDep) != 2 || keptDep[0].Requested == nil || *keptDep[0].Requested != 4 {
		t.Fatalf("allowed pods caller should keep all accelerator entries, got %+v", keptDep)
	}
	keptRollout := allowedFiltered.Applications[0].Workloads[2].Accelerators
	if len(keptRollout) != 1 || keptRollout[0].TemplatePerPod == nil || *keptRollout[0].TemplatePerPod != 2 {
		t.Fatalf("allowed workloadRef caller should keep templatePerPod, got %+v", keptRollout)
	}
}
