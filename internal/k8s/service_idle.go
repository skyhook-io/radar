package k8s

import (
	"slices"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/skyhook-io/radar/pkg/health"
)

// IdleDaemonSetForService returns a DaemonSet that explains why the Service
// selects no pods: no node matches it, and nothing else could back the Service.
// It returns nil while a read that could show another backend is incomplete,
// and for a Service a known admission webhook calls, which can't do without pods.
func IdleDaemonSetForService(cache *ResourceCache, svc *corev1.Service) *appsv1.DaemonSet {
	if cache == nil || svc == nil || len(svc.Spec.Selector) == 0 || svc.Spec.Type == corev1.ServiceTypeExternalName {
		return nil
	}
	idle := matchingIdleDaemonSet(cache, svc)
	if idle == nil {
		return nil
	}
	if _, noneMatch, _ := scanBackingWorkloads(cache, svc); !noneMatch {
		return nil
	}
	return idle
}

// matchingIdleDaemonSet is IdleDaemonSetForService without the scan for a matching
// Deployment, StatefulSet or Rollout.
func matchingIdleDaemonSet(cache *ResourceCache, svc *corev1.Service) *appsv1.DaemonSet {
	if cache == nil {
		return nil
	}
	for _, kind := range []string{"pods", "daemonsets", "deployments", "statefulsets"} {
		if !cache.AssessKindRead(kind, []string{svc.Namespace}).Complete {
			return nil
		}
	}
	selector := labels.SelectorFromSet(svc.Spec.Selector)
	daemonSets, err := cache.DaemonSets().DaemonSets(svc.Namespace).List(labels.Everything())
	if err != nil {
		return nil
	}
	var idle *appsv1.DaemonSet
	for _, ds := range daemonSets {
		if !selector.Matches(labels.Set(ds.Spec.Template.Labels)) {
			continue
		}
		if ds.DeletionTimestamp != nil || !health.DaemonSetMatchesNoNode(ds) {
			return nil
		}
		if idle == nil || ds.Name < idle.Name {
			idle = ds
		}
	}
	if idle == nil {
		return nil
	}
	if pods, err := cache.Pods().Pods(svc.Namespace).List(selector); err != nil || len(pods) > 0 {
		return nil
	}
	conn := cache.connection()
	if disc := conn.Discovery(); disc != nil {
		if _, served := disc.GetGVRWithGroup("Rollout", "argoproj.io"); !served && !disc.AllKindsConfirmedAbsent(schema.GroupKind{Group: "argoproj.io", Kind: "Rollout"}) {
			return nil
		}
	}
	if slices.ContainsFunc(AdmissionWebhookServiceReferencesWatched(conn.DynamicResourceCache(), conn.Discovery()), func(ref AdmissionWebhookServiceReference) bool {
		return ref.ServiceNamespace == svc.Namespace && ref.ServiceName == svc.Name
	}) {
		return nil
	}
	return idle
}
