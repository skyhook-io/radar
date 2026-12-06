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
	"k8s.io/apimachinery/pkg/util/validation"

	"github.com/skyhook-io/radar/internal/auth"
	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/pkg/k8score"
	"github.com/skyhook-io/radar/pkg/readreason"
	"github.com/skyhook-io/radar/pkg/resourceapi"
	"github.com/skyhook-io/radar/pkg/sveltos"
)

const (
	maxOverviewTargetsParam = 64
	maxManagersTargetsParam = 32
)

// GET /api/sveltos/overview returns compact Sveltos profile delivery rows
// (include=profiles, default) and/or lightweight registered cluster identities
// with optional kubeconfig Secret destination resolution (include=destinations).
//
// Authorization across run modes:
//   - Local (auth off, loopback): reads with Radar's kubeconfig identity;
//     enforces --namespace-scope pin; honors RADAR_SVELTOS_DESTINATIONS_ENABLED
//     and OwnSecretReadBlocked.
//   - In-cluster auth / Radar Hub: enforces per-kind `list` SAR on
//     clusterprofiles (cluster-scoped), profiles (namespaced), and
//     sveltosclusters (namespaced) — namespace visibility alone does not grant
//     registration or profile identity. clustersummaries uses caller namespace
//     visibility (skipped on include=destinations alone). Unscoped reads never
//     disclose hidden namespace names.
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
		s.writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	includeProfiles, includeDestinations, err := parseSveltosOverviewInclude(q.Get("include"))
	if err != nil {
		s.writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	filterTargets, err := parseSveltosTargetsFilter(q.Get("targets"))
	if err != nil {
		s.writeError(w, http.StatusBadRequest, err.Error())
		return
	}

	conn := k8s.BoundOrCurrent(r.Context())
	started := readCache(conn)
	startedDynamic := conn.DynamicResourceCache()
	if started == nil {
		s.writeNotConnected(w)
		return
	}

	if pinFail := s.checkExplicitOutsidePin(r, conn, requested, false); pinFail != nil {
		if !sveltosCacheUnchanged(conn, started, startedDynamic) {
			s.writeCollectionFailure(w, "sveltos", errReadHandlesChanged)
			return
		}
		s.writeReadFailure(w, "sveltos", pinFail, nil)
		return
	}

	var cpRead, pRead, sumRead, scRead sveltosKindRead
	needCP := includeProfiles || includeDestinations
	needP := includeProfiles || includeDestinations
	needSum := includeProfiles
	needSC := includeDestinations

	var wg sync.WaitGroup
	if needCP {
		wg.Go(func() {
			cpRead = s.readSveltosKind(r, conn, started, startedDynamic, sveltosKindClusterProfiles, nil)
		})
	}
	if needP {
		wg.Go(func() {
			pRead = s.readSveltosKind(r, conn, started, startedDynamic, sveltosKindProfiles, requested)
		})
	}
	if needSum {
		wg.Go(func() {
			sumRead = s.readSveltosKind(r, conn, started, startedDynamic, sveltosKindClusterSummaries, requested)
		})
	}
	if needSC {
		wg.Go(func() {
			scRead = s.readSveltosKind(r, conn, started, startedDynamic, sveltosKindSveltosClusters, requested)
		})
	}
	wg.Wait()

	if cpRead.Changed || pRead.Changed || sumRead.Changed || scRead.Changed || !sveltosCacheUnchanged(conn, started, startedDynamic) {
		s.writeCollectionFailure(w, "sveltos", errReadHandlesChanged)
		return
	}

	var destinations map[sveltos.TargetKey]sveltos.DestinationIdentity
	if includeDestinations && !s.noSveltosDestinations {
		pin := ""
		if k8s.ForceNamespaceScope {
			pin = conn.NamespaceScopeTarget()
		}
		destinations = resolveSveltosDestinations(r.Context(), conn, started, scRead.Items, cpRead.Items, pRead.Items, pin, requested)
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
	if needSum && sumRead.Coverage != nil {
		coverage[sveltosKindClusterSummaries.Key] = sumRead.Coverage
	}
	if needSC && scRead.Coverage != nil {
		coverage[sveltosKindSveltosClusters.Key] = scRead.Coverage
	}

	installed := false
	if inst := sveltosInstalled(conn.Discovery()); inst != nil {
		installed = *inst
	}

	overview := sveltos.BuildOverview(sveltos.OverviewInput{
		Context:              conn.ContextName(),
		Installed:            installed,
		ClusterProfiles:      cpRead.Items,
		Profiles:             pRead.Items,
		Summaries:            sumRead.Items,
		SveltosClusters:      scRead.Items,
		ClusterProfilesRead:  cpRead.ScopeRead,
		ProfilesRead:         pRead.ScopeRead,
		SummariesRead:        sumRead.ScopeRead,
		SveltosClustersRead:  scRead.ScopeRead,
		IncludeProfiles:      includeProfiles,
		IncludeDestinations:  includeDestinations,
		DestinationsDisabled: s.noSveltosDestinations,
		Destinations:         destinations,
		FilterTargets:        filterTargets,
		Coverage:             coverage,
		ByteBudget:           sveltosOverviewByteBudget,
	})

	if !sveltosCacheUnchanged(conn, started, startedDynamic) {
		s.writeCollectionFailure(w, "sveltos", errReadHandlesChanged)
		return
	}
	s.writeJSON(w, overview)
}

// GET /api/sveltos/profiles/{kind}/{namespace}/{name} returns single-profile
// delivery detail, profile-wide pause and write-guard facts, relationships,
// paginated targets (with optional pinned ?target=), independent cleanup, and
// secondary read coverage.
//
// Primary GET authorization runs through preflightResourceGetFrom (403
// user_forbidden / user_namespace_not_visible, 503 user_permission_check_failed,
// 404 object_not_found / namespace_not_found, 409 outside_namespace_pin).
// Secondary ClusterSummary reads degrade denials/failures into coverage gaps.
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
		s.writeError(w, http.StatusBadRequest, err.Error())
		return
	}

	q := r.URL.Query()
	if strings.TrimSpace(q.Get("include")) != "" {
		s.writeError(w, http.StatusBadRequest, "unsupported include token")
		return
	}
	if strings.TrimSpace(q.Get("explain")) != "" {
		s.writeError(w, http.StatusBadRequest, "unsupported explain parameter")
		return
	}
	requestedNS, err := parseSveltosNamespaces(q)
	if err != nil {
		s.writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	var pinnedTarget *sveltos.TargetKey
	if rawTarget := strings.TrimSpace(q.Get("target")); rawTarget != "" {
		tk, err := parseSveltosTargetKey(rawTarget)
		if err != nil {
			s.writeError(w, http.StatusBadRequest, fmt.Sprintf("invalid target: %v", err))
			return
		}
		pinnedTarget = &tk
	}
	offset := 0
	if rawOffset := strings.TrimSpace(q.Get("offset")); rawOffset != "" {
		v, err := strconv.Atoi(rawOffset)
		if err != nil || v < 0 {
			s.writeError(w, http.StatusBadRequest, "offset must be a non-negative integer")
			return
		}
		offset = v
	}
	limit := sveltos.DefaultTargetsLimit
	if rawLimit := strings.TrimSpace(q.Get("limit")); rawLimit != "" {
		v, err := strconv.Atoi(rawLimit)
		if err != nil || v < 1 || v > sveltos.MaxTargetsLimit {
			s.writeError(w, http.StatusBadRequest, fmt.Sprintf("limit must be between 1 and %d", sveltos.MaxTargetsLimit))
			return
		}
		limit = v
	}
	var stateFilter sveltos.TargetState
	if rawState := strings.TrimSpace(q.Get("state")); rawState != "" {
		st := sveltos.TargetState(rawState)
		if !isValidSveltosTargetState(st) {
			s.writeError(w, http.StatusBadRequest, fmt.Sprintf("unknown state %q", rawState))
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

	if failure := s.preflightResourceGetFrom(r, started, kindPlural, namespace, name, sveltos.ConfigGroup); failure != nil {
		if !sveltosCacheUnchanged(conn, started, startedDynamic) {
			s.writeCollectionFailure(w, kindPlural, errReadHandlesChanged)
			return
		}
		if kindPlural == "clusterprofiles" && failure.code == readreason.KindUnknown {
			// Enforce cluster-scoped GET SAR even before discovery settles or when
			// the CRD is absent so unauthorized callers fail closed with 403/503.
			if allowed, checked := s.canReadDecision(r, sveltos.ConfigGroup, "clusterprofiles", "", "get"); !allowed {
				if !sveltosCacheUnchanged(conn, started, startedDynamic) {
					s.writeCollectionFailure(w, kindPlural, errReadHandlesChanged)
					return
				}
				failure = permissionFailure(checked, "no access to clusterprofiles (cluster-scoped resource requires explicit RBAC)")
			} else if startedDynamic != nil && startedDynamic.GetDiscoveryStatus() != k8score.CRDDiscoveryComplete {
				failure = readFailuref(readreason.KindSyncPending, "Resource discovery is still loading")
			}
		}
		if namespace != "" && failure.code == readreason.NamespaceNotFound {
			if pinFail := outsideNamespacePin(conn, namespace); pinFail != nil {
				failure = pinFail
			}
		}
		s.writeReadFailure(w, kindPlural, failure, nil)
		return
	}
	if namespace != "" {
		if pinFail := outsideNamespacePin(conn, namespace); pinFail != nil {
			if !sveltosCacheUnchanged(conn, started, startedDynamic) {
				s.writeCollectionFailure(w, kindPlural, errReadHandlesChanged)
				return
			}
			s.writeReadFailure(w, kindPlural, pinFail, nil)
			return
		}
	}
	if kindPlural == "clusterprofiles" && requestedNS != nil {
		if pinFail := s.checkExplicitOutsidePin(r, conn, requestedNS, false); pinFail != nil {
			if !sveltosCacheUnchanged(conn, started, startedDynamic) {
				s.writeCollectionFailure(w, kindPlural, errReadHandlesChanged)
				return
			}
			s.writeReadFailure(w, kindPlural, pinFail, nil)
			return
		}
	}

	obj, err := readDynamicResourceGet(r.Context(), started, kindPlural, sveltos.ConfigGroup, namespace, name)
	if !sveltosCacheUnchanged(conn, started, startedDynamic) {
		s.writeCollectionFailure(w, kindPlural, errReadHandlesChanged)
		return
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
	rels := s.relationshipsFor(r, obj)

	var sumRequested []string
	if kindPlural == "profiles" {
		sumRequested = []string{namespace}
	} else {
		sumRequested = requestedNS
		if sumRequested != nil && pinnedTarget != nil && pinnedTarget.Namespace != "" && !slices.Contains(sumRequested, pinnedTarget.Namespace) {
			sumRequested = append(slices.Clone(sumRequested), pinnedTarget.Namespace)
		}
	}
	sumRead := s.readSveltosKind(r, conn, started, startedDynamic, sveltosKindClusterSummaries, sumRequested)
	if sumRead.Changed || !sveltosCacheUnchanged(conn, started, startedDynamic) {
		s.writeCollectionFailure(w, kindPlural, errReadHandlesChanged)
		return
	}

	coverage := map[string]*resourceapi.Coverage{}
	if sumRead.Coverage != nil {
		coverage[sveltosKindClusterSummaries.Key] = sumRead.Coverage
	}

	detail, err := sveltos.BuildProfileDetail(sveltos.ProfileDetailInput{
		Context:       conn.ContextName(),
		Profile:       obj,
		Summaries:     sumRead.Items,
		SummariesRead: sumRead.ScopeRead,
		Relationships: rels,
		PinnedTarget:  pinnedTarget,
		Offset:        offset,
		Limit:         limit,
		Query:         q.Get("q"),
		StateFilter:   stateFilter,
		Coverage:      coverage,
		ByteBudget:    sveltosProfileDetailByteBudget,
	})
	if err != nil {
		if errors.Is(err, sveltos.ErrDetailTooLarge) {
			s.writeReadFailure(w, kindPlural, readFailuref(readreason.ListTooLarge, "Sveltos profile detail exceeds the response size budget; reduce limit or narrow filters"), nil)
			return
		}
		log.Printf("[sveltos] Failed to build profile detail %s/%s/%s: %v", kindPlural, namespace, name, err)
		s.writeError(w, http.StatusInternalServerError, "Failed to build Sveltos profile detail")
		return
	}

	if !sveltosCacheUnchanged(conn, started, startedDynamic) {
		s.writeCollectionFailure(w, kindPlural, errReadHandlesChanged)
		return
	}
	s.writeJSON(w, detail)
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
		s.writeError(w, http.StatusBadRequest, err.Error())
		return
	}

	conn := k8s.BoundOrCurrent(r.Context())
	started := readCache(conn)
	startedDynamic := conn.DynamicResourceCache()
	if started == nil {
		s.writeNotConnected(w)
		return
	}

	if pinFail := s.checkExplicitOutsidePin(r, conn, targetNS, true); pinFail != nil {
		if !sveltosCacheUnchanged(conn, started, startedDynamic) {
			s.writeCollectionFailure(w, "sveltos", errReadHandlesChanged)
			return
		}
		s.writeReadFailure(w, "sveltos", pinFail, nil)
		return
	}

	needCP := in.Helm || in.OwnerKind == "ClusterProfile"
	needP := in.Helm || in.OwnerKind == "Profile"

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

func (s *Server) checkExplicitOutsidePin(r *http.Request, conn *k8s.Connection, requested []string, requireAll bool) *resourceReadFailure {
	if !k8s.ForceNamespaceScope || len(requested) == 0 {
		return nil
	}
	visible := requested
	if auth.UserFromContext(r.Context()) != nil {
		ceiling, failed := s.getUserNamespacesWithStatus(r, nil)
		if failed {
			return nil
		}
		if ceiling != nil {
			visible = nil
			for _, ns := range requested {
				if slices.Contains(ceiling, ns) {
					visible = append(visible, ns)
				}
			}
			if len(visible) == 0 {
				return nil
			}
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

func parseSveltosOverviewInclude(raw string) (profiles, destinations bool, err error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return true, false, nil
	}
	for _, part := range strings.Split(trimmed, ",") {
		tok := strings.TrimSpace(part)
		switch tok {
		case "profiles":
			profiles = true
		case "destinations":
			destinations = true
		default:
			return false, false, fmt.Errorf("unknown include token %q", tok)
		}
	}
	return profiles, destinations, nil
}

func parseSveltosTargetsFilter(raw string) (map[sveltos.TargetKey]bool, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil, nil
	}
	parts := strings.Split(trimmed, ",")
	if len(parts) > maxOverviewTargetsParam {
		return nil, fmt.Errorf("targets exceeds maximum of %d entries", maxOverviewTargetsParam)
	}
	out := make(map[sveltos.TargetKey]bool, len(parts))
	for _, p := range parts {
		tk, err := parseSveltosTargetKey(p)
		if err != nil {
			return nil, fmt.Errorf("invalid targets entry %q: %v", p, err)
		}
		out[tk] = true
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
