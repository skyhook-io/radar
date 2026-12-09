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

type HealthEligibility string

const (
	HealthEligibilityEligible    HealthEligibility = "eligible"
	HealthEligibilityDryRun      HealthEligibility = "dryRun"
	HealthEligibilityCleaning    HealthEligibility = "cleaning"
	HealthEligibilityNotDeployed HealthEligibility = "notDeployed"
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

type AppliedResourceRef struct {
	Group     string `json:"group"`
	Kind      string `json:"kind"`
	Namespace string `json:"namespace,omitempty"`
	Name      string `json:"name"`
}

type AppliedBatchResource struct {
	Ref             AppliedResourceRef `json:"ref"`
	DeploymentType  string             `json:"deploymentType"`
	LastAppliedTime string             `json:"lastAppliedTime,omitempty"`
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

type AppliedBatchInput struct {
	Pairs                   []AppliedBatchPairRequest
	IncludeDisplayMeta      bool
	ClusterProfiles         []*unstructured.Unstructured
	Profiles                []*unstructured.Unstructured
	Summaries               []*unstructured.Unstructured
	SummariesRead           ScopeRead
	SveltosClusters         []*unstructured.Unstructured
	SveltosClustersRead     ScopeRead
	CAPIClusters            []*unstructured.Unstructured
	CAPIClustersRead        ScopeRead
	Configurations          []*unstructured.Unstructured
	ConfigurationsRead      ScopeRead
	ConfigurationsCoverage  *resourceapi.Coverage
	PairLimit               int
	MaxResourcesPerPageItem int
	MaxChartsPerPageItem    int
	ByteBudget              int
	StartPairKey            string
	StartItemOffset         int
}

type AppliedBatchResult struct {
	Items          []AppliedBatchItem
	OrderRevision  string
	HasMore        bool
	NextPairKey    string
	NextItemOffset int
}

// AppliedPairKey returns the canonical cursor key for a (target, profile) pair.
func AppliedPairKey(target TargetKey, profile AppliedProfileRef) string {
	t := normalizeTargetKey(target)
	return fmt.Sprintf("%s|%s|%s|%s|%s|%s|%s|%s",
		t.Group, t.Kind, t.Namespace, t.Name,
		profile.Kind, profile.Namespace, profile.Name, profile.UID,
	)
}

type resolvedAppliedPair struct {
	pairKey   string
	item      AppliedBatchItem
	resources []AppliedBatchResource
	charts    []AppliedBatchChart
}

// ResolveAppliedBatch evaluates caller-authorized applied evidence for an
// explicit list of (target, profile) pairs, computing group-scoped
// evidenceRevision, strict ownerBinding, healthEligibility, per-pair coverage,
// and pair/in-pair continuation within the byte and item caps.
func ResolveAppliedBatch(in AppliedBatchInput) AppliedBatchResult {
	pairLimit := in.PairLimit
	if pairLimit <= 0 {
		pairLimit = DefaultAppliedBatchLimit
	}
	if pairLimit > MaxAppliedBatchLimit {
		pairLimit = MaxAppliedBatchLimit
	}
	maxRes := in.MaxResourcesPerPageItem
	if maxRes <= 0 {
		maxRes = MaxResourcesPerPageItem
	}
	maxCharts := in.MaxChartsPerPageItem
	if maxCharts <= 0 {
		maxCharts = MaxChartsPerPageItem
	}
	byteBudget := in.ByteBudget
	if byteBudget <= 0 {
		byteBudget = MaxAppliedBatchResponseBytes
	}

	pairs := canonicalAppliedPairs(in.Pairs)
	if len(pairs) == 0 {
		return AppliedBatchResult{
			Items:         []AppliedBatchItem{},
			OrderRevision: "ar:empty",
		}
	}

	configsByTarget := indexConfigurations(in.Configurations)
	allRegs := make([]*unstructured.Unstructured, 0, len(in.SveltosClusters)+len(in.CAPIClusters))
	allRegs = append(allRegs, in.SveltosClusters...)
	allRegs = append(allRegs, in.CAPIClusters...)
	regsByTarget := indexRegistrations(allRegs)

	profilesByKey := indexProfilesByIdentity(in.ClusterProfiles, in.Profiles)
	summariesByOwner := indexSummariesByOwnerAndTarget(in.Summaries)

	resolved := make([]resolvedAppliedPair, 0, len(pairs))
	orderHash := sha256.New()
	for _, p := range pairs {
		rp := resolveSingleAppliedPair(p, in, configsByTarget, regsByTarget, profilesByKey, summariesByOwner)
		resolved = append(resolved, rp)
		_, _ = fmt.Fprintf(orderHash, "%s=%s\n", rp.pairKey, rp.item.EvidenceRevision)
	}
	orderRev := "ar:" + hex.EncodeToString(orderHash.Sum(nil))[:16]

	startIdx := 0
	startOffset := in.StartItemOffset
	if startOffset < 0 {
		startOffset = 0
	}
	if in.StartPairKey != "" {
		found := false
		for i, rp := range resolved {
			if rp.pairKey == in.StartPairKey {
				startIdx = i
				found = true
				break
			}
		}
		if !found {
			startIdx = 0
			startOffset = 0
		}
	} else {
		startOffset = 0
	}

	out := AppliedBatchResult{
		Items:         make([]AppliedBatchItem, 0, min(pairLimit, len(resolved)-startIdx)),
		OrderRevision: orderRev,
	}

	// Reserve headroom for the outer response envelope (context, sessionGen,
	// authExpiresAt, cursor, coverage).
	const envelopeReserve = 8 << 10
	usedBytes := envelopeReserve

	for idx := startIdx; idx < len(resolved); idx++ {
		if len(out.Items) >= pairLimit {
			out.HasMore = true
			out.NextPairKey = resolved[idx].pairKey
			out.NextItemOffset = 0
			break
		}

		rp := resolved[idx]
		itemOffset := 0
		if idx == startIdx {
			itemOffset = startOffset
		}

		totalItems := len(rp.resources) + len(rp.charts)
		if itemOffset > totalItems {
			itemOffset = totalItems
		}

		item, nextOffset, pairHasMore, itemBytes, fits := packAppliedPairSlice(rp, itemOffset, maxRes, maxCharts, byteBudget-usedBytes, len(out.Items) == 0)
		if !fits {
			out.HasMore = true
			out.NextPairKey = rp.pairKey
			out.NextItemOffset = itemOffset
			break
		}

		item.PairHasMore = pairHasMore
		out.Items = append(out.Items, item)
		usedBytes += itemBytes

		if pairHasMore {
			out.HasMore = true
			out.NextPairKey = rp.pairKey
			out.NextItemOffset = nextOffset
			break
		}
	}

	return out
}

func packAppliedPairSlice(
	rp resolvedAppliedPair,
	itemOffset int,
	maxRes, maxCharts int,
	remainingBytes int,
	mustFitOne bool,
) (item AppliedBatchItem, nextOffset int, pairHasMore bool, encodedBytes int, fits bool) {
	base := rp.item
	resCount := len(rp.resources)
	chartCount := len(rp.charts)
	total := resCount + chartCount

	var resSlice []AppliedBatchResource
	var chartSlice []AppliedBatchChart

	resStart := min(itemOffset, resCount)
	resEnd := min(resCount, resStart+maxRes)
	if resStart < resEnd {
		resSlice = rp.resources[resStart:resEnd]
	}

	chartStart := 0
	if itemOffset > resCount {
		chartStart = min(itemOffset-resCount, chartCount)
	}
	chartEnd := chartStart
	// Emit charts only once all resources before them have been emitted.
	if resEnd == resCount && chartStart < chartCount {
		chartEnd = min(chartCount, chartStart+maxCharts)
		chartSlice = rp.charts[chartStart:chartEnd]
	}

	build := func(r []AppliedBatchResource, c []AppliedBatchChart, hasMore bool) (AppliedBatchItem, int) {
		cand := base
		if base.CollectionState == AppliedStateRecorded {
			if r == nil {
				cand.Resources = []AppliedBatchResource{}
			} else {
				cand.Resources = r
			}
			if c == nil {
				cand.Charts = []AppliedBatchChart{}
			} else {
				cand.Charts = c
			}
			cand.ResourcesTotal = resCount
			cand.ChartsTotal = chartCount
		}
		cand.PairHasMore = hasMore
		raw, _ := json.Marshal(cand)
		return cand, len(raw) + 1
	}

	consumed := (resEnd - resStart) + (chartEnd - chartStart)
	hasMore := itemOffset+consumed < total
	cand, sz := build(resSlice, chartSlice, hasMore)
	if sz <= remainingBytes {
		return cand, itemOffset + consumed, hasMore, sz, true
	}

	// Shrink charts, then resources, to fit the remaining byte budget when possible.
	for len(chartSlice) > 0 {
		chartSlice = chartSlice[:len(chartSlice)/2]
		consumed = len(resSlice) + len(chartSlice)
		hasMore = itemOffset+consumed < total
		cand, sz = build(resSlice, chartSlice, hasMore)
		if sz <= remainingBytes {
			if consumed == 0 && total > itemOffset {
				break
			}
			return cand, itemOffset + consumed, hasMore, sz, true
		}
	}
	for len(resSlice) > 1 {
		resSlice = resSlice[:len(resSlice)/2]
		consumed = len(resSlice)
		hasMore = itemOffset+consumed < total
		cand, sz = build(resSlice, nil, hasMore)
		if sz <= remainingBytes {
			return cand, itemOffset + consumed, hasMore, sz, true
		}
	}

	if mustFitOne {
		// Always make forward progress on the first item of a page even if a single
		// item is close to the budget.
		if len(resSlice) > 1 {
			resSlice = resSlice[:1]
		}
		if len(resSlice) == 0 && len(chartSlice) > 1 {
			chartSlice = chartSlice[:1]
		}
		consumed = len(resSlice) + len(chartSlice)
		hasMore = itemOffset+consumed < total
		cand, sz = build(resSlice, chartSlice, hasMore)
		return cand, itemOffset + consumed, hasMore, sz, true
	}

	return AppliedBatchItem{}, itemOffset, false, 0, false
}

func canonicalAppliedPairs(raw []AppliedBatchPairRequest) []AppliedBatchPairRequest {
	if len(raw) == 0 {
		return nil
	}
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
		k := AppliedPairKey(p.Target, p.Profile) + "|" + p.TargetUID
		if seen[k] {
			continue
		}
		seen[k] = true
		out = append(out, p)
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

type appliedProfileLookupKey struct {
	kind      string
	namespace string
	name      string
}

func indexProfilesByIdentity(clusterProfiles, profiles []*unstructured.Unstructured) map[appliedProfileLookupKey]*unstructured.Unstructured {
	out := make(map[appliedProfileLookupKey]*unstructured.Unstructured, len(clusterProfiles)+len(profiles))
	for _, p := range clusterProfiles {
		if !isProfileObject(p) || p.GetKind() != "ClusterProfile" {
			continue
		}
		out[appliedProfileLookupKey{kind: "ClusterProfile", name: p.GetName()}] = p
	}
	for _, p := range profiles {
		if !isProfileObject(p) || p.GetKind() != "Profile" {
			continue
		}
		out[appliedProfileLookupKey{kind: "Profile", namespace: p.GetNamespace(), name: p.GetName()}] = p
	}
	return out
}

func indexSummariesByOwnerAndTarget(summaries []*unstructured.Unstructured) map[string]map[TargetKey]*unstructured.Unstructured {
	byOwner := make(map[string]map[TargetKey]*unstructured.Unstructured)
	for _, s := range summaries {
		if !isSummaryObject(s) {
			continue
		}
		ref, ok := SummaryTarget(s)
		if !ok {
			continue
		}
		tk := normalizeTargetKey(ref.Key())
		for _, owner := range s.GetOwnerReferences() {
			uid := string(owner.UID)
			if uid == "" || resourceid.GroupFromAPIVersion(owner.APIVersion) != ConfigGroup ||
				(owner.Kind != "ClusterProfile" && owner.Kind != "Profile") {
				continue
			}
			m := byOwner[uid]
			if m == nil {
				m = make(map[TargetKey]*unstructured.Unstructured)
				byOwner[uid] = m
			}
			if cur := m[tk]; cur == nil || compareSummaryPreference(s, cur) < 0 {
				m[tk] = s
			}
		}
	}
	return byOwner
}

func resolveSingleAppliedPair(
	req AppliedBatchPairRequest,
	in AppliedBatchInput,
	configsByTarget map[TargetKey]*unstructured.Unstructured,
	regsByTarget map[TargetKey]*unstructured.Unstructured,
	profilesByKey map[appliedProfileLookupKey]*unstructured.Unstructured,
	summariesByOwner map[string]map[TargetKey]*unstructured.Unstructured,
) resolvedAppliedPair {
	tk := normalizeTargetKey(req.Target)
	targetRef := ClusterRef{
		Group:     tk.Group,
		Kind:      tk.Kind,
		Namespace: tk.Namespace,
		Name:      tk.Name,
		UID:       req.TargetUID,
	}
	profileRef := AppliedProfileRef{
		Group:     ConfigGroup,
		Kind:      req.Profile.Kind,
		Namespace: req.Profile.Namespace,
		Name:      req.Profile.Name,
		UID:       req.Profile.UID,
	}

	regRead := in.SveltosClustersRead
	if tk.Kind == "Cluster" {
		regRead = in.CAPIClustersRead
	}
	regCovered := regRead.coversNamespace(tk.Namespace)
	liveReg := regsByTarget[tk]

	regMismatch := false
	regVerified := false
	if regCovered {
		if liveReg != nil {
			liveUID := string(liveReg.GetUID())
			if targetRef.UID == "" {
				targetRef.UID = liveUID
			}
			if targetRef.UID != "" && liveUID != "" && liveUID != targetRef.UID {
				regMismatch = true
			} else if liveUID != "" {
				regVerified = true
			}
		}
	}

	profileObj := profilesByKey[appliedProfileLookupKey{
		kind:      profileRef.Kind,
		namespace: profileRef.Namespace,
		name:      profileRef.Name,
	}]
	profileUIDMismatch := false
	if profileObj != nil {
		liveProfileUID := string(profileObj.GetUID())
		if profileRef.UID == "" {
			profileRef.UID = liveProfileUID
		} else if liveProfileUID != "" && liveProfileUID != profileRef.UID {
			profileUIDMismatch = true
		}
	}

	var summary *unstructured.Unstructured
	if profileRef.UID != "" {
		summary = summariesByOwner[profileRef.UID][tk]
		if summary != nil && profileRef.Kind == "Profile" && summary.GetNamespace() != profileRef.Namespace {
			summary = nil
		}
	}

	var reasons []string
	addReason := func(r string) {
		if r != "" && !slices.Contains(reasons, r) {
			reasons = append(reasons, r)
		}
	}

	cfgCovered := in.ConfigurationsRead.coversNamespace(tk.Namespace)
	sumCovered := in.SummariesRead.coversNamespace(tk.Namespace)

	item := AppliedBatchItem{
		Target:  targetRef,
		Profile: profileRef,
	}

	var resources []AppliedBatchResource
	var charts []AppliedBatchChart
	var configUID string
	var groupFound bool

	switch {
	case !cfgCovered:
		code := in.ConfigurationsRead.gapCodeFor(tk.Namespace, in.ConfigurationsCoverage)
		item.CollectionState = AppliedStateUnavailable
		item.UnavailableCode = code
		item.OwnerBinding = OwnerBindingUnverified
		addReason(string(code))
	case regMismatch || profileUIDMismatch:
		item.CollectionState = AppliedStateOwnerMismatch
		item.OwnerBinding = OwnerBindingMismatch
	default:
		cfg := configsByTarget[tk]
		if cfg != nil {
			configUID = string(cfg.GetUID())
		}
		entry, found := findConfigProfileEntry(cfg, profileRef.Kind, profileRef.Namespace, profileRef.Name)
		groupFound = found
		if !found {
			item.CollectionState = AppliedStateNoProfileGroup
			if regVerified && profileRef.UID != "" {
				item.OwnerBinding = OwnerBindingBound
			} else {
				item.OwnerBinding = OwnerBindingUnverified
			}
		} else {
			binding := evaluateConfigGroupOwnerBinding(cfg, entry, profileRef.Kind, profileRef.Name, profileRef.UID, regVerified)
			item.OwnerBinding = binding
			if binding == OwnerBindingMismatch {
				item.CollectionState = AppliedStateOwnerMismatch
			} else {
				item.CollectionState = AppliedStateRecorded
				var missingStorageNS bool
				resources, charts, missingStorageNS = extractAppliedBatchFeatures(nestedSlice(entry, "Features"), in.IncludeDisplayMeta)
				if missingStorageNS {
					addReason("storage_namespace_missing")
				}
			}
		}
	}

	if item.CollectionState != AppliedStateUnavailable && item.CollectionState != AppliedStateOwnerMismatch {
		if !regCovered {
			addReason("registration_unreadable")
		}
		if !sumCovered {
			addReason("summaries_unavailable")
		}
	}

	item.HealthEligibility = deriveHealthEligibility(profileObj, summary, item.CollectionState, groupFound)
	item.LastApplied = derivePairLastApplied(summary, resources, charts)

	if len(reasons) > 0 {
		slices.Sort(reasons)
		item.Coverage = AppliedPairCoverage{
			Status:            "partial",
			IncompleteReasons: reasons,
		}
	} else {
		item.Coverage = AppliedPairCoverage{Status: "complete"}
	}

	item.EvidenceRevision = computeGroupEvidenceRevision(
		profileRef.UID,
		targetRef.UID,
		summary,
		item.HealthEligibility,
		item.CollectionState,
		item.OwnerBinding,
		configUID,
		resources,
		charts,
	)

	return resolvedAppliedPair{
		pairKey:   AppliedPairKey(tk, profileRef),
		item:      item,
		resources: resources,
		charts:    charts,
	}
}

func findConfigProfileEntry(config *unstructured.Unstructured, kind, namespace, name string) (map[string]any, bool) {
	if !isClusterConfigurationObject(config) || name == "" {
		return nil, false
	}
	if kind == "ClusterProfile" {
		for _, raw := range nestedSlice(config.Object, "status", "clusterProfileResources") {
			entry, ok := raw.(map[string]any)
			if ok && nestedString(entry, "clusterProfileName") == name {
				return entry, true
			}
		}
		return nil, false
	}
	if kind == "Profile" {
		if config.GetNamespace() != namespace {
			return nil, false
		}
		for _, raw := range nestedSlice(config.Object, "status", "profileResources") {
			entry, ok := raw.(map[string]any)
			if ok && nestedString(entry, "profileName") == name {
				return entry, true
			}
		}
	}
	return nil, false
}

func evaluateConfigGroupOwnerBinding(
	config *unstructured.Unstructured,
	entry map[string]any,
	kind, name, wantUID string,
	regVerified bool,
) OwnerBinding {
	explicitUID := firstNonEmpty(nestedString(entry, "uid"), nestedString(entry, "clusterProfileUID"), nestedString(entry, "profileUID"))
	if explicitUID != "" {
		if wantUID == "" {
			return OwnerBindingUnverified
		}
		if explicitUID != wantUID {
			return OwnerBindingMismatch
		}
		if regVerified {
			return OwnerBindingBound
		}
		return OwnerBindingUnverified
	}

	ownerUIDs := configOwnerUIDs(config)[profileOwnerKey{kind: kind, name: name}]
	switch len(ownerUIDs) {
	case 0:
		// Name-only group with absent UID: never bound.
		return OwnerBindingUnverified
	case 1:
		if wantUID == "" {
			return OwnerBindingUnverified
		}
		if ownerUIDs[0] != wantUID {
			return OwnerBindingMismatch
		}
		if regVerified {
			return OwnerBindingBound
		}
		return OwnerBindingUnverified
	default:
		// Multiple same-name ownerReferences: mismatch if wantUID isn't even present,
		// otherwise ambiguous -> unverified (never stamp wantUID onto it).
		if wantUID != "" && !slices.Contains(ownerUIDs, wantUID) {
			return OwnerBindingMismatch
		}
		return OwnerBindingUnverified
	}
}

func extractAppliedBatchFeatures(features []any, includeDisplayMeta bool) ([]AppliedBatchResource, []AppliedBatchChart, bool) {
	var resources []AppliedBatchResource
	var charts []AppliedBatchChart
	missingStorageNS := false

	for _, rawFeature := range features {
		fm, ok := rawFeature.(map[string]any)
		if !ok {
			continue
		}
		for _, rawRes := range nestedSlice(fm, "resources") {
			rm, ok := rawRes.(map[string]any)
			if !ok {
				continue
			}
			depType := nestedString(rm, "deploymentType")
			if depType == "" {
				depType = "Remote"
			}
			resources = append(resources, AppliedBatchResource{
				Ref: AppliedResourceRef{
					Group:     nestedString(rm, "group"),
					Kind:      nestedString(rm, "kind"),
					Namespace: nestedString(rm, "namespace"),
					Name:      nestedString(rm, "name"),
				},
				DeploymentType:  depType,
				LastAppliedTime: nestedString(rm, "lastAppliedTime"),
			})
		}
		for _, rawChart := range nestedSlice(fm, "charts") {
			cm, ok := rawChart.(map[string]any)
			if !ok {
				continue
			}
			storageNS := nestedString(cm, "namespace")
			ch := AppliedBatchChart{
				StorageNamespace: storageNS,
				ReleaseName:      nestedString(cm, "releaseName"),
				ChartVersion:     nestedString(cm, "chartVersion"),
				LastAppliedTime:  nestedString(cm, "lastAppliedTime"),
			}
			if storageNS == "" {
				ch.StorageNamespaceMissing = true
				missingStorageNS = true
			}
			if includeDisplayMeta {
				ch.RepoURL = nestedString(cm, "repoURL")
			}
			charts = append(charts, ch)
		}
	}

	slices.SortFunc(resources, func(a, b AppliedBatchResource) int {
		return cmp.Or(
			cmp.Compare(a.Ref.Group, b.Ref.Group),
			cmp.Compare(a.Ref.Kind, b.Ref.Kind),
			cmp.Compare(a.Ref.Namespace, b.Ref.Namespace),
			cmp.Compare(a.Ref.Name, b.Ref.Name),
			cmp.Compare(a.DeploymentType, b.DeploymentType),
			cmp.Compare(a.LastAppliedTime, b.LastAppliedTime),
		)
	})
	slices.SortFunc(charts, func(a, b AppliedBatchChart) int {
		return cmp.Or(
			cmp.Compare(a.StorageNamespace, b.StorageNamespace),
			cmp.Compare(a.ReleaseName, b.ReleaseName),
			cmp.Compare(a.ChartVersion, b.ChartVersion),
			cmp.Compare(a.LastAppliedTime, b.LastAppliedTime),
		)
	})

	return resources, charts, missingStorageNS
}

func deriveHealthEligibility(profile, summary *unstructured.Unstructured, state AppliedState, groupFound bool) HealthEligibility {
	if profile != nil && nestedString(profile.Object, "spec", "syncMode") == "DryRun" {
		return HealthEligibilityDryRun
	}
	if summary != nil && nestedString(summary.Object, "spec", "clusterProfileSpec", "syncMode") == "DryRun" {
		return HealthEligibilityDryRun
	}
	if (summary != nil && isSummaryCleaning(summary)) || (profile != nil && profile.GetDeletionTimestamp() != nil) {
		return HealthEligibilityCleaning
	}
	if state == AppliedStateRecorded && groupFound {
		return HealthEligibilityEligible
	}
	if summary != nil {
		for _, item := range nestedSlice(summary.Object, "status", "featureSummaries") {
			fm, ok := item.(map[string]any)
			if !ok {
				continue
			}
			status := nestedString(fm, "status")
			if status != "" || nestedString(fm, "lastAppliedTime") != "" {
				return HealthEligibilityEligible
			}
		}
	}
	return HealthEligibilityNotDeployed
}

func derivePairLastApplied(summary *unstructured.Unstructured, resources []AppliedBatchResource, charts []AppliedBatchChart) string {
	best := ""
	consider := func(ts string) {
		if ts == "" {
			return
		}
		if best == "" {
			best = ts
			return
		}
		ta, aOK := parseTimestamp(ts)
		tb, bOK := parseTimestamp(best)
		if aOK && bOK {
			if ta.After(tb) {
				best = ts
			}
			return
		}
		if ts > best {
			best = ts
		}
	}
	if summary != nil {
		for _, item := range nestedSlice(summary.Object, "status", "featureSummaries") {
			if fm, ok := item.(map[string]any); ok {
				consider(nestedString(fm, "lastAppliedTime"))
			}
		}
	}
	for _, r := range resources {
		consider(r.LastAppliedTime)
	}
	for _, c := range charts {
		consider(c.LastAppliedTime)
	}
	return best
}

func computeGroupEvidenceRevision(
	profileUID, registrationUID string,
	summary *unstructured.Unstructured,
	eligibility HealthEligibility,
	collectionState AppliedState,
	binding OwnerBinding,
	configUID string,
	resources []AppliedBatchResource,
	charts []AppliedBatchChart,
) string {
	type canonicalSummary struct {
		UID             string            `json:"uid,omitempty"`
		Eligibility     HealthEligibility `json:"eligibility"`
		CollectionState AppliedState      `json:"collectionState"`
		OwnerBinding    OwnerBinding      `json:"ownerBinding"`
		Features        []any             `json:"features,omitempty"`
		HelmReleases    []any             `json:"helmReleases,omitempty"`
	}
	cs := canonicalSummary{
		Eligibility:     eligibility,
		CollectionState: collectionState,
		OwnerBinding:    binding,
	}
	if summary != nil {
		cs.UID = string(summary.GetUID())
		cs.Features = nestedSlice(summary.Object, "status", "featureSummaries")
		cs.HelmReleases = nestedSlice(summary.Object, "status", "helmReleaseSummaries")
	}
	sumBytes, _ := json.Marshal(cs)
	sumDigest := sha256.Sum256(sumBytes)

	type canonicalGroup struct {
		Resources []AppliedBatchResource `json:"resources,omitempty"`
		Charts    []AppliedBatchChart    `json:"charts,omitempty"`
	}
	// Strip display-only repoURL from the canonical digest so includeDisplayMeta
	// toggling does not churn evidenceRevision.
	canonCharts := make([]AppliedBatchChart, len(charts))
	for i, c := range charts {
		c.RepoURL = ""
		canonCharts[i] = c
	}
	grpBytes, _ := json.Marshal(canonicalGroup{Resources: resources, Charts: canonCharts})
	grpDigest := sha256.Sum256(grpBytes)

	h := sha256.New()
	_, _ = fmt.Fprintf(h, "p=%s\nr=%s\ns=%x\nc=%s\ng=%x\n", profileUID, registrationUID, sumDigest, configUID, grpDigest)
	return "ev:" + hex.EncodeToString(h.Sum(nil))[:16]
}
