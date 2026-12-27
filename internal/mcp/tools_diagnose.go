package mcp

import (
	"context"
	"errors"
	"fmt"
	"log"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"

	capacitymodel "github.com/skyhook-io/radar/internal/capacity"
	"github.com/skyhook-io/radar/internal/issues"
	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/internal/meaningfulchanges"
	"github.com/skyhook-io/radar/internal/reachability"
	collector "github.com/skyhook-io/radar/internal/runtimeevidence"
	"github.com/skyhook-io/radar/internal/server"
	"github.com/skyhook-io/radar/internal/trace"
	aicontext "github.com/skyhook-io/radar/pkg/ai/context"
	pkgauth "github.com/skyhook-io/radar/pkg/auth"
	"github.com/skyhook-io/radar/pkg/capacityapi"
	"github.com/skyhook-io/radar/pkg/issuesapi"
	"github.com/skyhook-io/radar/pkg/k8score"
	"github.com/skyhook-io/radar/pkg/karpenter"
	"github.com/skyhook-io/radar/pkg/ownership"
	"github.com/skyhook-io/radar/pkg/probe"
	"github.com/skyhook-io/radar/pkg/resourcecontext"
	"github.com/skyhook-io/radar/pkg/resourceid"
	"github.com/skyhook-io/radar/pkg/timeline"
)

// diagnoseCommonInput is the non-mutating diagnose contract shared by both MCP
// endpoints. Workloads resolve to a pod set for log fan-out; GitOps reconcilers
// take a no-pods status path.
type diagnoseCommonInput struct {
	Kind      string `json:"kind" jsonschema:"pod/deployment/statefulset/daemonset/Argo Rollout: logs, events and startup blockers; Job/JobSet/RayJob/Kueue Workload: cached context, related Issues and resource events only; OpenTelemetryCollector/Canary: reconciliation and owned workloads (Canary also shows target); application/kustomization/Flux HelmRelease: sync/health and failure cause; KafkaConnector/KafkaConnect: cached operator evidence; service/ingress/httproute/grpcroute/gateway: network path"`
	Group     string `json:"group,omitempty" jsonschema:"target API group; set for CRDs or kind collisions (argoproj.io for Rollout); built-ins are inferred"`
	Probe     bool   `json:"probe,omitempty" jsonschema:"active reachability test for network entry kinds: when true, augment the static trace with DNS/TCP/TLS/HTTP probes as applicable. Explicitly non-HTTP Service ports stop at TCP; Radar does not send them an unrelated HTTP request. Uses direct TCP when Radar is in-cluster, K8s API server proxy from a laptop - the same call works either way. Probes can escalate the static verdict when failures are unanimous on a hop, but never soften broken or unknown. Probe failures attributable to the vantage (e.g. NetworkPolicy blocking Radar's path) can produce false-positive escalations; the per-hop chip carries the granular signal. Costs 0-3s wall time. No effect for non-network kinds."`
	Namespace string `json:"namespace" jsonschema:"resource namespace"`
	Name      string `json:"name" jsonschema:"resource name"`
	Container string `json:"container,omitempty" jsonschema:"for targets that collect logs only: container name; defaults to all containers; diagnose a child to choose its own container"`
	TailLines int    `json:"tail_lines,omitempty" jsonschema:"for targets that collect logs only: lines per Pod/container per stream; default 100, max 1000"`
	Since     string `json:"since,omitempty" jsonschema:"for targets that collect logs only: duration (e.g. 30s, 10m, 1h); empty = full available log history"`
}

// diagnoseInput is the full /mcp contract. InCluster is the only mutating
// option and therefore does not exist in diagnoseReadOnlyInput.
type diagnoseInput struct {
	diagnoseCommonInput
	InCluster bool `json:"in_cluster,omitempty" jsonschema:"network entry kinds only: run the reachability probe from inside the cluster, where NetworkPolicy and service-mesh mTLS apply, not from where Radar runs. Use it when a diagnose with probe=true returned a route with confidence:indirect or verdict:unknown (the real traffic path is not confirmed). This creates pods: up to 5 short-lived probe pods, one per route, in turn, as you (restricted, non-root, no service-account token); Radar tries to delete each probe's Job after it runs, and the Job's 60s TTL after it finishes is the backstop; it needs create jobs, list pods and get pods/log in the namespace, and turns probe on. HTTP(S) routes send their declared request; non-HTTP Service ports get TCP only. A clean probe of a route's declared request upgrades it to confidence:real, and the verdict and headline follow; a probe that fails or degrades (5xx, TLS problem), or that tests a guessed (wildcard/regex) path or a custom path other than the declared one, is evidence only and leaves the route unchanged. A route behind an entry is dialed at its backend (rows carry segment:'backend'), so the entry path is not tested. If a probe pod cannot start you get the reason; if you cannot create pods, a kubectl command to run by hand. Each route adds seconds."`
}

// diagnoseReadOnlyInput is the strict /mcp-readonly contract. Schema validation
// rejects in_cluster because the field is absent.
type diagnoseReadOnlyInput struct {
	diagnoseCommonInput
}

func handleDiagnoseReadOnly(ctx context.Context, req *mcp.CallToolRequest, input diagnoseReadOnlyInput) (*mcp.CallToolResult, any, error) {
	ctx = context.WithValue(ctx, applicationActionsDisabledKey{}, true)
	return handleDiagnose(ctx, req, diagnoseInput{diagnoseCommonInput: input.diagnoseCommonInput})
}

// diagnoseResponse is the bundled output. logsCurrent + logsPrevious are
// fanned out across the resolved pod set; events is recent dedup'd Warning
// events filtered to either the workload controller OR any of its pods.
// LogsError + EventsError distinguish "no logs/events exist" from "couldn't
// fetch them" (nil kube client, lister error). Without these fields, an
// agent reading empty arrays as ground truth would misdiagnose.
// NarrowHint is set when the resolved pod set was capped for log fan-out
// — see capDiagnosePods.
type diagnoseResponse struct {
	ApplicationEvidenceActions  []applicationEvidenceAction      `json:"applicationEvidenceActions,omitempty"`
	Resource                    any                              `json:"resource"`
	ResourceContext             *resourcecontext.ResourceContext `json:"resourceContext,omitempty"`
	LogsCurrent                 []podLogEntry                    `json:"logsCurrent,omitempty"`
	LogsPrevious                []podLogEntry                    `json:"logsPrevious,omitempty"`
	CrashCause                  []diagnoseCrashCause             `json:"crashCause,omitempty"`
	CrashCauseTruncated         bool                             `json:"crashCauseTruncated,omitempty"`
	LogsError                   string                           `json:"logsError,omitempty"`
	Events                      []aicontext.DeduplicatedEvent    `json:"events,omitempty"`
	EventsTotalGroups           int                              `json:"eventsTotalGroups,omitempty"`
	EventsError                 string                           `json:"eventsError,omitempty"`
	LogCoverage                 *diagnoseLogCoverage             `json:"logCoverage,omitempty"`
	ExpectedPreviousLogAbsences []diagnosePodContainerRef        `json:"expectedPreviousLogAbsences,omitempty"`
	// StartupBlockers carries why the workload can't reach Running when that's
	// the failure mode, spanning the whole pre-Running path: unschedulable pods
	// (offending node constraint named), admission rejections (quota/
	// PodSecurity/webhook — where no Pod is created), or post-bind CNI/volume
	// stalls. Empty does not rule out blockers outside the available evidence. Named for the symptom
	// ("can't start"), not the subsystem — "scheduling" alone would mislead,
	// since it also covers admission and post-bind.
	StartupBlockers []startupBlocker `json:"startupBlockers,omitempty"`
	// CapacityProvisioning is attached when pending pods of this workload are
	// waiting on Ready Karpenter NodePool(s). It carries the matched pool(s),
	// recent launch-failure summaries, and a bounded sample of NodePool/NodeClaim
	// launch-failure events.
	CapacityProvisioning *diagnoseCapacityProvisioning `json:"capacityProvisioning,omitempty"`
	// RelatedIssues is what Radar's issues engine already classified for this
	// object: the grouped issues whose subject OR an affected member is the
	// diagnosed resource (crashloop, missing refs, HPA can't-scale, GitOps
	// failure, …). Saves the agent re-deriving from raw logs/events what the
	// issue engine knows. Empty does not rule out findings outside the caller's
	// readable evidence or the detectors Radar runs.
	RelatedIssues []issues.Issue           `json:"relatedIssues,omitempty"`
	ChangeContext *issuesapi.ChangeContext `json:"changeContext,omitempty"`
	RecentChanges []issuesapi.RecentChange `json:"recentChanges,omitempty"`
	// RecentChangesCoverageLimited is true when at least one referenced source
	// could not be queried under the caller's per-kind RBAC. It deliberately does
	// not expose how many hidden sources or rows exist.
	RecentChangesCoverageLimited bool   `json:"recentChangesCoverageLimited,omitempty"`
	RecentChangesSaturated       bool   `json:"recentChangesSaturated,omitempty"`
	RecentChangesError           string `json:"recentChangesError,omitempty"`
	// DNSContext is attached only when this diagnosed resource shows DNS
	// symptoms or has non-default DNS settings. It includes cluster DNS facts
	// without adding one kube-system issue to every namespaced issue list.
	DNSContext *diagnoseDNSContext `json:"dnsContext,omitempty"`
	// ActiveChaos is attached when active, caller-readable Chaos Mesh
	// experiments target this workload or its pods.
	ActiveChaos *issuesapi.ClusterChaosContext `json:"activeChaos,omitempty"`
	// Limitations records non-identifying scope limits that apply to this bundle
	// (e.g., cross-namespace chaos checks skipped for namespace-scoped callers).
	Limitations []string `json:"limitations,omitempty"`
	Pods        int      `json:"pods"`
	// PodNames lists the pods the diagnosed workload controls now, by
	// ownership, sorted and cut to the first diagnoseMetricsMaxPods with
	// PodNamesTruncated set when more exist. They are the exact set an agent
	// should scope its own Prometheus queries to (pod=~'^(a|b)$').
	PodNames          []string `json:"podNames,omitempty"`
	PodNamesTruncated bool     `json:"podNamesTruncated,omitempty"`
	NarrowHint        string   `json:"narrowHint,omitempty"`
	// Warnings are state-derived advisories on the diagnosed object — e.g.,
	// "resource is being deleted", "managed by Helm, edits may revert",
	// "condition has been False since creation". Empty when nothing notable.
	Warnings []string `json:"warnings,omitempty"`
	// GitOpsDiagnosis is set only for GitOps reconcilers (Argo Application /
	// Flux Kustomization / HelmRelease), which have no pods — see gitopsDiagnosis.
	GitOpsDiagnosis *gitopsDiagnosis `json:"gitopsDiagnosis,omitempty"`
	// RunningCode and ConfigRevision are get_resource's cache-only summary of
	// the commits the containers run and the GitOps revision last deployed,
	// for the diagnosed workload or, for a Pod, the workload that owns it.
	RunningCode    *mcpRunningCode    `json:"runningCode,omitempty"`
	ConfigRevision *mcpConfigRevision `json:"configRevision,omitempty"`
	// Metrics is the workload's cpu/memory/restarts over the diagnose window
	// for the same pod set the rest of the bundle covers. Omitted when no
	// Prometheus is configured, the pod set is empty, or the caller cannot get
	// the diagnosed resource — see diagnoseMetrics.
	Metrics *diagnoseMetrics `json:"metrics,omitempty"`
}

// diagnoseLogCoverage is structured collection metadata shared by agent and UI
// consumers. NarrowHint remains useful agent guidance; these fields let UIs
// represent the same limits without parsing that prose.
// SelectedPods counts fan-out targets, not successful reads. TotalLines counts
// diagnostic-filter output before the aggregate cap (including fallback tails),
// not the container's full history. ShownLines counts lines retained after it.
// TotalPods/ShownPods count pods contributing at least one line before/after
// that aggregate cap, not selected pods or all successful (possibly empty) reads.
type diagnoseLogCoverage struct {
	ResolvedPods       int  `json:"resolvedPods"`
	SelectedPods       int  `json:"selectedPods"`
	SelectionTruncated bool `json:"selectionTruncated,omitempty"`
	ShownLines         int  `json:"shownLines"`
	TotalLines         int  `json:"totalLines"`
	ShownPods          int  `json:"shownPods"`
	TotalPods          int  `json:"totalPods"`
	ContentTruncated   bool `json:"contentTruncated,omitempty"`
}

type diagnosePodContainerRef struct {
	Pod       string `json:"pod"`
	Container string `json:"container"`
}

func expectedPreviousLogAbsencesForDiagnose(entries []podLogEntry) []diagnosePodContainerRef {
	var absences []diagnosePodContainerRef
	for _, entry := range entries {
		// Status must establish no prior instance, and the read must either
		// succeed empty or return the specific kubelet previous-instance absence.
		// Permission/transport/read failures remain collection limitations even
		// when the cached status says zero restarts.
		if !entry.expectedPreviousAbsence || entry.RawLines != 0 || (entry.Error != "" && !entry.previousLogNotFound) {
			continue
		}
		absences = append(absences, diagnosePodContainerRef{
			Pod:       entry.Pod,
			Container: entry.Container,
		})
	}
	return absences
}

// gitopsDiagnosis is the status summary for a GitOps reconciler. The actionable
// cause/remediation is NOT duplicated here — it flows via diagnoseResponse.
// RelatedIssues, which carries the parsed gitops_* issue for the same object.
type gitopsDiagnosis struct {
	Tool           string `json:"tool"`                     // argocd | flux
	Sync           string `json:"sync,omitempty"`           // Argo status.sync.status
	Health         string `json:"health,omitempty"`         // Argo status.health.status
	OperationPhase string `json:"operationPhase,omitempty"` // Argo status.operationState.phase
	// Flux equivalents — a Kustomization/HelmRelease has no Argo sync/health
	// rollup, so summarize from the Ready condition, suspend flag, and the last
	// successfully applied revision instead.
	Suspended bool   `json:"suspended,omitempty"`       // Flux spec.suspend
	Ready     string `json:"ready,omitempty"`           // Flux Ready condition: "<status>: <reason>"
	Revision  string `json:"appliedRevision,omitempty"` // Flux status.lastAppliedRevision
}

// startupBlocker is the compact row diagnose embeds for one reason a workload
// can't reach Running — the same signal the issues tool emits, scoped here to
// this workload (bind-time, admission, or post-bind).
type startupBlocker struct {
	Kind     string `json:"kind"`
	Name     string `json:"name"`
	Reason   string `json:"reason"`
	Severity string `json:"severity"`
	Message  string `json:"message"`
	Cause    string `json:"cause,omitempty"`
	Action   string `json:"action,omitempty"`
}

const maxDiagnoseCapacityFailureEvents = 8

type diagnoseCapacityProvisioning struct {
	TargetPools           []string                       `json:"targetPools"`
	Pools                 []diagnosePoolLaunchFailure    `json:"pools,omitempty"`
	RecentEvents          []diagnoseCapacityFailureEvent `json:"recentEvents,omitempty"`
	RecentEventsTruncated bool                           `json:"recentEventsTruncated,omitempty"`
	HistoryUnavailable    string                         `json:"historyUnavailable,omitempty"`
	HistoryTruncated      bool                           `json:"historyTruncated,omitempty"`
}

type diagnosePoolLaunchFailure struct {
	Pool              string                          `json:"pool"`
	TotalFailures     int                             `json:"totalFailures"`
	LaunchFailures    int                             `json:"launchFailures,omitempty"`
	BlockedProvisions int                             `json:"blockedProvisions,omitempty"`
	Reasons           []capacityapi.ActionReasonCount `json:"reasons,omitempty"`
	LatestAt          time.Time                       `json:"latestAt,omitzero"`
	LatestReason      string                          `json:"latestReason,omitempty"`
	LatestMessage     string                          `json:"latestMessage,omitempty"`
}

type diagnoseCapacityFailureEvent struct {
	At      time.Time                  `json:"at"`
	Kind    string                     `json:"kind"`
	Name    string                     `json:"name"`
	Pool    string                     `json:"pool"`
	Reason  string                     `json:"reason"`
	Message string                     `json:"message,omitempty"`
	Source  capacityapi.EvidenceSource `json:"source,omitempty"`
}

// diagnoseDNSContext is what diagnose knows about DNS for a workload: the
// signals observed on it, and the rewrite and template rules in the cluster's
// CoreDNS ConfigMaps.
type diagnoseDNSContext struct {
	Signals      []string          `json:"signals,omitempty"`
	CoreDNSRules []diagnoseDNSRule `json:"coreDNSRules,omitempty"`
	// OmittedCoreDNSRules counts stored rules left out of CoreDNSRules by the cap.
	OmittedCoreDNSRules int `json:"omittedCoreDNSRules,omitempty"`
}

// diagnoseDNSRule is one rewrite or template rule copied from a stored CoreDNS
// Corefile, with no verdict attached.
type diagnoseDNSRule struct {
	Kind      string `json:"kind"`
	Namespace string `json:"namespace"`
	Name      string `json:"name"`
	Key       string `json:"key"`
	Line      int    `json:"line"`
	Text      string `json:"text"`
	Truncated bool   `json:"truncated,omitempty"`
}

// maxDiagnosePods caps the log fan-out so large DaemonSets / Deployments
// don't trigger N × M concurrent apiserver /pods/{name}/log calls and an
// unbounded response. Chosen to comfortably cover typical Deployment
// replica counts (3–5) and small DaemonSets (one-per-node on a 10-node
// cluster) while still bounding the worst case.
const maxDiagnosePods = 10

// capDiagnosePods returns the subset of pods to fetch logs from when the
// resolved set is larger than the cap. Pods are sorted by total container
// restart count descending so the most-likely-broken ones are sampled
// first. Returns the (possibly trimmed) slice and a truncated flag.
func capDiagnosePods(pods []*corev1.Pod, cap int) ([]*corev1.Pod, bool) {
	if len(pods) <= cap {
		return pods, false
	}
	sorted := make([]*corev1.Pod, len(pods))
	copy(sorted, pods)
	sort.SliceStable(sorted, func(i, j int) bool {
		return podTotalRestarts(sorted[i]) > podTotalRestarts(sorted[j])
	})
	return sorted[:cap], true
}

func podTotalRestarts(p *corev1.Pod) int32 {
	if p == nil {
		return 0
	}
	var total int32
	for _, cs := range p.Status.ContainerStatuses {
		total += cs.RestartCount
	}
	for _, cs := range p.Status.InitContainerStatuses {
		total += cs.RestartCount
	}
	return total
}

func handleDiagnose(ctx context.Context, _ *mcp.CallToolRequest, input diagnoseInput) (*mcp.CallToolResult, any, error) {
	if input.Namespace == "" {
		return nil, nil, fmt.Errorf("namespace is required")
	}
	if input.Name == "" {
		return nil, nil, fmt.Errorf("name is required")
	}
	if kind, group, ok := batchDiagnoseTarget(input.Kind); ok {
		if input.Group != "" && input.Group != group {
			return nil, nil, fmt.Errorf("invalid group %q for %s: expected %q", input.Group, input.Kind, group)
		}
		return readMCPResource(ctx, getResourceInput{Kind: kind, Group: group, Namespace: input.Namespace, Name: input.Name, Include: "issues,events"}, resourcecontext.TierDiagnostic)
	}
	if kind, ok := strimziDiagnoseKind(input.Kind); ok {
		return handleStrimziDiagnose(ctx, input, kind)
	}
	// GitOps reconcilers (Argo Application / Flux Kustomization / HelmRelease)
	// have no pods, so they take a dedicated path: reconciler status summary +
	// the parsed failure issue (via RelatedIssues), no log/pod fan-out.
	if gk, group, resource, tool, ok := gitopsDiagnoseTarget(input.Kind); ok {
		if input.Group != "" && !strings.EqualFold(input.Group, group) {
			return nil, nil, fmt.Errorf("invalid group %q for %s: expected %q", input.Group, input.Kind, group)
		}
		input.Group = group
		return handleGitOpsDiagnose(ctx, input, gk, group, resource, tool)
	}
	// Network entry kinds get a path-shaped trace instead of pod-log fan-out
	// - "this Service is broken because the upstream Route's parent Gateway
	// is not Accepted" is a different shape of answer than logs+events. See
	// internal/trace.
	if traceKind, ok := networkTraceKind(input.Kind); ok {
		expectedGroup := networkDiagnoseGroup(traceKind)
		if input.Group != "" && !strings.EqualFold(input.Group, expectedGroup) {
			return nil, nil, fmt.Errorf("diagnose does not support %s in API group %q; expected %q", input.Kind, input.Group, expectedGroup)
		}
		input.Group = expectedGroup
		return handleNetworkTraceDiagnose(ctx, input, traceKind)
	}
	if canonicalKind, group, resource, ok := operatorDiagnoseTarget(input.Kind); ok {
		if input.Group != "" && input.Group != group {
			return nil, nil, fmt.Errorf("invalid group %q for %s: expected %q", input.Group, input.Kind, group)
		}
		input.Group = group
		return handleOperatorDiagnose(ctx, input, canonicalKind, resource)
	}
	resp, err := diagnoseWorkload(ctx, input, nil)
	if err != nil {
		return nil, nil, err
	}
	if rc := resp.ResourceContext; rc != nil && rc.AppReferences != nil {
		suggestServiceNamespace(ctx, rc.AppReferences.ServiceEnv)
	}
	return toJSONResult(resp)
}

// diagnoseWorkload is also the bounded bundle for an operator's observed child.
// expectedOwner refuses a child replaced or reparented after ownership lookup.
// Cached ordinary workload evidence follows namespace visibility, as RelatedIssues
// does. Operator-derived references retain their exact-kind Get requirement;
// live logs and metrics keep their own authorization.
func diagnoseWorkload(ctx context.Context, input diagnoseInput, expectedOwner *ownership.Observation) (*diagnoseResponse, error) {
	kindNorm := normalizeDiagnoseKind(input.Kind)
	if kindNorm == "" {
		return nil, fmt.Errorf("invalid kind %q: must be pod, deployment, statefulset, daemonset, Argo Rollout, Job, JobSet, RayJob, Kueue Workload, OpenTelemetryCollector, Canary, application, kustomization, Flux HelmRelease, Strimzi KafkaConnector or KafkaConnect, or a network entry kind (service, ingress, httproute, grpcroute, gateway)", input.Kind)
	}
	expectedGroup := workloadDiagnoseGroup(kindNorm)
	if input.Group != "" && !strings.EqualFold(input.Group, expectedGroup) {
		return nil, fmt.Errorf("invalid group %q for %s: expected %q", input.Group, input.Kind, expectedGroup)
	}
	input.Group = expectedGroup
	if expectedOwner != nil && !canReadInNamespace(ctx, input.Group, kindNorm, input.Namespace, "get") {
		return nil, fmt.Errorf("forbidden: cannot get %s.%s in namespace %q", kindNorm, input.Group, input.Namespace)
	}

	if !checkNamespaceAccess(ctx, input.Namespace) {
		return nil, fmt.Errorf("forbidden: no access to namespace %q", input.Namespace)
	}

	conn := k8s.BoundOrCurrent(ctx)
	cache := conn.ResourceCache()
	if cache == nil {
		return nil, errNotConnected()
	}
	cache, _, err := planResourceInventory(ctx, kindNorm, input.Group, []string{input.Namespace}, true)
	if err != nil {
		return nil, err
	}

	var obj runtime.Object
	if input.Group != "" && !k8s.TypedKindOwnsGroup(kindNorm, input.Group) {
		u, err := fetchMCPDynamicResource(ctx, cache, kindNorm, input.Group, input.Namespace, input.Name)
		if err != nil {
			return nil, err
		}
		obj = u
	} else {
		var err error
		obj, err = k8s.FetchResource(cache, kindNorm, input.Namespace, input.Name)
		if err != nil {
			return nil, resourceGetError(ctx, err, kindNorm, input.Namespace, input.Name)
		}
	}
	if expectedOwner != nil && !ownedByOperator(obj, *expectedOwner) {
		return nil, fmt.Errorf("workload no longer has the observed operator owner; retry diagnose")
	}
	obj = k8s.WithTypeMeta(obj)
	objectMeta, err := meta.Accessor(obj)
	if err != nil {
		return nil, fmt.Errorf("failed to read resource metadata: %w", err)
	}
	gvk := obj.GetObjectKind().GroupVersionKind()
	canonicalGroup := gvk.Group
	canonicalKind := gvk.Kind
	if canonicalKind == "" {
		canonicalKind = kindNorm
	}
	minified, err := aicontext.Minify(obj, aicontext.LevelDetail)
	if err != nil {
		return nil, fmt.Errorf("failed to minify: %w", err)
	}

	pods, podsErr := resolveDiagnosePods(cache, kindNorm, input.Namespace, input.Name, obj)
	podsNotListable := errors.Is(podsErr, errPodsNotListable)
	podsCacheWarming := errors.Is(podsErr, errPodsCacheWarming)
	if podsErr != nil && !podsNotListable && !podsCacheWarming {
		return nil, podsErr
	}
	issueSummary, issueRows, _ := computeMCPIssueContext(ctx, cache, canonicalGroup, canonicalKind, input.Namespace, input.Name, true, false)
	resCtx := buildMCPResourceContextWithStaleChecks(
		ctx,
		obj,
		kindNorm,
		input.Namespace,
		input.Name,
		resourcecontext.TierDiagnostic,
		k8s.FindStaleSecretEnvChecksForPods(ctx, cache, pods),
		issueSummary,
	)

	tailLines := int64(100)
	if input.TailLines > 0 {
		tailLines = int64(input.TailLines)
	}
	if tailLines > 1000 {
		tailLines = 1000
	}

	sinceSeconds, err := parseLogsSince(input.Since)
	if err != nil {
		return nil, err
	}

	// Vitals run beside the log fan-out under their own budget, gated per
	// kind: the namespace check above only proves the caller may see the
	// namespace, while the pod set and the object came from the shared cache.
	var (
		metrics   *diagnoseMetrics
		metricsWG sync.WaitGroup
	)
	metricsWG.Add(1)
	go func() {
		defer metricsWG.Done()
		metrics = diagnoseWorkloadMetrics(ctx, input.Group, kindNorm, input.Namespace, input.Name, pods, podsErr, diagnoseMetricsSince(sinceSeconds), time.Now())
	}()

	podNames, podNamesTruncated := diagnosePodNames(pods)
	resp := diagnoseResponse{
		Resource:          minified,
		ResourceContext:   resCtx,
		Pods:              len(pods),
		PodNames:          podNames,
		PodNamesTruncated: podNamesTruncated,
		// Surface the issues Radar already classified for this object (subject
		// or affected member), scoped to its namespace — so the agent sees
		// "crashloop + missing ConfigMap" up front, not just raw logs.
		RelatedIssues: issueRows,
	}

	// Cap the log fan-out so a DaemonSet with 50 nodes doesn't trigger
	// 50 × N containers × 2 (current + previous) concurrent apiserver
	// /pods/{name}/log requests and a multi-MB response. Sample the
	// "most likely broken" pods first by total restart count — the
	// failing pods are usually the ones a debugger wants logs from
	// anyway. Emit a narrowHint so the caller knows to drill down via
	// kind=pod + specific pod name when they want full coverage.
	logPods, logsTruncated := capDiagnosePods(pods, maxDiagnosePods)
	logCoverage := &diagnoseLogCoverage{
		ResolvedPods:       len(pods),
		SelectedPods:       len(logPods),
		SelectionTruncated: logsTruncated,
	}
	resp.LogCoverage = logCoverage

	// Fan out current + previous in parallel — previous is expected to error
	// for healthy pods (no previous container instance); fetchPodLogs records
	// per-entry Error so the caller can see which streams failed without
	// blocking the whole diagnose call. When the kube client is unavailable
	// (auth drop, expired token, missing rest.Config), we surface that as
	// LogsError instead of silently returning empty arrays — without it the
	// agent can't distinguish "no logs" from "couldn't fetch logs."
	if len(logPods) > 0 {
		if k8s.ClientFromContext(ctx) == nil {
			resp.LogsError = "no kube client on context — logs unavailable for this request"
		} else {
			var (
				current, previous []podLogEntry
				wg                sync.WaitGroup
			)
			wg.Add(2)
			go func() {
				defer wg.Done()
				current = fetchPodLogs(ctx, logPods, input.Namespace, input.Container, "", tailLines, sinceSeconds, false)
			}()
			go func() {
				defer wg.Done()
				previous = fetchPodLogs(ctx, logPods, input.Namespace, input.Container, "", tailLines, sinceSeconds, true)
			}()
			wg.Wait()
			resp.LogsCurrent = current
			resp.LogsPrevious = previous
			resp.CrashCause, resp.CrashCauseTruncated = crashCauseForDiagnose(logPods, current, previous, time.Now())
		}
	}
	if logsTruncated {
		resp.NarrowHint = fmt.Sprintf(
			"workload has %d pods; sampled top %d by restart count for logs — for full coverage, call diagnose with kind=pod and a specific pod name, or fall back to get_workload_logs which fans out across all pods",
			len(pods), len(logPods),
		)
	}

	events, total, eventsExcluded, eventErr := fetchEventsForResource(cache, kindNorm, canonicalGroup, input.Namespace, input.Name, objectMeta.GetUID(), types.UID(objectMeta.GetAnnotations()[corev1.MirrorPodAnnotationKey]), pods, 10)
	resp.Events, resp.EventsTotalGroups = events, total
	if eventErr != nil {
		resp.EventsError = eventErr.Error()
	}
	resp.StartupBlockers, resp.CapacityProvisioning = startupBlockersAndProvisioning(ctx, cache, kindNorm, canonicalGroup, input.Namespace, input.Name, pods)

	if len(resp.RelatedIssues) > 0 || len(resp.StartupBlockers) > 0 {
		if p := issues.NewCacheProviderFor(k8s.BoundOrCurrent(ctx)); p != nil {
			resp.ChangeContext = p.ChangeContextForIssue(issues.Issue{
				Group:     canonicalGroup,
				Kind:      canonicalKind,
				Namespace: input.Namespace,
				Name:      input.Name,
			})
		}
	}
	changeSourceAPIVersion := func(sourceKind string) string {
		if meaningfulchanges.ConfigMapKind(sourceKind) || sourceKind == "Secret" {
			return "v1"
		}
		return gvk.GroupVersion().String()
	}
	disc := k8s.BoundOrCurrent(ctx).Discovery()
	viewer := recentChangeViewer(ctx)
	changesResult, changesCoverageLimited, changesErr := meaningfulchanges.RecentForWorkloadAndConfigMapsAuthorizedDetailed(
		ctx,
		obj,
		kindNorm,
		input.Namespace,
		input.Name,
		meaningfulchanges.DefaultSince,
		meaningfulchanges.ResourceLimit,
		meaningfulchanges.DefaultFieldLimit,
		func(sourceKind, _ string) bool {
			return disc.ChangeReadAllowed(
				sourceKind,
				changeSourceAPIVersion(sourceKind),
				input.Namespace,
				mcpChangeAuthorizer(ctx),
			)
		},
		viewer,
	)
	resp.RecentChangesCoverageLimited = changesCoverageLimited || runningCodeChangesWithheld(gvk.Group, canonicalKind, input.Namespace, viewer)
	resp.RecentChangesSaturated = changesResult.OutputCapped || changesResult.FetchSaturated
	if changesErr != nil {
		resp.RecentChangesError = changesErr.Error()
	} else if len(changesResult.Changes) > 0 {
		// The source predicate skips unauthorized targets before querying. Keep
		// the shared row filter as a fail-closed defense if a timeline result's
		// identity does not match the source Radar asked for.
		resp.RecentChanges = filterRecentChangesRBAC(ctx, changesResult.Changes)
	}
	if applicationActionsAllowed(ctx) {
		deps := trace.Deps{Cache: cache, Client: k8s.ClientFromContext(ctx), Dynamic: conn.DynamicResourceCache(), Discovery: conn.Discovery(), AllowedNamespaces: filterNamespacesForUser(ctx, nil)}
		candidates := collector.ResolveCandidates(ctx, deps, collector.Subject{Kind: canonicalKind, Group: canonicalGroup, Namespace: input.Namespace, Name: input.Name})
		if candidates.SubjectUID != "" && candidates.SubjectUID == string(objectMeta.GetUID()) {
			resp.ApplicationEvidenceActions = applicationActions(ctx, deps, candidates)
		}
	}
	if target, ok := runningCodeTarget(ctx, cache, obj, canonicalGroup, canonicalKind, input.Namespace, input.Name); ok {
		resp.RunningCode, resp.ConfigRevision = readRunningCode(ctx, cache, target.ref.Kind, target.ref.Group, target.ref.Namespace, target.ref.Name, target.uid)
		if resp.RunningCode != nil && target.owner {
			resp.RunningCode.Scope = runningCodeScopeOwningWorkloadCohorts
			resp.RunningCode.Workload = &target.ref
			resp.RunningCode.More = runningCodeMoreHint(target.ref)
		}
	}
	resp.DNSContext = dnsContextForDiagnose(ctx, cache, obj, pods, resp.LogsCurrent, resp.LogsPrevious, resp.Events)
	resp.ActiveChaos = chaosContextForDiagnose(ctx, conn, obj, input.Namespace, pods)
	if lim := chaosScopeLimitation(ctx, conn); lim != "" {
		resp.Limitations = append(resp.Limitations, lim)
	}
	resp.Warnings = resourceContextWarnings(obj, resCtx, "")
	if podsNotListable {
		// Say it plainly: everything pod-derived is empty because the pods
		// could not be listed, not because the workload has none.
		resp.Warnings = append(resp.Warnings, "Radar cannot establish this workload's Pod membership, so pod logs, pod events and workload metrics are missing from this bundle. Details: "+boundDiagnoseMetricsError(podsErr.Error()))
	}
	if podsCacheWarming {
		resp.Warnings = append(resp.Warnings, "Radar is still loading the caches this workload's pods are resolved through, so pod logs, pod events and workload metrics are missing from this bundle. Retry in a moment. Details: "+boundDiagnoseMetricsError(podsErr.Error()))
	}
	if eventsExcluded > 0 {
		resp.Warnings = append(resp.Warnings, earlierIncarnationEventsNote(eventsExcluded, true))
	}
	capped, capStats := capMultiPodLogBundles(resp.LogsCurrent, resp.LogsPrevious)
	resp.LogsCurrent = capped[0]
	resp.LogsPrevious = capped[1]
	resp.LogCoverage.ShownLines = capStats.ShownLines
	resp.LogCoverage.TotalLines = capStats.TotalLines
	resp.LogCoverage.ShownPods = capStats.ShownPods
	resp.LogCoverage.TotalPods = capStats.TotalPods
	resp.LogCoverage.ContentTruncated = capStats.Truncated
	resp.ExpectedPreviousLogAbsences = expectedPreviousLogAbsencesForDiagnose(resp.LogsPrevious)
	if capStats.Truncated {
		capHint := multiPodLogBundleNarrowHint(input.Namespace, capStats, capStats.FirstOmittedBundle == 1)
		if logsTruncated {
			resp.NarrowHint = fmt.Sprintf(
				"workload has %d pods; sampled top %d by restart count for logs — for a pod outside the sample, call diagnose with kind=pod and its name; %s",
				len(pods), len(logPods), capHint,
			)
		} else {
			resp.NarrowHint = capHint
		}
	}
	metricsWG.Wait()
	resp.Metrics = metrics
	return &resp, nil
}

func batchDiagnoseTarget(kind string) (canonical, group string, ok bool) {
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case "job", "jobs":
		return "Job", "batch", true
	case "jobset", "jobsets":
		return "JobSet", "jobset.x-k8s.io", true
	case "rayjob", "rayjobs":
		return "RayJob", "ray.io", true
	case "workload", "workloads":
		return "Workload", "kueue.x-k8s.io", true
	}
	return "", "", false
}

// gitopsDiagnoseTarget recognizes the GitOps reconciler kinds diagnose handles
// without a pod set, returning the canonical Kind, API group, resource plural,
// and tool label. The plural feeds the per-kind SAR gate before the cached read.
func gitopsDiagnoseTarget(kind string) (canonicalKind, group, resource, tool string, ok bool) {
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case "application", "applications", "app":
		return "Application", "argoproj.io", "applications", "argocd", true
	case "kustomization", "kustomizations":
		return "Kustomization", "kustomize.toolkit.fluxcd.io", "kustomizations", "flux", true
	case "helmrelease", "helmreleases", "hr":
		return "HelmRelease", "helm.toolkit.fluxcd.io", "helmreleases", "flux", true
	}
	return "", "", "", "", false
}

// fluxReadySummary renders a Flux object's Ready condition as "<status>: <reason>"
// (e.g. "False: ReconciliationFailed"), or just "<status>" when no reason is set.
// Empty when there's no Ready condition.
func fluxReadySummary(u *unstructured.Unstructured) string {
	conds, _, _ := unstructured.NestedSlice(u.Object, "status", "conditions")
	for _, c := range conds {
		cm, ok := c.(map[string]any)
		if !ok {
			continue
		}
		if t, _ := cm["type"].(string); t != "Ready" {
			continue
		}
		status, _ := cm["status"].(string)
		if reason, _ := cm["reason"].(string); reason != "" {
			return status + ": " + reason
		}
		return status
	}
	return ""
}

// handleGitOpsDiagnose is the no-pods diagnose path for GitOps reconcilers:
// reconciler status summary + the parsed failure issue (RelatedIssues). It does
// NOT reimplement the insights builder — the issues engine already classifies
// and parses the reconciler's failure (cause/action/remediation), so this stays
// a thin status read.
func handleGitOpsDiagnose(ctx context.Context, input diagnoseInput, canonicalKind, group, resource, tool string) (*mcp.CallToolResult, any, error) {
	// Two distinct gates, both required — same as the workload path above.
	// (1) Radar's namespace allow-list: the user only sees their scoped
	// namespaces, even when cluster RBAC would permit a read outside them.
	if !checkNamespaceAccess(ctx, input.Namespace) {
		return nil, nil, fmt.Errorf("forbidden: no access to namespace %q", input.Namespace)
	}
	// (2) Per-kind K8s RBAC: the object is read from the shared cache (connector
	// identity), so namespace access alone is not enough — a user who can read
	// ordinary resources in the namespace but not the GitOps CR must not receive
	// it. Gate on the exact (group, resource, get) the read performs.
	if !canReadInNamespace(ctx, group, resource, input.Namespace, "get") {
		return nil, nil, fmt.Errorf("forbidden: cannot get %s.%s in namespace %q", resource, group, input.Namespace)
	}
	conn := k8s.BoundOrCurrent(ctx)
	cache := conn.ResourceCache()
	if cache == nil {
		return nil, nil, errNotConnected()
	}
	u, err := fetchMCPDynamicResource(ctx, cache, canonicalKind, group, input.Namespace, input.Name)
	if err != nil {
		// Distinguish "the CRD isn't installed / not yet discovered" from a
		// genuinely absent object — telling an agent "resource not found" when
		// the GitOps controller isn't even installed sends it debugging the
		// wrong thing.
		if errors.Is(err, k8s.ErrUnknownDynamicKind) {
			return nil, nil, fmt.Errorf("%s (%s) is not installed or not yet discovered in this cluster — is %s running?", canonicalKind, group, tool)
		}
		return nil, nil, err
	}
	minified, err := aicontext.Minify(u, aicontext.LevelDetail)
	if err != nil {
		return nil, nil, fmt.Errorf("failed to minify: %w", err)
	}
	gd := &gitopsDiagnosis{Tool: tool}
	if tool == "flux" {
		gd.Suspended, _, _ = unstructured.NestedBool(u.Object, "spec", "suspend")
		gd.Revision, _, _ = unstructured.NestedString(u.Object, "status", "lastAppliedRevision")
		gd.Ready = fluxReadySummary(u)
	} else {
		gd.Sync, _, _ = unstructured.NestedString(u.Object, "status", "sync", "status")
		gd.Health, _, _ = unstructured.NestedString(u.Object, "status", "health", "status")
		gd.OperationPhase, _, _ = unstructured.NestedString(u.Object, "status", "operationState", "phase")
	}
	resp := diagnoseResponse{
		Resource:        minified,
		GitOpsDiagnosis: gd,
		RelatedIssues: issues.RelatedIssues(issues.NewCacheProviderFor(conn), issues.RelatedIssueOptions{
			Namespaces:           issueNamespacesForResource(input.Namespace),
			CanReadClusterScoped: issueClusterScopedAccess(ctx),
			CanReadRelated:       issueRelatedResourceAccess(ctx),
			CanReadSubject:       issueSubjectAccess(ctx),
			CanReadEvidence:      issueEvidenceAccess(ctx),
		}, group, canonicalKind, input.Namespace, input.Name),
		Warnings: k8score.EnrichRuntimeObjectWarnings(u),
	}
	return toJSONResult(resp)
}

// Only enrich the caller's diagnosis. The shared missing-Service issue must
// never carry another namespace's inventory.
func suggestServiceNamespace(ctx context.Context, refs []resourcecontext.ServiceEnvReference) {
	cache := k8s.BoundOrCurrent(ctx).ResourceCache()
	if len(refs) == 0 || k8s.ForceNamespaceScope || cache == nil || !cache.AssessKindRead(k8score.Services, nil).Complete {
		return
	}
	var targets []*resourcecontext.ServiceEnvReference
	byName := make(map[string][]*corev1.Service)
	for i := range refs {
		ref := &refs[i]
		if ref.Status != "missing_service" || ref.ReferencedPort <= 0 || !strings.HasPrefix(ref.Value, ref.Service.Name+":") {
			continue
		}
		targets = append(targets, ref)
		byName[ref.Service.Name] = nil
	}
	if len(targets) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	if !canReadInNamespace(ctx, "", "services", "", "list") {
		return
	}
	services, err := cache.Services().List(labels.Everything())
	if err != nil {
		return
	}
	for _, svc := range services {
		if _, wanted := byName[svc.Name]; wanted && checkNamespaceAccess(ctx, svc.Namespace) {
			byName[svc.Name] = append(byName[svc.Name], svc)
		}
	}
	for _, target := range targets {
		var candidate string
		for _, svc := range byName[target.Service.Name] {
			if svc.Namespace == target.Service.Namespace {
				candidate = ""
				break
			}
			if svc.DeletionTimestamp != nil || svc.Spec.Type == corev1.ServiceTypeExternalName || !k8s.ServiceExposesNumericPort(svc, target.ReferencedPort) {
				continue
			}
			if candidate != "" {
				candidate = ""
				break
			}
			candidate = svc.Namespace
		}
		if candidate != "" && canSeeService(ctx, cache, candidate, target.Service.Name) {
			target.Message += fmt.Sprintf(" Check whether %s.%s (port %d) is the intended Service.", target.Service.Name, candidate, target.ReferencedPort)
			return
		}
	}
}

func dnsContextForDiagnose(ctx context.Context, cache *k8s.ResourceCache, obj any, pods []*corev1.Pod, current, previous []podLogEntry, events []aicontext.DeduplicatedEvent) *diagnoseDNSContext {
	signals := diagnoseDNSSignals(obj, pods, current, previous, events)
	if len(signals) == 0 {
		return nil
	}
	out := &diagnoseDNSContext{Signals: signals}
	// The rule text is raw kube-system config: the caller needs kube-system in
	// their allowed namespaces as well as the ConfigMap read itself.
	if checkNamespaceAccess(ctx, "kube-system") && canReadInNamespace(ctx, "", "configmaps", "kube-system", "list") {
		rules, omitted := k8s.CoreDNSRuleExcerpts(cache)
		out.OmittedCoreDNSRules = omitted
		for _, r := range rules {
			out.CoreDNSRules = append(out.CoreDNSRules, diagnoseDNSRule{
				Kind:      "ConfigMap",
				Namespace: r.Namespace,
				Name:      r.Name,
				Key:       r.Key,
				Line:      r.Line,
				Text:      r.Text,
				Truncated: r.Truncated,
			})
		}
	}
	return out
}

func chaosContextForDiagnose(ctx context.Context, conn *k8s.Connection, obj any, namespace string, pods []*corev1.Pod) *issuesapi.ClusterChaosContext {
	if conn == nil || !issues.HasChaosMeshCRDs(conn.Discovery()) {
		return nil
	}
	p := issues.NewCacheProviderFor(conn)
	if p == nil {
		return nil
	}
	tmplLabels, tmplAnnotations, hasTemplate := workloadTemplateMetaForChaos(obj)
	return p.ActiveChaosForWorkload(namespace, pods, tmplLabels, tmplAnnotations, hasTemplate, func(group, resource, ns string) bool {
		return checkNamespaceAccess(ctx, ns) && canReadInNamespace(ctx, group, resource, ns, "list")
	}, issueClusterScopedAccess(ctx))
}

func chaosContextForNetworkTrace(ctx context.Context, conn *k8s.Connection, tr *trace.Trace) *issuesapi.ClusterChaosContext {
	if conn == nil || tr == nil || !issues.HasChaosMeshCRDs(conn.Discovery()) {
		return nil
	}
	p := issues.NewCacheProviderFor(conn)
	if p == nil {
		return nil
	}
	baseRelated := issueRelatedResourceAccess(ctx)
	canReadRelated := func(ref issues.Ref) bool {
		if !baseRelated(ref) {
			return false
		}
		if ref.Group == "" && ref.Kind == "Service" && ref.Namespace != "" {
			return canReadInNamespace(ctx, "", "services", ref.Namespace, "get")
		}
		return true
	}
	canReadChaos := func(group, resource, ns string) bool {
		return checkNamespaceAccess(ctx, ns) && canReadInNamespace(ctx, group, resource, ns, "list")
	}
	canReadCluster := issueClusterScopedAccess(ctx)

	seenSvc := map[string]bool{}
	var targets []issues.Ref
	addService := func(ns, name string) {
		if ns == "" || name == "" {
			return
		}
		key := ns + "/" + name
		if seenSvc[key] || !checkNamespaceAccess(ctx, ns) {
			return
		}
		seenSvc[key] = true
		targets = append(targets, issues.Ref{Kind: "Service", Namespace: ns, Name: name})
	}

	if strings.EqualFold(tr.Subject.Kind, "Service") {
		addService(tr.Subject.Namespace, tr.Subject.Name)
	}
	for _, hop := range tr.Downstream {
		if trace.IsDrainedBackendHop(hop) {
			continue
		}
		if strings.EqualFold(hop.Resource.Kind, "Service") {
			addService(hop.Resource.Namespace, hop.Resource.Name)
		}
	}
	return p.ChaosContextForResources(
		targets,
		"Active Chaos Mesh experiments target backing pods behind this network path. Verify whether fault injection explains latency, drops, or HTTP errors before remediating the service or route.",
		canReadRelated,
		canReadChaos,
		canReadCluster,
	)
}

// chaosScopeLimitation reports a single non-identifying scope note when Chaos
// Mesh CRDs are installed and an authenticated caller cannot check chaos
// experiments across all namespaces (zero existence disclosure).
func chaosScopeLimitation(ctx context.Context, conn *k8s.Connection) string {
	if conn == nil || pkgauth.UserFromContext(ctx) == nil {
		return ""
	}
	installed := issues.InstalledChaosMeshResources(conn.Discovery())
	if len(installed) == 0 {
		return ""
	}
	if filterNamespacesForUser(ctx, nil) != nil {
		return "Chaos Mesh experiments outside your readable scope could not be checked without cluster-wide chaos-mesh.org read access"
	}
	for _, res := range installed {
		if !canReadInNamespace(ctx, "chaos-mesh.org", res, "", "list") {
			return "Chaos Mesh experiments outside your readable scope could not be checked without cluster-wide chaos-mesh.org read access"
		}
	}
	return ""
}

func workloadTemplateMetaForChaos(obj any) (map[string]string, map[string]string, bool) {
	switch o := obj.(type) {
	case *corev1.Pod:
		return o.Labels, o.Annotations, true
	case *appsv1.Deployment:
		return o.Spec.Template.Labels, o.Spec.Template.Annotations, true
	case *appsv1.StatefulSet:
		return o.Spec.Template.Labels, o.Spec.Template.Annotations, true
	case *appsv1.DaemonSet:
		return o.Spec.Template.Labels, o.Spec.Template.Annotations, true
	case *appsv1.ReplicaSet:
		return o.Spec.Template.Labels, o.Spec.Template.Annotations, true
	case *batchv1.Job:
		return o.Spec.Template.Labels, o.Spec.Template.Annotations, true
	case *batchv1.CronJob:
		return o.Spec.JobTemplate.Spec.Template.Labels, o.Spec.JobTemplate.Spec.Template.Annotations, true
	case *unstructured.Unstructured:
		if _, found, _ := unstructured.NestedMap(o.Object, "spec", "template"); !found {
			return nil, nil, false
		}
		lbls, _, _ := unstructured.NestedStringMap(o.Object, "spec", "template", "metadata", "labels")
		anns, _, _ := unstructured.NestedStringMap(o.Object, "spec", "template", "metadata", "annotations")
		return lbls, anns, true
	default:
		return nil, nil, false
	}
}

// The failure signals say "failures", the word Radar's UI reads as a failed
// lookup when it colours the DNS evidence.
func diagnoseDNSSignals(obj any, pods []*corev1.Pod, current, previous []podLogEntry, events []aicontext.DeduplicatedEvent) []string {
	seen := map[string]bool{}
	var signals []string
	add := func(s string) {
		if s == "" || seen[s] || len(signals) >= 8 {
			return
		}
		seen[s] = true
		signals = append(signals, s)
	}
	// Failures go first: the list is capped, and the DNS settings of a
	// workload and its pods can fill it on their own.
	if logEntriesContainDNSSymptoms(current) || logEntriesContainDNSSymptoms(previous) {
		add("pod logs contain DNS resolution failures")
	}
	for _, e := range events {
		if textContainsDNSSymptom(e.Reason + " " + e.Message) {
			add("warning events contain DNS resolution failures")
			break
		}
	}
	for _, s := range dnsConfigSignalsForObject(obj) {
		add(s)
	}
	for _, p := range pods {
		for _, s := range dnsConfigSignalsForPodSpec(p.Name, p.Spec) {
			add(s)
		}
	}
	return signals
}

func dnsConfigSignalsForObject(obj any) []string {
	switch o := obj.(type) {
	case *corev1.Pod:
		return dnsConfigSignalsForPodSpec(o.Name, o.Spec)
	case *appsv1.Deployment:
		return dnsConfigSignalsForPodSpec(o.Name, o.Spec.Template.Spec)
	case *appsv1.StatefulSet:
		return dnsConfigSignalsForPodSpec(o.Name, o.Spec.Template.Spec)
	case *appsv1.DaemonSet:
		return dnsConfigSignalsForPodSpec(o.Name, o.Spec.Template.Spec)
	default:
		return nil
	}
}

func dnsConfigSignalsForPodSpec(name string, spec corev1.PodSpec) []string {
	var out []string
	policy := spec.DNSPolicy
	if policy != "" && policy != corev1.DNSClusterFirst {
		if !(spec.HostNetwork && policy == corev1.DNSClusterFirstWithHostNet) {
			out = append(out, fmt.Sprintf("%s uses dnsPolicy=%s", name, policy))
		}
	}
	if spec.DNSConfig != nil {
		if len(spec.DNSConfig.Nameservers) > 0 {
			out = append(out, fmt.Sprintf("%s sets dnsConfig.nameservers", name))
		}
		if len(spec.DNSConfig.Searches) > 0 {
			out = append(out, fmt.Sprintf("%s sets dnsConfig.searches", name))
		}
		if len(spec.DNSConfig.Options) > 0 {
			out = append(out, fmt.Sprintf("%s sets dnsConfig.options", name))
		}
	}
	return out
}

func logEntriesContainDNSSymptoms(entries []podLogEntry) bool {
	for _, e := range entries {
		for _, line := range e.Logs.Lines {
			if textContainsDNSSymptom(line) {
				return true
			}
		}
		if textContainsDNSSymptom(e.Error) {
			return true
		}
	}
	return false
}

func textContainsDNSSymptom(text string) bool {
	low := strings.ToLower(text)
	return strings.Contains(low, "no such host") ||
		strings.Contains(low, "nxdomain") ||
		strings.Contains(low, "temporary failure in name resolution") ||
		strings.Contains(low, "name or service not known") ||
		strings.Contains(low, "server misbehaving") ||
		strings.Contains(low, "lookup ") && strings.Contains(low, ".svc")
}

// startupBlockersAndProvisioning runs the pre-Running detectors over the
// namespace and keeps the rows relevant to THIS workload: its own pods
// (bind-time / post-bind) and admission FailedCreate on the workload or its
// ReplicaSet. Any verified Karpenter provisioning matches are projected into a
// bounded capacityProvisioning payload using the exact same authorized pool
// summaries that informed the blockers.
func startupBlockersAndProvisioning(ctx context.Context, cache *k8s.ResourceCache, kind, group, namespace, name string, pods []*corev1.Pod) ([]startupBlocker, *diagnoseCapacityProvisioning) {
	all := k8s.DetectSchedulingProblemsForCaller(ctx, cache, namespace, karpenterTimelineEventFilter(ctx))
	all = append(all, k8s.DetectAdmissionProblems(cache, namespace)...)
	all = append(all, k8s.DetectPostBindProblems(cache, namespace)...)
	if len(all) == 0 {
		return nil, nil
	}

	podNames := make(map[string]bool, len(pods))
	for _, p := range pods {
		podNames[p.Name] = true
	}
	dispKind := normalizeDisplayKind(kind)
	canReadEvidence := issueEvidenceAccess(ctx)

	var out []startupBlocker
	var verifiedProvisionings []*k8s.KarpenterPoolProvisioning
	for _, p := range all {
		problemGroup := p.Group
		if problemGroup == "" {
			problemGroup = resourceid.GroupForBuiltinKind(p.Kind)
		}
		relevant := false
		switch {
		case p.Kind == "Pod" && problemGroup == "" && podNames[p.Name]:
			relevant = true
		case p.Kind == dispKind && strings.EqualFold(problemGroup, group) && p.Name == name:
			relevant = true // FailedCreate on the workload itself (StatefulSet/DaemonSet)
		case p.Kind == "ReplicaSet" && problemGroup == "apps" &&
			((dispKind == "Deployment" && group == "apps") ||
				(dispKind == "Rollout" && group == "argoproj.io")) &&
			isReplicaSetOf(p.Name, name):
			relevant = true // FailedCreate on the workload's ReplicaSet
		}
		if !relevant {
			continue
		}
		if len(p.RequiredReads) > 0 {
			switch issues.ViewEvidence(p.RequiredReads, p.Degraded, p.ExpectedWhenVerified, canReadEvidence, false) {
			case issues.EvidenceDegraded:
				degraded := issues.DegradedFor(p.Degraded, canReadEvidence)
				p.Message, p.Cause, p.Action = degraded.Message, degraded.Cause, degraded.Action
				p.KarpenterPoolProvisioning = nil
			case issues.EvidenceWithheld, issues.EvidenceExpected:
				continue
			}
		}
		if p.KarpenterPoolProvisioning != nil && len(p.KarpenterPoolProvisioning.Pools) > 0 {
			verifiedProvisionings = append(verifiedProvisionings, p.KarpenterPoolProvisioning)
		}
		out = append(out, startupBlocker{
			Kind:     p.Kind,
			Name:     p.Name,
			Reason:   p.Reason,
			Severity: p.Severity,
			Message:  p.Message,
			Cause:    p.Cause,
			Action:   p.Action,
		})
	}
	if len(verifiedProvisionings) == 0 {
		return out, nil
	}
	return out, projectCapacityProvisioningForDiagnose(verifiedProvisionings)
}

func karpenterTimelineEventFilter(ctx context.Context) func(timeline.TimelineEvent) bool {
	if !canReadInNamespace(ctx, karpenter.Group, "nodepools", "", "list") {
		return func(timeline.TimelineEvent) bool { return false }
	}
	claimAllowed := canReadInNamespace(ctx, karpenter.Group, "nodeclaims", "", "list")
	clusterEventsAllowed := canReadInNamespace(ctx, "", "events", "", "list")
	return func(ev timeline.TimelineEvent) bool {
		group := schema.FromAPIVersionAndKind(ev.APIVersion, ev.Kind).Group
		switch {
		case ev.Kind == karpenter.NodePoolKind && group == karpenter.Group:
		case ev.Kind == karpenter.NodeClaimKind && group == karpenter.Group:
			if !claimAllowed {
				return false
			}
		default:
			return false
		}
		if ev.Source == timeline.SourceK8sEvent && !clusterEventsAllowed && !canReadInNamespace(ctx, "", "events", ev.Namespace, "list") {
			return false
		}
		return true
	}
}

func projectCapacityProvisioningForDiagnose(provisionings []*k8s.KarpenterPoolProvisioning) *diagnoseCapacityProvisioning {
	targetPoolSet := map[string]bool{}
	failuresByPool := map[string]capacitymodel.PoolLaunchFailureSummary{}
	var cov k8s.KarpenterLaunchFailureCoverage
	for _, prov := range provisionings {
		for _, poolName := range prov.Pools {
			if poolName != "" {
				targetPoolSet[poolName] = true
			}
		}
		for _, summary := range prov.LaunchFailures {
			if summary.PoolName != "" && summary.TotalFailures > 0 {
				if _, exists := failuresByPool[summary.PoolName]; !exists {
					failuresByPool[summary.PoolName] = summary
				}
			}
		}
		if prov.HistoryCoverage.Unavailable {
			cov.Unavailable = true
			if cov.Err == nil && prov.HistoryCoverage.Err != nil {
				cov.Err = prov.HistoryCoverage.Err
			}
		}
		if prov.HistoryCoverage.Truncated {
			cov.Truncated = true
		}
	}
	if len(targetPoolSet) == 0 {
		return nil
	}
	targetPools := make([]string, 0, len(targetPoolSet))
	for poolName := range targetPoolSet {
		targetPools = append(targetPools, poolName)
	}
	sort.Strings(targetPools)

	out := &diagnoseCapacityProvisioning{
		TargetPools:      targetPools,
		HistoryTruncated: cov.Truncated,
	}
	if cov.Unavailable {
		if cov.Err != nil {
			log.Printf("[mcp] karpenter launch failure history query failed: %v", cov.Err)
			out.HistoryUnavailable = "timeline_query_failed"
		} else {
			out.HistoryUnavailable = "timeline_unavailable"
		}
	}
	var allEvents []diagnoseCapacityFailureEvent
	for _, poolName := range targetPools {
		summary, ok := failuresByPool[poolName]
		if !ok || summary.TotalFailures == 0 {
			continue
		}
		out.Pools = append(out.Pools, diagnosePoolLaunchFailure{
			Pool:              summary.PoolName,
			TotalFailures:     summary.TotalFailures,
			LaunchFailures:    summary.LaunchFailures,
			BlockedProvisions: summary.BlockedProvisions,
			Reasons:           summary.Reasons,
			LatestAt:          summary.LatestAt,
			LatestReason:      summary.LatestReason,
			LatestMessage:     summary.LatestMessage,
		})
		for _, ev := range summary.RecentEvents {
			allEvents = append(allEvents, diagnoseCapacityFailureEvent{
				At:      ev.At,
				Kind:    ev.Kind,
				Name:    ev.Name,
				Pool:    ev.Pool,
				Reason:  ev.Reason,
				Message: ev.Message,
				Source:  ev.Source,
			})
		}
	}
	sort.SliceStable(allEvents, func(i, j int) bool {
		if !allEvents[i].At.Equal(allEvents[j].At) {
			return allEvents[i].At.After(allEvents[j].At)
		}
		return allEvents[i].Name < allEvents[j].Name
	})
	if len(allEvents) > maxDiagnoseCapacityFailureEvents {
		allEvents = allEvents[:maxDiagnoseCapacityFailureEvents]
		out.RecentEventsTruncated = true
	}
	out.RecentEvents = allEvents
	return out
}

// isReplicaSetOf reports whether rsName belongs to the given Deployment or
// Argo Rollout. Their ReplicaSets are named "<workload>-<podTemplateHash>" with a
// single hyphen-free hash segment, so we require exactly one trailing segment
// after "<workload>-". This avoids a prefix false-match against a sibling
// workload that merely shares the prefix (diagnosing "api" must not claim
// "api-gateway-<hash>", which belongs to workload "api-gateway").
func isReplicaSetOf(rsName, workloadName string) bool {
	suffix, ok := strings.CutPrefix(rsName, workloadName+"-")
	return ok && suffix != "" && !strings.Contains(suffix, "-")
}

// normalizeDiagnoseKind accepts pod and supported workload kinds in any
// singular/plural form and returns the plural cache form. Empty return means
// unsupported. Delegates to normalizeWorkloadKind for the workload kinds so
// the canonical mapping lives in one place.
func normalizeDiagnoseKind(kind string) string {
	if s := strings.ToLower(strings.TrimSpace(kind)); s == "pod" || s == "pods" {
		return "pods"
	}
	return normalizeWorkloadKind(kind)
}

func workloadDiagnoseGroup(kind string) string {
	switch kind {
	case "pods":
		return ""
	case "rollouts":
		return "argoproj.io"
	default:
		return "apps"
	}
}

// resolveDiagnosePods returns the set of pods to fetch logs from. For
// kind=pods that's just the requested pod; for workload kinds it resolves
// via the current root UID and the cached controller ownership chain.
func resolveDiagnosePods(cache *k8s.ResourceCache, kindNorm, namespace, name string, obj runtime.Object) ([]*corev1.Pod, error) {
	if kindNorm == "pods" {
		pod, ok := obj.(*corev1.Pod)
		if !ok || pod == nil {
			return nil, fmt.Errorf("resolved object is not a Pod")
		}
		return []*corev1.Pod{pod}, nil
	}
	// Qualify the full controller chain by the root already read for this
	// diagnosis. Same-name previous roots and replaced intermediate owners
	// must not enter the resolved Pod set.
	objectMeta, err := meta.Accessor(obj)
	if err != nil {
		return nil, fmt.Errorf("failed to read workload metadata: %w", err)
	}
	pods, err := k8s.WorkloadPodsForUID(cache, kindNorm, namespace, name, obj.GetObjectKind().GroupVersionKind().Group, objectMeta.GetUID())
	if errors.Is(err, k8s.ErrWorkloadCacheWarming) {
		return nil, fmt.Errorf("%w: %v", errPodsCacheWarming, err)
	}
	if errors.Is(err, k8s.ErrWorkloadAccessDenied) {
		// The rest of the bundle — resource context, issues, events, changes —
		// does not depend on listing pods, so an install that cannot list them
		// still gets a useful diagnose. The caller records the denial.
		return nil, fmt.Errorf("%w: %v", errPodsNotListable, err)
	}
	return pods, err
}

// errPodsNotListable marks the one pod-resolution failure the bundle can
// carry rather than fail on.
var errPodsNotListable = errors.New("pods are not listable with the current permissions")

// errPodsCacheWarming is the same degradation for a cache that has not
// finished loading. It is kept apart from errPodsNotListable so the bundle
// never blames permissions for a wait.
var errPodsCacheWarming = errors.New("the pod cache is still loading")

// fetchEventsForResource returns up to `limit` recent dedup'd events
// involving this resource. When pods is non-empty, also matches pod-level
// events on any of those pods — the operator-relevant events
// (CrashLoopBackOff, ImagePullBackOff, FailedScheduling) fire on the Pods,
// not the controller, so a workload-rooted diagnose without pod-level
// events would miss its headline cases. The error return distinguishes
// "no warnings exist" from "apiserver list failed and we couldn't tell"
// — diagnose surfaces it as EventsError so the agent doesn't read empty
// events as ground truth.
func fetchEventsForResource(cache *k8s.ResourceCache, kind, group, namespace, name string, uid, mirrorUID types.UID, pods []*corev1.Pod, limit int) ([]aicontext.DeduplicatedEvent, int, int, error) {
	if cache.Events() == nil {
		// Mirror attachResourceExtras / get_resource(include=events): surface
		// "couldn't load" rather than returning empty, so handleDiagnose sets
		// EventsError and agents don't read silence as "no warnings."
		return nil, 0, 0, fmt.Errorf("events lister unavailable (insufficient permissions or cache cold)")
	}
	podUIDs := make(map[string]types.UID, len(pods))
	for _, p := range pods {
		if p != nil {
			podUIDs[p.Name] = p.UID
		}
	}
	events, err := cache.FilterEvents(namespace, func(ev k8score.EventView) bool {
		if ev.Type() != corev1.EventTypeWarning {
			return false
		}
		if ev.InvolvedName() == name {
			return true
		}
		if len(podUIDs) > 0 && strings.EqualFold(ev.InvolvedKind(), "Pod") {
			_, ok := podUIDs[ev.InvolvedName()]
			return ok
		}
		return false
	})
	if err != nil {
		log.Printf("[mcp] diagnose: failed to list events for %s/%s/%s: %v", kind, namespace, name, err)
		return nil, 0, 0, err
	}
	matched, excluded := filterEventsByInvolvedObject(events, normalizeDisplayKind(kind), group, name, uid, mirrorUID, podUIDs)
	if len(matched) == 0 {
		return nil, 0, excluded, nil
	}
	// This remains a fixed-size evidence sample, but return the pre-cap group
	// count so the composite response can report when groups were omitted.
	dedup, totalGroups := aicontext.DeduplicateEventsN(matched, limit)
	return dedup, totalGroups, excluded, nil
}

// earlierIncarnationEventsNote tells an agent that history was withheld from
// current evidence, so an empty or short event list is not read as "nothing
// ever failed", and that the withheld events may still explain what came
// before. It counts cached Event objects, not occurrences, and covers only
// the resource and, when withPods, Pods sharing a current Pod's name.
func earlierIncarnationEventsNote(excluded int, withPods bool) string {
	if excluded == 1 {
		subject := "an earlier incarnation of this resource"
		if withPods {
			subject += " or of a current Pod's name"
		}
		return fmt.Sprintf("Left out 1 Warning event about %s: it does not describe the current object. It may still explain what happened before, such as why a Pod was replaced; use get_events to read it.", subject)
	}
	subject := "earlier incarnations of this resource"
	if withPods {
		subject += " or of current Pod names"
	}
	return fmt.Sprintf("Left out %d Warning events about %s: they do not describe the current objects. They may still explain what happened before, such as why a Pod was replaced; use get_events to read them.", excluded, subject)
}

// networkTraceKind returns the canonical entry-kind name for trace
// diagnostics, accepting plural and lowercase forms the way agents tend to
// write them. Empty string + false means "not a network entry kind" - the
// caller falls through to the workload/pod branch.
func networkTraceKind(kind string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case "service", "services":
		return "Service", true
	case "ingress", "ingresses":
		return "Ingress", true
	case "httproute", "httproutes":
		return "HTTPRoute", true
	case "grpcroute", "grpcroutes":
		return "GRPCRoute", true
	case "gateway", "gateways":
		return "Gateway", true
	}
	return "", false
}

func networkDiagnoseGroup(kind string) string {
	switch kind {
	case "Service":
		return ""
	case "Ingress":
		return "networking.k8s.io"
	default:
		return "gateway.networking.k8s.io"
	}
}

// networkDiagnoseResponse is the coverage-honest, agent-shaped output for a
// network entry kind. The summary headline + counts are the primary read;
// routes/notTested carry the per-intended-route truth; brokenRoute NAMES the
// culprit (no raw array index). path keeps each hop's static findings (so the
// targetPort/missing-ref/scale-0 diagnosis isn't lost) without the verbose
// per-probe dump - that story is already projected into routes + localization.
// No flat RelatedIssues: the per-hop Findings are the non-duplicated home for it.
type networkDiagnoseResponse struct {
	ApplicationEvidenceActions []applicationEvidenceAction `json:"applicationEvidenceActions,omitempty"`
	Subject                    trace.ResourceRef           `json:"subject"`
	// Verdict is a coarse rollup enum (healthy | degraded | broken | unknown) that
	// agents may key follow-up actions on. It is intentionally lossy: `healthy`
	// means "no failing route was found" - it can include routes that were only
	// REACHED (a 3xx/4xx response, or a transport-only TCP/TLS connection) rather
	// than verified with a real 2xx, and can reflect a static-config-only
	// assessment (probe=false) or partial coverage. Consumers that need certainty
	// must read Routes[].Outcome (verified vs reached vs not-tested), each route's
	// Confidence (real vs indirect), and the Summary.Headline / Diagnosis text
	// rather than keying solely on Verdict. (Wire vocabulary reshape is deferred to
	// a later wave; this field's meaning is unchanged here.)
	Verdict string `json:"verdict"`
	Reason  string `json:"reason,omitempty"`
	// Diagnosis is the lead: the one finding that matters - cause, the named
	// culprit, the next action - hoisted from path[] so the agent reads the
	// "why + what next" without walking the hop chain. nil when there is
	// nothing to diagnose (every route verified over real traffic).
	Diagnosis   *trace.Diagnosis    `json:"diagnosis,omitempty"`
	Summary     coverageSummary     `json:"summary"`
	Routes      []trace.RouteResult `json:"routes,omitempty"`
	NotTested   []trace.RouteSkip   `json:"notTested,omitempty"`
	BrokenRoute *trace.ResourceRef  `json:"brokenRoute,omitempty"`
	Path        []networkHop        `json:"path,omitempty"`
	Upstreams   []networkHop        `json:"upstreams,omitempty"`
	// InClusterTests is present only when in_cluster=true: the raw result of each
	// route's live in-cluster probe (vantage in-cluster). On success the matching
	// routes[] entry is already upgraded to confidence:real; this section carries
	// the per-probe detail and, when the probe couldn't run, the honest status +
	// a copyable kubectl command to run by hand.
	InClusterTests []reachability.InClusterTestResult `json:"inClusterTests,omitempty"`
	ActiveChaos    *issuesapi.ClusterChaosContext     `json:"activeChaos,omitempty"`
	Limitations    []string                           `json:"limitations,omitempty"`
}

type coverageSummary struct {
	Tested int `json:"tested"`
	Passed int `json:"passed"`
	Failed int `json:"failed"`
	// Derived counts routes known broken WITHOUT being dialled - a backendRef
	// naming nothing, or a backend with no ready endpoints. They are real breaks
	// but not test results, so they are reported apart from passed/failed. An
	// agent that reads only passed/failed would otherwise see a trace with a
	// missing backend as entirely clean.
	Derived  int    `json:"derived,omitempty"`
	Skipped  int    `json:"skipped"`
	Headline string `json:"headline"`
}

// networkHop is a slimmed hop for the agent: identity, edge, static findings,
// and meta - no probes/config dump (the probe story lives in routes).
type networkHop struct {
	Resource trace.ResourceRef `json:"resource"`
	Edge     string            `json:"edge,omitempty"`
	Findings []trace.Finding   `json:"findings,omitempty"`
	Meta     map[string]any    `json:"meta,omitempty"`
}

// buildNetworkDiagnoseResponse projects a finalized Trace into the coverage-
// honest agent shape. Pure (no cluster I/O) so it is unit-testable.
func buildNetworkDiagnoseResponse(tr *trace.Trace) networkDiagnoseResponse {
	resp := networkDiagnoseResponse{
		Subject:     tr.Subject,
		Verdict:     trace.CoverageVerdict(tr),
		Diagnosis:   tr.Diagnosis,
		Routes:      tr.Routes,
		NotTested:   tr.NotTested,
		BrokenRoute: tr.BrokenRoute,
		Summary:     coverageSummary{Headline: tr.Headline},
		Path:        slimNetworkHops(tr.Downstream, false, tr.Subject),
		// Upstreams are OTHER entries that share this subject as a backend; their
		// missing-ref findings are usually about THEIR sibling routes, not the
		// subject's path - scope those out so they don't leak into this diagnosis
		// (B1). But a missing-ref that NAMES the subject (e.g. an upstream Ingress
		// referencing the subject Service on a port it doesn't expose) is a real
		// subject break represented only on the upstream hop - keep it.
		Upstreams: slimNetworkHops(tr.Upstreams, true, tr.Subject),
	}
	// Keep the legacy reason only for a special-shape unknown (selectorless, RBAC
	// denied, lookup failure, timed out), where it carries the honest reason the
	// coverage counts cannot. Those set UnknownClass (classifyUnknown always assigns
	// one). A verdict collapsed to unknown from a healthy static path, reached only
	// via the apiserver proxy or nothing tested from here, leaves UnknownClass empty;
	// its headline and routes already explain, and surfacing tr.Reason there would
	// risk the B3 contradiction (a stale "verified via API server" beside a "couldn't
	// test any route" headline).
	if tr.Verdict == trace.VerdictUnknown && tr.UnknownClass != "" {
		resp.Reason = tr.Reason
	} else if (tr.Verdict == trace.VerdictBroken || tr.Verdict == trace.VerdictDegraded) && tr.Reason != "" {
		// A broken/degraded verdict can come from probe evidence with no static
		// finding - e.g. all entry paths unreachable while the subject itself is
		// healthy. Without the reason an agent sees verdict=broken beside a
		// "Reachable" headline with no cause; surface it.
		resp.Reason = tr.Reason
	}
	if tr.Coverage != nil {
		resp.Summary.Tested = tr.Coverage.Tested
		resp.Summary.Passed = tr.Coverage.Passed
		resp.Summary.Failed = tr.Coverage.Failed
		resp.Summary.Derived = tr.Coverage.Derived
		resp.Summary.Skipped = tr.Coverage.Skipped
	}
	return resp
}

func slimNetworkHops(hops []trace.Hop, scopeUpstream bool, subject trace.ResourceRef) []networkHop {
	if len(hops) == 0 {
		return nil
	}
	out := make([]networkHop, 0, len(hops))
	for _, h := range hops {
		findings := h.Findings
		if scopeUpstream {
			findings = withoutMissingRef(findings, subject)
		}
		out = append(out, networkHop{Resource: h.Resource, Edge: h.Edge, Findings: findings, Meta: h.Meta})
	}
	return out
}

// withoutMissingRef drops missing-backend-ref findings that belong to an
// upstream's OWN sibling routes (not about the subject this response is about).
// A missing-ref that NAMES the subject is a genuine subject break represented
// only on the upstream hop (e.g. an Ingress pointing at the subject Service on a
// port it doesn't expose), so it is kept. Reuses the trace predicates so the rule
// has one definition.
func withoutMissingRef(fs []trace.Finding, subject trace.ResourceRef) []trace.Finding {
	var out []trace.Finding
	for _, f := range fs {
		if trace.IsMissingRefCode(f.Code) && !trace.MissingRefNamesSubject(f.Message, subject.Name, subject.Namespace) {
			continue
		}
		out = append(out, f)
	}
	return out
}

// handleNetworkTraceDiagnose is the diagnose tool's response for a network
// entry kind. It deliberately skips the pod-log fan-out path - the trace IS
// the diagnosis, projected into a coverage-honest shape (see networkDiagnoseResponse).
func handleNetworkTraceDiagnose(ctx context.Context, input diagnoseInput, kind string) (*mcp.CallToolResult, any, error) {
	if !checkNamespaceAccess(ctx, input.Namespace) {
		return nil, nil, fmt.Errorf("forbidden: no access to namespace %q", input.Namespace)
	}
	conn := k8s.BoundOrCurrent(ctx)
	cache := conn.ResourceCache()
	if cache == nil {
		return nil, nil, fmt.Errorf("not connected to cluster")
	}
	deps := trace.Deps{
		Cache:     cache,
		Dynamic:   conn.DynamicResourceCache(),
		Discovery: conn.Discovery(),
		Issues:    issues.NewCacheProviderFor(conn),
		IssueAccess: trace.IssueAccess{
			CanReadClusterScoped: issueClusterScopedAccess(ctx),
			CanReadRelated:       issueRelatedResourceAccess(ctx),
			CanReadSubject:       issueSubjectAccess(ctx),
			CanReadEvidence:      issueEvidenceAccess(ctx),
		},
		// Probes call services/proxy + pods/proxy on this client. Use the
		// per-request impersonated identity (or the SA when auth is disabled)
		// so the apiserver enforces the caller's RBAC on the proxy verbs.
		// ClientFromContext returns nil on impersonation failure; the probe
		// layer treats nil as "skip the apiserver path."
		Client: k8s.ClientFromContext(ctx),
		// Carry the caller's namespace scope into the trace walk so
		// cross-namespace fan-out (Route backendRefs, parent Gateways,
		// upstream Routes) is redacted when the dependent is outside
		// scope. filterNamespacesForUser returns the caller's allowed
		// set; passing only the subject namespace would be too narrow
		// (every cross-namespace dependency would redact even ones the
		// caller can read), so pass the full allowed set.
		AllowedNamespaces: filterNamespacesForUser(ctx, nil),
		CanReadWorkload:   workloadReadAccess(ctx),
	}
	// in_cluster only has routes to test when probing ran (static known-break routes
	// carry no InClusterRequest). Force the probe path when the caller asked to
	// confirm the live path, so in_cluster:true without probe:true isn't a silent no-op.
	tr, err := trace.BuildTraceWithOptions(ctx, deps, kind, input.Namespace, input.Name, trace.Options{Probe: input.Probe || input.InCluster})
	if err != nil {
		return nil, nil, fmt.Errorf("trace failed: %w", err)
	}
	var inClusterTests []reachability.InClusterTestResult
	if input.InCluster {
		var byTarget map[string][]probe.Result
		inClusterTests, byTarget = reachability.RunInClusterTests(ctx, tr, input.Namespace)
		// Fold the live results back in: an in-cluster pass upgrades the route to
		// confidence:real and re-derives counts/headline/diagnosis/verdict.
		trace.ApplyInClusterResults(tr, byTarget)
	}
	resp := buildNetworkDiagnoseResponse(tr)
	resp.InClusterTests = inClusterTests
	resp.ActiveChaos = chaosContextForNetworkTrace(ctx, conn, tr)
	if lim := chaosScopeLimitation(ctx, conn); lim != "" {
		resp.Limitations = append(resp.Limitations, lim)
	}
	if applicationActionsAllowed(ctx) {
		resp.ApplicationEvidenceActions = applicationActions(ctx, deps, collector.CandidatesFromTrace(deps, tr))
	}
	return toJSONResult(resp)
}

// filterEventsByInvolvedObject keeps Warning events for the current resource
// or its resolved Pods. A known UID mismatch rejects a previous incarnation;
// UID-less events remain identity-matched evidence without proof of incarnation.
// Namespace is scoped by the event lister. get_resource passes no Pods; diagnose
// supplies its authorized current Pod set. Normal lifecycle events stay out.
// It also returns how many Warning records were rejected for a known UID
// mismatch.
func filterEventsByInvolvedObject(events []*corev1.Event, displayKind, group, name string, uid, mirrorUID types.UID, podUIDs map[string]types.UID) ([]corev1.Event, int) {
	var matched []corev1.Event
	excluded := 0
	for _, e := range events {
		if e.Type != corev1.EventTypeWarning {
			continue
		}
		subject := resourceid.EventSubject(e.InvolvedObject.APIVersion, e.InvolvedObject.Kind, e.InvolvedObject.Namespace, e.InvolvedObject.Name, string(e.InvolvedObject.UID), e.Namespace)
		involvedGroup := subject.Group
		if !subject.HasGroup() {
			involvedGroup = resourceid.GroupForBuiltinKind(subject.Kind)
		}
		staticUID := types.UID("")
		if displayKind == "Pod" && group == "" {
			staticUID = mirrorUID
		}
		matchesUID := k8s.EventDescribesIncarnation(types.UID(subject.UID), uid, staticUID)
		if strings.EqualFold(e.InvolvedObject.Kind, displayKind) && strings.EqualFold(involvedGroup, group) && e.InvolvedObject.Name == name {
			if matchesUID {
				matched = append(matched, *e)
			} else {
				excluded++
			}
			continue
		}
		if displayKind != "Pod" && involvedGroup == "" && strings.EqualFold(e.InvolvedObject.Kind, "Pod") {
			podUID, ok := podUIDs[e.InvolvedObject.Name]
			if !ok {
				continue
			}
			if k8s.EventDescribesIncarnation(types.UID(subject.UID), podUID, "") {
				matched = append(matched, *e)
			} else {
				excluded++
			}
		}
	}
	return matched, excluded
}

// diagnosePodNames is the bundle's pod list: sorted names, capped like the
// vitals so a large fleet does not swell every diagnose result.
func diagnosePodNames(pods []*corev1.Pod) ([]string, bool) {
	names := make([]string, 0, len(pods))
	for _, p := range pods {
		if p != nil && p.Name != "" {
			names = append(names, p.Name)
		}
	}
	sort.Strings(names)
	if len(names) > diagnoseMetricsMaxPods {
		return names[:diagnoseMetricsMaxPods], true
	}
	return names, false
}

type runningCodeWorkload struct {
	ref   resourceid.Ref
	uid   types.UID
	owner bool
}

// runningCodeTarget is the workload whose running code diagnose reports: the
// diagnosed workload itself, or for a Pod the workload at the top of its
// controller chain (a Deployment or Rollout above its ReplicaSet). The chain
// is read from the cache, and only through a ReplicaSet the caller may get:
// its controller reference is otherwise not theirs to learn. readRunningCode
// applies the caller's gates to whatever workload it names.
func runningCodeTarget(ctx context.Context, cache *k8s.ResourceCache, obj runtime.Object, group, kind, namespace, name string) (runningCodeWorkload, bool) {
	m, err := meta.Accessor(obj)
	if err != nil {
		return runningCodeWorkload{}, false
	}
	if kind != "Pod" {
		return runningCodeWorkload{ref: resourceid.NewRef(group, kind, namespace, name), uid: m.GetUID()}, true
	}
	ctrl := metav1.GetControllerOfNoCopy(m)
	if ctrl == nil {
		return runningCodeWorkload{}, false
	}
	ownerGroup := resourceid.GroupFromAPIVersion(ctrl.APIVersion)
	target := runningCodeWorkload{ref: resourceid.NewRef(ownerGroup, ctrl.Kind, namespace, ctrl.Name), uid: ctrl.UID, owner: true}
	if ctrl.Kind == "ReplicaSet" && ownerGroup == "apps" {
		if !canReadInNamespace(ctx, "apps", "replicasets", namespace, "get") {
			return runningCodeWorkload{}, false
		}
	}
	if ctrl.Kind == "ReplicaSet" && ownerGroup == "apps" && cache != nil && cache.ReplicaSets() != nil {
		if rs, err := cache.ReplicaSets().ReplicaSets(namespace).Get(ctrl.Name); err == nil && rs.UID == ctrl.UID {
			if top := metav1.GetControllerOfNoCopy(rs); top != nil {
				topGroup := resourceid.GroupFromAPIVersion(top.APIVersion)
				if _, _, ok := server.WorkloadSourceTarget(top.Kind, topGroup); ok {
					target.ref, target.uid = resourceid.NewRef(topGroup, top.Kind, namespace, top.Name), top.UID
				}
			}
		}
	}
	if _, _, ok := server.WorkloadSourceTarget(target.ref.Kind, target.ref.Group); !ok {
		return runningCodeWorkload{}, false
	}
	return target, true
}
