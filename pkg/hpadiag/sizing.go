package hpadiag

import (
	"fmt"
	"math"
	"slices"
	"strconv"

	autoscalingv2 "k8s.io/api/autoscaling/v2"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	resourcehelper "k8s.io/component-helpers/resource"

	"github.com/skyhook-io/radar/pkg/rightsizing"
)

// ReasonTargetAtOrAboveLimit: a resource metric's target is at or above the
// limit of the pod, or pod template, it is compared with. That is not proof
// about every pod: a rollout, an in-place resize or VPA can make them differ,
// so the reason never says the target can't be reached.
const ReasonTargetAtOrAboveLimit ReasonID = "target_at_or_above_limit"

// SpecSource says where the requests and limits in a MetricSizing come from.
type SpecSource string

const (
	// SpecFromPod: the scale target's newest live pod, admission changes included.
	SpecFromPod SpecSource = "pod"
	// SpecFromTemplate: the scale target's pod template, when no live pod could be read.
	SpecFromTemplate SpecSource = "template"
)

// MetricSizing sets a resource metric's target beside the requests and limits
// of one pod or pod template. For a Resource metric every amount is per pod;
// for a ContainerResource metric it is for Container alone.
type MetricSizing struct {
	Source    SpecSource `json:"source"`
	Container string     `json:"container,omitempty"`
	// Request and Limit are the effective ones: a request Kubernetes defaults
	// from a limit counts, pod-level resources apply, and a limit of 0 is none.
	// Each is empty when nothing sets one, and when only some containers do:
	// RequestPartial or LimitPartial then says the total is unknown.
	Request        string `json:"request,omitempty"`
	RequestPartial bool   `json:"requestPartial,omitempty"`
	Limit          string `json:"limit,omitempty"`
	LimitPartial   bool   `json:"limitPartial,omitempty"`
	// TargetAmount is the target as a quantity, rounded for display: the
	// AverageValue, or the Utilization percentage of Request. Empty when there
	// is no request to take a percentage of.
	TargetAmount string `json:"targetAmount,omitempty"`
	// RequestMultiple is the target over Request, rounded to two decimals. Zero
	// when either is unknown.
	RequestMultiple float64 `json:"requestMultiple,omitempty"`
	// TargetAtOrAboveLimit compares the exact amounts, not the rounded text.
	// False also when Limit is empty.
	TargetAtOrAboveLimit bool `json:"targetAtOrAboveLimit,omitempty"`
}

// AnalyzeWithPodSpec is Analyze with Sizing on the Resource and
// ContainerResource metrics, read from a pod spec of the scale target, and
// ReasonTargetAtOrAboveLimit for each whose target is at or above the limit.
// State and Summary stay those of Analyze, because another metric may still
// scale the workload. A nil spec adds nothing.
func AnalyzeWithPodSpec(hpa *autoscalingv2.HorizontalPodAutoscaler, spec *corev1.PodSpec, source SpecSource) *Diagnosis {
	d := Analyze(hpa)
	if d == nil || spec == nil {
		return d
	}
	for i, metric := range hpa.Spec.Metrics {
		if i >= len(d.Metrics) {
			break
		}
		var name corev1.ResourceName
		var target autoscalingv2.MetricTarget
		container := ""
		switch {
		case metric.Type == autoscalingv2.ResourceMetricSourceType && metric.Resource != nil:
			name, target = metric.Resource.Name, metric.Resource.Target
		case metric.Type == autoscalingv2.ContainerResourceMetricSourceType && metric.ContainerResource != nil:
			name, target, container = metric.ContainerResource.Name, metric.ContainerResource.Target, metric.ContainerResource.Container
		default:
			continue
		}
		sums, ok := sumResources(spec, name, container)
		if !ok {
			continue
		}
		request, limit := sums.request, sums.limit
		sizing := &MetricSizing{Source: source, Container: container, RequestPartial: sums.requestPartial, LimitPartial: sums.limitPartial}
		d.Metrics[i].Sizing = sizing
		if request != nil {
			sizing.Request = request.String()
		}
		if limit != nil {
			sizing.Limit = limit.String()
		}
		var amount *resource.Quantity
		var amountText string
		switch {
		case target.Type == autoscalingv2.AverageValueMetricType && target.AverageValue != nil:
			// Quantity.Cmp can rewrite its receiver, and this one is in the informer cache.
			amount = new(target.AverageValue.DeepCopy())
			amountText = amount.String()
		case target.Type == autoscalingv2.UtilizationMetricType && target.AverageUtilization != nil && request != nil && !request.IsZero():
			amount = shareOf(*request, *target.AverageUtilization)
			amountText = formatShare(*amount, name)
		}
		if amount == nil || !bounded(*amount) {
			continue
		}
		sizing.TargetAmount = amountText
		if request != nil && !request.IsZero() {
			sizing.RequestMultiple = math.Round(amount.AsApproximateFloat64()/request.AsApproximateFloat64()*100) / 100
		}
		if limit == nil || amount.Cmp(*limit) < 0 {
			continue
		}
		sizing.TargetAtOrAboveLimit = true
		of, detail := "the newest pod", "Usage normally stays within the limit, so pods with this limit are unlikely to make this metric add replicas."
		if source == SpecFromTemplate {
			of = "the pod template"
			detail += " Radar found no pod to read, and pods can differ from their template: injected sidecars, LimitRange defaults and VPA change them."
		}
		whose := of + "'s limit"
		if container != "" {
			whose = fmt.Sprintf("container %s's limit in %s", container, of)
		}
		d.Reasons = append(d.Reasons, Reason{
			ID:      ReasonTargetAtOrAboveLimit,
			Message: fmt.Sprintf("%s target (%s) is at or above %s (%s)", d.Metrics[i].Name, amountText, whose, limit.String()),
			Detail:  detail,
		})
	}
	return d
}

// bounded reports whether q is an amount a pod could mean. Cmp and Add write a
// quantity out in full, so one like 1e1000000000, which the API server accepts,
// would take the process's memory.
func bounded(q resource.Quantity) bool {
	return math.Abs(q.AsApproximateFloat64()) < 1e21
}

// shareOf is percent of q, exactly: integer arithmetic on milli-units drops
// fractions of small CPU requests and overflows on large memory ones.
func shareOf(q resource.Quantity, percent int32) *resource.Quantity {
	share := resource.NewScaledQuantity(int64(percent), -2).AsDec()
	share.Mul(share, q.AsDec())
	return resource.NewDecimalQuantity(*share, q.Format)
}

// formatShare writes a share of a request the way people write requests. The
// exact quantity seldom is one: 80% of 1Gi is 858993459200m.
func formatShare(q resource.Quantity, name corev1.ResourceName) string {
	v := q.AsApproximateFloat64()
	switch {
	case name == corev1.ResourceMemory && v < 1<<20:
		return fmt.Sprintf("%.0fKi", v/(1<<10))
	case name == corev1.ResourceMemory:
		return rightsizing.FormatObservedValue(v, "memory")
	case name == corev1.ResourceCPU:
		return strconv.FormatFloat(math.Round(v*10000)/10, 'f', -1, 64) + "m"
	}
	return q.String()
}

type resourceSums struct {
	request, limit *resource.Quantity
	// Some containers set one and others don't, so the total is unknown.
	requestPartial, limitPartial bool
}

// sumResources is the request and limit of one container, or their totals over
// the pod's containers and sidecars, as the HPA controller adds up requests,
// with pod-level resources applied. Not ok when the spec has no such container,
// an amount too large to add up, or a request Kubernetes versions disagree on.
func sumResources(spec *corev1.PodSpec, name corev1.ResourceName, container string) (s resourceSums, ok bool) {
	lists := []corev1.ResourceList{}
	if spec.Resources != nil {
		lists = append(lists, spec.Resources.Requests, spec.Resources.Limits)
	}
	for _, containers := range [][]corev1.Container{spec.Containers, spec.InitContainers} {
		for _, c := range containers {
			lists = append(lists, c.Resources.Requests, c.Resources.Limits)
		}
	}
	if slices.ContainsFunc(lists, func(l corev1.ResourceList) bool { return !bounded(l[name]) }) {
		return s, false
	}

	var request, limit resource.Quantity
	total, withRequest, withLimit := 0, 0, 0
	for c := range rightsizing.RuntimeContainers(spec) {
		if container != "" && c.Name != container {
			continue
		}
		total++
		if q, ok := rightsizing.EffectiveContainerRequests(c.Resources)[name]; ok {
			request.Add(q)
			withRequest++
		}
		if q, ok := c.Resources.Limits[name]; ok && !q.IsZero() {
			limit.Add(q)
			withLimit++
		}
	}
	if total == 0 {
		return s, false
	}
	if withRequest == total {
		s.request = &request
	}
	if withLimit == total {
		s.limit = &limit
	}
	s.requestPartial = withRequest > 0 && s.request == nil
	s.limitPartial = withLimit > 0 && s.limit == nil
	if container != "" || spec.Resources == nil || len(spec.Resources.Requests)+len(spec.Resources.Limits) == 0 {
		return s, true
	}

	podLimit := spec.Resources.Limits[name]
	podRequest, ok := podLevelRequest(spec, name, s.request)
	if !ok {
		return resourceSums{}, false
	}
	s.request, s.requestPartial = podRequest, false
	// Containers stay capped by their own limits, so the lower cap applies.
	if !podLimit.IsZero() && (s.limit == nil || podLimit.Cmp(*s.limit) < 0) {
		s.limit, s.limitPartial = &podLimit, false
	}
	return s, true
}

// podLevelRequest is the request the HPA controller reads from a pod that sets
// pod-level resources, given what its containers and sidecars request together.
// Not ok when that depends on the Kubernetes version. 1.34 to 1.37 add the
// runtime's overhead, and count init containers when the pod-level request is
// only for another resource; Kubernetes after 1.37 does neither.
func podLevelRequest(spec *corev1.PodSpec, name corev1.ResourceName, containers *resource.Quantity) (request *resource.Quantity, ok bool) {
	pod := &corev1.Pod{Spec: *spec.DeepCopy()}
	for _, list := range [][]corev1.Container{pod.Spec.Containers, pod.Spec.InitContainers} {
		for i := range list {
			q, ok := rightsizing.EffectiveContainerRequests(list[i].Resources)[name]
			list[i].Resources.Requests = nil
			if ok {
				list[i].Resources.Requests = corev1.ResourceList{name: q}
			}
		}
	}
	if q, ok := resourcehelper.AggregateContainerRequests(pod, resourcehelper.PodResourcesOptions{})[name]; ok {
		request = &q
	}
	podRequest, set := spec.Resources.Requests[name]
	podLimit := spec.Resources.Limits[name]
	switch {
	case set:
		request = &podRequest
	case len(spec.Resources.Limits) == 0:
		if (request == nil) != (containers == nil) || request != nil && request.Cmp(*containers) != 0 {
			return nil, false
		}
	case request == nil && !podLimit.IsZero():
		// With a pod-level limit, the API server fills in the pod-level request:
		// what the containers request, or else the limit.
		request = &podLimit
	}
	overhead := spec.Overhead[name]
	return request, overhead.IsZero()
}
