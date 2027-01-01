package k8s

import (
	"slices"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/labels"

	"github.com/skyhook-io/radar/pkg/health"
)

// ServiceBackedByIdleDaemonSet reports that the Service selects no pods only
// because no node matches the DaemonSets behind it: no Deployment, StatefulSet,
// Rollout or DaemonSet that wants pods matches the selector.
// It is false while a read that could show another backend is incomplete, and
// never starts one.
func ServiceBackedByIdleDaemonSet(cache *ResourceCache, svc *corev1.Service) bool {
	if cache == nil || svc == nil || len(svc.Spec.Selector) == 0 || svc.Spec.Type == corev1.ServiceTypeExternalName {
		return false
	}
	if !onlyIdleDaemonSetsMatch(cache, svc) || !rolloutReadComplete(cache.connection(), svc.Namespace) {
		return false
	}
	_, noneMatch, _ := scanBackingWorkloads(cache, svc)
	return noneMatch
}

// onlyIdleDaemonSetsMatch is ServiceBackedByIdleDaemonSet for a caller that has
// already ruled out a matching Deployment, StatefulSet or Rollout.
func onlyIdleDaemonSetsMatch(cache *ResourceCache, svc *corev1.Service) bool {
	if !namespaceReadComplete(cache, svc.Namespace, "pods", "daemonsets") {
		return false
	}
	selector := labels.SelectorFromSet(svc.Spec.Selector)
	daemonSets, err := cache.DaemonSets().DaemonSets(svc.Namespace).List(labels.Everything())
	if err != nil {
		return false
	}
	matched := false
	for _, ds := range daemonSets {
		if !selector.Matches(labels.Set(ds.Spec.Template.Labels)) {
			continue
		}
		if ds.DeletionTimestamp != nil || !health.DaemonSetMatchesNoNode(ds) {
			return false
		}
		matched = true
	}
	if !matched {
		return false
	}
	pods, err := cache.Pods().Pods(svc.Namespace).List(selector)
	return err == nil && len(pods) == 0
}

func namespaceReadComplete(cache *ResourceCache, namespace string, kinds ...string) bool {
	return !slices.ContainsFunc(kinds, func(kind string) bool {
		return !cache.AssessKindRead(kind, []string{namespace}).Complete
	})
}
