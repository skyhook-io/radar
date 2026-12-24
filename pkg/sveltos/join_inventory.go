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

// JoinRelationVerificationStatus states whether both summaries and registrations
// were verified read for the relation's target namespace.
type JoinRelationVerificationStatus string

const (
	JoinVerificationVerified   JoinRelationVerificationStatus = "verified"
	JoinVerificationUnverified JoinRelationVerificationStatus = "unverified"
)

type JoinVerificationReason string

const (
	JoinSummariesAndRegistrationsUnreadable JoinVerificationReason = "summaries_and_registrations_unreadable"
	JoinSummariesUnreadable                 JoinVerificationReason = "summaries_unreadable"
	JoinRegistrationsUnreadable             JoinVerificationReason = "registrations_unreadable"
	JoinRegistrationAbsent                  JoinVerificationReason = "registration_absent"
)

// JoinRelationVerification reports per-relation verification coverage.
type JoinRelationVerification struct {
	Status JoinRelationVerificationStatus `json:"status"`
	Reason JoinVerificationReason         `json:"reason,omitempty"`
}

// JoinRelation is one target a profile currently matches.
type JoinRelation struct {
	TargetKey       string                   `json:"targetKey"`
	RegistrationUID string                   `json:"registrationUid,omitempty"`
	ProfileRef      Ref                      `json:"profileRef"`
	Verification    JoinRelationVerification `json:"verification"`
	HealthApplies   bool                     `json:"healthApplies"`
	DeploysLocally  bool                     `json:"deploysLocally"`
	DeploysRemotely bool                     `json:"deploysRemotely"`
	HelmReleases    []HelmTarget             `json:"helmReleases"`
}

// joinHealth reports whether workload health can describe this target, and the
// Helm releases Sveltos manages there. A failed or in-progress delivery still
// applies: the previously deployed workloads keep running. A target without a
// ClusterSummary has had nothing deployed, unless summaries could not be read.
func joinHealth(profile *unstructured.Unstructured, m activeTargetMember, summariesCovered bool) (bool, []HelmTarget) {
	releases := []HelmTarget{}
	summary := m.Summary
	if nestedString(profile.Object, "spec", "syncMode") == "DryRun" || profile.GetDeletionTimestamp() != nil {
		return false, releases
	}
	if summary == nil {
		return !summariesCovered, releases
	}
	if SummarySyncMode(summary) == "DryRun" || isSummaryCleaning(summary) || summaryPredatesRegistration(m.Registration.Object, summary) {
		return false, releases
	}
	for _, r := range readRawHelmReleases(summary) {
		// Pull mode can record a values hash and version during staging.
		installed := r.appliedContentHash != "" || (r.stagedContentHash == "" && (r.chartVersion != "" || r.valuesHash != ""))
		if installed && r.status == "Managing" && helmReleaseNamespaceRe.MatchString(r.releaseNamespace) && helmReleaseNameRe.MatchString(r.releaseName) {
			releases = append(releases, HelmTarget{ReleaseNamespace: r.releaseNamespace, ReleaseName: r.releaseName})
		}
	}
	slices.SortFunc(releases, func(a, b HelmTarget) int {
		return cmp.Or(cmp.Compare(a.ReleaseNamespace, b.ReleaseNamespace), cmp.Compare(a.ReleaseName, b.ReleaseName))
	})
	return true, slices.Compact(releases)
}

func specDeploymentScopes(spec map[string]any) (local, remote bool) {
	remote = len(nestedSlice(spec, "helmCharts")) > 0
	for _, field := range []string{"policyRefs", "kustomizationRefs"} {
		for _, raw := range nestedSlice(spec, field) {
			if ref, ok := raw.(map[string]any); ok {
				if nestedString(ref, "deploymentType") == "Local" {
					local = true
				} else {
					remote = true
				}
			}
		}
	}
	return local, remote
}

// JoinInventoryInput feeds BuildJoinInventory.
type JoinInventoryInput struct {
	SessionGen             string
	InputDigest            string
	Cursor                 string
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
	Coverage               map[string]*resourceapi.Coverage
}

// JoinInventory is the wire response for GET /api/sveltos/join-inventory.
type JoinInventory struct {
	SessionGen      string             `json:"sessionGen,omitempty"`
	InventoryDigest string             `json:"inventoryDigest,omitempty"`
	Relations       Page[JoinRelation] `json:"relations"`

	Coverage map[string]*resourceapi.Coverage `json:"coverage"`
}

// BuildJoinInventory constructs one deterministic, cursor-bound page of
// authorized profile↔target membership relations independent of
// ClusterConfiguration / applied-evidence grants.
func BuildJoinInventory(in JoinInventoryInput) (JoinInventory, error) {
	return buildJoinInventory(in, DefaultJoinInventoryLimit)
}

func buildJoinInventory(in JoinInventoryInput, limit int) (JoinInventory, error) {
	coverage := in.Coverage
	if coverage == nil {
		coverage = map[string]*resourceapi.Coverage{}
	}

	budget := in.ByteBudget
	if budget <= 0 {
		budget = MaxJoinInventoryPageBytes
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

	idx := newEvidenceIndex(in.Summaries, nil, nil, indexRegistrations(in.SveltosClusters, in.CAPIClusters))

	var all []JoinRelation

	relationVerificationFor := func(ref Ref, resolved resolvedRegistration, profile *unstructured.Unstructured) JoinRelationVerification {
		sumOK := summaryCoversCandidateNamespace(profile, ref.Namespace, in.SummariesRead)
		regOK := false
		if ref.Kind == "Cluster" {
			regOK = in.CAPIClustersRead.coversNamespace(ref.Namespace)
		} else {
			regOK = in.SveltosClustersRead.coversNamespace(ref.Namespace)
		}
		switch {
		case !sumOK && !regOK:
			return JoinRelationVerification{Status: JoinVerificationUnverified, Reason: JoinSummariesAndRegistrationsUnreadable}
		case !sumOK:
			return JoinRelationVerification{Status: JoinVerificationUnverified, Reason: JoinSummariesUnreadable}
		case !regOK:
			return JoinRelationVerification{Status: JoinVerificationUnverified, Reason: JoinRegistrationsUnreadable}
		case resolved.Object == nil:
			return JoinRelationVerification{Status: JoinVerificationUnverified, Reason: JoinRegistrationAbsent}
		default:
			return JoinRelationVerification{Status: JoinVerificationVerified}
		}
	}

	for _, list := range [][]*unstructured.Unstructured{in.ClusterProfiles, in.Profiles} {
		for _, p := range list {
			if !isProfileObject(p) {
				continue
			}
			profileRef := Ref{
				Group:     ConfigGroup,
				Kind:      p.GetKind(),
				Namespace: p.GetNamespace(),
				Name:      p.GetName(),
				UID:       string(p.GetUID()),
			}
			membership := selectProfileMembership(p, idx.ownedSummaries(p), idx.Registrations, in.TargetNamespaceAllowed)

			local, remote := specDeploymentScopes(nestedMap(p.Object, "spec"))
			for _, m := range membership.Active {
				if !isValidClusterTarget(m.Ref) || !targetMatchesFilter(normalizeTargetKey(m.Key)) {
					continue
				}
				summariesCovered := summaryCoversCandidateNamespace(p, m.Ref.Namespace, in.SummariesRead)
				applies, releases := joinHealth(p, m, summariesCovered)
				deploysLocally, deploysRemotely := local, remote
				if m.Summary != nil {
					summaryLocal, summaryRemote := specDeploymentScopes(nestedMap(m.Summary.Object, "spec", "clusterProfileSpec"))
					deploysLocally = deploysLocally || summaryLocal
					deploysRemotely = deploysRemotely || summaryRemote || len(nestedSlice(m.Summary.Object, "status", "helmReleaseSummaries")) > 0
				} else if !summariesCovered {
					deploysRemotely = true
				}
				all = append(all, JoinRelation{
					TargetKey:       TargetKeyAPIString(m.Ref.Key()),
					RegistrationUID: m.Registration.UID,
					ProfileRef:      profileRef,
					Verification:    relationVerificationFor(m.Ref, m.Registration, p),
					HealthApplies:   applies,
					DeploysLocally:  deploysLocally,
					DeploysRemotely: deploysRemotely,
					HelmReleases:    releases,
				})
			}
		}
	}

	slices.SortFunc(all, compareJoinRelation)

	start := 0
	if in.Cursor != "" {
		cur, err := decodePageCursor(in.Cursor, cursorRouteJoinInventory)
		if err != nil {
			return JoinInventory{}, err
		}
		if cur.FilterHash == in.InputDigest {
			start = seekAfterKey(all, cur.LastKey, joinRelationSeekKey)
		}
	}

	out := JoinInventory{
		SessionGen:      in.SessionGen,
		InventoryDigest: computeJoinInventoryDigest(all, coverage),
		Relations:       Page[JoinRelation]{Items: []JoinRelation{}, Total: len(all)},
		Coverage:        coverage,
	}

	probe := out

	probe.Relations.NextCursor = encodePageCursor(pageCursor{
		Route:      cursorRouteJoinInventory,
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

	out.Relations.Items = packed
	nextIdx := start + len(packed)
	if nextIdx < len(all) && len(packed) > 0 {

		out.Relations.NextCursor = encodePageCursor(pageCursor{
			Route:      cursorRouteJoinInventory,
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
		r.ProfileRef.UID + "\x00" +
		r.ProfileRef.Kind + "\x00" +
		r.ProfileRef.Namespace + "\x00" +
		r.ProfileRef.Name
}

func computeJoinInventoryDigest(all []JoinRelation, coverage map[string]*resourceapi.Coverage) string {
	h := sha256.New()
	_, _ = fmt.Fprintf(h, "n=%d\n", len(all))
	for _, r := range all {
		_, _ = fmt.Fprintf(h, "%s\x00%s\x00%s\x00%t\x00%t\x00%t\n", joinRelationSeekKey(r), r.Verification.Status, r.Verification.Reason, r.HealthApplies, r.DeploysLocally, r.DeploysRemotely)
		for _, release := range r.HelmReleases {
			_, _ = fmt.Fprintf(h, "%s/%s\n", release.ReleaseNamespace, release.ReleaseName)
		}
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
		cmp.Compare(a.ProfileRef.UID, b.ProfileRef.UID),
		cmp.Compare(a.ProfileRef.Kind, b.ProfileRef.Kind),
		cmp.Compare(a.ProfileRef.Namespace, b.ProfileRef.Namespace),
		cmp.Compare(a.ProfileRef.Name, b.ProfileRef.Name),
	)
}
