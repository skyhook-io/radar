package server

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	apiruntime "k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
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
)

type workloadHealthRequest struct {
	Items        []workloadHealthItemReq `json:"items,omitempty"`
	HelmReleases []workloadHealthHelmReq `json:"helmReleases,omitempty"`
	Cursor       string                  `json:"cursor,omitempty"`
}

type workloadHealthRef struct {
	Group     string `json:"group"`
	Kind      string `json:"kind"`
	Namespace string `json:"namespace,omitempty"`
	Name      string `json:"name"`
	UID       string `json:"uid,omitempty"`
}

type workloadHealthExpectedOwner struct {
	Kind              string `json:"kind"`
	Name              string `json:"name"`
	RegisteredCluster string `json:"registeredCluster,omitempty"`
}

type workloadHealthItemReq struct {
	ClaimID       string                       `json:"claimId"`
	Ref           workloadHealthRef            `json:"ref"`
	ExpectedOwner *workloadHealthExpectedOwner `json:"expectedOwner,omitempty"`
	OwnerBinding  string                       `json:"ownerBinding,omitempty"`
}

type workloadHealthHelmReq struct {
	ClaimID          string `json:"claimId"`
	StorageNamespace string `json:"storageNamespace"`
	ReleaseName      string `json:"releaseName"`
	OwnerBinding     string `json:"ownerBinding,omitempty"`
}

type workloadHealthClaim struct {
	ClaimID     string                  `json:"claimId"`
	Source      string                  `json:"source"`
	Attribution health.ClaimAttribution `json:"attribution"`
}

type workloadHealthMember struct {
	Ref             workloadHealthRef     `json:"ref"`
	KindClass       health.KindClass      `json:"kindClass"`
	CollectionState string                `json:"collectionState"`
	Exists          bool                  `json:"exists"`
	Level           health.FleetLevel     `json:"level,omitempty"`
	Reason          string                `json:"reason,omitempty"`
	PodName         string                `json:"podName,omitempty"`
	RolloutPhase    health.RolloutPhase   `json:"rolloutPhase,omitempty"`
	Claims          []workloadHealthClaim `json:"claims"`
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
	Members       []workloadHealthMember      `json:"members"`
	DeniedClaims  []workloadHealthDeniedClaim `json:"deniedClaims"`
	HelmReleases  []workloadHealthHelmResult  `json:"helmReleases"`
	HasMore       bool                        `json:"hasMore"`
	NextCursor    string                      `json:"nextCursor,omitempty"`
	StreamReset   bool                        `json:"streamReset,omitempty"`
	ResetReason   string                      `json:"resetReason,omitempty"`
	Coverage      *resourceapi.Coverage       `json:"coverage"`
}

type workloadHealthCursor struct {
	V               int    `json:"v"`
	SpokeSessionGen string `json:"spokeSessionGen"`
	AuthDigest      string `json:"authDigest"`
	InputDigest     string `json:"inputDigest"`
	NextOffset      int    `json:"nextOffset"`
}

func encodeWorkloadHealthCursor(c workloadHealthCursor) string {
	raw, _ := json.Marshal(c)
	return base64.RawURLEncoding.EncodeToString(raw)
}

func decodeWorkloadHealthCursor(raw string) (*workloadHealthCursor, error) {
	b, err := base64.RawURLEncoding.DecodeString(strings.TrimSpace(raw))
	if err != nil {
		return nil, errors.New("invalid cursor encoding")
	}
	var c workloadHealthCursor
	if err := json.Unmarshal(b, &c); err != nil || c.V != 1 || c.NextOffset < 0 {
		return nil, errors.New("invalid cursor payload")
	}
	return &c, nil
}

// POST /api/workloads/health grades a batch of direct Kubernetes resource
// references and Helm releases strictly as the caller, returning a compact
// deduplicable member relation with per-claim attribution, hard post-auth
// work bounds, proof-of-collection before Missing, and authExpiresAt captured
// from the actual authorization decisions evaluated.
//
// Run-mode behavior:
//   - Local (auth off, loopback): reads with Radar's kubeconfig identity;
//     enforces --namespace-scope pin and Secret collection policy; omits
//     authExpiresAt.
//   - In-cluster shared (auth on): enforces caller namespace visibility,
//     exact-kind and cluster-scoped SARs, and Helm list-secrets + stamped-
//     inventory fallback under one shared 64-SAR budget; returns authExpiresAt
//     from the actual decisions used.
//   - Radar Hub: proxied as the signed-in viewer with identical per-user RBAC,
//     sessionGen, and authExpiresAt (advertised via features.workloadHealthBatch).
//   - Shared without auth (0.0.0.0, auth.mode: none): requireSameOrigin blocks
//     cross-site/same-site browser requests (403); reads stay strictly within
//     Radar's ServiceAccount identity with bounded scan/decode/response caps.
func (s *Server) handleWorkloadsHealth(w http.ResponseWriter, r *http.Request) {
	if !s.requireConnectedOrSyncing(w, r) {
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), workloadHealthHandlerDeadline)
	defer cancel()
	r = r.WithContext(ctx)

	var req workloadHealthRequest
	if err := decodeBoundedJSONBody(w, r, maxWorkloadHealthRequestBytes, &req); err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			s.writeErrorCode(w, http.StatusRequestEntityTooLarge, "request_too_large", fmt.Sprintf("request body exceeds %d bytes", maxWorkloadHealthRequestBytes))
			return
		}
		s.writeErrorCode(w, http.StatusBadRequest, "invalid_request", fmt.Sprintf("invalid JSON body: %v", err))
		return
	}

	if err := validateWorkloadHealthRequest(&req); err != nil {
		s.writeErrorCode(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}

	var cursor *workloadHealthCursor
	if strings.TrimSpace(req.Cursor) != "" {
		var err error
		cursor, err = decodeWorkloadHealthCursor(req.Cursor)
		if err != nil {
			s.writeErrorCode(w, http.StatusBadRequest, "invalid_request", err.Error())
			return
		}
	}

	conn := k8s.BoundOrCurrent(ctx)
	started := readCache(conn)
	startedDynamic := conn.DynamicResourceCache()
	if started == nil {
		s.writeNotConnected(w)
		return
	}

	now := time.Now().UTC()
	sessionGen := connectionSessionGen(conn)
	authDigest := callerAuthDigest(r)
	inputDigest := workloadHealthInputDigest(&req)

	streamReset := false
	resetReason := ""
	startOffset := 0
	if cursor != nil {
		switch {
		case cursor.SpokeSessionGen != sessionGen:
			streamReset = true
			resetReason = "connection_changed"
		case cursor.AuthDigest != authDigest:
			streamReset = true
			resetReason = "auth_changed"
		case cursor.InputDigest != inputDigest:
			streamReset = true
			resetReason = "input_changed"
		default:
			startOffset = cursor.NextOffset
		}
	}

	eval := newWorkloadHealthEvaluator(s, r, conn, started, startedDynamic, now)
	eval.evaluateDirectItems(req.Items)
	eval.evaluateHelmReleases(req.HelmReleases)

	if !sveltosCacheUnchanged(conn, started, startedDynamic) {
		s.writeCollectionFailure(w, "workloads", errReadHandlesChanged)
		return
	}

	allMembers := eval.sortedMembers()
	deniedClaims := eval.sortedDeniedClaims()
	helmResults := eval.sortedHelmResults()

	if startOffset > len(allMembers) {
		startOffset = len(allMembers)
	}

	pageMembers, nextOffset, hasMore := packWorkloadHealthMembers(allMembers, startOffset, deniedClaims, helmResults, maxWorkloadHealthResponseBytes)

	resp := workloadHealthResponse{
		ObservedAt:    now.Format(time.RFC3339),
		SessionGen:    sessionGen,
		AuthExpiresAt: eval.tracker.expiresAt(),
		Members:       pageMembers,
		DeniedClaims:  deniedClaims,
		HelmReleases:  helmResults,
		HasMore:       hasMore,
		StreamReset:   streamReset,
		ResetReason:   resetReason,
		Coverage:      eval.buildCoverage(),
	}
	if hasMore {
		resp.NextCursor = encodeWorkloadHealthCursor(workloadHealthCursor{
			V:               1,
			SpokeSessionGen: sessionGen,
			AuthDigest:      authDigest,
			InputDigest:     inputDigest,
			NextOffset:      nextOffset,
		})
	}
	s.writeJSON(w, resp)
}

func validateWorkloadHealthRequest(req *workloadHealthRequest) error {
	if len(req.Items) == 0 && len(req.HelmReleases) == 0 {
		return errors.New("at least one item or helmRelease is required")
	}
	if len(req.Items) > maxWorkloadHealthItems {
		return fmt.Errorf("items exceeds maximum of %d", maxWorkloadHealthItems)
	}
	if len(req.HelmReleases) > maxWorkloadHealthHelmReleases {
		return fmt.Errorf("helmReleases exceeds maximum of %d", maxWorkloadHealthHelmReleases)
	}
	for i, it := range req.Items {
		if strings.TrimSpace(it.ClaimID) == "" {
			return fmt.Errorf("items[%d].claimId is required", i)
		}
		if strings.TrimSpace(it.Ref.Kind) == "" || strings.TrimSpace(it.Ref.Name) == "" {
			return fmt.Errorf("items[%d].ref.kind and ref.name are required", i)
		}
		if it.Ref.Namespace != "" && len(validation.IsDNS1123Label(it.Ref.Namespace)) > 0 {
			return fmt.Errorf("items[%d].ref.namespace %q is invalid", i, it.Ref.Namespace)
		}
		if !isValidOwnerBindingParam(it.OwnerBinding) {
			return fmt.Errorf("items[%d].ownerBinding %q is invalid", i, it.OwnerBinding)
		}
	}
	for i, hr := range req.HelmReleases {
		if strings.TrimSpace(hr.ClaimID) == "" {
			return fmt.Errorf("helmReleases[%d].claimId is required", i)
		}
		if strings.TrimSpace(hr.StorageNamespace) == "" || len(validation.IsDNS1123Label(hr.StorageNamespace)) > 0 {
			return fmt.Errorf("helmReleases[%d].storageNamespace must be a valid non-empty namespace", i)
		}
		if strings.TrimSpace(hr.ReleaseName) == "" {
			return fmt.Errorf("helmReleases[%d].releaseName is required", i)
		}
		if !isValidOwnerBindingParam(hr.OwnerBinding) {
			return fmt.Errorf("helmReleases[%d].ownerBinding %q is invalid", i, hr.OwnerBinding)
		}
	}
	return nil
}

func isValidOwnerBindingParam(v string) bool {
	switch v {
	case "", "bound", "unverified", "mismatch":
		return true
	default:
		return false
	}
}

func workloadHealthInputDigest(req *workloadHealthRequest) string {
	canon := struct {
		Items        []workloadHealthItemReq `json:"items,omitempty"`
		HelmReleases []workloadHealthHelmReq `json:"helmReleases,omitempty"`
	}{
		Items:        req.Items,
		HelmReleases: req.HelmReleases,
	}
	raw, _ := json.Marshal(canon)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:8])
}

type memberMapKey struct {
	group     string
	kind      string
	namespace string
	name      string
	uid       string
}

type workloadHealthEvaluator struct {
	s       *Server
	r       *http.Request
	conn    *k8s.Connection
	cache   *k8s.ResourceCache
	dynamic *k8s.DynamicResourceCache
	now     time.Time

	authenticated bool
	user          *auth.User
	tracker       *authExpiryTracker
	budget        *atomic.Int32

	nsOnce            sync.Once
	nsCeiling         []string
	nsDiscoveryFailed bool

	// Per-request memo of warmed dynamic (gvr, namespace) scopes.
	warmedDynamic map[string]bool

	// Per-batch execution counters.
	expandedMembers   int
	inspectedChildren int
	batchBudgetHit    bool
	scanBudgetHit     bool
	coverageGaps      map[readreason.Code]bool

	members      map[memberMapKey]*workloadHealthMember
	deniedClaims []workloadHealthDeniedClaim
	helmResults  []workloadHealthHelmResult
}

func newWorkloadHealthEvaluator(
	s *Server,
	r *http.Request,
	conn *k8s.Connection,
	cache *k8s.ResourceCache,
	dynamic *k8s.DynamicResourceCache,
	now time.Time,
) *workloadHealthEvaluator {
	user := auth.UserFromContext(r.Context())
	authenticated := user != nil && s.permCache != nil
	tracker := &authExpiryTracker{}
	if !authenticated {
		tracker.markNonReusable()
	}
	budget := new(atomic.Int32)
	budget.Store(readscope.MaxAccessChecks)
	return &workloadHealthEvaluator{
		s:             s,
		r:             r,
		conn:          conn,
		cache:         cache,
		dynamic:       dynamic,
		now:           now,
		authenticated: authenticated,
		user:          user,
		tracker:       tracker,
		budget:        budget,
		warmedDynamic: map[string]bool{},
		coverageGaps:  map[readreason.Code]bool{},
		members:       map[memberMapKey]*workloadHealthMember{},
	}
}

func (e *workloadHealthEvaluator) userNamespaces() ([]string, bool) {
	e.nsOnce.Do(func() {
		if !e.authenticated {
			return
		}
		var exp time.Time
		e.nsCeiling, e.nsDiscoveryFailed, exp = e.s.getUserNamespacesWithExpiry(e.r, nil)
		if e.nsDiscoveryFailed {
			e.tracker.markNonReusable()
		} else {
			e.tracker.record(exp)
		}
	})
	return e.nsCeiling, e.nsDiscoveryFailed
}

func (e *workloadHealthEvaluator) checkSAR(group, resource, namespace, verb string) (allowed, checked bool) {
	if !e.authenticated {
		return true, true
	}
	if allowed, hit, exp := e.s.canReadCachedDecisionWithExpiry(e.r, group, resource, namespace, verb, true); hit {
		e.tracker.record(exp)
		return allowed, true
	}
	if e.r.Context().Err() != nil || e.budget.Add(-1) < 0 {
		e.tracker.markNonReusable()
		return false, false
	}
	allowed, authoritative, exp := e.s.canReadDecisionWithExpiry(e.r, group, resource, namespace, verb, true)
	if !authoritative {
		e.tracker.markNonReusable()
		return false, false
	}
	e.tracker.record(exp)
	return allowed, true
}

func (e *workloadHealthEvaluator) authorizeObjectRead(group, kind, namespace string) (allowed bool, denyCode readreason.Code, isClusterScoped bool) {
	isNamespacesKind := strings.EqualFold(kind, "Namespace") && group == ""
	var gvrGroup, gvrResource string
	if disc := e.conn.Discovery(); disc != nil {
		isClusterScoped, gvrGroup, gvrResource = disc.ClassifyKindScope(kind, group)
	} else if b, ok := resourceid.BuiltinForKind(kind); ok && (group == "" || group == b.Group) {
		isClusterScoped = !b.Namespaced
		gvrGroup, gvrResource = b.Group, b.Resource
	}

	switch {
	case isNamespacesKind:
		ok, checked := e.checkSAR("", "namespaces", "", "get")
		if !ok {
			if !checked {
				return false, readreason.UserPermissionCheckFailed, true
			}
			return false, readreason.UserForbidden, true
		}
		return true, "", true
	case isClusterScoped:
		ok, checked := e.checkSAR(gvrGroup, gvrResource, "", "get")
		if !ok {
			if !checked {
				return false, readreason.UserPermissionCheckFailed, true
			}
			return false, readreason.UserForbidden, true
		}
		return true, "", true
	case namespace != "":
		if e.authenticated {
			ceiling, failed := e.userNamespaces()
			if failed {
				return false, readreason.UserPermissionCheckFailed, false
			}
			if ceiling != nil && !slices.Contains(ceiling, namespace) {
				return false, readreason.UserNamespaceNotVisible, false
			}
			if exactGroup, exactResource := e.exactAccessResource(kind, group); exactResource != "" {
				ok, checked := e.checkSAR(exactGroup, exactResource, namespace, "get")
				if !ok {
					if !checked {
						return false, readreason.UserPermissionCheckFailed, false
					}
					return false, readreason.UserForbidden, false
				}
			}
		}
		return true, "", false
	default:
		// Empty namespace on an unrecognized cluster-scoped kind fails closed.
		return false, readreason.UserForbidden, true
	}
}

func (e *workloadHealthEvaluator) exactAccessResource(kind, group string) (string, string) {
	if disc := e.conn.Discovery(); disc != nil {
		if g, r := k8s.ExactNamespaceAccessResource(disc, kind, group); r != "" {
			return g, r
		}
	}
	if b, ok := resourceid.BuiltinForKind(kind); ok && (group == "" || group == b.Group || b.Resource == "secrets") {
		gvr := schema.GroupVersionResource{Group: b.Group, Version: b.Version, Resource: b.Resource}
		if k8s.RequiresExactNamespaceAccess(gvr) {
			return b.Group, b.Resource
		}
	}
	return "", ""
}

type liveObjectLookup struct {
	obj             apiruntime.Object
	uid             string
	exists          bool
	collectionState string
}

func (e *workloadHealthEvaluator) lookupLiveObject(group, kind, namespace, name string, isClusterScoped bool, kindClass health.KindClass) liveObjectLookup {
	if !isClusterScoped && k8s.ForceNamespaceScope {
		pin := e.conn.NamespaceScopeTarget()
		if pin == "" || namespace != pin {
			e.coverageGaps[readreason.OutsideNamespacePin] = true
			return liveObjectLookup{collectionState: "unpinned_namespace"}
		}
	}

	if plural, isTyped := typedCacheResource(group, kind); isTyped {
		lookupNS := namespace
		if isClusterScoped {
			lookupNS = ""
		}
		obj, found, ok := e.cache.ReadableObject(plural, lookupNS, name)
		if ok {
			if !found {
				return liveObjectLookup{collectionState: "synced", exists: false}
			}
			return liveObjectLookup{
				obj:             obj,
				uid:             objectUID(obj),
				exists:          true,
				collectionState: "synced",
			}
		}
		var targetNS []string
		if !isClusterScoped && lookupNS != "" {
			targetNS = []string{lookupNS}
		}
		plan := readplan.Typed(e.cache, e.cache.PermissionResult(), plural, targetNS, isClusterScoped)
		state := typedPlanCollectionState(plan)
		if state == "disabled" {
			e.coverageGaps[readreason.RadarKindNotCollected] = true
		} else {
			e.coverageGaps[readreason.KindSyncPending] = true
		}
		return liveObjectLookup{collectionState: state}
	}

	// Dynamic / CRD path.
	disc := e.conn.Discovery()
	if disc == nil || e.dynamic == nil {
		e.coverageGaps[readreason.KindSyncPending] = true
		return liveObjectLookup{collectionState: "unsynced"}
	}
	gvr, foundGVR := disc.GetGVRWithGroup(kind, group)
	if !foundGVR {
		if e.dynamic.GetDiscoveryStatus() != k8score.CRDDiscoveryComplete || disc.GroupHadPartialDiscovery(group) {
			e.coverageGaps[readreason.KindSyncPending] = true
			return liveObjectLookup{collectionState: "unsynced"}
		}
		// Discovery completed cleanly without this CRD: absent in cluster.
		return liveObjectLookup{collectionState: "synced", exists: false}
	}

	lookupNS := namespace
	if isClusterScoped {
		lookupNS = ""
	}
	u, found, ok := e.dynamic.ReadableObject(gvr, lookupNS, name)
	if !ok && kindClass == health.KindClassWorkload && e.r.Context().Err() == nil {
		warmKey := gvr.String() + "|" + lookupNS
		if !e.warmedDynamic[warmKey] {
			e.warmedDynamic[warmKey] = true
			_, _ = e.dynamic.ListBlockingReadOnlyContext(e.r.Context(), gvr, lookupNS, 500*time.Millisecond)
		}
		u, found, ok = e.dynamic.ReadableObject(gvr, lookupNS, name)
	}
	if ok {
		if !found {
			return liveObjectLookup{collectionState: "synced", exists: false}
		}
		return liveObjectLookup{
			obj:             u,
			uid:             string(u.GetUID()),
			exists:          true,
			collectionState: "synced",
		}
	}
	var targetNS []string
	if !isClusterScoped && lookupNS != "" {
		targetNS = []string{lookupNS}
	}
	plan := readplan.Dynamic(e.dynamic, gvr, targetNS, isClusterScoped)
	state := dynamicPlanCollectionState(plan)
	if state == "disabled" {
		e.coverageGaps[readreason.RadarKindNotCollected] = true
	} else {
		e.coverageGaps[readreason.KindSyncPending] = true
	}
	return liveObjectLookup{collectionState: state}
}

func (e *workloadHealthEvaluator) activePodsForWorkload(obj apiruntime.Object) []*corev1.Pod {
	if obj == nil || e.cache == nil {
		return nil
	}
	if e.inspectedChildren >= maxWorkloadHealthInspectedChildren {
		e.batchBudgetHit = true
		return nil
	}

	acc, err := apimeta.Accessor(obj)
	if err != nil || acc.GetUID() == "" || acc.GetNamespace() == "" {
		return nil
	}
	ns := acc.GetNamespace()
	uid := string(acc.GetUID())

	collectPodsByOwner := func(ownerUIDs []string) []*corev1.Pod {
		var pods []*corev1.Pod
		perWorkload := 0
		for _, oUID := range ownerUIDs {
			objs, ok := e.cache.ReadableDependents("pods", []string{ns}, oUID)
			if !ok {
				e.coverageGaps[readreason.KindSyncPending] = true
				continue
			}
			for _, raw := range objs {
				if perWorkload >= maxWorkloadHealthChildrenPerWorkload || e.inspectedChildren >= maxWorkloadHealthInspectedChildren {
					e.batchBudgetHit = true
					return pods
				}
				if pod, isPod := raw.(*corev1.Pod); isPod {
					pods = append(pods, pod)
					perWorkload++
					e.inspectedChildren++
				}
			}
		}
		return pods
	}

	switch o := obj.(type) {
	case *appsv1.Deployment:
		rsObjs, ok := e.cache.ReadableDependents("replicasets", []string{ns}, uid)
		if !ok {
			e.coverageGaps[readreason.KindSyncPending] = true
			return nil
		}
		var owned []*appsv1.ReplicaSet
		for _, raw := range rsObjs {
			if rs, isRS := raw.(*appsv1.ReplicaSet); isRS {
				owned = append(owned, rs)
			}
		}
		activeRS := health.ActiveReplicaSetsForDeployment(o, owned)
		ownerUIDs := make([]string, 0, len(activeRS))
		for _, rs := range activeRS {
			if rs.UID != "" {
				ownerUIDs = append(ownerUIDs, string(rs.UID))
			}
		}
		return collectPodsByOwner(ownerUIDs)

	case *batchv1.CronJob:
		jobObjs, ok := e.cache.ReadableDependents("jobs", []string{ns}, uid)
		if !ok {
			e.coverageGaps[readreason.KindSyncPending] = true
			return nil
		}
		var owned []*batchv1.Job
		for _, raw := range jobObjs {
			if j, isJob := raw.(*batchv1.Job); isJob {
				owned = append(owned, j)
			}
		}
		activeJobs := health.ActiveOrLatestJobsForCronJob(o, owned)
		ownerUIDs := make([]string, 0, len(activeJobs))
		for _, j := range activeJobs {
			if j.UID != "" {
				ownerUIDs = append(ownerUIDs, string(j.UID))
			}
		}
		return collectPodsByOwner(ownerUIDs)

	case *appsv1.StatefulSet, *appsv1.DaemonSet, *appsv1.ReplicaSet, *batchv1.Job:
		return collectPodsByOwner([]string{uid})

	case *unstructured.Unstructured:
		if strings.EqualFold(o.GetKind(), "Rollout") && strings.HasPrefix(o.GetAPIVersion(), "argoproj.io/") {
			rsObjs, ok := e.cache.ReadableDependents("replicasets", []string{ns}, uid)
			if !ok {
				e.coverageGaps[readreason.KindSyncPending] = true
				return nil
			}
			var owned []*appsv1.ReplicaSet
			for _, raw := range rsObjs {
				if rs, isRS := raw.(*appsv1.ReplicaSet); isRS {
					owned = append(owned, rs)
				}
			}
			activeRS := health.ActiveReplicaSetsForRollout(o, owned)
			ownerUIDs := make([]string, 0, len(activeRS))
			for _, rs := range activeRS {
				if rs.UID != "" {
					ownerUIDs = append(ownerUIDs, string(rs.UID))
				}
			}
			return collectPodsByOwner(ownerUIDs)
		}
	}
	return nil
}

func (e *workloadHealthEvaluator) evaluateDirectItems(items []workloadHealthItemReq) {
	if len(items) == 0 {
		return
	}

	// Detect competing viewer-authorized direct claims targeting the same
	// (group, kind, namespace, name) with identical (ownerKind, ownerName)
	// lacking a distinguishing registeredCluster stamp.
	type directOwnerKey struct {
		group, kind, ns, name string
		ownerKind, ownerName  string
	}
	directClaimCount := map[directOwnerKey]int{}
	for _, it := range items {
		if it.ExpectedOwner != nil && it.ExpectedOwner.Kind != "" && it.ExpectedOwner.Name != "" {
			k := directOwnerKey{
				group: it.Ref.Group, kind: it.Ref.Kind, ns: it.Ref.Namespace, name: it.Ref.Name,
				ownerKind: it.ExpectedOwner.Kind, ownerName: it.ExpectedOwner.Name,
			}
			directClaimCount[k]++
		}
	}

	for _, it := range items {
		if e.r.Context().Err() != nil {
			e.batchBudgetHit = true
			return
		}
		allowed, denyCode, isClusterScoped := e.authorizeObjectRead(it.Ref.Group, it.Ref.Kind, it.Ref.Namespace)
		if !allowed {
			e.deniedClaims = append(e.deniedClaims, workloadHealthDeniedClaim{
				ClaimID: it.ClaimID,
				Source:  "direct",
				Code:    denyCode,
			})
			continue
		}

		kindClass := health.ClassifyKind(it.Ref.Group, it.Ref.Kind)
		if kindClass == health.KindClassNonWorkload {
			continue
		}

		lookup := e.lookupLiveObject(it.Ref.Group, it.Ref.Kind, it.Ref.Namespace, it.Ref.Name, isClusterScoped, kindClass)
		competing := false
		if it.ExpectedOwner != nil && it.ExpectedOwner.Kind != "" && it.ExpectedOwner.Name != "" {
			k := directOwnerKey{
				group: it.Ref.Group, kind: it.Ref.Kind, ns: it.Ref.Namespace, name: it.Ref.Name,
				ownerKind: it.ExpectedOwner.Kind, ownerName: it.ExpectedOwner.Name,
			}
			competing = directClaimCount[k] > 1
		}
		attr := directClaimAttribution(it.OwnerBinding, it.ExpectedOwner, lookup.obj, competing)

		if !e.recordMemberClaim(it.Ref, kindClass, lookup, workloadHealthClaim{
			ClaimID:     it.ClaimID,
			Source:      "direct",
			Attribution: attr,
		}) {
			e.batchBudgetHit = true
			return
		}
	}
}

func (e *workloadHealthEvaluator) evaluateHelmReleases(reqs []workloadHealthHelmReq) {
	if len(reqs) == 0 {
		return
	}

	// Count competing viewer-authorized Helm claims for the same (storageNS, releaseName).
	type helmKey struct{ ns, name string }
	claimCount := map[helmKey]int{}
	byNS := map[string][]workloadHealthHelmReq{}
	var namespaces []string
	for _, hr := range reqs {
		claimCount[helmKey{hr.StorageNamespace, hr.ReleaseName}]++
		if _, exists := byNS[hr.StorageNamespace]; !exists {
			namespaces = append(namespaces, hr.StorageNamespace)
		}
		byNS[hr.StorageNamespace] = append(byNS[hr.StorageNamespace], hr)
	}
	slices.Sort(namespaces)

	var fallbackReqs []workloadHealthHelmReq
	batchRemainingDecode := int64(maxWorkloadHealthDecodedBatchBytes)
	helmClient := helm.GetClient(e.r.Context())

	// Check cluster-wide list secrets once if authenticated (saves per-ns SARs).
	clusterSecretAllowed := false
	clusterSecretChecked := false
	if e.authenticated {
		clusterSecretAllowed, clusterSecretChecked = e.checkSAR("", "secrets", "", "list")
	}

	for _, storageNS := range namespaces {
		nsReqs := byNS[storageNS]
		if k8s.ForceNamespaceScope {
			pin := e.conn.NamespaceScopeTarget()
			if pin == "" || storageNS != pin {
				e.coverageGaps[readreason.OutsideNamespacePin] = true
				for _, hr := range nsReqs {
					e.helmResults = append(e.helmResults, workloadHealthHelmResult{
						ClaimID:          hr.ClaimID,
						StorageNamespace: hr.StorageNamespace,
						ReleaseName:      hr.ReleaseName,
						InventorySource:  "none",
						Coverage: workloadHealthHelmCoverage{
							Status:            "partial",
							IncompleteReasons: []string{string(readreason.OutsideNamespacePin)},
						},
					})
				}
				continue
			}
		}

		if k8s.OwnSecretReadBlocked(e.user) {
			fallbackReqs = append(fallbackReqs, nsReqs...)
			continue
		}

		storageAllowed := true
		if e.authenticated {
			if clusterSecretAllowed {
				storageAllowed = true
			} else if !clusterSecretChecked {
				// Cluster-wide SAR failed/exhausted -> cannot verify storage access; fall back.
				storageAllowed = false
			} else {
				ok, checked := e.checkSAR("", "secrets", storageNS, "list")
				storageAllowed = ok && checked
			}
		}

		if !storageAllowed {
			fallbackReqs = append(fallbackReqs, nsReqs...)
			continue
		}

		relNames := make([]string, 0, len(nsReqs))
		for _, hr := range nsReqs {
			relNames = append(relNames, hr.ReleaseName)
		}
		if helmClient == nil {
			e.tracker.markNonReusable()
			for _, hr := range nsReqs {
				e.helmResults = append(e.helmResults, workloadHealthHelmResult{
					ClaimID:          hr.ClaimID,
					StorageNamespace: hr.StorageNamespace,
					ReleaseName:      hr.ReleaseName,
					InventorySource:  "none",
					Coverage: workloadHealthHelmCoverage{
						Status:            "partial",
						IncompleteReasons: []string{string(readreason.ReadError)},
					},
				})
			}
			continue
		}
		manifests, err := helmClient.ReadStoredReleaseManifests(
			e.r.Context(),
			storageNS,
			relNames,
			e.user,
			maxWorkloadHealthDecodedReleaseBytes,
			&batchRemainingDecode,
		)
		if err != nil {
			e.tracker.markNonReusable()
			if helm.ReleaseReadDeniedForCaller(err) || errors.Is(err, k8s.ErrSecretCollectionDisabled) {
				fallbackReqs = append(fallbackReqs, nsReqs...)
				continue
			}
			for _, hr := range nsReqs {
				e.helmResults = append(e.helmResults, workloadHealthHelmResult{
					ClaimID:          hr.ClaimID,
					StorageNamespace: hr.StorageNamespace,
					ReleaseName:      hr.ReleaseName,
					InventorySource:  "none",
					Coverage: workloadHealthHelmCoverage{
						Status:            "partial",
						IncompleteReasons: []string{string(readreason.ReadError)},
					},
				})
			}
			continue
		}

		for _, hr := range nsReqs {
			m := manifests[hr.ReleaseName]
			res := workloadHealthHelmResult{
				ClaimID:          hr.ClaimID,
				StorageNamespace: hr.StorageNamespace,
				ReleaseName:      hr.ReleaseName,
				InventorySource:  "helm_storage",
				ReleaseRevision:  m.Revision,
				Coverage:         workloadHealthHelmCoverage{Status: "complete"},
			}
			var reasons []string
			addReason := func(r string) {
				if r != "" && !slices.Contains(reasons, r) {
					reasons = append(reasons, r)
				}
			}
			if m.DecodeTruncated {
				addReason("manifest_truncated")
			}

			competing := claimCount[helmKey{hr.StorageNamespace, hr.ReleaseName}] > 1
			attr := helmStorageAttribution(hr.OwnerBinding, competing)

			releaseVisibleCount := 0
			for _, ref := range m.Resources {
				if e.r.Context().Err() != nil {
					e.batchBudgetHit = true
					addReason("batch_budget_exceeded")
					break
				}
				kindClass := health.ClassifyKind(ref.Group, ref.Kind)
				if kindClass == health.KindClassNonWorkload {
					continue
				}
				allowed, _, isClusterScoped := e.authorizeObjectRead(ref.Group, ref.Kind, ref.Namespace)
				if !allowed {
					// Hidden member never consumes visible-member quota.
					addReason("member_access_denied")
					continue
				}
				if releaseVisibleCount >= maxWorkloadHealthExpandedPerRelease {
					addReason("manifest_truncated")
					break
				}
				lookup := e.lookupLiveObject(ref.Group, ref.Kind, ref.Namespace, ref.Name, isClusterScoped, kindClass)
				ok := e.recordMemberClaim(workloadHealthRef{
					Group:     ref.Group,
					Kind:      ref.Kind,
					Namespace: ref.Namespace,
					Name:      ref.Name,
				}, kindClass, lookup, workloadHealthClaim{
					ClaimID:     hr.ClaimID,
					Source:      "helm",
					Attribution: attr,
				})
				if !ok {
					e.batchBudgetHit = true
					addReason("batch_budget_exceeded")
					break
				}
				releaseVisibleCount++
			}

			if len(reasons) > 0 {
				slices.Sort(reasons)
				res.Coverage = workloadHealthHelmCoverage{
					Status:            "partial",
					IncompleteReasons: reasons,
				}
			}
			e.helmResults = append(e.helmResults, res)
		}
	}

	if len(fallbackReqs) == 0 {
		return
	}

	// Amortize a single caller-authorized stamped-inventory scan across all
	// Helm releases whose storage Secrets were denied.
	scope := e.buildObservedObjectScope()
	obsScan, err := helm.ScanObservedBatch(e.r.Context(), scope, maxWorkloadHealthVisitedObjects)
	if err != nil {
		e.tracker.markNonReusable()
		reason := string(readreason.ReadError)
		if errors.Is(err, helm.ErrObjectsUnavailable) {
			reason = string(readreason.KindSyncPending)
		}
		for _, hr := range fallbackReqs {
			e.helmResults = append(e.helmResults, workloadHealthHelmResult{
				ClaimID:          hr.ClaimID,
				StorageNamespace: hr.StorageNamespace,
				ReleaseName:      hr.ReleaseName,
				InventorySource:  "stamped_objects",
				Coverage: workloadHealthHelmCoverage{
					Status:            "partial",
					IncompleteReasons: []string{"helm_storage_denied", reason},
				},
			})
		}
		return
	}

	if obsScan.ScanBudgetExceeded() {
		e.scanBudgetHit = true
	}

	for _, hr := range fallbackReqs {
		reasons := []string{"helm_storage_denied"}
		addReason := func(r string) {
			if r != "" && !slices.Contains(reasons, r) {
				reasons = append(reasons, r)
			}
		}
		if obsScan.ScanBudgetExceeded() {
			addReason("scan_budget_exceeded")
		}
		if obsScan.Coverage().Status != resourceapi.CoverageComplete {
			addReason("observed_scan_partial")
		}

		refs, ambiguous := obsScan.ResolveReleaseInStorage(hr.StorageNamespace, hr.ReleaseName)
		if ambiguous {
			addReason("ambiguous_storage_mapping")
			slices.Sort(reasons)
			e.helmResults = append(e.helmResults, workloadHealthHelmResult{
				ClaimID:          hr.ClaimID,
				StorageNamespace: hr.StorageNamespace,
				ReleaseName:      hr.ReleaseName,
				InventorySource:  "stamped_objects",
				Coverage: workloadHealthHelmCoverage{
					Status:            "partial",
					IncompleteReasons: reasons,
				},
			})
			continue
		}

		attr := health.ClaimUnverified
		if hr.OwnerBinding == "mismatch" {
			attr = health.ClaimContradictory
		}

		releaseVisibleCount := 0
		for _, ref := range refs {
			kindClass := health.ClassifyKind(ref.Group, ref.Kind)
			if kindClass == health.KindClassNonWorkload {
				continue
			}
			if releaseVisibleCount >= maxWorkloadHealthExpandedPerRelease {
				addReason("manifest_truncated")
				break
			}
			// Stamped objects came from search.Scan which already enforced the
			// caller's namespace, exact-kind, and cluster-scope gates.
			isClusterScoped := false
			if disc := e.conn.Discovery(); disc != nil {
				isClusterScoped, _, _ = disc.ClassifyKindScope(ref.Kind, ref.Group)
			}
			lookup := e.lookupLiveObject(ref.Group, ref.Kind, ref.Namespace, ref.Name, isClusterScoped, kindClass)
			ok := e.recordMemberClaim(workloadHealthRef{
				Group:     ref.Group,
				Kind:      ref.Kind,
				Namespace: ref.Namespace,
				Name:      ref.Name,
			}, kindClass, lookup, workloadHealthClaim{
				ClaimID:     hr.ClaimID,
				Source:      "helm",
				Attribution: attr,
			})
			if !ok {
				e.batchBudgetHit = true
				addReason("batch_budget_exceeded")
				break
			}
			releaseVisibleCount++
		}

		slices.Sort(reasons)
		e.helmResults = append(e.helmResults, workloadHealthHelmResult{
			ClaimID:          hr.ClaimID,
			StorageNamespace: hr.StorageNamespace,
			ReleaseName:      hr.ReleaseName,
			InventorySource:  "stamped_objects",
			Coverage: workloadHealthHelmCoverage{
				Status:            "partial",
				IncompleteReasons: reasons,
			},
		})
	}
}

func (e *workloadHealthEvaluator) buildObservedObjectScope() *helm.ObjectScope {
	provider := search.NewCacheProviderFor(e.conn)
	if provider == nil {
		return nil
	}
	ceiling, failed := e.userNamespaces()
	var pin *string
	if k8s.ForceNamespaceScope {
		target := e.conn.NamespaceScopeTarget()
		pin = &target
	}
	kindRBAC := e.trackedSearchKindRBAC()
	access := search.ScanAccess{
		Discovery:            e.conn.Discovery(),
		Selection:            search.SelectNamespaces(provider, search.Query{}, readscope.NamespaceAccess{Namespaces: ceiling, Checked: !failed}, pin),
		NamespaceCheckFailed: failed,
		TypedKindAccess:      kindRBAC,
		CanReadClusterScoped: func(_, group, resource string) (bool, bool) {
			return e.checkSAR(group, resource, "", "list")
		},
		DynamicKindAccess: e.s.searchKindAccess(e.r, kindRBAC),
	}
	return &helm.ObjectScope{Pin: pin, Provider: provider, Access: access}
}

func (e *workloadHealthEvaluator) trackedSearchKindRBAC() func([]string, string, string) ([]string, []string, []string) {
	return func(namespaces []string, group, resource string) (allowed, denied, unchecked []string) {
		if !e.authenticated {
			return namespaces, nil, nil
		}
		checkResource := func(nsList []string, g, res string) ([]string, []string, []string) {
			return readscope.ClusterFirstNamespaceAccess(e.r.Context(), nsList, e.budget,
				func(ns string) (bool, bool) {
					ok, hit, exp := e.s.canReadCachedDecisionWithExpiry(e.r, g, res, ns, "list", false)
					if hit {
						e.tracker.record(exp)
					}
					return ok, hit
				},
				func(ns string) (bool, bool) {
					ok, authz, exp := e.s.canReadDecisionWithExpiry(e.r, g, res, ns, "list", false)
					if !authz {
						e.tracker.markNonReusable()
						return false, false
					}
					e.tracker.record(exp)
					return ok, true
				})
		}
		authGroup, authResource := k8s.ReadAuthorizingResource(group, resource, "list")
		if authGroup == group && authResource == resource {
			return checkResource(namespaces, group, resource)
		}
		return readscope.UnionClusterFirstNamespaceAccess(namespaces,
			func(nsList []string) ([]string, []string, []string) {
				return checkResource(nsList, authGroup, authResource)
			},
			func(nsList []string) ([]string, []string, []string) {
				return checkResource(nsList, group, resource)
			})
	}
}

func (e *workloadHealthEvaluator) recordMemberClaim(
	ref workloadHealthRef,
	kindClass health.KindClass,
	lookup liveObjectLookup,
	claim workloadHealthClaim,
) bool {
	key := memberMapKey{
		group:     ref.Group,
		kind:      ref.Kind,
		namespace: ref.Namespace,
		name:      ref.Name,
		uid:       lookup.uid,
	}
	existing := e.members[key]
	if existing != nil {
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

	m := &workloadHealthMember{
		Ref: workloadHealthRef{
			Group:     ref.Group,
			Kind:      ref.Kind,
			Namespace: ref.Namespace,
			Name:      ref.Name,
			UID:       lookup.uid,
		},
		KindClass:       kindClass,
		CollectionState: lookup.collectionState,
		Exists:          lookup.exists,
		Claims:          []workloadHealthClaim{claim},
	}

	if kindClass == health.KindClassWorkload {
		switch {
		case lookup.exists && lookup.obj != nil:
			activePods := e.activePodsForWorkload(lookup.obj)
			grade := health.GradeWorkloadWithPods(lookup.obj, activePods, e.now)
			m.Level = grade.Level
			m.Reason = grade.Reason
			m.PodName = grade.PodName
			m.RolloutPhase = grade.RolloutPhase
		case !lookup.exists && lookup.collectionState == "synced":
			m.Level = health.FleetUnhealthy
			m.Reason = "Missing"
		}
	}

	e.members[key] = m
	return true
}

func (e *workloadHealthEvaluator) sortedMembers() []workloadHealthMember {
	out := make([]workloadHealthMember, 0, len(e.members))
	for _, m := range e.members {
		slices.SortFunc(m.Claims, func(a, b workloadHealthClaim) int {
			return cmp.Or(
				cmp.Compare(a.ClaimID, b.ClaimID),
				cmp.Compare(a.Source, b.Source),
			)
		})
		out = append(out, *m)
	}
	slices.SortFunc(out, func(a, b workloadHealthMember) int {
		return cmp.Or(
			cmp.Compare(a.Ref.Group, b.Ref.Group),
			cmp.Compare(a.Ref.Kind, b.Ref.Kind),
			cmp.Compare(a.Ref.Namespace, b.Ref.Namespace),
			cmp.Compare(a.Ref.Name, b.Ref.Name),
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
		return cmp.Or(
			cmp.Compare(a.ClaimID, b.ClaimID),
			cmp.Compare(a.Source, b.Source),
			cmp.Compare(string(a.Code), string(b.Code)),
		)
	})
	return out
}

func (e *workloadHealthEvaluator) sortedHelmResults() []workloadHealthHelmResult {
	if len(e.helmResults) == 0 {
		return []workloadHealthHelmResult{}
	}
	out := slices.Clone(e.helmResults)
	slices.SortFunc(out, func(a, b workloadHealthHelmResult) int {
		return cmp.Or(
			cmp.Compare(a.ClaimID, b.ClaimID),
			cmp.Compare(a.StorageNamespace, b.StorageNamespace),
			cmp.Compare(a.ReleaseName, b.ReleaseName),
		)
	})
	return out
}

func (e *workloadHealthEvaluator) buildCoverage() *resourceapi.Coverage {
	scope := resourceapi.Scope{Type: resourceapi.ScopeAllNamespaces}
	readScope := &resourceapi.Scope{Type: resourceapi.ScopeAllNamespaces}
	var narrowedBy []resourceapi.Narrowing

	if k8s.ForceNamespaceScope {
		narrowedBy = append(narrowedBy, resourceapi.NarrowedByNamespacePin)
		if pin := e.conn.NamespaceScopeTarget(); pin != "" {
			ns := resourceapi.Names([]string{pin}, resourceapi.RESTSetLimit)
			scope = resourceapi.Scope{Type: resourceapi.ScopeNamespaces, Namespaces: ns}
			readScope = &resourceapi.Scope{Type: resourceapi.ScopeNamespaces, Namespaces: ns}
		} else {
			readScope = nil
			e.coverageGaps[readreason.OutsideNamespacePin] = true
		}
	}
	if e.authenticated {
		ceiling, failed := e.userNamespaces()
		if failed {
			readScope = nil
			e.coverageGaps[readreason.UserPermissionCheckFailed] = true
		} else if ceiling != nil {
			narrowedBy = append(narrowedBy, resourceapi.NarrowedByUserAccess)
			if len(ceiling) == 0 {
				readScope = nil
				e.coverageGaps[readreason.UserNoNamespaceAccess] = true
			} else if !k8s.ForceNamespaceScope {
				ns := resourceapi.Names(ceiling, resourceapi.RESTSetLimit)
				scope = resourceapi.Scope{Type: resourceapi.ScopeNamespaces, Namespaces: ns}
				readScope = &resourceapi.Scope{Type: resourceapi.ScopeNamespaces, Namespaces: ns}
			}
		}
	}

	for _, hr := range e.helmResults {
		if hr.Coverage.Status != "complete" {
			hasForbidden := slices.Contains(hr.Coverage.IncompleteReasons, "helm_storage_denied") ||
				slices.Contains(hr.Coverage.IncompleteReasons, "member_access_denied")
			if hasForbidden {
				e.coverageGaps[readreason.UserForbidden] = true
			} else if slices.Contains(hr.Coverage.IncompleteReasons, string(readreason.OutsideNamespacePin)) {
				e.coverageGaps[readreason.OutsideNamespacePin] = true
			} else {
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

	gaps := make([]resourceapi.Gap, 0, len(codes))
	for _, code := range codes {
		gaps = append(gaps, resourceapi.Gap{
			Code:       code,
			Namespaces: resourceapi.UnknownNames(),
		})
	}

	status := resourceapi.CoverageComplete
	if len(gaps) > 0 {
		status = resourceapi.CoveragePartial
	}

	return &resourceapi.Coverage{
		Status:     status,
		Scope:      scope,
		NarrowedBy: narrowedBy,
		Read:       readScope,
		Gaps:       gaps,
	}
}

func packWorkloadHealthMembers(
	all []workloadHealthMember,
	startOffset int,
	denied []workloadHealthDeniedClaim,
	helmResults []workloadHealthHelmResult,
	maxBytes int,
) (page []workloadHealthMember, nextOffset int, hasMore bool) {
	if len(all) == 0 || startOffset >= len(all) {
		return []workloadHealthMember{}, startOffset, false
	}
	deniedBytes, _ := json.Marshal(denied)
	helmBytes, _ := json.Marshal(helmResults)
	const envelopeReserve = 4 << 10
	used := envelopeReserve + len(deniedBytes) + len(helmBytes)

	page = make([]workloadHealthMember, 0, len(all)-startOffset)
	for i := startOffset; i < len(all); i++ {
		raw, _ := json.Marshal(all[i])
		if len(page) > 0 && used+len(raw)+1 > maxBytes {
			return page, i, true
		}
		page = append(page, all[i])
		used += len(raw) + 1
	}
	return page, len(all), false
}

func directClaimAttribution(
	ownerBinding string,
	expected *workloadHealthExpectedOwner,
	obj apiruntime.Object,
	competing bool,
) health.ClaimAttribution {
	if ownerBinding == "mismatch" {
		return health.ClaimContradictory
	}
	if obj == nil || expected == nil {
		if ownerBinding == "unverified" {
			return health.ClaimUnverified
		}
		return health.ClaimBound
	}

	acc, err := apimeta.Accessor(obj)
	if err != nil {
		return health.ClaimUnverified
	}
	ann := acc.GetAnnotations()
	ownerKind := ann["projectsveltos.io/owner-kind"]
	ownerName := ann["projectsveltos.io/owner-name"]
	regCluster := ann["projectsveltos.io/cluster"]

	// Check claims extracted via pkg/gitops as well so we stay aligned on Sveltos
	// owner-kind/owner-name/cluster conventions.
	if ownerKind == "" && ownerName == "" {
		for _, c := range gitops.Claims(resourceid.Ref{}, acc.GetLabels(), ann) {
			if c.Source == gitops.ClaimSveltosProfile {
				ownerKind = c.Manager.Kind
				ownerName = c.Manager.Name
				regCluster = c.RegisteredCluster
				break
			}
		}
	}

	if ownerKind == "" || ownerName == "" {
		return health.ClaimUnverified
	}
	if ownerKind != expected.Kind || ownerName != expected.Name {
		return health.ClaimContradictory
	}
	if expected.RegisteredCluster != "" && regCluster != "" && regCluster != expected.RegisteredCluster {
		return health.ClaimContradictory
	}
	if competing && (expected.RegisteredCluster == "" || regCluster == "") {
		return health.ClaimUnverified
	}
	if ownerBinding == "unverified" {
		return health.ClaimUnverified
	}
	return health.ClaimBound
}

func helmStorageAttribution(ownerBinding string, competing bool) health.ClaimAttribution {
	if ownerBinding == "mismatch" {
		return health.ClaimContradictory
	}
	if ownerBinding == "unverified" || competing {
		return health.ClaimUnverified
	}
	return health.ClaimBound
}

func typedCacheResource(group, kind string) (string, bool) {
	b, ok := resourceid.BuiltinForKind(kind)
	if !ok || !strings.EqualFold(b.Group, group) {
		return "", false
	}
	switch b.Resource {
	case "deployments", "statefulsets", "daemonsets", "replicasets",
		"jobs", "cronjobs", "pods", "persistentvolumeclaims",
		"services", "configmaps", "secrets", "namespaces",
		"ingresses", "serviceaccounts", "horizontalpodautoscalers",
		"poddisruptionbudgets", "networkpolicies", "nodes",
		"persistentvolumes", "storageclasses", "roles", "rolebindings",
		"clusterroles", "clusterrolebindings", "limitranges",
		"resourcequotas", "endpoints", "endpointslices", "ingressclasses":
		return b.Resource, true
	}
	return "", false
}

func objectUID(obj apiruntime.Object) string {
	if obj == nil {
		return ""
	}
	acc, err := apimeta.Accessor(obj)
	if err != nil {
		return ""
	}
	return string(acc.GetUID())
}

func typedPlanCollectionState(plan readplan.Plan) string {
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

func dynamicPlanCollectionState(plan readplan.Plan) string {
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
