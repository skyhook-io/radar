package k8s

import (
	"context"
	"fmt"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	capacitymodel "github.com/skyhook-io/radar/internal/capacity"
	internaltimeline "github.com/skyhook-io/radar/internal/timeline"
	"github.com/skyhook-io/radar/pkg/capacityapi"
	"github.com/skyhook-io/radar/pkg/issuesapi"
	"github.com/skyhook-io/radar/pkg/karpenter"
	"github.com/skyhook-io/radar/pkg/timeline"
)

const (
	karpenterLaunchFailureQueryLimit = 10000
	karpenterLaunchFailureMaxPages   = 3
)

// KarpenterLaunchFailureCoverage reports whether the timeline history query
// backing launch-failure correlation failed or hit its row cap.
type KarpenterLaunchFailureCoverage struct {
	Unavailable bool
	Truncated   bool
	Err         error
}

// KarpenterPoolProvisioning captures that an unschedulable Pod matches one or
// more Ready Karpenter NodePools, along with any recent launch failures
// observed for those pools in Capacity Activity.
type KarpenterPoolProvisioning struct {
	Pools           []string
	LaunchFailures  []capacitymodel.PoolLaunchFailureSummary
	HasClaimFailure bool
	HasEventFailure bool
	HistoryCoverage KarpenterLaunchFailureCoverage
}

// KarpenterPinnedPoolDiagnosis aliases capacity's NodePool-only diagnosis for
// unschedulable pods whose explicitly pinned Karpenter NodePool(s) exist but
// cannot provision because they are NotReady or require permanent taint
// tolerations the pod lacks. Kept distinct from KarpenterPoolProvisioning so
// non-launching pools never query launch history or emit Capacity Activity
// links / MCP capacityProvisioning payloads.
type KarpenterPinnedPoolDiagnosis = capacitymodel.PinnedNodePoolDiagnosis

// KarpenterPoolLaunchFailuresWithContext reads recent NodePool and NodeClaim
// activity from the connection's timeline binding (or storeOverride when
// pinned by the caller), propagating ctx, scoping history to currentPools by
// pool UID / creation timestamp, and returning explicit unavailable/truncated
// coverage. When allows is non-nil it filters events for per-user RBAC and
// continues paging across dropped rows up to the bounded page cap so
// unauthorized rows do not prematurely displace visible ones.
func KarpenterPoolLaunchFailuresWithContext(
	ctx context.Context,
	cache *ResourceCache,
	storeOverride internaltimeline.EventStore,
	now time.Time,
	window time.Duration,
	currentPools map[string]capacitymodel.PoolIdentity,
	allows func(timeline.TimelineEvent) bool,
) (map[string]capacitymodel.PoolLaunchFailureSummary, KarpenterLaunchFailureCoverage) {
	if cache == nil {
		return nil, KarpenterLaunchFailureCoverage{}
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	if window <= 0 {
		window = capacitymodel.DefaultLaunchFailureWindow
	}
	conn := cache.connection()
	clusterContext := TimelineClusterContext(conn.ContextName())
	cutoff := now.Add(-window)

	if currentPools == nil {
		currentPools = liveNodePoolIdentities(conn)
	}

	store := storeOverride
	if store == nil {
		store = conn.TimelineStore()
	}
	if store == nil || internaltimeline.ObservationStart().IsZero() {
		return nil, KarpenterLaunchFailureCoverage{Unavailable: true}
	}

	queryCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()

	var events []timeline.TimelineEvent
	var cov KarpenterLaunchFailureCoverage
	var untilSeq int64
	for page := 0; page < karpenterLaunchFailureMaxPages; page++ {
		opts := timeline.QueryOptions{
			Kinds:            []string{karpenter.NodePoolKind, karpenter.NodeClaimKind},
			IncludeManaged:   true,
			IncludeK8sEvents: true,
			ClusterContext:   clusterContext,
			Since:            cutoff,
			UntilSeq:         untilSeq,
			Limit:            karpenterLaunchFailureQueryLimit + 1,
			SequenceOrder:    timeline.SequenceOrderDescending,
		}
		rows, err := store.Query(queryCtx, opts)
		if err != nil {
			return nil, KarpenterLaunchFailureCoverage{Unavailable: true, Err: err}
		}
		hasMore := len(rows) > karpenterLaunchFailureQueryLimit
		if hasMore {
			rows = rows[:karpenterLaunchFailureQueryLimit]
		}
		for i, ev := range rows {
			if allows != nil && !allows(ev) {
				continue
			}
			events = append(events, ev)
			if len(events) >= karpenterLaunchFailureQueryLimit {
				cov.Truncated = hasMore || i < len(rows)-1
				break
			}
		}
		if len(events) >= karpenterLaunchFailureQueryLimit || !hasMore || len(rows) == 0 {
			if hasMore && len(events) >= karpenterLaunchFailureQueryLimit {
				cov.Truncated = true
			}
			break
		}
		lastSeq := rows[len(rows)-1].Seq
		if lastSeq <= 0 || (untilSeq > 0 && lastSeq >= untilSeq) || page == karpenterLaunchFailureMaxPages-1 {
			cov.Truncated = true
			break
		}
		untilSeq = lastSeq
	}

	if len(events) == 0 {
		return nil, cov
	}
	records := capacitymodel.BuildActivityRecords(events)
	return capacitymodel.SummarizePoolLaunchFailuresForPools(records, now, window, currentPools), cov
}

func karpenterPoolIdentitiesFromInputs(inputs []capacitymodel.DemandPoolInput) map[string]capacitymodel.PoolIdentity {
	if len(inputs) == 0 {
		return nil
	}
	out := make(map[string]capacitymodel.PoolIdentity, len(inputs))
	for _, in := range inputs {
		if in.NodePool == nil || in.NodePool.GetName() == "" {
			continue
		}
		out[in.NodePool.GetName()] = capacitymodel.PoolIdentity{
			UID:       string(in.NodePool.GetUID()),
			CreatedAt: in.NodePool.GetCreationTimestamp().Time,
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func liveNodePoolIdentities(conn *Connection) map[string]capacitymodel.PoolIdentity {
	if conn == nil {
		return nil
	}
	disc := conn.Discovery()
	dyn := conn.DynamicResourceCache()
	if disc == nil || dyn == nil {
		return nil
	}
	poolGVR, ok := disc.GetGVRWithGroup(karpenter.NodePoolKind, karpenter.Group)
	if !ok || !dyn.IsSynced(poolGVR) {
		return nil
	}
	pools, err := dyn.List(poolGVR, "")
	if err != nil || len(pools) == 0 {
		return nil
	}
	out := make(map[string]capacitymodel.PoolIdentity, len(pools))
	for _, pool := range pools {
		if pool == nil || pool.GetName() == "" {
			continue
		}
		out[pool.GetName()] = capacitymodel.PoolIdentity{
			UID:       string(pool.GetUID()),
			CreatedAt: pool.GetCreationTimestamp().Time,
		}
	}
	return out
}

// matchKarpenterProvisioning checks whether an unschedulable pod is waiting on
// one or more existing Ready Karpenter NodePools:
//   - Selector/affinity mismatch on existing nodes where Ready pool(s)
//     affirmatively accept the pod's declared selectors, affinity, and taints.
//   - Insufficient resource on existing nodes where every matching Ready
//     NodePool has repeated launch failures (never blaming one degraded pool
//     when another eligible pool has no repeated failures).
//
// getFailures is invoked lazily only after a Ready pool matches the pod.
func matchKarpenterProvisioning(
	pod *corev1.Pod,
	reasons []SchedulingReason,
	pools []capacitymodel.DemandPoolInput,
	getFailures func() (map[string]capacitymodel.PoolLaunchFailureSummary, KarpenterLaunchFailureCoverage),
) *KarpenterPoolProvisioning {
	if pod == nil || len(pools) == 0 || len(reasons) == 0 {
		return nil
	}
	hasSelector := false
	hasInsufficient := false
	hasNonProvisionableBlocker := false
	for _, r := range reasons {
		switch r.Class {
		case SchedNodeAffinitySelector:
			if r.NodeCount > 0 {
				hasSelector = true
			}
		case SchedInsufficientResource:
			if r.NodeCount > 0 {
				hasInsufficient = true
			}
		case SchedVolumeBinding, SchedVolumeNodeAffinity, SchedVolumeCount,
			SchedNoPorts, SchedPodAffinity, SchedPodAntiAffinity, SchedTopologySpread, SchedOther:
			hasNonProvisionableBlocker = true
		}
	}
	if hasNonProvisionableBlocker {
		return nil
	}

	laterFilter := usesDefaultScheduler(pod) && hasLaterFilterReason(reasons)
	if hasSelector && !laterFilter {
		matched := capacitymodel.MatchingReadyNodePools(pod, pools)
		if len(matched) == 0 {
			return nil
		}
		var failures map[string]capacitymodel.PoolLaunchFailureSummary
		var cov KarpenterLaunchFailureCoverage
		if getFailures != nil {
			failures, cov = getFailures()
		}
		return buildKarpenterProvisioningMatch(matched, failures, cov)
	}

	if hasInsufficient && getFailures != nil {
		matched := capacitymodel.MatchingReadyNodePools(pod, pools)
		if len(matched) == 0 {
			return nil
		}
		failures, cov := getFailures()
		if len(failures) == 0 {
			return nil
		}
		failingCount := 0
		for _, poolName := range matched {
			if summary, ok := failures[poolName]; ok && summary.Repeated() {
				failingCount++
			}
		}
		// When the pod is not explicitly pinned to a NodePool and a matching
		// pool offers multiple capacity types (e.g. both spot and on-demand),
		// keep the scheduler diagnosis intact rather than overriding it with
		// pool failures that may belong to another capacity type.
		if !podRequiresKarpenterNodePool(pod) && anyPoolHasMultipleCapacityTypes(matched, pools) {
			return nil
		}
		// Only override resource-shortage advice when EVERY matching Ready pool
		// is repeatedly failing launches — never blame one degraded pool when
		// another eligible pool can serve the pod (including pods using
		// karpenter.sh/nodepool Exists or multi-pool In expressions).
		if failingCount == 0 || failingCount < len(matched) {
			return nil
		}
		return buildKarpenterProvisioningMatch(matched, failures, cov)
	}

	return nil
}

func anyPoolHasMultipleCapacityTypes(matched []string, pools []capacitymodel.DemandPoolInput) bool {
	byName := make(map[string]*unstructured.Unstructured, len(pools))
	for _, in := range pools {
		if in.NodePool != nil && in.NodePool.GetName() != "" {
			byName[in.NodePool.GetName()] = in.NodePool
		}
	}
	for _, name := range matched {
		if poolHasMultipleCapacityTypes(byName[name]) {
			return true
		}
	}
	return false
}

func poolHasMultipleCapacityTypes(pool *unstructured.Unstructured) bool {
	if pool == nil {
		return false
	}
	spec := karpenter.NormalizeNodePoolSpec(pool)
	for _, req := range spec.Requirements {
		if req.Key == karpenter.CapacityTypeLabelKey && req.Operator == corev1.NodeSelectorOpIn && len(req.Values) > 1 {
			return true
		}
	}
	return false
}

func buildKarpenterProvisioningMatch(
	pools []string,
	failures map[string]capacitymodel.PoolLaunchFailureSummary,
	cov KarpenterLaunchFailureCoverage,
) *KarpenterPoolProvisioning {
	prov := &KarpenterPoolProvisioning{
		Pools:           append([]string(nil), pools...),
		HistoryCoverage: cov,
	}
	for _, poolName := range pools {
		summary, ok := failures[poolName]
		if !ok || summary.TotalFailures == 0 {
			continue
		}
		prov.LaunchFailures = append(prov.LaunchFailures, summary)
		if summary.LaunchFailures > 0 {
			prov.HasClaimFailure = true
		}
		if summary.HasEventEvidence {
			prov.HasEventFailure = true
		}
		for _, ev := range summary.RecentEvents {
			if ev.Kind == karpenter.NodeClaimKind {
				prov.HasClaimFailure = true
			}
			if ev.Source == capacityapi.EvidenceKubernetesEvent {
				prov.HasEventFailure = true
			}
		}
	}
	return prov
}

// formatKarpenterProvisioningDiagnosis builds the operator-facing message,
// cause, and action for a pending pod waiting on Ready Karpenter NodePool(s).
// It always preserves the full eligible pool set so a historical failure on one
// pool never hides other healthy matching pools.
func formatKarpenterProvisioningDiagnosis(prov *KarpenterPoolProvisioning, total int) (message, cause, action string) {
	nodesSuffix := ""
	if total > 0 {
		nodesSuffix = fmt.Sprintf(" (0/%d nodes available)", total)
	}

	// Single eligible pool with observed failures/blocks.
	if len(prov.Pools) == 1 && len(prov.LaunchFailures) == 1 {
		f := prov.LaunchFailures[0]
		reasons := f.FormatReasons(2)
		if f.LaunchFailures == 0 && f.BlockedProvisions > 0 {
			message = fmt.Sprintf("Waiting for Karpenter NodePool %q to provision — provisioning blocked: %s%s", f.PoolName, reasons, nodesSuffix)
			cause = fmt.Sprintf("Pod is waiting for Karpenter NodePool %q to provision capacity; recent provisioning on this pool was blocked (%s).", f.PoolName, reasons)
			if f.LatestMessage != "" && !strings.EqualFold(strings.TrimSpace(f.LatestMessage), reasons) {
				cause += " Latest event: " + ensureSentencePeriod(f.LatestMessage)
			}
			action = fmt.Sprintf("Inspect NodePool %q in Capacity Activity — check whether recent cloud capacity/quota failures cached offerings as unavailable or whether the pod's constraints exclude every instance type in the pool.", f.PoolName)
			return message, cause, action
		}
		message = fmt.Sprintf("Waiting for Karpenter NodePool %q to provision — recent launches failed: %s%s", f.PoolName, reasons, nodesSuffix)
		cause = fmt.Sprintf("Pod is waiting for Karpenter NodePool %q to provision capacity; recent launches on this pool failed (%s).", f.PoolName, reasons)
		if f.LatestMessage != "" && !strings.EqualFold(strings.TrimSpace(f.LatestMessage), reasons) {
			cause += " Latest failure: " + ensureSentencePeriod(f.LatestMessage)
		}
		action = fmt.Sprintf("Inspect NodePool %q in Capacity Activity and resolve the cloud launch failure (quota, instance capacity, or NodeClass/pool constraints); keep the pod's placement unless you intend to move it to another pool.", f.PoolName)
		return message, cause, action
	}

	// Multiple eligible pools where at least one has failures/blocks.
	if len(prov.Pools) > 1 && len(prov.LaunchFailures) > 0 {
		allPoolsText := quotePoolNames(prov.Pools)
		anyLaunchFailure := false
		parts := make([]string, 0, min(len(prov.LaunchFailures), 2))
		failingSet := make(map[string]bool, len(prov.LaunchFailures))
		for _, f := range prov.LaunchFailures {
			failingSet[f.PoolName] = true
			if f.LaunchFailures > 0 {
				anyLaunchFailure = true
			}
			if len(parts) < 2 {
				parts = append(parts, fmt.Sprintf("%s: %s", f.PoolName, f.FormatReasons(1)))
			}
		}
		if len(prov.LaunchFailures) > 2 {
			parts = append(parts, fmt.Sprintf("+%d more", len(prov.LaunchFailures)-2))
		}
		summary := strings.Join(parts, " · ")

		var unaffected []string
		for _, p := range prov.Pools {
			if !failingSet[p] {
				unaffected = append(unaffected, p)
			}
		}
		if len(unaffected) > 0 {
			unaffectedText := quotePoolNames(unaffected)
			if !anyLaunchFailure {
				message = fmt.Sprintf("Waiting for Karpenter NodePools (%s) to provision — provisioning blocked on %s%s", allPoolsText, summary, nodesSuffix)
				cause = fmt.Sprintf("Pod can be served by Ready Karpenter NodePools (%s); provisioning was recently blocked on %s, while %s had no observed failures.", allPoolsText, summary, unaffectedText)
			} else {
				message = fmt.Sprintf("Waiting for Karpenter NodePools (%s) to provision — recent pool launch failures on %s%s", allPoolsText, summary, nodesSuffix)
				cause = fmt.Sprintf("Pod can be served by Ready Karpenter NodePools (%s); recent launches failed on %s, while %s had no observed failures.", allPoolsText, summary, unaffectedText)
			}
			action = "Check Capacity Activity for the matching NodePools to see whether provisioning is progressing on an unaffected pool or blocked across the candidate pools; keep the pod's placement unless you intend to move it."
			return message, cause, action
		}

		if !anyLaunchFailure {
			message = fmt.Sprintf("Waiting for Karpenter NodePools %s to provision — provisioning blocked: %s%s", allPoolsText, summary, nodesSuffix)
			cause = fmt.Sprintf("Pod is waiting for matching Karpenter NodePools (%s) to provision capacity; recent provisioning on these pools was blocked (%s).", allPoolsText, summary)
			action = "Inspect the matching NodePools in Capacity Activity — check whether recent cloud capacity/quota failures cached offerings as unavailable or whether the pod's constraints exclude every instance type in these pools."
			return message, cause, action
		}
		message = fmt.Sprintf("Waiting for Karpenter NodePools %s to provision — recent launches failed: %s%s", allPoolsText, summary, nodesSuffix)
		cause = fmt.Sprintf("Pod is waiting for matching Karpenter NodePools (%s) to provision capacity; recent launches on these pools failed (%s).", allPoolsText, summary)
		action = "Inspect the matching NodePools in Capacity Activity and resolve the cloud launch failures (quota, instance capacity, or NodeClass/pool constraints); keep the pod's placement unless you intend to move it to another pool."
		return message, cause, action
	}

	if len(prov.Pools) == 1 {
		pool := prov.Pools[0]
		message = fmt.Sprintf("Waiting for Karpenter NodePool %q to provision capacity%s", pool, nodesSuffix)
		cause = fmt.Sprintf("No current node matches the pod's selector, but Karpenter NodePool %q is Ready and accepts the pod's declared selector and taints.", pool)
		action = fmt.Sprintf("Wait for Karpenter NodePool %q to launch a node, or check Capacity Activity if provisioning stalls.", pool)
		return message, cause, action
	}

	poolsText := quotePoolNames(prov.Pools)
	message = fmt.Sprintf("Waiting for Karpenter NodePools (%s) to provision capacity%s", poolsText, nodesSuffix)
	cause = fmt.Sprintf("No current node matches the pod's selector, but Ready Karpenter NodePools (%s) accept the pod's declared selector and taints.", poolsText)
	action = "Wait for a matching Karpenter NodePool to launch a node, or check Capacity Activity if provisioning stalls."
	return message, cause, action
}

func quotePoolNames(pools []string) string {
	quoted := make([]string, 0, len(pools))
	for _, p := range pools {
		quoted = append(quoted, fmt.Sprintf("%q", p))
	}
	return strings.Join(quoted, ", ")
}

func karpenterProvisioningRequiredReads(prov *KarpenterPoolProvisioning) []issuesapi.EvidenceRead {
	reads := []issuesapi.EvidenceRead{
		{Group: karpenter.Group, Resource: "nodepools", Verb: "list"},
	}
	if prov.HasClaimFailure {
		reads = append(reads, issuesapi.EvidenceRead{Group: karpenter.Group, Resource: "nodeclaims", Verb: "list"})
	}
	if prov.HasEventFailure {
		reads = append(reads, issuesapi.EvidenceRead{Group: "", Resource: "events", Verb: "list"})
	}
	return reads
}

func karpenterPinnedPoolRequiredReads(checkedLiveNodes bool) []issuesapi.EvidenceRead {
	reads := []issuesapi.EvidenceRead{
		{Group: karpenter.Group, Resource: "nodepools", Verb: "list"},
	}
	if checkedLiveNodes {
		reads = append(reads, issuesapi.EvidenceRead{Group: "", Resource: "nodes", Verb: "list"})
	}
	return reads
}

// matchKarpenterPinnedPoolBlocker checks whether an unschedulable Pod whose
// scheduler verdict shows live-node selector/affinity and/or early-filter
// (cordon/taint) rejections (without non-provisionable or post-affinity
// blockers) or the explicit zero-node verdict explicitly pins existing
// Karpenter NodePool(s) that are NotReady or require permanent taint
// tolerations the Pod lacks. It uses only live NodePool spec/status (zero
// timeline queries), and reports checkedLiveNodes when it consulted cached
// Node labels to rule out a live target node under early-filter rejections so
// callers gate that read on list nodes.
func matchKarpenterPinnedPoolBlocker(
	pod *corev1.Pod,
	total int,
	reasons []SchedulingReason,
	nodes []NodeFacts,
	pools []capacitymodel.DemandPoolInput,
) (diag *KarpenterPinnedPoolDiagnosis, checkedLiveNodes bool) {
	if pod == nil || len(pools) == 0 || len(reasons) == 0 {
		return nil, false
	}
	zeroNodesVerdict := isZeroNodesAvailableVerdict(total, reasons)
	hasSelector := false
	hasEarlyFilter := false
	if !zeroNodesVerdict {
		for _, r := range reasons {
			switch r.Class {
			case SchedNodeAffinitySelector:
				if r.NodeCount > 0 {
					hasSelector = true
				}
			case SchedNodeUnschedulable, SchedUntoleratedTaint:
				if r.NodeCount > 0 {
					hasEarlyFilter = true
				}
			case SchedVolumeBinding, SchedVolumeNodeAffinity, SchedVolumeCount,
				SchedNoPorts, SchedPodAffinity, SchedPodAntiAffinity, SchedTopologySpread, SchedOther:
				return nil, false
			}
		}
		if (!hasSelector && !hasEarlyFilter) || (usesDefaultScheduler(pod) && hasLaterFilterReason(reasons)) {
			return nil, false
		}
	}
	diag = capacitymodel.DiagnosePinnedNodePools(pod, pools)
	if diag == nil {
		return nil, false
	}
	// Taint and unschedulable filters run before NodeAffinity, so a live node
	// matching the pod's placement may have failed one of those early filters.
	// Only override when the live node inventory matches the scheduler's node
	// count and affirmatively proves no live node matches the pod's declared
	// nodeSelector/required nodeAffinity; fail closed if node facts are absent
	// or partial.
	if hasEarlyFilter {
		if len(nodes) == 0 || len(nodes) != total {
			return nil, false
		}
		if anyLiveNodeMatchesPodPlacement(nodes, pod) {
			return nil, false
		}
		checkedLiveNodes = true
	}
	return diag, checkedLiveNodes
}

func anyLiveNodeMatchesPodPlacement(nodes []NodeFacts, pod *corev1.Pod) bool {
	if pod == nil {
		return false
	}
	placement := extractPodPlacement(pod)
	hasReqAffinity := pod.Spec.Affinity != nil &&
		pod.Spec.Affinity.NodeAffinity != nil &&
		pod.Spec.Affinity.NodeAffinity.RequiredDuringSchedulingIgnoredDuringExecution != nil
	for _, n := range nodes {
		if nodeMatchesPodPlacement(n, placement, hasReqAffinity) {
			return true
		}
	}
	return false
}

func nodeMatchesPodPlacement(n NodeFacts, placement PodPlacement, hasReqAffinity bool) bool {
	for k, v := range placement.NodeSelector {
		if got, ok := n.Labels[k]; !ok || got != v {
			return false
		}
	}
	if !hasReqAffinity {
		return true
	}
	for _, term := range placement.RequiredNodeAffinity {
		if nodeMatchesTerm(n, term) {
			return true
		}
	}
	return false
}

func isZeroNodesAvailableVerdict(total int, reasons []SchedulingReason) bool {
	return total == 0 && len(reasons) == 1 && reasons[0].Class == SchedOther &&
		strings.EqualFold(strings.TrimSpace(reasons[0].Raw), "no nodes available to schedule pods")
}

// formatKarpenterPinnedPoolDiagnosis builds the operator-facing message, cause,
// and action for a pending pod whose explicitly pinned Karpenter NodePool(s)
// exist but are NotReady or require untolerated permanent taint(s).
func formatKarpenterPinnedPoolDiagnosis(diag *KarpenterPinnedPoolDiagnosis, total int) (message, cause, action string) {
	if diag == nil || len(diag.Pools) == 0 {
		return "", "", ""
	}
	nodesSuffix := ""
	if total > 0 {
		nodesSuffix = fmt.Sprintf(" (0/%d nodes available)", total)
	}
	poolNames := make([]string, 0, len(diag.Pools))
	for _, p := range diag.Pools {
		poolNames = append(poolNames, p.PoolName)
	}

	switch diag.Kind {
	case capacitymodel.PinnedNodePoolNotReady:
		if len(diag.Pools) == 1 {
			p := diag.Pools[0]
			headlineDetail := FormatPinnedPoolReadyDetail(p)
			if headlineDetail != "" {
				message = fmt.Sprintf("Targeted Karpenter NodePool %q is NotReady (%s)%s", p.PoolName, headlineDetail, nodesSuffix)
			} else {
				message = fmt.Sprintf("Targeted Karpenter NodePool %q is NotReady%s", p.PoolName, nodesSuffix)
			}
			causeDetail := pinnedPoolCauseReadyDetail(p)
			if causeDetail != "" {
				cause = fmt.Sprintf("Pod targets Karpenter NodePool %q, which exists but is NotReady (%s), so Karpenter cannot provision nodes for it.", p.PoolName, causeDetail)
			} else {
				cause = fmt.Sprintf("Pod targets Karpenter NodePool %q, which exists but is NotReady, so Karpenter cannot provision nodes for it.", p.PoolName)
			}
			inspectTarget := notReadyInspectTarget(p)
			if len(p.UntoleratedTaints) > 0 {
				taintWord, tolPhrase := taintPhrasing(len(p.UntoleratedTaints))
				causeTaintsText := FormatOperatorTaints(p.UntoleratedTaints, 8)
				actionTaintsText := FormatOperatorTaints(p.UntoleratedTaints, 3)
				cause += fmt.Sprintf(" The pod also does not tolerate permanent %s %s on this pool.", taintWord, causeTaintsText)
				action = fmt.Sprintf("First %s, then add %s for %s to the pod spec (or workload template); keep the pod's placement unless you intend to move it to another pool.", inspectTarget, tolPhrase, actionTaintsText)
			} else {
				action = fmt.Sprintf("%s; keep the pod's placement unless you intend to move it to another pool.", capitalizeFirst(inspectTarget))
			}
			return message, cause, action
		}

		allPoolsText := quotePoolNamesLimited(poolNames, 3)
		summary := formatMultiPoolNotReadyReasons(diag.Pools)
		if summary != "" {
			message = fmt.Sprintf("Targeted Karpenter NodePools (%s) are NotReady (%s)%s", allPoolsText, summary, nodesSuffix)
			cause = fmt.Sprintf("Pod targets Karpenter NodePools (%s), which exist but are all NotReady (%s), so Karpenter cannot provision nodes for it.", allPoolsText, summary)
		} else {
			message = fmt.Sprintf("Targeted Karpenter NodePools (%s) are NotReady%s", allPoolsText, nodesSuffix)
			cause = fmt.Sprintf("Pod targets Karpenter NodePools (%s), which exist but are all NotReady, so Karpenter cannot provision nodes for it.", allPoolsText)
		}
		if sharedTaints := sharedUntoleratedTaints(diag.Pools); len(sharedTaints) > 0 {
			taintWord, tolPhrase := taintPhrasing(len(sharedTaints))
			causeTaintsText := FormatOperatorTaints(sharedTaints, 8)
			actionTaintsText := FormatOperatorTaints(sharedTaints, 3)
			cause += fmt.Sprintf(" The pod also does not tolerate permanent %s %s on these pools.", taintWord, causeTaintsText)
			action = fmt.Sprintf("First choose an eligible NodePool and inspect it and its referenced NodeClass to resolve why it is NotReady, then add %s for %s to the pod spec (or workload template) to clear the observed blockers; keep the pod's placement unless you intend to move it to another pool.", tolPhrase, actionTaintsText)
		} else if perPoolTaints := formatMultiPoolUntoleratedTaints(diag.Pools); perPoolTaints != "" {
			cause += fmt.Sprintf(" Targeted pools also declare untolerated permanent taints (%s).", perPoolTaints)
			action = "Choose an eligible NodePool, resolve why it is NotReady, and add that pool's missing toleration(s) to the pod spec (or workload template) to clear the observed blockers; keep the pod's placement unless you intend to move it to another pool."
		} else {
			action = "Inspect the targeted NodePools and their referenced NodeClasses to resolve why they are NotReady (resolving any eligible pool clears this blocker); keep the pod's placement unless you intend to move it to another pool."
		}
		return message, cause, action

	case capacitymodel.PinnedNodePoolUntoleratedTaint:
		taints := diag.Pools[0].UntoleratedTaints
		taintWord, tolPhrase := taintPhrasing(len(taints))
		taintsText := FormatOperatorTaints(taints, 3)
		causeTaintsText := FormatOperatorTaints(taints, 8)
		if len(diag.Pools) == 1 {
			pool := diag.Pools[0].PoolName
			message = fmt.Sprintf("Pod targets Karpenter NodePool %q but does not tolerate %s %s%s", pool, taintWord, taintsText, nodesSuffix)
			cause = fmt.Sprintf("Karpenter NodePool %q is Ready and matches the pod's declared selector/affinity, but declares permanent %s %s that the pod does not tolerate.", pool, taintWord, causeTaintsText)
			action = fmt.Sprintf("Add %s for %s to the pod spec (or workload template) if this workload is intended for Karpenter NodePool %q; otherwise update its placement to target another pool.", tolPhrase, taintsText, pool)
			return message, cause, action
		}
		allPoolsText := quotePoolNamesLimited(poolNames, 3)
		message = fmt.Sprintf("Pod targets Karpenter NodePools (%s) but does not tolerate %s %s%s", allPoolsText, taintWord, taintsText, nodesSuffix)
		cause = fmt.Sprintf("Karpenter NodePools (%s) are Ready and match the pod's declared selector/affinity, but declare permanent %s %s that the pod does not tolerate.", allPoolsText, taintWord, causeTaintsText)
		action = fmt.Sprintf("Add %s for %s to the pod spec (or workload template) if this workload is intended for the targeted Karpenter NodePools; otherwise update its placement to target another pool.", tolPhrase, taintsText)
		return message, cause, action
	}
	return "", "", ""
}

// FormatOperatorTaints renders up to maxShown taints joined by ", ", appending
// " (+N more)" if additional taints are omitted.
func FormatOperatorTaints(taints []corev1.Taint, maxShown int) string {
	if len(taints) == 0 {
		return ""
	}
	limit := len(taints)
	if maxShown > 0 && limit > maxShown {
		limit = maxShown
	}
	parts := make([]string, 0, limit)
	for _, t := range taints[:limit] {
		parts = append(parts, t.ToString())
	}
	out := strings.Join(parts, ", ")
	if len(taints) > limit {
		out += fmt.Sprintf(" (+%d more)", len(taints)-limit)
	}
	return out
}

func taintPhrasing(count int) (taintWord, tolPhrase string) {
	if count == 1 {
		return "taint", "a matching toleration"
	}
	return "taints", "matching tolerations"
}

// FormatPinnedPoolReadyDetail renders a concise NotReady detail for headlines
// and diagnostic facts. When a dependent condition (such as NodeClassReady)
// itself carries a generic aggregate reason like UnhealthyDependents alongside
// a concrete message (e.g. "SecurityGroupsReady=False"), it surfaces
// "<ConditionType>: <message>" rather than repeating "UnhealthyDependents".
func FormatPinnedPoolReadyDetail(p capacitymodel.PinnedNodePoolBlocker) string {
	reason := compactSingleLine(p.ReadyReason, 80)
	msg := compactSingleLine(p.ReadyMessage, 100)
	if isGenericNotReadyReason(reason) && msg != "" {
		if p.ReadyConditionType != "" && p.ReadyConditionType != "Ready" &&
			!strings.HasPrefix(strings.ToLower(msg), strings.ToLower(p.ReadyConditionType)+":") {
			return p.ReadyConditionType + ": " + msg
		}
		return msg
	}
	if reason != "" {
		return reason
	}
	return msg
}

func isGenericNotReadyReason(reason string) bool {
	switch strings.ToLower(strings.TrimSpace(reason)) {
	case "", "unhealthydependents", "notready", "false":
		return true
	default:
		return false
	}
}

func notReadyInspectTarget(p capacitymodel.PinnedNodePoolBlocker) string {
	if p.ReadyConditionType == "ValidationSucceeded" {
		return fmt.Sprintf("inspect NodePool %q and fix its spec validation error to resolve why the pool is NotReady", p.PoolName)
	}
	if strings.EqualFold(strings.TrimSpace(p.ReadyReason), "NodeClassNotFound") && p.NodeClassRef != nil && p.NodeClassRef.Kind != "" && p.NodeClassRef.Name != "" {
		return fmt.Sprintf("create %s %q or update NodePool %q spec.template.spec.nodeClassRef to reference an existing %s", p.NodeClassRef.Kind, p.NodeClassRef.Name, p.PoolName, p.NodeClassRef.Kind)
	}
	if p.NodeClassRef != nil && p.NodeClassRef.Kind != "" && p.NodeClassRef.Name != "" {
		return fmt.Sprintf("inspect NodePool %q and its referenced %s %q to resolve why the pool is NotReady", p.PoolName, p.NodeClassRef.Kind, p.NodeClassRef.Name)
	}
	return fmt.Sprintf("inspect NodePool %q and its referenced NodeClass to resolve why the pool is NotReady", p.PoolName)
}

func capitalizeFirst(s string) string {
	if s == "" {
		return ""
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

func pinnedPoolCauseReadyDetail(p capacitymodel.PinnedNodePoolBlocker) string {
	reason := compactSingleLine(p.ReadyReason, 80)
	msg := compactSingleLine(p.ReadyMessage, 160)
	if isGenericNotReadyReason(reason) && msg != "" {
		if p.ReadyConditionType != "" && p.ReadyConditionType != "Ready" &&
			!strings.HasPrefix(strings.ToLower(msg), strings.ToLower(p.ReadyConditionType)+":") {
			return p.ReadyConditionType + ": " + msg
		}
		return msg
	}
	switch {
	case reason != "" && msg != "":
		if strings.EqualFold(reason, msg) || strings.HasPrefix(strings.ToLower(msg), strings.ToLower(reason)+":") {
			return msg
		}
		return reason + ": " + msg
	case reason != "":
		return reason
	default:
		return msg
	}
}

func formatMultiPoolNotReadyReasons(pools []capacitymodel.PinnedNodePoolBlocker) string {
	parts := make([]string, 0, min(len(pools), 2))
	withDetail := 0
	for _, p := range pools {
		detail := FormatPinnedPoolReadyDetail(p)
		if detail == "" {
			continue
		}
		withDetail++
		if len(parts) < 2 {
			parts = append(parts, fmt.Sprintf("%s: %s", p.PoolName, detail))
		}
	}
	if len(parts) == 0 {
		return ""
	}
	if withDetail > 2 {
		parts = append(parts, fmt.Sprintf("+%d more", withDetail-2))
	}
	return strings.Join(parts, " · ")
}

func formatMultiPoolUntoleratedTaints(pools []capacitymodel.PinnedNodePoolBlocker) string {
	parts := make([]string, 0, min(len(pools), 2))
	withTaints := 0
	for _, p := range pools {
		if len(p.UntoleratedTaints) == 0 {
			continue
		}
		withTaints++
		if len(parts) < 2 {
			parts = append(parts, fmt.Sprintf("%s: %s", p.PoolName, FormatOperatorTaints(p.UntoleratedTaints, 2)))
		}
	}
	if len(parts) == 0 {
		return ""
	}
	if withTaints > 2 {
		parts = append(parts, fmt.Sprintf("+%d more", withTaints-2))
	}
	return strings.Join(parts, " · ")
}

func sharedUntoleratedTaints(pools []capacitymodel.PinnedNodePoolBlocker) []corev1.Taint {
	if len(pools) == 0 || len(pools[0].UntoleratedTaints) == 0 {
		return nil
	}
	base := pools[0].UntoleratedTaints
	for _, p := range pools[1:] {
		if len(p.UntoleratedTaints) != len(base) {
			return nil
		}
		for i := range base {
			if p.UntoleratedTaints[i].Key != base[i].Key ||
				p.UntoleratedTaints[i].Value != base[i].Value ||
				p.UntoleratedTaints[i].Effect != base[i].Effect {
				return nil
			}
		}
	}
	return base
}

func quotePoolNamesLimited(pools []string, maxShown int) string {
	if len(pools) == 0 {
		return ""
	}
	limit := len(pools)
	if maxShown > 0 && limit > maxShown {
		limit = maxShown
	}
	out := quotePoolNames(pools[:limit])
	if len(pools) > limit {
		out += fmt.Sprintf(" (+%d more)", len(pools)-limit)
	}
	return out
}

func compactSingleLine(s string, maxRunes int) string {
	fields := strings.Fields(s)
	if len(fields) == 0 {
		return ""
	}
	compact := strings.Join(fields, " ")
	if maxRunes <= 0 {
		return compact
	}
	runes := []rune(compact)
	if len(runes) <= maxRunes {
		return compact
	}
	return strings.TrimRight(string(runes[:maxRunes-1]), " ,;:") + "…"
}

func ensureSentencePeriod(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return s
	}
	last := s[len(s)-1]
	if last == '.' || last == '!' || last == '?' || strings.HasSuffix(s, "…") {
		return s
	}
	return s + "."
}
