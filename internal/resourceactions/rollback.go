package resourceactions

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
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
	apiVersion string
	targetUID  types.UID
	plan       *k8score.DeploymentRollbackPlan
}

func registerRollbackAction(e *Engine) error {
	key := ActionKey{Group: "apps", Kind: "Deployment", Action: "rollback"}
	id := key.ID()

	def := ActionDefinition{
		Key:              key,
		ActionVersion:    1,
		Family:           FamilyWorkloadRollback,
		Scope:            pkgactions.ScopeNamespaced,
		Observe:          false,
		ParametersSchema: pkgactions.RollbackParametersSchema,
		PreviewPermissions: []Permission{
			{Group: "apps", Resource: "deployments", Verb: "get"},
			{Group: "apps", Resource: "replicasets", Verb: "list"},
		},
		ExecutePermissions: []Permission{
			{Group: "apps", Resource: "deployments", Verb: "patch"},
		},
		DecodeParams: func(raw json.RawMessage) (any, error) {
			return pkgactions.DecodeRollbackParams(raw)
		},
		ValidateGuard: func(pre pkgactions.Precondition) error {
			if pre.Strategy != pkgactions.PreconditionResourceVersion {
				return fmt.Errorf("%s requires %q precondition strategy", id, pkgactions.PreconditionResourceVersion)
			}
			return nil
		},
	}

	def.Prepare = func(ctx context.Context, call ActionCall, rawParams any) (*PreparedAction, error) {
		params := rawParams.(pkgactions.RollbackParams)
		gvr, apiVersion, err := def.ResolveTargetGVR(call.ResolveGVR)
		if err != nil {
			return nil, err
		}
		targetDesc := fmt.Sprintf("Deployment %s/%s", call.Target.Namespace, call.Target.Name)
		live, err := call.Client.Resource(gvr).Namespace(call.Target.Namespace).Get(ctx, call.Target.Name, metav1.GetOptions{})
		if err != nil {
			return nil, ClassifyReadError(err, targetDesc)
		}
		uid := string(live.GetUID())
		if call.ExpectedUID != "" && uid != call.ExpectedUID {
			return nil, ErrTargetReplaced(targetDesc + " was replaced after preview")
		}
		if uid == "" {
			return nil, ErrActionNotApplicable(targetDesc+" has no metadata.uid", nil)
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

		objRef := pkgactions.ObjectRef{
			APIVersion: apiVersion,
			Kind:       "Deployment",
			Namespace:  call.Target.Namespace,
			Name:       call.Target.Name,
			UID:        uid,
		}
		deltas := make([]pkgactions.Delta, 0, len(plan.Diff.ImageChanges))
		for _, img := range plan.Diff.ImageChanges {
			deltas = append(deltas, pkgactions.Delta{
				Path:   "/spec/template/spec/containers/" + img.Container + "/image",
				Before: img.Before,
				After:  img.After,
			})
		}

		summary := fmt.Sprintf("Roll back Deployment %s/%s to revision %d (ReplicaSet %s)", call.Target.Namespace, call.Target.Name, params.Revision, plan.ReplicaSetName)
		if plan.SameTemplate {
			summary = fmt.Sprintf("Deployment %s/%s already runs the pod template of revision %d (no-op)", call.Target.Namespace, call.Target.Name, params.Revision)
		}

		// Hash the exact unstructured template & annotation maps the patch writes
		// while keeping raw templates and annotation values out of all public fields.
		return &PreparedAction{
			Target: pkgactions.ResolvedTarget{
				Namespace:  call.Target.Namespace,
				Name:       call.Target.Name,
				UID:        uid,
				APIVersion: apiVersion,
			},
			Summary: summary,
			Changes: []pkgactions.Change{{
				Object:     objRef,
				ChangeType: pkgactions.ChangeTypeUpdate,
				Deltas:     deltas,
			}},
			Detail: rollbackPreviewDetail{
				Revision:              plan.Revision,
				ReplicaSetName:        plan.ReplicaSetName,
				ReplicaSetUID:         string(plan.ReplicaSetUID),
				ChangedSections:       plan.Diff.ChangedSections,
				ImageChanges:          plan.Diff.ImageChanges,
				ChangedAnnotationKeys: plan.Diff.ChangedAnnotationKeys,
			},
			Preconditions: []pkgactions.Precondition{{
				Object:          objRef,
				Strategy:        pkgactions.PreconditionResourceVersion,
				UID:             uid,
				ResourceVersion: live.GetResourceVersion(),
			}},
			DigestInput: pkgactions.DigestInput{
				Version:       pkgactions.ContractVersion,
				ActionID:      id,
				ActionVersion: def.ActionVersion,
				Target: pkgactions.DigestTarget{
					Group:      "apps",
					Kind:       "Deployment",
					Namespace:  call.Target.Namespace,
					Name:       call.Target.Name,
					UID:        uid,
					APIVersion: apiVersion,
				},
				Parameters: map[string]any{"revision": params.Revision},
				Changes: []pkgactions.DigestChange{{
					Object: pkgactions.DigestObject{
						APIVersion: apiVersion,
						Kind:       "Deployment",
						Namespace:  call.Target.Namespace,
						Name:       call.Target.Name,
						UID:        uid,
					},
					ChangeType: pkgactions.ChangeTypeUpdate,
					Deltas:     []pkgactions.DigestDelta{},
				}},
				Inputs: map[string]any{
					"replicaSetName":    plan.ReplicaSetName,
					"replicaSetUid":     string(plan.ReplicaSetUID),
					"liveTemplate":      plan.LiveTemplate,
					"targetTemplate":    plan.TargetTemplate,
					"liveAnnotations":   plan.LiveNonKeptAnnotations,
					"targetAnnotations": plan.TargetNonKeptAnnotations,
					"noop":              plan.SameTemplate,
				},
			},
			Noop: plan.SameTemplate,
			State: preparedRollbackState{
				apiVersion: apiVersion,
				targetUID:  types.UID(uid),
				plan:       plan,
			},
		}, nil
	}

	def.Dispatch = func(ctx context.Context, call ActionCall, prepared *PreparedAction, fp pkgactions.FromPreview, _ string) (*ExecuteResult, error) {
		st := prepared.State.(preparedRollbackState)
		pre := fp.Preconditions[0]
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
			return nil, ClassifyPreconditionedWriteError(err, targetDesc)
		}
		if !k8score.ConfirmDeploymentRollbackStored(updated, st.targetUID, st.plan.TargetTemplate, st.plan.RestoredAnnotations) {
			return nil, ErrDispatchUnknown("Kubernetes accepted the rollback write for "+targetDesc+" but did not confirm the expected template and annotations", nil)
		}
		return &ExecuteResult{
			HTTPStatus: http.StatusOK,
			Outcome:    pkgactions.OutcomeApplied,
			Effects: []pkgactions.Effect{{
				Object: pkgactions.ObjectRef{
					APIVersion: st.apiVersion,
					Kind:       "Deployment",
					Namespace:  updated.GetNamespace(),
					Name:       updated.GetName(),
					UID:        string(updated.GetUID()),
				},
				ResourceVersion: updated.GetResourceVersion(),
				Generation:      updated.GetGeneration(),
			}},
		}, nil
	}

	return e.Register(def)
}
