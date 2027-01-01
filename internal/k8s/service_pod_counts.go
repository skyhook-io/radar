package k8s

import (
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime"
)

// ServicePodCount is how many pods a Service selects and how many are ready.
// Terminating pods are in neither number.
type ServicePodCount struct {
	Ready       int `json:"ready"`
	Total       int `json:"total"`
	Terminating int `json:"terminating,omitempty"`
}

// CountServicePods counts the pods behind each Service that selects any, keyed
// namespace/name. A finished pod (Succeeded or Failed) doesn't count. Neither
// does a terminating one, or every rollout would look degraded until the old
// pods are gone. Unlike in EndpointSlices, a pod without an IP yet counts, so
// pods that can't be scheduled show as not ready.
//
// Each Service is filed under one pair of its selector, so a pod is only
// compared with Services that share one of its labels.
func CountServicePods(services, pods []runtime.Object) map[string]ServicePodCount {
	type candidate struct {
		selector labels.Selector
		count    *ServicePodCount
	}
	type labelPair struct{ namespace, key, value string }
	byPair := map[labelPair][]candidate{}
	byService := make(map[string]*ServicePodCount, len(services))
	for _, obj := range services {
		svc, ok := obj.(*corev1.Service)
		if !ok || !serviceSelectsPods(svc) {
			continue
		}
		count := &ServicePodCount{}
		byService[svc.Namespace+"/"+svc.Name] = count
		pair := labelPair{namespace: svc.Namespace}
		for key, value := range svc.Spec.Selector {
			if pair.key == "" || key < pair.key {
				pair.key, pair.value = key, value
			}
		}
		byPair[pair] = append(byPair[pair], candidate{labels.SelectorFromSet(svc.Spec.Selector), count})
	}
	for _, obj := range pods {
		pod, ok := obj.(*corev1.Pod)
		if !ok || pod.Status.Phase == corev1.PodSucceeded || pod.Status.Phase == corev1.PodFailed {
			continue
		}
		ready := isPodReadyForProblem(pod)
		for key, value := range pod.Labels {
			for _, c := range byPair[labelPair{pod.Namespace, key, value}] {
				if !c.selector.Matches(labels.Set(pod.Labels)) {
					continue
				}
				if pod.DeletionTimestamp != nil {
					c.count.Terminating++
					continue
				}
				c.count.Total++
				if ready {
					c.count.Ready++
				}
			}
		}
	}
	out := make(map[string]ServicePodCount, len(byService))
	for key, count := range byService {
		out[key] = *count
	}
	return out
}

func serviceSelectsPods(svc *corev1.Service) bool {
	return svc.Spec.Type != corev1.ServiceTypeExternalName && len(svc.Spec.Selector) > 0
}

// ServicePodNamespaces lists the namespaces of the Services CountServicePods
// needs pods for.
func ServicePodNamespaces(services []runtime.Object) []string {
	seen := map[string]bool{}
	out := []string{}
	for _, obj := range services {
		if svc, ok := obj.(*corev1.Service); ok && serviceSelectsPods(svc) && !seen[svc.Namespace] {
			seen[svc.Namespace] = true
			out = append(out, svc.Namespace)
		}
	}
	return out
}
