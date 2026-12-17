package server

import (
	"testing"

	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/pkg/hpadiag"
	appsv1 "k8s.io/api/apps/v1"
	autoscalingv2 "k8s.io/api/autoscaling/v2"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
)

func TestHPADiagnosisReadsTheTargetPodTemplate(t *testing.T) {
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
	k8s.ResetResourceCache()
	t.Cleanup(k8s.ResetResourceCache)
	if err := k8s.InitTestResourceCache(fake.NewClientset(dep)); err != nil {
		t.Fatal(err)
	}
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
	d := hpaDiagnosisFor(k8s.GetResourceCache(), hpa)
	if s := d.Metrics[0].Sizing; s == nil || s.Request != "100m" || s.Limit != "1" || !s.AboveLimit {
		t.Fatalf("sizing = %+v", s)
	}
	found := false
	for _, r := range d.Reasons {
		found = found || r.ID == hpadiag.ReasonTargetAboveLimit
	}
	if !found {
		t.Errorf("missing %s: %+v", hpadiag.ReasonTargetAboveLimit, d.Reasons)
	}

	hpa.Spec.ScaleTargetRef.Name = "gone"
	if s := hpaDiagnosisFor(k8s.GetResourceCache(), hpa).Metrics[0].Sizing; s != nil {
		t.Errorf("a target that isn't cached has no sizing: %+v", s)
	}
}
