package sveltos

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"

	"github.com/skyhook-io/radar/pkg/resourceapi"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// JoinMembership classifies one profile↔target relation in POST /api/sveltos/join-inventory.
type JoinMembership string

const (
	JoinMembershipActive         JoinMembership = "active"
	JoinMembershipCleanup        JoinMembership = "cleanup"
	JoinMembershipRemovalPreview JoinMembership = "removalPreview"
)

// JoinRelationVerificationStatus states whether both summaries and registrations
// were verified read (and UID-compatible) for the relation's target namespace.
type JoinRelationVerificationStatus string

const (
	JoinVerificationVerified   JoinRelationVerificationStatus = "verified"
	JoinVerificationUnverified JoinRelationVerificationStatus = "unverified"
)

// JoinRelationVerification reports per-relation verification coverage.
type JoinRelationVerification struct {
	Status JoinRelationVerificationStatus `json:"status"`
	Reason string                         `json:"reason,omitempty"`
}

// JoinProfileRef identifies the profile side of a join-inventory relation.
type JoinProfileRef struct {
	Kind      string `json:"kind"`
	Namespace string `json:"namespace"`
	Name      string `json:"name"`
}

// JoinRelation is one deterministic profile↔target relation row.
type JoinRelation struct {
	TargetKey       string                   `json:"targetKey"`
	RegistrationUID string                   `json:"registrationUid,omitempty"`
	ProfileUID      string                   `json:"profileUid"`
	ProfileRef      JoinProfileRef           `json:"profileRef"`
	Membership      JoinMembership           `json:"membership"`
	Verification    JoinRelationVerification `json:"verification"`
}

// JoinInventoryInput feeds BuildJoinInventory.
type JoinInventoryInput struct {
	Context                string
	SessionGen             string
	InputDigest            string
	Cursor                 string
	Limit                  int
	ByteBudget             int
	ClusterProfiles        []*unstructured.Unstructured
	Profiles               []*unstructured.Unstructured
	Summaries              []*unstructured.Unstructured
	SveltosClusters        []*unstructured.Unstructured
	CAPIClusters           []*unstructured.Unstructured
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
	Context         string                           `json:"context"`
	SessionGen      string                           `json:"sessionGen,omitempty"`
	InventoryDigest string                           `json:"inventoryDigest,omitempty"`
	Relations       []JoinRelation                   `json:"relations"`
	HasMore         bool                             `json:"hasMore"`
	NextCursor      string                           `json:"nextCursor,omitempty"`
	Coverage        map[string]*resourceapi.Coverage `json:"coverage"`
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
			if rel.Verification.Status == JoinVerificationUnverified && all[existingIdx].Verification.Status == JoinVerificationVerified {
				all[existingIdx].Verification = rel.Verification
			}
			return
		}
		seen[dk] = len(all)
		all = append(all, rel)
	}

	relationVerificationFor := func(ref ClusterRef, resolved ResolvedRegistration, profile *unstructured.Unstructured) JoinRelationVerification {
		if resolved.UIDMismatch {
			return JoinRelationVerification{Status: JoinVerificationUnverified, Reason: "registration_uid_mismatch"}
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
			return JoinRelationVerification{Status: JoinVerificationUnverified, Reason: "summaries_and_registrations_unreadable"}
		case !sumOK:
			return JoinRelationVerification{Status: JoinVerificationUnverified, Reason: "summaries_unreadable"}
		case !regOK:
			return JoinRelationVerification{Status: JoinVerificationUnverified, Reason: "registrations_unreadable"}
		case resolved.Object == nil:
			return JoinRelationVerification{Status: JoinVerificationUnverified, Reason: "registration_absent"}
		default:
			return JoinRelationVerification{Status: JoinVerificationVerified}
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
						Verification:    relationVerificationFor(m.Ref, m.Registration, p),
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
						Verification:    relationVerificationFor(rp.Ref, rp.Registration, p),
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
						Verification:    relationVerificationFor(cm.Ref, cm.Registration, p),
					})
				}
			}
		}
	}

	slices.SortFunc(all, compareJoinRelation)

	start := 0
	if in.Cursor != "" {
		cur, err := DecodePageCursor(in.Cursor, CursorRouteJoinInventory)
		if err != nil {
			return JoinInventory{}, err
		}
		if cur.FilterHash == in.InputDigest {
			start = seekAfterKey(all, cur.LastKey, joinRelationSeekKey)
		}
	}

	out := JoinInventory{
		Context:         in.Context,
		SessionGen:      in.SessionGen,
		InventoryDigest: computeJoinInventoryDigest(all, coverage),
		Relations:       []JoinRelation{},
		Coverage:        coverage,
	}

	probe := out
	probe.HasMore = true
	probe.NextCursor = EncodePageCursor(PageCursor{
		Route:      CursorRouteJoinInventory,
		FilterHash: in.InputDigest,
		LastKey:    longestSeekKey(all[start:min(start+limit, len(all))], joinRelationSeekKey),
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
	if nextIdx < len(all) && len(packed) > 0 {
		out.HasMore = true
		out.NextCursor = EncodePageCursor(PageCursor{
			Route:      CursorRouteJoinInventory,
			FilterHash: in.InputDigest,
			LastKey:    joinRelationSeekKey(packed[len(packed)-1]),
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

func joinRelationSeekKey(r JoinRelation) string {
	return r.TargetKey + "\x00" +
		r.RegistrationUID + "\x00" +
		r.ProfileUID + "\x00" +
		string(r.Membership) + "\x00" +
		r.ProfileRef.Kind + "\x00" +
		r.ProfileRef.Namespace + "\x00" +
		r.ProfileRef.Name
}

func computeJoinInventoryDigest(all []JoinRelation, coverage map[string]*resourceapi.Coverage) string {
	h := sha256.New()
	_, _ = fmt.Fprintf(h, "n=%d\n", len(all))
	for _, r := range all {
		_, _ = fmt.Fprintf(h, "%s\x00%s\x00%s\n", joinRelationSeekKey(r), r.Verification.Status, r.Verification.Reason)
	}
	if len(coverage) > 0 {
		keys := make([]string, 0, len(coverage))
		for k := range coverage {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		for _, k := range keys {
			c := coverage[k]
			if c == nil {
				continue
			}
			_, _ = fmt.Fprintf(h, "cov=%s:%s:%d:%d\n", k, c.Status, len(c.Gaps), len(c.NarrowedBy))
		}
	}
	return "ji:" + hex.EncodeToString(h.Sum(nil))[:16]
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
