package accelerators

import (
	corev1 "k8s.io/api/core/v1"
	resourcehelper "k8s.io/component-helpers/resource"
)

// EffectivePodAcceleratorRequests computes effective accelerator requests per
// recognized count key for a Pod via Kubernetes' resourcehelper.PodRequests
// (including status resources, in-place resize, and DRA node-allocatable claim
// status). Returns nil when pod has no positive recognized requests.
func EffectivePodAcceleratorRequests(pod *corev1.Pod) map[string]int64 {
	if pod == nil {
		return nil
	}
	k8sReqs := resourcehelper.PodRequests(pod, resourcehelper.PodResourcesOptions{
		UseStatusResources: true,
		InPlacePodLevelResourcesVerticalScalingEnabled: true,
		UseDRANodeAllocatableResourceClaimStatus:       true,
	})
	out := map[string]int64{}
	for name, qty := range k8sReqs {
		k := string(name)
		if IsAcceleratorCountKey(k) && qty.Value() > 0 {
			out[k] = qty.Value()
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}
