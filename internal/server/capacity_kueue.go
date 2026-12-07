package server

import (
	"maps"
	"net/http"
	"slices"
	"sync/atomic"

	capacitymodel "github.com/skyhook-io/radar/internal/capacity"
	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/internal/readplan"
	"github.com/skyhook-io/radar/pkg/capacityapi"
	"github.com/skyhook-io/radar/pkg/k8score"
	"github.com/skyhook-io/radar/pkg/readreason"
	"github.com/skyhook-io/radar/pkg/resourceapi"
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
		cov := localQueues.coverage
		input.LocalQueuesCoverage = &cov
		input.LocalQueues = capacityLocalQueueMap(localQueues)
	}
	if wlFailure == nil {
		input.SubmissionUnresolved = submissionUnresolved(workloads, localQueues, lqFailure != nil)
	}

	podCoverage := result.meta.Coverage[capacityapi.CoveragePods]
	if result.snapshot != nil && capacityCoverageObserved(podCoverage) {
		input.PodsObserved = true
		input.PodsExact = podCoverage.Status == capacityapi.CoverageAvailable && podCoverage.Scope == capacityapi.CoverageScopeCluster
		input.Pods = result.snapshot.Pods
		input.ResolvePodOwner = result.snapshot.ResolvePodOwner
	}

	overview := capacitymodel.BuildKueueAdmissionOverview(input)
	return &overview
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
// caller, reusing Kueue's per-namespace authorization budget and resourceapi
// coverage contract.
func (s *Server) readKueueAll(
	r *http.Request,
	h kueueQueueHandles,
	budget *atomic.Int32,
	target listTarget,
	selectionCode readreason.Code,
	kind, resource string,
) (kueueKindRead, *kueueReadFailure) {
	fail := func(t listTarget, err *resourceReadFailure) (kueueKindRead, *kueueReadFailure) {
		return kueueKindRead{}, &kueueReadFailure{err: err, target: t}
	}
	if selectionCode == readreason.UserPermissionCheckFailed {
		return fail(target, readFailuref(selectionCode, "Radar could not determine your namespace access; retry when the permission check is available"))
	}
	authorized, target, failure := s.kueueListAccess(r, h.cache, budget, target, resource)
	if failure != nil {
		return fail(target, failure)
	}
	gvr, found := h.discovery.GetGVRWithGroup(kind, kueueGroup)
	if !found {
		if h.discovery.GroupHadPartialDiscovery(kueueGroup) {
			return fail(target, dynamicPlanFailure(resource, readreason.KindSyncPending))
		}
		return fail(target, readFailuref(readreason.KindUnknown, "%s are not served by this cluster", resource))
	}

	var warm []string
	if target.explicit {
		warm = authorized
	}
	starting := warmKueueKind(r.Context(), h.dynamic, gvr, warm)

	inventory := readplan.ForInventory(readplan.Dynamic(h.dynamic, gvr, authorized, false), authorized, target.explicit, false)
	gaps := inventoryGaps(inventory)
	if starting {
		for i := range gaps {
			if gaps[i].Code == readreason.RadarKindNotCollected {
				gaps[i].Code = readreason.KindSyncPending
			}
		}
	}
	if inventory.Collection != nil && len(inventory.Collection.Namespaces) > 0 {
		target = target.narrowedByCollection(inventory.Collection.Namespaces, inventory.Collection.Outside)
	}
	if !inventory.CanReadTarget {
		return fail(target, kueueReadGapsFailure(resource, gaps))
	}

	out := kueueKindRead{gvr: gvr, all: inventory.All}
	if inventory.All {
		objs, code := readKueueListChecked(h.dynamic, gvr, "")
		if code != "" {
			return fail(target, kueueReadGapsFailure(resource, append(gaps, resourceapi.Gap{Code: code})))
		}
		out.objects = objs
	} else {
		out.read = make(map[string]bool, len(inventory.Namespaces))
		wanted := make(map[string]bool, len(inventory.Namespaces))
		for _, ns := range inventory.Namespaces {
			wanted[ns] = true
		}
		var clusterObjs []*unstructured.Unstructured
		readClusterWide := false
		if _, clusterWide := h.dynamic.ReadSource(gvr, ""); clusterWide {
			var code readreason.Code
			clusterObjs, code = readKueueListChecked(h.dynamic, gvr, "")
			readClusterWide = code == ""
		}
		if readClusterWide {
			for _, u := range clusterObjs {
				if wanted[u.GetNamespace()] {
					out.objects = append(out.objects, u)
				}
			}
			out.read = wanted
		} else {
			unread := map[readreason.Code][]string{}
			for _, ns := range inventory.Namespaces {
				objs, code := readKueueListChecked(h.dynamic, gvr, ns)
				if code != "" {
					unread[code] = append(unread[code], ns)
					continue
				}
				out.read[ns] = true
				out.objects = append(out.objects, objs...)
			}
			for _, code := range slices.Sorted(maps.Keys(unread)) {
				gaps = append(gaps, gapOf(code, unread[code]))
			}
		}
		if len(out.read) == 0 {
			return fail(target, kueueReadGapsFailure(resource, gaps))
		}
	}
	var read []string
	if !out.all {
		read = out.namespaces()
	}
	out.unread = map[string]readreason.Code{}
	for _, gap := range slices.Concat(target.gaps, gaps) {
		if gap.Namespaces != nil {
			for _, ns := range gap.Namespaces.Names {
				out.unread[ns] = gap.Code
			}
		}
	}
	out.coverage = target.coverage(read, gaps)
	return out, nil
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
