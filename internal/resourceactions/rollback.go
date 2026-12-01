package resourceactions

import (
	"context"
	"errors"
	"fmt"
	"strconv"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"

	"github.com/skyhook-io/radar/pkg/k8score"
	pkgactions "github.com/skyhook-io/radar/pkg/resourceactions"
)

func init() {
	registerEngineActions(registerRollbackAction)
}

type rollbackPreviewDetail struct {
	Revision              int64                                   `json:"revision"`
	ReplicaSetName        string                                  `json:"replicaSetName"`
	ReplicaSetUID         string                                  `json:"replicaSetUid"`
	ChangedSections       []string                                `json:"changedSections,omitempty"`
	ImageChanges          []k8score.DeploymentRollbackImageChange `json:"imageChanges,omitempty"`
	ChangedAnnotationKeys []string                                `json:"changedAnnotationKeys,omitempty"`
}

type preparedRollbackState struct {
	gvr        schema.GroupVersionResource
	apiVersion string
	targetUID  types.UID
	plan       *k8score.DeploymentRollbackPlan
}

func registerRollbackAction(e *Engine) error {
	def, err := e.newAction(pkgactions.ActionDeploymentRollback)
	if err != nil {
		return err
	}
	def.Permissions = []Permission{
		{Group: "apps", Resource: "deployments", Verb: "get"},
		{Group: "apps", Resource: "replicasets", Verb: "list"},
		{Group: "apps", Resource: "deployments", Verb: "patch"},
	}
	def.ValidateGuard = requireStrategyGuard(def.ID, PreconditionResourceVersion)

	def.Prepare = func(ctx context.Context, call ActionCall, rawParams any) (*PreparedAction, error) {
		params := rawParams.(pkgactions.RollbackParams)
		gvr, apiVersion, live, uid, err := fetchDynamicTarget(ctx, def, call)
		if err != nil {
			return nil, err
		}
		targetDesc := fmt.Sprintf("Deployment %s/%s", call.Target.Namespace, call.Target.Name)
		if !live.GetDeletionTimestamp().IsZero() {
			return nil, ErrActionNotApplicable(targetDesc+" is terminating", nil)
		}

		wm := k8score.NewWorkloadManager(call.Client, nil)
		plan, err := wm.PrepareDeploymentRollbackPlan(ctx, live, params.Revision)
		if err != nil {
			switch {
			case errors.Is(err, k8score.ErrWorkloadPaused), errors.Is(err, k8score.ErrWorkloadTerminating):
				return nil, ErrActionNotApplicable(err.Error(), err)
			case errors.Is(err, k8score.ErrRollbackRevisionNotFound):
				return nil, ErrTargetNotFound(fmt.Sprintf("revision %d of %s was not found", params.Revision, targetDesc), err)
			case errors.Is(err, k8score.ErrInvalidRollbackRevision):
				return nil, ErrInvalidRequest(err.Error())
			default:
				return nil, ClassifyReadError(err, "ReplicaSets for "+targetDesc)
			}
		}

		replicas, err := readNormalizedReplicas(live.Object, targetDesc)
		if err != nil {
			return nil, err
		}
		strategy, err := readOptionalMapField(live.Object, "spec", "strategy")
		if err != nil {
			return nil, ErrActionNotApplicable(targetDesc+" has an unreadable /spec/strategy", err)
		}

		target := pkgactions.ResolvedTarget{Namespace: call.Target.Namespace, Name: call.Target.Name, UID: uid, APIVersion: apiVersion}
		objRef := targetObjectRef(apiVersion, "Deployment", call.Target.Namespace, call.Target.Name, uid)

		noop := plan.SameTemplateExact
		summary := fmt.Sprintf("Roll back Deployment %s/%s to revision %d (ReplicaSet %s)", call.Target.Namespace, call.Target.Name, params.Revision, plan.ReplicaSetName)
		changes := []pkgactions.Change{{Object: objRef, ChangeType: pkgactions.ChangeTypeUpdate, Deltas: rollbackImageDeltas(plan)}}
		detail := rollbackPreviewDetail{
			Revision:              plan.Revision,
			ReplicaSetName:        plan.ReplicaSetName,
			ReplicaSetUID:         string(plan.ReplicaSetUID),
			ChangedSections:       plan.Diff.ChangedSections,
			ImageChanges:          plan.Diff.ImageChanges,
			ChangedAnnotationKeys: plan.Diff.ChangedAnnotationKeys,
		}
		if noop {
			summary = fmt.Sprintf("Deployment %s/%s already runs the pod template of revision %d (no-op)", call.Target.Namespace, call.Target.Name, params.Revision)
			changes = []pkgactions.Change{}
			detail = rollbackPreviewDetail{
				Revision:       plan.Revision,
				ReplicaSetName: plan.ReplicaSetName,
				ReplicaSetUID:  string(plan.ReplicaSetUID),
			}
		}

		digestChanges := []pkgactions.Change{{Object: objRef, ChangeType: pkgactions.ChangeTypeUpdate, Deltas: []pkgactions.Delta{}}}
		return &PreparedAction{
			Target:  target,
			Summary: summary,
			Changes: changes,
			Detail:  detail,
			Preconditions: []Precondition{{
				Object:          objRef,
				Strategy:        PreconditionResourceVersion,
				UID:             uid,
				ResourceVersion: live.GetResourceVersion(),
			}},
			DigestInput: buildDigestInput(def, target, map[string]any{"revision": params.Revision}, digestChanges, map[string]any{
				"replicaSetName":    plan.ReplicaSetName,
				"replicaSetUid":     string(plan.ReplicaSetUID),
				"replicas":          replicas,
				"strategy":          strategy,
				"liveTemplate":      plan.LiveTemplate,
				"targetTemplate":    plan.TargetTemplate,
				"liveAnnotations":   plan.LiveNonKeptAnnotations,
				"targetAnnotations": plan.TargetNonKeptAnnotations,
				"noop":              noop,
			}),
			Noop:         noop,
			TargetObject: live,
			State: preparedRollbackState{
				gvr:        gvr,
				apiVersion: apiVersion,
				targetUID:  types.UID(uid),
				plan:       plan,
			},
		}, nil
	}

	def.Dispatch = func(ctx context.Context, call ActionCall, prepared *PreparedAction, _ string, pres []Precondition, _ string) (*ExecuteResult, error) {
		st := prepared.State.(preparedRollbackState)
		pre := pres[0]
		targetDesc := fmt.Sprintf("Deployment %s/%s", call.Target.Namespace, call.Target.Name)
		wm := k8score.NewWorkloadManager(call.Client, nil)
		updated, err := wm.ApplyDeploymentRollbackPatch(
			ctx,
			call.Target.Namespace,
			call.Target.Name,
			pre.ResourceVersion,
			types.UID(pre.UID),
			st.plan.TargetTemplate,
			st.plan.RestoredAnnotations,
		)
		if err != nil {
			return nil, ClassifyRVGuardedWriteError(err, targetDesc)
		}
		if !k8score.ConfirmDeploymentRollbackStored(updated, st.targetUID, st.plan.TargetTemplate, st.plan.RestoredAnnotations) {
			return nil, ErrDispatchUnknown("Kubernetes accepted the rollback write for "+targetDesc+" but did not confirm the expected template and annotations", nil)
		}
		return &ExecuteResult{
			Outcome: pkgactions.OutcomeApplied,
			Effects: singleObjectEffect(st.apiVersion, "Deployment", updated),
		}, nil
	}

	return e.Register(def)
}

// rollbackImageDeltas reports image edits with the same field on both templates.
// Named image transitions, including additions and moves, are kept in the detail.
func rollbackImageDeltas(plan *k8score.DeploymentRollbackPlan) []pkgactions.Delta {
	deltas := make([]pkgactions.Delta, 0, len(plan.Diff.ImageChanges))
	images := make(map[string]k8score.DeploymentRollbackImageChange, len(plan.Diff.ImageChanges))
	for _, change := range plan.Diff.ImageChanges {
		images[change.Container] = change
	}

	for _, field := range []string{"containers", "initContainers"} {
		live, _, _ := unstructured.NestedFieldNoCopy(plan.LiveTemplate, "spec", field)
		target, _, _ := unstructured.NestedFieldNoCopy(plan.TargetTemplate, "spec", field)
		before, _ := live.([]any)
		after, _ := target.([]any)
		for i := range min(len(before), len(after)) {
			old, _ := before[i].(map[string]any)
			next, _ := after[i].(map[string]any)
			name, _ := old["name"].(string)
			change, changed := images[name]
			if !changed || next["name"] != name || old["image"] != change.Before || next["image"] != change.After {
				continue
			}
			deltas = append(deltas, pkgactions.Delta{
				Path:   k8score.JSONPointer("spec", "template", "spec", field, strconv.Itoa(i), "image"),
				Before: change.Before,
				After:  change.After,
			})
		}
	}
	return deltas
}
