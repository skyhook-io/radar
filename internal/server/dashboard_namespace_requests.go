package server

import (
	"net/http"
	"slices"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	"k8s.io/apimachinery/pkg/labels"
	resourcehelper "k8s.io/component-helpers/resource"

	"github.com/skyhook-io/radar/internal/capacity"
	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/pkg/k8score"
)

// DashboardNamespaceRequests sums what the caller's Pods ask for. It is sent
// only to a caller who can't list Nodes, for whom node pools and cluster usage
// are unknown, so Home can show the share of the cluster they can see.
type DashboardNamespaceRequests struct {
	// Namespaces whose Pods were summed, and the non-terminal Pods in them.
	Namespaces int `json:"namespaces"`
	Pods       int `json:"pods"`
	// Effective Pod requests and limits, as the scheduler counts them.
	CPURequestMillis   int64 `json:"cpuRequestMillis"`
	MemoryRequestBytes int64 `json:"memoryRequestBytes"`
	CPULimitMillis     int64 `json:"cpuLimitMillis"`
	MemoryLimitBytes   int64 `json:"memoryLimitBytes"`
	// PodsWithoutRequests request neither CPU nor memory, so the scheduler
	// places them as if they used nothing.
	PodsWithoutRequests int `json:"podsWithoutRequests"`
	// PodsWithoutLimits leave CPU or memory unlimited in some container; the
	// limit totals are then a lower bound.
	PodsWithoutLimits int `json:"podsWithoutLimits"`
	// Partial: Pods in some namespaces of the scope weren't read, so every
	// figure here may be short.
	Partial bool `json:"partial,omitempty"`
	// Quota is nil when ResourceQuotas couldn't be read in every summed namespace.
	Quota *DashboardQuotaUse `json:"quota,omitempty"`
}

// DashboardQuotaUse adds up the ResourceQuotas that cap CPU or memory
// requests in the summed namespaces, as their status reports.
type DashboardQuotaUse struct {
	// Namespaces with at least one such quota; zero means nothing caps them.
	Namespaces int `json:"namespaces"`
	// Hard and used over the namespaces that cap that resource; zero hard
	// means none caps it.
	CPUHardMillis   int64 `json:"cpuHardMillis"`
	CPUUsedMillis   int64 `json:"cpuUsedMillis"`
	MemoryHardBytes int64 `json:"memoryHardBytes"`
	MemoryUsedBytes int64 `json:"memoryUsedBytes"`
}

// getDashboardNamespaceRequests returns nil while the Pods in scope are still
// loading or none can be read.
func (s *Server) getDashboardNamespaceRequests(r *http.Request, cache *k8s.ResourceCache, namespaces, podNamespaces []string) *DashboardNamespaceRequests {
	podLister := cache.Pods()
	if podLister == nil {
		return nil
	}
	read := cache.AssessKindRead(k8score.Pods, podNamespaces)
	if read.Readiness == k8s.KindUnavailable || read.TargetReadiness() == k8s.KindPending {
		return nil
	}
	// Nothing read is no figure at all, not an empty one.
	if (read.Read == nil && read.Readiness != k8s.KindReady) || (read.Read != nil && len(read.Read) == 0) {
		return nil
	}
	target := podNamespaces
	if read.Read != nil {
		target = read.Read
	}
	var pods []*corev1.Pod
	if target == nil {
		pods, _ = podLister.List(labels.Everything())
	} else {
		for _, ns := range target {
			nsPods, _ := podLister.Pods(ns).List(labels.Everything())
			pods = append(pods, nsPods...)
		}
	}
	out, withPods := sumNamespaceRequests(pods)
	if target != nil {
		out.Namespaces = len(target)
	} else {
		// Read cluster-wide, the namespaces are the ones holding Pods; quotas
		// are summed over those same namespaces.
		target = withPods
	}
	out.Partial = podsPartialRead(cache, namespaces, podNamespaces) || !read.Complete
	out.Quota = s.dashboardQuotaUse(r, cache, target)
	return out
}

func sumNamespaceRequests(pods []*corev1.Pod) (*DashboardNamespaceRequests, []string) {
	out := &DashboardNamespaceRequests{}
	seen := map[string]bool{}
	for _, pod := range pods {
		if pod == nil || pod.Status.Phase == corev1.PodSucceeded || pod.Status.Phase == corev1.PodFailed {
			continue
		}
		out.Pods++
		seen[pod.Namespace] = true
		requests := capacity.EffectivePodRequests(pod)
		cpu, mem := requests[corev1.ResourceCPU], requests[corev1.ResourceMemory]
		out.CPURequestMillis += cpu.MilliValue()
		out.MemoryRequestBytes += mem.Value()
		if cpu.IsZero() && mem.IsZero() {
			out.PodsWithoutRequests++
		}
		limits := resourcehelper.PodLimits(pod, resourcehelper.PodResourcesOptions{})
		cpuLimit, memLimit := limits[corev1.ResourceCPU], limits[corev1.ResourceMemory]
		out.CPULimitMillis += cpuLimit.MilliValue()
		out.MemoryLimitBytes += memLimit.Value()
		if !everyContainerLimits(pod) {
			out.PodsWithoutLimits++
		}
	}
	out.Namespaces = len(seen)
	withPods := make([]string, 0, len(seen))
	for ns := range seen {
		withPods = append(withPods, ns)
	}
	slices.Sort(withPods)
	return out, withPods
}

func everyContainerLimits(pod *corev1.Pod) bool {
	if l := pod.Spec.Resources; l != nil && !l.Limits.Cpu().IsZero() && !l.Limits.Memory().IsZero() {
		return true
	}
	// An init container's limit counts too: the Pod's limit is the larger of
	// its init containers' and the sum of the rest.
	for _, cs := range [][]corev1.Container{pod.Spec.InitContainers, pod.Spec.Containers} {
		for _, c := range cs {
			if c.Resources.Limits.Cpu().IsZero() || c.Resources.Limits.Memory().IsZero() {
				return false
			}
		}
	}
	return true
}

// dashboardQuotaUse reads quotas only where the caller may list them, and
// answers nil unless that covers every namespace summed.
func (s *Server) dashboardQuotaUse(r *http.Request, cache *k8s.ResourceCache, namespaces []string) *DashboardQuotaUse {
	lister := cache.ResourceQuotas()
	if lister == nil || (namespaces != nil && len(namespaces) == 0) {
		return nil
	}
	read := cache.AssessKindRead(k8score.ResourceQuotas, namespaces)
	if read.Readiness == k8s.KindUnavailable || read.TargetReadiness() != k8s.KindReady || !read.Complete {
		return nil
	}
	var quotas []*corev1.ResourceQuota
	if namespaces == nil {
		if !s.canRead(r, "", "resourcequotas", "", "list") {
			return nil
		}
		quotas, _ = lister.List(labels.Everything())
	} else {
		// One cluster-wide check spares a review per namespace.
		if !s.canRead(r, "", "resourcequotas", "", "list") {
			allowed, _ := s.filterNamespacesByCanReadDecision(r, "", "resourcequotas", "list", namespaces)
			if len(allowed) < len(namespaces) {
				return nil
			}
		}
		for _, ns := range namespaces {
			nsQuotas, _ := lister.ResourceQuotas(ns).List(labels.Everything())
			quotas = append(quotas, nsQuotas...)
		}
	}
	return sumQuotaUse(quotas)
}

// sumQuotaUse takes, per namespace and resource, the tightest quota: when
// several cap the same requests, the smallest hard limit is the one that binds.
func sumQuotaUse(quotas []*corev1.ResourceQuota) *DashboardQuotaUse {
	type cap struct{ hard, used resource.Quantity }
	cpu, mem := map[string]cap{}, map[string]cap{}
	tighten := func(by map[string]cap, ns string, hard, used resource.Quantity) {
		if cur, ok := by[ns]; !ok || hard.Cmp(cur.hard) < 0 {
			by[ns] = cap{hard, used}
		}
	}
	for _, q := range quotas {
		// A scoped quota caps only some Pods (by priority class, QoS or
		// lifetime), so it isn't the namespace's cap.
		if len(q.Spec.Scopes) > 0 || q.Spec.ScopeSelector != nil {
			continue
		}
		if h, u, ok := quotaRequest(q, corev1.ResourceRequestsCPU, corev1.ResourceCPU); ok {
			tighten(cpu, q.Namespace, h, u)
		}
		if h, u, ok := quotaRequest(q, corev1.ResourceRequestsMemory, corev1.ResourceMemory); ok {
			tighten(mem, q.Namespace, h, u)
		}
	}
	out := &DashboardQuotaUse{}
	capped := map[string]bool{}
	for ns, c := range cpu {
		out.CPUHardMillis += c.hard.MilliValue()
		out.CPUUsedMillis += c.used.MilliValue()
		capped[ns] = true
	}
	for ns, c := range mem {
		out.MemoryHardBytes += c.hard.Value()
		out.MemoryUsedBytes += c.used.Value()
		capped[ns] = true
	}
	out.Namespaces = len(capped)
	return out
}

// quotaRequest reads a quota's cap on requests of one resource, which a
// quota may spell either way.
func quotaRequest(q *corev1.ResourceQuota, names ...corev1.ResourceName) (hard, used resource.Quantity, ok bool) {
	for _, name := range names {
		if h, found := q.Status.Hard[name]; found {
			return h, q.Status.Used[name], true
		}
	}
	return hard, used, false
}
