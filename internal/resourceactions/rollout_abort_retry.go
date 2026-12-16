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

		noop := aborted == wantAbort
		var summary string
		if wantAbort {
			if noop {
				summary = fmt.Sprintf("%s is already aborted (status.abort=true; no-op)", targetDesc)
			} else {
				cur := strings.TrimSpace(currentPodHash)
				stable := strings.TrimSpace(stableRS)
				if cur == "" || stable == "" || cur == stable {
					_, _, hasWorkloadRef := rollouts.WorkloadRef(live)
					if !hasWorkloadRef {
						// Single-object inline check only: WorkloadRef is absent so
						// ControllerObservedSpec compares observedGeneration against
						// metadata.generation without reading any referenced object.
						observed, err := rollouts.ControllerObservedSpec(ctx, nil, live)
						if err != nil {
							return nil, ErrTemporarilyUnavailable(http.StatusServiceUnavailable,
								fmt.Sprintf("Unable to verify whether the Argo Rollouts controller has observed %s; retry later", targetDesc),
								err)
						}
						if !observed {
							return nil, ErrTemporarilyUnavailable(http.StatusServiceUnavailable,
								fmt.Sprintf("Argo Rollouts controller has not yet observed generation %d of %s; wait for controller reconciliation and retry later", live.GetGeneration(), targetDesc),
								rollouts.ErrControllerNotCaughtUp)
						}
					}
					if cur == "" || stable == "" {
						return nil, ErrActionNotApplicable(targetDesc+" has no known active rollout revision to abort (status.currentPodHash and status.stableRS must both be set)", nil)
					}
					if hasWorkloadRef {
						return nil, ErrActionNotApplicable(
							fmt.Sprintf("%s status does not currently report an active rollout revision distinct from stableRS (%s); referenced workload reconciliation is not inspected by this single-object action", targetDesc, stable),
							nil,
						)
					}
					return nil, ErrActionNotApplicable(fmt.Sprintf("%s is already at its stable revision (%s); nothing in progress to abort", targetDesc, stable), nil)
				}
				summary = fmt.Sprintf("Abort %s: stop rollout progression and fall back to stable revision %s (sets status.abort=true for the controller)", targetDesc, stable)
			}
		} else {
			if noop {
				summary = fmt.Sprintf("%s is not aborted (status.abort is already cleared; no-op)", targetDesc)
			} else {
				summary = fmt.Sprintf("Retry %s: resume rollout progression (clears status.abort for the controller)", targetDesc)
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
		// Kubernetes CRD statusStrategy.PrepareForUpdate discards request
		// metadata.uid and enforces only metadata.resourceVersion on /status; the
		// merge patch pins fresh live RV while the engine verifies target UID
		// before and after dispatch.
		body, err := rollouts.BuildAbortStatusMergePatch(st.wantAbort, pre.ResourceVersion)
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
