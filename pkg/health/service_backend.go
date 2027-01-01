package health

import (
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/labels"
)

// DaemonSetMatchesNoNode trusts a zero desired count only once the controller
// has observed the current spec: a selector changed to match nodes keeps the
// old status until the controller reconciles it.
func DaemonSetMatchesNoNode(ds *appsv1.DaemonSet) bool {
	return ds.Status.DesiredNumberScheduled == 0 && ds.Status.ObservedGeneration >= ds.Generation
}

// IdleDaemonSetsForService returns the DaemonSets that explain why a Service
// selects no Pods: no node matches them, and no other given workload could back
// the Service. It returns nil when any matching workload wants Pods, is scaled
// to zero, is being deleted, or has a status its controller hasn't refreshed.
func IdleDaemonSetsForService(svc *corev1.Service, daemonSets []*appsv1.DaemonSet, deployments []*appsv1.Deployment, statefulSets []*appsv1.StatefulSet) []*appsv1.DaemonSet {
	if len(svc.Spec.Selector) == 0 || svc.Spec.Type == corev1.ServiceTypeExternalName {
		return nil
	}
	sel := labels.SelectorFromSet(svc.Spec.Selector)
	backs := func(namespace string, template corev1.PodTemplateSpec) bool {
		return namespace == svc.Namespace && sel.Matches(labels.Set(template.Labels))
	}
	var idle []*appsv1.DaemonSet
	for _, ds := range daemonSets {
		if !backs(ds.Namespace, ds.Spec.Template) {
			continue
		}
		if ds.DeletionTimestamp != nil || !DaemonSetMatchesNoNode(ds) {
			return nil
		}
		idle = append(idle, ds)
	}
	if len(idle) == 0 {
		return nil
	}
	for _, d := range deployments {
		if backs(d.Namespace, d.Spec.Template) {
			return nil
		}
	}
	for _, s := range statefulSets {
		if backs(s.Namespace, s.Spec.Template) {
			return nil
		}
	}
	return idle
}

// ServiceExposedOutsideCluster reports whether the Service asks for traffic from
// outside the cluster, where having no endpoints fails callers whatever the reason.
func ServiceExposedOutsideCluster(svc *corev1.Service) bool {
	return svc.Spec.Type == corev1.ServiceTypeLoadBalancer || svc.Spec.Type == corev1.ServiceTypeNodePort
}
