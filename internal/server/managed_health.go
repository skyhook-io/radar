package server

import (
	"encoding/json"
	"log"
	"net/http"
	"slices"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"

	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/internal/readplan"
	"github.com/skyhook-io/radar/internal/search"
	"github.com/skyhook-io/radar/pkg/health"
	"github.com/skyhook-io/radar/pkg/readreason"
	"github.com/skyhook-io/radar/pkg/resourceapi"
	"github.com/skyhook-io/radar/pkg/resourceid"
)

const maxManagedHealthBytes = 1 << 20

type managedHealthKind struct {
	kind, group, resource string
}

var managedHealthKinds = []managedHealthKind{
	{"Deployment", "apps", "deployments"},
	{"StatefulSet", "apps", "statefulsets"},
	{"DaemonSet", "apps", "daemonsets"},
	{"Job", "batch", "jobs"},
	{"CronJob", "batch", "cronjobs"},
	{"Rollout", "argoproj.io", "rollouts"},
}

type managedHealthCandidate struct {
	workload health.ManagedWorkload
	obj      metav1.Object
}

// The cache is shared, so every kind (including grading inputs) needs the
// caller's own list permission. With auth off the informer scope is the ceiling.
func (s *Server) handleManagedHealth(w http.ResponseWriter, r *http.Request) {
	if !s.requireConnectedOrSyncing(w, r) {
		return
	}
	ctx := r.Context()
	conn := k8s.BoundOrCurrent(ctx)
	cache := readCache(conn)
	provider := search.NewCacheProviderFor(conn)
	if cache == nil || provider == nil {
		s.writeNotConnected(w)
		return
	}
	// All kinds share one budget. A caller limited to many namespaces can get gaps on a cold
	// permission cache; cached decisions are free, so later reads fill them.
	access := s.computeSearchKindRBAC(r)
	selection, code := s.requestNamespaceSelection(r, cache, nil)
	coverage := resourceapi.SearchCoverage{Status: resourceapi.CoverageComplete, NarrowedBy: selection.NarrowedBy}
	read := managedHealthRead{cache: cache, provider: provider, access: access, now: time.Now().UTC(), coverage: &coverage, childAccess: map[managedChildAccess]readreason.Code{}}
	var candidates []managedHealthCandidate
	if code != "" {
		read.gap(managedHealthKind{}, code)
	}
	for _, k := range managedHealthKinds {
		if ctx.Err() != nil || code != "" {
			break
		}
		var gvr schema.GroupVersionResource
		if k.kind == "Rollout" {
			discovery := conn.Discovery()
			if discovery == nil {
				read.gap(k, readreason.KindSyncPending)
				continue
			}
			var found bool
			gvr, found = discovery.GetGVRWithGroup(k.kind, k.group)
			if !found {
				if !discovery.Complete() || discovery.GroupHadPartialDiscovery(k.group) || discovery.LastRefreshFailed() {
					read.gap(k, readreason.KindSyncPending)
				}
				continue
			}
		}
		add := func(obj metav1.Object) {
			if owners := health.WorkloadOwners(obj.GetAnnotations()); owners != (health.ManagedOwners{}) {
				candidates = append(candidates, managedHealthCandidate{
					workload: health.ManagedWorkload{Owners: owners, Ref: resourceid.NewRef(k.group, k.kind, obj.GetNamespace(), obj.GetName())},
					obj:      obj,
				})
			}
		}
		namespaces, denied, unchecked := access(selection.Namespaces, k.group, k.resource)
		// nil means every namespace, so it is only valid with a whole-cluster grant.
		all := selection.Namespaces == nil && len(denied)+len(unchecked) == 0
		if selection.Namespaces == nil && len(denied) > 0 {
			readable := slices.Concat(namespaceNamesInCache(cache), cache.KindNamespaces(k.resource))
			if len(readable) > 0 {
				readable = slices.Compact(slices.Sorted(slices.Values(readable)))
				namespaces, denied, unchecked = access(readable, k.group, k.resource)
				if !slices.Contains(coverage.NarrowedBy, resourceapi.NarrowedByUserAccess) {
					coverage.NarrowedBy = append(coverage.NarrowedBy, resourceapi.NarrowedByUserAccess)
				}
			}
		}
		if len(denied) > 0 {
			read.gap(k, readreason.UserForbidden)
		}
		if len(unchecked) > 0 {
			read.gap(k, readreason.UserPermissionCheckFailed)
		}
		if !all && len(namespaces) == 0 {
			continue
		}
		if k.kind == "Rollout" {
			for _, p := range read.partitions(provider.PlanDynamic(gvr, namespaces, false)) {
				if p.Verdict.State != readplan.Readable {
					read.gap(k, p.Verdict.Code)
					continue
				}
				for _, ns := range managedPartitionNamespaces(p) {
					items, err := provider.ListDynamic(ctx, gvr, ns)
					if err != nil {
						read.gap(k, readreason.KindSyncPending)
						continue
					}
					for _, obj := range items {
						add(obj)
					}
				}
			}
			continue
		}
		for _, p := range read.partitions(provider.PlanTyped(k.resource, namespaces)) {
			if p.Verdict.State != readplan.Readable {
				read.gap(k, p.Verdict.Code)
				continue
			}
			items, ok := cache.ReadableObjects(k.resource, p.Namespaces)
			if !ok {
				read.gap(k, readreason.KindSyncPending)
				continue
			}
			for _, obj := range items {
				if meta, ok := obj.(metav1.Object); ok {
					add(meta)
				}
			}
		}
	}
	if ctx.Err() != nil {
		return
	}
	parents := make(map[managedController]bool, len(candidates))
	for _, c := range candidates {
		parents[managedController{c.obj.GetNamespace(), c.obj.GetUID(), c.workload.Ref.Kind, c.workload.Ref.Group}] = true
	}
	workloads := make([]health.ManagedWorkload, 0, len(candidates))
	for _, c := range candidates {
		if ctx.Err() != nil {
			return
		}
		owner := metav1.GetControllerOfNoCopy(c.obj)
		if owner != nil && owner.UID != "" && parents[managedController{c.obj.GetNamespace(), owner.UID, owner.Kind, resourceid.GroupFromAPIVersion(owner.APIVersion)}] {
			continue
		}
		c.workload.Grade, c.workload.WithoutPods = read.grade(c.obj, c.workload.Ref.Kind)
		workloads = append(workloads, c.workload)
	}
	body, err := packManagedHealth(health.ManagedHealthResponse{Rollups: health.GroupManagedHealth(workloads), Coverage: coverage, ObservedAt: read.now})
	if !provider.Current() {
		s.writeCollectionFailure(w, "managed workload health", errReadHandlesChanged)
		return
	}
	if err != nil {
		log.Printf("[managed-health] Failed to encode workload health: %v", err)
		s.writeError(w, http.StatusInternalServerError, "Failed to encode managed workload health")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(body)
}

func managedPartitionNamespaces(p readplan.Partition) []string {
	if p.Extent == readplan.AllNamespaces {
		return []string{""}
	}
	return p.Namespaces
}

type managedController struct {
	namespace   string
	uid         types.UID
	kind, group string
}

type managedChildAccess struct {
	namespace string
	kind      managedHealthKind
}

type managedHealthRead struct {
	cache       *k8s.ResourceCache
	provider    *search.CacheProvider
	access      func(namespaces []string, group, resource string) (allowed, denied, unchecked []string)
	now         time.Time
	coverage    *resourceapi.SearchCoverage
	childAccess map[managedChildAccess]readreason.Code
}

func (r *managedHealthRead) partitions(plan readplan.Plan) []readplan.Partition {
	if plan.CollectionLimited && !slices.Contains(r.coverage.NarrowedBy, resourceapi.NarrowedByNamespaceCollection) {
		r.coverage.NarrowedBy = append(r.coverage.NarrowedBy, resourceapi.NarrowedByNamespaceCollection)
	}
	return plan.Partitions
}

func (r *managedHealthRead) gap(kind managedHealthKind, code readreason.Code) {
	gap := resourceapi.Gap{Code: code, Namespaces: resourceapi.UnknownNames()}
	gap.Kinds = resourceapi.AllKinds()
	if kind.kind != "" {
		gap.Kinds = resourceapi.Kinds([]resourceapi.KindRef{{Kind: kind.kind, Group: kind.group}}, resourceapi.RESTSetLimit)
	}
	for _, existing := range r.coverage.Gaps {
		if existing.Code == gap.Code && existing.Kinds.Extent == gap.Kinds.Extent &&
			slices.Equal(existing.Kinds.Names, gap.Kinds.Names) {
			return
		}
	}
	r.coverage.Status = resourceapi.CoveragePartial
	r.coverage.Gaps = append(r.coverage.Gaps, gap)
}

func managedChildren[T metav1.Object](r *managedHealthRead, child managedHealthKind, parent metav1.Object, parentKind string, complete *bool) []T {
	ns := parent.GetNamespace()
	key := managedChildAccess{ns, child}
	code, checked := r.childAccess[key]
	if !checked {
		allowed, denied, _ := r.access([]string{ns}, child.group, child.resource)
		switch {
		case len(allowed) > 0:
		case len(denied) > 0:
			code = readreason.UserForbidden
		default:
			code = readreason.UserPermissionCheckFailed
		}
		r.childAccess[key] = code
	}
	if code != "" {
		r.gap(child, code)
		*complete = false
		return nil
	}
	items, ok := r.cache.ReadableDependents(child.resource, []string{ns}, string(parent.GetUID()))
	if !ok {
		code := readreason.KindSyncPending
		for _, p := range r.provider.PlanTyped(child.resource, []string{ns}).Partitions {
			if p.Verdict.State != readplan.Readable {
				code = p.Verdict.Code
			}
		}
		r.gap(child, code)
		*complete = false
		return nil
	}
	var children []T
	for _, obj := range items {
		if child, ok := obj.(T); ok && health.IsControlledBy(child, parent.GetUID(), parentKind) {
			children = append(children, child)
		}
	}
	return children
}

func (r *managedHealthRead) grade(obj metav1.Object, kind string) (grade health.WorkloadGrade, withoutPods bool) {
	if obj.GetUID() == "" {
		return health.GradeWorkloadWithPods(obj, nil, r.now), true
	}
	complete := true
	podsOf := func(parent metav1.Object, kind string) []*corev1.Pod {
		return managedChildren[*corev1.Pod](r, managedHealthKind{"Pod", "", "pods"}, parent, kind, &complete)
	}
	if cj, ok := obj.(*batchv1.CronJob); ok {
		jobs := health.ActiveOrLatestJobsForCronJob(cj, managedChildren[*batchv1.Job](r, managedHealthKind{"Job", "batch", "jobs"}, cj, kind, &complete))
		pods := make(map[types.UID][]*corev1.Pod, len(jobs))
		for _, job := range jobs {
			skipped := cj.Spec.Suspend != nil && *cj.Spec.Suspend && job.Status.Active == 0
			if grade := health.Workload(job, r.now); !skipped && grade.Reason != "Completed" {
				pods[job.UID] = podsOf(job, "Job")
			}
		}
		return health.GradeCronJobWithJobs(cj, jobs, pods, r.now), !complete
	}
	if grade := health.GradeWorkloadWithPods(obj, nil, r.now); grade.Reason == "ScaledToZero" {
		return grade, false
	}
	var pods []*corev1.Pod
	switch o := obj.(type) {
	case *appsv1.Deployment, *unstructured.Unstructured:
		// A set scaled to zero still owns the Pods a rollout is waiting on to stop.
		rollingOut := health.WorkloadRollout(obj).Active
		rs := managedChildren[*appsv1.ReplicaSet](r, managedHealthKind{"ReplicaSet", "apps", "replicasets"}, obj, kind, &complete)
		for _, owner := range rs {
			if owner == nil || owner.DeletionTimestamp != nil {
				continue
			}
			scaledDown := owner.Spec.Replicas != nil && *owner.Spec.Replicas <= 0
			if scaledDown && !rollingOut {
				continue
			}
			for _, pod := range podsOf(owner, "ReplicaSet") {
				if !scaledDown || pod.DeletionTimestamp != nil {
					pods = append(pods, pod)
				}
			}
		}
	case *batchv1.Job:
		if grade := health.Workload(o, r.now); grade.Reason != "Completed" {
			pods = podsOf(o, kind)
		}
	default:
		pods = podsOf(obj, kind)
	}
	if !complete {
		pods = nil
	}
	return health.GradeWorkloadWithPods(obj, pods, r.now), !complete
}

func packManagedHealth(response health.ManagedHealthResponse) ([]byte, error) {
	// Reserve space for the truncation gap before admitting whole rows.
	bounded := response
	bounded.Rollups = response.Rollups[:0]
	bounded.Coverage.Status = resourceapi.CoveragePartial
	bounded.Coverage.Gaps = append(slices.Clone(response.Coverage.Gaps), resourceapi.Gap{
		Code: readreason.ResponseTruncated, Kinds: resourceapi.UnknownKinds(), Namespaces: resourceapi.UnknownNames(),
	})
	base, err := json.Marshal(bounded)
	if err != nil {
		return nil, err
	}
	size := len(base)
	for i, rollup := range response.Rollups {
		raw, err := json.Marshal(rollup)
		if err != nil {
			return nil, err
		}
		size += len(raw)
		if i > 0 {
			size++
		}
		if size > maxManagedHealthBytes {
			bounded.Rollups = response.Rollups[:i]
			return json.Marshal(bounded)
		}
	}
	return json.Marshal(response)
}
