package k8score

import (
	corev1 "k8s.io/api/core/v1"
	"k8s.io/client-go/tools/cache"
)

// PodNodeNameIndex indexes cached Pods by their spec.nodeName so per-node Pod
// lookups run in O(pods-on-node) instead of scanning every Pod in the cluster.
// Unscheduled Pods (empty spec.nodeName) are not indexed.
const PodNodeNameIndex = "podNodeName"

var podNodeNameIndexers = cache.Indexers{PodNodeNameIndex: podNodeNames}

func podNodeNames(obj any) ([]string, error) {
	switch o := obj.(type) {
	case indexQuery:
		return o, nil
	case *corev1.Pod:
		if o == nil || o.Spec.NodeName == "" {
			return nil, nil
		}
		return []string{o.Spec.NodeName}, nil
	}
	return nil, nil
}

// ReadablePodsByNode returns the cached Pods scheduled to nodeName within
// namespaces using PodNodeNameIndex, under ReadableIndexedObjects' rules:
//   - namespaces == nil reads every collected namespace;
//   - non-nil empty namespaces returns an empty slice and ok=true (never cluster-wide);
//   - non-empty namespaces filters strictly to those namespaces and returns ok=false
//     when any requested namespace is uncovered or its store has not synced;
//   - an empty nodeName returns no Pods (after verifying the requested stores are synced).
//
// The returned Pods are the cached objects; callers must not modify them.
func (rc *ResourceCache) ReadablePodsByNode(nodeName string, namespaces []string) ([]*corev1.Pod, bool) {
	var keys []string
	if nodeName != "" {
		keys = []string{nodeName}
	}
	objs, ok := rc.ReadableIndexedObjects(Pods, namespaces, PodNodeNameIndex, keys...)
	if !ok {
		return nil, false
	}
	pods := make([]*corev1.Pod, 0, len(objs))
	for _, obj := range objs {
		if pod, isPod := obj.(*corev1.Pod); isPod {
			pods = append(pods, pod)
		}
	}
	return pods, true
}
