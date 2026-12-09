package resourceactions

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/skyhook-io/radar/pkg/k8score"
	pkgactions "github.com/skyhook-io/radar/pkg/resourceactions"
)

// The execute route runs under the API's 60-second request timeout, so the
// drain (evictions plus the wait for the pods to leave) must finish well inside it.
const nodeDrainTimeout = 45 * time.Second

const maxDrainMessagePods = 10

func init() {
	registerEngineActions(registerNodeDrainAction)
}

func nodeDrainOptions(p pkgactions.DrainParams) k8score.DrainOptions {
	return k8score.DrainOptions{IgnoreDaemonSets: true, Force: p.Force, DeleteEmptyDirData: p.DeleteEmptyDirData}
}

// NodeDrainEvictionNamespaces returns the sorted namespaces of the pods a drain
// could evict under any option set (force and emptyDir deletion on).
func NodeDrainEvictionNamespaces(pods []corev1.Pod) []string {
	opts := nodeDrainOptions(pkgactions.DrainParams{Force: true, DeleteEmptyDirData: true})
	var out []string
	for _, pod := range pods {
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
		skipped := []string{}
		var leftBehind, mayBlock int
		for _, pod := range plan.Pods {
			if pod.Outcome == k8score.DrainOutcomeSkip {
				skipped = append(skipped, pod.Namespace+"/"+pod.Name)
				if pod.BlocksDrain() {
					leftBehind++
				}
				continue
			}
			if pod.Outcome == k8score.DrainOutcomeMayBlock {
				mayBlock++
			}
			changes = append(changes, pkgactions.Change{
				Object:     pkgactions.ObjectRef{APIVersion: "v1", Kind: "Pod", Namespace: pod.Namespace, Name: pod.Name},
				ChangeType: pkgactions.ChangeTypeEvict,
				Deltas:     []pkgactions.Delta{},
			})
		}
		evictions := plan.Summary.Evict + plan.Summary.MayBlock
		noop := node.Spec.Unschedulable && evictions == 0
		inputs := map[string]any{
			"unschedulable": node.Spec.Unschedulable,
			"skippedPods":   skipped,
		}
		digestParams := map[string]any{"force": p.Force, "deleteEmptyDirData": p.DeleteEmptyDirData}

		return &PreparedAction{
			Target:        target,
			Summary:       fmt.Sprintf("Drain Node %s: cordon it, evict %d pods and leave %d in place", node.Name, evictions, plan.Summary.Skip),
			Changes:       changes,
			Warnings:      nodeDrainWarnings(plan, mayBlock, leftBehind),
			Detail:        plan,
			Preconditions: []Precondition{{Object: nodeRef, Strategy: PreconditionUIDOnly, UID: uid}},
			DigestInput:   buildDigestInput(def, target, digestParams, changes, inputs),
			Noop:          noop,
			TargetObject:  node,
			State:         nodeDrainOptions(p),
		}, nil
	}

	def.Dispatch = func(ctx context.Context, call ActionCall, prepared *PreparedAction, _ string, pres []Precondition, _ string) (*ExecuteResult, error) {
		opts := prepared.State.(k8score.DrainOptions)
		opts.WaitForDeletion = true
		opts.Timeout = nodeDrainTimeout
		result, err := k8score.DrainNode(ctx, call.TypedClient, call.Target.Name, opts)
		if err != nil {
			return nil, ClassifyPreconditionedWriteError(err, "Node "+call.Target.Name)
		}
		switch result.Outcome {
		case k8score.DrainComplete:
			return &ExecuteResult{
				Outcome: pkgactions.OutcomeApplied,
				Effects: []pkgactions.Effect{{Object: pres[0].Object}},
			}, nil
		case k8score.DrainUnconfirmed:
			return &ExecuteResult{Outcome: pkgactions.OutcomeAccepted}, nil
		default:
			return nil, ErrDispatchUnknown(drainIncompleteMessage(call.Target.Name, result), nil)
		}
	}

	return e.Register(def)
}

func nodeDrainWarnings(plan *k8score.DrainPlan, mayBlock, leftBehind int) []pkgactions.Warning {
	var out []pkgactions.Warning
	if mayBlock > 0 {
		out = append(out, pkgactions.Warning{Code: "pdb_may_block", Severity: pkgactions.WarningSeverityWarn,
			Message: fmt.Sprintf("PodDisruptionBudgets may block evicting %d pods; the drain retries them until its deadline", mayBlock)})
	}
	if !plan.PDBsEvaluated {
		out = append(out, pkgactions.Warning{Code: "pdb_unchecked", Severity: pkgactions.WarningSeverityWarn,
			Message: "some PodDisruptionBudgets could not be read; Kubernetes still enforces them at eviction time"})
	}
	if leftBehind > 0 {
		out = append(out, pkgactions.Warning{Code: "pods_left_on_node", Severity: pkgactions.WarningSeverityWarn,
			Message: fmt.Sprintf("%d pods would stay on the node with these options, so the drain would end incomplete", leftBehind)})
	}
	return out
}

func drainIncompleteMessage(node string, r *k8score.DrainResult) string {
	parts := []string{fmt.Sprintf("drain of Node %s is incomplete: the node is cordoned and %d evictions were accepted", node, len(r.EvictedPods))}
	if len(r.PendingPods) > 0 {
		parts = append(parts, "still on the node: "+cappedList(r.PendingPods))
	}
	if len(r.Errors) > 0 {
		parts = append(parts, "evictions that failed: "+cappedList(r.Errors))
	}
	var left []string
	for _, d := range r.SkippedPods {
		if d.BlocksDrain() {
			left = append(left, d.Namespace+"/"+d.Name+" ("+d.Reason+")")
		}
	}
	if len(left) > 0 {
		parts = append(parts, "left in place: "+cappedList(left))
	}
	return strings.Join(parts, "; ")
}

func cappedList(items []string) string {
	if len(items) <= maxDrainMessagePods {
		return strings.Join(items, ", ")
	}
	return fmt.Sprintf("%s and %d more", strings.Join(items[:maxDrainMessagePods], ", "), len(items)-maxDrainMessagePods)
}
