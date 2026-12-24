package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"
	"golang.org/x/sync/errgroup"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/client-go/dynamic"

	"github.com/skyhook-io/radar/internal/auth"
	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/internal/readscope"
	aicontext "github.com/skyhook-io/radar/pkg/ai/context"
	"github.com/skyhook-io/radar/pkg/k8score"
	"github.com/skyhook-io/radar/pkg/readreason"
	"github.com/skyhook-io/radar/pkg/resourceapi"
	"github.com/skyhook-io/radar/pkg/sveltos"
	"github.com/skyhook-io/radar/pkg/topology"
)

const (
	maxManagersTargetsParam                         = 32
	sveltosInvalidRequestCode                       = "invalid_request"
	sveltosTargetsLimitExceededCode readreason.Code = "targets_limit_exceeded"
)

func (s *Server) parseSveltosScopedQuery(w http.ResponseWriter, r *http.Request) (url.Values, map[sveltos.TargetKey]bool, bool) {
	raw := r.URL.RawQuery
	var q url.Values
	if len(raw) <= sveltos.MaxTargetQueryBytes {
		var err error
		q, err = url.ParseQuery(raw)
		if err != nil {
			s.writeErrorCode(w, http.StatusBadRequest, sveltosInvalidRequestCode, "invalid query")
			return nil, nil, false
		}
	}
	if q == nil || len(q["target"]) > sveltos.MaxQueryTargets {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusRequestURITooLong)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"error":      "Sveltos target query exceeds the request limit",
			"error_code": sveltosTargetsLimitExceededCode,
			"maxTargets": sveltos.MaxQueryTargets,
			"maxBytes":   sveltos.MaxTargetQueryBytes,
		})
		return nil, nil, false
	}
	var targets map[sveltos.TargetKey]bool
	if vals := q["target"]; len(vals) > 0 {
		targets = make(map[sveltos.TargetKey]bool, len(vals))
		for _, val := range vals {
			key, err := sveltos.ParseTargetKey(val)
			if err != nil {
				s.writeErrorCode(w, http.StatusBadRequest, sveltosInvalidRequestCode, "invalid target; use <type>/<namespace>/<name>")
				return nil, nil, false
			}
			targets[key] = true
		}
	}
	return q, targets, true
}

// GET /api/sveltos/overview returns display-only Sveltos profile
// delivery rows (include=profiles, default), registered cluster rows with
// per-cluster delivery rollups (include=registrations), and/or lightweight
// registered cluster identities with optional kubeconfig Secret destination
// resolution (include=destinations). Repeat target to scope the answer.
func (s *Server) handleSveltosOverview(w http.ResponseWriter, r *http.Request) {
	q, filterTargets, ok := s.parseSveltosScopedQuery(w, r)
	if !ok {
		return
	}
	if !s.requireConnectedOrSyncing(w, r) {
		return
	}
	requested, err := parseSveltosNamespaces(q)
	if err != nil {
		s.writeErrorCode(w, http.StatusBadRequest, sveltosInvalidRequestCode, err.Error())
		return
	}
	include := strings.TrimSpace(q.Get("include"))
	includeProfiles := include == ""
	var includeRegistrations, includeDestinations bool
	if include != "" {
		for _, part := range strings.Split(include, ",") {
			switch token := strings.TrimSpace(part); token {
			case "profiles":
				includeProfiles = true
			case "registrations":
				includeRegistrations = true
			case "destinations":
				includeDestinations = true
			default:
				s.writeErrorCode(w, http.StatusBadRequest, sveltosInvalidRequestCode, fmt.Sprintf("unknown include token %q", token))
				return
			}
		}
	}
	var limit int
	if rawLimit := strings.TrimSpace(q.Get("limit")); rawLimit != "" {
		v, err := strconv.Atoi(rawLimit)
		if err != nil || v < 1 || v > sveltos.MaxOverviewPageLimit {
			s.writeErrorCode(w, http.StatusBadRequest, sveltosInvalidRequestCode, fmt.Sprintf("limit must be between 1 and %d", sveltos.MaxOverviewPageLimit))
			return
		}
		limit = v
	}
	profCursor := strings.TrimSpace(q.Get("profilesCursor"))
	regCursor := strings.TrimSpace(q.Get("registrationsCursor"))

	conn := k8s.BoundOrCurrent(r.Context())
	started := readCache(conn)
	startedDynamic := conn.DynamicResourceCache()
	if started == nil {
		s.writeNotConnected(w)
		return
	}

	needSum := includeProfiles || includeRegistrations
	needSC := includeRegistrations || includeDestinations

	// Base overview reads (including pin preflight) share one 48-check allowance
	// whether or not include=destinations is requested; destinations spend a
	// separate bounded 16-check share so total fresh SARs never exceed MaxAccessChecks (64).
	const (
		sveltosOverviewBaseBudget = 48
		sveltosDestinationsBudget = readscope.MaxAccessChecks - sveltosOverviewBaseBudget
	)
	baseBudget := readscope.NewAccessBudget(sveltosOverviewBaseBudget)
	r = withRequestAccessBudget(r, baseBudget)

	pinFail := checkExplicitOutsidePin(conn, requested, false)
	if !sveltosCacheUnchanged(conn, started, startedDynamic) {
		s.writeCollectionFailure(w, "sveltos", errReadHandlesChanged)
		return
	}
	if pinFail != nil {
		s.writeReadFailure(w, "sveltos", pinFail, nil)
		return
	}

	readAuth := s.callerReadAuth(r)

	var cpRead, pRead, scRead sveltosKindRead

	var wg errgroup.Group
	wg.Go(func() error {
		cpRead = readSveltosKindWithAuth(r.Context(), readAuth, conn, started, startedDynamic, sveltosKindClusterProfiles, nil)
		return nil
	})
	wg.Go(func() error {
		pRead = readSveltosKindWithAuth(r.Context(), readAuth, conn, started, startedDynamic, sveltosKindProfiles, requested)
		return nil
	})
	if needSC {
		wg.Go(func() error {
			scRead = readSveltosKindWithAuth(r.Context(), readAuth, conn, started, startedDynamic, sveltosKindSveltosClusterRegistrations, requested)
			return nil
		})
	}
	_ = wg.Wait()

	if cpRead.Changed || pRead.Changed || scRead.Changed || !sveltosCacheUnchanged(conn, started, startedDynamic) {
		s.writeCollectionFailure(w, "sveltos", errReadHandlesChanged)
		return
	}

	baseVis := SveltosTargetNamespaceVisibility(r.Context(), readAuth, conn, nil)
	if !sveltosCacheUnchanged(conn, started, startedDynamic) {
		s.writeCollectionFailure(w, "sveltos", errReadHandlesChanged)
		return
	}
	targetAllowed := baseVis.narrow(requested).Allowed

	coverage := map[string]*resourceapi.Coverage{}
	if cpRead.Coverage != nil {
		coverage[sveltosKindClusterProfiles.Key] = cpRead.Coverage
	}
	if pRead.Coverage != nil {
		coverage[sveltosKindProfiles.Key] = pRead.Coverage
	}
	if needSC && scRead.Coverage != nil {
		coverage[sveltosKindSveltosClusterRegistrations.Key] = scRead.Coverage
	}

	var sumRead, capiRead, repRead sveltosKindRead
	var rolloutSCScope sveltos.ScopeRead
	var rolloutSCCov *resourceapi.Coverage
	sveltosClusters := scRead.Items
	var rolloutRegs []*unstructured.Unstructured
	if needSum {
		allProfs := make([]*unstructured.Unstructured, 0, len(cpRead.Items)+len(pRead.Items))
		allProfs = append(allProfs, cpRead.Items...)
		allProfs = append(allProfs, pRead.Items...)
		plan := sveltos.PlanDeliveryEvidenceForScope(allProfs, requested, baseVis.CallerAllowed())
		ev := loadSveltosDeliveryEvidence(r.Context(), readAuth, conn, started, startedDynamic, plan, sveltosDeliveryEvidenceOptions{})
		if ev.Changed {
			s.writeCollectionFailure(w, "sveltos", errReadHandlesChanged)
			return
		}
		sumRead = ev.Summaries
		capiRead = ev.CAPIClusters
		repRead = ev.Reports
		rolloutSCScope = ev.SveltosClusters.ScopeRead
		mergeDeliveryEvidenceCoverage(coverage, ev, 0)
		if ev.ReadSveltos && ev.SveltosClusters.Coverage != nil && ev.SveltosClusters.Coverage.Status != resourceapi.CoverageComplete {
			rolloutSCCov = ev.SveltosClusters.Coverage
		}
		if !needSC {
			sveltosClusters = ev.SveltosClusters.Items
		} else if ev.ReadSveltos {
			rolloutRegs = make([]*unstructured.Unstructured, 0, len(ev.SveltosClusters.Items)+len(capiRead.Items))
			rolloutRegs = append(rolloutRegs, ev.SveltosClusters.Items...)
			rolloutRegs = append(rolloutRegs, capiRead.Items...)
		}
	}
	var resolveDestinations func(map[sveltos.TargetKey]sveltos.DestinationTarget) map[sveltos.TargetKey]sveltos.DestinationIdentity
	if includeDestinations && !s.noSveltosDestinations {
		destAuth := readAuth
		destAuth.Budget = readscope.NewAccessBudget(sveltosDestinationsBudget)
		destRead := readSveltosKindWithAuth(r.Context(), destAuth, conn, started, startedDynamic, sveltosKindSveltosClusterDestinations, requested)
		if destRead.Changed || !sveltosCacheUnchanged(conn, started, startedDynamic) {
			s.writeCollectionFailure(w, "sveltos", errReadHandlesChanged)
			return
		}
		if destRead.Coverage != nil {
			coverage[sveltosKindSveltosClusterDestinations.Key] = destRead.Coverage
		}
		destAllowNS := func(ns string) bool {
			return (targetAllowed == nil || targetAllowed(ns)) &&
				destRead.ScopeRead.Covers != nil && destRead.ScopeRead.Covers(ns)
		}
		authorized := make(map[sveltos.TargetKey]sveltos.DestinationTarget)
		for _, sc := range destRead.Items {
			if sc == nil || sc.GetName() == "" || !destAllowNS(sc.GetNamespace()) {
				continue
			}
			key := sveltos.TargetKey{Group: sveltos.ClusterGroup, Kind: "SveltosCluster", Namespace: sc.GetNamespace(), Name: sc.GetName()}
			authorized[key] = sveltos.RegistrationDestinationTarget(sc)
		}
		capiTargets := make(map[string]map[sveltos.TargetKey]bool)
		for _, profile := range slices.Concat(cpRead.Items, pRead.Items) {
			if profile == nil {
				continue
			}
			for _, key := range sveltos.CAPITargets(profile, targetAllowed) {
				if capiTargets[key.Namespace] == nil {
					capiTargets[key.Namespace] = make(map[sveltos.TargetKey]bool)
				}
				capiTargets[key.Namespace][key] = true
			}
		}
		var capiAllowed []string
		if len(capiTargets) > 0 {
			capiAllowed, _, _ = destAuth.clusterFirstAccess(r.Context(), sveltosKindCAPIClusters.Group, sveltosKindCAPIClusters.Resource, "list", slices.Sorted(maps.Keys(capiTargets)))
		}
		resolveDestinations = func(visible map[sveltos.TargetKey]sveltos.DestinationTarget) map[sveltos.TargetKey]sveltos.DestinationIdentity {
			if !sveltosCacheUnchanged(conn, started, startedDynamic) {
				return nil
			}
			targets := make(map[sveltos.TargetKey]sveltos.DestinationTarget)
			for key, target := range visible {
				if authorizedTarget, ok := authorized[key]; ok {
					targets[key] = authorizedTarget
				} else if _, allowed := slices.BinarySearch(capiAllowed, key.Namespace); allowed && capiTargets[key.Namespace][key] {
					targets[key] = target
				}
			}
			return resolveSveltosDestinations(r.Context(), conn, started, targets)
		}
	}

	profilesCoverage := make(map[string]*resourceapi.Coverage, len(coverage))
	for _, key := range []string{
		sveltosKindClusterProfiles.Key,
		sveltosKindProfiles.Key,
		sveltosKindClusterSummaries.Key,
		sveltosKindCAPIClusters.Key,
		sveltosKindClusterReports.Key,
	} {
		if c := coverage[key]; c != nil {
			profilesCoverage[key] = c
		}
	}
	if rolloutSCCov != nil {
		profilesCoverage[sveltosKindSveltosClusterRegistrations.Key] = rolloutSCCov
	}

	var displayAllowed func(string) bool
	if requested != nil {
		displayAllowed = targetAllowed
	}
	overview, buildErr := buildSveltosOverview(sveltos.OverviewInput{
		Context:                    conn.ContextName(),
		ProfilesFilterHash:         overviewFilterHash(requested, false, filterTargets),
		RegistrationsFilterHash:    overviewFilterHash(requested, includeDestinations, filterTargets),
		ProfilesCoverage:           profilesCoverage,
		ClusterProfiles:            cpRead.Items,
		Profiles:                   pRead.Items,
		Summaries:                  sumRead.Items,
		Reports:                    repRead.Items,
		SveltosClusters:            sveltosClusters,
		CAPIClusters:               capiRead.Items,
		RolloutRegistrations:       rolloutRegs,
		ClusterProfilesRead:        cpRead.ScopeRead,
		ProfilesRead:               pRead.ScopeRead,
		SummariesRead:              sumRead.ScopeRead,
		RolloutSveltosClustersRead: rolloutSCScope,
		RolloutCAPIClustersRead:    capiRead.ScopeRead,
		IncludeProfiles:            includeProfiles,
		IncludeRegistrations:       includeRegistrations,
		IncludeDestinations:        includeDestinations,
		DestinationsDisabled:       s.noSveltosDestinations,
		ResolveDestinations:        resolveDestinations,
		FilterTargets:              filterTargets,
		Limit:                      limit,
		ProfilesCursor:             profCursor,
		RegistrationsCursor:        regCursor,
		TargetNamespaceAllowed:     baseVis.CallerAllowed(),
		DisplayNamespaceAllowed:    displayAllowed,
		Coverage:                   coverage,
		ByteBudget:                 sveltos.DefaultByteBudget,
		Redact:                     aicontext.RedactSecrets,
	})

	if !sveltosCacheUnchanged(conn, started, startedDynamic) {
		s.writeCollectionFailure(w, "sveltos", errReadHandlesChanged)
		return
	}
	if buildErr != nil {
		if errors.Is(buildErr, sveltos.ErrInvalidCursor) {
			s.writeErrorCode(w, http.StatusBadRequest, sveltosInvalidRequestCode, "invalid pagination cursor")
			return
		}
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

func overviewFilterHash(requested []string, incDest bool, filterTargets map[sveltos.TargetKey]bool) string {
	var parts []string
	if incDest {
		parts = append(parts, "dest=true")
	}
	if len(requested) > 0 {
		ns := slices.Clone(requested)
		slices.Sort(ns)
		parts = append(parts, "ns="+strings.Join(ns, ","))
	}
	if len(filterTargets) > 0 {
		tks := make([]string, 0, len(filterTargets))
		for k := range filterTargets {
			tks = append(tks, sveltos.TargetKeyAPIString(k))
		}
		slices.Sort(tks)
		parts = append(parts, "targets="+strings.Join(tks, ","))
	}
	return sveltos.CursorFilterDigest(parts...)
}

// GET /api/sveltos/join-inventory returns the deterministic, cursor-bound
// profile↔target membership relation independent of applied-evidence grants.
func (s *Server) handleSveltosJoinInventory(w http.ResponseWriter, r *http.Request) {
	q, filterTargets, ok := s.parseSveltosScopedQuery(w, r)
	if !ok {
		return
	}
	if !s.requireConnectedOrSyncing(w, r) {
		return
	}
	requested, err := parseSveltosNamespaces(q)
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
	sessionGen := readSessionGeneration(r.Context(), conn)

	budget := readscope.NewAccessBudget(readscope.MaxAccessChecks)
	r = withRequestAccessBudget(r, budget)

	pinFail := checkExplicitOutsidePin(conn, requested, false)
	if !sveltosCacheUnchanged(conn, started, startedDynamic) || !sveltosAdmissionUnchanged(r.Context(), conn, sessionGen) {
		s.writeCollectionFailure(w, "sveltos", errReadHandlesChanged)
		return
	}
	if pinFail != nil {
		s.writeReadFailure(w, "sveltos", pinFail, nil)
		return
	}

	readAuth := s.callerReadAuth(r)
	targetNS := requested
	if len(filterTargets) > 0 {
		names := map[string]bool{}
		for target := range filterTargets {
			if requested == nil || slices.Contains(requested, target.Namespace) {
				names[target.Namespace] = true
			}
		}
		targetNS = slices.Sorted(maps.Keys(names))
	}
	var cpRead, pRead, sumRead, scRead, capiRead sveltosKindRead
	var wg errgroup.Group
	readNamespaced := func(out *sveltosKindRead, spec sveltosKindSpec) {
		if len(filterTargets) == 0 || len(targetNS) > 0 {
			wg.Go(func() error {
				*out = readSveltosKindWithAuth(r.Context(), readAuth, conn, started, startedDynamic, spec, targetNS)
				return nil
			})
		}
	}
	wg.Go(func() error {
		cpRead = readSveltosKindWithAuth(r.Context(), readAuth, conn, started, startedDynamic, sveltosKindClusterProfiles, nil)
		return nil
	})
	readNamespaced(&pRead, sveltosKindProfiles)
	readNamespaced(&sumRead, sveltosKindClusterSummaries)
	_ = wg.Wait()
	if cpRead.Changed || pRead.Changed || sumRead.Changed || !sveltosCacheUnchanged(conn, started, startedDynamic) {
		s.writeCollectionFailure(w, "sveltos", errReadHandlesChanged)
		return
	}
	readNamespaced(&scRead, sveltosKindSveltosClusterRegistrations)
	readNamespaced(&capiRead, sveltosKindCAPIClusters)
	_ = wg.Wait()

	if scRead.Changed || capiRead.Changed || !sveltosCacheUnchanged(conn, started, startedDynamic) {
		s.writeCollectionFailure(w, "sveltos", errReadHandlesChanged)
		return
	}

	coverage := map[string]*resourceapi.Coverage{}
	if cpRead.Coverage != nil {
		coverage[sveltosKindClusterProfiles.Key] = cpRead.Coverage
	}
	if pRead.Coverage != nil {
		coverage[sveltosKindProfiles.Key] = pRead.Coverage
	}
	if sumRead.Coverage != nil {
		coverage[sveltosKindClusterSummaries.Key] = sumRead.Coverage
	}
	if scRead.Coverage != nil {
		coverage[sveltosKindSveltosClusterRegistrations.Key] = scRead.Coverage
	}
	if capiRead.Coverage != nil && (capiRead.Coverage.Status != resourceapi.CoverageComplete || len(capiRead.Items) > 0) {
		coverage[sveltosKindCAPIClusters.Key] = capiRead.Coverage
	}

	targetVis := SveltosTargetNamespaceVisibility(r.Context(), readAuth, conn, requested)
	if !sveltosCacheUnchanged(conn, started, startedDynamic) || !sveltosAdmissionUnchanged(r.Context(), conn, sessionGen) {
		s.writeCollectionFailure(w, "sveltos", errReadHandlesChanged)
		return
	}

	inv, buildErr := sveltos.BuildJoinInventory(sveltos.JoinInventoryInput{
		SessionGen:             sessionGen,
		InputDigest:            overviewFilterHash(requested, false, filterTargets),
		Cursor:                 strings.TrimSpace(q.Get("cursor")),
		ByteBudget:             sveltos.MaxJoinInventoryPageBytes,
		ClusterProfiles:        cpRead.Items,
		Profiles:               pRead.Items,
		Summaries:              sumRead.Items,
		SveltosClusters:        scRead.Items,
		CAPIClusters:           capiRead.Items,
		SummariesRead:          sumRead.ScopeRead,
		SveltosClustersRead:    scRead.ScopeRead,
		CAPIClustersRead:       capiRead.ScopeRead,
		TargetNamespaceAllowed: targetVis.Allowed,
		FilterTargets:          filterTargets,
		Coverage:               coverage,
	})
	if !sveltosCacheUnchanged(conn, started, startedDynamic) || !sveltosAdmissionUnchanged(r.Context(), conn, sessionGen) {
		s.writeCollectionFailure(w, "sveltos", errReadHandlesChanged)
		return
	}
	if buildErr != nil {
		if errors.Is(buildErr, sveltos.ErrInvalidCursor) {
			s.writeErrorCode(w, http.StatusBadRequest, sveltosInvalidRequestCode, "invalid pagination cursor")
			return
		}
		if errors.Is(buildErr, sveltos.ErrDetailTooLarge) {
			s.writeReadFailure(w, "sveltos", readFailuref(readreason.ListTooLarge, "Sveltos join-inventory page exceeds response size budget"), nil)
			return
		}
		log.Printf("[sveltos] Failed to build join-inventory: %v", buildErr)
		s.writeError(w, http.StatusInternalServerError, "Failed to build Sveltos join-inventory")
		return
	}
	s.writeJSON(w, inv)
}

type sveltosProfileView string

const (
	sveltosProfilePage       sveltosProfileView = "page"
	sveltosProfilePlan       sveltosProfileView = "plan"
	sveltosProfileTargeting  sveltosProfileView = "targeting"
	sveltosProfileCandidates sveltosProfileView = "candidates"
)

// GET /api/sveltos/profiles/{kind}/{namespace}/{name} returns single-profile
// delivery detail, profile-wide pause and write-guard facts, relationships,
// paginated targets (with optional ?target= selection), independent cleanup
// and removal previews, and secondary read coverage.
//
// Primary GET authorization requires an exact `get` decision on the requested
// kind (profiles in namespace, clusterprofiles cluster-wide): 403
// user_forbidden, 503 user_permission_check_failed, 404 object_not_found /
// namespace_not_found, 409 outside_namespace_pin. Secondary ClusterSummary
// reads degrade denials/failures into coverage gaps.
func (s *Server) handleSveltosProfile(view sveltosProfileView) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		s.serveSveltosProfile(w, r, view)
	}
}

func (s *Server) serveSveltosProfile(w http.ResponseWriter, r *http.Request, view sveltosProfileView) {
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
	includeEvidence := q.Get("include") == "evidence" && view == sveltosProfilePage
	if q.Get("include") != "" && !includeEvidence {
		s.writeErrorCode(w, http.StatusBadRequest, sveltosInvalidRequestCode, "unknown include value")
		return
	}
	requestedNS, err := parseSveltosNamespaces(q)
	if err != nil {
		s.writeErrorCode(w, http.StatusBadRequest, sveltosInvalidRequestCode, err.Error())
		return
	}
	var selectedTarget *sveltos.TargetKey
	var explainTarget *sveltos.TargetKey
	if q.Has("target") || includeEvidence || view == sveltosProfileTargeting {
		if len(q["target"]) != 1 || (view != sveltosProfilePage && view != sveltosProfileTargeting) {
			s.writeErrorCode(w, http.StatusBadRequest, sveltosInvalidRequestCode, "exactly one target is required")
			return
		}
		tk, err := sveltos.ParseTargetKey(q.Get("target"))
		if err != nil {
			s.writeErrorCode(w, http.StatusBadRequest, sveltosInvalidRequestCode, fmt.Sprintf("invalid target: %v", err))
			return
		}
		if view == sveltosProfileTargeting {
			explainTarget = &tk
		} else {
			selectedTarget = &tk
		}
	}
	cursor := strings.TrimSpace(q.Get("cursor"))
	refresh := strings.TrimSpace(q.Get("refresh"))
	limit := sveltos.DefaultTargetsLimit
	if rawLimit := strings.TrimSpace(q.Get("limit")); view == sveltosProfilePage && rawLimit != "" {
		v, err := strconv.Atoi(rawLimit)
		if err != nil || v < 1 || v > sveltos.MaxTargetsLimit {
			s.writeErrorCode(w, http.StatusBadRequest, sveltosInvalidRequestCode, fmt.Sprintf("limit must be between 1 and %d", sveltos.MaxTargetsLimit))
			return
		}
		limit = v
	}
	var stateFilter sveltos.TargetState
	if rawState := strings.TrimSpace(q.Get("state")); view == sveltosProfilePage && rawState != "" {
		st := sveltos.TargetState(rawState)
		if order := sveltos.StateOrder(); !slices.Contains(order, st) {
			s.writeErrorCode(w, http.StatusBadRequest, sveltosInvalidRequestCode, fmt.Sprintf("unknown target state %q; accepted states are %v", rawState, order))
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

	if pinFail := outsideNamespacePin(conn, namespace); pinFail != nil {
		s.writeReadFailure(w, kindPlural, pinFail, nil)
		return
	}
	if kindPlural == "clusterprofiles" {
		if pinFail := checkExplicitOutsidePin(conn, requestedNS, false); pinFail != nil {
			s.writeReadFailure(w, kindPlural, pinFail, nil)
			return
		}
	}

	// Enforce an exact per-kind `get` decision on the requested profile kind so
	// namespace visibility (e.g. list pods) never bypasses profile identity RBAC.
	budget := readscope.NewAccessBudget(readscope.MaxAccessChecks)
	r = withRequestAccessBudget(r, budget)
	readAuth := s.callerReadAuth(r)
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
		if code := sveltosMissingKindReason(conn, startedDynamic, sveltos.ConfigGroup); code != "" {
			s.writeReadFailure(w, kindPlural, readFailuref(code, "discovery for %s is incomplete", kindPlural), nil)
			return
		}
		s.writeReadFailure(w, kindPlural, readFailuref(readreason.KindUnknown, "cannot resolve %q in group %q", kindPlural, sveltos.ConfigGroup), nil)
		return
	}

	var obj *unstructured.Unstructured
	if view == sveltosProfilePage && (refresh == "1" || strings.EqualFold(refresh, "true")) {
		client := s.getDynamicClientForRequest(r)
		if client == nil {
			s.writeReadFailure(w, kindPlural, readFailuref(readreason.ClusterConnecting, "cluster client not available"), nil)
			return
		}
		var res dynamic.ResourceInterface = client.Resource(gvr)
		if namespace != "" {
			res = client.Resource(gvr).Namespace(namespace)
		}
		obj, err = res.Get(r.Context(), name, metav1.GetOptions{})
	} else {
		obj, err = readDynamicResourceGet(r.Context(), started, kindPlural, sveltos.ConfigGroup, namespace, name)
	}
	if !sveltosCacheUnchanged(conn, started, startedDynamic) {
		s.writeCollectionFailure(w, kindPlural, errReadHandlesChanged)
		return
	}
	if err != nil {
		if errors.Is(err, k8s.ErrUnknownDynamicKind) {
			s.writeErrorCode(w, http.StatusBadRequest, string(readreason.KindUnknown), err.Error())
			return
		}
		if apierrors.IsForbidden(err) {
			s.writeReadFailure(w, kindPlural, permissionFailure(true, err.Error()), nil)
			return
		}
		if apierrors.IsUnauthorized(err) {
			s.writeReadFailure(w, kindPlural, permissionFailure(false, err.Error()), nil)
			return
		}
		if apierrors.IsNotFound(err) || errors.Is(err, k8score.ErrResourceNotFound) {
			s.writeErrorCode(w, http.StatusNotFound, string(readreason.ObjectNotFound), err.Error())
			return
		}
		s.writeCollectionFailure(w, kindPlural, err)
		return
	}

	obj = k8s.WithTypeMeta(obj)
	var nsHash string
	if len(requestedNS) > 0 {
		nsCopy := slices.Clone(requestedNS)
		slices.Sort(nsCopy)
		nsHash = strings.Join(nsCopy, ",")
	}

	if view == sveltosProfileCandidates {
		limit = 50
	} else if view != sveltosProfilePage {
		limit = 1
	}
	opts := SveltosProfileDetailOptions{
		RequestedNamespaces: requestedNS,
		IncludeEvidence:     includeEvidence,
		IncludePlanOverview: view == sveltosProfilePlan,
		PlanOnly:            view == sveltosProfilePlan,
		TargetingOnly:       view == sveltosProfileTargeting,
		ExplainTarget:       explainTarget,
		Cursor:              cursor,
		FilterHash:          nsHash,
		Query:               q.Get("q"),
		StateFilter:         stateFilter,
	}
	if view != sveltosProfilePage {
		opts.Cursor = ""
	}
	var rels *topology.Relationships
	if view == sveltosProfilePage {
		rels = s.relationshipsFor(r, obj)
	}

	var detail sveltos.ProfileDetailResult
	var candidates *sveltos.ProfileCandidates
	var changed bool
	if view == sveltosProfileCandidates {
		candidates, changed, err = readSveltosProfileCandidates(r.Context(), readAuth, conn, started, startedDynamic, obj, requestedNS, opts.Query, limit, resourceapi.RESTSetLimit)
	} else {
		detail, changed, err = ReadSveltosProfileDetailWithOptions(
			r.Context(),
			readAuth,
			conn,
			started,
			startedDynamic,
			obj,
			rels,
			selectedTarget,
			limit,
			resourceapi.RESTSetLimit,
			opts,
		)
	}
	if changed || !sveltosCacheUnchanged(conn, started, startedDynamic) {
		s.writeCollectionFailure(w, kindPlural, errReadHandlesChanged)
		return
	}
	if err != nil {
		if errors.Is(err, sveltos.ErrInvalidCursor) {
			s.writeErrorCode(w, http.StatusBadRequest, sveltosInvalidRequestCode, "invalid pagination cursor")
			return
		}
		if errors.Is(err, sveltos.ErrDetailTooLarge) {
			message := "Sveltos profile detail exceeds the response size budget; reduce limit or narrow filters"
			switch view {
			case sveltosProfilePlan:
				message = "Sveltos profile plan exceeds the response size budget; narrow namespaces"
			case sveltosProfileTargeting:
				message = "Sveltos targeting explanation exceeds the response size budget"
			case sveltosProfileCandidates:
				message = "Sveltos targeting candidates exceed the response size budget; narrow filters"
			}
			s.writeReadFailure(w, kindPlural, readFailuref(readreason.ListTooLarge, "%s", message), nil)
			return
		}
		log.Printf("[sveltos] Failed to build profile detail %s/%s/%s: %v", kindPlural, namespace, name, err)
		s.writeError(w, http.StatusInternalServerError, "Failed to build Sveltos profile detail")
		return
	}
	switch view {
	case sveltosProfilePlan:
		s.writeJSON(w, detail.PlanResponse())
	case sveltosProfileTargeting:
		response := detail.TargetingResponse()
		if response == nil {
			s.writeErrorCode(w, http.StatusNotFound, string(readreason.ObjectNotFound), "target is not visible")
			return
		}
		s.writeJSON(w, response)
	case sveltosProfileCandidates:
		s.writeJSON(w, candidates)
	default:
		s.writeJSON(w, detail.ProfileDetail)
	}
}

// GET /api/sveltos/clusters/{type}/{namespace}/{name} returns single-cluster
// registration connection status, worst-first targeting profiles evaluated via
// the shared Sveltos delivery reader, and per-kind secondary read coverage.
// include=applied adds applied objects.
//
// Authorization: applies the same target-namespace visibility and pin rule as
// the board before reading anything — targets outside the pin or in a hidden
// namespace return the same 404 object_not_found as an unknown cluster, even
// when a readable ClusterProfile references them. Within a visible namespace,
// registration objects (SveltosCluster or CAPI Cluster) follow namespace
// visibility like generic resource reads; if the registration read fails, is
// unverified due to partial discovery, or is absent while readable profiles
// target the cluster, the route returns 200 with registrationState set to
// "unreadable", "unknown", or "not_registered".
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
	includeApplied, err := parseSveltosClusterInclude(q.Get("include"))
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

	notFoundBody := fmt.Sprintf("%s %s/%s not found", target.Kind, target.Namespace, target.Name)

	if outsideNamespacePin(conn, target.Namespace) != nil {
		s.writeErrorCode(w, http.StatusNotFound, string(readreason.ObjectNotFound), notFoundBody)
		return
	}

	budget := readscope.NewAccessBudget(readscope.MaxAccessChecks)
	r = withRequestAccessBudget(r, budget)
	readAuth := s.callerReadAuth(r)
	selection, selCode := readAuth.selectNamespaces(r.Context(), conn, started, []string{target.Namespace})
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
		SveltosClusterDetailOptions{
			IncludeApplied: includeApplied,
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

	if regRead.Object == nil && detail.Profiles.Total == 0 {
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
	target sveltos.Ref,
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
		return missingRegistrationKind(conn, startedDynamic, target, resourceName)
	}

	obj, getErr := readDynamicResourceGet(r.Context(), started, resourceName, target.Group, target.Namespace, target.Name)
	if !sveltosCacheUnchanged(conn, started, startedDynamic) {
		return SveltosClusterRegistrationRead{}, nil, true
	}
	if getErr != nil {
		if errors.Is(getErr, k8s.ErrUnknownDynamicKind) {
			return missingRegistrationKind(conn, startedDynamic, target, resourceName)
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
	obj = k8s.WithTypeMeta(obj)
	return SveltosClusterRegistrationRead{Object: obj}, nil, false
}

func missingRegistrationKind(
	conn *k8s.Connection,
	startedDynamic *k8s.DynamicResourceCache,
	target sveltos.Ref,
	resourceName string,
) (SveltosClusterRegistrationRead, *resourceReadFailure, bool) {
	code := sveltosMissingKindReason(conn, startedDynamic, target.Group)
	if code == "" {
		return SveltosClusterRegistrationRead{State: sveltos.RegistrationNotRegistered}, nil, false
	}
	failure := readFailuref(code, "discovery for group %q is incomplete; cannot verify %s %s/%s", target.Group, target.Kind, target.Namespace, target.Name)
	return SveltosClusterRegistrationRead{
		State:       sveltos.RegistrationUnknown,
		CoverageKey: resourceName,
		Coverage:    singleNamespaceGapCoverage(target.Namespace, failure.code),
	}, failure, false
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

	q := r.URL.Query()
	in, targetNS, err := parseSveltosManagersQuery(q)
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

	budget := readscope.NewAccessBudget(readscope.MaxAccessChecks)
	r = withRequestAccessBudget(r, budget)

	pinFail := checkExplicitOutsidePin(conn, targetNS, true)
	if !sveltosCacheUnchanged(conn, started, startedDynamic) {
		s.writeCollectionFailure(w, "sveltos", errReadHandlesChanged)
		return
	}
	if pinFail != nil {
		s.writeReadFailure(w, "sveltos", pinFail, nil)
		return
	}

	var scTargetNS, capiTargetNS []string
	for _, tk := range in.Targets {
		if tk.Namespace == "" {
			continue
		}
		if tk.Kind == "Cluster" || tk.Group == sveltos.CAPIGroup {
			capiTargetNS = append(capiTargetNS, tk.Namespace)
		} else {
			scTargetNS = append(scTargetNS, tk.Namespace)
		}
	}
	slices.Sort(scTargetNS)
	scTargetNS = slices.Compact(scTargetNS)
	slices.Sort(capiTargetNS)
	capiTargetNS = slices.Compact(capiTargetNS)

	readAuth := s.callerReadAuth(r)
	var sumRead, cpRead, pRead, scRead, capiRead sveltosKindRead
	var wg errgroup.Group
	wg.Go(func() error {
		sumRead = readSveltosKindWithAuth(r.Context(), readAuth, conn, started, startedDynamic, sveltosKindClusterSummaries, targetNS)
		return nil
	})
	if needCP {
		wg.Go(func() error {
			cpRead = readSveltosKindWithAuth(r.Context(), readAuth, conn, started, startedDynamic, sveltosKindClusterProfiles, nil)
			return nil
		})
	}
	if needP {
		wg.Go(func() error {
			pRead = readSveltosKindWithAuth(r.Context(), readAuth, conn, started, startedDynamic, sveltosKindProfiles, targetNS)
			return nil
		})
	}
	if len(scTargetNS) > 0 {
		wg.Go(func() error {
			scRead = readSveltosKindWithAuth(r.Context(), readAuth, conn, started, startedDynamic, sveltosKindSveltosClusterRegistrations, scTargetNS)
			return nil
		})
	}
	if len(capiTargetNS) > 0 {
		wg.Go(func() error {
			capiRead = readSveltosKindWithAuth(r.Context(), readAuth, conn, started, startedDynamic, sveltosKindCAPIClusters, capiTargetNS)
			return nil
		})
	}
	_ = wg.Wait()

	if sumRead.Changed || cpRead.Changed || pRead.Changed || scRead.Changed || capiRead.Changed || !sveltosCacheUnchanged(conn, started, startedDynamic) {
		s.writeCollectionFailure(w, "sveltos", errReadHandlesChanged)
		return
	}

	in.Summaries = sumRead.Items
	in.ClusterProfiles = cpRead.Items
	in.Profiles = pRead.Items
	in.SveltosClusters = scRead.Items
	in.CAPIClusters = capiRead.Items
	in.SveltosClustersRead = scRead.ScopeRead
	in.CAPIClustersRead = capiRead.ScopeRead
	in.Redact = aicontext.RedactSecrets
	managers, partial := sveltos.EvaluateManagers(in)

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
	if len(scTargetNS) > 0 && scRead.Coverage != nil {
		coverage[sveltosKindSveltosClusterRegistrations.Key] = scRead.Coverage
	}
	if len(capiTargetNS) > 0 && capiRead.Coverage != nil {
		coverage[sveltosKindCAPIClusters.Key] = capiRead.Coverage
	}
	for _, cov := range coverage {
		if cov != nil && (cov.Status != resourceapi.CoverageComplete || len(cov.Gaps) > 0 || len(cov.NarrowedBy) > 0) {
			partial = true
			break
		}
	}

	if !sveltosCacheUnchanged(conn, started, startedDynamic) {
		s.writeCollectionFailure(w, "sveltos", errReadHandlesChanged)
		return
	}
	s.writeJSON(w, sveltos.ManagersResponse{
		Context:  conn.ContextName(),
		Managers: managers,
		Coverage: coverage,
		Partial:  partial,
	})
}

func checkExplicitOutsidePin(conn *k8s.Connection, requested []string, requireAll bool) *resourceReadFailure {
	var firstFail *resourceReadFailure
	for _, ns := range requested {
		fail := outsideNamespacePin(conn, ns)
		if fail == nil {
			if requireAll {
				return nil
			}
		} else if !requireAll {
			return fail
		} else if firstFail == nil {
			firstFail = fail
		}
	}
	return firstFail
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

func parseSveltosClusterInclude(raw string) (bool, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return false, nil
	}
	for _, part := range strings.Split(trimmed, ",") {
		if tok := strings.TrimSpace(part); tok != "applied" {
			return false, fmt.Errorf("unknown include token %q", tok)
		}
	}
	return true, nil
}

func parseSveltosProfilePath(rawKind, rawNS, rawName string) (kindPlural, namespace, name string, err error) {
	name = strings.TrimSpace(rawName)
	if name == "" {
		return "", "", "", errors.New("profile name is required")
	}
	switch rawKind {
	case "clusterprofiles":
		if rawNS != "_" {
			return "", "", "", errors.New("clusterprofiles requires '_' as namespace")
		}
		return "clusterprofiles", "", name, nil
	case "profiles":
		if rawNS == "" || rawNS == "_" || len(validation.IsDNS1123Label(rawNS)) > 0 {
			return "", "", "", fmt.Errorf("profiles requires a valid namespace, got %q", rawNS)
		}
		return "profiles", rawNS, name, nil
	default:
		return "", "", "", fmt.Errorf("unsupported Sveltos profile kind %q", rawKind)
	}
}

func parseSveltosClusterPath(rawType, rawNS, rawName string) (clusterType string, target sveltos.Ref, resourceName string, err error) {
	if rawType != "sveltos" && rawType != "capi" {
		return "", sveltos.Ref{}, "", fmt.Errorf("unsupported Sveltos cluster type %q", rawType)
	}
	key, err := sveltos.ParseTargetKey(rawType + "/" + rawNS + "/" + strings.TrimSpace(rawName))
	if err != nil {
		return "", sveltos.Ref{}, "", err
	}
	resourceName = "sveltosclusters"
	if rawType == "capi" {
		resourceName = "clusters"
	}
	return rawType, sveltos.Ref{Group: key.Group, Kind: key.Kind, Namespace: key.Namespace, Name: key.Name}, resourceName, nil
}

func parseSveltosManagersQuery(q url.Values) (sveltos.ManagersInput, []string, error) {
	kind := strings.TrimSpace(q.Get("kind"))
	group := strings.TrimSpace(q.Get("group"))
	namespace := strings.TrimSpace(q.Get("namespace"))
	name := strings.TrimSpace(q.Get("name"))
	ownerKind := strings.TrimSpace(q.Get("ownerKind"))
	ownerName := strings.TrimSpace(q.Get("ownerName"))

	if kind == "" {
		return sveltos.ManagersInput{}, nil, errors.New("kind is required")
	}
	if namespace != "" && len(validation.IsDNS1123Label(namespace)) > 0 {
		return sveltos.ManagersInput{}, nil, fmt.Errorf("invalid namespace %q", namespace)
	}

	rawTargets := q["target"]
	if len(rawTargets) == 0 {
		return sveltos.ManagersInput{}, nil, errors.New("at least one target is required")
	}
	if len(rawTargets) > maxManagersTargetsParam {
		return sveltos.ManagersInput{}, nil, fmt.Errorf("target exceeds maximum of %d entries", maxManagersTargetsParam)
	}
	targets := make([]sveltos.TargetKey, 0, len(rawTargets))
	for _, raw := range rawTargets {
		tk, err := sveltos.ParseTargetKey(raw)
		if err != nil {
			return sveltos.ManagersInput{}, nil, fmt.Errorf("invalid target %q: %v", raw, err)
		}
		targets = append(targets, tk)
	}

	isHelm := kind == "HelmRelease" && group == "helm.sh"
	if isHelm {
		if name == "" {
			return sveltos.ManagersInput{}, nil, errors.New("name is required for HelmRelease")
		}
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
		if len(targets) != 1 {
			return sveltos.ManagersInput{}, nil, errors.New("exactly one target is required for annotated objects")
		}
	}

	nsSet := make([]string, 0, len(targets))
	for _, t := range targets {
		nsSet = append(nsSet, t.Namespace)
	}
	slices.Sort(nsSet)
	nsSet = slices.Compact(nsSet)

	return sveltos.ManagersInput{
		Kind:      kind,
		Group:     group,
		Namespace: namespace,
		Name:      name,
		Helm:      isHelm,
		Targets:   targets,
		OwnerKind: ownerKind,
		OwnerName: ownerName,
	}, nsSet, nil
}
