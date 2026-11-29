package resourceactions

import (
	"context"
	"fmt"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/skyhook-io/radar/pkg/k8score"
	pkgactions "github.com/skyhook-io/radar/pkg/resourceactions"
	"github.com/skyhook-io/radar/pkg/rollouts"
)

func init() {
	registerEngineActions(registerScalarActions)
}

type scalarActionSpec struct {
	id           ActionID
	resource     string
	fieldPath    []string
	forceRVGuard bool // true for Deployment pause where starting false can be omitted
	rolloutCRD   bool
	scale        bool
	boolTarget   bool
}

type preparedScalarState struct {
	gvr        schema.GroupVersionResource
	apiVersion string
	path       []string
	after      any
	targetUID  string
}

func registerScalarActions(e *Engine) error {
	specs := []scalarActionSpec{
		{id: pkgactions.ActionDeploymentScale, resource: "deployments", fieldPath: k8score.ScalePatchPath(), scale: true},
		{id: pkgactions.ActionStatefulSetScale, resource: "statefulsets", fieldPath: k8score.ScalePatchPath(), scale: true},
		{id: pkgactions.ActionRolloutScale, resource: rollouts.GVR.Resource, fieldPath: k8score.ScalePatchPath(), rolloutCRD: true, scale: true},
		{id: pkgactions.ActionDeploymentPause, resource: "deployments", fieldPath: k8score.DeploymentPausedPatchPath(), forceRVGuard: true, boolTarget: true},
		{id: pkgactions.ActionDeploymentResume, resource: "deployments", fieldPath: k8score.DeploymentPausedPatchPath(), boolTarget: false},
		{id: pkgactions.ActionCronJobSuspend, resource: "cronjobs", fieldPath: k8score.CronJobSuspendPatchPath(), boolTarget: true},
		{id: pkgactions.ActionCronJobResume, resource: "cronjobs", fieldPath: k8score.CronJobSuspendPatchPath(), boolTarget: false},
	}

	for _, sp := range specs {
		def, err := buildScalarActionDefinition(e, sp)
		if err != nil {
			return err
		}
		if err := e.Register(def); err != nil {
			return err
		}
	}
	return nil
}

func resolveRolloutGVR(resolver GVRResolver) (schema.GroupVersionResource, string, error) {
	if resolver != nil {
		if gvr, ok := resolver(rollouts.GVR.Group, "Rollout", rollouts.GVR.Resource); ok && gvr.Group == rollouts.GVR.Group && gvr.Version != "" && gvr.Resource != "" {
			return gvr, gvr.GroupVersion().String(), nil
		}
	}
	return schema.GroupVersionResource{}, "", ErrAPIVersionUnavailable("argoproj.io/Rollout API is not available in this cluster")
}

func buildScalarActionDefinition(e *Engine, sp scalarActionSpec) (ActionDefinition, error) {
	def, err := e.newAction(sp.id)
	if err != nil {
		return ActionDefinition{}, err
	}
	ptr := k8score.JSONPointer(sp.fieldPath...)
	def.Permissions = targetGetPatchPermissions(def.Key.Group, sp.resource)
	def.ValidateGuard = func(pre Precondition) error {
		if sp.forceRVGuard {
			return requireStrategyGuard(def.ID, PreconditionResourceVersion)(pre)
		}
		switch pre.Strategy {
		case PreconditionResourceVersion:
			return nil
		case PreconditionFieldTest:
			if len(pre.FieldTests) != 1 || pre.FieldTests[0].Path != ptr {
				return fmt.Errorf("%s field_test precondition must guard %s", def.ID, ptr)
			}
			return nil
		default:
			return fmt.Errorf("%s does not allow precondition strategy %q", def.ID, pre.Strategy)
		}
	}
	if sp.rolloutCRD {
		def.ResolveGVR = resolveRolloutGVR
	}

	def.Prepare = func(ctx context.Context, call ActionCall, rawParams any) (*PreparedAction, error) {
		gvr, apiVersion, live, uid, err := fetchDynamicTarget(ctx, def, call)
		if err != nil {
			return nil, err
		}
		targetDesc := fmt.Sprintf("%s %s/%s", def.Key.Kind, call.Target.Namespace, call.Target.Name)
		if !live.GetDeletionTimestamp().IsZero() {
			return nil, ErrActionNotApplicable(targetDesc+" is terminating", nil)
		}

		var (
			before       any
			rawBefore    any
			present      bool
			after        any
			digestParams = map[string]any{}
			summary      string
		)
		if sp.scale {
			scaleParams := rawParams.(pkgactions.ScaleParams)
			after = int64(scaleParams.Replicas)
			digestParams["replicas"] = int64(scaleParams.Replicas)
			val, found, readErr := readInt64Field(live.Object, sp.fieldPath...)
			if readErr != nil {
				return nil, ErrActionNotApplicable(fmt.Sprintf("%s has an unreadable %s field", targetDesc, ptr), readErr)
			}
			present = found
			if found {
				before, rawBefore = val, val
			} else {
				// Kubernetes defaults omitted spec.replicas to 1 for Deployment, StatefulSet, and Rollout.
				before = int64(1)
			}
			summary = fmt.Sprintf("Scale %s %s/%s from %d to %d replicas", def.Key.Kind, call.Target.Namespace, call.Target.Name, before.(int64), scaleParams.Replicas)
		} else {
			after = sp.boolTarget
			val, found, readErr := readBoolField(live.Object, sp.fieldPath...)
			if readErr != nil {
				return nil, ErrActionNotApplicable(fmt.Sprintf("%s has an unreadable %s field", targetDesc, ptr), readErr)
			}
			present, before, rawBefore = found, val, val
			summary = scalarBoolSummary(def.Key, call.Target.Namespace, call.Target.Name, val, sp.boolTarget)
		}

		target := pkgactions.ResolvedTarget{
			Namespace:  call.Target.Namespace,
			Name:       call.Target.Name,
			UID:        uid,
			APIVersion: apiVersion,
		}
		objRef := targetObjectRef(apiVersion, def.Key.Kind, call.Target.Namespace, call.Target.Name, uid)
		pre := Precondition{Object: objRef, UID: uid}
		if !sp.forceRVGuard && present {
			pre.Strategy = PreconditionFieldTest
			pre.FieldTests = []FieldAssertion{{Path: ptr, Value: rawBefore}}
		} else {
			pre.Strategy = PreconditionResourceVersion
			pre.ResourceVersion = live.GetResourceVersion()
		}
		changes := []pkgactions.Change{{
			Object:     objRef,
			ChangeType: pkgactions.ChangeTypeUpdate,
			Deltas:     []pkgactions.Delta{{Path: ptr, Before: before, After: after}},
		}}

		return &PreparedAction{
			Target:        target,
			Summary:       summary,
			Changes:       changes,
			Preconditions: []Precondition{pre},
			DigestInput:   buildDigestInput(def, target, digestParams, changes, nil),
			Noop:          before == after,
			TargetObject:  live,
			State: preparedScalarState{
				gvr:        gvr,
				apiVersion: apiVersion,
				path:       sp.fieldPath,
				after:      after,
				targetUID:  uid,
			},
		}, nil
	}

	def.Dispatch = func(ctx context.Context, call ActionCall, prepared *PreparedAction, _ string, pres []Precondition, _ string) (*ExecuteResult, error) {
		st := prepared.State.(preparedScalarState)
		pre := pres[0]
		patchPre := &k8score.ScalarPatchPrecondition{
			UID:             pre.UID,
			ResourceVersion: pre.ResourceVersion,
		}
		if pre.Strategy == PreconditionFieldTest && len(pre.FieldTests) == 1 {
			patchPre.HasFieldTest = true
			patchPre.FieldTestPath = pre.FieldTests[0].Path
			patchPre.FieldTestValue = pre.FieldTests[0].Value
		}

		targetDesc := fmt.Sprintf("%s %s/%s", def.Key.Kind, call.Target.Namespace, call.Target.Name)
		updated, err := k8score.ApplyScalarFieldPatch(ctx, call.Client, st.gvr, call.Target.Namespace, call.Target.Name, patchPre, st.after, st.path...)
		if err != nil {
			if patchPre.HasFieldTest {
				guard := &JSONPatchFieldGuard{Path: st.path, Value: patchPre.FieldTestValue}
				return nil, ClassifyJSONPatchWriteError(ctx, call.Client, st.gvr, call.Target.Namespace, call.Target.Name, st.targetUID, guard, err, targetDesc)
			}
			return nil, ClassifyPreconditionedWriteError(err, targetDesc)
		}
		if !confirmScalarStored(updated, st.targetUID, st.path, st.after, sp.scale) {
			return nil, ErrDispatchUnknown("Kubernetes accepted the write for "+targetDesc+" but did not confirm the expected stored value", nil)
		}
		return &ExecuteResult{
			Outcome: pkgactions.OutcomeApplied,
			Effects: singleObjectEffect(st.apiVersion, def.Key.Kind, updated),
		}, nil
	}

	return def, nil
}

func confirmScalarStored(updated *unstructured.Unstructured, expectedUID string, path []string, want any, isScale bool) bool {
	if updated == nil || string(updated.GetUID()) != expectedUID {
		return false
	}
	if isScale {
		got, found, err := readInt64Field(updated.Object, path...)
		return err == nil && found && got == want.(int64)
	}
	got, _, err := readBoolField(updated.Object, path...)
	return err == nil && got == want.(bool)
}

func readInt64Field(obj map[string]any, path ...string) (int64, bool, error) {
	v, found, err := unstructured.NestedFieldNoCopy(obj, path...)
	if err != nil || !found || v == nil {
		return 0, false, err
	}
	switch n := v.(type) {
	case int64:
		return n, true, nil
	case int32:
		return int64(n), true, nil
	case int:
		return int64(n), true, nil
	case float64:
		if float64(int64(n)) == n {
			return int64(n), true, nil
		}
	}
	return 0, false, fmt.Errorf("expected integer, got %T", v)
}

func readBoolField(obj map[string]any, path ...string) (bool, bool, error) {
	v, found, err := unstructured.NestedFieldNoCopy(obj, path...)
	if err != nil || !found || v == nil {
		return false, false, err
	}
	b, ok := v.(bool)
	if !ok {
		return false, false, fmt.Errorf("expected boolean, got %T", v)
	}
	return b, true, nil
}

func scalarBoolSummary(key ActionKey, namespace, name string, before, after bool) string {
	if before == after {
		return fmt.Sprintf("%s %s/%s is already in the requested state (%s)", key.Kind, namespace, name, key.Verb)
	}
	switch key.ID() {
	case ActionDeploymentPause:
		return fmt.Sprintf("Pause rollouts for Deployment %s/%s", namespace, name)
	case ActionDeploymentResume:
		return fmt.Sprintf("Resume rollouts for Deployment %s/%s", namespace, name)
	case ActionCronJobSuspend:
		return fmt.Sprintf("Suspend CronJob %s/%s", namespace, name)
	case ActionCronJobResume:
		return fmt.Sprintf("Resume CronJob %s/%s", namespace, name)
	default:
		return fmt.Sprintf("%s %s %s/%s", key.Verb, key.Kind, namespace, name)
	}
}
