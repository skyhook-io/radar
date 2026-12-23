package hpadiag

import (
	"fmt"
	"math"
	"strconv"

	autoscalingv2 "k8s.io/api/autoscaling/v2"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	resourcehelper "k8s.io/component-helpers/resource"

	"github.com/skyhook-io/radar/pkg/rightsizing"
)

// ReasonTargetAboveLimit: a resource metric's target per pod is at or above
// the limit in the pod template. The template is not proof about running pods:
// a rollout, an in-place resize, VPA or an injected sidecar can make them
// differ, so the reason never says the target can't be reached.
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
	// AboveLimit: the target per pod is at or above Limit.
	AboveLimit bool `json:"aboveLimit,omitempty"`
}

// ApplyPodTemplate fills Sizing on the Resource and ContainerResource metrics
// of d from the scale target's pod spec, and adds ReasonTargetAboveLimit for
// each metric whose target is at or above the template's limit. Requests and
// limits are summed over containers and restartable init containers
// (sidecars), as the HPA controller sums requests; for a Resource metric,
// pod-level resources are applied on top, as they bound the whole pod.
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
		var perPodText string
		switch {
		case target.Type == autoscalingv2.AverageValueMetricType && target.AverageValue != nil:
			// Quantity.Cmp can rewrite its receiver, and this one is in the informer cache.
			perPod = new(target.AverageValue.DeepCopy())
			perPodText = perPod.String()
		case target.Type == autoscalingv2.UtilizationMetricType && target.AverageUtilization != nil && request != nil && !request.IsZero():
			perPod = shareOf(*request, *target.AverageUtilization)
			perPodText = formatShare(*perPod, name)
		}
		if perPod != nil {
			sizing.TargetPerPod = perPodText
			if request != nil && !request.IsZero() {
				// JSON has no infinity, and a target can be any positive quantity.
				if m := math.Round(perPod.AsApproximateFloat64()/request.AsApproximateFloat64()*100) / 100; !math.IsInf(m, 0) {
					sizing.RequestMultiple = m
				}
			}
			if limit != nil && perPod.Cmp(*limit) >= 0 {
				sizing.AboveLimit = true
				whose := "the pod template's limit"
				if container != "" {
					whose = fmt.Sprintf("container %s's limit in the pod template", container)
				}
				d.Reasons = append(d.Reasons, Reason{
					ID:      ReasonTargetAboveLimit,
					Message: fmt.Sprintf("%s target (%s) is at or above %s (%s)", d.Metrics[i].Name, perPodText, whose, limit.String()),
					Detail:  "Usage normally stays within the limit, so this metric is unlikely to add replicas. Running pods can differ from the template, for example during a rollout.",
				})
			}
		}
		if sizing.Request != "" || sizing.Limit != "" || sizing.LimitPartial {
			d.Metrics[i].Sizing = sizing
		}
	}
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

// podResourceSums: the request and limit of one container, or their sums over
// the pod's containers and sidecars with pod-level resources applied. A value
// is nil when it can't be known from the template; limitPartial is set when
// some containers have a limit and others don't. A limit of 0 is no limit.
func podResourceSums(pod *corev1.PodSpec, name corev1.ResourceName, container string) (request, limit *resource.Quantity, limitPartial bool) {
	containers := append([]corev1.Container(nil), pod.Containers...)
	for _, c := range pod.InitContainers {
		if c.RestartPolicy != nil && *c.RestartPolicy == corev1.ContainerRestartPolicyAlways {
			containers = append(containers, c)
		}
	}
	var req, lim resource.Quantity
	total, withRequest, withLimit := 0, 0, 0
	for _, c := range containers {
		if container != "" && c.Name != container {
			continue
		}
		total++
		if q, ok := c.Resources.Requests[name]; ok {
			req.Add(q)
			withRequest++
		} else if q, ok := c.Resources.Limits[name]; ok {
			// Kubernetes defaults an unset request to the limit.
			req.Add(q)
			withRequest++
		}
		if q, ok := c.Resources.Limits[name]; ok && !q.IsZero() {
			lim.Add(q)
			withLimit++
		}
	}
	if total == 0 {
		return nil, nil, false
	}
	if withRequest == total {
		request = &req
	}
	if withLimit == total {
		limit = &lim
	}
	limitPartial = withLimit > 0 && withLimit < total
	if container != "" || pod.Resources == nil || len(pod.Resources.Requests)+len(pod.Resources.Limits) == 0 {
		return request, limit, limitPartial
	}
	podLimit, hasPodLimit := pod.Resources.Limits[name]
	hasPodLimit = hasPodLimit && !podLimit.IsZero()
	podRequest := podLevelRequest(pod, name)
	if podRequest == nil && hasPodLimit {
		podRequest = &podLimit
	}
	_, explicit := pod.Resources.Requests[name]
	if explicit || len(pod.Resources.Limits) > 0 {
		request = podRequest
	} else if request != nil && podRequest.Cmp(*request) != 0 {
		// Without a pod-level value for this resource, Kubernetes versions
		// differ on what they count, so only an amount they agree on is shown.
		request = nil
	}
	// Containers stay capped by their own limits, so the lower cap applies.
	if hasPodLimit && (limit == nil || podLimit.Cmp(*limit) < 0) {
		limit = &podLimit
	}
	return request, limit, limitPartial && limit == nil
}

// podLevelRequest is the request the HPA controller reads from a pod that sets
// any pod-level resources: the pod-level one, or else what the containers
// request together, init containers included. Nil when none requests any.
func podLevelRequest(spec *corev1.PodSpec, name corev1.ResourceName) *resource.Quantity {
	pod := &corev1.Pod{Spec: *spec.DeepCopy()}
	for _, containers := range [][]corev1.Container{pod.Spec.Containers, pod.Spec.InitContainers} {
		for i := range containers {
			containers[i].Resources.Requests = rightsizing.EffectiveContainerRequests(containers[i].Resources)
		}
	}
	if q, ok := resourcehelper.PodRequests(pod, resourcehelper.PodResourcesOptions{})[name]; ok {
		return &q
	}
	return nil
}
