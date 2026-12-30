package server

import (
	"context"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/skyhook-io/radar/internal/auth"
	capacitymodel "github.com/skyhook-io/radar/internal/capacity"
	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/internal/readplan"
	"github.com/skyhook-io/radar/pkg/capacityapi"
	"github.com/skyhook-io/radar/pkg/k8score"
	"github.com/skyhook-io/radar/pkg/readreason"
	"github.com/skyhook-io/radar/pkg/resourceapi"
	"github.com/skyhook-io/radar/pkg/resourceid"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
)

// attachCapacityKueue attaches Kueue admission visibility to a Capacity
// Overview response when Kueue Workloads are discovered on the cluster (or
// Kueue group discovery was partial). On non-Kueue clusters it leaves
// KueueAdmission nil so there is zero noise.
func (s *Server) attachCapacityKueue(r *http.Request, result capacityLoadResult, response *capacityapi.OverviewResponse) {
	response.KueueAdmission = s.loadCapacityKueueAdmission(r, result)
	response.KueueFlavorCapacity = s.loadCapacityKueueFlavors(r, result)
}

func (s *Server) loadCapacityKueueFlavors(r *http.Request, result capacityLoadResult) *capacityapi.KueueFlavorCapacityOverview {
	discovery := result.identity.discovery
	dynamic := result.identity.dynamic
	cache := result.identity.resource
	if discovery == nil || dynamic == nil || cache == nil {
		return nil
	}
	cqGVR, cqFound := discovery.GetGVRWithGroup("ClusterQueue", kueueGroup)
	rfGVR, rfFound := discovery.GetGVRWithGroup("ResourceFlavor", kueueGroup)
	if !cqFound && !rfFound {
		if discovery.GroupHadPartialDiscovery(kueueGroup) {
			body, _ := readErrorBody("clusterqueues", dynamicPlanFailure("clusterqueues", readreason.KindSyncPending), nil)
			return &capacityapi.KueueFlavorCapacityOverview{
				ClusterQueuesError: &body,
				NodesCertainty:     capacityapi.CertaintyUnknown,
			}
		}
		return nil
	}

	input := capacitymodel.KueueFlavorCapacityInput{
		GeneratedAt: result.meta.GeneratedAt,
	}

	nodeCov := result.meta.Coverage[capacityapi.CoverageNodes]
	if result.snapshot != nil && capacityCoverageObserved(nodeCov) {
		input.Nodes = result.snapshot.Nodes
		if nodeCov.Status == capacityapi.CoverageAvailable && nodeCov.Scope == capacityapi.CoverageScopeCluster {
			input.NodesCertainty = capacityapi.CertaintyExact
		} else {
			input.NodesCertainty = capacityapi.CertaintyLowerBound
		}
	} else {
		input.NodesCertainty = capacityapi.CertaintyUnknown
	}

	completeClusterCoverage := func() *resourceapi.Coverage {
		scope := resourceapi.Scope{Type: resourceapi.ScopeCluster}
		return &resourceapi.Coverage{
			Status: resourceapi.CoverageComplete,
			Scope:  scope,
			Read:   &scope,
			Gaps:   []resourceapi.Gap{},
		}
	}

	// Check RBAC up front, then warm permitted cluster-scoped informers in parallel
	// so cold startup adds at most one wait rather than two sequential waits.
	var cqAllowed, cqChecked, rfAllowed, rfChecked bool
	if cqFound {
		cqAllowed, cqChecked = s.canReadDecision(r, kueueGroup, "clusterqueues", "", "list")
	}
	if rfFound {
		rfAllowed, rfChecked = s.canReadDecision(r, kueueGroup, "resourceflavors", "", "list")
	}

	var warmWG sync.WaitGroup
	if cqFound && cqAllowed {
		warmWG.Add(1)
		go func() {
			defer warmWG.Done()
			warmKueueKind(r.Context(), dynamic, cqGVR, nil)
		}()
	}
	if rfFound && rfAllowed && (!cqFound || cqAllowed) {
		warmWG.Add(1)
		go func() {
			defer warmWG.Done()
			warmKueueKind(r.Context(), dynamic, rfGVR, nil)
		}()
	}
	warmWG.Wait()

	readClusterKind := func(gvr schema.GroupVersionResource, found, allowed, checked bool, kindName, resourceName string) ([]*unstructured.Unstructured, *resourceapi.Coverage, *resourceapi.ReadError) {
		if !found {
			if discovery.GroupHadPartialDiscovery(kueueGroup) || !discovery.AllKindsConfirmedAbsent(schema.GroupKind{Group: kueueGroup, Kind: kindName}) {
				body, _ := readErrorBody(resourceName, dynamicPlanFailure(resourceName, readreason.KindSyncPending), nil)
				return nil, nil, &body
			}
			return nil, completeClusterCoverage(), nil
		}
		if !allowed {
			body, _ := readErrorBody(resourceName, permissionFailure(checked, "insufficient permissions to list "+resourceName), nil)
			return nil, nil, &body
		}
		objs, code := readKueueListChecked(dynamic, gvr, "")
		if code != "" {
			body, _ := readErrorBody(resourceName, dynamicPlanFailure(resourceName, code), nil)
			return nil, nil, &body
		}
		return objs, completeClusterCoverage(), nil
	}

	input.ClusterQueues, input.ClusterQueuesCoverage, input.ClusterQueuesError = readClusterKind(cqGVR, cqFound, cqAllowed, cqChecked, "ClusterQueue", "clusterqueues")
	if input.ClusterQueuesError == nil {
		input.ResourceFlavors, input.ResourceFlavorsCoverage, input.ResourceFlavorsError = readClusterKind(rfGVR, rfFound, rfAllowed, rfChecked, "ResourceFlavor", "resourceflavors")
	}

	overview := capacitymodel.BuildKueueFlavorCapacityOverview(input)
	return &overview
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
			return &capacityapi.KueueAdmissionOverview{WorkloadsError: &body}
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

	workloads, wlFailure := s.readKueueAll(r, h, newKueueAccessBudget(3), target, code, "Workload", "workloads")
	localQueues, lqFailure := s.readKueueAll(r, h, newKueueAccessBudget(3), target, code, "LocalQueue", "localqueues")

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
		ownerCtx, cancelOwner := context.WithTimeout(r.Context(), kueuePodOwnerAuthTimeout)
		defer cancelOwner()
		input.PodsObserved = true
		input.PodsExact = podCoverage.Status == capacityapi.CoverageAvailable && podCoverage.Scope == capacityapi.CoverageScopeCluster
		input.Pods = result.snapshot.Pods
		input.ResolvePodOwners = s.kueuePodOwnerResolver(ownerCtx, cache, newKueueAccessBudget(3))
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
			return &capacityapi.KueueAdmissionDemandSummary{
				Certainty:      capacityapi.CertaintyUnknown,
				WorkloadsError: &body,
			}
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

const (
	maxKueueOwnerHops        = 6
	kueuePodOwnerAuthTimeout = 5 * time.Second
)

// kueuePodOwnerResolver lazily walks an unmatched Pending Pod's controller
// ownership chain through cached core controllers (ReplicaSet, Deployment,
// StatefulSet, DaemonSet, Job, CronJob), verifying each object's UID at every
// hop and bounding fresh authorization checks with a request budget and timeout
// so optional Kueue detail can never exhaust the Overview deadline.
//
// It returns all UID-verified ancestors above the Pod's immediate controller
// (e.g. Pod -> RS -> Deployment -> AppWrapper yields [Deployment, AppWrapper])
// and chainComplete=true ONLY when traversal actually read the final controller
// object with a matching UID and confirmed it has no controller OwnerReference.
func (s *Server) kueuePodOwnerResolver(ctx context.Context, cache *k8s.ResourceCache, budget *atomic.Int32) func(*corev1.Pod) ([]capacitymodel.KueuePodOwner, bool) {
	if cache == nil {
		return nil
	}
	user := auth.UserFromContext(ctx)
	permMemo := map[string]bool{}

	canReadScope := func(group, resource, namespace string) bool {
		key := namespace + "\x00" + group + "\x00" + resource
		if allowed, ok := permMemo[key]; ok {
			return allowed
		}
		if !cache.AssessKindRead(resource, []string{namespace}).Complete {
			permMemo[key] = false
			return false
		}
		if user == nil || s.permCache == nil {
			permMemo[key] = true
			return true
		}
		// Check cached permission first (cluster-wide or namespace-scoped)
		// before spending the fresh-SAR budget.
		if perms := k8s.PermissionCacheFor(ctx, s.permCache).Get(user.Username, user.Groups); perms != nil {
			if allowed, ok := perms.CanI("list", group, resource, ""); ok && allowed {
				permMemo[key] = true
				return true
			}
			if allowed, ok := perms.CanI("list", group, resource, namespace); ok {
				permMemo[key] = allowed
				return allowed
			}
		}
		if ctx.Err() != nil || budget.Add(-1) < 0 {
			permMemo[key] = false
			return false
		}
		allowed, decided := s.canReadUserDecision(ctx, user, group, resource, namespace, "list")
		ok := decided && allowed
		permMemo[key] = ok
		return ok
	}

	readCoreController := func(namespace, group, kind, name string, expectedUID types.UID) (metav1.Object, bool) {
		resource := coreControllerResource(group, kind)
		if resource == "" {
			return nil, false
		}
		if !canReadScope(group, resource, namespace) {
			return nil, false
		}
		var obj metav1.Object
		var err error
		switch resource {
		case "replicasets":
			if l := cache.ReplicaSets(); l != nil {
				obj, err = l.ReplicaSets(namespace).Get(name)
			}
		case "deployments":
			if l := cache.Deployments(); l != nil {
				obj, err = l.Deployments(namespace).Get(name)
			}
		case "statefulsets":
			if l := cache.StatefulSets(); l != nil {
				obj, err = l.StatefulSets(namespace).Get(name)
			}
		case "daemonsets":
			if l := cache.DaemonSets(); l != nil {
				obj, err = l.DaemonSets(namespace).Get(name)
			}
		case "jobs":
			if l := cache.Jobs(); l != nil {
				obj, err = l.Jobs(namespace).Get(name)
			}
		case "cronjobs":
			if l := cache.CronJobs(); l != nil {
				obj, err = l.CronJobs(namespace).Get(name)
			}
		}
		if err != nil || obj == nil {
			return nil, false
		}
		if expectedUID != "" && obj.GetUID() != expectedUID {
			return nil, false
		}
		return obj, true
	}

	return func(pod *corev1.Pod) ([]capacitymodel.KueuePodOwner, bool) {
		ref := podControllerOwnerRef(pod.OwnerReferences)
		if ref == nil {
			return nil, true
		}
		var ancestors []capacitymodel.KueuePodOwner
		visited := map[string]bool{}
		for hop := 0; hop < maxKueueOwnerHops; hop++ {
			refGroup := resourceid.GroupFromAPIVersion(ref.APIVersion)
			visitKey := refGroup + "\x00" + ref.Kind + "\x00" + ref.Name + "\x00" + string(ref.UID)
			if visited[visitKey] {
				return ancestors, false
			}
			visited[visitKey] = true

			obj, ok := readCoreController(pod.Namespace, refGroup, ref.Kind, ref.Name, ref.UID)
			if !ok {
				return ancestors, false
			}
			// Append a core-controller ancestor only AFTER authorizing, reading,
			// and UID-verifying it (hop 0 is the Pod's immediate controller,
			// already checked directly before calling ResolvePodOwners).
			if hop > 0 {
				ancestors = append(ancestors, capacitymodel.KueuePodOwner{
					Group:     refGroup,
					Kind:      ref.Kind,
					Namespace: pod.Namespace,
					Name:      ref.Name,
					UID:       obj.GetUID(),
				})
			}
			next := podControllerOwnerRef(obj.GetOwnerReferences())
			if next == nil {
				// Read the final controller object with verified UID and
				// confirmed it has no controller owner above it.
				return ancestors, true
			}
			nextGroup := resourceid.GroupFromAPIVersion(next.APIVersion)
			if coreControllerResource(nextGroup, next.Kind) == "" {
				// Non-core CRD parent (e.g. JobSet, AppWrapper, TrainJob): its
				// UID comes from the authorized, UID-verified core child and is
				// matched only against an already-authorized Workload with that
				// exact UID. Because the CRD object itself is not read for any
				// higher parent, chainComplete stays false if unmatched.
				if next.UID != "" {
					ancestors = append(ancestors, capacitymodel.KueuePodOwner{
						Group:     nextGroup,
						Kind:      next.Kind,
						Namespace: pod.Namespace,
						Name:      next.Name,
						UID:       next.UID,
					})
				}
				return ancestors, false
			}
			ref = next
		}
		return ancestors, false
	}
}

func coreControllerResource(group, kind string) string {
	switch {
	case group == "apps" && kind == "ReplicaSet":
		return "replicasets"
	case group == "apps" && kind == "Deployment":
		return "deployments"
	case group == "apps" && kind == "StatefulSet":
		return "statefulsets"
	case group == "apps" && kind == "DaemonSet":
		return "daemonsets"
	case group == "batch" && kind == "Job":
		return "jobs"
	case group == "batch" && kind == "CronJob":
		return "cronjobs"
	default:
		return ""
	}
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
