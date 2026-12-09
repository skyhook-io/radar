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
// were verified read (and UID-compatible) for the relation's target namespace.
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
	Context                string
	SessionGen             string
	AuthDigest             string
	AuthExpiresAt          string
	InputDigest            string
	Cursor                 string
	Limit                  int
	ByteBudget             int
	ClusterProfiles        []*unstructured.Unstructured
	Profiles               []*unstructured.Unstructured
	Summaries              []*unstructured.Unstructured
	SveltosClusters        []*unstructured.Unstructured
	CAPIClusters           []*unstructured.Unstructured
	ClusterProfilesRead    ScopeRead
	ProfilesRead           ScopeRead
	SummariesRead          ScopeRead
	SveltosClustersRead    ScopeRead
	CAPIClustersRead       ScopeRead
	TargetNamespaceAllowed func(ns string) bool
	FilterTargets          map[TargetKey]bool
	MembershipKinds        []JoinMembership
	Coverage               map[string]*resourceapi.Coverage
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
// authorized profile↔target membership relations independent of
// ClusterConfiguration / applied-evidence grants.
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
				nk := normalizeTargetKey(k)
				if in.TargetNamespaceAllowed != nil && !in.TargetNamespaceAllowed(nk.Namespace) {
					continue
				}
				normTargets[nk] = true
			}
		}
	}
	targetMatchesFilter := func(key TargetKey) bool {
		if len(in.FilterTargets) == 0 {
			return true
		}
		return normTargets[key]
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
			if rel.Coverage.Status == JoinCoverageUnverified && all[existingIdx].Coverage.Status == JoinCoverageVerified {
				all[existingIdx].Coverage = rel.Coverage
			}
			return
		}
		seen[dk] = len(all)
		all = append(all, rel)
	}

	relationCoverageFor := func(ref ClusterRef, resolved ResolvedRegistration, profile *unstructured.Unstructured) JoinRelationCoverage {
		if resolved.UIDMismatch {
			return JoinRelationCoverage{Status: JoinCoverageUnverified, Reason: "registration_uid_mismatch"}
		}
		sumOK := summaryCoversCandidateNamespace(profile, ref.Namespace, in.SummariesRead)
		regOK := false
		if ref.Kind == "Cluster" {
			regOK = in.CAPIClustersRead.coversNamespace(ref.Namespace)
		} else {
			regOK = in.SveltosClustersRead.coversNamespace(ref.Namespace)
		}
		switch {
		case !sumOK && !regOK:
			return JoinRelationCoverage{Status: JoinCoverageUnverified, Reason: "summaries_and_registrations_unreadable"}
		case !sumOK:
			return JoinRelationCoverage{Status: JoinCoverageUnverified, Reason: "summaries_unreadable"}
		case !regOK:
			return JoinRelationCoverage{Status: JoinCoverageUnverified, Reason: "registrations_unreadable"}
		case resolved.Object == nil:
			return JoinRelationCoverage{Status: JoinCoverageUnverified, Reason: "registration_absent"}
		default:
			return JoinRelationCoverage{Status: JoinCoverageVerified}
		}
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
			membership := SelectProfileMembership(p, idx.OwnedSummaries(p), idx.Registrations, in.TargetNamespaceAllowed)

			if wantKind[JoinMembershipActive] {
				for _, m := range membership.Active {
					if !isValidClusterTarget(m.Ref) || !targetMatchesFilter(normalizeTargetKey(m.Key)) {
						continue
					}
					addRelation(JoinRelation{
						TargetKey:       TargetAPIKey(m.Ref),
						RegistrationUID: m.Registration.UID,
						ProfileUID:      profileUID,
						ProfileRef:      profileRef,
						Membership:      JoinMembershipActive,
						Coverage:        relationCoverageFor(m.Ref, m.Registration, p),
					})
				}
			}
			if wantKind[JoinMembershipRemovalPreview] {
				for _, rp := range membership.RemovalPreviews {
					if !isValidClusterTarget(rp.Ref) || !targetMatchesFilter(normalizeTargetKey(rp.Key)) {
						continue
					}
					addRelation(JoinRelation{
						TargetKey:       TargetAPIKey(rp.Ref),
						RegistrationUID: rp.Registration.UID,
						ProfileUID:      profileUID,
						ProfileRef:      profileRef,
						Membership:      JoinMembershipRemovalPreview,
						Coverage:        relationCoverageFor(rp.Ref, rp.Registration, p),
					})
				}
			}
			if wantKind[JoinMembershipCleanup] {
				for _, cm := range membership.Cleanup {
					if !isValidClusterTarget(cm.Ref) || !targetMatchesFilter(normalizeTargetKey(cm.Key)) {
						continue
					}
					addRelation(JoinRelation{
						TargetKey:       TargetAPIKey(cm.Ref),
						RegistrationUID: cm.Registration.UID,
						ProfileUID:      profileUID,
						ProfileRef:      profileRef,
						Membership:      JoinMembershipCleanup,
						Coverage:        relationCoverageFor(cm.Ref, cm.Registration, p),
					})
				}
			}
		}
	}

	slices.SortFunc(all, compareJoinRelation)

	// orderRevision hashes the complete authorized relation output (including
	// profile ref and per-relation coverage facts whose change requires restart)
	// so hidden writes never shift the revision and visible row changes always do.
	orderParts := make([]string, 0, len(all))
	for _, r := range all {
		orderParts = append(orderParts,
			r.TargetKey+"|"+
				r.RegistrationUID+"|"+
				r.ProfileUID+"|"+
				r.ProfileRef.Kind+"/"+r.ProfileRef.Namespace+"/"+r.ProfileRef.Name+"|"+
				string(r.Membership)+"|"+
				string(r.Coverage.Status)+"|"+
				r.Coverage.Reason,
		)
	}
	orderRevision := "jr:" + shortDigestHex(orderParts...)

	start := 0
	var streamReset bool
	var resetReason JoinResetReason
	if in.Cursor != "" {
		cur, err := DecodePageCursor(in.Cursor, CursorRouteJoinInventory)
		if err != nil {
			return JoinInventory{}, err
		}
		switch {
		case cur.SessionGen != in.SessionGen:
			streamReset = true
			resetReason = JoinResetConnectionChanged
		case cur.AuthDigest != in.AuthDigest:
			streamReset = true
			resetReason = JoinResetAuthChanged
		case cur.Revision != orderRevision || cur.FilterHash != in.InputDigest:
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
	probe.NextCursor = EncodePageCursor(PageCursor{
		Route:      CursorRouteJoinInventory,
		SessionGen: in.SessionGen,
		AuthDigest: in.AuthDigest,
		FilterHash: in.InputDigest,
		Revision:   orderRevision,
		NextIndex:  len(all),
	})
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
		out.NextCursor = EncodePageCursor(PageCursor{
			Route:      CursorRouteJoinInventory,
			SessionGen: in.SessionGen,
			AuthDigest: in.AuthDigest,
			FilterHash: in.InputDigest,
			Revision:   orderRevision,
			NextIndex:  nextIdx,
		})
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
