package resourceactions

import (
	"context"
	"fmt"
	"net/http"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"

	"github.com/skyhook-io/radar/pkg/k8score"
	pkgactions "github.com/skyhook-io/radar/pkg/resourceactions"
	"github.com/skyhook-io/radar/pkg/rollouts"
)

func init() {
	registerEngineActions(registerRestartActions)
}

var (
	nativeRestartPath  = []string{"spec", "template", "metadata", "annotations", k8score.RestartedAtAnnotation}
	rolloutRestartPath = []string{"spec", rollouts.RestartAtField}
)

type preparedRestartState struct {
	gvr        schema.GroupVersionResource
	apiVersion string
	targetUID  string
}

func registerRestartActions(e *Engine) error {
	for _, spec := range []struct {
		kind     string
		resource string
	}{
		{"Deployment", "deployments"},
		{"StatefulSet", "statefulsets"},
		{"DaemonSet", "daemonsets"},
	} {
		if err := e.Register(buildNativeRestartAction(spec.kind, spec.resource)); err != nil {
			return err
		}
	}
	return e.Register(buildRolloutRestartAction())
}

func buildNativeRestartAction(kind, resource string) ActionDefinition {
	key := ActionKey{Group: "apps", Kind: kind, Action: "restart"}
	id := key.ID()
	ptr := k8score.JSONPointer(nativeRestartPath...)

	def := ActionDefinition{
		Key:              key,
		ActionVersion:    1,
		Family:           FamilyRestart,
		Scope:            pkgactions.ScopeNamespaced,
		Observe:          true,
		ParametersSchema: pkgactions.EmptyParametersSchema,
		PreviewPermissions: []Permission{
			{Group: "apps", Resource: resource, Verb: "get"},
		},
		ExecutePermissions: []Permission{
			{Group: "apps", Resource: resource, Verb: "patch"},
		},
		ValidateGuard: func(pre pkgactions.Precondition) error {
			if pre.Strategy != pkgactions.PreconditionResourceVersion {
				return fmt.Errorf("%s requires %q precondition strategy", id, pkgactions.PreconditionResourceVersion)
			}
			return nil
		},
	}

	def.Prepare = func(ctx context.Context, call ActionCall, _ any) (*PreparedAction, error) {
		gvr, apiVersion, err := def.ResolveTargetGVR(call.ResolveGVR)
		if err != nil {
			return nil, err
		}
		targetDesc := fmt.Sprintf("%s %s/%s", kind, call.Target.Namespace, call.Target.Name)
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
		if err := k8score.CheckReviewedRestart(live); err != nil {
			return nil, ErrActionNotApplicable(err.Error(), err)
		}

		var before any
		if prev, found, _ := unstructured.NestedString(live.Object, nativeRestartPath...); found && prev != "" {
			before = prev
		}

		objRef := pkgactions.ObjectRef{
			APIVersion: apiVersion,
			Kind:       kind,
			Namespace:  call.Target.Namespace,
			Name:       call.Target.Name,
			UID:        uid,
		}
		return &PreparedAction{
			Target: pkgactions.ResolvedTarget{
				Namespace:  call.Target.Namespace,
				Name:       call.Target.Name,
				UID:        uid,
				APIVersion: apiVersion,
			},
			Summary: fmt.Sprintf("Roll pods of %s %s/%s using its configured update strategy", kind, call.Target.Namespace, call.Target.Name),
			Changes: []pkgactions.Change{{
				Object:     objRef,
				ChangeType: pkgactions.ChangeTypeUpdate,
				Deltas:     []pkgactions.Delta{{Path: ptr, Before: before, After: "<generated-at-execute>"}},
			}},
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
					Kind:       kind,
					Namespace:  call.Target.Namespace,
					Name:       call.Target.Name,
					UID:        uid,
					APIVersion: apiVersion,
				},
				Parameters: map[string]any{},
				Changes: []pkgactions.DigestChange{{
					Object: pkgactions.DigestObject{
						APIVersion: apiVersion,
						Kind:       kind,
						Namespace:  call.Target.Namespace,
						Name:       call.Target.Name,
						UID:        uid,
					},
					ChangeType: pkgactions.ChangeTypeUpdate,
					Deltas:     []pkgactions.DigestDelta{{Path: ptr, Before: before, After: nil}},
				}},
				Inputs: map[string]any{"operation": "restart"},
			},
			State: preparedRestartState{
				gvr:        gvr,
				apiVersion: apiVersion,
				targetUID:  uid,
			},
		}, nil
	}

	def.Replay = func(ctx context.Context, call ActionCall, fp pkgactions.FromPreview, executionID string) (*ExecuteResult, bool, error) {
		gvr, apiVersion, err := def.ResolveTargetGVR(call.ResolveGVR)
		if err != nil {
			return nil, false, err
		}
		targetDesc := fmt.Sprintf("%s %s/%s", kind, call.Target.Namespace, call.Target.Name)
		live, err := call.Client.Resource(gvr).Namespace(call.Target.Namespace).Get(ctx, call.Target.Name, metav1.GetOptions{})
		if err != nil {
			if apierrors.IsNotFound(err) {
				return nil, false, nil
			}
			return nil, false, ClassifyReadError(err, targetDesc)
		}
		expectedUID := fp.Preconditions[0].UID
		if string(live.GetUID()) != expectedUID {
			return nil, false, nil
		}
		ann, _, _ := unstructured.NestedStringMap(live.Object, "spec", "template", "metadata", "annotations")
		if ann[pkgactions.ExecutionIDAnnotation] != executionID {
			return nil, false, nil
		}
		wantProv := pkgactions.ActionProvenance(id, expectedUID, fp.Digest)
		if ann[pkgactions.ActionProvenanceAnnotation] != wantProv || ann[k8score.RestartedAtAnnotation] == "" {
			return nil, false, ErrExecutionConflict("executionId already recorded on " + targetDesc + " for a different attempt")
		}
		return &ExecuteResult{
			HTTPStatus: http.StatusOK,
			Outcome:    pkgactions.OutcomeApplied,
			Effects: []pkgactions.Effect{{
				Object: pkgactions.ObjectRef{
					APIVersion: apiVersion,
					Kind:       kind,
					Namespace:  live.GetNamespace(),
					Name:       live.GetName(),
					UID:        string(live.GetUID()),
				},
				ResourceVersion: live.GetResourceVersion(),
				Generation:      live.GetGeneration(),
			}},
		}, true, nil
	}

	def.Dispatch = func(ctx context.Context, call ActionCall, prepared *PreparedAction, fp pkgactions.FromPreview, executionID string) (*ExecuteResult, error) {
		st := prepared.State.(preparedRestartState)
		pre := fp.Preconditions[0]
		restartedAt := call.Now.UTC().Format(time.RFC3339Nano)
		provenance := pkgactions.ActionProvenance(id, pre.UID, fp.Digest)
		body, err := k8score.BuildNativeRestartMergePatch(pre.UID, pre.ResourceVersion, restartedAt, map[string]string{
			pkgactions.ExecutionIDAnnotation:      executionID,
			pkgactions.ActionProvenanceAnnotation: provenance,
		})
		if err != nil {
			return nil, ErrTemporarilyUnavailable(http.StatusServiceUnavailable, "failed to build restart patch", err)
		}
		targetDesc := fmt.Sprintf("%s %s/%s", kind, call.Target.Namespace, call.Target.Name)
		updated, err := call.Client.Resource(st.gvr).Namespace(call.Target.Namespace).Patch(
			ctx, call.Target.Name, types.MergePatchType, body, metav1.PatchOptions{},
		)
		if err != nil {
			return nil, ClassifyPreconditionedWriteError(err, targetDesc)
		}
		if !confirmNativeRestartStored(updated, st.targetUID, restartedAt, executionID, provenance) {
			return nil, ErrDispatchUnknown("Kubernetes accepted the restart write for "+targetDesc+" but did not confirm the expected restart marker", nil)
		}
		return &ExecuteResult{
			HTTPStatus: http.StatusOK,
			Outcome:    pkgactions.OutcomeApplied,
			Effects: []pkgactions.Effect{{
				Object: pkgactions.ObjectRef{
					APIVersion: st.apiVersion,
					Kind:       kind,
					Namespace:  updated.GetNamespace(),
					Name:       updated.GetName(),
					UID:        string(updated.GetUID()),
				},
				ResourceVersion: updated.GetResourceVersion(),
				Generation:      updated.GetGeneration(),
			}},
		}, nil
	}

	def.ObserveEvidence = func(ctx context.Context, call ActionCall, fp pkgactions.FromPreview, executionID string) (pkgactions.ObserveDispatch, error) {
		gvr, _, err := def.ResolveTargetGVR(call.ResolveGVR)
		if err != nil {
			return pkgactions.ObserveDispatch{}, err
		}
		targetDesc := fmt.Sprintf("%s %s/%s", kind, call.Target.Namespace, call.Target.Name)
		live, err := call.Client.Resource(gvr).Namespace(call.Target.Namespace).Get(ctx, call.Target.Name, metav1.GetOptions{})
		if err != nil {
			if apierrors.IsNotFound(err) {
				return pkgactions.ObserveDispatch{State: pkgactions.ObserveStateUnknown, Terminal: false}, nil
			}
			return pkgactions.ObserveDispatch{}, ClassifyReadError(err, targetDesc)
		}
		expectedUID := fp.Preconditions[0].UID
		if string(live.GetUID()) != expectedUID {
			return pkgactions.ObserveDispatch{State: pkgactions.ObserveStateUnknown, Terminal: false}, nil
		}
		ann, _, _ := unstructured.NestedStringMap(live.Object, "spec", "template", "metadata", "annotations")
		if ann[pkgactions.ExecutionIDAnnotation] != executionID {
			return pkgactions.ObserveDispatch{State: pkgactions.ObserveStateUnknown, Terminal: false}, nil
		}
		wantProv := pkgactions.ActionProvenance(id, expectedUID, fp.Digest)
		if ann[pkgactions.ActionProvenanceAnnotation] != wantProv || ann[k8score.RestartedAtAnnotation] == "" {
			return pkgactions.ObserveDispatch{}, ErrExecutionConflict("executionId on " + targetDesc + " belongs to a different attempt")
		}
		return pkgactions.ObserveDispatch{State: pkgactions.ObserveStateLanded, Terminal: true}, nil
	}

	return def
}

func confirmNativeRestartStored(updated *unstructured.Unstructured, expectedUID, restartedAt, executionID, provenance string) bool {
	if updated == nil || string(updated.GetUID()) != expectedUID {
		return false
	}
	ann, _, _ := unstructured.NestedStringMap(updated.Object, "spec", "template", "metadata", "annotations")
	return ann[k8score.RestartedAtAnnotation] == restartedAt &&
		ann[pkgactions.ExecutionIDAnnotation] == executionID &&
		ann[pkgactions.ActionProvenanceAnnotation] == provenance
}

func buildRolloutRestartAction() ActionDefinition {
	key := ActionKey{Group: rollouts.GVR.Group, Kind: "Rollout", Action: "restart"}
	id := key.ID()
	ptr := k8score.JSONPointer(rolloutRestartPath...)

	def := ActionDefinition{
		Key:              key,
		ActionVersion:    1,
		Family:           FamilyRestart,
		Scope:            pkgactions.ScopeNamespaced,
		Observe:          false,
		ParametersSchema: pkgactions.EmptyParametersSchema,
		ResolveGVR:       resolveRolloutGVR,
		PreviewPermissions: []Permission{
			{Group: rollouts.GVR.Group, Resource: rollouts.GVR.Resource, Verb: "get"},
		},
		ExecutePermissions: []Permission{
			{Group: rollouts.GVR.Group, Resource: rollouts.GVR.Resource, Verb: "patch"},
		},
		ValidateGuard: func(pre pkgactions.Precondition) error {
			if pre.Strategy != pkgactions.PreconditionResourceVersion {
				return fmt.Errorf("%s requires %q precondition strategy", id, pkgactions.PreconditionResourceVersion)
			}
			return nil
		},
	}

	def.Prepare = func(ctx context.Context, call ActionCall, _ any) (*PreparedAction, error) {
		gvr, apiVersion, err := def.ResolveTargetGVR(call.ResolveGVR)
		if err != nil {
			return nil, err
		}
		targetDesc := fmt.Sprintf("Rollout %s/%s", call.Target.Namespace, call.Target.Name)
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
		if err := k8score.CheckReviewedRestart(live); err != nil {
			return nil, ErrActionNotApplicable(err.Error(), err)
		}

		var before any
		alreadyCovered := false
		if prev, found, _ := unstructured.NestedString(live.Object, rolloutRestartPath...); found && prev != "" {
			before = prev
			if prior, parseErr := time.Parse(time.RFC3339, prev); parseErr == nil {
				nowSec := call.Now.UTC().Truncate(time.Second)
				priorSec := prior.UTC().Truncate(time.Second)
				if !nowSec.After(priorSec) {
					alreadyCovered = true
				}
			}
		}

		objRef := pkgactions.ObjectRef{
			APIVersion: apiVersion,
			Kind:       "Rollout",
			Namespace:  call.Target.Namespace,
			Name:       call.Target.Name,
			UID:        uid,
		}
		return &PreparedAction{
			Target: pkgactions.ResolvedTarget{
				Namespace:  call.Target.Namespace,
				Name:       call.Target.Name,
				UID:        uid,
				APIVersion: apiVersion,
			},
			Summary: fmt.Sprintf("Restart pods of Rollout %s/%s via spec.restartAt", call.Target.Namespace, call.Target.Name),
			Changes: []pkgactions.Change{{
				Object:     objRef,
				ChangeType: pkgactions.ChangeTypeUpdate,
				Deltas:     []pkgactions.Delta{{Path: ptr, Before: before, After: "<generated-at-execute>"}},
			}},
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
					Group:      rollouts.GVR.Group,
					Kind:       "Rollout",
					Namespace:  call.Target.Namespace,
					Name:       call.Target.Name,
					UID:        uid,
					APIVersion: apiVersion,
				},
				Parameters: map[string]any{},
				Changes: []pkgactions.DigestChange{{
					Object: pkgactions.DigestObject{
						APIVersion: apiVersion,
						Kind:       "Rollout",
						Namespace:  call.Target.Namespace,
						Name:       call.Target.Name,
						UID:        uid,
					},
					ChangeType: pkgactions.ChangeTypeUpdate,
					Deltas:     []pkgactions.DigestDelta{{Path: ptr, Before: before, After: nil}},
				}},
				Inputs: map[string]any{
					"operation":      "restart",
					"alreadyCovered": alreadyCovered,
				},
			},
			Noop: alreadyCovered,
			State: preparedRestartState{
				gvr:        gvr,
				apiVersion: apiVersion,
				targetUID:  uid,
			},
		}, nil
	}

	def.Dispatch = func(ctx context.Context, call ActionCall, prepared *PreparedAction, fp pkgactions.FromPreview, _ string) (*ExecuteResult, error) {
		st := prepared.State.(preparedRestartState)
		pre := fp.Preconditions[0]
		restartAt := call.Now.UTC().Format(time.RFC3339)
		body, err := rollouts.BuildRestartMergePatch(pre.UID, pre.ResourceVersion, restartAt)
		if err != nil {
			return nil, ErrTemporarilyUnavailable(http.StatusServiceUnavailable, "failed to build Rollout restart patch", err)
		}
		targetDesc := fmt.Sprintf("Rollout %s/%s", call.Target.Namespace, call.Target.Name)
		updated, err := call.Client.Resource(st.gvr).Namespace(call.Target.Namespace).Patch(
			ctx, call.Target.Name, types.MergePatchType, body, metav1.PatchOptions{},
		)
		if err != nil {
			return nil, ClassifyPreconditionedWriteError(err, targetDesc)
		}
		stored, _, _ := unstructured.NestedString(updated.Object, rolloutRestartPath...)
		if string(updated.GetUID()) != st.targetUID || stored != restartAt {
			return nil, ErrDispatchUnknown("Kubernetes accepted the Rollout restart write for "+targetDesc+" but did not confirm spec.restartAt", nil)
		}
		return &ExecuteResult{
			HTTPStatus: http.StatusOK,
			Outcome:    pkgactions.OutcomeApplied,
			Effects: []pkgactions.Effect{{
				Object: pkgactions.ObjectRef{
					APIVersion: st.apiVersion,
					Kind:       "Rollout",
					Namespace:  updated.GetNamespace(),
					Name:       updated.GetName(),
					UID:        string(updated.GetUID()),
				},
				ResourceVersion: updated.GetResourceVersion(),
				Generation:      updated.GetGeneration(),
			}},
		}, nil
	}

	return def
}
