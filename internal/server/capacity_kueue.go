package server

import (
	"net/http"
	"sync/atomic"

	capacitymodel "github.com/skyhook-io/radar/internal/capacity"
	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/internal/readplan"
	"github.com/skyhook-io/radar/pkg/capacityapi"
	"github.com/skyhook-io/radar/pkg/k8score"
	"github.com/skyhook-io/radar/pkg/readreason"
	"github.com/skyhook-io/radar/pkg/resourceid"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

// attachCapacityKueue attaches Kueue admission visibility to a Capacity
// Overview response when Kueue Workloads are discovered on the cluster (or
// Kueue group discovery was partial). On non-Kueue clusters it leaves
// KueueAdmission nil so there is zero noise.
func (s *Server) attachCapacityKueue(r *http.Request, result capacityLoadResult, response *capacityapi.OverviewResponse) {
	response.KueueAdmission = s.loadCapacityKueueAdmission(r, result)
}

func (s *Server) loadCapacityKueueAdmission(r *http.Request, result capacityLoadResult) *capacityapi.KueueAdmissionOverview {
	discovery := result.identity.discovery
	dynamic := result.identity.dynamic
	cache := result.identity.resource
	if discovery == nil || dynamic == nil || cache == nil {
		return nil
	}
	if _, found := discovery.GetGVRWithGroup("Workload", kueueGroup); !found {
		if discovery.GroupHadPartialDiscovery(kueueGroup) {
			target, _ := s.namespaceListTarget(r, cache, parseNamespaces(r.URL.Query()))
			body, _ := readErrorBody("workloads", dynamicPlanFailure("workloads", readreason.KindSyncPending), &target)
			overview := capacityapi.NewKueueAdmissionOverview()
			overview.WorkloadsError = &body
			return &overview
		}
		return nil
	}

	h := kueueQueueHandles{
		conn:      k8s.BoundOrCurrent(r.Context()),
		operation: k8s.OperationContext(),
		cache:     cache,
		dynamic:   dynamic,
		discovery: discovery,
	}
	target, code := s.namespaceListTarget(r, cache, parseNamespaces(r.URL.Query()))

	workloads, wlFailure := s.readKueueAll(r, h, newKueueAccessBudget(2), target, code, "Workload", "workloads")
	localQueues, lqFailure := s.readKueueAll(r, h, newKueueAccessBudget(2), target, code, "LocalQueue", "localqueues")

	input := capacitymodel.KueueAdmissionInput{
		GeneratedAt: result.meta.GeneratedAt,
	}
	if wlFailure != nil {
		body, _ := readErrorBody("workloads", wlFailure.err, &wlFailure.target)
		input.WorkloadsError = &body
	} else {
		cov := workloads.coverage
		input.WorkloadsCoverage = &cov
		input.Workloads = workloads.objects
	}

	if lqFailure != nil {
		body, _ := readErrorBody("localqueues", lqFailure.err, &lqFailure.target)
		input.LocalQueuesError = &body
	} else {
		input.LocalQueues = capacityLocalQueueMap(localQueues)
	}
	if wlFailure == nil {
		input.SubmissionUnresolved = submissionUnresolved(workloads, localQueues, lqFailure != nil)
	}

	podCoverage := result.meta.Coverage[capacityapi.CoveragePods]
	if wlFailure == nil && result.snapshot != nil && capacityCoverageObserved(podCoverage) {
		input.PodsObserved = true
		input.PodsExact = podCoverage.Status == capacityapi.CoverageAvailable && podCoverage.Scope == capacityapi.CoverageScopeCluster
		input.Pods = result.snapshot.Pods
		resolveOwner, ownersPartial := s.kueuePodTopOwnerResolver(r, cache, result.snapshot.Pods)
		input.ResolvePodOwner = resolveOwner
		input.PodOwnersPartial = ownersPartial
	}

	overview := capacitymodel.BuildKueueAdmissionOverview(input)
	return &overview
}

// loadCapacityKueueDemandSummary builds the slim count-only Kueue summary for
// Capacity Demand without reading LocalQueues or walking Pod owner chains.
func (s *Server) loadCapacityKueueDemandSummary(r *http.Request, result capacityLoadResult) *capacityapi.KueueAdmissionDemandSummary {
	discovery := result.identity.discovery
	dynamic := result.identity.dynamic
	cache := result.identity.resource
	if discovery == nil || dynamic == nil || cache == nil {
		return nil
	}
	if _, found := discovery.GetGVRWithGroup("Workload", kueueGroup); !found {
		if discovery.GroupHadPartialDiscovery(kueueGroup) {
			target, _ := s.namespaceListTarget(r, cache, parseNamespaces(r.URL.Query()))
			body, _ := readErrorBody("workloads", dynamicPlanFailure("workloads", readreason.KindSyncPending), &target)
			return &capacityapi.KueueAdmissionDemandSummary{WorkloadsError: &body}
		}
		return nil
	}

	h := kueueQueueHandles{
		conn:      k8s.BoundOrCurrent(r.Context()),
		operation: k8s.OperationContext(),
		cache:     cache,
		dynamic:   dynamic,
		discovery: discovery,
	}
	target, code := s.namespaceListTarget(r, cache, parseNamespaces(r.URL.Query()))
	workloads, wlFailure := s.readKueueAll(r, h, newKueueAccessBudget(2), target, code, "Workload", "workloads")

	input := capacitymodel.KueueAdmissionInput{
		GeneratedAt: result.meta.GeneratedAt,
	}
	if wlFailure != nil {
		body, _ := readErrorBody("workloads", wlFailure.err, &wlFailure.target)
		input.WorkloadsError = &body
	} else {
		cov := workloads.coverage
		input.WorkloadsCoverage = &cov
		input.Workloads = workloads.objects
	}

	summary := capacitymodel.BuildKueueAdmissionDemandSummary(input)
	return &summary
}

// kueuePodTopOwnerResolver walks Pod -> ReplicaSet/Job -> top controller owner
// only for candidate pending Pods and verifies each intermediate object's UID
// against the Pod's controller OwnerReference UID so a recreated Job or
// ReplicaSet with the same name never links across generations. The second
// return value reports whether the ownership chain reached a proven terminal
// controller (false for unfollowed CRD hops like RayCluster->RayJob or
// JobSet->TrainJob, or RBAC/cache gaps).
func (s *Server) kueuePodTopOwnerResolver(r *http.Request, cache *k8s.ResourceCache, pods []*corev1.Pod) (func(*corev1.Pod) (*capacitymodel.KueuePodOwner, bool), bool) {
	if cache == nil || len(pods) == 0 {
		return nil, false
	}
	var pending []*corev1.Pod
	for _, pod := range pods {
		if capacitymodel.IsCapacityPendingPod(pod) {
			pending = append(pending, pod)
		}
	}
	if len(pending) == 0 {
		return nil, false
	}
	allowedByPod, partial := capacityOwnerResolutionPermissions(pending, func(group, resource, namespace string) bool {
		return s.canRead(r, group, resource, namespace, "list") && cache.AssessKindRead(resource, []string{namespace}).Complete
	})
	resolver := func(pod *corev1.Pod) (*capacitymodel.KueuePodOwner, bool) {
		ref := podControllerOwnerRef(pod.OwnerReferences)
		if ref == nil {
			return nil, true
		}
		refGroup := resourceid.GroupFromAPIVersion(ref.APIVersion)
		switch {
		case (refGroup == "apps" && (ref.Kind == "StatefulSet" || ref.Kind == "DaemonSet" || ref.Kind == "Deployment")) ||
			(refGroup == "" && ref.Kind == "ReplicationController"):
			// Known terminal core controllers: step 2 already checked them directly.
			return nil, true
		case refGroup == "apps" && ref.Kind == "ReplicaSet":
			allowed, needsResolution := allowedByPod[pod]
			if !needsResolution || !allowed {
				return nil, false
			}
			rsl := cache.ReplicaSets()
			if rsl == nil {
				return nil, false
			}
			rs, err := rsl.ReplicaSets(pod.Namespace).Get(ref.Name)
			if err != nil || rs == nil {
				return nil, false
			}
			if ref.UID != "" && rs.UID != "" && rs.UID != ref.UID {
				return nil, false
			}
			top := podControllerOwnerRef(rs.OwnerReferences)
			if top == nil {
				return nil, true
			}
			topGroup := resourceid.GroupFromAPIVersion(top.APIVersion)
			return &capacitymodel.KueuePodOwner{
				Group:     topGroup,
				Kind:      top.Kind,
				Namespace: pod.Namespace,
				Name:      top.Name,
				UID:       top.UID,
			}, isTerminalCoreController(topGroup, top.Kind)
		case refGroup == "batch" && ref.Kind == "Job":
			allowed, needsResolution := allowedByPod[pod]
			if !needsResolution || !allowed {
				return nil, false
			}
			jl := cache.Jobs()
			if jl == nil {
				return nil, false
			}
			job, err := jl.Jobs(pod.Namespace).Get(ref.Name)
			if err != nil || job == nil {
				return nil, false
			}
			if ref.UID != "" && job.UID != "" && job.UID != ref.UID {
				return nil, false
			}
			top := podControllerOwnerRef(job.OwnerReferences)
			if top == nil {
				return nil, true
			}
			topGroup := resourceid.GroupFromAPIVersion(top.APIVersion)
			return &capacitymodel.KueuePodOwner{
				Group:     topGroup,
				Kind:      top.Kind,
				Namespace: pod.Namespace,
				Name:      top.Name,
				UID:       top.UID,
			}, isTerminalCoreController(topGroup, top.Kind)
		default:
			// Unfollowed CRD controller (e.g. RayCluster -> RayJob): step 2
			// already checked direct ownership, but higher ancestors were not walked.
			return nil, false
		}
	}
	return resolver, partial
}

func isTerminalCoreController(group, kind string) bool {
	return (group == "apps" && (kind == "Deployment" || kind == "StatefulSet" || kind == "DaemonSet")) ||
		(group == "batch" && kind == "CronJob")
}

func podControllerOwnerRef(refs []metav1.OwnerReference) *metav1.OwnerReference {
	for i := range refs {
		if refs[i].Controller != nil && *refs[i].Controller {
			return &refs[i]
		}
	}
	return nil
}

type capacityLocalQueues struct {
	byKey map[string]*unstructured.Unstructured
	read  func(namespace string) bool
}

func (l capacityLocalQueues) Get(namespace, name string) (*unstructured.Unstructured, bool) {
	if !l.read(namespace) {
		return nil, false
	}
	return l.byKey[namespace+"/"+name], true
}

func capacityLocalQueueMap(read kueueKindRead) capacityLocalQueues {
	byKey := make(map[string]*unstructured.Unstructured, len(read.objects))
	for _, lq := range read.objects {
		if lq != nil {
			byKey[lq.GetNamespace()+"/"+lq.GetName()] = lq
		}
	}
	return capacityLocalQueues{byKey: byKey, read: read.covers}
}

// readKueueAll reads every object of a namespaced Kueue kind in target for the
// caller, sharing readKueueKind's authorization budget and coverage contract.
func (s *Server) readKueueAll(
	r *http.Request,
	h kueueQueueHandles,
	budget *atomic.Int32,
	target listTarget,
	selectionCode readreason.Code,
	kind, resource string,
) (kueueKindRead, *kueueReadFailure) {
	return s.readKueueKind(r, h, budget, target, selectionCode, kind, resource, func(gvr schema.GroupVersionResource, namespace string) ([]*unstructured.Unstructured, readreason.Code) {
		return readKueueListChecked(h.dynamic, gvr, namespace)
	})
}

func readKueueListChecked(dc *k8s.DynamicResourceCache, gvr schema.GroupVersionResource, namespace string) ([]*unstructured.Unstructured, readreason.Code) {
	for range 2 {
		objs, authoritative, err := k8score.ReadWithSourceCheck(dc.DynamicResourceCache, gvr, namespace, func() ([]*unstructured.Unstructured, error) {
			return dc.ListReadOnly(gvr, namespace)
		})
		if err == nil && authoritative {
			return objs, ""
		}
	}
	var target []string
	if namespace != "" {
		target = []string{namespace}
	}
	for _, part := range readplan.Dynamic(dc, gvr, target, false).Partitions {
		if part.Verdict.State != readplan.Readable {
			return nil, part.Verdict.Code
		}
	}
	return nil, readreason.ReadError
}
