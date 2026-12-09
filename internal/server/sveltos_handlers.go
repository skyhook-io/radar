package server

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/go-chi/chi/v5"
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
	maxManagersTargetsParam         = 32
	maxExplainTargetsParam          = sveltos.MaxExplainTargets
	sveltosInvalidRequestCode       = "invalid_request"
	sveltosTargetsLimitExceededCode = "targets_limit_exceeded"
)

func sveltosShortDigest(parts ...string) string {
	h := sha256.New()
	for _, p := range parts {
		_, _ = fmt.Fprintf(h, "%d:%s\x00", len(p), p)
	}
	sum := h.Sum(nil)
	return hex.EncodeToString(sum[:8])
}

func (s *Server) writeSveltosTargetsLimitExceeded(w http.ResponseWriter, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusRequestEntityTooLarge)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"error":      msg,
		"error_code": sveltosTargetsLimitExceededCode,
		"maxTargets": sveltos.MaxPostTargets,
		"maxBytes":   sveltos.MaxPostBodyBytes,
	})
}

func (s *Server) decodeSveltosPostBody(w http.ResponseWriter, r *http.Request, maxBytes int64, dst any) bool {
	if r.Body == nil {
		return true
	}
	err := decodeBoundedJSONBody(w, r, maxBytes, dst)
	if err == nil || errors.Is(err, io.EOF) {
		return true
	}
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		s.writeSveltosTargetsLimitExceeded(w, fmt.Sprintf("request body exceeds maximum of %d bytes", maxBytes))
		return false
	}
	s.writeErrorCode(w, http.StatusBadRequest, sveltosInvalidRequestCode, fmt.Sprintf("invalid JSON body: %v", err))
	return false
}

func parseSveltosPostNamespaces(raw []string) ([]string, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	requested := make([]string, 0, len(raw))
	for _, ns := range raw {
		ns = strings.TrimSpace(ns)
		if errs := validation.IsDNS1123Label(ns); len(errs) > 0 {
			return nil, fmt.Errorf("invalid namespace %q", ns)
		}
		requested = append(requested, ns)
	}
	return requested, nil
}

func parseSveltosPostTargets(raw []string) (map[sveltos.TargetKey]bool, bool, error) {
	if raw == nil {
		return nil, false, nil
	}
	if len(raw) == 0 {
		return nil, false, errors.New("targets must not be empty")
	}
	if len(raw) > sveltos.MaxPostTargets {
		return nil, true, fmt.Errorf("targets exceeds maximum of %d entries", sveltos.MaxPostTargets)
	}
	filterTargets := make(map[sveltos.TargetKey]bool, len(raw))
	for _, rawTarget := range raw {
		tk, err := sveltos.ParseTargetKey(rawTarget)
		if err != nil {
			return nil, false, fmt.Errorf("invalid targets entry %q: %v", rawTarget, err)
		}
		filterTargets[tk] = true
	}
	return filterTargets, false, nil
}

type sveltosOverviewPageParams struct {
	Limit  int    `json:"limit,omitempty"`
	Cursor string `json:"cursor,omitempty"`
}

type sveltosOverviewPostRequest struct {
	Namespaces        []string                   `json:"namespaces,omitempty"`
	Include           []string                   `json:"include,omitempty"`
	Targets           []string                   `json:"targets"`
	ProfilesPage      *sveltosOverviewPageParams `json:"profilesPage,omitempty"`
	RegistrationsPage *sveltosOverviewPageParams `json:"registrationsPage,omitempty"`
}

type sveltosOverviewRequestParams struct {
	Requested               []string
	IncludeProfiles         bool
	IncludeRegistrations    bool
	IncludeDestinations     bool
	FilterTargets           map[sveltos.TargetKey]bool
	ProfilesFilterHash      string
	RegistrationsFilterHash string
	ProfilesLimit           int
	ProfilesCursor          string
	RegistrationsLimit      int
	RegistrationsCursor     string
}

// GET /api/sveltos/overview returns unscoped display-only Sveltos profile
// delivery rows (include=profiles, default), registered cluster rows with
// per-cluster delivery rollups (include=registrations), and/or lightweight
// registered cluster identities with optional kubeconfig Secret destination
// resolution (include=destinations). Scoped target filtering uses POST
// /api/sveltos/overview.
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
	var profLimit, regLimit int
	if rawLimit := strings.TrimSpace(q.Get("limit")); rawLimit != "" {
		v, err := strconv.Atoi(rawLimit)
		if err != nil || v < 1 || v > sveltos.MaxOverviewPageLimit {
			s.writeErrorCode(w, http.StatusBadRequest, sveltosInvalidRequestCode, fmt.Sprintf("limit must be between 1 and %d", sveltos.MaxOverviewPageLimit))
			return
		}
		profLimit = v
	}
	if rawRegLimit := strings.TrimSpace(q.Get("registrationsLimit")); rawRegLimit != "" {
		v, err := strconv.Atoi(rawRegLimit)
		if err != nil || v < 1 || v > sveltos.MaxOverviewPageLimit {
			s.writeErrorCode(w, http.StatusBadRequest, sveltosInvalidRequestCode, fmt.Sprintf("registrationsLimit must be between 1 and %d", sveltos.MaxOverviewPageLimit))
			return
		}
		regLimit = v
	}
	profCursor := strings.TrimSpace(q.Get("cursor"))
	regCursor := strings.TrimSpace(q.Get("registrationsCursor"))

	s.serveSveltosOverview(w, r, sveltosOverviewRequestParams{
		Requested:               requested,
		IncludeProfiles:         includeProfiles,
		IncludeRegistrations:    includeRegistrations,
		IncludeDestinations:     includeDestinations,
		ProfilesFilterHash:      overviewFilterHash(requested, false, nil),
		RegistrationsFilterHash: overviewFilterHash(requested, includeDestinations, nil),
		ProfilesLimit:           profLimit,
		ProfilesCursor:          profCursor,
		RegistrationsLimit:      regLimit,
		RegistrationsCursor:     regCursor,
	})
}

// POST /api/sveltos/overview serves display-only profile and registration rows
// with optional target scoping (up to 2,048 target keys, 512 KiB request cap)
// and revision-bound display paging.
func (s *Server) handleSveltosOverviewPost(w http.ResponseWriter, r *http.Request) {
	if !s.requireConnectedOrSyncing(w, r) {
		return
	}

	var req sveltosOverviewPostRequest
	if !s.decodeSveltosPostBody(w, r, sveltos.MaxPostBodyBytes, &req) {
		return
	}

	requested, err := parseSveltosPostNamespaces(req.Namespaces)
	if err != nil {
		s.writeErrorCode(w, http.StatusBadRequest, sveltosInvalidRequestCode, err.Error())
		return
	}

	includeProfiles, includeRegistrations, includeDestinations, err := parseSveltosOverviewIncludeSlice(req.Include)
	if err != nil {
		s.writeErrorCode(w, http.StatusBadRequest, sveltosInvalidRequestCode, err.Error())
		return
	}

	filterTargets, targetsLimitExceeded, err := parseSveltosPostTargets(req.Targets)
	if err != nil {
		if targetsLimitExceeded {
			s.writeSveltosTargetsLimitExceeded(w, err.Error())
			return
		}
		s.writeErrorCode(w, http.StatusBadRequest, sveltosInvalidRequestCode, err.Error())
		return
	}

	var profLimit, regLimit int
	var profCursor, regCursor string
	if req.ProfilesPage != nil {
		if req.ProfilesPage.Limit < 0 || req.ProfilesPage.Limit > sveltos.MaxOverviewPageLimit {
			s.writeErrorCode(w, http.StatusBadRequest, sveltosInvalidRequestCode, fmt.Sprintf("profilesPage.limit must be between 1 and %d", sveltos.MaxOverviewPageLimit))
			return
		}
		profLimit = req.ProfilesPage.Limit
		profCursor = strings.TrimSpace(req.ProfilesPage.Cursor)
	}
	if req.RegistrationsPage != nil {
		if req.RegistrationsPage.Limit < 0 || req.RegistrationsPage.Limit > sveltos.MaxOverviewPageLimit {
			s.writeErrorCode(w, http.StatusBadRequest, sveltosInvalidRequestCode, fmt.Sprintf("registrationsPage.limit must be between 1 and %d", sveltos.MaxOverviewPageLimit))
			return
		}
		regLimit = req.RegistrationsPage.Limit
		regCursor = strings.TrimSpace(req.RegistrationsPage.Cursor)
	}

	s.serveSveltosOverview(w, r, sveltosOverviewRequestParams{
		Requested:               requested,
		IncludeProfiles:         includeProfiles,
		IncludeRegistrations:    includeRegistrations,
		IncludeDestinations:     includeDestinations,
		FilterTargets:           filterTargets,
		ProfilesFilterHash:      overviewFilterHash(requested, false, filterTargets),
		RegistrationsFilterHash: overviewFilterHash(requested, includeDestinations, filterTargets),
		ProfilesLimit:           profLimit,
		ProfilesCursor:          profCursor,
		RegistrationsLimit:      regLimit,
		RegistrationsCursor:     regCursor,
	})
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
	return sveltosShortDigest(parts...)
}

func (s *Server) serveSveltosOverview(w http.ResponseWriter, r *http.Request, params sveltosOverviewRequestParams) {
	requested := params.Requested
	includeProfiles := params.IncludeProfiles
	includeRegistrations := params.IncludeRegistrations
	includeDestinations := params.IncludeDestinations
	filterTargets := params.FilterTargets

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

	// Base overview reads (including pin preflight) share one 48-check allowance
	// whether or not include=destinations is requested; destinations spend a
	// separate bounded 16-check share so total fresh SARs never exceed MaxAccessChecks (64).
	const (
		sveltosOverviewBaseBudget = 48
		sveltosDestinationsBudget = readscope.MaxAccessChecks - sveltosOverviewBaseBudget
	)
	baseBudget := readscope.NewAccessBudget(sveltosOverviewBaseBudget)
	r = withRequestAccessBudget(r, baseBudget)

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

	if cpRead.Changed || pRead.Changed || scRead.Changed || !sveltosCacheUnchanged(conn, started, startedDynamic) {
		s.writeCollectionFailure(w, "sveltos", errReadHandlesChanged)
		return
	}

	baseVis := SveltosTargetNamespaceVisibility(r.Context(), readAuth, conn, nil)
	if !sveltosCacheUnchanged(conn, started, startedDynamic) {
		s.writeCollectionFailure(w, "sveltos", errReadHandlesChanged)
		return
	}
	targetAllowed := baseVis.Allowed
	if requested != nil {
		reqSet := make(map[string]bool, len(requested))
		for _, ns := range requested {
			reqSet[ns] = true
		}
		baseAllowed := baseVis.Allowed
		targetAllowed = func(ns string) bool {
			return reqSet[ns] && (baseAllowed == nil || baseAllowed(ns))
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
	var rolloutSCScope sveltos.ScopeRead
	var rolloutSCCov *resourceapi.Coverage
	sveltosClusters := scRead.Items
	var rolloutRegs []*unstructured.Unstructured
	var hasRolloutRegs bool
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
		if sumRead.Coverage != nil {
			coverage[sveltosKindClusterSummaries.Key] = sumRead.Coverage
		}
		if ev.ReadSveltos && ev.SveltosClusters.Coverage != nil && ev.SveltosClusters.Coverage.Status != resourceapi.CoverageComplete {
			rolloutSCCov = ev.SveltosClusters.Coverage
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
	var destinations map[sveltos.TargetKey]sveltos.DestinationIdentity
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
		destinations = resolveSveltosDestinations(r.Context(), conn, started, destRead.Items, cpRead.Items, pRead.Items, destAllowNS)
		if !sveltosCacheUnchanged(conn, started, startedDynamic) {
			s.writeCollectionFailure(w, "sveltos", errReadHandlesChanged)
			return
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
		profilesCoverage[sveltosKindSveltosClusters.Key] = rolloutSCCov
	}

	var displayAllowed func(string) bool
	regAllowed := baseVis.CallerAllowed()
	if requested != nil {
		displayAllowed = targetAllowed
		regAllowed = targetAllowed
	}
	overview, buildErr := sveltos.BuildOverview(sveltos.OverviewInput{
		Context:                      conn.ContextName(),
		ProfilesFilterHash:           params.ProfilesFilterHash,
		RegistrationsFilterHash:      params.RegistrationsFilterHash,
		ProfilesCoverage:             profilesCoverage,
		RegistrationsCoverage:        coverage,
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
		RolloutSveltosClustersRead:   rolloutSCScope,
		RolloutCAPIClustersRead:      capiRead.ScopeRead,
		IncludeProfiles:              includeProfiles,
		IncludeRegistrations:         includeRegistrations,
		IncludeDestinations:          includeDestinations,
		DestinationsDisabled:         s.noSveltosDestinations,
		Destinations:                 destinations,
		FilterTargets:                filterTargets,
		ProfilesLimit:                params.ProfilesLimit,
		ProfilesCursor:               params.ProfilesCursor,
		RegistrationsLimit:           params.RegistrationsLimit,
		RegistrationsCursor:          params.RegistrationsCursor,
		TargetNamespaceAllowed:       baseVis.CallerAllowed(),
		DisplayNamespaceAllowed:      displayAllowed,
		RegistrationNamespaceAllowed: regAllowed,
		Coverage:                     coverage,
		ByteBudget:                   sveltosOverviewByteBudget,
		Redact:                       aicontext.RedactSecrets,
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

type sveltosJoinInventoryPostRequest struct {
	Namespaces      []string `json:"namespaces,omitempty"`
	Targets         []string `json:"targets"`
	MembershipKinds []string `json:"membershipKinds,omitempty"`
	Limit           int      `json:"limit,omitempty"`
	Cursor          string   `json:"cursor,omitempty"`
}

// POST /api/sveltos/join-inventory returns the deterministic, cursor-bound
// profile↔target membership relation independent of applied-evidence grants.
func (s *Server) handleSveltosJoinInventory(w http.ResponseWriter, r *http.Request) {
	if !s.requireConnectedOrSyncing(w, r) {
		return
	}

	var req sveltosJoinInventoryPostRequest
	if !s.decodeSveltosPostBody(w, r, sveltos.MaxPostBodyBytes, &req) {
		return
	}

	requested, err := parseSveltosPostNamespaces(req.Namespaces)
	if err != nil {
		s.writeErrorCode(w, http.StatusBadRequest, sveltosInvalidRequestCode, err.Error())
		return
	}

	filterTargets, targetsLimitExceeded, err := parseSveltosPostTargets(req.Targets)
	if err != nil {
		if targetsLimitExceeded {
			s.writeSveltosTargetsLimitExceeded(w, err.Error())
			return
		}
		s.writeErrorCode(w, http.StatusBadRequest, sveltosInvalidRequestCode, err.Error())
		return
	}

	var membershipKinds []sveltos.JoinMembership
	if len(req.MembershipKinds) == 0 {
		membershipKinds = []sveltos.JoinMembership{sveltos.JoinMembershipActive}
	} else {
		for _, rawKind := range req.MembershipKinds {
			switch sveltos.JoinMembership(strings.TrimSpace(rawKind)) {
			case sveltos.JoinMembershipActive:
				membershipKinds = append(membershipKinds, sveltos.JoinMembershipActive)
			case sveltos.JoinMembershipCleanup:
				membershipKinds = append(membershipKinds, sveltos.JoinMembershipCleanup)
			case sveltos.JoinMembershipRemovalPreview:
				membershipKinds = append(membershipKinds, sveltos.JoinMembershipRemovalPreview)
			default:
				s.writeErrorCode(w, http.StatusBadRequest, sveltosInvalidRequestCode, fmt.Sprintf("unknown membershipKind %q", rawKind))
				return
			}
		}
	}

	if req.Limit < 0 || req.Limit > sveltos.MaxJoinInventoryLimit {
		s.writeErrorCode(w, http.StatusBadRequest, sveltosInvalidRequestCode, fmt.Sprintf("limit must be between 1 and %d", sveltos.MaxJoinInventoryLimit))
		return
	}

	conn := k8s.BoundOrCurrent(r.Context())
	started := readCache(conn)
	startedDynamic := conn.DynamicResourceCache()
	if started == nil {
		s.writeNotConnected(w)
		return
	}
	sessionGen := sveltosSessionGen(r.Context(), conn)

	budget := readscope.NewAccessBudget(readscope.MaxAccessChecks)
	r = withRequestAccessBudget(r, budget)

	pinSpecs := []sveltosKindSpec{sveltosKindProfiles, sveltosKindClusterSummaries, sveltosKindSveltosClusterRegistrations}
	pinFail := s.checkExplicitOutsidePin(r, conn, requested, pinSpecs, false)
	if !sveltosCacheUnchanged(conn, started, startedDynamic) || !sveltosAdmissionUnchanged(r.Context(), conn, sessionGen) {
		s.writeCollectionFailure(w, "sveltos", errReadHandlesChanged)
		return
	}
	if pinFail != nil {
		s.writeReadFailure(w, "sveltos", pinFail, nil)
		return
	}

	readAuth := s.sveltosReadAuth(r)

	var cpRead, pRead, sumRead, scRead, capiRead sveltosKindRead
	var wg sync.WaitGroup
	wg.Go(func() {
		cpRead = readSveltosKindWithAuth(r.Context(), readAuth, conn, started, startedDynamic, sveltosKindClusterProfiles, nil)
	})
	wg.Go(func() {
		pRead = readSveltosKindWithAuth(r.Context(), readAuth, conn, started, startedDynamic, sveltosKindProfiles, requested)
	})
	wg.Go(func() {
		sumRead = readSveltosKindWithAuth(r.Context(), readAuth, conn, started, startedDynamic, sveltosKindClusterSummaries, requested)
	})
	wg.Wait()
	if cpRead.Changed || pRead.Changed || sumRead.Changed || !sveltosCacheUnchanged(conn, started, startedDynamic) {
		s.writeCollectionFailure(w, "sveltos", errReadHandlesChanged)
		return
	}
	wg.Go(func() {
		scRead = readSveltosKindWithAuth(r.Context(), readAuth, conn, started, startedDynamic, sveltosKindSveltosClusterRegistrations, requested)
	})
	wg.Go(func() {
		capiRead = readSveltosKindWithAuth(r.Context(), readAuth, conn, started, startedDynamic, sveltosKindCAPIClusters, requested)
	})
	wg.Wait()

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
		coverage[sveltosKindSveltosClusters.Key] = scRead.Coverage
	}
	if capiRead.Coverage != nil && (capiRead.Coverage.Status != resourceapi.CoverageComplete || len(capiRead.Items) > 0) {
		coverage[sveltosKindCAPIClusters.Key] = capiRead.Coverage
	}

	// Build a deterministic inputDigest over requested namespaces, targets, and membershipKinds.
	var inputParts []string
	if len(requested) > 0 {
		ns := slices.Clone(requested)
		slices.Sort(ns)
		inputParts = append(inputParts, "ns="+strings.Join(ns, ","))
	}
	if len(filterTargets) > 0 {
		tks := make([]string, 0, len(filterTargets))
		for k := range filterTargets {
			tks = append(tks, sveltos.TargetKeyAPIString(k))
		}
		slices.Sort(tks)
		inputParts = append(inputParts, "targets="+strings.Join(tks, ","))
	}
	mkStrings := make([]string, len(membershipKinds))
	for i, k := range membershipKinds {
		mkStrings[i] = string(k)
	}
	slices.Sort(mkStrings)
	inputParts = append(inputParts, "kinds="+strings.Join(slices.Compact(mkStrings), ","))

	targetVis := SveltosTargetNamespaceVisibility(r.Context(), readAuth, conn, requested)
	if !sveltosCacheUnchanged(conn, started, startedDynamic) || !sveltosAdmissionUnchanged(r.Context(), conn, sessionGen) {
		s.writeCollectionFailure(w, "sveltos", errReadHandlesChanged)
		return
	}

	inv, buildErr := sveltos.BuildJoinInventory(sveltos.JoinInventoryInput{
		Context:                conn.ContextName(),
		SessionGen:             sessionGen,
		InputDigest:            sveltosShortDigest(inputParts...),
		Cursor:                 strings.TrimSpace(req.Cursor),
		Limit:                  req.Limit,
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
		MembershipKinds:        membershipKinds,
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
	var selectedTarget *sveltos.TargetKey
	if rawTarget := strings.TrimSpace(q.Get("target")); rawTarget != "" {
		tk, err := sveltos.ParseTargetKey(rawTarget)
		if err != nil {
			s.writeErrorCode(w, http.StatusBadRequest, sveltosInvalidRequestCode, fmt.Sprintf("invalid target: %v", err))
			return
		}
		selectedTarget = &tk
	}
	cursor := strings.TrimSpace(q.Get("cursor"))
	removalPreviewsCursor := strings.TrimSpace(q.Get("removalPreviewsCursor"))
	refresh := strings.TrimSpace(q.Get("refresh")) == "1" || strings.EqualFold(strings.TrimSpace(q.Get("refresh")), "true")
	limit := sveltos.DefaultTargetsLimit
	if rawLimit := strings.TrimSpace(q.Get("limit")); rawLimit != "" {
		v, err := strconv.Atoi(rawLimit)
		if err != nil || v < 1 || v > sveltos.MaxTargetsLimit {
			s.writeErrorCode(w, http.StatusBadRequest, sveltosInvalidRequestCode, fmt.Sprintf("limit must be between 1 and %d", sveltos.MaxTargetsLimit))
			return
		}
		limit = v
	}
	var removalPreviewsLimit int
	if rawLimit := strings.TrimSpace(q.Get("removalPreviewsLimit")); rawLimit != "" {
		v, err := strconv.Atoi(rawLimit)
		if err != nil || v < 1 || v > sveltos.MaxInlineCleanupRecords {
			s.writeErrorCode(w, http.StatusBadRequest, sveltosInvalidRequestCode, fmt.Sprintf("removalPreviewsLimit must be between 1 and %d", sveltos.MaxInlineCleanupRecords))
			return
		}
		removalPreviewsLimit = v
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
	budget := readscope.NewAccessBudget(readscope.MaxAccessChecks)
	r = withRequestAccessBudget(r, budget)
	readAuth := s.sveltosReadAuth(r)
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

	var obj *unstructured.Unstructured
	if refresh {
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

	setTypeMeta(obj)
	var rels *topology.Relationships
	if !(includeExplainCandidates && !includeEvidence && !includePlanOverview && len(explainTargets) == 0 && selectedTarget == nil && stateFilter == "" && cursor == "") {
		rels = s.relationshipsFor(r, obj)
	}

	var nsHash string
	if len(requestedNS) > 0 {
		nsCopy := slices.Clone(requestedNS)
		slices.Sort(nsCopy)
		nsHash = strings.Join(nsCopy, ",")
	}

	detail, changed, err := ReadSveltosProfileDetailWithOptions(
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
		aicontext.RedactSecrets,
		SveltosProfileDetailOptions{
			RequestedNamespaces:      requestedNS,
			IncludeEvidence:          includeEvidence,
			IncludePlanOverview:      includePlanOverview,
			IncludeExplainCandidates: includeExplainCandidates,
			ExplainTargets:           explainTargets,
			Cursor:                   cursor,
			RemovalPreviewsCursor:    removalPreviewsCursor,
			RemovalPreviewsLimit:     removalPreviewsLimit,
			FilterHash:               nsHash,
			Query:                    q.Get("q"),
			StateFilter:              stateFilter,
		},
	)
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
	budget := readscope.NewAccessBudget(readscope.MaxAccessChecks)
	r = withRequestAccessBudget(r, budget)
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
		aicontext.RedactSecrets,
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

	budget := readscope.NewAccessBudget(readscope.MaxAccessChecks)
	r = withRequestAccessBudget(r, budget)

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

	var sumRead, cpRead, pRead, scRead, capiRead sveltosKindRead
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
	if len(scTargetNS) > 0 {
		wg.Go(func() {
			scRead = s.readSveltosKind(r, conn, started, startedDynamic, sveltosKindSveltosClusters, scTargetNS)
		})
	}
	if len(capiTargetNS) > 0 {
		wg.Go(func() {
			capiRead = s.readSveltosKind(r, conn, started, startedDynamic, sveltosKindCAPIClusters, capiTargetNS)
		})
	}
	wg.Wait()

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
		coverage[sveltosKindSveltosClusters.Key] = scRead.Coverage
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

func (s *Server) checkExplicitOutsidePin(r *http.Request, conn *k8s.Connection, requested []string, specs []sveltosKindSpec, requireAll bool) *resourceReadFailure {
	if !k8s.ForceNamespaceScope || len(requested) == 0 {
		return nil
	}
	outsideReq := make([]string, 0, len(requested))
	seen := make(map[string]bool, len(requested))
	for _, ns := range requested {
		if seen[ns] {
			continue
		}
		seen[ns] = true
		if outsideNamespacePin(conn, ns) == nil {
			if requireAll {
				return nil
			}
			continue
		}
		outsideReq = append(outsideReq, ns)
	}
	if len(outsideReq) == 0 {
		return nil
	}
	if auth.UserFromContext(r.Context()) == nil {
		return outsideNamespacePin(conn, outsideReq[0])
	}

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
			clusterAllowed, clusterChecked := s.canReadDecision(r, spec.Group, spec.Resource, "", "list")
			if clusterAllowed {
				return outsideNamespacePin(conn, outsideReq[0])
			}
			if !clusterChecked {
				break
			}
			for _, ns := range outsideReq {
				allowed, checked := s.canReadDecision(r, spec.Group, spec.Resource, ns, "list")
				if allowed {
					return outsideNamespacePin(conn, ns)
				}
				if !checked {
					break
				}
			}
			continue
		}
		c, failed := loadCeiling()
		if failed {
			continue
		}
		exactGroup, exactResource := k8s.ExactNamespaceAccessResource(conn.Discovery(), spec.Resource, spec.Group)
		for _, ns := range outsideReq {
			if c != nil && !slices.Contains(c, ns) {
				continue
			}
			if exactResource != "" {
				allowed, checked := s.canReadDecision(r, exactGroup, exactResource, ns, "list")
				if !allowed {
					if !checked {
						break
					}
					continue
				}
			}
			return outsideNamespacePin(conn, ns)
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

func parseSveltosOverviewIncludeSlice(tokens []string) (profiles, registrations, destinations bool, err error) {
	if len(tokens) == 0 {
		return true, false, false, nil
	}
	for _, part := range tokens {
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

func parseSveltosOverviewInclude(raw string) (profiles, registrations, destinations bool, err error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return true, false, false, nil
	}
	return parseSveltosOverviewIncludeSlice(strings.Split(trimmed, ","))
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
			tk, err := sveltos.ParseTargetKey(p)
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
			tk, err := sveltos.ParseTargetKey(part)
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
		tk, err := sveltos.ParseTargetKey(annotatedRaw)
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
