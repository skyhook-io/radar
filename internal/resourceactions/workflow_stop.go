package resourceactions

import (
	"context"
	"fmt"
	"net/http"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/skyhook-io/radar/pkg/k8score"
	pkgactions "github.com/skyhook-io/radar/pkg/resourceactions"
)

func init() {
	registerEngineActions(registerWorkflowStopAction)
}

type preparedWorkflowStopState struct {
	gvr        schema.GroupVersionResource
	apiVersion string
	targetUID  string
}

func registerWorkflowStopAction(e *Engine) error {
	def, err := e.newAction(pkgactions.ActionWorkflowStop)
	if err != nil {
		return err
	}

	shutdownPath := k8score.WorkflowShutdownPatchPath()
	ptr := k8score.JSONPointer(shutdownPath...)
	def.Permissions = targetGetPatchPermissions(def.Key.Group, "workflows")
	def.ResolveGVR = resolveServedGVR(def.Key.Group, def.Key.Kind, "workflows")
	def.ValidateGuard = requireStrategyGuard(def.ID, PreconditionResourceVersion)

	def.Prepare = func(ctx context.Context, call ActionCall, _ any) (*PreparedAction, error) {
		gvr, apiVersion, live, uid, err := fetchDynamicTarget(ctx, def, call)
		if err != nil {
			return nil, err
		}
		targetDesc := formatTargetDesc(def.Key.Kind, call.Target.Namespace, call.Target.Name)
		if !live.GetDeletionTimestamp().IsZero() {
			return nil, ErrActionNotApplicable(targetDesc+" is terminating", nil)
		}

		// Check terminal phase before shutdown/no-op so finished Workflows
		// always refuse with 422 action_not_applicable, including on 409 retry.
		phase, _, err := readOptionalStringField(live.Object, "status", "phase")
		if err != nil {
			return nil, ErrActionNotApplicable(targetDesc+" has an unreadable /status/phase field", err)
		}
		if k8score.IsWorkflowTerminal(live.Object) {
			return nil, ErrActionNotApplicable(fmt.Sprintf("%s has already finished (%s)", targetDesc, phase), nil)
		}

		spec, err := readOptionalMapField(live.Object, "spec")
		if err != nil {
			return nil, ErrActionNotApplicable(targetDesc+" has an unreadable /spec field", err)
		}
		shutdown, _, err := readOptionalStringField(live.Object, shutdownPath...)
		if err != nil {
			return nil, ErrActionNotApplicable(fmt.Sprintf("%s has an unreadable %s field", targetDesc, ptr), err)
		}
		switch shutdown {
		case "", k8score.WorkflowShutdownStop:
		case k8score.WorkflowShutdownTerminate:
			return nil, ErrActionNotApplicable(
				targetDesc+" already has spec.shutdown=Terminate; exit handlers may be skipped and Stop cannot reverse it",
				nil,
			)
		default:
			return nil, ErrActionNotApplicable(
				fmt.Sprintf("%s has an unrecognized %s value and cannot be safely overridden with Stop", targetDesc, ptr),
				nil,
			)
		}

		specHash, err := canonicalSHA256(spec)
		if err != nil {
			return nil, ErrTemporarilyUnavailable(http.StatusServiceUnavailable, "failed to hash workflow spec", err)
		}

		noop := shutdown == k8score.WorkflowShutdownStop
		var before any
		summary := fmt.Sprintf("Request a stop for %s by setting spec.shutdown=Stop; the controller can run exit handlers", targetDesc)
		if noop {
			before = shutdown
			summary = fmt.Sprintf("%s already has a stop requested (spec.shutdown=Stop)", targetDesc)
		}

		target := pkgactions.ResolvedTarget{
			Namespace:  call.Target.Namespace,
			Name:       call.Target.Name,
			UID:        uid,
			APIVersion: apiVersion,
		}
		objRef := targetObjectRef(apiVersion, def.Key.Kind, call.Target.Namespace, call.Target.Name, uid)
		changes := []pkgactions.Change{{
			Object:     objRef,
			ChangeType: pkgactions.ChangeTypeUpdate,
			Deltas:     []pkgactions.Delta{{Path: ptr, Before: before, After: k8score.WorkflowShutdownStop}},
		}}
		inputs := map[string]any{
			"specHash": specHash,
			"shutdown": shutdown,
		}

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
			State: preparedWorkflowStopState{
				gvr:        gvr,
				apiVersion: apiVersion,
				targetUID:  uid,
			},
		}, nil
	}

	def.Dispatch = func(ctx context.Context, call ActionCall, prepared *PreparedAction, _ string, pres []Precondition, _ string) (*ExecuteResult, error) {
		st := prepared.State.(preparedWorkflowStopState)
		pre := pres[0]
		patchPre := &k8score.ScalarPatchPrecondition{
			UID:             pre.UID,
			ResourceVersion: pre.ResourceVersion,
		}

		targetDesc := formatTargetDesc(def.Key.Kind, call.Target.Namespace, call.Target.Name)
		updated, err := k8score.ApplyScalarFieldPatch(
			ctx,
			call.Client,
			st.gvr,
			call.Target.Namespace,
			call.Target.Name,
			patchPre,
			k8score.WorkflowShutdownStop,
			shutdownPath...,
		)
		if err != nil {
			return nil, ClassifyRVGuardedWriteError(err, targetDesc)
		}
		if !confirmWorkflowStopStored(updated, st.targetUID) {
			return nil, ErrDispatchUnknown("Kubernetes accepted the write for "+targetDesc+" but did not confirm the expected stored shutdown value", nil)
		}
		return &ExecuteResult{
			Outcome: pkgactions.OutcomeApplied,
			Effects: singleObjectEffect(st.apiVersion, def.Key.Kind, updated),
		}, nil
	}

	return e.Register(def)
}

func readOptionalStringField(obj map[string]any, path ...string) (string, bool, error) {
	v, found, err := unstructured.NestedFieldNoCopy(obj, path...)
	if err != nil || !found || v == nil {
		return "", false, err
	}
	s, ok := v.(string)
	if !ok {
		return "", false, fmt.Errorf("expected string, got %T", v)
	}
	return s, true, nil
}

func confirmWorkflowStopStored(updated *unstructured.Unstructured, expectedUID string) bool {
	if updated == nil || string(updated.GetUID()) != expectedUID {
		return false
	}
	got, found, err := readOptionalStringField(updated.Object, k8score.WorkflowShutdownPatchPath()...)
	return err == nil && found && got == k8score.WorkflowShutdownStop
}
