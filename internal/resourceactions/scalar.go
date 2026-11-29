package resourceactions

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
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
	key            ActionKey
	family         Family
	resource       string
	fieldPath      []string
	forceRVGuard   bool // true for Deployment pause where starting false can be omitted
	rolloutFixedGV bool
	scale          bool
	boolTarget     bool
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
		{
			key:       ActionKey{Group: "apps", Kind: "Deployment", Action: "scale"},
			family:    FamilyScale,
			resource:  "deployments",
			fieldPath: k8score.ScalePatchPath(),
			scale:     true,
		},
		{
			key:       ActionKey{Group: "apps", Kind: "StatefulSet", Action: "scale"},
			family:    FamilyScale,
			resource:  "statefulsets",
			fieldPath: k8score.ScalePatchPath(),
			scale:     true,
		},
		{
			key:            ActionKey{Group: rollouts.GVR.Group, Kind: "Rollout", Action: "scale"},
			family:         FamilyScale,
			resource:       rollouts.GVR.Resource,
			fieldPath:      k8score.ScalePatchPath(),
			rolloutFixedGV: true,
			scale:          true,
		},
		{
			key:          ActionKey{Group: "apps", Kind: "Deployment", Action: "pause"},
			family:       FamilyDeploymentPause,
			resource:     "deployments",
			fieldPath:    k8score.DeploymentPausedPatchPath(),
			forceRVGuard: true,
			boolTarget:   true,
		},
		{
			key:        ActionKey{Group: "apps", Kind: "Deployment", Action: "resume"},
			family:     FamilyDeploymentPause,
			resource:   "deployments",
			fieldPath:  k8score.DeploymentPausedPatchPath(),
			boolTarget: false,
		},
		{
			key:        ActionKey{Group: "batch", Kind: "CronJob", Action: "suspend"},
			family:     FamilyCronJob,
			resource:   "cronjobs",
			fieldPath:  k8score.CronJobSuspendPatchPath(),
			boolTarget: true,
		},
		{
			key:        ActionKey{Group: "batch", Kind: "CronJob", Action: "resume"},
			family:     FamilyCronJob,
			resource:   "cronjobs",
			fieldPath:  k8score.CronJobSuspendPatchPath(),
			boolTarget: false,
		},
	}

	for _, sp := range specs {
		if err := e.Register(buildScalarActionDefinition(sp)); err != nil {
			return err
		}
	}
	return nil
}

func resolveRolloutGVR(resolver GVRResolver) (schema.GroupVersionResource, string, error) {
	if resolver != nil {
		if gvr, ok := resolver(rollouts.GVR.Group, "Rollout", rollouts.GVR.Resource); ok && gvr.Version != "" {
			return gvr, gvr.GroupVersion().String(), nil
		}
	}
	return rollouts.GVR, rollouts.GVR.GroupVersion().String(), nil
}

func buildScalarActionDefinition(sp scalarActionSpec) ActionDefinition {
	ptr := k8score.JSONPointer(sp.fieldPath...)
	id := sp.key.ID()

	def := ActionDefinition{
		Key:           sp.key,
		ActionVersion: 1,
		Family:        sp.family,
		Scope:         pkgactions.ScopeNamespaced,
		Observe:       false,
		PreviewPermissions: []Permission{
			{Group: sp.key.Group, Resource: sp.resource, Verb: "get"},
		},
		ExecutePermissions: []Permission{
			{Group: sp.key.Group, Resource: sp.resource, Verb: "patch"},
		},
		ValidateGuard: func(pre pkgactions.Precondition) error {
			if sp.forceRVGuard {
				if pre.Strategy != pkgactions.PreconditionResourceVersion {
					return fmt.Errorf("%s requires %q precondition strategy", id, pkgactions.PreconditionResourceVersion)
				}
				return nil
			}
			switch pre.Strategy {
			case pkgactions.PreconditionResourceVersion:
				return nil
			case pkgactions.PreconditionFieldTest:
				if len(pre.FieldTests) != 1 || pre.FieldTests[0].Path != ptr {
					return fmt.Errorf("%s field_test precondition must guard %s", id, ptr)
				}
				return nil
			default:
				return fmt.Errorf("%s does not allow precondition strategy %q", id, pre.Strategy)
			}
		},
	}
	if sp.rolloutFixedGV {
		def.ResolveGVR = resolveRolloutGVR
	}
	if sp.scale {
		def.ParametersSchema = pkgactions.ScaleParametersSchema
		def.DecodeParams = func(raw json.RawMessage) (any, error) {
			return pkgactions.DecodeScaleParams(raw)
		}
	} else {
		def.ParametersSchema = pkgactions.EmptyParametersSchema
		def.DecodeParams = func(raw json.RawMessage) (any, error) {
			return pkgactions.DecodeNoParams(raw)
		}
	}

	def.Prepare = func(ctx context.Context, call ActionCall, rawParams any) (*PreparedAction, error) {
		gvr, apiVersion, err := def.ResolveTargetGVR(call.ResolveGVR)
		if err != nil {
			return nil, err
		}
		targetDesc := fmt.Sprintf("%s %s/%s", sp.key.Kind, call.Target.Namespace, call.Target.Name)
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
		if !live.GetDeletionTimestamp().IsZero() {
			return nil, ErrActionNotApplicable(targetDesc+" is terminating", nil)
		}

		var (
			before          any
			rawBefore       any
			present         bool
			after           any
			digestParams    = map[string]any{}
			summary         string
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
				before = val
				rawBefore = val
			} else {
				// Kubernetes defaults omitted spec.replicas to 1 for Deployment, StatefulSet, and Rollout.
				before = int64(1)
			}
			summary = fmt.Sprintf("Scale %s %s/%s from %d to %d replicas", sp.key.Kind, call.Target.Namespace, call.Target.Name, before.(int64), scaleParams.Replicas)
		} else {
			after = sp.boolTarget
			val, found, readErr := readBoolField(live.Object, sp.fieldPath...)
			if readErr != nil {
				return nil, ErrActionNotApplicable(fmt.Sprintf("%s has an unreadable %s field", targetDesc, ptr), readErr)
			}
			present = found
			before = val
			rawBefore = val
			summary = scalarBoolSummary(sp.key, call.Target.Namespace, call.Target.Name, val, sp.boolTarget)
		}

		objRef := pkgactions.ObjectRef{
			APIVersion: apiVersion,
			Kind:       sp.key.Kind,
			Namespace:  call.Target.Namespace,
			Name:       call.Target.Name,
			UID:        uid,
		}
		pre := pkgactions.Precondition{
			Object: objRef,
			UID:    uid,
		}
		if !sp.forceRVGuard && present {
			pre.Strategy = pkgactions.PreconditionFieldTest
			pre.FieldTests = []pkgactions.FieldAssertion{{Path: ptr, Value: rawBefore}}
		} else {
			pre.Strategy = pkgactions.PreconditionResourceVersion
			pre.ResourceVersion = live.GetResourceVersion()
		}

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
				Deltas:     []pkgactions.Delta{{Path: ptr, Before: before, After: after}},
			}},
			Preconditions: []pkgactions.Precondition{pre},
			DigestInput: pkgactions.DigestInput{
				Version:       pkgactions.ContractVersion,
				ActionID:      id,
				ActionVersion: def.ActionVersion,
				Target: pkgactions.DigestTarget{
					Group:      sp.key.Group,
					Kind:       sp.key.Kind,
					Namespace:  call.Target.Namespace,
					Name:       call.Target.Name,
					UID:        uid,
					APIVersion: apiVersion,
				},
				Parameters: digestParams,
				Changes: []pkgactions.DigestChange{{
					Object: pkgactions.DigestObject{
						APIVersion: apiVersion,
						Kind:       sp.key.Kind,
						Namespace:  call.Target.Namespace,
						Name:       call.Target.Name,
						UID:        uid,
					},
					ChangeType: pkgactions.ChangeTypeUpdate,
					Deltas:     []pkgactions.DigestDelta{{Path: ptr, Before: before, After: after}},
				}},
			},
			Noop: before == after,
			State: preparedScalarState{
				gvr:        gvr,
				apiVersion: apiVersion,
				path:       sp.fieldPath,
				after:      after,
				targetUID:  uid,
			},
		}, nil
	}

	def.Dispatch = func(ctx context.Context, call ActionCall, prepared *PreparedAction, fromPreview pkgactions.FromPreview, _ string) (*ExecuteResult, error) {
		st := prepared.State.(preparedScalarState)
		pre := fromPreview.Preconditions[0]
		patchPre := &k8score.ScalarPatchPrecondition{
			UID:             pre.UID,
			ResourceVersion: pre.ResourceVersion,
		}
		if pre.Strategy == pkgactions.PreconditionFieldTest && len(pre.FieldTests) == 1 {
			patchPre.HasFieldTest = true
			patchPre.FieldTestPath = pre.FieldTests[0].Path
			patchPre.FieldTestValue = pre.FieldTests[0].Value
		}

		targetDesc := fmt.Sprintf("%s %s/%s", sp.key.Kind, call.Target.Namespace, call.Target.Name)
		updated, err := k8score.ApplyScalarFieldPatch(ctx, call.Client, st.gvr, call.Target.Namespace, call.Target.Name, patchPre, st.after, st.path...)
		if err != nil {
			return nil, ClassifyPreconditionedWriteError(err, targetDesc)
		}
		if !confirmScalarStored(updated, st.targetUID, st.path, st.after, sp.scale) {
			return nil, ErrDispatchUnknown("Kubernetes accepted the write for "+targetDesc+" but did not confirm the expected stored value", nil)
		}
		return &ExecuteResult{
			HTTPStatus: http.StatusOK,
			Outcome:    pkgactions.OutcomeApplied,
			Effects: []pkgactions.Effect{{
				Object: pkgactions.ObjectRef{
					APIVersion: st.apiVersion,
					Kind:       sp.key.Kind,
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
	verb := key.Action
	if before == after {
		return fmt.Sprintf("%s %s/%s is already in the requested state (%s)", key.Kind, namespace, name, verb)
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
		return fmt.Sprintf("%s %s %s/%s", verb, key.Kind, namespace, name)
	}
}
