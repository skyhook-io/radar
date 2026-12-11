package sveltos

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"

	"github.com/skyhook-io/radar/pkg/readreason"
	"github.com/skyhook-io/radar/pkg/resourceapi"
	"github.com/skyhook-io/radar/pkg/resourceid"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

const (
	MaxAppliedBatchTargets       = 250
	MaxAppliedBatchPairs         = 1000
	DefaultAppliedBatchLimit     = 100
	MaxAppliedBatchLimit         = 250
	MaxAppliedBatchRequestBytes  = 256 << 10
	MaxAppliedBatchResponseBytes = 1 << 20
)

type OwnerBinding string

const (
	OwnerBindingBound      OwnerBinding = "bound"
	OwnerBindingUnverified OwnerBinding = "unverified"
	OwnerBindingMismatch   OwnerBinding = "mismatch"
)

type AppliedPairClipping string

const (
	AppliedPairTruncated AppliedPairClipping = "pair_truncated"
	AppliedItemTooLarge  AppliedPairClipping = "item_too_large"
)

type AppliedPairEvidenceLimitation string

const (
	AppliedRegistrationAbsent      AppliedPairEvidenceLimitation = "registration_absent"
	AppliedPredatesRegistration    AppliedPairEvidenceLimitation = "applied_predates_registration"
	AppliedStorageNamespaceMissing AppliedPairEvidenceLimitation = "storage_namespace_missing"
)

type AppliedPairCoverage struct {
	Status              resourceapi.CoverageStatus      `json:"status"`
	ReadGaps            map[string]readreason.Code      `json:"readGaps,omitempty"`
	EvidenceLimitations []AppliedPairEvidenceLimitation `json:"evidenceLimitations,omitempty"`
	Clipping            AppliedPairClipping             `json:"clipping,omitempty"`
}

type AppliedProfileRef struct {
	Group     string `json:"group"`
	Kind      string `json:"kind"`
	Namespace string `json:"namespace"`
	Name      string `json:"name"`
	UID       string `json:"uid,omitempty"`
}

type AppliedBatchResource struct {
	Ref             resourceid.Ref `json:"ref"`
	DeploymentType  string         `json:"deploymentType"`
	LastAppliedTime string         `json:"lastAppliedTime,omitempty"`
}

type AppliedBatchChart struct {
	StorageNamespace        string `json:"storageNamespace,omitempty"`
	StorageNamespaceMissing bool   `json:"storageNamespaceMissing,omitempty"`
	ReleaseName             string `json:"releaseName"`
	ChartVersion            string `json:"chartVersion,omitempty"`
	LastAppliedTime         string `json:"lastAppliedTime,omitempty"`
}

type AppliedBatchItem struct {
	Target            ClusterRef             `json:"target"`
	Profile           AppliedProfileRef      `json:"profile"`
	EvidenceRevision  string                 `json:"evidenceRevision,omitempty"`
	OwnerBinding      OwnerBinding           `json:"ownerBinding"`
	HealthEligibility HealthEligibility      `json:"healthEligibility"`
	Historical        bool                   `json:"historical,omitempty"`
	AppliedState      AppliedState           `json:"appliedState"`
	UnavailableCode   readreason.Code        `json:"unavailableCode,omitempty"`
	Coverage          AppliedPairCoverage    `json:"coverage"`
	LastApplied       string                 `json:"lastApplied,omitempty"`
	Resources         []AppliedBatchResource `json:"resources,omitempty"`
	Charts            []AppliedBatchChart    `json:"charts,omitempty"`
	ResourcesTotal    int                    `json:"resourcesTotal,omitempty"`
	ChartsTotal       int                    `json:"chartsTotal,omitempty"`
}

type AppliedBatchPairRequest struct {
	Target    TargetKey
	TargetUID string
	Profile   AppliedProfileRef
}

func AppliedPairKey(req AppliedBatchPairRequest) string {
	t := normalizeTargetKey(req.Target)
	ns := req.Profile.Namespace
	if req.Profile.Kind == "ClusterProfile" {
		ns = ""
	}
	return t.Namespace + "\x00" + t.Name + "\x00" + t.Kind + "\x00" +
		req.Profile.Kind + "\x00" + ns + "\x00" + req.Profile.Name + "\x00" +
		req.Profile.UID + "\x00" + req.TargetUID
}

type AppliedBatchInput struct {
	Pairs []AppliedBatchPairRequest

	ClusterProfiles        []*unstructured.Unstructured
	ClusterProfilesRead    ScopeRead
	Profiles               []*unstructured.Unstructured
	ProfilesRead           ScopeRead
	Summaries              []*unstructured.Unstructured
	SummariesRead          ScopeRead
	SveltosClusters        []*unstructured.Unstructured
	SveltosClustersRead    ScopeRead
	CAPIClusters           []*unstructured.Unstructured
	CAPIClustersRead       ScopeRead
	Configurations         []*unstructured.Unstructured
	ConfigurationsRead     ScopeRead
	ConfigurationsCoverage *resourceapi.Coverage
	TargetNamespaceAllowed func(ns string) bool
	PairLimit              int
	ByteBudget             int
	AfterPairKey           string
}

type AppliedBatchResult struct {
	Items       []AppliedBatchItem
	ItemKeys    []string
	HasMore     bool
	LastPairKey string
}

type appliedProfileKey struct{ kind, namespace, name string }

type indexedConfig struct {
	obj    *unstructured.Unstructured
	uid    string
	groups map[appliedProfileKey]parsedAppliedGroup
}

type appliedIndex struct {
	configs       map[TargetKey]indexedConfig
	regs          map[TargetKey]*unstructured.Unstructured
	profiles      map[appliedProfileKey]*unstructured.Unstructured
	evIdx         *EvidenceIndex
	summaries     map[string]map[TargetKey]*unstructured.Unstructured
	memberships   map[appliedProfileKey]ProfileMembership
	targetAllowed func(ns string) bool
}

type pairEvidence struct {
	liveReg, profile, summary                     *unstructured.Unstructured
	cfg                                           *unstructured.Unstructured
	regCovered, regVerified, regMismatch          bool
	profCovered, profUIDVerified, profUIDMismatch bool
	sumCovered, cfgCovered, groupFound            bool
	removalPreview                                bool
	unmatchedCleanup, cleaning                    bool
	summaryPredatesReg, appliedPredatesReg        bool
	cfgUID                                        string
	pg                                            parsedAppliedGroup
}

type resolvedAppliedPair struct {
	key       string
	item      AppliedBatchItem
	resources []AppliedBatchResource
	charts    []AppliedBatchChart
}

// ResolveAppliedBatch indexes ClusterConfigurations once and projects whole
// (target, profile) pairs within item and byte budgets.
func ResolveAppliedBatch(in AppliedBatchInput) AppliedBatchResult {
	clamp := func(v, def, hi int) int {
		if v <= 0 {
			return def
		}
		return min(v, hi)
	}
	pairLimit := clamp(in.PairLimit, DefaultAppliedBatchLimit, MaxAppliedBatchLimit)
	byteBudget := in.ByteBudget
	if byteBudget <= 0 {
		byteBudget = MaxAppliedBatchResponseBytes - (8 << 10)
	}

	pairs := canonicalAppliedPairs(in.Pairs)
	if len(pairs) == 0 {
		return AppliedBatchResult{Items: []AppliedBatchItem{}}
	}

	idx := buildAppliedIndex(pairs, in)

	startIdx := 0
	if in.AfterPairKey != "" {
		startIdx = seekAfterKey(pairs, in.AfterPairKey, AppliedPairKey)
	}

	out := AppliedBatchResult{
		Items:    make([]AppliedBatchItem, 0, min(pairLimit, max(0, len(pairs)-startIdx))),
		ItemKeys: make([]string, 0, min(pairLimit, max(0, len(pairs)-startIdx))),
	}
	usedBytes := 2 // JSON array brackets "[]"
	for i := startIdx; i < len(pairs); i++ {
		if len(out.Items) >= pairLimit {
			out.HasMore = true
			break
		}
		rp := resolveSingleAppliedPair(pairs[i], in, &idx)
		comma := 0
		if len(out.Items) > 0 {
			comma = 1
		}
		remaining := byteBudget - usedBytes - comma
		item, itemBytes, fits := packAppliedPair(rp, remaining, len(out.Items) == 0)
		if !fits {
			if len(out.Items) > 0 {
				out.HasMore = true
				break
			}
			ov := rp.item
			ov.Resources, ov.Charts = nil, nil
			ov.Coverage = clipAppliedPairCoverage(ov.Coverage, AppliedItemTooLarge)
			if raw, _ := json.Marshal(ov); len(raw) <= remaining {
				out.Items = append(out.Items, ov)
				out.ItemKeys = append(out.ItemKeys, rp.key)
				out.LastPairKey = rp.key
			}
			if i+1 < len(pairs) {
				out.HasMore = true
				out.LastPairKey = rp.key
			}
			break
		}
		out.Items = append(out.Items, item)
		out.ItemKeys = append(out.ItemKeys, rp.key)
		out.LastPairKey = rp.key
		usedBytes += comma + itemBytes
	}
	return out
}

func clipAppliedPairCoverage(cov AppliedPairCoverage, clipping AppliedPairClipping) AppliedPairCoverage {
	cov.Status = resourceapi.CoveragePartial
	cov.Clipping = clipping
	return cov
}

func packAppliedPair(
	rp resolvedAppliedPair, remainingBytes int, isFirst bool,
) (AppliedBatchItem, int, bool) {
	resCount, chartCount := len(rp.resources), len(rp.charts)
	resSlice := rp.resources
	chartSlice := rp.charts

	trySlice := func(r []AppliedBatchResource, c []AppliedBatchChart) (AppliedBatchItem, int, bool) {
		truncated := len(r) < resCount || len(c) < chartCount
		cand := rp.item
		if cand.AppliedState == AppliedStateRecorded {
			if r == nil {
				r = []AppliedBatchResource{}
			}
			if c == nil {
				c = []AppliedBatchChart{}
			}
			cand.Resources, cand.Charts, cand.ResourcesTotal, cand.ChartsTotal = r, c, resCount, chartCount
		}
		if truncated {
			cand.Coverage = clipAppliedPairCoverage(cand.Coverage, AppliedPairTruncated)
		}
		raw, _ := json.Marshal(cand)
		if len(raw) <= remainingBytes {
			return cand, len(raw), true
		}
		return AppliedBatchItem{}, len(raw), false
	}

	if cand, sz, ok := trySlice(resSlice, chartSlice); ok {
		return cand, sz, true
	}
	if !isFirst {
		return AppliedBatchItem{}, 0, false
	}
	minCharts := 0
	if len(resSlice) == 0 && len(chartSlice) > 0 {
		minCharts = 1
	}
	for len(chartSlice) > minCharts {
		chartSlice = chartSlice[:max(len(chartSlice)/2, minCharts)]
		if cand, sz, ok := trySlice(resSlice, chartSlice); ok {
			return cand, sz, true
		}
	}
	for len(resSlice) > 1 {
		resSlice = resSlice[:max(len(resSlice)/2, 1)]
		if cand, sz, ok := trySlice(resSlice, nil); ok {
			return cand, sz, true
		}
	}
	return AppliedBatchItem{}, 0, false
}

func canonicalAppliedPairs(raw []AppliedBatchPairRequest) []AppliedBatchPairRequest {
	out := make([]AppliedBatchPairRequest, 0, len(raw))
	seen := make(map[string]bool, len(raw))
	for _, p := range raw {
		p.Target = normalizeTargetKey(p.Target)
		if p.Profile.Group == "" {
			p.Profile.Group = ConfigGroup
		}
		if p.Profile.Kind == "ClusterProfile" {
			p.Profile.Namespace = ""
		}
		k := AppliedPairKey(p)
		if !seen[k] {
			seen[k] = true
			out = append(out, p)
		}
	}
	slices.SortFunc(out, func(a, b AppliedBatchPairRequest) int {
		return cmp.Or(
			cmp.Compare(a.Target.Namespace, b.Target.Namespace),
			cmp.Compare(a.Target.Name, b.Target.Name),
			cmp.Compare(a.Target.Kind, b.Target.Kind),
			cmp.Compare(a.Profile.Kind, b.Profile.Kind),
			cmp.Compare(a.Profile.Namespace, b.Profile.Namespace),
			cmp.Compare(a.Profile.Name, b.Profile.Name),
			cmp.Compare(a.Profile.UID, b.Profile.UID),
			cmp.Compare(a.TargetUID, b.TargetUID),
		)
	})
	return out
}

func buildAppliedIndex(pairs []AppliedBatchPairRequest, in AppliedBatchInput) appliedIndex {
	wanted := make(map[TargetKey]bool, len(pairs))
	for _, p := range pairs {
		wanted[p.Target] = true
	}
	evIdx := NewEvidenceIndex(in.Summaries, nil, in.Configurations, in.SveltosClusters, in.CAPIClusters)

	configs := make(map[TargetKey]indexedConfig, len(wanted))
	for tk, cfg := range evIdx.ConfigsByTarget {
		if !wanted[tk] || cfg == nil {
			continue
		}
		parsed := parseConfigAppliedGroups(cfg)
		groups := make(map[appliedProfileKey]parsedAppliedGroup, len(parsed))
		for _, pg := range parsed {
			groups[appliedProfileKey{pg.group.Kind, pg.group.Namespace, pg.group.Name}] = pg
		}
		configs[tk] = indexedConfig{obj: cfg, uid: string(cfg.GetUID()), groups: groups}
	}

	profiles := make(map[appliedProfileKey]*unstructured.Unstructured, len(in.ClusterProfiles)+len(in.Profiles))
	for _, p := range in.ClusterProfiles {
		if isProfileObject(p) && p.GetKind() == "ClusterProfile" {
			profiles[appliedProfileKey{"ClusterProfile", "", p.GetName()}] = p
		}
	}
	for _, p := range in.Profiles {
		if isProfileObject(p) && p.GetKind() == "Profile" {
			profiles[appliedProfileKey{"Profile", p.GetNamespace(), p.GetName()}] = p
		}
	}

	summaries := make(map[string]map[TargetKey]*unstructured.Unstructured, len(evIdx.SummariesByOwner))
	for ownerUID, owned := range evIdx.SummariesByOwner {
		for _, s := range owned {
			ref, ok := SummaryTarget(s)
			if !ok {
				continue
			}
			tk := normalizeTargetKey(ref.Key())
			if summaries[ownerUID] == nil {
				summaries[ownerUID] = make(map[TargetKey]*unstructured.Unstructured)
			}
			if cur := summaries[ownerUID][tk]; cur == nil || compareSummaryPreference(s, cur) < 0 {
				summaries[ownerUID][tk] = s
			}
		}
	}
	return appliedIndex{
		configs:       configs,
		regs:          evIdx.Registrations,
		profiles:      profiles,
		evIdx:         evIdx,
		summaries:     summaries,
		memberships:   make(map[appliedProfileKey]ProfileMembership),
		targetAllowed: in.TargetNamespaceAllowed,
	}
}

func (idx *appliedIndex) membershipFor(pk appliedProfileKey, profile *unstructured.Unstructured) ProfileMembership {
	if m, ok := idx.memberships[pk]; ok {
		return m
	}
	m := SelectProfileMembership(profile, idx.evIdx.OwnedSummaries(profile), idx.regs, idx.targetAllowed)
	idx.memberships[pk] = m
	return m
}

func lookupPairEvidence(req AppliedBatchPairRequest, in AppliedBatchInput, idx *appliedIndex) pairEvidence {
	var ev pairEvidence
	tk := req.Target
	regRead := in.SveltosClustersRead
	if tk.Kind == "Cluster" {
		regRead = in.CAPIClustersRead
	}
	ev.regCovered = regRead.coversNamespace(tk.Namespace)
	ev.liveReg = idx.regs[tk]
	if ev.regCovered && ev.liveReg != nil && req.TargetUID != "" {
		if liveUID := string(ev.liveReg.GetUID()); liveUID != "" {
			ev.regVerified, ev.regMismatch = liveUID == req.TargetUID, liveUID != req.TargetUID
		}
	}

	if req.Profile.Kind == "ClusterProfile" {
		ev.profCovered = in.ClusterProfilesRead.ClusterComplete || in.ClusterProfilesRead.Complete || (in.ClusterProfilesRead.Covers == nil && len(in.ClusterProfiles) > 0)
	} else {
		ev.profCovered = in.ProfilesRead.coversNamespace(req.Profile.Namespace)
	}
	pk := appliedProfileKey{req.Profile.Kind, req.Profile.Namespace, req.Profile.Name}
	if ev.profile = idx.profiles[pk]; ev.profile != nil {
		ev.profCovered = true
		if liveUID := string(ev.profile.GetUID()); req.Profile.UID != "" && liveUID != "" {
			ev.profUIDVerified, ev.profUIDMismatch = liveUID == req.Profile.UID, liveUID != req.Profile.UID
		}
	}

	ev.sumCovered = in.SummariesRead.coversNamespace(tk.Namespace)
	targetVisible := idx.targetAllowed == nil || idx.targetAllowed(tk.Namespace)
	if ev.profile != nil && !ev.profUIDMismatch {
		mem := idx.membershipFor(pk, ev.profile)
		checkMemberReg := func(resolved ResolvedRegistration) {
			if resolved.UIDMismatch {
				ev.regMismatch = true
				ev.regVerified = false
			}
			if req.TargetUID != "" && resolved.RecordedUID != "" && req.TargetUID != resolved.RecordedUID {
				ev.regMismatch = true
				ev.regVerified = false
			}
		}
		foundMember := false
		for _, m := range mem.Active {
			if normalizeTargetKey(m.Key) == tk {
				checkMemberReg(m.Registration)
				ev.summary = m.Summary
				foundMember = true
				break
			}
		}
		if !foundMember {
			for _, rp := range mem.RemovalPreviews {
				if normalizeTargetKey(rp.Key) == tk {
					checkMemberReg(rp.Registration)
					ev.summary = rp.Summary
					ev.removalPreview = true
					foundMember = true
					break
				}
			}
		}
		if !foundMember {
			for _, cm := range mem.Cleanup {
				if normalizeTargetKey(cm.Key) == tk {
					checkMemberReg(cm.Registration)
					if ev.summary == nil || compareSummaryPreference(cm.Summary, ev.summary) < 0 {
						ev.summary = cm.Summary
					}
					if cm.Unmatched {
						ev.unmatchedCleanup = true
					}
					if cm.Cleaning {
						ev.cleaning = true
					}
					foundMember = true
					break
				}
			}
		}
		if !foundMember && targetVisible {
			targetsNotEvaluated := IsPaused(ev.profile) && !hasNonNilField(ev.profile.Object, "status", "matchingClusters")
			if !targetsNotEvaluated {
				ev.unmatchedCleanup = true
			}
		}
	} else if targetVisible {
		sumUID := req.Profile.UID
		if sumUID == "" && ev.profile != nil {
			sumUID = string(ev.profile.GetUID())
		}
		if sumUID != "" {
			if s := idx.summaries[sumUID][tk]; s != nil && (req.Profile.Kind != "Profile" || s.GetNamespace() == req.Profile.Namespace) {
				ev.summary = s
			}
		}
	}

	if !ev.regMismatch && ev.liveReg != nil && ev.summary != nil {
		ev.summaryPredatesReg = SummaryPredatesRegistration(ev.liveReg, ev.summary)
	}

	if ev.cfgCovered = in.ConfigurationsRead.coversNamespace(tk.Namespace); ev.cfgCovered {
		cfg := idx.configs[tk]
		ev.cfg = cfg.obj
		ev.cfgUID = cfg.uid
		ev.pg, ev.groupFound = cfg.groups[pk]
		if ev.groupFound {
			ev.appliedPredatesReg = AppliedGroupPredatesRegistration(ev.liveReg, ev.cfg, ev.summary, ev.pg.group)
		}
	}
	return ev
}

func resolveSingleAppliedPair(req AppliedBatchPairRequest, in AppliedBatchInput, idx *appliedIndex) resolvedAppliedPair {
	tk := req.Target
	ev := lookupPairEvidence(req, in, idx)

	targetRef := ClusterRef{Group: tk.Group, Kind: tk.Kind, Namespace: tk.Namespace, Name: tk.Name, UID: req.TargetUID}
	if targetRef.UID == "" && ev.liveReg != nil {
		targetRef.UID = string(ev.liveReg.GetUID())
	}
	profileRef := AppliedProfileRef{Group: ConfigGroup, Kind: req.Profile.Kind, Namespace: req.Profile.Namespace, Name: req.Profile.Name, UID: req.Profile.UID}
	if profileRef.UID == "" && ev.profile != nil {
		profileRef.UID = string(ev.profile.GetUID())
	}

	item := AppliedBatchItem{Target: targetRef, Profile: profileRef}
	addReadGap := func(kind string, code readreason.Code) {
		if item.Coverage.ReadGaps == nil {
			item.Coverage.ReadGaps = make(map[string]readreason.Code)
		}
		item.Coverage.ReadGaps[kind] = code
	}
	var resources []AppliedBatchResource
	var charts []AppliedBatchChart

	switch {
	case !ev.cfgCovered:
		code := in.ConfigurationsRead.gapCodeFor(tk.Namespace, in.ConfigurationsCoverage)
		item.AppliedState, item.UnavailableCode, item.OwnerBinding = AppliedStateUnavailable, code, OwnerBindingUnverified
		addReadGap("clusterconfigurations", code)
	case ev.regMismatch || ev.profUIDMismatch:
		item.AppliedState, item.OwnerBinding = AppliedStateOwnerMismatch, OwnerBindingMismatch
	case !ev.groupFound:
		item.AppliedState, item.OwnerBinding = AppliedStateNoProfileGroup, OwnerBindingUnverified
		if ev.regVerified && ev.profUIDVerified {
			item.OwnerBinding = OwnerBindingBound
		}
	default:
		if grpBinding := matchConfigGroupOwner(ev.pg, req.Profile.UID); grpBinding == OwnerBindingMismatch {
			item.AppliedState, item.OwnerBinding = AppliedStateOwnerMismatch, OwnerBindingMismatch
		} else {
			item.AppliedState, item.OwnerBinding = AppliedStateRecorded, OwnerBindingUnverified
			if grpBinding == OwnerBindingBound && ev.regVerified && !ev.appliedPredatesReg {
				item.OwnerBinding = OwnerBindingBound
			}
			if ev.appliedPredatesReg {
				item.Coverage.EvidenceLimitations = append(item.Coverage.EvidenceLimitations, AppliedPredatesRegistration)
			}
			var missingStorageNS bool
			resources, charts, missingStorageNS = projectAppliedBatchGroup(ev.pg.group)
			if missingStorageNS {
				item.Coverage.EvidenceLimitations = append(item.Coverage.EvidenceLimitations, AppliedStorageNamespaceMissing)
			}
		}
	}

	if item.AppliedState != AppliedStateOwnerMismatch {
		if !ev.regCovered {
			if tk.Kind == "SveltosCluster" {
				addReadGap("sveltosclusters", in.SveltosClustersRead.gapCodeFor(tk.Namespace, nil))
			} else {
				addReadGap("clusters", in.CAPIClustersRead.gapCodeFor(tk.Namespace, nil))
			}
		} else if ev.liveReg == nil {
			item.Coverage.EvidenceLimitations = append(item.Coverage.EvidenceLimitations, AppliedRegistrationAbsent)
		}
		if !ev.sumCovered {
			addReadGap("clustersummaries", in.SummariesRead.gapCodeFor(tk.Namespace, nil))
		}
		if !ev.profCovered {
			if req.Profile.Kind == "ClusterProfile" {
				addReadGap("clusterprofiles", in.ClusterProfilesRead.gapCodeFor("", nil))
			} else {
				addReadGap("profiles", in.ProfilesRead.gapCodeFor(req.Profile.Namespace, nil))
			}
		}
	}

	historical := ev.appliedPredatesReg || ev.summaryPredatesReg
	item.Historical = historical
	item.HealthEligibility = TargetHealthEligibility(HealthEligibilityInput{
		Profile:            ev.profile,
		Summary:            ev.summary,
		SummariesCovered:   ev.sumCovered,
		Cleaning:           ev.cleaning,
		Unmatched:          ev.unmatchedCleanup,
		Historical:         historical,
		DryRunRemoval:      ev.removalPreview,
		AppliedState:       item.AppliedState,
		HasRecordedMembers: len(resources) > 0 || len(charts) > 0,
	})
	if !historical {
		item.LastApplied = derivePairLastApplied(resources, charts)
	}
	item.Coverage.Status = resourceapi.CoverageComplete
	if len(item.Coverage.ReadGaps) > 0 || len(item.Coverage.EvidenceLimitations) > 0 {
		item.Coverage.Status = resourceapi.CoveragePartial
	}
	item.EvidenceRevision = computeGroupEvidenceRevision(profileRef.UID, targetRef.UID, ev.summary, item.HealthEligibility, item.AppliedState, item.OwnerBinding, ev.cfgUID, resources, charts)
	return resolvedAppliedPair{key: AppliedPairKey(req), item: item, resources: resources, charts: charts}
}

func projectAppliedBatchGroup(grp AppliedGroup) ([]AppliedBatchResource, []AppliedBatchChart, bool) {
	resources := make([]AppliedBatchResource, 0, len(grp.Resources))
	for _, r := range grp.Resources {
		depType := r.DeploymentType
		if depType == "" {
			depType = "Remote"
		}
		resources = append(resources, AppliedBatchResource{
			Ref:             resourceid.NewRef(r.Group, r.Kind, r.Namespace, r.Name),
			DeploymentType:  depType,
			LastAppliedTime: r.LastAppliedTime,
		})
	}
	charts := make([]AppliedBatchChart, 0, len(grp.Charts))
	missingStorageNS := false
	for _, c := range grp.Charts {
		ch := AppliedBatchChart{
			StorageNamespace: c.ReleaseNamespace, ReleaseName: c.ReleaseName,
			ChartVersion: c.ChartVersion, LastAppliedTime: c.LastAppliedTime,
		}
		if c.ReleaseNamespace == "" {
			ch.StorageNamespaceMissing, missingStorageNS = true, true
		}
		charts = append(charts, ch)
	}
	slices.SortFunc(resources, func(a, b AppliedBatchResource) int {
		return cmp.Or(
			cmp.Compare(a.Ref.Group, b.Ref.Group), cmp.Compare(a.Ref.Kind, b.Ref.Kind),
			cmp.Compare(a.Ref.Namespace, b.Ref.Namespace), cmp.Compare(a.Ref.Name, b.Ref.Name),
			cmp.Compare(a.DeploymentType, b.DeploymentType), cmp.Compare(a.LastAppliedTime, b.LastAppliedTime),
		)
	})
	slices.SortFunc(charts, func(a, b AppliedBatchChart) int {
		return cmp.Or(
			cmp.Compare(a.StorageNamespace, b.StorageNamespace), cmp.Compare(a.ReleaseName, b.ReleaseName),
			cmp.Compare(a.ChartVersion, b.ChartVersion), cmp.Compare(a.LastAppliedTime, b.LastAppliedTime),
		)
	})
	return resources, charts, missingStorageNS
}

func derivePairLastApplied(resources []AppliedBatchResource, charts []AppliedBatchChart) string {
	best := ""
	for _, r := range resources {
		best = latestTimestamp(best, r.LastAppliedTime)
	}
	for _, c := range charts {
		best = latestTimestamp(best, c.LastAppliedTime)
	}
	return best
}

func computeGroupEvidenceRevision(
	profileUID, registrationUID string, summary *unstructured.Unstructured,
	eligibility HealthEligibility, appliedState AppliedState, binding OwnerBinding,
	configUID string, resources []AppliedBatchResource, charts []AppliedBatchChart,
) string {
	cs := struct {
		UID          string            `json:"uid,omitempty"`
		Eligibility  HealthEligibility `json:"eligibility"`
		AppliedState AppliedState      `json:"appliedState"`
		OwnerBinding OwnerBinding      `json:"ownerBinding"`
		Features     []any             `json:"features,omitempty"`
		HelmReleases []any             `json:"helmReleases,omitempty"`
	}{Eligibility: eligibility, AppliedState: appliedState, OwnerBinding: binding}
	if summary != nil {
		cs.UID = string(summary.GetUID())
		cs.Features = nestedSlice(summary.Object, "status", "featureSummaries")
		cs.HelmReleases = nestedSlice(summary.Object, "status", "helmReleaseSummaries")
	}
	sumBytes, _ := json.Marshal(cs)
	sumDigest := sha256.Sum256(sumBytes)

	grpBytes, _ := json.Marshal(struct {
		Resources []AppliedBatchResource `json:"resources,omitempty"`
		Charts    []AppliedBatchChart    `json:"charts,omitempty"`
	}{Resources: resources, Charts: charts})
	grpDigest := sha256.Sum256(grpBytes)

	h := sha256.New()
	_, _ = fmt.Fprintf(h, "p=%s\nr=%s\ns=%x\nc=%s\ng=%x\n", profileUID, registrationUID, sumDigest, configUID, grpDigest)
	return "ev:" + hex.EncodeToString(h.Sum(nil))[:16]
}
