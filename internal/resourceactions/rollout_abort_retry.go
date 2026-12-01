package resourceactions

import (
	"context"
	"fmt"
	"net/http"
	"strings"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"

	"github.com/skyhook-io/radar/pkg/k8score"
	pkgactions "github.com/skyhook-io/radar/pkg/resourceactions"
	"github.com/skyhook-io/radar/pkg/rollouts"
)

func init() {
	registerEngineActions(registerRolloutAbortRetryActions)
}

var rolloutAbortPath = []string{"status", rollouts.AbortField}

type preparedRolloutAbortState struct {
	gvr        schema.GroupVersionResource
	apiVersion string
	targetUID  string
	wantAbort  bool
}

func registerRolloutAbortRetryActions(e *Engine) error {
	for _, spec := range []struct {
		id        ActionID
		wantAbort bool
	}{
		{id: pkgactions.ActionRolloutAbort, wantAbort: true},
		{id: pkgactions.ActionRolloutRetry, wantAbort: false},
	} {
		def, err := buildRolloutAbortRetryAction(e, spec.id, spec.wantAbort)
		if err != nil {
			return err
		}
		if err := e.Register(def); err != nil {
			return err
		}
	}
	return nil
}

func readOptionalStringField(obj map[string]any, path ...string) (string, error) {
	v, found, err := unstructured.NestedFieldNoCopy(obj, path...)
	if err != nil || !found || v == nil {
		return "", err
	}
	s, ok := v.(string)
	if !ok {
		return "", fmt.Errorf("expected string at %s, got %T", k8score.JSONPointer(path...), v)
	}
	return s, nil
}

func buildRolloutAbortRetryAction(e *Engine, id ActionID, wantAbort bool) (ActionDefinition, error) {
	def, err := e.newAction(id)
	if err != nil {
		return ActionDefinition{}, err
	}
	ptr := k8score.JSONPointer(rolloutAbortPath...)
	def.ResolveGVR = resolveRolloutGVR
	def.Permissions = []Permission{
		{Group: rollouts.GVR.Group, Resource: rollouts.GVR.Resource, Verb: "get"},
		{Group: rollouts.GVR.Group, Resource: rollouts.GVR.Resource, Subresource: "status", Verb: "patch"},
	}
	def.ValidateGuard = requireStrategyGuard(def.ID, PreconditionResourceVersion)

	def.Prepare = func(ctx context.Context, call ActionCall, _ any) (*PreparedAction, error) {
		gvr, apiVersion, live, uid, err := fetchDynamicTarget(ctx, def, call)
		if err != nil {
			return nil, err
		}
		targetDesc := formatTargetDesc("Rollout", call.Target.Namespace, call.Target.Name)
		if !live.GetDeletionTimestamp().IsZero() {
			return nil, ErrActionNotApplicable(targetDesc+" is terminating", nil)
		}

		aborted, _, err := readBoolField(live.Object, rolloutAbortPath...)
		if err != nil {
			return nil, ErrActionNotApplicable(fmt.Sprintf("%s has an unreadable %s field", targetDesc, ptr), err)
		}
		currentPodHash, err := readOptionalStringField(live.Object, "status", "currentPodHash")
		if err != nil {
			return nil, ErrActionNotApplicable(targetDesc+" has an unreadable /status/currentPodHash field", err)
		}
		stableRS, err := readOptionalStringField(live.Object, "status", "stableRS")
		if err != nil {
			return nil, ErrActionNotApplicable(targetDesc+" has an unreadable /status/stableRS field", err)
		}

		inputs := map[string]any{
			"operation":      def.Key.Verb,
			"generation":     live.GetGeneration(),
			"currentPodHash": currentPodHash,
			"stableRS":       stableRS,
		}
		if err := addWorkloadSpecInputs(inputs, "Rollout", live.Object, targetDesc); err != nil {
			return nil, err
		}

		noop := aborted == wantAbort
		var summary string
		if wantAbort {
			if noop {
				summary = fmt.Sprintf("Rollout %s/%s already has status.abort=true (no-op)", call.Target.Namespace, call.Target.Name)
			} else {
				cur := strings.TrimSpace(currentPodHash)
				stable := strings.TrimSpace(stableRS)
				if cur == "" || stable == "" {
					return nil, ErrActionNotApplicable(targetDesc+" has no known active rollout revision to abort (status.currentPodHash and status.stableRS must both be set)", nil)
				}
				if cur == stable {
					return nil, ErrActionNotApplicable(fmt.Sprintf("%s is already at its stable revision (%s); nothing in progress to abort", targetDesc, stable), nil)
				}
				summary = fmt.Sprintf("Set status.abort=true on Rollout %s/%s; the Argo Rollouts controller reverts traffic to stable revision %s once reconciled", call.Target.Namespace, call.Target.Name, stable)
			}
		} else {
			if noop {
				summary = fmt.Sprintf("Rollout %s/%s already has status.abort cleared (no-op)", call.Target.Namespace, call.Target.Name)
			} else {
				summary = fmt.Sprintf("Set status.abort=false on Rollout %s/%s; the Argo Rollouts controller resumes progression once reconciled", call.Target.Namespace, call.Target.Name)
			}
		}

		target := pkgactions.ResolvedTarget{
			Namespace:  call.Target.Namespace,
			Name:       call.Target.Name,
			UID:        uid,
			APIVersion: apiVersion,
		}
		objRef := targetObjectRef(apiVersion, "Rollout", call.Target.Namespace, call.Target.Name, uid)
		changes := []pkgactions.Change{{
			Object:     objRef,
			ChangeType: pkgactions.ChangeTypeUpdate,
			Deltas:     []pkgactions.Delta{{Path: ptr, Before: aborted, After: wantAbort}},
		}}

		return &PreparedAction{
			Target:  target,
			Summary: summary,
			Changes: changes,
			Preconditions: []Precondition{{
				Object:          objRef,
				Strategy:        PreconditionResourceVersion,
				UID:             uid,
				ResourceVersion: live.GetResourceVersion(),
			}},
			DigestInput:  buildDigestInput(def, target, map[string]any{}, changes, inputs),
			Noop:         noop,
			TargetObject: live,
			State: preparedRolloutAbortState{
				gvr:        gvr,
				apiVersion: apiVersion,
				targetUID:  uid,
				wantAbort:  wantAbort,
			},
		}, nil
	}

	def.Dispatch = func(ctx context.Context, call ActionCall, prepared *PreparedAction, _ string, pres []Precondition, _ string) (*ExecuteResult, error) {
		st := prepared.State.(preparedRolloutAbortState)
		pre := pres[0]
		// Kubernetes CRD statusStrategy.PrepareForUpdate preserves the stored
		// metadata.uid while enforcing metadata.resourceVersion on /status; the
		// guard pins live RV on the API server and the engine verifies target UID
		// before and after dispatch.
		body, err := rollouts.BuildAbortStatusMergePatch(pre.UID, pre.ResourceVersion, st.wantAbort)
		if err != nil {
			return nil, ErrTemporarilyUnavailable(http.StatusServiceUnavailable, "failed to build Rollout status patch", err)
		}
		targetDesc := formatTargetDesc("Rollout", call.Target.Namespace, call.Target.Name)
		updated, err := call.Client.Resource(st.gvr).Namespace(call.Target.Namespace).Patch(
			ctx, call.Target.Name, types.MergePatchType, body, metav1.PatchOptions{}, "status",
		)
		if err != nil {
			return nil, ClassifyRVGuardedWriteError(err, targetDesc)
		}
		if !confirmRolloutAbortStored(updated, st.targetUID, st.wantAbort) {
			return nil, ErrDispatchUnknown("Kubernetes accepted the Rollout status write for "+targetDesc+" but did not confirm the expected status.abort value", nil)
		}
		return &ExecuteResult{
			Outcome: pkgactions.OutcomeApplied,
			Effects: singleObjectEffect(st.apiVersion, "Rollout", updated),
		}, nil
	}

	return def, nil
}

func confirmRolloutAbortStored(updated *unstructured.Unstructured, expectedUID string, wantAbort bool) bool {
	if updated == nil || string(updated.GetUID()) != expectedUID {
		return false
	}
	got, found, err := readBoolField(updated.Object, rolloutAbortPath...)
	if err != nil {
		return false
	}
	if wantAbort {
		return found && got
	}
	return !got
}
