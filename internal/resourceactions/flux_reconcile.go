package resourceactions

import (
	"context"
	"fmt"
	"net/http"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"

	"github.com/skyhook-io/radar/pkg/gitops"
	"github.com/skyhook-io/radar/pkg/k8score"
	pkgactions "github.com/skyhook-io/radar/pkg/resourceactions"
)

func init() {
	registerEngineActions(registerFluxReconcileActions)
}

var fluxReconcileAnnotationPath = []string{"metadata", "annotations", gitops.FluxReconcileRequestedAtAnnotation}

type preparedFluxReconcileState struct {
	gvr              schema.GroupVersionResource
	apiVersion       string
	targetUID        string
	priorRequestedAt string
}

func registerFluxReconcileActions(e *Engine) error {
	for _, fk := range gitops.FluxKinds() {
		if !gitops.SupportsFluxReconcile(fk.Kind) {
			continue
		}
		def, err := buildFluxReconcileAction(e, fk)
		if err != nil {
			return err
		}
		if err := e.Register(def); err != nil {
			return err
		}
	}
	return nil
}

func buildFluxReconcileAction(e *Engine, fk gitops.FluxKindEntry) (ActionDefinition, error) {
	id := ActionKey{Group: fk.GVR.Group, Kind: fk.Kind, Verb: "reconcile"}.ID()
	def, err := e.newAction(id)
	if err != nil {
		return ActionDefinition{}, err
	}
	ptr := k8score.JSONPointer(fluxReconcileAnnotationPath...)
	def.Permissions = targetGetPatchPermissions(def.Key.Group, fk.GVR.Resource)
	def.ValidateGuard = requireStrategyGuard(def.ID, PreconditionResourceVersion)
	def.ResolveGVR = resolveServedGVR(def.Key.Group, def.Key.Kind, fk.GVR.Resource)

	def.Prepare = func(ctx context.Context, call ActionCall, _ any) (*PreparedAction, error) {
		gvr, apiVersion, live, uid, err := fetchDynamicTarget(ctx, def, call)
		if err != nil {
			return nil, err
		}
		targetDesc := formatTargetDesc(def.Key.Kind, call.Target.Namespace, call.Target.Name)
		if !live.GetDeletionTimestamp().IsZero() {
			return nil, ErrActionNotApplicable(targetDesc+" is terminating", nil)
		}
		if def.Key.Group == "source.toolkit.fluxcd.io" && def.Key.Kind == "HelmRepository" {
			if err := rejectOCIHelmRepository(live, targetDesc, "reconcile requests are ignored by Flux; reconcile the consuming HelmChart or HelmRelease instead"); err != nil {
				return nil, err
			}
		}
		suspended, _, readErr := readBoolField(live.Object, "spec", "suspend")
		if readErr != nil {
			return nil, ErrActionNotApplicable(targetDesc+" has an unreadable /spec/suspend field", readErr)
		}
		if suspended {
			return nil, ErrActionNotApplicable(targetDesc+" is suspended; resume it before requesting reconciliation", nil)
		}
		spec, err := readOptionalMapField(live.Object, "spec")
		if err != nil || len(spec) == 0 {
			return nil, ErrActionNotApplicable(targetDesc+" does not define a valid spec", err)
		}
		specHash, err := canonicalSHA256(spec)
		if err != nil {
			return nil, ErrTemporarilyUnavailable(http.StatusServiceUnavailable, "failed to hash target spec", err)
		}

		var (
			priorRequestedAt string
			rawBefore        any
			displayBefore    any
		)
		rawAnn, found, err := unstructured.NestedFieldNoCopy(live.Object, fluxReconcileAnnotationPath...)
		if err != nil {
			return nil, ErrActionNotApplicable(targetDesc+" has an unreadable "+ptr+" annotation", err)
		}
		if found && rawAnn != nil {
			prev, ok := rawAnn.(string)
			if !ok {
				return nil, ErrActionNotApplicable(targetDesc+" has an unreadable "+ptr+" annotation", fmt.Errorf("expected string, got %T", rawAnn))
			}
			if prev != "" {
				priorRequestedAt = prev
				rawBefore = prev
				if _, parseErr := time.Parse(time.RFC3339Nano, prev); parseErr == nil {
					displayBefore = prev
				}
			}
		}

		target := pkgactions.ResolvedTarget{
			Namespace:  call.Target.Namespace,
			Name:       call.Target.Name,
			UID:        uid,
			APIVersion: apiVersion,
		}
		objRef := targetObjectRef(apiVersion, def.Key.Kind, call.Target.Namespace, call.Target.Name, uid)
		digestChanges := []pkgactions.Change{{
			Object:     objRef,
			ChangeType: pkgactions.ChangeTypeUpdate,
			Deltas:     []pkgactions.Delta{{Path: ptr, Before: rawBefore, After: nil}},
		}}
		inputs := map[string]any{
			"operation": "reconcile",
			"specHash":  specHash,
		}

		return &PreparedAction{
			Target:  target,
			Summary: fmt.Sprintf("Request reconciliation for %s", targetDesc),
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
			State: preparedFluxReconcileState{
				gvr:              gvr,
				apiVersion:       apiVersion,
				targetUID:        uid,
				priorRequestedAt: priorRequestedAt,
			},
		}, nil
	}

	def.Dispatch = func(ctx context.Context, call ActionCall, prepared *PreparedAction, _ string, pres []Precondition, _ string) (*ExecuteResult, error) {
		st := prepared.State.(preparedFluxReconcileState)
		pre := pres[0]
		requestedAt := nextFluxReconcileTimestamp(call.Now, st.priorRequestedAt)
		body, err := gitops.BuildFluxReconcileMergePatch(pre.UID, pre.ResourceVersion, requestedAt)
		if err != nil {
			return nil, ErrTemporarilyUnavailable(http.StatusServiceUnavailable, "failed to build reconcile patch", err)
		}
		targetDesc := formatTargetDesc(def.Key.Kind, call.Target.Namespace, call.Target.Name)
		updated, err := call.Client.Resource(st.gvr).Namespace(call.Target.Namespace).Patch(
			ctx, call.Target.Name, types.MergePatchType, body, metav1.PatchOptions{},
		)
		if err != nil {
			return nil, ClassifyRVGuardedWriteError(err, targetDesc)
		}
		if !confirmFluxReconcileStored(updated, st.targetUID, requestedAt) {
			return nil, ErrDispatchUnknown("Kubernetes accepted the write for "+targetDesc+" but did not confirm the expected reconcile request annotation", nil)
		}
		return &ExecuteResult{
			Outcome: pkgactions.OutcomeApplied,
			Effects: singleObjectEffect(st.apiVersion, def.Key.Kind, updated),
		}, nil
	}

	return def, nil
}

func nextFluxReconcileTimestamp(now time.Time, prior string) string {
	ts := now.UTC().Format(time.RFC3339Nano)
	if ts == prior {
		ts = now.UTC().Add(time.Nanosecond).Format(time.RFC3339Nano)
	}
	return ts
}

func confirmFluxReconcileStored(updated *unstructured.Unstructured, expectedUID, wantRequestedAt string) bool {
	if updated == nil || string(updated.GetUID()) != expectedUID {
		return false
	}
	got, found, err := unstructured.NestedString(updated.Object, fluxReconcileAnnotationPath...)
	return err == nil && found && got == wantRequestedAt
}
