package server

import (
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

	"k8s.io/apimachinery/pkg/util/validation"

	"github.com/skyhook-io/radar/internal/auth"
	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/internal/readscope"
	"github.com/skyhook-io/radar/pkg/resourceapi"
	"github.com/skyhook-io/radar/pkg/sveltos"
)

type sveltosAppliedRequest struct {
	IncludeDisplayMeta bool                         `json:"includeDisplayMeta,omitempty"`
	Targets            []sveltosAppliedTargetReq    `json:"targets"`
	Limit              int                          `json:"limit,omitempty"`
	Cursor             string                       `json:"cursor,omitempty"`
}

type sveltosAppliedTargetReq struct {
	Key      string                      `json:"key"`
	UID      string                      `json:"uid,omitempty"`
	Profiles []sveltosAppliedProfileReq  `json:"profiles"`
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
	V                 int    `json:"v"`
	ManagerSessionGen string `json:"managerSessionGen"`
	InputDigest       string `json:"inputDigest"`
	AuthDigest        string `json:"authDigest"`
	OrderRevision     string `json:"orderRevision"`
	PairKey           string `json:"pairKey"`
	ItemOffset        int    `json:"itemOffset"`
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
	if err := json.Unmarshal(b, &c); err != nil || c.V != 1 || c.PairKey == "" || c.ItemOffset < 0 {
		return nil, errors.New("invalid cursor payload")
	}
	return &c, nil
}

// POST /api/sveltos/applied returns caller-authorized applied evidence for an
// explicit list of (target, profile) pairs, with group-scoped evidenceRevision,
// strict ownerBinding, per-pair coverage, authExpiresAt, and pair/in-pair
// continuation.
//
// Run-mode behavior:
//   - Local (auth off, loopback): reads with Radar's kubeconfig identity;
//     enforces --namespace-scope pin; omits authExpiresAt.
//   - In-cluster shared (auth on): enforces the shared sveltosKindClusterConfigurations
//     policy and per-kind/namespace SARs under one shared 64-SAR budget; returns
//     authExpiresAt captured from the actual decisions evaluated.
//   - Radar Hub: proxied as the signed-in viewer with identical per-user RBAC,
//     sessionGen, and authExpiresAt.
//   - Shared without auth (0.0.0.0, auth.mode: none): requireSameOrigin blocks
//     cross-site/same-site browser requests (403); reads stay strictly within
//     Radar's Kubernetes ServiceAccount identity with bounded body/response caps.
func (s *Server) handleSveltosApplied(w http.ResponseWriter, r *http.Request) {
	if !s.requireConnectedOrSyncing(w, r) {
		return
	}

	var req sveltosAppliedRequest
	if err := decodeBoundedJSONBody(w, r, sveltos.MaxAppliedBatchRequestBytes, &req); err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			s.writeErrorCode(w, http.StatusRequestEntityTooLarge, "request_too_large", fmt.Sprintf("request body exceeds %d bytes", sveltos.MaxAppliedBatchRequestBytes))
			return
		}
		s.writeErrorCode(w, http.StatusBadRequest, sveltosInvalidRequestCode, fmt.Sprintf("invalid JSON body: %v", err))
		return
	}

	pairs, targetNS, sveltosNS, capiNS, profileNS, needCP, needP, err := parseSveltosAppliedRequest(&req)
	if err != nil {
		s.writeErrorCode(w, http.StatusBadRequest, sveltosInvalidRequestCode, err.Error())
		return
	}

	var cursor *appliedBatchCursor
	if strings.TrimSpace(req.Cursor) != "" {
		cursor, err = decodeAppliedCursor(req.Cursor)
		if err != nil {
			s.writeErrorCode(w, http.StatusBadRequest, sveltosInvalidRequestCode, err.Error())
			return
		}
	}

	conn := k8s.BoundOrCurrent(r.Context())
	started := readCache(conn)
	startedDynamic := conn.DynamicResourceCache()
	if started == nil {
		s.writeNotConnected(w)
		return
	}

	sessionGen := connectionSessionGen(conn)
	authDigest := callerAuthDigest(r)
	inputDigest := appliedRequestInputDigest(pairs, req.IncludeDisplayMeta)

	tracker := &authExpiryTracker{}
	budget := new(atomic.Int32)
	budget.Store(readscope.MaxAccessChecks)
	readAuth := s.newTrackedBudgetedSveltosReadAuth(r, budget, tracker)

	// Stage 1: profiles + summaries; Stage 2: registrations; Stage 3: clusterconfigurations.
	// Executing in stages under one shared 64-SAR budget preserves priority if a
	// caller spans many namespaces.
	var cpRead, pRead, sumRead, scRead, capiRead, cfgRead sveltosKindRead

	var stage1 sync.WaitGroup
	if needCP {
		stage1.Go(func() {
			cpRead = readSveltosKindWithAuth(r.Context(), readAuth, conn, started, startedDynamic, sveltosKindClusterProfiles, nil)
		})
	}
	if needP {
		stage1.Go(func() {
			pRead = readSveltosKindWithAuth(r.Context(), readAuth, conn, started, startedDynamic, sveltosKindProfiles, profileNS)
		})
	}
	stage1.Go(func() {
		sumRead = readSveltosKindWithAuth(r.Context(), readAuth, conn, started, startedDynamic, sveltosKindClusterSummaries, targetNS)
	})
	stage1.Wait()

	if cpRead.Changed || pRead.Changed || sumRead.Changed || !sveltosCacheUnchanged(conn, started, startedDynamic) {
		s.writeCollectionFailure(w, "sveltos", errReadHandlesChanged)
		return
	}

	var stage2 sync.WaitGroup
	if len(sveltosNS) > 0 {
		stage2.Go(func() {
			scRead = readSveltosKindWithAuth(r.Context(), readAuth, conn, started, startedDynamic, sveltosKindSveltosClusterRegistrations, sveltosNS)
		})
	}
	if len(capiNS) > 0 {
		stage2.Go(func() {
			capiRead = readSveltosKindWithAuth(r.Context(), readAuth, conn, started, startedDynamic, sveltosKindCAPIClusters, capiNS)
		})
	}
	stage2.Wait()

	if scRead.Changed || capiRead.Changed || !sveltosCacheUnchanged(conn, started, startedDynamic) {
		s.writeCollectionFailure(w, "sveltos", errReadHandlesChanged)
		return
	}

	cfgRead = readSveltosKindWithAuth(r.Context(), readAuth, conn, started, startedDynamic, sveltosKindClusterConfigurations, targetNS)
	if cfgRead.Changed || !sveltosCacheUnchanged(conn, started, startedDynamic) {
		s.writeCollectionFailure(w, "sveltos", errReadHandlesChanged)
		return
	}

	streamReset := false
	resetReason := ""
	startPairKey := ""
	startItemOffset := 0
	if cursor != nil {
		switch {
		case cursor.ManagerSessionGen != sessionGen:
			streamReset = true
			resetReason = "connection_changed"
		case cursor.AuthDigest != authDigest:
			streamReset = true
			resetReason = "auth_changed"
		case cursor.InputDigest != inputDigest:
			streamReset = true
			resetReason = "input_changed"
		default:
			startPairKey = cursor.PairKey
			startItemOffset = cursor.ItemOffset
		}
	}

	batchIn := sveltos.AppliedBatchInput{
		Pairs:                  pairs,
		IncludeDisplayMeta:     req.IncludeDisplayMeta,
		ClusterProfiles:        cpRead.Items,
		Profiles:               pRead.Items,
		Summaries:              sumRead.Items,
		SummariesRead:          sumRead.ScopeRead,
		SveltosClusters:        scRead.Items,
		SveltosClustersRead:    scRead.ScopeRead,
		CAPIClusters:           capiRead.Items,
		CAPIClustersRead:       capiRead.ScopeRead,
		Configurations:         cfgRead.Items,
		ConfigurationsRead:     cfgRead.ScopeRead,
		ConfigurationsCoverage: cfgRead.Coverage,
		PairLimit:              req.Limit,
		StartPairKey:           startPairKey,
		StartItemOffset:        startItemOffset,
	}
	res := sveltos.ResolveAppliedBatch(batchIn)

	if cursor != nil && !streamReset && cursor.OrderRevision != res.OrderRevision {
		streamReset = true
		resetReason = "revision_changed"
		batchIn.StartPairKey = ""
		batchIn.StartItemOffset = 0
		res = sveltos.ResolveAppliedBatch(batchIn)
	}

	if !sveltosCacheUnchanged(conn, started, startedDynamic) {
		s.writeCollectionFailure(w, "sveltos", errReadHandlesChanged)
		return
	}

	coverage := map[string]*resourceapi.Coverage{}
	if cfgRead.Coverage != nil {
		coverage[sveltosKindClusterConfigurations.Key] = CapCoverage(cfgRead.Coverage, resourceapi.RESTSetLimit)
	}
	if sumRead.Coverage != nil && sumRead.Coverage.Status != resourceapi.CoverageComplete {
		coverage[sveltosKindClusterSummaries.Key] = CapCoverage(sumRead.Coverage, resourceapi.RESTSetLimit)
	}
	if scRead.Coverage != nil && scRead.Coverage.Status != resourceapi.CoverageComplete {
		coverage[sveltosKindSveltosClusters.Key] = CapCoverage(scRead.Coverage, resourceapi.RESTSetLimit)
	}
	if capiRead.Coverage != nil && capiRead.Coverage.Status != resourceapi.CoverageComplete {
		coverage[sveltosKindCAPIClusters.Key] = CapCoverage(capiRead.Coverage, resourceapi.RESTSetLimit)
	}
	if cpRead.Coverage != nil && cpRead.Coverage.Status != resourceapi.CoverageComplete {
		coverage[sveltosKindClusterProfiles.Key] = CapCoverage(cpRead.Coverage, resourceapi.RESTSetLimit)
	}
	if pRead.Coverage != nil && pRead.Coverage.Status != resourceapi.CoverageComplete {
		coverage[sveltosKindProfiles.Key] = CapCoverage(pRead.Coverage, resourceapi.RESTSetLimit)
	}

	resp := sveltosAppliedResponse{
		Context:       conn.ContextName(),
		SessionGen:    sessionGen,
		AuthExpiresAt: tracker.expiresAt(),
		Items:         res.Items,
		HasMore:       res.HasMore,
		StreamReset:   streamReset,
		ResetReason:   resetReason,
		Coverage:      coverage,
	}
	if res.HasMore && res.NextPairKey != "" {
		resp.NextCursor = encodeAppliedCursor(appliedBatchCursor{
			V:                 1,
			ManagerSessionGen: sessionGen,
			InputDigest:       inputDigest,
			AuthDigest:        authDigest,
			OrderRevision:     res.OrderRevision,
			PairKey:           res.NextPairKey,
			ItemOffset:        res.NextItemOffset,
		})
	}
	s.writeJSON(w, resp)
}

func (s *Server) newTrackedBudgetedSveltosReadAuth(r *http.Request, budget *atomic.Int32, tracker *authExpiryTracker) SveltosReadAuth {
	authenticated := auth.UserFromContext(r.Context()) != nil && s.permCache != nil
	if !authenticated {
		tracker.markNonReusable()
	}

	var nsOnce sync.Once
	var nsCeiling []string
	var nsFailed bool
	var nsExp time.Time

	getNS := func() ([]string, bool) {
		nsOnce.Do(func() {
			nsCeiling, nsFailed, nsExp = s.getUserNamespacesWithExpiry(r, nil)
			if authenticated {
				if nsFailed {
					tracker.markNonReusable()
				} else {
					tracker.record(nsExp)
				}
			}
		})
		return nsCeiling, nsFailed
	}

	decide := func(group, resource, namespace, verb string, remap bool) (bool, bool) {
		if !authenticated {
			return true, true
		}
		if allowed, hit, exp := s.canReadCachedDecisionWithExpiry(r, group, resource, namespace, verb, remap); hit {
			tracker.record(exp)
			return allowed, true
		}
		if r.Context().Err() != nil || budget.Add(-1) < 0 {
			tracker.markNonReusable()
			return false, false
		}
		allowed, authoritative, exp := s.canReadDecisionWithExpiry(r, group, resource, namespace, verb, remap)
		if !authoritative {
			tracker.markNonReusable()
			return false, false
		}
		tracker.record(exp)
		return allowed, true
	}

	return SveltosReadAuth{
		CanReadDecision: func(_ context.Context, group, resource, namespace, verb string) (bool, bool) {
			return decide(group, resource, namespace, verb, true)
		},
		CanReadExactDecision: func(_ context.Context, group, resource, namespace, verb string) (bool, bool) {
			return decide(group, resource, namespace, verb, false)
		},
		UserNamespacesStatus: func(_ context.Context) ([]string, bool) {
			return getNS()
		},
	}
}

func parseSveltosAppliedRequest(req *sveltosAppliedRequest) (
	pairs []sveltos.AppliedBatchPairRequest,
	targetNS, sveltosNS, capiNS, profileNS []string,
	needCP, needP bool,
	err error,
) {
	if len(req.Targets) == 0 {
		return nil, nil, nil, nil, nil, false, false, errors.New("targets must not be empty")
	}
	if len(req.Targets) > sveltos.MaxAppliedBatchTargets {
		return nil, nil, nil, nil, nil, false, false, fmt.Errorf("targets exceeds maximum of %d", sveltos.MaxAppliedBatchTargets)
	}
	if req.Limit < 0 || req.Limit > sveltos.MaxAppliedBatchLimit {
		return nil, nil, nil, nil, nil, false, false, fmt.Errorf("limit must be between 1 and %d", sveltos.MaxAppliedBatchLimit)
	}

	targetNSSet := map[string]bool{}
	sveltosNSSet := map[string]bool{}
	capiNSSet := map[string]bool{}
	profileNSSet := map[string]bool{}

	for _, t := range req.Targets {
		rawKey := strings.TrimSpace(t.Key)
		if rawKey == "" || strings.Contains(rawKey, "*") {
			return nil, nil, nil, nil, nil, false, false, fmt.Errorf("invalid target key %q", t.Key)
		}
		tk, parseErr := parseSveltosTargetKey(rawKey)
		if parseErr != nil {
			return nil, nil, nil, nil, nil, false, false, fmt.Errorf("invalid target %q: %v", t.Key, parseErr)
		}
		if len(t.Profiles) == 0 {
			return nil, nil, nil, nil, nil, false, false, fmt.Errorf("target %q must list at least one profile", t.Key)
		}
		targetNSSet[tk.Namespace] = true
		if tk.Kind == "Cluster" {
			capiNSSet[tk.Namespace] = true
		} else {
			sveltosNSSet[tk.Namespace] = true
		}

		for _, p := range t.Profiles {
			name := strings.TrimSpace(p.Name)
			ns := strings.TrimSpace(p.Namespace)
			if name == "" || strings.Contains(name, "*") || len(validation.IsDNS1123Subdomain(name)) > 0 {
				return nil, nil, nil, nil, nil, false, false, fmt.Errorf("invalid profile name %q", p.Name)
			}
			switch p.Kind {
			case "ClusterProfile":
				if ns != "" {
					return nil, nil, nil, nil, nil, false, false, fmt.Errorf("ClusterProfile %q must not specify namespace", name)
				}
				needCP = true
			case "Profile":
				if ns == "" || strings.Contains(ns, "*") || len(validation.IsDNS1123Label(ns)) > 0 {
					return nil, nil, nil, nil, nil, false, false, fmt.Errorf("Profile %q requires a valid namespace", name)
				}
				needP = true
				profileNSSet[ns] = true
			default:
				return nil, nil, nil, nil, nil, false, false, fmt.Errorf("unsupported profile kind %q", p.Kind)
			}
			pairs = append(pairs, sveltos.AppliedBatchPairRequest{
				Target:    tk,
				TargetUID: strings.TrimSpace(t.UID),
				Profile: sveltos.AppliedProfileRef{
					Group:     sveltos.ConfigGroup,
					Kind:      p.Kind,
					Namespace: ns,
					Name:      name,
					UID:       strings.TrimSpace(p.UID),
				},
			})
		}
	}

	sortedKeys := func(m map[string]bool) []string {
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

	return pairs, sortedKeys(targetNSSet), sortedKeys(sveltosNSSet), sortedKeys(capiNSSet), sortedKeys(profileNSSet), needCP, needP, nil
}

func appliedRequestInputDigest(pairs []sveltos.AppliedBatchPairRequest, includeDisplayMeta bool) string {
	h := sha256.New()
	_, _ = fmt.Fprintf(h, "meta=%v\n", includeDisplayMeta)
	keys := make([]string, 0, len(pairs))
	for _, p := range pairs {
		keys = append(keys, sveltos.AppliedPairKey(p.Target, p.Profile)+"|"+p.TargetUID)
	}
	slices.Sort(keys)
	keys = slices.Compact(keys)
	for _, k := range keys {
		_, _ = fmt.Fprintln(h, k)
	}
	return hex.EncodeToString(h.Sum(nil))[:16]
}
