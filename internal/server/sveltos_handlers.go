package server

import (
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/go-chi/chi/v5"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/util/validation"

	"github.com/skyhook-io/radar/internal/auth"
	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/internal/readscope"
	"github.com/skyhook-io/radar/pkg/k8score"
	"github.com/skyhook-io/radar/pkg/readreason"
	"github.com/skyhook-io/radar/pkg/resourceapi"
	"github.com/skyhook-io/radar/pkg/sveltos"
	"github.com/skyhook-io/radar/pkg/topology"
)

const (
	maxOverviewTargetsParam   = 64
	maxManagersTargetsParam   = 32
	maxExplainTargetsParam    = sveltos.MaxExplainTargets
	sveltosInvalidRequestCode = "invalid_request"
)

// GET /api/sveltos/overview returns compact Sveltos profile delivery rows
// (include=profiles, default), registered cluster rows with per-cluster
// delivery rollups (include=registrations), and/or lightweight registered
// cluster identities with optional kubeconfig Secret destination resolution
// (include=destinations).
//
// Authorization across run modes:
//   - Local (auth off, loopback): reads with Radar's kubeconfig identity;
//     enforces --namespace-scope pin; honors RADAR_SVELTOS_DESTINATIONS_ENABLED
//     and OwnSecretReadBlocked.
//   - In-cluster auth / Radar Hub: enforces per-kind `list` SAR on
//     clusterprofiles (cluster-scoped) and profiles (namespaced).
//     sveltosclusters follows caller namespace visibility for
//     include=registrations and keeps per-kind `list` SAR when
//     include=destinations resolves kubeconfig Secret fingerprints.
//     clustersummaries uses caller namespace visibility (skipped on
//     include=destinations alone). Unscoped reads never disclose hidden
//     namespace names.
//   - Shared without auth (0.0.0.0): requireSameOrigin blocks cross-site
//     browser reads; reads use Radar's own ServiceAccount access.
//
// Responses are bounded to 2 MiB before serialization (truncated: true with
// exact pre-truncation counts); cached informers are read without the 25k raw
// wire abort, and direct-read ErrResourceListTooLarge degrades into a coverage
// gap rather than failing the overview.
func (s *Server) handleSveltosOverview(w http.ResponseWriter, r *http.Request) {
	if !s.requireConnectedOrSyncing(w, r) {
		return
	}

	q := r.URL.Query()
	requested, err := parseSveltosNamespaces(q)
	if err != nil {
		s.writeErrorCode(w, http.StatusBadRequest, sveltosInvalidRequestCode, err.Error())
		return
	}
	includeProfiles, includeRegistrations, includeDestinations, err := parseSveltosOverviewInclude(q.Get("include"))
	if err != nil {
		s.writeErrorCode(w, http.StatusBadRequest, sveltosInvalidRequestCode, err.Error())
		return
	}
	filterTargets, err := parseSveltosTargetsFilter(q)
	if err != nil {
		s.writeErrorCode(w, http.StatusBadRequest, sveltosInvalidRequestCode, err.Error())
		return
	}
	expectedProfile, err := parseSveltosOverviewExpectedProfile(q)
	if err != nil {
		s.writeErrorCode(w, http.StatusBadRequest, sveltosInvalidRequestCode, err.Error())
		return
	}

	conn := k8s.BoundOrCurrent(r.Context())
	started := readCache(conn)
	startedDynamic := conn.DynamicResourceCache()
	if started == nil {
		s.writeNotConnected(w)
		return
	}

	needCP := includeProfiles || includeRegistrations || includeDestinations
	needP := includeProfiles || includeRegistrations || includeDestinations
	needSum := includeProfiles || includeRegistrations
	needSC := includeRegistrations || includeDestinations

	var pinSpecs []sveltosKindSpec
	if needP {
		pinSpecs = append(pinSpecs, sveltosKindProfiles)
	}
	if needSum {
		pinSpecs = append(pinSpecs, sveltosKindClusterSummaries)
	}
	if needSC {
		pinSpecs = append(pinSpecs, sveltosKindSveltosClusterRegistrations)
	}
	pinFail := s.checkExplicitOutsidePin(r, conn, requested, pinSpecs, false)
	if !sveltosCacheUnchanged(conn, started, startedDynamic) {
		s.writeCollectionFailure(w, "sveltos", errReadHandlesChanged)
		return
	}
	if pinFail != nil {
		s.writeReadFailure(w, "sveltos", pinFail, nil)
		return
	}

	readAuth := s.sveltosReadAuth(r)
	if needCP || needP || needSum {
		readAuth.Budget.Reserve(readscope.StagePrimaryInventory, 24)
	}
	if needSC {
		readAuth.Budget.Reserve(readscope.StageRegistrations, 16)
	}
	if includeDestinations && !s.noSveltosDestinations {
		readAuth.Budget.Reserve(readscope.StageDestinations, 16)
	}

	var cpRead, pRead, scRead sveltosKindRead

	var wg sync.WaitGroup
	if needCP {
		wg.Go(func() {
			cpRead = readSveltosKindWithAuth(r.Context(), readAuth, conn, started, startedDynamic, sveltosKindClusterProfiles, nil)
		})
	}
	if needP {
		wg.Go(func() {
			pRead = readSveltosKindWithAuth(r.Context(), readAuth, conn, started, startedDynamic, sveltosKindProfiles, requested)
		})
	}
	if needSC {
		wg.Go(func() {
			scRead = readSveltosKindWithAuth(r.Context(), readAuth, conn, started, startedDynamic, sveltosKindSveltosClusterRegistrations, requested)
		})
	}
	wg.Wait()
	readAuth.Budget.Finish(readscope.StagePrimaryInventory)

	if cpRead.Changed || pRead.Changed || scRead.Changed || !sveltosCacheUnchanged(conn, started, startedDynamic) {
		s.writeCollectionFailure(w, "sveltos", errReadHandlesChanged)
		return
	}

	if expectedProfile != nil {
		var items *[]*unstructured.Unstructured
		if expectedProfile.kindPlural == "clusterprofiles" && needCP {
			items = &cpRead.Items
		} else if expectedProfile.kindPlural == "profiles" && needP {
			items = &pRead.Items
		}
		if items != nil {
			refreshErr := s.refreshStaleSveltosProfileInSlice(r, conn, startedDynamic, items, *expectedProfile)
			if !sveltosCacheUnchanged(conn, started, startedDynamic) {
				s.writeCollectionFailure(w, "sveltos", errReadHandlesChanged)
				return
			}
			if refreshErr != nil {
				s.writeCollectionFailure(w, expectedProfile.kindPlural, refreshErr)
				return
			}
		}
	}

	var regNamespaceAllowed func(string) bool
	if includeRegistrations || includeDestinations {
		regNamespaceAllowed = sveltosRegistrationNamespaceFilter(r.Context(), readAuth, conn, requested)
		if !sveltosCacheUnchanged(conn, started, startedDynamic) {
			s.writeCollectionFailure(w, "sveltos", errReadHandlesChanged)
			return
		}
	}

	coverage := map[string]*resourceapi.Coverage{}
	if needCP && cpRead.Coverage != nil {
		coverage[sveltosKindClusterProfiles.Key] = cpRead.Coverage
	}
	if needP && pRead.Coverage != nil {
		coverage[sveltosKindProfiles.Key] = pRead.Coverage
	}
	if needSC && scRead.Coverage != nil {
		coverage[sveltosKindSveltosClusterRegistrations.Key] = scRead.Coverage
	}

	installed := false
	if inst := sveltosInstalled(conn.Discovery()); inst != nil {
		installed = *inst
	}

	var sumRead, capiRead, repRead sveltosKindRead
	sveltosClusters := scRead.Items
	var rolloutRegs []*unstructured.Unstructured
	var hasRolloutRegs bool
	if needSum {
		allProfs := make([]*unstructured.Unstructured, 0, len(cpRead.Items)+len(pRead.Items))
		allProfs = append(allProfs, cpRead.Items...)
		allProfs = append(allProfs, pRead.Items...)
		plan := sveltos.PlanDeliveryEvidence(allProfs, requested)
		ev := loadSveltosDeliveryEvidence(r.Context(), readAuth, conn, started, startedDynamic, plan, sveltosDeliveryEvidenceOptions{})
		if ev.Changed {
			s.writeCollectionFailure(w, "sveltos", errReadHandlesChanged)
			return
		}
		sumRead = ev.Summaries
		capiRead = ev.CAPIClusters
		repRead = ev.Reports
		if sumRead.Coverage != nil {
			coverage[sveltosKindClusterSummaries.Key] = sumRead.Coverage
		}
		if ev.ReadSveltos && ev.SveltosClusters.Coverage != nil && ev.SveltosClusters.Coverage.Status != resourceapi.CoverageComplete {
			coverage[sveltosKindSveltosClusters.Key] = ev.SveltosClusters.Coverage
		}
		if ev.ReadCAPI && capiRead.Coverage != nil && capiRead.Coverage.Status != resourceapi.CoverageComplete {
			coverage[sveltosKindCAPIClusters.Key] = capiRead.Coverage
		}
		if ev.ReadReports && repRead.Coverage != nil && repRead.Coverage.Status != resourceapi.CoverageComplete {
			coverage[sveltosKindClusterReports.Key] = repRead.Coverage
		}
		if !needSC {
			sveltosClusters = ev.SveltosClusters.Items
		} else if ev.ReadSveltos {
			hasRolloutRegs = true
			rolloutRegs = make([]*unstructured.Unstructured, 0, len(ev.SveltosClusters.Items)+len(capiRead.Items))
			rolloutRegs = append(rolloutRegs, ev.SveltosClusters.Items...)
			rolloutRegs = append(rolloutRegs, capiRead.Items...)
		}
	}
	readAuth.Budget.Finish(readscope.StageRegistrations)

	var destinations map[sveltos.TargetKey]sveltos.DestinationIdentity
	if includeDestinations && !s.noSveltosDestinations {
		destRead := readSveltosKindWithAuth(r.Context(), readAuth, conn, started, startedDynamic, sveltosKindSveltosClusterDestinations, requested)
		readAuth.Budget.Finish(readscope.StageDestinations)
		if destRead.Changed || !sveltosCacheUnchanged(conn, started, startedDynamic) {
			s.writeCollectionFailure(w, "sveltos", errReadHandlesChanged)
			return
		}
		if destRead.Coverage != nil {
			coverage[sveltosKindSveltosClusterDestinations.Key] = destRead.Coverage
		}
		destAllowNS := func(ns string) bool {
			return (regNamespaceAllowed == nil || regNamespaceAllowed(ns)) &&
				destRead.ScopeRead.Covers != nil && destRead.ScopeRead.Covers(ns)
		}
		destinations = resolveSveltosDestinations(r.Context(), conn, started, destRead.Items, cpRead.Items, pRead.Items, destAllowNS)
		if !sveltosCacheUnchanged(conn, started, startedDynamic) {
			s.writeCollectionFailure(w, "sveltos", errReadHandlesChanged)
			return
		}
	}

	overview, buildErr := sveltos.BuildOverview(sveltos.OverviewInput{
		Context:                      conn.ContextName(),
		Installed:                    installed,
		ClusterProfiles:              cpRead.Items,
		Profiles:                     pRead.Items,
		Summaries:                    sumRead.Items,
		Reports:                      repRead.Items,
		SveltosClusters:              sveltosClusters,
		CAPIClusters:                 capiRead.Items,
		RolloutRegistrations:         rolloutRegs,
		HasRolloutRegistrations:      hasRolloutRegs,
		ClusterProfilesRead:          cpRead.ScopeRead,
		ProfilesRead:                 pRead.ScopeRead,
		SummariesRead:                sumRead.ScopeRead,
		SveltosClustersRead:          scRead.ScopeRead,
		IncludeProfiles:              includeProfiles,
		IncludeRegistrations:         includeRegistrations,
		IncludeDestinations:          includeDestinations,
		DestinationsDisabled:         s.noSveltosDestinations,
		Destinations:                 destinations,
		FilterTargets:                filterTargets,
		RegistrationNamespaceAllowed: regNamespaceAllowed,
		Coverage:                     coverage,
		ByteBudget:                   sveltosOverviewByteBudget,
	})

	if !sveltosCacheUnchanged(conn, started, startedDynamic) {
		s.writeCollectionFailure(w, "sveltos", errReadHandlesChanged)
		return
	}
	if buildErr != nil {
		if errors.Is(buildErr, sveltos.ErrDetailTooLarge) {
			s.writeReadFailure(w, "sveltos", readFailuref(readreason.ListTooLarge, "Sveltos overview exceeds the response size budget"), nil)
			return
		}
		log.Printf("[sveltos] Failed to build overview: %v", buildErr)
		s.writeError(w, http.StatusInternalServerError, "Failed to build Sveltos overview")
		return
	}
	s.writeJSON(w, overview)
}

// GET /api/sveltos/profiles/{kind}/{namespace}/{name} returns single-profile
// delivery detail, profile-wide pause and write-guard facts, relationships,
// paginated targets (with optional pinned ?target=), independent cleanup, and
// secondary read coverage.
//
// Primary GET authorization requires an exact `get` decision on the requested
// kind (profiles in namespace, clusterprofiles cluster-wide): 403
// user_forbidden, 503 user_permission_check_failed, 404 object_not_found /
// namespace_not_found, 409 outside_namespace_pin. Secondary ClusterSummary
// reads degrade denials/failures into coverage gaps.
func (s *Server) handleSveltosProfileDetail(w http.ResponseWriter, r *http.Request) {
	if !s.requireConnectedOrSyncing(w, r) {
		return
	}

	kindPlural, namespace, name, err := parseSveltosProfilePath(
		chi.URLParam(r, "kind"),
		chi.URLParam(r, "namespace"),
		chi.URLParam(r, "name"),
	)
	if err != nil {
		s.writeErrorCode(w, http.StatusBadRequest, sveltosInvalidRequestCode, err.Error())
		return
	}

	q := r.URL.Query()
	includeEvidence, includePlanOverview, includeExplainCandidates, err := parseSveltosProfileInclude(q.Get("include"))
	if err != nil {
		s.writeErrorCode(w, http.StatusBadRequest, sveltosInvalidRequestCode, err.Error())
		return
	}
	explainTargets, err := parseSveltosExplainParam(q)
	if err != nil {
		s.writeErrorCode(w, http.StatusBadRequest, sveltosInvalidRequestCode, err.Error())
		return
	}
	requestedNS, err := parseSveltosNamespaces(q)
	if err != nil {
		s.writeErrorCode(w, http.StatusBadRequest, sveltosInvalidRequestCode, err.Error())
		return
	}
	var pinnedTarget *sveltos.TargetKey
	if rawTarget := strings.TrimSpace(q.Get("target")); rawTarget != "" {
		tk, err := parseSveltosTargetKey(rawTarget)
		if err != nil {
			s.writeErrorCode(w, http.StatusBadRequest, sveltosInvalidRequestCode, fmt.Sprintf("invalid target: %v", err))
			return
		}
		pinnedTarget = &tk
	}
	offset := 0
	if rawOffset := strings.TrimSpace(q.Get("offset")); rawOffset != "" {
		v, err := strconv.Atoi(rawOffset)
		if err != nil || v < 0 {
			s.writeErrorCode(w, http.StatusBadRequest, sveltosInvalidRequestCode, "offset must be a non-negative integer")
			return
		}
		offset = v
	}
	limit := sveltos.DefaultTargetsLimit
	if rawLimit := strings.TrimSpace(q.Get("limit")); rawLimit != "" {
		v, err := strconv.Atoi(rawLimit)
		if err != nil || v < 1 || v > sveltos.MaxTargetsLimit {
			s.writeErrorCode(w, http.StatusBadRequest, sveltosInvalidRequestCode, fmt.Sprintf("limit must be between 1 and %d", sveltos.MaxTargetsLimit))
			return
		}
		limit = v
	}
	var stateFilter sveltos.TargetState
	if rawState := strings.TrimSpace(q.Get("state")); rawState != "" {
		st := sveltos.TargetState(rawState)
		if !isValidSveltosTargetState(st) {
			s.writeErrorCode(w, http.StatusBadRequest, sveltosInvalidRequestCode, fmt.Sprintf("unknown state %q", rawState))
			return
		}
		stateFilter = st
	}

	conn := k8s.BoundOrCurrent(r.Context())
	started := readCache(conn)
	startedDynamic := conn.DynamicResourceCache()
	if started == nil {
		s.writeNotConnected(w)
		return
	}

	// Enforce an exact per-kind `get` decision on the requested profile kind so
	// namespace visibility (e.g. list pods) never bypasses profile identity RBAC.
	if allowed, checked := s.canReadDecision(r, sveltos.ConfigGroup, kindPlural, namespace, "get"); !allowed {
		if !sveltosCacheUnchanged(conn, started, startedDynamic) {
			s.writeCollectionFailure(w, kindPlural, errReadHandlesChanged)
			return
		}
		msg := fmt.Sprintf("no access to %s in namespace %q", kindPlural, namespace)
		if kindPlural == "clusterprofiles" {
			msg = "no access to clusterprofiles (cluster-scoped resource requires explicit RBAC)"
		}
		s.writeReadFailure(w, kindPlural, permissionFailure(checked, msg), nil)
		return
	}
	if !sveltosCacheUnchanged(conn, started, startedDynamic) {
		s.writeCollectionFailure(w, kindPlural, errReadHandlesChanged)
		return
	}
	if namespace != "" {
		if pinFail := outsideNamespacePin(conn, namespace); pinFail != nil {
			s.writeReadFailure(w, kindPlural, pinFail, nil)
			return
		}
		if auth.UserFromContext(r.Context()) == nil {
			if missing := started.KnownMissingNamespaces([]string{namespace}); len(missing) > 0 {
				s.writeReadFailure(w, kindPlural, readFailuref(readreason.NamespaceNotFound, "namespace %q doesn't exist in this cluster", namespace), nil)
				return
			}
		}
	}
	if conn.Discovery() == nil {
		s.writeReadFailure(w, kindPlural, readFailuref(readreason.ClusterConnecting, "%s is not discovered yet, please retry shortly", kindPlural), nil)
		return
	}
	gvr, ok := conn.Discovery().GetGVRWithGroup(kindPlural, sveltos.ConfigGroup)
	if !ok {
		if startedDynamic != nil && startedDynamic.GetDiscoveryStatus() != k8score.CRDDiscoveryComplete {
			s.writeReadFailure(w, kindPlural, readFailuref(readreason.KindSyncPending, "Resource discovery is still loading"), nil)
			return
		}
		s.writeReadFailure(w, kindPlural, readFailuref(readreason.KindUnknown, "cannot resolve %q in group %q", kindPlural, sveltos.ConfigGroup), nil)
		return
	}
	if kindPlural == "clusterprofiles" && requestedNS != nil {
		pinFail := s.checkExplicitOutsidePin(r, conn, requestedNS, []sveltosKindSpec{sveltosKindClusterSummaries}, false)
		if !sveltosCacheUnchanged(conn, started, startedDynamic) {
			s.writeCollectionFailure(w, kindPlural, errReadHandlesChanged)
			return
		}
		if pinFail != nil {
			s.writeReadFailure(w, kindPlural, pinFail, nil)
			return
		}
	}

	expectedUID := strings.TrimSpace(q.Get("expectedUid"))
	expectedRV := strings.TrimSpace(q.Get("expectedResourceVersion"))
	obj, err := readDynamicResourceGet(r.Context(), started, kindPlural, sveltos.ConfigGroup, namespace, name)
	if !sveltosCacheUnchanged(conn, started, startedDynamic) {
		s.writeCollectionFailure(w, kindPlural, errReadHandlesChanged)
		return
	}
	if err == nil && (expectedUID != "" || expectedRV != "") && !sveltosCachedObjectMatchesExpected(obj, expectedUID, expectedRV) {
		if startedDynamic == nil || startedDynamic.IsStopped() {
			s.writeCollectionFailure(w, kindPlural, errReadHandlesChanged)
			return
		}
		obj, err = startedDynamic.GetDirect(r.Context(), gvr, namespace, name)
		if !sveltosCacheUnchanged(conn, started, startedDynamic) {
			s.writeCollectionFailure(w, kindPlural, errReadHandlesChanged)
			return
		}
	}
	if err != nil {
		if errors.Is(err, k8s.ErrUnknownDynamicKind) {
			s.writeErrorCode(w, http.StatusBadRequest, string(readreason.KindUnknown), err.Error())
			return
		}
		if apierrors.IsNotFound(err) || errors.Is(err, k8score.ErrResourceNotFound) {
			s.writeErrorCode(w, http.StatusNotFound, string(readreason.ObjectNotFound), err.Error())
			return
		}
		s.writeCollectionFailure(w, kindPlural, err)
		return
	}

	setTypeMeta(obj)
	var rels *topology.Relationships
	if !(includeExplainCandidates && !includeEvidence && !includePlanOverview && len(explainTargets) == 0 && pinnedTarget == nil && stateFilter == "" && offset == 0) {
		rels = s.relationshipsFor(r, obj)
	}

	detail, changed, err := ReadSveltosProfileDetailWithOptions(
		r.Context(),
		s.sveltosReadAuth(r),
		conn,
		started,
		startedDynamic,
		obj,
		rels,
		pinnedTarget,
		limit,
		resourceapi.RESTSetLimit,
		nil,
		SveltosProfileDetailOptions{
			RequestedNamespaces:      requestedNS,
			IncludeEvidence:          includeEvidence,
			IncludePlanOverview:      includePlanOverview,
			IncludeExplainCandidates: includeExplainCandidates,
			ExplainTargets:           explainTargets,
			Offset:                   offset,
			Query:                    q.Get("q"),
			StateFilter:              stateFilter,
		},
	)
	if changed || !sveltosCacheUnchanged(conn, started, startedDynamic) {
		s.writeCollectionFailure(w, kindPlural, errReadHandlesChanged)
		return
	}
	if err != nil {
		if errors.Is(err, sveltos.ErrDetailTooLarge) {
			s.writeReadFailure(w, kindPlural, readFailuref(readreason.ListTooLarge, "Sveltos profile detail exceeds the response size budget; reduce limit or narrow filters"), nil)
			return
		}
		log.Printf("[sveltos] Failed to build profile detail %s/%s/%s: %v", kindPlural, namespace, name, err)
		s.writeError(w, http.StatusInternalServerError, "Failed to build Sveltos profile detail")
		return
	}
	s.writeJSON(w, detail)
}

// GET /api/sveltos/clusters/{type}/{namespace}/{name} returns single-cluster
// registration connection status, worst-first targeting profiles evaluated via
// pkg/sveltos.ReadDeliveryWithOptions, and per-kind secondary read coverage.
//
// Authorization: applies the same target-namespace visibility and pin rule as
// the board before reading anything — targets outside the pin or in a hidden
// namespace return the same 404 object_not_found as an unknown cluster, even
// when a readable ClusterProfile references them. Within a visible namespace,
// registration objects (SveltosCluster or CAPI Cluster) follow namespace
// visibility like generic resource reads; if the registration read fails, is
// unverified due to partial discovery, or is absent while readable profiles
// target the cluster, the route returns 200 with registrationState set to
// "unreadable", "unknown", or "not-registered".
func (s *Server) handleSveltosClusterDetail(w http.ResponseWriter, r *http.Request) {
	if !s.requireConnectedOrSyncing(w, r) {
		return
	}

	clusterType, target, resourceName, err := parseSveltosClusterPath(
		chi.URLParam(r, "type"),
		chi.URLParam(r, "namespace"),
		chi.URLParam(r, "name"),
	)
	if err != nil {
		s.writeErrorCode(w, http.StatusBadRequest, sveltosInvalidRequestCode, err.Error())
		return
	}

	q := r.URL.Query()
	includeApplied, includeNonTargeting, err := parseSveltosClusterInclude(q.Get("include"))
	if err != nil {
		s.writeErrorCode(w, http.StatusBadRequest, sveltosInvalidRequestCode, err.Error())
		return
	}
	offset := 0
	if rawOffset := strings.TrimSpace(q.Get("offset")); rawOffset != "" {
		v, err := strconv.Atoi(rawOffset)
		if err != nil || v < 0 {
			s.writeErrorCode(w, http.StatusBadRequest, sveltosInvalidRequestCode, "offset must be a non-negative integer")
			return
		}
		offset = v
	}
	limit := sveltos.DefaultTargetsLimit
	if rawLimit := strings.TrimSpace(q.Get("limit")); rawLimit != "" {
		v, err := strconv.Atoi(rawLimit)
		if err != nil || v < 1 || v > sveltos.MaxTargetsLimit {
			s.writeErrorCode(w, http.StatusBadRequest, sveltosInvalidRequestCode, fmt.Sprintf("limit must be between 1 and %d", sveltos.MaxTargetsLimit))
			return
		}
		limit = v
	}

	conn := k8s.BoundOrCurrent(r.Context())
	started := readCache(conn)
	startedDynamic := conn.DynamicResourceCache()
	if started == nil {
		s.writeNotConnected(w)
		return
	}

	notFoundBody := fmt.Sprintf("%s %s/%s not found", target.Kind, target.Namespace, target.Name)

	// Gate target.Namespace before reading anything so hidden or out-of-pin
	// namespaces never disclose existence, pin membership, or secondary coverage.
	readAuth := s.sveltosReadAuth(r)
	selection, selCode := readAuth.namespaceSelection(r.Context(), conn, started, []string{target.Namespace})
	if !sveltosCacheUnchanged(conn, started, startedDynamic) {
		s.writeCollectionFailure(w, resourceName, errReadHandlesChanged)
		return
	}
	if selCode == readreason.UserPermissionCheckFailed {
		s.writeReadFailure(w, resourceName, readFailuref(selCode, "Radar could not determine your namespace access; retry when the permission check is available"), nil)
		return
	}
	if len(selection.Gaps) > 0 {
		switch selection.Gaps[0].Code {
		case readreason.NamespaceNotFound:
			s.writeReadFailure(w, resourceName, readFailuref(readreason.NamespaceNotFound, "namespace %q doesn't exist in this cluster", target.Namespace), nil)
			return
		case readreason.OutsideNamespacePin, readreason.UserNamespaceNotVisible:
			s.writeErrorCode(w, http.StatusNotFound, string(readreason.ObjectNotFound), notFoundBody)
			return
		}
	}

	regRead, regHardErr, regChanged := s.readSveltosClusterRegistration(r, conn, started, startedDynamic, target, resourceName)
	if regChanged || !sveltosCacheUnchanged(conn, started, startedDynamic) {
		s.writeCollectionFailure(w, resourceName, errReadHandlesChanged)
		return
	}

	detail, changed, buildErr := ReadSveltosClusterDetailWithOptions(
		r.Context(),
		readAuth,
		conn,
		started,
		startedDynamic,
		target,
		regRead,
		resourceapi.RESTSetLimit,
		nil,
		SveltosClusterDetailOptions{
			IncludeApplied:      includeApplied,
			IncludeNonTargeting: includeNonTargeting,
			NonTargetingOffset:  offset,
			NonTargetingLimit:   limit,
			NonTargetingQuery:   q.Get("q"),
		},
	)
	if changed || !sveltosCacheUnchanged(conn, started, startedDynamic) {
		s.writeCollectionFailure(w, resourceName, errReadHandlesChanged)
		return
	}
	if buildErr != nil {
		if errors.Is(buildErr, sveltos.ErrDetailTooLarge) {
			s.writeReadFailure(w, resourceName, readFailuref(readreason.ListTooLarge, "Sveltos cluster detail exceeds the response size budget"), nil)
			return
		}
		log.Printf("[sveltos] Failed to build cluster detail %s/%s/%s: %v", clusterType, target.Namespace, target.Name, buildErr)
		s.writeError(w, http.StatusInternalServerError, "Failed to build Sveltos cluster detail")
		return
	}

	if regRead.Object == nil && detail.ProfilesTotal == 0 {
		if regHardErr != nil {
			s.writeReadFailure(w, resourceName, regHardErr, nil)
			return
		}
		s.writeErrorCode(w, http.StatusNotFound, string(readreason.ObjectNotFound), notFoundBody)
		return
	}

	s.writeJSON(w, detail)
}

func singleNamespaceGapCoverage(ns string, code readreason.Code) *resourceapi.Coverage {
	return &resourceapi.Coverage{
		Status: resourceapi.CoveragePartial,
		Scope: resourceapi.Scope{
			Type:       resourceapi.ScopeNamespaces,
			Namespaces: resourceapi.Names([]string{ns}, resourceapi.RESTSetLimit),
		},
		Gaps: []resourceapi.Gap{{
			Code:       code,
			Namespaces: resourceapi.Names([]string{ns}, resourceapi.RESTSetLimit),
		}},
	}
}

func (s *Server) readSveltosClusterRegistration(
	r *http.Request,
	conn *k8s.Connection,
	started *k8s.ResourceCache,
	startedDynamic *k8s.DynamicResourceCache,
	target sveltos.ClusterRef,
	resourceName string,
) (SveltosClusterRegistrationRead, *resourceReadFailure, bool) {
	if conn.Discovery() == nil {
		return SveltosClusterRegistrationRead{
			State:       sveltos.RegistrationUnknown,
			CoverageKey: resourceName,
			Coverage:    singleNamespaceGapCoverage(target.Namespace, readreason.ClusterConnecting),
		}, readFailuref(readreason.ClusterConnecting, "%s is not discovered yet, please retry shortly", resourceName), false
	}
	if _, ok := conn.Discovery().GetGVRWithGroup(resourceName, target.Group); !ok {
		return missingRegistrationKindResult(conn, startedDynamic, target, resourceName), missingRegistrationKindError(conn, startedDynamic, target, resourceName), false
	}

	obj, getErr := readDynamicResourceGet(r.Context(), started, resourceName, target.Group, target.Namespace, target.Name)
	if !sveltosCacheUnchanged(conn, started, startedDynamic) {
		return SveltosClusterRegistrationRead{}, nil, true
	}
	if getErr != nil {
		if errors.Is(getErr, k8s.ErrUnknownDynamicKind) {
			return missingRegistrationKindResult(conn, startedDynamic, target, resourceName), missingRegistrationKindError(conn, startedDynamic, target, resourceName), false
		}
		if apierrors.IsNotFound(getErr) || errors.Is(getErr, k8score.ErrResourceNotFound) {
			return SveltosClusterRegistrationRead{
				State: sveltos.RegistrationNotRegistered,
			}, nil, false
		}
		failure := collectionFailure(resourceName, getErr)
		return SveltosClusterRegistrationRead{
			State:       sveltos.RegistrationUnreadable,
			CoverageKey: resourceName,
			Coverage:    singleNamespaceGapCoverage(target.Namespace, failure.code),
		}, failure, false
	}
	setTypeMeta(obj)
	return SveltosClusterRegistrationRead{Object: obj}, nil, false
}

func missingRegistrationKindResult(
	conn *k8s.Connection,
	startedDynamic *k8s.DynamicResourceCache,
	target sveltos.ClusterRef,
	resourceName string,
) SveltosClusterRegistrationRead {
	if startedDynamic == nil || startedDynamic.GetDiscoveryStatus() != k8score.CRDDiscoveryComplete {
		return SveltosClusterRegistrationRead{
			State:       sveltos.RegistrationUnknown,
			CoverageKey: resourceName,
			Coverage:    singleNamespaceGapCoverage(target.Namespace, readreason.KindSyncPending),
		}
	}
	if conn.Discovery() != nil && conn.Discovery().GroupHadPartialDiscovery(target.Group) {
		return SveltosClusterRegistrationRead{
			State:       sveltos.RegistrationUnknown,
			CoverageKey: resourceName,
			Coverage:    singleNamespaceGapCoverage(target.Namespace, readreason.ReadError),
		}
	}
	return SveltosClusterRegistrationRead{
		State: sveltos.RegistrationNotRegistered,
	}
}

func missingRegistrationKindError(
	conn *k8s.Connection,
	startedDynamic *k8s.DynamicResourceCache,
	target sveltos.ClusterRef,
	resourceName string,
) *resourceReadFailure {
	if startedDynamic == nil || startedDynamic.GetDiscoveryStatus() != k8score.CRDDiscoveryComplete {
		return readFailuref(readreason.KindSyncPending, "Resource discovery is still loading")
	}
	if conn.Discovery() != nil && conn.Discovery().GroupHadPartialDiscovery(target.Group) {
		return readFailuref(readreason.ReadError, "discovery for group %q was incomplete; cannot verify %s %s/%s", target.Group, target.Kind, target.Namespace, target.Name)
	}
	return nil
}

// GET /api/sveltos/managers performs per-management-cluster reverse lookup for
// a Helm release (kind=HelmRelease&group=helm.sh) or a Sveltos-annotated object
// across candidate target registrations (max 32).
//
// Authorization: clusterprofiles uses cluster-scoped `list` SAR, profiles uses
// per-kind namespaced `list` SAR in target namespaces, and clustersummaries
// uses caller namespace visibility in target namespaces. Denials/failures
// degrade into per-kind coverage gaps; 409 outside_namespace_pin is returned
// when all visible target namespaces fall outside --namespace-scope.
func (s *Server) handleSveltosManagers(w http.ResponseWriter, r *http.Request) {
	if !s.requireConnectedOrSyncing(w, r) {
		return
	}

	in, targetNS, err := parseSveltosManagersQuery(r.URL.Query())
	if err != nil {
		s.writeErrorCode(w, http.StatusBadRequest, sveltosInvalidRequestCode, err.Error())
		return
	}

	conn := k8s.BoundOrCurrent(r.Context())
	started := readCache(conn)
	startedDynamic := conn.DynamicResourceCache()
	if started == nil {
		s.writeNotConnected(w)
		return
	}

	needCP := in.Helm || in.OwnerKind == "ClusterProfile"
	needP := in.Helm || in.OwnerKind == "Profile"

	pinSpecs := []sveltosKindSpec{sveltosKindClusterSummaries}
	if needP {
		pinSpecs = append(pinSpecs, sveltosKindProfiles)
	}
	pinFail := s.checkExplicitOutsidePin(r, conn, targetNS, pinSpecs, true)
	if !sveltosCacheUnchanged(conn, started, startedDynamic) {
		s.writeCollectionFailure(w, "sveltos", errReadHandlesChanged)
		return
	}
	if pinFail != nil {
		s.writeReadFailure(w, "sveltos", pinFail, nil)
		return
	}

	var sumRead, cpRead, pRead sveltosKindRead
	var wg sync.WaitGroup
	wg.Go(func() {
		sumRead = s.readSveltosKind(r, conn, started, startedDynamic, sveltosKindClusterSummaries, targetNS)
	})
	if needCP {
		wg.Go(func() {
			cpRead = s.readSveltosKind(r, conn, started, startedDynamic, sveltosKindClusterProfiles, nil)
		})
	}
	if needP {
		wg.Go(func() {
			pRead = s.readSveltosKind(r, conn, started, startedDynamic, sveltosKindProfiles, targetNS)
		})
	}
	wg.Wait()

	if sumRead.Changed || cpRead.Changed || pRead.Changed || !sveltosCacheUnchanged(conn, started, startedDynamic) {
		s.writeCollectionFailure(w, "sveltos", errReadHandlesChanged)
		return
	}

	in.Summaries = sumRead.Items
	in.ClusterProfiles = cpRead.Items
	in.Profiles = pRead.Items
	managers := sveltos.FindManagers(in)

	coverage := map[string]*resourceapi.Coverage{}
	if sumRead.Coverage != nil {
		coverage[sveltosKindClusterSummaries.Key] = sumRead.Coverage
	}
	if needCP && cpRead.Coverage != nil {
		coverage[sveltosKindClusterProfiles.Key] = cpRead.Coverage
	}
	if needP && pRead.Coverage != nil {
		coverage[sveltosKindProfiles.Key] = pRead.Coverage
	}

	if !sveltosCacheUnchanged(conn, started, startedDynamic) {
		s.writeCollectionFailure(w, "sveltos", errReadHandlesChanged)
		return
	}
	s.writeJSON(w, sveltos.ManagersResponse{
		Context:  conn.ContextName(),
		Managers: managers,
		Coverage: coverage,
	})
}

func (s *Server) checkExplicitOutsidePin(r *http.Request, conn *k8s.Connection, requested []string, specs []sveltosKindSpec, requireAll bool) *resourceReadFailure {
	if !k8s.ForceNamespaceScope || len(requested) == 0 {
		return nil
	}
	visible := requested
	if auth.UserFromContext(r.Context()) != nil {
		allowedSet := make(map[string]bool, len(requested))
		var ceiling []string
		var ceilingLoaded, ceilingFailed bool
		loadCeiling := func() ([]string, bool) {
			if !ceilingLoaded {
				ceiling, ceilingFailed = s.getUserNamespacesWithStatus(r, nil)
				ceilingLoaded = true
			}
			return ceiling, ceilingFailed
		}

		for _, spec := range specs {
			if spec.ClusterScoped {
				continue
			}
			if spec.RequirePerKindListSAR {
				if clusterAllowed, _ := s.canReadDecision(r, spec.Group, spec.Resource, "", "list"); clusterAllowed {
					for _, ns := range requested {
						allowedSet[ns] = true
					}
					break
				}
				for _, ns := range requested {
					if allowedSet[ns] {
						continue
					}
					if allowed, _ := s.canReadDecision(r, spec.Group, spec.Resource, ns, "list"); allowed {
						allowedSet[ns] = true
					}
				}
				continue
			}
			c, failed := loadCeiling()
			if failed {
				continue
			}
			exactGroup, exactResource := k8s.ExactNamespaceAccessResource(conn.Discovery(), spec.Resource, spec.Group)
			for _, ns := range requested {
				if allowedSet[ns] {
					continue
				}
				if c != nil && !slices.Contains(c, ns) {
					continue
				}
				if exactResource != "" {
					if allowed, _ := s.canReadDecision(r, exactGroup, exactResource, ns, "list"); !allowed {
						continue
					}
				}
				allowedSet[ns] = true
			}
		}

		visible = nil
		for _, ns := range requested {
			if allowedSet[ns] {
				visible = append(visible, ns)
			}
		}
		if len(visible) == 0 {
			return nil
		}
	}
	if requireAll {
		var firstFail *resourceReadFailure
		for _, ns := range requested {
			if outsideNamespacePin(conn, ns) == nil {
				return nil
			}
		}
		for _, ns := range visible {
			if fail := outsideNamespacePin(conn, ns); fail != nil {
				firstFail = fail
				break
			}
		}
		return firstFail
	}
	for _, ns := range visible {
		if fail := outsideNamespacePin(conn, ns); fail != nil {
			return fail
		}
	}
	return nil
}

func parseSveltosNamespaces(q url.Values) ([]string, error) {
	namespaces := parseNamespaces(q)
	for _, ns := range namespaces {
		if errs := validation.IsDNS1123Label(ns); len(errs) > 0 {
			return nil, fmt.Errorf("invalid namespace %q", ns)
		}
	}
	return namespaces, nil
}

func parseSveltosOverviewInclude(raw string) (profiles, registrations, destinations bool, err error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return true, false, false, nil
	}
	for _, part := range strings.Split(trimmed, ",") {
		tok := strings.TrimSpace(part)
		switch tok {
		case "profiles":
			profiles = true
		case "registrations":
			registrations = true
		case "destinations":
			destinations = true
		default:
			return false, false, false, fmt.Errorf("unknown include token %q", tok)
		}
	}
	return profiles, registrations, destinations, nil
}

func parseSveltosProfileInclude(raw string) (evidence, planOverview, explainCandidates bool, err error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return false, false, false, nil
	}
	for _, part := range strings.Split(trimmed, ",") {
		tok := strings.TrimSpace(part)
		switch tok {
		case "evidence":
			evidence = true
		case "plan-overview":
			planOverview = true
		case "explain-candidates":
			explainCandidates = true
		default:
			return false, false, false, fmt.Errorf("unknown include token %q", tok)
		}
	}
	return evidence, planOverview, explainCandidates, nil
}

func parseSveltosClusterInclude(raw string) (applied, nonTargeting bool, err error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return false, false, nil
	}
	for _, part := range strings.Split(trimmed, ",") {
		tok := strings.TrimSpace(part)
		switch tok {
		case "applied":
			applied = true
		case "non-targeting":
			nonTargeting = true
		default:
			return false, false, fmt.Errorf("unknown include token %q", tok)
		}
	}
	return applied, nonTargeting, nil
}

func parseSveltosExplainParam(q url.Values) ([]sveltos.TargetKey, error) {
	rawVals, present := q["explain"]
	if !present {
		return nil, nil
	}
	var out []sveltos.TargetKey
	count := 0
	for _, raw := range rawVals {
		if strings.TrimSpace(raw) == "" {
			return nil, errors.New("explain must not be empty")
		}
		for _, p := range strings.Split(raw, ",") {
			count++
			if count > maxExplainTargetsParam {
				return nil, fmt.Errorf("explain exceeds maximum of %d entries", maxExplainTargetsParam)
			}
			tk, err := parseSveltosTargetKey(p)
			if err != nil {
				return nil, fmt.Errorf("invalid explain entry %q: %v", p, err)
			}
			out = append(out, tk)
		}
	}
	if len(out) == 0 {
		return nil, errors.New("explain must not be empty")
	}
	return out, nil
}

func parseSveltosTargetsFilter(q url.Values) (map[sveltos.TargetKey]bool, error) {
	rawVals, present := q["targets"]
	if !present {
		return nil, nil
	}
	out := make(map[sveltos.TargetKey]bool)
	count := 0
	for _, raw := range rawVals {
		if strings.TrimSpace(raw) == "" {
			return nil, errors.New("targets must not be empty")
		}
		parts := strings.Split(raw, ",")
		for _, p := range parts {
			count++
			if count > maxOverviewTargetsParam {
				return nil, fmt.Errorf("targets exceeds maximum of %d entries", maxOverviewTargetsParam)
			}
			tk, err := parseSveltosTargetKey(p)
			if err != nil {
				return nil, fmt.Errorf("invalid targets entry %q: %v", p, err)
			}
			out[tk] = true
		}
	}
	if len(out) == 0 {
		return nil, errors.New("targets must not be empty")
	}
	return out, nil
}

func parseSveltosTargetKey(raw string) (sveltos.TargetKey, error) {
	parts := strings.Split(strings.TrimSpace(raw), "/")
	if len(parts) != 3 {
		return sveltos.TargetKey{}, fmt.Errorf("expected <sveltos|capi>/<namespace>/<name>")
	}
	var group, kind string
	switch strings.ToLower(parts[0]) {
	case "sveltos":
		group, kind = sveltos.ClusterGroup, "SveltosCluster"
	case "capi":
		group, kind = sveltos.CAPIGroup, "Cluster"
	default:
		return sveltos.TargetKey{}, fmt.Errorf("unknown cluster type %q", parts[0])
	}
	ns, name := parts[1], parts[2]
	if len(validation.IsDNS1123Label(ns)) > 0 {
		return sveltos.TargetKey{}, fmt.Errorf("invalid target namespace %q", ns)
	}
	if name == "" || len(validation.IsDNS1123Subdomain(name)) > 0 {
		return sveltos.TargetKey{}, fmt.Errorf("invalid target name %q", name)
	}
	return sveltos.TargetKey{
		Group:     group,
		Kind:      kind,
		Namespace: ns,
		Name:      name,
	}, nil
}

func parseSveltosProfilePath(rawKind, rawNS, rawName string) (kindPlural, namespace, name string, err error) {
	name = strings.TrimSpace(rawName)
	if name == "" {
		return "", "", "", errors.New("profile name is required")
	}
	switch strings.ToLower(strings.TrimSpace(rawKind)) {
	case "clusterprofiles", "clusterprofile":
		if rawNS != "_" {
			return "", "", "", errors.New("clusterprofiles requires '_' as namespace")
		}
		return "clusterprofiles", "", name, nil
	case "profiles", "profile":
		if rawNS == "" || rawNS == "_" || len(validation.IsDNS1123Label(rawNS)) > 0 {
			return "", "", "", fmt.Errorf("profiles requires a valid namespace, got %q", rawNS)
		}
		return "profiles", rawNS, name, nil
	default:
		return "", "", "", fmt.Errorf("unsupported Sveltos profile kind %q", rawKind)
	}
}

func parseSveltosClusterPath(rawType, rawNS, rawName string) (clusterType string, target sveltos.ClusterRef, resourceName string, err error) {
	name := strings.TrimSpace(rawName)
	if name == "" {
		return "", sveltos.ClusterRef{}, "", errors.New("cluster name is required")
	}
	if rawNS == "" || rawNS == "_" || len(validation.IsDNS1123Label(rawNS)) > 0 {
		return "", sveltos.ClusterRef{}, "", fmt.Errorf("cluster requires a valid namespace, got %q", rawNS)
	}
	switch strings.ToLower(strings.TrimSpace(rawType)) {
	case "sveltos":
		return "sveltos", sveltos.ClusterRef{
			Group:     sveltos.ClusterGroup,
			Kind:      "SveltosCluster",
			Namespace: rawNS,
			Name:      name,
		}, "sveltosclusters", nil
	case "capi":
		return "capi", sveltos.ClusterRef{
			Group:     sveltos.CAPIGroup,
			Kind:      "Cluster",
			Namespace: rawNS,
			Name:      name,
		}, "clusters", nil
	default:
		return "", sveltos.ClusterRef{}, "", fmt.Errorf("unsupported Sveltos cluster type %q", rawType)
	}
}

func isValidSveltosTargetState(st sveltos.TargetState) bool {
	return st == sveltos.StateCleanup || slices.Contains(sveltos.StateOrder, st)
}

func parseSveltosManagersQuery(q url.Values) (sveltos.ManagersInput, []string, error) {
	kind := strings.TrimSpace(q.Get("kind"))
	group := strings.TrimSpace(q.Get("group"))
	namespace := strings.TrimSpace(q.Get("namespace"))
	name := strings.TrimSpace(q.Get("name"))
	ownerKind := strings.TrimSpace(q.Get("ownerKind"))
	ownerName := strings.TrimSpace(q.Get("ownerName"))
	annotatedRaw := strings.TrimSpace(q.Get("annotatedTarget"))

	if kind == "" {
		return sveltos.ManagersInput{}, nil, errors.New("kind is required")
	}
	if name == "" {
		return sveltos.ManagersInput{}, nil, errors.New("name is required")
	}
	if namespace != "" && len(validation.IsDNS1123Label(namespace)) > 0 {
		return sveltos.ManagersInput{}, nil, fmt.Errorf("invalid namespace %q", namespace)
	}

	var targets []sveltos.TargetKey
	for _, rawVal := range q["target"] {
		for _, part := range strings.Split(rawVal, ",") {
			tk, err := parseSveltosTargetKey(part)
			if err != nil {
				return sveltos.ManagersInput{}, nil, fmt.Errorf("invalid target %q: %v", part, err)
			}
			targets = append(targets, tk)
			if len(targets) > maxManagersTargetsParam {
				return sveltos.ManagersInput{}, nil, fmt.Errorf("target exceeds maximum of %d entries", maxManagersTargetsParam)
			}
		}
	}
	if len(targets) == 0 {
		return sveltos.ManagersInput{}, nil, errors.New("at least one target is required")
	}

	isHelm := kind == "HelmRelease" && group == "helm.sh"
	var annotatedTarget *sveltos.TargetKey
	if isHelm {
		if namespace == "" {
			return sveltos.ManagersInput{}, nil, errors.New("namespace is required for HelmRelease")
		}
	} else {
		if ownerKind != "ClusterProfile" && ownerKind != "Profile" {
			return sveltos.ManagersInput{}, nil, fmt.Errorf("ownerKind must be ClusterProfile or Profile, got %q", ownerKind)
		}
		if ownerName == "" || len(validation.IsDNS1123Subdomain(ownerName)) > 0 {
			return sveltos.ManagersInput{}, nil, fmt.Errorf("invalid ownerName %q", ownerName)
		}
		if annotatedRaw == "" {
			return sveltos.ManagersInput{}, nil, errors.New("annotatedTarget is required")
		}
		tk, err := parseSveltosTargetKey(annotatedRaw)
		if err != nil {
			return sveltos.ManagersInput{}, nil, fmt.Errorf("invalid annotatedTarget %q: %v", annotatedRaw, err)
		}
		annotatedTarget = &tk
	}

	nsSet := make([]string, 0, len(targets))
	for _, t := range targets {
		nsSet = append(nsSet, t.Namespace)
	}
	slices.Sort(nsSet)
	nsSet = slices.Compact(nsSet)

	return sveltos.ManagersInput{
		Kind:            kind,
		Group:           group,
		Namespace:       namespace,
		Name:            name,
		Helm:            isHelm,
		Targets:         targets,
		AnnotatedTarget: annotatedTarget,
		OwnerKind:       ownerKind,
		OwnerName:       ownerName,
	}, nsSet, nil
}

type sveltosOverviewExpectedProfile struct {
	kindPlural  string
	namespace   string
	name        string
	expectedUID string
	expectedRV  string
}

func parseSveltosOverviewExpectedProfile(q url.Values) (*sveltosOverviewExpectedProfile, error) {
	rawProfile := strings.TrimSpace(q.Get("expectedProfile"))
	expectedUID := strings.TrimSpace(q.Get("expectedUid"))
	expectedRV := strings.TrimSpace(q.Get("expectedResourceVersion"))
	if rawProfile == "" && expectedUID == "" && expectedRV == "" {
		return nil, nil
	}
	if rawProfile == "" || (expectedUID == "" && expectedRV == "") {
		return nil, fmt.Errorf("expectedProfile requires <kind>/<namespace>/<name> and expectedResourceVersion or expectedUid")
	}
	parts := strings.Split(rawProfile, "/")
	if len(parts) != 3 {
		return nil, fmt.Errorf("invalid expectedProfile %q: expected <kind>/<namespace>/<name>", rawProfile)
	}
	kindPlural, namespace, name, err := parseSveltosProfilePath(parts[0], parts[1], parts[2])
	if err != nil {
		return nil, fmt.Errorf("invalid expectedProfile %q: %w", rawProfile, err)
	}
	return &sveltosOverviewExpectedProfile{
		kindPlural:  kindPlural,
		namespace:   namespace,
		name:        name,
		expectedUID: expectedUID,
		expectedRV:  expectedRV,
	}, nil
}

func (s *Server) refreshStaleSveltosProfileInSlice(
	r *http.Request,
	conn *k8s.Connection,
	dynamicCache *k8s.DynamicResourceCache,
	items *[]*unstructured.Unstructured,
	req sveltosOverviewExpectedProfile,
) error {
	if items == nil || len(*items) == 0 || conn.Discovery() == nil {
		return nil
	}
	idx := -1
	for i, item := range *items {
		if item != nil && item.GetNamespace() == req.namespace && item.GetName() == req.name {
			idx = i
			break
		}
	}
	if idx < 0 || sveltosCachedObjectMatchesExpected((*items)[idx], req.expectedUID, req.expectedRV) {
		return nil
	}
	if allowed, _ := s.canReadDecision(r, sveltos.ConfigGroup, req.kindPlural, req.namespace, "get"); !allowed {
		return nil
	}
	gvr, ok := conn.Discovery().GetGVRWithGroup(req.kindPlural, sveltos.ConfigGroup)
	if !ok {
		return nil
	}
	if dynamicCache == nil || dynamicCache.IsStopped() {
		return errReadHandlesChanged
	}
	fresh, err := dynamicCache.GetDirect(r.Context(), gvr, req.namespace, req.name)
	if err != nil {
		if apierrors.IsNotFound(err) {
			*items = append((*items)[:idx], (*items)[idx+1:]...)
			return nil
		}
		return err
	}
	(*items)[idx] = fresh
	return nil
}

func sveltosCachedObjectMatchesExpected(obj *unstructured.Unstructured, expectedUID, expectedRV string) bool {
	if obj == nil {
		return false
	}
	if expectedUID != "" && string(obj.GetUID()) != expectedUID {
		return false
	}
	if expectedRV != "" && obj.GetResourceVersion() != expectedRV {
		return false
	}
	return true
}
