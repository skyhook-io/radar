package k8s

import (
	"cmp"
	"slices"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/labels"

	"github.com/skyhook-io/radar/pkg/configrefs"
	"github.com/skyhook-io/radar/pkg/health"
	"github.com/skyhook-io/radar/pkg/resourceid"
)

// ServiceBackedByIdleDaemonSet reports that the Service selects no pods, no node
// matches the DaemonSets behind it, and no Deployment, StatefulSet or Rollout
// matches its selector.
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

// ServiceOfRestingFlaggerCanary reports that the Service selects no pods because
// Flagger keeps the Deployment behind its canary Service at 0 between releases.
// It is false during a release, while the Canary sends the Service traffic, and
// while a read that could show otherwise is incomplete. It never starts one.
func ServiceOfRestingFlaggerCanary(cache *ResourceCache, svc *corev1.Service) bool {
	if cache == nil || svc == nil {
		return false
	}
	owner := metav1.GetControllerOf(svc)
	if owner == nil || owner.Kind != "Canary" || resourceid.GroupFromAPIVersion(owner.APIVersion) != "flagger.app" {
		return false
	}
	conn := cache.connection()
	dynamic, discovery := conn.DynamicResourceCache(), conn.Discovery()
	if dynamic == nil || discovery == nil || !rolloutReadComplete(conn, svc.Namespace) ||
		!namespaceReadComplete(cache, svc.Namespace, "pods", "deployments", "statefulsets", "daemonsets") {
		return false
	}
	gvr, ok := discovery.GetGVRWithGroup("Canary", "flagger.app")
	if !ok {
		return false
	}
	canary, exists, _ := dynamic.ReadableObject(gvr, svc.Namespace, owner.Name)
	if !exists || !metav1.IsControlledBy(svc, canary) {
		return false
	}
	// Mirroring and blue/green releases keep the weight at 0, and a failed
	// promotion leaves all traffic on the canary, so neither field is enough alone.
	phase, _, _ := unstructured.NestedString(canary.Object, "status", "phase")
	if !slices.Contains([]string{"Initialized", "Waiting", "Succeeded", "Failed"}, phase) {
		return false
	}
	if weight, found, _ := unstructured.NestedInt64(canary.Object, "status", "canaryWeight"); !found || weight != 0 {
		return false
	}
	ref, ok := configrefs.FlaggerTargetReference(canary)
	if !ok || ref.Kind != "Deployment" {
		return false
	}
	// The Canary owns the apex Service too, and an empty one is an outage.
	apex, _, _ := unstructured.NestedString(canary.Object, "spec", "service", "name")
	if svc.Name != cmp.Or(apex, ref.Name)+"-canary" {
		return false
	}
	selector := labels.SelectorFromSet(svc.Spec.Selector)
	target, err := cache.Deployments().Deployments(ref.Namespace).Get(ref.Name)
	if err != nil || !selector.Matches(labels.Set(target.Spec.Template.Labels)) {
		return false
	}
	daemonSets, err := cache.DaemonSets().DaemonSets(svc.Namespace).List(labels.Everything())
	if err != nil || slices.ContainsFunc(daemonSets, func(ds *appsv1.DaemonSet) bool {
		return selector.Matches(labels.Set(ds.Spec.Template.Labels))
	}) {
		return false
	}
	pods, err := cache.Pods().Pods(svc.Namespace).List(selector)
	if err != nil || len(pods) > 0 {
		return false
	}
	atZero, _ := scaledToZeroBackingWorkload(cache, svc)
	return atZero
}
