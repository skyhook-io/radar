package hpadiag

import (
	"encoding/json"
	"fmt"
	"reflect"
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

func TestApplyPodTemplateUtilizationTargets(t *testing.T) {
	for _, tt := range []struct {
		name           corev1.ResourceName
		percent        int32
		request, limit string
		target         string
		multiple       float64
		aboveLimit     bool
	}{
		// 819.2Mi: the comparison uses the exact value, not the rounded text.
		{corev1.ResourceMemory, 80, "1Gi", "819Mi", "819Mi", 0.8, true},
		{corev1.ResourceMemory, 80, "512Ki", "400Ki", "410Ki", 0.8, true},
		{corev1.ResourceMemory, 1000000, "16Gi", "16Gi", "160000.00Gi", 10000, true},
		{corev1.ResourceCPU, 50, "15m", "7m", "7.5m", 0.5, true},
		{corev1.ResourceCPU, 600, "200m", "2", "1200m", 6, false},
	} {
		t.Run(fmt.Sprintf("%d%% of %s", tt.percent, tt.request), func(t *testing.T) {
			hpa := cpuHPA(autoscalingv2.MetricTarget{Type: autoscalingv2.UtilizationMetricType, AverageUtilization: &tt.percent})
			hpa.Spec.Metrics[0].Resource.Name = tt.name
			pod := &corev1.PodSpec{Containers: []corev1.Container{{Name: "app", Resources: corev1.ResourceRequirements{
				Requests: corev1.ResourceList{tt.name: resource.MustParse(tt.request)},
				Limits:   corev1.ResourceList{tt.name: resource.MustParse(tt.limit)},
			}}}}
			got := sized(hpa, pod).Metrics[0].Sizing
			if got == nil || got.TargetPerPod != tt.target || got.RequestMultiple != tt.multiple || got.AboveLimit != tt.aboveLimit {
				t.Fatalf("sizing = %+v", got)
			}
		})
	}
}

func TestApplyPodTemplateLeavesTheHPAUntouched(t *testing.T) {
	hpa := cpuHPA(averageValue("1e309"))
	before := hpa.DeepCopy()
	d := sized(hpa, &corev1.PodSpec{Containers: []corev1.Container{container("app", "100m", "1e30")}})
	if !reflect.DeepEqual(before, hpa) {
		t.Error("the comparison changed the HPA, which the informer cache shares")
	}
	if _, err := json.Marshal(d); err != nil || !d.Metrics[0].Sizing.AboveLimit {
		t.Fatalf("marshal: %v, sizing = %+v", err, d.Metrics[0].Sizing)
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
	memoryRequest := &corev1.ResourceRequirements{Requests: corev1.ResourceList{corev1.ResourceMemory: resource.MustParse("1Gi")}}
	for _, tt := range []struct {
		name           string
		pod            *corev1.PodSpec
		request, limit string
	}{
		{"request falls back to the pod limit", &corev1.PodSpec{Containers: []corev1.Container{container("app", "", "")}, Resources: podLimit("1")}, "1", "1"},
		{"request falls back to what containers request", &corev1.PodSpec{Containers: []corev1.Container{container("app", "200m", ""), container("log", "", "")}, Resources: podLimit("1")}, "200m", "1"},
		{"the largest init container counts", &corev1.PodSpec{InitContainers: []corev1.Container{container("init", "500m", "")}, Containers: []corev1.Container{container("app", "200m", "")}, Resources: podLimit("1")}, "500m", "1"},
		{"a pod limit on another resource still counts init containers", &corev1.PodSpec{InitContainers: []corev1.Container{container("init", "500m", "1")}, Containers: []corev1.Container{container("app", "200m", "1")}, Resources: &corev1.ResourceRequirements{Limits: corev1.ResourceList{corev1.ResourceMemory: resource.MustParse("1Gi")}}}, "500m", "1"},
		{"a partial sum is not the pod's request", &corev1.PodSpec{Containers: []corev1.Container{container("app", "200m", "1"), {Name: "log"}}, Resources: memoryRequest}, "", ""},
		{"a complete sum is, beside a pod request for another resource", &corev1.PodSpec{Containers: []corev1.Container{container("app", "200m", "1")}, Resources: memoryRequest}, "200m", "1"},
		{"lower container limits still cap", &corev1.PodSpec{Containers: []corev1.Container{container("app", "100m", "500m")}, Resources: podLimit("2")}, "100m", "500m"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got := sized(cpuHPA(averageValue("100m")), tt.pod).Metrics[0].Sizing
			if got == nil || got.Request != tt.request || got.Limit != tt.limit || got.LimitPartial != (tt.limit == "") {
				t.Fatalf("sizing = %+v", got)
			}
		})
	}
}
