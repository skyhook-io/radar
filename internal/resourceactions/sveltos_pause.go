package resourceactions

import (
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/skyhook-io/radar/pkg/k8score"
	pkgactions "github.com/skyhook-io/radar/pkg/resourceactions"
	"github.com/skyhook-io/radar/pkg/sveltos"
)

func prepareSveltosPause(def ActionDefinition, live *unstructured.Unstructured, spec map[string]any, target pkgactions.ResolvedTarget, ref pkgactions.ObjectRef, state preparedPauseState, specHash string) *PreparedAction {
	const key = sveltos.PauseAnnotation
	value, paused := live.GetAnnotations()[key]
	pause := def.Key.Verb == "pause"
	deleting := !live.GetDeletionTimestamp().IsZero()
	state.write = pauseWrite{}
	var deltas []pkgactions.Delta
	if pause != paused {
		delta := pkgactions.Delta{Path: k8score.JSONPointer("metadata", "annotations", key)}
		if pause {
			yes := "true"
			state.write[key] = &yes
			delta.After = yes
		} else {
			state.write[key] = nil
			delta.Before = "<present>"
		}
		deltas = []pkgactions.Delta{delta}
	}
	changes := []pkgactions.Change{{Object: ref, ChangeType: pkgactions.ChangeTypeUpdate, Deltas: deltas}}
	inputs := map[string]any{"specHash": specHash, "paused": paused, "annotation": value, "deleting": deleting}
	summary := "This profile isn't paused."
	switch {
	case pause && paused:
		summary = "This profile is already paused."
	case pause && spec["syncMode"] == "DryRun":
		summary = "Sveltos stops checking for new matches. Deployed resources stay in place."
	case pause && spec["syncMode"] == "OneTime":
		summary = "Sveltos stops new deployments. Deployments in progress may still finish."
	case pause:
		summary = "Deployed resources stay in place. Sveltos stops rolling out profile edits."
	case paused && deleting:
		summary = "This profile is being deleted. Resuming can let cleanup remove deployed resources."
	case paused && spec["syncMode"] == "DryRun":
		summary = "Sveltos refreshes previews without deploying changes."
	case paused && spec["syncMode"] == "OneTime":
		summary = "Sveltos can start or finish deployments right away. Clusters that no longer match may lose deployed resources."
	case paused:
		summary = "Changes can reach matching clusters right away."
		if spec["stopMatchingBehavior"] != "LeavePolicies" {
			summary += " Clusters that no longer match may lose deployed resources."
		}
	}
	if !pause && paused && !deleting && spec["syncMode"] == "ContinuousWithDriftDetection" {
		summary += " Changes made directly on the clusters can be overwritten."
	}
	return &PreparedAction{
		Target:        target,
		Summary:       summary,
		Changes:       changes,
		Preconditions: []Precondition{{Object: ref, Strategy: PreconditionResourceVersion, UID: target.UID, ResourceVersion: live.GetResourceVersion()}},
		DigestInput:   buildDigestInput(def, target, map[string]any{}, changes, inputs),
		Noop:          pause == paused,
		TargetObject:  live,
		State:         state,
	}
}
