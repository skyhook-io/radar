package server

import (
	"context"
	"fmt"
	"net/http"
	"time"

	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/pkg/health"
	"github.com/skyhook-io/radar/pkg/issuesapi"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
)

// issueRecoveryEvidence describes a positive observation of the requested
// symptom. The consumer still checks whether the original detector fires,
// whether its sources were visible, and whether this is the original target.
type issueRecoveryEvidence struct {
	CreatedAt time.Time `json:"createdAt"`
	Summary   string    `json:"summary"`
}

func (s *Server) positiveIssueEvidence(r *http.Request, read resourceIssuesRead, category issuesapi.Category) *issueRecoveryEvidence {
	cache := read.subjectCache
	target := read.target
	gvr, ok := k8s.BuiltinGVR(read.kind, target.group)
	if !ok || cache == nil || !s.canRead(r, target.group, gvr.Resource, target.namespace, "get") {
		return nil
	}
	obj, found := cache.CachedObject(gvr.Resource, target.namespace, target.name)
	meta, ok := obj.(metav1.Object)
	if !found || !ok || meta.GetUID() == "" || meta.GetResourceVersion() == "" || meta.GetCreationTimestamp().Time.IsZero() || meta.GetDeletionTimestamp() != nil {
		return nil
	}

	now := time.Now()
	var summary string
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
	defer cancel()
	switch o := obj.(type) {
	case *appsv1.Deployment, *appsv1.StatefulSet, *appsv1.DaemonSet:
		activity := health.WorkloadRollout(obj)
		switch category {
		case issuesapi.CategoryRolloutStalled, issuesapi.CategoryWorkloadDegraded:
			if allReplicasCurrent(obj, activity) && activity.Phase == health.RolloutIdle && activity.Ready == activity.Desired && activity.Available == activity.Desired {
				if sts, ok := obj.(*appsv1.StatefulSet); !ok || sts.Status.AvailableReplicas == activity.Desired {
					summary = fmt.Sprintf("All %d requested replicas are updated and available.", activity.Desired)
					if activity.Desired == 1 {
						summary = "The requested replica is updated and available."
					}
				}
			}
		default:
			if !podRecoveryCategory(category) || !allReplicasCurrent(obj, activity) || !s.canRead(r, "", "pods", target.namespace, "list") {
				return nil
			}
			if read.kind == "Deployment" && !s.canRead(r, "apps", "replicasets", target.namespace, "list") {
				return nil
			}
			selector, err := k8s.GetWorkloadSelector(cache, gvr.Resource, target.namespace, target.name)
			if err != nil || selector == nil {
				return nil
			}
			labels, err := metav1.LabelSelectorAsSelector(selector)
			if err != nil || labels.Empty() {
				return nil
			}
			pods, truncated, err := k8s.WorkloadPodsWithOptions(cache, read.kind, target.namespace, target.name, k8s.WorkloadPodOptions{
				OwnerGroup: target.group, OwnerUID: meta.GetUID(), Selector: labels, MaxCandidates: int(activity.Desired), ExcludeTerminal: true,
			})
			if err != nil || truncated || int64(len(pods)) != int64(activity.Desired) {
				return nil
			}
			summary = observedPods(pods, category, now)
			if summary != "" {
				client := s.getClientForRequest(r)
				if client == nil {
					return nil
				}
				live, err := client.CoreV1().Pods(target.namespace).List(ctx, metav1.ListOptions{LabelSelector: labels.String(), FieldSelector: "status.phase!=Failed,status.phase!=Succeeded", Limit: int64(activity.Desired) + 1})
				if err != nil || !sameObservedPods(pods, live) {
					return nil
				}
			}
		}
	case *corev1.Pod:
		summary = observedPods([]*corev1.Pod{o}, category, now)
	default:
		summary = observedResource(obj, category)
	}
	if summary == "" {
		return nil
	}

	// A warm informer can be behind a deletion or a newer status. Confirm
	// the exact resource version before reporting cached positive evidence.
	dyn := s.getDynamicClientForRequest(r)
	if dyn == nil {
		return nil
	}
	live, err := dyn.Resource(gvr).Namespace(target.namespace).Get(ctx, target.name, metav1.GetOptions{})
	if err != nil || live.GetUID() != meta.GetUID() || live.GetResourceVersion() != meta.GetResourceVersion() || live.GetDeletionTimestamp() != nil {
		return nil
	}
	return &issueRecoveryEvidence{CreatedAt: meta.GetCreationTimestamp().Time, Summary: summary}
}

// The selector list is read as the caller. Require an exact match with the
// UID-owned cache observations. Overlapping selectors or a concurrent change
// leave this poll inconclusive rather than attributing a sibling Pod's health.
func sameObservedPods(cached []*corev1.Pod, live *corev1.PodList) bool {
	if live == nil || live.Continue != "" || len(live.Items) != len(cached) {
		return false
	}
	expected := make(map[types.UID]string, len(cached))
	for _, pod := range cached {
		if pod == nil || pod.UID == "" || pod.ResourceVersion == "" {
			return false
		}
		expected[pod.UID] = pod.ResourceVersion
	}
	for _, pod := range live.Items {
		if rv, found := expected[pod.UID]; !found || rv != pod.ResourceVersion {
			return false
		}
		delete(expected, pod.UID)
	}
	return len(expected) == 0
}

func allReplicasCurrent(obj any, rollout health.WorkloadRolloutActivity) bool {
	if rollout.Desired <= 0 || rollout.Updated != rollout.Desired {
		return false
	}
	switch w := obj.(type) {
	case *appsv1.Deployment:
		return w.Generation > 0 && w.Status.ObservedGeneration == w.Generation && w.Status.Replicas == rollout.Desired
	case *appsv1.DaemonSet:
		return w.Generation > 0 && w.Status.ObservedGeneration == w.Generation && w.Status.NumberMisscheduled == 0 && w.Status.CurrentNumberScheduled == rollout.Desired
	case *appsv1.StatefulSet:
		return w.Generation > 0 && w.Status.ObservedGeneration == w.Generation && w.Status.Replicas == rollout.Desired && w.Status.CurrentRevision != "" && w.Status.UpdateRevision == w.Status.CurrentRevision
	}
	return false
}

func podRecoveryCategory(category issuesapi.Category) bool {
	switch category {
	case issuesapi.CategoryUnschedulable, issuesapi.CategoryReadinessFailed, issuesapi.CategoryImagePullFailed, issuesapi.CategoryContainerWaiting, issuesapi.CategoryInitContainerFailed,
		issuesapi.CategoryCrashLoop, issuesapi.CategoryOOMKilled, issuesapi.CategoryHighRestart, issuesapi.CategoryLivenessProbeFail:
		return true
	}
	return false
}

func observedPods(pods []*corev1.Pod, category issuesapi.Category, now time.Time) string {
	if len(pods) == 0 || !podRecoveryCategory(category) {
		return ""
	}
	scheduled := category == issuesapi.CategoryUnschedulable
	stability := category == issuesapi.CategoryCrashLoop || category == issuesapi.CategoryOOMKilled || category == issuesapi.CategoryHighRestart || category == issuesapi.CategoryLivenessProbeFail
	for _, p := range pods {
		if p == nil || p.DeletionTimestamp != nil || p.Status.Phase == corev1.PodFailed || p.Status.Phase == corev1.PodSucceeded {
			return ""
		}
		condition := corev1.PodReady
		if scheduled {
			condition = corev1.PodScheduled
			if p.Spec.NodeName == "" {
				return ""
			}
		} else if p.Status.Phase != corev1.PodRunning {
			return ""
		}
		observed := false
		for _, c := range p.Status.Conditions {
			if c.Type == condition && c.Status == corev1.ConditionTrue {
				observed = true
			}
		}
		if !observed || stability && !health.PodContainersStable(p, now) {
			return ""
		}
	}
	subject, verb := fmt.Sprintf("All %d pods", len(pods)), "are"
	if len(pods) == 1 {
		subject, verb = "The pod", "is"
	}
	if scheduled {
		return subject + " " + verb + " scheduled."
	}
	if stability {
		return subject + " " + verb + " Ready. Containers have been running for at least five minutes."
	}
	return subject + " " + verb + " running and Ready."
}

func observedResource(obj any, category issuesapi.Category) string {
	switch r := obj.(type) {
	case *corev1.PersistentVolumeClaim:
		if (category == issuesapi.CategoryPVCPending || category == issuesapi.CategoryPVCLost) && r.Status.Phase == corev1.ClaimBound && r.Spec.VolumeName != "" {
			return "The claim is bound to a persistent volume."
		}
	case *corev1.Node:
		if category != issuesapi.CategoryNodeNotReady {
			return ""
		}
		// These conditions share one detector category. Every one needs an
		// explicit healthy value to clear an occurrence without its reason.
		want := map[corev1.NodeConditionType]corev1.ConditionStatus{
			corev1.NodeReady: corev1.ConditionTrue, corev1.NodeMemoryPressure: corev1.ConditionFalse,
			corev1.NodeDiskPressure: corev1.ConditionFalse, corev1.NodePIDPressure: corev1.ConditionFalse,
			corev1.NodeNetworkUnavailable: corev1.ConditionFalse,
		}
		for _, c := range r.Status.Conditions {
			if expected, known := want[c.Type]; known {
				if c.Status != expected {
					return ""
				}
				delete(want, c.Type)
			}
		}
		if len(want) == 0 {
			return "The node is Ready. Its pressure and network conditions are clear."
		}
	case *corev1.Service:
		if category == issuesapi.CategoryLoadBalancerPending && r.Spec.Type == corev1.ServiceTypeLoadBalancer {
			for _, i := range r.Status.LoadBalancer.Ingress {
				if i.IP != "" || i.Hostname != "" {
					return "The service has an assigned load balancer address."
				}
			}
		}

	}
	return ""
}
