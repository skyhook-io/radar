package server

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	apiruntime "k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/validation"

	"github.com/skyhook-io/radar/internal/auth"
	"github.com/skyhook-io/radar/internal/helm"
	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/internal/readplan"
	"github.com/skyhook-io/radar/internal/readscope"
	"github.com/skyhook-io/radar/internal/search"
	"github.com/skyhook-io/radar/pkg/health"
	"github.com/skyhook-io/radar/pkg/k8score"
	"github.com/skyhook-io/radar/pkg/readreason"
	"github.com/skyhook-io/radar/pkg/resourceapi"
	"github.com/skyhook-io/radar/pkg/resourceid"
)

const (
	workloadHealthHandlerDeadline        = 5 * time.Second
	maxWorkloadHealthRequestBytes        = 512 << 10
	maxWorkloadHealthItems               = 500
	maxWorkloadHealthHelmReleases        = 100
	maxWorkloadHealthVisitedObjects      = 20000
	maxWorkloadHealthDecodedBatchBytes   = 16 << 20
	maxWorkloadHealthDecodedReleaseBytes = 2 << 20
	maxWorkloadHealthExpandedMembers     = 2000
	maxWorkloadHealthExpandedPerRelease  = 250
	maxWorkloadHealthInspectedChildren   = 4000
	maxWorkloadHealthChildrenPerWorkload = 200
	maxWorkloadHealthResponseBytes       = 1 << 20
	maxWorkloadHealthClaimIDLength       = 256
	maxWorkloadHealthNameLength          = 253
	maxWorkloadHealthUIDLength           = 128
)

type workloadHealthExpectedOwner = sveltosWorkloadExpectedOwner

type workloadHealthRequest struct {
	Items        []workloadHealthItemReq `json:"items,omitempty"`
	HelmReleases []workloadHealthHelmReq `json:"helmReleases,omitempty"`
}

type workloadHealthItemReq struct {
	ClaimID       string                        `json:"claimId"`
	Ref           health.RollupMemberRef        `json:"ref"`
	ExpectedOwner *sveltosWorkloadExpectedOwner `json:"expectedOwner,omitempty"`
	OwnerBinding  string                        `json:"ownerBinding,omitempty"`
}

type workloadHealthHelmReq struct {
	ClaimID          string `json:"claimId"`
	StorageNamespace string `json:"storageNamespace"`
	ReleaseName      string `json:"releaseName"`
	OwnerBinding     string `json:"ownerBinding,omitempty"`
}

type normalizedWorkloadHealthItem struct {
	ClaimID string
	Ref     health.RollupMemberRef
	Claim   sveltosDirectClaim
}

type normalizedWorkloadHealthHelm struct {
	ClaimID          string
	StorageNamespace string
	ReleaseName      string
	Claim            sveltosHelmClaim
}

type workloadHealthDeniedClaim struct {
	ClaimID string          `json:"claimId"`
	Source  string          `json:"source"`
	Code    readreason.Code `json:"code"`
}

type workloadHealthHelmCoverage struct {
	Status            string   `json:"status"`
	IncompleteReasons []string `json:"incompleteReasons,omitempty"`
}

type workloadHealthHelmResult struct {
	ClaimID          string                     `json:"claimId"`
	StorageNamespace string                     `json:"storageNamespace"`
	ReleaseName      string                     `json:"releaseName"`
	InventorySource  string                     `json:"inventorySource"`
	ReleaseRevision  int                        `json:"releaseRevision,omitempty"`
	Coverage         workloadHealthHelmCoverage `json:"coverage"`

	// Several releases can share a claim ID, so packing tracks their members separately.
	members []*health.RollupMember
}

type workloadHealthResponse struct {
	ObservedAt   string                      `json:"observedAt"`
	SessionGen   string                      `json:"sessionGen,omitempty"`
	Members      []health.RollupMember       `json:"members"`
	DeniedClaims []workloadHealthDeniedClaim `json:"deniedClaims"`
	HelmReleases []workloadHealthHelmResult  `json:"helmReleases"`

	TruncatedDirectClaims []string              `json:"truncatedDirectClaims,omitempty"`
	Coverage              *resourceapi.Coverage `json:"coverage"`
}

// handleWorkloadsHealth serves POST /api/workloads/health.
//
// Run modes:
//   - Local (auth off, loopback): kubeconfig identity, --namespace-scope pin, Secret policy.
//   - In-cluster shared (auth on) / Radar Hub: per-caller RBAC via preflightResourceGetFrom,
//     helmObjectScope / search.ScanAccess, and Helm storageClient under one shared 64-SAR budget.
//   - Shared without auth (0.0.0.0, auth.mode: none): direct clients that can reach the listener
//     read with Radar's ServiceAccount identity under hard scan/decode/child/response bounds;
//     requireSameOrigin blocks cross-site browser requests except configured trusted origins.
func (s *Server) handleWorkloadsHealth(w http.ResponseWriter, r *http.Request) {
	if !s.requireConnectedOrSyncing(w, r) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), workloadHealthHandlerDeadline)
	defer cancel()
	r = r.WithContext(ctx)

	var req workloadHealthRequest
	if !s.decodeJSONRequestBody(w, r, maxWorkloadHealthRequestBytes, "invalid_request", &req) {
		return
	}
	items, helmReqs, err := normalizeAndValidateWorkloadHealthRequest(&req)
	if err != nil {
		s.writeErrorCode(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}

	conn := k8s.BoundOrCurrent(ctx)
	started, startedDynamic := readCache(conn), conn.DynamicResourceCache()
	if started == nil {
		s.writeNotConnected(w)
		return
	}
	sessionGen := sveltosSessionGen(ctx, conn)

	now, user := time.Now().UTC(), auth.UserFromContext(ctx)
	budget := readscope.NewAccessBudget(readscope.MaxAccessChecks)
	r = withRequestAccessBudget(r, budget)

	eval := &workloadHealthEvaluator{
		s: s, r: r, conn: conn, cache: started, dynamic: startedDynamic, now: now,
		user: user, authenticated: user != nil && s.permCache != nil,
		warmedDynamic: map[string]bool{}, coverageGaps: map[readreason.Code]bool{},
		completedReadNS: map[string]bool{}, observations: map[resourceid.Ref]capturedObservation{},
		members: map[health.RollupMemberRef]*health.RollupMember{},
	}

	authorizedRefs := eval.authorizeDirectItems(items)
	if eval.connChanged || !sveltosCacheUnchanged(conn, started, startedDynamic) {
		s.writeCollectionFailure(w, "workloads", errReadHandlesChanged)
		return
	}
	helmRefs, helmPending := eval.prepareHelmReleases(helmReqs)
	if eval.connChanged || !sveltosCacheUnchanged(conn, started, startedDynamic) {
		s.writeCollectionFailure(w, "workloads", errReadHandlesChanged)
		return
	}
	eval.evaluateRefs(append(authorizedRefs, helmRefs...), helmPending)
	if eval.connChanged || !sveltosCacheUnchanged(conn, started, startedDynamic) || !sveltosAdmissionUnchanged(ctx, conn, sessionGen) {
		s.writeCollectionFailure(w, "workloads", errReadHandlesChanged)
		return
	}

	resp := workloadHealthResponse{
		ObservedAt: now.Format(time.RFC3339), SessionGen: sessionGen,
		Members: eval.sortedMembers(), DeniedClaims: eval.sortedDeniedClaims(),
		HelmReleases: eval.sortedHelmResults(), Coverage: eval.buildCoverage(),
	}
	raw, err := packBoundedWorkloadHealthResponse(&resp, eval, maxWorkloadHealthResponseBytes)
	if err != nil {
		s.writeErrorCode(w, http.StatusInternalServerError, "encode_error", "failed to encode response")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(raw)
	_, _ = w.Write([]byte{'\n'})
}

func canonicalizeMemberRef(in health.RollupMemberRef) health.RollupMemberRef {
	group, kind := resourceid.NormalizeGroup(strings.TrimSpace(in.Group)), strings.TrimSpace(in.Kind)
	if b, ok := resourceid.BuiltinForKind(kind); ok && strings.EqualFold(b.Group, group) {
		group, kind = b.Group, b.Kind
	} else if canon := k8s.CanonicalBuiltinKind(kind); k8s.TypedKindOwnsGroup(canon, group) {
		if k, ok := k8s.BuiltinKindForResource(canon); ok {
			kind = k
		}
	}
	return health.RollupMemberRef{
		Ref: resourceid.NewRef(group, kind, strings.TrimSpace(in.Namespace), strings.TrimSpace(in.Name)),
		UID: strings.TrimSpace(in.UID),
	}
}

func normalizeAndValidateWorkloadHealthRequest(req *workloadHealthRequest) ([]normalizedWorkloadHealthItem, []normalizedWorkloadHealthHelm, error) {
	if len(req.Items) == 0 && len(req.HelmReleases) == 0 {
		return nil, nil, errors.New("at least one item or helmRelease is required")
	}
	if len(req.Items) > maxWorkloadHealthItems {
		return nil, nil, fmt.Errorf("items exceeds maximum of %d", maxWorkloadHealthItems)
	}
	if len(req.HelmReleases) > maxWorkloadHealthHelmReleases {
		return nil, nil, fmt.Errorf("helmReleases exceeds maximum of %d", maxWorkloadHealthHelmReleases)
	}
	type directKey struct {
		claimID, ownerKind, ownerName, regCluster, ownerBinding string
		ref                                                     health.RollupMemberRef
	}
	seenItems := make(map[directKey]bool, len(req.Items))
	items := make([]normalizedWorkloadHealthItem, 0, len(req.Items))
	for i, it := range req.Items {
		claimID := strings.TrimSpace(it.ClaimID)
		if claimID == "" || len(claimID) > maxWorkloadHealthClaimIDLength {
			return nil, nil, fmt.Errorf("items[%d].claimId is required and must be <= %d bytes", i, maxWorkloadHealthClaimIDLength)
		}
		ref := canonicalizeMemberRef(it.Ref)
		if ref.Kind == "" || ref.Name == "" || len(ref.Kind) > maxWorkloadHealthNameLength || len(ref.Name) > maxWorkloadHealthNameLength || len(ref.Group) > maxWorkloadHealthNameLength {
			return nil, nil, fmt.Errorf("items[%d].ref.kind and ref.name are required", i)
		}
		if len(ref.UID) > maxWorkloadHealthUIDLength {
			return nil, nil, fmt.Errorf("items[%d].ref.uid exceeds maximum length", i)
		}
		if ref.Namespace != "" && len(validation.IsDNS1123Label(ref.Namespace)) > 0 {
			return nil, nil, fmt.Errorf("items[%d].ref.namespace %q is invalid", i, ref.Namespace)
		}
		claim, err := newSveltosDirectClaim(it.OwnerBinding, it.ExpectedOwner)
		if err != nil {
			return nil, nil, fmt.Errorf("items[%d].%v", i, err)
		}
		okind, oname, ocluster, binding := claim.dedupKey()
		dk := directKey{claimID, okind, oname, ocluster, binding, ref}
		if !seenItems[dk] {
			seenItems[dk] = true
			items = append(items, normalizedWorkloadHealthItem{ClaimID: claimID, Ref: ref, Claim: claim})
		}
	}

	type helmKey struct{ claimID, storageNS, releaseName, ownerBinding string }
	seenHelm := make(map[helmKey]bool, len(req.HelmReleases))
	helmReqs := make([]normalizedWorkloadHealthHelm, 0, len(req.HelmReleases))
	for i, hr := range req.HelmReleases {
		claimID, storageNS, relName := strings.TrimSpace(hr.ClaimID), strings.TrimSpace(hr.StorageNamespace), strings.TrimSpace(hr.ReleaseName)
		if claimID == "" || len(claimID) > maxWorkloadHealthClaimIDLength {
			return nil, nil, fmt.Errorf("helmReleases[%d].claimId is required and must be <= %d bytes", i, maxWorkloadHealthClaimIDLength)
		}
		if storageNS == "" || len(validation.IsDNS1123Label(storageNS)) > 0 {
			return nil, nil, fmt.Errorf("helmReleases[%d].storageNamespace must be a valid non-empty namespace", i)
		}
		if relName == "" || len(relName) > maxWorkloadHealthNameLength {
			return nil, nil, fmt.Errorf("helmReleases[%d].releaseName is required", i)
		}
		claim, err := newSveltosHelmClaim(hr.OwnerBinding)
		if err != nil {
			return nil, nil, fmt.Errorf("helmReleases[%d].%v", i, err)
		}
		hk := helmKey{claimID, storageNS, relName, hr.OwnerBinding}
		if !seenHelm[hk] {
			seenHelm[hk] = true
			helmReqs = append(helmReqs, normalizedWorkloadHealthHelm{ClaimID: claimID, StorageNamespace: storageNS, ReleaseName: relName, Claim: claim})
		}
	}
	return items, helmReqs, nil
}

type capturedObservation struct {
	lookup liveObjectLookup
	grade  health.WorkloadGrade
	graded bool
}

type workloadHealthEvaluator struct {
	s                    *Server
	r                    *http.Request
	conn                 *k8s.Connection
	cache                *k8s.ResourceCache
	dynamic              *k8s.DynamicResourceCache
	now                  time.Time
	user                 *auth.User
	authenticated        bool
	helmScope            *helm.ObjectScope
	helmScopeInit        bool
	warmedDynamic        map[string]bool
	expandedMembers      int
	inspectedChildren    int
	batchBudgetHit       bool
	scanBudgetHit        bool
	connChanged          bool
	scannedVisibleScope  bool
	completedClusterRead bool
	completedReadNS      map[string]bool
	coverageGaps         map[readreason.Code]bool
	observations         map[resourceid.Ref]capturedObservation
	members              map[health.RollupMemberRef]*health.RollupMember
	deniedClaims         []workloadHealthDeniedClaim
	helmResults          []workloadHealthHelmResult
}

func (e *workloadHealthEvaluator) objectScope() *helm.ObjectScope {
	if !e.helmScopeInit {
		e.helmScopeInit = true
		e.helmScope = e.s.helmObjectScope(e.r)
	}
	return e.helmScope
}

func (e *workloadHealthEvaluator) authorizeDirectGet(ref health.RollupMemberRef) (bool, readreason.Code, bool) {
	disc := e.conn.Discovery()
	isClusterScoped, _, _ := disc.ClassifyKindScope(ref.Kind, ref.Group)
	failure := e.s.preflightResourceGetFrom(e.r, e.cache, strings.ToLower(ref.Kind), ref.Namespace, ref.Name, ref.Group)
	if failure == nil {
		return true, "", isClusterScoped
	}
	if failure.code == readreason.ConnectionChanged {
		e.connChanged = true
		return false, readreason.ConnectionChanged, isClusterScoped
	}
	if failure.code == readreason.NamespaceNotFound {
		if eg, er := k8s.ExactNamespaceAccessResource(disc, ref.Kind, ref.Group); er != "" {
			if ok, checked := e.s.canReadDecision(e.r, eg, er, ref.Namespace, "get"); !ok {
				if !checked {
					return false, readreason.UserPermissionCheckFailed, false
				}
				return false, readreason.UserForbidden, false
			}
		}
		return true, "", false
	}
	return false, failure.code, isClusterScoped
}

type liveObjectLookup struct {
	obj             apiruntime.Object
	uid             string
	exists          *bool
	collectionState health.CollectionState
}

// lookupLiveObject proves absence (exists=false) only from a synced serving
// store for an existing GVR inside Radar's namespace pin. Absent CRDs, failed
// discovery, cold informers, disabled kinds, and unpinned namespaces leave
// exists nil so absence is never fabricated without collector proof.
func (e *workloadHealthEvaluator) lookupLiveObject(ref resourceid.Ref, isClusterScoped bool, kindClass health.KindClass) liveObjectLookup {
	if !isClusterScoped && k8s.ForceNamespaceScope {
		if pin := e.conn.NamespaceScopeTarget(); pin == "" || ref.Namespace != pin {
			e.coverageGaps[readreason.OutsideNamespacePin] = true
			return liveObjectLookup{collectionState: health.CollectionUnpinnedNamespace}
		}
	}
	lookupNS := ref.Namespace
	var targetNS []string
	if isClusterScoped {
		lookupNS = ""
	} else if lookupNS != "" {
		targetNS = []string{lookupNS}
	}

	plural := k8s.CanonicalBuiltinKind(ref.Kind)
	if k8s.TypedKindOwnsGroup(plural, ref.Group) {
		if obj, found, ok := e.cache.ReadableObject(plural, lookupNS, ref.Name); ok {
			e.recordCompletedRead(ref.Namespace, isClusterScoped)
			if !found {
				return liveObjectLookup{collectionState: health.CollectionSynced, exists: health.BoolPtr(false)}
			}
			return liveObjectLookup{obj: obj, uid: objectUID(obj), exists: health.BoolPtr(true), collectionState: health.CollectionSynced}
		}
		state := planCollectionState(readplan.Typed(e.cache, e.cache.PermissionResult(), plural, targetNS, isClusterScoped))
		e.recordCollectionGap(state)
		return liveObjectLookup{collectionState: state}
	}

	disc := e.conn.Discovery()
	if disc == nil || e.dynamic == nil {
		e.coverageGaps[readreason.KindSyncPending] = true
		return liveObjectLookup{collectionState: health.CollectionUnsynced}
	}
	gvr, foundGVR := disc.GetGVRWithGroup(ref.Kind, ref.Group)
	if !foundGVR {
		if e.dynamic.GetDiscoveryStatus() != k8score.CRDDiscoveryComplete || !disc.Complete() ||
			disc.GroupHadPartialDiscovery(ref.Group) || disc.LastRefreshFailed() {
			e.coverageGaps[readreason.KindSyncPending] = true
			return liveObjectLookup{collectionState: health.CollectionDiscoveryIncomplete}
		}
		e.coverageGaps[readreason.RadarKindNotCollected] = true
		return liveObjectLookup{collectionState: health.CollectionAbsentCRD}
	}

	u, found, ok := e.dynamic.ReadableObject(gvr, lookupNS, ref.Name)
	if !ok && kindClass == health.KindClassWorkload && e.r.Context().Err() == nil {
		warmKey := gvr.String() + "|" + lookupNS
		if !e.warmedDynamic[warmKey] {
			e.warmedDynamic[warmKey] = true
			_, _ = e.dynamic.ListBlockingReadOnlyContext(e.r.Context(), gvr, lookupNS, 500*time.Millisecond)
		}
		u, found, ok = e.dynamic.ReadableObject(gvr, lookupNS, ref.Name)
	}
	if ok {
		e.recordCompletedRead(ref.Namespace, isClusterScoped)
		if !found {
			return liveObjectLookup{collectionState: health.CollectionSynced, exists: health.BoolPtr(false)}
		}
		return liveObjectLookup{obj: u, uid: string(u.GetUID()), exists: health.BoolPtr(true), collectionState: health.CollectionSynced}
	}
	state := planCollectionState(readplan.Dynamic(e.dynamic, gvr, targetNS, isClusterScoped))
	e.recordCollectionGap(state)
	return liveObjectLookup{collectionState: state}
}

func (e *workloadHealthEvaluator) recordCompletedRead(namespace string, isClusterScoped bool) {
	if isClusterScoped {
		e.completedClusterRead = true
	} else if namespace != "" {
		e.completedReadNS[namespace] = true
	}
}

func (e *workloadHealthEvaluator) recordCollectionGap(state health.CollectionState) {
	if state == health.CollectionDisabled {
		e.coverageGaps[readreason.RadarKindNotCollected] = true
	} else {
		e.coverageGaps[readreason.KindSyncPending] = true
	}
}

func boundedDependents[T metav1.Object](
	e *workloadHealthEvaluator, kind, ns string, ownerUID types.UID, ownerKind string, charge func() bool,
) []T {
	if e.r.Context().Err() != nil {
		e.batchBudgetHit = true
		return nil
	}
	objs, ok := e.cache.ReadableDependents(kind, []string{ns}, string(ownerUID))
	if !ok {
		e.coverageGaps[readreason.KindSyncPending] = true
		return nil
	}
	matched := make([]T, 0, len(objs))
	for _, raw := range objs {
		if typed, isT := raw.(T); isT && health.IsControlledBy(typed, ownerUID, ownerKind) {
			matched = append(matched, typed)
		}
	}
	slices.SortFunc(matched, func(a, b T) int {
		return cmp.Or(cmp.Compare(a.GetName(), b.GetName()), cmp.Compare(string(a.GetUID()), string(b.GetUID())))
	})
	out := matched[:0]
	for _, item := range matched {
		if !charge() {
			break
		}
		out = append(out, item)
	}
	return out
}

func (e *workloadHealthEvaluator) gradeLiveWorkload(obj apiruntime.Object) health.WorkloadGrade {
	if cj, ok := obj.(*batchv1.CronJob); ok {
		return e.gradeCronJob(cj)
	}
	return health.GradeWorkloadWithPods(obj, e.activePodsForWorkload(obj), e.now)
}

func (e *workloadHealthEvaluator) gradeCronJob(cj *batchv1.CronJob) health.WorkloadGrade {
	if cj == nil || e.cache == nil {
		return health.GradeWorkloadWithPods(cj, nil, e.now)
	}
	if e.r.Context().Err() != nil || e.inspectedChildren >= maxWorkloadHealthInspectedChildren {
		e.batchBudgetHit = true
		return health.GradeWorkloadWithPods(cj, nil, e.now)
	}
	ns, uid, perWorkload := cj.GetNamespace(), cj.GetUID(), 0
	if uid == "" || ns == "" {
		return health.GradeWorkloadWithPods(cj, nil, e.now)
	}
	charge := func() bool {
		if e.r.Context().Err() != nil || perWorkload >= maxWorkloadHealthChildrenPerWorkload || e.inspectedChildren >= maxWorkloadHealthInspectedChildren {
			e.batchBudgetHit = true
			return false
		}
		perWorkload++
		e.inspectedChildren++
		return true
	}
	selectedJobs := health.ActiveOrLatestJobsForCronJob(cj, boundedDependents[*batchv1.Job](e, "jobs", ns, uid, "CronJob", charge))
	podsByJob := make(map[types.UID][]*corev1.Pod, len(selectedJobs))
	for _, j := range selectedJobs {
		if j == nil || j.UID == "" {
			continue
		}
		if jv := health.Workload(j, e.now); jv.Level == health.LevelNeutral && jv.Reason == "Completed" {
			continue
		}
		podsByJob[j.UID] = boundedDependents[*corev1.Pod](e, "pods", ns, j.UID, "Job", charge)
	}
	return health.GradeCronJobWithJobs(cj, selectedJobs, podsByJob, e.now)
}

func (e *workloadHealthEvaluator) activePodsForWorkload(obj apiruntime.Object) []*corev1.Pod {
	if obj == nil || e.cache == nil {
		return nil
	}
	if e.r.Context().Err() != nil || e.inspectedChildren >= maxWorkloadHealthInspectedChildren {
		e.batchBudgetHit = true
		return nil
	}
	acc, err := apimeta.Accessor(obj)
	if err != nil || acc.GetUID() == "" || acc.GetNamespace() == "" {
		return nil
	}
	ns, uid, perWorkload := acc.GetNamespace(), acc.GetUID(), 0
	charge := func() bool {
		if e.r.Context().Err() != nil || perWorkload >= maxWorkloadHealthChildrenPerWorkload || e.inspectedChildren >= maxWorkloadHealthInspectedChildren {
			e.batchBudgetHit = true
			return false
		}
		perWorkload++
		e.inspectedChildren++
		return true
	}
	type podOwner struct {
		uid  types.UID
		kind string
	}
	collectPods := func(owners ...podOwner) []*corev1.Pod {
		var pods []*corev1.Pod
		for _, ow := range owners {
			if ow.uid != "" {
				pods = append(pods, boundedDependents[*corev1.Pod](e, "pods", ns, ow.uid, ow.kind, charge)...)
			}
		}
		return pods
	}
	collectRS := func(ownerKind string, selectActive func([]*appsv1.ReplicaSet) []*appsv1.ReplicaSet) []*corev1.Pod {
		activeRS := selectActive(boundedDependents[*appsv1.ReplicaSet](e, "replicasets", ns, uid, ownerKind, charge))
		owners := make([]podOwner, 0, len(activeRS))
		for _, rs := range activeRS {
			owners = append(owners, podOwner{rs.UID, "ReplicaSet"})
		}
		return collectPods(owners...)
	}

	switch o := obj.(type) {
	case *appsv1.Deployment:
		return collectRS("Deployment", func(rs []*appsv1.ReplicaSet) []*appsv1.ReplicaSet {
			return health.ActiveReplicaSetsForDeployment(o, rs)
		})
	case *appsv1.StatefulSet:
		return collectPods(podOwner{uid, "StatefulSet"})
	case *appsv1.DaemonSet:
		return collectPods(podOwner{uid, "DaemonSet"})
	case *appsv1.ReplicaSet:
		return collectPods(podOwner{uid, "ReplicaSet"})
	case *batchv1.Job:
		if jv := health.Workload(o, e.now); jv.Level == health.LevelNeutral && jv.Reason == "Completed" {
			return nil
		}
		return collectPods(podOwner{uid, "Job"})
	case *unstructured.Unstructured:
		if strings.EqualFold(o.GetKind(), "Rollout") && resourceid.GroupFromAPIVersion(o.GetAPIVersion()) == "argoproj.io" {
			return collectRS("Rollout", func(rs []*appsv1.ReplicaSet) []*appsv1.ReplicaSet { return health.ActiveReplicaSetsForRollout(o, rs) })
		}
	}
	return nil
}

type authorizedWorkloadRef struct {
	ref             health.RollupMemberRef
	kindClass       health.KindClass
	isClusterScoped bool
	claimID         string
	source          string
	direct          *sveltosDirectClaim
	helmAttr        health.ClaimAttribution
	helmResultIdx   int
}

func (e *workloadHealthEvaluator) observeLiveObject(ref resourceid.Ref, isClusterScoped bool, kindClass health.KindClass) capturedObservation {
	if obs, ok := e.observations[ref]; ok {
		return obs
	}
	lookup := e.lookupLiveObject(ref, isClusterScoped, kindClass)
	obs := capturedObservation{lookup: lookup}
	if kindClass == health.KindClassWorkload && lookup.exists != nil {
		if *lookup.exists && lookup.obj != nil {
			obs.grade = e.gradeLiveWorkload(lookup.obj)
			obs.graded = true
		} else if !*lookup.exists && lookup.collectionState == health.CollectionSynced {
			obs.grade = health.WorkloadGrade{Level: health.FleetUnhealthy, Reason: "Missing"}
			obs.graded = true
		}
	}
	e.observations[ref] = obs
	return obs
}

func (e *workloadHealthEvaluator) authorizeDirectItems(items []normalizedWorkloadHealthItem) []authorizedWorkloadRef {
	authorized := make([]authorizedWorkloadRef, 0, len(items))
	for i := range items {
		it := items[i]
		if e.r.Context().Err() != nil {
			e.batchBudgetHit = true
			return authorized
		}
		allowed, denyCode, isClusterScoped := e.authorizeDirectGet(it.Ref)
		if e.connChanged {
			return nil
		}
		if !allowed {
			e.coverageGaps[denyCode] = true
			e.deniedClaims = append(e.deniedClaims, workloadHealthDeniedClaim{ClaimID: it.ClaimID, Source: "direct", Code: denyCode})
			continue
		}
		kindClass := health.ClassifyKind(it.Ref.Group, it.Ref.Kind)
		if kindClass == health.KindClassNonWorkload {
			continue
		}
		claimCopy := it.Claim
		authorized = append(authorized, authorizedWorkloadRef{
			ref: it.Ref, kindClass: kindClass, isClusterScoped: isClusterScoped,
			claimID: it.ClaimID, source: "direct", direct: &claimCopy, helmResultIdx: -1,
		})
	}
	return authorized
}

func (e *workloadHealthEvaluator) evaluateRefs(refs []authorizedWorkloadRef, helmPending []workloadHealthHelmResult) {
	perReleaseCount := make([]int, len(helmPending))
	for _, r := range refs {
		if e.r.Context().Err() != nil {
			e.batchBudgetHit = true
			if r.helmResultIdx >= 0 {
				helmPending[r.helmResultIdx].Coverage = addHelmPartialReason(helmPending[r.helmResultIdx].Coverage, "batch_budget_exceeded")
				continue
			}
			break
		}
		if r.helmResultIdx >= 0 && perReleaseCount[r.helmResultIdx] >= maxWorkloadHealthExpandedPerRelease {
			helmPending[r.helmResultIdx].Coverage = addHelmPartialReason(helmPending[r.helmResultIdx].Coverage, "release_budget_exceeded")
			continue
		}
		obs := e.observeLiveObject(r.ref.Ref, r.isClusterScoped, r.kindClass)
		var claim health.RollupMemberClaim
		if r.direct != nil {
			attr, clusterStamped, stampKey := r.direct.MatchDirect(r.ref.UID, obs.lookup.obj)
			claim = health.RollupMemberClaim{
				ClaimID: r.claimID, Source: "direct", Attribution: attr,
				ClusterStamped: clusterStamped, StampKey: stampKey,
			}
			if obs.lookup.exists != nil && !*obs.lookup.exists && r.ref.UID != "" {
				claim.RequestedUID = r.ref.UID
			}
		} else {
			claim = health.RollupMemberClaim{ClaimID: r.claimID, Source: "helm", Attribution: r.helmAttr}
		}
		member := e.recordMemberClaim(r.ref, r.kindClass, obs, claim)
		if member == nil {
			e.batchBudgetHit = true
			if r.helmResultIdx >= 0 {
				helmPending[r.helmResultIdx].Coverage = addHelmPartialReason(helmPending[r.helmResultIdx].Coverage, "batch_budget_exceeded")
			}
			continue
		}
		if r.helmResultIdx >= 0 {
			perReleaseCount[r.helmResultIdx]++
			hr := &helmPending[r.helmResultIdx]
			hr.members = append(hr.members, member)
		}
	}
	e.helmResults = append(e.helmResults, helmPending...)
}

func addHelmPartialReason(cov workloadHealthHelmCoverage, reason string) workloadHealthHelmCoverage {
	reasons := appendUniqueReason(slices.Clone(cov.IncompleteReasons), reason)
	slices.Sort(reasons)
	return workloadHealthHelmCoverage{Status: "partial", IncompleteReasons: reasons}
}

func (e *workloadHealthEvaluator) prepareHelmReleases(reqs []normalizedWorkloadHealthHelm) ([]authorizedWorkloadRef, []workloadHealthHelmResult) {
	if len(reqs) == 0 {
		return nil, nil
	}
	byNS := map[string][]normalizedWorkloadHealthHelm{}
	var namespaces []string
	for _, hr := range reqs {
		if _, exists := byNS[hr.StorageNamespace]; !exists {
			namespaces = append(namespaces, hr.StorageNamespace)
		}
		byNS[hr.StorageNamespace] = append(byNS[hr.StorageNamespace], hr)
	}
	slices.Sort(namespaces)

	var fallbackReqs []normalizedWorkloadHealthHelm
	type storedRel struct {
		req      normalizedWorkloadHealthHelm
		manifest helm.StoredReleaseManifest
	}
	var storageReleases []storedRel
	batchRemainingDecode := int64(maxWorkloadHealthDecodedBatchBytes)
	helmClient := helm.GetClient(e.r.Context())

	clusterSecretAllowed, clusterSecretChecked := false, false
	if e.authenticated {
		clusterSecretAllowed, clusterSecretChecked = e.s.canReadDecision(e.r, "", "secrets", "", "list")
	}

	for _, storageNS := range namespaces {
		if e.r.Context().Err() != nil {
			e.batchBudgetHit = true
			break
		}
		nsReqs := byNS[storageNS]
		if k8s.ForceNamespaceScope {
			if pin := e.conn.NamespaceScopeTarget(); pin == "" || storageNS != pin {
				e.coverageGaps[readreason.OutsideNamespacePin] = true
				for _, hr := range nsReqs {
					e.helmResults = append(e.helmResults, partialHelmResult(hr, "none", string(readreason.OutsideNamespacePin)))
				}
				continue
			}
		}
		if k8s.OwnSecretReadBlocked(e.user) {
			fallbackReqs = append(fallbackReqs, nsReqs...)
			continue
		}
		if e.authenticated && !clusterSecretAllowed {
			if !clusterSecretChecked {
				fallbackReqs = append(fallbackReqs, nsReqs...)
				continue
			}
			if ok, checked := e.s.canReadDecision(e.r, "", "secrets", storageNS, "list"); !ok || !checked {
				fallbackReqs = append(fallbackReqs, nsReqs...)
				continue
			}
		}
		if helmClient == nil {
			for _, hr := range nsReqs {
				e.helmResults = append(e.helmResults, partialHelmResult(hr, "none", string(readreason.ReadError)))
			}
			continue
		}
		relNames := make([]string, len(nsReqs))
		for i, hr := range nsReqs {
			relNames[i] = hr.ReleaseName
		}
		manifests, err := helmClient.ReadStoredReleaseManifests(
			e.r.Context(), storageNS, relNames, e.user, maxWorkloadHealthDecodedReleaseBytes, &batchRemainingDecode,
		)
		if err != nil {
			if helm.ReleaseReadDeniedForCaller(err) || errors.Is(err, k8s.ErrSecretCollectionDisabled) {
				fallbackReqs = append(fallbackReqs, nsReqs...)
				continue
			}
			reason := string(readreason.ReadError)
			if apierrors.IsUnauthorized(err) || k8s.IsUserTokenRequired(err.Error()) || strings.Contains(err.Error(), "cannot impersonate") {
				reason = "auth_failed"
				e.coverageGaps[readreason.UserPermissionCheckFailed] = true
			}
			for _, hr := range nsReqs {
				e.helmResults = append(e.helmResults, partialHelmResult(hr, "none", reason))
			}
			continue
		}
		for _, hr := range nsReqs {
			storageReleases = append(storageReleases, storedRel{req: hr, manifest: manifests[hr.ReleaseName]})
		}
	}

	var refs []authorizedWorkloadRef
	var pending []workloadHealthHelmResult
	scope, disc := e.objectScope(), e.conn.Discovery()

	for _, rel := range storageReleases {
		hr, m := rel.req, rel.manifest
		var reasons []string
		if m.Status != helm.StoredReleaseComplete {
			reasons = appendUniqueReason(reasons, "release_unchecked")
		}
		if m.ParseErrors > 0 {
			reasons = appendUniqueReason(reasons, "manifest_parse_error")
		}
		verified := m.Revision > 0 && m.Status == helm.StoredReleaseComplete
		attr := hr.Claim.MatchHelm(verified)

		resIdx := len(pending)
		cov := workloadHealthHelmCoverage{Status: "complete"}
		if len(reasons) > 0 {
			slices.Sort(reasons)
			cov = workloadHealthHelmCoverage{Status: "partial", IncompleteReasons: reasons}
		}
		pending = append(pending, workloadHealthHelmResult{
			ClaimID: hr.ClaimID, StorageNamespace: hr.StorageNamespace, ReleaseName: hr.ReleaseName,
			InventorySource: "helm_storage", ReleaseRevision: m.Revision, Coverage: cov,
		})

		type cand struct {
			ref                       resourceid.Ref
			kindClass                 health.KindClass
			isClusterScoped, exactSAR bool
		}
		var candidates []cand
		var toResolve []search.ObjectRef
		for _, rawRef := range m.Resources {
			canon := canonicalizeMemberRef(health.RollupMemberRef{Ref: rawRef}).Ref
			kindClass := health.ClassifyKind(canon.Group, canon.Kind)
			if kindClass == health.KindClassNonWorkload {
				continue
			}
			isClusterScoped, _, _ := disc.ClassifyKindScope(canon.Kind, canon.Group)
			if isClusterScoped {
				candidates = append(candidates, cand{ref: canon, kindClass: kindClass, isClusterScoped: true, exactSAR: true})
				toResolve = append(toResolve, search.ObjectRef{Kind: canon.Kind, Group: canon.Group})
				continue
			}
			if canon.Namespace == "" || (scope != nil && (scope.Access.NamespaceCheckFailed || (scope.Access.Selection.Namespaces != nil && !slices.Contains(scope.Access.Selection.Namespaces, canon.Namespace)))) {
				continue
			}
			if _, exactRes := k8s.ExactNamespaceAccessResource(disc, canon.Kind, canon.Group); exactRes != "" {
				candidates = append(candidates, cand{ref: canon, kindClass: kindClass, exactSAR: true})
				toResolve = append(toResolve, search.ObjectRef{Kind: canon.Kind, Group: canon.Group, Namespace: canon.Namespace})
			} else {
				candidates = append(candidates, cand{ref: canon, kindClass: kindClass})
			}
		}

		var resolvedAccess search.ScanAccess
		if scope != nil && len(toResolve) > 0 {
			resolvedAccess = scope.Access.Resolve(toResolve)
		}
		for _, c := range candidates {
			if c.exactSAR && scope != nil {
				if ok, _ := resolvedAccess.PermitsObject(c.ref.Kind, c.ref.Group, c.ref.Namespace); !ok {
					continue
				}
			}
			refs = append(refs, authorizedWorkloadRef{
				ref: health.RollupMemberRef{Ref: c.ref}, kindClass: c.kindClass, isClusterScoped: c.isClusterScoped,
				claimID: hr.ClaimID, source: "helm", helmAttr: attr, helmResultIdx: resIdx,
			})
		}
	}

	if len(fallbackReqs) > 0 {
		fbRefs, fbPending := e.prepareFallbackHelmReleases(fallbackReqs, len(pending))
		refs = append(refs, fbRefs...)
		pending = append(pending, fbPending...)
	}
	return refs, pending
}

func appendUniqueReason(reasons []string, r string) []string {
	if r != "" && !slices.Contains(reasons, r) {
		return append(reasons, r)
	}
	return reasons
}

func (e *workloadHealthEvaluator) prepareFallbackHelmReleases(fallbackReqs []normalizedWorkloadHealthHelm, idxOffset int) ([]authorizedWorkloadRef, []workloadHealthHelmResult) {
	obsScan, err := helm.ScanObservedBatch(e.r.Context(), e.objectScope(), maxWorkloadHealthVisitedObjects, func(kind, group string) bool {
		return health.ClassifyKind(group, kind) == health.KindClassNonWorkload
	})
	if err != nil {
		if errors.Is(err, helm.ErrConnectionChanged) {
			e.connChanged = true
			return nil, nil
		}
		reason := string(readreason.ReadError)
		if errors.Is(err, helm.ErrObjectsUnavailable) {
			reason = string(readreason.KindSyncPending)
		}
		for _, hr := range fallbackReqs {
			e.helmResults = append(e.helmResults, partialHelmResult(hr, "stamped_objects", "helm_storage_denied", reason))
		}
		return nil, nil
	}
	if obsScan.ScanBudgetExceeded() {
		e.scanBudgetHit = true
	}
	e.scannedVisibleScope = true
	disc := e.conn.Discovery()

	var refs []authorizedWorkloadRef
	var pending []workloadHealthHelmResult
	for _, hr := range fallbackReqs {
		reasons := []string{"helm_storage_denied"}
		if obsScan.ScanBudgetExceeded() {
			reasons = appendUniqueReason(reasons, "scan_budget_exceeded")
		}
		if obsScan.Coverage().Status != resourceapi.CoverageComplete {
			reasons = appendUniqueReason(reasons, "observed_scan_partial")
		}
		objRefs, resolution := obsScan.ResolveReleaseInStorage(hr.StorageNamespace, hr.ReleaseName)
		if resolution == helm.ObservedStorageAmbiguous {
			e.helmResults = append(e.helmResults, partialHelmResult(hr, "stamped_objects", appendUniqueReason(reasons, "ambiguous_storage_mapping")...))
			continue
		}
		if resolution == helm.ObservedStorageMappingIncomplete {
			e.helmResults = append(e.helmResults, partialHelmResult(hr, "stamped_objects", appendUniqueReason(reasons, "observed_scan_partial")...))
			continue
		}
		resIdx := idxOffset + len(pending)
		slices.Sort(reasons)
		pending = append(pending, workloadHealthHelmResult{
			ClaimID: hr.ClaimID, StorageNamespace: hr.StorageNamespace, ReleaseName: hr.ReleaseName,
			InventorySource: "stamped_objects", Coverage: workloadHealthHelmCoverage{Status: "partial", IncompleteReasons: reasons},
		})
		attr := hr.Claim.MatchHelm(false)
		for _, rawRef := range objRefs {
			ref := canonicalizeMemberRef(health.RollupMemberRef{Ref: rawRef}).Ref
			kindClass := health.ClassifyKind(ref.Group, ref.Kind)
			if kindClass == health.KindClassNonWorkload {
				continue
			}
			isClusterScoped, _, _ := disc.ClassifyKindScope(ref.Kind, ref.Group)
			refs = append(refs, authorizedWorkloadRef{
				ref: health.RollupMemberRef{Ref: ref}, kindClass: kindClass, isClusterScoped: isClusterScoped,
				claimID: hr.ClaimID, source: "helm", helmAttr: attr, helmResultIdx: resIdx,
			})
		}
	}
	return refs, pending
}

func partialHelmResult(hr normalizedWorkloadHealthHelm, source string, reasons ...string) workloadHealthHelmResult {
	r := slices.Clone(reasons)
	slices.Sort(r)
	return workloadHealthHelmResult{
		ClaimID: hr.ClaimID, StorageNamespace: hr.StorageNamespace, ReleaseName: hr.ReleaseName,
		InventorySource: source, Coverage: workloadHealthHelmCoverage{Status: "partial", IncompleteReasons: r},
	}
}

func (e *workloadHealthEvaluator) recordMemberClaim(
	ref health.RollupMemberRef, kindClass health.KindClass, obs capturedObservation, claim health.RollupMemberClaim,
) *health.RollupMember {
	uid := obs.lookup.uid
	if obs.lookup.exists != nil && !*obs.lookup.exists {
		uid = ""
	}
	key := health.RollupMemberRef{Ref: ref.Ref, UID: uid}
	if existing := e.members[key]; existing != nil {
		for _, c := range existing.Claims {
			if c.ClaimID == claim.ClaimID && c.Source == claim.Source {
				return existing
			}
		}
		existing.Claims = append(existing.Claims, claim)
		return existing
	}
	if e.expandedMembers >= maxWorkloadHealthExpandedMembers {
		return nil
	}
	e.expandedMembers++

	m := &health.RollupMember{
		Ref: key, KindClass: kindClass, CollectionState: obs.lookup.collectionState,
		Exists: obs.lookup.exists, Claims: []health.RollupMemberClaim{claim},
	}
	if obs.graded {
		m.Level, m.Reason, m.PodName, m.RolloutPhase = obs.grade.Level, obs.grade.Reason, obs.grade.PodName, obs.grade.RolloutPhase
	}
	e.members[key] = m
	return m
}

func (e *workloadHealthEvaluator) sortedMembers() []health.RollupMember {
	out := make([]health.RollupMember, 0, len(e.members))
	for _, m := range e.members {
		slices.SortFunc(m.Claims, func(a, b health.RollupMemberClaim) int {
			return cmp.Or(cmp.Compare(a.ClaimID, b.ClaimID), cmp.Compare(a.Source, b.Source))
		})
		out = append(out, *m)
	}
	slices.SortFunc(out, func(a, b health.RollupMember) int {
		return cmp.Or(
			cmp.Compare(a.Ref.Group, b.Ref.Group), cmp.Compare(a.Ref.Kind, b.Ref.Kind),
			cmp.Compare(a.Ref.Namespace, b.Ref.Namespace), cmp.Compare(a.Ref.Name, b.Ref.Name),
			cmp.Compare(a.Ref.UID, b.Ref.UID),
		)
	})
	return out
}

func (e *workloadHealthEvaluator) sortedDeniedClaims() []workloadHealthDeniedClaim {
	if len(e.deniedClaims) == 0 {
		return []workloadHealthDeniedClaim{}
	}
	out := slices.Clone(e.deniedClaims)
	slices.SortFunc(out, func(a, b workloadHealthDeniedClaim) int {
		return cmp.Or(cmp.Compare(a.ClaimID, b.ClaimID), cmp.Compare(a.Source, b.Source), cmp.Compare(string(a.Code), string(b.Code)))
	})
	return out
}

func (e *workloadHealthEvaluator) sortedHelmResults() []workloadHealthHelmResult {
	if len(e.helmResults) == 0 {
		return []workloadHealthHelmResult{}
	}
	out := slices.Clone(e.helmResults)
	slices.SortFunc(out, func(a, b workloadHealthHelmResult) int {
		return cmp.Or(cmp.Compare(a.ClaimID, b.ClaimID), cmp.Compare(a.StorageNamespace, b.StorageNamespace), cmp.Compare(a.ReleaseName, b.ReleaseName))
	})
	return out
}

func (e *workloadHealthEvaluator) buildCoverage() *resourceapi.Coverage {
	selection, selCode := e.s.requestNamespaceSelection(e.r, e.cache, nil)
	if selCode != "" {
		e.coverageGaps[selCode] = true
	}
	for _, g := range selection.Gaps {
		e.coverageGaps[g.Code] = true
	}
	for _, hr := range e.helmResults {
		if hr.Coverage.Status != "complete" {
			r := hr.Coverage.IncompleteReasons
			switch {
			case slices.Contains(r, "helm_storage_denied"):
				e.coverageGaps[readreason.UserForbidden] = true
			case slices.Contains(r, "auth_failed"):
				e.coverageGaps[readreason.UserPermissionCheckFailed] = true
			case slices.Contains(r, string(readreason.OutsideNamespacePin)):
				e.coverageGaps[readreason.OutsideNamespacePin] = true
			case slices.Contains(r, "manifest_truncated") || slices.Contains(r, "batch_budget_exceeded") || slices.Contains(r, "release_budget_exceeded") || slices.Contains(r, "scan_budget_exceeded"):
				e.coverageGaps[readreason.ListTooLarge] = true
			default:
				e.coverageGaps[readreason.ReadError] = true
			}
		}
	}
	if e.batchBudgetHit || e.scanBudgetHit {
		e.coverageGaps[readreason.ListTooLarge] = true
	}

	codes := make([]readreason.Code, 0, len(e.coverageGaps))
	for code := range e.coverageGaps {
		codes = append(codes, code)
	}
	slices.Sort(codes)
	gaps := make([]resourceapi.Gap, len(codes))
	for i, code := range codes {
		gaps[i] = resourceapi.Gap{Code: code, Namespaces: resourceapi.UnknownNames()}
	}

	completed := sortedSetKeys(e.completedReadNS)
	status := resourceapi.CoverageComplete
	if len(gaps) > 0 {
		status = resourceapi.CoveragePartial
	}
	nsScope := func(names []string) resourceapi.Scope {
		return resourceapi.Scope{Type: resourceapi.ScopeNamespaces, Namespaces: resourceapi.Names(names, resourceapi.RESTSetLimit)}
	}
	scope := resourceapi.Scope{Type: resourceapi.ScopeAllNamespaces}
	var readScope *resourceapi.Scope

	if status == resourceapi.CoverageComplete {
		switch {
		case !e.scannedVisibleScope && len(completed) > 0:
			scope = nsScope(completed)
		case !e.scannedVisibleScope && e.completedClusterRead:
			scope = resourceapi.Scope{Type: resourceapi.ScopeCluster}
		case len(selection.Namespaces) > 0:
			scope = nsScope(selection.Namespaces)
		}
		sc := scope
		readScope = &sc
	} else {
		if len(selection.Namespaces) > 0 {
			scope = nsScope(selection.Namespaces)
		}
		if selCode == "" {
			switch {
			case e.scannedVisibleScope && selection.Namespaces == nil:
				readScope = &resourceapi.Scope{Type: resourceapi.ScopeAllNamespaces}
			case e.scannedVisibleScope && len(selection.Namespaces) > 0:
				sc := nsScope(selection.Namespaces)
				readScope = &sc
			case len(completed) > 0:
				sc := nsScope(completed)
				readScope = &sc
			}
		}
	}
	return &resourceapi.Coverage{Status: status, Scope: scope, NarrowedBy: selection.NarrowedBy, Read: readScope, Gaps: gaps}
}

func packBoundedWorkloadHealthResponse(resp *workloadHealthResponse, eval *workloadHealthEvaluator, maxBytes int) ([]byte, error) {
	raw, err := json.Marshal(resp)
	if err != nil || len(raw)+1 <= maxBytes {
		return raw, err
	}
	eval.coverageGaps[readreason.ResponseTruncated] = true
	resp.Coverage = eval.buildCoverage()

	truncatedDirect := make(map[string]bool)
	for len(resp.Members) > 0 {
		keep := len(resp.Members) / 2
		omitted := make(map[health.RollupMemberRef]bool, len(resp.Members)-keep)
		for _, member := range resp.Members[keep:] {
			omitted[member.Ref] = true
			for _, claim := range member.Claims {
				if claim.Source == "direct" {
					truncatedDirect[claim.ClaimID] = true
				}
			}
		}
		resp.Members = resp.Members[:keep]
		resp.TruncatedDirectClaims = sortedSetKeys(truncatedDirect)
		for i := range resp.HelmReleases {
			hr := &resp.HelmReleases[i]
			if slices.ContainsFunc(hr.members, func(member *health.RollupMember) bool { return omitted[member.Ref] }) {
				hr.Coverage = addHelmPartialReason(hr.Coverage, string(readreason.ResponseTruncated))
			}
		}
		cand, mErr := json.Marshal(resp)
		if mErr != nil {
			return nil, mErr
		}
		if len(cand)+1 <= maxBytes {
			return cand, nil
		}
	}
	resp.Members = []health.RollupMember{}
	resp.DeniedClaims = []workloadHealthDeniedClaim{}
	resp.HelmReleases = []workloadHealthHelmResult{}
	resp.TruncatedDirectClaims = nil
	raw, err = json.Marshal(resp)
	if err == nil && len(raw)+1 > maxBytes {
		return nil, errors.New("workload health coverage exceeds the response size limit")
	}
	return raw, err
}

func objectUID(obj apiruntime.Object) string {
	if obj == nil {
		return ""
	}
	if acc, err := apimeta.Accessor(obj); err == nil {
		return string(acc.GetUID())
	}
	return ""
}

func planCollectionState(plan readplan.Plan) health.CollectionState {
	for _, p := range plan.Partitions {
		if p.Verdict.State == readplan.OutsideCollection ||
			p.Verdict.Code == readreason.RadarKindNotCollected ||
			p.Verdict.Code == readreason.RadarForbidden ||
			p.Verdict.Code == readreason.RadarNamespaceNotCollected {
			return health.CollectionDisabled
		}
	}
	return health.CollectionUnsynced
}
