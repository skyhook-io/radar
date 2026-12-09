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
	"sync/atomic"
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
	"github.com/skyhook-io/radar/pkg/gitops"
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
	maxWorkloadHealthExpandedPerRelease  = 500
	maxWorkloadHealthInspectedChildren   = 4000
	maxWorkloadHealthChildrenPerWorkload = 200
	maxWorkloadHealthResponseBytes       = 1 << 20
	maxWorkloadHealthClaimIDLength       = 256
	maxWorkloadHealthNameLength          = 253
	maxWorkloadHealthUIDLength           = 128
)

type workloadHealthRequest struct {
	Items        []workloadHealthItemReq `json:"items,omitempty"`
	HelmReleases []workloadHealthHelmReq `json:"helmReleases,omitempty"`
}

type workloadHealthExpectedOwner struct {
	Kind              string `json:"kind"`
	Name              string `json:"name"`
	RegisteredCluster string `json:"registeredCluster,omitempty"`
}

type workloadHealthItemReq struct {
	ClaimID       string                       `json:"claimId"`
	Ref           health.RollupMemberRef       `json:"ref"`
	ExpectedOwner *workloadHealthExpectedOwner `json:"expectedOwner,omitempty"`
	OwnerBinding  string                       `json:"ownerBinding,omitempty"`
}

type workloadHealthHelmReq struct {
	ClaimID          string `json:"claimId"`
	StorageNamespace string `json:"storageNamespace"`
	ReleaseName      string `json:"releaseName"`
	OwnerBinding     string `json:"ownerBinding,omitempty"`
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
}

type workloadHealthResponse struct {
	ObservedAt    string                      `json:"observedAt"`
	SessionGen    string                      `json:"sessionGen"`
	AuthExpiresAt string                      `json:"authExpiresAt,omitempty"`
	Members       []health.RollupMember       `json:"members"`
	DeniedClaims  []workloadHealthDeniedClaim `json:"deniedClaims"`
	HelmReleases  []workloadHealthHelmResult  `json:"helmReleases"`
	HasMore       bool                        `json:"hasMore"`
	Coverage      *resourceapi.Coverage       `json:"coverage"`
}

// handleWorkloadsHealth serves POST /api/workloads/health.
//
// Run modes:
//   - Local (auth off, loopback): kubeconfig identity, --namespace-scope pin, Secret policy, no authExpiresAt.
//   - In-cluster shared (auth on) / Radar Hub: per-caller RBAC via preflightResourceGetFrom,
//     helmObjectScope / search.ScanAccess, and Helm storageClient under one shared 64-SAR budget;
//     authExpiresAt is the earliest expiry across evaluated decisions and omitted on any non-reusable
//     or unanswered decision.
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

	now, sessionGen, user := time.Now().UTC(), connectionSessionGen(conn), auth.UserFromContext(ctx)
	tracker := &authExpiryTracker{}
	if user == nil || s.permCache == nil {
		tracker.markNonReusable()
	}
	budget := new(atomic.Int32)
	budget.Store(readscope.MaxAccessChecks)
	r = withRequestAuthState(r, tracker, budget)

	eval := &workloadHealthEvaluator{
		s: s, r: r, conn: conn, cache: started, dynamic: startedDynamic, now: now,
		user: user, authenticated: user != nil && s.permCache != nil, tracker: tracker,
		warmedDynamic: map[string]bool{}, coverageGaps: map[readreason.Code]bool{},
		completedReadNS: map[string]bool{}, members: map[health.RollupMemberRef]*health.RollupMember{},
	}

	eval.evaluateDirectItems(items)
	if eval.connChanged || !sveltosCacheUnchanged(conn, started, startedDynamic) {
		s.writeCollectionFailure(w, "workloads", errReadHandlesChanged)
		return
	}
	eval.evaluateHelmReleases(helmReqs)
	if eval.connChanged || !sveltosCacheUnchanged(conn, started, startedDynamic) {
		s.writeCollectionFailure(w, "workloads", errReadHandlesChanged)
		return
	}

	resp := workloadHealthResponse{
		ObservedAt: now.Format(time.RFC3339), SessionGen: sessionGen, AuthExpiresAt: tracker.expiresAt(),
		Members: eval.sortedMembers(), DeniedClaims: eval.sortedDeniedClaims(),
		HelmReleases: eval.sortedHelmResults(), HasMore: false, Coverage: eval.buildCoverage(),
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

func normalizeAndValidateWorkloadHealthRequest(req *workloadHealthRequest) ([]workloadHealthItemReq, []workloadHealthHelmReq, error) {
	if len(req.Items) == 0 && len(req.HelmReleases) == 0 {
		return nil, nil, errors.New("at least one item or helmRelease is required")
	}
	if len(req.Items) > maxWorkloadHealthItems {
		return nil, nil, fmt.Errorf("items exceeds maximum of %d", maxWorkloadHealthItems)
	}
	if len(req.HelmReleases) > maxWorkloadHealthHelmReleases {
		return nil, nil, fmt.Errorf("helmReleases exceeds maximum of %d", maxWorkloadHealthHelmReleases)
	}
	validBinding := func(v string) bool { return v == "" || v == "bound" || v == "unverified" || v == "mismatch" }

	type directKey struct {
		claimID, ownerKind, ownerName, regCluster, ownerBinding string
		ref                                                     health.RollupMemberRef
	}
	seenItems := make(map[directKey]bool, len(req.Items))
	items := make([]workloadHealthItemReq, 0, len(req.Items))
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
		if !validBinding(it.OwnerBinding) {
			return nil, nil, fmt.Errorf("items[%d].ownerBinding %q is invalid", i, it.OwnerBinding)
		}
		var owner *workloadHealthExpectedOwner
		var okind, oname, ocluster string
		if it.ExpectedOwner != nil {
			okind, oname, ocluster = strings.TrimSpace(it.ExpectedOwner.Kind), strings.TrimSpace(it.ExpectedOwner.Name), strings.TrimSpace(it.ExpectedOwner.RegisteredCluster)
			if len(okind) > maxWorkloadHealthNameLength || len(oname) > maxWorkloadHealthNameLength || len(ocluster) > maxWorkloadHealthNameLength {
				return nil, nil, fmt.Errorf("items[%d].expectedOwner fields exceed maximum length", i)
			}
			owner = &workloadHealthExpectedOwner{Kind: okind, Name: oname, RegisteredCluster: ocluster}
		}
		dk := directKey{claimID, okind, oname, ocluster, it.OwnerBinding, ref}
		if !seenItems[dk] {
			seenItems[dk] = true
			items = append(items, workloadHealthItemReq{ClaimID: claimID, Ref: ref, ExpectedOwner: owner, OwnerBinding: it.OwnerBinding})
		}
	}

	type helmKey struct{ claimID, storageNS, releaseName, ownerBinding string }
	seenHelm := make(map[helmKey]bool, len(req.HelmReleases))
	helmReqs := make([]workloadHealthHelmReq, 0, len(req.HelmReleases))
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
		if !validBinding(hr.OwnerBinding) {
			return nil, nil, fmt.Errorf("helmReleases[%d].ownerBinding %q is invalid", i, hr.OwnerBinding)
		}
		hk := helmKey{claimID, storageNS, relName, hr.OwnerBinding}
		if !seenHelm[hk] {
			seenHelm[hk] = true
			helmReqs = append(helmReqs, workloadHealthHelmReq{ClaimID: claimID, StorageNamespace: storageNS, ReleaseName: relName, OwnerBinding: hr.OwnerBinding})
		}
	}
	return items, helmReqs, nil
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
	tracker              *authExpiryTracker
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
	collectionState string
}

// lookupLiveObject proves absence (exists=false) only from a synced serving
// store for an existing GVR inside Radar's namespace pin. Absent CRDs, failed
// discovery, cold informers, disabled kinds, and unpinned namespaces leave
// exists nil so absence is never fabricated without collector proof.
func (e *workloadHealthEvaluator) lookupLiveObject(ref resourceid.Ref, isClusterScoped bool, kindClass health.KindClass) liveObjectLookup {
	if !isClusterScoped && k8s.ForceNamespaceScope {
		if pin := e.conn.NamespaceScopeTarget(); pin == "" || ref.Namespace != pin {
			e.coverageGaps[readreason.OutsideNamespacePin] = true
			return liveObjectLookup{collectionState: "unpinned_namespace"}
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
				return liveObjectLookup{collectionState: "synced", exists: health.BoolPtr(false)}
			}
			return liveObjectLookup{obj: obj, uid: objectUID(obj), exists: health.BoolPtr(true), collectionState: "synced"}
		}
		state := planCollectionState(readplan.Typed(e.cache, e.cache.PermissionResult(), plural, targetNS, isClusterScoped))
		e.recordCollectionGap(state)
		return liveObjectLookup{collectionState: state}
	}

	disc := e.conn.Discovery()
	if disc == nil || e.dynamic == nil {
		e.coverageGaps[readreason.KindSyncPending] = true
		return liveObjectLookup{collectionState: "unsynced"}
	}
	gvr, foundGVR := disc.GetGVRWithGroup(ref.Kind, ref.Group)
	if !foundGVR {
		if e.dynamic.GetDiscoveryStatus() != k8score.CRDDiscoveryComplete || !disc.Complete() ||
			disc.GroupHadPartialDiscovery(ref.Group) || disc.LastRefreshFailed() {
			e.coverageGaps[readreason.KindSyncPending] = true
			return liveObjectLookup{collectionState: "discovery_incomplete"}
		}
		e.coverageGaps[readreason.RadarKindNotCollected] = true
		return liveObjectLookup{collectionState: "absent_crd"}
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
			return liveObjectLookup{collectionState: "synced", exists: health.BoolPtr(false)}
		}
		return liveObjectLookup{obj: u, uid: string(u.GetUID()), exists: health.BoolPtr(true), collectionState: "synced"}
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

func (e *workloadHealthEvaluator) recordCollectionGap(state string) {
	if state == "disabled" {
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
	case *batchv1.CronJob:
		activeJobs := health.ActiveOrLatestJobsForCronJob(o, boundedDependents[*batchv1.Job](e, "jobs", ns, uid, "CronJob", charge))
		owners := make([]podOwner, 0, len(activeJobs))
		for _, j := range activeJobs {
			owners = append(owners, podOwner{j.UID, "Job"})
		}
		return collectPods(owners...)
	case *appsv1.StatefulSet:
		return collectPods(podOwner{uid, "StatefulSet"})
	case *appsv1.DaemonSet:
		return collectPods(podOwner{uid, "DaemonSet"})
	case *appsv1.ReplicaSet:
		return collectPods(podOwner{uid, "ReplicaSet"})
	case *batchv1.Job:
		return collectPods(podOwner{uid, "Job"})
	case *unstructured.Unstructured:
		if strings.EqualFold(o.GetKind(), "Rollout") && resourceid.GroupFromAPIVersion(o.GetAPIVersion()) == "argoproj.io" {
			return collectRS("Rollout", func(rs []*appsv1.ReplicaSet) []*appsv1.ReplicaSet { return health.ActiveReplicaSetsForRollout(o, rs) })
		}
	}
	return nil
}

func (e *workloadHealthEvaluator) evaluateDirectItems(items []workloadHealthItemReq) {
	for _, it := range items {
		if e.r.Context().Err() != nil {
			e.batchBudgetHit = true
			return
		}
		allowed, denyCode, isClusterScoped := e.authorizeDirectGet(it.Ref)
		if e.connChanged {
			return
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
		lookup := e.lookupLiveObject(it.Ref.Ref, isClusterScoped, kindClass)
		attr, clusterStamped := directClaimAttribution(it.OwnerBinding, it.ExpectedOwner, it.Ref.UID, lookup.obj)
		if !e.recordMemberClaim(it.Ref, kindClass, lookup, health.RollupMemberClaim{
			ClaimID: it.ClaimID, Source: "direct", Attribution: attr, ClusterStamped: clusterStamped,
		}) {
			e.batchBudgetHit = true
			return
		}
	}
}

type pendingManifestRelease struct {
	req      workloadHealthHelmReq
	manifest helm.StoredReleaseManifest
}

func (e *workloadHealthEvaluator) evaluateHelmReleases(reqs []workloadHealthHelmReq) {
	if len(reqs) == 0 {
		return
	}
	byNS := map[string][]workloadHealthHelmReq{}
	var namespaces []string
	for _, hr := range reqs {
		if _, exists := byNS[hr.StorageNamespace]; !exists {
			namespaces = append(namespaces, hr.StorageNamespace)
		}
		byNS[hr.StorageNamespace] = append(byNS[hr.StorageNamespace], hr)
	}
	slices.Sort(namespaces)

	var fallbackReqs []workloadHealthHelmReq
	var storageReleases []pendingManifestRelease
	batchRemainingDecode := int64(maxWorkloadHealthDecodedBatchBytes)
	helmClient := helm.GetClient(e.r.Context())

	clusterSecretAllowed, clusterSecretChecked := false, false
	if e.authenticated {
		clusterSecretAllowed, clusterSecretChecked = e.s.canReadDecision(e.r, "", "secrets", "", "list")
	}

	for _, storageNS := range namespaces {
		if e.r.Context().Err() != nil {
			e.batchBudgetHit = true
			return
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
			e.tracker.markNonReusable()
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
			e.tracker.markNonReusable()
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
			storageReleases = append(storageReleases, pendingManifestRelease{req: hr, manifest: manifests[hr.ReleaseName]})
		}
	}

	if len(storageReleases) > 0 {
		e.expandStoredReleases(storageReleases)
	}
	if len(fallbackReqs) > 0 {
		e.evaluateFallbackHelmReleases(fallbackReqs)
	}
}

func appendUniqueReason(reasons []string, r string) []string {
	if r != "" && !slices.Contains(reasons, r) {
		return append(reasons, r)
	}
	return reasons
}

func (e *workloadHealthEvaluator) expandStoredReleases(releases []pendingManifestRelease) {
	scope, disc := e.objectScope(), e.conn.Discovery()

	// Pre-filter to caller-visible namespaces and non-excluded kinds before any
	// exact-kind or cluster-scoped SAR, and evaluate ordinary visible members
	// first so hidden manifest rows never emit gaps, consume quotas, or spend
	// SAR budget ahead of visible work.
	for _, rel := range releases {
		hr, m := rel.req, rel.manifest
		var reasons []string
		switch m.Status {
		case helm.StoredReleaseAbsent:
			reasons = appendUniqueReason(reasons, "release_not_found")
		case helm.StoredReleaseInvalid:
			reasons = appendUniqueReason(reasons, "release_invalid")
		case helm.StoredReleaseTruncated:
			reasons = appendUniqueReason(reasons, "manifest_truncated")
		}
		if m.ParseErrors > 0 {
			reasons = appendUniqueReason(reasons, "manifest_parse_error")
		}
		verified := m.Revision > 0 && (m.Status == helm.StoredReleaseComplete || m.Status == helm.StoredReleaseTruncated)
		attr := health.ClaimUnverified
		if hr.OwnerBinding == "mismatch" {
			attr = health.ClaimContradictory
		} else if hr.OwnerBinding == "bound" && verified {
			attr = health.ClaimBound
		}

		type candidate struct {
			ref                       resourceid.Ref
			kindClass                 health.KindClass
			isClusterScoped, exactSAR bool
		}
		var ordinary, exact []candidate
		for _, rawRef := range m.Resources {
			canon := canonicalizeMemberRef(health.RollupMemberRef{Ref: rawRef}).Ref
			kindClass := health.ClassifyKind(canon.Group, canon.Kind)
			if kindClass == health.KindClassNonWorkload {
				continue
			}
			isClusterScoped, _, _ := disc.ClassifyKindScope(canon.Kind, canon.Group)
			if isClusterScoped {
				exact = append(exact, candidate{ref: canon, kindClass: kindClass, isClusterScoped: true, exactSAR: true})
				continue
			}
			if canon.Namespace == "" || (scope != nil && (scope.Access.NamespaceCheckFailed || (scope.Access.Selection.Namespaces != nil && !slices.Contains(scope.Access.Selection.Namespaces, canon.Namespace)))) {
				continue
			}
			if _, exactRes := k8s.ExactNamespaceAccessResource(disc, canon.Kind, canon.Group); exactRes != "" {
				exact = append(exact, candidate{ref: canon, kindClass: kindClass, exactSAR: true})
			} else {
				ordinary = append(ordinary, candidate{ref: canon, kindClass: kindClass})
			}
		}

		var resolvedAccess search.ScanAccess
		if scope != nil && len(exact) > 0 {
			toResolve := make([]search.ObjectRef, len(exact))
			for i, c := range exact {
				toResolve[i] = search.ObjectRef{Kind: c.ref.Kind, Group: c.ref.Group, Namespace: c.ref.Namespace}
			}
			resolvedAccess = scope.Access.Resolve(toResolve)
		}

		visibleCount := 0
		process := func(c candidate) bool {
			if c.exactSAR && scope != nil {
				if ok, _ := resolvedAccess.PermitsObject(c.ref.Kind, c.ref.Group, c.ref.Namespace); !ok {
					return true
				}
			}
			return e.recordHelmMember(hr, c.ref, c.kindClass, c.isClusterScoped, attr, &visibleCount, &reasons)
		}

		stopped := false
		for _, c := range ordinary {
			if !process(c) {
				stopped = true
				break
			}
		}
		if !stopped {
			for _, c := range exact {
				if !process(c) {
					break
				}
			}
		}

		cov := workloadHealthHelmCoverage{Status: "complete"}
		if len(reasons) > 0 {
			slices.Sort(reasons)
			cov = workloadHealthHelmCoverage{Status: "partial", IncompleteReasons: reasons}
		}
		e.helmResults = append(e.helmResults, workloadHealthHelmResult{
			ClaimID: hr.ClaimID, StorageNamespace: hr.StorageNamespace, ReleaseName: hr.ReleaseName,
			InventorySource: "helm_storage", ReleaseRevision: m.Revision, Coverage: cov,
		})
	}
}

func (e *workloadHealthEvaluator) evaluateFallbackHelmReleases(fallbackReqs []workloadHealthHelmReq) {
	obsScan, err := helm.ScanObservedBatch(e.r.Context(), e.objectScope(), maxWorkloadHealthVisitedObjects, func(kind, group string) bool {
		return health.ClassifyKind(group, kind) == health.KindClassNonWorkload
	})
	if err != nil {
		if errors.Is(err, helm.ErrConnectionChanged) {
			e.connChanged = true
			return
		}
		e.tracker.markNonReusable()
		reason := string(readreason.ReadError)
		if errors.Is(err, helm.ErrObjectsUnavailable) {
			reason = string(readreason.KindSyncPending)
		}
		for _, hr := range fallbackReqs {
			e.helmResults = append(e.helmResults, partialHelmResult(hr, "stamped_objects", "helm_storage_denied", reason))
		}
		return
	}
	if obsScan.ScanBudgetExceeded() {
		e.scanBudgetHit = true
	}
	e.scannedVisibleScope = true
	disc := e.conn.Discovery()

	for _, hr := range fallbackReqs {
		reasons := []string{"helm_storage_denied"}
		if obsScan.ScanBudgetExceeded() {
			reasons = appendUniqueReason(reasons, "scan_budget_exceeded")
		}
		if obsScan.Coverage().Status != resourceapi.CoverageComplete {
			reasons = appendUniqueReason(reasons, "observed_scan_partial")
		}
		refs, resolution := obsScan.ResolveReleaseInStorage(hr.StorageNamespace, hr.ReleaseName)
		if resolution == helm.ObservedStorageAmbiguous {
			e.helmResults = append(e.helmResults, partialHelmResult(hr, "stamped_objects", appendUniqueReason(reasons, "ambiguous_storage_mapping")...))
			continue
		}
		if resolution == helm.ObservedStorageMappingIncomplete {
			e.helmResults = append(e.helmResults, partialHelmResult(hr, "stamped_objects", appendUniqueReason(reasons, "observed_scan_partial")...))
			continue
		}
		attr := health.ClaimUnverified
		if hr.OwnerBinding == "mismatch" {
			attr = health.ClaimContradictory
		}
		visibleCount := 0
		for _, rawRef := range refs {
			ref := canonicalizeMemberRef(health.RollupMemberRef{Ref: rawRef}).Ref
			kindClass := health.ClassifyKind(ref.Group, ref.Kind)
			if kindClass == health.KindClassNonWorkload {
				continue
			}
			isClusterScoped, _, _ := disc.ClassifyKindScope(ref.Kind, ref.Group)
			if !e.recordHelmMember(hr, ref, kindClass, isClusterScoped, attr, &visibleCount, &reasons) {
				break
			}
		}
		e.helmResults = append(e.helmResults, partialHelmResult(hr, "stamped_objects", reasons...))
	}
}

func (e *workloadHealthEvaluator) recordHelmMember(
	hr workloadHealthHelmReq, ref resourceid.Ref, kindClass health.KindClass, isClusterScoped bool,
	attr health.ClaimAttribution, visibleCount *int, reasons *[]string,
) bool {
	if e.r.Context().Err() != nil {
		e.batchBudgetHit = true
		*reasons = appendUniqueReason(*reasons, "batch_budget_exceeded")
		return false
	}
	if *visibleCount >= maxWorkloadHealthExpandedPerRelease {
		*reasons = appendUniqueReason(*reasons, "manifest_truncated")
		return false
	}
	lookup := e.lookupLiveObject(ref, isClusterScoped, kindClass)
	if !e.recordMemberClaim(health.RollupMemberRef{Ref: ref}, kindClass, lookup, health.RollupMemberClaim{
		ClaimID: hr.ClaimID, Source: "helm", Attribution: attr,
	}) {
		e.batchBudgetHit = true
		*reasons = appendUniqueReason(*reasons, "batch_budget_exceeded")
		return false
	}
	*visibleCount++
	return true
}

func partialHelmResult(hr workloadHealthHelmReq, source string, reasons ...string) workloadHealthHelmResult {
	r := slices.Clone(reasons)
	slices.Sort(r)
	return workloadHealthHelmResult{
		ClaimID: hr.ClaimID, StorageNamespace: hr.StorageNamespace, ReleaseName: hr.ReleaseName,
		InventorySource: source, Coverage: workloadHealthHelmCoverage{Status: "partial", IncompleteReasons: r},
	}
}

func (e *workloadHealthEvaluator) recordMemberClaim(
	ref health.RollupMemberRef, kindClass health.KindClass, lookup liveObjectLookup, claim health.RollupMemberClaim,
) bool {
	uid := lookup.uid
	if uid == "" && lookup.exists != nil && !*lookup.exists {
		uid = ref.UID
	}
	key := health.RollupMemberRef{Ref: ref.Ref, UID: uid}
	if existing := e.members[key]; existing != nil {
		for _, c := range existing.Claims {
			if c.ClaimID == claim.ClaimID && c.Source == claim.Source {
				return true
			}
		}
		existing.Claims = append(existing.Claims, claim)
		return true
	}
	if e.expandedMembers >= maxWorkloadHealthExpandedMembers {
		return false
	}
	e.expandedMembers++

	m := &health.RollupMember{
		Ref: key, KindClass: kindClass, CollectionState: lookup.collectionState,
		Exists: lookup.exists, Claims: []health.RollupMemberClaim{claim},
	}
	if kindClass == health.KindClassWorkload && lookup.exists != nil {
		if *lookup.exists && lookup.obj != nil {
			g := health.GradeWorkloadWithPods(lookup.obj, e.activePodsForWorkload(lookup.obj), e.now)
			m.Level, m.Reason, m.PodName, m.RolloutPhase = g.Level, g.Reason, g.PodName, g.RolloutPhase
		} else if !*lookup.exists && lookup.collectionState == "synced" {
			m.Level, m.Reason = health.FleetUnhealthy, "Missing"
		}
	}
	e.members[key] = m
	return true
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
			case slices.Contains(r, "manifest_truncated") || slices.Contains(r, "batch_budget_exceeded") || slices.Contains(r, "scan_budget_exceeded"):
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
	eval.batchBudgetHit = true
	resp.Coverage = eval.buildCoverage()

	all := resp.Members
	lo, hi := 0, len(all)
	var best []byte
	for lo <= hi {
		mid := (lo + hi) / 2
		resp.Members = all[:mid]
		cand, mErr := json.Marshal(resp)
		if mErr != nil {
			return nil, mErr
		}
		if len(cand)+1 <= maxBytes {
			best, lo = cand, mid+1
		} else {
			hi = mid - 1
		}
	}
	if best != nil {
		return best, nil
	}
	resp.Members = []health.RollupMember{}
	resp.DeniedClaims = []workloadHealthDeniedClaim{}
	resp.HelmReleases = []workloadHealthHelmResult{}
	return json.Marshal(resp)
}

func directClaimAttribution(
	ownerBinding string, expected *workloadHealthExpectedOwner, suppliedUID string, obj apiruntime.Object,
) (health.ClaimAttribution, bool) {
	if ownerBinding == "mismatch" {
		return health.ClaimContradictory, false
	}
	if obj == nil {
		if ownerBinding == "bound" && expected != nil && expected.Kind != "" && expected.Name != "" {
			return health.ClaimBound, false
		}
		return health.ClaimUnverified, false
	}
	acc, err := apimeta.Accessor(obj)
	if err != nil {
		return health.ClaimUnverified, false
	}
	if suppliedUID != "" && string(acc.GetUID()) != "" && string(acc.GetUID()) != suppliedUID {
		return health.ClaimContradictory, false
	}

	ann := acc.GetAnnotations()
	rawKind, rawName, rawCluster := ann["projectsveltos.io/owner-kind"], ann["projectsveltos.io/owner-name"], ann["projectsveltos.io/cluster"]
	var claimKind, claimName, claimCluster string
	for _, c := range gitops.Claims(resourceid.Ref{}, acc.GetLabels(), ann) {
		if c.Source == gitops.ClaimSveltosProfile {
			claimKind, claimName, claimCluster = c.Manager.Kind, c.Manager.Name, c.RegisteredCluster
			break
		}
	}
	if expected != nil {
		if (expected.Kind != "" && rawKind != "" && rawKind != expected.Kind) ||
			(expected.Name != "" && rawName != "" && rawName != expected.Name) ||
			(expected.RegisteredCluster != "" && rawCluster != "" && rawCluster != expected.RegisteredCluster) {
			return health.ClaimContradictory, false
		}
	}
	if ownerBinding != "bound" || expected == nil || expected.Kind == "" || expected.Name == "" || claimKind != expected.Kind || claimName != expected.Name {
		return health.ClaimUnverified, false
	}
	if expected.RegisteredCluster != "" {
		if claimCluster == "" {
			return health.ClaimUnverified, false
		}
		return health.ClaimBound, true
	}
	return health.ClaimBound, false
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

func planCollectionState(plan readplan.Plan) string {
	for _, p := range plan.Partitions {
		if p.Verdict.State == readplan.OutsideCollection ||
			p.Verdict.Code == readreason.RadarKindNotCollected ||
			p.Verdict.Code == readreason.RadarForbidden ||
			p.Verdict.Code == readreason.RadarNamespaceNotCollected {
			return "disabled"
		}
	}
	return "unsynced"
}
