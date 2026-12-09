package server

import (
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

	"k8s.io/apimachinery/pkg/util/validation"

	"github.com/skyhook-io/radar/internal/auth"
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
	Context       string                           `json:"context"`
	SessionGen    string                           `json:"sessionGen"`
	AuthExpiresAt string                           `json:"authExpiresAt,omitempty"`
	Items         []sveltos.AppliedBatchItem       `json:"items"`
	HasMore       bool                             `json:"hasMore"`
	NextCursor    string                           `json:"nextCursor,omitempty"`
	StreamReset   bool                             `json:"streamReset,omitempty"`
	ResetReason   string                           `json:"resetReason,omitempty"`
	Coverage      map[string]*resourceapi.Coverage `json:"coverage"`
}

type appliedBatchCursor struct {
	V                 int                          `json:"v"`
	ManagerSessionGen string                       `json:"managerSessionGen"`
	InputDigest       string                       `json:"inputDigest"`
	AuthDigest        string                       `json:"authDigest"`
	OrderRevision     string                       `json:"orderRevision"`
	PairKey           sveltos.AppliedPairCursorKey `json:"pairKey"`
	ItemOffset        int                          `json:"itemOffset"`
}

func encodeAppliedCursor(c appliedBatchCursor) string {
	raw, _ := json.Marshal(c)
	return base64.RawURLEncoding.EncodeToString(raw)
}

func decodeAppliedCursor(raw string) (*appliedBatchCursor, error) {
	b, err := base64.RawURLEncoding.DecodeString(strings.TrimSpace(raw))
	if err != nil {
		return nil, errors.New("invalid cursor encoding")
	}
	var c appliedBatchCursor
	if err := json.Unmarshal(b, &c); err != nil || c.V != 1 || c.PairKey.TargetName == "" || c.PairKey.ProfileName == "" || c.ItemOffset < 0 {
		return nil, errors.New("invalid cursor payload")
	}
	return &c, nil
}

// handleSveltosApplied serves POST /api/sveltos/applied.
//
// Run modes:
//   - Local (auth off, loopback): kubeconfig identity, --namespace-scope pin, no authExpiresAt.
//   - In-cluster shared (auth on) / Radar Hub: per-caller RBAC via sveltosReadAuth under one
//     shared 64-SAR budget; authExpiresAt is the earliest expiry across evaluated decisions and
//     is omitted if any decision was non-reusable or unanswered.
//   - Shared without auth (0.0.0.0, auth.mode: none): direct clients that can reach the listener
//     read with Radar's ServiceAccount identity; requireSameOrigin blocks cross-site browser
//     requests except configured trusted origins.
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
	var cursor *appliedBatchCursor
	if strings.TrimSpace(req.Cursor) != "" {
		if cursor, err = decodeAppliedCursor(req.Cursor); err != nil {
			s.writeErrorCode(w, http.StatusBadRequest, sveltosInvalidRequestCode, err.Error())
			return
		}
	}

	conn := k8s.BoundOrCurrent(r.Context())
	started, startedDynamic := readCache(conn), conn.DynamicResourceCache()
	if started == nil {
		s.writeNotConnected(w)
		return
	}

	sessionGen := connectionSessionGen(conn)
	inputDigest := appliedRequestInputDigest(parsed.pairs, req.IncludeDisplayMeta)

	tracker := &authExpiryTracker{}
	if auth.UserFromContext(r.Context()) == nil || s.permCache == nil {
		tracker.markNonReusable()
	}
	budget := readscope.NewStagedBudget(readscope.MaxAccessChecks)
	r = withRequestAuthState(r, tracker, budget)
	readAuth := s.sveltosReadAuth(r)

	// Stage reads so profiles/summaries, registrations, then ClusterConfigurations
	// consume the shared 64-SAR budget in priority order.
	var cpRead, pRead, sumRead, scRead, capiRead, cfgRead sveltosKindRead
	var wg sync.WaitGroup
	if parsed.needCP {
		wg.Go(func() {
			cpRead = readSveltosKindWithAuth(r.Context(), readAuth, conn, started, startedDynamic, sveltosKindClusterProfiles, nil)
		})
	}
	if parsed.needP {
		wg.Go(func() {
			pRead = readSveltosKindWithAuth(r.Context(), readAuth, conn, started, startedDynamic, sveltosKindProfiles, parsed.profileNS)
		})
	}
	wg.Go(func() {
		sumRead = readSveltosKindWithAuth(r.Context(), readAuth, conn, started, startedDynamic, sveltosKindClusterSummaries, parsed.targetNS)
	})
	wg.Wait()
	if cpRead.Changed || pRead.Changed || sumRead.Changed || !sveltosCacheUnchanged(conn, started, startedDynamic) {
		s.writeCollectionFailure(w, "sveltos", errReadHandlesChanged)
		return
	}
	if len(parsed.sveltosNS) > 0 {
		wg.Go(func() {
			scRead = readSveltosKindWithAuth(r.Context(), readAuth, conn, started, startedDynamic, sveltosKindSveltosClusterRegistrations, parsed.sveltosNS)
		})
	}
	if len(parsed.capiNS) > 0 {
		wg.Go(func() {
			capiRead = readSveltosKindWithAuth(r.Context(), readAuth, conn, started, startedDynamic, sveltosKindCAPIClusters, parsed.capiNS)
		})
	}
	wg.Wait()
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
	authDigest := sveltosAuthDigest(callerAuthDigest(r), conn, coverage)

	var streamReset bool
	var resetReason, expectedOrderRev string
	var startPairKey *sveltos.AppliedPairCursorKey
	startItemOffset := 0
	if cursor != nil {
		switch {
		case cursor.ManagerSessionGen != sessionGen:
			streamReset, resetReason = true, "connection_changed"
		case cursor.AuthDigest != authDigest:
			streamReset, resetReason = true, "auth_changed"
		case cursor.InputDigest != inputDigest:
			streamReset, resetReason = true, "input_changed"
		default:
			k := cursor.PairKey
			startPairKey, startItemOffset, expectedOrderRev = &k, cursor.ItemOffset, cursor.OrderRevision
		}
	}

	authExp := tracker.expiresAt()
	makeCursor := func(rev string, pk sveltos.AppliedPairCursorKey, off int) string {
		return encodeAppliedCursor(appliedBatchCursor{
			V: 1, ManagerSessionGen: sessionGen, InputDigest: inputDigest, AuthDigest: authDigest,
			OrderRevision: rev, PairKey: pk, ItemOffset: off,
		})
	}
	sampleCursor := makeCursor("ar:0000000000000000", sveltos.AppliedPairCursorKey{
		TargetGroup: "cluster.x-k8s.io", TargetKind: "SveltosCluster", TargetNamespace: strings.Repeat("n", 63),
		TargetName: strings.Repeat("t", 253), TargetUID: strings.Repeat("u", maxAppliedUIDLength),
		ProfileKind: "ClusterProfile", ProfileNamespace: strings.Repeat("p", 63),
		ProfileName: strings.Repeat("m", 253), ProfileUID: strings.Repeat("v", maxAppliedUIDLength),
	}, 999999)
	baseProbe, _ := json.Marshal(sveltosAppliedResponse{
		Context: conn.ContextName(), SessionGen: sessionGen, AuthExpiresAt: authExp,
		Items: []sveltos.AppliedBatchItem{}, HasMore: true, NextCursor: sampleCursor,
		StreamReset: true, ResetReason: "connection_changed", Coverage: coverage,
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
		PairLimit: req.Limit, ByteBudget: itemsBudget, ExpectedOrderRevision: expectedOrderRev,
		StartPairKey: startPairKey, StartItemOffset: startItemOffset,
	})
	if res.RevisionChanged && !streamReset {
		streamReset, resetReason = true, "revision_changed"
	}
	if !sveltosCacheUnchanged(conn, started, startedDynamic) {
		s.writeCollectionFailure(w, "sveltos", errReadHandlesChanged)
		return
	}

	resp := sveltosAppliedResponse{
		Context: conn.ContextName(), SessionGen: sessionGen, AuthExpiresAt: authExp,
		Items: res.Items, HasMore: res.HasMore, StreamReset: streamReset, ResetReason: resetReason, Coverage: coverage,
	}
	if res.HasMore && res.NextPairKey != nil {
		resp.NextCursor = makeCursor(res.OrderRevision, *res.NextPairKey, res.NextItemOffset)
	}
	raw, err := json.Marshal(resp)
	if err != nil {
		s.writeErrorCode(w, http.StatusInternalServerError, "encode_error", "failed to encode response")
		return
	}
	for len(raw)+1 > sveltos.MaxAppliedBatchResponseBytes && len(resp.Items) > 0 {
		d := resp.Items[len(resp.Items)-1]
		resp.Items = resp.Items[:len(resp.Items)-1]
		resp.HasMore = true
		resp.NextCursor = makeCursor(res.OrderRevision, sveltos.AppliedPairCursorKey{
			TargetGroup: d.Target.Group, TargetKind: d.Target.Kind, TargetNamespace: d.Target.Namespace,
			TargetName: d.Target.Name, TargetUID: d.Target.UID, ProfileKind: d.Profile.Kind,
			ProfileNamespace: d.Profile.Namespace, ProfileName: d.Profile.Name, ProfileUID: d.Profile.UID,
		}, 0)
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
		raw, _ := json.Marshal(sveltos.MakeAppliedPairCursorKey(p))
		encoded = append(encoded, string(raw))
	}
	slices.Sort(encoded)
	for _, s := range encoded {
		_, _ = fmt.Fprintln(h, s)
	}
	return hex.EncodeToString(h.Sum(nil))[:16]
}
