package k8s

import (
	"context"
	"slices"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"

	aicontext "github.com/skyhook-io/radar/pkg/ai/context"
	"github.com/skyhook-io/radar/pkg/k8score"
	"github.com/skyhook-io/radar/pkg/sveltos"
)

type sveltosReportOwnerState int

const (
	reportOwnerUnresolved sveltosReportOwnerState = iota
	reportOwnerPlain
	reportOwnerSecretSource
)

type sveltosOwnerKey struct {
	kind, namespace, name string
}

type sveltosSummaryKey struct {
	ownerKind      string
	ownerNamespace string
	ownerName      string
	ownerUID       string
	targetKey      sveltos.TargetKey
}

// SveltosReportProjector projects config.projectsveltos.io ClusterReports to a
// caller's authorized view while memoizing exact-access checks and owner
// profile/summary lookups across a single request.
type SveltosReportProjector struct {
	conn     *Connection
	verb     string
	canExact func(namespace, verb string) bool

	exactByNS        map[string]bool
	profileByKey     map[sveltosOwnerKey]*unstructured.Unstructured
	profileSeen      map[sveltosOwnerKey]bool
	summaryIndexByNS map[string]map[sveltosSummaryKey][]*unstructured.Unstructured
	summaryWarmed    map[string]bool
}

// NewSveltosReportProjector returns a request-scoped ClusterReport projector.
// A nil canExact callback treats every caller as a full ClusterReport reader
// (local / no-auth mode).
func NewSveltosReportProjector(conn *Connection, verb string, canExact func(namespace, verb string) bool) *SveltosReportProjector {
	return &SveltosReportProjector{
		conn:     conn,
		verb:     verb,
		canExact: canExact,
	}
}

// Project projects u to the caller's authorized view. Non-ClusterReport objects
// are returned unchanged.
func (p *SveltosReportProjector) Project(ctx context.Context, u *unstructured.Unstructured) *unstructured.Unstructured {
	projected, _ := p.ProjectWithDetail(ctx, u)
	return projected
}

// ProjectWithDetail projects u to the caller's authorized view and returns its
// PlanDetailLevel ("" for non-ClusterReport objects).
func (p *SveltosReportProjector) ProjectWithDetail(ctx context.Context, u *unstructured.Unstructured) (*unstructured.Unstructured, sveltos.PlanDetailLevel) {
	if !k8score.IsSveltosClusterReport(u) {
		return u, ""
	}
	if p.canReadExactReport(u.GetNamespace()) {
		return k8score.RedactSveltosReportCopy(u, aicontext.RedactSecrets), sveltos.PlanDetailFull
	}
	switch p.resolveOwnerState(ctx, u) {
	case reportOwnerPlain:
		return k8score.RedactSveltosReportCopy(u, aicontext.RedactSecrets), sveltos.PlanDetailFull
	case reportOwnerSecretSource:
		return k8score.RedactSveltosReportSecretSourceCopy(u), sveltos.PlanDetailFull
	default:
		return k8score.ProjectSveltosReportStructureCopy(u), sveltos.PlanDetailStructure
	}
}

// ProjectList projects every Sveltos ClusterReport in items without mutating
// the input slice when no ClusterReport is present.
func (p *SveltosReportProjector) ProjectList(ctx context.Context, items []*unstructured.Unstructured) []*unstructured.Unstructured {
	if len(items) == 0 {
		return items
	}
	var out []*unstructured.Unstructured
	for i, u := range items {
		if !k8score.IsSveltosClusterReport(u) {
			continue
		}
		if out == nil {
			out = slices.Clone(items)
		}
		out[i] = p.Project(ctx, u)
	}
	if out != nil {
		return out
	}
	return items
}

func (p *SveltosReportProjector) canReadExactReport(ns string) bool {
	if p == nil || p.canExact == nil {
		return true
	}
	if p.exactByNS == nil {
		p.exactByNS = make(map[string]bool)
	}
	if allowed, seen := p.exactByNS[ns]; seen {
		return allowed
	}
	allowed := p.canExact(ns, p.verb)
	p.exactByNS[ns] = allowed
	return allowed
}

func (p *SveltosReportProjector) resolveOwnerState(ctx context.Context, report *unstructured.Unstructured) sveltosReportOwnerState {
	ownerKind, ownerNS, ownerName, ownerUID, hasOwner := sveltos.ReportOwner(report)
	if !hasOwner || p.conn == nil {
		return reportOwnerUnresolved
	}
	dc := p.conn.DynamicResourceCache()
	if dc == nil || dc.IsStopped() {
		return reportOwnerUnresolved
	}

	prof := p.lookupProfile(ctx, dc, report.GetAPIVersion(), ownerKind, ownerNS, ownerName)
	if prof != nil && ownerUID != "" && string(prof.GetUID()) != ownerUID {
		prof = nil
	}
	if prof != nil && sveltos.ProfileReadsSecret(prof) {
		return reportOwnerSecretSource
	}

	if prof == nil {
		if ownerUID == "" {
			return reportOwnerUnresolved
		}
		summaries := p.lookupMatchingSummaries(ctx, dc, report, ownerKind, ownerNS, ownerName, ownerUID, true)
		hasUsableSpec := false
		for _, s := range summaries {
			if sveltos.ProfileReadsSecret(s) {
				return reportOwnerSecretSource
			}
			if sveltos.HasEmbeddedProfileSpec(s) {
				hasUsableSpec = true
			}
		}
		if hasUsableSpec {
			return reportOwnerPlain
		}
		return reportOwnerUnresolved
	}

	checkUID := ownerUID
	if checkUID == "" {
		checkUID = string(prof.GetUID())
	}
	if checkUID != "" {
		for _, s := range p.lookupMatchingSummaries(ctx, dc, report, ownerKind, ownerNS, ownerName, checkUID, false) {
			if sveltos.ProfileReadsSecret(s) {
				return reportOwnerSecretSource
			}
		}
	}
	for _, s := range p.lookupMatchingSummaries(ctx, dc, report, ownerKind, ownerNS, ownerName, "", false) {
		if sveltos.ProfileReadsSecret(s) {
			return reportOwnerSecretSource
		}
	}
	return reportOwnerPlain
}

func (p *SveltosReportProjector) resolveSveltosGVR(reportAPIVersion, kind, fallbackResource string) schema.GroupVersionResource {
	if p.conn != nil && p.conn.Discovery() != nil {
		if gvr, ok := p.conn.Discovery().GetGVRWithGroup(kind, sveltos.ConfigGroup); ok {
			return gvr
		}
	}
	version := "v1beta1"
	if _, v, ok := strings.Cut(reportAPIVersion, "/"); ok && v != "" {
		version = v
	}
	return schema.GroupVersionResource{
		Group:    sveltos.ConfigGroup,
		Version:  version,
		Resource: fallbackResource,
	}
}

func (p *SveltosReportProjector) lookupProfile(
	ctx context.Context,
	dc *DynamicResourceCache,
	reportAPIVersion, kind, namespace, name string,
) *unstructured.Unstructured {
	key := sveltosOwnerKey{kind: kind, namespace: namespace, name: name}
	if p.profileSeen == nil {
		p.profileByKey = make(map[sveltosOwnerKey]*unstructured.Unstructured)
		p.profileSeen = make(map[sveltosOwnerKey]bool)
	}
	if p.profileSeen[key] {
		return p.profileByKey[key]
	}
	p.profileSeen[key] = true

	resource := "clusterprofiles"
	if kind == "Profile" {
		resource = "profiles"
	}
	gvr := p.resolveSveltosGVR(reportAPIVersion, kind, resource)
	if obj, found, ok := dc.ReadableObject(gvr, namespace, name); ok {
		if found {
			p.profileByKey[key] = obj
		}
		return p.profileByKey[key]
	}
	if ctx.Err() != nil {
		return nil
	}
	if err := dc.EnsureWatchingContext(ctx, gvr, namespace); err != nil {
		return nil
	}
	waitCtx, cancel := context.WithTimeout(ctx, dc.ObjectReadSyncWait())
	dc.WaitForSyncContext(waitCtx, gvr, namespace)
	cancel()
	if obj, found, ok := dc.ReadableObject(gvr, namespace, name); ok && found {
		p.profileByKey[key] = obj
	}
	return p.profileByKey[key]
}

func (p *SveltosReportProjector) lookupMatchingSummaries(
	ctx context.Context,
	dc *DynamicResourceCache,
	report *unstructured.Unstructured,
	ownerKind, ownerNS, ownerName, ownerUID string,
	warmIfUnsynced bool,
) []*unstructured.Unstructured {
	ns := report.GetNamespace()
	if ns == "" {
		return nil
	}
	repTarget, hasRepTarget := sveltos.ReportTarget(report)
	if !hasRepTarget {
		return nil
	}
	idx := p.summaryIndexForNamespace(ctx, dc, report.GetAPIVersion(), ns, warmIfUnsynced)
	if len(idx) == 0 {
		return nil
	}
	return idx[sveltosSummaryKey{
		ownerKind:      ownerKind,
		ownerNamespace: ownerNS,
		ownerName:      ownerName,
		ownerUID:       ownerUID,
		targetKey:      repTarget.Key(),
	}]
}

func (p *SveltosReportProjector) summaryIndexForNamespace(
	ctx context.Context,
	dc *DynamicResourceCache,
	reportAPIVersion, ns string,
	warmIfUnsynced bool,
) map[sveltosSummaryKey][]*unstructured.Unstructured {
	if p.summaryIndexByNS == nil {
		p.summaryIndexByNS = make(map[string]map[sveltosSummaryKey][]*unstructured.Unstructured)
		p.summaryWarmed = make(map[string]bool)
	}
	if idx, ok := p.summaryIndexByNS[ns]; ok {
		return idx
	}
	sumGVR := p.resolveSveltosGVR(reportAPIVersion, "ClusterSummary", "clustersummaries")
	var (
		list []*unstructured.Unstructured
		err  error
	)
	switch {
	case dc.IsNamespaceSynced(sumGVR, ns):
		p.summaryWarmed[ns] = true
		list, err = dc.ListReadOnly(sumGVR, ns)
	case warmIfUnsynced && !p.summaryWarmed[ns]:
		p.summaryWarmed[ns] = true
		if ctx.Err() != nil {
			return nil
		}
		list, err = dc.ListBlockingReadOnlyContext(ctx, sumGVR, ns, dc.ObjectReadSyncWait())
		if ctx.Err() != nil {
			return nil
		}
	default:
		return nil
	}
	if err != nil {
		return nil
	}
	idx := make(map[sveltosSummaryKey][]*unstructured.Unstructured, len(list))
	for _, s := range list {
		if s == nil || s.GetNamespace() != ns {
			continue
		}
		sk, sns, sname, suid, ok := sveltos.SummaryOwner(s)
		if !ok {
			continue
		}
		st, ok := sveltos.SummaryTarget(s)
		if !ok {
			continue
		}
		key := sveltosSummaryKey{
			ownerKind:      sk,
			ownerNamespace: sns,
			ownerName:      sname,
			ownerUID:       suid,
			targetKey:      st.Key(),
		}
		idx[key] = append(idx[key], s)
	}
	p.summaryIndexByNS[ns] = idx
	return idx
}
