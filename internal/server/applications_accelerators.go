package server

import (
	"net/http"
	"sort"

	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	resourcehelper "k8s.io/component-helpers/resource"

	"github.com/skyhook-io/radar/internal/auth"
	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/pkg/accelerators"
	"github.com/skyhook-io/radar/pkg/jobset"
	"github.com/skyhook-io/radar/pkg/resourceid"
	"github.com/skyhook-io/radar/pkg/rollouts"
)

// appAcceleratorTemplateRef records a cross-object template lookup (for
// example, an Argo Rollout resolving a workloadRef Deployment or ReplicaSet)
// so per-caller RBAC can verify `get` on the referenced object before exposing
// its declared accelerator requests.
type appAcceleratorTemplateRef struct {
	group     string
	resource  string
	namespace string
}

// appAcceleratorRequest describes one recognized Kubernetes accelerator
// extended-resource key requested by an application workload. Distinct keys
// (e.g. nvidia.com/gpu, nvidia.com/mig-1g.5gb, aws.amazon.com/neuroncore,
// aws.amazon.com/neurondevice) are emitted separately and never summed.
//
// An omitted `accelerators` slice means no supported accelerator key was
// reported on the workload's template or observed Pods (Argo CronWorkflow /
// WorkflowTemplate templates are not parsed here).
type appAcceleratorRequest struct {
	// ResourceKey is the exact recognized Kubernetes extended-resource key.
	ResourceKey string `json:"resourceKey"`
	// Requested is the authoritative sum across owner-verified non-terminal Pods
	// (including Pending Pods) when Pod and intermediate-owner informers were
	// synced and covered the workload's namespace before listing and the caller
	// may list Pods there. Zero is a verified zero; nil means Pod requests were
	// not observed or were withheld.
	Requested *int64 `json:"requested,omitempty"`
	// TemplatePerPod is the positive, uniform per-Pod accelerator request
	// declared in the workload's current template (with limits normalized to
	// requests). Omitted when no uniform template exists (e.g. heterogeneous
	// multi-role JobSet). Observed Requested may include Pods from older
	// revisions during a rollout.
	TemplatePerPod *int64 `json:"templatePerPod,omitempty"`

	// Unexported bookkeeping used by filterApplicationAccelerators so redacting
	// Pod-derived fields preserves template-declared keys (even when
	// TemplatePerPod is nil on a heterogeneous JobSet) and gates cross-object
	// workloadRef templates on caller RBAC.
	declaredInTemplate bool
	templateRef        *appAcceleratorTemplateRef
}

// appOwnedPodIndex indexes non-terminal Pods by verified root owner identity
// (group, kind, namespace, name, and UID) with informer sync snapshots taken
// BEFORE listing so a mid-list sync cannot turn a partial read into a cached
// verified zero.
type appOwnedPodIndex struct {
	cache      *k8s.ResourceCache
	byUID      map[string][]*corev1.Pod // key: resourceKey + "|" + string(uid)
	podsSynced bool
	rsSynced   bool
	jobsSynced bool
}

func informerReadyBeforeList(cache *k8s.ResourceCache, key string) bool {
	if cache == nil || cache.ResourceCache == nil {
		return false
	}
	if synced, known := cache.InformerSynced(key); known && !synced {
		return false
	}
	return true
}

func indexAppOwnedActivePods(
	cache *k8s.ResourceCache,
	namespaces []string,
	podsSynced bool,
	podsByNS map[string][]*corev1.Pod,
	jobSetByName map[string]*unstructured.Unstructured,
) appOwnedPodIndex {
	// podsSynced is captured by the caller BEFORE listing Pods; ReplicaSet and
	// Job sync readiness are captured here BEFORE listing them so a deferred
	// informer finishing mid-pass cannot make an incomplete snapshot read as
	// authoritative.
	idx := appOwnedPodIndex{
		cache:      cache,
		byUID:      map[string][]*corev1.Pod{},
		podsSynced: podsSynced && cache != nil && cache.Pods() != nil,
		rsSynced:   cache != nil && cache.ReplicaSets() != nil && informerReadyBeforeList(cache, "replicasets"),
		jobsSynced: cache != nil && cache.Jobs() != nil && informerReadyBeforeList(cache, "jobs"),
	}
	if !idx.podsSynced {
		return idx
	}

	rsByNSName := map[string]*appsv1.ReplicaSet{}
	if idx.rsSynced {
		rsLister := cache.ReplicaSets()
		listNS := func(ns string) {
			var items []*appsv1.ReplicaSet
			if ns == "" {
				items, _ = rsLister.List(labels.Everything())
			} else {
				items, _ = rsLister.ReplicaSets(ns).List(labels.Everything())
			}
			for _, rs := range items {
				rsByNSName[rs.Namespace+"/"+rs.Name] = rs
			}
		}
		if namespaces == nil {
			listNS("")
		} else {
			for _, ns := range namespaces {
				listNS(ns)
			}
		}
	}

	jobByNSName := map[string]*batchv1.Job{}
	if idx.jobsSynced {
		jobLister := cache.Jobs()
		listNS := func(ns string) {
			var items []*batchv1.Job
			if ns == "" {
				items, _ = jobLister.List(labels.Everything())
			} else {
				items, _ = jobLister.Jobs(ns).List(labels.Everything())
			}
			for _, j := range items {
				jobByNSName[j.Namespace+"/"+j.Name] = j
			}
		}
		if namespaces == nil {
			listNS("")
		} else {
			for _, ns := range namespaces {
				listNS(ns)
			}
		}
	}

	appendPod := func(group, kind, ns, name string, uid types.UID, pod *corev1.Pod) {
		if uid == "" {
			return
		}
		rk := resourceid.ResourceKey(group, kind, ns, name) + "|" + string(uid)
		idx.byUID[rk] = append(idx.byUID[rk], pod)
	}

	for ns, pods := range podsByNS {
		for _, pod := range pods {
			if pod == nil || pod.Status.Phase == corev1.PodSucceeded || pod.Status.Phase == corev1.PodFailed {
				continue
			}
			owner := metav1.GetControllerOf(pod)
			if owner == nil || owner.UID == "" {
				continue
			}
			ownerGroup := resourceid.GroupFromAPIVersion(owner.APIVersion)
			switch owner.Kind {
			case "ReplicaSet":
				if ownerGroup != "apps" {
					continue
				}
				rs := rsByNSName[ns+"/"+owner.Name]
				if rs == nil || rs.UID == "" || rs.UID != owner.UID {
					continue
				}
				if parent := metav1.GetControllerOf(rs); parent != nil && parent.UID != "" {
					parentGroup := resourceid.GroupFromAPIVersion(parent.APIVersion)
					appendPod(parentGroup, parent.Kind, ns, parent.Name, parent.UID, pod)
				}
			case "Job":
				if ownerGroup != "batch" {
					continue
				}
				job := jobByNSName[ns+"/"+owner.Name]
				if job == nil || job.UID == "" || job.UID != owner.UID {
					continue
				}
				if parent := metav1.GetControllerOf(job); parent != nil && parent.UID != "" {
					parentGroup := resourceid.GroupFromAPIVersion(parent.APIVersion)
					switch {
					case parent.Kind == "CronJob" && parentGroup == "batch":
						appendPod("batch", "CronJob", ns, parent.Name, parent.UID, pod)
					case parent.Kind == "ScaledJob" && parentGroup == "keda.sh":
						appendPod("keda.sh", "ScaledJob", ns, parent.Name, parent.UID, pod)
					case parent.Kind == jobset.Kind && parentGroup == jobset.Group && jobset.Controls(jobSetByName[ns+"/"+parent.Name], job):
						appendPod(jobset.Group, jobset.Kind, ns, parent.Name, parent.UID, pod)
					default:
						appendPod("batch", "Job", ns, owner.Name, owner.UID, pod)
					}
				} else {
					appendPod("batch", "Job", ns, owner.Name, owner.UID, pod)
				}
			case "StatefulSet", "DaemonSet":
				if ownerGroup != "apps" {
					continue
				}
				appendPod("apps", owner.Kind, ns, owner.Name, owner.UID, pod)
			case "Workflow":
				if ownerGroup != "argoproj.io" {
					continue
				}
				appendPod("argoproj.io", "Workflow", ns, owner.Name, owner.UID, pod)
			default:
				appendPod(ownerGroup, owner.Kind, ns, owner.Name, owner.UID, pod)
			}
		}
	}
	return idx
}

func (idx appOwnedPodIndex) authoritativeFor(kind, ns string) bool {
	if !idx.podsSynced || idx.cache == nil || !idx.cache.KindCoversNamespace("pods", ns) {
		return false
	}
	switch kind {
	case "Deployment", "Rollout":
		return idx.rsSynced && idx.cache.KindCoversNamespace("replicasets", ns)
	case "Job", "CronJob", "ScaledJob", jobset.Kind:
		return idx.jobsSynced && idx.cache.KindCoversNamespace("jobs", ns)
	case "CronWorkflow", "WorkflowTemplate", "ClusterWorkflowTemplate":
		// Folded Argo workflow rows do not attribute child Workflow Pods here.
		return false
	default:
		return true
	}
}

func (idx appOwnedPodIndex) podsFor(group, kind, ns, name string, uid types.UID) []*corev1.Pod {
	if uid == "" {
		return nil
	}
	return idx.byUID[resourceid.ResourceKey(group, kind, ns, name)+"|"+string(uid)]
}

// buildWorkloadAcceleratorRequests combines owner-verified non-terminal Pod
// requests with declared template per-Pod requests. Returns nil when the
// workload neither requests nor declares any accelerator keys.
func buildWorkloadAcceleratorRequests(
	obj any,
	cache *k8s.ResourceCache,
	group, kind, ns, name string,
	podIdx appOwnedPodIndex,
) []appAcceleratorRequest {
	uid := workloadUID(obj)
	podsAuthoritative := uid != "" && podIdx.authoritativeFor(kind, ns)
	podTotals := map[string]int64{}
	if podsAuthoritative {
		for _, pod := range podIdx.podsFor(group, kind, ns, name, uid) {
			for k, qty := range accelerators.EffectivePodAcceleratorRequests(pod) {
				if qty > 0 {
					podTotals[k] += qty
				}
			}
		}
	}

	templatePerPod, templateKeys, templateRef := workloadTemplateAcceleratorRequests(obj, cache)

	keys := map[string]struct{}{}
	for k := range podTotals {
		keys[k] = struct{}{}
	}
	for k := range templateKeys {
		keys[k] = struct{}{}
	}
	if len(keys) == 0 {
		return nil
	}

	sortedKeys := make([]string, 0, len(keys))
	for k := range keys {
		sortedKeys = append(sortedKeys, k)
	}
	sort.Strings(sortedKeys)

	out := make([]appAcceleratorRequest, 0, len(sortedKeys))
	for _, k := range sortedKeys {
		_, declared := templateKeys[k]
		entry := appAcceleratorRequest{
			ResourceKey:        k,
			declaredInTemplate: declared,
		}
		if declared && templateRef != nil {
			refCopy := *templateRef
			entry.templateRef = &refCopy
		}
		if podsAuthoritative {
			v := podTotals[k]
			entry.Requested = &v
		}
		if perPod, ok := templatePerPod[k]; ok && perPod > 0 {
			v := perPod
			entry.TemplatePerPod = &v
		}
		out = append(out, entry)
	}
	return out
}

// filterApplicationAccelerators enforces per-caller Pod list RBAC (and `get`
// on any cross-object Rollout workloadRef target) on a copy of the shared
// cached Applications response. Callers denied `list pods` in a workload's
// namespace never receive Pod-derived Requested totals or admission-only keys,
// while still retaining template-declared keys (including heterogeneous JobSets
// where TemplatePerPod is nil).
func (s *Server) filterApplicationAccelerators(r *http.Request, shared *applicationsResponse) *applicationsResponse {
	if auth.UserFromContext(r.Context()) == nil {
		return shared
	}
	nsAllowed := map[string]bool{}
	canListPods := func(ns string) bool {
		if allowed, cached := nsAllowed[ns]; cached {
			return allowed
		}
		allowed := s.canRead(r, "", "pods", ns, "list")
		nsAllowed[ns] = allowed
		return allowed
	}
	refAllowed := map[appAcceleratorTemplateRef]bool{}
	canGetTemplateRef := func(ref appAcceleratorTemplateRef) bool {
		if allowed, cached := refAllowed[ref]; cached {
			return allowed
		}
		allowed := s.canRead(r, ref.group, ref.resource, ref.namespace, "get")
		refAllowed[ref] = allowed
		return allowed
	}

	out := *shared
	changed := false
	for i := range shared.Applications {
		row := shared.Applications[i]
		rowChanged := false
		var filteredWLs []appWorkload
		for j := range row.Workloads {
			wl := row.Workloads[j]
			if len(wl.Accelerators) == 0 {
				if rowChanged {
					filteredWLs = append(filteredWLs, wl)
				}
				continue
			}
			podsOK := canListPods(wl.Namespace)
			wlNeedsFilter := !podsOK
			if !wlNeedsFilter {
				for _, acc := range wl.Accelerators {
					if acc.templateRef != nil && !canGetTemplateRef(*acc.templateRef) {
						wlNeedsFilter = true
						break
					}
				}
			}
			if !wlNeedsFilter {
				if rowChanged {
					filteredWLs = append(filteredWLs, wl)
				}
				continue
			}

			var kept []appAcceleratorRequest
			for _, acc := range wl.Accelerators {
				templateOK := acc.declaredInTemplate
				templatePerPod := acc.TemplatePerPod
				if acc.templateRef != nil && !canGetTemplateRef(*acc.templateRef) {
					templateOK = false
					templatePerPod = nil
				}
				var req *int64
				if podsOK {
					req = acc.Requested
				}
				// Drop the entry unless a readable source establishes the key:
				// a zero Pod sum with a denied templateRef would still reveal
				// that the hidden template declared this accelerator key.
				if !templateOK && (req == nil || *req == 0) {
					continue
				}
				kept = append(kept, appAcceleratorRequest{
					ResourceKey:        acc.ResourceKey,
					Requested:          req,
					TemplatePerPod:     templatePerPod,
					declaredInTemplate: templateOK,
				})
			}
			if !rowChanged {
				filteredWLs = make([]appWorkload, 0, len(row.Workloads))
				filteredWLs = append(filteredWLs, row.Workloads[:j]...)
				rowChanged = true
			}
			wl.Accelerators = kept
			filteredWLs = append(filteredWLs, wl)
		}
		if !rowChanged {
			continue
		}
		if !changed {
			out.Applications = append([]appRow(nil), shared.Applications...)
			changed = true
		}
		out.Applications[i].Workloads = filteredWLs
	}
	if !changed {
		return shared
	}
	return &out
}

// workloadTemplateAcceleratorRequests extracts per-Pod accelerator requests from
// a workload's PodSpec template(s). The first map carries uniform positive
// per-Pod quantities; the second set records every accelerator key declared in
// any template (so heterogeneous multi-template JobSets still surface the key
// without fabricating a single per-Pod number); the third value records any
// cross-object template reference that requires per-caller RBAC checks.
func workloadTemplateAcceleratorRequests(obj any, cache *k8s.ResourceCache) (map[string]int64, map[string]struct{}, *appAcceleratorTemplateRef) {
	switch w := obj.(type) {
	case *appsv1.Deployment:
		reqs, keys := singlePodSpecAccelerators(&w.Spec.Template.Spec)
		return reqs, keys, nil
	case *appsv1.DaemonSet:
		reqs, keys := singlePodSpecAccelerators(&w.Spec.Template.Spec)
		return reqs, keys, nil
	case *appsv1.StatefulSet:
		reqs, keys := singlePodSpecAccelerators(&w.Spec.Template.Spec)
		return reqs, keys, nil
	case *batchv1.Job:
		reqs, keys := singlePodSpecAccelerators(&w.Spec.Template.Spec)
		return reqs, keys, nil
	case *batchv1.CronJob:
		reqs, keys := singlePodSpecAccelerators(&w.Spec.JobTemplate.Spec.Template.Spec)
		return reqs, keys, nil
	case *unstructured.Unstructured:
		return unstructuredWorkloadAccelerators(w, cache)
	default:
		return nil, nil, nil
	}
}

func singlePodSpecAccelerators(spec *corev1.PodSpec) (map[string]int64, map[string]struct{}) {
	reqs := podSpecAcceleratorRequests(spec)
	if len(reqs) == 0 {
		return nil, nil
	}
	keys := make(map[string]struct{}, len(reqs))
	for k := range reqs {
		keys[k] = struct{}{}
	}
	return reqs, keys
}

func unstructuredWorkloadAccelerators(u *unstructured.Unstructured, cache *k8s.ResourceCache) (map[string]int64, map[string]struct{}, *appAcceleratorTemplateRef) {
	if u == nil {
		return nil, nil, nil
	}
	switch u.GetKind() {
	case "Rollout":
		if spec := decodePodSpecAt(u.Object, "spec", "template", "spec"); spec != nil {
			reqs, keys := singlePodSpecAccelerators(spec)
			return reqs, keys, nil
		}
		if cache != nil {
			if target, err := rollouts.ResolveTemplateTarget(u); err == nil {
				switch target.GVR.Resource {
				case "deployments":
					if cache.Deployments() != nil {
						if dep, err := cache.Deployments().Deployments(u.GetNamespace()).Get(target.Name); err == nil && dep != nil {
							reqs, keys := singlePodSpecAccelerators(&dep.Spec.Template.Spec)
							return reqs, keys, &appAcceleratorTemplateRef{group: "apps", resource: "deployments", namespace: u.GetNamespace()}
						}
					}
				case "replicasets":
					if cache.ReplicaSets() != nil {
						if rs, err := cache.ReplicaSets().ReplicaSets(u.GetNamespace()).Get(target.Name); err == nil && rs != nil {
							reqs, keys := singlePodSpecAccelerators(&rs.Spec.Template.Spec)
							return reqs, keys, &appAcceleratorTemplateRef{group: "apps", resource: "replicasets", namespace: u.GetNamespace()}
						}
					}
				}
			}
		}
		return nil, nil, nil
	case "ScaledJob":
		if spec := decodePodSpecAt(u.Object, "spec", "jobTargetRef", "template", "spec"); spec != nil {
			reqs, keys := singlePodSpecAccelerators(spec)
			return reqs, keys, nil
		}
		return nil, nil, nil
	case jobset.Kind:
		rawJobs, found, _ := unstructured.NestedSlice(u.Object, "spec", "replicatedJobs")
		if !found || len(rawJobs) == 0 {
			return nil, nil, nil
		}
		allKeys := map[string]struct{}{}
		uniform := map[string]int64{}
		seenCount := map[string]int{}
		conflict := map[string]bool{}
		validJobs := 0
		for _, raw := range rawJobs {
			rj, ok := raw.(map[string]any)
			if !ok {
				continue
			}
			validJobs++
			spec := decodePodSpecAt(rj, "template", "spec", "template", "spec")
			reqs := podSpecAcceleratorRequests(spec)
			for k, qty := range reqs {
				allKeys[k] = struct{}{}
				seenCount[k]++
				if prev, seen := uniform[k]; seen {
					if prev != qty {
						conflict[k] = true
					}
				} else {
					uniform[k] = qty
				}
			}
		}
		for k := range allKeys {
			if conflict[k] || seenCount[k] != validJobs {
				delete(uniform, k)
			}
		}
		if len(allKeys) == 0 {
			return nil, nil, nil
		}
		return uniform, allKeys, nil
	default:
		return nil, nil, nil
	}
}

func decodePodSpecAt(obj map[string]any, fields ...string) *corev1.PodSpec {
	raw, found, err := unstructured.NestedMap(obj, fields...)
	if err != nil || !found || len(raw) == 0 {
		return nil
	}
	var spec corev1.PodSpec
	if err := runtime.DefaultUnstructuredConverter.FromUnstructured(raw, &spec); err != nil {
		return nil
	}
	return &spec
}

// podSpecAcceleratorRequests computes effective per-Pod accelerator requests
// using Kubernetes' official PodRequests accounting (correctly handling
// restartable init sidecars running concurrently with regular init containers).
// Because Kubernetes copies limits -> requests only on admitted Pods (never on
// workload PodTemplates), missing accelerator requests fall back to limits
// before delegating to resourcehelper.PodRequests.
func podSpecAcceleratorRequests(spec *corev1.PodSpec) map[string]int64 {
	if spec == nil {
		return nil
	}
	normalized := corev1.PodSpec{
		Containers:     normalizeTemplateContainers(spec.Containers),
		InitContainers: normalizeTemplateContainers(spec.InitContainers),
	}
	reqs := resourcehelper.PodRequests(&corev1.Pod{Spec: normalized}, resourcehelper.PodResourcesOptions{})
	var out map[string]int64
	for resName, qty := range reqs {
		key := string(resName)
		if !accelerators.IsAcceleratorCountKey(key) || qty.Value() <= 0 {
			continue
		}
		if out == nil {
			out = map[string]int64{}
		}
		out[key] = qty.Value()
	}
	return out
}

func normalizeTemplateContainers(containers []corev1.Container) []corev1.Container {
	if len(containers) == 0 {
		return nil
	}
	out := make([]corev1.Container, len(containers))
	for i := range containers {
		c := containers[i]
		if len(c.Resources.Limits) > 0 {
			resCopy := c.Resources.DeepCopy()
			fillAcceleratorRequestsFromLimits(resCopy)
			c.Resources = *resCopy
		}
		out[i] = c
	}
	return out
}

func fillAcceleratorRequestsFromLimits(res *corev1.ResourceRequirements) {
	if res == nil || len(res.Limits) == 0 {
		return
	}
	for resName, limQty := range res.Limits {
		if !accelerators.IsAcceleratorCountKey(string(resName)) || limQty.Value() <= 0 {
			continue
		}
		if res.Requests == nil {
			res.Requests = corev1.ResourceList{}
		}
		if _, exists := res.Requests[resName]; !exists {
			res.Requests[resName] = limQty.DeepCopy()
		}
	}
}
