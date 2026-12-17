package hpadiag

import (
	"testing"

	autoscalingv2 "k8s.io/api/autoscaling/v2"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
)

func cpuHPA(target autoscalingv2.MetricTarget) *autoscalingv2.HorizontalPodAutoscaler {
	return &autoscalingv2.HorizontalPodAutoscaler{Spec: autoscalingv2.HorizontalPodAutoscalerSpec{
		MaxReplicas: 4,
		Metrics:     []autoscalingv2.MetricSpec{{Type: autoscalingv2.ResourceMetricSourceType, Resource: &autoscalingv2.ResourceMetricSource{Name: corev1.ResourceCPU, Target: target}}},
	}}
}

func container(name, request, limit string) corev1.Container {
	c := corev1.Container{Name: name, Resources: corev1.ResourceRequirements{Requests: corev1.ResourceList{}, Limits: corev1.ResourceList{}}}
	if request != "" {
		c.Resources.Requests[corev1.ResourceCPU] = resource.MustParse(request)
	}
	if limit != "" {
		c.Resources.Limits[corev1.ResourceCPU] = resource.MustParse(limit)
	}
	return c
}

func averageValue(v string) autoscalingv2.MetricTarget {
	q := resource.MustParse(v)
	return autoscalingv2.MetricTarget{Type: autoscalingv2.AverageValueMetricType, AverageValue: &q}
}

func sized(hpa *autoscalingv2.HorizontalPodAutoscaler, pod *corev1.PodSpec) *Diagnosis {
	d := Analyze(hpa)
	ApplyPodTemplate(d, hpa, pod)
	return d
}

func TestApplyPodTemplateAverageValueFarAboveRequest(t *testing.T) {
	d := sized(cpuHPA(averageValue("1200m")), &corev1.PodSpec{Containers: []corev1.Container{container("app", "100m", "2")}})
	got := d.Metrics[0].Sizing
	if got == nil || got.Request != "100m" || got.Limit != "2" || got.TargetPerPod != "1200m" || got.RequestMultiple != 12 || got.AboveLimit {
		t.Fatalf("sizing = %+v", got)
	}
	if d.hasReason(ReasonTargetAboveLimit) {
		t.Errorf("a target under the limit is reachable: %+v", d.Reasons)
	}
}

func TestApplyPodTemplateTargetAtOrAboveLimit(t *testing.T) {
	pod := &corev1.PodSpec{
		Containers: []corev1.Container{container("app", "100m", "500m")},
		InitContainers: []corev1.Container{container("init", "1", "1"), func() corev1.Container {
			c := container("proxy", "50m", "500m")
			always := corev1.ContainerRestartPolicyAlways
			c.RestartPolicy = &always
			return c
		}()},
	}
	d := sized(cpuHPA(averageValue("1")), pod)
	got := d.Metrics[0].Sizing
	// Sidecars count; a plain init container doesn't.
	if got == nil || got.Request != "150m" || got.Limit != "1" || !got.AboveLimit {
		t.Fatalf("sizing = %+v", got)
	}
	if !d.hasReason(ReasonTargetAboveLimit) {
		t.Errorf("missing %s: %+v", ReasonTargetAboveLimit, d.Reasons)
	}
}

func TestApplyPodTemplateUtilization(t *testing.T) {
	u := int32(150)
	d := sized(cpuHPA(autoscalingv2.MetricTarget{Type: autoscalingv2.UtilizationMetricType, AverageUtilization: &u}), &corev1.PodSpec{Containers: []corev1.Container{container("app", "200m", "")}})
	got := d.Metrics[0].Sizing
	// No limit: nothing caps usage.
	if got == nil || got.TargetPerPod != "300m" || got.RequestMultiple != 1.5 || got.Limit != "" || got.AboveLimit {
		t.Fatalf("sizing = %+v", got)
	}
}

func TestApplyPodTemplateUnknownSums(t *testing.T) {
	d := sized(cpuHPA(averageValue("1")), &corev1.PodSpec{Containers: []corev1.Container{container("app", "100m", "500m"), container("log", "", "")}})
	if d.Metrics[0].Sizing != nil || d.hasReason(ReasonTargetAboveLimit) {
		t.Fatalf("a container without request or limit makes both sums unknown: %+v", d.Metrics[0].Sizing)
	}
	if d := sized(cpuHPA(averageValue("1")), nil); d.Metrics[0].Sizing != nil {
		t.Fatalf("no pod template: %+v", d.Metrics[0].Sizing)
	}
}
