package server

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"golang.org/x/sync/errgroup"
	"k8s.io/apimachinery/pkg/util/validation"

	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/internal/readscope"
	aicontext "github.com/skyhook-io/radar/pkg/ai/context"
	"github.com/skyhook-io/radar/pkg/resourceapi"
	"github.com/skyhook-io/radar/pkg/sveltos"
)

const maxAppliedUIDLength = 128

type sveltosAppliedRequest struct {
	IncludeDisplayMeta bool                      `json:"includeDisplayMeta,omitempty"`
	Targets            []sveltosAppliedTargetReq `json:"targets"`
	Limit              int                       `json:"limit,omitempty"`
	Cursor             string                    `json:"cursor,omitempty"`
}

type sveltosAppliedTargetReq struct {
	Key      string                     `json:"key"`
	UID      string                     `json:"uid,omitempty"`
	Profiles []sveltosAppliedProfileReq `json:"profiles"`
}

type sveltosAppliedProfileReq struct {
	Kind      string `json:"kind"`
	Namespace string `json:"namespace,omitempty"`
	Name      string `json:"name"`
	UID       string `json:"uid,omitempty"`
}

type sveltosAppliedResponse struct {
	Context    string                           `json:"context"`
	SessionGen string                           `json:"sessionGen,omitempty"`
	Items      []sveltos.AppliedBatchItem       `json:"items"`
	HasMore    bool                             `json:"hasMore"`
	NextCursor string                           `json:"nextCursor,omitempty"`
	Coverage   map[string]*resourceapi.Coverage `json:"coverage"`
}

func (s *Server) handleSveltosApplied(w http.ResponseWriter, r *http.Request) {
	if !s.requireConnectedOrSyncing(w, r) {
		return
	}
	var req sveltosAppliedRequest
	if !s.decodeJSONRequestBody(w, r, sveltos.MaxAppliedBatchRequestBytes, sveltosInvalidRequestCode, &req) {
		return
	}
	parsed, err := parseSveltosAppliedRequest(&req)
	if err != nil {
		s.writeErrorCode(w, http.StatusBadRequest, sveltosInvalidRequestCode, err.Error())
		return
	}
	var cursor *sveltos.PageCursor
	if rawCursor := strings.TrimSpace(req.Cursor); rawCursor != "" {
		c, err := sveltos.DecodePageCursor(rawCursor, sveltos.CursorRouteApplied)
		if err != nil {
			s.writeErrorCode(w, http.StatusBadRequest, sveltosInvalidRequestCode, "invalid pagination cursor")
			return
		}
		cursor = &c
	}

	conn := k8s.BoundOrCurrent(r.Context())
	started, startedDynamic := readCache(conn), conn.DynamicResourceCache()
	if started == nil {
		s.writeNotConnected(w)
		return
	}
	sessionGen := sveltosSessionGen(r.Context(), conn)

	inputDigest := appliedRequestInputDigest(parsed.pairs, req.IncludeDisplayMeta)

	budget := readscope.NewAccessBudget(readscope.MaxAccessChecks)
	r = withRequestAccessBudget(r, budget)
	readAuth := s.sveltosReadAuth(r)

	// Stage reads so profiles/summaries, registrations, then ClusterConfigurations
	// consume the shared 64-SAR budget in priority order.
	var cpRead, pRead, sumRead, scRead, capiRead, cfgRead sveltosKindRead
	var wg errgroup.Group
	if parsed.needCP {
		wg.Go(func() error {
			cpRead = readSveltosKindWithAuth(r.Context(), readAuth, conn, started, startedDynamic, sveltosKindClusterProfiles, nil)
			return nil
		})
	}
	if parsed.needP {
		wg.Go(func() error {
			pRead = readSveltosKindWithAuth(r.Context(), readAuth, conn, started, startedDynamic, sveltosKindProfiles, parsed.profileNS)
			return nil
		})
	}
	wg.Go(func() error {
		sumRead = readSveltosKindWithAuth(r.Context(), readAuth, conn, started, startedDynamic, sveltosKindClusterSummaries, parsed.targetNS)
		return nil
	})
	_ = wg.Wait()
	if cpRead.Changed || pRead.Changed || sumRead.Changed || !sveltosCacheUnchanged(conn, started, startedDynamic) {
		s.writeCollectionFailure(w, "sveltos", errReadHandlesChanged)
		return
	}
	if len(parsed.sveltosNS) > 0 {
		wg.Go(func() error {
			scRead = readSveltosKindWithAuth(r.Context(), readAuth, conn, started, startedDynamic, sveltosKindSveltosClusterRegistrations, parsed.sveltosNS)
			return nil
		})
	}
	if len(parsed.capiNS) > 0 {
		wg.Go(func() error {
			capiRead = readSveltosKindWithAuth(r.Context(), readAuth, conn, started, startedDynamic, sveltosKindCAPIClusters, parsed.capiNS)
			return nil
		})
	}
	_ = wg.Wait()
	if scRead.Changed || capiRead.Changed || !sveltosCacheUnchanged(conn, started, startedDynamic) {
		s.writeCollectionFailure(w, "sveltos", errReadHandlesChanged)
		return
	}
	cfgRead = readSveltosKindWithAuth(r.Context(), readAuth, conn, started, startedDynamic, sveltosKindClusterConfigurations, parsed.targetNS)
	if cfgRead.Changed || !sveltosCacheUnchanged(conn, started, startedDynamic) {
		s.writeCollectionFailure(w, "sveltos", errReadHandlesChanged)
		return
	}

	baseVis := SveltosTargetNamespaceVisibility(r.Context(), readAuth, conn, nil)
	if !sveltosCacheUnchanged(conn, started, startedDynamic) {
		s.writeCollectionFailure(w, "sveltos", errReadHandlesChanged)
		return
	}

	coverage := map[string]*resourceapi.Coverage{}
	if cfgRead.Coverage != nil {
		coverage[sveltosKindClusterConfigurations.Key] = CapCoverage(cfgRead.Coverage, resourceapi.RESTSetLimit)
	}
	for _, e := range []struct {
		k string
		c *resourceapi.Coverage
	}{
		{sveltosKindClusterSummaries.Key, sumRead.Coverage},
		{sveltosKindSveltosClusters.Key, scRead.Coverage},
		{sveltosKindCAPIClusters.Key, capiRead.Coverage},
		{sveltosKindClusterProfiles.Key, cpRead.Coverage},
		{sveltosKindProfiles.Key, pRead.Coverage},
	} {
		if e.c != nil && e.c.Status != resourceapi.CoverageComplete {
			coverage[e.k] = CapCoverage(e.c, resourceapi.RESTSetLimit)
		}
	}
	var afterPairKey string
	if cursor != nil && cursor.FilterHash == inputDigest {
		afterPairKey = cursor.LastKey
	}

	makeCursor := func(lastKey string) string {
		return sveltos.EncodePageCursor(sveltos.PageCursor{
			Route:      sveltos.CursorRouteApplied,
			FilterHash: inputDigest,
			LastKey:    lastKey,
		})
	}
	var longestKey string
	for _, p := range parsed.pairs {
		if k := sveltos.AppliedPairKey(p); len(k) > len(longestKey) {
			longestKey = k
		}
	}
	sampleCursor := makeCursor(longestKey)
	baseProbe, _ := json.Marshal(sveltosAppliedResponse{
		Context: conn.ContextName(), SessionGen: sessionGen,
		Items: []sveltos.AppliedBatchItem{}, HasMore: true, NextCursor: sampleCursor,
		Coverage: coverage,
	})
	itemsBudget := max(sveltos.MaxAppliedBatchResponseBytes-len(baseProbe)-1, 0)

	res := sveltos.ResolveAppliedBatch(sveltos.AppliedBatchInput{
		Pairs: parsed.pairs, IncludeDisplayMeta: req.IncludeDisplayMeta, Redact: aicontext.RedactSecrets,
		ClusterProfiles: cpRead.Items, ClusterProfilesRead: cpRead.ScopeRead,
		Profiles: pRead.Items, ProfilesRead: pRead.ScopeRead,
		Summaries: sumRead.Items, SummariesRead: sumRead.ScopeRead,
		SveltosClusters: scRead.Items, SveltosClustersRead: scRead.ScopeRead,
		CAPIClusters: capiRead.Items, CAPIClustersRead: capiRead.ScopeRead,
		Configurations: cfgRead.Items, ConfigurationsRead: cfgRead.ScopeRead, ConfigurationsCoverage: cfgRead.Coverage,
		TargetNamespaceAllowed: baseVis.CallerAllowed(),
		PairLimit:              req.Limit, ByteBudget: itemsBudget, AfterPairKey: afterPairKey,
	})
	if !sveltosCacheUnchanged(conn, started, startedDynamic) || !sveltosAdmissionUnchanged(r.Context(), conn, sessionGen) {
		s.writeCollectionFailure(w, "sveltos", errReadHandlesChanged)
		return
	}

	resp := sveltosAppliedResponse{
		Context: conn.ContextName(), SessionGen: sessionGen,
		Items: res.Items, HasMore: res.HasMore, Coverage: coverage,
	}
	if res.HasMore && res.LastPairKey != "" {
		resp.NextCursor = makeCursor(res.LastPairKey)
	}
	raw, err := json.Marshal(resp)
	if err != nil {
		s.writeErrorCode(w, http.StatusInternalServerError, "encode_error", "failed to encode response")
		return
	}
	for len(raw)+1 > sveltos.MaxAppliedBatchResponseBytes && len(resp.Items) > 0 {
		resp.Items = resp.Items[:len(resp.Items)-1]
		resp.HasMore = true
		if len(resp.Items) > 0 && len(resp.Items) <= len(res.ItemKeys) {
			resp.NextCursor = makeCursor(res.ItemKeys[len(resp.Items)-1])
		} else {
			resp.NextCursor = ""
		}
		raw, _ = json.Marshal(resp)
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(raw)
	_, _ = w.Write([]byte{'\n'})
}

type parsedAppliedReq struct {
	pairs                                  []sveltos.AppliedBatchPairRequest
	targetNS, sveltosNS, capiNS, profileNS []string
	needCP, needP                          bool
}

func validateOptionalUID(uid, field string) (string, error) {
	u := strings.TrimSpace(uid)
	if len(u) > maxAppliedUIDLength {
		return "", fmt.Errorf("%s exceeds maximum length of %d", field, maxAppliedUIDLength)
	}
	for _, ch := range u {
		if ch <= 0x20 || ch >= 0x7f {
			return "", fmt.Errorf("%s contains invalid characters", field)
		}
	}
	return u, nil
}

func parseSveltosAppliedRequest(req *sveltosAppliedRequest) (parsedAppliedReq, error) {
	var out parsedAppliedReq
	if len(req.Targets) == 0 {
		return out, errors.New("targets must not be empty")
	}
	if len(req.Targets) > sveltos.MaxAppliedBatchTargets {
		return out, fmt.Errorf("targets exceeds maximum of %d", sveltos.MaxAppliedBatchTargets)
	}
	if req.Limit < 0 || req.Limit > sveltos.MaxAppliedBatchLimit {
		return out, fmt.Errorf("limit must be between 1 and %d", sveltos.MaxAppliedBatchLimit)
	}

	targetNS, sveltosNS, capiNS, profileNS := map[string]bool{}, map[string]bool{}, map[string]bool{}, map[string]bool{}
	type pairID struct {
		target                           sveltos.TargetKey
		profileKind, profileNS, profName string
	}
	seen := map[pairID][2]string{}

	for _, t := range req.Targets {
		rawKey := strings.TrimSpace(t.Key)
		if rawKey == "" || strings.Contains(rawKey, "*") {
			return out, fmt.Errorf("invalid target key %q", t.Key)
		}
		tk, err := sveltos.ParseTargetKey(rawKey)
		if err != nil {
			return out, fmt.Errorf("invalid target %q: %v", t.Key, err)
		}
		targetUID, err := validateOptionalUID(t.UID, "target.uid")
		if err != nil {
			return out, err
		}
		if len(t.Profiles) == 0 {
			return out, fmt.Errorf("target %q must list at least one profile", t.Key)
		}
		targetNS[tk.Namespace] = true
		if tk.Kind == "Cluster" {
			capiNS[tk.Namespace] = true
		} else {
			sveltosNS[tk.Namespace] = true
		}
		for _, p := range t.Profiles {
			name, ns := strings.TrimSpace(p.Name), strings.TrimSpace(p.Namespace)
			if name == "" || strings.Contains(name, "*") || len(validation.IsDNS1123Subdomain(name)) > 0 {
				return out, fmt.Errorf("invalid profile name %q", p.Name)
			}
			profUID, err := validateOptionalUID(p.UID, "profile.uid")
			if err != nil {
				return out, err
			}
			switch p.Kind {
			case "ClusterProfile":
				if ns != "" {
					return out, fmt.Errorf("ClusterProfile %q must not specify namespace", name)
				}
				out.needCP = true
			case "Profile":
				if ns == "" || strings.Contains(ns, "*") || len(validation.IsDNS1123Label(ns)) > 0 {
					return out, fmt.Errorf("Profile %q requires a valid namespace", name)
				}
				out.needP = true
				profileNS[ns] = true
			default:
				return out, fmt.Errorf("unsupported profile kind %q", p.Kind)
			}
			pid, uids := pairID{tk, p.Kind, ns, name}, [2]string{targetUID, profUID}
			if prev, exists := seen[pid]; exists {
				if prev != uids {
					return out, fmt.Errorf("conflicting duplicate pair for target %q profile %s/%s", t.Key, p.Kind, name)
				}
				continue
			}
			seen[pid] = uids
			if len(out.pairs) >= sveltos.MaxAppliedBatchPairs {
				return out, fmt.Errorf("total target/profile pairs exceeds maximum of %d", sveltos.MaxAppliedBatchPairs)
			}
			out.pairs = append(out.pairs, sveltos.AppliedBatchPairRequest{
				Target: tk, TargetUID: targetUID,
				Profile: sveltos.AppliedProfileRef{Group: sveltos.ConfigGroup, Kind: p.Kind, Namespace: ns, Name: name, UID: profUID},
			})
		}
	}
	out.targetNS, out.sveltosNS, out.capiNS, out.profileNS = sortedSetKeys(targetNS), sortedSetKeys(sveltosNS), sortedSetKeys(capiNS), sortedSetKeys(profileNS)
	return out, nil
}

func (s *Server) decodeJSONRequestBody(w http.ResponseWriter, r *http.Request, maxBytes int64, invalidCode string, dst any) bool {
	if err := decodeBoundedJSONBody(w, r, maxBytes, dst); err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			s.writeErrorCode(w, http.StatusRequestEntityTooLarge, "request_too_large", fmt.Sprintf("request body exceeds %d bytes", maxBytes))
			return false
		}
		s.writeErrorCode(w, http.StatusBadRequest, invalidCode, fmt.Sprintf("invalid JSON body: %v", err))
		return false
	}
	return true
}

func sortedSetKeys(m map[string]bool) []string {
	if len(m) == 0 {
		return nil
	}
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

func appliedRequestInputDigest(pairs []sveltos.AppliedBatchPairRequest, includeDisplayMeta bool) string {
	h := sha256.New()
	_, _ = fmt.Fprintf(h, "meta=%v\n", includeDisplayMeta)
	encoded := make([]string, 0, len(pairs))
	for _, p := range pairs {
		encoded = append(encoded, sveltos.AppliedPairKey(p))
	}
	slices.Sort(encoded)
	for _, s := range encoded {
		_, _ = fmt.Fprintln(h, s)
	}
	return hex.EncodeToString(h.Sum(nil))[:16]
}
