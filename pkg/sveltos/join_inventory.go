package sveltos

import (
	"cmp"
	"encoding/json"
	"slices"

	"github.com/skyhook-io/radar/pkg/resourceapi"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// JoinMembership classifies one profile↔target relation in POST /api/sveltos/join-inventory.
type JoinMembership string

const (
	JoinMembershipActive         JoinMembership = "active"
	JoinMembershipCleanup        JoinMembership = "cleanup"
	JoinMembershipRemovalPreview JoinMembership = "removal_preview"
)

// JoinRelationCoverageStatus states whether both summaries and registrations
// were verified read for the relation's target namespace.
type JoinRelationCoverageStatus string

const (
	JoinCoverageVerified   JoinRelationCoverageStatus = "verified"
	JoinCoverageUnverified JoinRelationCoverageStatus = "unverified"
)

// JoinRelationCoverage reports per-relation verification coverage.
type JoinRelationCoverage struct {
	Status JoinRelationCoverageStatus `json:"status"`
	Reason string                     `json:"reason,omitempty"`
}

// JoinProfileRef identifies the profile side of a join-inventory relation.
type JoinProfileRef struct {
	Kind      string `json:"kind"`
	Namespace string `json:"namespace"`
	Name      string `json:"name"`
}

// JoinRelation is one deterministic profile↔target relation row.
type JoinRelation struct {
	TargetKey       string               `json:"targetKey"`
	RegistrationUID string               `json:"registrationUid,omitempty"`
	ProfileUID      string               `json:"profileUid"`
	ProfileRef      JoinProfileRef       `json:"profileRef"`
	Membership      JoinMembership       `json:"membership"`
	Coverage        JoinRelationCoverage `json:"coverage"`
}

// JoinResetReason explains why POST /api/sveltos/join-inventory reset a stream to page 0.
type JoinResetReason string

const (
	JoinResetConnectionChanged JoinResetReason = "connection_changed"
	JoinResetAuthChanged       JoinResetReason = "auth_changed"
	JoinResetRevisionChanged   JoinResetReason = "revision_changed"
)

// JoinInventoryInput feeds BuildJoinInventory.
type JoinInventoryInput struct {
	Context             string
	SessionGen          string
	SnapshotGen         string
	AuthDigest          string
	AuthExpiresAt       string
	InputDigest         string
	Cursor              string
	CursorKey           []byte
	Limit               int
	ByteBudget          int
	ClusterProfiles     []*unstructured.Unstructured
	Profiles            []*unstructured.Unstructured
	Summaries           []*unstructured.Unstructured
	SveltosClusters     []*unstructured.Unstructured
	CAPIClusters        []*unstructured.Unstructured
	ClusterProfilesRead ScopeRead
	ProfilesRead        ScopeRead
	SummariesRead       ScopeRead
	SveltosClustersRead ScopeRead
	CAPIClustersRead    ScopeRead
	FilterTargets       map[TargetKey]bool
	MembershipKinds     []JoinMembership
	Coverage            map[string]*resourceapi.Coverage
}

// JoinInventory is the wire response for POST /api/sveltos/join-inventory.
type JoinInventory struct {
	Context       string                           `json:"context"`
	SessionGen    string                           `json:"sessionGen"`
	AuthExpiresAt string                           `json:"authExpiresAt,omitempty"`
	OrderRevision string                           `json:"orderRevision"`
	StreamReset   bool                             `json:"streamReset"`
	ResetReason   JoinResetReason                  `json:"resetReason,omitempty"`
	Relations     []JoinRelation                   `json:"relations"`
	HasMore       bool                             `json:"hasMore"`
	NextCursor    string                           `json:"nextCursor,omitempty"`
	Coverage      map[string]*resourceapi.Coverage `json:"coverage"`
}

// BuildJoinInventory constructs one deterministic, cursor-bound page of
// profile↔target membership relations independent of ClusterConfiguration /
// applied-evidence grants.
func BuildJoinInventory(in JoinInventoryInput) (JoinInventory, error) {
	coverage := in.Coverage
	if coverage == nil {
		coverage = map[string]*resourceapi.Coverage{}
	}

	limit := in.Limit
	if limit <= 0 {
		limit = DefaultJoinInventoryLimit
	} else if limit > MaxJoinInventoryLimit {
		limit = MaxJoinInventoryLimit
	}

	budget := in.ByteBudget
	if budget <= 0 {
		budget = MaxJoinInventoryPageBytes
	}

	wantKind := make(map[JoinMembership]bool, 3)
	if len(in.MembershipKinds) == 0 {
		wantKind[JoinMembershipActive] = true
	} else {
		for _, k := range in.MembershipKinds {
			wantKind[k] = true
		}
	}

	var normTargets map[TargetKey]bool
	if len(in.FilterTargets) > 0 {
		normTargets = make(map[TargetKey]bool, len(in.FilterTargets))
		for k, ok := range in.FilterTargets {
			if ok {
				normTargets[normalizeTargetKey(k)] = true
			}
		}
	}

	idx := NewEvidenceIndex(in.Summaries, nil, nil, in.SveltosClusters, in.CAPIClusters)

	type relDedupKey struct {
		targetKey       string
		registrationUID string
		profileUID      string
		membership      JoinMembership
	}
	seen := make(map[relDedupKey]int)
	all := make([]JoinRelation, 0)

	addRelation := func(rel JoinRelation) {
		dk := relDedupKey{
			targetKey:       rel.TargetKey,
			registrationUID: rel.RegistrationUID,
			profileUID:      rel.ProfileUID,
			membership:      rel.Membership,
		}
		if existingIdx, exists := seen[dk]; exists {
			// If either observation is unverified, keep the conservative unverified status.
			if rel.Coverage.Status == JoinCoverageUnverified && all[existingIdx].Coverage.Status == JoinCoverageVerified {
				all[existingIdx].Coverage = rel.Coverage
			}
			return
		}
		seen[dk] = len(all)
		all = append(all, rel)
	}

	relationCoverageFor := func(ref ClusterRef, profile *unstructured.Unstructured) JoinRelationCoverage {
		sumOK := summaryCoversCandidateNamespace(profile, ref.Namespace, in.SummariesRead)
		regOK := false
		if ref.Kind == "Cluster" {
			regOK = in.CAPIClustersRead.coversNamespace(ref.Namespace)
		} else {
			regOK = in.SveltosClustersRead.coversNamespace(ref.Namespace)
		}
		switch {
		case sumOK && regOK:
			return JoinRelationCoverage{Status: JoinCoverageVerified}
		case !sumOK && !regOK:
			return JoinRelationCoverage{Status: JoinCoverageUnverified, Reason: "summaries_and_registrations_unreadable"}
		case !sumOK:
			return JoinRelationCoverage{Status: JoinCoverageUnverified, Reason: "summaries_unreadable"}
		default:
			return JoinRelationCoverage{Status: JoinCoverageUnverified, Reason: "registrations_unreadable"}
		}
	}

	regUIDFor := func(ref ClusterRef) string {
		if reg := idx.RegistrationForTarget(ref.Key()); reg != nil && reg.GetUID() != "" {
			return string(reg.GetUID())
		}
		return ref.UID
	}

	for _, list := range [][]*unstructured.Unstructured{in.ClusterProfiles, in.Profiles} {
		for _, p := range list {
			if !isProfileObject(p) {
				continue
			}
			profileUID := string(p.GetUID())
			profileRef := JoinProfileRef{
				Kind:      p.GetKind(),
				Namespace: p.GetNamespace(),
				Name:      p.GetName(),
			}
			dryRun := nestedString(p.Object, "spec", "syncMode") == "DryRun"
			paused := IsPaused(p)
			targetsNotEvaluated := paused && !hasNonNilField(p.Object, "status", "matchingClusters")

			matched := make(map[TargetKey]ClusterRef)
			for _, ref := range extractClusterRefs(nestedSlice(p.Object, "status", "matchingClusters")) {
				if !isValidClusterTarget(ref) {
					continue
				}
				if p.GetKind() == "Profile" && ref.Namespace != p.GetNamespace() {
					continue
				}
				key := normalizeTargetKey(ref.Key())
				matched[key] = ref
				if !wantKind[JoinMembershipActive] {
					continue
				}
				if len(normTargets) > 0 && !normTargets[key] {
					continue
				}
				addRelation(JoinRelation{
					TargetKey:       TargetAPIKey(ref),
					RegistrationUID: regUIDFor(ref),
					ProfileUID:      profileUID,
					ProfileRef:      profileRef,
					Membership:      JoinMembershipActive,
					Coverage:        relationCoverageFor(ref, p),
				})
			}

			if !wantKind[JoinMembershipCleanup] && !wantKind[JoinMembershipRemovalPreview] {
				continue
			}
			for _, s := range idx.OwnedSummaries(p) {
				if p.GetKind() == "Profile" && s.GetNamespace() != p.GetNamespace() {
					continue
				}
				ref, ok := SummaryTarget(s)
				if !ok || !isValidClusterTarget(ref) {
					continue
				}
				key := normalizeTargetKey(ref.Key())
				if len(normTargets) > 0 && !normTargets[key] {
					continue
				}
				_, isMatched := matched[key]
				unmatched := !targetsNotEvaluated && !isMatched
				cleaning := isSummaryCleaning(s)
				if unmatched && !cleaning && dryRun && p.GetDeletionTimestamp() == nil {
					if wantKind[JoinMembershipRemovalPreview] {
						addRelation(JoinRelation{
							TargetKey:       TargetAPIKey(ref),
							RegistrationUID: regUIDFor(ref),
							ProfileUID:      profileUID,
							ProfileRef:      profileRef,
							Membership:      JoinMembershipRemovalPreview,
							Coverage:        relationCoverageFor(ref, p),
						})
					}
					continue
				}
				if (unmatched || cleaning) && wantKind[JoinMembershipCleanup] {
					addRelation(JoinRelation{
						TargetKey:       TargetAPIKey(ref),
						RegistrationUID: regUIDFor(ref),
						ProfileUID:      profileUID,
						ProfileRef:      profileRef,
						Membership:      JoinMembershipCleanup,
						Coverage:        relationCoverageFor(ref, p),
					})
				}
			}
		}
	}

	slices.SortFunc(all, compareJoinRelation)

	orderParts := make([]string, 0, len(all)+2)
	orderParts = append(orderParts, in.SessionGen, in.SnapshotGen)
	for _, r := range all {
		orderParts = append(orderParts, r.TargetKey+"|"+r.RegistrationUID+"|"+r.ProfileUID+"|"+string(r.Membership))
	}
	orderRevision := "jr:" + shortDigestHex(orderParts...)

	start := 0
	var streamReset bool
	var resetReason JoinResetReason
	if in.Cursor != "" {
		cur, sigOK, err := DecodeJoinInventoryCursor(in.Cursor, in.CursorKey)
		if err != nil {
			return JoinInventory{}, err
		}
		switch {
		case !sigOK || cur.ManagerSessionGen != in.SessionGen:
			streamReset = true
			resetReason = JoinResetConnectionChanged
		case cur.AuthDigest != in.AuthDigest:
			streamReset = true
			resetReason = JoinResetAuthChanged
		case cur.OrderRevision != orderRevision || cur.InputDigest != in.InputDigest:
			streamReset = true
			resetReason = JoinResetRevisionChanged
		default:
			if cur.NextIndex > len(all) {
				start = len(all)
			} else {
				start = cur.NextIndex
			}
		}
	}

	out := JoinInventory{
		Context:       in.Context,
		SessionGen:    in.SessionGen,
		AuthExpiresAt: in.AuthExpiresAt,
		OrderRevision: orderRevision,
		StreamReset:   streamReset,
		ResetReason:   resetReason,
		Relations:     []JoinRelation{},
		Coverage:      coverage,
	}

	// Measure base envelope with worst-case pagination fields so serialized page stays <= budget.
	probe := out
	probe.HasMore = true
	probe.NextCursor = EncodeJoinInventoryCursor(JoinInventoryCursor{
		ManagerSessionGen: in.SessionGen,
		AuthDigest:        in.AuthDigest,
		OrderRevision:     orderRevision,
		InputDigest:       in.InputDigest,
		NextIndex:         len(all),
	}, in.CursorKey)
	baseBytes := jsonLen(probe) + 1
	if baseBytes > budget {
		return JoinInventory{}, ErrDetailTooLarge
	}
	remaining := budget - baseBytes

	end := min(start+limit, len(all))
	packed := make([]JoinRelation, 0, end-start)
	used := 0
	for i := start; i < end; i++ {
		itemLen := jsonLen(all[i])
		delta := itemLen
		if len(packed) > 0 {
			delta++
		}
		if used+delta > remaining {
			if len(packed) == 0 {
				return JoinInventory{}, ErrDetailTooLarge
			}
			break
		}
		packed = append(packed, all[i])
		used += delta
	}

	out.Relations = packed
	nextIdx := start + len(packed)
	if nextIdx < len(all) {
		out.HasMore = true
		out.NextCursor = EncodeJoinInventoryCursor(JoinInventoryCursor{
			ManagerSessionGen: in.SessionGen,
			AuthDigest:        in.AuthDigest,
			OrderRevision:     orderRevision,
			InputDigest:       in.InputDigest,
			NextIndex:         nextIdx,
		}, in.CursorKey)
	}

	wire, err := json.Marshal(out)
	if err != nil {
		return JoinInventory{}, err
	}
	if len(wire)+1 > budget {
		return JoinInventory{}, ErrDetailTooLarge
	}
	return out, nil
}

func compareJoinRelation(a, b JoinRelation) int {
	return cmp.Or(
		cmp.Compare(a.TargetKey, b.TargetKey),
		cmp.Compare(a.RegistrationUID, b.RegistrationUID),
		cmp.Compare(a.ProfileUID, b.ProfileUID),
		cmp.Compare(a.Membership, b.Membership),
		cmp.Compare(a.ProfileRef.Kind, b.ProfileRef.Kind),
		cmp.Compare(a.ProfileRef.Namespace, b.ProfileRef.Namespace),
		cmp.Compare(a.ProfileRef.Name, b.ProfileRef.Name),
	)
}
