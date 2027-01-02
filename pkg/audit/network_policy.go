package audit

import (
	"fmt"

	appsv1 "k8s.io/api/apps/v1"
	networkingv1 "k8s.io/api/networking/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
)

// checkNetworkPolicyMissing reports Deployments, StatefulSets, and DaemonSets
// whose pod template labels are not selected by any Kubernetes NetworkPolicy
// in their namespace. hostNetwork workloads are skipped because NetworkPolicy
// does not govern their host-network traffic.
func checkNetworkPolicyMissing(
	tr *evalTracker,
	deployments []*appsv1.Deployment,
	statefulSets []*appsv1.StatefulSet,
	daemonSets []*appsv1.DaemonSet,
	networkPolicies []*networkingv1.NetworkPolicy,
	clusterWide bool,
	authoritativeNamespaces map[string]bool,
) []Finding {
	selectorsByNamespace := make(map[string][]labels.Selector)
	for _, policy := range networkPolicies {
		if policy == nil {
			continue
		}
		selector, err := metav1.LabelSelectorAsSelector(&policy.Spec.PodSelector)
		if err != nil {
			continue
		}
		selectorsByNamespace[policy.Namespace] = append(selectorsByNamespace[policy.Namespace], selector)
	}

	var findings []Finding
	check := func(kind, namespace, name string, hostNetwork bool, podLabels map[string]string) {
		if hostNetwork {
			return
		}
		if !clusterWide && !authoritativeNamespaces[namespace] {
			tr.skip("networkpolicies")
			return
		}
		tr.record("networkPolicyMissing", namespace)
		podLabelSet := labels.Set(podLabels)
		for _, selector := range selectorsByNamespace[namespace] {
			if selector.Matches(podLabelSet) {
				return
			}
		}
		findings = append(findings, Finding{
			Kind: kind, Namespace: namespace, Name: name,
			CheckID: "networkPolicyMissing", Category: CategorySecurity, Severity: SeverityWarning,
			Message: fmt.Sprintf("No NetworkPolicy in namespace %q selects the pod labels of %s %q", namespace, kind, name),
		})
	}

	for _, deployment := range deployments {
		if deployment == nil {
			continue
		}
		check("Deployment", deployment.Namespace, deployment.Name, deployment.Spec.Template.Spec.HostNetwork, deployment.Spec.Template.Labels)
	}
	for _, statefulSet := range statefulSets {
		if statefulSet == nil {
			continue
		}
		check("StatefulSet", statefulSet.Namespace, statefulSet.Name, statefulSet.Spec.Template.Spec.HostNetwork, statefulSet.Spec.Template.Labels)
	}
	for _, daemonSet := range daemonSets {
		if daemonSet == nil {
			continue
		}
		check("DaemonSet", daemonSet.Namespace, daemonSet.Name, daemonSet.Spec.Template.Spec.HostNetwork, daemonSet.Spec.Template.Labels)
	}
	return findings
}
