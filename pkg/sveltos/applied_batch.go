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
	MaxResourcesPerPageItem      = 250
	MaxChartsPerPageItem         = 100
	MaxAppliedBatchRequestBytes  = 256 << 10
	MaxAppliedBatchResponseBytes = 1 << 20
)

type OwnerBinding string

const (
	OwnerBindingBound      OwnerBinding = "bound"
	OwnerBindingUnverified OwnerBinding = "unverified"
	OwnerBindingMismatch   OwnerBinding = "mismatch"
)

type AppliedPairCoverage struct {
	Status            string   `json:"status"`
	IncompleteReasons []string `json:"incompleteReasons,omitempty"`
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
	RepoURL                 string `json:"repoURL,omitempty"`
	LastAppliedTime         string `json:"lastAppliedTime,omitempty"`
}

type AppliedBatchItem struct {
	Target            ClusterRef             `json:"target"`
	Profile           AppliedProfileRef      `json:"profile"`
	EvidenceRevision  string                 `json:"evidenceRevision,omitempty"`
	OwnerBinding      OwnerBinding           `json:"ownerBinding"`
	HealthEligibility HealthEligibility      `json:"healthEligibility"`
	Historical        bool                   `json:"historical,omitempty"`
	CollectionState   AppliedState           `json:"collectionState"`
	UnavailableCode   readreason.Code        `json:"unavailableCode,omitempty"`
	Coverage          AppliedPairCoverage    `json:"coverage"`
	LastApplied       string                 `json:"lastApplied,omitempty"`
	Resources         []AppliedBatchResource `json:"resources,omitempty"`
	Charts            []AppliedBatchChart    `json:"charts,omitempty"`
	ResourcesTotal    int                    `json:"resourcesTotal,omitempty"`
	ChartsTotal       int                    `json:"chartsTotal,omitempty"`
	PairHasMore       bool                   `json:"pairHasMore"`
}

type AppliedBatchPairRequest struct {
	Target    TargetKey
	TargetUID string
	Profile   AppliedProfileRef
}

type AppliedPairCursorKey struct {
	TargetGroup      string `json:"targetGroup"`
	TargetKind       string `json:"targetKind"`
	TargetNamespace  string `json:"targetNamespace"`
	TargetName       string `json:"targetName"`
	TargetUID        string `json:"targetUid,omitempty"`
	ProfileKind      string `json:"profileKind"`
	ProfileNamespace string `json:"profileNamespace,omitempty"`
	ProfileName      string `json:"profileName"`
	ProfileUID       string `json:"profileUid,omitempty"`
}

func MakeAppliedPairCursorKey(req AppliedBatchPairRequest) AppliedPairCursorKey {
	t := normalizeTargetKey(req.Target)
	ns := req.Profile.Namespace
	if req.Profile.Kind == "ClusterProfile" {
		ns = ""
	}
	return AppliedPairCursorKey{
		TargetGroup: t.Group, TargetKind: t.Kind, TargetNamespace: t.Namespace, TargetName: t.Name, TargetUID: req.TargetUID,
		ProfileKind: req.Profile.Kind, ProfileNamespace: ns, ProfileName: req.Profile.Name, ProfileUID: req.Profile.UID,
	}
}

type AppliedBatchInput struct {
	Pairs                   []AppliedBatchPairRequest
	IncludeDisplayMeta      bool
	Redact                  func(string) string
	ClusterProfiles         []*unstructured.Unstructured
	ClusterProfilesRead     ScopeRead
	Profiles                []*unstructured.Unstructured
	ProfilesRead            ScopeRead
	Summaries               []*unstructured.Unstructured
	SummariesRead           ScopeRead
	SveltosClusters         []*unstructured.Unstructured
	SveltosClustersRead     ScopeRead
	CAPIClusters            []*unstructured.Unstructured
	CAPIClustersRead        ScopeRead
	Configurations          []*unstructured.Unstructured
	ConfigurationsRead      ScopeRead
	ConfigurationsCoverage  *resourceapi.Coverage
	TargetNamespaceAllowed  func(ns string) bool
	PairLimit               int
	MaxResourcesPerPageItem int
	MaxChartsPerPageItem    int
	ByteBudget              int
	ExpectedOrderRevision   string
	StartPairKey            *AppliedPairCursorKey
	StartItemOffset         int
}

type AppliedBatchResult struct {
	Items           []AppliedBatchItem
	OrderRevision   string
	RevisionChanged bool
	HasMore         bool
	NextPairKey     *AppliedPairCursorKey
	NextItemOffset  int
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
	activeMember, removalPreview                  bool
	unmatchedCleanup, cleaning                    bool
	summaryPredatesReg, appliedPredatesReg        bool
	cfgUID                                        string
	pg                                            parsedAppliedGroup
}

type resolvedAppliedPair struct {
	key       AppliedPairCursorKey
	item      AppliedBatchItem
	resources []AppliedBatchResource
	charts    []AppliedBatchChart
}

// ResolveAppliedBatch indexes ClusterConfigurations once and projects only the
// requested page of (target, profile) pairs within item and byte budgets.
func ResolveAppliedBatch(in AppliedBatchInput) AppliedBatchResult {
	clamp := func(v, def, hi int) int {
		if v <= 0 {
			return def
		}
		return min(v, hi)
	}
	pairLimit := clamp(in.PairLimit, DefaultAppliedBatchLimit, MaxAppliedBatchLimit)
	maxRes := clamp(in.MaxResourcesPerPageItem, MaxResourcesPerPageItem, MaxResourcesPerPageItem)
	maxCharts := clamp(in.MaxChartsPerPageItem, MaxChartsPerPageItem, MaxChartsPerPageItem)
	byteBudget := in.ByteBudget
	if byteBudget <= 0 {
		byteBudget = MaxAppliedBatchResponseBytes - (8 << 10)
	}

	pairs := canonicalAppliedPairs(in.Pairs)
	if len(pairs) == 0 {
		return AppliedBatchResult{Items: []AppliedBatchItem{}, OrderRevision: "ar:empty"}
	}

	idx := buildAppliedIndex(pairs, in)
	orderRev := computeAppliedOrderRevision(pairs, in, &idx)

	revChanged, startIdx, startOffset := false, 0, max(in.StartItemOffset, 0)
	if in.ExpectedOrderRevision != "" && in.ExpectedOrderRevision != orderRev {
		revChanged, startIdx, startOffset = true, 0, 0
	} else if in.StartPairKey != nil {
		if pos := slices.IndexFunc(pairs, func(p AppliedBatchPairRequest) bool {
			return MakeAppliedPairCursorKey(p) == *in.StartPairKey
		}); pos >= 0 {
			startIdx = pos
		} else {
			startOffset = 0
		}
	} else {
		startOffset = 0
	}

	out := AppliedBatchResult{
		Items:           make([]AppliedBatchItem, 0, min(pairLimit, len(pairs)-startIdx)),
		OrderRevision:   orderRev,
		RevisionChanged: revChanged,
	}
	usedBytes := 2 // JSON array brackets "[]"
	for i := startIdx; i < len(pairs); i++ {
		if len(out.Items) >= pairLimit {
			k := MakeAppliedPairCursorKey(pairs[i])
			out.HasMore, out.NextPairKey, out.NextItemOffset = true, &k, 0
			break
		}
		rp := resolveSingleAppliedPair(pairs[i], in, &idx)
		itemOffset := 0
		if i == startIdx {
			itemOffset = min(startOffset, len(rp.resources)+len(rp.charts))
		}
		comma := 0
		if len(out.Items) > 0 {
			comma = 1
		}
		remaining := byteBudget - usedBytes - comma
		item, nextOffset, pairHasMore, itemBytes, fits := packAppliedPairSlice(rp, itemOffset, maxRes, maxCharts, remaining, len(out.Items) == 0)
		if !fits {
			if len(out.Items) > 0 {
				k := rp.key
				out.HasMore, out.NextPairKey, out.NextItemOffset = true, &k, itemOffset
				break
			}
			// Single unit exceeds the entire page budget: emit coded partial
			// metadata and advance past this pair instead of stalling the cursor.
			ov := rp.item
			ov.Resources, ov.Charts, ov.PairHasMore = nil, nil, false
			ov.Coverage = addPairIncompleteReason(ov.Coverage, "item_too_large")
			if raw, _ := json.Marshal(ov); len(raw) <= remaining {
				out.Items = append(out.Items, ov)
			}
			if i+1 < len(pairs) {
				k := MakeAppliedPairCursorKey(pairs[i+1])
				out.HasMore, out.NextPairKey, out.NextItemOffset = true, &k, 0
			}
			break
		}
		out.Items = append(out.Items, item)
		usedBytes += comma + itemBytes
		if pairHasMore {
			k := rp.key
			out.HasMore, out.NextPairKey, out.NextItemOffset = true, &k, nextOffset
			break
		}
	}
	return out
}

func addPairIncompleteReason(cov AppliedPairCoverage, reason string) AppliedPairCoverage {
	reasons := slices.Clone(cov.IncompleteReasons)
	if !slices.Contains(reasons, reason) {
		reasons = append(reasons, reason)
		slices.Sort(reasons)
	}
	return AppliedPairCoverage{Status: "partial", IncompleteReasons: reasons}
}

func packAppliedPairSlice(
	rp resolvedAppliedPair, itemOffset, maxRes, maxCharts, remainingBytes int, isFirst bool,
) (AppliedBatchItem, int, bool, int, bool) {
	resCount, chartCount := len(rp.resources), len(rp.charts)
	total := resCount + chartCount

	var resSlice []AppliedBatchResource
	var chartSlice []AppliedBatchChart
	resStart := min(itemOffset, resCount)
	resEnd := min(resCount, resStart+maxRes)
	if resStart < resEnd {
		resSlice = rp.resources[resStart:resEnd]
	}
	chartStart := max(min(itemOffset-resCount, chartCount), 0)
	if resEnd == resCount && chartStart < chartCount {
		chartSlice = rp.charts[chartStart:min(chartCount, chartStart+maxCharts)]
	}

	trySlice := func(r []AppliedBatchResource, c []AppliedBatchChart) (AppliedBatchItem, int, bool, int, bool) {
		consumed := len(r) + len(c)
		hasMore := itemOffset+consumed < total
		cand := rp.item
		if cand.CollectionState == AppliedStateRecorded {
			if r == nil {
				r = []AppliedBatchResource{}
			}
			if c == nil {
				c = []AppliedBatchChart{}
			}
			cand.Resources, cand.Charts, cand.ResourcesTotal, cand.ChartsTotal = r, c, resCount, chartCount
		}
		cand.PairHasMore = hasMore
		if hasMore {
			cand.Coverage = addPairIncompleteReason(cand.Coverage, "pair_incomplete")
		}
		raw, _ := json.Marshal(cand)
		if len(raw) <= remainingBytes {
			return cand, itemOffset + consumed, hasMore, len(raw), true
		}
		return AppliedBatchItem{}, itemOffset, false, len(raw), false
	}

	if cand, next, more, sz, ok := trySlice(resSlice, chartSlice); ok {
		return cand, next, more, sz, true
	}
	minCharts := 0
	if len(resSlice) == 0 && len(chartSlice) > 0 {
		minCharts = 1
	}
	for len(chartSlice) > minCharts {
		chartSlice = chartSlice[:max(len(chartSlice)/2, minCharts)]
		if cand, next, more, sz, ok := trySlice(resSlice, chartSlice); ok {
			return cand, next, more, sz, true
		}
	}
	for len(resSlice) > 1 {
		resSlice = resSlice[:max(len(resSlice)/2, 1)]
		if cand, next, more, sz, ok := trySlice(resSlice, nil); ok {
			return cand, next, more, sz, true
		}
	}
	if isFirst {
		if len(resSlice) > 0 {
			return trySlice(resSlice[:1], nil)
		}
		if len(chartSlice) > 0 {
			return trySlice(nil, chartSlice[:1])
		}
	}
	return AppliedBatchItem{}, itemOffset, false, 0, false
}

func canonicalAppliedPairs(raw []AppliedBatchPairRequest) []AppliedBatchPairRequest {
	out := make([]AppliedBatchPairRequest, 0, len(raw))
	seen := make(map[AppliedPairCursorKey]bool, len(raw))
	for _, p := range raw {
		p.Target = normalizeTargetKey(p.Target)
		if p.Profile.Group == "" {
			p.Profile.Group = ConfigGroup
		}
		if p.Profile.Kind == "ClusterProfile" {
			p.Profile.Namespace = ""
		}
		k := MakeAppliedPairCursorKey(p)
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
				ev.activeMember = true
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

func computeAppliedOrderRevision(pairs []AppliedBatchPairRequest, in AppliedBatchInput, idx *appliedIndex) string {
	h := sha256.New()
	_, _ = fmt.Fprintf(h, "display=%v\n", in.IncludeDisplayMeta)
	for _, req := range pairs {
		ev := lookupPairEvidence(req, in, idx)
		rawKey, _ := json.Marshal(MakeAppliedPairCursorKey(req))
		_, _ = h.Write(rawKey)
		_, _ = fmt.Fprintf(h, " rc=%v rv=%v rm=%v pc=%v pv=%v pm=%v sc=%v cc=%v gf=%v am=%v rp=%v uc=%v cl=%v sp=%v pr=%v cuid=%s ",
			ev.regCovered, ev.regVerified, ev.regMismatch, ev.profCovered, ev.profUIDVerified, ev.profUIDMismatch,
			ev.sumCovered, ev.cfgCovered, ev.groupFound, ev.activeMember, ev.removalPreview, ev.unmatchedCleanup,
			ev.cleaning, ev.summaryPredatesReg, ev.appliedPredatesReg, ev.cfgUID)
		if ev.liveReg != nil {
			writeDigestField(h, string(ev.liveReg.GetUID()))
			writeDigestField(h, formatObjectTimestamp(ev.liveReg, "creationTimestamp"))
		}
		if ev.profile != nil {
			writeDigestField(h, string(ev.profile.GetUID()))
			writeDigestField(h, nestedString(ev.profile.Object, "spec", "syncMode"))
			if ev.profile.GetDeletionTimestamp() != nil {
				writeDigestField(h, "deleting")
			}
		}
		if ev.summary != nil {
			writeDigestField(h, string(ev.summary.GetUID()))
			writeDigestField(h, ev.summary.GetResourceVersion())
		}
		if ev.groupFound {
			writeDigestField(h, ev.pg.explicitUID)
			for _, u := range ev.pg.ownerRefUIDs {
				writeDigestField(h, u)
			}
			for _, r := range ev.pg.group.Resources {
				_, _ = fmt.Fprintf(h, "r:%s|%s|%s|%s|%s|%s\n", r.Group, r.Kind, r.Namespace, r.Name, r.DeploymentType, r.LastAppliedTime)
			}
			for _, c := range ev.pg.group.Charts {
				repo := ""
				if in.IncludeDisplayMeta {
					repo = redactRepoURL(c.RepoURL, in.Redact)
				}
				_, _ = fmt.Fprintf(h, "c:%s|%s|%s|%s|%s\n", c.ReleaseNamespace, c.ReleaseName, c.ChartVersion, c.LastAppliedTime, repo)
			}
		}
	}
	return "ar:" + hex.EncodeToString(h.Sum(nil))[:16]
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

	var reasons []string
	addReason := func(r string) {
		if r != "" && !slices.Contains(reasons, r) {
			reasons = append(reasons, r)
		}
	}

	item := AppliedBatchItem{Target: targetRef, Profile: profileRef}
	var resources []AppliedBatchResource
	var charts []AppliedBatchChart

	switch {
	case !ev.cfgCovered:
		code := in.ConfigurationsRead.gapCodeFor(tk.Namespace, in.ConfigurationsCoverage)
		item.CollectionState, item.UnavailableCode, item.OwnerBinding = AppliedStateUnavailable, code, OwnerBindingUnverified
		addReason(string(code))
	case ev.regMismatch || ev.profUIDMismatch:
		item.CollectionState, item.OwnerBinding = AppliedStateOwnerMismatch, OwnerBindingMismatch
	case !ev.groupFound:
		item.CollectionState, item.OwnerBinding = AppliedStateNoProfileGroup, OwnerBindingUnverified
		if ev.regVerified && ev.profUIDVerified {
			item.OwnerBinding = OwnerBindingBound
		}
	default:
		if grpBinding := matchConfigGroupOwner(ev.pg, req.Profile.UID); grpBinding == OwnerBindingMismatch {
			item.CollectionState, item.OwnerBinding = AppliedStateOwnerMismatch, OwnerBindingMismatch
		} else {
			item.CollectionState, item.OwnerBinding = AppliedStateRecorded, OwnerBindingUnverified
			if grpBinding == OwnerBindingBound && ev.regVerified && !ev.appliedPredatesReg {
				item.OwnerBinding = OwnerBindingBound
			}
			if ev.appliedPredatesReg {
				addReason("applied_predates_registration")
			}
			var missingStorageNS bool
			resources, charts, missingStorageNS = projectAppliedBatchGroup(ev.pg.group, in.IncludeDisplayMeta, in.Redact)
			if missingStorageNS {
				addReason("storage_namespace_missing")
			}
		}
	}

	if item.CollectionState != AppliedStateOwnerMismatch {
		if !ev.regCovered {
			addReason("registration_unreadable")
		} else if ev.liveReg == nil {
			addReason("registration_absent")
		}
		if !ev.sumCovered {
			addReason("summaries_unavailable")
		}
		if !ev.profCovered {
			addReason("profile_unreadable")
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
		AppliedState:       item.CollectionState,
		HasRecordedMembers: len(resources) > 0 || len(charts) > 0,
	})
	if !historical {
		item.LastApplied = derivePairLastApplied(resources, charts)
	}
	if len(reasons) > 0 {
		slices.Sort(reasons)
		item.Coverage = AppliedPairCoverage{Status: "partial", IncompleteReasons: reasons}
	} else {
		item.Coverage = AppliedPairCoverage{Status: "complete"}
	}
	item.EvidenceRevision = computeGroupEvidenceRevision(profileRef.UID, targetRef.UID, ev.summary, item.HealthEligibility, item.CollectionState, item.OwnerBinding, ev.cfgUID, resources, charts)
	return resolvedAppliedPair{key: MakeAppliedPairCursorKey(req), item: item, resources: resources, charts: charts}
}

func projectAppliedBatchGroup(grp AppliedGroup, includeDisplayMeta bool, redact func(string) string) ([]AppliedBatchResource, []AppliedBatchChart, bool) {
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
		if includeDisplayMeta && c.RepoURL != "" {
			ch.RepoURL = redactRepoURL(c.RepoURL, redact)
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
	eligibility HealthEligibility, collectionState AppliedState, binding OwnerBinding,
	configUID string, resources []AppliedBatchResource, charts []AppliedBatchChart,
) string {
	cs := struct {
		UID             string            `json:"uid,omitempty"`
		Eligibility     HealthEligibility `json:"eligibility"`
		CollectionState AppliedState      `json:"collectionState"`
		OwnerBinding    OwnerBinding      `json:"ownerBinding"`
		Features        []any             `json:"features,omitempty"`
		HelmReleases    []any             `json:"helmReleases,omitempty"`
	}{Eligibility: eligibility, CollectionState: collectionState, OwnerBinding: binding}
	if summary != nil {
		cs.UID = string(summary.GetUID())
		cs.Features = nestedSlice(summary.Object, "status", "featureSummaries")
		cs.HelmReleases = nestedSlice(summary.Object, "status", "helmReleaseSummaries")
	}
	sumBytes, _ := json.Marshal(cs)
	sumDigest := sha256.Sum256(sumBytes)

	canonCharts := make([]AppliedBatchChart, len(charts))
	for i, c := range charts {
		c.RepoURL = ""
		canonCharts[i] = c
	}
	grpBytes, _ := json.Marshal(struct {
		Resources []AppliedBatchResource `json:"resources,omitempty"`
		Charts    []AppliedBatchChart    `json:"charts,omitempty"`
	}{Resources: resources, Charts: canonCharts})
	grpDigest := sha256.Sum256(grpBytes)

	h := sha256.New()
	_, _ = fmt.Fprintf(h, "p=%s\nr=%s\ns=%x\nc=%s\ng=%x\n", profileUID, registrationUID, sumDigest, configUID, grpDigest)
	return "ev:" + hex.EncodeToString(h.Sum(nil))[:16]
}
