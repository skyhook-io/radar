package prometheus

import (
	"context"
	"fmt"
	"log"
	"maps"
	"math"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/skyhook-io/radar/internal/cloud"
	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/pkg/cnpg"
	"github.com/skyhook-io/radar/pkg/k8score"
	"github.com/skyhook-io/radar/pkg/prom"
	"github.com/skyhook-io/radar/pkg/redaction"
	"github.com/skyhook-io/radar/pkg/rightsizing"
	appsv1 "k8s.io/api/apps/v1"
	autoscalingv2 "k8s.io/api/autoscaling/v2"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/types"
	listersappsv1 "k8s.io/client-go/listers/apps/v1"
)

type RightsizingScanState string

const (
	RightsizingScanComplete    RightsizingScanState = "complete"
	RightsizingScanPartial     RightsizingScanState = "partial"
	RightsizingScanUnavailable RightsizingScanState = "unavailable"
	rightsizingScanBatchSize                        = 50
)

// RightsizingScanKind pairs a workload kind with the API resource its informer
// and SubjectAccessReviews use.
type RightsizingScanKind struct {
	Kind     string
	Group    string
	Resource string
}

// RightsizingWorkloadKinds are the built-in kinds that can be sized by kind and
// name alone.
var RightsizingWorkloadKinds = []RightsizingScanKind{
	{Kind: "Deployment", Group: "apps", Resource: "deployments"},
	{Kind: "StatefulSet", Group: "apps", Resource: "statefulsets"},
	{Kind: "DaemonSet", Group: "apps", Resource: "daemonsets"},
}

// RightsizingScanKinds is the canonical set of kinds a scan walks. Both the
// REST handler and the MCP tool build their scope from this one list: a kind
// present on one surface and missing on the other is silently absent from
// results rather than reported as restricted. CloudNativePG Clusters are in it
// only where the cluster serves them, so other clusters don't read as partly
// scanned.
func RightsizingScanKinds(discovery *k8s.ResourceDiscovery) []RightsizingScanKind {
	gvr, served := discovery.GetGVRWithGroup(cnpgClusterKind, cnpg.Group)
	if !served {
		return RightsizingWorkloadKinds
	}
	return append(slices.Clip(RightsizingWorkloadKinds), RightsizingScanKind{Kind: cnpgClusterKind, Group: gvr.Group, Resource: gvr.Resource})
}

// ScanKindResource maps a workload kind to the API resource its informer and
// SubjectAccessReviews use. Authorization sites go through this rather than
// pluralizing the kind, so a resource whose plural is not kind+"s" cannot
// silently authorize against a resource that does not exist.
func ScanKindResource(kind string) string {
	for _, k := range RightsizingWorkloadKinds {
		if strings.EqualFold(k.Kind, kind) {
			return k.Resource
		}
	}
	return ""
}

// ScanAuthorizer answers what the caller's identity may list. The REST handler
// and the MCP tool differ only in how they run a SubjectAccessReview, so the
// scope policy itself — which kinds are restricted, and how a partial namespace
// answer is recorded — lives here rather than being written once per surface.
type ScanAuthorizer interface {
	// CanInAllNamespaces reports cluster-wide access to a resource.
	CanInAllNamespaces(group, resource, verb string) bool
	// FilterNamespaces returns the namespaces where the identity has access.
	FilterNamespaces(group, resource, verb string, namespaces []string) []string
}

// ResolveScanScope builds the scan scope for an identity. A nil namespaces
// means "every namespace"; a non-nil one is the already-resolved request. A
// kind readable in only some of the requested namespaces is recorded as
// restricted, so the scan reports a narrowed answer as partial rather than
// as a complete one over fewer workloads.
func ResolveScanScope(kinds []RightsizingScanKind, namespaces []string, authz ScanAuthorizer) RightsizingScanScope {
	scope := RightsizingScanScope{
		NamespacesByKind: make(map[string][]string, len(kinds)),
	}
	for _, workloadKind := range kinds {
		// A Cluster's figures are Pod metrics, which its own page also gates on
		// reading Pods.
		needsPods := workloadKind.Kind == cnpgClusterKind
		if namespaces == nil {
			if authz.CanInAllNamespaces(workloadKind.Group, workloadKind.Resource, "list") && (!needsPods || authz.CanInAllNamespaces("", "pods", "get")) {
				scope.NamespacesByKind[workloadKind.Kind] = nil
			} else {
				scope.RestrictedKinds = append(scope.RestrictedKinds, workloadKind.Kind)
			}
			continue
		}
		allowed := authz.FilterNamespaces(workloadKind.Group, workloadKind.Resource, "list", namespaces)
		if needsPods && len(allowed) > 0 {
			allowed = authz.FilterNamespaces("", "pods", "get", allowed)
		}
		if len(allowed) > 0 {
			scope.NamespacesByKind[workloadKind.Kind] = allowed
		}
		if len(allowed) < len(namespaces) {
			scope.RestrictedKinds = append(scope.RestrictedKinds, workloadKind.Kind)
		}
	}
	return scope
}

type RightsizingScanScope struct {
	NamespacesByKind map[string][]string
	RestrictedKinds  []string
}

// deniedKinds are the restricted kinds readable in no requested namespace. A
// kind readable in some of them is narrowed, not unreadable.
func (s RightsizingScanScope) deniedKinds() []string {
	var denied []string
	for _, kind := range s.RestrictedKinds {
		if _, readable := s.NamespacesByKind[kind]; !readable {
			denied = append(denied, kind)
		}
	}
	return denied
}

type RightsizingScanWarning struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

type RightsizingScanCoverage struct {
	WorkloadsDiscovered int      `json:"workloadsDiscovered"`
	WorkloadsEvaluated  int      `json:"workloadsEvaluated"`
	WorkloadsWithData   int      `json:"workloadsWithData"`
	Batches             int      `json:"batches"`
	CompletedBatches    int      `json:"completedBatches"`
	AttemptedBatches    int      `json:"attemptedBatches"`
	RestrictedKinds     []string `json:"restrictedKinds,omitempty"`
	UnavailableKinds    []string `json:"unavailableKinds,omitempty"`

	// PartiallyCachedKinds are kinds whose informer covers only some
	// namespaces, so a scope asking for "all namespaces" silently reads a
	// subset. Without this a namespace-scoped Radar reports a cluster scan of
	// one namespace as complete.
	PartiallyCachedKinds []string `json:"partiallyCachedKinds,omitempty"`

	// DaemonSetsWithoutNodes counts DaemonSets left out because their node
	// selector matches no node: no pods, nothing to size, and on managed
	// clusters dozens of them would otherwise fill the ranked list.
	DaemonSetsWithoutNodes int `json:"daemonSetsWithoutNodes,omitempty"`
	// SkippedDaemonSets names them as namespace/name, sorted, so a caller can
	// read one's retained history directly.
	SkippedDaemonSets []string `json:"-"`

	// ScannedNamespacesByKind is the requested scope narrowed to what the
	// informer cache holds, once the scan reaches the cache. A caller naming
	// the namespaces that were scanned must read them here rather than from
	// its own request, which the cache can be narrower than.
	ScannedNamespacesByKind map[string][]string `json:"-"`

	deniedKinds []string
}

func (c RightsizingScanCoverage) kindsInScope() int {
	kinds := len(RightsizingWorkloadKinds)
	if _, scanned := c.ScannedNamespacesByKind[cnpgClusterKind]; scanned || slices.Contains(c.RestrictedKinds, cnpgClusterKind) {
		kinds++
	}
	return kinds
}

type RightsizingScanWorkload struct {
	Kind string `json:"kind"`
	// Group is set for a CloudNativePG Cluster, whose kind Cluster API shares.
	Group        string           `json:"group,omitempty"`
	Namespace    string           `json:"namespace"`
	Name         string           `json:"name"`
	Replicas     int              `json:"replicas"`
	ScaledToZero bool             `json:"scaledToZero"`
	ManagedBy    *WorkloadManager `json:"managedBy,omitempty"`
	Rows         []RightsizingRow `json:"rows"`
}

type RightsizingScanResponse struct {
	RightsizingScanProgress
	State     RightsizingScanState      `json:"state"`
	ScannedAt time.Time                 `json:"scannedAt"`
	Window    string                    `json:"window"`
	Source    string                    `json:"source"`
	Coverage  RightsizingScanCoverage   `json:"coverage"`
	Workloads []RightsizingScanWorkload `json:"workloads"`
	Warnings  []RightsizingScanWarning  `json:"warnings,omitempty"`
	Reason    string                    `json:"reason,omitempty"`
	// ClusterScope is how the scan's queries were kept to this cluster in a
	// store that may hold several; absent until the scan checked.
	ClusterScope *ClusterScope `json:"clusterScope,omitempty"`
}

// scanScopeResolver decides a scan's cluster scope once, for all its batches.
type scanScopeResolver func(ctx context.Context, workloads []scanWorkload) (ViewScope, error)

type rightsizingScanQuerier interface {
	Query(context.Context, string) (*prom.QueryResult, error)
	QueryRange(context.Context, string, time.Time, time.Time, time.Duration) (*prom.QueryResult, error)
}

type scanWorkload struct {
	uid       types.UID
	kind      string
	namespace string
	name      string
	replicas  int
	workload  rightsizingWorkload
}

func (w scanWorkload) group() string {
	if w.kind == cnpgClusterKind {
		return cnpg.Group
	}
	return "apps"
}

type scanKey struct {
	namespace string
	kind      string
	workload  string
	container string
}

type scanBatchEvidence struct {
	ownerCoverage OwnerCoverage
	cpu           map[scanKey][]float64
	memory        map[scanKey][]float64
	throttle      map[scanKey][]float64
	restarts      map[scanKey]float64
	terminations  map[scanKey]terminationEvidence
	errors        map[string]error
}

func runRightsizingScan(ctx context.Context, scope RightsizingScanScope, client *Client, cache *k8s.ResourceCache, publish func(RightsizingScanResponse)) RightsizingScanResponse {
	resp := newRightsizingScanResponse(time.Now().UTC(), scope)
	if client == nil {
		resp.Reason = "prometheus_unavailable"
		return resp
	}
	if cache == nil {
		resp.Reason = "resource_cache_unavailable"
		return resp
	}
	effective, partiallyCached := clampScopeToCacheCoverage(cache, scope.NamespacesByKind)
	resp.Coverage.PartiallyCachedKinds = partiallyCached
	resp.Coverage.ScannedNamespacesByKind = effective
	var clusters []*unstructured.Unstructured
	clustersRead := true
	if requested, ok := effective[cnpgClusterKind]; ok {
		var covered []string
		clusters, covered, clustersRead = readScanClusters(ctx, requested)
		effective[cnpgClusterKind] = covered
		if clustersRead && covered != nil && (requested == nil || len(covered) < len(requested)) {
			resp.Coverage.PartiallyCachedKinds = appendUniqueSorted(resp.Coverage.PartiallyCachedKinds, cnpgClusterKind)
		}
	}
	workloads, unavailable, skippedDaemonSets := snapshotScanWorkloads(ctx, cache, effective, clusters, resp.ScannedAt)
	if !clustersRead {
		unavailable = appendUniqueSorted(unavailable, cnpgClusterKind)
	}
	resp.Coverage.UnavailableKinds = unavailable
	resp.Coverage.DaemonSetsWithoutNodes = len(skippedDaemonSets)
	sort.Strings(skippedDaemonSets)
	resp.Coverage.SkippedDaemonSets = skippedDaemonSets
	resp.Coverage.WorkloadsDiscovered = len(workloads)
	publish(resp)
	rows := 0
	for _, workload := range workloads {
		rows += 2 * len(workload.workload.containers)
	}
	if rows > rightsizingScanMaxRows {
		resp.Reason = "scan_capacity_exceeded"
		return resp
	}
	if len(workloads) == 0 {
		return computeRightsizingScanProgress(ctx, nil, nil, workloads, resp, publish)
	}
	at := resp.ScannedAt.Truncate(rightsizingStep)
	querier, err := client.newScanQuerier(ctx, at)
	if err != nil {
		resp.Reason = "prometheus_unavailable"
		if ctx.Err() == nil {
			appendScanWarning(&resp, "prometheus_unavailable", err.Error())
		}
		return resp
	}
	resolve := func(ctx context.Context, workloads []scanWorkload) (ViewScope, error) {
		return resolveOnConnection(func() bool { return client.ConnectionCurrent(querier.conn) }, func() (ViewScope, error) {
			return resolveRightsizingScope(ctx, client, scanRightsizingScopeRequest(workloads, cache, at), cache)
		})
	}
	return computeRightsizingScanProgress(ctx, querier, resolve, workloads, resp, publish)
}

// scanCacheCoverage is the slice of the resource cache the scope clamp needs.
// Narrowed to an interface so the clamp is testable without standing up a real
// informer cache.
type scanCacheCoverage interface {
	IsKindClusterWide(resource string) bool
	KindNamespaces(resource string) []string
}

// clampScopeToCacheCoverage narrows a requested scope to what the informers
// actually hold. A nil namespace list means "every namespace" to the listers,
// but a per-kind namespace-scoped informer only ever held a subset — reading it
// as authoritative turns a one-namespace cache into a reported cluster scan.
// Kinds narrowed this way are returned so the caller can mark the scan partial.
func clampScopeToCacheCoverage(cache scanCacheCoverage, scopes map[string][]string) (map[string][]string, []string) {
	if len(scopes) == 0 {
		return scopes, nil
	}
	effective := make(map[string][]string, len(scopes))
	var partial []string
	for kind, namespaces := range scopes {
		resource := ScanKindResource(kind)
		effective[kind] = namespaces
		if resource == "" || cache.IsKindClusterWide(resource) {
			continue
		}
		covered := cache.KindNamespaces(resource)
		if len(covered) == 0 {
			// Disabled informer: snapshotScanWorkloads reports it as
			// unavailable via its nil lister, which is the stronger signal.
			continue
		}
		if namespaces == nil {
			effective[kind] = covered
			partial = appendUniqueSorted(partial, kind)
			continue
		}
		narrowed := intersectNamespaces(namespaces, covered)
		effective[kind] = narrowed
		if len(narrowed) < len(namespaces) {
			partial = appendUniqueSorted(partial, kind)
		}
	}
	return effective, partial
}

func intersectNamespaces(requested, covered []string) []string {
	set := make(map[string]struct{}, len(covered))
	for _, ns := range covered {
		set[ns] = struct{}{}
	}
	out := make([]string, 0, len(requested))
	for _, ns := range requested {
		if _, ok := set[ns]; ok {
			out = append(out, ns)
		}
	}
	return out
}

func newRightsizingScanResponse(now time.Time, scope RightsizingScanScope) RightsizingScanResponse {
	restricted := append([]string(nil), scope.RestrictedKinds...)
	sort.Strings(restricted)
	return RightsizingScanResponse{
		State: RightsizingScanUnavailable, ScannedAt: now, Window: "7d", Source: "radar",
		Coverage: RightsizingScanCoverage{
			RestrictedKinds: restricted, deniedKinds: scope.deniedKinds(),
			// Seeded with the request so the early returns below — no client,
			// no cache — report the scope as unnarrowed rather than as empty.
			ScannedNamespacesByKind: scope.NamespacesByKind,
		},
		Workloads: []RightsizingScanWorkload{},
	}
}

func computeRightsizingScan(ctx context.Context, client rightsizingScanQuerier, workloads []scanWorkload, resp RightsizingScanResponse) RightsizingScanResponse {
	return computeRightsizingScanProgress(ctx, client, nil, workloads, resp, func(RightsizingScanResponse) {})
}

// computeRightsizingScanProgress runs a scan's batches. A nil resolve leaves
// every selector unfiltered.
func computeRightsizingScanProgress(ctx context.Context, client rightsizingScanQuerier, resolve scanScopeResolver, workloads []scanWorkload, resp RightsizingScanResponse, publish func(RightsizingScanResponse)) RightsizingScanResponse {
	sortScanWorkloads(workloads)
	resp.Coverage.WorkloadsDiscovered = len(workloads)
	if len(workloads) == 0 {
		// Unreadable and partially-cached are counted separately. A kind whose
		// informer covers only some namespaces is still readable, so folding it
		// in here would report "every workload kind is unreadable" for a
		// namespace-scoped Radar whose covered namespaces simply hold none.
		unreadable := countDistinct(resp.Coverage.deniedKinds, resp.Coverage.UnavailableKinds)
		narrowed := countDistinct(resp.Coverage.RestrictedKinds, resp.Coverage.UnavailableKinds, resp.Coverage.PartiallyCachedKinds)
		switch {
		case unreadable >= resp.Coverage.kindsInScope():
			resp.State = RightsizingScanUnavailable
			resp.Reason = "workload_kinds_unavailable"
		case narrowed > 0:
			resp.State = RightsizingScanPartial
			resp.Reason = "limited_scope_no_workloads"
		case resp.Coverage.DaemonSetsWithoutNodes > 0:
			// Workloads exist; every one was skipped on purpose, which
			// no_workloads' "found none" would contradict.
			resp.State = RightsizingScanComplete
			resp.Reason = "only_daemonsets_without_nodes"
		default:
			resp.State = RightsizingScanComplete
			resp.Reason = "no_workloads"
		}
		return resp
	}

	var scope ViewScope
	if resolve != nil {
		var err error
		scope, err = resolve(ctx, workloads)
		if err != nil && ctx.Err() != nil {
			resp.Reason = "scan_incomplete"
			appendScanWarning(&resp, ReasonScanDeadlineExceeded, ctx.Err().Error())
			return resp
		}
		resp.ClusterScope = scope.Wire()
		if scope.Withheld {
			return withheldRightsizingScan(resp, workloads, scope)
		}
	}
	if cloud.IsAuthenticatedTunnelRequest(ctx) && scope.State == ViewScopeUnlabeled {
		scope = currentPodUIDScope()
		resp.ClusterScope = scope.Wire()
	}
	if scope.State != ViewScopeCurrentPodUIDs {
		client = strictQuerier{client}
		ksm, err := client.Query(ctx, "count("+bareScopedSelector(scope, metricPodOwner)+")")
		if err != nil {
			resp.Reason = "owner_metrics_query_failed"
			if ctx.Err() == nil {
				appendScanWarning(&resp, "owner_metrics_query_failed", err.Error())
			}
			return resp
		}
		if firstValue(ksm) == nil || *firstValue(ksm) <= 0 {
			resp.Reason = "owner_metrics_missing"
			return resp
		}
		replicaSetOwnersQueryFailed := false
		if hasScanKind(workloads, "Deployment") {
			replicaSetOwners, queryErr := client.Query(ctx, "count("+bareScopedSelector(scope, metricReplicaSetOwner)+")")
			if queryErr != nil && ctx.Err() != nil {
				return resp
			}
			if queryErr != nil || firstValue(replicaSetOwners) == nil || *firstValue(replicaSetOwners) <= 0 {
				resp.Coverage.UnavailableKinds = appendUniqueSorted(resp.Coverage.UnavailableKinds, "Deployment")
				workloads = withoutScanKind(workloads, "Deployment")
				if queryErr != nil {
					replicaSetOwnersQueryFailed = true
					appendScanWarning(&resp, "deployment_owner_metrics_query_failed", queryErr.Error())
				}
			}
		}
		if len(workloads) == 0 {
			resp.Reason = "deployment_owner_metrics_missing"
			if replicaSetOwnersQueryFailed {
				resp.Reason = "deployment_owner_metrics_query_failed"
			}
			return resp
		}
	}

	resp.Coverage.Batches = (len(workloads) + rightsizingScanBatchSize - 1) / rightsizingScanBatchSize
	publish(resp)
	var memoryBudget scanMemoryBudget
	for start := 0; start < len(workloads); start += rightsizingScanBatchSize {
		if err := ctx.Err(); err != nil {
			appendScanWarning(&resp, ReasonScanDeadlineExceeded, err.Error())
			break
		}
		end := min(start+rightsizingScanBatchSize, len(workloads))
		batch := workloads[start:end]
		batchStarted := time.Now()
		evidence := queryRightsizingScanBatch(ctx, client, batch, resp.ScannedAt, scope, &memoryBudget)
		resp.Coverage.AttemptedBatches++
		log.Printf("[rightsizing] batch=%d workloads=%d duration=%s query_failures=%d", resp.Coverage.AttemptedBatches, len(batch), time.Since(batchStarted).Round(time.Millisecond), len(evidence.errors))
		if len(evidence.errors) == 0 {
			resp.Coverage.CompletedBatches++
		} else {
			// An interrupted batch is not backend failure evidence. Keep only
			// the batches that completed before cancellation or the scan deadline.
			if err := ctx.Err(); err != nil {
				appendScanWarning(&resp, ReasonScanDeadlineExceeded, err.Error())
				break
			}
			for key, queryErr := range evidence.errors {
				appendScanWarning(&resp, key+"_query_failed", queryErr.Error())
			}
		}
		for _, workload := range batch {
			out := buildScanWorkload(workload, evidence)
			resp.Workloads = append(resp.Workloads, out)
			resp.Coverage.WorkloadsEvaluated++
			if workloadHasData(out) {
				resp.Coverage.WorkloadsWithData++
				if workload.workload.podResizeInfeasible {
					appendScanWarning(&resp, ReasonPodResizeInfeasible, "At least one live Pod has an infeasible in-place resource resize.")
				}
				if workload.workload.podResizeError {
					appendScanWarning(&resp, ReasonPodResizeError, "At least one live Pod encountered a runtime error while applying an in-place resource resize.")
				}
				if !workload.workload.podResizeInfeasible && !workload.workload.podResizeError && workload.workload.podResizePending {
					appendScanWarning(&resp, ReasonPodResizePending, "At least one live Pod has a pending or in-progress in-place resource resize.")
				}
			} else if scope.State == ViewScopeCurrentPodUIDs && len(evidence.errors) == 0 {
				if out.ScaledToZero {
					appendScanWarning(&resp, "scaled_to_zero", "Some workloads have no current replicas to measure. Configure the Prometheus cluster scope to use retained workload history.")
				} else if !hasCurrentPodSizingCohort(workload) {
					switch unverifiedCohortReason(workload) {
					case ReasonPodResizeInfeasible:
						appendScanWarning(&resp, ReasonPodResizeInfeasible, "Some workloads could not be measured because at least one live Pod has an infeasible in-place resource resize.")
					case ReasonPodResizeError:
						appendScanWarning(&resp, ReasonPodResizeError, "Some workloads could not be measured because at least one live Pod encountered a runtime error while applying an in-place resource resize.")
					case ReasonPodResizePending:
						appendScanWarning(&resp, ReasonPodResizePending, "Some workloads could not be measured because at least one live Pod has a pending or in-progress in-place resource resize.")
					case reasonClusterScopeRequired:
						appendScanWarning(&resp, reasonClusterScopeRequired, "CloudNativePG Clusters could not be measured. "+cnpgScopeRequired)
					default:
						appendScanWarning(&resp, reasonCurrentReplicasUnverified, "Some workloads could not be measured because Radar could not verify a complete set of ready Pods matching their current template.")
					}
				} else {
					appendScanWarning(&resp, reasonCurrentPodSamplesMissing, "For some workloads, no CPU or memory interval matched every current replica. Check that cAdvisor retains Pod UIDs in the id label, or configure the scope of your Prometheus store to use workload history.")
				}
			} else {
				if workload.workload.podResizeInfeasible {
					appendScanWarning(&resp, ReasonPodResizeInfeasible, "At least one live Pod has an infeasible in-place resource resize.")
				}
				if workload.workload.podResizeError {
					appendScanWarning(&resp, ReasonPodResizeError, "At least one live Pod encountered a runtime error while applying an in-place resource resize.")
				}
				if !workload.workload.podResizeInfeasible && !workload.workload.podResizeError && workload.workload.podResizePending {
					appendScanWarning(&resp, ReasonPodResizePending, "At least one live Pod has a pending or in-progress in-place resource resize.")
				}
			}
			if workloadHasUnavailableOOMEvidence(out) {
				appendScanWarning(&resp, ReasonOOMEvidenceUnavailable, "Restart history was incomplete for some memory recommendations.")
			}
		}
		publish(resp)
	}

	switch {
	case resp.Coverage.WorkloadsEvaluated == 0:
		resp.State = RightsizingScanUnavailable
		if resp.Reason == "" {
			resp.Reason = "scan_incomplete"
		}
	case HasNonPodResizeWarning(resp.Warnings) || resp.Coverage.WorkloadsEvaluated < len(workloads) || len(resp.Coverage.RestrictedKinds) > 0 || len(resp.Coverage.UnavailableKinds) > 0 || len(resp.Coverage.PartiallyCachedKinds) > 0:
		resp.State = RightsizingScanPartial
		resp.Reason = ReasonSomeEvidenceUnavailable
	case PrimaryPodResizeWarningCode(resp.Warnings) != "":
		resp.State = RightsizingScanPartial
		resp.Reason = PrimaryPodResizeWarningCode(resp.Warnings)
	default:
		resp.State = RightsizingScanComplete
		if resp.Coverage.WorkloadsWithData == 0 {
			resp.Reason = "no_usage_samples"
		}
	}
	return resp
}

func queryRightsizingScanBatch(ctx context.Context, client rightsizingScanQuerier, batch []scanWorkload, now time.Time, scope ViewScope, memoryBudget *scanMemoryBudget) scanBatchEvidence {
	if scope.State == ViewScopeCurrentPodUIDs {
		return queryCurrentPodBatch(ctx, client, batch, now)
	}
	queries := buildRightsizingScanQueries(batch, scope)
	out := scanBatchEvidence{
		cpu: map[scanKey][]float64{}, memory: map[scanKey][]float64{}, throttle: map[scanKey][]float64{},
		restarts: map[scanKey]float64{}, terminations: map[scanKey]terminationEvidence{}, errors: map[string]error{},
	}
	// Prometheus aligns subquery steps to the epoch, so the per-workload path's
	// quantile_over_time(0.95, X[7d:5m]) always samples timestamps that are
	// multiples of the step. A range query instead walks outward from its own
	// start, so an unaligned start samples the series at different instants and
	// can read a different percentile — or miss a gauge's peak entirely —
	// for the same container the per-workload path just measured. Truncating to
	// the step puts both paths on one grid, which is what lets a caller drill
	// from a scan into scope=workload and get the same numbers.
	end := now.Truncate(rightsizingStep)
	start := end.Add(-rightsizingWindow)
	var mu sync.Mutex
	var wg sync.WaitGroup
	sem := make(chan struct{}, 2)
	runFamily := func(family string, retry error) {
		var result *prom.QueryResult
		var err error
		if retry != nil {
			result, err = memoryBudget.recover(ctx, client, batch, scope, family, start, end, retry)
		} else {
			result, err = runScanQuery(ctx, batch, scope, family, queries[family], func(ctx context.Context, query string) (*prom.QueryResult, error) {
				return queryScanFamily(ctx, client, family, query, start, end)
			})
		}
		mu.Lock()
		defer mu.Unlock()
		if err != nil {
			out.errors[family] = err
			return
		}
		delete(out.errors, family)
		switch family {
		case "cpu":
			out.cpu = scanMatrixValues(result)
		case "memory":
			out.memory = scanMatrixValues(result)
		case "throttle":
			out.throttle = scanMatrixValues(result)
		case "restart_activity":
			out.restarts = scanVectorValues(result)
		case "termination_history":
			out.terminations = scanTerminationEvidence(result)
		}
	}
	phases := [][]string{{"cpu", "memory", "throttle"}, {"restart_activity", "termination_history"}}
	for _, phase := range phases {
		for _, family := range phase {
			select {
			case sem <- struct{}{}:
			case <-ctx.Done():
				mu.Lock()
				out.errors[family] = ctx.Err()
				mu.Unlock()
				continue
			}
			wg.Add(1)
			go func() {
				defer wg.Done()
				defer func() { <-sem }()
				runFamily(family, nil)
			}()
		}
		wg.Wait()
	}
	// A query that fits alone can still lose to a concurrent family. Retry only
	// rejected families, after all the normal requests have released their memory.
	for _, family := range slices.Concat(phases...) {
		if err := out.errors[family]; err != nil && ctx.Err() == nil {
			runFamily(family, err)
		}
	}
	return out
}

// Every output series is grouped by workload. Splitting on whole workloads keeps
// ratios and historical safety evidence intact, and concatenating the disjoint
// results preserves the original query. Only the oversized family needs splitting.
func runScanQuery(ctx context.Context, batch []scanWorkload, scope ViewScope, family, query string, run func(context.Context, string) (*prom.QueryResult, error)) (*prom.QueryResult, error) {
	return runScanQueryParts(ctx, batch, query, func(part []scanWorkload) string { return buildRightsizingScanQueries(part, scope)[family] }, run)
}

func runScanQueryParts(ctx context.Context, batch []scanWorkload, query string, queryFor func([]scanWorkload) string, run func(context.Context, string) (*prom.QueryResult, error)) (*prom.QueryResult, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(query) <= prom.MaxWorkloadQueryBytes {
		return run(ctx, query)
	}
	if len(batch) <= 1 {
		return nil, prom.ErrWorkloadQueryTooLarge
	}
	var combined prom.QueryResult
	for part := range slices.Chunk(batch, (len(batch)+1)/2) {
		result, err := runScanQueryParts(ctx, part, queryFor(part), queryFor, run)
		if err != nil {
			return nil, err
		}
		if result != nil {
			combined.Series = append(combined.Series, result.Series...)
		}
	}
	return &combined, nil
}

func buildRightsizingScanQueries(batch []scanWorkload, scope ViewScope) map[string]string {
	return buildScanQueries(batch, scope, false)
}

func buildScanQueries(batch []scanWorkload, scope ViewScope, restrictContainers bool) map[string]string {
	owner := rightsizingScanOwnerVector(batch, scope)
	namespaces := batchNamespaces(batch)
	nsMatcher := labelRegexMatcher("namespace", namespaces)
	if restrictContainers {
		// Fleet rows describe only containers in the current workload spec.
		// Filter before the owner join so unrelated Job series do not exhaust the store.
		containers := make(map[string]struct{})
		for _, w := range batch {
			for _, c := range w.workload.containers {
				containers[c.name] = struct{}{}
			}
		}
		nsMatcher += "," + labelRegexMatcher("container", slices.Sorted(maps.Keys(containers)))
	}
	f := func(metric string) string { return scopeMatchers(scope, metric) }
	group := "namespace,workload_kind,workload,container"
	cpu := fmt.Sprintf(`max by (%s) (rate(container_cpu_usage_seconds_total{%s,container!="",container!="POD",cpu=~"total|"%s}[5m]) * on (namespace,pod) group_left(workload_kind,workload) (%s))`, group, nsMatcher, f(metricCPUUsage), owner)
	memory := fmt.Sprintf(`max by (%s) (container_memory_working_set_bytes{%s,container!="",container!="POD"%s} * on (namespace,pod) group_left(workload_kind,workload) (%s))`, group, nsMatcher, f(metricMemoryWorkingSet), owner)
	throttled := fmt.Sprintf(`sum by (%s) (rate(container_cpu_cfs_throttled_periods_total{%s,container!="",container!="POD"%s}[5m]) * on (namespace,pod) group_left(workload_kind,workload) (%s))`, group, nsMatcher, f(metricThrottledPeriods), owner)
	periods := fmt.Sprintf(`sum by (%s) (rate(container_cpu_cfs_periods_total{%s,container!="",container!="POD"%s}[5m]) * on (namespace,pod) group_left(workload_kind,workload) (%s))`, group, nsMatcher, f(metricCFSPeriods), owner)
	restarts := fmt.Sprintf(`max by (%s,pod) (kube_pod_container_status_restarts_total{%s,container!=""%s} * on (namespace,pod) group_left(workload_kind,workload) (%s))`, group, nsMatcher, f(metricRestarts), owner)
	terminations := fmt.Sprintf(`max by (%s,pod,reason) (kube_pod_container_status_last_terminated_timestamp{%s,container!=""%s} * on (namespace,pod,container) group_left(reason) max by (namespace,pod,container,reason) (kube_pod_container_status_last_terminated_reason{%s,container!=""%s}) * on (namespace,pod) group_left(workload_kind,workload) (%s))`, group, nsMatcher, f(metricTerminatedAt), nsMatcher, f(metricTerminatedReason), owner)
	return map[string]string{
		"cpu":                 cpu,
		"memory":              memory,
		"throttle":            fmt.Sprintf(`(%s) / (%s)`, throttled, periods),
		"restart_activity":    fmt.Sprintf(`sum by (%s) (increase((%s)[7d:5m]))`, group, restarts),
		"termination_history": fmt.Sprintf(`max by (%s,reason) (max_over_time((%s)[7d:5m])) > (time() - 604800)`, group, terminations),
	}
}

func rightsizingScanOwnerVector(batch []scanWorkload, scope ViewScope) string {
	podOwner, replicaSetOwner := scopeMatchers(scope, metricPodOwner), scopeMatchers(scope, metricReplicaSetOwner)
	byKindNamespace := map[string]map[string][]string{}
	var terms []string
	directOwner := func(kind, namespace string, names []string) string {
		return fmt.Sprintf(`label_replace(max by (namespace,pod,owner_name) (kube_pod_owner{namespace="%s",owner_kind="%s",owner_name=~"%s",owner_is_controller="true"%s}), "workload", "$1", "owner_name", "(.*)")`, prom.SanitizeLabelValue(namespace), kind, exactRegex(names), podOwner)
	}
	addTerm := func(owner, kind string) {
		terms = append(terms, fmt.Sprintf(`label_replace((%s), "workload_kind", "%s", "workload", ".*")`, owner, kind))
	}
	for _, workload := range batch {
		if since := workload.workload.measuredSince; !since.IsZero() {
			addTerm(directOwner(workload.kind, workload.namespace, []string{workload.name})+measuredSinceCutoff(since), workload.kind)
			continue
		}
		if byKindNamespace[workload.kind] == nil {
			byKindNamespace[workload.kind] = map[string][]string{}
		}
		byKindNamespace[workload.kind][workload.namespace] = append(byKindNamespace[workload.kind][workload.namespace], workload.name)
	}
	for _, kind := range []string{"Deployment", "StatefulSet", "DaemonSet", cnpgClusterKind} {
		namespaces := byKindNamespace[kind]
		var namespaceNames []string
		for namespace := range namespaces {
			namespaceNames = append(namespaceNames, namespace)
		}
		sort.Strings(namespaceNames)
		for _, namespace := range namespaceNames {
			names := namespaces[namespace]
			sort.Strings(names)
			if kind == "Deployment" {
				ns, namePattern := prom.SanitizeLabelValue(namespace), exactRegex(names)
				right := fmt.Sprintf(`label_replace(max by (namespace,replicaset,owner_name) (kube_replicaset_owner{namespace="%s",owner_kind="Deployment",owner_name=~"%s",owner_is_controller="true"%s}), "workload", "$1", "owner_name", "(.*)")`, ns, namePattern, replicaSetOwner)
				joined := fmt.Sprintf(`label_replace(max by (namespace,pod,owner_name) (kube_pod_owner{namespace="%s",owner_kind="ReplicaSet",owner_is_controller="true"%s}), "replicaset", "$1", "owner_name", "(.*)") * on (namespace,replicaset) group_left(workload) (%s)`, ns, podOwner, right)
				addTerm(joined, kind)
				continue
			}
			addTerm(directOwner(kind, namespace, names), kind)
		}
	}
	return strings.Join(terms, " or ")
}

func labelRegexMatcher(label string, values []string) string {
	return fmt.Sprintf(`%s=~"%s"`, label, exactRegex(values))
}

func exactRegex(values []string) string {
	escaped := make([]string, 0, len(values))
	for _, value := range values {
		escaped = append(escaped, prom.EscapeRegexMeta(prom.SanitizeLabelValue(value)))
	}
	return "^(" + strings.Join(escaped, "|") + ")$"
}

func batchNamespaces(batch []scanWorkload) []string {
	seen := map[string]bool{}
	for _, workload := range batch {
		seen[workload.namespace] = true
	}
	values := make([]string, 0, len(seen))
	for namespace := range seen {
		values = append(values, namespace)
	}
	sort.Strings(values)
	return values
}

func scanMatrixValues(result *prom.QueryResult) map[scanKey][]float64 {
	values := map[scanKey][]float64{}
	if result == nil {
		return values
	}
	for _, series := range result.Series {
		key, ok := scanSeriesKey(series.Labels)
		if !ok {
			continue
		}
		for _, point := range series.DataPoints {
			if !math.IsNaN(point.Value) && !math.IsInf(point.Value, 0) {
				values[key] = append(values[key], point.Value)
			}
		}
	}
	return values
}

func scanVectorValues(result *prom.QueryResult) map[scanKey]float64 {
	values := map[scanKey]float64{}
	if result == nil {
		return values
	}
	for _, series := range result.Series {
		key, ok := scanSeriesKey(series.Labels)
		if ok && len(series.DataPoints) > 0 && !math.IsNaN(series.DataPoints[0].Value) && !math.IsInf(series.DataPoints[0].Value, 0) {
			values[key] = series.DataPoints[0].Value
		}
	}
	return values
}

func scanTerminationEvidence(result *prom.QueryResult) map[scanKey]terminationEvidence {
	values := map[scanKey]terminationEvidence{}
	if result == nil {
		return values
	}
	for _, series := range result.Series {
		key, ok := scanSeriesKey(series.Labels)
		if !ok || len(series.DataPoints) == 0 || series.DataPoints[0].Value <= 0 {
			continue
		}
		evidence := values[key]
		evidence.Any = true
		evidence.OOM = evidence.OOM || series.Labels["reason"] == "OOMKilled"
		values[key] = evidence
	}
	return values
}

func scanSeriesKey(labels map[string]string) (scanKey, bool) {
	key := scanKey{namespace: labels["namespace"], kind: labels["workload_kind"], workload: labels["workload"], container: labels["container"]}
	return key, key.namespace != "" && key.kind != "" && key.workload != "" && key.container != ""
}

const (
	reasonCurrentReplicasUnverified = "current_replicas_unverified"
	reasonClusterScopeRequired      = "cluster_scope_required"
	reasonCurrentPodSamplesMissing  = "current_pod_samples_missing"
	ReasonPodResizeInfeasible       = "pod_resize_infeasible"
	ReasonPodResizeError            = "pod_resize_error"
	ReasonPodResizePending          = "pod_resize_pending"
)

// IsPodResizeWarningCode reports whether code describes an active in-place Pod
// resize condition rather than a Prometheus query or coverage gap.
func IsPodResizeWarningCode(code string) bool {
	return code == ReasonPodResizeInfeasible || code == ReasonPodResizeError || code == ReasonPodResizePending
}

// PrimaryPodResizeWarningCode returns the highest-severity in-place Pod resize
// warning present in warnings, or "" when none is present.
func PrimaryPodResizeWarningCode(warnings []RightsizingScanWarning) string {
	best := ""
	bestRank := 0
	for _, w := range warnings {
		rank := 0
		switch w.Code {
		case ReasonPodResizeInfeasible:
			rank = 3
		case ReasonPodResizeError:
			rank = 2
		case ReasonPodResizePending:
			rank = 1
		}
		if rank > bestRank {
			best = w.Code
			bestRank = rank
		}
	}
	return best
}

// HasNonPodResizeWarning reports whether warnings contains any warning outside
// active in-place Pod resize notices (such as a failed query or missing OOM evidence).
func HasNonPodResizeWarning(warnings []RightsizingScanWarning) bool {
	for _, w := range warnings {
		if !IsPodResizeWarningCode(w.Code) {
			return true
		}
	}
	return false
}

func unverifiedCohortReason(input scanWorkload) string {
	w := input.workload
	if input.kind == cnpgClusterKind {
		return reasonClusterScopeRequired
	}
	if w.liveInventoryUnavailable || w.podIdentityNonResizeIncomplete || w.podIdentityEligibleCount != input.replicas {
		return reasonCurrentReplicasUnverified
	}
	if w.podResizeInfeasible {
		return ReasonPodResizeInfeasible
	}
	if w.podResizeError {
		return ReasonPodResizeError
	}
	if w.podResizePending {
		return ReasonPodResizePending
	}
	return reasonCurrentReplicasUnverified
}

func buildScanWorkload(input scanWorkload, evidence scanBatchEvidence) RightsizingScanWorkload {
	out := RightsizingScanWorkload{Kind: input.kind, Namespace: input.namespace, Name: input.name, Replicas: input.replicas, ScaledToZero: input.workload.scaledToZero, ManagedBy: input.workload.managedBy, Rows: make([]RightsizingRow, 0, len(input.workload.containers)*2)}
	if input.kind == cnpgClusterKind {
		out.Group = cnpg.Group
	}
	expected := int(rightsizingWindow/rightsizingStep) + 1
	missingReason := ""
	if evidence.ownerCoverage == OwnerCoverageCurrentPods {
		missingReason = reasonCurrentPodSamplesMissing
		if out.ScaledToZero {
			missingReason = "scaled_to_zero"
		} else if !hasCurrentPodSizingCohort(input) {
			missingReason = unverifiedCohortReason(input)
		}
	}
	for _, container := range input.workload.containers {
		key := scanKey{namespace: input.namespace, kind: input.kind, workload: input.name, container: container.name}
		for _, resourceName := range []string{"cpu", "memory"} {
			row := buildScanRow(container, resourceName, key, expected, input.workload, evidence)
			if row.Observed == nil && row.QueryError == "" {
				row.RecommendationReason = missingReason
			}
			out.Rows = append(out.Rows, row)
		}
	}
	if input.workload.sharedBuffers != nil {
		rightsizing.WithholdBelowSharedBuffers(out.Rows, *input.workload.sharedBuffers)
	}
	rightsizing.Finalize(out.Rows, input.workload.podSpec, input.workload.qos, out.ScaledToZero)
	if input.workload.podResizeInfeasible {
		rightsizing.MarkResizeReview(out.Rows, ReasonPodResizeInfeasible)
	}
	if input.workload.podResizeError {
		rightsizing.MarkResizeReview(out.Rows, ReasonPodResizeError)
	}
	return out
}

func buildScanRow(container containerSpec, resourceName string, key scanKey, expected int, workload rightsizingWorkload, evidence scanBatchEvidence) (row RightsizingRow) {
	defer rightsizing.MarkPodLevelRequest(&row)
	row = RightsizingRow{
		Container: container.name, Resource: resourceName, Fit: FitInsufficientHistory, Confidence: ConfidenceLow,
		ExpectedSamples: expected, HPAManaged: rightsizing.HPATargets(workload.hpaManaged).Controls(container.name, resourceName), HPAEvidenceAvailable: workload.hpaAvailable,
		LiveInventoryUnavailable: workload.liveInventoryUnavailable,
	}
	var request, limit = container.cpuReq, container.cpuLim
	statistic := "P95"
	series := evidence.cpu[key]
	if resourceName == "memory" {
		request, limit = container.memReq, container.memLim
		statistic = "Max"
		series = evidence.memory[key]
		row.CurrentPodOOM = workload.currentPodOOM[container.name]
		if evidence.errors["termination_history"] == nil {
			restartActivity, restartAvailable := evidence.restarts[key]
			termination := evidence.terminations[key]
			row.WindowOOMEvidence = termination.OOM
			row.OOMEvidenceAvailable = workload.hasOOMEvidence(container.name, restartActivity, evidence.errors["restart_activity"] == nil && restartAvailable, termination)
		}
	}
	rightsizing.SetCurrentQuantities(&row, request, limit, resourceName)
	setPodLevelRequest(&row, podLevelRequestFor(container, resourceName), resourceName)
	if queryErr := evidence.errors[resourceName]; queryErr != nil {
		row.QueryError = RowUsageQueryFailed
		return row
	}
	if len(series) == 0 {
		return row
	}
	observed := percentile(series, 0.95)
	if resourceName == "memory" {
		observed = maxFinite(series)
	} else {
		peak := percentile(series, 0.99)
		row.Peak = &ObservedStatistic{Name: "P99", Value: peak, Formatted: rightsizing.FormatObservedValue(peak, resourceName)}
		row.Bursty = rightsizing.IsBurstyCPU(observed, peak)
	}
	row.Observed = &ObservedStatistic{Name: statistic, Value: observed, Formatted: rightsizing.FormatObservedValue(observed, resourceName)}
	row.SampleCount = len(series)
	row.Coverage = math.Min(float64(row.SampleCount)/float64(expected), 1)
	coverage := evidence.ownerCoverage
	if coverage == "" {
		coverage = OwnerCoverageKSMHistory
	}
	row.Confidence = rightsizing.ConfidenceFor(row.SampleCount, row.Coverage, coverage)
	if resourceName == "cpu" && evidence.errors["throttle"] == nil {
		if values := evidence.throttle[key]; len(values) > 0 {
			value := maxFinite(values)
			row.ThrottleAvailable = true
			row.ThrottleRatio = &value
		}
	}
	if row.SampleCount < rightsizing.RightsizingMinSamples {
		row.RecommendationReason = "insufficient_history"
		return row
	}
	rightsizing.ClassifyRightsizingFit(&row, observed, request, limit, resourceName)
	return row
}

// withheldRightsizingScan lists every workload with no data and the reason,
// so none reads as measured and found correctly sized.
func withheldRightsizingScan(resp RightsizingScanResponse, workloads []scanWorkload, scope ViewScope) RightsizingScanResponse {
	resp.State = RightsizingScanUnavailable
	resp.Reason = ScanReasonClusterScopeWithheld
	appendScanWarning(&resp, ScanReasonClusterScopeWithheld, scope.Note)
	empty := scanBatchEvidence{errors: map[string]error{}}
	for _, workload := range workloads {
		out := buildScanWorkload(workload, empty)
		for i := range out.Rows {
			out.Rows[i].RecommendationReason = ScanReasonClusterScopeWithheld
		}
		resp.Workloads = append(resp.Workloads, out)
		resp.Coverage.WorkloadsEvaluated++
	}
	return resp
}

func percentile(values []float64, quantile float64) float64 {
	if len(values) == 0 {
		return 0
	}
	ordered := append([]float64(nil), values...)
	sort.Float64s(ordered)
	if len(ordered) == 1 {
		return ordered[0]
	}
	position := quantile * float64(len(ordered)-1)
	lower := int(math.Floor(position))
	upper := int(math.Ceil(position))
	if lower == upper {
		return ordered[lower]
	}
	weight := position - float64(lower)
	return ordered[lower]*(1-weight) + ordered[upper]*weight
}

func maxFinite(values []float64) float64 {
	maximum := -math.MaxFloat64
	for _, value := range values {
		if !math.IsNaN(value) && !math.IsInf(value, 0) && value > maximum {
			maximum = value
		}
	}
	if maximum == -math.MaxFloat64 {
		return 0
	}
	return maximum
}

func workloadHasData(workload RightsizingScanWorkload) bool {
	for _, row := range workload.Rows {
		if row.Observed != nil {
			return true
		}
	}
	return false
}

func workloadHasUnavailableOOMEvidence(workload RightsizingScanWorkload) bool {
	for _, row := range workload.Rows {
		if row.Resource == "memory" && row.RecommendationReason == ReasonOOMEvidenceUnavailable {
			return true
		}
	}
	return false
}

// ReasonScanDeadlineExceeded is the warning a scan records when its context
// ended before every batch answered.
const ReasonScanDeadlineExceeded = "scan_deadline_exceeded"

// ReasonSomeEvidenceUnavailable is the reason a response carries when its rows
// are intact but a query behind them did not answer. A workload-scope answer
// borrows it so both scopes name the same situation the same way.
const ReasonSomeEvidenceUnavailable = "some_evidence_unavailable"

func appendScanWarning(resp *RightsizingScanResponse, code, message string) {
	for _, warning := range resp.Warnings {
		if warning.Code == code {
			return
		}
	}
	resp.Warnings = append(resp.Warnings, RightsizingScanWarning{Code: code, Message: boundWarningMessage(message)})
	sort.Slice(resp.Warnings, func(i, j int) bool { return resp.Warnings[i].Code < resp.Warnings[j].Code })
}

// maxWarningMessageBytes bounds one warning message. A Prometheus error can
// quote the whole failing query, so an unbounded scan warning runs to tens of
// kilobytes and crowds out the rows it is annotating.
const maxWarningMessageBytes = 400

// boundWarningMessage redacts the backend address from the message and caps
// what is left. Warnings reach MCP clients, so the address must go — it names
// the backend and can carry credentials. Consumers key on Code, never on
// Message, so the detail is diagnostic rather than load-bearing.
func boundWarningMessage(message string) string {
	message = redaction.BeforeCut(prom.RedactURLs(message), maxWarningMessageBytes)
	if len(message) > maxWarningMessageBytes {
		message = message[:maxWarningMessageBytes] + "… (truncated)"
	}
	return message
}

func hasScanKind(workloads []scanWorkload, kind string) bool {
	for _, workload := range workloads {
		if workload.kind == kind {
			return true
		}
	}
	return false
}

func withoutScanKind(workloads []scanWorkload, kind string) []scanWorkload {
	out := workloads[:0]
	for _, workload := range workloads {
		if workload.kind != kind {
			out = append(out, workload)
		}
	}
	return out
}

// countDistinct counts kinds, not list entries: the coverage lists overlap — a
// kind readable in only some of the requested namespaces is both restricted and
// partially cached — so summing their lengths claims more limited kinds than
// exist, and "all kinds unavailable" would fire with one kind still readable.
func countDistinct(lists ...[]string) int {
	seen := make(map[string]struct{})
	for _, list := range lists {
		for _, value := range list {
			seen[value] = struct{}{}
		}
	}
	return len(seen)
}

func appendUniqueSorted(values []string, value string) []string {
	for _, existing := range values {
		if existing == value {
			return values
		}
	}
	values = append(values, value)
	sort.Strings(values)
	return values
}

func sortScanWorkloads(workloads []scanWorkload) {
	sort.Slice(workloads, func(i, j int) bool {
		if workloads[i].namespace != workloads[j].namespace {
			return workloads[i].namespace < workloads[j].namespace
		}
		if workloads[i].kind != workloads[j].kind {
			return workloads[i].kind < workloads[j].kind
		}
		return workloads[i].name < workloads[j].name
	})
}

// snapshotScanWorkloads also returns each DaemonSet it skipped for matching no
// node, as namespace/name.
func snapshotScanWorkloads(ctx context.Context, cache *k8s.ResourceCache, scopes map[string][]string, clusters []*unstructured.Unstructured, windowEnd time.Time) ([]scanWorkload, []string, []string) {
	workloads := map[string]*scanWorkload{}
	var unavailable, skippedDaemonSets []string
	add := func(obj metav1.Object, kind string, replicas int, podSpec *corev1.PodSpec, scaledToZero, cohortReady bool) {
		key := workloadIdentity(kind, obj.GetNamespace(), obj.GetName())
		workloads[key] = &scanWorkload{uid: obj.GetUID(), kind: kind, namespace: obj.GetNamespace(), name: obj.GetName(), replicas: replicas, workload: rightsizingWorkload{
			podSpec: podSpec, containers: extractRuntimeContainers(podSpec), currentPodOOM: map[string]bool{}, hpaManaged: map[string]bool{}, scaledToZero: scaledToZero,
			managedBy: DetectWorkloadManager(obj), podIdentityIncomplete: !cohortReady, podIdentityNonResizeIncomplete: !cohortReady,
		}}
	}

	if namespaces, ok := scopes["Deployment"]; ok {
		lister := cache.Deployments()
		if lister == nil {
			unavailable = append(unavailable, "Deployment")
		} else if items, err := listDeployments(lister, namespaces); err != nil {
			unavailable = append(unavailable, "Deployment")
		} else {
			for _, item := range items {
				replicas := specReplicas(item.Spec.Replicas)
				add(item, "Deployment", replicas, &item.Spec.Template.Spec, replicas == 0, sizingControllerCohortReady(item, item.Status.ObservedGeneration, int32(replicas), item.Status.Replicas, item.Status.UpdatedReplicas, item.Status.ReadyReplicas))
			}
		}
	}
	if namespaces, ok := scopes["StatefulSet"]; ok {
		lister := cache.StatefulSets()
		if lister == nil {
			unavailable = append(unavailable, "StatefulSet")
		} else if items, err := listStatefulSets(lister, namespaces); err != nil {
			unavailable = append(unavailable, "StatefulSet")
		} else {
			for _, item := range items {
				replicas := specReplicas(item.Spec.Replicas)
				add(item, "StatefulSet", replicas, &item.Spec.Template.Spec, replicas == 0, sizingControllerCohortReady(item, item.Status.ObservedGeneration, int32(replicas), item.Status.Replicas, item.Status.UpdatedReplicas, item.Status.ReadyReplicas))
			}
		}
	}
	if namespaces, ok := scopes["DaemonSet"]; ok {
		lister := cache.DaemonSets()
		if lister == nil {
			unavailable = append(unavailable, "DaemonSet")
		} else if items, err := listDaemonSets(lister, namespaces); err != nil {
			unavailable = append(unavailable, "DaemonSet")
		} else {
			for _, item := range items {
				// Skipped before batching, not filtered afterwards: they would
				// still spend query budget and turn the scan partial on rows
				// that can never carry evidence.
				if daemonSetMatchesNoNode(item) {
					skippedDaemonSets = append(skippedDaemonSets, item.Namespace+"/"+item.Name)
					continue
				}
				// A zero not yet re-observed is scanned, but still has no replica
				// count to weigh impact by.
				add(item, "DaemonSet", int(item.Status.DesiredNumberScheduled), &item.Spec.Template.Spec, item.Status.DesiredNumberScheduled == 0, sizingControllerCohortReady(item, item.Status.ObservedGeneration, item.Status.DesiredNumberScheduled, item.Status.CurrentNumberScheduled, item.Status.UpdatedNumberScheduled, item.Status.NumberReady) && item.Status.NumberMisscheduled == 0)
			}
		}
	}

	for _, cluster := range clusters {
		workload, err := cnpgRightsizingWorkload(cluster)
		if err != nil {
			log.Printf("[rightsizing] Failed to read Cluster %s/%s: %v", cluster.GetNamespace(), cluster.GetName(), err)
			unavailable = appendUniqueSorted(unavailable, cnpgClusterKind)
			continue
		}
		workload.hpaManaged = map[string]bool{}
		workloads[workloadIdentity(cnpgClusterKind, cluster.GetNamespace(), cluster.GetName())] = &scanWorkload{
			uid: cluster.GetUID(), kind: cnpgClusterKind, namespace: cluster.GetNamespace(), name: cluster.GetName(), replicas: workload.replicas, workload: workload,
		}
	}

	enrichScanHPA(ctx, cache, scopes, workloads)
	enrichScanCurrentOOM(ctx, cache, scopes, workloads, windowEnd)
	out := make([]scanWorkload, 0, len(workloads))
	for _, workload := range workloads {
		out = append(out, *workload)
	}
	sort.Strings(unavailable)
	return out, unavailable, skippedDaemonSets
}

// daemonSetMatchesNoNode trusts a zero desired count only once the controller
// has observed the current spec: a selector changed to match nodes keeps the
// old status until the controller reconciles it.
func daemonSetMatchesNoNode(ds *appsv1.DaemonSet) bool {
	return ds.Status.DesiredNumberScheduled == 0 && ds.Status.ObservedGeneration >= ds.Generation
}

func listDeployments(lister listersappsv1.DeploymentLister, namespaces []string) ([]*appsv1.Deployment, error) {
	if namespaces == nil {
		return lister.List(labels.Everything())
	}
	var out []*appsv1.Deployment
	for _, namespace := range namespaces {
		items, err := lister.Deployments(namespace).List(labels.Everything())
		if err != nil {
			return nil, err
		}
		out = append(out, items...)
	}
	return out, nil
}

func listStatefulSets(lister listersappsv1.StatefulSetLister, namespaces []string) ([]*appsv1.StatefulSet, error) {
	if namespaces == nil {
		return lister.List(labels.Everything())
	}
	var out []*appsv1.StatefulSet
	for _, namespace := range namespaces {
		items, err := lister.StatefulSets(namespace).List(labels.Everything())
		if err != nil {
			return nil, err
		}
		out = append(out, items...)
	}
	return out, nil
}

func listDaemonSets(lister listersappsv1.DaemonSetLister, namespaces []string) ([]*appsv1.DaemonSet, error) {
	if namespaces == nil {
		return lister.List(labels.Everything())
	}
	var out []*appsv1.DaemonSet
	for _, namespace := range namespaces {
		items, err := lister.DaemonSets(namespace).List(labels.Everything())
		if err != nil {
			return nil, err
		}
		out = append(out, items...)
	}
	return out, nil
}

func enrichScanHPA(ctx context.Context, cache *k8s.ResourceCache, scopes map[string][]string, workloads map[string]*scanWorkload) {
	lister := cache.HorizontalPodAutoscalers()
	if lister == nil {
		return
	}
	// Only this informer's sync state says whether the HPA inventory is
	// readable. The deferred phase as a whole reports false while any unrelated
	// kind is warming, and permanently once one fails, which would withhold a
	// correct recommendation for a reason that has nothing to do with
	// autoscaling.
	if !waitForInformerSynced(ctx, cache, string(k8score.HorizontalPodAutoscalers)) {
		return
	}
	namespaces := scanScopeNamespaces(scopes)
	var hpas []*autoscalingv2.HorizontalPodAutoscaler
	if namespaces == nil {
		var err error
		hpas, err = lister.List(labels.Everything())
		if err != nil {
			return
		}
		markScanHPAAvailable(cache, workloads, "")
	} else {
		for _, namespace := range namespaces {
			items, err := lister.HorizontalPodAutoscalers(namespace).List(labels.Everything())
			if err != nil {
				continue
			}
			hpas = append(hpas, items...)
			markScanHPAAvailable(cache, workloads, namespace)
		}
	}
	for _, hpa := range hpas {
		ref := hpa.Spec.ScaleTargetRef
		workload := workloads[workloadIdentity(ref.Kind, hpa.Namespace, ref.Name)]
		if workload == nil {
			continue
		}
		AddHPATargetResources(workload.workload.hpaManaged, hpa, workload.kind, workload.name)
	}
}

// markScanHPAAvailable records that the HPA inventory was actually readable for
// these workloads. A successful list says nothing about namespaces the informer
// does not watch, so coverage is checked per workload: a cluster-wide scan can
// span both kinds of namespace at once.
func markScanHPAAvailable(cache *k8s.ResourceCache, workloads map[string]*scanWorkload, namespace string) {
	for _, workload := range workloads {
		if namespace != "" && workload.namespace != namespace {
			continue
		}
		if !cache.KindCoversNamespace(string(k8score.HorizontalPodAutoscalers), workload.namespace) {
			continue
		}
		workload.workload.hpaAvailable = true
	}
}

// waitForInformerSynced reports whether an informer finished its initial sync,
// waiting out a warming cache within the same budget a single-workload read
// uses. A kind this cache never watched is not warming, and is left to the
// nil-lister check.
func waitForInformerSynced(ctx context.Context, cache *k8s.ResourceCache, key string) bool {
	deadline := time.Now().Add(warmingRetryBudget)
	for {
		synced, known := cache.InformerSynced(key)
		if synced || !known {
			return true
		}
		if time.Now().After(deadline) {
			return false
		}
		select {
		case <-ctx.Done():
			return false
		case <-time.After(50 * time.Millisecond):
		}
	}
}

// markScanLiveInventoryUnavailable records that a live pod read did not happen
// for these workloads, so an absent OOM signal means nothing was asked rather
// than nothing was found. An empty kind marks every workload.
func markScanLiveInventoryUnavailable(workloads map[string]*scanWorkload, kind string) {
	for _, workload := range workloads {
		if kind == "" || strings.EqualFold(workload.kind, kind) {
			workload.workload.liveInventoryUnavailable = true
		}
	}
}

// scanNeedsReplicaSets reports whether any workload in the scan resolves its
// pods through a ReplicaSet. A StatefulSet or DaemonSet owns its pods directly,
// so a scan of only those must not wait on a deferred informer it never reads.
func scanNeedsReplicaSets(workloads map[string]*scanWorkload) bool {
	for _, workload := range workloads {
		if strings.EqualFold(workload.kind, "Deployment") {
			return true
		}
	}
	return false
}

func enrichScanCurrentOOM(ctx context.Context, cache *k8s.ResourceCache, scopes map[string][]string, workloads map[string]*scanWorkload, windowEnd time.Time) {
	// A warming informer hands out a non-nil lister that answers nothing, which
	// would read as a cluster with no OOM-killed pods anywhere. The scan pays
	// this wait once rather than per workload.
	if !waitForInformerSynced(ctx, cache, "pods") || cache.Pods() == nil {
		markScanLiveInventoryUnavailable(workloads, "")
		return
	}
	// Default false: a scan that needs no ReplicaSets never establishes them,
	// and must not then be treated as having read a lister it never touched.
	ownersReadable := false
	if scanNeedsReplicaSets(workloads) {
		ownersReadable = cache.ReplicaSets() != nil && waitForInformerSynced(ctx, cache, "replicasets")
	}
	if ctx.Err() != nil {
		// Nobody is waiting for this scan; do not walk the cluster for it.
		markScanLiveInventoryUnavailable(workloads, "")
		return
	}
	// A lister that is synced and non-nil still only answers for the namespaces
	// its informer watches. An empty result for a namespace outside that scope
	// is not "no OOM-killed pods" — it is no answer, and it has to be reported
	// per workload because the scan can span both kinds of namespace at once.
	for _, workload := range workloads {
		if !cache.KindCoversNamespace("pods", workload.namespace) {
			workload.workload.liveInventoryUnavailable = true
			continue
		}
		if strings.EqualFold(workload.kind, "Deployment") &&
			(!ownersReadable || !cache.KindCoversNamespace("replicasets", workload.namespace)) {
			workload.workload.liveInventoryUnavailable = true
		}
	}

	namespaces := scanScopeNamespaces(scopes)
	pods, podsListed := scanPods(cache, namespaces)
	if !podsListed {
		markScanLiveInventoryUnavailable(workloads, "")
		return
	}
	collectPodIdentities := cloud.IsAuthenticatedTunnelRequest(ctx)
	for _, pod := range pods {
		owner := metav1.GetControllerOf(pod)
		if owner == nil {
			continue
		}
		switch owner.Kind {
		case "ReplicaSet":
			if !ownersReadable {
				continue
			}
			rs, err := cache.ReplicaSets().ReplicaSets(pod.Namespace).Get(owner.Name)
			if err != nil {
				if !apierrors.IsNotFound(err) {
					markScanLiveInventoryUnavailable(workloads, "Deployment")
				}
				continue
			}
			if !k8s.ControllerMatchesIdentity(owner, "ReplicaSet", rs.Name, "apps", rs.UID) {
				continue
			}
			owner = metav1.GetControllerOf(rs)
			if owner == nil || owner.Kind != "Deployment" {
				continue
			}
		case "DaemonSet", "StatefulSet", cnpgClusterKind:
		default:
			continue
		}
		workload := workloads[workloadIdentity(owner.Kind, pod.Namespace, owner.Name)]
		if workload == nil || !k8s.ControllerMatchesIdentity(owner, workload.kind, workload.name, workload.group(), workload.uid) {
			continue
		}
		if workload.kind == cnpgClusterKind && !cnpg.IsInstancePod(pod, workload.namespace, workload.name, workload.uid) {
			continue
		}
		if collectPodIdentities {
			workload.workload.observeSizingPodIdentity(ctx, cache, pod)
		}
		workload.workload.observePodResize(pod)
		workload.workload.qos.Observe(pod.Status.QOSClass)
		workload.workload.observePodTerminations(pod, windowEnd)
	}
}

// scanPods reports false if any list failed: a short pod list reads as pods
// without OOM history rather than pods that were never examined.
func scanPods(cache *k8s.ResourceCache, namespaces []string) ([]*corev1.Pod, bool) {
	if namespaces == nil {
		pods, err := cache.Pods().List(labels.Everything())
		if err != nil {
			return nil, false
		}
		return pods, true
	}
	var pods []*corev1.Pod
	for _, namespace := range namespaces {
		items, err := cache.Pods().Pods(namespace).List(labels.Everything())
		if err != nil {
			return nil, false
		}
		pods = append(pods, items...)
	}
	return pods, true
}

func scanScopeNamespaces(scopes map[string][]string) []string {
	seen := map[string]bool{}
	for _, kind := range []string{"Deployment", "StatefulSet", "DaemonSet", cnpgClusterKind} {
		namespaces, ok := scopes[kind]
		if !ok {
			continue
		}
		if namespaces == nil {
			return nil
		}
		for _, namespace := range namespaces {
			seen[namespace] = true
		}
	}
	out := make([]string, 0, len(seen))
	for namespace := range seen {
		out = append(out, namespace)
	}
	sort.Strings(out)
	return out
}

func workloadIdentity(kind, namespace, name string) string {
	return strings.ToLower(kind) + "\x00" + namespace + "\x00" + name
}
