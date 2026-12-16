package resourceactions

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"

	"github.com/skyhook-io/radar/pkg/k8score"
	pkgactions "github.com/skyhook-io/radar/pkg/resourceactions"
	"github.com/skyhook-io/radar/pkg/rollouts"
)

func init() {
	registerEngineActions(registerRollbackActions)
}

type rollbackPreviewDetail struct {
	Revision              int64                                   `json:"revision"`
	ReplicaSetName        string                                  `json:"replicaSetName"`
	ReplicaSetUID         string                                  `json:"replicaSetUid"`
	ChangedSections       []string                                `json:"changedSections,omitempty"`
	ImageChanges          []k8score.DeploymentRollbackImageChange `json:"imageChanges,omitempty"`
	ChangedAnnotationKeys []string                                `json:"changedAnnotationKeys,omitempty"`
}

type controllerRevisionRollbackPreviewDetail struct {
	Revision               int64                                   `json:"revision"`
	ControllerRevisionName string                                  `json:"controllerRevisionName"`
	ControllerRevisionUID  string                                  `json:"controllerRevisionUid"`
	ChangedSections        []string                                `json:"changedSections,omitempty"`
	ImageChanges           []k8score.DeploymentRollbackImageChange `json:"imageChanges,omitempty"`
	Behavior               k8score.WorkloadUpdateBehavior          `json:"behavior"`
}

type rolloutRollbackPreviewDetail struct {
	Revision        int64                                   `json:"revision"`
	ReplicaSetName  string                                  `json:"replicaSetName"`
	ReplicaSetUID   string                                  `json:"replicaSetUid"`
	ChangedSections []string                                `json:"changedSections,omitempty"`
	ImageChanges    []k8score.DeploymentRollbackImageChange `json:"imageChanges,omitempty"`
	Behavior        k8score.WorkloadUpdateBehavior          `json:"behavior"`
}

type preparedRollbackState struct {
	gvr        schema.GroupVersionResource
	apiVersion string
	targetUID  types.UID
	plan       *k8score.DeploymentRollbackPlan
}

type preparedTemplateRollbackState struct {
	gvr            schema.GroupVersionResource
	apiVersion     string
	targetUID      types.UID
	targetTemplate map[string]any
}

func registerRollbackActions(e *Engine) error {
	if err := registerRollbackAction(e); err != nil {
		return err
	}
	for _, spec := range []struct {
		id       ActionID
		resource string
	}{
		{pkgactions.ActionStatefulSetRollback, "statefulsets"},
		{pkgactions.ActionDaemonSetRollback, "daemonsets"},
	} {
		def, err := buildControllerRevisionRollbackAction(e, spec.id, spec.resource)
		if err != nil {
			return err
		}
		if err := e.Register(def); err != nil {
			return err
		}
	}
	def, err := buildRolloutRollbackAction(e)
	if err != nil {
		return err
	}
	return e.Register(def)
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
	return rollbackTemplateImageDeltas(plan.LiveTemplate, plan.TargetTemplate, plan.Diff.ImageChanges)
}

func rollbackTemplateImageDeltas(liveTemplate, targetTemplate map[string]any, imageChanges []k8score.DeploymentRollbackImageChange) []pkgactions.Delta {
	deltas := make([]pkgactions.Delta, 0, len(imageChanges))
	images := make(map[string]k8score.DeploymentRollbackImageChange, len(imageChanges))
	for _, change := range imageChanges {
		images[change.Container] = change
	}

	for _, field := range []string{"containers", "initContainers"} {
		live, _, _ := unstructured.NestedFieldNoCopy(liveTemplate, "spec", field)
		target, _, _ := unstructured.NestedFieldNoCopy(targetTemplate, "spec", field)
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

func buildControllerRevisionRollbackAction(e *Engine, id ActionID, resource string) (ActionDefinition, error) {
	def, err := e.newAction(id)
	if err != nil {
		return ActionDefinition{}, err
	}
	def.Permissions = []Permission{
		{Group: "apps", Resource: resource, Verb: "get"},
		{Group: "apps", Resource: "controllerrevisions", Verb: "list"},
		{Group: "apps", Resource: resource, Verb: "patch"},
	}
	def.ValidateGuard = requireStrategyGuard(def.ID, PreconditionResourceVersion)

	def.Prepare = func(ctx context.Context, call ActionCall, rawParams any) (*PreparedAction, error) {
		params := rawParams.(pkgactions.RollbackParams)
		gvr, apiVersion, live, uid, err := fetchDynamicTarget(ctx, def, call)
		if err != nil {
			return nil, err
		}
		targetDesc := fmt.Sprintf("%s %s/%s", def.Key.Kind, call.Target.Namespace, call.Target.Name)
		if !live.GetDeletionTimestamp().IsZero() {
			return nil, ErrActionNotApplicable(targetDesc+" is terminating", nil)
		}

		wm := k8score.NewWorkloadManager(call.Client, nil)
		plan, err := wm.PrepareControllerRevisionRollbackPlan(ctx, live, params.Revision)
		if err != nil {
			switch {
			case errors.Is(err, k8score.ErrInvalidRollbackRevision):
				return nil, ErrInvalidRequest(err.Error())
			case errors.Is(err, k8score.ErrRollbackRevisionNotFound):
				return nil, ErrTargetNotFound(fmt.Sprintf("no controller-owned ControllerRevision for revision %d of %s was found", params.Revision, targetDesc), err)
			case errors.Is(err, k8score.ErrRollbackRevisionAmbiguous), errors.Is(err, k8score.ErrMalformedControllerRevisionData):
				return nil, ErrActionNotApplicable(err.Error(), err)
			default:
				return nil, ClassifyReadError(err, "ControllerRevisions for "+targetDesc)
			}
		}

		noop := plan.SameTemplateExact
		inputs := map[string]any{
			"controllerRevisionName": plan.ControllerRevisionName,
			"controllerRevisionUid":  string(plan.ControllerRevisionUID),
			"liveTemplate":           plan.LiveTemplate,
			"targetTemplate":         plan.TargetTemplate,
			"noop":                   noop,
		}
		if err := addWorkloadSpecInputs(inputs, def.Key.Kind, live.Object, targetDesc); err != nil {
			return nil, err
		}

		behavior := k8score.ClassifyWorkloadUpdateBehavior(def.Key.Kind, live)
		detail := controllerRevisionRollbackPreviewDetail{
			Revision:               plan.Revision,
			ControllerRevisionName: plan.ControllerRevisionName,
			ControllerRevisionUID:  string(plan.ControllerRevisionUID),
			Behavior:               behavior,
		}
		if !noop {
			detail.ChangedSections = plan.Diff.ChangedSections
			detail.ImageChanges = plan.Diff.ImageChanges
		}
		applySummary := fmt.Sprintf("Store pod template from revision %d (ControllerRevision %s) on %s %s/%s (%s)", params.Revision, plan.ControllerRevisionName, def.Key.Kind, call.Target.Namespace, call.Target.Name, rollbackBehaviorLabel(behavior))
		return buildTemplateRollbackPrepared(
			def, call, apiVersion, uid, live, params.Revision, noop, applySummary,
			plan.LiveTemplate, plan.TargetTemplate, plan.Diff.ImageChanges, behavior, detail, inputs,
			preparedTemplateRollbackState{
				gvr:            gvr,
				apiVersion:     apiVersion,
				targetUID:      types.UID(uid),
				targetTemplate: plan.TargetTemplate,
			},
		), nil
	}

	def.Dispatch = func(ctx context.Context, call ActionCall, prepared *PreparedAction, _ string, pres []Precondition, _ string) (*ExecuteResult, error) {
		st := prepared.State.(preparedTemplateRollbackState)
		pre := pres[0]
		body, err := k8score.BuildControllerRevisionRollbackPatch(st.targetTemplate, pre.ResourceVersion, types.UID(pre.UID))
		if err != nil {
			return nil, ErrTemporarilyUnavailable(http.StatusServiceUnavailable, "failed to build rollback patch", err)
		}
		return dispatchTemplateRollbackPatch(ctx, call, def.Key.Kind, st, types.StrategicMergePatchType, body)
	}

	return def, nil
}

func buildRolloutRollbackAction(e *Engine) (ActionDefinition, error) {
	def, err := e.newAction(pkgactions.ActionRolloutRollback)
	if err != nil {
		return ActionDefinition{}, err
	}
	def.ResolveGVR = resolveRolloutGVR
	def.Permissions = []Permission{
		{Group: rollouts.GVR.Group, Resource: rollouts.GVR.Resource, Verb: "get"},
		{Group: "apps", Resource: "replicasets", Verb: "list"},
		{Group: rollouts.GVR.Group, Resource: rollouts.GVR.Resource, Verb: "patch"},
	}
	def.ValidateGuard = requireStrategyGuard(def.ID, PreconditionResourceVersion)

	def.Prepare = func(ctx context.Context, call ActionCall, rawParams any) (*PreparedAction, error) {
		params := rawParams.(pkgactions.RollbackParams)
		gvr, apiVersion, live, uid, err := fetchDynamicTarget(ctx, def, call)
		if err != nil {
			return nil, err
		}
		targetDesc := fmt.Sprintf("Rollout %s/%s", call.Target.Namespace, call.Target.Name)
		if !live.GetDeletionTimestamp().IsZero() {
			return nil, ErrActionNotApplicable(targetDesc+" is terminating", nil)
		}

		workloadRef, refErr := ResolveRolloutWorkloadRef(live)
		if refErr != nil {
			return nil, ErrActionNotApplicable(
				fmt.Sprintf("%s configures an unsupported or invalid spec.workloadRef; %s only supports inline Rollouts", targetDesc, def.ID),
				refErr,
			)
		}
		if workloadRef != nil {
			return nil, ErrActionNotApplicable(
				fmt.Sprintf("%s uses spec.workloadRef (%s/%s), which writes the referenced workload rather than the Rollout; use POST /api/workloads/rollouts/{namespace}/{name}/rollback or MCP manage_workload (action=rollback) instead", targetDesc, workloadRef.Kind, workloadRef.Target.Name),
				nil,
			)
		}

		rawLiveTemplate, found, err := unstructured.NestedMap(live.Object, "spec", "template")
		if err != nil || !found || len(rawLiveTemplate) == 0 {
			return nil, ErrActionNotApplicable(targetDesc+" does not define a valid inline /spec/template", err)
		}
		liveTemplate := runtime.DeepCopyJSON(rawLiveTemplate)
		rollouts.StripPodTemplateHash(liveTemplate)

		rsGVR := schema.GroupVersionResource{Group: "apps", Version: "v1", Resource: "replicasets"}
		rsList, err := call.Client.Resource(rsGVR).Namespace(call.Target.Namespace).List(ctx, metav1.ListOptions{})
		if err != nil {
			return nil, ClassifyReadError(err, "ReplicaSets for "+targetDesc)
		}
		targetRS, err := rollouts.SelectRevisionReplicaSet(rsList.Items, live, params.Revision)
		if err != nil {
			switch {
			case errors.Is(err, rollouts.ErrRevisionNotFound):
				return nil, ErrTargetNotFound(fmt.Sprintf("no controller-owned ReplicaSet for revision %d of %s was found", params.Revision, targetDesc), err)
			case errors.Is(err, rollouts.ErrRevisionAmbiguous):
				return nil, ErrActionNotApplicable(fmt.Sprintf("multiple controller-owned ReplicaSets match revision %d of %s", params.Revision, targetDesc), err)
			default:
				return nil, ErrActionNotApplicable(err.Error(), err)
			}
		}

		rawTargetTemplate, found, err := unstructured.NestedMap(targetRS.Object, "spec", "template")
		if err != nil || !found || len(rawTargetTemplate) == 0 {
			return nil, ErrActionNotApplicable(fmt.Sprintf("revision %d of %s has no valid pod template", params.Revision, targetDesc), err)
		}
		targetTemplate := runtime.DeepCopyJSON(rawTargetTemplate)
		rollouts.StripPodTemplateHash(targetTemplate)

		sameExact, diff, err := k8score.SummarizePodTemplateRollback(liveTemplate, targetTemplate)
		if err != nil {
			return nil, ErrActionNotApplicable(fmt.Sprintf("failed to compare revision %d with the current template of %s", params.Revision, targetDesc), err)
		}

		currentPodHash, _, _ := unstructured.NestedString(live.Object, "status", "currentPodHash")
		targetPodHash := targetRS.GetLabels()[rollouts.PodTemplateHashLabel]
		noop := sameExact
		if !noop && currentPodHash != "" && targetPodHash != "" && currentPodHash == targetPodHash {
			observed, err := rollouts.ControllerObservedSpec(ctx, call.Client, live)
			if err != nil {
				return nil, ClassifyReadError(err, targetDesc)
			}
			if !observed {
				return nil, ErrTemporarilyUnavailable(
					http.StatusServiceUnavailable,
					fmt.Sprintf("%s has spec changes not yet observed by the Argo Rollouts controller; retry after reconciliation", targetDesc),
					nil,
				)
			}
			noop = true
		}

		if !noop {
			if err := validateRolloutRevisionTemplateRestore(targetRS, targetTemplate, targetDesc, params.Revision); err != nil {
				return nil, ErrActionNotApplicable(err.Error(), err)
			}
		}

		inputs := map[string]any{
			"replicaSetName":    targetRS.GetName(),
			"replicaSetUid":     string(targetRS.GetUID()),
			"replicaSetPodHash": targetPodHash,
			"liveTemplate":      liveTemplate,
			"targetTemplate":    targetTemplate,
			"noop":              noop,
		}
		if err := addWorkloadSpecInputs(inputs, "Rollout", live.Object, targetDesc); err != nil {
			return nil, err
		}

		// Argo Rollouts may fast-track rollbacks instead of re-running forward
		// canary/blueGreen gates, so expose only behavior.type here.
		behavior := k8score.WorkloadUpdateBehavior{
			Type: k8score.ClassifyWorkloadUpdateBehavior("Rollout", live).Type,
		}
		detail := rolloutRollbackPreviewDetail{
			Revision:       params.Revision,
			ReplicaSetName: targetRS.GetName(),
			ReplicaSetUID:  string(targetRS.GetUID()),
			Behavior:       behavior,
		}
		if !noop {
			detail.ChangedSections = diff.ChangedSections
			detail.ImageChanges = diff.ImageChanges
		}
		applySummary := fmt.Sprintf("Store pod template from revision %d (ReplicaSet %s, including stored ReplicaSet defaults) on Rollout %s/%s (%s)", params.Revision, targetRS.GetName(), call.Target.Namespace, call.Target.Name, rollbackBehaviorLabel(behavior))
		return buildTemplateRollbackPrepared(
			def, call, apiVersion, uid, live, params.Revision, noop, applySummary,
			liveTemplate, targetTemplate, diff.ImageChanges, behavior, detail, inputs,
			preparedTemplateRollbackState{
				gvr:            gvr,
				apiVersion:     apiVersion,
				targetUID:      types.UID(uid),
				targetTemplate: targetTemplate,
			},
		), nil
	}

	def.Dispatch = func(ctx context.Context, call ActionCall, prepared *PreparedAction, _ string, pres []Precondition, _ string) (*ExecuteResult, error) {
		st := prepared.State.(preparedTemplateRollbackState)
		pre := pres[0]
		body, err := rollouts.BuildUndoJSONPatch(pre.ResourceVersion, types.UID(pre.UID), []string{"spec", "template"}, st.targetTemplate)
		if err != nil {
			return nil, ErrTemporarilyUnavailable(http.StatusServiceUnavailable, "failed to build rollback patch", err)
		}
		return dispatchTemplateRollbackPatch(ctx, call, "Rollout", st, types.JSONPatchType, body)
	}

	return def, nil
}

func buildTemplateRollbackPrepared(
	def ActionDefinition,
	call ActionCall,
	apiVersion, uid string,
	live *unstructured.Unstructured,
	revision int64,
	noop bool,
	applySummary string,
	liveTemplate, targetTemplate map[string]any,
	imageChanges []k8score.DeploymentRollbackImageChange,
	behavior k8score.WorkloadUpdateBehavior,
	detail any,
	inputs map[string]any,
	state preparedTemplateRollbackState,
) *PreparedAction {
	target := pkgactions.ResolvedTarget{Namespace: call.Target.Namespace, Name: call.Target.Name, UID: uid, APIVersion: apiVersion}
	objRef := targetObjectRef(apiVersion, def.Key.Kind, call.Target.Namespace, call.Target.Name, uid)

	summary := applySummary
	var (
		changes  []pkgactions.Change
		warnings []pkgactions.Warning
	)
	if noop {
		summary = fmt.Sprintf("%s %s/%s already uses the pod template of revision %d (no-op)", def.Key.Kind, call.Target.Namespace, call.Target.Name, revision)
		changes = []pkgactions.Change{}
	} else {
		changes = []pkgactions.Change{{
			Object:     objRef,
			ChangeType: pkgactions.ChangeTypeUpdate,
			Deltas:     rollbackTemplateImageDeltas(liveTemplate, targetTemplate, imageChanges),
		}}
		warnings = buildRollbackWarnings(def.Key.Kind, behavior)
	}

	digestChanges := []pkgactions.Change{{Object: objRef, ChangeType: pkgactions.ChangeTypeUpdate, Deltas: []pkgactions.Delta{}}}
	return &PreparedAction{
		Target:   target,
		Summary:  summary,
		Changes:  changes,
		Warnings: warnings,
		Detail:   detail,
		Preconditions: []Precondition{{
			Object:          objRef,
			Strategy:        PreconditionResourceVersion,
			UID:             uid,
			ResourceVersion: live.GetResourceVersion(),
		}},
		DigestInput:  buildDigestInput(def, target, map[string]any{"revision": revision}, digestChanges, inputs),
		Noop:         noop,
		TargetObject: live,
		State:        state,
	}
}

func dispatchTemplateRollbackPatch(
	ctx context.Context,
	call ActionCall,
	kind string,
	st preparedTemplateRollbackState,
	patchType types.PatchType,
	body []byte,
) (*ExecuteResult, error) {
	targetDesc := fmt.Sprintf("%s %s/%s", kind, call.Target.Namespace, call.Target.Name)
	updated, err := call.Client.Resource(st.gvr).Namespace(call.Target.Namespace).Patch(
		ctx, call.Target.Name, patchType, body, metav1.PatchOptions{},
	)
	if err != nil {
		return nil, ClassifyRVGuardedWriteError(err, targetDesc)
	}
	if !k8score.ConfirmRollbackTemplateStored(updated, st.targetUID, st.targetTemplate) {
		return nil, ErrDispatchUnknown("Kubernetes accepted the rollback write for "+targetDesc+" but did not confirm the expected pod template", nil)
	}
	return &ExecuteResult{
		Outcome: pkgactions.OutcomeApplied,
		Effects: singleObjectEffect(st.apiVersion, kind, updated),
	}, nil
}

// validateRolloutRevisionTemplateRestore refuses historical Rollout ReplicaSets
// that carry Argo Rollouts controller-injected ephemeral metadata or generated
// pod anti-affinity terms keyed by rollouts-pod-template-hash, failing closed
// when the source metadata or anti-affinity structure is unreadable.
func validateRolloutRevisionTemplateRestore(rs *unstructured.Unstructured, targetTemplate map[string]any, targetDesc string, revision int64) error {
	source := fmt.Sprintf("revision %d of %s (ReplicaSet %s)", revision, targetDesc, rs.GetName())
	if strings.TrimSpace(rs.GetAnnotations()[rollouts.EphemeralMetadataAnnotation]) != "" {
		return fmt.Errorf("%s carries controller-injected ephemeral metadata that cannot be safely restored", source)
	}

	raw, found, err := unstructured.NestedMap(targetTemplate, "spec", "affinity", "podAntiAffinity")
	if err != nil {
		return fmt.Errorf("%s has unreadable pod anti-affinity: %w", source, err)
	}
	if !found {
		return nil
	}
	var affinity corev1.PodAntiAffinity
	if err := runtime.DefaultUnstructuredConverter.FromUnstructured(raw, &affinity); err != nil {
		return fmt.Errorf("%s has unreadable pod anti-affinity: %w", source, err)
	}
	usesRolloutHash := func(term corev1.PodAffinityTerm) bool {
		selector := term.LabelSelector
		if selector == nil {
			return false
		}
		if _, has := selector.MatchLabels[rollouts.PodTemplateHashLabel]; has {
			return true
		}
		return slices.ContainsFunc(selector.MatchExpressions, func(expr metav1.LabelSelectorRequirement) bool {
			return expr.Key == rollouts.PodTemplateHashLabel
		})
	}
	if slices.ContainsFunc(affinity.RequiredDuringSchedulingIgnoredDuringExecution, usesRolloutHash) ||
		slices.ContainsFunc(affinity.PreferredDuringSchedulingIgnoredDuringExecution, func(term corev1.WeightedPodAffinityTerm) bool {
			return usesRolloutHash(term.PodAffinityTerm)
		}) {
		return fmt.Errorf("%s carries Rollout-specific pod anti-affinity that cannot be safely restored", source)
	}
	return nil
}

func buildRollbackWarnings(kind string, behavior k8score.WorkloadUpdateBehavior) []pkgactions.Warning {
	var warnings []pkgactions.Warning
	switch behavior.Type {
	case "recreate":
		warnings = append(warnings, pkgactions.Warning{
			Code:     "recreate_strategy",
			Severity: pkgactions.WarningSeverityWarn,
			Message:  kind + " uses the Recreate strategy; rolling back terminates existing pods before creating replacement pods",
		})
	case "onDelete":
		warnings = append(warnings, pkgactions.Warning{
			Code:     "on_delete_strategy",
			Severity: pkgactions.WarningSeverityWarn,
			Message:  kind + " uses the OnDelete update strategy; rolling back stores the pod template, and existing pods will not update until manually deleted",
		})
	case "partitioned":
		partition := int64(0)
		if behavior.Partition != nil {
			partition = *behavior.Partition
		}
		warnings = append(warnings, pkgactions.Warning{
			Code:     "partitioned_rollout",
			Severity: pkgactions.WarningSeverityWarn,
			Message:  fmt.Sprintf("%s rolling update partition is %d; rolling back stores the pod template, and only pods with ordinal >= %d will be updated", kind, partition, partition),
		})
	case "paused":
		warnings = append(warnings, pkgactions.Warning{
			Code:     "workload_paused",
			Severity: pkgactions.WarningSeverityWarn,
			Message:  kind + " is paused; rolling back stores the pod template without starting a rollout until resumed",
		})
	}
	return warnings
}

func rollbackBehaviorLabel(behavior k8score.WorkloadUpdateBehavior) string {
	switch behavior.Type {
	case "paused":
		return "paused — stores template without starting a rollout until resumed"
	case "recreate":
		return "Recreate — terminates existing pods before creating replacement pods"
	case "onDelete":
		return "OnDelete — stores template; existing pods update only when manually deleted"
	case "partitioned":
		partition := int64(0)
		if behavior.Partition != nil {
			partition = *behavior.Partition
		}
		return fmt.Sprintf("partitioned rolling update — stores template; only pods with ordinal >= %d will update", partition)
	case string(rollouts.StrategyCanary):
		return "canary strategy — controller handles rollout according to its policy"
	case string(rollouts.StrategyBlueGreen):
		return "blue-green strategy — controller handles rollout according to its policy"
	default:
		return "rolling update — controller rolls out pods asynchronously"
	}
}
