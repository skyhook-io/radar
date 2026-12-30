package k8s

import (
	"context"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	storagev1 "k8s.io/api/storage/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/client-go/metadata"
	"k8s.io/component-helpers/scheduling/corev1/nodeaffinity"
	"k8s.io/klog/v2"

	capacitymodel "github.com/skyhook-io/radar/internal/capacity"
	pkgauth "github.com/skyhook-io/radar/pkg/auth"
	"github.com/skyhook-io/radar/pkg/gkedisk"
	"github.com/skyhook-io/radar/pkg/health"
	"github.com/skyhook-io/radar/pkg/issuesapi"
	"github.com/skyhook-io/radar/pkg/k8score"
	"github.com/skyhook-io/radar/pkg/karpenter"
	"github.com/skyhook-io/radar/pkg/readreason"
	"github.com/skyhook-io/radar/pkg/resourceid"
	"github.com/skyhook-io/radar/pkg/scheduling"
	"github.com/skyhook-io/radar/pkg/timeline"
	"github.com/skyhook-io/radar/pkg/timeutil"
)

// Scheduling failure decomposition.
//
// The kube-scheduler already did the root-cause analysis — it just hands
// it back as one opaque string in the FailedScheduling event and the
// Pod's PodScheduled=False condition message, e.g.:
//
//	0/5 nodes are available: 2 Insufficient cpu, 3 node(s) had untolerated
//	taint {dedicated: gpu}. preemption: 0/5 nodes are available: 5 No
//	preemption victims found for incoming pod.
//
// parseSchedulerMessage turns that into structured, per-predicate reasons
// so callers (the issues engine, MCP diagnose, the Pod UI banner) can show
// "why won't this schedule" without the operator re-reading scheduler prose.
// It is a pure function — the node-fit resolver (resolveUnsatisfiableNodeSelector)
// later joins NodeAffinitySelector reasons against the live node cache to name
// the specific offending label (e.g. "no node has kubernetes.io/arch=arm64").
// Taint key/value come straight from the scheduler message (parseTaintPayload),
// not from a cache join.

type SchedReasonClass = scheduling.ReasonClass

const (
	SchedInsufficientResource = scheduling.InsufficientResource
	SchedUntoleratedTaint     = scheduling.UntoleratedTaint
	SchedNodeAffinitySelector = scheduling.NodeAffinitySelector
	SchedPodAffinity          = scheduling.PodAffinity
	SchedPodAntiAffinity      = scheduling.PodAntiAffinity
	SchedTopologySpread       = scheduling.TopologySpread
	SchedVolumeNodeAffinity   = scheduling.VolumeNodeAffinity
	SchedVolumeBinding        = scheduling.VolumeBinding
	SchedVolumeCount          = scheduling.VolumeCount
	SchedNoPorts              = scheduling.NoPorts
	SchedNodeUnschedulable    = scheduling.NodeUnschedulable
	SchedOther                = scheduling.Other
)

type SchedulingReason = scheduling.Reason

// parseSchedulerMessage decomposes a scheduler verdict (from a
// FailedScheduling event message or a PodScheduled=False condition message)
// into structured reasons. totalNodes is the node count the scheduler
// considered (the denominator of "0/N nodes are available"); 0 when the
// message carries no such prefix. An empty/unrecognized message yields nil
// reasons so callers can fall back to the raw text.
func parseSchedulerMessage(message string) (int, []SchedulingReason) {
	return scheduling.ParseMessage(message)
}

func normalizeSchedulerClause(clause string) string {
	return scheduling.NormalizeClause(clause)
}

func parseTaintPayload(clause string) (string, string) {
	return scheduling.ParseTaint(clause)
}

func isNodeLifecycleTaint(key string) bool {
	return scheduling.IsNodeLifecycleTaint(key)
}

// ---- Node-fit resolution ------------------------------------------------
//
// The scheduler reports "N node(s) didn't match Pod's node affinity/selector"
// without naming WHICH label is unsatisfiable. resolveUnsatisfiableNodeSelector
// joins the pod's nodeSelector + required nodeAffinity against the fleet's
// node labels to name the specific offending key — turning the opaque verdict
// into "no node has kubernetes.io/arch=arm64 (6 nodes are amd64)". This is the
// step that makes arch/os/zone/instance-type mismatches self-explanatory.
//
// These functions are pure (operate on plain NodeFacts / PodPlacement); the
// detector populates them from the live node cache.

// NodeFacts is the minimal per-node view the fit resolver needs.
type NodeFacts struct {
	Name   string
	Labels map[string]string
	Taints []corev1.Taint
	// NVSentinelTaints are the Taints NVSentinel applied to quarantine the node.
	NVSentinelTaints []corev1.Taint
	// Cordoned: the node is unschedulable. NVSentinelCordoned: NVSentinel did it.
	Cordoned, NVSentinelCordoned bool
	// Faulted: a known health monitor reports a fault, which has its own Issue.
	Faulted bool
}

// MatchExpr is a node-affinity match expression (key, operator, values).
type MatchExpr struct {
	Key      string
	Operator string // In, NotIn, Exists, DoesNotExist, Gt, Lt
	Values   []string
}

// NodeSelectorTermFacts is one required nodeAffinity term — a node satisfies
// the term if it matches ALL of the term's expressions.
type NodeSelectorTermFacts struct {
	Expressions []MatchExpr
}

// PodPlacement is the pod's scheduling constraints, extracted from its spec.
type PodPlacement struct {
	NodeSelector map[string]string
	// RequiredNodeAffinity is the flattened requiredDuringScheduling terms.
	// A node satisfies the affinity if it matches ANY term.
	RequiredNodeAffinity []NodeSelectorTermFacts
}

// resolveUnsatisfiableNodeSelector returns human-readable explanations of
// which label requirement no node satisfies, naming the offending key(s)
// and the values the fleet actually carries. Empty slice means the pod's
// label constraints are individually satisfiable (so the placement failure
// lies elsewhere — taints, resources, a term combination).
func resolveUnsatisfiableNodeSelector(p PodPlacement, nodes []NodeFacts) []string {
	var out []string

	for _, k := range sortedKeys(p.NodeSelector) {
		v := p.NodeSelector[k]
		if countNodesWithLabel(nodes, k, v) == 0 {
			out = append(out, explainMissingLabel(k, v, nodes))
		}
	}

	if len(p.RequiredNodeAffinity) > 0 && !anyTermMatches(p.RequiredNodeAffinity, nodes) {
		seen := map[string]bool{}
		var affinityMsgs []string
		for _, term := range p.RequiredNodeAffinity {
			for _, e := range term.Expressions {
				if countNodesMatchingExpr(nodes, e) == 0 {
					msg := explainMissingExpr(e, nodes)
					if !seen[msg] {
						seen[msg] = true
						affinityMsgs = append(affinityMsgs, msg)
					}
				}
			}
		}
		if len(affinityMsgs) == 0 {
			// Every expression is individually satisfiable but no single
			// node satisfies a whole term — a constraint combination.
			affinityMsgs = append(affinityMsgs, "no node satisfies the pod's required nodeAffinity term combination")
		}
		out = append(out, affinityMsgs...)
	}

	return out
}

func explainMissingLabel(key, val string, nodes []NodeFacts) string {
	present := distinctLabelValues(nodes, key)
	if len(present) == 0 {
		return fmt.Sprintf("no node carries label %s (pod requires %s=%s)", key, key, val)
	}
	return fmt.Sprintf("no node has %s=%s — %d node(s) carry %s: [%s]",
		key, val, countNodesWithLabelKey(nodes, key), key, strings.Join(present, ", "))
}

func explainMissingExpr(e MatchExpr, nodes []NodeFacts) string {
	present := distinctLabelValues(nodes, e.Key)
	switch e.Operator {
	case "In":
		if len(present) == 0 {
			return fmt.Sprintf("no node carries label %s (pod requires %s in [%s])", e.Key, e.Key, strings.Join(e.Values, ", "))
		}
		return fmt.Sprintf("no node has %s in [%s] — fleet %s: [%s]", e.Key, strings.Join(e.Values, ", "), e.Key, strings.Join(present, ", "))
	case "Exists":
		return fmt.Sprintf("no node carries label %s (pod requires it to exist)", e.Key)
	case "DoesNotExist":
		return fmt.Sprintf("every node carries label %s (pod requires it absent)", e.Key)
	case "NotIn":
		return fmt.Sprintf("every node has %s in [%s] (pod requires otherwise)", e.Key, strings.Join(e.Values, ", "))
	default:
		return fmt.Sprintf("no node satisfies nodeAffinity %s %s [%s]", e.Key, e.Operator, strings.Join(e.Values, ", "))
	}
}

func anyTermMatches(terms []NodeSelectorTermFacts, nodes []NodeFacts) bool {
	for _, n := range nodes {
		for _, term := range terms {
			if nodeMatchesTerm(n, term) {
				return true
			}
		}
	}
	return false
}

func nodeMatchesTerm(n NodeFacts, term NodeSelectorTermFacts) bool {
	for _, e := range term.Expressions {
		if !nodeMatchesExpr(n, e) {
			return false
		}
	}
	return true
}

func nodeMatchesExpr(n NodeFacts, e MatchExpr) bool {
	v, ok := n.Labels[e.Key]
	switch e.Operator {
	case "In":
		return ok && slices.Contains(e.Values, v)
	case "NotIn":
		return !ok || !slices.Contains(e.Values, v)
	case "Exists":
		return ok
	case "DoesNotExist":
		return !ok
	case "Gt", "Lt":
		if !ok || len(e.Values) == 0 {
			return false
		}
		nv, err1 := strconv.ParseInt(v, 10, 64)
		bound, err2 := strconv.ParseInt(e.Values[0], 10, 64)
		if err1 != nil || err2 != nil {
			return false
		}
		if e.Operator == "Gt" {
			return nv > bound
		}
		return nv < bound
	default:
		return false
	}
}

func countNodesMatchingExpr(nodes []NodeFacts, e MatchExpr) int {
	n := 0
	for _, node := range nodes {
		if nodeMatchesExpr(node, e) {
			n++
		}
	}
	return n
}

func countNodesWithLabel(nodes []NodeFacts, key, val string) int {
	n := 0
	for _, node := range nodes {
		if value, present := node.Labels[key]; present && value == val {
			n++
		}
	}
	return n
}

func countNodesWithLabelKey(nodes []NodeFacts, key string) int {
	n := 0
	for _, node := range nodes {
		if _, ok := node.Labels[key]; ok {
			n++
		}
	}
	return n
}

func distinctLabelValues(nodes []NodeFacts, key string) []string {
	seen := map[string]bool{}
	var out []string
	for _, node := range nodes {
		if v, ok := node.Labels[key]; ok && !seen[v] {
			seen[v] = true
			out = append(out, v)
		}
	}
	sort.Strings(out)
	return out
}

func sortedKeys(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// ---- Bind-time detection ------------------------------------------------

// DetectSchedulingProblems flags Pending pods the scheduler tried to place
// and rejected (PodScheduled=False). It reads the scheduler's own verdict
// from the condition message — current state, one row per pod, no event
// noise — decomposes it, and resolves node-affinity/selector misses against
// the live node cache so the Message names the specific offending constraint
// (arch/zone/taint/resources) instead of just "Pending". namespace="" scans
// all namespaces. Post-bind (ContainerCreating/CNI/volume) and admission
// (quota with no Pod) failures are handled by separate detectors.
func DetectSchedulingProblems(cache *ResourceCache, namespace string) []Detection {
	return DetectSchedulingProblemsWithNodes(cache, namespace, nil)
}

// DetectSchedulingProblemsForCaller behaves like DetectSchedulingProblems
// while propagating ctx and filtering timeline events through allows before
// folding launch-failure summaries (preventing unread Event timestamps from
// entering episode metadata).
func DetectSchedulingProblemsForCaller(ctx context.Context, cache *ResourceCache, namespace string, allows func(timeline.TimelineEvent) bool) []Detection {
	return detectSchedulingProblemsInScope(ctx, cache, namespace, nil, nil, allows)
}

// DetectSchedulingProblemsWithNodes uses the optional fresh, authorized Node
// inventory only to establish shared blockers. Cached facts can explain an
// individual issue but cannot establish that no node in the cluster matches.
func DetectSchedulingProblemsWithNodes(cache *ResourceCache, namespace string, freshNodes func() []NodeFacts) []Detection {
	return DetectSchedulingProblemsInScope(cache, namespace, freshNodes, nil)
}

// DetectSchedulingProblemsInScope shares request-scoped Karpenter pool and
// launch-failure reads across per-namespace sweeps via scope.
func DetectSchedulingProblemsInScope(cache *ResourceCache, namespace string, freshNodes func() []NodeFacts, scope *DetectScope) []Detection {
	return detectSchedulingProblemsInScope(context.Background(), cache, namespace, freshNodes, scope, nil)
}

func detectSchedulingProblemsInScope(ctx context.Context, cache *ResourceCache, namespace string, freshNodes func() []NodeFacts, scope *DetectScope, allows func(timeline.TimelineEvent) bool) []Detection {
	if cache == nil {
		return nil
	}
	var problems []Detection
	now := time.Now()
	// A store still loading can't show that a NodePool has no node. Readiness is
	// read first, so a load that finishes in between isn't taken as complete.
	nodesLoaded := cache.IsKindReady(k8score.Nodes)
	nodes := schedulingNodeFacts(cache)
	var allNodes []NodeFacts
	if nodesLoaded {
		allNodes = nodes
	}
	// Lazy (and shared across namespaces when scope is provided): most sweeps
	// have zero unschedulable pods, and loading NodePools or activity history
	// is only worth it once a candidate pod appears.
	localMemo := map[string]any{}
	memo := func(key string, fn func() any) any {
		if scope != nil {
			return scope.get(key, fn)
		}
		if v, ok := localMemo[key]; ok {
			return v
		}
		v := fn()
		localMemo[key] = v
		return v
	}
	karpenterPools := func() []capacitymodel.DemandPoolInput {
		return memo("karpenter-demand-pools", func() any {
			return karpenterDemandPoolInputs(cache)
		}).([]capacitymodel.DemandPoolInput)
	}
	type launchFailureSnapshot struct {
		summaries map[string]capacitymodel.PoolLaunchFailureSummary
		cov       KarpenterLaunchFailureCoverage
	}
	karpenterLaunchFailures := func() (map[string]capacitymodel.PoolLaunchFailureSummary, KarpenterLaunchFailureCoverage) {
		snap := memo("karpenter-launch-failures", func() any {
			pools := karpenterPools()
			if len(pools) == 0 {
				return launchFailureSnapshot{}
			}
			summaries, cov := KarpenterPoolLaunchFailuresWithContext(ctx, cache, nil, now, capacitymodel.DefaultLaunchFailureWindow, karpenterPoolIdentitiesFromInputs(pools), allows)
			return launchFailureSnapshot{summaries: summaries, cov: cov}
		}).(launchFailureSnapshot)
		return snap.summaries, snap.cov
	}

	for _, pods := range listPodsByNamespace(cache, namespace) {
		for _, pod := range pods {
			if pod.Status.Phase != corev1.PodPending {
				continue
			}
			cond := podScheduledCondition(pod)
			// PodScheduled=False with reason=Unschedulable is the scheduler's
			// definitive "I tried and couldn't place this" — present only after
			// a real scheduling attempt, so no age grace is needed. reason=
			// SchedulingGated is NOT a failure: the scheduler hasn't tried yet
			// because the pod carries scheduling gates (a controller will lift
			// them), so it must not surface as unschedulable.
			if cond == nil || cond.Status != corev1.ConditionFalse || cond.Reason != corev1.PodReasonUnschedulable {
				continue
			}
			ageDur := now.Sub(pod.CreationTimestamp.Time)
			dur := now.Sub(cond.LastTransitionTime.Time)
			if cond.LastTransitionTime.IsZero() {
				dur = ageDur
			}
			ownerGroup, ownerKind, ownerName := podOwnerKindName(cache, pod)
			total, reasons := parseSchedulerMessage(cond.Message)
			vol := volumePlacementFor(cache, pod, pods, ownerKind, ownerName, reasons)
			var gpuHolder *acceleratorRolloutHolder
			if vol == nil {
				gpuHolder = acceleratorRolloutHolderFor(cache, pod, reasons, nodesLoaded, now)
			}
			nodeReasons := withNVSentinelCordonReason(pod, cond.Message, reasons, nodes)
			pools := karpenterPools()
			var karpenterProv *KarpenterPoolProvisioning
			var karpenterPinned *KarpenterPinnedPoolDiagnosis
			var karpenterPinnedCheckedNodes bool
			if vol == nil && len(pools) > 0 {
				karpenterProv = matchKarpenterProvisioning(pod, reasons, pools, karpenterLaunchFailures)
				if karpenterProv == nil {
					karpenterPinned, karpenterPinnedCheckedNodes = matchKarpenterPinnedPoolBlocker(pod, total, reasons, allNodes, pools)
				}
			}
			taintCause := taintToleranceCause(pod, nodeReasons, nodes)
			podTaintCause := taintToleranceCause(pod, reasons, nil)
			if cordonCause, pointer := nvsentinelCordonCause(pod, nodeReasons, nodes); cordonCause != "" {
				if strings.Contains(taintCause, pointer) {
					pointer = ""
				}
				taintCause = strings.TrimSpace(taintCause + " " + cordonCause + pointer)
			}
			// The scheduler diagnosis as each caller can be told it. Node labels
			// and taints, and where a PersistentVolume attaches, come from
			// cluster-scoped objects the Pod's own verdict doesn't name.
			schedulerDiagnosis := func(nodeCause, podCause string) *issuesapi.DegradedFinding {
				form := func(nodes []NodeFacts, vol *volumePlacement, cause string) *issuesapi.DegradedFinding {
					visibleReasons := reasons
					if nodes != nil {
						visibleReasons = nodeReasons
					}
					message, action := diagnoseParsedUnschedulable(pod, cond.Message, total, visibleReasons, nodes, nodes != nil && nodesLoaded, vol)
					return &issuesapi.DegradedFinding{Message: message, Cause: cause, Action: action, KeepSubjectOnset: true}
				}
				unplaced := vol.withoutPersistentVolume()
				podOnly, withNodes := form(nil, unplaced, podCause), form(nodes, unplaced, nodeCause)
				nodeDerived := withNodes.Message != podOnly.Message || withNodes.Action != podOnly.Action || nodeCause != podCause
				volumeDerived := vol != nil && len(vol.terms) > 0
				told := podOnly
				if volumeDerived {
					withVolume := form(nil, vol, podCause)
					withVolume.RequiredReads, withVolume.Degraded = listPersistentVolumesRead, told
					told = withVolume
				}
				if nodeDerived {
					withNodes.RequiredReads, withNodes.Degraded = listNodesRead, told
					told = withNodes
				}
				if nodeDerived && volumeDerived {
					withBoth := form(nodes, vol, nodeCause)
					withBoth.RequiredReads, withBoth.Degraded = slices.Concat(listNodesRead, listPersistentVolumesRead), told
					told = withBoth
				}
				if gpuHolder != nil && vol == nil {
					holderCause := gpuHolder.cause()
					if nodeCause != "" {
						holderCause = strings.TrimSpace(holderCause + " " + nodeCause)
					}
					holderAction := gpuHolder.action()
					if keep := quarantineKeepAdvice(pod, nodeReasons, nodes); keep != "" {
						holderAction = strings.TrimSpace(holderAction + " " + keep)
					}
					withHolder := &issuesapi.DegradedFinding{
						Message:          told.Message,
						Cause:            holderCause,
						Action:           holderAction,
						KeepSubjectOnset: true,
						RequiredReads:    gpuHolder.requiredReads(pod.Namespace),
						Degraded:         told,
					}
					told = withHolder
				}
				return told
			}
			told := schedulerDiagnosis(taintCause, podTaintCause)
			detection := Detection{
				Kind:                       "Pod",
				Namespace:                  pod.Namespace,
				Name:                       pod.Name,
				Severity:                   schedulingSeverity(dur),
				Reason:                     "Unschedulable",
				Action:                     told.Action,
				Message:                    told.Message,
				Cause:                      told.Cause,
				Age:                        timeutil.FormatAgeShort(ageDur),
				AgeSeconds:                 int64(ageDur.Seconds()),
				ResourceCreatedAt:          pod.CreationTimestamp.Time,
				OwnerGroup:                 ownerGroup,
				OwnerKind:                  ownerKind,
				OwnerName:                  ownerName,
				CapacityRelevant:           podRequiresKarpenterNodePool(pod),
				CapacityRelevantCorrelated: podEvaluatedAgainstKarpenterPools(pod, pools),
			}
			// Degraded starts at this row's own form, and is set even without
			// reads: a workload row takes every member's reads but only its
			// representative's forms, so a caller missing just another member's
			// read must find all of this one there.
			detection.RequiredReads, detection.Degraded = told.RequiredReads, told
			// withoutKarpenter is the scheduler diagnosis for a caller who can't
			// make a Karpenter diagnosis's reads.
			withoutKarpenter := func(cause string) *issuesapi.DegradedFinding {
				first := schedulerDiagnosis(cause, cause)
				for d := first; d != nil; d = d.Degraded {
					d.ClearRawMessage = true
				}
				return first
			}
			if freshNodes != nil && vol == nil && selectorBlockerCandidate(pod, total, reasons) {
				detection.SchedulingBlocker = missingNodeSelectorBlocker(pod.Spec.NodeSelector, total, freshNodes())
				if detection.SchedulingBlocker != nil {
					detection.SchedulingPodUID = string(pod.UID)
				}
			}
			if karpenterProv != nil {
				kMsg, kCause, kAction := formatKarpenterProvisioningDiagnosis(karpenterProv, total)
				detection.Message = kMsg
				detection.RawMessage = strings.TrimSpace(cond.Message)
				detection.Cause = kCause
				detection.Action = kAction
				detection.KarpenterPoolProvisioning = karpenterProv
				detection.SuppressSchedulingBlockerWhenVerified = true
				detection.RequiredReads = karpenterProvisioningRequiredReads(karpenterProv)
				detection.Degraded = withoutKarpenter(podTaintCause)
			} else if karpenterPinned != nil {
				kMsg, kCause, kAction := formatKarpenterPinnedPoolDiagnosis(karpenterPinned, total)
				detection.Message = kMsg
				detection.RawMessage = strings.TrimSpace(cond.Message)
				detection.Cause = kCause
				detection.Action = kAction
				detection.KarpenterPinnedPool = karpenterPinned
				detection.SuppressSchedulingBlockerWhenVerified = true
				detection.RequiredReads = karpenterPinnedPoolRequiredReads(karpenterPinnedCheckedNodes)
				detection.Degraded = withoutKarpenter("")
			}
			setDetectionOnset(&detection, now, cond.LastTransitionTime.Time)
			problems = append(problems, detection)
		}
	}
	return problems
}

var (
	listNodesRead             = []issuesapi.EvidenceRead{{Resource: "nodes", Verb: "list"}}
	listPersistentVolumesRead = []issuesapi.EvidenceRead{{Resource: "persistentvolumes", Verb: "list"}}
)

func selectorBlockerCandidate(pod *corev1.Pod, total int, reasons []SchedulingReason) bool {
	if total <= 0 || len(pod.Spec.NodeSelector) == 0 || !usesDefaultScheduler(pod) || hasLaterFilterReason(reasons) {
		return false
	}
	selectorMismatch := false
	for _, reason := range reasons {
		switch reason.Class {
		case SchedVolumeBinding, SchedVolumeNodeAffinity, SchedVolumeCount, SchedOther:
			return false
		case SchedNodeAffinitySelector:
			selectorMismatch = selectorMismatch || reason.NodeCount > 0
		}
	}
	return selectorMismatch
}

func missingNodeSelectorBlocker(selector map[string]string, total int, nodes []NodeFacts) *issuesapi.SchedulingBlocker {
	if len(nodes) == 0 || len(nodes) != total {
		return nil
	}
	var blocker *issuesapi.SchedulingBlocker
	for key, value := range selector {
		if countNodesWithLabel(nodes, key, value) > 0 {
			continue
		}
		if blocker != nil {
			return nil
		}
		blocker = &issuesapi.SchedulingBlocker{Kind: issuesapi.MissingNodeSelectorBlocker, Key: key, Value: value}
	}
	return blocker
}

func ReadSchedulingNodeFacts(ctx context.Context) ([]NodeFacts, readreason.Code) {
	config := ConfigFromContext(ctx)
	if config == nil {
		return nil, readreason.ClusterDisconnected
	}
	client, err := metadata.NewForConfig(config)
	if err != nil {
		return nil, readreason.ReadError
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	nodes, err := client.Resource(corev1.SchemeGroupVersion.WithResource("nodes")).List(ctx, metav1.ListOptions{Limit: 5000})
	if err != nil {
		if status, ok := err.(apierrors.APIStatus); ok && status.Status().Reason == metav1.StatusReasonForbidden {
			if pkgauth.UserFromContext(ctx) == nil || strings.Contains(status.Status().Message, "cannot impersonate") {
				return nil, readreason.RadarForbidden
			}
			return nil, readreason.UserForbidden
		}
		return nil, readreason.ReadError
	}
	if nodes.Continue != "" {
		return nil, readreason.ListTooLarge
	}
	facts := make([]NodeFacts, 0, len(nodes.Items))
	for _, node := range nodes.Items {
		facts = append(facts, NodeFacts{Name: node.Name, Labels: node.Labels})
	}
	return facts, ""
}

func podScheduledCondition(pod *corev1.Pod) *corev1.PodCondition {
	return podCondition(pod, corev1.PodScheduled)
}

func podCondition(pod *corev1.Pod, condType corev1.PodConditionType) *corev1.PodCondition {
	for i := range pod.Status.Conditions {
		if pod.Status.Conditions[i].Type == condType {
			return &pod.Status.Conditions[i]
		}
	}
	return nil
}

// schedulingSeverity ramps with how long the pod has been unschedulable: a
// momentary miss right after creation is usually transient; one stuck for
// many minutes is a real, operator-actionable failure.
func schedulingSeverity(d time.Duration) string {
	switch {
	case d >= 10*time.Minute:
		return "critical"
	case d >= 2*time.Minute:
		return "high"
	default:
		return "medium"
	}
}

// genericUnschedulableAction is the fallback next step when no reason class is
// confidently actionable (Other / unparseable verdict).
const genericUnschedulableAction = "Use the scheduler message to decide: free or add capacity, or fix the pod's nodeSelector / affinity / tolerations so it matches an available node."

// unknownTaintAction is the advice when the scheduler names no taint and no
// node says which one it is: it may be a health monitor's quarantine.
const unknownTaintAction = "Radar can't tell which taint blocks this Pod. Ask someone who can see the nodes what it's for before adding a toleration: some taints mark a faulty node."

// diagnoseUnschedulable parses the scheduler verdict ONCE and returns both the
// operator-facing message and a targeted next-step action, so the two can't be
// derived from different parses. Pure over its inputs.
func diagnoseUnschedulable(pod *corev1.Pod, schedMsg string, nodes []NodeFacts) (message, action string) {
	total, reasons := parseSchedulerMessage(schedMsg)
	return diagnoseParsedUnschedulable(pod, schedMsg, total, reasons, nodes, true, nil)
}

// diagnoseParsedUnschedulable renders an already-parsed verdict. vol, when
// set, names the PersistentVolume pinning the pod ahead of the scheduler
// summary, and a rollout deadlock replaces the per-class action.
func diagnoseParsedUnschedulable(pod *corev1.Pod, schedMsg string, total int, reasons []SchedulingReason, nodes []NodeFacts, nodesLoaded bool, vol *volumePlacement) (message, action string) {
	sc := schedulingContext{defaultOrder: usesDefaultScheduler(pod), noNodes: len(nodes) == 0}
	message, sc.selectorUnsatisfiable = renderUnschedulableMessage(pod, schedMsg, total, reasons, nodes, sc)
	action = quarantineAction(pod, reasons, nodes, nodesLoaded, sc)
	if action == "" {
		action = unschedulableAction(reasons, sc)
	}
	if action == "" {
		action = genericUnschedulableAction
	}
	if vol != nil {
		message = vol.lead() + "; " + message
		if vol.holderPod != "" {
			action = vol.deadlockAction()
		}
	}
	return message, action
}

// describeUnschedulable builds the operator-facing message: lead with the
// resolved offending constraint (the value the bare scheduler verdict hides)
// when we can name it, then summarize the scheduler's per-predicate counts.
func describeUnschedulable(pod *corev1.Pod, schedMsg string, nodes []NodeFacts) string {
	msg, _ := diagnoseUnschedulable(pod, schedMsg, nodes)
	return msg
}

// schedulingContext is what the advice may assume about a verdict.
type schedulingContext struct {
	// defaultOrder: the pod uses kube-scheduler, whose default filters check
	// NodeAffinity before resource fit, ports, volumes and inter-pod rules.
	// Other schedulers, such as Volcano, check resources first.
	defaultOrder bool
	// selectorUnsatisfiable: no node carries a label the pod requires.
	selectorUnsatisfiable bool
	// noNodes: nothing about the nodes may be used, so a taint the verdict
	// doesn't name stays unknown.
	noNodes bool
	// taintKeys, when set, are the taints an unnamed verdict stands for.
	taintKeys []string
	// recoverNodes, when set, are the only nodes a cordon or not-ready verdict
	// may be acted on for; a quarantine holds the others.
	recoverNodes []string
}

func hasLaterFilterReason(reasons []SchedulingReason) bool {
	for _, r := range reasons {
		if r.NodeCount > 0 && schedAfterNodeAffinity[r.Class] {
			return true
		}
	}
	return false
}

// kube-scheduler profiles that keep the default filter order: GKE's
// optimize-utilization profile renames the scheduler but only changes scoring.
var defaultOrderSchedulers = map[string]bool{
	"":                                      true,
	corev1.DefaultSchedulerName:             true,
	"gke.io/optimize-utilization-scheduler": true,
}

func usesDefaultScheduler(pod *corev1.Pod) bool {
	return pod == nil || defaultOrderSchedulers[pod.Spec.SchedulerName]
}

// renderUnschedulableMessage also reports whether it resolved the selector as
// unsatisfiable, so the advice agrees with the message.
func renderUnschedulableMessage(pod *corev1.Pod, schedMsg string, total int, reasons []SchedulingReason, nodes []NodeFacts, sc schedulingContext) (string, bool) {
	var parts []string
	resolvedAffinity := false
	for _, r := range reasons {
		// Without node facts every label looks missing; and under kube-scheduler's
		// order a count from a later filter proves some node matched the selector,
		// which outweighs Radar's own view of the nodes.
		if r.Class == SchedNodeAffinitySelector && len(nodes) > 0 && !(sc.defaultOrder && hasLaterFilterReason(reasons)) {
			if resolved := resolveUnsatisfiableNodeSelector(extractPodPlacement(pod), nodes); len(resolved) > 0 {
				parts = append(parts, resolved...)
				resolvedAffinity = true
			}
			break
		}
	}
	if summary := summarizeReasons(reasons, resolvedAffinity, sc.defaultOrder); summary != "" {
		parts = append(parts, summary)
	}
	if len(parts) == 0 {
		if total > 0 {
			return fmt.Sprintf("Pod is unschedulable (0/%d nodes available)", total), resolvedAffinity
		}
		if schedulerMessageOnlyIgnoredNoise(schedMsg) {
			return "Pod is unschedulable", resolvedAffinity
		}
		if msg := strings.TrimSpace(schedMsg); msg != "" {
			return msg, resolvedAffinity
		}
		return "Pod is unschedulable", resolvedAffinity
	}
	msg := strings.Join(parts, "; ")
	if total > 0 {
		msg = fmt.Sprintf("%s (0/%d nodes available)", msg, total)
	}
	return msg, resolvedAffinity
}

func schedulerMessageOnlyIgnoredNoise(msg string) bool {
	msg = strings.TrimSpace(msg)
	if msg == "" {
		return false
	}
	if before, _, ok := strings.Cut(msg, ". preemption:"); ok {
		msg = before
	} else if before, _, ok := strings.Cut(msg, " preemption:"); ok {
		msg = before
	}
	if _, rest, ok := strings.Cut(msg, ":"); ok {
		msg = rest
	}
	msg = strings.TrimRight(strings.TrimSpace(msg), ".")
	if msg == "" {
		return false
	}

	sawIgnored := false
	for clause := range strings.SplitSeq(msg, ", ") {
		clause = normalizeSchedulerClause(clause)
		if clause == "" {
			continue
		}
		if !isIgnoredSchedulerClause(clause) {
			return false
		}
		sawIgnored = true
	}
	return sawIgnored
}

func isIgnoredSchedulerClause(clause string) bool {
	return scheduling.IsIgnoredClause(clause)
}

// unschedulableAction turns the parsed scheduler reasons into a concrete next
// step. Leads with the dominant reason (the one that rejected the most nodes —
// "start here"), but when more than one class blocks placement it says so rather
// than implying the single fix is sufficient. Returns "" when nothing is
// confidently actionable so the caller can fall back to the generic action.
func unschedulableAction(reasons []SchedulingReason, sc schedulingContext) string {
	// One constraint per class and resource: "Insufficient cpu" and
	// "Insufficient memory" are two things to fix.
	type constraint struct {
		class    SchedReasonClass
		resource string
	}
	distinct := map[constraint]bool{}
	matchingNodes := map[constraint]bool{}
	selector, unclassified := false, false
	for _, r := range reasons {
		distinct[constraint{r.Class, r.Resource}] = true
		selector = selector || r.Class == SchedNodeAffinitySelector
		unclassified = unclassified || (r.Class == SchedOther && r.NodeCount > 0)
		if schedAfterNodeAffinity[r.Class] {
			matchingNodes[constraint{r.Class, r.Resource}] = true
		}
	}
	moreThan := func(n int, base string) string {
		if len(distinct) > n {
			base += " More than one constraint blocks scheduling — the message lists them all."
		}
		return base
	}
	if selector && sc.selectorUnsatisfiable {
		return moreThan(1, actionForSchedClass(SchedulingReason{Class: SchedNodeAffinitySelector}, sc))
	}
	if selector && sc.defaultOrder {
		// The selector excluded some nodes and the rest failed a later filter:
		// that filter is the blocker on the nodes the pod actually targets.
		if base := dominantAction(reasons, sc, func(r SchedulingReason) bool { return schedAfterNodeAffinity[r.Class] }); base != "" {
			const matching = "The nodes that match the pod's nodeSelector/affinity"
			if rest, ok := strings.CutPrefix(base, "Candidate nodes "); ok {
				base = matching + " " + rest
			} else {
				base = matching + " can't take it. " + base
			}
			// Only constraints on the matching nodes count here: a taint was checked
			// before the selector and may sit on nodes the pod doesn't target.
			if len(matchingNodes) > 1 {
				base += " More than one constraint blocks scheduling — the message lists them all."
			}
			return base
		}
		// Nodes rejected before the selector check (a taint, a cordon) were
		// never matched against it, so they may be the pod's targets. A clause
		// Radar can't classify (such as a DRA claim failure) could be the real
		// blocker on the matching nodes, so it gets the general advice instead.
		if unclassified {
			return ""
		}
		if early := dominantReason(reasons, sc, func(r SchedulingReason) bool {
			return !schedAfterNodeAffinity[r.Class] && r.Class != SchedNodeAffinitySelector
		}); early != nil {
			return moreThan(2, "Some nodes were rejected before the nodeSelector/affinity check. If they're the pod's target nodes, "+targetNodesAction(*early, sc)+" Otherwise, "+lowerFirst(actionForSchedClass(SchedulingReason{Class: SchedNodeAffinitySelector}, sc)))
		}
	}
	base := dominantAction(reasons, sc, func(SchedulingReason) bool { return true })
	if base == "" {
		return ""
	}
	return moreThan(1, base)
}

func lowerFirst(s string) string {
	if s == "" {
		return s
	}
	return strings.ToLower(s[:1]) + s[1:]
}

// schedAfterNodeAffinity holds the classes whose kube-scheduler filters run
// after NodeAffinity in the default plugin order. A node is counted under the
// first filter it fails, so a node counted under one of these passed the pod's
// nodeSelector/affinity. Taint and unschedulable checks run before NodeAffinity,
// so their nodes may not match the selector at all.
var schedAfterNodeAffinity = map[SchedReasonClass]bool{
	SchedNoPorts:              true,
	SchedInsufficientResource: true,
	SchedVolumeCount:          true,
	SchedVolumeBinding:        true,
	SchedVolumeNodeAffinity:   true,
	SchedTopologySpread:       true,
	SchedPodAffinity:          true,
	SchedPodAntiAffinity:      true,
}

// dominantReason is dominantAction's reason, for callers that word it themselves.
func dominantReason(reasons []SchedulingReason, sc schedulingContext, eligible func(SchedulingReason) bool) *SchedulingReason {
	var best *SchedulingReason
	for i, r := range reasons {
		if eligible(r) && actionForSchedClass(r, sc) != "" && (best == nil || r.NodeCount > best.NodeCount) {
			best = &reasons[i]
		}
	}
	return best
}

// targetNodesAction words an earlier-filter blocker for nodes that may be the
// pod's targets.
func targetNodesAction(r SchedulingReason, sc schedulingContext) string {
	if r.Class == SchedNodeUnschedulable && len(sc.recoverNodes) == 0 {
		return "they're cordoned, not ready, or reserved by a taint — uncordon or recover one, or tolerate the reservation taint."
	}
	action := actionForSchedClass(r, sc)
	if action == unknownTaintAction {
		return action
	}
	return lowerFirst(action)
}

// dominantAction returns the action of the eligible reason that rejected the
// most nodes and is actionable. Picking the highest NodeCount overall would fall
// back to generic when an unparsed (SchedOther) clause rejects the most nodes,
// even though a smaller, actionable clause (e.g. VolumeBinding) is present.
func dominantAction(reasons []SchedulingReason, sc schedulingContext, eligible func(SchedulingReason) bool) string {
	base := ""
	bestCount := -1
	for _, r := range reasons {
		if !eligible(r) {
			continue
		}
		if a := actionForSchedClass(r, sc); a != "" && r.NodeCount > bestCount {
			base, bestCount = a, r.NodeCount
		}
	}
	return base
}

// actionForSchedClass maps one reason class to its targeted next step. Text is
// deliberately non-absolute (the verdict counts a candidate set, not provably
// every node) and class-accurate (max-pods isn't fixed by lowering CPU; node-
// role taints aren't broken nodes; volume binding ≠ volume node-affinity).
func actionForSchedClass(r SchedulingReason, sc schedulingContext) string {
	switch r.Class {
	case SchedInsufficientResource:
		switch {
		case r.Resource == "pods":
			return "Candidate nodes have hit their max-pods limit — add nodes (or raise the kubelet's max-pods), or pack fewer pods per node."
		case r.Resource != "":
			return fmt.Sprintf("Candidate nodes don't have enough %s — lower the pod's %s request, free capacity, or add nodes.", r.Resource, r.Resource)
		default:
			return "Candidate nodes don't have enough capacity — lower the pod's requests, free capacity, or add nodes."
		}
	case SchedUntoleratedTaint:
		keys := sc.taintKeys
		if r.TaintKey != "" {
			keys = []string{r.TaintKey}
		}
		switch {
		case len(keys) == 1:
			return fmt.Sprintf("Add a toleration for taint %q, or remove it from the target nodes.", keys[0])
		case len(keys) > 1:
			return fmt.Sprintf("Add a toleration for the blocking taint(s) %s, or remove them from the target nodes.", quotedList(keys))
		case sc.noNodes:
			return unknownTaintAction
		}
		return "Add a toleration for the blocking taint(s), or remove them from the target nodes."
	case SchedNodeAffinitySelector:
		return "No node matches the pod's nodeSelector/affinity — relax it, or label (or add) a matching node."
	case SchedPodAffinity:
		return "The pod-affinity rule can't be satisfied — make sure matching pods run in the required topology, or relax the rule."
	case SchedPodAntiAffinity:
		return "The pod-anti-affinity rule can't be satisfied — relax it, or add nodes in the required topology."
	case SchedTopologySpread:
		return "The topology-spread constraint can't be satisfied — relax it, or add capacity in the under-filled topology."
	case SchedVolumeBinding:
		return "The pod's volume can't be provisioned or bound — check the PVC, its StorageClass/provisioner, and storage quota."
	case SchedVolumeNodeAffinity:
		return "The pod's PersistentVolume can only attach on nodes matching its nodeAffinity or zone labels (one zone, or one node for a local volume), and none of those nodes can take the pod — check the PV's nodeAffinity and zone labels, then free room on a matching node (or add one, for a zonal volume), or move the data to a volume that can attach elsewhere."
	case SchedVolumeCount:
		return "Candidate nodes have hit their volume-attachment limit — attach fewer volumes per node, or add nodes."
	case SchedNoPorts:
		return "The requested hostPort is taken on every candidate node — change the port, or free it."
	case SchedNodeUnschedulable:
		switch len(sc.recoverNodes) {
		case 0:
		case 1:
			return fmt.Sprintf("Node %s is cordoned or not ready — uncordon or recover it.", sc.recoverNodes[0])
		default:
			return fmt.Sprintf("Node %s are cordoned or not ready — uncordon or recover one.", nodeNames(sc.recoverNodes))
		}
		return "Candidate nodes are unavailable (cordoned, not-ready, or reserved by a taint) — uncordon/recover a node, or tolerate the reservation taint."
	}
	return ""
}

// taintToleranceCause answers, for each taint the scheduler says blocks the
// Pod, what the Pod's own tolerations say about it: "Blocking taint
// nvidia.com/gpu=present:NoSchedule. This Pod has no toleration for it."
// Older schedulers name the taint's key and value; newer ones say only
// "untolerated taint(s)", so the taints come from the nodes the Pod targets
// (its nodeSelector and required node affinity). The effect comes from those
// nodes, and is left out when they disagree or none is known. A taint the Pod
// already tolerates on every target node carrying it, that target nodes carry
// only as PreferNoSchedule, or that no target node carries (the scheduler
// checks taints before node affinity), gets no sentence. A quarantine taint
// says what it marks instead, and comes first.
func taintToleranceCause(pod *corev1.Pod, reasons []SchedulingReason, nodes []NodeFacts) string {
	if !slices.ContainsFunc(reasons, func(r SchedulingReason) bool { return r.Class == SchedUntoleratedTaint }) {
		return ""
	}
	type taintID struct{ key, value string }
	untolerated := map[taintID]map[corev1.TaintEffect]bool{}
	var derived []taintID
	targets := placementNodes(pod, nodes)
	for _, n := range targets {
		for _, t := range n.Taints {
			id := taintID{t.Key, t.Value}
			effects, ok := untolerated[id]
			if !ok {
				effects = map[corev1.TaintEffect]bool{}
				untolerated[id] = effects
			}
			if (t.Effect != corev1.TaintEffectNoSchedule && t.Effect != corev1.TaintEffectNoExecute) || tolerates(pod.Spec.Tolerations, t) {
				continue
			}
			if !isNodeLifecycleTaint(t.Key) && len(effects) == 0 {
				derived = append(derived, id)
			}
			effects[t.Effect] = true
		}
	}
	sort.Slice(derived, func(i, j int) bool {
		if derived[i].key != derived[j].key {
			return derived[i].key < derived[j].key
		}
		return derived[i].value < derived[j].value
	})

	var blocking []corev1.Taint
	seen := map[taintID]bool{}
	add := func(id taintID) {
		if !seen[id] {
			seen[id] = true
			blocking = append(blocking, corev1.Taint{Key: id.key, Value: id.value})
		}
	}
	for _, r := range reasons {
		if r.Class != SchedUntoleratedTaint {
			continue
		}
		if r.TaintKey != "" {
			add(taintID{r.TaintKey, r.TaintValue})
			continue
		}
		for _, id := range derived {
			add(id)
		}
	}

	var quarantined, sentences []string
	for _, taint := range blocking {
		effects, carried := untolerated[taintID{taint.Key, taint.Value}]
		if (carried && len(effects) == 0) || (!carried && len(nodes) > 0) {
			continue
		}
		if len(effects) == 1 {
			for e := range effects {
				taint.Effect = e
			}
		}
		var sameKey []corev1.Toleration
		wildcard := false
		for _, t := range pod.Spec.Tolerations {
			switch {
			case t.Key == taint.Key:
				sameKey = append(sameKey, t)
			case t.Key == "" && t.Operator == corev1.TolerationOpExists:
				wildcard = true
			}
		}
		name := taint.Key
		if taint.Value != "" {
			name += "=" + taint.Value
		}
		if taint.Effect != "" {
			name += ":" + string(taint.Effect)
		}
		if marks := quarantineMarks(taint.Key, taint.Value, targets); marks != "" {
			quarantined = append(quarantined, fmt.Sprintf("Blocking taint %s marks a node %s. It isn't a valid target for a regular workload.%s",
				name, marks, faultIssuePointer(heldByTaint(taint, targets))))
			continue
		}
		lead := "Blocking taint " + name + "."
		switch {
		case len(effects) == 0 && (wildcard || len(sameKey) > 0):
			// Without a node's taint, whether these tolerations match can't be told.
			continue
		case len(sameKey) == 0:
			sentences = append(sentences, lead+" This Pod has no toleration for it.")
		default:
			described := make([]string, 0, len(sameKey))
			for _, t := range sameKey {
				described = append(described, describeToleration(t))
			}
			sentences = append(sentences, fmt.Sprintf("%s This Pod's toleration for %s doesn't match it (%s).", lead, taint.Key, strings.Join(described, "; ")))
		}
	}
	sentences = append(quarantined, sentences...)
	if len(sentences) > maxBlockingTaintSentences {
		sentences = append(sentences[:maxBlockingTaintSentences], fmt.Sprintf("%d more blocking taints.", len(sentences)-maxBlockingTaintSentences))
	}
	return strings.Join(sentences, " ")
}

const maxBlockingTaintSentences = 3

// placementNodes keeps the nodes matching the Pod's nodeSelector and required
// node affinity: taints on nodes the Pod doesn't target don't block it.
func placementNodes(pod *corev1.Pod, nodes []NodeFacts) []NodeFacts {
	required := nodeaffinity.GetRequiredNodeAffinity(pod)
	var out []NodeFacts
	for _, n := range nodes {
		if ok, _ := required.Match(&corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: n.Name, Labels: n.Labels}}); ok {
			out = append(out, n)
		}
	}
	return out
}

// tolerates is the scheduler's toleration match. Lt/Gt are evaluated as if
// their feature gate were on: when it is off they never tolerate, so the
// cause only stays quiet about a taint the scheduler still rejects.
func tolerates(tolerations []corev1.Toleration, taint corev1.Taint) bool {
	for i := range tolerations {
		if tolerations[i].ToleratesTaint(klog.Background(), &taint, true) {
			return true
		}
	}
	return false
}

func describeToleration(t corev1.Toleration) string {
	op := t.Operator
	if op == "" {
		op = corev1.TolerationOpEqual
	}
	parts := []string{"operator " + string(op)}
	if op != corev1.TolerationOpExists {
		parts = append(parts, fmt.Sprintf("value %q", t.Value))
	}
	if t.Effect == "" {
		parts = append(parts, "any effect")
	} else {
		parts = append(parts, "effect "+string(t.Effect))
	}
	return strings.Join(parts, ", ")
}

// summarizeReasons renders the parsed predicate counts into a compact phrase.
// When skipAffinity is set, the generic node-affinity/selector clause is
// omitted because describeUnschedulable already emitted the resolved label.
//
// Clauses are ordered by how many nodes each rejected, descending — the
// scheduler emits them in an arbitrary predicate order, so leading with the
// widest-blast-radius constraint surfaces the dominant reason first ("2 node(s)
// untolerated taint" before "1 node(s) insufficient cpu") instead of whichever
// predicate the scheduler happened to list first. Stable, so equal counts keep
// the scheduler's order; count-0 whole-message clauses (e.g. unbound PVC) sink
// to the end.
//
// One exception, for kube-scheduler's default filter order: when the selector
// excluded some nodes, the clauses from filters after the selector check (see
// schedAfterNodeAffinity) lead, because they describe the nodes the pod
// targets. The selector mismatch is usually the pod's intent, not the problem.
func summarizeReasons(reasons []SchedulingReason, skipAffinity, defaultOrder bool) string {
	ordered := make([]SchedulingReason, len(reasons))
	copy(ordered, reasons)
	selector := false
	for _, r := range reasons {
		selector = selector || r.Class == SchedNodeAffinitySelector
	}
	targets := func(r SchedulingReason) bool {
		return defaultOrder && selector && !skipAffinity && r.NodeCount > 0 && schedAfterNodeAffinity[r.Class]
	}
	sort.SliceStable(ordered, func(i, j int) bool {
		if ti, tj := targets(ordered[i]), targets(ordered[j]); ti != tj {
			return ti
		}
		return ordered[i].NodeCount > ordered[j].NodeCount
	})

	var parts []string
	for _, r := range ordered {
		switch r.Class {
		case SchedInsufficientResource:
			res := r.Resource
			if res == "" {
				res = "resources"
			}
			parts = append(parts, fmt.Sprintf("%s insufficient %s", nodesPhrase(r.NodeCount), res))
		case SchedUntoleratedTaint:
			t := r.TaintKey
			if r.TaintValue != "" {
				t += "=" + r.TaintValue
			}
			parts = append(parts, fmt.Sprintf("%s untolerated taint %s", nodesPhrase(r.NodeCount), t))
		case SchedNodeAffinitySelector:
			if skipAffinity {
				continue
			}
			parts = append(parts, fmt.Sprintf("%s node affinity/selector mismatch", nodesPhrase(r.NodeCount)))
		case SchedPodAffinity:
			parts = append(parts, fmt.Sprintf("%s pod affinity unmet", nodesPhrase(r.NodeCount)))
		case SchedPodAntiAffinity:
			parts = append(parts, fmt.Sprintf("%s pod anti-affinity conflict", nodesPhrase(r.NodeCount)))
		case SchedTopologySpread:
			parts = append(parts, fmt.Sprintf("%s topology-spread unmet", nodesPhrase(r.NodeCount)))
		case SchedVolumeNodeAffinity:
			parts = append(parts, fmt.Sprintf("%s volume node-affinity conflict", nodesPhrase(r.NodeCount)))
		case SchedVolumeBinding:
			parts = append(parts, "unbound PersistentVolumeClaim")
		case SchedVolumeCount:
			parts = append(parts, fmt.Sprintf("%s at max volume count", nodesPhrase(r.NodeCount)))
		case SchedNoPorts:
			parts = append(parts, fmt.Sprintf("%s no free host ports", nodesPhrase(r.NodeCount)))
		case SchedNodeUnschedulable:
			parts = append(parts, fmt.Sprintf("%s cordoned/not-ready", nodesPhrase(r.NodeCount)))
		default:
			if r.Raw != "" {
				parts = append(parts, r.Raw)
			}
		}
	}
	return strings.Join(nonEmptySchedulerSummaryParts(parts), ", ")
}

func nodesPhrase(n int) string {
	if n <= 0 {
		return "node(s)"
	}
	return fmt.Sprintf("%d node(s)", n)
}

func nonEmptySchedulerSummaryParts(parts []string) []string {
	out := parts[:0]
	for _, part := range parts {
		part = normalizeSchedulerClause(part)
		if part != "" {
			out = append(out, part)
		}
	}
	return out
}

// karpenterDemandPoolInputs loads NodePools (+ their NodeClass readiness and
// largest observed member capacity) for demand correlation. Fail-closed by
// construction: any gap — Karpenter absent, cache unsynced, class unresolved —
// yields inputs that evaluate unknown, never declared-compatible, so the
// capacity link cannot fire on uncertainty.
func karpenterDemandPoolInputs(cache *ResourceCache) []capacitymodel.DemandPoolInput {
	conn := cache.connection()
	discovery := conn.Discovery()
	dynamicCache := conn.DynamicResourceCache()
	if discovery == nil || dynamicCache == nil {
		return nil
	}
	poolGVR, found := discovery.GetGVRWithGroup(karpenter.NodePoolKind, karpenter.Group)
	if !found || !dynamicCache.IsSynced(poolGVR) {
		return nil
	}
	pools, err := dynamicCache.List(poolGVR, "")
	if err != nil || len(pools) == 0 {
		return nil
	}
	var claims []*unstructured.Unstructured
	if claimGVR, ok := discovery.GetGVRWithGroup(karpenter.NodeClaimKind, karpenter.Group); ok && dynamicCache.IsSynced(claimGVR) {
		claims, _ = dynamicCache.List(claimGVR, "")
	}
	var nodes []*corev1.Node
	if nodeLister := cache.Nodes(); nodeLister != nil {
		nodes, _ = nodeLister.List(labels.Everything())
	}
	shapesByPool := capacitymodel.ObservedMemberShapesByPool(nodes, claims)

	classListsByGVR := map[schema.GroupVersionResource][]*unstructured.Unstructured{}
	classReadiness := func(pool *unstructured.Unstructured) *bool {
		ref, ok := karpenter.NodeClassRefForNodePool(pool)
		if !ok {
			return nil
		}
		classGVR, ok := discovery.GetGVRWithGroup(ref.Kind, ref.Group)
		if !ok || !dynamicCache.IsSynced(classGVR) {
			return nil
		}
		classes, listed := classListsByGVR[classGVR]
		if !listed {
			classes, _ = dynamicCache.List(classGVR, "")
			classListsByGVR[classGVR] = classes
		}
		for _, class := range classes {
			if class != nil && class.GetName() == ref.Name {
				switch karpenter.ResourceReadiness(class) {
				case karpenter.ReadinessReady:
					ready := true
					return &ready
				case karpenter.ReadinessNotReady:
					ready := false
					return &ready
				}
				return nil
			}
		}
		return nil
	}

	inputs := make([]capacitymodel.DemandPoolInput, 0, len(pools))
	for _, pool := range pools {
		if pool == nil || pool.GetName() == "" {
			continue
		}
		inputs = append(inputs, capacitymodel.DemandPoolInput{
			NodePool:             pool,
			ProvisionedKnown:     karpenter.NodePoolStatusResources(pool) != nil,
			NodeClassReady:       classReadiness(pool),
			ObservedMemberShapes: shapesByPool[pool.GetName()],
		})
	}
	return inputs
}

// podEvaluatedAgainstKarpenterPools reports whether this pod's demand group
// was evaluated against Karpenter NodePools at all — the demand-correlated
// expansion of capacity relevance. The structural pin check stays as the other
// qualifying path. Deliberately NOT gated on a compatible result: an
// evaluated-and-rejected pod (the GPU-demand-no-pool-can-serve archetype) is
// the case where the Demand diagnosis — including its no-pool-can-take-this
// verdict — is most valuable, and filtering it out would withhold the link
// exactly when the answer is bad news.
func podEvaluatedAgainstKarpenterPools(pod *corev1.Pod, pools []capacitymodel.DemandPoolInput) bool {
	if pod == nil || len(pools) == 0 {
		return false
	}
	groups := capacitymodel.BuildDemandGroupModels(capacitymodel.DemandInput{GeneratedAt: time.Now(), Pods: []*corev1.Pod{pod}})
	return len(groups) == 1
}

// podRequiresKarpenterNodePool reports whether the pod STRUCTURALLY pins itself
// to a Karpenter NodePool — a nodeSelector on karpenter.sh/nodepool, or a
// required nodeAffinity matchExpression on that key (any operator). Read from
// the spec, never from the scheduler message, so the signal is a fact about
// what the pod asked for rather than a parse of prose.
func podRequiresKarpenterNodePool(pod *corev1.Pod) bool {
	if pod == nil {
		return false
	}
	if _, ok := pod.Spec.NodeSelector[karpenter.NodePoolLabelKey]; ok {
		return true
	}
	if pod.Spec.Affinity == nil || pod.Spec.Affinity.NodeAffinity == nil {
		return false
	}
	req := pod.Spec.Affinity.NodeAffinity.RequiredDuringSchedulingIgnoredDuringExecution
	if req == nil {
		return false
	}
	for _, term := range req.NodeSelectorTerms {
		for _, e := range term.MatchExpressions {
			if e.Key != karpenter.NodePoolLabelKey {
				continue
			}
			// Only a positive requirement means the pod wants a Karpenter
			// NodePool. NotIn / DoesNotExist ask to stay OFF one, so they must
			// not qualify the issue as capacity-relevant.
			if e.Operator == corev1.NodeSelectorOpIn ||
				e.Operator == corev1.NodeSelectorOpExists {
				return true
			}
		}
	}
	return false
}

// extractPodPlacement pulls the pod's node-targeting constraints (nodeSelector
// + required nodeAffinity matchExpressions) into the resolver's plain shape.
func extractPodPlacement(pod *corev1.Pod) PodPlacement {
	p := PodPlacement{NodeSelector: pod.Spec.NodeSelector}
	if pod.Spec.Affinity == nil || pod.Spec.Affinity.NodeAffinity == nil {
		return p
	}
	req := pod.Spec.Affinity.NodeAffinity.RequiredDuringSchedulingIgnoredDuringExecution
	if req == nil {
		return p
	}
	for _, term := range req.NodeSelectorTerms {
		var t NodeSelectorTermFacts
		for _, e := range term.MatchExpressions {
			t.Expressions = append(t.Expressions, MatchExpr{
				Key:      e.Key,
				Operator: string(e.Operator),
				Values:   e.Values,
			})
		}
		if len(t.Expressions) > 0 {
			p.RequiredNodeAffinity = append(p.RequiredNodeAffinity, t)
		}
	}
	return p
}

// schedulingNodeFacts snapshots the node cache into the resolver's plain
// NodeFacts shape (labels + taints + cordon state).
func schedulingNodeFacts(cache *ResourceCache) []NodeFacts {
	lister := cache.Nodes()
	if lister == nil {
		return nil
	}
	nodeList, _ := lister.List(labels.Everything())
	facts := make([]NodeFacts, 0, len(nodeList))
	for _, n := range nodeList {
		facts = append(facts, NodeFacts{
			Name: n.Name, Labels: n.Labels, Taints: n.Spec.Taints,
			NVSentinelTaints: health.NVSentinelQuarantineTaints(n),
			Cordoned:         n.Spec.Unschedulable, NVSentinelCordoned: health.NVSentinelCordoned(n),
			Faulted: len(health.NodeFaults(n)) > 0,
		})
	}
	return facts
}

// ---- Admission-layer detection ------------------------------------------
//
// The layer where NO pod is ever created: the controller's pod template is
// rejected at admission, so there's no Pod to inspect — the Deployment just
// sits at "Progressing". Detected reactively from controller FailedCreate
// events naming the workload blocked right now (exceeded quota / LimitRange /
// PodSecurity / webhook). Proactive "quota near/at limit" is deliberately NOT
// surfaced here — a saturated quota is namespace capacity context, not a live
// failure, and belongs in the Namespace quota view, not the issue stream.

// admissionFailureWindow bounds how recently a FailedCreate must have fired
// to count as "still happening" — a stuck controller re-emits continuously,
// so a fresh LastTimestamp means the failure is active.
const admissionFailureWindow = 30 * time.Minute

// admissionBlockedPrefix leads every admission detection's message.
const admissionBlockedPrefix = "pod creation blocked: "

// DetectAdmissionProblems flags pod-template rejections at admission time.
// namespace="" scans all namespaces.
func DetectAdmissionProblems(cache *ResourceCache, namespace string) []Detection {
	if cache == nil {
		return nil
	}
	return detectAdmissionFailures(cache, namespace)
}

func detectAdmissionFailures(cache *ResourceCache, namespace string) []Detection {
	if cache.Events() == nil {
		return detectAdmissionConditionProblems(cache, namespace, map[string]bool{})
	}
	events, _ := cache.FilterEvents(namespace, func(ev k8score.EventView) bool {
		return ev.Reason() == "FailedCreate"
	})

	now := time.Now()
	// One row per blocked controller, showing the CURRENT blocker. A workload
	// emits a FailedCreate per attempt (each with a different generated pod name
	// → distinct cached events), and the active blocker can change within the
	// window (quota cleared, webhook now rejects). Informer List order is
	// arbitrary, so keep the LATEST event by LastTimestamp per object rather
	// than whichever happened to be iterated first.
	type admCandidate struct {
		ev     *corev1.Event
		reason string
	}
	latest := map[string]admCandidate{}
	var order []string
	for _, e := range events {
		if e.Reason != "FailedCreate" {
			continue
		}
		if t := eventLastTime(e); !t.IsZero() && now.Sub(t) > admissionFailureWindow {
			continue // stale — the controller stopped retrying
		}
		reason, ok := classifyAdmissionFailure(e.Message)
		if !ok {
			continue
		}
		obj := e.InvolvedObject
		// A blocked controller re-emits FailedCreate continuously, but a since-
		// recovered one's event lingers for the whole window — cross-check
		// current state so we don't flag a now-healthy workload as critical.
		if !admissionTargetStillBlocked(cache, obj) {
			continue
		}
		key := admissionProblemKey(admissionObjectGroup(obj), obj.Kind, obj.Namespace, obj.Name)
		if cur, exists := latest[key]; exists {
			if eventLastTime(e).After(eventLastTime(cur.ev)) {
				latest[key] = admCandidate{ev: e, reason: reason}
			}
			continue
		}
		latest[key] = admCandidate{ev: e, reason: reason}
		order = append(order, key)
	}

	problems := make([]Detection, 0, len(order))
	for _, key := range order {
		c := latest[key]
		obj := c.ev.InvolvedObject
		createdAt := admissionTargetCreatedAt(cache, obj)
		// FailedCreate fires on the controller that couldn't create the pod —
		// usually the ReplicaSet. Stamp its owning Deployment so the admission row
		// rolls up to the same subject as the workload_degraded/rollout_stalled
		// rollup it explains; otherwise the rollup-over-cause fold misses the match.
		var ownerGroup, ownerKind, ownerName string
		if admissionObjectGroup(obj) == resourceid.GroupForBuiltinKind(obj.Kind) {
			ownerGroup, ownerKind, ownerName = workloadControllerOwner(cache, obj.Kind, obj.Namespace, obj.Name)
		}
		detection := Detection{
			Kind:              obj.Kind,
			Group:             admissionObjectGroup(obj),
			Namespace:         obj.Namespace,
			Name:              obj.Name,
			Severity:          "critical",
			Reason:            c.reason,
			Message:           admissionBlockedPrefix + strings.TrimSpace(c.ev.Message),
			ResourceCreatedAt: createdAt,
			OwnerGroup:        ownerGroup,
			OwnerKind:         ownerKind,
			OwnerName:         ownerName,
		}
		if !createdAt.IsZero() && !createdAt.After(now) {
			age := now.Sub(createdAt)
			detection.Age = timeutil.FormatAgeShort(age)
			detection.AgeSeconds = int64(age.Seconds())
		}
		setDetectionOnset(&detection, now, eventFirstTime(c.ev))
		problems = append(problems, detection)
	}
	seen := make(map[string]bool, len(problems))
	for _, p := range problems {
		seen[admissionProblemKey(p.Group, p.Kind, p.Namespace, p.Name)] = true
	}
	problems = append(problems, detectAdmissionConditionProblems(cache, namespace, seen)...)
	return problems
}

// eventLastTime / eventFirstTime return the most-recent / earliest timestamp on
// an Event, falling back to EventTime (events API v1) when the legacy
// First/LastTimestamp fields are unset.
func eventLastTime(e *corev1.Event) time.Time {
	return k8score.EventLastObservedTime(e)
}

func eventFirstTime(e *corev1.Event) time.Time {
	if !e.FirstTimestamp.Time.IsZero() {
		return e.FirstTimestamp.Time
	}
	return e.EventTime.Time
}

func admissionTargetCreatedAt(cache *ResourceCache, obj corev1.ObjectReference) time.Time {
	if cache == nil {
		return time.Time{}
	}
	group := admissionObjectGroup(obj)
	switch {
	case obj.Kind == "ReplicaSet" && group == "apps":
		if l := cache.ReplicaSets(); l != nil {
			if target, err := l.ReplicaSets(obj.Namespace).Get(obj.Name); err == nil {
				return target.CreationTimestamp.Time
			}
		}
	case obj.Kind == "Deployment" && group == "apps":
		if l := cache.Deployments(); l != nil {
			if target, err := l.Deployments(obj.Namespace).Get(obj.Name); err == nil {
				return target.CreationTimestamp.Time
			}
		}
	case obj.Kind == "StatefulSet" && group == "apps":
		if l := cache.StatefulSets(); l != nil {
			if target, err := l.StatefulSets(obj.Namespace).Get(obj.Name); err == nil {
				return target.CreationTimestamp.Time
			}
		}
	case obj.Kind == "DaemonSet" && group == "apps":
		if l := cache.DaemonSets(); l != nil {
			if target, err := l.DaemonSets(obj.Namespace).Get(obj.Name); err == nil {
				return target.CreationTimestamp.Time
			}
		}
	case obj.Kind == "Job" && group == "batch":
		if l := cache.Jobs(); l != nil {
			if target, err := l.Jobs(obj.Namespace).Get(obj.Name); err == nil {
				return target.CreationTimestamp.Time
			}
		}
	}
	return time.Time{}
}

// admissionTargetStillBlocked reports whether the controller named by a
// FailedCreate event still has unmet replicas, i.e. the rejection is active.
// A recovered workload has its replicas, so its lingering event is skipped.
// Unknown kinds / unreadable listers default to true — never drop genuine coverage.
func admissionTargetStillBlocked(cache *ResourceCache, obj corev1.ObjectReference) bool {
	// "Blocked" means the controller still can't CREATE the pods it needs,
	// NOT readiness. A workload whose pods were created but stay not-ready for
	// another reason (e.g. unschedulable after a quota was raised) has its pods
	// and is no longer admission-blocked. Deployments also need the updated
	// replica count checked so rolling updates blocked on new-pod creation do
	// not get masked by old replicas.
	group := admissionObjectGroup(obj)
	switch {
	case obj.Kind == "ReplicaSet" && group == "apps":
		if l := cache.ReplicaSets(); l != nil {
			rs, err := l.ReplicaSets(obj.Namespace).Get(obj.Name)
			if err == nil {
				return rs.Status.Replicas < schedDesiredReplicas(rs.Spec.Replicas)
			}
			if apierrors.IsNotFound(err) {
				return false
			}
		}
	case obj.Kind == "Deployment" && group == "apps":
		if l := cache.Deployments(); l != nil {
			d, err := l.Deployments(obj.Namespace).Get(obj.Name)
			if err == nil {
				return deploymentNeedsPodCreation(d)
			}
			if apierrors.IsNotFound(err) {
				return false
			}
		}
	case obj.Kind == "StatefulSet" && group == "apps":
		if l := cache.StatefulSets(); l != nil {
			ss, err := l.StatefulSets(obj.Namespace).Get(obj.Name)
			if err == nil {
				return ss.Status.Replicas < schedDesiredReplicas(ss.Spec.Replicas)
			}
			if apierrors.IsNotFound(err) {
				return false
			}
		}
	case obj.Kind == "DaemonSet" && group == "apps":
		if l := cache.DaemonSets(); l != nil {
			ds, err := l.DaemonSets(obj.Namespace).Get(obj.Name)
			if err == nil {
				return ds.Status.CurrentNumberScheduled < ds.Status.DesiredNumberScheduled
			}
			if apierrors.IsNotFound(err) {
				return false
			}
		}
	case obj.Kind == "Job" && group == "batch":
		if l := cache.Jobs(); l != nil {
			j, err := l.Jobs(obj.Namespace).Get(obj.Name)
			if err == nil {
				// Only "blocked" if the Job has created NO pod yet — any of
				// Active/Succeeded/Failed > 0 means a pod was created (so the
				// rejection isn't admission-from-the-start), and a stale quota
				// event shouldn't surface for it. (Trade-off: a Job that ran
				// some pods, then gets quota-blocked mid-retry, is not flagged.)
				return j.Status.Active == 0 && j.Status.Succeeded == 0 && j.Status.Failed == 0
			}
			if apierrors.IsNotFound(err) {
				return false
			}
		}
	}
	return true
}

func schedDesiredReplicas(r *int32) int32 {
	if r == nil {
		return 1
	}
	return *r
}

func detectAdmissionConditionProblems(cache *ResourceCache, namespace string, seen map[string]bool) []Detection {
	var out []Detection
	now := time.Now()
	if seen == nil {
		seen = map[string]bool{}
	}

	if l := cache.ReplicaSets(); l != nil {
		var items []*appsv1.ReplicaSet
		if namespace != "" {
			items, _ = l.ReplicaSets(namespace).List(labels.Everything())
		} else {
			items, _ = l.List(labels.Everything())
		}
		for _, rs := range items {
			key := admissionProblemKey("apps", "ReplicaSet", rs.Namespace, rs.Name)
			if seen[key] || hasSeenDeploymentForReplicaSet(seen, rs) || rs.Status.Replicas >= schedDesiredReplicas(rs.Spec.Replicas) {
				continue
			}
			for _, c := range rs.Status.Conditions {
				if c.Type != appsv1.ReplicaSetReplicaFailure || c.Status != corev1.ConditionTrue {
					continue
				}
				if p, ok := admissionConditionProblem("ReplicaSet", rs.Namespace, rs.Name, c.Message, rs.CreationTimestamp.Time, c.LastTransitionTime.Time, now); ok {
					// Roll the ReplicaSet's admission failure up to its Deployment,
					// the same subject as the rollout_stalled rollup it explains.
					p.OwnerGroup, p.OwnerKind, p.OwnerName = controllerTopOwner(rs.OwnerReferences)
					out = append(out, p)
					seen[key] = true
					break
				}
			}
		}
	}

	if l := cache.Deployments(); l != nil {
		var items []*appsv1.Deployment
		if namespace != "" {
			items, _ = l.Deployments(namespace).List(labels.Everything())
		} else {
			items, _ = l.List(labels.Everything())
		}
		for _, d := range items {
			if !deploymentNeedsPodCreation(d) {
				continue
			}
			if hasSeenReplicaSetForDeployment(cache, seen, d.Namespace, d.Name) {
				continue
			}
			for _, c := range d.Status.Conditions {
				if c.Type != appsv1.DeploymentReplicaFailure || c.Status != corev1.ConditionTrue {
					continue
				}
				if p, ok := admissionConditionProblem("Deployment", d.Namespace, d.Name, c.Message, d.CreationTimestamp.Time, c.LastTransitionTime.Time, now); ok {
					key := admissionProblemKey(p.Group, p.Kind, p.Namespace, p.Name)
					if !seen[key] {
						out = append(out, p)
						seen[key] = true
					}
				}
			}
		}
	}

	return out
}

func deploymentNeedsPodCreation(d *appsv1.Deployment) bool {
	desired := schedDesiredReplicas(d.Spec.Replicas)
	return desired > 0 && (d.Status.Replicas < desired || d.Status.UpdatedReplicas < desired)
}

func admissionConditionProblem(kind, namespace, name, message string, createdAt, firstSeen, now time.Time) (Detection, bool) {
	reason, ok := classifyAdmissionFailure(message)
	if !ok {
		return Detection{}, false
	}
	ageDur := now.Sub(createdAt)
	detection := Detection{
		Kind:              kind,
		Group:             resourceid.GroupForBuiltinKind(kind),
		Namespace:         namespace,
		Name:              name,
		Severity:          "critical",
		Reason:            reason,
		Message:           admissionBlockedPrefix + strings.TrimSpace(message),
		Age:               timeutil.FormatAgeShort(ageDur),
		AgeSeconds:        int64(ageDur.Seconds()),
		ResourceCreatedAt: createdAt,
	}
	setDetectionOnset(&detection, now, firstSeen)
	return detection, true
}

func admissionObjectGroup(obj corev1.ObjectReference) string {
	if strings.TrimSpace(obj.APIVersion) == "" {
		return resourceid.GroupForBuiltinKind(obj.Kind)
	}
	return resourceid.GroupFromAPIVersion(obj.APIVersion)
}

func admissionProblemKey(group, kind, namespace, name string) string {
	return resourceid.ResourceKey(group, kind, namespace, name)
}

func hasSeenReplicaSetForDeployment(cache *ResourceCache, seen map[string]bool, namespace, deployment string) bool {
	if cache == nil || deployment == "" {
		return false
	}
	l := cache.ReplicaSets()
	if l == nil {
		return false
	}
	items, _ := l.ReplicaSets(namespace).List(labels.Everything())
	for _, rs := range items {
		if seen[admissionProblemKey("apps", "ReplicaSet", rs.Namespace, rs.Name)] && replicaSetOwnedByDeployment(rs, deployment) {
			return true
		}
	}
	return false
}

func hasSeenDeploymentForReplicaSet(seen map[string]bool, rs *appsv1.ReplicaSet) bool {
	deployment, ok := replicaSetDeploymentOwnerName(rs)
	if !ok {
		return false
	}
	return seen[admissionProblemKey("apps", "Deployment", rs.Namespace, deployment)]
}

func replicaSetOwnedByDeployment(rs *appsv1.ReplicaSet, deployment string) bool {
	name, ok := replicaSetDeploymentOwnerName(rs)
	return ok && name == deployment
}

func replicaSetDeploymentOwnerName(rs *appsv1.ReplicaSet) (string, bool) {
	if rs == nil {
		return "", false
	}
	owner := controllerOwnerRef(rs.OwnerReferences)
	if owner == nil || owner.Kind != "Deployment" || owner.Name == "" {
		return "", false
	}
	return owner.Name, true
}

// classifyAdmissionFailure maps a FailedCreate event message to a reason.
// Returns ok=false for FailedCreate messages that aren't admission denials
// (e.g. transient "object is being deleted") so we don't over-report.
func classifyAdmissionFailure(msg string) (string, bool) {
	// client-go's event aggregation prefixes a burst of similar events.
	msg = strings.TrimPrefix(strings.TrimSpace(msg), "(combined from similar events): ")
	lower := strings.ToLower(msg)
	if admissionWebhookCallFailurePattern.MatchString(msg) {
		return "WebhookUnavailable", true
	}
	switch {
	case admissionCreateTimeoutPattern.MatchString(msg):
		// The API server gave up on the create before answering. Admission
		// webhooks are the usual cause, but the message names none.
		return "CreateTimeout", true
	case admissionWebhookDenialPattern.MatchString(msg):
		return "WebhookDenied", true
	case strings.Contains(lower, "exceeded quota"), strings.Contains(lower, "failed quota"):
		return "QuotaExceeded", true
	case strings.Contains(lower, "violates podsecurity"), strings.Contains(lower, "violates pod security"):
		return "PodSecurityViolation", true
	case strings.Contains(lower, "forbidden") && (strings.Contains(lower, "limitrange") ||
		strings.Contains(lower, "maximum") || strings.Contains(lower, "minimum")):
		return "LimitRangeViolation", true
	case strings.Contains(lower, "forbidden") &&
		strings.Contains(lower, "cannot create resource") &&
		strings.Contains(lower, `"pods"`):
		return "RBACForbidden", true
	default:
		return "", false
	}
}

type AdmissionWebhookBackendFailureKind string

const (
	AdmissionWebhookNoReadyEndpoints AdmissionWebhookBackendFailureKind = "no_ready_endpoints"
	AdmissionWebhookServiceNotFound  AdmissionWebhookBackendFailureKind = "service_not_found"
)

type AdmissionWebhookBackendFailure struct {
	WebhookName      string
	ServiceNamespace string
	ServiceName      string
	Kind             AdmissionWebhookBackendFailureKind
}

var (
	admissionWebhookDenialPattern      = regexp.MustCompile(`(?i)^(?:(?:error creating(?: job)?:|create pod \S+ in statefulset \S+ failed error:)\s*)?admission webhook "[^"\r\n]+" denied the request`)
	admissionWebhookCallFailurePattern = regexp.MustCompile(`(?i)^(?:(?:error creating(?: job)?:|create pod \S+ in statefulset \S+ failed error:)\s*)?(?:internal error occurred:\s*)?failed calling webhook "[^"\r\n]+":\s*\S`)
	admissionWebhookURLPattern         = regexp.MustCompile(`https?://[^\s"]+`)
	admissionWebhookNamePattern        = regexp.MustCompile(`(?i)failed calling webhook "([^"]+)"`)
	admissionNoEndpointsNamePattern    = regexp.MustCompile(`(?i)no endpoints available for service "([a-z0-9]([-a-z0-9]*[a-z0-9])?)"`)
	admissionServiceNotFoundPattern    = regexp.MustCompile(`(?i)services? "([a-z0-9]([-a-z0-9]*[a-z0-9])?)" not found`)
)

// apierrors.NewTimeoutError from the create handler: "Timeout: request did
// not complete within requested timeout - context deadline exceeded".
var admissionCreateTimeoutPattern = regexp.MustCompile(`(?i)^(?:(?:error creating(?: job)?:|create pod \S+ in statefulset \S+ failed error:)\s*)?timeout: request did not complete within`)

func ParseAdmissionWebhookBackendFailure(message string) (AdmissionWebhookBackendFailure, bool) {
	lower := strings.ToLower(message)
	if !strings.Contains(lower, "failed calling webhook") {
		return AdmissionWebhookBackendFailure{}, false
	}
	webhookMatch := admissionWebhookNamePattern.FindStringSubmatch(message)
	if len(webhookMatch) < 2 || webhookMatch[1] == "" {
		return AdmissionWebhookBackendFailure{}, false
	}
	var kind AdmissionWebhookBackendFailureKind
	nameMatch := admissionNoEndpointsNamePattern.FindStringSubmatch(message)
	if len(nameMatch) >= 2 {
		kind = AdmissionWebhookNoReadyEndpoints
	} else {
		nameMatch = admissionServiceNotFoundPattern.FindStringSubmatch(message)
		if len(nameMatch) < 2 {
			return AdmissionWebhookBackendFailure{}, false
		}
		kind = AdmissionWebhookServiceNotFound
	}
	urlText := admissionWebhookURLPattern.FindString(message)
	if len(nameMatch) < 2 || urlText == "" {
		return AdmissionWebhookBackendFailure{}, false
	}
	parsed, err := url.Parse(urlText)
	if err != nil {
		return AdmissionWebhookBackendFailure{}, false
	}
	hostParts := strings.Split(strings.ToLower(parsed.Hostname()), ".")
	if len(hostParts) < 3 || hostParts[0] == "" || hostParts[1] == "" || hostParts[2] != "svc" || hostParts[0] != strings.ToLower(nameMatch[1]) {
		return AdmissionWebhookBackendFailure{}, false
	}
	return AdmissionWebhookBackendFailure{
		WebhookName:      webhookMatch[1],
		ServiceNamespace: hostParts[1],
		ServiceName:      hostParts[0],
		Kind:             kind,
	}, true
}

// AdmissionBlocker names the policy object an admission rejection came from,
// so its recent changes can be set beside the workload's. Exactly one form is
// set: a ResourceQuota by name; every LimitRange in the namespace (LimitRanger
// messages never say which one); or a webhook by its webhooks[].name, which the
// caller resolves to the configurations that declare it.
type AdmissionBlocker struct {
	Kind        string // "ResourceQuota" | "LimitRange" | "" for a webhook
	Name        string // empty for LimitRange: any LimitRange in the namespace
	WebhookName string
}

var (
	admissionQuotaNamePattern         = regexp.MustCompile(`(?i)(?:exceeded|failed) quota: ([a-z0-9](?:[-a-z0-9.]*[a-z0-9])?)`)
	admissionWebhookQuotedNamePattern = regexp.MustCompile(`(?i)(?:admission webhook|failed calling webhook) "([^"\r\n]+)"`)
)

// ParseAdmissionBlocker extracts the blocking object from a pod-creation
// rejection message, using the message shapes classifyAdmissionFailure
// recognizes. ok=false for rejections that name no object (PodSecurity, RBAC).
func ParseAdmissionBlocker(message string) (AdmissionBlocker, bool) {
	message = strings.TrimPrefix(strings.TrimSpace(message), admissionBlockedPrefix)
	reason, ok := classifyAdmissionFailure(message)
	if !ok {
		return AdmissionBlocker{}, false
	}
	switch reason {
	case "QuotaExceeded":
		if m := admissionQuotaNamePattern.FindStringSubmatch(message); len(m) == 2 {
			return AdmissionBlocker{Kind: "ResourceQuota", Name: m[1]}, true
		}
	case "LimitRangeViolation":
		return AdmissionBlocker{Kind: "LimitRange"}, true
	case "WebhookDenied", "WebhookUnavailable":
		if m := admissionWebhookQuotedNamePattern.FindStringSubmatch(message); len(m) == 2 {
			return AdmissionBlocker{WebhookName: m[1]}, true
		}
	}
	return AdmissionBlocker{}, false
}

// ---- Post-bind detection ------------------------------------------------
//
// The pod was scheduled (a node accepted it) but the kubelet can't bring it
// up — stuck in ContainerCreating because the CNI can't hand out an IP or the
// CSI can't attach/mount a volume. radar otherwise treats ContainerCreating
// as benign, so these silently sit as "Pending". The best failure detail lives
// in kubelet events (FailedCreatePodSandBox / FailedMount / FailedAttachVolume),
// but events expire; when no recent event remains, a narrow fallback catches
// the CNI/sandbox shape: scheduled, old, ContainerCreating, and no Pod IP.

const (
	postBindFailureWindow     = 10 * time.Minute
	postBindCriticalAfter     = 30 * time.Minute
	podReadyToStartContainers = corev1.PodConditionType("PodReadyToStartContainers")
)

var postBindSeverity = map[string]string{
	"IPExhaustion":          "critical",
	"SandboxCreationFailed": "high",
	"PostBindStartupStall":  "high",
	"VolumeMultiAttach":     "critical",
	"VolumeAttach":          "high",
	"VolumeMount":           "high",
}

// DetectPostBindProblems flags pods stuck in ContainerCreating due to CNI/IP
// or volume failures. namespace="" scans all namespaces.
func DetectPostBindProblems(cache *ResourceCache, namespace string) []Detection {
	now := time.Now()
	problems := detectPostBindProblems(cache, namespace, now)
	appendPostBindNodeCorrelation(cache, problems, now)
	return problems
}

func DetectPostBindProblemsForNamespaces(cache *ResourceCache, namespaces []string) []Detection {
	if len(namespaces) == 0 {
		return DetectPostBindProblems(cache, "")
	}
	now := time.Now()
	var out []Detection
	for _, ns := range namespaces {
		out = append(out, detectPostBindProblems(cache, ns, now)...)
	}
	appendPostBindNodeCorrelation(cache, out, now)
	return out
}

func detectPostBindProblems(cache *ResourceCache, namespace string, now time.Time) []Detection {
	if cache == nil {
		return nil
	}
	stuck := stuckScheduledPods(cache, namespace)
	if len(stuck) == 0 {
		return nil
	}

	events, _ := cache.FilterEvents(namespace, func(ev k8score.EventView) bool {
		if ev.InvolvedKind() != "Pod" {
			return false
		}
		if _, isStuck := stuck[ev.InvolvedNamespace()+"/"+ev.InvolvedName()]; !isStuck {
			return false
		}
		_, ok := classifyPostBindFailure(ev.Reason(), ev.Message())
		return ok
	})

	// One row per stuck pod, showing the CURRENT blocker. The kubelet
	// re-emits a post-bind event per retry and the active cause can change
	// (NetworkNotReady → FailedMount). Informer List order is arbitrary, so
	// keep the LATEST event by LastTimestamp per pod rather than whichever was
	// iterated first — mirrors detectAdmissionFailures.
	type pbCandidate struct {
		ev     *corev1.Event
		reason string
	}
	latest := map[string]pbCandidate{}
	expiredLatest := map[string]pbCandidate{}
	// The newest attach failure per pod and volume that names a cause. Kept
	// across the recency window: once the CSI attacher backs off, the latest
	// event is a "due to backoff condition" echo and the real error is only in
	// an older one. Backoff is tracked per disk, so an echo for one volume says
	// nothing about another's error.
	informativeAttach := map[string]*corev1.Event{}
	// The newest Multi-Attach event per pod, also kept across the window: the
	// attach-detach controller reports it once per volume, after which the
	// kubelet's FailedMount timeouts become the latest event while the
	// conflict persists.
	multiAttach := map[string]*corev1.Event{}
	var order []string
	for _, e := range events {
		if e.InvolvedObject.Kind != "Pod" {
			continue
		}
		reason, ok := classifyPostBindFailure(e.Reason, e.Message)
		if !ok {
			continue
		}
		key := e.InvolvedObject.Namespace + "/" + e.InvolvedObject.Name
		pod, isStuck := stuck[key]
		if !isStuck {
			continue
		}
		// A StatefulSet pod is recreated under the same name, so an event may
		// describe a predecessor that failed on another node.
		if uid := e.InvolvedObject.UID; uid != "" && pod.UID != "" && uid != pod.UID {
			continue
		}
		if reason == "VolumeAttach" && !gkedisk.IsAttachBackoffEcho(e.Message) {
			if vol := attachEventVolume(e.Message); vol != "" {
				volKey := key + "\x00" + vol
				if cur := informativeAttach[volKey]; cur == nil || eventLastTime(e).After(eventLastTime(cur)) {
					informativeAttach[volKey] = e
				}
			}
		}
		if reason == "VolumeMultiAttach" {
			if cur := multiAttach[key]; cur == nil || eventLastTime(e).After(eventLastTime(cur)) {
				multiAttach[key] = e
			}
		}
		if t := eventLastTime(e); !t.IsZero() && now.Sub(t) > postBindFailureWindow {
			if cur, exists := expiredLatest[key]; !exists || t.After(eventLastTime(cur.ev)) {
				expiredLatest[key] = pbCandidate{ev: e, reason: reason}
			}
			continue
		}
		if cur, exists := latest[key]; exists {
			if eventLastTime(e).After(eventLastTime(cur.ev)) {
				latest[key] = pbCandidate{ev: e, reason: reason}
			}
			continue
		}
		latest[key] = pbCandidate{ev: e, reason: reason}
		order = append(order, key)
	}

	problems := make([]Detection, 0, len(order))
	for _, key := range order {
		c := latest[key]
		pod := stuck[key]
		ageDur := now.Sub(pod.CreationTimestamp.Time)
		severity := postBindProblemSeverity(c.reason, ageDur)
		ownerGroup, ownerKind, ownerName := podOwnerKindName(cache, pod)
		eventMessage, onset := c.ev.Message, eventFirstTime(c.ev)
		var cause, action string
		var fromNode bool
		if c.reason == "VolumeAttach" {
			if inf := informativeAttach[key+"\x00"+attachEventVolume(eventMessage)]; inf != nil && gkedisk.IsAttachBackoffEcho(eventMessage) {
				eventMessage = inf.Message
				if t := eventFirstTime(inf); !t.IsZero() && (onset.IsZero() || t.Before(onset)) {
					onset = t
				}
			}
			cause, action, fromNode = attachFailureDiagnosis(cache, pod, eventMessage)
		} else if ma := multiAttach[key]; ma != nil && (c.reason == "VolumeMultiAttach" || c.reason == "VolumeMount") && ownerKind == "Deployment" {
			// The diagnosis rechecks the holder in the cache, so an old event
			// only explains the mount timeout while that replica still exists.
			cause, action = multiAttachSharedVolumeDiagnosis(cache, pod, ownerName, ma.Message)
		}
		detection := Detection{
			Kind:              "Pod",
			Namespace:         pod.Namespace,
			Name:              pod.Name,
			Severity:          severity,
			Reason:            c.reason,
			Message:           postBindEventMessage(pod, eventMessage),
			Cause:             cause,
			Action:            action,
			Age:               timeutil.FormatAgeShort(ageDur),
			AgeSeconds:        int64(ageDur.Seconds()),
			ResourceCreatedAt: pod.CreationTimestamp.Time,
			OwnerGroup:        ownerGroup,
			OwnerKind:         ownerKind,
			OwnerName:         ownerName,
		}
		// Every row carries its form without Nodes: a workload's rows fold into
		// one that takes any member's reads but only its representative's form.
		detection.Degraded = &issuesapi.DegradedFinding{Message: detection.Message, Cause: cause, Action: action, KeepSubjectOnset: true}
		if fromNode {
			detection.RequiredReads = listNodesRead
			detection.Degraded.Cause, detection.Degraded.Action = "", ""
		}
		setDetectionOnset(&detection, now, onset)
		problems = append(problems, detection)
	}

	var fallbackKeys []string
	for key, pod := range stuck {
		if _, hasRecentEvent := latest[key]; hasRecentEvent {
			continue
		}
		if c, hasExpiredEvent := expiredLatest[key]; hasExpiredEvent && isVolumePostBindReason(c.reason) {
			continue
		}
		if !isPostBindStartupStallPod(pod, now) {
			continue
		}
		fallbackKeys = append(fallbackKeys, key)
	}
	sort.Strings(fallbackKeys)
	for _, key := range fallbackKeys {
		pod := stuck[key]
		ageDur := now.Sub(pod.CreationTimestamp.Time)
		ownerGroup, ownerKind, ownerName := podOwnerKindName(cache, pod)
		detection := Detection{
			Kind:              "Pod",
			Namespace:         pod.Namespace,
			Name:              pod.Name,
			Severity:          postBindProblemSeverity("PostBindStartupStall", ageDur),
			Reason:            "PostBindStartupStall",
			Message:           postBindFallbackMessage(pod, ageDur),
			Age:               timeutil.FormatAgeShort(ageDur),
			AgeSeconds:        int64(ageDur.Seconds()),
			ResourceCreatedAt: pod.CreationTimestamp.Time,
			OwnerGroup:        ownerGroup,
			OwnerKind:         ownerKind,
			OwnerName:         ownerName,
		}
		setDetectionOnset(&detection, now, pod.CreationTimestamp.Time)
		problems = append(problems, detection)
	}
	return problems
}

// stuckScheduledPods returns Pending pods that the scheduler DID place
// (PodScheduled is not False) — i.e. owned by the post-bind layer, not the
// bind-time detector. Keyed "namespace/name".
func stuckScheduledPods(cache *ResourceCache, namespace string) map[string]*corev1.Pod {
	out := map[string]*corev1.Pod{}
	for _, pods := range listPodsByNamespace(cache, namespace) {
		for _, pod := range pods {
			if pod.Status.Phase != corev1.PodPending {
				continue
			}
			if cond := podScheduledCondition(pod); cond != nil && cond.Status == corev1.ConditionFalse {
				continue // unschedulable — the bind-time detector owns it
			}
			out[pod.Namespace+"/"+pod.Name] = pod
		}
	}
	return out
}

func postBindProblemSeverity(reason string, age time.Duration) string {
	if (reason == "SandboxCreationFailed" || reason == "PostBindStartupStall") && age >= postBindCriticalAfter {
		return "critical"
	}
	severity := postBindSeverity[reason]
	if severity == "" {
		return "high"
	}
	return severity
}

func isPostBindStartupStallPod(pod *corev1.Pod, now time.Time) bool {
	if pod == nil || pod.Status.Phase != corev1.PodPending || pod.Spec.NodeName == "" {
		return false
	}
	if cond := podScheduledCondition(pod); cond != nil && cond.Status == corev1.ConditionFalse {
		return false
	}
	if pod.CreationTimestamp.IsZero() || now.Sub(pod.CreationTimestamp.Time) <= postBindFailureWindow {
		return false
	}
	if podHasStatusIP(pod) {
		return false
	}
	for i := range pod.Status.ContainerStatuses {
		if w := pod.Status.ContainerStatuses[i].State.Waiting; w != nil && w.Reason == "ContainerCreating" {
			return true
		}
	}
	return false
}

func podHasStatusIP(pod *corev1.Pod) bool {
	if pod.Status.PodIP != "" {
		return true
	}
	for _, ip := range pod.Status.PodIPs {
		if ip.IP != "" {
			return true
		}
	}
	return false
}

func postBindEventMessage(pod *corev1.Pod, eventMessage string) string {
	msg := "stuck creating"
	if pod.Spec.NodeName != "" {
		msg += " on node " + pod.Spec.NodeName
	}
	if eventMessage = strings.TrimSpace(eventMessage); eventMessage != "" {
		msg += ": " + eventMessage
	}
	return msg
}

var attachEventVolumeRE = regexp.MustCompile(`AttachVolume\.Attach failed for volume "([^"]+)"`)

// attachEventVolume returns the volume an attach-failure event names, or ""
// when the message doesn't follow the attach-detach controller's format.
func attachEventVolume(message string) string {
	if m := attachEventVolumeRE.FindStringSubmatch(message); m != nil {
		return m[1]
	}
	return ""
}

// The attach-detach controller's Multi-Attach event ("Waiting for detach" since
// Kubernetes 1.37): the volume (PV name) and the pods in the pod's namespace
// already using it, minus any count of pods in other namespaces.
var multiAttachEventRE = regexp.MustCompile(`(?:Multi-Attach error|Waiting for detach) for volume "([^"]+)" Volume is already used by pod\(s\) (.+?)(?: and \d+ pod\(s\) in different namespaces)?$`)

// multiAttachSharedVolumeDiagnosis names the root cause of a Multi-Attach
// failure on a Deployment pod whose volume is a ReadWriteOnce claim the
// Deployment mounts, when the pod holding it is another pod of the same
// Deployment on a different node. With one replica, a holder from an older
// revision means a RollingUpdate surge started the new pod before the old one
// let go (see rolloutMultiAttachCause); with more, the replicas share the claim
// across nodes. Returns "" otherwise: a holder from another workload is not
// this cause.
func multiAttachSharedVolumeDiagnosis(cache *ResourceCache, pod *corev1.Pod, deployment, eventMessage string) (cause, action string) {
	d, claim, holders := multiAttachDeploymentHolders(cache, pod, deployment, eventMessage)
	if len(holders) == 0 {
		return "", ""
	}
	replicas := schedDesiredReplicas(d.Spec.Replicas)
	if replicas == 1 {
		for _, holder := range holders {
			if cause := rollingUpdateMultiAttachCause(cache, d, claim, pod, holder); cause != "" {
				return cause, rollingUpdateRWOFix
			}
		}
		return "", ""
	}
	if replicas < 2 {
		return "", ""
	}
	// Pod and node names stay in the message: the cause must read the same
	// for every blocked replica so grouping keeps it.
	return fmt.Sprintf("Deployment %s runs %d replicas that share ReadWriteOnce PVC %s, which only one node can mount. A replica on another node holds it, so replicas on other nodes can't attach it.",
			d.Name, replicas, claim.Name),
		sharedRWOVolumeFix
}

// multiAttachDeploymentHolders resolves a Multi-Attach event on a pod of the
// named Deployment: the Deployment, the ReadWriteOnce claim it mounts that the
// event names, and the event's holder pods that belong to the same Deployment
// and are still running on another node. Holders are nil when any of that doesn't hold.
func multiAttachDeploymentHolders(cache *ResourceCache, pod *corev1.Pod, deployment, eventMessage string) (*appsv1.Deployment, *corev1.PersistentVolumeClaim, []*corev1.Pod) {
	m := multiAttachEventRE.FindStringSubmatch(eventMessage)
	if m == nil || cache == nil || cache.Deployments() == nil || cache.Pods() == nil {
		return nil, nil, nil
	}
	d, err := cache.Deployments().Deployments(pod.Namespace).Get(deployment)
	if err != nil || d == nil {
		return nil, nil, nil
	}
	var claim *corev1.PersistentVolumeClaim
	for _, pvc := range sharedRWOVolumeConflicts(cache, d) {
		// ReadWriteOncePod is one pod, not one node; its Deployment row covers it.
		if pvc.Spec.VolumeName == m[1] && singleNodeAccessMode(pvc) == corev1.ReadWriteOnce {
			claim = pvc
			break
		}
	}
	if claim == nil {
		return nil, nil, nil
	}
	var holders []*corev1.Pod
	for _, name := range strings.Split(m[2], ",") {
		holder, err := cache.Pods().Pods(pod.Namespace).Get(strings.TrimSpace(name))
		// A finished pod no longer holds the volume, though an old event names it.
		if err != nil || holder == nil || holder.Spec.NodeName == "" || holder.Spec.NodeName == pod.Spec.NodeName ||
			holder.Status.Phase == corev1.PodSucceeded || holder.Status.Phase == corev1.PodFailed {
			continue
		}
		if _, kind, owner := podOwnerKindName(cache, holder); kind != "Deployment" || owner != d.Name {
			continue
		}
		holders = append(holders, holder)
	}
	return d, claim, holders
}

// rolloutMultiAttachCause returns the RollingUpdate cause for a stuck
// Deployment rollout: one of its pending pods has a Multi-Attach event that the
// pod's own row explains with rollingUpdateMultiAttachCause. Both rows run the
// same check, so they can't disagree.
func rolloutMultiAttachCause(cache *ResourceCache, d *appsv1.Deployment) string {
	if schedDesiredReplicas(d.Spec.Replicas) != 1 || cache == nil || cache.Events() == nil || cache.Pods() == nil {
		return ""
	}
	events, _ := cache.FilterEvents(d.Namespace, func(ev k8score.EventView) bool {
		if ev.InvolvedKind() != "Pod" || ev.Reason() != "FailedAttachVolume" {
			return false
		}
		reason, ok := classifyPostBindFailure(ev.Reason(), ev.Message())
		return ok && reason == "VolumeMultiAttach"
	})
	for _, e := range events {
		if e.InvolvedObject.Kind != "Pod" {
			continue
		}
		if reason, ok := classifyPostBindFailure(e.Reason, e.Message); !ok || reason != "VolumeMultiAttach" {
			continue
		}
		pod, err := cache.Pods().Pods(d.Namespace).Get(e.InvolvedObject.Name)
		if err != nil || pod == nil || pod.Status.Phase != corev1.PodPending || (e.InvolvedObject.UID != "" && e.InvolvedObject.UID != pod.UID) {
			continue
		}
		if _, kind, owner := podOwnerKindName(cache, pod); kind != "Deployment" || owner != d.Name {
			continue
		}
		dep, claim, holders := multiAttachDeploymentHolders(cache, pod, d.Name, e.Message)
		for _, holder := range holders {
			if cause := rollingUpdateMultiAttachCause(cache, dep, claim, pod, holder); cause != "" {
				return cause
			}
		}
	}
	return ""
}

const rollingUpdateRWOFix = "Set strategy: Recreate, or maxSurge: 0 with maxUnavailable: 1, so the rollout removes the old pod first."

// rollingUpdateMultiAttachCause explains a one-replica Deployment's new pod
// blocked by its old pod: the blocked pod is from the current revision, the
// holder from an older one, and the RollingUpdate surges, so both run at once
// on different nodes. With maxUnavailable at 0 a live old pod waits for the
// new one to be ready, so the rollout can't finish on its own.
func rollingUpdateMultiAttachCause(cache *ResourceCache, d *appsv1.Deployment, claim *corev1.PersistentVolumeClaim, pod, holder *corev1.Pod) string {
	strategy := d.Spec.Strategy
	if strategy.Type != appsv1.RollingUpdateDeploymentStrategyType || strategy.RollingUpdate == nil || strategy.RollingUpdate.MaxSurge == nil {
		return ""
	}
	if cache.ReplicaSets() == nil {
		return ""
	}
	replicaSets, _ := cache.ReplicaSets().ReplicaSets(d.Namespace).List(labels.Everything())
	current := k8score.CurrentDeploymentRevisionPodHashes(replicaSets)[d.UID]
	if current == "" || pod.Labels[appsv1.DefaultDeploymentUniqueLabelKey] != current || holder.Labels[appsv1.DefaultDeploymentUniqueLabelKey] == current {
		return ""
	}
	replicas := int(schedDesiredReplicas(d.Spec.Replicas))
	surge, err := intstr.GetScaledValueFromIntOrPercent(strategy.RollingUpdate.MaxSurge, replicas, true)
	if err != nil || surge == 0 {
		return ""
	}
	cause := fmt.Sprintf("Deployment %s uses RollingUpdate with maxSurge %s, so it starts the new pod before the old one stops. The old pod holds ReadWriteOnce PVC %s on another node, and only one node can mount it.",
		d.Name, strategy.RollingUpdate.MaxSurge.String(), claim.Name)
	if unavailable, err := intstr.GetScaledValueFromIntOrPercent(strategy.RollingUpdate.MaxUnavailable, replicas, false); err == nil && unavailable == 0 && holder.DeletionTimestamp == nil {
		cause += " The old pod stays until the new one is ready, so the rollout is stuck."
	}
	return cause
}

// attachFailureDiagnosis explains an attach failure the cloud rejected
// because the node's machine type can't use the volume's disk type. The
// Compute Engine error says so directly; when only backoff echoes remain,
// the same answer is derived from the node's machine type and the disk types
// of the pod's GCE volumes, and fromNode is true.
func attachFailureDiagnosis(cache *ResourceCache, pod *corev1.Pod, eventMessage string) (cause, action string, fromNode bool) {
	if diskType, machineType, ok := gkedisk.ParseIncompatibleAttach(eventMessage); ok {
		return gkedisk.IncompatibilityCause(diskType, machineType), gkedisk.IncompatibilityAction(diskType), false
	}
	if !gkedisk.IsAttachBackoffEcho(eventMessage) {
		return "", "", false
	}
	machineType := nodeInstanceType(cache, pod.Spec.NodeName)
	if !gkedisk.HyperdiskOnly(machineType) {
		return "", "", false
	}
	// Only the volume the echo names; another of the pod's disks may be fine.
	if diskType := podGCEDiskType(cache, pod, attachEventVolume(eventMessage)); gkedisk.IsPersistentDisk(diskType) {
		return gkedisk.IncompatibilityCause(diskType, machineType), gkedisk.IncompatibilityAction(diskType), true
	}
	return "", "", false
}

func nodeInstanceType(cache *ResourceCache, nodeName string) string {
	if cache == nil || nodeName == "" || cache.Nodes() == nil {
		return ""
	}
	node, err := cache.Nodes().Get(nodeName)
	if err != nil || node == nil {
		return ""
	}
	return node.Labels[gkedisk.InstanceTypeLabel]
}

// podGCEDiskType returns the Compute Engine disk type of the named volume
// when the pod mounts it through a bound claim, or "" when it can't be
// resolved to a GCE disk.
func podGCEDiskType(cache *ResourceCache, pod *corev1.Pod, volumeName string) string {
	if cache == nil || pod == nil || volumeName == "" || cache.PersistentVolumeClaims() == nil || cache.PersistentVolumes() == nil {
		return ""
	}
	storageClass := func(name string) *storagev1.StorageClass {
		if cache.StorageClasses() == nil {
			return nil
		}
		sc, err := cache.StorageClasses().Get(name)
		if err != nil {
			return nil
		}
		return sc
	}
	for _, vol := range pod.Spec.Volumes {
		if vol.PersistentVolumeClaim == nil {
			continue
		}
		pvc, err := cache.PersistentVolumeClaims().PersistentVolumeClaims(pod.Namespace).Get(vol.PersistentVolumeClaim.ClaimName)
		if err != nil || pvc.Spec.VolumeName != volumeName {
			continue
		}
		pv, err := cache.PersistentVolumes().Get(volumeName)
		if err != nil {
			return ""
		}
		diskType, _ := gkedisk.DiskType(pv, storageClass)
		return diskType
	}
	return ""
}

func postBindFallbackMessage(pod *corev1.Pod, age time.Duration) string {
	parts := []string{fmt.Sprintf("container is ContainerCreating with no Pod IP after %s", timeutil.FormatAgeShort(age))}
	if cond := podCondition(pod, podReadyToStartContainers); cond != nil && cond.Status == corev1.ConditionFalse {
		parts = append(parts, "PodReadyToStartContainers=False")
	}
	msg := fmt.Sprintf("stuck before container start on node %s: %s; no matching recent kubelet event found; check kubelet, container runtime, and CNI on that node",
		pod.Spec.NodeName, strings.Join(parts, "; "))
	return msg
}

func appendPostBindNodeCorrelation(cache *ResourceCache, problems []Detection, now time.Time) {
	if cache == nil || cache.Pods() == nil {
		return
	}
	type groupKey struct{ node, reason string }
	type group struct {
		pods     map[types.NamespacedName]bool
		owners   map[types.UID]bool
		evidence *NodeStartupCorroboration
	}
	groups := map[groupKey]*group{}
	eligible := map[int]groupKey{}
	for i, problem := range problems {
		if !isNetworkPostBindReason(problem.Reason) {
			continue
		}
		pod, err := cache.Pods().Pods(problem.Namespace).Get(problem.Name)
		if err != nil || pod.DeletionTimestamp != nil || !isPostBindStartupStallPod(pod, now) || !pod.CreationTimestamp.Time.Equal(problem.ResourceCreatedAt) {
			continue
		}
		owner := postBindWorkloadOwnerUID(cache, pod)
		if owner == "" {
			continue
		}
		key := groupKey{node: pod.Spec.NodeName, reason: problem.Reason}
		g := groups[key]
		if g == nil {
			g = &group{pods: map[types.NamespacedName]bool{}, owners: map[types.UID]bool{}}
			groups[key] = g
		}
		g.pods[types.NamespacedName{Namespace: pod.Namespace, Name: pod.Name}] = true
		g.owners[owner] = true
		eligible[i] = key
	}
	for key, g := range groups {
		if len(g.owners) > 1 {
			pods := make([]types.NamespacedName, 0, len(g.pods))
			for pod := range g.pods {
				pods = append(pods, pod)
			}
			sort.Slice(pods, func(i, j int) bool {
				if pods[i].Namespace != pods[j].Namespace {
					return pods[i].Namespace < pods[j].Namespace
				}
				return pods[i].Name < pods[j].Name
			})
			g.evidence = &NodeStartupCorroboration{Node: key.node, PodCount: len(g.pods), OwnerCount: len(g.owners), Pods: pods}
		}
	}
	for i, key := range eligible {
		problems[i].NodeStartupCorroboration = groups[key].evidence
		if evidence := groups[key].evidence; evidence != nil {
			problems[i].MessageBeforeCorroboration = problems[i].Message
			problems[i].Message += fmt.Sprintf("; same node has %d visible pods across %d distinct workload owners with this failure class", evidence.PodCount, evidence.OwnerCount)
		}
	}
}

func postBindWorkloadOwnerUID(cache *ResourceCache, pod *corev1.Pod) types.UID {
	ref := controllerOwnerRef(pod.OwnerReferences)
	if ref == nil || ref.Name == "" || ref.UID == "" {
		return ""
	}
	group := schema.FromAPIVersionAndKind(ref.APIVersion, ref.Kind).Group
	if (group == "apps" && ref.Kind == "ReplicaSet") || (group == "batch" && ref.Kind == "Job") {
		// Display-owner inference may strip a ReplicaSet hash; corroboration
		// requires the actual intermediate object and matching identity.
		obj, err := FetchResource(cache, ref.Kind, pod.Namespace, ref.Name)
		if err != nil {
			return ""
		}
		metadata, err := meta.Accessor(obj)
		if err != nil || metadata.GetUID() != ref.UID {
			return ""
		}
		parent := controllerOwnerRef(metadata.GetOwnerReferences())
		if parent == nil {
			return ref.UID
		}
		if parent.UID == ref.UID {
			return ""
		}
		ref = parent
		group = schema.FromAPIVersionAndKind(ref.APIVersion, ref.Kind).Group
	}
	if ref.Name == "" || ref.UID == "" {
		return ""
	}
	if (group == "apps" && (ref.Kind == "Deployment" || ref.Kind == "StatefulSet" || ref.Kind == "DaemonSet")) || (group == "batch" && ref.Kind == "CronJob") {
		return ref.UID
	}
	return ""
}

func isNetworkPostBindReason(reason string) bool {
	switch reason {
	case "IPExhaustion", "SandboxCreationFailed", "PostBindStartupStall":
		return true
	default:
		return false
	}
}

func isVolumePostBindReason(reason string) bool {
	switch reason {
	case "VolumeMultiAttach", "VolumeAttach", "VolumeMount":
		return true
	default:
		return false
	}
}

// classifyPostBindFailure maps a kubelet event (reason + message) to a
// post-bind failure class, distinguishing IP exhaustion from generic sandbox
// failures and multi-attach from generic volume-attach errors.
func classifyPostBindFailure(reason, msg string) (string, bool) {
	lower := strings.ToLower(msg)
	switch {
	case reason == "FailedCreatePodSandBox" || strings.Contains(lower, "failed to create pod sandbox"):
		if strings.Contains(lower, "assign an ip") ||
			strings.Contains(lower, "insufficientfreeaddresses") ||
			strings.Contains(lower, "no ip addresses available") ||
			strings.Contains(lower, "all ip addresses") {
			return "IPExhaustion", true
		}
		return "SandboxCreationFailed", true
	case reason == "FailedAttachVolume":
		// Kubernetes 1.37 renamed the attach-detach controller's "Multi-Attach
		// error" prefix to "Waiting for detach".
		if strings.Contains(lower, "multi-attach") || strings.HasPrefix(lower, "waiting for detach") {
			return "VolumeMultiAttach", true
		}
		return "VolumeAttach", true
	case reason == "FailedMount":
		return "VolumeMount", true
	default:
		return "", false
	}
}
