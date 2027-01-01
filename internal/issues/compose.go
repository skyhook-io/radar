package issues

import (
	"log"
	"sort"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/pkg/issuesapi"
	"github.com/skyhook-io/radar/pkg/karpenter"
)

// Provider abstracts the data sources Compose needs. Implementations
// in production come from the in-process radar caches; tests can
// inject fakes without standing up an informer stack.
type Provider interface {
	DetectProblems(namespaces []string) []k8s.Detection
	DetectDynamicTerminatingProblems(namespaces []string, canList func(group, resource, namespace string) bool) []k8s.Detection
	DetectCAPIProblems(namespaces []string) []k8s.Detection
	// DetectGitOpsProblems returns failing ArgoCD Applications and Flux
	// Kustomizations/HelmReleases — the reconciler-health failure class the
	// generic CRD-condition fallback structurally can't read (Argo encodes
	// health/sync outside status.conditions). Surfaced under SourceProblem.
	DetectGitOpsProblems(namespaces []string) []k8s.Detection
	// DetectMissingRefs returns missing-reference problems (Pod→missing
	// PVC/CM/Secret/SA or required key, HPA→missing target, Ingress→missing backend, etc.)
	// plus webhook-config refs. Surfaced under SourceMissingRef so agents
	// can filter the "direct config error" category separately from the
	// workload-state-based SourceProblem signals.
	DetectMissingRefs(namespaces []string) []k8s.Detection
	// DetectScheduling returns placement/admission/post-bind failures —
	// unschedulable Pods (with the offending node constraint resolved),
	// admission rejections (quota/LimitRange/PodSecurity/webhook, where no
	// Pod exists), and pods stuck post-bind (CNI/volume). Surfaced under
	// SourceScheduling so agents/UI can isolate "why won't this run".
	DetectScheduling(namespaces []string) []k8s.Detection
	// CRD-condition fallback inputs. The ReadOnly lists return cached objects,
	// which callers must not modify.
	WatchedDynamic() []schema.GroupVersionResource
	ListDynamicReadOnly(gvr schema.GroupVersionResource, namespace string) ([]*unstructured.Unstructured, error)
	// ListDynamicAllNamespacesReadOnly unions a namespaced CRD's objects across every
	// watched scope (cluster-wide and/or per-namespace informers). Used ONLY on
	// the cluster-wide-intent path (no namespace filter ⇒ caller is cluster-wide
	// authorized), where a plain ListDynamicReadOnly(gvr,"") would read only a
	// cluster-wide informer and silently drop namespace-scoped contents.
	ListDynamicAllNamespacesReadOnly(gvr schema.GroupVersionResource) ([]*unstructured.Unstructured, error)
	KindForGVR(gvr schema.GroupVersionResource) string
}

type dynamicScopeProvider interface {
	NamespacedForGVR(gvr schema.GroupVersionResource) (bool, bool)
}

// dynamicSyncProvider reports whether a dynamic list for gvr in namespace is
// authoritative. ListDynamic answers from an informer that has not synced yet
// with an empty list and no error, so a detector that reads absence as
// evidence must ask.
type dynamicSyncProvider interface {
	DynamicNamespaceSynced(gvr schema.GroupVersionResource, namespace string) bool
}

// ComposeStats reports anything the caller would want to surface
// alongside the issue list — currently CEL-filter eval-error
// counters so the caller can distinguish "filter excluded
// everything" from "cluster has nothing matching."
type ComposeStats struct {
	FilterErrors      int
	FilterErrorSample string
	// TotalMatched is the count of issues that survived ALL filters
	// (severity, source, kind, namespace, CEL) but BEFORE the Limit
	// truncation. Surfaced so the hub aggregator + agents + UI can
	// distinguish "this cluster had 500 issues; we returned 200" from
	// "this cluster had 200." Equal to len(returned slice) when no
	// truncation occurred.
	TotalMatched int
	// Unchecked lists the sources Compose couldn't fully read for this
	// caller, so their issues may be missing from the result.
	Unchecked              []issuesapi.UncheckedSource
	schedulingAvailability map[string]string
}

// ListResponse is the canonical base /api/issues + MCP `issues` response shape.
// HTTP and MCP both build from NewListResponse so the shared fields can't drift
// between them (and the hub mirrors one shape). Callers may add
// surface-specific fields such as Visibility, MCP NarrowHint, or MCP per-issue
// correlation markers.
type ListResponse = issuesapi.Response

// NewListResponse fills the shared fields from a Compose result. out==nil
// becomes [] so the wire always carries a JSON array, never null.
func NewListResponse(out []Issue, stats ComposeStats) ListResponse {
	if out == nil {
		out = []Issue{}
	}
	return ListResponse{
		Issues:            out,
		Total:             len(out),
		TotalMatched:      stats.TotalMatched,
		FilterErrors:      stats.FilterErrors,
		FilterErrorSample: stats.FilterErrorSample,
		UncheckedSources:  stats.Unchecked,
	}
}

// Compose runs the curated operational sources and merges their output.
// Backward-compatible signature for callers that don't care about stats.
func Compose(p Provider, f Filters) []Issue {
	out, _ := ComposeWithStats(p, f)
	return out
}

// ComposeWithStats does the same work as Compose but also returns
// counters the caller may want to forward — currently the per-row
// CEL filter eval-error count + first error sample. Sort order is
// severity desc, then last-seen desc, then kind/ns/name for stable
// tiebreaks.
func ComposeWithStats(p Provider, f Filters) ([]Issue, ComposeStats) {
	// Negative Limit is the "uncapped" sentinel: callers that need the
	// full matched set (per-resource issue indexes for /api/ai list +
	// search summaryContext) pass NoLimit so a 5000-issue cluster
	// doesn't silently drop counts for resources whose issues fall in
	// the tail beyond MaxLimit. Zero still maps to DefaultLimit so the
	// public /api/issues + MCP issues_list keep their tight caps.
	limit, uncapped := normalizedLimit(f.Limit)
	f.Limit = limit

	out := make([]Issue, 0, 64)
	now := time.Now()

	// issues = "what's broken right now" — the curated operational
	// sources, always composed. Raw Warning events live in get_events /
	// the timeline; Kyverno / policy posture lives with audit/compliance;
	// static best-practice findings live in audit. None of those belong in
	// the live-failure stream, so they are deliberately NOT sources here.
	// `source` survives only as an output label on each row (+ CEL filter),
	// not as an input filter — detection provenance is not a triage axis.

	// ---- 1. Collect flat evidence from every curated source ----------
	// emit drops info-severity problems: those are inert/posture findings
	// (deprecated-RBAC residue, singleton-StatefulSet headless-DNS trivia) —
	// classified honestly at the Problem layer for other surfaces, but NOT part
	// of the live "what's broken now" issue stream. Issues stays critical|warning.
	// Correlated capacity relevance is derived from cluster-scoped NodePool
	// state; folding it into the wire flag for a caller who cannot list
	// NodePools would let them probe hidden pool specs by varying pod specs.
	// Checked lazily so composes without any correlated detection don't pay
	// (or record) a NodePool access check.
	correlationChecked, correlationAllowed := false, false
	canFoldCorrelation := func() bool {
		if !correlationChecked {
			correlationAllowed = canReadKarpenterKind(f, karpenter.Group, karpenter.NodePoolKind)
			correlationChecked = true
		}
		return correlationAllowed
	}
	canList := func(group, resource, namespace string) bool {
		return f.CanReadEvidence != nil && f.CanReadEvidence(EvidenceRead{Group: group, Resource: resource, Namespace: namespace, Verb: "list"})
	}
	finalizerObservations := map[string]finalizerObservation{}
	emit := func(ps []k8s.Detection, source Source) {
		for _, pr := range ps {
			// An idle backend is harmless until the API server needs it: behind a
			// fail-closed webhook it blocks requests, and the row is elevated below.
			if pr.Severity == "info" && !(pr.Fingerprint == k8s.DaemonSetNoNodesFingerprint && backsFailClosedWebhook(p, pr.Namespace, pr.Name)) {
				continue
			}
			if pr.CapacityRelevantCorrelated && canFoldCorrelation() {
				pr.CapacityRelevant = true
			}
			if ref := pr.DiagnosisSource; ref != nil && f.CanReadRelated != nil {
				gv, err := schema.ParseGroupVersion(ref.APIVersion)
				if err != nil || !f.CanReadRelated(Ref{Group: gv.Group, Kind: ref.Kind, Namespace: ref.Namespace, Name: ref.Name}) {
					pr.Cause, pr.Action, pr.Hazard = "", "", ""
					pr.ActionPrimary, pr.ActionSecondaryTitle, pr.ActionSecondary = "", "", nil
				}
			}
			if len(pr.TerminatingFinalizers) > 0 {
				pr = enrichTerminatingProblem(pr, p, canList, finalizerObservations)
			}
			out = append(out, fromProblem(pr, now, source))
		}
	}
	var unchecked uncheckedSet
	recordUnloadedTypedKinds(p, f, &unchecked)
	emit(p.DetectProblems(f.Namespaces), SourceProblem) // hardcoded per-kind checks
	if f.CanReadEvidence != nil {
		emit(p.DetectDynamicTerminatingProblems(f.Namespaces, canList), SourceProblem)
	}
	emit(p.DetectCAPIProblems(f.Namespaces), SourceProblem)   // Cluster API
	emit(p.DetectGitOpsProblems(f.Namespaces), SourceProblem) // Argo/Flux reconciler health
	emit(p.DetectMissingRefs(f.Namespaces), SourceMissingRef) // dangling by-name refs
	emit(p.DetectScheduling(f.Namespaces), SourceScheduling)  // placement/admission/post-bind
	karpenterIssues, karpenterOwnedSubjects := detectKarpenterIssues(p, f, &unchecked)
	out = append(out, karpenterIssues...)
	out = append(out, detectKueueIssues(p, f, &unchecked)...)
	out = append(out, detectGenericCRDIssues(p, f, karpenterOwnedSubjects, out, &unchecked)...) // generic CRD .status.conditions
	out = foldDeletingConditions(out)
	out = elevateAdmissionWebhookBackendSeverity(out, p)

	// ---- 2. Evidence-level transforms (operate on flat rows) ---------
	// RBAC gating on the underlying resource, and dedup that compares child
	// symptoms against parent rollups across member pods — both need the flat
	// rows, so they run BEFORE grouping and BEFORE the public filters.
	out = applyCallerAccess(out, f, f.OnEvidenceWithheld)
	out = redactUnreadableRelatedRefs(out, f.CanReadRelated)
	out = foldCertificateRequests(out)
	out = dedupePodSchedulingOverProblem(out)
	// Same-resource structural-root → symptom: fold a pod's runtime symptom into
	// the dangling-ref that caused it, and an autoscaler's condition into its
	// missing target. Runs before the workload-rollup pass so the single richest
	// child (the missing-ref root) is what reaches rollup suppression.
	out = dedupeContainerWaitingOverMissingRef(out)
	out = dedupeHPAOverMissingTarget(out)
	out = dedupeRepeatedCronJobFailureOverChild(out)
	out = dedupeWorkloadDegradedOverChild(out)
	var schedulingAvailability map[string]string
	if provider, ok := p.(*CacheProvider); ok && f.FoldSchedulingAvailability {
		schedulingAvailability = provider.schedulingAvailabilityCauses(out, f.CanReadEvidence)
	}
	out = dedupeConditionOverMissingRef(out)
	out = dedupePVCPendingOverMissingRef(out)

	// ---- 3. Shape: fold to the public grouped model ------------------
	// A grouped row's Kind/Name is the SUBJECT (the owner a 50-pod crashloop
	// rolls up to) and Count is the affected-resource fan-out excluding that
	// subject. Folding before the public filters is what makes kind= match the
	// subject and count> match the fan-out — filtering the flat evidence first
	// would drop a pod-evidenced Deployment issue under kind=Deployment and
	// never see a fan-out count.
	flatForContext := out
	groupedForContext := []Issue(nil)
	if f.Grouped {
		out = GroupIssues(out)
		groupedForContext = out
	}
	out = enrichDiagnosticContextAuthorized(out, flatForContext, groupedForContext, p, f.CanReadClusterScoped)
	out = enrichAdmissionWebhookCandidates(out, p, podTemplateAccess{f.CanReadClusterScoped, f.CanReadRelated})
	if !f.SkipPodTemplateContext {
		out = enrichChaosMeshContext(out, flatForContext, p, chaosAccess{cluster: f.CanReadClusterScoped, related: f.CanReadRelated, evidence: f.CanReadEvidence}, f.Grouped)
		out = enrichPodTemplateContext(out, flatForContext, p, podTemplateAccess{f.CanReadClusterScoped, f.CanReadRelated}, f.Grouped, Ref{})
	}

	out, stats := finalizeShapedIssues(out, f, !f.Grouped, uncapped)
	stats.Unchecked = unchecked.list()
	stats.schedulingAvailability = schedulingAvailability
	return out, stats
}

// applyCallerAccess drops the rows the caller may not see and reduces those
// they may see only in part.
func applyCallerAccess(list []Issue, f Filters, onWithheld func(Issue)) []Issue {
	list = applyClusterScopedAccess(list, f)
	list = applySubjectAccess(list, f.CanReadSubject)
	list = applyOwnerAccess(list, f)
	return applyEvidenceAccess(list, f.CanReadEvidence, f.AllowUnfilteredEvidence, onWithheld)
}

// MergeExternalIssues adds already-shaped issue rows from handler-owned data
// sources, then applies the public filters, sort, and cap. `base` must already
// have gone through ComposeWithStats with the same structural filters except
// Limit=NoLimit and Filter=nil; CEL is evaluated here against the final public
// shape after duplicate-env aggregation and external rows are merged.
func MergeExternalIssues(base []Issue, baseStats ComposeStats, f Filters, extras []Issue) ([]Issue, ComposeStats) {
	limit, uncapped := normalizedLimit(f.Limit)
	f.Limit = limit
	if f.Grouped {
		base = aggregateDuplicateEnvIssues(base)
	}

	out := make([]Issue, 0, len(base)+len(extras))
	out = append(out, base...)
	out = append(out, extras...)
	out, mergedStats := filterShapedIssues(out, f)
	sort.SliceStable(out, func(i, j int) bool { return lessIssue(out[i], out[j]) })

	stats := baseStats
	stats.FilterErrors += mergedStats.FilterErrors
	if stats.FilterErrorSample == "" {
		stats.FilterErrorSample = mergedStats.FilterErrorSample
	}
	stats.TotalMatched = len(out)
	if !uncapped && len(out) > f.Limit {
		out = out[:f.Limit]
	}
	return out, stats
}

func normalizedLimit(limit int) (int, bool) {
	uncapped := limit < 0
	if limit == 0 {
		limit = DefaultLimit
	}
	if !uncapped && limit > MaxLimit {
		limit = MaxLimit
	}
	return limit, uncapped
}

func finalizeShapedIssues(out []Issue, f Filters, sortOut bool, uncapped bool) ([]Issue, ComposeStats) {
	out, stats := filterShapedIssues(out, f)
	if sortOut {
		sort.SliceStable(out, func(i, j int) bool { return lessIssue(out[i], out[j]) })
	}
	stats.TotalMatched = len(out)
	if !uncapped && len(out) > f.Limit {
		out = out[:f.Limit]
	}
	return out, stats
}

func filterShapedIssues(out []Issue, f Filters) ([]Issue, ComposeStats) {
	for idx := range out {
		if !out[idx].FirstSeen.IsZero() {
			out[idx].FirstSeen = out[idx].FirstSeen.UTC()
		}
		if !out[idx].ResourceCreatedAt.IsZero() {
			out[idx].ResourceCreatedAt = out[idx].ResourceCreatedAt.UTC()
		}
		if !out[idx].LastSeen.IsZero() {
			out[idx].LastSeen = out[idx].LastSeen.UTC()
		}
		out[idx].TimingSummary = timingSummary(out[idx])
	}
	out = applyFilters(out, f) // severity + kind, against subject (grouped) or evidence (flat)
	var stats ComposeStats
	if f.Filter == nil {
		return out, stats
	}
	// CEL evaluated last so it sees the public shape. Eval errors count as
	// non-match ("missing field" semantics: zero hits + clean response, not
	// a 500); ComposeStats forwards the count + first sample so the caller
	// can distinguish "filter excluded everything" from "nothing matched."
	filtered := out[:0]
	var firstErr error
	errCount := 0
	for _, i := range out {
		ok, err := f.Filter.Match(issueToActivation(i))
		if err != nil {
			errCount++
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		if ok {
			filtered = append(filtered, i)
		}
	}
	if errCount > 0 {
		log.Printf("[issues] CEL filter eval errors: %d/%d rows; first=%v", errCount, len(out), firstErr)
		stats.FilterErrors = errCount
		if firstErr != nil {
			stats.FilterErrorSample = firstErr.Error()
		}
	}
	return filtered, stats
}
