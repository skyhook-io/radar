package server

import (
	"testing"
	"time"

	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/pkg/hpadiag"
	"github.com/skyhook-io/radar/pkg/k8score"
	appsv1 "k8s.io/api/apps/v1"
	autoscalingv2 "k8s.io/api/autoscaling/v2"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/fake"
)

func TestHPADiagnosisReadsTheTargetTemplateWithoutPods(t *testing.T) {
	dep := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Namespace: "shop", Name: "api"},
		Spec: appsv1.DeploymentSpec{Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{Containers: []corev1.Container{{
			Name: "api",
			Resources: corev1.ResourceRequirements{
				Requests: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("100m")},
				Limits:   corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("1")},
			},
		}}}}},
	}
	zero := int32(0)
	historical := &appsv1.ReplicaSet{
		ObjectMeta: metav1.ObjectMeta{Namespace: "shop", Name: "api-old", OwnerReferences: []metav1.OwnerReference{{APIVersion: "apps/v1", Kind: "Deployment", Name: "api"}}},
		Spec:       appsv1.ReplicaSetSpec{Replicas: &zero, Template: dep.Spec.Template},
	}
	useTestResourceCache(t, fake.NewClientset(dep, historical))
	target := resource.MustParse("1200m")
	hpa := &autoscalingv2.HorizontalPodAutoscaler{
		ObjectMeta: metav1.ObjectMeta{Namespace: "shop", Name: "api"},
		Spec: autoscalingv2.HorizontalPodAutoscalerSpec{
			ScaleTargetRef: autoscalingv2.CrossVersionObjectReference{APIVersion: "apps/v1", Kind: "Deployment", Name: "api"},
			MaxReplicas:    4,
			Metrics: []autoscalingv2.MetricSpec{{Type: autoscalingv2.ResourceMetricSourceType, Resource: &autoscalingv2.ResourceMetricSource{
				Name: corev1.ResourceCPU, Target: autoscalingv2.MetricTarget{Type: autoscalingv2.AverageValueMetricType, AverageValue: &target},
			}}},
		},
	}
	d := hpaDiagnosisFor(t.Context(), k8s.GetResourceCache(), hpa)
	if s := d.Metrics[0].Sizing; s == nil || s.Source != hpadiag.SpecFromTemplate || s.Request != "100m" || s.Limit != "1" || !s.TargetAtOrAboveLimit {
		t.Fatalf("sizing = %+v", s)
	}
	found := false
	for _, r := range d.Reasons {
		found = found || r.ID == hpadiag.ReasonTargetAtOrAboveLimit
	}
	if !found {
		t.Errorf("missing %s: %+v", hpadiag.ReasonTargetAtOrAboveLimit, d.Reasons)
	}

	hpa.Spec.ScaleTargetRef.APIVersion = ""
	if s := hpaDiagnosisFor(t.Context(), k8s.GetResourceCache(), hpa).Metrics[0].Sizing; s == nil {
		t.Error("a target without an apiVersion is still the apps Deployment")
	}
	hpa.Spec.ScaleTargetRef = autoscalingv2.CrossVersionObjectReference{APIVersion: "apps/v1", Kind: "ReplicaSet", Name: "api-old"}
	if s := hpaDiagnosisFor(t.Context(), k8s.GetResourceCache(), hpa).Metrics[0].Sizing; s != nil {
		t.Errorf("the cache keeps no resources for a historical ReplicaSet: %+v", s)
	}
	hpa.Spec.ScaleTargetRef = autoscalingv2.CrossVersionObjectReference{APIVersion: "apps/v1", Kind: "Deployment", Name: "gone"}
	if s := hpaDiagnosisFor(t.Context(), k8s.GetResourceCache(), hpa).Metrics[0].Sizing; s != nil {
		t.Errorf("a target that isn't cached has no sizing: %+v", s)
	}
}

func TestHPADiagnosisReadsTheNewestLivePod(t *testing.T) {
	controlledBy := func(kind, name string, uid types.UID) []metav1.OwnerReference {
		yes := true
		return []metav1.OwnerReference{{APIVersion: "apps/v1", Kind: kind, Name: name, UID: uid, Controller: &yes}}
	}
	container := func(name, request string) corev1.Container {
		return corev1.Container{Name: name, Resources: corev1.ResourceRequirements{Requests: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse(request)}}}
	}
	template := corev1.PodSpec{Containers: []corev1.Container{container("api", "100m")}}
	created := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	pod := func(name string, age int, phase corev1.PodPhase, containers ...corev1.Container) *corev1.Pod {
		return &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Namespace: "shop", Name: name, CreationTimestamp: metav1.NewTime(created.Add(-time.Duration(age) * time.Minute)), OwnerReferences: controlledBy("ReplicaSet", "api-1", "rs")},
			Spec:       corev1.PodSpec{Containers: containers},
			Status:     corev1.PodStatus{Phase: phase},
		}
	}
	terminating := pod("terminating", 0, corev1.PodRunning, container("api", "9"))
	deleted := metav1.NewTime(created)
	terminating.DeletionTimestamp, terminating.Finalizers = &deleted, []string{"test/hold"}
	useTestResourceCache(t, fake.NewClientset(
		&appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Namespace: "shop", Name: "api", UID: "dep"}, Spec: appsv1.DeploymentSpec{Template: corev1.PodTemplateSpec{Spec: template}}},
		&appsv1.ReplicaSet{ObjectMeta: metav1.ObjectMeta{Namespace: "shop", Name: "api-1", UID: "rs", OwnerReferences: controlledBy("Deployment", "api", "dep")}, Spec: appsv1.ReplicaSetSpec{Template: corev1.PodTemplateSpec{Spec: template}}},
		terminating,
		pod("evicted", 1, corev1.PodFailed, container("api", "9")),
		pod("newest", 2, corev1.PodRunning, container("api", "100m"), container("istio-proxy", "100m")),
		pod("a-older", 3, corev1.PodRunning, container("api", "50m")),
	))
	utilization := int32(80)
	hpa := &autoscalingv2.HorizontalPodAutoscaler{
		ObjectMeta: metav1.ObjectMeta{Namespace: "shop", Name: "api"},
		Spec: autoscalingv2.HorizontalPodAutoscalerSpec{
			ScaleTargetRef: autoscalingv2.CrossVersionObjectReference{APIVersion: "apps/v1", Kind: "Deployment", Name: "api"},
			MaxReplicas:    4,
			Metrics: []autoscalingv2.MetricSpec{{Type: autoscalingv2.ResourceMetricSourceType, Resource: &autoscalingv2.ResourceMetricSource{
				Name: corev1.ResourceCPU, Target: autoscalingv2.MetricTarget{Type: autoscalingv2.UtilizationMetricType, AverageUtilization: &utilization},
			}}},
		},
	}
	s := hpaDiagnosisFor(t.Context(), k8s.GetResourceCache(), hpa).Metrics[0].Sizing
	if s == nil || s.Source != hpadiag.SpecFromPod || s.Request != "200m" || s.TargetAmount != "160m" {
		t.Fatalf("an injected sidecar's request counts: %+v", s)
	}
}

func TestHPADiagnosisWaitsForAPodResize(t *testing.T) {
	yes, one := true, resource.MustParse("1")
	limits := corev1.ResourceRequirements{Limits: corev1.ResourceList{corev1.ResourceCPU: one}}
	spec := corev1.PodSpec{Containers: []corev1.Container{{Name: "db", Resources: limits}}}
	hpa := &autoscalingv2.HorizontalPodAutoscaler{
		ObjectMeta: metav1.ObjectMeta{Namespace: "shop", Name: "db"},
		Spec: autoscalingv2.HorizontalPodAutoscalerSpec{
			ScaleTargetRef: autoscalingv2.CrossVersionObjectReference{APIVersion: "apps/v1", Kind: "StatefulSet", Name: "db"},
			MaxReplicas:    4,
			Metrics: []autoscalingv2.MetricSpec{{Type: autoscalingv2.ResourceMetricSourceType, Resource: &autoscalingv2.ResourceMetricSource{
				Name: corev1.ResourceCPU, Target: autoscalingv2.MetricTarget{Type: autoscalingv2.AverageValueMetricType, AverageValue: &one},
			}}},
		},
	}
	for condition, want := range map[corev1.PodConditionType]bool{corev1.PodResizePending: false, corev1.PodResizeInProgress: false, corev1.PodReady: true} {
		useTestResourceCache(t, fake.NewClientset(
			&appsv1.StatefulSet{ObjectMeta: metav1.ObjectMeta{Namespace: "shop", Name: "db", UID: "sts"}, Spec: appsv1.StatefulSetSpec{Template: corev1.PodTemplateSpec{Spec: spec}}},
			&corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{Namespace: "shop", Name: "db-0", OwnerReferences: []metav1.OwnerReference{{APIVersion: "apps/v1", Kind: "StatefulSet", Name: "db", UID: "sts", Controller: &yes}}},
				Spec:       spec,
				Status:     corev1.PodStatus{Phase: corev1.PodRunning, Conditions: []corev1.PodCondition{{Type: condition, Status: corev1.ConditionTrue}}},
			},
		))
		if s := hpaDiagnosisFor(t.Context(), k8s.GetResourceCache(), hpa).Metrics[0].Sizing; (s != nil) != want {
			t.Errorf("%s: sizing = %+v", condition, s)
		}
	}
}

func TestHPADiagnosisNeedsAReadablePodInventory(t *testing.T) {
	one := resource.MustParse("1")
	limits := corev1.ResourceRequirements{Limits: corev1.ResourceList{corev1.ResourceCPU: one}}
	template := corev1.PodTemplateSpec{Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "api", Resources: limits}}}}
	hpa := &autoscalingv2.HorizontalPodAutoscaler{
		ObjectMeta: metav1.ObjectMeta{Namespace: "shop", Name: "api"},
		Spec: autoscalingv2.HorizontalPodAutoscalerSpec{
			ScaleTargetRef: autoscalingv2.CrossVersionObjectReference{APIVersion: "apps/v1", Kind: "Deployment", Name: "api"},
			MaxReplicas:    4,
			Metrics: []autoscalingv2.MetricSpec{{Type: autoscalingv2.ResourceMetricSourceType, Resource: &autoscalingv2.ResourceMetricSource{
				Name: corev1.ResourceCPU, Target: autoscalingv2.MetricTarget{Type: autoscalingv2.AverageValueMetricType, AverageValue: &one},
			}}},
		},
	}
	for unreadable, want := range map[string]bool{"": true, "pods": false, "replicasets": false} {
		scopes := map[string]k8score.ResourceScope{}
		for _, kind := range []string{"pods", "replicasets", "deployments", "namespaces"} {
			scopes[kind] = k8score.ResourceScope{Enabled: kind != unreadable}
		}
		client := fake.NewClientset(&appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Namespace: "shop", Name: "api", UID: "dep"}, Spec: appsv1.DeploymentSpec{Template: template}})
		installDashboardCache(t, func() error {
			return k8s.InitTestResourceCacheFromConfig(k8score.CacheConfig{Client: client, ResourceScopes: scopes})
		})
		if s := hpaDiagnosisFor(t.Context(), k8s.GetResourceCache(), hpa).Metrics[0].Sizing; (s != nil) != want {
			t.Errorf("unreadable %q: sizing = %+v", unreadable, s)
		}
	}
}
