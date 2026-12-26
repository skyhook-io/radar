package resourceactions

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/pkg/auth"
	"github.com/skyhook-io/radar/pkg/health"
	"github.com/skyhook-io/radar/pkg/k8score"
	pkgactions "github.com/skyhook-io/radar/pkg/resourceactions"
	"k8s.io/client-go/kubernetes"
)

// The execute route runs under the API's 60-second request timeout, so the
// drain (evictions plus the wait for the pods to leave) must finish well inside it.
var nodeDrainTimeout = 45 * time.Second

const (
	nodeDrainFinalCheckTimeout = 5 * time.Second
	maxDrainMessagePods        = 10
)

func init() {
	registerEngineActions(registerNodeDrainAction)
}

func nodeDrainOptions(p pkgactions.DrainParams) k8score.DrainOptions {
	return k8score.DrainOptions{IgnoreDaemonSets: true, Force: p.Force, DeleteEmptyDirData: p.DeleteEmptyDirData}
}

// NodeDrainEvictionNamespaces returns the sorted namespaces of the pods a
// reviewed drain could evict under any option set (force and emptyDir deletion on).
// Already-terminating pods are excluded because the reviewed drain waits on them
// without sending eviction calls.
func NodeDrainEvictionNamespaces(pods []corev1.Pod) []string {
	opts := nodeDrainOptions(pkgactions.DrainParams{Force: true, DeleteEmptyDirData: true})
	var out []string
	for _, pod := range pods {
		if pod.DeletionTimestamp != nil {
			continue
		}
		if k8score.ClassifyPodForDrain(pod, opts, nil).Outcome != k8score.DrainOutcomeSkip && !slices.Contains(out, pod.Namespace) {
			out = append(out, pod.Namespace)
		}
	}
	slices.Sort(out)
	return out
}

func registerNodeDrainAction(e *Engine) error {
	def, err := e.newAction(ActionNodeDrain)
	if err != nil {
		return err
	}
	def.NeedsTypedClient = true
	def.Permissions = []Permission{
		{Group: "", Resource: "nodes", Verb: "get"},
		{Group: "", Resource: "nodes", Verb: "patch"},
		{Group: "", Resource: "pods", Verb: "list"},
	}
	def.ValidateGuard = requireStrategyGuard(def.ID, PreconditionUIDOnly)

	def.Prepare = func(ctx context.Context, call ActionCall, params any) (*PreparedAction, error) {
		p := params.(pkgactions.DrainParams)
		targetDesc := "Node " + call.Target.Name
		node, err := call.TypedClient.CoreV1().Nodes().Get(ctx, call.Target.Name, metav1.GetOptions{})
		if err != nil {
			return nil, ClassifyReadError(err, targetDesc)
		}
		uid := string(node.UID)
		if call.ExpectedUID != "" && uid != call.ExpectedUID {
			return nil, ErrTargetReplaced(targetDesc + " was replaced after preview")
		}
		if uid == "" {
			return nil, ErrActionNotApplicable(targetDesc+" has no metadata.uid", nil)
		}
		now := call.Now
		if now.IsZero() {
			now = time.Now()
		}
		if health.NodeLifecycle(node, now).RemoverDrains() {
			return nil, ErrActionNotApplicable(targetDesc+" is being removed; its remover keeps Pods off it and drains it", nil)
		}
		if health.NVSentinelDrainOwned(node.Annotations, node.Labels) {
			return nil, ErrActionNotApplicable(targetDesc+" is quarantined by NVSentinel; its node-drainer evacuates it", nil)
		}
		plan, err := k8score.PlanNodeDrain(ctx, call.TypedClient, node.Name, nodeDrainOptions(p))
		if err != nil {
			return nil, ClassifyReadError(err, "pods on "+targetDesc)
		}

		target := pkgactions.ResolvedTarget{Name: node.Name, UID: uid, APIVersion: "v1"}
		nodeRef := targetObjectRef("v1", "Node", "", node.Name, uid)
		var changes []pkgactions.Change
		if !node.Spec.Unschedulable {
			changes = append(changes, pkgactions.Change{
				Object:     nodeRef,
				ChangeType: pkgactions.ChangeTypeUpdate,
				Deltas:     []pkgactions.Delta{{Path: "/spec/unschedulable", Before: false, After: true}},
			})
		}
		// Only skipped Pods that block completion are bound: DaemonSet, mirror and
		// terminal Pods may come and go between preview and execute.
		blocking := []string{}
		approved := []types.UID{}
		var mayBlock, terminating int
		for _, pod := range plan.Pods {
			if pod.Outcome == k8score.DrainOutcomeSkip {
				if pod.BlocksDrain() {
					blocking = append(blocking, pod.Namespace+"/"+pod.Name)
				}
				continue
			}
			if pod.Outcome == k8score.DrainOutcomeMayBlock {
				mayBlock++
			}
			// A terminating Pod is leaving anyway and may be gone by execute, so it is
			// not bound; the drain still waits for it without sending a redundant eviction.
			if pod.Terminating {
				terminating++
				continue
			}
			if msg, refused := k8s.BlockedRefusal(auth.UserFromContext(ctx), pod.Namespace, "create", "", "pods", "eviction", pod.Name); refused {
				return nil, ErrForbidden("Cannot drain "+node.Name+" because it would evict "+pod.Namespace+"/"+pod.Name+". "+msg, nil)
			}
			approved = append(approved, pod.UID)
			changes = append(changes, pkgactions.Change{
				Object:     pkgactions.ObjectRef{APIVersion: "v1", Kind: "Pod", Namespace: pod.Namespace, Name: pod.Name, UID: string(pod.UID)},
				ChangeType: pkgactions.ChangeTypeEvict,
				Deltas:     []pkgactions.Delta{},
			})
		}
		evictions := len(approved)
		noop := node.Spec.Unschedulable && evictions == 0 && terminating == 0 && len(blocking) == 0
		inputs := map[string]any{
			"unschedulable": node.Spec.Unschedulable,
			"blockingPods":  blocking,
		}
		digestParams := map[string]any{"force": p.Force, "deleteEmptyDirData": p.DeleteEmptyDirData}
		opts := nodeDrainOptions(p)
		opts.ApprovedPodUIDs = approved

		summary := fmt.Sprintf("Drain Node %s: cordon it, evict %s and leave %d in place", node.Name, podCount(evictions), plan.Summary.Skip)
		if terminating > 0 {
			summary = fmt.Sprintf("Drain Node %s: cordon it, evict %s, wait for %s already terminating and leave %d in place", node.Name, podCount(evictions), podCount(terminating), plan.Summary.Skip)
		}

		return &PreparedAction{
			Target:        target,
			Summary:       summary,
			Changes:       changes,
			Warnings:      nodeDrainWarnings(plan, mayBlock, len(blocking)),
			Detail:        plan,
			Preconditions: []Precondition{{Object: nodeRef, Strategy: PreconditionUIDOnly, UID: uid}},
			DigestInput:   buildDigestInput(def, target, digestParams, changes, inputs),
			Noop:          noop,
			TargetObject:  node,
			State:         opts,
		}, nil
	}

	def.Dispatch = func(ctx context.Context, call ActionCall, prepared *PreparedAction, _ string, pres []Precondition, _ string) (*ExecuteResult, error) {
		opts := prepared.State.(k8score.DrainOptions)
		opts.WaitForDeletion = true
		opts.Timeout = nodeDrainTimeout
		opts.SkipCordon = true
		// Cordoning here first, guarded by the approved Node UID, lets a refused
		// cordon report not_dispatched, while any failure after it is known to
		// leave the node cordoned.
		patch := fmt.Sprintf(`{"metadata":{"uid":%q},"spec":{"unschedulable":true}}`, pres[0].UID)
		cordoned, err := call.TypedClient.CoreV1().Nodes().Patch(ctx, call.Target.Name, types.MergePatchType, []byte(patch), metav1.PatchOptions{})
		if err != nil {
			return nil, ClassifyPreconditionedWriteError(err, "Node "+call.Target.Name)
		}
		if string(cordoned.UID) != pres[0].UID || !cordoned.Spec.Unschedulable {
			return nil, ErrDispatchUnknown("the cordon of Node "+call.Target.Name+" was not stored as sent, so no pods were evicted; inspect the node before retrying", nil)
		}
		// Re-check removal and NVSentinel ownership against the live Node returned by
		// the cordon patch so evictions do not race a remover or node-drainer that took
		// ownership between Prepare and Dispatch.
		now := call.Now
		if now.IsZero() {
			now = time.Now()
		}
		if health.NodeLifecycle(cordoned, now).RemoverDrains() {
			return nil, ErrDispatchUnknown("Node "+call.Target.Name+" is cordoned, but no pods were evicted because the node is being removed; inspect it before retrying", nil)
		}
		if health.NVSentinelDrainOwned(cordoned.Annotations, cordoned.Labels) {
			return nil, ErrDispatchUnknown("Node "+call.Target.Name+" is cordoned, but no pods were evicted because NVSentinel now owns draining it; inspect it before retrying", nil)
		}
		result, err := k8score.DrainNode(ctx, call.TypedClient, call.Target.Name, opts)
		if err != nil {
			return nil, ErrDispatchUnknown("Node "+call.Target.Name+" is cordoned, but the drain failed before evicting its pods; inspect them before retrying", err)
		}
		if len(result.UnapprovedPods) > 0 {
			return nil, ErrDispatchUnknown("Node "+call.Target.Name+" is cordoned, but no pods were evicted: pods not in the approved drain are on it now: "+cappedList(result.UnapprovedPods)+"; preview the drain again", nil)
		}
		switch result.Outcome {
		case k8score.DrainComplete:
			return &ExecuteResult{
				Outcome: pkgactions.OutcomeApplied,
				Effects: []pkgactions.Effect{{Object: pres[0].Object, ResourceVersion: cordoned.ResourceVersion, Generation: cordoned.Generation}},
			}, nil
		case k8score.DrainUnconfirmed:
			return &ExecuteResult{Outcome: pkgactions.OutcomeAccepted}, nil
		default:
			if partial, msg := reconcileDrainPartialOutcome(ctx, call.TypedClient, call.Target.Name, opts, result); partial != nil {
				return nil, ErrPartiallyApplied(msg, partial)
			}
			return nil, ErrDispatchUnknown(drainIncompleteMessage(call.Target.Name, result), nil)
		}
	}

	return e.Register(def)
}

func nodeDrainWarnings(plan *k8score.DrainPlan, mayBlock, leftBehind int) []pkgactions.Warning {
	var out []pkgactions.Warning
	if mayBlock > 0 {
		out = append(out, pkgactions.Warning{Code: "pdb_may_block", Severity: pkgactions.WarningSeverityWarn,
			Message: fmt.Sprintf("PodDisruptionBudgets may block evicting %s; the drain retries them until its deadline", podCount(mayBlock))})
	}
	if !plan.PDBsEvaluated {
		out = append(out, pkgactions.Warning{Code: "pdb_unchecked", Severity: pkgactions.WarningSeverityWarn,
			Message: "some PodDisruptionBudgets could not be read; Kubernetes still enforces them at eviction time"})
	}
	if leftBehind > 0 {
		out = append(out, pkgactions.Warning{Code: "pods_left_on_node", Severity: pkgactions.WarningSeverityWarn,
			Message: fmt.Sprintf("%s would stay on the node with these options, so the drain would end incomplete", podCount(leftBehind))})
	}
	return out
}

func drainIncompleteMessage(node string, r *k8score.DrainResult) string {
	var failed []string
	for _, e := range r.Errors {
		// Each entry is "namespace/name: <Kubernetes error>"; only the pod is
		// returned, since the error text can carry admission or policy details.
		podName, _, _ := strings.Cut(e, ": ")
		failed = append(failed, podName)
	}
	var left []string
	for _, d := range r.SkippedPods {
		if d.BlocksDrain() {
			left = append(left, d.Namespace+"/"+d.Name+" ("+d.Reason+")")
		}
	}
	return formatDrainIncompleteMessage(node, len(r.EvictedPods), r.PendingPods, failed, left)
}

func formatDrainIncompleteMessage(node string, evictedCount int, pending, failed, left []string) string {
	accepted := fmt.Sprintf("%d evictions were", evictedCount)
	if evictedCount == 1 {
		accepted = "1 eviction was"
	}
	parts := []string{fmt.Sprintf("drain of Node %s is incomplete: the node is cordoned and %s accepted", node, accepted)}
	if len(pending) > 0 {
		parts = append(parts, "still on the node: "+cappedList(pending))
	}
	if len(failed) > 0 {
		parts = append(parts, "evictions that failed: "+cappedList(failed))
	}
	if len(left) > 0 {
		parts = append(parts, "left in place: "+cappedList(left))
	}
	return strings.Join(parts, "; ")
}

func drainPartialMessage(node string, evictedCount int, remaining []pkgactions.RemainingObject) string {
	var pending, failed, left []string
	for _, item := range remaining {
		name := item.Object.Namespace + "/" + item.Object.Name
		switch item.State {
		case pkgactions.RemainingTerminating:
			pending = append(pending, name)
		case pkgactions.RemainingPDBBlocked, pkgactions.RemainingNotAttempted:
			failed = append(failed, name)
		case pkgactions.RemainingLeftInPlace:
			left = append(left, name+" ("+item.Reason+")")
		}
	}
	return formatDrainIncompleteMessage(node, evictedCount, pending, failed, left)
}

// reconcileDrainPartialOutcome verifies candidate remaining pods against a final
// node pod listing so pods that finished or disappeared during the drain wait are
// never reported as still blocking. Any failed check or unaccounted blocking pod
// falls back to dispatch_unknown (nil).
func reconcileDrainPartialOutcome(
	ctx context.Context,
	client kubernetes.Interface,
	nodeName string,
	opts k8score.DrainOptions,
	r *k8score.DrainResult,
) (*pkgactions.PartialOutcome, string) {
	candidates := drainPartialCandidates(r)
	if len(candidates) == 0 {
		return nil, ""
	}
	finalCtx, cancel := context.WithTimeout(ctx, nodeDrainFinalCheckTimeout)
	defer cancel()
	list, err := client.CoreV1().Pods("").List(finalCtx, metav1.ListOptions{
		FieldSelector: "spec.nodeName=" + nodeName,
	})
	if err != nil {
		return nil, ""
	}
	present := make(map[types.UID]bool, len(list.Items))
	candidateUIDs := make(map[types.UID]struct{}, len(candidates))
	for _, c := range candidates {
		candidateUIDs[types.UID(c.Object.UID)] = struct{}{}
	}
	for i := range list.Items {
		pod := list.Items[i]
		if pod.Status.Phase == corev1.PodSucceeded || pod.Status.Phase == corev1.PodFailed {
			continue
		}
		present[pod.UID] = pod.DeletionTimestamp != nil
		if _, known := candidateUIDs[pod.UID]; !known {
			decision := k8score.ClassifyPodForDrain(pod, opts, nil)
			if decision.Outcome != k8score.DrainOutcomeSkip || decision.BlocksDrain() {
				return nil, ""
			}
		}
	}
	reconciled := make([]pkgactions.RemainingObject, 0, len(candidates))
	for _, c := range candidates {
		deleting, ok := present[types.UID(c.Object.UID)]
		if !ok {
			continue
		}
		if c.State == pkgactions.RemainingTerminating && !deleting {
			return nil, ""
		}
		if deleting && c.State != pkgactions.RemainingTerminating {
			c.State = pkgactions.RemainingTerminating
			c.Reason = ""
		}
		reconciled = append(reconciled, c)
	}
	partial := finishPartialOutcome(reconciled)
	if partial == nil {
		return nil, ""
	}
	return partial, drainPartialMessage(nodeName, len(r.EvictedPods), reconciled)
}

// drainPartialOutcome lists the pods an incomplete drain left on the node, or
// returns nil when any of them may have been evicted without Radar knowing:
// an eviction with an unknown result, a pod still on the node that is not being
// deleted after its eviction was reported accepted, pods the final check could
// not see, or pods outside the approval.
func drainPartialOutcome(r *k8score.DrainResult) *pkgactions.PartialOutcome {
	return finishPartialOutcome(drainPartialCandidates(r))
}

func drainPartialCandidates(r *k8score.DrainResult) []pkgactions.RemainingObject {
	if r.Outcome != k8score.DrainIncomplete || len(r.UnconfirmedPods) > 0 || r.VerificationError != "" || len(r.UnapprovedPods) > 0 {
		return nil
	}
	pod := func(ns, name string, uid types.UID) pkgactions.ObjectRef {
		return pkgactions.ObjectRef{APIVersion: "v1", Kind: "Pod", Namespace: ns, Name: name, UID: string(uid)}
	}
	var remaining []pkgactions.RemainingObject
	for _, f := range r.EvictionFailures {
		var state pkgactions.RemainingState
		switch f.Reason {
		case k8score.DrainEvictionPDBBlocked:
			state = pkgactions.RemainingPDBBlocked
		case k8score.DrainEvictionNotAttempted:
			state = pkgactions.RemainingNotAttempted
		default:
			return nil
		}
		remaining = append(remaining, pkgactions.RemainingObject{Object: pod(f.Namespace, f.Name, f.UID), State: state})
	}
	for _, p := range r.PendingPodRefs {
		if !p.Deleting {
			return nil
		}
		remaining = append(remaining, pkgactions.RemainingObject{Object: pod(p.Namespace, p.Name, p.UID), State: pkgactions.RemainingTerminating})
	}
	for _, d := range r.SkippedPods {
		if d.BlocksDrain() {
			remaining = append(remaining, pkgactions.RemainingObject{Object: pod(d.Namespace, d.Name, d.UID), State: pkgactions.RemainingLeftInPlace, Reason: d.Reason})
		}
	}
	return remaining
}

func finishPartialOutcome(remaining []pkgactions.RemainingObject) *pkgactions.PartialOutcome {
	if len(remaining) == 0 {
		return nil
	}
	slices.SortFunc(remaining, func(a, b pkgactions.RemainingObject) int {
		return cmp.Or(strings.Compare(a.Object.Namespace, b.Object.Namespace), strings.Compare(a.Object.Name, b.Object.Name))
	})
	out := &pkgactions.PartialOutcome{Remaining: remaining, RemainingTotal: len(remaining)}
	if len(remaining) > pkgactions.MaxPartialRemaining {
		out.Remaining = remaining[:pkgactions.MaxPartialRemaining]
	}
	return out
}

func podCount(n int) string {
	if n == 1 {
		return "1 pod"
	}
	return fmt.Sprintf("%d pods", n)
}

func cappedList(items []string) string {
	if len(items) <= maxDrainMessagePods {
		return strings.Join(items, ", ")
	}
	return fmt.Sprintf("%s and %d more", strings.Join(items[:maxDrainMessagePods], ", "), len(items)-maxDrainMessagePods)
}
