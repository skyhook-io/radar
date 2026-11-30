package resourceactions

import (
	"context"
	"fmt"
	"net/http"
	"strings"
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

// RolloutWorkloadRef describes a resolved spec.workloadRef on an Argo Rollout.
type RolloutWorkloadRef struct {
	Target rollouts.TemplateTarget
	Kind   string
	RawRef map[string]any
}

// ResolveRolloutWorkloadRef inspects spec.workloadRef on ro.
// Returns (nil, nil) for an inline Rollout with no spec.workloadRef field,
// and an *Error when spec.workloadRef is present but malformed or unsupported.
func ResolveRolloutWorkloadRef(ro *unstructured.Unstructured) (*RolloutWorkloadRef, error) {
	raw, found, err := unstructured.NestedFieldNoCopy(ro.Object, "spec", "workloadRef")
	if err != nil {
		return nil, ErrActionNotApplicable("Rollout has an unreadable spec.workloadRef", err)
	}
	if !found || raw == nil {
		return nil, nil
	}
	refMap, ok := raw.(map[string]any)
	if !ok {
		return nil, ErrActionNotApplicable("Rollout spec.workloadRef must be an object", nil)
	}
	refKind, refName, ok := rollouts.WorkloadRef(ro)
	if !ok || strings.TrimSpace(refKind) != refKind || strings.TrimSpace(refName) != refName {
		return nil, ErrActionNotApplicable("Rollout spec.workloadRef must specify a valid kind and name", nil)
	}
	if rawAV, hasAV := refMap["apiVersion"]; hasAV && rawAV != nil {
		if _, ok := rawAV.(string); !ok {
			return nil, ErrActionNotApplicable("Rollout spec.workloadRef.apiVersion must be a string", nil)
		}
	}
	target, err := rollouts.ResolveTemplateTarget(ro)
	if err != nil {
		return nil, ErrActionNotApplicable(err.Error(), err)
	}
	if target.GVR == rollouts.GVR && target.Name == ro.GetName() {
		return nil, ErrActionNotApplicable("Rollout spec.workloadRef did not resolve to a referenced workload", nil)
	}
	return &RolloutWorkloadRef{
		Target: target,
		Kind:   refKind,
		RawRef: refMap,
	}, nil
}

func readOptionalMapField(obj map[string]any, path ...string) (map[string]any, error) {
	v, found, err := unstructured.NestedFieldNoCopy(obj, path...)
	if err != nil || !found || v == nil {
		return nil, err
	}
	m, ok := v.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("expected object at %s, got %T", k8score.JSONPointer(path...), v)
	}
	return m, nil
}

func readNormalizedReplicas(obj map[string]any, targetDesc string) (int64, error) {
	val, found, err := readInt64Field(obj, "spec", "replicas")
	if err != nil {
		return 0, ErrActionNotApplicable(targetDesc+" has an unreadable /spec/replicas field", err)
	}
	if !found {
		return 1, nil
	}
	return val, nil
}

func hashPodTemplate(obj map[string]any, desc string, path ...string) (string, error) {
	tmpl, err := readOptionalMapField(obj, path...)
	if err != nil || len(tmpl) == 0 {
		return "", ErrActionNotApplicable(desc+" does not define a valid pod template", err)
	}
	hash, err := canonicalSHA256(tmpl)
	if err != nil {
		return "", ErrTemporarilyUnavailable(http.StatusServiceUnavailable, "failed to hash pod template", err)
	}
	return hash, nil
}

func addRestartSpecInputs(inputs map[string]any, kind string, obj map[string]any, targetDesc string) error {
	switch kind {
	case "Deployment", "Rollout":
		replicas, err := readNormalizedReplicas(obj, targetDesc)
		if err != nil {
			return err
		}
		strategy, err := readOptionalMapField(obj, "spec", "strategy")
		if err != nil {
			return ErrActionNotApplicable(targetDesc+" has an unreadable /spec/strategy", err)
		}
		paused, _, err := readBoolField(obj, "spec", "paused")
		if err != nil {
			return ErrActionNotApplicable(targetDesc+" has an unreadable /spec/paused", err)
		}
		inputs["replicas"] = replicas
		inputs["strategy"] = strategy
		inputs["paused"] = paused
	case "StatefulSet":
		replicas, err := readNormalizedReplicas(obj, targetDesc)
		if err != nil {
			return err
		}
		updateStrategy, err := readOptionalMapField(obj, "spec", "updateStrategy")
		if err != nil {
			return ErrActionNotApplicable(targetDesc+" has an unreadable /spec/updateStrategy", err)
		}
		inputs["replicas"] = replicas
		inputs["updateStrategy"] = updateStrategy
	case "DaemonSet":
		updateStrategy, err := readOptionalMapField(obj, "spec", "updateStrategy")
		if err != nil {
			return ErrActionNotApplicable(targetDesc+" has an unreadable /spec/updateStrategy", err)
		}
		inputs["updateStrategy"] = updateStrategy
	}
	return nil
}

func registerRestartActions(e *Engine) error {
	for _, spec := range []struct {
		id       ActionID
		resource string
	}{
		{pkgactions.ActionDeploymentRestart, "deployments"},
		{pkgactions.ActionStatefulSetRestart, "statefulsets"},
		{pkgactions.ActionDaemonSetRestart, "daemonsets"},
	} {
		def, err := buildNativeRestartAction(e, spec.id, spec.resource)
		if err != nil {
			return err
		}
		if err := e.Register(def); err != nil {
			return err
		}
	}
	def, err := buildRolloutRestartAction(e)
	if err != nil {
		return err
	}
	return e.Register(def)
}

func buildNativeRestartAction(e *Engine, id ActionID, resource string) (ActionDefinition, error) {
	def, err := e.newAction(id)
	if err != nil {
		return ActionDefinition{}, err
	}
	ptr := k8score.JSONPointer(nativeRestartPath...)
	def.Permissions = targetGetPatchPermissions(def.Key.Group, resource)
	def.ValidateGuard = requireStrategyGuard(def.ID, PreconditionResourceVersion)

	def.Prepare = func(ctx context.Context, call ActionCall, _ any) (*PreparedAction, error) {
		gvr, apiVersion, live, uid, err := fetchDynamicTarget(ctx, def, call)
		if err != nil {
			return nil, err
		}
		if err := k8score.CheckReviewedRestart(live); err != nil {
			return nil, ErrActionNotApplicable(err.Error(), err)
		}
		targetDesc := fmt.Sprintf("%s %s/%s", def.Key.Kind, call.Target.Namespace, call.Target.Name)

		var rawBefore any
		var displayBefore any
		if prev, found, _ := unstructured.NestedString(live.Object, nativeRestartPath...); found && prev != "" {
			rawBefore = prev
			if _, parseErr := time.Parse(time.RFC3339Nano, prev); parseErr == nil {
				displayBefore = prev
			}
		}

		podTemplateHash, err := hashPodTemplate(live.Object, targetDesc, "spec", "template")
		if err != nil {
			return nil, err
		}

		inputs := map[string]any{
			"operation":       "restart",
			"podTemplateHash": podTemplateHash,
		}
		if err := addRestartSpecInputs(inputs, def.Key.Kind, live.Object, targetDesc); err != nil {
			return nil, err
		}

		target := pkgactions.ResolvedTarget{Namespace: call.Target.Namespace, Name: call.Target.Name, UID: uid, APIVersion: apiVersion}
		objRef := targetObjectRef(apiVersion, def.Key.Kind, call.Target.Namespace, call.Target.Name, uid)
		digestChanges := []pkgactions.Change{{
			Object:     objRef,
			ChangeType: pkgactions.ChangeTypeUpdate,
			Deltas:     []pkgactions.Delta{{Path: ptr, Before: rawBefore, After: nil}},
		}}
		return &PreparedAction{
			Target:  target,
			Summary: fmt.Sprintf("Roll pods of %s %s/%s using its configured update strategy", def.Key.Kind, call.Target.Namespace, call.Target.Name),
			Changes: []pkgactions.Change{{
				Object:     objRef,
				ChangeType: pkgactions.ChangeTypeUpdate,
				Deltas:     []pkgactions.Delta{{Path: ptr, Before: displayBefore, After: "<generated-at-execute>"}},
			}},
			Preconditions: []Precondition{{
				Object:          objRef,
				Strategy:        PreconditionResourceVersion,
				UID:             uid,
				ResourceVersion: live.GetResourceVersion(),
			}},
			DigestInput:  buildDigestInput(def, target, map[string]any{}, digestChanges, inputs),
			TargetObject: live,
			State:        preparedRestartState{gvr: gvr, apiVersion: apiVersion, targetUID: uid},
		}, nil
	}

	def.Replay = func(ctx context.Context, call ActionCall, digest string, pres []Precondition, executionID string) (EvidenceLookup, error) {
		return inspectNativeRestartEvidence(ctx, def, call, digest, pres[0].UID, executionID)
	}
	def.ReplayPrepared = func(prepared *PreparedAction, digest string, pres []Precondition, executionID string) (EvidenceLookup, error) {
		live, ok := prepared.TargetObject.(*unstructured.Unstructured)
		if !ok || live == nil {
			return EvidenceLookup{}, nil
		}
		targetDesc := fmt.Sprintf("%s %s/%s", def.Key.Kind, prepared.Target.Namespace, prepared.Target.Name)
		return evalNativeRestartEvidence(def, prepared.Target.APIVersion, live, targetDesc, digest, pres[0].UID, executionID)
	}

	def.Dispatch = func(ctx context.Context, call ActionCall, prepared *PreparedAction, digest string, pres []Precondition, executionID string) (*ExecuteResult, error) {
		st := prepared.State.(preparedRestartState)
		pre := pres[0]
		restartedAt := call.Now.UTC().Format(time.RFC3339Nano)
		provenance := ActionProvenance(def.ID, pre.UID, digest)
		body, err := k8score.BuildNativeRestartMergePatch(pre.UID, pre.ResourceVersion, restartedAt, map[string]string{
			ExecutionIDAnnotation:      executionID,
			ActionProvenanceAnnotation: provenance,
		})
		if err != nil {
			return nil, ErrTemporarilyUnavailable(http.StatusServiceUnavailable, "failed to build restart patch", err)
		}
		targetDesc := fmt.Sprintf("%s %s/%s", def.Key.Kind, call.Target.Namespace, call.Target.Name)
		updated, err := call.Client.Resource(st.gvr).Namespace(call.Target.Namespace).Patch(
			ctx, call.Target.Name, types.MergePatchType, body, metav1.PatchOptions{},
		)
		if err != nil {
			return nil, ClassifyRVGuardedWriteError(err, targetDesc)
		}
		if !confirmNativeRestartStored(updated, st.targetUID, restartedAt, executionID, provenance) {
			return nil, ErrDispatchUnknown("Kubernetes accepted the restart write for "+targetDesc+" but did not confirm the expected restart marker", nil)
		}
		return &ExecuteResult{
			Outcome: pkgactions.OutcomeApplied,
			Effects: singleObjectEffect(st.apiVersion, def.Key.Kind, updated),
		}, nil
	}

	return def, nil
}

func inspectNativeRestartEvidence(ctx context.Context, def ActionDefinition, call ActionCall, digest, expectedUID, executionID string) (EvidenceLookup, error) {
	gvr, apiVersion, err := def.ResolveTargetGVR(call.ResolveGVR)
	if err != nil {
		return EvidenceLookup{}, err
	}
	targetDesc := fmt.Sprintf("%s %s/%s", def.Key.Kind, call.Target.Namespace, call.Target.Name)
	live, err := call.Client.Resource(gvr).Namespace(call.Target.Namespace).Get(ctx, call.Target.Name, metav1.GetOptions{})
	if err != nil {
		if apierrors.IsNotFound(err) {
			// The workload carrying the only restart marker is gone; /observe
			// stops polling with terminal unknown (without claiming the write failed).
			return EvidenceLookup{EvidenceDestroyed: true}, nil
		}
		return EvidenceLookup{}, ClassifyReadError(err, targetDesc)
	}
	return evalNativeRestartEvidence(def, apiVersion, live, targetDesc, digest, expectedUID, executionID)
}

func evalNativeRestartEvidence(def ActionDefinition, apiVersion string, live *unstructured.Unstructured, targetDesc, digest, expectedUID, executionID string) (EvidenceLookup, error) {
	if string(live.GetUID()) != expectedUID {
		// A different UID replaced the previewed workload; its annotations can
		// never carry evidence for expectedUID.
		return EvidenceLookup{EvidenceDestroyed: true}, nil
	}
	ann, _, _ := unstructured.NestedStringMap(live.Object, "spec", "template", "metadata", "annotations")
	if ann[ExecutionIDAnnotation] != executionID {
		return EvidenceLookup{}, nil
	}
	wantProv := ActionProvenance(def.ID, expectedUID, digest)
	if ann[ActionProvenanceAnnotation] != wantProv || ann[k8score.RestartedAtAnnotation] == "" {
		return EvidenceLookup{}, ErrExecutionConflict("executionId already recorded on " + targetDesc + " for a different attempt")
	}
	return EvidenceLookup{
		Matched: true,
		Result: &ExecuteResult{
			Outcome: pkgactions.OutcomeApplied,
			Effects: singleObjectEffect(apiVersion, def.Key.Kind, live),
		},
	}, nil
}

func confirmNativeRestartStored(updated *unstructured.Unstructured, expectedUID, restartedAt, executionID, provenance string) bool {
	if updated == nil || string(updated.GetUID()) != expectedUID {
		return false
	}
	ann, _, _ := unstructured.NestedStringMap(updated.Object, "spec", "template", "metadata", "annotations")
	return ann[k8score.RestartedAtAnnotation] == restartedAt &&
		ann[ExecutionIDAnnotation] == executionID &&
		ann[ActionProvenanceAnnotation] == provenance
}

func buildRolloutRestartAction(e *Engine) (ActionDefinition, error) {
	def, err := e.newAction(pkgactions.ActionRolloutRestart)
	if err != nil {
		return ActionDefinition{}, err
	}
	ptr := k8score.JSONPointer(rolloutRestartPath...)
	def.ResolveGVR = resolveRolloutGVR
	def.Permissions = targetGetPatchPermissions(rollouts.GVR.Group, rollouts.GVR.Resource)
	def.ValidateGuard = requireStrategyGuard(def.ID, PreconditionResourceVersion)

	def.Prepare = func(ctx context.Context, call ActionCall, _ any) (*PreparedAction, error) {
		gvr, apiVersion, live, uid, err := fetchDynamicTarget(ctx, def, call)
		if err != nil {
			return nil, err
		}
		if err := k8score.CheckReviewedRestart(live); err != nil {
			return nil, ErrActionNotApplicable(err.Error(), err)
		}
		targetDesc := fmt.Sprintf("Rollout %s/%s", call.Target.Namespace, call.Target.Name)

		var before any
		alreadyCovered := false
		if prev, found, _ := unstructured.NestedString(live.Object, rolloutRestartPath...); found && prev != "" {
			before = prev
			if prior, parseErr := time.Parse(time.RFC3339, prev); parseErr == nil {
				if !call.Now.UTC().Truncate(time.Second).After(prior.UTC().Truncate(time.Second)) {
					alreadyCovered = true
				}
			}
		}

		inputs := map[string]any{
			"operation":      "restart",
			"alreadyCovered": alreadyCovered,
		}
		if err := addRestartSpecInputs(inputs, "Rollout", live.Object, targetDesc); err != nil {
			return nil, err
		}

		workloadRef, err := ResolveRolloutWorkloadRef(live)
		if err != nil {
			return nil, err
		}
		if workloadRef == nil {
			podTemplateHash, err := hashPodTemplate(live.Object, targetDesc, "spec", "template")
			if err != nil {
				return nil, err
			}
			inputs["podTemplateHash"] = podTemplateHash
		} else {
			// Cross-object limit: the referenced workload template is read under
			// the acting caller's client during prepare and rechecked on retry,
			// while the atomic execution guard covers only the Rollout write.
			refDesc := fmt.Sprintf("%s %s/%s referenced by %s", workloadRef.Kind, call.Target.Namespace, workloadRef.Target.Name, targetDesc)
			refObj, err := call.Client.Resource(workloadRef.Target.GVR).Namespace(call.Target.Namespace).Get(ctx, workloadRef.Target.Name, metav1.GetOptions{})
			if err != nil {
				return nil, ClassifyReadError(err, refDesc)
			}
			refUID := string(refObj.GetUID())
			if refUID == "" {
				return nil, ErrActionNotApplicable(refDesc+" has no metadata.uid", nil)
			}
			podTemplateHash, err := hashPodTemplate(refObj.Object, refDesc, workloadRef.Target.TemplatePath...)
			if err != nil {
				return nil, err
			}
			inputs["podTemplateHash"] = podTemplateHash
			inputs["workloadRef"] = workloadRef.RawRef
			inputs["workloadRefTarget"] = map[string]any{
				"apiVersion": workloadRef.Target.GVR.GroupVersion().String(),
				"kind":       workloadRef.Kind,
				"namespace":  call.Target.Namespace,
				"name":       workloadRef.Target.Name,
				"uid":        refUID,
			}
		}

		target := pkgactions.ResolvedTarget{Namespace: call.Target.Namespace, Name: call.Target.Name, UID: uid, APIVersion: apiVersion}
		objRef := targetObjectRef(apiVersion, "Rollout", call.Target.Namespace, call.Target.Name, uid)
		digestChanges := []pkgactions.Change{{
			Object:     objRef,
			ChangeType: pkgactions.ChangeTypeUpdate,
			Deltas:     []pkgactions.Delta{{Path: ptr, Before: before, After: nil}},
		}}
		summary := fmt.Sprintf("Restart pods of Rollout %s/%s via spec.restartAt", call.Target.Namespace, call.Target.Name)
		previewAfter := any("<generated-at-execute>")
		if alreadyCovered {
			summary = fmt.Sprintf("Rollout %s/%s already has spec.restartAt at or after now (%s) (no-op)", call.Target.Namespace, call.Target.Name, before)
			previewAfter = before
		}
		return &PreparedAction{
			Target:  target,
			Summary: summary,
			Changes: []pkgactions.Change{{
				Object:     objRef,
				ChangeType: pkgactions.ChangeTypeUpdate,
				Deltas:     []pkgactions.Delta{{Path: ptr, Before: before, After: previewAfter}},
			}},
			Preconditions: []Precondition{{
				Object:          objRef,
				Strategy:        PreconditionResourceVersion,
				UID:             uid,
				ResourceVersion: live.GetResourceVersion(),
			}},
			DigestInput:  buildDigestInput(def, target, map[string]any{}, digestChanges, inputs),
			Noop:         alreadyCovered,
			TargetObject: live,
			State:        preparedRestartState{gvr: gvr, apiVersion: apiVersion, targetUID: uid},
		}, nil
	}

	def.Dispatch = func(ctx context.Context, call ActionCall, prepared *PreparedAction, _ string, pres []Precondition, _ string) (*ExecuteResult, error) {
		st := prepared.State.(preparedRestartState)
		pre := pres[0]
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
			return nil, ClassifyRVGuardedWriteError(err, targetDesc)
		}
		stored, _, _ := unstructured.NestedString(updated.Object, rolloutRestartPath...)
		if string(updated.GetUID()) != st.targetUID || stored != restartAt {
			return nil, ErrDispatchUnknown("Kubernetes accepted the Rollout restart write for "+targetDesc+" but did not confirm spec.restartAt", nil)
		}
		return &ExecuteResult{
			Outcome: pkgactions.OutcomeApplied,
			Effects: singleObjectEffect(st.apiVersion, "Rollout", updated),
		}, nil
	}

	return def, nil
}
