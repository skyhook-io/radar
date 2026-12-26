package k8s

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	capacitymodel "github.com/skyhook-io/radar/internal/capacity"
	internaltimeline "github.com/skyhook-io/radar/internal/timeline"
	aicontext "github.com/skyhook-io/radar/pkg/ai/context"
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
// unschedulable pods pinned to a NotReady or untolerated-taint NodePool.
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

// matchKarpenterPinnedPoolBlocker checks whether an unschedulable Pod explicitly
// pins a single existing Karpenter NodePool that is NotReady or has untolerated
// permanent taint(s), using only live NodePool spec/status (0 timeline queries).
// Under early-filter rejections (cordon/taint), it checks cached Node labels to
// ensure no live node exists in the pinned pool and reports checkedLiveNodes so
// callers gate that read on list nodes. nodes must be the full current inventory.
// It may differ from the count in the verdict: the scheduler isn't prompted to retry
// a Pod when a node it can't use joins or when a node leaves.
func matchKarpenterPinnedPoolBlocker(
	pod *corev1.Pod,
	total int,
	reasons []SchedulingReason,
	nodes []NodeFacts,
	pools []capacitymodel.DemandPoolInput,
) (diag *KarpenterPinnedPoolDiagnosis, checkedLiveNodes bool) {
	if pod == nil || len(pools) == 0 || len(reasons) == 0 || !podRequiresKarpenterNodePool(pod) {
		return nil, false
	}
	zeroNodesVerdict := total == 0 && len(reasons) == 1 && reasons[0].Class == SchedOther &&
		strings.EqualFold(strings.TrimSpace(reasons[0].Raw), "no nodes available to schedule pods")
	hasSelector, hasEarlyFilter := false, false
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
	diag = capacitymodel.DiagnosePinnedNodePool(pod, pools)
	if diag == nil {
		return nil, false
	}
	if hasEarlyFilter {
		if len(nodes) == 0 || total == 0 {
			return nil, false
		}
		for _, n := range nodes {
			pool, labelled := n.Labels[karpenter.NodePoolLabelKey]
			if pool == diag.PoolName || (!labelled && registeringWithKarpenter(n)) {
				return nil, false
			}
		}
		checkedLiveNodes = true
	}
	return diag, checkedLiveNodes
}

// registeringWithKarpenter reports a node Karpenter launched but may not have
// labelled with its NodePool yet.
func registeringWithKarpenter(n NodeFacts) bool {
	return slices.ContainsFunc(n.Taints, func(t corev1.Taint) bool { return t.Key == "karpenter.sh/unregistered" })
}

func formatKarpenterPinnedPoolDiagnosis(diag *KarpenterPinnedPoolDiagnosis, total int) (message, cause, action string) {
	if diag == nil || diag.PoolName == "" {
		return "", "", ""
	}
	nodesSuffix := ""
	if total > 0 {
		nodesSuffix = fmt.Sprintf(" (0/%d nodes available)", total)
	}
	taintWord, tolPhrase := "taint", "a matching toleration"
	if len(diag.UntoleratedTaints) > 1 {
		taintWord, tolPhrase = "taints", "matching tolerations"
	}

	switch diag.Kind {
	case capacitymodel.PinnedNodePoolNotReady:
		if detail := FormatPinnedPoolReadyDetail(diag, false); detail != "" {
			message = fmt.Sprintf("Targeted Karpenter NodePool %q is NotReady (%s)%s", diag.PoolName, detail, nodesSuffix)
		} else {
			message = fmt.Sprintf("Targeted Karpenter NodePool %q is NotReady%s", diag.PoolName, nodesSuffix)
		}
		if detail := FormatPinnedPoolReadyDetail(diag, true); detail != "" {
			cause = fmt.Sprintf("Pod targets Karpenter NodePool %q, which exists but is NotReady (%s), so Karpenter cannot provision nodes for it.", diag.PoolName, detail)
		} else {
			cause = fmt.Sprintf("Pod targets Karpenter NodePool %q, which exists but is NotReady, so Karpenter cannot provision nodes for it.", diag.PoolName)
		}
		var inspect string
		switch {
		case diag.ReadyConditionType == "ValidationSucceeded":
			inspect = fmt.Sprintf("inspect NodePool %q and fix its spec validation error to resolve why the pool is NotReady", diag.PoolName)
		case strings.EqualFold(strings.TrimSpace(diag.ReadyReason), "NodeClassNotFound") && diag.NodeClassRef != nil && diag.NodeClassRef.Kind != "" && diag.NodeClassRef.Name != "":
			inspect = fmt.Sprintf("create %s %q or update NodePool %q spec.template.spec.nodeClassRef to reference an existing %s", diag.NodeClassRef.Kind, diag.NodeClassRef.Name, diag.PoolName, diag.NodeClassRef.Kind)
		case diag.NodeClassRef != nil && diag.NodeClassRef.Kind != "" && diag.NodeClassRef.Name != "":
			inspect = fmt.Sprintf("inspect NodePool %q and its referenced %s %q to resolve why the pool is NotReady", diag.PoolName, diag.NodeClassRef.Kind, diag.NodeClassRef.Name)
		default:
			inspect = fmt.Sprintf("inspect NodePool %q and its referenced NodeClass to resolve why the pool is NotReady", diag.PoolName)
		}
		if len(diag.UntoleratedTaints) > 0 {
			cause += fmt.Sprintf(" The pod also does not tolerate permanent %s %s on this pool.", taintWord, FormatOperatorTaints(diag.UntoleratedTaints, 8))
			action = fmt.Sprintf("First %s, then add %s for %s to the pod spec (or workload template); keep the pod's placement unless you intend to move it to another pool.", inspect, tolPhrase, FormatOperatorTaints(diag.UntoleratedTaints, 3))
		} else {
			action = strings.ToUpper(inspect[:1]) + inspect[1:] + "; keep the pod's placement unless you intend to move it to another pool."
		}
		return message, cause, action

	case capacitymodel.PinnedNodePoolUntoleratedTaint:
		taintsText := FormatOperatorTaints(diag.UntoleratedTaints, 3)
		message = fmt.Sprintf("Pod targets Karpenter NodePool %q but does not tolerate %s %s%s", diag.PoolName, taintWord, taintsText, nodesSuffix)
		cause = fmt.Sprintf("Karpenter NodePool %q is Ready and matches the pod's declared selector/affinity, but declares permanent %s %s that the pod does not tolerate.", diag.PoolName, taintWord, FormatOperatorTaints(diag.UntoleratedTaints, 8))
		action = fmt.Sprintf("Add %s for %s to the pod spec (or workload template) if this workload is intended for Karpenter NodePool %q; otherwise update its placement to target another pool.", tolPhrase, taintsText, diag.PoolName)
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

// FormatPinnedPoolReadyDetail renders a concise NotReady detail for headlines,
// causes, and diagnostic facts, expanding generic aggregate reasons like
// UnhealthyDependents to "<ConditionType>: <message>" when present.
func FormatPinnedPoolReadyDetail(diag *KarpenterPinnedPoolDiagnosis, includeMessage bool) string {
	reason := compactSingleLine(diag.ReadyReason, 80)
	msgLimit := 100
	if includeMessage {
		msgLimit = 160
	}
	msg := compactSingleLine(diag.ReadyMessage, msgLimit)
	generic := reason == "" || strings.EqualFold(reason, "UnhealthyDependents") ||
		strings.EqualFold(reason, "NotReady") || strings.EqualFold(reason, "False")
	if generic && msg != "" {
		if diag.ReadyConditionType != "" && diag.ReadyConditionType != "Ready" &&
			!strings.HasPrefix(strings.ToLower(msg), strings.ToLower(diag.ReadyConditionType)+":") {
			return diag.ReadyConditionType + ": " + msg
		}
		return msg
	}
	if includeMessage && reason != "" && msg != "" {
		if strings.EqualFold(reason, msg) || strings.HasPrefix(strings.ToLower(msg), strings.ToLower(reason)+":") {
			return msg
		}
		return reason + ": " + msg
	}
	if reason != "" {
		return reason
	}
	return msg
}

func compactSingleLine(s string, maxRunes int) string {
	compact := strings.Join(strings.Fields(s), " ")
	if maxRunes <= 0 {
		return compact
	}
	compact = aicontext.BeforeCut(compact, maxRunes)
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
