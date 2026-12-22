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
	if got := d.Metrics[0].Sizing; got == nil || got.Request != "" || got.Limit != "" || !got.LimitPartial || d.hasReason(ReasonTargetAboveLimit) {
		t.Fatalf("a container without request or limit makes both sums unknown, the limit partial: %+v", got)
	}
	if d := sized(cpuHPA(averageValue("1")), nil); d.Metrics[0].Sizing != nil {
		t.Fatalf("no pod template: %+v", d.Metrics[0].Sizing)
	}
}

func TestApplyPodTemplatePodLevelResources(t *testing.T) {
	pod := &corev1.PodSpec{
		Containers: []corev1.Container{container("app", "", ""), container("log", "", "")},
		Resources: &corev1.ResourceRequirements{
			Requests: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("200m")},
			Limits:   corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("1")},
		},
	}
	got := sized(cpuHPA(averageValue("1")), pod).Metrics[0].Sizing
	if got == nil || got.Request != "200m" || got.Limit != "1" || got.LimitPartial || !got.AboveLimit || got.RequestMultiple != 5 {
		t.Fatalf("pod-level resources bound the pod: %+v", got)
	}
}

func TestApplyPodTemplateContainerResource(t *testing.T) {
	q := resource.MustParse("300m")
	hpa := &autoscalingv2.HorizontalPodAutoscaler{Spec: autoscalingv2.HorizontalPodAutoscalerSpec{
		MaxReplicas: 3,
		Metrics: []autoscalingv2.MetricSpec{{Type: autoscalingv2.ContainerResourceMetricSourceType, ContainerResource: &autoscalingv2.ContainerResourceMetricSource{
			Name: corev1.ResourceCPU, Container: "app", Target: autoscalingv2.MetricTarget{Type: autoscalingv2.AverageValueMetricType, AverageValue: &q},
		}}},
	}}
	pod := &corev1.PodSpec{
		Containers: []corev1.Container{container("app", "150m", "250m"), container("log", "", "")},
		Resources:  &corev1.ResourceRequirements{Limits: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("4")}},
	}
	got := sized(hpa, pod).Metrics[0].Sizing
	if got == nil || got.Container != "app" || got.Request != "150m" || got.Limit != "250m" || !got.AboveLimit || got.RequestMultiple != 2 {
		t.Fatalf("one container, pod-level values ignored: %+v", got)
	}
}

func TestApplyPodTemplateKeepsMultiplesNearOne(t *testing.T) {
	got := sized(cpuHPA(averageValue("103m")), &corev1.PodSpec{Containers: []corev1.Container{container("app", "100m", "")}}).Metrics[0].Sizing
	if got == nil || got.RequestMultiple != 1.03 {
		t.Fatalf("sizing = %+v", got)
	}
}

func TestApplyPodTemplateMemoryUtilizationIsReadable(t *testing.T) {
	u := int32(80)
	hpa := &autoscalingv2.HorizontalPodAutoscaler{Spec: autoscalingv2.HorizontalPodAutoscalerSpec{
		MaxReplicas: 4,
		Metrics: []autoscalingv2.MetricSpec{{Type: autoscalingv2.ResourceMetricSourceType, Resource: &autoscalingv2.ResourceMetricSource{
			Name: corev1.ResourceMemory, Target: autoscalingv2.MetricTarget{Type: autoscalingv2.UtilizationMetricType, AverageUtilization: &u},
		}}},
	}}
	pod := &corev1.PodSpec{Containers: []corev1.Container{{Name: "app", Resources: corev1.ResourceRequirements{
		Requests: corev1.ResourceList{corev1.ResourceMemory: resource.MustParse("1Gi")},
		Limits:   corev1.ResourceList{corev1.ResourceMemory: resource.MustParse("819Mi")},
	}}}}
	got := sized(hpa, pod).Metrics[0].Sizing
	// 80% of 1Gi is 819.2Mi: the comparison uses the exact value, not the rounded text.
	if got == nil || got.TargetPerPod != "819Mi" || got.RequestMultiple != 0.8 || !got.AboveLimit {
		t.Fatalf("sizing = %+v", got)
	}
}

func TestApplyPodTemplateZeroLimitIsNoLimit(t *testing.T) {
	got := sized(cpuHPA(averageValue("100m")), &corev1.PodSpec{Containers: []corev1.Container{container("app", "0", "0")}}).Metrics[0].Sizing
	if got == nil || got.Limit != "" || got.AboveLimit || got.RequestMultiple != 0 {
		t.Fatalf("sizing = %+v", got)
	}
}

func TestApplyPodTemplatePodLevelDefaults(t *testing.T) {
	podLimit := func(v string) *corev1.ResourceRequirements {
		return &corev1.ResourceRequirements{Limits: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse(v)}}
	}
	for _, tt := range []struct {
		name           string
		pod            *corev1.PodSpec
		request, limit string
	}{
		{"request falls back to the pod limit", &corev1.PodSpec{Containers: []corev1.Container{container("app", "", "")}, Resources: podLimit("1")}, "1", "1"},
		{"request falls back to what containers request", &corev1.PodSpec{Containers: []corev1.Container{container("app", "200m", ""), container("log", "", "")}, Resources: podLimit("1")}, "200m", "1"},
		{"lower container limits still cap", &corev1.PodSpec{Containers: []corev1.Container{container("app", "100m", "500m")}, Resources: podLimit("2")}, "100m", "500m"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got := sized(cpuHPA(averageValue("100m")), tt.pod).Metrics[0].Sizing
			if got == nil || got.Request != tt.request || got.Limit != tt.limit || got.LimitPartial {
				t.Fatalf("sizing = %+v", got)
			}
		})
	}
}
