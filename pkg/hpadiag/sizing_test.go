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
	return AnalyzeWithPodSpec(hpa, pod, SpecFromPod)
}

func TestAnalyzeWithPodSpecAverageValueFarAboveRequest(t *testing.T) {
	d := sized(cpuHPA(averageValue("1200m")), &corev1.PodSpec{Containers: []corev1.Container{container("app", "100m", "2")}})
	got := d.Metrics[0].Sizing
	if got == nil || got.Request != "100m" || got.Limit != "2" || got.TargetAmount != "1200m" || got.RequestMultiple != 12 || got.TargetAtOrAboveLimit {
		t.Fatalf("sizing = %+v", got)
	}
	if d.hasReason(ReasonTargetAtOrAboveLimit) {
		t.Errorf("a target under the limit is reachable: %+v", d.Reasons)
	}
}

func TestAnalyzeWithPodSpecTargetAtOrAboveLimit(t *testing.T) {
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
	if got == nil || got.Request != "150m" || got.Limit != "1" || !got.TargetAtOrAboveLimit {
		t.Fatalf("sizing = %+v", got)
	}
	if !d.hasReason(ReasonTargetAtOrAboveLimit) {
		t.Errorf("missing %s: %+v", ReasonTargetAtOrAboveLimit, d.Reasons)
	}
}

func TestAnalyzeWithPodSpecUtilization(t *testing.T) {
	u := int32(150)
	d := sized(cpuHPA(autoscalingv2.MetricTarget{Type: autoscalingv2.UtilizationMetricType, AverageUtilization: &u}), &corev1.PodSpec{Containers: []corev1.Container{container("app", "200m", "")}})
	got := d.Metrics[0].Sizing
	// No limit: nothing caps usage.
	if got == nil || got.TargetAmount != "300m" || got.RequestMultiple != 1.5 || got.Limit != "" || got.TargetAtOrAboveLimit {
		t.Fatalf("sizing = %+v", got)
	}
}

func TestAnalyzeWithPodSpecUnknownSums(t *testing.T) {
	d := sized(cpuHPA(averageValue("1")), &corev1.PodSpec{Containers: []corev1.Container{container("app", "100m", "500m"), container("log", "", "")}})
	if got := d.Metrics[0].Sizing; got == nil || got.Request != "" || !got.RequestPartial || got.Limit != "" || !got.LimitPartial || d.hasReason(ReasonTargetAtOrAboveLimit) {
		t.Fatalf("a container without request or limit makes both sums unknown: %+v", got)
	}
	if got := sized(cpuHPA(averageValue("1")), &corev1.PodSpec{Containers: []corev1.Container{container("app", "", "")}}).Metrics[0].Sizing; got == nil || got.Request+got.Limit != "" || got.RequestPartial || got.LimitPartial {
		t.Fatalf("a pod that sets neither says so: %+v", got)
	}
	if d := sized(cpuHPA(averageValue("1")), nil); d.Metrics[0].Sizing != nil {
		t.Fatalf("no pod spec: %+v", d.Metrics[0].Sizing)
	}
}

func TestAnalyzeWithPodSpecSkipsPodLevelResources(t *testing.T) {
	cpu := corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("1")}
	for name, pod := range map[string]*corev1.ResourceRequirements{"request": {Requests: cpu}, "limit": {Limits: cpu}} {
		d := sized(cpuHPA(averageValue("2")), &corev1.PodSpec{Containers: []corev1.Container{container("app", "200m", "1")}, Resources: pod})
		if d.Metrics[0].Sizing != nil || d.hasReason(ReasonTargetAtOrAboveLimit) {
			t.Errorf("pod-level %s: %+v", name, d.Metrics[0].Sizing)
		}
	}
	empty := &corev1.PodSpec{Containers: []corev1.Container{container("app", "200m", "1")}, Resources: &corev1.ResourceRequirements{}, Overhead: cpu}
	if got := sized(cpuHPA(averageValue("2")), empty).Metrics[0].Sizing; got == nil || got.Request != "200m" {
		t.Errorf("runtime overhead counts for no HPA request: %+v", got)
	}
}

func TestAnalyzeWithPodSpecContainerResource(t *testing.T) {
	q := resource.MustParse("300m")
	hpa := &autoscalingv2.HorizontalPodAutoscaler{Spec: autoscalingv2.HorizontalPodAutoscalerSpec{
		MaxReplicas: 3,
		Metrics: []autoscalingv2.MetricSpec{{Type: autoscalingv2.ContainerResourceMetricSourceType, ContainerResource: &autoscalingv2.ContainerResourceMetricSource{
			Name: corev1.ResourceCPU, Container: "app", Target: autoscalingv2.MetricTarget{Type: autoscalingv2.AverageValueMetricType, AverageValue: &q},
		}}},
	}}
	pod := &corev1.PodSpec{
		Containers: []corev1.Container{container("app", "150m", "250m"), container("log", "", "")},
	}
	got := sized(hpa, pod).Metrics[0].Sizing
	if got == nil || got.Container != "app" || got.Request != "150m" || got.Limit != "250m" || !got.TargetAtOrAboveLimit || got.RequestMultiple != 2 {
		t.Fatalf("one container alone: %+v", got)
	}
}

func TestAnalyzeWithPodSpecKeepsMultiplesNearOne(t *testing.T) {
	got := sized(cpuHPA(averageValue("103m")), &corev1.PodSpec{Containers: []corev1.Container{container("app", "100m", "")}}).Metrics[0].Sizing
	if got == nil || got.RequestMultiple != 1.03 {
		t.Fatalf("sizing = %+v", got)
	}
}

func TestAnalyzeWithPodSpecUtilizationTargets(t *testing.T) {
	for _, tt := range []struct {
		name           corev1.ResourceName
		percent        int32
		request, limit string
		target         string
		multiple       float64
		aboveLimit     bool
	}{
		{corev1.ResourceMemory, 80, "1Gi", "819Mi", "819Mi", 0.8, true},
		{corev1.ResourceMemory, 80, "512Ki", "400Ki", "410Ki", 0.8, true},
		{corev1.ResourceMemory, 125, "1280Mi", "1600Mi", "1600Mi", 1.25, true},
		{corev1.ResourceMemory, 80, "20Gi", "16Gi", "16Gi", 0.8, true},
		// The text says 1600Mi, which is below this limit though the exact target isn't.
		{corev1.ResourceMemory, 125, "1342391911", "1677989888", "1600Mi", 1.25, false},
		{corev1.ResourceMemory, 2000000000, "16Gi", "16Gi", "", 0, false},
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
			if got == nil || got.TargetAmount != tt.target || got.RequestMultiple != tt.multiple || got.TargetAtOrAboveLimit != tt.aboveLimit {
				t.Fatalf("sizing = %+v", got)
			}
		})
	}
}

func TestAnalyzeWithPodSpecLeavesTheHPAUntouched(t *testing.T) {
	hpa := cpuHPA(averageValue("1Gi"))
	hpa.Spec.Metrics[0].Resource.Name = corev1.ResourceMemory
	before := hpa.DeepCopy()
	got := sized(hpa, &corev1.PodSpec{Containers: []corev1.Container{{Name: "app", Resources: corev1.ResourceRequirements{
		Limits: corev1.ResourceList{corev1.ResourceMemory: resource.MustParse("1.5Gi")},
	}}}}).Metrics[0].Sizing
	if got == nil || got.TargetAtOrAboveLimit {
		t.Fatalf("sizing = %+v", got)
	}
	if !reflect.DeepEqual(before, hpa) {
		t.Error("the comparison changed the HPA, which the informer cache shares")
	}
}

func TestAnalyzeWithPodSpecSkipsAmountsTooLargeToCompare(t *testing.T) {
	const huge = "1e1000000000"
	for name, tt := range map[string]struct{ target, request, limit string }{
		"target":    {huge, "100m", "1"},
		"request":   {"1", huge, "1"},
		"limit":     {"1", "100m", huge},
		"the total": {"1e308", "1e308", "1e308"},
	} {
		t.Run(name, func(t *testing.T) {
			d := sized(cpuHPA(averageValue(tt.target)), &corev1.PodSpec{Containers: []corev1.Container{container("app", tt.request, tt.limit), container("log", tt.request, tt.limit)}})
			if s := d.Metrics[0].Sizing; d.hasReason(ReasonTargetAtOrAboveLimit) || s != nil && s.RequestMultiple > 1 {
				t.Errorf("sizing = %+v, reasons = %+v", s, d.Reasons)
			}
			if _, err := json.Marshal(d); err != nil {
				t.Error(err)
			}
		})
	}
	// A float64 holds this request, but not its milli-CPUs.
	percent := int32(100)
	share := autoscalingv2.MetricTarget{Type: autoscalingv2.UtilizationMetricType, AverageUtilization: &percent}
	if s := sized(cpuHPA(share), &corev1.PodSpec{Containers: []corev1.Container{container("app", "1e306", "")}}).Metrics[0].Sizing; s != nil {
		t.Errorf("sizing = %+v", s)
	}
	// A float64 rounds this request to zero, though it isn't.
	tiny := container("app", "1", "")
	tiny.Resources.Requests[corev1.ResourceCPU] = *resource.NewScaledQuantity(1, -400)
	d := sized(cpuHPA(averageValue("1")), &corev1.PodSpec{Containers: []corev1.Container{tiny}})
	if _, err := json.Marshal(d); err != nil || d.Metrics[0].Sizing == nil {
		t.Errorf("sizing = %+v, error = %v", d.Metrics[0].Sizing, err)
	}
}

func TestAnalyzeWithPodSpecZeroLimitIsNoLimit(t *testing.T) {
	got := sized(cpuHPA(averageValue("100m")), &corev1.PodSpec{Containers: []corev1.Container{container("app", "0", "0")}}).Metrics[0].Sizing
	if got == nil || got.Limit != "" || got.TargetAtOrAboveLimit || got.RequestMultiple != 0 {
		t.Fatalf("sizing = %+v", got)
	}
}
