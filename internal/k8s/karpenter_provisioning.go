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
// the timeline store (falling back to live K8s Events only when the timeline
// store is not yet active) and returns per-pool launch-failure summaries over
// the given window. When allows is non-nil it filters events before aggregation
// for per-user RBAC.
func KarpenterPoolLaunchFailures(
	cache *ResourceCache,
	now time.Time,
	window time.Duration,
	allows func(timeline.TimelineEvent) bool,
) map[string]capacitymodel.PoolLaunchFailureSummary {
	if cache == nil {
		return nil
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

	var events []timeline.TimelineEvent
	if store := internaltimeline.GetStore(); store != nil && !internaltimeline.ObservationStart().IsZero() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		rows, err := store.Query(ctx, timeline.QueryOptions{
			Kinds:            []string{karpenter.NodePoolKind, karpenter.NodeClaimKind},
			IncludeManaged:   true,
			IncludeK8sEvents: true,
			ClusterContext:   clusterContext,
			Since:            cutoff,
			Limit:            10000,
			SequenceOrder:    timeline.SequenceOrderDescending,
		})
		if err == nil {
			for _, ev := range rows {
				if allows != nil && !allows(ev) {
					continue
				}
				events = append(events, ev)
			}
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
					if poolName := claimPools[nodeClaimIndexKey(te.Name, te.UID)]; poolName != "" {
						if te.Labels == nil {
							te.Labels = map[string]string{}
						}
						te.Labels[karpenter.NodePoolLabelKey] = poolName
					} else if poolName := claimPools[nodeClaimIndexKey(te.Name, "")]; poolName != "" {
						if te.Labels == nil {
							te.Labels = map[string]string{}
						}
						te.Labels[karpenter.NodePoolLabelKey] = poolName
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
		return nil
	}
	records := capacitymodel.BuildActivityRecords(events)
	return capacitymodel.SummarizePoolLaunchFailures(records, now, window)
}

func nodeClaimIndexKey(name, uid string) string {
	return name + "\x00" + uid
}

func liveNodeClaimPoolIndex(conn *Connection) map[string]string {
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
	index := make(map[string]string, len(claims)*2)
	for _, claim := range claims {
		if claim == nil || claim.GetName() == "" {
			continue
		}
		poolName := claim.GetLabels()[karpenter.NodePoolLabelKey]
		if poolName == "" {
			for _, ref := range claim.GetOwnerReferences() {
				if ref.Kind == karpenter.NodePoolKind && ref.Name != "" {
					poolName = ref.Name
					break
				}
			}
		}
		if poolName == "" {
			continue
		}
		if uid := string(claim.GetUID()); uid != "" {
			index[nodeClaimIndexKey(claim.GetName(), uid)] = poolName
		}
		index[nodeClaimIndexKey(claim.GetName(), "")] = poolName
	}
	return index
}

// MatchKarpenterProvisioning checks whether an unschedulable pod is waiting on
// one or more existing Ready Karpenter NodePools:
//   - Selector/affinity mismatch on existing nodes where Ready pool(s) declare
//     all required selector keys and taints/limits pass.
//   - Insufficient resource on existing nodes where either the pod explicitly
//     pins a Karpenter NodePool that has repeated launch failures, or every
//     matching Ready NodePool has repeated launch failures.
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
	if hasSelector && !laterFilter {
		matched := capacitymodel.MatchingReadyNodePools(pod, pools, true)
		if len(matched) == 0 {
			return nil
		}
		var failures map[string]capacitymodel.PoolLaunchFailureSummary
		if getFailures != nil {
			failures = getFailures()
		}
		return buildKarpenterProvisioningMatch(matched, failures)
	}

	if hasInsufficient && getFailures != nil {
		matched := capacitymodel.MatchingReadyNodePools(pod, pools, true)
		if len(matched) == 0 {
			return nil
		}
		failures := getFailures()
		if len(failures) == 0 {
			return nil
		}
		var failing []string
		for _, poolName := range matched {
			if summary, ok := failures[poolName]; ok && summary.Repeated() {
				failing = append(failing, poolName)
			}
		}
		if len(failing) == 0 {
			return nil
		}
		// Only override resource-shortage advice when the pod explicitly pins
		// a NodePool or every matching Ready pool is repeatedly failing launches
		// — never blame one degraded pool when another healthy pool can serve it.
		if !podRequiresKarpenterNodePool(pod) && len(failing) < len(matched) {
			return nil
		}
		return buildKarpenterProvisioningMatch(failing, failures)
	}

	return nil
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
func formatKarpenterProvisioningDiagnosis(prov *KarpenterPoolProvisioning, total int) (message, cause, action string) {
	nodesSuffix := ""
	if total > 0 {
		nodesSuffix = fmt.Sprintf(" (0/%d nodes available)", total)
	}

	if len(prov.LaunchFailures) == 1 {
		f := prov.LaunchFailures[0]
		reasons := f.FormatReasons(2)
		if f.LaunchFailures == 0 && f.BlockedProvisions > 0 {
			message = fmt.Sprintf("Waiting for Karpenter NodePool %q to provision — provisioning blocked: %s%s", f.PoolName, reasons, nodesSuffix)
			cause = fmt.Sprintf("Pod is waiting for Karpenter NodePool %q to provision capacity, but Karpenter could not find a compatible instance type (%s).", f.PoolName, reasons)
			if f.LatestMessage != "" && !strings.EqualFold(strings.TrimSpace(f.LatestMessage), reasons) {
				cause += " Latest event: " + ensureSentencePeriod(f.LatestMessage)
			}
			action = fmt.Sprintf("Inspect NodePool %q in Capacity Activity — check whether recent cloud capacity/quota failures cached offerings as unavailable or whether the pod's constraints exclude every instance type in the pool.", f.PoolName)
			return message, cause, action
		}
		message = fmt.Sprintf("Waiting for Karpenter NodePool %q to provision — recent launches failed: %s%s", f.PoolName, reasons, nodesSuffix)
		cause = fmt.Sprintf("Pod is waiting for Karpenter NodePool %q to provision capacity, but recent launches failed (%s).", f.PoolName, reasons)
		if f.LatestMessage != "" && !strings.EqualFold(strings.TrimSpace(f.LatestMessage), reasons) {
			cause += " Latest failure: " + ensureSentencePeriod(f.LatestMessage)
		}
		action = fmt.Sprintf("Inspect NodePool %q in Capacity Activity and resolve the cloud launch failure (quota, instance capacity, or NodeClass/pool constraints); keep the pod's placement unless you intend to move it to another pool.", f.PoolName)
		return message, cause, action
	}

	if len(prov.LaunchFailures) > 1 {
		parts := make([]string, 0, min(len(prov.LaunchFailures), 2))
		poolNames := make([]string, 0, len(prov.LaunchFailures))
		for _, f := range prov.LaunchFailures {
			poolNames = append(poolNames, fmt.Sprintf("%q", f.PoolName))
			if len(parts) < 2 {
				parts = append(parts, fmt.Sprintf("%s: %s", f.PoolName, f.FormatReasons(1)))
			}
		}
		if len(prov.LaunchFailures) > 2 {
			parts = append(parts, fmt.Sprintf("+%d more", len(prov.LaunchFailures)-2))
		}
		summary := strings.Join(parts, " · ")
		poolsText := strings.Join(poolNames, ", ")
		message = fmt.Sprintf("Waiting for Karpenter NodePools %s to provision — recent launches failed: %s%s", poolsText, summary, nodesSuffix)
		cause = fmt.Sprintf("Pod is waiting for matching Karpenter NodePools (%s) to provision capacity, but recent launches failed (%s).", poolsText, summary)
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

	quoted := make([]string, 0, len(prov.Pools))
	for _, p := range prov.Pools {
		quoted = append(quoted, fmt.Sprintf("%q", p))
	}
	poolsText := strings.Join(quoted, ", ")
	message = fmt.Sprintf("Waiting for Karpenter NodePools (%s) to provision capacity%s", poolsText, nodesSuffix)
	cause = fmt.Sprintf("No current node matches the pod's selector, but Ready Karpenter NodePools (%s) accept the pod's declared selector and taints.", poolsText)
	action = "Wait for a matching Karpenter NodePool to launch a node, or check Capacity Activity if provisioning stalls."
	return message, cause, action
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
