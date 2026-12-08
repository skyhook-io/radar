package k8s

import (
	"context"
	"fmt"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime/schema"

	capacitymodel "github.com/skyhook-io/radar/internal/capacity"
	internaltimeline "github.com/skyhook-io/radar/internal/timeline"
	"github.com/skyhook-io/radar/pkg/capacityapi"
	"github.com/skyhook-io/radar/pkg/issuesapi"
	"github.com/skyhook-io/radar/pkg/karpenter"
	"github.com/skyhook-io/radar/pkg/timeline"
)

const karpenterLaunchFailureQueryLimit = 10000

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
}

// KarpenterPoolLaunchFailures reads recent NodePool and NodeClaim activity from
// the connection's timeline binding (falling back to live K8s Events only when
// the timeline store is not yet active) and returns per-pool launch-failure
// summaries over the given window. When allows is non-nil it filters events
// before aggregation for per-user RBAC.
func KarpenterPoolLaunchFailures(
	cache *ResourceCache,
	now time.Time,
	window time.Duration,
	allows func(timeline.TimelineEvent) bool,
) map[string]capacitymodel.PoolLaunchFailureSummary {
	summaries, _ := KarpenterPoolLaunchFailuresWithContext(context.Background(), cache, nil, now, window, nil, allows)
	return summaries
}

// KarpenterPoolLaunchFailuresWithContext reads recent NodePool and NodeClaim
// activity using the caller's context/deadline and the connection's bound
// timeline store (or storeOverride when already pinned by the caller), scoping
// history to currentPools by pool UID / creation timestamp when available and
// returning explicit unavailable/truncated coverage.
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

	var events []timeline.TimelineEvent
	var cov KarpenterLaunchFailureCoverage
	if store != nil && !internaltimeline.ObservationStart().IsZero() {
		queryCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		rows, err := store.Query(queryCtx, timeline.QueryOptions{
			Kinds:            []string{karpenter.NodePoolKind, karpenter.NodeClaimKind},
			IncludeManaged:   true,
			IncludeK8sEvents: true,
			ClusterContext:   clusterContext,
			Since:            cutoff,
			Limit:            karpenterLaunchFailureQueryLimit + 1,
			SequenceOrder:    timeline.SequenceOrderDescending,
		})
		if err != nil {
			return nil, KarpenterLaunchFailureCoverage{Unavailable: true, Err: err}
		}
		if len(rows) > karpenterLaunchFailureQueryLimit {
			cov.Truncated = true
			rows = rows[:karpenterLaunchFailureQueryLimit]
		}
		for _, ev := range rows {
			if allows != nil && !allows(ev) {
				continue
			}
			events = append(events, ev)
		}
	} else if evLister := cache.Events(); evLister != nil {
		// Fallback for environments/tests without an active timeline store.
		if k8sEvents, err := evLister.List(labels.Everything()); err == nil {
			claimPools := liveNodeClaimPoolIndex(conn)
			for _, ev := range k8sEvents {
				if ev == nil {
					continue
				}
				kind := ev.InvolvedObject.Kind
				if kind != karpenter.NodePoolKind && kind != karpenter.NodeClaimKind {
					continue
				}
				group := schema.FromAPIVersionAndKind(ev.InvolvedObject.APIVersion, kind).Group
				if group != "" && group != karpenter.Group {
					continue
				}
				ts := eventLastTime(ev)
				if ts.IsZero() || ts.Before(cutoff) {
					continue
				}
				te := timeline.NewK8sEventTimelineEvent(ev, nil)
				if te.APIVersion == "" {
					te.APIVersion = karpenter.APIVersionV1
				}
				if kind == karpenter.NodeClaimKind {
					if poolRef, ok := claimPools[nodeClaimIndexKey(te.Name, te.UID)]; ok {
						attachClaimPoolRef(&te, poolRef)
					} else if poolRef, ok := claimPools[nodeClaimIndexKey(te.Name, "")]; ok {
						attachClaimPoolRef(&te, poolRef)
					}
				}
				if allows != nil && !allows(te) {
					continue
				}
				events = append(events, te)
			}
		}
	}

	if len(events) == 0 {
		return nil, cov
	}
	records := capacitymodel.BuildActivityRecords(events)
	return capacitymodel.SummarizePoolLaunchFailuresForPools(records, now, window, currentPools), cov
}

type claimPoolRef struct {
	name string
	uid  string
}

func attachClaimPoolRef(te *timeline.TimelineEvent, ref claimPoolRef) {
	if ref.name == "" {
		return
	}
	if te.Labels == nil {
		te.Labels = map[string]string{}
	}
	te.Labels[karpenter.NodePoolLabelKey] = ref.name
	if ref.uid != "" && te.Owner == nil {
		te.Owner = &timeline.OwnerInfo{
			Kind:       karpenter.NodePoolKind,
			Name:       ref.name,
			APIVersion: karpenter.APIVersionV1,
			UID:        ref.uid,
		}
	}
}

func nodeClaimIndexKey(name, uid string) string {
	return name + "\x00" + uid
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

func liveNodeClaimPoolIndex(conn *Connection) map[string]claimPoolRef {
	if conn == nil {
		return nil
	}
	disc := conn.Discovery()
	dyn := conn.DynamicResourceCache()
	if disc == nil || dyn == nil {
		return nil
	}
	claimGVR, ok := disc.GetGVRWithGroup(karpenter.NodeClaimKind, karpenter.Group)
	if !ok || !dyn.IsSynced(claimGVR) {
		return nil
	}
	claims, err := dyn.List(claimGVR, "")
	if err != nil || len(claims) == 0 {
		return nil
	}
	index := make(map[string]claimPoolRef, len(claims)*2)
	for _, claim := range claims {
		if claim == nil || claim.GetName() == "" {
			continue
		}
		ref := claimPoolRef{name: claim.GetLabels()[karpenter.NodePoolLabelKey]}
		for _, owner := range claim.GetOwnerReferences() {
			if owner.Kind == karpenter.NodePoolKind && owner.Name != "" {
				if ref.name == "" {
					ref.name = owner.Name
				}
				if owner.Name == ref.name {
					ref.uid = string(owner.UID)
				}
				break
			}
		}
		if ref.name == "" {
			continue
		}
		if uid := string(claim.GetUID()); uid != "" {
			index[nodeClaimIndexKey(claim.GetName(), uid)] = ref
		}
		index[nodeClaimIndexKey(claim.GetName(), "")] = ref
	}
	return index
}

// MatchKarpenterProvisioning checks whether an unschedulable pod is waiting on
// one or more existing Ready Karpenter NodePools:
//   - Selector/affinity mismatch on existing nodes where Ready pool(s)
//     affirmatively accept the pod's declared selectors, affinity, and taints.
//   - Insufficient resource on existing nodes where every matching Ready
//     NodePool has repeated launch failures applicable to the pod's capacity
//     type constraints (never blaming one degraded pool when another eligible
//     pool has no repeated failures).
//
// getFailures is invoked lazily only after a Ready pool matches the pod.
func MatchKarpenterProvisioning(
	pod *corev1.Pod,
	reasons []SchedulingReason,
	pools []capacitymodel.DemandPoolInput,
	getFailures func() map[string]capacitymodel.PoolLaunchFailureSummary,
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
	allowedCT := podAllowedCapacityTypes(pod)
	if hasSelector && !laterFilter {
		matched := capacitymodel.MatchingReadyNodePools(pod, pools, true)
		if len(matched) == 0 {
			return nil
		}
		var failures map[string]capacitymodel.PoolLaunchFailureSummary
		if getFailures != nil {
			failures = filterFailuresForCapacityTypes(getFailures(), allowedCT)
		}
		return buildKarpenterProvisioningMatch(matched, failures)
	}

	if hasInsufficient && getFailures != nil {
		matched := capacitymodel.MatchingReadyNodePools(pod, pools, true)
		if len(matched) == 0 {
			return nil
		}
		failures := filterFailuresForCapacityTypes(getFailures(), allowedCT)
		if len(failures) == 0 {
			return nil
		}
		failingCount := 0
		for _, poolName := range matched {
			if summary, ok := failures[poolName]; ok && summary.Repeated() {
				failingCount++
			}
		}
		// Only override resource-shortage advice when EVERY matching Ready pool
		// is repeatedly failing launches — never blame one degraded pool when
		// another eligible pool can serve the pod (including pods using
		// karpenter.sh/nodepool Exists or multi-pool In expressions).
		if failingCount == 0 || failingCount < len(matched) {
			return nil
		}
		return buildKarpenterProvisioningMatch(matched, failures)
	}

	return nil
}

func filterFailuresForCapacityTypes(
	failures map[string]capacitymodel.PoolLaunchFailureSummary,
	allowed map[string]bool,
) map[string]capacitymodel.PoolLaunchFailureSummary {
	if len(failures) == 0 || len(allowed) == 0 {
		return failures
	}
	out := make(map[string]capacitymodel.PoolLaunchFailureSummary, len(failures))
	for poolName, summary := range failures {
		if narrowed, ok := summary.FilterForCapacityTypes(allowed); ok {
			out[poolName] = narrowed
		}
	}
	return out
}

// podAllowedCapacityTypes returns the set of karpenter.sh/capacity-type values
// allowed by pod when every satisfiable placement path restricts that label to
// an explicit set of values (e.g. on-demand only). Returns nil when the pod
// imposes no explicit capacity-type allow-list.
func podAllowedCapacityTypes(pod *corev1.Pod) map[string]bool {
	if pod == nil {
		return nil
	}
	var allowed map[string]bool
	if v, ok := pod.Spec.NodeSelector[karpenter.CapacityTypeLabelKey]; ok && v != "" {
		allowed = map[string]bool{v: true}
	}
	if pod.Spec.Affinity == nil || pod.Spec.Affinity.NodeAffinity == nil ||
		pod.Spec.Affinity.NodeAffinity.RequiredDuringSchedulingIgnoredDuringExecution == nil {
		return allowed
	}
	terms := pod.Spec.Affinity.NodeAffinity.RequiredDuringSchedulingIgnoredDuringExecution.NodeSelectorTerms
	if len(terms) == 0 {
		return allowed
	}
	// NodeSelectorTerms are OR'd: capacity types are restricted by affinity only
	// if EVERY term restricts karpenter.sh/capacity-type with In.
	union := map[string]bool{}
	for _, term := range terms {
		var termSet map[string]bool
		for _, expr := range term.MatchExpressions {
			if expr.Key != karpenter.CapacityTypeLabelKey || expr.Operator != corev1.NodeSelectorOpIn {
				continue
			}
			exprSet := make(map[string]bool, len(expr.Values))
			for _, v := range expr.Values {
				if v != "" {
					exprSet[v] = true
				}
			}
			if termSet == nil {
				termSet = exprSet
			} else {
				for k := range termSet {
					if !exprSet[k] {
						delete(termSet, k)
					}
				}
			}
		}
		if termSet == nil {
			// This term does not constrain capacity-type, so affinity as a whole
			// does not restrict it.
			return allowed
		}
		for k := range termSet {
			union[k] = true
		}
	}
	if len(union) == 0 {
		return allowed
	}
	if allowed == nil {
		return union
	}
	intersected := map[string]bool{}
	for k := range allowed {
		if union[k] {
			intersected[k] = true
		}
	}
	return intersected
}

func buildKarpenterProvisioningMatch(pools []string, failures map[string]capacitymodel.PoolLaunchFailureSummary) *KarpenterPoolProvisioning {
	prov := &KarpenterPoolProvisioning{Pools: append([]string(nil), pools...)}
	for _, poolName := range pools {
		summary, ok := failures[poolName]
		if !ok || summary.TotalFailures == 0 {
			continue
		}
		prov.LaunchFailures = append(prov.LaunchFailures, summary)
		if summary.LaunchFailures > 0 {
			prov.HasClaimFailure = true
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
