package k8s

import (
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/skyhook-io/radar/pkg/configrefs"
)

const maxInferencePoolScan = 10000

// inferencePoolSelectors is where each InferencePool API keeps its label map.
var inferencePoolSelectors = []struct {
	group string
	path  []string
}{
	{configrefs.InferenceExtensionGroup, []string{"spec", "selector", "matchLabels"}},
	{configrefs.InferenceExtensionAlphaGroup, []string{"spec", "selector"}},
}

// SelectedByInferencePool reports whether a Gateway API InferencePool in the
// Pod's namespace selects it, from the watches Radar already holds: it starts
// none and asks the API server nothing. known is false when no readable pool
// selects the Pod but a served InferencePool API could not be read there, or
// discovery cannot tell whether one is served.
func (c *ResourceCache) SelectedByInferencePool(pod *corev1.Pod) (selected, known bool) {
	conn := c.connection()
	discovery, dynamic := conn.Discovery(), conn.DynamicResourceCache()
	known = true
	for _, api := range inferencePoolSelectors {
		if discovery.AllKindsConfirmedAbsent(schema.GroupKind{Group: api.group, Kind: "InferencePool"}) {
			continue
		}
		gvr, served := discovery.GetGVRWithGroup("InferencePool", api.group)
		if !served || dynamic == nil {
			known = false
			continue
		}
		pools, truncated, err := dynamic.ListWatchedNamespaceReadOnly(gvr, pod.Namespace, maxInferencePoolScan)
		if err != nil || truncated {
			known = false
			continue
		}
		for _, pool := range pools {
			// Pool selectors follow Service selectors: an empty one selects no
			// Pods, unlike an empty Kubernetes LabelSelector.
			selector, _, err := unstructured.NestedStringMap(pool.Object, api.path...)
			if err == nil && len(selector) > 0 && labels.SelectorFromSet(selector).Matches(labels.Set(pod.Labels)) {
				return true, true
			}
		}
	}
	return false, known
}
