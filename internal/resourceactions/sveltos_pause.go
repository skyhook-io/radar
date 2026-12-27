package resourceactions

import (
	"fmt"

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
		summary = "In DryRun, Sveltos stops checking for new matches and deploys nothing. Before Sveltos 1.19, previews for existing clusters can still refresh."
	case pause && spec["syncMode"] == "OneTime":
		summary = "Sveltos stops deploying to newly matching clusters. What is already deployed stays. Before Sveltos 1.19, deployments already in progress can still finish."
	case pause:
		summary = "Sveltos stops deploying this profile's changes and leaves deployed resources in place. Before Sveltos 1.19, clusters that already have the profile can still apply changes from its ConfigMaps, Secrets and Flux sources, retry failures and correct drift if drift detection is enabled."
	case paused && deleting:
		summary = "This profile is being deleted. Before Sveltos 1.19, resuming lets the deletion finish, which can remove what the profile deployed."
	case paused && spec["syncMode"] == "DryRun":
		summary = "Sveltos previews changes again for every matching cluster. In DryRun it deploys nothing."
	case paused && spec["syncMode"] == "OneTime":
		summary = "Sveltos can start or finish OneTime deployments right away but skips completed ones on clusters that still match. Clusters that no longer match can lose what the profile deployed."
	case paused:
		summary = "Changes made while paused can reach every matching cluster right away. Clusters that no longer match can lose what the profile deployed."
	}
	if !pause && paused && !deleting && spec["syncMode"] == "ContinuousWithDriftDetection" {
		summary += " Changes made directly on the clusters can be overwritten."
	}
	raw, _, _ := unstructured.NestedFieldNoCopy(live.Object, "status", "matchingClusters")
	if matches, ok := raw.([]any); ok {
		if len(matches) == 1 {
			summary += " This profile last matched 1 cluster."
		} else {
			summary += fmt.Sprintf(" This profile last matched %d clusters.", len(matches))
		}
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
