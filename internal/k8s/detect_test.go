package k8s

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	autoscalingv2 "k8s.io/api/autoscaling/v2"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	policyv1 "k8s.io/api/policy/v1"
	storagev1 "k8s.io/api/storage/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/client-go/kubernetes/fake"
)

// TestDetectProblems_PopulatesGroup pins that every built-in Problem
// emitted by DetectProblems carries the correct canonical API group.
//
// The summary_context issue index keys per-resource counts as
// "group|kind|ns|name" — a Problem with an empty Group collides with
// no real bucket, silently zeroing issueCount for that workload row.
// Pre-fix, all the built-in append-Problem sites omitted the field, so
// every broken Deployment/StatefulSet/DaemonSet/HPA/CronJob/Job
// reported issueCount: 0 in the AI list envelope — a regression
// against the pre-group-aware behavior.
//
// Construct one broken object per built-in kind, drive DetectProblems
// against a fake client, and assert each emitted Problem's Group
// matches the canonical group for its kind.
func TestDetectProblems_PopulatesGroup(t *testing.T) {
	defer ResetTestState()

	oneReplica := int32(1)
	minReplicas := int32(1)
	now := time.Now()
	jobStart := metav1.NewTime(now.Add(-2 * time.Hour))

	client := fake.NewClientset(
		// Deployment with unavailable replicas — triggers the
		// "X/Y available" Problem branch.
		&appsv1.Deployment{
			ObjectMeta: metav1.ObjectMeta{Name: "api", Namespace: "prod"},
			Spec:       appsv1.DeploymentSpec{Replicas: &oneReplica},
			Status: appsv1.DeploymentStatus{
				Replicas:            1,
				UnavailableReplicas: 1,
			},
		},
		// StatefulSet with readyReplicas < replicas.
		&appsv1.StatefulSet{
			ObjectMeta: metav1.ObjectMeta{Name: "db", Namespace: "prod"},
			Spec:       appsv1.StatefulSetSpec{Replicas: &oneReplica},
			Status: appsv1.StatefulSetStatus{
				Replicas:      1,
				ReadyReplicas: 0,
			},
		},
		// DaemonSet with numberUnavailable > 0.
		&appsv1.DaemonSet{
			ObjectMeta: metav1.ObjectMeta{Name: "logger", Namespace: "prod"},
			Status: appsv1.DaemonSetStatus{
				NumberUnavailable: 2,
			},
		},
		// HPA capped by maxReplicas — DetectHPAProblems flags
		// "maxed" when the controller reports TooManyReplicas.
		// The wrapper sets Group="autoscaling".
		&autoscalingv2.HorizontalPodAutoscaler{
			ObjectMeta: metav1.ObjectMeta{Name: "api", Namespace: "prod"},
			Spec: autoscalingv2.HorizontalPodAutoscalerSpec{
				MinReplicas: &minReplicas,
				MaxReplicas: 10,
			},
			Status: autoscalingv2.HorizontalPodAutoscalerStatus{
				CurrentReplicas: 10,
				DesiredReplicas: 10,
				Conditions: []autoscalingv2.HorizontalPodAutoscalerCondition{
					{Type: autoscalingv2.ScalingLimited, Status: corev1.ConditionTrue, Reason: "TooManyReplicas", Message: "the desired replica count is more than the maximum replica count"},
				},
			},
		},
		// Job with a terminal JobFailed condition.
		&batchv1.Job{
			ObjectMeta: metav1.ObjectMeta{Name: "migrate", Namespace: "prod", CreationTimestamp: jobStart},
			Status: batchv1.JobStatus{
				Conditions: []batchv1.JobCondition{
					{Type: batchv1.JobFailed, Status: corev1.ConditionTrue, Reason: "BackoffLimitExceeded"},
				},
			},
		},
	)

	if err := InitTestResourceCache(client); err != nil {
		t.Fatalf("InitTestResourceCache: %v", err)
	}
	cache := GetResourceCache()
	if cache == nil {
		t.Fatal("cache nil after init")
	}

	// Allow informers a brief moment to populate. The fake clientset
	// pre-seeds the store, but the lister types reconstruct via
	// informer events on a separate goroutine.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if hasAllProblemTypes(DetectProblems(cache, "prod")) {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}

	problems := DetectProblems(cache, "prod")

	wantGroup := map[string]string{
		"Deployment":              "apps",
		"StatefulSet":             "apps",
		"DaemonSet":               "apps",
		"HorizontalPodAutoscaler": "autoscaling",
		"Job":                     "batch",
	}

	got := make(map[string]string, len(problems))
	for _, p := range problems {
		// One Problem per kind is enough for the Group assertion;
		// duplicates (e.g. Deployment Available + ProgressDeadline)
		// must agree on Group so the last-write-wins shape is fine.
		got[p.Kind] = p.Group
	}

	for kind, want := range wantGroup {
		gotGroup, ok := got[kind]
		if !ok {
			t.Errorf("no Problem emitted for %s — fixture wiring broken; got %d problems: %+v", kind, len(problems), problems)
			continue
		}
		if gotGroup != want {
			t.Errorf("%s.Group = %q, want %q (summary_context index keys by group — empty Group zeros issueCount)", kind, gotGroup, want)
		}
	}
}

func hasAllProblemTypes(problems []Detection) bool {
	seen := map[string]bool{}
	for _, p := range problems {
		seen[p.Kind] = true
	}
	return seen["Deployment"] && seen["StatefulSet"] && seen["DaemonSet"] && seen["HorizontalPodAutoscaler"] && seen["Job"]
}

func TestDetectProblems_HPACannotScaleIncludesDiagnosis(t *testing.T) {
	defer ResetTestState()

	client := fake.NewClientset(&autoscalingv2.HorizontalPodAutoscaler{
		ObjectMeta: metav1.ObjectMeta{Name: "web", Namespace: "prod"},
		Spec:       autoscalingv2.HorizontalPodAutoscalerSpec{MaxReplicas: 10},
		Status: autoscalingv2.HorizontalPodAutoscalerStatus{
			CurrentReplicas: 3,
			DesiredReplicas: 3,
			Conditions: []autoscalingv2.HorizontalPodAutoscalerCondition{
				{Type: autoscalingv2.ScalingActive, Status: corev1.ConditionFalse, Reason: "FailedGetResourceMetric", Message: "failed to get cpu utilization: missing request for cpu"},
			},
		},
	})
	if err := InitTestResourceCache(client); err != nil {
		t.Fatalf("InitTestResourceCache: %v", err)
	}

	p := waitForProblem(t, "prod", "cannot-scale")
	if p.Kind != "HorizontalPodAutoscaler" || p.Name != "web" {
		t.Fatalf("problem subject = %s/%s/%s, want HPA/prod/web: %+v", p.Kind, p.Namespace, p.Name, p)
	}
	if !strings.Contains(p.Message, "FailedGetResourceMetric") {
		t.Fatalf("raw controller evidence was not preserved in Message: %+v", p)
	}
	if !strings.Contains(p.Cause, "CPU resource requests") {
		t.Fatalf("HPA cause = %q, want missing CPU requests diagnosis", p.Cause)
	}
	if !strings.Contains(p.Action, "Add CPU resource requests") {
		t.Fatalf("HPA action = %q, want request-setting next step", p.Action)
	}
}

func TestDetectProblems_ConfigSignals(t *testing.T) {
	// A Corefile is configuration, not a live problem: no rule in it becomes an
	// Issue at any scope, including rules that do break a Service's name.
	for name, corefile := range map[string]string{
		"template answering NXDOMAIN for a service name": `.:53 {
    template IN A product-catalog.astronomy-shop.svc.cluster.local {
        rcode NXDOMAIN
    }
    kubernetes cluster.local
}`,
		"rewrite of a service name": `.:53 {
    rewrite name product-catalog.astronomy-shop.svc.cluster.local blackhole.svc.cluster.local
    kubernetes cluster.local
}`,
		"rewrite of an outside name to a service": `.:53 {
    rewrite name regex .*\.nodes\.vcluster\.com kubernetes.default.svc.cluster.local
    kubernetes cluster.local
}`,
	} {
		t.Run("corefile is never an issue: "+name, func(t *testing.T) {
			defer ResetTestState()

			client := fake.NewClientset(&corev1.ConfigMap{
				ObjectMeta: metav1.ObjectMeta{Name: "coredns", Namespace: "kube-system", CreationTimestamp: metav1.NewTime(time.Now().Add(-10 * time.Minute))},
				Data:       map[string]string{"Corefile": corefile},
			})
			if err := InitTestResourceCache(client); err != nil {
				t.Fatalf("InitTestResourceCache: %v", err)
			}
			cache := GetResourceCache()
			for _, namespace := range []string{"", "astronomy-shop", "kube-system"} {
				for _, p := range DetectProblems(cache, namespace) {
					if p.Kind == "ConfigMap" && p.Name == "coredns" {
						t.Fatalf("DetectProblems(%q) reported the Corefile: %+v", namespace, p)
					}
				}
			}
			if rules, _ := CoreDNSRuleExcerpts(cache); len(rules) != 1 {
				t.Fatalf("CoreDNSRuleExcerpts = %+v, want the one rule as an excerpt", rules)
			}
		})
	}

	t.Run("env service port mismatch is context when workload is healthy", func(t *testing.T) {
		defer ResetTestState()

		replicas := int32(1)
		client := fake.NewClientset(
			&appsv1.Deployment{
				ObjectMeta: metav1.ObjectMeta{Name: "frontend", Namespace: "prod", CreationTimestamp: metav1.NewTime(time.Now().Add(-5 * time.Minute))},
				Spec: appsv1.DeploymentSpec{
					Replicas: &replicas,
					Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{Containers: []corev1.Container{{
						Name: "app",
						Env: []corev1.EnvVar{{
							Name:  "PRODUCT_CATALOG_ADDR",
							Value: "redis://product-catalog:8082/cache?token=super-secret",
						}},
					}}}},
				},
				Status: appsv1.DeploymentStatus{
					AvailableReplicas: 1,
					Conditions: []appsv1.DeploymentCondition{{
						Type:   appsv1.DeploymentAvailable,
						Status: corev1.ConditionTrue,
					}},
				},
			},
			&corev1.Service{
				ObjectMeta: metav1.ObjectMeta{Name: "product-catalog", Namespace: "prod"},
				Spec: corev1.ServiceSpec{
					Ports: []corev1.ServicePort{{Port: 8080}},
				},
			},
		)
		if err := InitTestResourceCache(client); err != nil {
			t.Fatalf("InitTestResourceCache: %v", err)
		}

		check := waitForEnvServiceCheck(t, "prod", "port_mismatch")
		if check.WorkloadKind != "Deployment" || check.WorkloadName != "frontend" || !strings.Contains(check.Message, "product-catalog:8082") || !strings.Contains(check.Message, "8080") {
			t.Fatalf("env Service mismatch context = %+v", check)
		}
		if check.Value != "product-catalog:8082" || strings.Contains(check.Value, "super-secret") {
			t.Fatalf("env Service check value = %q, want parsed host:port without query secret", check.Value)
		}
		for _, p := range DetectProblems(GetResourceCache(), "prod") {
			if p.Reason == "Service port mismatch" {
				t.Fatalf("healthy workload should not promote env Service mismatch to Issue: %+v", p)
			}
		}
	})

	t.Run("env service port mismatch becomes issue when workload is degraded", func(t *testing.T) {
		defer ResetTestState()

		replicas := int32(1)
		client := fake.NewClientset(
			&appsv1.Deployment{
				ObjectMeta: metav1.ObjectMeta{Name: "frontend", Namespace: "prod", CreationTimestamp: metav1.NewTime(time.Now().Add(-5 * time.Minute))},
				Spec: appsv1.DeploymentSpec{
					Replicas: &replicas,
					Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{Containers: []corev1.Container{{
						Name: "app",
						Env: []corev1.EnvVar{{
							Name:  "PRODUCT_CATALOG_ADDR",
							Value: "product-catalog:8082",
						}},
					}}}},
				},
				Status: appsv1.DeploymentStatus{
					UnavailableReplicas: 1,
					Conditions: []appsv1.DeploymentCondition{{
						Type:   appsv1.DeploymentAvailable,
						Status: corev1.ConditionFalse,
					}},
				},
			},
			&corev1.Service{
				ObjectMeta: metav1.ObjectMeta{Name: "product-catalog", Namespace: "prod"},
				Spec: corev1.ServiceSpec{
					Ports: []corev1.ServicePort{{Port: 8080}},
				},
			},
		)
		if err := InitTestResourceCache(client); err != nil {
			t.Fatalf("InitTestResourceCache: %v", err)
		}

		p := waitForProblem(t, "prod", "Service port mismatch")
		if p.Kind != "Deployment" || p.Name != "frontend" || !strings.Contains(p.Message, "product-catalog:8082") || !strings.Contains(p.Message, "8080") {
			t.Fatalf("env Service mismatch problem = %+v", p)
		}
	})

	t.Run("env service port mismatch becomes issue while a rollout's new pod is unavailable", func(t *testing.T) {
		defer ResetTestState()

		replicas := int32(2)
		client := fake.NewClientset(
			&appsv1.Deployment{
				ObjectMeta: metav1.ObjectMeta{Name: "frontend", Namespace: "prod", CreationTimestamp: metav1.NewTime(time.Now().Add(-5 * time.Minute)), Generation: 2},
				Spec: appsv1.DeploymentSpec{
					Replicas: &replicas,
					Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{Containers: []corev1.Container{{
						Name: "app",
						Env: []corev1.EnvVar{{
							Name:  "PRODUCT_CATALOG_ADDR",
							Value: "product-catalog:8082",
						}},
					}}}},
				},
				Status: appsv1.DeploymentStatus{
					ObservedGeneration:  2,
					Replicas:            3,
					UpdatedReplicas:     1,
					ReadyReplicas:       2,
					AvailableReplicas:   2,
					UnavailableReplicas: 1,
					Conditions: []appsv1.DeploymentCondition{{
						Type:   appsv1.DeploymentAvailable,
						Status: corev1.ConditionTrue,
					}, {
						Type:   appsv1.DeploymentProgressing,
						Status: corev1.ConditionTrue,
						Reason: "ReplicaSetUpdated",
					}},
				},
			},
			&corev1.Service{
				ObjectMeta: metav1.ObjectMeta{Name: "product-catalog", Namespace: "prod"},
				Spec: corev1.ServiceSpec{
					Ports: []corev1.ServicePort{{Port: 8080}},
				},
			},
		)
		if err := InitTestResourceCache(client); err != nil {
			t.Fatalf("InitTestResourceCache: %v", err)
		}

		p := waitForProblem(t, "prod", "Service port mismatch")
		if p.Kind != "Deployment" || p.Name != "frontend" {
			t.Fatalf("env Service mismatch problem = %+v", p)
		}
		for _, p := range DetectProblems(GetResourceCache(), "prod") {
			if p.Kind == "Deployment" && p.Name == "frontend" && strings.HasSuffix(p.Reason, " available") {
				t.Fatalf("surge pod with all desired replicas available must not raise a capacity row: %+v", p)
			}
		}
	})

	t.Run("cronjob env service port mismatch becomes issue when owned job failed", func(t *testing.T) {
		defer ResetTestState()

		controller := true
		blockOwnerDeletion := true
		client := fake.NewClientset(
			&batchv1.CronJob{
				ObjectMeta: metav1.ObjectMeta{Name: "sync", Namespace: "prod", UID: "cronjob-1", CreationTimestamp: metav1.NewTime(time.Now().Add(-5 * time.Minute))},
				Spec: batchv1.CronJobSpec{
					JobTemplate: batchv1.JobTemplateSpec{
						Spec: batchv1.JobSpec{
							Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{
								RestartPolicy: corev1.RestartPolicyNever,
								Containers: []corev1.Container{{
									Name: "app",
									Env: []corev1.EnvVar{{
										Name:  "PRODUCT_CATALOG_ADDR",
										Value: "product-catalog:8082",
									}},
								}},
							}},
						},
					},
				},
			},
			&batchv1.Job{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "sync-123",
					Namespace: "prod",
					OwnerReferences: []metav1.OwnerReference{{
						APIVersion:         "batch/v1",
						Kind:               "CronJob",
						Name:               "sync",
						UID:                "cronjob-1",
						Controller:         &controller,
						BlockOwnerDeletion: &blockOwnerDeletion,
					}},
				},
				Status: batchv1.JobStatus{
					Failed: 1,
					Conditions: []batchv1.JobCondition{{
						Type:   batchv1.JobFailed,
						Status: corev1.ConditionTrue,
					}},
				},
			},
			&corev1.Service{
				ObjectMeta: metav1.ObjectMeta{Name: "product-catalog", Namespace: "prod"},
				Spec:       corev1.ServiceSpec{Ports: []corev1.ServicePort{{Port: 8080}}},
			},
		)
		if err := InitTestResourceCache(client); err != nil {
			t.Fatalf("InitTestResourceCache: %v", err)
		}

		p := waitForProblem(t, "prod", "Service port mismatch")
		if p.Kind != "CronJob" || p.Name != "sync" || !strings.Contains(p.Message, "product-catalog:8082") {
			t.Fatalf("CronJob env Service mismatch problem = %+v", p)
		}
	})

	t.Run("missing env service ref becomes warning issue even when caller is healthy", func(t *testing.T) {
		defer ResetTestState()

		replicas := int32(1)
		client := fake.NewClientset(&appsv1.Deployment{
			ObjectMeta: metav1.ObjectMeta{Name: "frontend", Namespace: "prod", CreationTimestamp: metav1.NewTime(time.Now().Add(-5 * time.Minute))},
			Spec: appsv1.DeploymentSpec{
				Replicas: &replicas,
				Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{Containers: []corev1.Container{{
					Name: "app",
					Env: []corev1.EnvVar{{
						Name:  "AD_SERVICE_ADDR",
						Value: "ad:8080",
					}},
				}}}},
			},
			Status: appsv1.DeploymentStatus{
				AvailableReplicas: 1,
				Conditions: []appsv1.DeploymentCondition{{
					Type:   appsv1.DeploymentAvailable,
					Status: corev1.ConditionTrue,
				}},
			},
		})
		if err := InitTestResourceCache(client); err != nil {
			t.Fatalf("InitTestResourceCache: %v", err)
		}

		p := waitForProblem(t, "prod", "Missing referenced Service")
		if p.Kind != "Deployment" || p.Name != "frontend" || p.Severity != "warning" || !strings.Contains(p.Message, "Service/ad does not exist") {
			t.Fatalf("missing env Service problem = %+v", p)
		}
	})

	t.Run("node address endpoint is not treated as missing service", func(t *testing.T) {
		defer ResetTestState()

		client := fake.NewClientset(
			&corev1.Node{
				ObjectMeta: metav1.ObjectMeta{Name: "kind-node-1"},
				Status: corev1.NodeStatus{Addresses: []corev1.NodeAddress{
					{Type: corev1.NodeHostName, Address: "kind-node-1"},
					{Type: corev1.NodeInternalDNS, Address: "radar-gitops-demo-control-plane"},
				}},
			},
			&appsv1.DaemonSet{
				ObjectMeta: metav1.ObjectMeta{Name: "kindnet", Namespace: "kube-system", CreationTimestamp: metav1.NewTime(time.Now().Add(-5 * time.Minute))},
				Spec: appsv1.DaemonSetSpec{
					Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{Containers: []corev1.Container{{
						Name: "kindnet",
						Env: []corev1.EnvVar{{
							Name:  "CONTROL_PLANE_ENDPOINT",
							Value: "radar-gitops-demo-control-plane:6443",
						}},
					}}}},
				},
				Status: appsv1.DaemonSetStatus{
					DesiredNumberScheduled: 1,
					NumberUnavailable:      1,
				},
			},
		)
		if err := InitTestResourceCache(client); err != nil {
			t.Fatalf("InitTestResourceCache: %v", err)
		}

		time.Sleep(200 * time.Millisecond)
		for _, c := range FindEnvServiceRefChecks(GetResourceCache(), "kube-system") {
			if c.Status == "missing_service" {
				t.Fatalf("node address endpoint should not emit missing_service check: %+v", c)
			}
		}
		for _, p := range DetectProblems(GetResourceCache(), "kube-system") {
			if p.Reason == "Missing referenced Service" {
				t.Fatalf("node address endpoint should not promote to Issue: %+v", p)
			}
		}
	})

	t.Run("cross namespace env service ref is not promoted to issue", func(t *testing.T) {
		defer ResetTestState()

		replicas := int32(1)
		client := fake.NewClientset(&appsv1.Deployment{
			ObjectMeta: metav1.ObjectMeta{Name: "frontend", Namespace: "prod", CreationTimestamp: metav1.NewTime(time.Now().Add(-5 * time.Minute))},
			Spec: appsv1.DeploymentSpec{
				Replicas: &replicas,
				Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{Containers: []corev1.Container{{
					Name: "app",
					Env: []corev1.EnvVar{{
						Name:  "PRODUCT_CATALOG_ADDR",
						Value: "product-catalog.shared.svc.cluster.local:8082",
					}},
				}}}},
			},
			Status: appsv1.DeploymentStatus{
				UnavailableReplicas: 1,
				Conditions: []appsv1.DeploymentCondition{{
					Type:   appsv1.DeploymentAvailable,
					Status: corev1.ConditionFalse,
				}},
			},
		})
		if err := InitTestResourceCache(client); err != nil {
			t.Fatalf("InitTestResourceCache: %v", err)
		}

		check := waitForEnvServiceCheck(t, "prod", "cross_namespace_unverified")
		if check.ServiceNamespace != "shared" || check.ServiceName != "product-catalog" || check.ServicePorts != nil {
			t.Fatalf("cross-namespace env Service check leaked target details: %+v", check)
		}
		for _, p := range DetectProblems(GetResourceCache(), "prod") {
			if p.Reason == "Service port mismatch" || p.Reason == "Missing referenced Service" {
				t.Fatalf("cross-namespace env Service check should not promote to Issue: %+v", p)
			}
		}
	})
}

func waitForEnvServiceCheck(t *testing.T, namespace, status string) EnvServiceRefCheck {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	var checks []EnvServiceRefCheck
	for time.Now().Before(deadline) {
		checks = FindEnvServiceRefChecks(GetResourceCache(), namespace)
		for _, c := range checks {
			if c.Status == status {
				return c
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("env Service check status %q not found in namespace %q; got %+v", status, namespace, checks)
	return EnvServiceRefCheck{}
}

func waitForProblem(t *testing.T, namespace, reason string) Detection {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	var problems []Detection
	for time.Now().Before(deadline) {
		problems = DetectProblems(GetResourceCache(), namespace)
		for _, p := range problems {
			if p.Reason == reason {
				return p
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("problem reason %q not found in namespace %q; got %+v", reason, namespace, problems)
	return Detection{}
}

func TestParseEnvServiceRefTrimsSuffixes(t *testing.T) {
	cases := []struct {
		name      string
		value     string
		wantName  string
		wantNS    string
		wantPort  int32
		wantFound bool
	}{
		{
			name:      "plain path",
			value:     "product-catalog:8080/health",
			wantName:  "product-catalog",
			wantNS:    "prod",
			wantPort:  8080,
			wantFound: true,
		},
		{
			name:      "query before path",
			value:     "product-catalog:8080?ready=true/extra",
			wantName:  "product-catalog",
			wantNS:    "prod",
			wantPort:  8080,
			wantFound: true,
		},
		{
			name:      "fragment",
			value:     "product-catalog.prod.svc.cluster.local:8080#main",
			wantName:  "product-catalog",
			wantNS:    "prod",
			wantPort:  8080,
			wantFound: true,
		},
		{
			name:      "two part same namespace rejected as ambiguous external host",
			value:     "product-catalog.prod:8080",
			wantFound: false,
		},
		{
			name:      "two part other namespace rejected as ambiguous external host",
			value:     "product-catalog.shared:8080",
			wantFound: false,
		},
		{
			name:      "external two label host rejected",
			value:     "api.github:8080",
			wantFound: false,
		},
		{
			name:      "url scheme uses host",
			value:     "http://product-catalog.prod.svc.cluster.local:8080/health?ready=true",
			wantName:  "product-catalog",
			wantNS:    "prod",
			wantPort:  8080,
			wantFound: true,
		},
		{
			name:      "bad port",
			value:     "product-catalog:abc/health",
			wantFound: false,
		},
		{
			name:      "ip literal",
			value:     "10.0.0.5:8080",
			wantFound: false,
		},
		{
			name:      "localhost rejected",
			value:     "localhost:8080",
			wantFound: false,
		},
		{
			name:      "localhost url rejected",
			value:     "http://localhost:3000/health",
			wantFound: false,
		},
		{
			name:      "localhost trailing dot rejected",
			value:     "LOCALHOST.:9090",
			wantFound: false,
		},
		{
			name:      "three part non service dns",
			value:     "product-catalog.prod.example:8080",
			wantFound: false,
		},
		{
			name:      "external svc tld rejected",
			value:     "foo.bar.svc.example.com:8080",
			wantFound: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := parseEnvServiceRef(tc.value, "prod")
			if ok != tc.wantFound {
				t.Fatalf("parseEnvServiceRef(%q) ok = %v, want %v; got %+v", tc.value, ok, tc.wantFound, got)
			}
			if !tc.wantFound {
				return
			}
			if got.name != tc.wantName || got.namespace != tc.wantNS || got.port != tc.wantPort {
				t.Fatalf("parseEnvServiceRef(%q) = %+v, want name=%q namespace=%q port=%d", tc.value, got, tc.wantName, tc.wantNS, tc.wantPort)
			}
		})
	}
}

func TestFindEnvServiceRefChecks_SplitHostPort(t *testing.T) {
	// findEnvServiceRefChecks only emits checks for broken references
	// (missing_service, port_mismatch, cross_namespace_unverified). Valid
	// connections are silent. These sub-tests confirm that the _HOST + _PORT
	// pairing correctly synthesises host:port before the resolution step, so
	// broken split-config patterns surface the same way broken combined ones do.

	t.Run("missing service detected via split host+port", func(t *testing.T) {
		defer ResetTestState()
		replicas := int32(1)
		// flagd Service does NOT exist — expect missing_service on FLAGD_HOST.
		client := fake.NewClientset(&appsv1.Deployment{
			ObjectMeta: metav1.ObjectMeta{
				Name:              "frontend",
				Namespace:         "prod",
				CreationTimestamp: metav1.NewTime(time.Now().Add(-5 * time.Minute)),
			},
			Spec: appsv1.DeploymentSpec{
				Replicas: &replicas,
				Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{Containers: []corev1.Container{{
					Name: "app",
					Env: []corev1.EnvVar{
						{Name: "FLAGD_HOST", Value: "flagd"},
						{Name: "FLAGD_PORT", Value: "8013"},
						// unpaired _HOST with no port — must not produce a check
						{Name: "ORPHAN_HOST", Value: "some-host"},
					},
				}}}},
			},
			Status: appsv1.DeploymentStatus{
				UnavailableReplicas: 1,
				Conditions:          []appsv1.DeploymentCondition{{Type: appsv1.DeploymentAvailable, Status: corev1.ConditionFalse}},
			},
		})
		if err := InitTestResourceCache(client); err != nil {
			t.Fatalf("InitTestResourceCache: %v", err)
		}
		c := waitForEnvServiceCheck(t, "prod", "missing_service")
		if c.EnvName != "FLAGD_HOST" {
			t.Errorf("EnvName = %q, want FLAGD_HOST", c.EnvName)
		}
		if c.PortEnv != "FLAGD_PORT" || c.Value != "flagd:8013" || !strings.Contains(c.Message, "FLAGD_HOST=flagd and FLAGD_PORT=8013") {
			t.Errorf("split source lost: %+v", c)
		}
		if c.ServiceName != "flagd" {
			t.Errorf("ServiceName = %q, want flagd", c.ServiceName)
		}
		if c.ReferencedPort != 8013 {
			t.Errorf("ReferencedPort = %d, want 8013", c.ReferencedPort)
		}
	})

	t.Run("port mismatch detected via split host+port", func(t *testing.T) {
		defer ResetTestState()
		replicas := int32(1)
		// flagd Service exists but on port 9090, not 8013 — expect port_mismatch.
		client := fake.NewClientset(
			&appsv1.Deployment{
				ObjectMeta: metav1.ObjectMeta{
					Name:              "frontend",
					Namespace:         "prod",
					CreationTimestamp: metav1.NewTime(time.Now().Add(-5 * time.Minute)),
				},
				Spec: appsv1.DeploymentSpec{
					Replicas: &replicas,
					Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{Containers: []corev1.Container{{
						Name: "app",
						Env: []corev1.EnvVar{
							{Name: "FLAGD_HOST", Value: "flagd"},
							{Name: "FLAGD_PORT", Value: "8013"},
						},
					}}}},
				},
				Status: appsv1.DeploymentStatus{
					UnavailableReplicas: 1,
					Conditions:          []appsv1.DeploymentCondition{{Type: appsv1.DeploymentAvailable, Status: corev1.ConditionFalse}},
				},
			},
			&corev1.Service{
				ObjectMeta: metav1.ObjectMeta{Name: "flagd", Namespace: "prod"},
				Spec:       corev1.ServiceSpec{Ports: []corev1.ServicePort{{Port: 9090}}},
			},
		)
		if err := InitTestResourceCache(client); err != nil {
			t.Fatalf("InitTestResourceCache: %v", err)
		}
		c := waitForEnvServiceCheck(t, "prod", "port_mismatch")
		if c.EnvName != "FLAGD_HOST" {
			t.Errorf("EnvName = %q, want FLAGD_HOST", c.EnvName)
		}
		if c.ReferencedPort != 8013 {
			t.Errorf("ReferencedPort = %d, want 8013", c.ReferencedPort)
		}
	})

	t.Run("valid split host+port produces no check", func(t *testing.T) {
		defer ResetTestState()
		replicas := int32(1)
		// flagd Service exists on correct port — no check emitted.
		client := fake.NewClientset(
			&appsv1.Deployment{
				ObjectMeta: metav1.ObjectMeta{
					Name:              "frontend",
					Namespace:         "prod",
					CreationTimestamp: metav1.NewTime(time.Now().Add(-5 * time.Minute)),
				},
				Spec: appsv1.DeploymentSpec{
					Replicas: &replicas,
					Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{Containers: []corev1.Container{{
						Name: "app",
						Env: []corev1.EnvVar{
							{Name: "FLAGD_HOST", Value: "flagd"},
							{Name: "FLAGD_PORT", Value: "8013"},
						},
					}}}},
				},
			},
			&corev1.Service{
				ObjectMeta: metav1.ObjectMeta{Name: "flagd", Namespace: "prod"},
				Spec:       corev1.ServiceSpec{Ports: []corev1.ServicePort{{Port: 8013}}},
			},
		)
		if err := InitTestResourceCache(client); err != nil {
			t.Fatalf("InitTestResourceCache: %v", err)
		}
		// Give cache time to sync, then assert no checks.
		time.Sleep(200 * time.Millisecond)
		checks := FindEnvServiceRefChecks(GetResourceCache(), "prod")
		if len(checks) != 0 {
			t.Errorf("expected no checks for valid split host+port, got %+v", checks)
		}
	})

	t.Run("host with embedded port is not double-suffixed by _PORT sibling", func(t *testing.T) {
		defer ResetTestState()
		replicas := int32(1)
		// FLAGD_HOST already carries :9090; a FLAGD_PORT sibling must NOT turn it
		// into flagd:9090:8013 (which parses as an invalid multi-colon host and
		// would silently drop the reference). The embedded port wins, so the
		// mismatch against the Service's 7000 surfaces on port 9090.
		client := fake.NewClientset(
			&appsv1.Deployment{
				ObjectMeta: metav1.ObjectMeta{
					Name:              "frontend",
					Namespace:         "prod",
					CreationTimestamp: metav1.NewTime(time.Now().Add(-5 * time.Minute)),
				},
				Spec: appsv1.DeploymentSpec{
					Replicas: &replicas,
					Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{Containers: []corev1.Container{{
						Name: "app",
						Env: []corev1.EnvVar{
							{Name: "FLAGD_HOST", Value: "flagd:9090"},
							{Name: "FLAGD_PORT", Value: "8013"},
						},
					}}}},
				},
				Status: appsv1.DeploymentStatus{
					UnavailableReplicas: 1,
					Conditions:          []appsv1.DeploymentCondition{{Type: appsv1.DeploymentAvailable, Status: corev1.ConditionFalse}},
				},
			},
			&corev1.Service{
				ObjectMeta: metav1.ObjectMeta{Name: "flagd", Namespace: "prod"},
				Spec:       corev1.ServiceSpec{Ports: []corev1.ServicePort{{Port: 7000}}},
			},
		)
		if err := InitTestResourceCache(client); err != nil {
			t.Fatalf("InitTestResourceCache: %v", err)
		}
		c := waitForEnvServiceCheck(t, "prod", "port_mismatch")
		if c.EnvName != "FLAGD_HOST" {
			t.Errorf("EnvName = %q, want FLAGD_HOST", c.EnvName)
		}
		if c.ReferencedPort != 9090 {
			t.Errorf("ReferencedPort = %d, want 9090 (embedded port, not the _PORT sibling)", c.ReferencedPort)
		}
	})
}

func TestContainerPortIndex(t *testing.T) {
	envs := []corev1.EnvVar{
		{Name: "FLAGD_HOST", Value: "flagd"},
		{Name: "FLAGD_PORT", Value: "8013"},
		{Name: "OTEL_COLLECTOR_HOST", Value: "otel-collector"},
		{Name: "OTEL_COLLECTOR_PORT", Value: "4317"},
		{Name: "BAD_PORT", Value: "notanumber"},
		{Name: "ZERO_PORT", Value: "0"},
		{Name: "HIGH_PORT", Value: "99999"},
		{Name: "EMPTY_PORT", Value: ""},
	}
	idx := containerPortIndex(envs)
	cases := []struct {
		prefix string
		want   string
		found  bool
	}{
		{"FLAGD", "8013", true},
		{"OTEL_COLLECTOR", "4317", true},
		{"BAD", "", false},
		{"ZERO", "", false},
		{"HIGH", "", false},
		{"EMPTY", "", false},
	}
	for _, tc := range cases {
		got, ok := idx[tc.prefix]
		if ok != tc.found || got.value != tc.want {
			t.Errorf("containerPortIndex[%q] = (%q, %v), want (%q, %v)", tc.prefix, got.value, ok, tc.want, tc.found)
		}
	}
}

func TestDetectProblems_OperationalSignals(t *testing.T) {
	defer ResetTestState()

	now := time.Now()
	old := metav1.NewTime(now.Add(-10 * time.Minute))
	jobFailedAt := metav1.NewTime(now.Add(-2 * time.Minute))

	client := fake.NewClientset(
		&corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Name: "crashy", Namespace: "prod", CreationTimestamp: old},
			Status: corev1.PodStatus{
				Phase: corev1.PodRunning,
				ContainerStatuses: []corev1.ContainerStatus{{
					Name:         "app",
					RestartCount: 3,
					State: corev1.ContainerState{
						Waiting: &corev1.ContainerStateWaiting{Reason: "CrashLoopBackOff"},
					},
					LastTerminationState: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{
						Reason: "Error", ExitCode: 127,
						StartedAt: metav1.NewTime(now.Add(-3 * time.Second)), FinishedAt: metav1.NewTime(now.Add(-2 * time.Second)),
					}},
				}},
			},
		},
		&corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Name: "not-ready", Namespace: "prod", Labels: map[string]string{"app": "not-ready"}, CreationTimestamp: old},
			Status: corev1.PodStatus{
				Phase: corev1.PodRunning,
				Conditions: []corev1.PodCondition{{
					Type:   corev1.PodReady,
					Status: corev1.ConditionFalse,
				}},
			},
		},
		&corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Name: "api", Namespace: "prod", Labels: map[string]string{"app": "api"}, CreationTimestamp: old},
			Spec: corev1.PodSpec{Containers: []corev1.Container{{
				Name:  "app",
				Ports: []corev1.ContainerPort{{Name: "admin", ContainerPort: 9090}},
			}}},
			Status: corev1.PodStatus{
				Phase: corev1.PodRunning,
				Conditions: []corev1.PodCondition{{
					Type:   corev1.PodReady,
					Status: corev1.ConditionTrue,
				}},
			},
		},
		&corev1.Service{
			ObjectMeta: metav1.ObjectMeta{Name: "empty", Namespace: "prod", CreationTimestamp: old},
			Spec: corev1.ServiceSpec{
				Selector: map[string]string{"app": "missing"},
				Ports:    []corev1.ServicePort{{Port: 80}},
			},
		},
		&corev1.Service{
			ObjectMeta: metav1.ObjectMeta{Name: "not-ready", Namespace: "prod", CreationTimestamp: old},
			Spec: corev1.ServiceSpec{
				Selector: map[string]string{"app": "not-ready"},
				Ports:    []corev1.ServicePort{{Port: 80}},
			},
		},
		&corev1.Service{
			ObjectMeta: metav1.ObjectMeta{Name: "api", Namespace: "prod", CreationTimestamp: old},
			Spec: corev1.ServiceSpec{
				Selector: map[string]string{"app": "api"},
				Ports: []corev1.ServicePort{{
					Port:       80,
					TargetPort: intstr.FromString("http"),
				}},
			},
		},
		&corev1.PersistentVolumeClaim{
			ObjectMeta: metav1.ObjectMeta{Name: "data", Namespace: "prod", CreationTimestamp: old},
			Status:     corev1.PersistentVolumeClaimStatus{Phase: corev1.ClaimLost},
		},
		&batchv1.Job{
			ObjectMeta: metav1.ObjectMeta{Name: "migrate", Namespace: "prod", CreationTimestamp: old},
			Status: batchv1.JobStatus{
				Conditions: []batchv1.JobCondition{{
					Type:               batchv1.JobFailed,
					Status:             corev1.ConditionTrue,
					Reason:             "BackoffLimitExceeded",
					Message:            "Job has reached the specified backoff limit",
					LastTransitionTime: jobFailedAt,
				}},
			},
		},
	)

	if err := InitTestResourceCache(client); err != nil {
		t.Fatalf("InitTestResourceCache: %v", err)
	}
	cache := GetResourceCache()
	if cache == nil {
		t.Fatal("cache nil after init")
	}

	deadline := time.Now().Add(2 * time.Second)
	var problems []Detection
	for time.Now().Before(deadline) {
		problems = DetectProblems(cache, "prod")
		if hasProblem(problems, "Pod", "crashy", "CrashLoopBackOff") &&
			hasProblem(problems, "Service", "empty", "Selector matches no pods") &&
			hasProblem(problems, "Service", "not-ready", "0/1 selected pods ready") &&
			hasProblem(problems, "Service", "api", "Unresolved named targetPort: http") &&
			hasProblem(problems, "PersistentVolumeClaim", "data", "Lost") &&
			hasProblem(problems, "Job", "migrate", "BackoffLimitExceeded") {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}

	assertProblem(t, problems, "Pod", "crashy", "CrashLoopBackOff", "critical")
	if got, ok := lookupProblem(problems, "Pod", "crashy", "CrashLoopBackOff"); !ok || !strings.Contains(got.Cause, "code 127") || !strings.Contains(got.Action, "command/args") {
		t.Fatalf("crashy diagnosis = %+v, want exit-code cause/action", got)
	}
	// "Selector matches no pods" is warning, not critical — could be a
	// deliberately scaled-to-zero workload. The "0/N selected pods ready"
	// case below stays critical (workload exists, routing is actually
	// broken).
	assertProblem(t, problems, "Service", "empty", "Selector matches no pods", "warning")
	assertProblem(t, problems, "Service", "not-ready", "0/1 selected pods ready", "critical")
	assertProblem(t, problems, "Service", "api", "Unresolved named targetPort: http", "high")
	assertProblem(t, problems, "PersistentVolumeClaim", "data", "Lost", "critical")
	assertProblem(t, problems, "Job", "migrate", "BackoffLimitExceeded", "critical")
}

// TestJobDetection_AgeAloneIsNotFailure guards that a long-running active Job
// with no failure evidence is not reported as a failure, while a Job that has
// truly failed — or whose pods are failing — still surfaces.
func TestJobDetection_AgeAloneIsNotFailure(t *testing.T) {
	defer ResetTestState()

	now := time.Now()
	jobCtrl := true
	// Healthy, long-running active Job: 12h old, one active pod, nothing failed
	// or succeeded, no terminal condition. This is work in progress.
	healthy := &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{Name: "training", Namespace: "prod", UID: "training-uid", CreationTimestamp: metav1.NewTime(now.Add(-12 * time.Hour))},
		Status:     batchv1.JobStatus{Active: 1},
	}
	// Truly failed Job: a terminal JobFailed condition.
	failed := &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{Name: "migrate", Namespace: "prod", UID: "migrate-uid", CreationTimestamp: metav1.NewTime(now.Add(-2 * time.Hour))},
		Status: batchv1.JobStatus{
			Conditions: []batchv1.JobCondition{{Type: batchv1.JobFailed, Status: corev1.ConditionTrue, Reason: "BackoffLimitExceeded", Message: "Job has reached the specified backoff limit", LastTransitionTime: metav1.NewTime(now.Add(-time.Minute))}},
		},
	}
	// A still-active Job whose pod is crash-looping: no terminal condition yet,
	// but the failing pod is real evidence and must still surface (on the pod).
	crashJob := &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{Name: "importer", Namespace: "prod", UID: "importer-uid", CreationTimestamp: metav1.NewTime(now.Add(-2 * time.Hour))},
		Status:     batchv1.JobStatus{Active: 1},
	}
	crashPod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name: "importer-abc", Namespace: "prod", CreationTimestamp: metav1.NewTime(now.Add(-2 * time.Hour)),
			OwnerReferences: []metav1.OwnerReference{{APIVersion: "batch/v1", Kind: "Job", Name: "importer", UID: "importer-uid", Controller: &jobCtrl}},
		},
		Status: corev1.PodStatus{
			Phase: corev1.PodRunning,
			ContainerStatuses: []corev1.ContainerStatus{{
				Name:         "app",
				RestartCount: 5,
				State:        corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "CrashLoopBackOff"}},
				LastTerminationState: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{
					Reason: "Error", ExitCode: 1,
					StartedAt: metav1.NewTime(now.Add(-3 * time.Second)), FinishedAt: metav1.NewTime(now.Add(-2 * time.Second)),
				}},
			}},
		},
	}

	client := fake.NewClientset(healthy, failed, crashJob, crashPod)
	if err := InitTestResourceCache(client); err != nil {
		t.Fatalf("InitTestResourceCache: %v", err)
	}
	cache := GetResourceCache()
	if cache == nil {
		t.Fatal("cache nil after init")
	}

	deadline := time.Now().Add(2 * time.Second)
	var problems []Detection
	for time.Now().Before(deadline) {
		problems = DetectProblems(cache, "prod")
		if hasProblem(problems, "Job", "migrate", "BackoffLimitExceeded") &&
			hasProblem(problems, "Pod", "importer-abc", "CrashLoopBackOff") {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}

	// Done-when #1: a healthy long-running Job produces no failure row.
	for _, p := range problems {
		if p.Kind == "Job" && p.Name == "training" {
			t.Fatalf("healthy long-running Job should produce no problem, got %+v", p)
		}
	}
	// Done-when #2: a truly failed Job still surfaces, and a failing pod of an
	// otherwise-active Job still surfaces on the pod.
	assertProblem(t, problems, "Job", "migrate", "BackoffLimitExceeded", "critical")
	assertProblem(t, problems, "Pod", "importer-abc", "CrashLoopBackOff", "critical")
	// The active crash-looping Job gets no Job-level row of its own (its evidence
	// is the pod); age alone never fabricates one.
	for _, p := range problems {
		if p.Kind == "Job" && p.Name == "importer" {
			t.Fatalf("active Job with a failing pod should carry no Job-level failure row, got %+v", p)
		}
	}
}

func TestPodsMatchingServiceExcludesSucceededPods(t *testing.T) {
	svc := &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{Name: "worker", Namespace: "prod"},
		Spec:       corev1.ServiceSpec{Selector: map[string]string{"app": "worker"}},
	}
	mkPod := func(name string, phase corev1.PodPhase) *corev1.Pod {
		return &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "prod", Labels: map[string]string{"app": "worker"}},
			Status:     corev1.PodStatus{Phase: phase},
		}
	}

	// Succeeded (completed Job) pods are excluded; Failed pods are kept so a
	// Service backed only by failed pods still reads as a real outage.
	matched := podsMatchingService(svc, []*corev1.Pod{
		mkPod("done", corev1.PodSucceeded),
		mkPod("crashed", corev1.PodFailed),
		mkPod("serving", corev1.PodRunning),
	})
	gotNames := map[string]bool{}
	for _, p := range matched {
		gotNames[p.Name] = true
	}
	if len(matched) != 2 || !gotNames["serving"] || !gotNames["crashed"] {
		t.Fatalf("expected serving+crashed to match (Succeeded excluded), got %d: %+v", len(matched), matched)
	}

	// A Service backed solely by a completed Job pod must select no endpoints.
	if got := podsMatchingService(svc, []*corev1.Pod{mkPod("done", corev1.PodSucceeded)}); len(got) != 0 {
		t.Fatalf("Service matching only a completed Job pod should select no endpoints, got %d", len(got))
	}

	// ...but the selector DID match a completed pod, so the zero-endpoint message
	// can say so instead of the false "matches no pods".
	if !selectorMatchesSucceededPod(svc, []*corev1.Pod{mkPod("done", corev1.PodSucceeded)}) {
		t.Fatal("selectorMatchesSucceededPod should detect a matching completed pod")
	}
	if selectorMatchesSucceededPod(svc, []*corev1.Pod{mkPod("serving", corev1.PodRunning)}) {
		t.Fatal("selectorMatchesSucceededPod should be false when matches are not Succeeded")
	}
}

func TestImagePullDiagnosis(t *testing.T) {
	cases := []struct {
		name      string
		reason    string
		message   string
		wantCause string
		wantActs  []string
	}{
		{
			name:      "not found",
			reason:    "ImagePullBackOff",
			message:   `Back-off pulling image "reg.io/team/api:v2": failed to resolve reference "reg.io/team/api:v2": not found`,
			wantCause: "Image not found: reg.io/team/api:v2",
			wantActs:  []string{"repository and tag"},
		},
		{
			name:      "auth wins over not found",
			reason:    "ErrImagePull",
			message:   `failed to pull image "priv.io/app:v1": not found: authentication required`,
			wantCause: "Not authorized to pull image: priv.io/app:v1",
			wantActs:  []string{"imagePullSecrets", "repository/tag"},
		},
		{
			name:      "registry unreachable",
			reason:    "ImagePullBackOff",
			message:   `failed to pull image "reg.io/app:v1": dial tcp: lookup reg.io: no such host`,
			wantCause: "Registry unreachable: reg.io/app:v1",
			wantActs:  []string{"DNS"},
		},
		{
			name:      "rate limited",
			reason:    "ImagePullBackOff",
			message:   `toomanyrequests: rate limit exceeded for image "reg.io/app:v1"`,
			wantCause: "Registry rate-limited: reg.io/app:v1",
			wantActs:  []string{"authenticated"},
		},
		{
			name:      "invalid reference",
			reason:    "InvalidImageName",
			message:   `Failed to apply default image tag "bad image": invalid reference format`,
			wantCause: "Image reference is invalid",
			wantActs:  []string{"syntax"},
		},
		{
			name:    "unknown shape",
			reason:  "ImagePullBackOff",
			message: `some novel kubelet error for image "reg.io/app:v1"`,
		},
		{
			name:    "non image pull reason",
			reason:  "CrashLoopBackOff",
			message: `not found`,
		},
		{
			name:    "status code not embedded in tag",
			reason:  "ImagePullBackOff",
			message: `failed to pull image "reg.io/app:v401": unexpected response`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cause, action := imagePullDiagnosis(tc.reason, tc.message)
			if cause != tc.wantCause {
				t.Fatalf("cause = %q, want %q", cause, tc.wantCause)
			}
			if len(tc.wantActs) == 0 {
				if action != "" {
					t.Fatalf("action = %q, want empty", action)
				}
				return
			}
			for _, wantAct := range tc.wantActs {
				if !strings.Contains(action, wantAct) {
					t.Fatalf("action = %q, want substring %q", action, wantAct)
				}
			}
		})
	}
}

func TestDetectProblems_ImagePullDiagnosis(t *testing.T) {
	defer ResetTestState()

	old := metav1.NewTime(time.Now().Add(-10 * time.Minute))
	client := fake.NewClientset(&corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "private", Namespace: "prod", CreationTimestamp: old},
		Status: corev1.PodStatus{
			Phase: corev1.PodPending,
			ContainerStatuses: []corev1.ContainerStatus{{
				Name: "app",
				State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{
					Reason:  "ImagePullBackOff",
					Message: `failed to pull image "priv.io/app:v1": denied: requested access to the resource is denied`,
				}},
			}},
		},
	})

	if err := InitTestResourceCache(client); err != nil {
		t.Fatalf("InitTestResourceCache: %v", err)
	}
	cache := GetResourceCache()
	deadline := time.Now().Add(2 * time.Second)
	var problems []Detection
	for time.Now().Before(deadline) {
		problems = DetectProblems(cache, "prod")
		if hasProblem(problems, "Pod", "private", "ImagePullBackOff") {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}

	got, ok := lookupProblem(problems, "Pod", "private", "ImagePullBackOff")
	if !ok {
		t.Fatalf("missing image pull problem: %+v", problems)
	}
	if got.Cause != "Not authorized to pull image: priv.io/app:v1" || !strings.Contains(got.Action, "imagePullSecrets") {
		t.Fatalf("image pull diagnosis = %+v, want auth cause/action", got)
	}
	if !strings.Contains(got.Message, "requested access") {
		t.Fatalf("raw kubelet message should be preserved, got %q", got.Message)
	}
}

func TestDetectProblems_ProbeFailures(t *testing.T) {
	defer ResetTestState()

	now := time.Now()
	old := metav1.NewTime(now.Add(-10 * time.Minute))
	recent := metav1.NewTime(now.Add(-1 * time.Minute))
	timeless := metav1.Time{}

	client := fake.NewClientset(
		&corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Name: "readiness", Namespace: "prod", CreationTimestamp: old},
			Spec: corev1.PodSpec{Containers: []corev1.Container{{
				Name:           "app",
				ReadinessProbe: &corev1.Probe{},
			}}},
			Status: corev1.PodStatus{
				Phase: corev1.PodRunning,
				Conditions: []corev1.PodCondition{{
					Type:               corev1.PodReady,
					Status:             corev1.ConditionFalse,
					LastTransitionTime: old,
				}},
				ContainerStatuses: []corev1.ContainerStatus{{
					Name:  "app",
					Ready: false,
					State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{StartedAt: old}},
				}},
			},
		},
		&corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Name: "liveness", Namespace: "prod", CreationTimestamp: old},
			Status: corev1.PodStatus{
				Phase: corev1.PodRunning,
				ContainerStatuses: []corev1.ContainerStatus{{
					Name: "app",
					State: corev1.ContainerState{
						Waiting: &corev1.ContainerStateWaiting{Reason: "CrashLoopBackOff"},
					},
				}},
			},
		},
		&corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Name: "thrash", Namespace: "prod", CreationTimestamp: old},
			Status: corev1.PodStatus{
				Phase: corev1.PodRunning,
				ContainerStatuses: []corev1.ContainerStatus{{
					Name:         "app",
					Ready:        false,
					RestartCount: highRestartThreshold + 1,
					State:        corev1.ContainerState{Running: &corev1.ContainerStateRunning{StartedAt: recent}},
					LastTerminationState: corev1.ContainerState{
						Terminated: &corev1.ContainerStateTerminated{Reason: "Completed", FinishedAt: recent},
					},
				}},
			},
		},
		&corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Name: "stale-probe", Namespace: "prod", CreationTimestamp: old},
			Status: corev1.PodStatus{
				Phase: corev1.PodRunning,
				ContainerStatuses: []corev1.ContainerStatus{{
					Name: "app",
					State: corev1.ContainerState{
						Waiting: &corev1.ContainerStateWaiting{Reason: "CrashLoopBackOff"},
					},
				}},
			},
		},
		&corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Name: "replaced", Namespace: "prod", UID: "replacement-uid", CreationTimestamp: old},
			Status: corev1.PodStatus{
				Phase: corev1.PodRunning,
				ContainerStatuses: []corev1.ContainerStatus{{
					Name: "app",
					State: corev1.ContainerState{
						Waiting: &corev1.ContainerStateWaiting{Reason: "CrashLoopBackOff"},
					},
				}},
			},
		},
		&corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Name: "static", Namespace: "prod", UID: "mirror-uid", CreationTimestamp: old, Annotations: map[string]string{corev1.MirrorPodAnnotationKey: "static-uid"}},
			Status: corev1.PodStatus{
				Phase: corev1.PodRunning,
				ContainerStatuses: []corev1.ContainerStatus{{
					Name: "app",
					State: corev1.ContainerState{
						Waiting: &corev1.ContainerStateWaiting{Reason: "CrashLoopBackOff"},
					},
				}},
			},
		},
		&corev1.Event{
			ObjectMeta:     metav1.ObjectMeta{Name: "static.1", Namespace: "prod"},
			InvolvedObject: corev1.ObjectReference{Kind: "Pod", Namespace: "prod", Name: "static", UID: "static-uid"},
			Type:           corev1.EventTypeWarning,
			Reason:         "Unhealthy",
			Message:        "Liveness probe failed: HTTP probe failed with statuscode: 500",
			LastTimestamp:  recent,
		},
		&corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Name: "contested", Namespace: "prod", UID: "contested-now", CreationTimestamp: old},
			Status: corev1.PodStatus{
				Phase: corev1.PodRunning,
				ContainerStatuses: []corev1.ContainerStatus{{
					Name: "app",
					State: corev1.ContainerState{
						Waiting: &corev1.ContainerStateWaiting{Reason: "CrashLoopBackOff"},
					},
				}},
			},
		},
		&corev1.Event{
			ObjectMeta:     metav1.ObjectMeta{Name: "contested.now", Namespace: "prod"},
			InvolvedObject: corev1.ObjectReference{Kind: "Pod", Namespace: "prod", Name: "contested", UID: "contested-now"},
			Type:           corev1.EventTypeWarning,
			Reason:         "Unhealthy",
			Message:        "Liveness probe failed: current incarnation",
			LastTimestamp:  recent,
		},
		&corev1.Event{
			ObjectMeta:     metav1.ObjectMeta{Name: "contested.before", Namespace: "prod"},
			InvolvedObject: corev1.ObjectReference{Kind: "Pod", Namespace: "prod", Name: "contested", UID: "contested-before"},
			Type:           corev1.EventTypeWarning,
			Reason:         "Unhealthy",
			Message:        "Liveness probe failed: predecessor",
			LastTimestamp:  metav1.NewTime(now.Add(-10 * time.Second)),
		},
		&corev1.Event{
			ObjectMeta:     metav1.ObjectMeta{Name: "replaced.1", Namespace: "prod"},
			InvolvedObject: corev1.ObjectReference{Kind: "Pod", Namespace: "prod", Name: "replaced", UID: "predecessor-uid"},
			Type:           corev1.EventTypeWarning,
			Reason:         "Unhealthy",
			Message:        "Liveness probe failed: HTTP probe failed with statuscode: 500",
			LastTimestamp:  recent,
		},
		&corev1.Event{
			ObjectMeta:     metav1.ObjectMeta{Name: "liveness.1", Namespace: "prod"},
			InvolvedObject: corev1.ObjectReference{Kind: "Pod", Namespace: "prod", Name: "liveness"},
			Type:           corev1.EventTypeWarning,
			Reason:         "Unhealthy",
			Message:        "Liveness probe failed: HTTP probe failed with statuscode: 500",
			LastTimestamp:  recent,
		},
		&corev1.Event{
			ObjectMeta:     metav1.ObjectMeta{Name: "thrash.1", Namespace: "prod"},
			InvolvedObject: corev1.ObjectReference{Kind: "Pod", Namespace: "prod", Name: "thrash", FieldPath: "spec.containers{app}"},
			Type:           corev1.EventTypeWarning,
			Reason:         "Unhealthy",
			Message:        "Liveness probe failed: HTTP probe failed with statuscode: 500",
			LastTimestamp:  recent,
		},
		&corev1.Event{
			ObjectMeta:     metav1.ObjectMeta{Name: "stale-probe.1", Namespace: "prod"},
			InvolvedObject: corev1.ObjectReference{Kind: "Pod", Namespace: "prod", Name: "stale-probe"},
			Type:           corev1.EventTypeWarning,
			Reason:         "Unhealthy",
			Message:        "Liveness probe failed: HTTP probe failed with statuscode: 500",
			LastTimestamp:  timeless,
		},
	)

	if err := InitTestResourceCache(client); err != nil {
		t.Fatalf("InitTestResourceCache: %v", err)
	}
	cache := GetResourceCache()
	if cache == nil {
		t.Fatal("cache nil after init")
	}

	deadline := time.Now().Add(2 * time.Second)
	var problems []Detection
	for time.Now().Before(deadline) {
		problems = DetectProblems(cache, "prod")
		if hasProblem(problems, "Pod", "readiness", "ReadinessProbeFailed") &&
			hasProblem(problems, "Pod", "liveness", "LivenessProbeFailed") &&
			hasProblem(problems, "Pod", "thrash", "CrashLoopBackOff") &&
			hasProblem(problems, "Pod", "stale-probe", "CrashLoopBackOff") &&
			hasProblem(problems, "Pod", "replaced", "CrashLoopBackOff") &&
			hasProblem(problems, "Pod", "static", "LivenessProbeFailed") &&
			hasProblem(problems, "Pod", "contested", "LivenessProbeFailed") {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}

	assertProblem(t, problems, "Pod", "readiness", "ReadinessProbeFailed", "high")
	assertProblem(t, problems, "Pod", "liveness", "LivenessProbeFailed", "critical")
	// Clean exits with liveness failures alongside are a restart loop: one
	// crashloop row carrying the probe failure as evidence, not a liveness row.
	assertProblem(t, problems, "Pod", "thrash", "CrashLoopBackOff", "critical")
	if hasProblem(problems, "Pod", "thrash", "LivenessProbeFailed") || hasProblem(problems, "Pod", "thrash", "HighRestartCount") {
		t.Fatalf("restart loop should be one crashloop row: %+v", problems)
	}
	if got, _ := lookupProblem(problems, "Pod", "thrash", "CrashLoopBackOff"); got.RestartLoop == nil || got.RestartLoop.LivenessProbeFailure == nil {
		t.Fatalf("thrash restart loop = %+v, want liveness probe evidence", got.RestartLoop)
	}
	assertProblem(t, problems, "Pod", "stale-probe", "CrashLoopBackOff", "critical")
	if hasProblem(problems, "Pod", "stale-probe", "LivenessProbeFailed") {
		t.Fatalf("timeless probe event should not override the current pod reason: %+v", problems)
	}
	if got, ok := lookupProblem(problems, "Pod", "liveness", "LivenessProbeFailed"); !ok || !strings.Contains(got.Message, "HTTP probe failed") {
		t.Fatalf("liveness probe problem = %+v, want event message detail", got)
	}
	assertProblem(t, problems, "Pod", "replaced", "CrashLoopBackOff", "critical")
	if hasProblem(problems, "Pod", "replaced", "LivenessProbeFailed") {
		t.Fatalf("a same-name predecessor's probe failure must not relabel its replacement: %+v", problems)
	}
	// Kubelet names a static Pod by its static UID, not its API mirror's.
	assertProblem(t, problems, "Pod", "static", "LivenessProbeFailed", "critical")
	// A predecessor stamped later must not displace this pod's own failure.
	if got, ok := lookupProblem(problems, "Pod", "contested", "LivenessProbeFailed"); !ok || !strings.Contains(got.Message, "current incarnation") {
		t.Fatalf("contested probe problem = %+v, want the current incarnation's failure", got)
	}
}

func TestDetectProblems_InvalidProbeTargetAndStalledInit(t *testing.T) {
	defer ResetTestState()

	now := time.Now()
	old := metav1.NewTime(now.Add(-10 * time.Minute))
	recent := metav1.NewTime(now.Add(-1 * time.Minute))

	client := fake.NewClientset(
		&corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Name: "bad-readiness", Namespace: "prod", CreationTimestamp: old},
			Spec: corev1.PodSpec{Containers: []corev1.Container{{
				Name:           "app",
				Ports:          []corev1.ContainerPort{{Name: "admin", ContainerPort: 9090}},
				ReadinessProbe: &corev1.Probe{ProbeHandler: corev1.ProbeHandler{HTTPGet: &corev1.HTTPGetAction{Port: intstr.FromString("http")}}},
			}}},
			Status: corev1.PodStatus{
				Phase: corev1.PodRunning,
				Conditions: []corev1.PodCondition{{
					Type:               corev1.PodReady,
					Status:             corev1.ConditionFalse,
					LastTransitionTime: recent,
				}},
				ContainerStatuses: []corev1.ContainerStatus{{
					Name:  "app",
					Ready: false,
					State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{StartedAt: old}},
				}},
			},
		},
		&corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Name: "bad-liveness", Namespace: "prod", CreationTimestamp: old},
			Spec: corev1.PodSpec{Containers: []corev1.Container{{
				Name:          "app",
				Ports:         []corev1.ContainerPort{{Name: "http", ContainerPort: 8080}},
				LivenessProbe: &corev1.Probe{ProbeHandler: corev1.ProbeHandler{TCPSocket: &corev1.TCPSocketAction{Port: intstr.FromString("admin")}}},
			}}},
			Status: corev1.PodStatus{
				Phase: corev1.PodRunning,
				ContainerStatuses: []corev1.ContainerStatus{{
					Name: "app",
					State: corev1.ContainerState{
						Waiting: &corev1.ContainerStateWaiting{Reason: "CrashLoopBackOff"},
					},
				}},
			},
		},
		&corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Name: "stuck-init", Namespace: "prod", CreationTimestamp: old},
			Spec: corev1.PodSpec{InitContainers: []corev1.Container{{
				Name:    "wait",
				Image:   "busybox",
				Command: []string{"sh", "-c", "while true; do sleep 5; done"},
			}}},
			Status: corev1.PodStatus{
				Phase: corev1.PodPending,
				InitContainerStatuses: []corev1.ContainerStatus{{
					Name:  "wait",
					State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{StartedAt: old}},
				}},
			},
		},
	)

	if err := InitTestResourceCache(client); err != nil {
		t.Fatalf("InitTestResourceCache: %v", err)
	}
	cache := GetResourceCache()
	deadline := time.Now().Add(2 * time.Second)
	var problems []Detection
	for time.Now().Before(deadline) {
		problems = DetectProblems(cache, "prod")
		if hasProblem(problems, "Pod", "bad-readiness", "ReadinessProbeInvalid") &&
			hasProblem(problems, "Pod", "bad-liveness", "LivenessProbeInvalid") &&
			hasProblem(problems, "Pod", "stuck-init", "InitContainerStalled") {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}

	assertProblem(t, problems, "Pod", "bad-readiness", "ReadinessProbeInvalid", "high")
	assertProblem(t, problems, "Pod", "bad-liveness", "LivenessProbeInvalid", "critical")
	assertProblem(t, problems, "Pod", "stuck-init", "InitContainerStalled", "high")
	if got, ok := lookupProblem(problems, "Pod", "bad-readiness", "ReadinessProbeInvalid"); !ok || !strings.Contains(got.Message, "named port \"http\"") {
		t.Fatalf("readiness invalid problem = %+v, want named port detail", got)
	}
	if got, ok := lookupProblem(problems, "Pod", "stuck-init", "InitContainerStalled"); !ok || !strings.Contains(got.Message, "init container \"wait\"") {
		t.Fatalf("stalled init problem = %+v, want init container detail", got)
	}
}

func TestDetectProblems_DaemonSetSchedulingStatus(t *testing.T) {
	defer ResetTestState()

	old := metav1.NewTime(time.Now().Add(-10 * time.Minute))
	controller := true
	dsOwner := func(name string) []metav1.OwnerReference {
		return []metav1.OwnerReference{{APIVersion: "apps/v1", Kind: "DaemonSet", Name: name, Controller: &controller}}
	}
	daemonSetTargetAffinity := func(nodeName string) *corev1.Affinity {
		if nodeName == "" {
			return nil
		}
		return &corev1.Affinity{NodeAffinity: &corev1.NodeAffinity{
			RequiredDuringSchedulingIgnoredDuringExecution: &corev1.NodeSelector{
				NodeSelectorTerms: []corev1.NodeSelectorTerm{{
					MatchFields: []corev1.NodeSelectorRequirement{{
						Key:      "metadata.name",
						Operator: corev1.NodeSelectorOpIn,
						Values:   []string{nodeName},
					}},
				}},
			},
		}}
	}
	unschedulableDSPod := func(dsName, podName, targetNode, message string) *corev1.Pod {
		return &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Name: podName, Namespace: "prod", CreationTimestamp: old, OwnerReferences: dsOwner(dsName)},
			Spec:       corev1.PodSpec{Affinity: daemonSetTargetAffinity(targetNode)},
			Status: corev1.PodStatus{
				Phase: corev1.PodPending,
				Conditions: []corev1.PodCondition{{
					Type:    corev1.PodScheduled,
					Status:  corev1.ConditionFalse,
					Reason:  corev1.PodReasonUnschedulable,
					Message: message,
				}},
			},
		}
	}
	assignedUnreadyDSPod := func(dsName, podName, nodeName string) *corev1.Pod {
		return &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Name: podName, Namespace: "prod", CreationTimestamp: old, OwnerReferences: dsOwner(dsName)},
			Spec: corev1.PodSpec{
				NodeName:   nodeName,
				Containers: []corev1.Container{{Name: "main", Image: "nginx"}},
			},
			Status: corev1.PodStatus{
				Phase: corev1.PodRunning,
				Conditions: []corev1.PodCondition{
					{Type: corev1.ContainersReady, Status: corev1.ConditionFalse},
					{Type: corev1.PodReady, Status: corev1.ConditionFalse},
				},
				ContainerStatuses: []corev1.ContainerStatus{{
					Name:  "main",
					Ready: false,
					State: corev1.ContainerState{
						Waiting: &corev1.ContainerStateWaiting{Reason: "CrashLoopBackOff"},
					},
				}},
			},
		}
	}
	client := fake.NewClientset(
		&appsv1.DaemonSet{
			ObjectMeta: metav1.ObjectMeta{Name: "missing", Namespace: "prod", CreationTimestamp: old},
			Status: appsv1.DaemonSetStatus{
				DesiredNumberScheduled: 4,
				CurrentNumberScheduled: 2,
				NumberUnavailable:      2,
			},
		},
		&appsv1.DaemonSet{
			ObjectMeta: metav1.ObjectMeta{Name: "wrong-node", Namespace: "prod", CreationTimestamp: old},
			Status: appsv1.DaemonSetStatus{
				DesiredNumberScheduled: 4,
				CurrentNumberScheduled: 4,
				NumberMisscheduled:     1,
				NumberUnavailable:      1,
			},
		},
		&appsv1.DaemonSet{
			ObjectMeta: metav1.ObjectMeta{Name: "design-taint", Namespace: "prod", CreationTimestamp: old},
			Status: appsv1.DaemonSetStatus{
				DesiredNumberScheduled: 4,
				CurrentNumberScheduled: 4,
				NumberUnavailable:      1,
			},
		},
		&appsv1.DaemonSet{
			ObjectMeta: metav1.ObjectMeta{Name: "design-affinity", Namespace: "prod", CreationTimestamp: old},
			Status: appsv1.DaemonSetStatus{
				DesiredNumberScheduled: 4,
				CurrentNumberScheduled: 4,
				NumberUnavailable:      1,
			},
		},
		&appsv1.DaemonSet{
			ObjectMeta: metav1.ObjectMeta{Name: "capacity", Namespace: "prod", CreationTimestamp: old},
			Status: appsv1.DaemonSetStatus{
				DesiredNumberScheduled: 4,
				CurrentNumberScheduled: 4,
				NumberUnavailable:      1,
			},
		},
		&appsv1.DaemonSet{
			ObjectMeta: metav1.ObjectMeta{Name: "host-port", Namespace: "prod", CreationTimestamp: old},
			Status: appsv1.DaemonSetStatus{
				DesiredNumberScheduled: 4,
				CurrentNumberScheduled: 4,
				NumberUnavailable:      1,
			},
		},
		&appsv1.DaemonSet{
			ObjectMeta: metav1.ObjectMeta{Name: "lifecycle-taint", Namespace: "prod", CreationTimestamp: old},
			Status: appsv1.DaemonSetStatus{
				DesiredNumberScheduled: 4,
				CurrentNumberScheduled: 4,
				NumberUnavailable:      1,
			},
		},
		&appsv1.DaemonSet{
			ObjectMeta: metav1.ObjectMeta{Name: "unparsed", Namespace: "prod", CreationTimestamp: old},
			Status: appsv1.DaemonSetStatus{
				DesiredNumberScheduled: 4,
				CurrentNumberScheduled: 4,
				NumberUnavailable:      1,
			},
		},
		&appsv1.DaemonSet{
			ObjectMeta: metav1.ObjectMeta{Name: "not-scheduled-design", Namespace: "prod", CreationTimestamp: old},
			Status: appsv1.DaemonSetStatus{
				DesiredNumberScheduled: 4,
				CurrentNumberScheduled: 3,
				NumberUnavailable:      1,
			},
		},
		&appsv1.DaemonSet{
			ObjectMeta: metav1.ObjectMeta{Name: "partial-duplicate", Namespace: "prod", CreationTimestamp: old},
			Status: appsv1.DaemonSetStatus{
				DesiredNumberScheduled: 4,
				CurrentNumberScheduled: 4,
				NumberUnavailable:      2,
			},
		},
		&appsv1.DaemonSet{
			ObjectMeta: metav1.ObjectMeta{Name: "extra-unknown-target", Namespace: "prod", CreationTimestamp: old},
			Status: appsv1.DaemonSetStatus{
				DesiredNumberScheduled: 4,
				CurrentNumberScheduled: 4,
				NumberUnavailable:      1,
			},
		},
		&appsv1.DaemonSet{
			ObjectMeta: metav1.ObjectMeta{Name: "mixed-unready", Namespace: "prod", CreationTimestamp: old},
			Status: appsv1.DaemonSetStatus{
				DesiredNumberScheduled: 4,
				CurrentNumberScheduled: 4,
				NumberUnavailable:      1,
			},
		},
		unschedulableDSPod("design-taint", "design-taint-pod", "node-a", "0/4 nodes are available: 4 node(s) had untolerated taint {dedicated: infra}."),
		unschedulableDSPod("design-affinity", "design-affinity-pod", "node-b", "0/4 nodes are available: 4 node(s) didn't match Pod's node affinity/selector."),
		unschedulableDSPod("capacity", "capacity-pod", "node-c", "0/4 nodes are available: 4 Insufficient cpu."),
		unschedulableDSPod("host-port", "host-port-pod", "node-d", "0/4 nodes are available: 4 node(s) didn't have free ports for the requested pod ports."),
		unschedulableDSPod("lifecycle-taint", "lifecycle-taint-pod", "node-l", "0/4 nodes are available: 4 node(s) had untolerated taint {node.kubernetes.io/not-ready: }."),
		unschedulableDSPod("unparsed", "unparsed-pod", "node-u", "0/4 nodes are available: 4 future scheduler predicate we do not parse yet."),
		unschedulableDSPod("not-scheduled-design", "not-scheduled-design-pod", "node-e", "0/4 nodes are available: 4 node(s) had untolerated taint {dedicated: infra}."),
		unschedulableDSPod("partial-duplicate", "partial-duplicate-pod-a", "node-f", "0/4 nodes are available: 4 node(s) had untolerated taint {dedicated: infra}."),
		unschedulableDSPod("partial-duplicate", "partial-duplicate-pod-b", "node-f", "0/4 nodes are available: 4 node(s) didn't match Pod's node affinity/selector."),
		unschedulableDSPod("extra-unknown-target", "extra-unknown-target-known", "node-g", "0/4 nodes are available: 4 node(s) had untolerated taint {dedicated: infra}."),
		unschedulableDSPod("extra-unknown-target", "extra-unknown-target-empty", "", "0/4 nodes are available: 4 node(s) didn't match Pod's node affinity/selector."),
		unschedulableDSPod("mixed-unready", "mixed-unready-placement-pod", "node-h", "0/4 nodes are available: 4 node(s) had untolerated taint {dedicated: infra}."),
		assignedUnreadyDSPod("mixed-unready", "mixed-unready-crashing-pod", "node-i"),
	)

	if err := InitTestResourceCache(client); err != nil {
		t.Fatalf("InitTestResourceCache: %v", err)
	}
	cache := GetResourceCache()
	if cache == nil {
		t.Fatal("cache nil after init")
	}

	deadline := time.Now().Add(2 * time.Second)
	var problems []Detection
	for time.Now().Before(deadline) {
		problems = DetectProblems(cache, "prod")
		if hasProblem(problems, "DaemonSet", "missing", "2 not scheduled") &&
			hasProblem(problems, "DaemonSet", "wrong-node", "1 misscheduled") &&
			hasProblem(problems, "DaemonSet", "wrong-node", "1 unavailable") &&
			hasProblem(problems, "DaemonSet", "design-taint", "1 unavailable") &&
			hasProblem(problems, "DaemonSet", "design-affinity", "1 unavailable") &&
			hasProblem(problems, "DaemonSet", "capacity", "1 unavailable") &&
			hasProblem(problems, "DaemonSet", "host-port", "1 unavailable") &&
			hasProblem(problems, "DaemonSet", "lifecycle-taint", "1 unavailable") &&
			hasProblem(problems, "DaemonSet", "unparsed", "1 unavailable") &&
			hasProblem(problems, "DaemonSet", "not-scheduled-design", "1 not scheduled") &&
			hasProblem(problems, "DaemonSet", "partial-duplicate", "2 unavailable") &&
			hasProblem(problems, "DaemonSet", "extra-unknown-target", "1 unavailable") &&
			hasProblem(problems, "DaemonSet", "mixed-unready", "1 unavailable") {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}

	assertProblem(t, problems, "DaemonSet", "missing", "2 not scheduled", "critical")
	assertProblem(t, problems, "DaemonSet", "wrong-node", "1 misscheduled", "high")
	assertProblem(t, problems, "DaemonSet", "wrong-node", "1 unavailable", "critical")
	assertProblem(t, problems, "DaemonSet", "design-taint", "1 unavailable", "high")
	assertProblem(t, problems, "DaemonSet", "design-affinity", "1 unavailable", "high")
	assertProblem(t, problems, "DaemonSet", "capacity", "1 unavailable", "critical")
	assertProblem(t, problems, "DaemonSet", "host-port", "1 unavailable", "critical")
	assertProblem(t, problems, "DaemonSet", "lifecycle-taint", "1 unavailable", "critical")
	assertProblem(t, problems, "DaemonSet", "unparsed", "1 unavailable", "critical")
	assertProblem(t, problems, "DaemonSet", "not-scheduled-design", "1 not scheduled", "critical")
	assertProblem(t, problems, "DaemonSet", "partial-duplicate", "2 unavailable", "critical")
	assertProblem(t, problems, "DaemonSet", "extra-unknown-target", "1 unavailable", "high")
	assertProblem(t, problems, "DaemonSet", "mixed-unready", "1 unavailable", "critical")
}

func TestDetectProblems_DeploymentReplicaFailure(t *testing.T) {
	defer ResetTestState()

	old := metav1.NewTime(time.Now().Add(-10 * time.Minute))
	retried := metav1.NewTime(time.Now().Add(-2 * time.Minute))
	client := fake.NewClientset(
		&appsv1.Deployment{
			ObjectMeta: metav1.ObjectMeta{Name: "api", Namespace: "prod", CreationTimestamp: old},
			Status: appsv1.DeploymentStatus{
				Conditions: []appsv1.DeploymentCondition{{
					Type:               appsv1.DeploymentReplicaFailure,
					Status:             corev1.ConditionTrue,
					Reason:             "FailedCreate",
					Message:            "pods is forbidden: exceeded quota",
					LastTransitionTime: retried,
				}, {
					Type:               appsv1.DeploymentProgressing,
					Status:             corev1.ConditionFalse,
					Reason:             "ProgressDeadlineExceeded",
					Message:            "ReplicaSet has timed out progressing",
					LastTransitionTime: old,
				}, {
					Type:               appsv1.DeploymentAvailable,
					Status:             corev1.ConditionFalse,
					Reason:             "MinimumReplicasUnavailable",
					LastTransitionTime: old,
				}},
			},
		},
	)

	if err := InitTestResourceCache(client); err != nil {
		t.Fatalf("InitTestResourceCache: %v", err)
	}
	cache := GetResourceCache()
	if cache == nil {
		t.Fatal("cache nil after init")
	}

	deadline := time.Now().Add(2 * time.Second)
	var problems []Detection
	for time.Now().Before(deadline) {
		problems = DetectProblems(cache, "prod")
		if hasProblem(problems, "Deployment", "api", "ReplicaFailure") {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}

	assertProblem(t, problems, "Deployment", "api", "ReplicaFailure", "critical")
	if hasProblem(problems, "Deployment", "api", "Rollout stuck") {
		t.Fatalf("ReplicaFailure should suppress duplicate rollout-stuck row for the same Deployment: %+v", problems)
	}
	if p, ok := lookupProblem(problems, "Deployment", "api", "ReplicaFailure"); !ok || !strings.Contains(p.Message, "exceeded quota") {
		t.Fatalf("replica failure problem = %+v, want controller message", p)
	} else if !p.OnsetAt.Equal(retried.Time) || p.IssueTiming != "" || p.IssueTimingBasis != "" {
		t.Fatalf("late replica failure on never-healthy Deployment = onset:%v timing:%q/%q, want exact condition onset %v and no false healthy-window claim", p.OnsetAt, p.IssueTiming, p.IssueTimingBasis, retried.Time)
	}
}

// TestDetectProblems_DeploymentSurgePodIsNotDegraded pins that a RollingUpdate's
// surge pod does not raise "N/N available". Mid-rollout (2 old + 1 surge, surge
// not ready yet) the controller reports 1 unavailable while all 2 desired
// replicas are serving; that is every rollout of a Deployment running
// maxUnavailable 0, including the default strategy at 1-3 replicas. A dip within
// maxUnavailable mid-rollout is planned and quiet too; a dip beyond it, or any
// dip outside a rollout, must still be reported.
func TestDetectProblems_DeploymentSurgePodIsNotDegraded(t *testing.T) {
	defer ResetTestState()

	old := metav1.NewTime(time.Now().Add(-1 * time.Hour))
	zero := intstr.FromInt32(0)
	one := intstr.FromInt32(1)
	rollingUpdate := func(surge, unavailable intstr.IntOrString) appsv1.DeploymentStrategy {
		return appsv1.DeploymentStrategy{
			Type:          appsv1.RollingUpdateDeploymentStrategyType,
			RollingUpdate: &appsv1.RollingUpdateDeployment{MaxSurge: &surge, MaxUnavailable: &unavailable},
		}
	}
	rollingConditions := []appsv1.DeploymentCondition{
		{Type: appsv1.DeploymentAvailable, Status: corev1.ConditionTrue, Reason: "MinimumReplicasAvailable", LastTransitionTime: old},
		{Type: appsv1.DeploymentProgressing, Status: corev1.ConditionTrue, Reason: "ReplicaSetUpdated", LastTransitionTime: metav1.Now(), LastUpdateTime: metav1.Now()},
	}
	client := fake.NewClientset(
		// Mid-rollout, surge pod still starting: every desired replica serves.
		&appsv1.Deployment{
			ObjectMeta: metav1.ObjectMeta{Name: "checkout", Namespace: "shop", CreationTimestamp: old, Generation: 2},
			Spec:       appsv1.DeploymentSpec{Replicas: ptrInt32(2), Strategy: rollingUpdate(one, zero)},
			Status: appsv1.DeploymentStatus{
				ObservedGeneration:  2,
				Replicas:            3,
				UpdatedReplicas:     1,
				ReadyReplicas:       2,
				AvailableReplicas:   2,
				UnavailableReplicas: 1,
				Conditions:          rollingConditions,
			},
		},
		// Mid-rollout, one pod down within maxUnavailable 1: planned.
		&appsv1.Deployment{
			ObjectMeta: metav1.ObjectMeta{Name: "catalog", Namespace: "shop", CreationTimestamp: old, Generation: 2},
			Spec:       appsv1.DeploymentSpec{Replicas: ptrInt32(4), Strategy: rollingUpdate(one, one), ProgressDeadlineSeconds: ptrInt32(600)},
			Status: appsv1.DeploymentStatus{
				ObservedGeneration:  2,
				Replicas:            5,
				UpdatedReplicas:     2,
				ReadyReplicas:       3,
				AvailableReplicas:   3,
				UnavailableReplicas: 2,
				Conditions:          rollingConditions,
			},
		},
		// Mid-rollout with a dip beyond maxUnavailable: still reported.
		&appsv1.Deployment{
			ObjectMeta: metav1.ObjectMeta{Name: "search", Namespace: "shop", CreationTimestamp: old, Generation: 2},
			Spec:       appsv1.DeploymentSpec{Replicas: ptrInt32(4), Strategy: rollingUpdate(one, one), ProgressDeadlineSeconds: ptrInt32(600)},
			Status: appsv1.DeploymentStatus{
				ObservedGeneration:  2,
				Replicas:            5,
				UpdatedReplicas:     2,
				ReadyReplicas:       2,
				AvailableReplicas:   2,
				UnavailableReplicas: 3,
				Conditions: []appsv1.DeploymentCondition{
					{Type: appsv1.DeploymentAvailable, Status: corev1.ConditionFalse, Reason: "MinimumReplicasUnavailable", LastTransitionTime: metav1.Now()},
					{Type: appsv1.DeploymentProgressing, Status: corev1.ConditionTrue, Reason: "ReplicaSetUpdated", LastTransitionTime: metav1.Now()},
				},
			},
		},
		// Steady state, one replica down: still reported.
		&appsv1.Deployment{
			ObjectMeta: metav1.ObjectMeta{Name: "payments", Namespace: "shop", CreationTimestamp: old, Generation: 1},
			Spec:       appsv1.DeploymentSpec{Replicas: ptrInt32(2)},
			Status: appsv1.DeploymentStatus{
				ObservedGeneration:  1,
				Replicas:            2,
				UpdatedReplicas:     2,
				ReadyReplicas:       1,
				AvailableReplicas:   1,
				UnavailableReplicas: 1,
			},
		},
	)

	if err := InitTestResourceCache(client); err != nil {
		t.Fatalf("InitTestResourceCache: %v", err)
	}
	cache := GetResourceCache()
	if cache == nil {
		t.Fatal("cache nil after init")
	}

	deadline := time.Now().Add(2 * time.Second)
	var problems []Detection
	for time.Now().Before(deadline) {
		problems = DetectProblems(cache, "shop")
		if hasProblem(problems, "Deployment", "payments", "1/2 available") && hasProblem(problems, "Deployment", "search", "2/4 available") {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}

	assertProblem(t, problems, "Deployment", "payments", "1/2 available", "critical")
	assertProblem(t, problems, "Deployment", "search", "2/4 available", "critical")
	for _, p := range problems {
		if p.Kind == "Deployment" && (p.Name == "checkout" || p.Name == "catalog") {
			t.Fatalf("a rollout within its RollingUpdate budget must not raise a Deployment problem, got %+v", p)
		}
	}
}

func TestDeploymentRolloutDipWithinBudget(t *testing.T) {
	now := time.Now()
	cond := func(typ appsv1.DeploymentConditionType, status corev1.ConditionStatus, reason string) appsv1.DeploymentCondition {
		return appsv1.DeploymentCondition{Type: typ, Status: status, Reason: reason, LastUpdateTime: metav1.NewTime(now.Add(-time.Minute))}
	}
	planned := func() *appsv1.Deployment {
		return &appsv1.Deployment{
			ObjectMeta: metav1.ObjectMeta{Generation: 2},
			Spec:       appsv1.DeploymentSpec{Replicas: ptrInt32(4), ProgressDeadlineSeconds: ptrInt32(600)},
			Status: appsv1.DeploymentStatus{
				ObservedGeneration:  2,
				AvailableReplicas:   3,
				UnavailableReplicas: 2,
				Conditions: []appsv1.DeploymentCondition{
					cond(appsv1.DeploymentAvailable, corev1.ConditionTrue, "MinimumReplicasAvailable"),
					cond(appsv1.DeploymentProgressing, corev1.ConditionTrue, "ReplicaSetUpdated"),
				},
			},
		}
	}
	withProgressing := func(status corev1.ConditionStatus, reason string) func(*appsv1.Deployment) {
		return func(d *appsv1.Deployment) {
			d.Status.Conditions[1] = cond(appsv1.DeploymentProgressing, status, reason)
		}
	}
	cases := []struct {
		name   string
		mutate func(*appsv1.Deployment)
		want   bool
	}{
		{"rolling within budget", func(*appsv1.Deployment) {}, true},
		{"new ReplicaSet just created", withProgressing(corev1.ConditionTrue, "NewReplicaSetCreated"), true},
		{"progress deadline just enabled, no rollout", withProgressing(corev1.ConditionTrue, "FoundNewReplicaSet"), false},
		{"last progress older than the deadline", func(d *appsv1.Deployment) {
			d.Status.Conditions[1].LastUpdateTime = metav1.NewTime(now.Add(-11 * time.Minute))
		}, false},
		{"last progress slightly ahead of this clock", func(d *appsv1.Deployment) {
			d.Status.Conditions[1].LastUpdateTime = metav1.NewTime(now.Add(30 * time.Second))
		}, true},
		{"last progress further ahead than clock skew", func(d *appsv1.Deployment) {
			d.Status.Conditions[1].LastUpdateTime = metav1.NewTime(now.Add(5 * time.Minute))
		}, false},
		{"steady state after the rollout completed", withProgressing(corev1.ConditionTrue, "NewReplicaSetAvailable"), false},
		{"progress deadline exceeded", withProgressing(corev1.ConditionFalse, "ProgressDeadlineExceeded"), false},
		{"resumed, no progress yet", withProgressing(corev1.ConditionUnknown, "DeploymentResumed"), false},
		{"beyond budget", func(d *appsv1.Deployment) {
			d.Status.Conditions[0] = cond(appsv1.DeploymentAvailable, corev1.ConditionFalse, "MinimumReplicasUnavailable")
		}, false},
		{"no Progressing condition", func(d *appsv1.Deployment) { d.Status.Conditions = d.Status.Conditions[:1] }, false},
		{"paused with a stale rolling condition", func(d *appsv1.Deployment) { d.Spec.Paused = true }, false},
		{"no progress deadline field", func(d *appsv1.Deployment) { d.Spec.ProgressDeadlineSeconds = nil }, false},
		{"progress deadline disabled", func(d *appsv1.Deployment) { d.Spec.ProgressDeadlineSeconds = ptrInt32(math.MaxInt32) }, false},
		{"status from an older generation", func(d *appsv1.Deployment) { d.Status.ObservedGeneration = 1 }, false},
		{"nothing available, even within budget", func(d *appsv1.Deployment) { d.Status.AvailableReplicas = 0 }, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d := planned()
			tc.mutate(d)
			if got := deploymentRolloutDipWithinBudget(d, now); got != tc.want {
				t.Fatalf("deploymentRolloutDipWithinBudget = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestDeploymentNeverHealthySinceClampsPreCreationCondition(t *testing.T) {
	createdAt := time.Now().UTC().Truncate(time.Second)
	dep := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{CreationTimestamp: metav1.NewTime(createdAt)},
		Status: appsv1.DeploymentStatus{Conditions: []appsv1.DeploymentCondition{{
			Type:               appsv1.DeploymentAvailable,
			Status:             corev1.ConditionFalse,
			LastTransitionTime: metav1.NewTime(createdAt.Add(-24 * time.Hour)),
		}}},
	}

	got, ok := deploymentNeverHealthySince(dep)
	if !ok || !got.Equal(createdAt) {
		t.Fatalf("never-healthy onset = %v, ok=%v; want resource creation %v", got, ok, createdAt)
	}
}

func TestDetectProblems_NetworkAndStorageState(t *testing.T) {
	defer ResetTestState()

	old := metav1.NewTime(time.Now().Add(-10 * time.Minute))
	client := fake.NewClientset(
		&corev1.Service{
			ObjectMeta: metav1.ObjectMeta{Name: "edge", Namespace: "prod", CreationTimestamp: old},
			Spec:       corev1.ServiceSpec{Type: corev1.ServiceTypeLoadBalancer},
		},
		&corev1.Service{
			ObjectMeta: metav1.ObjectMeta{Name: "assigned", Namespace: "prod", CreationTimestamp: old},
			Spec:       corev1.ServiceSpec{Type: corev1.ServiceTypeLoadBalancer},
			Status: corev1.ServiceStatus{LoadBalancer: corev1.LoadBalancerStatus{Ingress: []corev1.LoadBalancerIngress{{
				IP: "203.0.113.10",
			}}}},
		},
		&corev1.PersistentVolumeClaim{
			ObjectMeta: metav1.ObjectMeta{Name: "grow", Namespace: "prod", CreationTimestamp: old},
			Status: corev1.PersistentVolumeClaimStatus{
				Phase:    corev1.ClaimBound,
				Capacity: corev1.ResourceList{corev1.ResourceStorage: resource.MustParse("1Gi")},
				Conditions: []corev1.PersistentVolumeClaimCondition{{
					Type:               corev1.PersistentVolumeClaimConditionType("ControllerResizeError"),
					Status:             corev1.ConditionTrue,
					Message:            "resize rejected by storage backend",
					LastTransitionTime: old,
				}},
			},
		},
		&corev1.PersistentVolumeClaim{
			ObjectMeta: metav1.ObjectMeta{Name: "fs-pending", Namespace: "prod", CreationTimestamp: old},
			Status: corev1.PersistentVolumeClaimStatus{
				Phase: corev1.ClaimBound,
				Conditions: []corev1.PersistentVolumeClaimCondition{{
					Type:               corev1.PersistentVolumeClaimFileSystemResizePending,
					Status:             corev1.ConditionTrue,
					Message:            "waiting for filesystem expansion on node",
					LastTransitionTime: old,
				}},
			},
		},
		&corev1.PersistentVolume{
			ObjectMeta: metav1.ObjectMeta{Name: "pv-bad", CreationTimestamp: old},
			Status: corev1.PersistentVolumeStatus{
				Phase:   corev1.VolumeFailed,
				Message: "volume is gone",
			},
		},
	)

	if err := InitTestResourceCache(client); err != nil {
		t.Fatalf("InitTestResourceCache: %v", err)
	}
	cache := GetResourceCache()
	if cache == nil {
		t.Fatal("cache nil after init")
	}

	deadline := time.Now().Add(2 * time.Second)
	var problems []Detection
	for time.Now().Before(deadline) {
		problems = DetectProblems(cache, "")
		if hasProblem(problems, "Service", "edge", "LoadBalancer pending") &&
			hasProblem(problems, "PersistentVolumeClaim", "grow", "ControllerResizeError") &&
			hasProblem(problems, "PersistentVolume", "pv-bad", "Failed") {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}

	assertProblem(t, problems, "Service", "edge", "LoadBalancer pending", "high")
	if p, ok := lookupProblem(problems, "Service", "edge", "LoadBalancer pending"); !ok || !p.OnsetUnknown || !p.OnsetAt.IsZero() || !p.ResourceCreatedAt.Equal(old.Time) {
		t.Fatalf("LoadBalancer pending onset = %+v, want unknown onset with Service creation as context", p)
	}
	if hasProblem(problems, "Service", "assigned", "LoadBalancer pending") {
		t.Fatalf("assigned LoadBalancer Service should not be flagged: %+v", problems)
	}
	assertProblem(t, problems, "PersistentVolumeClaim", "grow", "ControllerResizeError", "critical")
	if hasProblem(problems, "PersistentVolumeClaim", "fs-pending", string(corev1.PersistentVolumeClaimFileSystemResizePending)) {
		t.Fatalf("FileSystemResizePending is in-progress, not a resize failure: %+v", problems)
	}
	assertProblem(t, problems, "PersistentVolume", "pv-bad", "Failed", "critical")
}

func TestDetectProblems_PVCPendingWarningEventDiagnosis(t *testing.T) {
	defer ResetTestState()

	now := time.Now()
	old := metav1.NewTime(now.Add(-10 * time.Minute))
	recent := metav1.NewTime(now.Add(-1 * time.Minute))
	client := fake.NewClientset(
		&corev1.PersistentVolumeClaim{
			ObjectMeta: metav1.ObjectMeta{Name: "slow", Namespace: "prod", CreationTimestamp: old},
			Status:     corev1.PersistentVolumeClaimStatus{Phase: corev1.ClaimPending},
		},
		&corev1.PersistentVolumeClaim{
			ObjectMeta: metav1.ObjectMeta{Name: "normal-only", Namespace: "prod", CreationTimestamp: old},
			Status:     corev1.PersistentVolumeClaimStatus{Phase: corev1.ClaimPending},
		},
		&corev1.Event{
			ObjectMeta:     metav1.ObjectMeta{Name: "slow.1", Namespace: "prod"},
			InvolvedObject: corev1.ObjectReference{Kind: "PersistentVolumeClaim", Namespace: "prod", Name: "slow"},
			Type:           corev1.EventTypeWarning,
			Reason:         "ProvisioningFailed",
			Message:        "failed to provision volume with StorageClass fast: rpc error: quota exceeded",
			LastTimestamp:  recent,
		},
		&corev1.Event{
			ObjectMeta:     metav1.ObjectMeta{Name: "normal-only.1", Namespace: "prod"},
			InvolvedObject: corev1.ObjectReference{Kind: "PersistentVolumeClaim", Namespace: "prod", Name: "normal-only"},
			Type:           corev1.EventTypeNormal,
			Reason:         "ExternalProvisioning",
			Message:        "waiting for a volume to be created by the external provisioner",
			LastTimestamp:  recent,
		},
	)

	if err := InitTestResourceCache(client); err != nil {
		t.Fatalf("InitTestResourceCache: %v", err)
	}
	cache := GetResourceCache()
	deadline := time.Now().Add(2 * time.Second)
	var problems []Detection
	for time.Now().Before(deadline) {
		problems = DetectProblems(cache, "prod")
		if hasProblem(problems, "PersistentVolumeClaim", "slow", "Pending") &&
			hasProblem(problems, "PersistentVolumeClaim", "normal-only", "Pending") {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}

	slow, ok := lookupProblem(problems, "PersistentVolumeClaim", "slow", "Pending")
	if !ok {
		t.Fatalf("missing slow PVC problem: %+v", problems)
	}
	if slow.Cause != "Storage provisioner failed to create a volume." || !strings.Contains(slow.Action, "CSI controller") {
		t.Fatalf("slow PVC diagnosis = %+v, want provisioner cause/action", slow)
	}
	if !strings.Contains(slow.Message, "quota exceeded") {
		t.Fatalf("slow PVC message = %q, want raw event detail", slow.Message)
	}

	normal, ok := lookupProblem(problems, "PersistentVolumeClaim", "normal-only", "Pending")
	if !ok {
		t.Fatalf("missing normal-only PVC problem: %+v", problems)
	}
	if normal.Cause != "" || normal.Action != "" || normal.Message != "PVC is unbound — no volume has been provisioned" {
		t.Fatalf("normal ExternalProvisioning event should not diagnose PVC, got %+v", normal)
	}
}

func TestDetectProblems_PVCPendingWaitForFirstConsumerStillSuppressed(t *testing.T) {
	defer ResetTestState()

	now := time.Now()
	old := metav1.NewTime(now.Add(-10 * time.Minute))
	mode := storagev1.VolumeBindingWaitForFirstConsumer
	scName := "late-bind"
	storageClass := &storagev1.StorageClass{
		ObjectMeta:        metav1.ObjectMeta{Name: "late-bind"},
		VolumeBindingMode: &mode,
	}
	client := fake.NewClientset(
		storageClass,
		&corev1.PersistentVolumeClaim{
			ObjectMeta: metav1.ObjectMeta{Name: "awaiting-consumer", Namespace: "prod", CreationTimestamp: old},
			Spec:       corev1.PersistentVolumeClaimSpec{StorageClassName: &scName},
			Status:     corev1.PersistentVolumeClaimStatus{Phase: corev1.ClaimPending},
		},
		&corev1.Event{
			ObjectMeta:     metav1.ObjectMeta{Name: "awaiting-consumer.1", Namespace: "prod"},
			InvolvedObject: corev1.ObjectReference{Kind: "PersistentVolumeClaim", Namespace: "prod", Name: "awaiting-consumer"},
			Type:           corev1.EventTypeWarning,
			Reason:         "FailedBinding",
			Message:        "waiting for first consumer to be created before binding",
			LastTimestamp:  metav1.NewTime(now.Add(-1 * time.Minute)),
		},
	)

	if err := InitTestResourceCache(client); err != nil {
		t.Fatalf("InitTestResourceCache: %v", err)
	}
	cache := GetResourceCache()
	time.Sleep(50 * time.Millisecond)
	if problems := DetectProblems(cache, "prod"); hasProblem(problems, "PersistentVolumeClaim", "awaiting-consumer", "Pending") {
		t.Fatalf("WaitForFirstConsumer PVC should stay suppressed despite Warning event: %+v", problems)
	}
}

func TestDetectProblems_TerminatingResources(t *testing.T) {
	defer ResetTestState()

	now := time.Now()
	oldCreated := metav1.NewTime(now.Add(-2 * time.Hour))
	oldDelete := metav1.NewTime(now.Add(-35 * time.Minute))
	pastShortWindowDelete := metav1.NewTime(now.Add(-3 * time.Minute))
	recentDelete := metav1.NewTime(now.Add(-1 * time.Minute))
	const secretValue = "must-not-appear-in-detection"

	client := fake.NewClientset(
		&corev1.ConfigMap{
			ObjectMeta: metav1.ObjectMeta{
				Name:              "config-stuck",
				Namespace:         "prod",
				CreationTimestamp: oldCreated,
				DeletionTimestamp: &pastShortWindowDelete,
				Finalizers:        []string{"example.com/config-finalizer"},
			},
		},
		&corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{
				Name:              "secret-stuck",
				Namespace:         "prod",
				CreationTimestamp: oldCreated,
				DeletionTimestamp: &pastShortWindowDelete,
				Finalizers:        []string{"example.com/secret-finalizer"},
			},
			Data: map[string][]byte{"token": []byte(secretValue)},
		},
		&corev1.ConfigMap{
			ObjectMeta: metav1.ObjectMeta{
				Name:              "config-recent",
				Namespace:         "prod",
				CreationTimestamp: oldCreated,
				DeletionTimestamp: &pastShortWindowDelete,
			},
		},
		&corev1.ConfigMap{
			ObjectMeta: metav1.ObjectMeta{
				Name:              "config-finalizer-recent",
				Namespace:         "prod",
				CreationTimestamp: oldCreated,
				DeletionTimestamp: &recentDelete,
				Finalizers:        []string{"example.com/config-finalizer"},
			},
		},
		&corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "config-normal", Namespace: "prod", CreationTimestamp: oldCreated}},
		&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "secret-normal", Namespace: "prod", CreationTimestamp: oldCreated}},
		&corev1.ConfigMap{
			ObjectMeta: metav1.ObjectMeta{
				Name:              "config-other-namespace",
				Namespace:         "staging",
				CreationTimestamp: oldCreated,
				DeletionTimestamp: &oldDelete,
				Finalizers:        []string{"example.com/finalizer"},
			},
		},
		&corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{
				Name:              "pod-stuck",
				Namespace:         "prod",
				CreationTimestamp: oldCreated,
				DeletionTimestamp: &oldDelete,
				Finalizers:        []string{"example.com/finalizer"},
			},
			Status: corev1.PodStatus{Phase: corev1.PodRunning},
		},
		&corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{
				Name:              "pod-recent",
				Namespace:         "prod",
				CreationTimestamp: oldCreated,
				DeletionTimestamp: &pastShortWindowDelete,
				Finalizers:        []string{"example.com/finalizer"},
			},
			Status: corev1.PodStatus{Phase: corev1.PodRunning},
		},
		&corev1.Service{
			ObjectMeta: metav1.ObjectMeta{
				Name:              "svc-recent",
				Namespace:         "prod",
				CreationTimestamp: oldCreated,
				DeletionTimestamp: &recentDelete,
			},
			Spec: corev1.ServiceSpec{Type: corev1.ServiceTypeLoadBalancer},
		},
		&appsv1.Deployment{
			ObjectMeta: metav1.ObjectMeta{
				Name:              "deploy-stuck",
				Namespace:         "prod",
				CreationTimestamp: oldCreated,
				DeletionTimestamp: &oldDelete,
			},
		},
	)

	if err := InitTestResourceCache(client); err != nil {
		t.Fatalf("InitTestResourceCache: %v", err)
	}
	cache := GetResourceCache()
	if cache == nil {
		t.Fatal("cache nil after init")
	}

	deadline := time.Now().Add(2 * time.Second)
	var problems []Detection
	for time.Now().Before(deadline) {
		problems = DetectProblems(cache, "prod")
		if hasProblem(problems, "Pod", "pod-stuck", "Terminating stuck") &&
			hasProblem(problems, "Deployment", "deploy-stuck", "Terminating stuck") &&
			hasProblem(problems, "ConfigMap", "config-stuck", "Terminating stuck") &&
			hasProblem(problems, "Secret", "secret-stuck", "Terminating stuck") {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}

	assertProblem(t, problems, "Pod", "pod-stuck", "Terminating stuck", "critical")
	if p, ok := lookupProblem(problems, "Pod", "pod-stuck", "Terminating stuck"); !ok || !strings.Contains(p.Message, "example.com/finalizer") {
		t.Fatalf("terminating pod problem = %+v, want finalizer context", p)
	}
	assertProblem(t, problems, "Deployment", "deploy-stuck", "Terminating stuck", "critical")
	assertProblem(t, problems, "ConfigMap", "config-stuck", "Terminating stuck", "medium")
	if p, ok := lookupProblem(problems, "ConfigMap", "config-stuck", "Terminating stuck"); !ok || !strings.Contains(p.Message, "example.com/config-finalizer") || p.Fingerprint != "lifecycle:terminating" {
		t.Fatalf("terminating ConfigMap problem = %+v, want finalizer context", p)
	}
	assertProblem(t, problems, "Secret", "secret-stuck", "Terminating stuck", "medium")
	if p, ok := lookupProblem(problems, "Secret", "secret-stuck", "Terminating stuck"); !ok {
		t.Fatal("terminating Secret problem not found")
	} else if !strings.Contains(p.Message, "example.com/secret-finalizer") {
		t.Fatalf("terminating Secret problem = %+v, want finalizer context", p)
	} else if p.Fingerprint != "lifecycle:terminating" {
		t.Fatalf("terminating Secret fingerprint = %q, want lifecycle:terminating", p.Fingerprint)
	} else if strings.Contains(fmt.Sprintf("%+v", p), secretValue) {
		t.Fatalf("terminating Secret problem leaked secret data: %+v", p)
	}
	if hasProblem(problems, "ConfigMap", "config-recent", "Terminating stuck") {
		t.Fatalf("ConfigMap without finalizers should keep the generic threshold: %+v", problems)
	}
	if hasProblem(problems, "ConfigMap", "config-finalizer-recent", "Terminating stuck") {
		t.Fatalf("ConfigMap below the short finalizer window should not be flagged: %+v", problems)
	}
	if hasProblem(problems, "ConfigMap", "config-normal", "Terminating stuck") ||
		hasProblem(problems, "Secret", "secret-normal", "Terminating stuck") {
		t.Fatalf("normal ConfigMap and Secret should not be flagged: %+v", problems)
	}
	if hasProblem(problems, "ConfigMap", "config-other-namespace", "Terminating stuck") {
		t.Fatalf("ConfigMap outside the requested namespace should not be flagged: %+v", problems)
	}
	if allProblems := DetectProblems(cache, ""); !hasProblem(allProblems, "ConfigMap", "config-other-namespace", "Terminating stuck") {
		t.Fatalf("all-namespace scan should include terminating ConfigMap from staging: %+v", allProblems)
	}
	if hasProblem(problems, "Service", "svc-recent", "Terminating stuck") {
		t.Fatalf("recently deleting Service should not be flagged: %+v", problems)
	}
	if hasProblem(problems, "Pod", "pod-recent", "Terminating stuck") {
		t.Fatalf("recently deleting Pod should keep the generic threshold: %+v", problems)
	}
}

func TestTerminatingProblem_ConfigMapSecretFinalizerThreshold(t *testing.T) {
	now := time.Now()
	object := func(deletedAgo time.Duration, finalizers ...string) metav1.Object {
		deleted := metav1.NewTime(now.Add(-deletedAgo))
		return &metav1.ObjectMeta{
			Name:              "target",
			Namespace:         "prod",
			CreationTimestamp: metav1.NewTime(now.Add(-time.Hour)),
			DeletionTimestamp: &deleted,
			Finalizers:        finalizers,
		}
	}

	tests := []struct {
		name       string
		kind       string
		group      string
		deletedAgo time.Duration
		finalizers []string
		want       bool
		wantLevel  string
	}{
		{name: "ConfigMap at short threshold", kind: "ConfigMap", deletedAgo: 2 * time.Minute, finalizers: []string{"example.com/cleanup"}, want: true, wantLevel: "medium"},
		{name: "Secret at short threshold", kind: "Secret", deletedAgo: 2 * time.Minute, finalizers: []string{"example.com/cleanup"}, want: true, wantLevel: "medium"},
		{name: "ConfigMap below short threshold", kind: "ConfigMap", deletedAgo: 2*time.Minute - time.Nanosecond, finalizers: []string{"example.com/cleanup"}},
		{name: "ConfigMap below generic threshold", kind: "ConfigMap", deletedAgo: 10*time.Minute - time.Nanosecond, finalizers: []string{"example.com/cleanup"}, want: true, wantLevel: "medium"},
		{name: "ConfigMap at generic threshold", kind: "ConfigMap", deletedAgo: 10 * time.Minute, finalizers: []string{"example.com/cleanup"}, want: true, wantLevel: "high"},
		{name: "ConfigMap below critical threshold", kind: "ConfigMap", deletedAgo: 30*time.Minute - time.Nanosecond, finalizers: []string{"example.com/cleanup"}, want: true, wantLevel: "high"},
		{name: "ConfigMap at critical threshold", kind: "ConfigMap", deletedAgo: 30 * time.Minute, finalizers: []string{"example.com/cleanup"}, want: true, wantLevel: "critical"},
		{name: "ConfigMap without finalizer", kind: "ConfigMap", deletedAgo: 3 * time.Minute},
		{name: "ConfigMap with foreground garbage collection keeps generic threshold", kind: "ConfigMap", deletedAgo: 3 * time.Minute, finalizers: []string{metav1.FinalizerDeleteDependents}},
		{name: "ConfigMap with foreground garbage collection emits at generic threshold", kind: "ConfigMap", deletedAgo: 10 * time.Minute, finalizers: []string{metav1.FinalizerDeleteDependents}, want: true, wantLevel: "high"},
		{name: "Secret with orphan garbage collection keeps generic threshold", kind: "Secret", deletedAgo: 3 * time.Minute, finalizers: []string{metav1.FinalizerOrphanDependents}},
		{name: "ConfigMap with controller and garbage collection finalizers uses short threshold", kind: "ConfigMap", deletedAgo: 3 * time.Minute, finalizers: []string{metav1.FinalizerDeleteDependents, "example.com/cleanup"}, want: true, wantLevel: "medium"},
		{name: "Pod keeps generic threshold", kind: "Pod", deletedAgo: 3 * time.Minute, finalizers: []string{"example.com/cleanup"}},
		{name: "Pod below generic threshold", kind: "Pod", deletedAgo: 10*time.Minute - time.Nanosecond, finalizers: []string{"example.com/cleanup"}},
		{name: "Pod at generic threshold", kind: "Pod", deletedAgo: 10 * time.Minute, finalizers: []string{"example.com/cleanup"}, want: true, wantLevel: "high"},
		{name: "colliding CRD kind keeps generic threshold", kind: "ConfigMap", group: "example.com", deletedAgo: 3 * time.Minute, finalizers: []string{"example.com/cleanup"}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			detection, got := terminatingProblem(tt.kind, tt.group, object(tt.deletedAgo, tt.finalizers...), now)
			if got != tt.want {
				t.Fatalf("terminatingProblem() emitted = %v, want %v; detection=%+v", got, tt.want, detection)
			}
			if got && detection.Severity != tt.wantLevel {
				t.Fatalf("terminatingProblem() severity = %q, want %q", detection.Severity, tt.wantLevel)
			}
		})
	}
}

func TestDetectProblems_TerminatingNamespaceClusterScoped(t *testing.T) {
	defer ResetTestState()

	now := time.Now()
	oldCreated := metav1.NewTime(now.Add(-2 * time.Hour))
	oldDelete := metav1.NewTime(now.Add(-35 * time.Minute))

	client := fake.NewClientset(&corev1.Namespace{
		ObjectMeta: metav1.ObjectMeta{
			Name:              "stuck",
			CreationTimestamp: oldCreated,
			DeletionTimestamp: &oldDelete,
			Finalizers:        []string{"kubernetes"},
		},
		Status: corev1.NamespaceStatus{
			Phase: corev1.NamespaceTerminating,
			Conditions: []corev1.NamespaceCondition{{
				Type:    corev1.NamespaceFinalizersRemaining,
				Status:  corev1.ConditionTrue,
				Reason:  "SomeFinalizersRemain",
				Message: "example.com/finalizer remains",
			}},
		},
	})

	if err := InitTestResourceCache(client); err != nil {
		t.Fatalf("InitTestResourceCache: %v", err)
	}
	cache := GetResourceCache()
	if cache == nil {
		t.Fatal("cache nil after init")
	}

	deadline := time.Now().Add(2 * time.Second)
	var problems []Detection
	for time.Now().Before(deadline) {
		problems = DetectProblems(cache, "")
		if hasProblem(problems, "Namespace", "stuck", "Namespace terminating stuck") {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}

	assertProblem(t, problems, "Namespace", "stuck", "Namespace terminating stuck", "critical")
	if p, ok := lookupProblem(problems, "Namespace", "stuck", "Namespace terminating stuck"); !ok || !strings.Contains(p.Message, "NamespaceFinalizersRemaining") {
		t.Fatalf("terminating namespace problem = %+v, want status condition context", p)
	}
	if scoped := DetectProblems(cache, "prod"); hasProblem(scoped, "Namespace", "stuck", "Namespace terminating stuck") {
		t.Fatalf("namespace-scoped scan should not include cluster-scoped namespace issue: %+v", scoped)
	}
}

func hasProblem(problems []Detection, kind, name, reason string) bool {
	for _, p := range problems {
		if p.Kind == kind && p.Name == name && p.Reason == reason {
			return true
		}
	}
	return false
}

func assertProblem(t *testing.T, problems []Detection, kind, name, reason, severity string) {
	t.Helper()
	for _, p := range problems {
		if p.Kind != kind || p.Name != name || p.Reason != reason {
			continue
		}
		if p.Severity != severity {
			t.Fatalf("%s/%s severity = %q, want %q; problem=%+v", kind, name, p.Severity, severity, p)
		}
		return
	}
	t.Fatalf("missing problem kind=%s name=%s reason=%q; got %+v", kind, name, reason, problems)
}

func lookupProblem(problems []Detection, kind, name, reason string) (Detection, bool) {
	for _, p := range problems {
		if p.Kind == kind && p.Name == name && p.Reason == reason {
			return p, true
		}
	}
	return Detection{}, false
}

func TestDetectProblems_PDBBlocksEvictions(t *testing.T) {
	defer ResetTestState()

	now := time.Now()
	old := metav1.NewTime(now.Add(-10 * time.Minute))
	one := intstr.FromInt32(1)
	half := intstr.FromString("50%")

	mkPDB := func(name string, minAvailable intstr.IntOrString, allowed, current, desired, expected int32) *policyv1.PodDisruptionBudget {
		return &policyv1.PodDisruptionBudget{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "prod", CreationTimestamp: old, Generation: 1},
			Spec: policyv1.PodDisruptionBudgetSpec{
				MinAvailable: &minAvailable,
				Selector:     &metav1.LabelSelector{MatchLabels: map[string]string{"app": name}},
			},
			Status: policyv1.PodDisruptionBudgetStatus{
				ObservedGeneration: 1,
				DisruptionsAllowed: allowed,
				CurrentHealthy:     current,
				DesiredHealthy:     desired,
				ExpectedPods:       expected,
				Conditions: []metav1.Condition{{
					Type:               policyv1.DisruptionAllowedCondition,
					Status:             metav1.ConditionFalse,
					Reason:             policyv1.InsufficientPodsReason,
					LastTransitionTime: old,
				}},
			},
		}
	}

	client := fake.NewClientset(
		mkPDB("blocked", one, 0, 1, 1, 1),                // all selected pods healthy, but no eviction budget
		mkPDB("temporarily-unhealthy", half, 0, 1, 1, 2), // no budget because a pod is unhealthy
		mkPDB("has-budget", half, 1, 3, 2, 3),            // healthy and at least one eviction allowed
		mkPDB("empty", one, 0, 0, 0, 0),                  // selector currently matches no pods
	)
	if err := InitTestResourceCache(client); err != nil {
		t.Fatalf("InitTestResourceCache: %v", err)
	}
	cache := GetResourceCache()

	const reason = "Voluntary evictions blocked"
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if hasProblem(DetectProblems(cache, "prod"), "PodDisruptionBudget", "blocked", reason) {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	problems := DetectProblems(cache, "prod")

	p, ok := lookupProblem(problems, "PodDisruptionBudget", "blocked", reason)
	if !ok {
		t.Fatalf("missing blocked PDB problem; got %+v", problems)
	}
	if p.Severity != "high" || p.Group != "policy" {
		t.Fatalf("blocked PDB severity/group = %q/%q, want high/policy; problem=%+v", p.Severity, p.Group, p)
	}
	if !strings.Contains(p.Message, "node drains and upgrades cannot evict") {
		t.Fatalf("blocked PDB message should explain drain/upgrade impact; got %q", p.Message)
	}
	for _, name := range []string{"temporarily-unhealthy", "has-budget", "empty"} {
		if hasProblem(problems, "PodDisruptionBudget", name, reason) {
			t.Errorf("PDB %s should not be flagged as structurally blocking evictions: %+v", name, problems)
		}
	}
}

// TestDetectProblems_SharedRWOVolume pins the multi-replica single-node volume
// detector: a Deployment wanting >1 replica that mounts a ReadWriteOnce PVC is
// info posture (replicas on one node share it fine), a ReadWriteOncePod mount is
// high (only one pod can use it), and a single-replica RWO mount and a
// multi-replica ReadWriteMany mount are not flagged.
func TestDetectProblems_SharedRWOVolume(t *testing.T) {
	defer ResetTestState()

	two := int32(2)
	one := int32(1)
	three := int32(3)

	mkDeploy := func(name string, replicas *int32, claim string) *appsv1.Deployment {
		return &appsv1.Deployment{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "prod"},
			Spec: appsv1.DeploymentSpec{
				Replicas: replicas,
				Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{
					Containers: []corev1.Container{{
						Name:         "app",
						VolumeMounts: []corev1.VolumeMount{{Name: "data", MountPath: "/data"}},
					}},
					Volumes: []corev1.Volume{{
						Name:         "data",
						VolumeSource: corev1.VolumeSource{PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: claim}},
					}},
				}},
			},
		}
	}
	mkPVCPhase := func(name string, phase corev1.PersistentVolumeClaimPhase, mode corev1.PersistentVolumeAccessMode) *corev1.PersistentVolumeClaim {
		return &corev1.PersistentVolumeClaim{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "prod"},
			Spec:       corev1.PersistentVolumeClaimSpec{AccessModes: []corev1.PersistentVolumeAccessMode{mode}},
			Status:     corev1.PersistentVolumeClaimStatus{Phase: phase, AccessModes: []corev1.PersistentVolumeAccessMode{mode}},
		}
	}
	mkPVC := func(name string, mode corev1.PersistentVolumeAccessMode) *corev1.PersistentVolumeClaim {
		return mkPVCPhase(name, corev1.ClaimBound, mode)
	}

	client := fake.NewClientset(
		mkDeploy("conflict", &two, "rwo-pvc"), // 2 replicas + RWO → flagged
		mkDeploy("single", &one, "rwo-pvc"),   // 1 replica + RWO → fine
		mkDeploy("rwx", &three, "rwx-pvc"),    // 3 replicas + RWX → fine
		mkDeploy("pending", &two, "pending-pvc"),
		mkDeploy("rwop", &two, "rwop-pvc"),
		mkPVC("rwo-pvc", corev1.ReadWriteOnce),
		mkPVC("rwop-pvc", corev1.ReadWriteOncePod),
		mkPVC("rwx-pvc", corev1.ReadWriteMany),
		mkPVCPhase("pending-pvc", corev1.ClaimPending, corev1.ReadWriteOnce),
	)
	if err := InitTestResourceCache(client); err != nil {
		t.Fatalf("InitTestResourceCache: %v", err)
	}
	cache := GetResourceCache()

	const reason = SharedRWOVolumeReason
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if hasProblem(DetectProblems(cache, "prod"), "Deployment", "conflict", reason) {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	problems := DetectProblems(cache, "prod")

	assertProblem(t, problems, "Deployment", "conflict", reason, "info")
	if p, _ := lookupProblem(problems, "Deployment", "conflict", reason); strings.Contains(p.Message, "can't start") ||
		!strings.Contains(p.Message, "only one node mount the volume") || !strings.Contains(p.Message, "replicas on that node can share it") {
		t.Errorf("RWO message should describe the node-level risk, not claim replicas can't start: %q", p.Message)
	}
	assertProblem(t, problems, "Deployment", "rwop", SharedRWOPVolumeReason, "high")
	if p, _ := lookupProblem(problems, "Deployment", "rwop", SharedRWOPVolumeReason); !strings.Contains(p.Message, "only one replica can run") {
		t.Errorf("RWOP message = %q", p.Message)
	}
	if hasProblem(problems, "Deployment", "single", reason) {
		t.Errorf("single-replica RWO mount should not be flagged: %+v", problems)
	}
	if hasProblem(problems, "Deployment", "rwx", reason) {
		t.Errorf("multi-replica RWX mount should not be flagged: %+v", problems)
	}
	if hasProblem(problems, "Deployment", "pending", reason) {
		t.Errorf("Pending RWO PVC should surface as a binding issue, not a replica access conflict: %+v", problems)
	}
}

func TestDetectProblems_RolloutStuckExplainsRWORollingUpdate(t *testing.T) {
	defer ResetTestState()

	now := time.Now()
	old := metav1.NewTime(now.Add(-20 * time.Minute))
	transition := metav1.NewTime(now.Add(-5 * time.Minute))
	one := int32(1)

	mkDeploy := func(name string, strategy appsv1.DeploymentStrategyType) *appsv1.Deployment {
		return &appsv1.Deployment{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "prod", CreationTimestamp: old},
			Spec: appsv1.DeploymentSpec{
				Replicas: &one,
				Strategy: appsv1.DeploymentStrategy{Type: strategy},
				Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{
					Containers: []corev1.Container{{
						Name:         "app",
						VolumeMounts: []corev1.VolumeMount{{Name: "data", MountPath: "/data"}},
					}},
					Volumes: []corev1.Volume{{
						Name:         "data",
						VolumeSource: corev1.VolumeSource{PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: "data"}},
					}},
				}},
			},
			Status: appsv1.DeploymentStatus{
				Conditions: []appsv1.DeploymentCondition{{
					Type:               appsv1.DeploymentProgressing,
					Status:             corev1.ConditionFalse,
					Reason:             "ProgressDeadlineExceeded",
					Message:            "ReplicaSet has timed out progressing.",
					LastTransitionTime: transition,
				}},
			},
		}
	}
	client := fake.NewClientset(
		mkDeploy("rolling", appsv1.RollingUpdateDeploymentStrategyType),
		mkDeploy("recreate", appsv1.RecreateDeploymentStrategyType),
		&corev1.PersistentVolumeClaim{
			ObjectMeta: metav1.ObjectMeta{Name: "data", Namespace: "prod"},
			Spec:       corev1.PersistentVolumeClaimSpec{AccessModes: []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce}},
			Status:     corev1.PersistentVolumeClaimStatus{Phase: corev1.ClaimBound, AccessModes: []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce}},
		},
	)
	if err := InitTestResourceCache(client); err != nil {
		t.Fatalf("InitTestResourceCache: %v", err)
	}
	cache := GetResourceCache()

	const reason = "Rollout stuck"
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if hasProblem(DetectProblems(cache, "prod"), "Deployment", "rolling", reason) &&
			hasProblem(DetectProblems(cache, "prod"), "Deployment", "recreate", reason) {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	problems := DetectProblems(cache, "prod")

	rolling, ok := lookupProblem(problems, "Deployment", "rolling", reason)
	if !ok {
		t.Fatalf("missing rolling rollout problem; got %+v", problems)
	}
	if !strings.Contains(rolling.Message, "strategy: Recreate") || !strings.Contains(rolling.Message, `ReadWriteOnce PVC "data"`) {
		t.Fatalf("rolling rollout message should include RWO/RollingUpdate fix; got %q", rolling.Message)
	}
	recreate, ok := lookupProblem(problems, "Deployment", "recreate", reason)
	if !ok {
		t.Fatalf("missing recreate rollout problem; got %+v", problems)
	}
	if strings.Contains(recreate.Message, "strategy: Recreate") {
		t.Fatalf("recreate rollout should not get RWO/RollingUpdate hint; got %q", recreate.Message)
	}
}

// Pins the observedGeneration==1 issue_timing rule for stuck rollouts: gen 1 rescues
// only the no-verdict (gray zone / missing LTT) case. A timestamp-backed
// "started_after_resource_was_healthy" verdict must survive — generation only bumps on spec changes, so
// a gen-1 Deployment that ran healthy then broke is still gen 1.
func TestDetectProblems_RolloutStuckIssueTimingGen1(t *testing.T) {
	defer ResetTestState()

	now := time.Now()
	stuckCond := func(ltt time.Time) []appsv1.DeploymentCondition {
		return []appsv1.DeploymentCondition{{
			Type:               appsv1.DeploymentProgressing,
			Status:             corev1.ConditionFalse,
			Reason:             "ProgressDeadlineExceeded",
			Message:            "ReplicaSet has timed out progressing",
			LastTransitionTime: metav1.NewTime(ltt),
		}}
	}
	client := fake.NewClientset(
		// Healthy ~2h, then stuck 10m ago → started_after_resource_was_healthy; gen==1 must not override.
		&appsv1.Deployment{
			ObjectMeta: metav1.ObjectMeta{Name: "gen1-runtime", Namespace: "prod", CreationTimestamp: metav1.NewTime(now.Add(-2 * time.Hour))},
			Status:     appsv1.DeploymentStatus{ObservedGeneration: 1, Conditions: stuckCond(now.Add(-10 * time.Minute))},
		},
		// Gray zone (healthy ~4m of an 8m life) → no LTT verdict → gen==1 rescue.
		&appsv1.Deployment{
			ObjectMeta: metav1.ObjectMeta{Name: "gen1-gray", Namespace: "prod", CreationTimestamp: metav1.NewTime(now.Add(-8 * time.Minute))},
			Status:     appsv1.DeploymentStatus{ObservedGeneration: 1, Conditions: stuckCond(now.Add(-4 * time.Minute))},
		},
		// No usable condition timestamp: the first-generation spec still proves
		// this is the initial rollout, while the exact onset remains unknown.
		&appsv1.Deployment{
			ObjectMeta: metav1.ObjectMeta{Name: "gen1-no-ltt", Namespace: "prod", CreationTimestamp: metav1.NewTime(now.Add(-8 * time.Minute))},
			Status:     appsv1.DeploymentStatus{ObservedGeneration: 1, Conditions: stuckCond(time.Time{})},
		},
		// Never healthy: Available=False pinned at creation outranks the
		// recent Progressing LTT (which re-triggers on every rollout retry and
		// would otherwise read as a months-long healthy window).
		&appsv1.Deployment{
			ObjectMeta: metav1.ObjectMeta{Name: "never-healthy", Namespace: "prod", CreationTimestamp: metav1.NewTime(now.Add(-2 * time.Hour))},
			Status: appsv1.DeploymentStatus{ObservedGeneration: 5, Conditions: append(stuckCond(now.Add(-10*time.Minute)), appsv1.DeploymentCondition{
				Type:               appsv1.DeploymentAvailable,
				Status:             corev1.ConditionFalse,
				Reason:             "MinimumReplicasUnavailable",
				LastTransitionTime: metav1.NewTime(now.Add(-2 * time.Hour)),
			})},
		},
	)

	if err := InitTestResourceCache(client); err != nil {
		t.Fatalf("InitTestResourceCache: %v", err)
	}
	cache := GetResourceCache()

	deadline := time.Now().Add(2 * time.Second)
	var problems []Detection
	for time.Now().Before(deadline) {
		problems = DetectProblems(cache, "prod")
		if hasProblem(problems, "Deployment", "gen1-runtime", "Rollout stuck") && hasProblem(problems, "Deployment", "gen1-gray", "Rollout stuck") {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}

	rt, ok := lookupProblem(problems, "Deployment", "gen1-runtime", "Rollout stuck")
	if !ok || rt.IssueTiming != "started_after_resource_was_healthy" || rt.IssueTimingBasis != "condition" {
		t.Errorf("gen1-runtime issue_timing = (%q, %q), want (started_after_resource_was_healthy, condition); ok=%v", rt.IssueTiming, rt.IssueTimingBasis, ok)
	}
	gray, ok := lookupProblem(problems, "Deployment", "gen1-gray", "Rollout stuck")
	if !ok || gray.IssueTiming != "started_at_resource_creation" || gray.IssueTimingBasis != "spec" {
		t.Errorf("gen1-gray issue_timing = (%q, %q), want (started_at_resource_creation, spec); ok=%v", gray.IssueTiming, gray.IssueTimingBasis, ok)
	}
	noLTT, ok := lookupProblem(problems, "Deployment", "gen1-no-ltt", "Rollout stuck")
	if !ok || noLTT.IssueTiming != "started_at_resource_creation" || noLTT.IssueTimingBasis != "spec" || !noLTT.OnsetUnknown {
		t.Errorf("gen1-no-ltt timing = (%q, %q), onsetUnknown=%v; want (started_at_resource_creation, spec), true; ok=%v", noLTT.IssueTiming, noLTT.IssueTimingBasis, noLTT.OnsetUnknown, ok)
	}
	nh, ok := lookupProblem(problems, "Deployment", "never-healthy", "Rollout stuck")
	if !ok || nh.IssueTiming != "started_at_resource_creation" || nh.IssueTimingBasis != "condition" {
		t.Errorf("never-healthy issue_timing = (%q, %q), want (started_at_resource_creation, condition); ok=%v", nh.IssueTiming, nh.IssueTimingBasis, ok)
	} else if !nh.OnsetAt.Equal(now.Add(-2 * time.Hour)) {
		t.Errorf("never-healthy onset = %v, want resource creation %v", nh.OnsetAt, now.Add(-2*time.Hour))
	}
	for _, problem := range problems {
		if problem.IssueTiming != "" && problem.IssueTimingBasis != "spec" && problem.OnsetAt.IsZero() {
			t.Errorf("timestamp-backed issue_timing lost exact onset: %+v", problem)
		}
	}
}

// Pins the two pod-issue_timing paths: a crashloop pod created alongside a young
// Deployment classifies started_at_resource_creation via creation-timestamp proximity
// (pod_creation basis — the Available condition races with CrashLoopBackOff's
// brief ready windows), while the same shape on an old Deployment with no
// Available=False condition must omit issue_timing rather than guess.
func TestDetectProblems_PodIssueTimingCreationProximity(t *testing.T) {
	defer ResetTestState()

	now := time.Now()
	controller := true
	crashloopPodR := func(name, rsName string, created time.Time, restarts int32) *corev1.Pod {
		return &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{
				Name: name, Namespace: "prod", CreationTimestamp: metav1.NewTime(created),
				OwnerReferences: []metav1.OwnerReference{{APIVersion: "apps/v1", Kind: "ReplicaSet", Name: rsName, Controller: &controller}},
			},
			Status: corev1.PodStatus{
				Phase: corev1.PodRunning,
				ContainerStatuses: []corev1.ContainerStatus{{
					Name:         "app",
					RestartCount: restarts,
					State:        corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "CrashLoopBackOff"}},
				}},
			},
		}
	}
	crashloopPod := func(name, rsName string, created time.Time) *corev1.Pod {
		return crashloopPodR(name, rsName, created, 0)
	}
	rs := func(name, depName string, created time.Time) *appsv1.ReplicaSet {
		return &appsv1.ReplicaSet{ObjectMeta: metav1.ObjectMeta{
			Name: name, Namespace: "prod", CreationTimestamp: metav1.NewTime(created),
			OwnerReferences: []metav1.OwnerReference{{APIVersion: "apps/v1", Kind: "Deployment", Name: depName, Controller: &controller}},
		}}
	}
	deployWithAvail := func(name string, created time.Time, avail corev1.ConditionStatus, availLTT time.Time) *appsv1.Deployment {
		return &appsv1.Deployment{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "prod", CreationTimestamp: metav1.NewTime(created)},
			Status: appsv1.DeploymentStatus{Conditions: []appsv1.DeploymentCondition{{
				Type: appsv1.DeploymentAvailable, Status: avail, LastTransitionTime: metav1.NewTime(availLTT),
			}}},
		}
	}

	youngCreated := now.Add(-5 * time.Minute)
	veteranCreated := now.Add(-2 * time.Hour)
	client := fake.NewClientset(
		// Young Deployment, pod created 40s after it → pod_creation started_at_resource_creation.
		&appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: "young", Namespace: "prod", CreationTimestamp: metav1.NewTime(youngCreated)}},
		rs("young-1", "young", youngCreated),
		crashloopPod("young-1-abc", "young-1", youngCreated.Add(40*time.Second)),
		// Old Deployment, original pod crashing now, no Available=False → omit.
		&appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: "veteran", Namespace: "prod", CreationTimestamp: metav1.NewTime(veteranCreated)}},
		rs("veteran-1", "veteran", veteranCreated),
		crashloopPod("veteran-1-abc", "veteran-1", veteranCreated.Add(30*time.Second)),
		// Backoff replacement: pod recreated 4m after the dep, but in the
		// ORIGINAL RS (created with the dep) with restarts → backdate to deploy.
		&appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: "replaced", Namespace: "prod", CreationTimestamp: metav1.NewTime(now.Add(-10 * time.Minute))}},
		rs("replaced-1", "replaced", now.Add(-10*time.Minute)),
		crashloopPodR("replaced-1-abc", "replaced-1", now.Add(-6*time.Minute), 4),
		// Mid-life rollout regression: NEW RS created 2m ago on a 10m-old dep;
		// its crashing pod must NOT be backdated to deploy time.
		&appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: "midroll", Namespace: "prod", CreationTimestamp: metav1.NewTime(now.Add(-10 * time.Minute))}},
		rs("midroll-1", "midroll", now.Add(-10*time.Minute)),
		rs("midroll-2", "midroll", now.Add(-2*time.Minute)),
		crashloopPodR("midroll-2-abc", "midroll-2", now.Add(-90*time.Second), 3),
		// Chronic flapper: 2h-old deployment whose Available LTT keeps
		// resetting as the crashloop cycles readiness. The flap-poisoned LTT
		// must not produce after-healthy — omit.
		deployWithAvail("flapper", now.Add(-2*time.Hour), corev1.ConditionFalse, now.Add(-5*time.Minute)),
		rs("flapper-1", "flapper", now.Add(-2*time.Hour)),
		crashloopPodR("flapper-1-abc", "flapper-1", now.Add(-30*time.Minute), 22),
		// Never healthy: Available=False pinned at creation never went True —
		// flap-immune proof of at-creation even for an old crashlooper.
		deployWithAvail("nevergood", now.Add(-2*time.Hour), corev1.ConditionFalse, now.Add(-2*time.Hour)),
		rs("nevergood-1", "nevergood", now.Add(-2*time.Hour)),
		crashloopPodR("nevergood-1-abc", "nevergood-1", now.Add(-40*time.Minute), 22),
		// Surge-rollout regression: new RS 20m ago while Available is still
		// True (old pods serving) — the workload was demonstrably healthy
		// before this rollout.
		deployWithAvail("surge", now.Add(-2*time.Hour), corev1.ConditionTrue, now.Add(-2*time.Hour)),
		rs("surge-1", "surge", now.Add(-2*time.Hour)),
		rs("surge-2", "surge", now.Add(-20*time.Minute)),
		crashloopPodR("surge-2-abc", "surge-2", now.Add(-18*time.Minute), 5),
		// Stable-pod late failure: ImagePull-style pods never start, so
		// readiness never cycles and the Available LTT is trustworthy.
		deployWithAvail("latebreak", now.Add(-2*time.Hour), corev1.ConditionFalse, now.Add(-30*time.Minute)),
		rs("latebreak-1", "latebreak", now.Add(-2*time.Hour)),
		crashloopPodR("latebreak-1-abc", "latebreak-1", now.Add(-25*time.Minute), 0),
	)

	if err := InitTestResourceCache(client); err != nil {
		t.Fatalf("InitTestResourceCache: %v", err)
	}
	cache := GetResourceCache()

	deadline := time.Now().Add(2 * time.Second)
	var problems []Detection
	for time.Now().Before(deadline) {
		problems = DetectProblems(cache, "prod")
		if hasProblem(problems, "Pod", "young-1-abc", "CrashLoopBackOff") && hasProblem(problems, "Pod", "veteran-1-abc", "CrashLoopBackOff") {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}

	young, ok := lookupProblem(problems, "Pod", "young-1-abc", "CrashLoopBackOff")
	if !ok || young.IssueTiming != "started_at_resource_creation" || young.IssueTimingBasis != "pod_creation" {
		t.Errorf("young pod issue_timing = (%q, %q), want (started_at_resource_creation, pod_creation); ok=%v", young.IssueTiming, young.IssueTimingBasis, ok)
	}
	veteran, ok := lookupProblem(problems, "Pod", "veteran-1-abc", "CrashLoopBackOff")
	if !ok || veteran.IssueTiming != "" || veteran.IssueTimingBasis != "" {
		t.Errorf("veteran pod issue_timing = (%q, %q), want omitted; ok=%v", veteran.IssueTiming, veteran.IssueTimingBasis, ok)
	}
	replaced, ok := lookupProblem(problems, "Pod", "replaced-1-abc", "CrashLoopBackOff")
	if !ok || replaced.IssueTiming != "started_at_resource_creation" || replaced.IssueTimingBasis != "pod_creation" {
		t.Errorf("backoff-replacement pod issue_timing = (%q, %q), want (started_at_resource_creation, pod_creation); ok=%v", replaced.IssueTiming, replaced.IssueTimingBasis, ok)
	}
	midroll, ok := lookupProblem(problems, "Pod", "midroll-2-abc", "CrashLoopBackOff")
	if !ok || midroll.IssueTiming == "started_at_resource_creation" {
		t.Errorf("mid-rollout pod in a new RS must not be backdated to deploy time, got (%q, %q); ok=%v", midroll.IssueTiming, midroll.IssueTimingBasis, ok)
	}
	flapper, ok := lookupProblem(problems, "Pod", "flapper-1-abc", "CrashLoopBackOff")
	if !ok || flapper.IssueTiming != "" {
		t.Errorf("chronic flapper must omit issue_timing (flap-poisoned Available LTT), got (%q, %q); ok=%v", flapper.IssueTiming, flapper.IssueTimingBasis, ok)
	}
	nevergood, ok := lookupProblem(problems, "Pod", "nevergood-1-abc", "CrashLoopBackOff")
	if !ok || nevergood.IssueTiming != "started_at_resource_creation" || nevergood.IssueTimingBasis != "owner_condition" {
		t.Errorf("never-healthy crashlooper = (%q, %q), want (started_at_resource_creation, owner_condition); ok=%v", nevergood.IssueTiming, nevergood.IssueTimingBasis, ok)
	}
	surge, ok := lookupProblem(problems, "Pod", "surge-2-abc", "CrashLoopBackOff")
	if !ok || surge.IssueTiming != "started_after_resource_was_healthy" || surge.IssueTimingBasis != "pod_creation" {
		t.Errorf("surge-rollout pod = (%q, %q), want (started_after_resource_was_healthy, pod_creation); ok=%v", surge.IssueTiming, surge.IssueTimingBasis, ok)
	}
	latebreak, ok := lookupProblem(problems, "Pod", "latebreak-1-abc", "CrashLoopBackOff")
	if !ok || latebreak.IssueTiming != "started_after_resource_was_healthy" || latebreak.IssueTimingBasis != "owner_condition" {
		t.Errorf("stable-pod late failure = (%q, %q), want (started_after_resource_was_healthy, owner_condition); ok=%v", latebreak.IssueTiming, latebreak.IssueTimingBasis, ok)
	}
	for _, problem := range problems {
		if problem.Kind == "Pod" && problem.Reason == "CrashLoopBackOff" && (!problem.OnsetAt.IsZero() || !problem.OnsetUnknown) {
			t.Errorf("pod symptom onset must remain unknown when only workload timing is available: %+v", problem)
		}
		if problem.Kind != "Pod" && problem.IssueTiming != "" && problem.IssueTimingBasis != "spec" && problem.OnsetAt.IsZero() {
			t.Errorf("timestamp-backed issue_timing lost exact onset: %+v", problem)
		}
	}
}

// TestJobDetectionStampsControllerOwner verifies a CronJob-owned failed Job
// carries its CronJob as the resolved owner, so job_failed rolls up to the same
// subject its pods do (their top owner is the CronJob) and the coalescing pass
// can match them.
// TestJobDetectionStaysOwnSubject pins that a failed Job is NOT rolled up to its
// CronJob owner — it stays its own subject so a failing Job's detail page keeps
// showing the issue (the pods skip the Job in the owner chain, so rolling
// job_failed up to the CronJob would fold it away from the Job).
func TestJobDetectionStaysOwnSubject(t *testing.T) {
	now := time.Now()
	controller := true
	client := fake.NewClientset(
		&batchv1.Job{
			ObjectMeta: metav1.ObjectMeta{
				Name:              "nightly-run",
				Namespace:         "prod",
				CreationTimestamp: metav1.NewTime(now.Add(-10 * time.Minute)),
				OwnerReferences: []metav1.OwnerReference{{
					APIVersion: "batch/v1", Kind: "CronJob", Name: "nightly", Controller: &controller,
				}},
			},
			Status: batchv1.JobStatus{
				Conditions: []batchv1.JobCondition{{
					Type: batchv1.JobFailed, Status: corev1.ConditionTrue, Reason: "BackoffLimitExceeded",
				}},
			},
		},
	)
	if err := InitTestResourceCache(client); err != nil {
		t.Fatalf("InitTestResourceCache: %v", err)
	}
	cache := GetResourceCache()

	var owned Detection
	var okOwned bool
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		owned, okOwned = lookupProblem(DetectProblems(cache, "prod"), "Job", "nightly-run", "BackoffLimitExceeded")
		if okOwned {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !okOwned {
		t.Fatal("CronJob-owned failed Job not detected")
	}
	if owned.OwnerKind != "" {
		t.Errorf("a CronJob-owned failed Job must stay its own subject (no owner stamp), got owner kind %q", owned.OwnerKind)
	}
}

func TestStatefulSetRolloutWithinBudget(t *testing.T) {
	rolling := func() *appsv1.StatefulSet {
		return &appsv1.StatefulSet{
			ObjectMeta: metav1.ObjectMeta{Generation: 2},
			Spec:       appsv1.StatefulSetSpec{Replicas: ptrInt32(3)},
			Status: appsv1.StatefulSetStatus{
				ObservedGeneration: 2,
				Replicas:           3,
				ReadyReplicas:      2,
				AvailableReplicas:  2,
				CurrentRevision:    "db-old",
				UpdateRevision:     "db-new",
			},
		}
	}
	cases := []struct {
		name   string
		mutate func(*appsv1.StatefulSet)
		want   bool
	}{
		{"one pod replaced at a time", func(*appsv1.StatefulSet) {}, true},
		{"explicit RollingUpdate strategy", func(s *appsv1.StatefulSet) {
			s.Spec.UpdateStrategy.Type = appsv1.RollingUpdateStatefulSetStrategyType
		}, true},
		{"rollout complete", func(s *appsv1.StatefulSet) { s.Status.CurrentRevision = "db-new" }, false},
		{"no revision recorded", func(s *appsv1.StatefulSet) { s.Status.CurrentRevision, s.Status.UpdateRevision = "", "" }, false},
		{"two short", func(s *appsv1.StatefulSet) { s.Status.ReadyReplicas, s.Status.AvailableReplicas = 1, 1 }, false},
		{"ready but not yet available counts against the budget", func(s *appsv1.StatefulSet) { s.Status.AvailableReplicas = 1 }, false},
		{"nothing available", func(s *appsv1.StatefulSet) {
			s.Spec.Replicas = ptrInt32(1)
			s.Status.Replicas, s.Status.ReadyReplicas, s.Status.AvailableReplicas = 1, 0, 0
		}, false},
		{"partitioned", func(s *appsv1.StatefulSet) {
			s.Spec.UpdateStrategy.RollingUpdate = &appsv1.RollingUpdateStatefulSetStrategy{Partition: ptrInt32(1)}
		}, false},
		{"OnDelete", func(s *appsv1.StatefulSet) { s.Spec.UpdateStrategy.Type = appsv1.OnDeleteStatefulSetStrategyType }, false},
		{"maxUnavailable 2 is feature-gated, so two short stays critical", func(s *appsv1.StatefulSet) {
			two := intstr.FromInt32(2)
			s.Spec.UpdateStrategy.RollingUpdate = &appsv1.RollingUpdateStatefulSetStrategy{MaxUnavailable: &two}
			s.Status.ReadyReplicas, s.Status.AvailableReplicas = 1, 1
		}, false},
		{"percentage maxUnavailable is feature-gated too", func(s *appsv1.StatefulSet) {
			pct := intstr.FromString("70%")
			s.Spec.UpdateStrategy.RollingUpdate = &appsv1.RollingUpdateStatefulSetStrategy{MaxUnavailable: &pct}
			s.Status.ReadyReplicas, s.Status.AvailableReplicas = 1, 1
		}, false},
		{"status from an older generation", func(s *appsv1.StatefulSet) { s.Status.ObservedGeneration = 1 }, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := rolling()
			tc.mutate(s)
			if got := statefulSetRolloutWithinBudget(s, schedDesiredReplicas(s.Spec.Replicas)); got != tc.want {
				t.Fatalf("statefulSetRolloutWithinBudget = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestDaemonSetRolloutWithinBudget(t *testing.T) {
	rolling := func(maxUnavailable, maxSurge intstr.IntOrString) *appsv1.DaemonSet {
		return &appsv1.DaemonSet{
			ObjectMeta: metav1.ObjectMeta{Generation: 2},
			Spec: appsv1.DaemonSetSpec{UpdateStrategy: appsv1.DaemonSetUpdateStrategy{
				Type:          appsv1.RollingUpdateDaemonSetStrategyType,
				RollingUpdate: &appsv1.RollingUpdateDaemonSet{MaxUnavailable: &maxUnavailable, MaxSurge: &maxSurge},
			}},
			Status: appsv1.DaemonSetStatus{
				ObservedGeneration:     2,
				DesiredNumberScheduled: 10,
				CurrentNumberScheduled: 10,
				UpdatedNumberScheduled: 4,
				NumberAvailable:        9,
				NumberUnavailable:      1,
			},
		}
	}
	one, zero := intstr.FromInt32(1), intstr.FromInt32(0)
	cases := []struct {
		name string
		ds   *appsv1.DaemonSet
		want bool
	}{
		{"default budget of one", rolling(one, zero), true},
		{"beyond budget", func() *appsv1.DaemonSet {
			d := rolling(one, zero)
			d.Status.NumberAvailable, d.Status.NumberUnavailable = 8, 2
			return d
		}(), false},
		{"percent rounds up: 15% of 10 allows 2", func() *appsv1.DaemonSet {
			d := rolling(intstr.FromString("15%"), zero)
			d.Status.NumberAvailable, d.Status.NumberUnavailable = 8, 2
			return d
		}(), true},
		{"no surge or unavailability allowed falls back to one", rolling(zero, zero), true},
		{"surge-only rollout keeps every node available", rolling(zero, one), false},
		{"last replacement counted updated before it is available", func() *appsv1.DaemonSet {
			d := rolling(one, zero)
			d.Status.UpdatedNumberScheduled = 10
			return d
		}(), false},
		{"nothing available", func() *appsv1.DaemonSet {
			d := rolling(one, zero)
			d.Status.DesiredNumberScheduled, d.Status.CurrentNumberScheduled, d.Status.UpdatedNumberScheduled = 1, 1, 0
			d.Status.NumberAvailable, d.Status.NumberUnavailable = 0, 1
			return d
		}(), false},
		{"status from an older generation", func() *appsv1.DaemonSet {
			d := rolling(one, zero)
			d.Status.ObservedGeneration = 1
			return d
		}(), false},
		{"OnDelete", func() *appsv1.DaemonSet {
			d := rolling(one, zero)
			d.Spec.UpdateStrategy = appsv1.DaemonSetUpdateStrategy{Type: appsv1.OnDeleteDaemonSetStrategyType}
			return d
		}(), false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := daemonSetRolloutWithinBudget(tc.ds); got != tc.want {
				t.Fatalf("daemonSetRolloutWithinBudget = %v, want %v", got, tc.want)
			}
		})
	}
}

// TestDetectProblems_RollingUpdateWithinBudgetIsWarning pins the severity
// StatefulSets and DaemonSets carry while a RollingUpdate is replacing pods
// within its budget: still listed, since nothing ends a stuck rollout of these
// kinds, but not critical.
func TestDetectProblems_RollingUpdateWithinBudgetIsWarning(t *testing.T) {
	defer ResetTestState()

	old := metav1.NewTime(time.Now().Add(-1 * time.Hour))
	one, zero := intstr.FromInt32(1), intstr.FromInt32(0)
	dsStrategy := appsv1.DaemonSetUpdateStrategy{
		Type:          appsv1.RollingUpdateDaemonSetStrategyType,
		RollingUpdate: &appsv1.RollingUpdateDaemonSet{MaxUnavailable: &one, MaxSurge: &zero},
	}
	client := fake.NewClientset(
		&appsv1.StatefulSet{
			ObjectMeta: metav1.ObjectMeta{Name: "db", Namespace: "shop", CreationTimestamp: old, Generation: 2},
			Spec:       appsv1.StatefulSetSpec{Replicas: ptrInt32(3)},
			Status: appsv1.StatefulSetStatus{ObservedGeneration: 2, Replicas: 3, ReadyReplicas: 2, AvailableReplicas: 2,
				CurrentRevision: "db-old", UpdateRevision: "db-new"},
		},
		&appsv1.StatefulSet{
			ObjectMeta: metav1.ObjectMeta{Name: "cache", Namespace: "shop", CreationTimestamp: old, Generation: 1},
			Spec:       appsv1.StatefulSetSpec{Replicas: ptrInt32(3)},
			Status: appsv1.StatefulSetStatus{ObservedGeneration: 1, Replicas: 3, ReadyReplicas: 2, AvailableReplicas: 2,
				CurrentRevision: "cache-1", UpdateRevision: "cache-1"},
		},
		&appsv1.DaemonSet{
			ObjectMeta: metav1.ObjectMeta{Name: "agent", Namespace: "shop", CreationTimestamp: old, Generation: 2},
			Spec:       appsv1.DaemonSetSpec{UpdateStrategy: dsStrategy},
			Status: appsv1.DaemonSetStatus{ObservedGeneration: 2, DesiredNumberScheduled: 4, CurrentNumberScheduled: 4,
				UpdatedNumberScheduled: 2, NumberReady: 3, NumberAvailable: 3, NumberUnavailable: 1},
		},
		// Mid-rollout with a node lacking any pod: stays critical, since status
		// can't separate the delete-then-create gap from a failed create.
		&appsv1.DaemonSet{
			ObjectMeta: metav1.ObjectMeta{Name: "proxy", Namespace: "shop", CreationTimestamp: old, Generation: 2},
			Spec:       appsv1.DaemonSetSpec{UpdateStrategy: dsStrategy},
			Status: appsv1.DaemonSetStatus{ObservedGeneration: 2, DesiredNumberScheduled: 4, CurrentNumberScheduled: 3,
				UpdatedNumberScheduled: 2, NumberReady: 3, NumberAvailable: 3, NumberUnavailable: 1},
		},
		&appsv1.DaemonSet{
			ObjectMeta: metav1.ObjectMeta{Name: "logs", Namespace: "shop", CreationTimestamp: old, Generation: 1},
			Spec:       appsv1.DaemonSetSpec{UpdateStrategy: dsStrategy},
			Status: appsv1.DaemonSetStatus{ObservedGeneration: 1, DesiredNumberScheduled: 4, CurrentNumberScheduled: 4,
				UpdatedNumberScheduled: 4, NumberReady: 3, NumberAvailable: 3, NumberUnavailable: 1},
		},
	)
	if err := InitTestResourceCache(client); err != nil {
		t.Fatalf("InitTestResourceCache: %v", err)
	}
	cache := GetResourceCache()

	deadline := time.Now().Add(2 * time.Second)
	var problems []Detection
	for time.Now().Before(deadline) {
		problems = DetectProblems(cache, "shop")
		if hasProblem(problems, "StatefulSet", "cache", "2/3 ready") && hasProblem(problems, "DaemonSet", "logs", "1 unavailable") &&
			hasProblem(problems, "StatefulSet", "db", "2/3 ready") && hasProblem(problems, "DaemonSet", "agent", "1 unavailable") &&
			hasProblem(problems, "DaemonSet", "proxy", "1 not scheduled") {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}

	assertProblem(t, problems, "StatefulSet", "db", "2/3 ready", "warning")
	assertProblem(t, problems, "DaemonSet", "agent", "1 unavailable", "warning")
	assertProblem(t, problems, "DaemonSet", "proxy", "1 not scheduled", "critical")
	assertProblem(t, problems, "StatefulSet", "cache", "2/3 ready", "critical")
	assertProblem(t, problems, "DaemonSet", "logs", "1 unavailable", "critical")
}

func TestDetectProblems_JobSchedulingBlockedAndPodFailurePolicyRuleName(t *testing.T) {
	defer ResetTestState()
	old := metav1.NewTime(time.Now().Add(-10 * time.Minute))
	recent := metav1.NewTime(time.Now().Add(-15 * time.Second))
	suspended := true
	client := fake.NewClientset(
		&batchv1.Job{
			ObjectMeta: metav1.ObjectMeta{Name: "blocked-job", Namespace: "ml", CreationTimestamp: old},
			Status: batchv1.JobStatus{
				Conditions: []batchv1.JobCondition{{
					Type:               batchv1.JobConditionType("SchedulingBlocked"),
					Status:             corev1.ConditionTrue,
					Reason:             "SchedulingDependencyNotFound",
					Message:            `Workload "train-wl" not found`,
					LastTransitionTime: old,
				}},
			},
		},
		&batchv1.Job{
			ObjectMeta: metav1.ObjectMeta{Name: "recent-missing-dep", Namespace: "ml", CreationTimestamp: old},
			Status: batchv1.JobStatus{
				Conditions: []batchv1.JobCondition{{
					Type:               batchv1.JobConditionType("SchedulingBlocked"),
					Status:             corev1.ConditionTrue,
					Reason:             "SchedulingDependencyNotFound",
					Message:            `Workload "train-wl" not found`,
					LastTransitionTime: recent,
				}},
			},
		},
		&batchv1.Job{
			ObjectMeta: metav1.ObjectMeta{Name: "invalid-sched-immediate", Namespace: "ml", CreationTimestamp: old},
			Status: batchv1.JobStatus{
				Conditions: []batchv1.JobCondition{{
					Type:               batchv1.JobConditionType("SchedulingBlocked"),
					Status:             corev1.ConditionTrue,
					Reason:             "InvalidSchedulingObjects",
					Message:            "PodGroup belongs to another controller",
					LastTransitionTime: recent,
				}},
			},
		},
		&batchv1.Job{
			ObjectMeta: metav1.ObjectMeta{Name: "suspended-blocked", Namespace: "ml", CreationTimestamp: old},
			Spec:       batchv1.JobSpec{Suspend: &suspended},
			Status: batchv1.JobStatus{
				Conditions: []batchv1.JobCondition{{
					Type:               batchv1.JobConditionType("SchedulingBlocked"),
					Status:             corev1.ConditionTrue,
					Reason:             "SchedulingDependencyNotFound",
					LastTransitionTime: old,
				}},
			},
		},
		&batchv1.Job{
			ObjectMeta: metav1.ObjectMeta{Name: "complete-blocked", Namespace: "ml", CreationTimestamp: old},
			Status: batchv1.JobStatus{
				Conditions: []batchv1.JobCondition{
					{Type: batchv1.JobComplete, Status: corev1.ConditionTrue},
					{Type: batchv1.JobConditionType("SchedulingBlocked"), Status: corev1.ConditionTrue, Reason: "InvalidSchedulingObjects", LastTransitionTime: old},
				},
			},
		},
		&batchv1.Job{
			ObjectMeta: metav1.ObjectMeta{Name: "policy-failed", Namespace: "ml", CreationTimestamp: old},
			Status: batchv1.JobStatus{
				Conditions: []batchv1.JobCondition{{
					Type:    batchv1.JobFailed,
					Status:  corev1.ConditionTrue,
					Reason:  batchv1.JobReasonPodFailurePolicy,
					Message: "Container worker for pod ml/train-0 failed with exit code 42 matching FailJob rule at index 0 (non-retriable)",
				}},
			},
		},
		&batchv1.Job{
			ObjectMeta: metav1.ObjectMeta{Name: "policy-failed-unnamed", Namespace: "ml", CreationTimestamp: old},
			Status: batchv1.JobStatus{
				Conditions: []batchv1.JobCondition{{
					Type:    batchv1.JobFailed,
					Status:  corev1.ConditionTrue,
					Reason:  batchv1.JobReasonPodFailurePolicy,
					Message: "Container worker for pod ml/train-1 failed with exit code 42 matching FailJob rule at index 0",
				}},
			},
		},
	)
	if err := InitTestResourceCache(client); err != nil {
		t.Fatalf("InitTestResourceCache: %v", err)
	}
	cache := GetResourceCache()

	deadline := time.Now().Add(2 * time.Second)
	var problems []Detection
	for time.Now().Before(deadline) {
		problems = DetectProblems(cache, "ml")
		if len(problems) >= 4 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}

	byName := map[string]Detection{}
	for _, p := range problems {
		if p.Kind == "Job" {
			byName[p.Name] = p
		}
	}
	blocked, ok := byName["blocked-job"]
	if !ok {
		t.Fatalf("expected SchedulingBlocked detection for blocked-job, got %+v", problems)
	}
	if blocked.Reason != "SchedulingBlocked" || blocked.Severity != "high" || blocked.Fingerprint != "job:scheduling-blocked" {
		t.Fatalf("blocked-job = %+v, want Reason=SchedulingBlocked Severity=high Fingerprint=job:scheduling-blocked", blocked)
	}
	if !strings.Contains(blocked.Action, "scheduling.k8s.io/workload-name") {
		t.Fatalf("blocked-job action = %q, want workload-name annotation guidance", blocked.Action)
	}
	if _, ok := byName["recent-missing-dep"]; ok {
		t.Fatalf("did not expect SchedulingDependencyNotFound inside grace window: %+v", byName["recent-missing-dep"])
	}
	if _, ok := byName["invalid-sched-immediate"]; !ok {
		t.Fatalf("expected InvalidSchedulingObjects to fire immediately, got %+v", problems)
	}
	if _, ok := byName["suspended-blocked"]; ok {
		t.Fatalf("did not expect SchedulingBlocked detection for suspended Job, got %+v", byName["suspended-blocked"])
	}
	if _, ok := byName["complete-blocked"]; ok {
		t.Fatalf("did not expect SchedulingBlocked detection for complete Job, got %+v", byName["complete-blocked"])
	}
	policyFailed, ok := byName["policy-failed"]
	if !ok || !strings.Contains(policyFailed.Cause, `"non-retriable"`) {
		t.Fatalf("policy-failed = %+v, want matched rule name non-retriable", policyFailed)
	}
	unnamed, ok := byName["policy-failed-unnamed"]
	if !ok || unnamed.Cause != "" {
		t.Fatalf("policy-failed-unnamed = %+v, want empty Cause", unnamed)
	}
}

func TestDetectProblems_PodResizeInfeasibleAndError(t *testing.T) {
	defer ResetTestState()
	now := time.Now()
	old := metav1.NewTime(now.Add(-10 * time.Minute))
	pastGrace := metav1.NewTime(now.Add(-3 * time.Minute))
	fresh := metav1.NewTime(now.Add(-20 * time.Second))
	readyCond := corev1.PodCondition{Type: corev1.PodReady, Status: corev1.ConditionTrue}
	client := fake.NewClientset(
		&corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Name: "infeasible-pod", Namespace: "shop", CreationTimestamp: old},
			Status: corev1.PodStatus{
				Phase: corev1.PodRunning,
				Conditions: []corev1.PodCondition{
					readyCond,
					{Type: corev1.PodResizePending, Status: corev1.ConditionTrue, Reason: corev1.PodReasonInfeasible, Message: "Node didn't have enough resource: memory", LastTransitionTime: pastGrace},
				},
			},
		},
		&corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Name: "error-pod", Namespace: "shop", CreationTimestamp: old},
			Status: corev1.PodStatus{
				Phase: corev1.PodRunning,
				Conditions: []corev1.PodCondition{
					readyCond,
					{Type: corev1.PodResizeInProgress, Status: corev1.ConditionTrue, Reason: corev1.PodReasonError, LastTransitionTime: pastGrace},
				},
			},
		},
		&corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Name: "both-pod", Namespace: "shop", CreationTimestamp: old},
			Status: corev1.PodStatus{
				Phase: corev1.PodRunning,
				Conditions: []corev1.PodCondition{
					readyCond,
					{Type: corev1.PodResizePending, Status: corev1.ConditionTrue, Reason: corev1.PodReasonInfeasible, Message: "insufficient cpu", LastTransitionTime: pastGrace},
					{Type: corev1.PodResizeInProgress, Status: corev1.ConditionTrue, Reason: corev1.PodReasonError, Message: "memory limit below usage", LastTransitionTime: pastGrace},
				},
			},
		},
		&corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Name: "fresh-infeasible", Namespace: "shop", CreationTimestamp: old},
			Status: corev1.PodStatus{
				Phase: corev1.PodRunning,
				Conditions: []corev1.PodCondition{
					readyCond,
					{Type: corev1.PodResizePending, Status: corev1.ConditionTrue, Reason: corev1.PodReasonInfeasible, Message: "just started", LastTransitionTime: fresh},
				},
			},
		},
		&corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Name: "deferred-pod", Namespace: "shop", CreationTimestamp: old},
			Status: corev1.PodStatus{
				Phase: corev1.PodRunning,
				Conditions: []corev1.PodCondition{
					readyCond,
					{Type: corev1.PodResizePending, Status: corev1.ConditionTrue, Reason: corev1.PodReasonDeferred, Message: "Waiting for node headroom", LastTransitionTime: pastGrace},
				},
			},
		},
		&corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Name: "succeeded-infeasible", Namespace: "shop", CreationTimestamp: old},
			Status: corev1.PodStatus{
				Phase: corev1.PodSucceeded,
				Conditions: []corev1.PodCondition{
					{Type: corev1.PodResizePending, Status: corev1.ConditionTrue, Reason: corev1.PodReasonInfeasible, Message: "stale", LastTransitionTime: pastGrace},
				},
			},
		},
		&corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Name: "deleting-infeasible", Namespace: "shop", CreationTimestamp: old, DeletionTimestamp: &fresh},
			Status: corev1.PodStatus{
				Phase: corev1.PodRunning,
				Conditions: []corev1.PodCondition{
					readyCond,
					{Type: corev1.PodResizePending, Status: corev1.ConditionTrue, Reason: corev1.PodReasonInfeasible, Message: "stale on deleting pod", LastTransitionTime: pastGrace},
				},
			},
		},
		&corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Name: "reverted-infeasible", Namespace: "shop", CreationTimestamp: old, Generation: 3},
			Status: corev1.PodStatus{
				Phase: corev1.PodRunning,
				Conditions: []corev1.PodCondition{
					readyCond,
					{Type: corev1.PodResizePending, Status: corev1.ConditionTrue, ObservedGeneration: 2, Reason: corev1.PodReasonInfeasible, Message: "stale from gen 2", LastTransitionTime: pastGrace},
				},
			},
		},
	)
	if err := InitTestResourceCache(client); err != nil {
		t.Fatalf("InitTestResourceCache: %v", err)
	}
	cache := GetResourceCache()

	deadline := time.Now().Add(2 * time.Second)
	var problems []Detection
	for time.Now().Before(deadline) {
		problems = DetectProblems(cache, "shop")
		if len(problems) >= 4 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}

	inf, ok := lookupProblem(problems, "Pod", "infeasible-pod", PodResizeInfeasibleReason)
	if !ok || inf.Severity != "high" || inf.Fingerprint != "pod:resize-infeasible" || inf.MessageSource != "" {
		t.Fatalf("infeasible-pod = %+v (ok=%v), want Reason=%s Severity=high Fingerprint=pod:resize-infeasible MessageSource=''", inf, ok, PodResizeInfeasibleReason)
	}
	errPod, ok := lookupProblem(problems, "Pod", "error-pod", PodResizeErrorReason)
	if !ok || errPod.Severity != "high" || errPod.Fingerprint != "pod:resize-error" || errPod.MessageSource != "radar" {
		t.Fatalf("error-pod = %+v (ok=%v), want Reason=%s Severity=high Fingerprint=pod:resize-error MessageSource=radar", errPod, ok, PodResizeErrorReason)
	}
	bothInf, okInf := lookupProblem(problems, "Pod", "both-pod", PodResizeInfeasibleReason)
	bothErr, okErr := lookupProblem(problems, "Pod", "both-pod", PodResizeErrorReason)
	if !okInf || !okErr || bothInf.Fingerprint == bothErr.Fingerprint {
		t.Fatalf("both-pod should emit both Infeasible and Error with distinct fingerprints; got inf=%+v(%v) err=%+v(%v)", bothInf, okInf, bothErr, okErr)
	}
	for _, skip := range []string{"fresh-infeasible", "deferred-pod", "succeeded-infeasible", "deleting-infeasible", "reverted-infeasible"} {
		if hasProblem(problems, "Pod", skip, PodResizeInfeasibleReason) || hasProblem(problems, "Pod", skip, PodResizeErrorReason) {
			t.Errorf("%s should not raise a resize failure issue, got %+v", skip, problems)
		}
	}
}

// The claim's page runs the same cases in pvc-changes.test.ts.
func TestPVCResizeProblemReportsOnlyTheCurrentError(t *testing.T) {
	raw, err := os.ReadFile("testdata/pvc_changes.json")
	if err != nil {
		t.Fatal(err)
	}
	var shared struct {
		Cases []struct {
			Name    string                       `json:"name"`
			Claim   corev1.PersistentVolumeClaim `json:"claim"`
			Failing string                       `json:"failing"`
		} `json:"cases"`
	}
	if err := json.Unmarshal(raw, &shared); err != nil {
		t.Fatal(err)
	}
	if len(shared.Cases) == 0 {
		t.Fatal("no cases")
	}
	for _, tc := range shared.Cases {
		t.Run(tc.Name, func(t *testing.T) {
			got := pvcResizeProblem(&tc.Claim)
			if got.reason != tc.Failing {
				t.Fatalf("reason = %q, want %q", got.reason, tc.Failing)
			}
			if tc.Failing != "" && (got.severity != "critical" || got.message != tc.Failing+" message") {
				t.Errorf("got %+v, want the condition's message at critical", got)
			}
		})
	}
}

func TestEnvServiceRefSplitAttribution(t *testing.T) {
	if err := InitTestResourceCache(fake.NewClientset()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(ResetTestState)
	for _, tc := range []struct {
		name  string
		extra []corev1.EnvVar
		want  string
	}{
		{"normalized", nil, "B_PORT"},
		{"duplicate host", []corev1.EnvVar{{Name: "B_HOST", ValueFrom: &corev1.EnvVarSource{}}}, ""},
		{"duplicate port", []corev1.EnvVar{{Name: "B_PORT", ValueFrom: &corev1.EnvVarSource{}}}, ""},
		{"alias", []corev1.EnvVar{{Name: "B_port", Value: "8040"}}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := []corev1.EnvVar{{Name: "B_HOST", Value: "bank.prod.svc."}, {Name: "B_PORT", Value: "080"}}
			dep := duplicateEnvTestDeployment([]corev1.Container{{Name: "client", Env: append(env, tc.extra...)}}, nil)
			checks := FindEnvServiceRefChecksForObject(GetResourceCache(), dep)
			if len(checks) != 1 || checks[0].PortEnv != tc.want || strings.Contains(checks[0].Message, "B_HOST=") || (tc.want == "" && !strings.Contains(checks[0].Message, "Ambiguous host/port pair for B_HOST")) {
				t.Fatalf("unexpected attribution: %+v", checks)
			}
		})
	}
}
