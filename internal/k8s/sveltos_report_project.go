package k8s

import (
	"context"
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
// caller's authorized view under EvaluateClusterReportAccess while memoizing
// policy decisions and owner profile/summary lookups across a single request.
type SveltosReportProjector struct {
	conn      *Connection
	verb      string
	checker   ReportAccessChecker
	hasPolicy bool

	decisionByNS      map[string]ReportAccessDecision
	structureFallback bool
	profileByKey       map[sveltosOwnerKey]*unstructured.Unstructured
	profileSeen        map[sveltosOwnerKey]bool
	summaryIndexByNS   map[string]map[sveltosSummaryKey][]*unstructured.Unstructured
	summaryConclusive  map[string]bool
	summaryCheckedByNS map[string]bool
}

// NewSveltosReportProjectorWithPolicy returns a request-scoped ClusterReport
// projector backed by EvaluateClusterReportAccess and the request's shared SAR budget.
func NewSveltosReportProjectorWithPolicy(conn *Connection, verb string, checker ReportAccessChecker) *SveltosReportProjector {
	return &SveltosReportProjector{
		conn:      conn,
		verb:      verb,
		checker:   checker,
		hasPolicy: true,
	}
}

// NewSveltosReportProjector returns a request-scoped ClusterReport projector
// for callers that have already admitted the namespace under clustersummaries
// and only supply an exact clusterreports check callback. A nil canExact
// callback treats every caller as a full ClusterReport reader (local / no-auth mode).
func NewSveltosReportProjector(conn *Connection, verb string, canExact func(namespace, verb string) bool) *SveltosReportProjector {
	if canExact == nil {
		return NewSveltosReportProjectorWithPolicy(conn, verb, ReportAccessChecker{Unauthenticated: true})
	}
	return NewSveltosReportProjectorWithPolicy(conn, verb, ReportAccessChecker{
		Cached: func(_, resource, _, _ string) (bool, bool) {
			if resource == "clustersummaries" {
				return true, true
			}
			return false, false
		},
		Check: func(_ context.Context, _, resource, namespace, v string) (bool, bool) {
			if resource == "clustersummaries" {
				return true, true
			}
			return canExact(namespace, v), true
		},
	})
}

// SeedAccess pre-populates memoized namespace decisions from a batch
// EvaluateClusterReportAccessNamespaces result so per-object projection never
// repeats admission SARs.
func (p *SveltosReportProjector) SeedAccess(access ReportNamespaceAccess) {
	if p == nil {
		return
	}
	if p.decisionByNS == nil {
		p.decisionByNS = make(map[string]ReportAccessDecision)
	}
	if access.ClusterWideFull {
		p.checker.Unauthenticated = true
		return
	}
	for _, ns := range access.FullRedacted {
		p.decisionByNS[ns] = ReportAccessDecision{Tier: ReportAccessFullRedacted, Checked: true}
	}
	for _, ns := range access.SummaryD1 {
		p.decisionByNS[ns] = ReportAccessDecision{Tier: ReportAccessSummaryD1, Checked: true}
	}
	for _, ns := range access.StructureOnly {
		p.decisionByNS[ns] = ReportAccessDecision{Tier: ReportAccessStructure, Checked: false}
		p.structureFallback = true
	}
	for _, ns := range access.Denied {
		p.decisionByNS[ns] = ReportAccessDecision{Tier: ReportAccessDenied, Checked: true}
	}
	for _, ns := range access.Unchecked {
		p.decisionByNS[ns] = ReportAccessDecision{Tier: ReportAccessDenied, Checked: false}
	}
	if access.ClusterWideExactUnchecked {
		p.structureFallback = true
		// Cluster-wide exact check failed; fail closed to Tier 3 without starting more exact SARs.
		p.checker.Check = func(_ context.Context, _, resource, _, _ string) (bool, bool) {
			if resource == "clustersummaries" {
				return true, true
			}
			return false, false
		}
	}
}

// StructureFallback reports whether any projected ClusterReport fell back to
// Tier 3 (structure-only) because the exact clusterreports check could not complete.
func (p *SveltosReportProjector) StructureFallback() bool {
	return p != nil && p.structureFallback
}

// CanRead reports whether the caller is authorized to observe ClusterReport
// existence in u's namespace without deep-copying or projecting report content.
func (p *SveltosReportProjector) CanRead(ctx context.Context, u *unstructured.Unstructured) bool {
	if !k8score.IsSveltosClusterReport(u) {
		return true
	}
	return p.decisionForNamespace(ctx, u.GetNamespace()).Allowed()
}

// Project projects u to the caller's authorized view. Non-ClusterReport objects
// are returned unchanged. Returns nil for a ClusterReport the caller is denied.
func (p *SveltosReportProjector) Project(ctx context.Context, u *unstructured.Unstructured) *unstructured.Unstructured {
	projected, _, _ := p.ProjectWithPlanOptions(ctx, u)
	return projected
}

// ProjectWithDetail projects u to the caller's authorized view and returns its
// PlanDetailLevel ("" for non-ClusterReport objects).
func (p *SveltosReportProjector) ProjectWithDetail(ctx context.Context, u *unstructured.Unstructured) (*unstructured.Unstructured, sveltos.PlanDetailLevel) {
	projected, opts, decision := p.ProjectWithPlanOptions(ctx, u)
	if !k8score.IsSveltosClusterReport(u) || !decision.Allowed() {
		return projected, ""
	}
	return projected, opts.Detail
}

// ProjectWithPlanOptions evaluates EvaluateClusterReportAccess for u's
// namespace, projects u according to its tier and D1 rules, and returns the
// matching ReadPlanOptions for deriving ReportDrawerFacts. Non-ClusterReport
// objects are returned unchanged with ReportAccessFullRedacted.
func (p *SveltosReportProjector) ProjectWithPlanOptions(ctx context.Context, u *unstructured.Unstructured) (*unstructured.Unstructured, sveltos.ReadPlanOptions, ReportAccessDecision) {
	if !k8score.IsSveltosClusterReport(u) {
		return u, sveltos.ReadPlanOptions{}, ReportAccessDecision{Tier: ReportAccessFullRedacted, Checked: true}
	}
	decision := p.decisionForNamespace(ctx, u.GetNamespace())
	switch decision.Tier {
	case ReportAccessDenied:
		return nil, sveltos.ReadPlanOptions{}, decision
	case ReportAccessFullRedacted:
		return k8score.RedactSveltosReportCopy(u, aicontext.RedactSecrets),
			sveltos.ReadPlanOptions{Detail: sveltos.PlanDetailFull, Redact: aicontext.RedactSecrets},
			decision
	case ReportAccessStructure:
		p.structureFallback = true
		return k8score.ProjectSveltosReportStructureCopy(u),
			sveltos.ReadPlanOptions{Detail: sveltos.PlanDetailStructure, StructureReason: sveltos.PlanStructureAccessCheckIncomplete},
			decision
	default: // ReportAccessSummaryD1
		switch p.resolveOwnerState(ctx, u) {
		case reportOwnerPlain:
			return k8score.RedactSveltosReportCopy(u, aicontext.RedactSecrets),
				sveltos.ReadPlanOptions{Detail: sveltos.PlanDetailFull, Redact: aicontext.RedactSecrets},
				decision
		case reportOwnerSecretSource:
			return k8score.RedactSveltosReportSecretSourceCopy(u),
				sveltos.ReadPlanOptions{Detail: sveltos.PlanDetailFull, WithholdSecretSource: true, Redact: aicontext.RedactSecrets},
				decision
		default:
			return k8score.ProjectSveltosReportStructureCopy(u),
				sveltos.ReadPlanOptions{Detail: sveltos.PlanDetailStructure, StructureReason: sveltos.PlanStructureOwnerUnresolved},
				decision
		}
	}
}

// ProjectList projects every Sveltos ClusterReport in items without mutating
// the input slice when no ClusterReport is present. Denied ClusterReports are
// excluded from the returned slice.
func (p *SveltosReportProjector) ProjectList(ctx context.Context, items []*unstructured.Unstructured) []*unstructured.Unstructured {
	if len(items) == 0 {
		return items
	}
	var out []*unstructured.Unstructured
	for i, u := range items {
		if !k8score.IsSveltosClusterReport(u) {
			if out != nil {
				out = append(out, u)
			}
			continue
		}
		if out == nil {
			out = make([]*unstructured.Unstructured, 0, len(items))
			out = append(out, items[:i]...)
		}
		if projected := p.Project(ctx, u); projected != nil {
			out = append(out, projected)
		}
	}
	if out != nil {
		return out
	}
	return items
}

func (p *SveltosReportProjector) decisionForNamespace(ctx context.Context, ns string) ReportAccessDecision {
	if p == nil || !p.hasPolicy || p.checker.Unauthenticated {
		return ReportAccessDecision{Tier: ReportAccessFullRedacted, Checked: true}
	}
	if p.decisionByNS == nil {
		p.decisionByNS = make(map[string]ReportAccessDecision)
	}
	if d, seen := p.decisionByNS[ns]; seen {
		return d
	}
	d := EvaluateClusterReportAccess(ctx, p.checker, ns, p.verb)
	p.decisionByNS[ns] = d
	return d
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
		summaries, conclusive := p.lookupMatchingSummaries(ctx, dc, report, ownerKind, ownerNS, ownerName, ownerUID)
		if !conclusive {
			return reportOwnerUnresolved
		}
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
		summaries, conclusive := p.lookupMatchingSummaries(ctx, dc, report, ownerKind, ownerNS, ownerName, checkUID)
		if !conclusive {
			return reportOwnerUnresolved
		}
		for _, s := range summaries {
			if sveltos.ProfileReadsSecret(s) {
				return reportOwnerSecretSource
			}
		}
	}
	summaries, conclusive := p.lookupMatchingSummaries(ctx, dc, report, ownerKind, ownerNS, ownerName, "")
	if !conclusive {
		return reportOwnerUnresolved
	}
	for _, s := range summaries {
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
) ([]*unstructured.Unstructured, bool) {
	ns := report.GetNamespace()
	if ns == "" {
		return nil, false
	}
	repTarget, hasRepTarget := sveltos.ReportTarget(report)
	if !hasRepTarget {
		return nil, false
	}
	idx, conclusive := p.summaryIndexForNamespace(ctx, dc, report.GetAPIVersion(), ns)
	if !conclusive {
		return nil, false
	}
	return idx[sveltosSummaryKey{
		ownerKind:      ownerKind,
		ownerNamespace: ownerNS,
		ownerName:      ownerName,
		ownerUID:       ownerUID,
		targetKey:      repTarget.Key(),
	}], true
}

func (p *SveltosReportProjector) summaryIndexForNamespace(
	ctx context.Context,
	dc *DynamicResourceCache,
	reportAPIVersion, ns string,
) (map[sveltosSummaryKey][]*unstructured.Unstructured, bool) {
	if p.summaryIndexByNS == nil {
		p.summaryIndexByNS = make(map[string]map[sveltosSummaryKey][]*unstructured.Unstructured)
		p.summaryConclusive = make(map[string]bool)
		p.summaryCheckedByNS = make(map[string]bool)
	}
	if p.summaryCheckedByNS[ns] {
		return p.summaryIndexByNS[ns], p.summaryConclusive[ns]
	}
	p.summaryCheckedByNS[ns] = true
	sumGVR := p.resolveSveltosGVR(reportAPIVersion, "ClusterSummary", "clustersummaries")
	var (
		list []*unstructured.Unstructured
		err  error
	)
	if dc.IsNamespaceSynced(sumGVR, ns) {
		list, err = dc.ListReadOnly(sumGVR, ns)
	} else {
		if ctx.Err() != nil {
			return nil, false
		}
		list, err = dc.ListBlockingReadOnlyContext(ctx, sumGVR, ns, dc.ObjectReadSyncWait())
		if ctx.Err() != nil || !dc.IsNamespaceSynced(sumGVR, ns) {
			return nil, false
		}
	}
	if err != nil {
		return nil, false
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
	p.summaryConclusive[ns] = true
	return idx, true
}
