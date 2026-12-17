package hpadiag

import (
	"fmt"
	"math"

	autoscalingv2 "k8s.io/api/autoscaling/v2"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
)

// ReasonTargetAboveLimit: a resource metric's target per pod is at or above
// what the pods' limits let them use, so that metric never asks for more
// replicas.
const ReasonTargetAboveLimit ReasonID = "target_above_limit"

// MetricSizing sets a resource metric's target beside the pods' own requests
// and limits, read from the scale target's pod template: per pod for a
// Resource metric, for Container alone for a ContainerResource metric.
// Request and Limit are empty when a container leaves them unset: the sum is
// then unknown.
type MetricSizing struct {
	Container string `json:"container,omitempty"`
	Request   string `json:"request,omitempty"`
	Limit     string `json:"limit,omitempty"`
	// LimitPartial: some containers set a limit and others don't, so usage
	// isn't capped as a whole.
	LimitPartial bool `json:"limitPartial,omitempty"`
	// TargetPerPod is the target as a quantity per pod: the AverageValue, or
	// the Utilization percentage of the request.
	TargetPerPod string `json:"targetPerPod,omitempty"`
	// RequestMultiple is TargetPerPod over Request, rounded to two decimals.
	RequestMultiple float64 `json:"requestMultiple,omitempty"`
	// AboveLimit: TargetPerPod is at or above Limit.
	AboveLimit bool `json:"aboveLimit,omitempty"`
}

// ApplyPodTemplate fills Sizing on the Resource and ContainerResource metrics
// of d from the scale target's pod spec, and adds ReasonTargetAboveLimit for
// each metric whose target the pods can't reach. Requests and limits are
// summed over containers and restartable init containers (sidecars), as the
// HPA controller sums requests; for a Resource metric a pod-level resources
// value replaces the sum, as it bounds the whole pod.
func ApplyPodTemplate(d *Diagnosis, hpa *autoscalingv2.HorizontalPodAutoscaler, pod *corev1.PodSpec) {
	if d == nil || hpa == nil || pod == nil {
		return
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
		request, limit, limitPartial := podResourceSums(pod, name, container)
		sizing := &MetricSizing{Container: container, LimitPartial: limitPartial}
		if request != nil {
			sizing.Request = request.String()
		}
		if limit != nil {
			sizing.Limit = limit.String()
		}
		var perPod *resource.Quantity
		switch {
		case target.Type == autoscalingv2.AverageValueMetricType && target.AverageValue != nil:
			perPod = target.AverageValue
		case target.Type == autoscalingv2.UtilizationMetricType && target.AverageUtilization != nil && request != nil:
			milli := request.MilliValue() * int64(*target.AverageUtilization) / 100
			perPod = resource.NewMilliQuantity(milli, request.Format)
		}
		if perPod != nil {
			sizing.TargetPerPod = perPod.String()
			if request != nil && !request.IsZero() {
				sizing.RequestMultiple = math.Round(float64(perPod.MilliValue())/float64(request.MilliValue())*100) / 100
			}
			if limit != nil && perPod.Cmp(*limit) >= 0 {
				sizing.AboveLimit = true
				d.Reasons = append(d.Reasons, Reason{
					ID:      ReasonTargetAboveLimit,
					Message: fmt.Sprintf("%s target can't be reached: pods are limited to %s", d.Metrics[i].Name, limit.String()),
					Detail:  fmt.Sprintf("The target of %s per pod is at or above the pods' %s limit of %s, so usage never exceeds it and this metric never asks for more replicas.", perPod.String(), name, limit.String()),
				})
			}
		}
		if sizing.Request != "" || sizing.Limit != "" || sizing.LimitPartial {
			d.Metrics[i].Sizing = sizing
		}
	}
}

// podResourceSums: the request and limit of one container, or their sums
// over the pod's containers and sidecars, with pod-level values taking their
// place. A sum is nil when any container leaves it unset; limitPartial is set
// when some containers have a limit and others don't.
func podResourceSums(pod *corev1.PodSpec, name corev1.ResourceName, container string) (request, limit *resource.Quantity, limitPartial bool) {
	containers := append([]corev1.Container(nil), pod.Containers...)
	for _, c := range pod.InitContainers {
		if c.RestartPolicy != nil && *c.RestartPolicy == corev1.ContainerRestartPolicyAlways {
			containers = append(containers, c)
		}
	}
	req, lim := resource.Quantity{}, resource.Quantity{}
	reqKnown, found := true, false
	withLimit := 0
	for _, c := range containers {
		if container != "" && c.Name != container {
			continue
		}
		found = true
		if q, ok := c.Resources.Requests[name]; ok {
			req.Add(q)
		} else if q, ok := c.Resources.Limits[name]; ok {
			// Kubernetes defaults an unset request to the limit.
			req.Add(q)
		} else {
			reqKnown = false
		}
		if q, ok := c.Resources.Limits[name]; ok {
			lim.Add(q)
			withLimit++
		}
	}
	if !found {
		return nil, nil, false
	}
	total := 0
	for _, c := range containers {
		if container == "" || c.Name == container {
			total++
		}
	}
	if reqKnown {
		request = &req
	}
	if withLimit == total {
		limit = &lim
	}
	limitPartial = withLimit > 0 && withLimit < total
	if container == "" && pod.Resources != nil {
		if q, ok := pod.Resources.Requests[name]; ok {
			request = &q
		}
		if q, ok := pod.Resources.Limits[name]; ok {
			limit, limitPartial = &q, false
		}
	}
	return request, limit, limitPartial
}
